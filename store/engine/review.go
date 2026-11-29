package engine

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/render"
	"github.com/ronniekai999/aurorapro-control/store/stack"
)

// Review is what an install would do, worked out without changing anything.
type Review struct {
	App      string           `json:"app"`
	Name     string           `json:"name"`
	Settings catalog.Settings `json:"settings"`
	Address  string           `json:"address"` // https://<subdomain>.<domain>
	AppData  string           `json:"appdata"`
	// AppDataKept says the settings folder exists already (an earlier
	// install's), so the app starts with those settings.
	AppDataKept bool `json:"appdata_kept"`
	// FirstAdmin is set for an app that makes its first admin account from
	// its settings (catalog FirstLogin): whether this install must carry its
	// password, and the login it makes.
	FirstAdmin *FirstAdmin  `json:"first_admin,omitempty"`
	Files      []FileChange `json:"files"`
	Checks     []Check      `json:"checks"`
	Notes      []string     `json:"notes"`
	Risks      []string     `json:"risks"`
	OK         bool         `json:"ok"`   // every check passed
	Hash       string       `json:"hash"` // install refuses a review whose hash no longer matches
}

// FirstAdmin is what an install does about an app's first admin account.
type FirstAdmin struct {
	// Ask says the install must carry the account's password, typed at
	// install: the app's settings folder holds no database yet, so the app
	// makes the account at its first start. Without Ask the account is
	// there already (the folder and its database are kept from before) and
	// an install carries no password.
	Ask  bool   `json:"ask"`
	User string `json:"user"` // the login it makes (or made)
}

// FileChange is one file the install writes.
type FileChange struct {
	Path   string   `json:"path"`           // relative to the stack folder
	Action string   `json:"action"`         // "new" or "keep" (an earlier install's .env)
	Lines  []string `json:"lines"`          // the content as it ends up; empty for .env (secrets) and store.json
	Note   string   `json:"note,omitempty"` // what the file is, or what goes into it later
}

// Check is one thing the review checked.
type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// Review works out an install of app id with settings s.
func (e *Engine) Review(ctx context.Context, id string, s catalog.Settings) (Review, error) {
	if !e.mu.TryLock() {
		return Review{}, ErrBusy // an install can take minutes; don't make the caller wait
	}
	defer e.mu.Unlock()
	return e.review(ctx, id, s)
}

