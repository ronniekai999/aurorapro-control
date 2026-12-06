// Package catalog is the Store's list of apps it can install. It is built into
// the engine: nothing reaching the engine (the Store page, the stack command)
// can add an image, a path or a compose file. A request names an app by its
// ID and passes Settings, which Validate checks. The one way an app is added
// is a draft (draft.go): a proposer names one of LinuxServer's images, and
// the engine's own code builds the App from it, within the rules CheckDraft
// holds it to.
package catalog

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
	_ "time/tzdata" // a schedule's zone is checked without the system's tz database
	"unicode"
	"unicode/utf8"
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
	// StackNetworkFor says why it joins, in its review ("": to reach the
	// apps it works with).
	StackNetworkFor string
	// LinuxServer apps get PUID, PGID and TZ from the stack's .env, and
	// UMASK 002 as the stack's own apps have.
	LinuxServer bool

	Volumes []Volume
	Env     []EnvVar // literal settings, never secrets

	// AddressVar, when set, is given the app's own address
	// (https://<subdomain>.<domain>), for its links.
	AddressVar string
	// Schedule is a job the app runs on its own clock; nil for none.
	Schedule *Schedule
	// KeyVar, when set, is a key the engine writes at the app's first
	// install, "base64:" and 32 random bytes (the form of Laravel's
	// APP_KEY), and never changes after: the app's stored data needs it. It
	// lives in the app's secrets folder (render.KeyFile), mounted read-only
	// into the container, which LinuxServer's FILE__ variables read (so a
	// LinuxServer image only); its value is never shown, logged, journaled
	// in an op's record or log, or put in the container's settings.
	KeyVar string
	// FirstLogin is set for an app that makes its first admin account from
	// its settings when it first makes its database. Its password is typed
	// at install (the Store page asks for it) and written into the app's
	// secrets folder (render.PasswordFile), mounted for its first start
	// only; nil for an app that has none.
	FirstLogin *FirstLogin

	Health Health
	Widget *Widget // the tile's numbers; nil for none

	// Login says what protects the app without Tinyauth in front: "none"
	// (anyone who reaches it gets everything) or "own" (its own login).
	// Every Store app is behind Tinyauth either way (v1).
	Login string

	// ProxyNet joins the network of a Docker proxy the stack runs for this
	// app alone, at the one address that proxy answers; nil for none.
	ProxyNet *ProxyNet

	// Desktop says the app is one of LinuxServer's desktop apps (Selkies): a
	// whole desktop shown in a web page, with no login of its own. Only a
	// draft's App has it (catalog.Draft's Desktop, its proposer's word).
	Desktop bool
	// ShmMiB is the container's shared memory in MiB (/dev/shm, compose's
	// shm_size): 0 for Docker's default (64 MiB), otherwise MinShmMiB to
	// MaxShmMiB.
	ShmMiB int

	// Proposed is, for a draft's App, what its proposer wrote and who that
	// was, which the review sets apart from the Store's own words (Notes and
	// Risks hold none of it); nil for a hand-made entry.
	Proposed *Proposed

	Notes []string // shown in the review, plain sentences: the Store's own
	Risks []string // shown in the review as things this app can reach
}

// Shared memory's bounds, in MiB: Docker's default (less would shrink it),
// and 2 GB (Ronnie, Dec 5).
const (
	MinShmMiB = 64
	MaxShmMiB = 2048
)

