// Package render turns a catalog app, its settings and the stack's layout into
// the files an install writes: the app's compose file and its Caddy route.
// Every value that reaches a file is either the catalog's own (checked by
// catalog.App.Check) or a setting checked by Settings.Validate, and every
// string goes into YAML double-quoted.
package render

import (
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/stack"
)

// TileKeyVar is the variable in the app's own .env that holds its tile's API
// key. The compose file names it; the value never appears in a file the
// Store shows.
const TileKeyVar = "STORE_TILE_KEY"

// StackNetwork is the stack's network, which Store apps join to reach the
// arrs and to be reached by Homepage.
const StackNetwork = "mediastack_default"

// DockerProxy is the stack's Docker socket proxy. It answers every
// container's settings, so it must never be on StackNetwork.
const DockerProxy = "socket-proxy"

// TinyauthAddr is where Caddy asks Tinyauth whether a visitor is signed in
// (the address the stack's Caddyfile uses).
const TinyauthAddr = "127.0.0.1:3010"

// Host is the app's public name.
func Host(s catalog.Settings, st stack.Stack) string { return s.Subdomain + "." + st.Domain }

// AppDataDir is the app's settings folder on the host.
func AppDataDir(a catalog.App, st stack.Stack) string { return path.Join(st.AppData, a.ID) }

// Compose renders the app's compose file. tile adds the widget labels, which
// read the key from the app's .env; leave it off until the key is there.
func Compose(a catalog.App, s catalog.Settings, st stack.Stack, tile bool) string {
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }

	w("# %s. Written by the Store (aurora-store); \"stack remove %s\" takes it out.\n", a.Name, a.ID)
	w("# Its settings and data are in %s, kept when it's removed.\n", AppDataDir(a, st))
	w("name: %s\n", q(a.ID))
	w("services:\n")
	w("  %s:\n", a.ID)
	w("    image: %s\n", q(a.Image))
	w("    container_name: %s\n", q(a.ID))
	w("    restart: unless-stopped\n")
	env := environment(a, st)
	if len(env) > 0 {
		w("    environment:\n")
		for _, e := range env {
			w("      %s: %s\n", e.Name, q(e.Value))
		}
	}
	if len(a.Volumes) > 0 {
		w("    volumes:\n")
		for _, v := range a.Volumes {
			mode := ""
			if v.ReadOnly {
				mode = ":ro"
			}
			w("      - %s\n", q(hostPath(a, v, st)+":"+v.Target+mode))
		}
	}
	w("    ports:\n")
	w("      - %s\n", q("127.0.0.1:"+strconv.Itoa(a.HostPort)+":"+strconv.Itoa(a.Port)))
	if a.StackNetwork {
		w("    networks: [stack]\n")
	}
	if p := a.ProxyNet; p != nil {
		// Its own project's network (default), which publishes its port, and
		// its proxy's, at the one address the proxy answers (an internal
		// network can't publish a port).
		w("    networks:\n")
		w("      default: {}\n")
		w("      proxy:\n")
		w("        ipv4_address: %s\n", q(p.Address))
	}
	w("    labels:\n")
	for _, l := range Labels(a, s, st, tile) {
		w("      %s: %s\n", l[0], q(l[1]))
	}
	if a.StackNetwork {
		w("networks:\n")
		w("  stack:\n")
		w("    external: true\n")
		w("    name: %s\n", q(StackNetwork))
	}
	if p := a.ProxyNet; p != nil {
		w("networks:\n")
		w("  proxy:\n")
		w("    external: true\n")
		w("    name: %s\n", q(p.Network))
	}
	return b.String()
}

// Labels are the container's labels, in order: the Store's own mark, the
// dashboard tile, its widget (with tile), and the Uptime Kuma check.
func Labels(a catalog.App, s catalog.Settings, st stack.Stack, tile bool) [][2]string {
	host := Host(s, st)
	l := [][2]string{
		{"aurora-store.app", a.ID},
		{"homepage.group", s.Group},
		{"homepage.name", a.Name},
		{"homepage.icon", a.Icon},
		{"homepage.href", "https://" + host},
		{"homepage.description", a.Summary},
	}
	if tile && a.Widget != nil {
		l = append(l,
			[2]string{"homepage.widget.type", a.Widget.Type},
			[2]string{"homepage.widget.url", "http://" + a.ID + ":" + strconv.Itoa(a.Port)},
		)
		if a.Widget.Key != nil {
			// Compose fills this in from the app's own .env (0600).
			l = append(l, [2]string{"homepage.widget.key", "${" + TileKeyVar + "}"})
		}
	}
	if s.Kuma {
		target := "https://" + host
		if a.Health.Public {
			target += a.Health.Path
		}
		l = append(l,
			[2]string{"kuma." + a.ID + ".http.name", a.Name},
			[2]string{"kuma." + a.ID + ".http.url", target},
		)
	}
	return l
}

