package engine

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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
	// Draft is set for a draft's review: which draft, the host port the
	// review picked and Ronnie's choices (all three in the hash), and the
	// proposer's words, set apart from Notes, which are the Store's.
	Draft *DraftInfo `json:"draft,omitempty"`
}

// DraftInfo is what a draft's review adds.
type DraftInfo struct {
	ID       string           `json:"id"`
	HostPort int              `json:"host_port"`
	Choices  catalog.Choices  `json:"choices"`
	Proposed catalog.Proposed `json:"proposed"`
}

// FirstAdmin is what an install does about an app's first admin account.
type FirstAdmin struct {
	// Ask says the install must carry the account's password, typed at
	// install: the app's settings folder holds no database yet, or one the
	// journal doesn't show the app confirmed its admin in (Again), so the
	// app makes the account at its first start if it has none. Without Ask
	// the account is there already (the folder and its database are kept
	// from before: for an app that makes its admin, one it confirmed; for a
	// users file, the engine's own file) and an install carries no password.
	Ask  bool   `json:"ask"`
	User string `json:"user"` // the login it makes (or made)
	// File, for a users-file login (catalog FirstLogin.Users: Dozzle's), is
	// the login file the engine writes with the password's bcrypt hash; ""
	// for an app that makes its account itself. Max is the most characters
	// the password may have (catalog FirstLogin.MaxChars).
	File string `json:"file,omitempty"`
	Max  int    `json:"max,omitempty"`
	// Again: Ask, though the kept settings folder holds a database, because
	// no install the journal records had the app confirm its admin in it
	// (firstAdminMade): the admin may be there, or not.
	Again bool `json:"again,omitempty"`
	// MadeBy is, for an app that makes its first admin from its settings,
	// what made the database its settings folder holds, as far as the
	// journal says, so what's told about an admin in it names no more than
	// that: MadeByNone (no database yet), MadeByLast, MadeByStore or
	// MadeByUnknown. "" for a users file.
	MadeBy string `json:"made_by,omitempty"`
}

// What made the database an app keeps its first admin in, as a review tells
// it (FirstAdmin.MadeBy; an op keeps its review's in Op.AdminMadeBy, which
// engines before these values recorded none of).
const (
	// MadeByNone: there's no database yet, so the install's own first start
	// makes it. An op that records it is one whose own first start made the
	// database it left (madeByOf).
	MadeByNone = "none"
	// MadeByLast: the first start of the newest install that typed the
	// password, whose review found no database: a first admin in it is the
	// catalog's login (FirstLogin.User), with the password typed then.
	MadeByLast = "last"
	// MadeByStore: an earlier install's first start, with the catalog's
	// login; the newest install that typed the password was asked again over
	// it, so a first admin in it has a password typed for one of them.
	MadeByStore = "store"
	// MadeByUnknown: the Store can't say (no install the journal records
	// made it, or the newest was asked again over one the Store can't say
	// it made): a first admin in it may be one of its own, another account
	// than the catalog's login.
	MadeByUnknown = "unknown"
)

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
	return e.reviewApp(ctx, a, s, nil)
}

// ReviewDraft works out an install of a waiting draft, named by its draft
// id, with Ronnie's choices and settings s (nil: the draft's defaults). It
// checks the draft again (catalog.CheckDraft: the names taken can grow since
// it was proposed), refuses one that isn't waiting, and picks the lowest
// free host port in catalog.DraftPortMin to DraftPortMax.
func (e *Engine) ReviewDraft(ctx context.Context, draftID string, c catalog.Choices, s *catalog.Settings) (Review, error) {
	if !e.mu.TryLock() {
		return Review{}, ErrBusy
	}
	defer e.mu.Unlock()
	return e.reviewDraft(ctx, draftID, c, s)
}

func (e *Engine) reviewDraft(ctx context.Context, draftID string, c catalog.Choices, s *catalog.Settings) (Review, error) {
	r, _, err := e.reviewDraftApp(ctx, draftID, c, s)
	return r, err
}

