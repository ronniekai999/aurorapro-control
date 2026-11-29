package page

// The install flow: an app's page shows the settings form (address,
// dashboard group, Uptime Kuma check); Review asks the engine what an install
// would do (files, content, checks, risks) and shows it; Install starts it
// and goes to the op's page, whose steps and log the page's script polls
// once a second while it runs; the result screen offers Open, the dashboard
// and Undo; Undo asks first, on a screen that lists what goes and what stays.
// Every POST passed the checks in page.go (the page's Origin, its token).

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

// opIDRE is the engine's op IDs: the start time, the kind and the app
// (engine.newOp), with "-2" and so on when two start in the same instant.
var opIDRE = regexp.MustCompile(`^[0-9]{8}T[0-9]{15}-(install|remove)-[a-z][a-z0-9-]{1,40}$`)

// hashRE is a review's hash (sha256, hex).
var hashRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// settingsForm is the settings form as it's drawn: its values, the groups
// to choose from, and what's wrong with what was sent.
type settingsForm struct {
	Subdomain string
	Group     string
	Kuma      bool
	Groups    []string
	Errors    map[string]string // "subdomain", "group"
	Locked    bool              // another op runs, or one needs the server: Review waits
}

// reviewView is a review as the page shows it.
type reviewView struct {
	engine.Review
	Host    string   // the address without https://
	More    []string // its risks the app's page doesn't list already
	Failing []engine.Check
	Rows    []reviewRow // what the install adds, at a glance
	Files   []fileView
}

// reviewRow is one line of the review's summary: a file, the tile, the check.
type reviewRow struct {
	Icon, Title, Detail string
	Note                string
	Count               int // lines, for a new file
}

// fileView is one file the install writes, with its content when shown.
type fileView struct {
	engine.FileChange
	Open bool // shown open (the compose file and the route)
}

// notice is a note on the app's or the undo's page: an op already running,
// one that needs the server, or the engine refusing.
type notice struct {
	Tone     string // "warn" or "bad"
	Title    string
	Message  string
	Detail   string // the engine's own words
	Link     string // e.g. the running op's page
	LinkText string
	Commands []string // to run on the server
}

// undoView is what an undo takes out and keeps.
type undoView struct {
	Container, Route, Compose, Env string
	Address, Host, AppData, Group  string
	Kuma                           bool
}

// opView is an op's page: its banner, steps and log.
type opView struct {
	ID, Kind, State   string
	Running           bool
	Tone              string // "run", "ok", "bad", "warn"
	Eyebrow, Headline string
	Lede              string
	Steps             []stepView
	Working           string // what it's doing now, while it runs
	Log               []logLine
	Error             string
	Warnings          []string
	Left              []string
	Commands          []string // to run on the server
	Host, Address     string
	Group             string
	StatusURL         string
	Started           time.Time
}

type stepView struct {
	Title  string `json:"title"`
	Detail string `json:"detail"`
}

type logLine struct {
	Text string `json:"text"`
	Tone string `json:"tone"` // "ok", "bad", "warn", "step", ""
}

// opStatus is the op's status for the page's script.
type opStatus struct {
	State   string     `json:"state"`
	Running bool       `json:"running"`
	Steps   []stepView `json:"steps"`
	Working string     `json:"working"`
	Log     []logLine  `json:"log"`
}

// findApp reads the catalog and finds the app the path names. When it
// can't, it has answered already (404, or the engine down).
func (p *Page) findApp(w http.ResponseWriter, r *http.Request) (*appView, int, bool) {
	apps, err := p.apps(r.Context())
	if err != nil {
		p.engineDown(w, r, err)
		return nil, 0, false
	}
	id := r.PathValue("id")
	for i := range apps {
		if apps[i].ID == id {
			return &apps[i], len(apps), true
		}
	}
	v := p.base(r, "Not in the catalog")
	v.Current, v.Count = "catalog", len(apps)
	v.Problem = &problem{Code: 404, Kind: "Not in the catalog", Title: "That app isn't in the catalog",
		Message: "The Store installs the apps in its own catalog only. This one isn't there, or its name is spelled differently."}
	p.render(w, http.StatusNotFound, "problem", v)
	return nil, 0, false
}

