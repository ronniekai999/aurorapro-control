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
// An update's and an apply-settings' app is the update list's entry
// (container updates 1.2c), which may be outside the catalog.
var opIDRE = regexp.MustCompile(`^[0-9]{8}T[0-9]{15}-(install|remove|tilekey|update|apply_settings)-[a-z][a-z0-9-]{1,40}$`)

// entryKind says an op is of an entry on the update list, not an app's
// install: an update or an apply-settings.
func entryKind(kind string) bool { return kind == "update" || kind == "apply_settings" }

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
	Host    string         // the address without https://
	More    []string       // its risks the app's page doesn't list already
	Shown   []engine.Check // its checks as the page shows them (heldBack)
	Failing []engine.Check
	Rows    []reviewRow // what the install adds, at a glance
	Files   []fileView
	// AgainHint, for a first admin's password asked again over a database
	// already there, is what the password's form says first: an admin
	// already in that database is kept, and which it is, as far as the
	// review can say.
	AgainHint string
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
	PutBack           []putBackView // what a failed op took back, in the order it did
	BringsUp          bool          // PutBack is an apply-settings' settings_up, which brings its app up
	PutBackHead       string        // PutBack's heading
	PutBackDone       bool          // something in PutBack was done
	Commands          []string      // to run on the server
	Current           bool          // its app is installed by this op (Open and Undo are offered)
	Host, Address     string
	Group             string
	StatusURL         string
	Started           time.Time
	ZoneLine          string // what zone the log's times are in
	// Next is what to do now that an install is done: how to sign in to an
	// app whose first admin it made, and how its tile gets its numbers.
	Next []string
	// TileKey: the next step is the app's Tile key form (a link to it).
	TileKey bool
}

// putBackView is one change a failed op took back.
type putBackView struct {
	Title, Detail string
	Done          bool
}