// reviewDraftApp is reviewDraft with the App it reviewed, which an install
// of the draft then installs.
func (e *Engine) reviewDraftApp(ctx context.Context, draftID string, c catalog.Choices, s *catalog.Settings) (Review, catalog.App, error) {
	sd, err := e.draftForReview(draftID)
	if err != nil {
		return Review{}, catalog.App{}, err
	}
	port, err := e.draftPort(ctx)
	if err != nil {
		return Review{}, catalog.App{}, err
	}
	a := sd.Draft.App(port, c, sd.By)
	if err := a.Check(); err != nil {
		return Review{}, catalog.App{}, &DraftError{Reason: ReasonDraftInvalid, Msg: err.Error()}
	}
	set := a.Defaults()
	if s != nil {
		set = *s
	}
	r, err := e.reviewApp(ctx, a, set, &DraftInfo{ID: sd.ID, HostPort: port, Choices: c, Proposed: *a.Proposed})
	return r, a, err
}

// draftForReview reads a draft to review: there, waiting (not discarded,
// expired, installing, installed or undone) and still passing CheckDraft.
func (e *Engine) draftForReview(id string) (StoredDraft, error) {
	if !draftIDRE.MatchString(id) {
		return StoredDraft{}, &DraftError{Reason: ReasonDraftUnknown, Msg: fmt.Sprintf("no draft %s", clipID(id))}
	}
	e.dmu.Lock()
	b, err := os.ReadFile(e.draftPath(id))
	e.dmu.Unlock()
	if errors.Is(err, fs.ErrNotExist) {
		return StoredDraft{}, &DraftError{Reason: ReasonDraftUnknown, Msg: fmt.Sprintf("no draft %s", clipID(id))}
	}
	if err != nil {
		return StoredDraft{}, err
	}
	var sd StoredDraft
	if err := json.Unmarshal(b, &sd); err != nil {
		return StoredDraft{}, fmt.Errorf("%s: %v", e.draftPath(id), err)
	}
	if sd.ID != id {
		return StoredDraft{}, fmt.Errorf("%s holds draft %q", e.draftPath(id), sd.ID)
	}
	js, err := e.journalStates()
	if err != nil {
		return StoredDraft{}, err
	}
	switch st := sd.stateWith(e.Now().UTC(), js); st {
	case DraftInstalling, DraftInstalled:
		return StoredDraft{}, &DraftError{Reason: ReasonDraftInstalled, Msg: fmt.Sprintf("draft %s is %s", id, st)}
	case DraftUndone:
		return StoredDraft{}, &DraftError{Reason: ReasonDraftUndone, Msg: fmt.Sprintf("draft %s was installed and undone since; propose it again", id)}
	case DraftDiscarded:
		return StoredDraft{}, &DraftError{Reason: ReasonDraftDiscarded, Msg: fmt.Sprintf("draft %s is discarded", id)}
	case DraftExpired:
		return StoredDraft{}, &DraftError{Reason: ReasonDraftExpired, Msg: fmt.Sprintf("draft %s has expired (a draft waits %d days); propose it again", id, int(DraftLife.Hours()/24))}
	}
	if err := catalog.CheckDraft(sd.Draft); err != nil {
		return StoredDraft{}, &DraftError{Reason: ReasonDraftInvalid, Msg: err.Error()}
	}
	return sd, nil
}