// state is what the engine is doing: the op running now (the engine shows
// one it still holds as running), and an op that needs the server (one a
// restart cut off, or whose put-back failed), which stops new ones.
func (p *Page) state(ctx context.Context) (running, attention *engine.Op, err error) {
	ops, err := p.Engine.Activity(ctx)
	if err != nil {
		return nil, nil, err
	}
	for i := range ops {
		switch ops[i].State {
		case "running":
			if running == nil {
				running = &ops[i]
			}
		case "interrupted", "rollback_failed":
			if attention == nil {
				attention = &ops[i]
			}
		}
	}
	return running, attention, nil
}

func opLink(op *engine.Op) string { return "/apps/" + op.App + "/ops/" + op.ID }

func verb(kind string) string {
	if kind == "remove" {
		return "undo"
	}
	return "install"
}

func busyNotice(op *engine.Op, apps map[string]string, current string) *notice {
	name := apps[op.App]
	if name == "" {
		name = op.App
	}
	what := "installing " + name
	if op.Kind == "remove" {
		what = "undoing " + name + "'s install"
	}
	title := "Another Store operation is running"
	if op.App == current {
		title = sentence(what) + " now"
	}
	return &notice{Tone: "warn", Title: title,
		Message: "The engine is " + what + ", started " + op.Started.Local().Format("15:04") + ". It runs one operation at a time, so this waits until that one ends.",
		Link:    opLink(op), LinkText: "See its steps"}
}

func attentionNotice(op *engine.Op) *notice {
	return &notice{Tone: "bad", Title: "An earlier operation didn't end cleanly",
		Message: "Its " + verb(op.Kind) + " of " + op.App + " " + map[string]string{
			"interrupted":     "stopped before it ended (the engine stopped during it)",
			"rollback_failed": "failed, and putting things back didn't finish",
		}[op.State] + ". New installs and undos wait until it's put back. Look at it, then put it back, on the server:",
		Commands: []string{"aurora-store status " + op.ID, "aurora-store recover"},
		Link:     opLink(op), LinkText: "See what it did"}
}

// names maps the catalog's IDs to names, for notices about other apps.
func (p *Page) names(ctx context.Context) map[string]string {
	out := map[string]string{}
	if cat, err := p.Engine.Catalog(ctx); err == nil {
		for _, a := range cat {
			out[a.ID] = a.Name
		}
	}
	return out
}

// app draws an app's page: its settings form, or what's installed,
// with whatever the engine is doing. A running op for this app shows as its
// live steps instead.
func (p *Page) app(w http.ResponseWriter, r *http.Request) {
	a, count, ok := p.findApp(w, r)
	if !ok {
		return
	}
	running, attention, err := p.state(r.Context())
	if err != nil {
		p.engineDown(w, r, err)
		return
	}
	if running != nil && running.App == a.ID {
		p.showOp(w, r, a, count, running.ID)
		return
	}
	v := p.appBase(r, a, count)
	if !a.Installed {
		form, err := p.defaultForm(r.Context(), a)
		if err != nil {
			p.engineDown(w, r, err)
			return
		}
		v.Form = form
	}
	p.withState(r.Context(), &v, running, attention)
	p.render(w, http.StatusOK, "app", v)
}

func (p *Page) appBase(r *http.Request, a *appView, count int) view {
	v := p.base(r, a.Name)
	v.Current, v.Count, v.App = "catalog", count, a
	return v
}

// withState adds the notices for an op running or one that needs the
// server, and locks what they stop.
func (p *Page) withState(ctx context.Context, v *view, running, attention *engine.Op) {
	if running != nil {
		current := ""
		if v.App != nil {
			current = v.App.ID
		}
		v.Notices = append(v.Notices, *busyNotice(running, p.names(ctx), current))
	}
	if attention != nil {
		v.Notices = append(v.Notices, *attentionNotice(attention))
	}
	v.Locked = running != nil || attention != nil
	if v.Form != nil {
		v.Form.Locked = running != nil
	}
}