var putBackTitles = map[string]string{
	"remove_file":  "Removed the new file",
	"remove_key":   "Its new key: taken out, or kept if its database was made with it",
	"remove_login": "Removed the new login file",
	"restore_file": "Put the file back",
	"remove_dir":   "Removed the new folder",
	"compose_down": "Stopped and removed the container",
	"compose_up":   "Started the container again",
	"caddy_reload": "Caddy reloaded",
	"put_back":     "Put the old image and its databases back",
	"settings_up":  "Brought it up with what its compose files name",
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

// lookupApp finds App ID id, with the nav's counts: a catalog app, or an
// installed draft (found by its record's draft id; installedDraftView). nil:
// neither.
func (p *Page) lookupApp(ctx context.Context, id string) (*appView, navCounts, error) {
	apps, recs, nav, err := p.apps(ctx)
	if err != nil {
		return nil, noCounts, err
	}
	for i := range apps {
		if apps[i].ID == id {
			return &apps[i], nav, nil
		}
	}
	for _, rec := range recs {
		if rec.App == id && isDraftRecord(rec) {
			a := p.installedDraftView(ctx, rec, nil)
			return &a, nav, nil
		}
	}
	return nil, nav, nil
}

// findApp finds the app the path names (lookupApp). When it can't, it has
// answered already (404, or the engine down).
func (p *Page) findApp(w http.ResponseWriter, r *http.Request) (*appView, navCounts, bool) {
	a, nav, err := p.lookupApp(r.Context(), r.PathValue("id"))
	if err != nil {
		p.engineDown(w, r, err)
		return nil, noCounts, false
	}
	if a == nil {
		p.notInCatalog(w, r, nav)
		return nil, noCounts, false
	}
	return a, nav, true
}

func (p *Page) notInCatalog(w http.ResponseWriter, r *http.Request, nav navCounts) {
	v := p.base(r, "Not in the catalog")
	v.Current, v.Nav = "catalog", nav
	v.Problem = &problem{Code: 404, Kind: "Not in the catalog", Title: "That app isn't in the catalog",
		Message: "The Store installs the apps in its own catalog, and the drafts on its catalog's page. This one is neither, or its name is spelled differently."}
	p.render(w, r, http.StatusNotFound, "problem", v)
}

// state is what the engine is doing: the op running now (the engine shows
// one it still holds as running), and an op that needs the server (one a
// restart cut off, or whose put-back failed), which stops new ones.
func (p *Page) state(ctx context.Context) (running, attention *engine.Op, err error) {
	ops, err := p.activity(ctx)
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
	switch kind {
	case "install":
		return "install"
	case "remove":
		return "undo"
	case "tilekey":
		return "tile key's save"
	case "update":
		return "update"
	case "apply_settings":
		return "settings change"
	}
	return "operation" // a kind this page doesn't know yet: never an install
}

func busyNotice(op *engine.Op, apps map[string]string, current string, z zone) *notice {
	name := apps[op.App]
	if name == "" {
		name = op.App
	}
	what := "running an operation on " + name // a kind this page doesn't know yet
	switch op.Kind {
	case "install":
		what = "installing " + name
	case "remove":
		what = "undoing " + name + "'s install"
	case "tilekey":
		what = "saving " + name + "'s tile key"
	case "update":
		what = "updating " + name
		if op.Error != "" {
			// Its put-back, live or recover's (PR #51's review).
			what = "putting " + name + "'s update back"
		}
	case "apply_settings":
		what = "applying " + name + "'s settings"
	}
	title := "Another Store operation is running"
	if op.App == current {
		title = sentence(what) + " now"
	}
	return &notice{Tone: "warn", Title: title,
		Message: "The engine is " + what + ", started " + z.Clock(op.Started) + ". It runs one operation at a time, so this waits until that one ends.",
		Link:    opLink(op), LinkText: "See its steps"}
}

// opWhat names an op in a sentence: "install of bazarr".
func opWhat(op *engine.Op) string {
	switch op.Kind {
	case "install":
		return "install of " + op.App
	case "remove":
		return "undo of " + op.App + "'s install"
	case "tilekey":
		return "saving of " + op.App + "'s tile key"
	case "update":
		return "update of " + op.App
	case "apply_settings":
		return "settings change for " + op.App
	}
	return "operation on " + op.App // a kind this page doesn't know yet
}

func attentionNotice(op *engine.Op) *notice {
	then := ". New installs and undos wait until it's put back. Look at it, then put it back, on the server:"
	commands := []string{"aurora-store status " + op.ID, "aurora-store recover"}
	switch {
	case op.Kind == "apply_settings":
		// Recover ends it done, bringing the app up with its new settings
		// as best it can: nothing is put back (PR #51's review).
		then = ". New installs and undos wait until recover has ended it. Look at it, then run recover, on the server:"
	case op.Kind == "update" && op.State == "rollback_failed" && op.Update.NewRanUncopied():
		// Its new version ran before its copies were complete: recover would
		// only stop it again, so it's set aside (engine leaveNewRan; PR #51's
		// review, round 3).
		then = ". Its new version ran on its files before their copies were complete, so the Store won't start the old version on them. New installs and undos wait until it's set aside. Look at it, then set it aside on the server, and start the new version or put back your own backup of its files:"
		commands = []string{"aurora-store status " + op.ID, "aurora-store abandon " + op.ID}
	case op.Kind == "update":
		// Recover can't put back every update (one whose new version ran
		// before its copies were complete is abandoned): its status says.
		then = ". New installs and undos wait until it's dealt with. Look at it on the server; its status says what to run (usually recover):"
	}
	return &notice{Tone: "bad", Title: "An earlier operation didn't end cleanly",
		Message: "Its " + opWhat(op) + " " + map[string]string{
			"interrupted":     "stopped before it ended (the engine stopped during it)",
			"rollback_failed": "failed, and putting things back didn't finish",
		}[op.State] + then,
		Commands: commands,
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
	a, nav, ok := p.findApp(w, r)
	if !ok {
		return
	}
	running, attention, err := p.state(r.Context())
	if err != nil {
		p.engineDown(w, r, err)
		return
	}
	if running != nil && running.App == a.ID {
		p.showOp(w, r, a, nav, running.ID)
		return
	}
	v := p.appBase(r, a, nav)
	if !a.Installed {
		form, err := p.defaultForm(r.Context(), a)
		if err != nil {
			p.engineDown(w, r, err)
			return
		}
		v.Form = form
	}
	p.withState(r.Context(), &v, running, attention)
	p.render(w, r, http.StatusOK, "app", v)
}

func (p *Page) appBase(r *http.Request, a *appView, nav navCounts) view {
	v := p.base(r, a.Name)
	v.Current, v.Nav, v.App = "catalog", nav, a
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
		v.Notices = append(v.Notices, *busyNotice(running, p.names(ctx), current, p.zone(ctx)))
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
	g, err := p.Engine.Groups(ctx)
	if err != nil {
		return nil, err
	}
	p.noteZone(g.TimeZone, true)
	return &settingsForm{Subdomain: a.Defaults.Subdomain, Group: a.Defaults.Group, Kuma: a.Defaults.Kuma, Groups: g.Groups}, nil
}

// readForm reads the settings a form sent and checks them as the engine
// will (catalog.Settings.Validate), field by field.
func (p *Page) readForm(ctx context.Context, r *http.Request) (catalog.Settings, *settingsForm, error) {
	g, err := p.Engine.Groups(ctx)
	if err != nil {
		return catalog.Settings{}, nil, err
	}
	p.noteZone(g.TimeZone, true)
	groups := g.Groups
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
	a, nav, ok := p.findApp(w, r)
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
	v := p.appBase(r, a, nav)
	v.Form = form
	running, attention, err := p.state(r.Context())
	if err != nil {
		p.engineDown(w, r, err)
		return
	}
	p.withState(r.Context(), &v, running, attention)
	if len(form.Errors) > 0 || running != nil {
		p.render(w, r, http.StatusOK, "app", v)
		return
	}
	rv, err := p.Engine.Review(r.Context(), a.ID, s, signedIn(r))
	if err != nil {
		if !p.engineRefused(w, r, &v, err, "The engine didn't review it") {
			return
		}
		p.render(w, r, http.StatusOK, "app", v)
		return
	}
	v.Review = newReview(rv, a)
	p.render(w, r, http.StatusOK, "app", v)
}

// maybeStarted answers an install or remove whose answer didn't come (the
// engine didn't answer in time, the connection broke, or it failed on its
// side): the op may have started all the same, so the page can't say
// nothing changed. It points to the app's page, which shows the op if it
// did (a draft's: the draft's page before its install, the Activity tab
// for its undo). A refusal (4xx) or the page switched off are
// engineRefused's.
func (p *Page) maybeStarted(w http.ResponseWriter, r *http.Request, a *appView, nav navCounts, err error, what string) bool {
	var ae *api.Error
	if errors.As(err, &ae) && (ae.Status < 500 || ae.Reason == api.ReasonPageOff) {
		return false
	}
	p.logEngine(err)
	// The nav shows the catalog's and the installed counts read before the
	// install or remove was sent. The activity's isn't asked for: the
	// engine has just not answered, and asking again could keep this screen
	// waiting as long.
	v := p.appBase(r, a, nav)
	v.quiet = true
	v.Title = "No answer from the engine"
	shows, back, backText := a.Name+"'s page shows its live steps if it did.", "/apps/"+a.ID, "Go to "+a.Name+"'s page"
	switch {
	case a.DraftID != "" && !a.Installed:
		// No page of the app's until its record is written: the draft's says
		// it's being installed, with the way to its steps.
		shows, back, backText = "The draft's page says so if it did.", "/drafts/"+a.DraftID, "Go to the draft's page"
	case a.DraftID != "":
		// An installed draft's page goes once it's undone.
		shows, back, backText = "The Activity tab shows it if it did.", "/activity", "See the activity"
	}
	v.Problem = &problem{Code: 504, Kind: "No answer", Title: "The engine didn't say whether the " + what + " started",
		Message: "Its answer didn't come back, so the " + what + " may have started anyway, or not at all. " + shows + " Nothing more was sent from here.",
		Hint:    "aurora-store activity", HintSays: "On the server, the latest operations",
		Back: back, BackText: backText}
	p.render(w, r, http.StatusGatewayTimeout, "problem", v)
	return true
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
	p.logf("engine refused: %d %s", ae.Status, ae.Reason) // never its words: they can quote the server's files
	n := notice{Tone: "bad", Title: title, Message: "Nothing was changed. The engine said:", Detail: shownRefusal(ae.Message)}
	// A 409 with no reason is an op running; a draft's 409s carry theirs
	// (installing, discarded, expired: the engine's words say which).
	if ae.Status == http.StatusConflict && ae.Reason == "" {
		n = notice{Tone: "warn", Title: "Another Store operation is running", Message: "The engine runs one operation at a time, so this waits until that one ends. Nothing was changed."}
	}
	v.Notices = append(v.Notices, n)
	return true
}

// heldBack is a check's detail as the page shows it. The Caddy and compose
// checks' details are those programs' own last line, which can quote the
// stack's settings, so the page says where to see them instead, as
// install.sh does.
// A draft is reviewed on the page only (the command line refuses one), so
// for a draft (draft true) it names no command.
func heldBack(c engine.Check, app string, draft bool) string {
	if c.OK || c.Detail == "" {
		return c.Detail
	}
	where := "; on the server: stack review " + app
	if draft {
		where = ""
	}
	switch {
	case strings.HasPrefix(c.Name, "Caddy config valid"):
		return "Caddy refused the route. Its reason isn't shown here (it can quote the stack's settings)" + where
	case strings.HasPrefix(c.Name, "Compose file valid"):
		return "Docker compose refused the file. Its reason isn't shown here (it can quote the stack's settings)" + where
	}
	return c.Detail
}

// shownRefusal is an engine refusal as the page shows it: an install whose
// checks no longer pass names them with their details, which are held back.
func shownRefusal(msg string) string {
	if strings.HasPrefix(msg, "the review's checks don't pass") {
		return "the review's checks don't pass now; review it again to see which"
	}
	return msg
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
		c.Detail = heldBack(c, a.ID, a.DraftID != "")
		out.Shown = append(out.Shown, c)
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
		case strings.Contains(f.Path, "/secrets/"):
			title := "Its first admin's password (not shown)"
			if strings.HasSuffix(f.Path, "/secrets/app_key") {
				title = "Its key (not shown)"
			}
			if f.Action == "keep" {
				title = strings.Replace(title, " (not shown)", ", kept from before", 1)
			}
			row = reviewRow{Icon: "lock", Title: title, Detail: f.Path, Note: f.Note}
		case strings.HasSuffix(f.Path, "/.env"):
			// An app whose tile key is typed here keeps only that in its
			// .env (its other secrets are files of their own, above).
			title := "Its keys"
			if a.TileKey != "" {
				title = "Its tile key"
			}
			if f.Action == "keep" {
				title += ", kept from before"
			} else {
				title += " (not shown)"
			}
			row = reviewRow{Icon: "key", Title: title, Detail: f.Path, Note: f.Note}
		case strings.HasSuffix(f.Path, "/store.json"):
			row = reviewRow{Icon: "record", Title: "The Store's record", Detail: f.Path}
		}
		out.Rows = append(out.Rows, row)
		if len(f.Lines) > 0 {
			out.Files = append(out.Files, fileView{FileChange: f, Open: !strings.HasSuffix(f.Path, "/store.json")})
		}
	}
	if fa := rv.FirstAdmin; fa != nil {
		switch {
		case fa.Ask && fa.File != "":
			out.Rows = append(out.Rows, reviewRow{Icon: "lock", Title: "Its login", Detail: fa.User + ", with the password you type below", Note: "Typed at install, not shown. Only its bcrypt hash is kept, in " + fa.File + " (root's alone), which " + a.Name + " reads; the password itself goes nowhere."})
		case fa.Ask:
			note := "Typed at install, not shown. It goes into apps/" + a.ID + "/secrets/admin_password only (root's), and its container gets it for its first start only, so " + a.Name + " can make its first admin with it."
			detail := fa.User + ", with the password you type below"
			if fa.Again {
				// What the review found made the database there: what an
				// admin already in it is (engine FirstAdmin.MadeBy).
				switch fa.MadeBy {
				case engine.MadeByLast:
					note += " Its kept settings folder holds the database the first start of the last install that asked for this password made, but " + a.Name + " didn't say its first admin is made in it, so it's asked again. If " + a.Name + " made its admin then, that's " + fa.User + " with the password typed for that install: it keeps that account and doesn't use this one."
					detail = fa.User + ", with the password you type below, unless " + a.Name + " made it at the last install, with the password typed then"
					out.AgainHint = "Its settings folder already holds the database the last install that asked for this password made: if " + a.Name + " made its admin then, it keeps that account (" + fa.User + ", with the password typed for that install) and doesn't use the one you type here."
				case engine.MadeByStore:
					note += " Its kept settings folder holds a database an earlier install from the Store made, which the last install that asked for this password was asked again over, but " + a.Name + " didn't say its first admin is made in it, so it's asked again. If " + a.Name + " made its admin already, that's " + fa.User + " with the password typed for one of those installs: it keeps that account and doesn't use this one."
					detail = fa.User + ", with the password you type below, unless " + a.Name + " made it at an earlier install, with the password typed then"
					out.AgainHint = "Its settings folder already holds a database from earlier installs: if " + a.Name + " made its admin at one of them, it keeps that account (" + fa.User + ", with the password typed for that one) and doesn't use the one you type here."
				default:
					note += " Its kept settings folder already holds a database, but the Store's records don't show its admin was made in it (a first start stopped in the middle or whose app didn't confirm its admin, an install from before the Store checked, or a folder from elsewhere), so it's asked again. If that database already holds its admin account, " + a.Name + " keeps that account, with its login and password, and doesn't use this one."
					detail = fa.User + ", with the password you type below, unless its database already holds its admin account"
					out.AgainHint = "Its settings folder already holds a database: if that holds its admin account, " + a.Name + " keeps that account, with its login and password, and doesn't use the password you type here."
				}
			}
			out.Rows = append(out.Rows, reviewRow{Icon: "lock", Title: "Its first admin account", Detail: detail, Note: note})
		case fa.File != "":
			out.Rows = append(out.Rows, reviewRow{Icon: "lock", Title: "Its login, there already", Detail: fa.User + ", in " + fa.File + ", kept from before", Note: "No password is asked: it keeps the login and the password it has."})
		case fa.MadeBy == engine.MadeByUnknown:
			// The newest install that typed its password was asked again
			// over a database the Store can't say it made: its admin may be
			// one of its own, so no login is named.
			out.Rows = append(out.Rows, reviewRow{Icon: "lock", Title: "Its admin account, there already", Detail: "The one its kept database holds: " + fa.User + " if the Store made it (or what you changed it to), else one it held before the Store asked for its password",
				Note: "No password is asked: it keeps the account and the password it has. Its database was there before the last install that asked for its password, and the Store can't say what made it, so it can't name the login."})
		default:
			out.Rows = append(out.Rows, reviewRow{Icon: "lock", Title: "Its admin account, there already", Detail: fa.User + " (or what you changed it to), in its kept settings folder", Note: "No password is asked: it keeps the account and the password it has."})
		}
	}
	if a.Schedule != "" {
		out.Rows = append(out.Rows, reviewRow{Icon: "clock", Title: "Its schedule", Detail: sentence(a.Schedule)})
	}
	tile := rv.Settings.Group + " → " + a.Name + ", from its labels"
	if a.TileKey != "" {
		tile += "; its numbers once you save its Tile key"
	}
	out.Rows = append(out.Rows, reviewRow{Icon: "grid", Title: "Dashboard tile", Detail: tile})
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
	a, nav, ok := p.findApp(w, r)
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
		v := p.appBase(r, a, nav)
		v.Form = form
		v.Notices = append(v.Notices, notice{Tone: "bad", Title: "That install didn't come from a review", Message: "Review the settings first; Install starts only what a review showed. Nothing was changed."})
		p.render(w, r, http.StatusOK, "app", v)
		return
	}
	// The first admin's password, when the review asked for it: checked as
	// the engine will before it's sent; refused, the review is drawn again
	// with the field empty. It's never drawn, logged or kept here.
	password := ""
	if r.PostFormValue("admin") == "ask" {
		password = r.PostFormValue("password")
		why := ""
		check := catalog.CheckAdminPassword
		if app, ok := catalog.Get(a.ID); ok && app.FirstLogin != nil {
			check = app.FirstLogin.CheckPassword
		}
		switch err := check(password); {
		case password == "":
			why = "Type a password for its first admin."
		case err != nil:
			why = sentence(err.Error()) + "."
		case r.PostFormValue("password_again") != password:
			why = "The two passwords don't match. Type it again in both."
		}
		if why != "" {
			p.reviewAgain(w, r, a, nav, form, s, why)
			return
		}
	}
	op, err := p.Engine.Install(r.Context(), a.ID, s, hash, password, signedIn(r))
	if err != nil {
		if p.maybeStarted(w, r, a, nav, err, "install") {
			return
		}
		v := p.appBase(r, a, nav)
		v.Form = form
		if p.engineRefused(w, r, &v, err, "The install didn't start") {
			p.render(w, r, http.StatusOK, "app", v)
		}
		return
	}
	p.logf("install started: %q", op)
	http.Redirect(w, r, "/apps/"+a.ID+"/ops/"+op, http.StatusSeeOther)
}