// reviewApp works out an install of a, with settings s; d is set for a
// draft's.
func (e *Engine) reviewApp(ctx context.Context, a catalog.App, s catalog.Settings, d *DraftInfo) (Review, error) {
	if err := s.Validate(); err != nil {
		return Review{}, err
	}
	if a.Health.FrontPage && s.Kuma {
		// Whatever the request says: with no public health path, Uptime Kuma
		// would check Tinyauth's login page, not the app.
		return Review{}, fmt.Errorf("%s gets no Uptime Kuma check: it has no public health path, so the check would only see Tinyauth's login page", a.Name)
	}
	st, err := e.stack()
	if err != nil {
		return Review{}, err
	}
	route := render.Caddy(a, s)
	r := Review{
		App: a.ID, Name: a.Name, Settings: s,
		Address: "https://" + render.Host(s, st),
		AppData: render.AppDataDir(a, st),
		Notes:   a.Notes, Risks: append([]string(nil), a.Risks...),
		Draft: d,
	}
	if a.StackNetwork {
		r.Risks = append(r.Risks, stackNetworkRisk(a))
	}
	if fi, err := os.Stat(r.AppData); err == nil && fi.IsDir() {
		r.AppDataKept = true
	}
	ask, again, madeBy := false, false, ""
	if fl := a.FirstLogin; fl != nil {
		if fl.Users {
			ask = !e.hasDatabase(a, st) // the engine's own file, written whole
		} else {
			made, unrecorded, by := e.firstAdminMade(a, st)
			ask, again, madeBy = !made, unrecorded, by
			if unrecorded {
				r.Notes = append(r.Notes, askedAgainNote(a, by))
			}
		}
		r.FirstAdmin = &FirstAdmin{Ask: ask, User: fl.User, Max: fl.MaxChars(), Again: again, MadeBy: madeBy}
		if fl.Users {
			r.FirstAdmin.File = usersFile(a, st)
		}
	}
	rel := func(p string) string { x, _ := filepath.Rel(e.StackDir, p); return x }
	// The file as the install writes it, and as it ends up: the widget's
	// labels go in once the tile's key is in its .env (until then, and if it
	// never is, it runs without them), and the first admin's password's
	// file is mounted for its first start only.
	compose := render.ComposeParts(a, s, st, render.Parts{First: ask})
	shown := render.ComposeParts(a, s, st, render.Parts{Tile: a.Widget != nil})
	var notes []string
	if w := a.Widget; w != nil {
		if w.Typed != nil {
			notes = append(notes, "Starts without the homepage.widget labels; they go in, with a restart, once you save its Tile key on its Store page (a key made in "+a.Name+").")
		} else {
			notes = append(notes, "Starts without the homepage.widget labels; they go in, with the restart, once "+a.Name+" has written its API key.")
		}
	}
	if ask && !a.FirstLogin.Users {
		notes = append(notes, "Its first start also has FILE__"+a.FirstLogin.PasswordVar+" and the mount of its password's file, for its first admin; once "+a.Name+" says its first admin is made, it's started again without them.")
	}
	composeNote := strings.Join(notes, " ")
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
	r.Files = append(r.Files, FileChange{Path: rel(e.envPath(a.ID)), Action: envAction, Note: envFileNote(a, envAction == "keep", vars)})
	r.Files = append(r.Files, e.secretFileChanges(a, st, ask, rel)...)
	r.Files = append(r.Files, FileChange{Path: rel(e.recordPath(a.ID)), Action: "new", Lines: recordLines(a, s, d), Note: "The Store's record of the install."})

	add := func(name string, err error) {
		c := Check{Name: name, OK: err == nil}
		if err != nil {
			c.Detail = err.Error()
		}
		r.Checks = append(r.Checks, c)
	}
	add("Not installed yet", e.checkNotInstalled(ctx, a))
	if d != nil {
		// A draft's ID is LinuxServer's name, which something on the server
		// may already use: its settings folder would be mounted and
		// re-owned, and compose would take over its project or network.
		add("Settings folder new, or one a draft install of "+a.ID+" made", e.checkDraftFolder(a, st))
		add("No compose project "+a.ID+" yet", e.checkProject(ctx, a.ID))
		add("No network "+a.ID+"_default yet", e.checkNetworkFree(ctx, a.ID))
	}
	add("Address free: "+render.Host(s, st), e.checkAddress(a, s, st))
	add(fmt.Sprintf("Port 127.0.0.1:%d free", a.HostPort), e.checkPort(a))
	caddyErr := e.checkCaddyRunning(ctx)
	add("Caddy running", caddyErr)
	if a.StackNetwork {
		add("Stack network there ("+render.StackNetwork+"), without the Docker proxy", e.checkNetwork(ctx))
	}
	if p := a.ProxyNet; p != nil {
		add(proxyNetworkCheckName(p), e.checkProxyNetwork(ctx, p))
		add(proxyCheckName(p), e.checkProxy(ctx, p))
	}
	if fl := a.FirstLogin; fl != nil && fl.Users && r.AppDataKept {
		add("Settings folder root's alone (its login file is there)", checkLoginFolder(a, st))
	}
	composeErr := e.checkCompose(ctx, a, compose)
	if composeErr == nil && shown != compose {
		composeErr = e.checkCompose(ctx, a, shown) // and as it ends up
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
// every file's content, whether its folders exist, and the checks' results;
// for a draft, its draft id, host port and choices (and the proposer's words
// shown with them).
func reviewHash(r Review) string {
	b, _ := json.Marshal(struct {
		App      string
		Settings catalog.Settings
		Files    []FileChange
		Kept     bool
		Checks   []Check
		Admin    *FirstAdmin
		Draft    *DraftInfo
	}{r.App, r.Settings, r.Files, r.AppDataKept, r.Checks, r.FirstAdmin, r.Draft})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func lines(s string) []string { return strings.Split(strings.TrimSuffix(s, "\n"), "\n") }

// recordLines is store.json as it will be (Record's fields, in its order),
// with the time and journal entry it can only know at the install.
func recordLines(a catalog.App, s catalog.Settings, d *DraftInfo) []string {
	rec := struct {
		App       string           `json:"app"`
		Settings  catalog.Settings `json:"settings"`
		Image     string           `json:"image"`
		Installed string           `json:"installed"`
		Op        string           `json:"op"`
		Tile      bool             `json:"tile"`
		Draft     string           `json:"draft,omitempty"`
		HostPort  int              `json:"host_port,omitempty"`
		Choices   catalog.Choices  `json:"choices,omitzero"`
	}{App: a.ID, Settings: s, Image: a.Image, Installed: "(the time it's installed)", Op: "(its journal entry)"}
	if d != nil {
		rec.Draft, rec.HostPort, rec.Choices = d.ID, d.HostPort, d.Choices
	}
	b, _ := json.MarshalIndent(rec, "", "  ")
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
// app has it, installed drafts included.
func (e *Engine) checkPort(a catalog.App) error {
	recs, err := e.records()
	if err != nil {
		return err
	}
	for _, r := range recs {
		if r.App != a.ID && recordPort(r) == a.HostPort {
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

// recordPort is the host port an installed app holds: a catalog app's,
// from the catalog (which always wins); a draft's, from its record; 0 when
// neither says.
func recordPort(r Record) int {
	if a, ok := catalog.Get(r.App); ok {
		return a.HostPort
	}
	if r.Draft != "" {
		return r.HostPort
	}
	return 0
}

// draftPort is the lowest host port from catalog.DraftPortMin to
// DraftPortMax that no catalog app and no installed app holds, nothing
// listens on, and no container, running or stopped, is set to publish
// (Docker publishes without a listener when its userland proxy is off, so
// its containers are read either way).
func (e *Engine) draftPort(ctx context.Context) (int, error) {
	used := map[int]bool{}
	for _, a := range catalog.Apps {
		used[a.HostPort] = true
	}
	recs, err := e.records()
	if err != nil {
		return 0, err
	}
	for _, r := range recs {
		used[recordPort(r)] = true
	}
	for _, f := range []string{"tcp", "tcp6"} {
		ports, err := listeningPorts(filepath.Join(e.ProcNet, f))
		if err != nil {
			return 0, err
		}
		for p := range ports {
			used[p] = true
		}
	}
	published, err := e.publishedPorts(ctx)
	if err != nil {
		return 0, err
	}
	for p := catalog.DraftPortMin; p <= catalog.DraftPortMax; p++ {
		if !used[p] && !published(p) {
			return p, nil
		}
	}
	return 0, fmt.Errorf("no host port is free from %d to %d, where drafts are given theirs", catalog.DraftPortMin, catalog.DraftPortMax)
}

// publishedPorts says which host ports any container, running or stopped,
// is set to publish (its HostConfig.PortBindings; a stopped one's would
// clash when it starts again). docker ps shows a running one's only.
func (e *Engine) publishedPorts(ctx context.Context) (func(int) bool, error) {
	out, err := e.Run.Run(ctx, "docker", "ps", "-aq")
	if err != nil {
		return nil, fmt.Errorf("couldn't list the containers: %s", firstLine(out, err))
	}
	type span struct{ lo, hi int }
	var spans []span
	// Container ids only: a warning line Docker prints with them is skipped,
	// never passed on as an id.
	var ids []string
	for _, f := range strings.Fields(out) {
		if containerIDRE.MatchString(f) {
			ids = append(ids, f)
		}
	}
	if len(ids) > 0 {
		out, err := e.inspectBindings(ctx, ids)
		if err != nil {
			return nil, err
		}
		for _, l := range strings.Split(out, "\n") {
			if l = strings.TrimSpace(l); l == "" || l == "null" {
				continue
			}
			if !strings.HasPrefix(l, "{") {
				continue // not a container's bindings: a warning line Docker printed
			}
			var bindings map[string][]struct {
				HostPort string `json:"HostPort"`
			}
			if err := json.Unmarshal([]byte(l), &bindings); err != nil {
				return nil, fmt.Errorf("couldn't read a container's published ports: %v", err)
			}
			for _, bs := range bindings {
				for _, b := range bs {
					lo, hi, ok := portSpan(b.HostPort)
					if ok {
						spans = append(spans, span{lo, hi})
					}
				}
			}
		}
	}
	return func(p int) bool {
		for _, s := range spans {
			if p >= s.lo && p <= s.hi {
				return true
			}
		}
		return false
	}, nil
}

// containerIDRE is a container id as docker ps -q prints it.
var containerIDRE = regexp.MustCompile(`^[0-9a-f]{12,64}$`)

// inspectBindings reads the containers' port bindings, one line each. A
// container gone since it was listed (a --rm one ending) fails the inspect
// of all; it's read again once, the gone ones left out.
func (e *Engine) inspectBindings(ctx context.Context, ids []string) (string, error) {
	inspect := func(ids []string) (string, error) {
		args := append([]string{"inspect", "--type", "container", "--format", "{{json .HostConfig.PortBindings}}"}, ids...)
		return e.Run.Run(ctx, "docker", args...)
	}
	out, err := inspect(ids)
	if err == nil {
		return out, nil
	}
	if !strings.Contains(out, "No such container") {
		return "", fmt.Errorf("couldn't read the ports containers publish: %s", firstLine(out, err))
	}
	var left []string
	for _, id := range ids {
		if !strings.Contains(out, id) {
			left = append(left, id)
		}
	}
	if len(left) == 0 {
		return "", nil
	}
	out, err = inspect(left)
	if err != nil {
		return "", fmt.Errorf("couldn't read the ports containers publish: %s", firstLine(out, err))
	}
	return out, nil
}

// portSpan reads a binding's host port, "9100" or "9100-9105"; "" (a port
// Docker picks) is none.
func portSpan(hp string) (lo, hi int, ok bool) {
	a, b, isRange := strings.Cut(hp, "-")
	lo, err := strconv.Atoi(a)
	if err != nil || lo < 1 {
		return 0, 0, false
	}
	hi = lo
	if isRange {
		if hi, err = strconv.Atoi(b); err != nil || hi < lo {
			return 0, 0, false
		}
	}
	return lo, hi, true
}

// listening reads a /proc/net/tcp[6] table for a socket in LISTEN (state 0A)
// on port.
func listening(file string, port int) (bool, error) {
	ports, err := listeningPorts(file)
	return ports[port], err
}

// listeningPorts reads a /proc/net/tcp[6] table for the ports of its
// sockets in LISTEN (state 0A).
func listeningPorts(file string) (map[int]bool, error) {
	f, err := os.Open(file)
	if err != nil {
		if os.IsNotExist(err) && strings.HasSuffix(file, "6") {
			return nil, nil // no IPv6
		}
		return nil, fmt.Errorf("couldn't read %s: %v", file, err)
	}
	defer f.Close()
	out := map[int]bool{}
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
		if !ok || fs[3] != "0A" {
			continue
		}
		if n, err := strconv.ParseUint(p, 16, 16); err == nil {
			out[int(n)] = true
		}
	}
	return out, sc.Err()
}

// checkDraftFolder: a draft's settings folder (APPDATA/<id>) is new, or a
// folder (not a link) that a draft install of the same App ID made
// (Op.MadeAppData), which is the Store's own for that ID (D16). Any other is
// someone else's: a draft would mount it and change its owner.
func (e *Engine) checkDraftFolder(a catalog.App, st stack.Stack) error {
	dir := render.AppDataDir(a, st)
	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is there already, and isn't a folder", dir)
	}
	ops, err := e.ops()
	if err != nil {
		return fmt.Errorf("couldn't read the journal for who made %s: %v", dir, err)
	}
	for _, op := range ops {
		if op.Kind == "install" && op.App == a.ID && op.Draft != "" && op.MadeAppData {
			return nil
		}
	}
	return fmt.Errorf("%s is there already, and no draft install of %s made it: the app would use those settings and take the folder over. Move it away first if nothing needs it", dir, a.ID)
}

// checkProject: no container, running or stopped, belongs to a compose
// project named id (one the Store installed is "Not installed yet"'s).
func (e *Engine) checkProject(ctx context.Context, id string) error {
	out, err := e.Run.Run(ctx, "docker", "ps", "-a", "--format", `{{.Label "com.docker.compose.project"}}`)
	if err != nil {
		return fmt.Errorf("couldn't list the containers' compose projects: %s", firstLine(out, err))
	}
	for _, p := range strings.Fields(out) {
		if p == id {
			return fmt.Errorf("a compose project named %s is there already: its containers would be taken over", id)
		}
	}
	return nil
}

// checkNetworkFree: Docker has no network <id>_default, which the app's
// compose project would take over.
func (e *Engine) checkNetworkFree(ctx context.Context, id string) error {
	out, err := e.Run.Run(ctx, "docker", "network", "ls", "--format", "{{.Name}}")
	if err != nil {
		return fmt.Errorf("couldn't list Docker's networks: %s", firstLine(out, err))
	}
	for _, n := range strings.Fields(out) {
		if n == id+"_default" {
			return fmt.Errorf("a network %s_default is there already: the app's compose project would join it. If nothing uses it, remove it first (docker network rm %s_default)", id, id)
		}
	}
	return nil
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
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(render.TileKeyVar+"=placeholder\n"), 0o600); err != nil {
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
// Homepage (which has no login) included. A draft's login isn't known (its
// Login "none" is only that the Store makes none), but for a desktop's,
// which has none: they get a root terminal in it.
func stackNetworkRisk(a catalog.App) string {
	why := "to reach the apps it works with"
	if a.StackNetworkFor != "" {
		why = a.StackNetworkFor
	}
	if a.Proposed != nil && a.Desktop {
		return "It joins the stack's network (" + render.StackNetwork + ") " + why + ". " + catalog.DesktopStackNetwork
	}
	if a.Proposed != nil {
		return "It joins the stack's network (" + render.StackNetwork + ") " + why + ". Every app there can reach " + a.Name + " directly, without Tinyauth, and whether " + a.Name + " has a login of its own is unknown: if it has none, they get all of it, the keys you give it included. It can reach their ports too, Homepage's (no login) among them."
	}
	if a.Login == "none" {
		return "It joins the stack's network (" + render.StackNetwork + ") " + why + ". Every app there can reach " + a.Name + " directly, without Tinyauth, and " + a.Name + " has no login: they get all of it, the keys you give it included. It can reach their ports too, Homepage's (no login) among them."
	}
	return "It joins the stack's network (" + render.StackNetwork + ") " + why + ". Every app there can reach " + a.Name + " directly, without Tinyauth (its own login still applies). It can reach their ports too, Homepage's (no login) among them."
}

// firstAdminMade says whether the app's first admin is in its database, for
// an app that makes it from its settings at its first start: the database
// is there, and the newest install that gave it the password (Op.Admin
// "typed": the one whose first start made this database, as far as the
// Store knows) had the app say its admin was made (Op.AdminMade, a put-back
// op's included). Only the newest counts: an older install's admin was in
// an older database, which a settings folder moved away since no longer
// holds. A database alone isn't enough: a first start stopped before the
// migration that makes the admin leaves one without it, which a start
// without the password would then make with the app's default password.
// Nor is an install that finished: the engines before 3.4 finished on the
// health check or the database being there, which an app whose migration
// failed can pass, so their installs vouch for nothing (asked again; the
// app keeps an admin it has, with its password).
// unrecorded is a database with no such install (asked again; the review
// says why). The journal unread counts as no record. madeBy is what the
// journal says made the database (FirstAdmin.MadeBy): MadeByNone when there
// isn't one; for one it vouches for, and for one the newest such install
// left when it was put back once its first start was under way
// (Op.DatabaseLeft), madeByOf; for one the newest such install never
// started over (put back before its first start, so the database is as its
// review found it), what that review said, seen from after it; else
// MadeByUnknown.
func (e *Engine) firstAdminMade(a catalog.App, st stack.Stack) (made, unrecorded bool, madeBy string) {
	if !e.hasDatabase(a, st) {
		return false, false, MadeByNone
	}
	ops, err := e.ops()
	if err != nil {
		return false, true, MadeByUnknown
	}
	var newest *Op // ops come oldest first
	for _, op := range ops {
		if op.App == a.ID && op.Kind == "install" && op.Admin == "typed" {
			newest = op
		}
	}
	switch {
	case newest == nil:
		return false, true, MadeByUnknown
	case newest.AdminMade:
		return true, false, madeByOf(newest)
	case newest.DatabaseLeft:
		return false, true, madeByOf(newest)
	case newest.AdminAgain && !firstStartBegan(newest) &&
		(newest.AdminMadeBy == MadeByLast || newest.AdminMadeBy == MadeByStore):
		// Asked again over a Store install's database and put back (or
		// stopped) before its first start: the database is as that review
		// found it, made by an install before it.
		return false, true, MadeByStore
	}
	return false, true, MadeByUnknown
}

// firstStartBegan says whether an install's first start was under way: its
// undo, compose_down, is pushed just before it. Before then the install
// hasn't touched the app's database.
func firstStartBegan(op *Op) bool {
	for _, u := range op.Undo {
		if u.Kind == "compose_down" {
			return true
		}
	}
	return false
}

// madeByOf is what made the database op left (an install that typed the
// password, whose app confirmed its admin or whose put-back left the
// database): op's own first start when its review found none (it recorded
// MadeByNone: MadeByLast); an earlier install when its review found one and
// said a Store install made that (MadeByStore); else MadeByUnknown. Only an
// op this engine or a later one wrote records AdminMadeBy: one from an
// engine before it (3.4's AdminMade, or one an engine like this one put
// back, whatever its AdminAgain says: 3.3's recorded none) is MadeByUnknown,
// never MadeByLast.
func madeByOf(op *Op) string {
	switch {
	case op.AdminMadeBy == MadeByNone && !op.AdminAgain:
		return MadeByLast
	case op.AdminAgain && (op.AdminMadeBy == MadeByLast || op.AdminMadeBy == MadeByStore):
		return MadeByStore
	}
	return MadeByUnknown
}

// askedAgainNote is the review's note for a password asked again over a
// database the settings folder holds already, by what made it (madeBy).
func askedAgainNote(a catalog.App, madeBy string) string {
	fl := a.FirstLogin
	switch madeBy {
	case MadeByLast:
		return "Its settings folder holds the database the first start of the last install that asked for its first admin's password made, but " + a.Name + " didn't say its first admin is made in it, so the password is asked for again. If " + a.Name + " made its admin then, that's " + fl.User + " with the password typed for that install: it keeps that account and doesn't use this one."
	case MadeByStore:
		return "Its settings folder holds a database an earlier install from the Store made, which the last install that asked for its first admin's password was asked again over, but " + a.Name + " didn't say its first admin is made in it, so the password is asked for again. If " + a.Name + " made its admin already, that's " + fl.User + " with the password typed for one of those installs: it keeps that account and doesn't use this one."
	}
	return "Its settings folder already holds a database the Store's records don't show its admin was made in (a first start stopped in the middle or whose app didn't confirm its admin, an install from before the Store checked, or a folder from elsewhere), so the password is asked for again. If that database already holds its admin account, " + a.Name + " keeps that account, with its login and password, and doesn't use this one."
}

// AdminOther says whether the first admin of installed catalog app id may be
// another account than its catalog login (FirstLogin.User), for the Store
// page's Installed panel: for an app that makes its admin from its settings,
// unless the journal vouches for its admin (firstAdminMade) and says a Store
// install made its database (MadeByLast or MadeByStore). Can't tell: true.
func (e *Engine) AdminOther(id string) bool {
	a, ok := catalog.Get(id)
	if !ok || a.FirstLogin == nil || a.FirstLogin.Users {
		return false
	}
	st, err := e.stack()
	if err != nil {
		return true
	}
	made, _, by := e.firstAdminMade(a, st)
	return !made || (by != MadeByLast && by != MadeByStore)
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
// a value. It holds the tile's key, for the widget's label.
func envFileNote(a catalog.App, kept bool, vars map[string]bool) string {
	var parts []string
	if kept {
		parts = append(parts, "Kept from an earlier install.")
	}
	if w := a.Widget; w != nil {
		switch {
		case w.Typed != nil && vars[render.TileKeyVar]:
			parts = append(parts, render.TileKeyVar+": the tile's key, kept from before: if it still opens "+a.Name+"'s API, the tile shows numbers at once; not shown. Mode 0600.")
		case w.Typed != nil:
			parts = append(parts, render.TileKeyVar+": the tile's key, added later, when you save its Tile key on its Store page; not shown. Mode 0600.")
		default:
			parts = append(parts, render.TileKeyVar+": "+a.Name+"'s API key, read from its settings for the tile. Mode 0600; not shown.")
		}
	}
	if a.Widget == nil {
		parts = append(parts, "Its secrets, mode 0600; not shown.")
	}
	return strings.Join(parts, " ")
}

// secretFileChanges are the app's secret files, by name, for its review:
// its key and its first admin's password (never their values).
func (e *Engine) secretFileChanges(a catalog.App, st stack.Stack, ask bool, rel func(string) string) []FileChange {
	var out []FileChange
	dir := render.SecretsFolder(a, st)
	there := func(f string) bool { _, err := os.Lstat(filepath.Join(dir, f)); return err == nil }
	if a.KeyVar != "" {
		fc := FileChange{Path: rel(filepath.Join(dir, render.KeyFile)), Action: "new",
			Note: a.KeyVar + ": " + a.Name + "'s key, generated at its first install and never changed after; not shown."}
		if there(render.KeyFile) {
			fc.Action, fc.Note = "keep", "Kept from an earlier install. "+a.KeyVar+": "+a.Name+"'s key, kept as it is (it's never changed: its stored data needs it); not shown."
		}
		fc.Note += " Root's alone (0600, in a 0700 folder), mounted read-only into its container, whose FILE__" + a.KeyVar + " names it."
		out = append(out, fc)
	}
	if fl := a.FirstLogin; fl != nil && fl.Users {
		// Its login file, in its settings folder: shown by its full path
		// (it isn't in the stack's folder).
		fc := FileChange{Path: usersFile(a, st), Action: "new",
			Note: a.Name + "'s login (" + fl.User + "): the password you type at install, kept as its bcrypt hash; typed at install, not shown. Root's alone (0600, in its settings folder, root's 0700), which " + a.Name + " reads as root."}
		if !ask {
			fc.Action, fc.Note = "keep", "Kept from before, as it is: its login is there already, so no password is asked; not shown."
		}
		out = append(out, fc)
	} else if fl != nil {
		switch {
		case ask:
			fc := FileChange{Path: rel(filepath.Join(dir, render.PasswordFile)), Action: "new",
				Note: fl.PasswordVar + ": the first admin's password (" + fl.User + "), typed at install, not shown. Root's alone (0600), mounted into its container (FILE__" + fl.PasswordVar + ") for its first start only: " + a.Name + " uses it only when it makes its first admin, in a database without one."}
			if there(render.PasswordFile) {
				fc.Note += " It replaces the one an earlier install left."
			}
			out = append(out, fc)
		case there(render.PasswordFile):
			out = append(out, FileChange{Path: rel(filepath.Join(dir, render.PasswordFile)), Action: "keep",
				Note: "Kept from before, and not mounted: its admin account is there already, in its kept database; not shown."})
		}
	}
	return out
}