func (p *Page) defaultForm(ctx context.Context, a *appView) (*settingsForm, error) {
	groups, err := p.Engine.Groups(ctx)
	if err != nil {
		return nil, err
	}
	return &settingsForm{Subdomain: a.Defaults.Subdomain, Group: a.Defaults.Group, Kuma: a.Defaults.Kuma, Groups: groups}, nil
}

// readForm reads the settings a form sent and checks them as the engine
// will (catalog.Settings.Validate), field by field.
func (p *Page) readForm(ctx context.Context, r *http.Request) (catalog.Settings, *settingsForm, error) {
	groups, err := p.Engine.Groups(ctx)
	if err != nil {
		return catalog.Settings{}, nil, err
	}
	f := &settingsForm{
		Subdomain: strings.ToLower(strings.TrimSpace(r.PostFormValue("subdomain"))),
		Group:     r.PostFormValue("group"),
		Kuma:      r.PostFormValue("kuma") == "on",
		Groups:    groups,
		Errors:    map[string]string{},
	}
	s := catalog.Settings{Subdomain: f.Subdomain, Group: f.Group, Kuma: f.Kuma}
	if err := (catalog.Settings{Subdomain: f.Subdomain, Group: catalog.Groups[0]}).Validate(); err != nil {
		f.Errors["subdomain"] = sentence(err.Error()) + "."
	}
	known := false
	for _, g := range groups {
		known = known || g == f.Group
	}
	if !known {
		f.Errors["group"] = "Choose one of the dashboard's groups."
	}
	return s, f, nil
}

// review shows what an install with the form's settings would do. It
// changes nothing; the engine runs its checks.
func (p *Page) review(w http.ResponseWriter, r *http.Request) {
	a, count, ok := p.findApp(w, r)
	if !ok {
		return
	}
	if a.Installed {
		http.Redirect(w, r, "/apps/"+a.ID, http.StatusSeeOther)
		return
	}
	s, form, err := p.readForm(r.Context(), r)
	if err != nil {
		p.engineDown(w, r, err)
		return
	}
	v := p.appBase(r, a, count)
	v.Form = form
	running, attention, err := p.state(r.Context())
	if err != nil {
		p.engineDown(w, r, err)
		return
	}
	p.withState(r.Context(), &v, running, attention)
	if len(form.Errors) > 0 || running != nil {
		p.render(w, http.StatusOK, "app", v)
		return
	}
	rv, err := p.Engine.Review(r.Context(), a.ID, s, signedIn(r))
	if err != nil {
		if !p.engineRefused(w, r, &v, err, "The engine didn't review it") {
			return
		}
		p.render(w, http.StatusOK, "app", v)
		return
	}
	v.Review = newReview(rv, a)
	p.render(w, http.StatusOK, "app", v)
}

// engineRefused handles an engine error on the app's or the undo's page: the page
// switched off, or the engine down, answer themselves (false); a refusal
// (busy, settings, the server changed) becomes a notice (true).
func (p *Page) engineRefused(w http.ResponseWriter, r *http.Request, v *view, err error, title string) bool {
	var ae *api.Error
	if !errors.As(err, &ae) || ae.Reason == api.ReasonPageOff || ae.Status >= 500 {
		p.engineDown(w, r, err)
		return false
	}
	p.logf("engine refused: %q", ae.Message)
	n := notice{Tone: "bad", Title: title, Message: "Nothing was changed. The engine said:", Detail: ae.Message}
	if ae.Status == http.StatusConflict {
		n = notice{Tone: "warn", Title: "Another Store operation is running", Message: "The engine runs one operation at a time, so this waits until that one ends. Nothing was changed.", Detail: ae.Message}
	}
	v.Notices = append(v.Notices, n)
	return true
}