// reviewAgain draws the review again (the engine's, asked afresh) with why
// the password typed with Install was refused, and its field empty.
func (p *Page) reviewAgain(w http.ResponseWriter, r *http.Request, a *appView, nav navCounts, form *settingsForm, s catalog.Settings, why string) {
	v := p.appBase(r, a, nav)
	v.Form = form
	running, attention, err := p.state(r.Context())
	if err != nil {
		p.engineDown(w, r, err)
		return
	}
	p.withState(r.Context(), &v, running, attention)
	rv, err := p.Engine.Review(r.Context(), a.ID, s, signedIn(r))
	if err != nil {
		if p.engineRefused(w, r, &v, err, "The engine didn't review it") {
			p.render(w, r, http.StatusOK, "app", v)
		}
		return
	}
	v.Review = newReview(rv, a)
	v.PasswordError = why
	// The field is at the review's foot, by Install: a notice up top says
	// why nothing started, and takes the reader there.
	v.Notices = append(v.Notices, notice{Tone: "bad", Title: "The install didn't start: its first admin's password wasn't taken",
		Message: why + " Nothing was changed. Type it again, twice, by Install at the foot of the review.", Link: "#first-admin", LinkText: "Go to the password"})
	p.render(w, r, http.StatusOK, "app", v)
}

