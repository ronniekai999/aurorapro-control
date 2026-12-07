// Package render turns a catalog app, its settings and the stack's layout into
// the files an install writes: the app's compose file and its Caddy route.
// Every value that reaches a file is either the catalog's own (checked by
// catalog.App.Check), a draft's as the engine built it (catalog.CheckDraft,
// then App.Check), or a setting checked by Settings.Validate, and every
// string goes into YAML double-quoted.
package render

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // the stack's zone is compared without the system's tz database

	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/stack"
)

// TileKeyVar is the variable in the app's own .env that holds its tile's API
// key. The compose file names it; the value never appears in a file the
// Store shows.
const TileKeyVar = catalog.TileKeyVar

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
	return ComposeParts(a, s, st, Parts{Tile: tile})
}

// Parts are the parts of an app's compose file that come and go.
type Parts struct {
	// Tile adds the widget's labels (its key read from the app's .env).
	Tile bool
	// First adds the first admin's password (catalog FirstLogin), for the
	// app's first start only: FILE__<its variable> and its file's mount.
	// The engine starts the app again without it once it has made its
	// database (and its admin account) with it.
	First bool
}

// SecretsDir is where an app's secret files are mounted in its container,
// read-only, one file a value.
const SecretsDir = "/run/store-secrets"

// KeyFile and PasswordFile are the files, in the app's own secrets folder
// (apps/<id>/secrets/, root's: the folder 0700, each file 0600, one value
// with no line break), that hold its generated key (catalog KeyVar) and its
// first admin's password (catalog FirstLogin). Each is mounted read-only at
// SecretsDir/<file>, and the container's FILE__<variable> names it:
// LinuxServer's init (init-envfile, as root, before the app's own init and
// services) reads it into the variable. docker inspect shows the path, never
// the value.
const (
	KeyFile      = "app_key"
	PasswordFile = "admin_password"
)

// SecretsFolder is the app's secrets folder on the host.
func SecretsFolder(a catalog.App, st stack.Stack) string {
	return path.Join(st.Dir, "apps", a.ID, "secrets")
}