func newReview(rv engine.Review, a *appView) *reviewView {
	out := &reviewView{Review: rv, Host: strings.TrimPrefix(rv.Address, "https://")}
	listed := map[string]bool{}
	for _, r := range a.Risks {
		listed[r] = true
	}
	for _, r := range rv.Risks {
		if !listed[r] {
			out.More = append(out.More, r)
		}
	}
	for _, c := range rv.Checks {
		if !c.OK {
			out.Failing = append(out.Failing, c)
		}
	}
	for _, f := range rv.Files {
		row := reviewRow{Icon: "file", Title: "New file", Detail: f.Path, Count: len(f.Lines)}
		switch {
		case strings.HasSuffix(f.Path, "/compose.yaml"):
			row = reviewRow{Icon: "file", Title: "New compose file", Detail: f.Path, Count: len(f.Lines)}
		case strings.HasSuffix(f.Path, ".caddy"):
			row = reviewRow{Icon: "globe", Title: "New Caddy route", Detail: f.Path, Count: len(f.Lines)}
		case strings.HasSuffix(f.Path, "/.env") && f.Action == "keep":
			row = reviewRow{Icon: "key", Title: "Its keys, kept from before", Detail: f.Path, Note: f.Note}
		case strings.HasSuffix(f.Path, "/.env"):
			row = reviewRow{Icon: "key", Title: "Its keys (not shown)", Detail: f.Path, Note: f.Note}
		case strings.HasSuffix(f.Path, "/store.json"):
			row = reviewRow{Icon: "record", Title: "The Store's record", Detail: f.Path}
		}
		out.Rows = append(out.Rows, row)
		if len(f.Lines) > 0 {
			out.Files = append(out.Files, fileView{FileChange: f, Open: !strings.HasSuffix(f.Path, "/store.json")})
		}
	}
	out.Rows = append(out.Rows, reviewRow{Icon: "grid", Title: "Dashboard tile", Detail: rv.Settings.Group + " → " + a.Name + ", from its labels"})
	if rv.Settings.Kuma {
		out.Rows = append(out.Rows, reviewRow{Icon: "pulse", Title: "Uptime Kuma check", Detail: "HTTP · " + out.Host})
	}
	if rv.AppDataKept {
		out.Rows = append(out.Rows, reviewRow{Icon: "folder", Title: "Settings folder, kept from before", Detail: rv.AppData + " (it starts with those settings)"})
	} else {
		out.Rows = append(out.Rows, reviewRow{Icon: "folder", Title: "New settings folder", Detail: rv.AppData})
	}
	return out
}

// install starts the install, as reviewed, and goes to its op's page.
func (p *Page) install(w http.ResponseWriter, r *http.Request) {
	a, count, ok := p.findApp(w, r)
	if !ok {
		return
	}
	if a.Installed {
		http.Redirect(w, r, "/apps/"+a.ID, http.StatusSeeOther)
		return
	}
	s, form, err := p.readForm(r.Context(), r)
	if err != nil {
		p.engineDown(w, r, err)
		return
	}
	hash := r.PostFormValue("hash")
	if len(form.Errors) > 0 || !hashRE.MatchString(hash) {
		v := p.appBase(r, a, count)
		v.Form = form
		v.Notices = append(v.Notices, notice{Tone: "bad", Title: "That install didn't come from a review", Message: "Review the settings first; Install starts only what a review showed. Nothing was changed."})
		p.render(w, http.StatusOK, "app", v)
		return
	}
	op, err := p.Engine.Install(r.Context(), a.ID, s, hash, signedIn(r))
	if err != nil {
		v := p.appBase(r, a, count)
		v.Form = form
		if p.engineRefused(w, r, &v, err, "The install didn't start") {
			p.render(w, http.StatusOK, "app", v)
		}
		return
	}
	p.logf("install started: %q", op)
	http.Redirect(w, r, "/apps/"+a.ID+"/ops/"+op, http.StatusSeeOther)
}

// undoConfirm asks before an undo: what goes, what stays, one button.
func (p *Page) undoConfirm(w http.ResponseWriter, r *http.Request) {
	a, count, ok := p.findApp(w, r)
	if !ok {
		return
	}
	if !a.Installed {
		http.Redirect(w, r, "/apps/"+a.ID, http.StatusSeeOther)
		return
	}
	running, attention, err := p.state(r.Context())
	if err != nil {
		p.engineDown(w, r, err)
		return
	}
	v := p.undoBase(r, a, count)
	p.withState(r.Context(), &v, running, attention)
	p.render(w, http.StatusOK, "undo", v)
}