// tileKey saves the key an installed app's tile needs, typed here: an op
// of the engine's own, whose page it goes to. The key is checked as the
// engine will first; refused, the app's page is drawn again with the field
// empty. It's never drawn, logged or kept here.
func (p *Page) tileKey(w http.ResponseWriter, r *http.Request) {
	a, nav, ok := p.findApp(w, r)
	if !ok {
		return
	}
	if !a.Installed || a.TileKey == "" {
		http.Redirect(w, r, "/apps/"+a.ID, http.StatusSeeOther)
		return
	}
	running, attention, err := p.state(r.Context())
	if err != nil {
		p.engineDown(w, r, err)
		return
	}
	v := p.appBase(r, a, nav)
	p.withState(r.Context(), &v, running, attention)
	// The key is for the install the form was drawn for: if the app was
	// installed again since, it asks again.
	if r.PostFormValue("install") != a.InstallOp {
		v.Notices = append(v.Notices, notice{Tone: "warn", Title: a.Name + "'s install changed since that screen",
			Message: "It was installed again since this page was drawn, so the key wasn't saved. Look at what's there now, then save it again."})
		p.render(w, r, http.StatusConflict, "app", v)
		return
	}
	key := strings.TrimSpace(r.PostFormValue("key"))
	switch {
	case key == "":
		v.TileKeyError = "Paste the key first."
	case !catalog.ValidTileKey(key):
		v.TileKeyError = "That isn't a key the Store takes: 16 to 256 letters, digits and |._~+/=-, with no spaces. Paste the whole key."
	case running != nil || attention != nil:
		// The notices say why; the engine would refuse it anyway.
	default:
		op, err := p.Engine.SaveTileKey(r.Context(), a.ID, key, signedIn(r))
		if err != nil {
			if p.maybeStarted(w, r, a, nav, err, "tile key's save") {
				return
			}
			if p.engineRefused(w, r, &v, err, "The tile key wasn't saved") {
				p.render(w, r, http.StatusOK, "app", v)
			}
			return
		}
		p.logf("tile key save started: %q", op)
		http.Redirect(w, r, "/apps/"+a.ID+"/ops/"+op, http.StatusSeeOther)
		return
	}
	p.render(w, r, http.StatusOK, "app", v)
}