func (e *Engine) review(ctx context.Context, id string, s catalog.Settings) (Review, error) {
	a, err := e.app(id)
	if err != nil {
		return Review{}, err
	}
	if err := s.Validate(); err != nil {
		return Review{}, err
	}
	st, err := e.stack()
	if err != nil {
		return Review{}, err
	}
	compose := render.Compose(a, s, st, false)
	route := render.Caddy(a, s)
	r := Review{
		App: a.ID, Name: a.Name, Settings: s,
		Address: "https://" + render.Host(s, st),
		AppData: render.AppDataDir(a, st),
		Notes:   a.Notes, Risks: append([]string(nil), a.Risks...),
	}
	if a.StackNetwork {
		r.Risks = append(r.Risks, stackNetworkRisk(a))
	}
	if fi, err := os.Stat(r.AppData); err == nil && fi.IsDir() {
		r.AppDataKept = true
	}
	if fl := a.FirstLogin; fl != nil {
		r.FirstAdmin = &FirstAdmin{Ask: !e.hasDatabase(a, st), User: fl.User}
	}
	rel := func(p string) string { x, _ := filepath.Rel(e.StackDir, p); return x }
	shown := compose
	composeNote := ""
	if w := a.Widget; w != nil {
		// The file as it ends up: the widget's labels go in once the tile's
		// key is in its .env (until then, and if it never is, it runs without them).
		shown = render.Compose(a, s, st, true)
		composeNote = "Starts without the homepage.widget labels; they go in, with the restart, once " + a.Name + " has written its API key."
		if w.Typed != nil {
			composeNote = "Starts without the homepage.widget labels; they go in, with a restart, once you save its Tile key on its Store page (a key made in " + a.Name + ")."
		}
	}
	r.Files = append(r.Files,
		FileChange{Path: rel(e.composePath(a.ID)), Action: "new", Lines: lines(shown), Note: composeNote},
		FileChange{Path: rel(e.routePath(a.ID)), Action: "new", Lines: lines(route)},
	)
	envAction := "new"
	vars, err := envNames(e.envPath(a.ID))
	if err == nil {
		envAction = "keep"
	} else if !os.IsNotExist(err) {
		return Review{}, fmt.Errorf("reading the names in %s: %v", e.envPath(a.ID), err)
	}
	envNote := envFileNote(a, envAction == "keep", vars, r.FirstAdmin)
	r.Files = append(r.Files,
		FileChange{Path: rel(e.envPath(a.ID)), Action: envAction, Note: envNote},
		FileChange{Path: rel(e.recordPath(a.ID)), Action: "new", Lines: recordLines(a, s), Note: "The Store's record of the install."},
	)

	add := func(name string, err error) {
		c := Check{Name: name, OK: err == nil}
		if err != nil {
			c.Detail = err.Error()
		}
		r.Checks = append(r.Checks, c)
	}
	add("Not installed yet", e.checkNotInstalled(ctx, a))
	add("Address free: "+render.Host(s, st), e.checkAddress(a, s, st))
	add(fmt.Sprintf("Port 127.0.0.1:%d free", a.HostPort), e.checkPort(a))
	caddyErr := e.checkCaddyRunning(ctx)
	add("Caddy running", caddyErr)
	if a.StackNetwork {
		add("Stack network there ("+render.StackNetwork+"), without the Docker proxy", e.checkNetwork(ctx))
	}
	composeErr := e.checkCompose(ctx, a, compose)
	if composeErr == nil && a.Widget != nil {
		composeErr = e.checkCompose(ctx, a, shown) // and as it ends up, with the widget
	}
	add("Compose file valid", composeErr)
	if caddyErr == nil {
		add("Caddy config valid with the new route", e.checkCaddyConfig(ctx, a, route))
	}
	r.OK = true
	for _, c := range r.Checks {
		r.OK = r.OK && c.OK
	}
	r.Hash = reviewHash(r)
	return r, nil
}