func (p *Page) undoBase(r *http.Request, a *appView, count int) view {
	v := p.appBase(r, a, count)
	v.Title = "Undo " + a.Name
	v.Undo = &undoView{
		Container: a.ID, Route: "caddy-apps/" + a.ID + ".caddy", Compose: "apps/" + a.ID + "/compose.yaml", Env: "apps/" + a.ID + "/.env",
		Address: a.Address, Host: a.Host, AppData: a.AppData, Group: a.Group, Kuma: a.Kuma,
	}
	return v
}

// remove starts the undo and goes to its op's page.
func (p *Page) remove(w http.ResponseWriter, r *http.Request) {
	a, count, ok := p.findApp(w, r)
	if !ok {
		return
	}
	if !a.Installed {
		http.Redirect(w, r, "/apps/"+a.ID, http.StatusSeeOther)
		return
	}
	op, err := p.Engine.Remove(r.Context(), a.ID, signedIn(r))
	if err != nil {
		v := p.undoBase(r, a, count)
		if p.engineRefused(w, r, &v, err, "The undo didn't start") {
			p.render(w, http.StatusOK, "undo", v)
		}
		return
	}
	p.logf("undo started: %q", op)
	http.Redirect(w, r, "/apps/"+a.ID+"/ops/"+op, http.StatusSeeOther)
}

// opPage shows an op: live while it runs, its result once it has ended.
func (p *Page) opPage(w http.ResponseWriter, r *http.Request) {
	a, count, ok := p.findApp(w, r)
	if !ok {
		return
	}
	p.showOp(w, r, a, count, r.PathValue("op"))
}

func (p *Page) showOp(w http.ResponseWriter, r *http.Request, a *appView, count int, id string) {
	st, ok := p.readOp(w, r, a, id)
	if !ok {
		return
	}
	v := p.appBase(r, a, count)
	v.Op = newOpView(st, a, p.Settings.Domain)
	v.Title = v.Op.Headline
	p.render(w, http.StatusOK, "op", v)
}

// readOp reads op id, which must be one of a's. When it can't, it has
// answered already.
func (p *Page) readOp(w http.ResponseWriter, r *http.Request, a *appView, id string) (api.OpStatus, bool) {
	if !opIDRE.MatchString(id) {
		p.notFound(w, r)
		return api.OpStatus{}, false
	}
	st, err := p.Engine.Op(r.Context(), id)
	var ae *api.Error
	switch {
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		p.notFound(w, r)
		return api.OpStatus{}, false
	case err != nil:
		p.engineDown(w, r, err)
		return api.OpStatus{}, false
	case st.App != a.ID:
		p.notFound(w, r)
		return api.OpStatus{}, false
	}
	return st, true
}

// opStatusJSON is an op's status for the page's script, which polls it once
// a second while the op runs.
func (p *Page) opStatusJSON(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("op")
	fail := func(code int) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = w.Write([]byte(`{"error":"` + http.StatusText(code) + `"}`))
	}
	if !opIDRE.MatchString(id) {
		fail(http.StatusNotFound)
		return
	}
	st, err := p.Engine.Op(r.Context(), id)
	var ae *api.Error
	switch {
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		fail(http.StatusNotFound)
		return
	case err != nil:
		p.logf("engine: %q", err.Error())
		fail(http.StatusServiceUnavailable)
		return
	case st.App != r.PathValue("id"):
		fail(http.StatusNotFound)
		return
	}
	steps, working, log := stepsAndLog(st)
	b, _ := json.Marshal(opStatus{State: st.State, Running: st.State == "running", Steps: steps, Working: working, Log: log})
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(b)
}