// undoConfirm asks before an undo: what goes, what stays, one button.
func (p *Page) undoConfirm(w http.ResponseWriter, r *http.Request) {
	a, nav, ok := p.findApp(w, r)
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
	v := p.undoBase(r, a, nav)
	p.withState(r.Context(), &v, running, attention)
	p.render(w, r, http.StatusOK, "undo", v)
}

func (p *Page) undoBase(r *http.Request, a *appView, nav navCounts) view {
	v := p.appBase(r, a, nav)
	v.Title = "Undo " + a.Name
	v.Undo = &undoView{
		Container: a.ID, Route: "caddy-apps/" + a.ID + ".caddy", Compose: "apps/" + a.ID + "/compose.yaml", Env: "apps/" + a.ID + "/.env",
		Address: a.Address, Host: a.Host, AppData: a.AppData, Group: a.Group, Kuma: a.Kuma,
	}
	return v
}

// remove starts the undo and goes to its op's page.
func (p *Page) remove(w http.ResponseWriter, r *http.Request) {
	a, nav, ok := p.findApp(w, r)
	if !ok {
		return
	}
	if !a.Installed {
		http.Redirect(w, r, "/apps/"+a.ID, http.StatusSeeOther)
		return
	}
	// The undo is of the install its confirm described: if the app was
	// installed again since (by stack, say), it asks again.
	if r.PostFormValue("install") != a.InstallOp {
		running, attention, err := p.state(r.Context())
		if err != nil {
			p.engineDown(w, r, err)
			return
		}
		v := p.undoBase(r, a, nav)
		v.Notices = append(v.Notices, notice{Tone: "warn", Title: a.Name + "'s install changed since that screen",
			Message: "It was installed again since the undo screen was drawn, so nothing was undone. Look at what's there now, then undo it here if you still want to."})
		p.withState(r.Context(), &v, running, attention)
		p.render(w, r, http.StatusConflict, "undo", v)
		return
	}
	op, err := p.Engine.Remove(r.Context(), a.ID, signedIn(r))
	if err != nil {
		if p.maybeStarted(w, r, a, nav, err, "undo") {
			return
		}
		v := p.undoBase(r, a, nav)
		if p.engineRefused(w, r, &v, err, "The undo didn't start") {
			p.render(w, r, http.StatusOK, "undo", v)
		}
		return
	}
	p.logf("undo started: %q", op)
	http.Redirect(w, r, "/apps/"+a.ID+"/ops/"+op, http.StatusSeeOther)
}

// opPage shows an op: live while it runs, its result once it has ended. A
// draft's op whose app nothing else knows now (an install before its record
// is written, or one that failed; an undo once it's done) is found by the op
// itself (draftOpApp).
func (p *Page) opPage(w http.ResponseWriter, r *http.Request) {
	id, op := r.PathValue("id"), r.PathValue("op")
	a, nav, err := p.lookupApp(r.Context(), id)
	if err == nil && a == nil {
		a, err = p.draftOpApp(r.Context(), id, op)
	}
	if err == nil && a == nil {
		a, err = p.entryOpApp(r.Context(), id, op)
	}
	switch {
	case err != nil:
		p.engineDown(w, r, err)
	case a == nil:
		p.notInCatalog(w, r, nav)
	default:
		p.showOp(w, r, a, nav, op)
	}
}

// showOp draws an op's page, under the nav's Activity (as the mockup has
// its installed screen).
func (p *Page) showOp(w http.ResponseWriter, r *http.Request, a *appView, nav navCounts, id string) {
	st, ok := p.readOp(w, r, a, id)
	if !ok {
		return
	}
	v := p.appBase(r, a, nav)
	v.Current = "activity"
	v.Zone = p.zone(r.Context())
	v.Op = newOpView(st, a, p.Settings.Domain, v.Zone)
	v.Title = v.Op.Headline
	p.render(w, r, http.StatusOK, "op", v)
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
		p.logEngine(err)
		fail(http.StatusServiceUnavailable)
		return
	case st.App != r.PathValue("id"):
		fail(http.StatusNotFound)
		return
	}
	steps, working, log := stepsAndLog(st, p.zone(r.Context()))
	b, _ := json.Marshal(opStatus{State: st.State, Running: st.State == "running", Steps: steps, Working: working, Log: log})
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(b)
}

