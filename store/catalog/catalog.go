// Package catalog is the Store's list of apps it can install. It is built into
// the engine: nothing reaching the engine (the Store page, the stack command)
// can add an app, an image, a path or a compose file. A request names an app
// by its ID and passes Settings, which Validate checks.
package catalog

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
)

// App is one installable app.
type App struct {
	ID      string // container name, compose project, folder names and default subdomain
	Name    string // shown on the dashboard tile and in the Store
	Summary string // one sentence for the Store and the tile
	Icon    string // Homepage icon (a dashboard-icons name or mdi-*)
	Image   string // the image the compose file runs; the catalog's choice only

	Port     int // the app's port inside its container
	HostPort int // its port on 127.0.0.1, where Caddy reaches it

	Group string // default dashboard group (one of Groups)

	// StackNetwork joins the stack's network (mediastack_default), so the app
	// can reach sonarr, radarr and the rest by name and Homepage can reach it.
	StackNetwork bool
	// LinuxServer apps get PUID, PGID and TZ from the stack's .env, and
	// UMASK 002 as the stack's own apps have.
	LinuxServer bool

	Volumes []Volume
	Env     []EnvVar // literal settings, never secrets

	Health Health
	Widget *Widget // the tile's numbers; nil for none

	// Login says what protects the app without Tinyauth in front: "none"
	// (anyone who reaches it gets everything) or "own" (its own login).
	// Every Store app is behind Tinyauth either way (v1).
	Login string

	// ProxyNet joins the network of a Docker proxy the stack runs for this
	// app alone, at the one address that proxy answers; nil for none.
	ProxyNet *ProxyNet

	Notes []string // shown in the review, plain sentences
	Risks []string // shown in the review as things this app can reach
}

// Volume is one mount. Kind picks the host side, so no host path ever comes
// from a request: "appdata" is APPDATA/<id>, "data" is DATA_ROOT (downloads
// and library, the paths Sonarr and Radarr use), "media" is DATA_ROOT/media.
type Volume struct {
	Kind     string
	Target   string // path inside the container
	ReadOnly bool
}

// EnvVar is one literal environment setting.
type EnvVar struct {
	Name, Value string
}

// Health is how the engine knows the app is up after it starts, and what
// Uptime Kuma checks from outside. Path is answered with a 200 by the app
// without a login; Public lets it through Caddy without Tinyauth (only that
// exact path), so the outside check sees the app itself rather than
// Tinyauth's login page.
type Health struct {
	Path   string
	Public bool
}

// Widget is the Homepage widget for the tile.
type Widget struct {
	Type string // Homepage widget type
	// Key is where the app keeps its API key, read once it has started; nil
	// when the widget needs none.
	Key *KeySource
}

// KeySource names a key the app writes into its own settings: a file under
// its appdata folder, and a top-level YAML section and field in it.
type KeySource struct {
	File    string // relative to APPDATA/<id>
	Section string // top-level YAML key, e.g. "auth"
	Field   string // key inside that section, e.g. "apikey"
}

// Groups are the dashboard's Apps groups (install-dashboard.sh's layout) a
// Store app may join.
var Groups = []string{"Watch", "Find and add", "Download", "Run the server"}

// Reserved subdomains: addresses the stack, the monitoring server and the
// Store use, and a few no app should take.
var Reserved = []string{
	"api", "auth", "beszel", "dash", "emby", "kuma", "mail", "ntfy", "plex",
	"requests", "store", "vpn", "www",
}

var (
	idRE        = regexp.MustCompile(`^[a-z][a-z0-9-]{1,30}$`)
	subdomainRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$`)
	envNameRE   = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
	imageRE     = regexp.MustCompile(`^[a-z0-9][a-z0-9./_-]*(:[A-Za-z0-9._-]+)?$`)
	iconRE      = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`)
	widgetRE    = regexp.MustCompile(`^[a-z][a-z0-9]*$`)
	keyNameRE   = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

// Apps is the catalog, in the order the Store lists it.
var Apps = []App{bazarr, dozzle}

// Get finds an app by ID.
func Get(id string) (App, bool) {
	for _, a := range Apps {
		if a.ID == id {
			return a, true
		}
	}
	return App{}, false
}

// IDs lists the catalog's app IDs, sorted.
func IDs() []string {
	ids := make([]string, 0, len(Apps))
	for _, a := range Apps {
		ids = append(ids, a.ID)
	}
	sort.Strings(ids)
	return ids
}