// reviewHash covers everything an install acts on: the app, its settings,
// every file's content, whether its folders exist, and the checks' results.
func reviewHash(r Review) string {
	b, _ := json.Marshal(struct {
		App      string
		Settings catalog.Settings
		Files    []FileChange
		Kept     bool
		Checks   []Check
		Admin    *FirstAdmin
	}{r.App, r.Settings, r.Files, r.AppDataKept, r.Checks, r.FirstAdmin})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func lines(s string) []string { return strings.Split(strings.TrimSuffix(s, "\n"), "\n") }

// recordLines is store.json as it will be, with the time and journal entry
// it can only know at the install.
func recordLines(a catalog.App, s catalog.Settings) []string {
	b, _ := json.MarshalIndent(struct {
		App       string           `json:"app"`
		Settings  catalog.Settings `json:"settings"`
		Image     string           `json:"image"`
		Installed string           `json:"installed"`
		Op        string           `json:"op"`
		Tile      bool             `json:"tile"`
	}{a.ID, s, a.Image, "(the time it's installed)", "(its journal entry)", false}, "", "  ")
	return lines(string(b))
}

// ---- checks ---------------------------------------------------------------

func (e *Engine) checkNotInstalled(ctx context.Context, a catalog.App) error {
	for _, p := range []string{e.composePath(a.ID), e.recordPath(a.ID), e.routePath(a.ID)} {
		if _, err := os.Lstat(p); err == nil {
			return fmt.Errorf("%s is there already", p)
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	out, err := e.Run.Run(ctx, "docker", "ps", "-a", "--format", "{{.Names}}")
	if err != nil {
		return fmt.Errorf("couldn't list containers: %v", err)
	}
	for _, n := range strings.Fields(out) {
		if n == a.ID {
			return fmt.Errorf("a container named %s exists already", a.ID)
		}
	}
	return nil
}

// checkAddress: the name isn't kept, isn't another Store app's, isn't one of
// the stack's hosts, and no Caddy file serves it.
func (e *Engine) checkAddress(a catalog.App, s catalog.Settings, st stack.Stack) error {
	host := render.Host(s, st)
	for _, h := range st.Hosts {
		if h == host {
			return fmt.Errorf("%s is the stack's own address", host)
		}
	}
	recs, err := e.records()
	if err != nil {
		return err
	}
	for _, r := range recs {
		if r.App != a.ID && r.Settings.Subdomain == s.Subdomain {
			return fmt.Errorf("%s uses that address", r.App)
		}
	}
	// A site address in a Caddy file: "<sub>.{$DOMAIN}" or "<sub>.<domain>"
	// at the start of a line, possibly among others separated by commas.
	pat := regexp.MustCompile(`(?m)^[^#\n]*(^|[\s,])` + regexp.QuoteMeta(s.Subdomain) +
		`\.(\{\$DOMAIN\}|` + regexp.QuoteMeta(st.Domain) + `)([\s,{:]|$)`)
	files, _ := filepath.Glob(filepath.Join(e.caddyDir(), "*.caddy"))
	files = append(files, filepath.Join(e.StackDir, "Caddyfile"))
	for _, f := range files {
		if f == e.routePath(a.ID) {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return err
		}
		if pat.Match(b) {
			return fmt.Errorf("%s already serves %s", filepath.Base(f), host)
		}
	}
	return nil
}

// checkPort: nothing listens on the port (IPv4 or IPv6), and no other Store
// app has it.
func (e *Engine) checkPort(a catalog.App) error {
	recs, err := e.records()
	if err != nil {
		return err
	}
	for _, r := range recs {
		if other, ok := catalog.Get(r.App); ok && r.App != a.ID && other.HostPort == a.HostPort {
			return fmt.Errorf("%s uses that port", r.App)
		}
	}
	for _, f := range []string{"tcp", "tcp6"} {
		used, err := listening(filepath.Join(e.ProcNet, f), a.HostPort)
		if err != nil {
			return err
		}
		if used {
			return fmt.Errorf("something already listens on port %d", a.HostPort)
		}
	}
	return nil
}

// listening reads a /proc/net/tcp[6] table for a socket in LISTEN (state 0A)
// on port.
func listening(file string, port int) (bool, error) {
	f, err := os.Open(file)
	if err != nil {
		if os.IsNotExist(err) && strings.HasSuffix(file, "6") {
			return false, nil // no IPv6
		}
		return false, fmt.Errorf("couldn't read %s: %v", file, err)
	}
	defer f.Close()
	want := strings.ToUpper(strconv.FormatInt(int64(port), 16))
	for len(want) < 4 {
		want = "0" + want
	}
	sc := bufio.NewScanner(f)
	first := true
	for sc.Scan() {
		if first {
			first = false
			continue
		}
		fs := strings.Fields(sc.Text())
		if len(fs) < 4 {
			continue
		}
		_, p, ok := strings.Cut(fs[1], ":")
		if ok && strings.EqualFold(p, want) && fs[3] == "0A" {
			return true, nil
		}
	}
	return false, sc.Err()
}

func (e *Engine) checkCaddyRunning(ctx context.Context) error {
	out, err := e.Run.Run(ctx, "docker", "ps", "--filter", "name=^caddy$", "--filter", "status=running", "--format", "{{.Names}}")
	if err != nil {
		return fmt.Errorf("couldn't ask Docker about Caddy: %v", err)
	}
	if strings.TrimSpace(out) != "caddy" {
		return fmt.Errorf("Caddy isn't running, so the address couldn't be served (proxy in COMPOSE_PROFILES)")
	}
	return nil
}

// checkNetwork checks the stack's network is there, and that the stack's
// Docker proxy isn't set to join it: the proxy answers every container's
// settings (Homepage's hold the API keys), so it belongs on a network only
// Homepage shares, and an app joining the stack's network mustn't reach it.
// The proxy's own networks are read, not the network's members, so a proxy
// that's stopped right now (and would join again when it starts) counts.
func (e *Engine) checkNetwork(ctx context.Context) error {
	out, err := e.Run.Run(ctx, "docker", "network", "inspect", "--format", "{{.Name}}", render.StackNetwork)
	if err != nil || strings.TrimSpace(out) != render.StackNetwork {
		return fmt.Errorf("Docker has no network %s; is the stack running?", render.StackNetwork)
	}
	out, err = e.Run.Run(ctx, "docker", "inspect", "--type", "container", "--format", "{{range $n, $_ := .NetworkSettings.Networks}}{{$n}} {{end}}", render.DockerProxy)
	if err != nil {
		if strings.Contains(out, "No such") {
			return nil // no proxy at all
		}
		return fmt.Errorf("couldn't ask Docker about %s: %s", render.DockerProxy, firstLine(out, err))
	}
	if hasName(strings.Fields(out), render.StackNetwork) {
		return fmt.Errorf("the stack's Docker proxy (%s) is set to join %s, where every app could read every container's settings; put it on a network only Homepage shares first", render.DockerProxy, render.StackNetwork)
	}
	return nil
}

// checkCompose validates the compose file in a scratch folder, with a
// placeholder .env (never real values).
func (e *Engine) checkCompose(ctx context.Context, a catalog.App, compose string) error {
	dir := filepath.Join(e.StateDir, "review", a.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "compose.yaml")
	if err := os.WriteFile(file, []byte(compose), 0o600); err != nil {
		return err
	}
	// Placeholders for the variables the compose file names (never the
	// real values, which stay in the app's own .env).
	placeholders := render.TileKeyVar + "=placeholder\n"
	for _, v := range render.SecretVars(a) {
		if v != render.TileKeyVar {
			placeholders += v + "=placeholder\n"
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(placeholders), 0o600); err != nil {
		return err
	}
	if out, err := e.Run.Run(ctx, "docker", "compose", "-f", file, "config", "-q"); err != nil {
		return fmt.Errorf("docker compose config: %s", firstLine(out, err))
	}
	return nil
}

// checkCaddyConfig validates the whole Caddy config with the new route, in
// the running Caddy (its environment, its version), without touching what it
// serves: a copy of the Caddyfile importing a copy of caddy-apps plus the new
// route, in a folder its "import *.caddy" doesn't reach.
func (e *Engine) checkCaddyConfig(ctx context.Context, a catalog.App, route string) error {
	const importLine = "import /etc/caddy/apps/*.caddy"
	main, err := os.ReadFile(filepath.Join(e.StackDir, "Caddyfile"))
	if err != nil {
		return err
	}
	if strings.Count(string(main), importLine) != 1 {
		return fmt.Errorf("the Caddyfile doesn't have exactly one %q line, so the Store can't add routes to it", importLine)
	}
	// The copy is root's alone (0700, its files 0600): Caddy reads it as
	// root inside its container, and nothing else on the server needs to.
	// Mkdir, not MkdirAll: a folder that's still there after the RemoveAll
	// (or that something put back in between) fails the check.
	dir := filepath.Join(e.caddyDir(), checkDirName)
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	copyMain := strings.Replace(string(main), importLine, "import /etc/caddy/apps/"+checkDirName+"/*.caddy", 1)
	if err := os.WriteFile(filepath.Join(dir, "Caddyfile"), []byte(copyMain), 0o600); err != nil {
		return err
	}
	existing, _ := filepath.Glob(filepath.Join(e.caddyDir(), "*.caddy"))
	sort.Strings(existing)
	for _, f := range existing {
		if f == e.routePath(a.ID) {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(f)), b, 0o600); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, a.ID+".caddy"), []byte(route), 0o600); err != nil {
		return err
	}
	out, err := e.Run.Run(ctx, "docker", "exec", "caddy", "caddy", "validate",
		"--config", "/etc/caddy/apps/"+checkDirName+"/Caddyfile", "--adapter", "caddyfile")
	if err != nil {
		return fmt.Errorf("caddy validate: %s", lastLine(out, err))
	}
	return nil
}

// checkDirName is the scratch folder in caddy-apps for checkCaddyConfig. The
// stack's Caddyfile imports caddy-apps/*.caddy only, so Caddy never serves it.
const checkDirName = ".aurora-store-check"

func firstLine(out string, err error) string {
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return clip(l)
		}
	}
	return err.Error()
}