// Proposed is a draft's proposer's words, as the draft holds them (each
// checked by CheckDraft), and who proposed it, as the engine recorded it.
type Proposed struct {
	By       string   `json:"by"`    // ProposerLumi or ProposerRoot
	Label    string   `json:"label"` // ProposerLabel(By): what the review calls the proposer's words
	Summary  string   `json:"summary"`
	Category string   `json:"category"`
	Version  string   `json:"version"`
	Built    string   `json:"built"`
	LeftOut  []string `json:"left_out,omitempty"`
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

// Schedule is a job the app runs on its own clock, at a time of day where
// Ronnie is. The app reads Cron in the zone ZoneVar names; render sets that
// zone (and the container's TZ) so Cron means its time in Zone (see
// render.ScheduleZone).
type Schedule struct {
	Var     string // the variable that holds the cron expression
	Cron    string // five fields, in Zone's clock
	Zone    string // whose clock Cron is in (an IANA zone name)
	ZoneVar string // the variable the app reads the cron's zone from (it shows its times in it too)
	Says    string // the schedule in words, for the review: "once a day at 4:30 AM"
}

// FirstLogin is an app's first admin account, made from its settings when
// it first makes its database (later starts ignore them).
type FirstLogin struct {
	PasswordVar string // the variable it reads the password from (through FILE__<it>, never a value in the compose file)
	User        string // the login name it makes (set by Env), shown on the done screen
	// Database is the file, under APPDATA/<id>, that the app makes with the
	// account. A settings folder without it (a new one, or one a first
	// install left before the app had made it) gets its password typed; one
	// with it gets no password asked only while the journal shows the app
	// confirmed its admin there (engine firstAdminMade). A users file is the
	// engine's own: there, the file is the account.
	Database string
	// Users says the engine writes Database itself, before the app's first
	// start, instead of the app making the account from PasswordVar (which
	// is then empty): Dozzle's users file, one user (User) with the
	// password's bcrypt hash (render.UsersFile). The app's container runs
	// as root, so the file is root's alone (0600) and so is the settings
	// folder the engine makes for it (0700). bcrypt reads at most BcryptMax
	// bytes of a password, so that's its longest (CheckPassword).
	Users bool
	// Made is a command the engine runs in the app's container (docker exec,
	// an argument list, no shell) once its first start with the password
	// answers its health check: it exits 0 only when the app has made its
	// first admin (for a Laravel app, no migration still to run). A health
	// check alone doesn't show it: LinuxServer's start-up step starts the
	// web server even when a migration failed. Until it exits 0 the install
	// isn't done, and the app is never started without the password, which
	// would make the admin with the app's default one. Required for an app
	// that reads the password from PasswordVar; none for a users file.
	Made []string
}

// BcryptMax is the longest password a bcrypt hash takes, in bytes.
const BcryptMax = 72

// CheckPassword says what's wrong with the password typed at install for
// this login, in words for the Store page (never quoting it): as
// CheckAdminPassword for an app that reads it from its settings; 12 to 128
// characters, none of them control characters, and at most BcryptMax bytes,
// for a users file.
func (fl FirstLogin) CheckPassword(p string) error {
	if !fl.Users {
		return CheckAdminPassword(p)
	}
	if err := checkPasswordText(p); err != nil {
		return err
	}
	if len(p) > BcryptMax {
		return fmt.Errorf("the password must be at most %d bytes, as its login file keeps it (a bcrypt hash): %d letters, digits and symbols on a US keyboard, fewer with accented letters, emoji or other non-English characters", BcryptMax, BcryptMax)
	}
	return nil
}

// MaxChars is the most characters a password for this login may have: the
// Store page's hint and field length (CheckPassword has the last word).
func (fl FirstLogin) MaxChars() int {
	if fl.Users {
		return BcryptMax
	}
	return MaxPassword
}

// Health is how the engine knows the app is up after it starts, and what
// Uptime Kuma checks from outside. Path is answered with a 200 by the app
// without a login; Public lets it through Caddy without Tinyauth (only that
// exact path), so the outside check sees the app itself rather than
// Tinyauth's login page.
type Health struct {
	Path   string
	Public bool
	// FrontPage is a draft's check, which knows no health path: Path ("/")
	// answering 2xx, 3xx, 401 or 403 is to count as up, as an app that sends
	// its front page to its login does. A 400 (plain HTTP to an HTTPS-only
	// port), a 404 (something else listening) or a 5xx is not. The engine's
	// probe honours it from Store drafts step 1.4; until then it wants 200,
	// as for hand-made entries, which name a path that answers 200.
	FrontPage bool
}

// Widget is the Homepage widget for the tile. Its key comes from one place:
// the app's own settings (Key), read once it has started, or a key made in
// the app and typed into the Store page (Typed).
type Widget struct {
	Type    string // Homepage widget type
	Version string // homepage.widget.version, for a widget that needs one ("" for none)
	// Key is where the app keeps its API key, read once it has started.
	Key *KeySource
	// Typed is a key made in the app's own pages and typed into the Store
	// page's "Tile key" form, which the engine saves with an op of its own.
	// Until then the tile shows no numbers.
	Typed *TypedKey
}

// TypedKey is a tile key made in the app and typed into the Store page.
type TypedKey struct {
	// Where says where to make it, for the Store page: what to press, and
	// what the key must be allowed to do.
	Where string
	// Check is a path the key must open: GET http://127.0.0.1:<host port>
	// <Check> with "Authorization: Bearer <key>" answers 200. The engine
	// checks it before the key is saved and after the app restarts with it.
	Check string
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
	cronRE      = regexp.MustCompile(`^[0-9*/,-]+( [0-9*/,-]+){4}$`)
	versionRE   = regexp.MustCompile(`^[0-9]{1,3}$`)
	userRE      = regexp.MustCompile(`^[A-Za-z0-9._@+-]{1,64}$`)
	usersUserRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	usersFileRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}\.ya?ml$`)
	madeArgRE   = regexp.MustCompile(`^[A-Za-z0-9._:/=@+-]{1,128}$`)
	tileKeyRE   = regexp.MustCompile(`^[A-Za-z0-9|._~+/=-]{16,256}$`)
)

// Apps is the catalog, in the order the Store lists it.
var Apps = []App{bazarr, speedtestTracker, dozzle}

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
// pass (a test holds them to it), so an error there is a mistake in the
// code; a draft's App is checked here too (CheckDraft), and its errors are
// the proposer's.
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
	if strings.Contains(a.Name, "{{") || strings.Contains(a.Summary, "{{") {
		bad = append(bad, "name and summary can't hold {{: Homepage reads it in a label as one of its own settings")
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
	if contains(Taken, a.ID) {
		// Its container, its settings folder or its update-list entry
		// (aurora-store/candidate:<id>) would be another's.
		bad = append(bad, "id is the name of something the server already runs")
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
		if v.Target == "/run/store-secrets" || strings.HasPrefix(v.Target, "/run/store-secrets/") {
			bad = append(bad, fmt.Sprintf("volume target %q is where the Store mounts its secret files", v.Target))
		}
		if targets[v.Target] {
			bad = append(bad, fmt.Sprintf("volume target %q twice", v.Target))
		}
		targets[v.Target] = true
	}
	names := map[string]bool{}
	if a.LinuxServer {
		for _, n := range []string{"PUID", "PGID", "TZ", "UMASK"} {
			names[n] = true
		}
	}
	name := func(n, what string) {
		if !envNameRE.MatchString(n) {
			bad = append(bad, fmt.Sprintf("%s name %q", what, n))
		}
		if names[n] || n == TileKeyVar {
			bad = append(bad, fmt.Sprintf("env %s set twice", n))
		}
		names[n] = true
	}
	for _, e := range a.Env {
		name(e.Name, "env")
		if strings.ContainsAny(e.Value, "\n\r\"\\$`") {
			bad = append(bad, fmt.Sprintf("env %s: value must be one line with no quotes, backslashes or $", e.Name))
		}
	}
	if a.AddressVar != "" {
		name(a.AddressVar, "address variable")
	}
	if sc := a.Schedule; sc != nil {
		name(sc.Var, "schedule variable")
		name(sc.ZoneVar, "schedule zone variable")
		if !cronRE.MatchString(sc.Cron) {
			bad = append(bad, "schedule cron must be five plain fields")
		}
		if _, err := time.LoadLocation(sc.Zone); err != nil || sc.Zone == "" || sc.Zone == "Local" {
			bad = append(bad, "schedule zone must be a time zone name")
		}
		if strings.TrimSpace(sc.Says) == "" || strings.ContainsAny(sc.Says, "\n\r") {
			bad = append(bad, "schedule must say itself in words, on one line")
		}
	}
	if a.KeyVar != "" {
		name(a.KeyVar, "key variable")
		name("FILE__"+a.KeyVar, "key file variable")
	}
	if (a.KeyVar != "" || (a.FirstLogin != nil && !a.FirstLogin.Users)) && !a.LinuxServer {
		bad = append(bad, "a generated key or a typed password reaches the container through LinuxServer's FILE__ variables: a LinuxServer image only")
	}
	if fl := a.FirstLogin; fl != nil {
		if !hasVolume(a, "appdata") {
			bad = append(bad, "a first login needs the app's settings folder (its database is there)")
		}
		if fl.Users {
			// The engine writes the users file itself: no variable, a plain
			// file name in the settings folder (root's, 0700), and a user
			// name that's a plain YAML key.
			if fl.PasswordVar != "" {
				bad = append(bad, "a users-file login takes no password variable")
			}
			if !usersFileRE.MatchString(fl.Database) {
				bad = append(bad, "a users-file login's file must be a plain file name in the settings folder")
			}
			if !usersUserRE.MatchString(fl.User) {
				bad = append(bad, "a users-file login's user must be a plain lowercase name")
			}
			if a.LinuxServer {
				bad = append(bad, "a users-file login is for an app whose container runs as root (its file and folder are root's): not a LinuxServer image")
			}
			if len(fl.Made) > 0 {
				bad = append(bad, "a users-file login's account is the engine's own file: it takes no check that the app made it")
			}
		} else {
			if len(fl.Made) == 0 || !path.IsAbs(fl.Made[0]) {
				bad = append(bad, "first login needs a check the app has made it, run in its container (Made), starting with a program's absolute path")
			}
			for _, arg := range fl.Made {
				if !madeArgRE.MatchString(arg) {
					bad = append(bad, fmt.Sprintf("first login's check has an argument that isn't plain text: %q", arg))
				}
			}
			name(fl.PasswordVar, "first login's password variable")
			name("FILE__"+fl.PasswordVar, "first login's password file variable")
			if !userRE.MatchString(fl.User) {
				bad = append(bad, "first login's user must be a plain login name")
			}
			if fl.Database == "" || path.IsAbs(fl.Database) || path.Clean(fl.Database) != fl.Database || strings.HasPrefix(fl.Database, "..") {
				bad = append(bad, "first login's database must be a clean relative path")
			}
		}
	}
	if a.ShmMiB != 0 && (a.ShmMiB < MinShmMiB || a.ShmMiB > MaxShmMiB) {
		bad = append(bad, fmt.Sprintf("shared memory is 0 (Docker's default), or %d to %d MiB", MinShmMiB, MaxShmMiB))
	}
	if !strings.HasPrefix(a.Health.Path, "/") || strings.ContainsAny(a.Health.Path, " \n\"{}*") || path.Clean(a.Health.Path) != a.Health.Path {
		bad = append(bad, "health path must be a clean absolute path")
	}
	if a.Health.FrontPage && (a.Health.Path != "/" || a.Health.Public) {
		bad = append(bad, "a front-page check is of / and never public")
	}
	if w := a.Widget; w != nil {
		if !a.StackNetwork {
			bad = append(bad, "a widget needs the stack network (Homepage reaches it by name)")
		}
		if !widgetRE.MatchString(w.Type) {
			bad = append(bad, "widget type must be a plain name")
		}
		if w.Version != "" && !versionRE.MatchString(w.Version) {
			bad = append(bad, "widget version must be a number")
		}
		if (w.Key == nil) == (w.Typed == nil) {
			bad = append(bad, "a widget needs exactly one source for its key: the app's settings or a key typed on the Store page (keyless widgets aren't supported yet)")
		}
		if k := w.Typed; k != nil {
			if strings.TrimSpace(k.Where) == "" || strings.ContainsAny(k.Where, "\n\r") {
				bad = append(bad, "a typed key says where to make it, on one line")
			}
			if !strings.HasPrefix(k.Check, "/") || strings.ContainsAny(k.Check, " \n\"{}*?#") || path.Clean(k.Check) != k.Check {
				bad = append(bad, "a typed key's check must be a clean absolute path")
			}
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
	for _, s := range append(append([]string{a.StackNetworkFor}, a.Notes...), a.Risks...) {
		if strings.ContainsAny(s, "\n\r") {
			bad = append(bad, "notes and risks are one line each")
		}
	}
	if a.StackNetworkFor != "" && !a.StackNetwork {
		bad = append(bad, "a reason to join the stack's network, for an app that doesn't")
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
//
// A draft gets no Uptime Kuma check by default: with no public health path,
// it would check Tinyauth's login page, not the app.
func (a App) Defaults() Settings {
	return Settings{Subdomain: a.ID, Group: a.Group, Kuma: !a.Health.FrontPage}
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

// TileKeyVar is the variable in the app's own .env that holds its tile's API
// key (the compose file names it as ${STORE_TILE_KEY}). No catalog
// variable may take its name.
const TileKeyVar = "STORE_TILE_KEY"

// ValidTileKey says whether key may be saved as an app's typed tile key: 16
// to 256 letters, digits and |._~+/=- (an API token: Speedtest Tracker's are
// "<id>|<random>"). Nothing in it needs quoting in a .env, or could end a
// line or start a variable there.
func ValidTileKey(key string) bool { return tileKeyRE.MatchString(key) }

// MinPassword and MaxPassword bound a first admin's password, in characters.
const (
	MinPassword = 12
	MaxPassword = 128
)

// CheckAdminPassword says what's wrong with a first admin's password typed
// at install, in words for the Store page (never quoting it): 12 to 128
// characters, none of them control characters, and not wrapped in a pair of
// the same quote mark, which the apps' settings reader (Laravel's env())
// takes off.
func CheckAdminPassword(p string) error {
	if err := checkPasswordText(p); err != nil {
		return err
	}
	if (p[0] == '"' || p[0] == '\'') && p[len(p)-1] == p[0] {
		return fmt.Errorf("the password can't start and end with the same quote mark: the app would take both off")
	}
	return nil
}

// checkPasswordText: text (UTF-8), MinPassword to MaxPassword characters,
// none of them control characters.
func checkPasswordText(p string) error {
	if !utf8.ValidString(p) {
		return fmt.Errorf("the password must be text (UTF-8)")
	}
	n := utf8.RuneCountInString(p)
	switch {
	case n < MinPassword:
		return fmt.Errorf("the password must be at least %d characters", MinPassword)
	case n > MaxPassword:
		return fmt.Errorf("the password must be at most %d characters", MaxPassword)
	}
	for _, r := range p {
		if unicode.IsControl(r) {
			return fmt.Errorf("the password can't hold control characters (a tab, a line break and the like)")
		}
	}
	return nil
}

func hasVolume(a App, kind string) bool {
	for _, v := range a.Volumes {
		if v.Kind == kind {
			return true
		}
	}
	return false
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