// Check reports what is wrong with a catalog entry. Every entry in Apps must
// pass (a test holds them to it), so an error here is a mistake in the code.
func (a App) Check() error {
	var bad []string
	if !idRE.MatchString(a.ID) {
		bad = append(bad, "id must be lowercase letters, digits and dashes (2-31)")
	}
	if strings.TrimSpace(a.Name) == "" || strings.ContainsAny(a.Name, "\n\r\"\\`$") {
		bad = append(bad, "name must be set, on one line, with no quotes, backslashes or $")
	}
	if strings.ContainsAny(a.Summary, "\n\r\"\\`$") {
		bad = append(bad, "summary must be one line with no quotes, backslashes or $")
	}
	if !iconRE.MatchString(a.Icon) {
		bad = append(bad, "icon must be a plain icon name")
	}
	if !imageRE.MatchString(a.Image) {
		bad = append(bad, "image must be a plain image reference")
	}
	if a.Port < 1 || a.Port > 65535 {
		bad = append(bad, "port out of range")
	}
	if a.HostPort < 1024 || a.HostPort > 65535 {
		bad = append(bad, "host port must be 1024-65535")
	}
	if !contains(Groups, a.Group) {
		bad = append(bad, "group must be one of the dashboard's groups")
	}
	if !subdomainRE.MatchString(a.ID) || contains(Reserved, a.ID) {
		bad = append(bad, "id must work as the default subdomain")
	}
	bad = append(bad, a.proxyNetProblems()...)
	targets := map[string]bool{}
	for _, v := range a.Volumes {
		switch v.Kind {
		case "appdata", "data", "media":
		default:
			bad = append(bad, fmt.Sprintf("volume kind %q unknown", v.Kind))
		}
		if !path.IsAbs(v.Target) || path.Clean(v.Target) != v.Target || strings.ContainsAny(v.Target, " :\n\"$") || v.Target == "/" {
			bad = append(bad, fmt.Sprintf("volume target %q must be a clean absolute path", v.Target))
		}
		if targets[v.Target] {
			bad = append(bad, fmt.Sprintf("volume target %q twice", v.Target))
		}
		targets[v.Target] = true
	}
	names := map[string]bool{}
	for _, e := range a.Env {
		if !envNameRE.MatchString(e.Name) {
			bad = append(bad, fmt.Sprintf("env name %q", e.Name))
		}
		if strings.ContainsAny(e.Value, "\n\r\"\\$`") {
			bad = append(bad, fmt.Sprintf("env %s: value must be one line with no quotes, backslashes or $", e.Name))
		}
		if names[e.Name] || (a.LinuxServer && (e.Name == "PUID" || e.Name == "PGID" || e.Name == "TZ" || e.Name == "UMASK")) {
			bad = append(bad, fmt.Sprintf("env %s set twice", e.Name))
		}
		names[e.Name] = true
	}
	if !strings.HasPrefix(a.Health.Path, "/") || strings.ContainsAny(a.Health.Path, " \n\"{}*") || path.Clean(a.Health.Path) != a.Health.Path {
		bad = append(bad, "health path must be a clean absolute path")
	}
	if w := a.Widget; w != nil {
		if !a.StackNetwork {
			bad = append(bad, "a widget needs the stack network (Homepage reaches it by name)")
		}
		if !widgetRE.MatchString(w.Type) {
			bad = append(bad, "widget type must be a plain name")
		}
		if w.Key == nil {
			bad = append(bad, "a widget needs its key's source (keyless widgets aren't supported yet)")
		}
		if k := w.Key; k != nil {
			if k.File == "" || path.IsAbs(k.File) || path.Clean(k.File) != k.File || strings.HasPrefix(k.File, "..") {
				bad = append(bad, "widget key file must be a clean relative path")
			}
			if !keyNameRE.MatchString(k.Section) || !keyNameRE.MatchString(k.Field) {
				bad = append(bad, "widget key section and field must be plain names")
			}
		}
	}
	switch a.Login {
	case "none", "own":
	default:
		bad = append(bad, `login must be "none" or "own"`)
	}
	for _, s := range append(append([]string{}, a.Notes...), a.Risks...) {
		if strings.ContainsAny(s, "\n\r") {
			bad = append(bad, "notes and risks are one line each")
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("catalog %s: %s", a.ID, strings.Join(bad, "; "))
	}
	return nil
}

// Settings are what a request may choose for an install.
type Settings struct {
	Subdomain string `json:"subdomain"` // the app's address is <subdomain>.<DOMAIN>
	Group     string `json:"group"`     // dashboard group
	Kuma      bool   `json:"kuma"`      // add an Uptime Kuma check
}

// Defaults are an app's settings when a request chooses nothing.
func (a App) Defaults() Settings {
	return Settings{Subdomain: a.ID, Group: a.Group, Kuma: true}
}

// Validate checks settings on their own (whether the address is free on this
// server is the engine's check).
func (s Settings) Validate() error {
	switch {
	case !subdomainRE.MatchString(s.Subdomain):
		return fmt.Errorf("the address must be lowercase letters, digits and dashes, up to 32 characters, not starting or ending with a dash")
	case contains(Reserved, s.Subdomain):
		return fmt.Errorf("%s is kept for the server's own pages", s.Subdomain)
	case !contains(Groups, s.Group):
		return fmt.Errorf("the dashboard group must be one of: %s", strings.Join(Groups, ", "))
	}
	return nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