// stepsAndLog are an op's steps (each split at ": " into a title and a
// detail), what it's doing now (its last "→" line, while it runs), and its
// log lines with a tone each.
func stepsAndLog(st api.OpStatus) ([]stepView, string, []logLine) {
	steps := []stepView{}
	for _, s := range st.Steps {
		title, detail, _ := strings.Cut(s.Name, ": ")
		steps = append(steps, stepView{Title: title, Detail: detail})
	}
	log := []logLine{}
	working := ""
	for _, l := range st.Log {
		text := l
		if len(l) > 9 && l[2] == ':' && l[5] == ':' && l[8] == ' ' {
			text = l[9:] // the engine stamps each line HH:MM:SS
		}
		tone := ""
		switch {
		case strings.HasPrefix(text, "✓"):
			tone, working = "ok", ""
		case strings.HasPrefix(text, "✗"):
			tone, working = "bad", ""
		case strings.HasPrefix(text, "!"):
			tone = "warn"
		case strings.HasPrefix(text, "→"):
			tone = "step"
			working = strings.TrimSpace(strings.TrimPrefix(text, "→"))
		}
		log = append(log, logLine{Text: l, Tone: tone})
	}
	switch {
	case st.State != "running":
		working = ""
	case working == "":
		working = "Working on the next step"
	case strings.HasPrefix(working, "install ") || strings.HasPrefix(working, "remove "):
		working = "Starting" // the op's first line: what it is and where it came from
	default:
		working = sentence(working)
	}
	return steps, working, log
}

func newOpView(st api.OpStatus, a *appView, domain string) *opView {
	v := &opView{ID: st.ID, Kind: st.Kind, State: st.State, Running: st.State == "running",
		Error: st.Error, Warnings: st.Warnings, Left: st.Left, Group: st.Settings.Group,
		StatusURL: "/apps/" + a.ID + "/ops/" + st.ID + "/status", Started: st.Started}
	if st.Settings.Subdomain != "" {
		v.Host = st.Settings.Subdomain + "." + domain
		v.Address = "https://" + v.Host
	}
	v.Steps, v.Working, v.Log = stepsAndLog(st)
	server := []string{"aurora-store status " + st.ID, "aurora-store recover"}
	install := st.Kind == "install"
	switch st.State {
	case "running":
		v.Tone = "run"
		v.Eyebrow = "In progress"
		if install {
			v.Headline = "Installing " + a.Name
		} else {
			v.Headline = "Undoing " + a.Name + "'s install"
		}
		v.Lede = "Each step and the log show here as it goes. You can leave this page: it carries on, and " + a.Name + "'s page shows it until it ends."
	case "done":
		v.Tone = "ok"
		if install {
			v.Eyebrow, v.Headline = "Installed", a.Name+" is running"
		} else {
			v.Eyebrow, v.Headline = "Undone", a.Name+" is removed"
			v.Lede = "Its container, address, dashboard tile and Uptime Kuma check are gone. Its settings folder and .env (its keys) are kept, so installing it again picks up where it was."
		}
	case "rolled_back":
		v.Tone = "bad"
		if install {
			v.Eyebrow, v.Headline = "Not installed", "The install didn't finish"
			v.Lede = "A step failed, so everything the install had changed was put back: nothing of " + a.Name + " is left running. What failed is below."
		} else {
			v.Eyebrow, v.Headline = "Still installed", "The undo didn't finish"
			v.Lede = "A step failed, so everything the undo had changed was put back: " + a.Name + " is installed and running as before. What failed is below."
		}
	case "rollback_failed":
		v.Tone, v.Eyebrow, v.Headline = "bad", "Needs you on the server", "Putting things back didn't finish"
		v.Lede = "The " + verb(st.Kind) + " failed, and putting things back failed too. New installs and undos wait until it's put back. Look at it, then put it back, on the server:"
		v.Commands = server
	case "interrupted":
		v.Tone, v.Eyebrow, v.Headline = "warn", "Needs you on the server", "It stopped before it ended"
		v.Lede = "The engine stopped while this " + verb(st.Kind) + " ran (a restart?), and nothing is working on it now. New installs and undos wait until it's put back. Look at it, then put it back, on the server:"
		v.Commands = server
	case "abandoned":
		v.Tone, v.Eyebrow, v.Headline = "warn", "Set aside", "This was set aside on the server"
		v.Lede = "It didn't end cleanly, and it was looked at and set aside on the server; nothing more runs on it."
	default:
		v.Tone, v.Eyebrow, v.Headline = "warn", st.State, "The engine says: "+st.State
	}
	return v
}