func lastLine(out string, err error) string {
	ls := strings.Split(strings.TrimSpace(out), "\n")
	for i := len(ls) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(ls[i]); l != "" {
			return clip(l)
		}
	}
	return err.Error()
}

func clip(s string) string {
	if len(s) > 300 {
		return s[:300] + "…"
	}
	return s
}

func hasName(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// stackNetworkRisk says what joining the stack's network gives: the apps
// there reach this one directly, past Tinyauth, and it reaches them,
// Homepage (which has no login) included.
func stackNetworkRisk(a catalog.App) string {
	why := "to reach the apps it works with"
	if a.StackNetworkFor != "" {
		why = a.StackNetworkFor
	}
	if a.Login == "none" {
		return "It joins the stack's network (" + render.StackNetwork + ") " + why + ". Every app there can reach " + a.Name + " directly, without Tinyauth, and " + a.Name + " has no login: they get all of it, the keys you give it included. It can reach their ports too, Homepage's (no login) among them."
	}
	return "It joins the stack's network (" + render.StackNetwork + ") " + why + ". Every app there can reach " + a.Name + " directly, without Tinyauth (its own login still applies). It can reach their ports too, Homepage's (no login) among them."
}

// hasDatabase says whether the app's settings folder holds the database
// its first start makes with its first admin account (catalog FirstLogin):
// a regular file, not empty. Only its metadata is read.
func (e *Engine) hasDatabase(a catalog.App, st stack.Stack) bool {
	if a.FirstLogin == nil {
		return false
	}
	fi, err := os.Lstat(filepath.Join(render.AppDataDir(a, st), a.FirstLogin.Database))
	return err == nil && fi.Mode().IsRegular() && fi.Size() > 0
}

// envNames reads the names of the variables in an app's .env (the engine's
// own file, root's 0600), never their values.
func envNames(file string) (map[string]bool, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, l := range strings.Split(string(b), "\n") {
		if k, _, ok := strings.Cut(l, "="); ok && !strings.HasPrefix(strings.TrimSpace(k), "#") {
			out[strings.TrimSpace(k)] = true
		}
	}
	return out, nil
}

// envFileNote says what an app's .env holds, by name, for its review: never
// a value.
func envFileNote(a catalog.App, kept bool, vars map[string]bool, admin *FirstAdmin) string {
	var parts []string
	if kept {
		parts = append(parts, "Kept from an earlier install.")
	}
	if a.KeyVar != "" {
		if vars[a.KeyVar] {
			parts = append(parts, a.KeyVar+": "+a.Name+"'s key, kept as it is (it's never changed: its stored data needs it); not shown.")
		} else {
			parts = append(parts, a.KeyVar+": "+a.Name+"'s key, generated at its first install and never changed after; not shown.")
		}
	}
	if fl := a.FirstLogin; fl != nil {
		switch {
		case admin != nil && admin.Ask:
			parts = append(parts, fl.PasswordVar+": the first admin's password ("+fl.User+"), typed at install, not shown. "+a.Name+" reads it only when it first makes its database.")
		case vars[fl.PasswordVar]:
			parts = append(parts, fl.PasswordVar+": kept from before; its admin account is there already, in its kept database; not shown.")
		default:
			parts = append(parts, fl.PasswordVar+": none; its admin account is there already, in its kept database.")
		}
	}
	if w := a.Widget; w != nil {
		switch {
		case w.Typed != nil && vars[render.TileKeyVar]:
			parts = append(parts, render.TileKeyVar+": the tile's key, kept from before: if it still opens "+a.Name+"'s API, the tile shows numbers at once; not shown.")
		case w.Typed != nil:
			parts = append(parts, render.TileKeyVar+": the tile's key, added later, when you save its Tile key on its Store page; not shown.")
		default:
			parts = append(parts, render.TileKeyVar+": "+a.Name+"'s API key, read from its settings for the tile. Mode 0600; not shown.")
		}
	}
	if len(parts) == 0 || (len(parts) == 1 && kept) {
		parts = append(parts, "Its secrets, mode 0600; not shown.")
	} else if a.Widget == nil || a.Widget.Typed != nil {
		parts = append(parts, "Mode 0600.")
	}
	return strings.Join(parts, " ")
}