// NoTinyauthCookie removes Tinyauth's login cookies (every name starting
// tinyauth-) from a request and keeps the others: the first line takes each one
// out with the ";" before it, the second a ";" left at the start. Inside a
// handle these run after forward_auth (Caddy's directive order), so Tinyauth
// still sees them. The stack's Caddyfile has the same two lines.
var NoTinyauthCookie = []string{
	"request_header Cookie `" + TinyauthCookieRE + "` \"\"",
	"request_header Cookie `^;\\s*` \"\"",
}

// TinyauthCookieRE matches one Tinyauth cookie and the ";" before it.
const TinyauthCookieRE = `(^|;)\s*tinyauth-[^=;]*=[^;]*`

// Caddy renders the app's route for caddy-apps/<id>.caddy: its own name,
// Tinyauth in front of everything but the public health path.
func Caddy(a catalog.App, s catalog.Settings) string {
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }
	upstream := "127.0.0.1:" + strconv.Itoa(a.HostPort)
	w("# %s. Written by the Store (aurora-store); \"stack remove %s\" takes it out.\n", a.Name, a.ID)
	w("%s.{$DOMAIN} {\n", s.Subdomain)
	strip := func() {
		for _, l := range NoTinyauthCookie {
			w("\t\t%s\n", l)
		}
	}
	if a.Health.Public {
		// "path" alone also takes other cases, escapes, doubled slashes and
		// dot segments, sent on as they came, and an app may answer those
		// with its pages: the request-target must be the path exactly.
		w("\t# Its health check answers without a login, for Uptime Kuma: that path\n")
		w("\t# exactly, as sent (any other spelling, or a query, needs the login).\n")
		w("\t@health {\n")
		w("\t\tpath %s\n", a.Health.Path)
		w("\t\texpression `{http.request.orig_uri} == '%s'`\n", a.Health.Path)
		w("\t}\n")
		w("\thandle @health {\n")
		strip()
		w("\t\treverse_proxy %s\n", upstream)
		w("\t}\n")
	}
	w("\t# Everything else needs the Tinyauth login first. Tinyauth sees its\n")
	w("\t# cookies; the app gets the request without them.\n")
	w("\thandle {\n")
	w("\t\tforward_auth %s {\n", TinyauthAddr)
	w("\t\t\turi /api/auth/caddy\n")
	w("\t\t}\n")
	strip()
	w("\t\treverse_proxy %s\n", upstream)
	w("\t}\n")
	w("}\n")
	return b.String()
}

func environment(a catalog.App, st stack.Stack) []catalog.EnvVar {
	var env []catalog.EnvVar
	if a.LinuxServer {
		env = append(env,
			catalog.EnvVar{Name: "PUID", Value: st.PUID},
			catalog.EnvVar{Name: "PGID", Value: st.PGID},
			catalog.EnvVar{Name: "TZ", Value: st.TZ},
			catalog.EnvVar{Name: "UMASK", Value: "002"}, // as the stack's apps: the media group can manage their files
		)
	}
	return append(env, a.Env...)
}

func hostPath(a catalog.App, v catalog.Volume, st stack.Stack) string {
	switch v.Kind {
	case "appdata":
		return AppDataDir(a, st)
	case "data":
		return st.DataRoot
	case "media":
		return path.Join(st.DataRoot, "media")
	}
	panic("unknown volume kind " + v.Kind) // catalog.App.Check refuses it
}

// q double-quotes a string for YAML. Catalog values carry no quotes,
// backslashes or $ (Check), and settings are plain names (Validate); the
// escaping here is a second line, not the first.
func q(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`)
	return `"` + r.Replace(s) + `"`
}