// ComposeParts renders the app's compose file with the parts p names.
func ComposeParts(a catalog.App, s catalog.Settings, st stack.Stack, p Parts) string {
	tile := p.Tile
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
	if a.ShmMiB != 0 {
		// The container's /dev/shm, in MiB ("m" is compose's binary unit).
		// None for an app that doesn't ask, so its file is as it was.
		w("    shm_size: %s\n", q(strconv.Itoa(a.ShmMiB)+"m"))
	}
	env := environment(a, s, st, p)
	if len(env) > 0 {
		w("    environment:\n")
		for _, e := range env {
			w("      %s: %s\n", e.Name, q(e.Value))
		}
	}
	secrets := secretFiles(a, p)
	if len(a.Volumes) > 0 || len(secrets) > 0 {
		w("    volumes:\n")
		for _, v := range a.Volumes {
			mode := ""
			if v.ReadOnly {
				mode = ":ro"
			}
			w("      - %s\n", q(hostPath(a, v, st)+":"+v.Target+mode))
		}
		// A secret file is mounted in the long form with create_host_path off:
		// in the short form, a file that went missing would come back as an
		// empty folder Docker makes in its place, and the app would start
		// without its secret. This way the container doesn't start at all.
		for _, f := range secrets {
			w("      - type: bind\n")
			w("        source: %s\n", q(path.Join(SecretsFolder(a, st), f)))
			w("        target: %s\n", q(path.Join(SecretsDir, f)))
			w("        read_only: true\n")
			w("        bind:\n")
			w("          create_host_path: false\n")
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
		if a.Widget.Version != "" {
			l = append(l, [2]string{"homepage.widget.version", a.Widget.Version})
		}
		// Compose fills this in from the app's own .env (0600).
		l = append(l, [2]string{"homepage.widget.key", "${" + TileKeyVar + "}"})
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
// Tinyauth in front of everything but the public health path. A draft's
// (Proposed set) first refuses a request from another origin (desktop
// drafts, step 1.2): every page of the domain carries Tinyauth's cookie, so
// without it another app's page could open a draft's websocket or post to
// it as Ronnie. It also tells browsers that only the app's own pages may
// frame it, unless the app says otherwise (desktop drafts, step 3.1): a
// frame's navigation carries no Origin, so the check can't refuse one. A
// catalog app's route is as before.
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
	if a.Proposed != nil {
		otherOrigin(w, s.Subdomain)
		ownFrames(w)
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

// otherOrigin writes a draft's origin check, first in its site: an Origin
// that isn't exactly the app's own is refused, whatever the method, and so
// is "null" but on a POST the browser doesn't mark as from another site (a
// no-referrer page's own form posts say "null", marked same-origin; a
// websocket handshake is a GET, or a CONNECT, so a null one never passes).
// Caddy runs a handle with a matcher before the catch-all one. A request
// with no Origin at all (a link, an image, a script, or another page of the
// domain framing the app) isn't refused here.
func otherOrigin(w func(string, ...any), subdomain string) {
	w("\t# Only this app's own pages may call it: another page of the domain\n")
	w("\t# carries Tinyauth's cookie too (a desktop's websocket, say). A page's\n")
	w("\t# own form posts may say \"null\" (a no-referrer page's), so a null POST\n")
	w("\t# passes unless the browser marks it as from another site; a null\n")
	w("\t# websocket handshake never does.\n")
	w("\t@other_origin {\n")
	w("\t\theader Origin *\n")
	w("\t\tnot header Origin https://%s.{$DOMAIN}\n", subdomain)
	w("\t\tnot {\n")
	w("\t\t\theader Origin null\n")
	w("\t\t\tmethod POST\n")
	w("\t\t\tnot header Sec-Fetch-Site same-site\n")
	w("\t\t\tnot header Sec-Fetch-Site cross-site\n")
	w("\t\t}\n")
	w("\t}\n")
	w("\thandle @other_origin {\n")
	w("\t\trespond 403\n")
	w("\t}\n")
}

// ownFrames writes a draft's frame rule: X-Frame-Options SAMEORIGIN on
// every answer that doesn't set its own, Caddy's own error answers aside
// (they have no body) ("?" leaves an app's own rule, and
// a Content-Security-Policy frame-ancestors the app sends wins in browsers
// that read both). Another page of the domain shows Tinyauth's cookie
// through a frame, which the origin check can't see (no Origin), so without
// it that page could frame a desktop and trick a click.
func ownFrames(w func(string, ...any)) {
	w("\t# Only this app's own pages may show it in a frame (a frame carries no\n")
	w("\t# Origin), unless the app sends a rule of its own.\n")
	w("\theader ?X-Frame-Options SAMEORIGIN\n")
}

// environment is the container's environment, in order: the stack's own
// (LinuxServer apps), the catalog's literals, the app's address, its
// schedule, then its secrets' files (FILE__<variable>: a path, never a
// value).
func environment(a catalog.App, s catalog.Settings, st stack.Stack, p Parts) []catalog.EnvVar {
	var env []catalog.EnvVar
	tz, zone := ScheduleZone(a, st)
	if a.LinuxServer {
		env = append(env,
			catalog.EnvVar{Name: "PUID", Value: st.PUID},
			catalog.EnvVar{Name: "PGID", Value: st.PGID},
			catalog.EnvVar{Name: "TZ", Value: tz},
			catalog.EnvVar{Name: "UMASK", Value: "002"}, // as the stack's apps: the media group can manage their files
		)
	}
	env = append(env, a.Env...)
	if a.AddressVar != "" {
		env = append(env, catalog.EnvVar{Name: a.AddressVar, Value: "https://" + Host(s, st)})
	}
	if sc := a.Schedule; sc != nil {
		env = append(env, catalog.EnvVar{Name: sc.Var, Value: sc.Cron}, catalog.EnvVar{Name: sc.ZoneVar, Value: zone})
	}
	if a.KeyVar != "" {
		env = append(env, catalog.EnvVar{Name: "FILE__" + a.KeyVar, Value: path.Join(SecretsDir, KeyFile)})
	}
	if mountsPassword(a, p) {
		env = append(env, catalog.EnvVar{Name: "FILE__" + a.FirstLogin.PasswordVar, Value: path.Join(SecretsDir, PasswordFile)})
	}
	return env
}

// mountsPassword says whether the compose file, with parts p, hands the app
// its first admin's password file: for its first start, when it makes the
// account from a variable. A users-file login (catalog Users) never does:
// the engine writes the account's file itself.
func mountsPassword(a catalog.App, p Parts) bool {
	return a.FirstLogin != nil && !a.FirstLogin.Users && p.First
}

// bcryptHashRE is a bcrypt hash as Go's bcrypt writes it: version, cost,
// 22 characters of salt and 31 of hash, 60 in all.
var bcryptHashRE = regexp.MustCompile(`^\$2[aby]\$(0[4-9]|[12][0-9]|3[01])\$[./A-Za-z0-9]{53}$`)

// UsersFile is the login file the engine writes, before the app's first
// start, for a users-file login (catalog FirstLogin.Users: Dozzle's
// /data/users.yml): one user, its display name, and hash, the password's
// bcrypt hash, in the form Dozzle reads (and its own "dozzle generate"
// writes). The hash is the only secret in it; the file is root's 0600.
func UsersFile(a catalog.App, hash string) (string, error) {
	fl := a.FirstLogin
	if fl == nil || !fl.Users || fl.User == "" {
		return "", fmt.Errorf("%s has no users-file login", a.ID)
	}
	if !bcryptHashRE.MatchString(hash) {
		return "", fmt.Errorf("that isn't a bcrypt hash")
	}
	name := strings.ToUpper(fl.User[:1]) + fl.User[1:]
	return "# " + a.Name + "'s login, written by the Store (aurora-store) at install; kept when it's removed.\n" +
		"users:\n" +
		"  " + fl.User + ":\n" +
		"    name: " + name + "\n" +
		"    password: " + hash + "\n", nil
}

// secretFiles are the secret files the compose file mounts, with parts p.
func secretFiles(a catalog.App, p Parts) []string {
	var out []string
	if a.KeyVar != "" {
		out = append(out, KeyFile)
	}
	if mountsPassword(a, p) {
		out = append(out, PasswordFile)
	}
	return out
}

// ScheduleZone is the container's time zone (TZ) and the zone its schedule
// is read in, for an app with a Schedule (the stack's zone, twice, for one
// without). The decision (Ronnie, Nov 29): the job runs at its time in the
// schedule's own zone (Indianapolis). When the stack's zone (STACK_TZ) is
// that zone, or one whose clock reads the same there at every hour (America/
// New_York, say), both are the stack's: the cron is written for it as it is.
// Otherwise both are the schedule's zone: the container's TZ alone wouldn't
// move the job, since the app reads its cron in the zone variable (Speedtest
// Tracker: DISPLAY_TIMEZONE), so in that case it shows its times in the
// schedule's zone too.
func ScheduleZone(a catalog.App, st stack.Stack) (tz, zone string) {
	if a.Schedule == nil || SameClock(st.TZ, a.Schedule.Zone) {
		return st.TZ, st.TZ
	}
	return a.Schedule.Zone, a.Schedule.Zone
}

// sameClockFrom and sameClockTo are the hours SameClock compares: ten years
// from 2026, every hour, both ways round each change of the clocks.
var (
	sameClockFrom = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	sameClockTo   = time.Date(2036, 1, 1, 0, 0, 0, 0, time.UTC)
)

// SameClock says whether two zones' clocks read the same at every hour from
// 2026 to 2036: the same zone, or another that keeps the same offset all year
// (America/Indiana/Indianapolis and America/New_York, but not America/
// Chicago, nor UTC, nor a zone whose clocks change on other days). A name
// that isn't a zone matches nothing.
func SameClock(x, y string) bool {
	if x == y {
		return x != ""
	}
	if x == "" || y == "" || x == "Local" || y == "Local" {
		return false
	}
	lx, err := time.LoadLocation(x)
	if err != nil {
		return false
	}
	ly, err := time.LoadLocation(y)
	if err != nil {
		return false
	}
	for t := sameClockFrom; t.Before(sameClockTo); t = t.Add(time.Hour) {
		_, ox := t.In(lx).Zone()
		_, oy := t.In(ly).Zone()
		if ox != oy {
			return false
		}
	}
	return true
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