// stepsAndLog are an op's steps (each split at ": " into a title and a
// detail), what it's doing now (its last "→" line, while it runs), and its
// log lines with a tone each.
func stepsAndLog(st api.OpStatus, z zone) ([]stepView, string, []logLine) {
	steps := []stepView{}
	for _, s := range st.Steps {
		title, detail, _ := strings.Cut(s.Name, ": ")
		steps = append(steps, stepView{Title: title, Detail: detail})
	}
	log := []logLine{}
	working := ""
	stamps := logStamps{z: z, day: st.Started.UTC()}
	for _, l := range st.Log {
		text := l
		if len(l) > 9 && l[2] == ':' && l[5] == ':' && l[8] == ' ' {
			text = l[9:] // the engine stamps each line HH:MM:SS, in UTC
			l = stamps.shown(l[:8]) + " " + text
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
	case strings.HasPrefix(working, "install ") || strings.HasPrefix(working, "remove ") || strings.HasPrefix(working, "save the tile key ") ||
		strings.HasPrefix(working, "update ") || strings.HasPrefix(working, "apply "):
		working = "Starting" // the op's first line: what it is and where it came from
	default:
		working = sentence(working)
	}
	return steps, working, log
}

// logStamps shows the engine's log stamps (HH:MM:SS, UTC) in the page's
// zone. A stamp has no date: it's the op's start's, the next day's once the
// stamps wrap past midnight (UTC).
type logStamps struct {
	z    zone
	day  time.Time // the last stamp's time (to begin, the op's start)
	seen bool
}

func (s *logStamps) shown(hms string) string {
	t, err := time.Parse("15:04:05", hms)
	if err != nil || s.day.IsZero() {
		return hms
	}
	d := s.day
	at := time.Date(d.Year(), d.Month(), d.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.UTC)
	// A stamp more than an hour before the last one is the next day's
	// (the start itself can be a moment after its first line's stamp).
	if at.Before(d.Add(-time.Hour)) {
		at = at.AddDate(0, 0, 1)
	}
	s.day, s.seen = at, true
	return s.z.logClock(at)
}

func newOpView(st api.OpStatus, a *appView, domain string, z zone) *opView {
	v := &opView{ID: st.ID, Kind: st.Kind, State: st.State, Running: st.State == "running",
		Error: st.Error, Warnings: st.Warnings, Left: st.Left, Group: st.Settings.Group,
		StatusURL: "/apps/" + a.ID + "/ops/" + st.ID + "/status", Started: st.Started, ZoneLine: z.zoneLine(st.Started)}
	if st.Settings.Subdomain != "" {
		v.Host = st.Settings.Subdomain + "." + domain
		v.Address = "https://" + v.Host
	}
	v.Steps, v.Working, v.Log = stepsAndLog(st, z)
	v.Current = a.Installed && a.InstallOp == st.ID
	if st.State != "running" && st.State != "done" {
		for i := len(st.Undo) - 1; i >= 0; i-- { // taken back last first
			u := st.Undo[i]
			title := putBackTitles[u.Kind]
			if u.Kind == "put_back" && (st.Update == nil || len(st.Update.Restored) == 0) {
				// Its databases were restored only where the update had
				// copied them and the new version ran (PR #51's review).
				title = "Put the update back"
			}
			if title == "" {
				title = strings.ReplaceAll(u.Kind, "_", " ")
			}
			v.PutBack = append(v.PutBack, putBackView{Title: title, Detail: u.What(), Done: u.Done})
			v.PutBackDone = v.PutBackDone || u.Done
		}
		// An apply-settings' undo brings its app up; nothing is put back.
		// Recover runs it only for an op it still takes (one interrupted, or
		// whose put-back failed), never once it's set aside (PR #51's review,
		// round 3).
		v.BringsUp = st.Kind == "apply_settings"
		switch {
		case !v.BringsUp:
			v.PutBackHead = "Put back, last change first"
		case st.State == "interrupted" || st.State == "rollback_failed":
			v.PutBackHead = "Recover brings it up with what its compose files name"
		case v.PutBackDone:
			v.PutBackHead = "Brought up with what its compose files name"
		default:
			v.PutBackHead = "Not brought up: nothing more runs on it"
		}
	}
	server := []string{"aurora-store status " + st.ID, "aurora-store recover"}
	install := st.Kind == "install"
	if st.Kind == "tilekey" {
		tileKeyOpView(v, st, a)
		return v
	}
	if entryKind(st.Kind) {
		entryOpView(v, st, a, server)
		if st.Run != "" {
			v.Lede += " It was part of an Update all run, which updates each entry in turn and stops at the first that fails."
		}
		return v
	}
	if !install && st.Kind != "remove" {
		// A kind this page doesn't know yet (opIDRE takes none): never an
		// install's or an undo's words.
		v.Tone, v.Eyebrow, v.Headline = "warn", "An operation", "The engine says: "+st.State
		v.Lede = "This page doesn't know this kind of operation (" + st.Kind + "); its steps and log are below, and aurora-store status shows it in full."
		return v
	}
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
		switch {
		case install && a.DraftID != "" && a.Desktop:
			v.Eyebrow, v.Headline = "Installed", a.Name+" is running"
			v.Next = []string{"Nobody has written a Store entry for it, so check its own setup steps, on LinuxServer's page for it. It has no login of its own: Tinyauth is the only thing in front of it, and past it is a root terminal."}
		case install && a.DraftID != "":
			v.Eyebrow, v.Headline = "Installed", a.Name+" is running"
			v.Next = []string{"Nobody has written a Store entry for it, so check its own setup steps, on LinuxServer's page for it. Whether it has a login of its own is unknown: until it has one, Tinyauth may be the only thing in front of it."}
		case install:
			v.Eyebrow, v.Headline = "Installed", a.Name+" is running"
			v.Next, v.TileKey = installNext(st, a, v.Address)
		case a.DraftID != "":
			v.Eyebrow, v.Headline = "Undone", a.Name+" is removed"
			v.Lede = "Its container, address and dashboard tile are gone. Its settings folder and its .env are kept. This draft can't be installed again: a new draft of it, once proposed and installed, starts with that settings folder."
		default:
			v.Eyebrow, v.Headline = "Undone", a.Name+" is removed"
			v.Lede = "Its container, address, dashboard tile and Uptime Kuma check are gone. Its settings folder and its keys (its .env, and its secrets folder when it has one) are kept, so installing it again picks up where it was."
		}
	case "rolled_back":
		v.Tone = "bad"
		if install {
			v.Eyebrow, v.Headline = "Not installed", "The install didn't finish"
			v.Lede = "A step failed, so everything the install had changed was put back: nothing of " + a.Name + " is left running. What failed is below."
			if st.Admin == "typed" && st.DatabaseLeft && a.Admin != "" && a.AdminFile == "" {
				v.Lede = "A step failed, so the install was put back: nothing of " + a.Name + " is left running. " + databaseLeft(st, a) + " What failed is below."
			}
			if a.DraftID != "" && a.PageURL != "" && !a.Installed {
				// PageURL is set for a draft only while it waits.
				v.Lede += " The draft is still waiting: its page can review it again."
			}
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

// entryOpView is an update's or an apply-settings' page (container updates
// 1.2c): what it did, in its own words, never an install's or an undo's.
func entryOpView(v *opView, st api.OpStatus, a *appView, server []string) {
	update := st.Kind == "update"
	switch st.State {
	case "running":
		v.Tone, v.Eyebrow = "run", "In progress"
		v.Headline = "Applying " + a.Name + "'s settings"
		switch {
		case update && st.Error != "":
			// Its put-back, live or recover's (PR #51's review).
			v.Headline = "Putting " + a.Name + "'s update back"
		case update:
			v.Headline = "Updating " + a.Name
		}
		v.Lede = "Each step and the log show here as it goes. You can leave this page: it carries on until it ends."
	case "done":
		v.Tone = "ok"
		if update {
			v.Eyebrow, v.Headline = "Updated", a.Name+" runs its new image"
			v.Lede = "Its old image is kept for a week, with the copies of its databases when it has any."
			if st.Update != nil && !st.Update.Cleaned.IsZero() {
				// Rule 7 (engine cleanOldUpdates): its rollback tags come off
				// and its copies go; the image goes only when removeIfUnused
				// finds nothing else holding it.
				v.Lede = "A week after it ended, the Store took off its rollback tag and removed the copies of its databases, where it had any. Its old image went with the tag only if nothing else held it: another tag or name, or a container."
			}
		} else if len(st.Warnings) > 0 {
			// Done with warnings may mean nothing was applied, or the app
			// was left without a container (PR #51's review).
			v.Eyebrow, v.Headline = "Ended with warnings", a.Name+"'s settings change needs a look"
			v.Lede = "It ended without locking the Store: its settings may not be applied, and its app may not be running."
		} else {
			v.Eyebrow, v.Headline = "Settings applied", a.Name+" runs with its compose settings"
			v.Lede = "Its containers were made again from the image they run, with what its compose files name. Nothing was copied or put back."
		}
		if len(st.Warnings) > 0 {
			v.Tone = "warn"
			v.Lede += " Read what's below: it didn't all go as planned."
		}
	case "rolled_back":
		v.Tone, v.Eyebrow, v.Headline = "bad", "Not updated", "The update was put back"
		v.Lede = "A step failed, so the update was put back: its old image is on its tag again and its containers run it (made again, with its databases restored, only where the update had changed them). What failed is below."
		if len(st.Undo) == 0 {
			// It failed before its one undo was pushed (its running image
			// couldn't be tagged to keep it): only the engine's own tags may
			// have been added, and nothing was put back (PR #51's review,
			// round 3).
			v.Headline = "The update stopped before it changed anything"
			v.Lede = "A step failed before the update changed anything of " + a.Name + "'s: it runs its old image as it did, and its tag still names that image. What failed is below."
		}
		if len(st.Warnings) > 0 {
			v.Lede += " Read what's below: it didn't all go as planned."
		}
	case "rollback_failed":
		v.Tone, v.Eyebrow, v.Headline = "bad", "Needs you on the server", "Putting the update back didn't finish"
		// What to run is in what wasn't put back yet (Left), not in what
		// failed (the update's own cause) (PR #51's review, round 3).
		v.Lede = "The update failed, and putting it back failed too: its containers may be stopped; never start them by hand before recover or abandon. Nothing new starts until it's dealt with. Look at it on the server; what wasn't put back yet, below, says what to run (usually recover):"
		v.Commands = server
		if update && st.Update.NewRanUncopied() {
			// Recover would only stop it again (engine leaveNewRan).
			v.Lede = "The update failed, and its new version ran on its files before their copies were complete, so the Store won't start the old version on them: recover would only stop its containers again. Nothing new starts until it's set aside. Look at it and at what wasn't put back yet, below, then set it aside on the server, and start the new version (its reference still names it) or put back your own backup of its files:"
			v.Commands = []string{"aurora-store status " + st.ID, "aurora-store abandon " + st.ID}
		}
	case "interrupted":
		v.Tone, v.Eyebrow, v.Headline = "warn", "Needs you on the server", "It stopped before it ended"
		v.Lede = "The engine stopped while this " + verb(st.Kind) + " ran (a restart?), and nothing is working on it now. Nothing new starts until it's dealt with. Look at it, then run recover, on the server:"
		v.Commands = server
	case "abandoned":
		v.Tone, v.Eyebrow, v.Headline = "warn", "Set aside", "This was set aside on the server"
		v.Lede = "It didn't end cleanly, and it was looked at and set aside on the server; nothing more runs on it."
	default:
		v.Tone, v.Eyebrow, v.Headline = "warn", st.State, "The engine says: "+st.State
	}
}

// installNext is what to do after an install: sign in with the first admin
// it made (or found), and save the tile's key when it's typed here and not
// saved yet. tileKey says the last line is the Tile key's (a link to it).
func installNext(st api.OpStatus, a *appView, address string) (next []string, tileKey bool) {
	if a.Admin != "" && a.AdminFile != "" {
		switch st.Admin {
		case "typed":
			next = append(next, "Sign in at "+address+" as "+a.Admin+", after Tinyauth, with the password you just typed. Only its bcrypt hash is kept, in its settings folder's "+a.AdminFile+" (root's alone).")
		case "kept":
			next = append(next, "It kept the login its settings folder already had ("+a.AdminFile+"): sign in at "+address+" as "+a.Admin+", after Tinyauth, with that login's password.")
		}
	} else if a.Admin != "" {
		switch st.Admin {
		case "typed":
			signIn := "Sign in at " + address + " as " + a.Admin + " with the password you just typed. You can change both in " + a.Name + ", on its profile page."
			copyOf := "The Store's copy of that password, in apps/" + a.ID + "/secrets/admin_password (root's alone), is used only for " + a.Name + "'s first start: its container had it then, and was started again without it. Changing the password in " + a.Name + " doesn't change that copy, and doesn't need to."
			switch {
			case st.AdminAgain && (st.AdminMadeBy == engine.MadeByLast || st.AdminMadeBy == engine.MadeByStore):
				// Asked again over a database a Store install made: its admin,
				// whichever start made it, is the Store's login.
				made := "the database made by the install before this one that asked for its password. If " + a.Name + " made its admin then, it kept that account: sign in at " + address + " as " + a.Admin + " with the password typed for that install."
				if st.AdminMadeBy == engine.MadeByStore {
					made = "a database from earlier installs. If " + a.Name + " made its admin at one of them, it kept that account: sign in at " + address + " as " + a.Admin + " with the password typed for that one."
				}
				signIn = "Its settings folder already had " + made + " If not, it made " + a.Admin + " now, with the password you just typed. You can change both in " + a.Name + ", on its profile page."
				copyOf = "The Store's copy of the password you typed, in apps/" + a.ID + "/secrets/admin_password (root's alone), was for " + a.Name + "'s first start only: its container had it then, and was started again without it. If " + a.Name + " kept its account, it never used it."
			case st.AdminAgain:
				signIn = "Its settings folder already had a database. If that held its admin account, " + a.Name + " kept that account, with its login and password: sign in at " + address + " with those (" + a.Admin + " if the Store made it, unless you changed it). If not, it made " + a.Admin + " with the password you just typed. You can change both in " + a.Name + ", on its profile page."
				copyOf = "The Store's copy of the password you typed, in apps/" + a.ID + "/secrets/admin_password (root's alone), was for " + a.Name + "'s first start only: its container had it then, and was started again without it. If " + a.Name + " kept its account, it never used it. The Store can't tell which password a kept account has: if " + a.Name + "'s default one (password) signs in, change it now."
			}
			next = append(next, signIn,
				copyOf+" Its key is beside it, in apps/"+a.ID+"/secrets/app_key: its container reads that one at every start.")
		case "kept":
			if st.AdminMadeBy == engine.MadeByUnknown {
				// Its database was there before the install that vouches for
				// its admin, and the Store can't say what made it.
				next = append(next, "It kept the admin account its settings folder already had: sign in at "+address+" with that account's login and password. The Store can't name them: its database was there before the last install that asked for its password, so the account is "+a.Admin+" with the password typed then if "+a.Name+" made it at that install (unless you changed them), or else one the database already held.")
				break
			}
			next = append(next, "It kept the admin account its settings folder already had: sign in at "+address+" as that one ("+a.Admin+", unless you changed it).")
		}
	}
	if a.TileKey != "" && st.ID == a.InstallOp && !a.Tile {
		next = append(next, "Its tile shows numbers once you save its Tile key. "+a.TileKey)
		tileKey = true
	}
	return next, tileKey
}

// databaseLeft says, for an install put back once its first start, with the
// password typed for it, was under way (engine Op.DatabaseLeft), what stays:
// the app's database, in its settings folder (the Store never deletes app
// data), and a key the install made for it, and whose an admin in it is;
// and what its next install asks.
func databaseLeft(st api.OpStatus, a *appView) string {
	kept := "the database its first start made"
	admin := a.Admin + " with the password you typed for this install"
	if st.AdminAgain || st.AdminMadeBy != engine.MadeByNone {
		// A database its review found there (the engine sets DatabaseLeft
		// only on an op that records what its review found).
		kept = "its database, which was there before this install"
		admin = "the one it held before, or " + admin
	}
	for _, u := range st.Undo {
		if u.Kind == "remove_key" {
			// A key this install generated, kept by the put-back since the
			// database is there (remove_key).
			kept += ", and the key this install made for it"
			break
		}
	}
	s := "Its settings folder keeps " + kept + " (the Store never deletes app data)"
	if st.AdminMade {
		return s + ". " + a.Name + " said its first admin is made in it: " + admin + ". Its next install asks for no password, and " + a.Name + " keeps that account."
	}
	return s + ": if it holds " + a.Name + "'s first admin, that's " + admin + ". Its next install asks for the password again, and " + a.Name + " keeps that account if it has it, without using the new one."
}

// tileKeyOpView is the page of an op that saved a tile key.
func tileKeyOpView(v *opView, st api.OpStatus, a *appView) {
	v.Current = a.Installed
	server := []string{"aurora-store status " + st.ID, "aurora-store recover"}
	switch st.State {
	case "running":
		v.Tone, v.Eyebrow, v.Headline = "run", "In progress", "Saving "+a.Name+"'s tile key"
		v.Lede = "The engine checks the key opens " + a.Name + "'s API, saves it in its .env, and brings it up again so the dashboard reads it from its labels. You can leave this page: it carries on."
	case "done":
		v.Tone, v.Eyebrow, v.Headline = "ok", "Saved", a.Name+"'s tile key is saved"
		v.Lede = "The dashboard's tile reads its numbers with it. They show once " + a.Name + " has a result" + scheduleSays(a) + ", and within a minute or so of the dashboard's next look."
	case "rolled_back":
		v.Tone, v.Eyebrow, v.Headline = "bad", "Not saved", "The tile key wasn't saved"
		v.Lede = "A step failed, so everything the op had changed was put back: " + a.Name + " runs as before, and its tile is as it was. What failed is below."
	case "rollback_failed":
		v.Tone, v.Eyebrow, v.Headline = "bad", "Needs you on the server", "Putting things back didn't finish"
		v.Lede = "Saving the tile key failed, and putting things back failed too. New installs and undos wait until it's put back. Look at it, then put it back, on the server:"
		v.Commands = server
	case "interrupted":
		v.Tone, v.Eyebrow, v.Headline = "warn", "Needs you on the server", "It stopped before it ended"
		v.Lede = "The engine stopped while it saved the tile key (a restart?), and nothing is working on it now. New installs and undos wait until it's put back. Look at it, then put it back, on the server:"
		v.Commands = server
	case "abandoned":
		v.Tone, v.Eyebrow, v.Headline = "warn", "Set aside", "This was set aside on the server"
		v.Lede = "It didn't end cleanly, and it was looked at and set aside on the server; nothing more runs on it."
	default:
		v.Tone, v.Eyebrow, v.Headline = "warn", st.State, "The engine says: "+st.State
	}
}

// scheduleSays is ", which it makes once a day at 4:30 AM", for an app with
// a schedule.
func scheduleSays(a *appView) string {
	if a.Schedule == "" {
		return ""
	}
	return " (its tests run " + a.Schedule + "; you can run one now in " + a.Name + ")"
}
