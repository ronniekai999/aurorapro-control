package page

// The drafts: apps proposed from LinuxServer's list (by Lumi, or by root on
// the command line) that nobody has written a Store entry for. The catalog
// lists the waiting ones, newest first; a draft's page sets its proposer's
// words apart from the Store's, and reviews it the usual way, by its draft
// id, with its settings and two choices (library writes and the stack
// network, both off unless turned on), installs it as reviewed, or discards
// it. The engine builds everything it reviews and installs from the draft
// itself (catalog.Draft.App): the page sends no image, path or compose text.
// Once installed, a draft is an app like the catalog's on the page (its page,
// its undo, the Installed and Activity tabs), found by its record's draft id.

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

// The most of a proposer's words the page draws. The engine's rules
// (catalog.CheckDraft) hold them under these already; the page clips them
// again so a later rule can't make a card or a line run long.
const (
	maxShownSummary  = 200
	maxShownCategory = 80
	maxShownLeftOut  = 20
	maxShownItem     = 120
	maxShownVersion  = 64
)

// draftCard is one waiting draft, as the catalog's Drafts section shows it.
type draftCard struct {
	ID, App     string // its draft id, and its App ID (LinuxServer's name for the image)
	Badge, Tone string
	Label       string // ProposerLabel: "Suggested by Lumi", "Proposed from the command line"
	Lumi        bool   // proposed by Lumi (its chip's colour)
	Summary     string // the proposer's words, clipped
	Version     string // LinuxServer's version when it was proposed
	Built       string // that version's build date
	Group       string // its default dashboard group
	Proposed    time.Time
	Until       time.Time // when it expires, if nobody installs it
}

// draftPage is a draft's page: its card, the rest of its proposer's words,
// and the choices its form was drawn with.
type draftPage struct {
	draftCard
	Category string
	LeftOut  []string
	Image    string // the image the install pulls: lscr.io/linuxserver/<app>:latest
	Library  bool   // it mounts a library or downloads folder, so library writes change something
	Choices  catalog.Choices
	Desktop  bool // one of LinuxServer's desktop apps, as its proposer says
	Port     int  // its port inside the container
	ShmMiB   int  // its shared memory, in MiB (0: Docker's default)
}

// clipWords clips a proposer's words for the page: at most n runes, on one
// line, with "…" when cut.
func clipWords(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return strings.TrimSpace(string(r[:n])) + "…"
	}
	return s
}

// draftTone is a draft's badge colour, from its App ID: the same on the
// catalog and on its page, wherever it's listed.
func draftTone(app string) string {
	n := 0
	for _, b := range []byte(app) {
		n += int(b)
	}
	return tones[n%len(tones)]
}

func newDraftCard(d engine.DraftView) draftCard {
	c := draftCard{ID: d.ID, App: d.App, Badge: initials(d.App), Tone: draftTone(d.App),
		Label: catalog.ProposerLabel(d.By), Lumi: d.By == catalog.ProposerLumi,
		Summary: clipWords(d.Draft.Summary, maxShownSummary),
		Version: clipWords(d.Draft.Version, maxShownVersion), Built: clipWords(d.Draft.Built, len("2006-01-02")),
		Proposed: d.Proposed, Until: d.Proposed.Add(engine.DraftLife)}
	c.Group = d.Draft.App(0, catalog.Choices{}, d.By).Group
	return c
}

// waitingDrafts reads the drafts and keeps the waiting ones, newest first.
// When the engine doesn't answer that, the catalog is drawn without them,
// with a notice: the catalog's apps don't depend on it.
func (p *Page) waitingDrafts(ctx context.Context) ([]draftCard, *notice) {
	ds, err := p.Engine.Drafts(ctx)
	if err != nil {
		p.logEngine(err)
		n := &notice{Tone: "warn", Title: "The drafts couldn't be read",
			Message:  "The engine didn't list the drafts, so none show here. The catalog below is as it is. To see why, on the server:",
			Commands: []string{"aurora-store drafts", "journalctl -u aurora-store -n 20"}}
		return nil, n
	}
	var out []draftCard
	for i := len(ds) - 1; i >= 0; i-- {
		// Only an id the engine makes is put in a link or a form (or sent
		// back), and only a valid App ID shown as an app.
		if ds[i].State != engine.DraftWaiting || !engine.ValidDraftID(ds[i].ID) || !catalog.ValidID(ds[i].App) {
			continue
		}
		out = append(out, newDraftCard(ds[i]))
	}
	return out, nil
}

// draftStates says, in words, why a draft that isn't waiting can't be
// reviewed, and where to look.
var draftStates = map[string]struct{ title, message, link, linkText string }{
	engine.DraftDiscarded:  {"This draft was discarded", "It was discarded, so it can't be reviewed or installed. A new draft of the same app can be proposed.", "/", "Back to the catalog"},
	engine.DraftExpired:    {"This draft has expired", "A draft waits a week to be installed, and this one's week is over. A new draft of the same app can be proposed.", "/", "Back to the catalog"},
	engine.DraftInstalling: {"This draft is being installed", "An install of it is running, or one that failed couldn't be put back. The Activity tab shows it.", "/activity", "See the activity"},
	engine.DraftInstalled:  {"This draft is installed", "It's installed, so there's nothing to review. Its page shows it, with its undo.", "/apps/", "Go to its page"},
	engine.DraftUndone:     {"This draft was installed and undone", "It was installed and undone since, so it can't be installed again as it is. A new draft of the same app can be proposed.", "/", "Back to the catalog"},
}

// findDraft reads the catalog (for the nav) and the drafts, and finds the
// waiting draft the path names. When it can't, it has answered already
// (404, 410 for one that isn't waiting, 503 when the engine answers but won't
// list the drafts, or the engine down).
func (p *Page) findDraft(w http.ResponseWriter, r *http.Request) (engine.DraftView, navCounts, bool) {
	_, _, nav, err := p.apps(r.Context())
	if err != nil {
		p.engineDown(w, r, err)
		return engine.DraftView{}, noCounts, false
	}
	id := r.PathValue("draft")
	if engine.ValidDraftID(id) {
		ds, err := p.Engine.Drafts(r.Context())
		var ae *api.Error
		switch {
		case errors.As(err, &ae) && ae.Reason != api.ReasonPageOff:
			// The engine answered, but not with the drafts (an older engine
			// that keeps them root's, or a draft file it can't read).
			p.logEngine(err)
			v := p.base(r, "The drafts couldn't be read")
			v.Current, v.Nav = "catalog", nav
			v.Problem = &problem{Code: 503, Kind: "Drafts unreadable", Title: "The drafts couldn't be read",
				Message: "The engine answered, but didn't list the drafts, so this one can't be shown. Nothing was changed.",
				Hint:    "aurora-store drafts", HintSays: "To see why, on the server", Back: again(r), BackText: "Try again"}
			p.render(w, r, http.StatusServiceUnavailable, "problem", v)
			return engine.DraftView{}, noCounts, false
		case err != nil:
			p.engineDown(w, r, err)
			return engine.DraftView{}, noCounts, false
		}
		for _, d := range ds {
			if d.ID != id || !catalog.ValidID(d.App) {
				continue // a draft whose App ID isn't one is shown nowhere
			}
			if d.State == engine.DraftWaiting {
				return d, nav, true
			}
			st, ok := draftStates[d.State]
			if !ok {
				st.title, st.message, st.link, st.linkText = "This draft can't be reviewed", "The engine says it's "+clipWords(d.State, 40)+".", "/", "Back to the catalog"
			}
			if st.link == "/apps/" {
				st.link += d.App // a valid App ID: checked above
			}
			v := p.base(r, "Draft "+d.App)
			v.Current, v.Nav = "catalog", nav
			v.Problem = &problem{Code: http.StatusGone, Kind: "Not waiting", Title: st.title, Message: st.message,
				Back: st.link, BackText: st.linkText, Alone: st.link == "/"}
			p.render(w, r, http.StatusGone, "problem", v)
			return engine.DraftView{}, noCounts, false
		}
	}
	v := p.base(r, "No such draft")
	v.Current, v.Nav = "catalog", nav
	v.Problem = &problem{Code: 404, Kind: "No such draft", Title: "There's no draft here",
		Message: "The engine has no draft with that name. The catalog lists the drafts waiting to be reviewed."}
	p.render(w, r, http.StatusNotFound, "problem", v)
	return engine.DraftView{}, noCounts, false
}

// mountsLibrary says whether a draft mounts a library or downloads folder,
// so that library writes change something.
func mountsLibrary(d engine.DraftView) bool {
	for _, v := range d.Draft.App(0, catalog.Choices{LibraryWrite: true}, d.By).Volumes {
		if v.Kind == "data" || v.Kind == "media" {
			return true
		}
	}
	return false
}

// draftViews are a waiting draft's app (as the engine builds it, with
// choices c) and its page. The app's Notes and Risks are the Store's; the
// proposer's words are the draft page's alone.
func draftViews(d engine.DraftView, c catalog.Choices, domain string) (*appView, *draftPage) {
	built := d.Draft.App(0, c, d.By)
	dp := &draftPage{draftCard: newDraftCard(d), Category: clipWords(d.Draft.Category, maxShownCategory),
		Image: built.Image, Library: mountsLibrary(d), Choices: c,
		Desktop: built.Desktop, Port: built.Port, ShmMiB: built.ShmMiB}
	for j, item := range d.Draft.LeftOut {
		if j == maxShownLeftOut {
			dp.LeftOut = append(dp.LeftOut, "…and more")
			break
		}
		dp.LeftOut = append(dp.LeftOut, clipWords(item, maxShownItem))
	}
	a := &appView{ID: built.ID, DraftID: d.ID, Name: built.Name, Image: built.Image, Login: built.Login,
		Desktop: built.Desktop, Group: built.Group, Defaults: built.Defaults(), Notes: built.Notes, Risks: built.Risks,
		Badge: dp.Badge, Tone: dp.Tone}
	if d.State == engine.DraftWaiting {
		// Its page is the draft's only while it waits: once installing,
		// installed, undone, discarded or expired, that page is a 410.
		a.PageURL = "/drafts/" + d.ID
	}
	a.Host = a.Defaults.Subdomain + "." + domain
	a.Address = "https://" + a.Host
	return a, dp
}

// draft draws a waiting draft's page: its proposer's words, its settings
// form with the two choices (both off), and what the Store says of it.
func (p *Page) draft(w http.ResponseWriter, r *http.Request) {
	d, nav, ok := p.findDraft(w, r)
	if !ok {
		return
	}
	running, attention, err := p.state(r.Context())
	if err != nil {
		p.engineDown(w, r, err)
		return
	}
	a, dp := draftViews(d, catalog.Choices{}, p.Settings.Domain)
	v := p.draftBase(r, a, dp, nav)
	form, err := p.defaultForm(r.Context(), a)
	if err != nil {
		p.engineDown(w, r, err)
		return
	}
	v.Form = form
	p.withState(r.Context(), &v, running, attention)
	p.render(w, r, http.StatusOK, "draft", v)
}

func (p *Page) draftBase(r *http.Request, a *appView, dp *draftPage, nav navCounts) view {
	v := p.base(r, "Draft "+a.Name)
	v.Current, v.Nav, v.App, v.Draft = "catalog", nav, a, dp
	return v
}

// readDraftForm reads a draft's settings and its two choices. A draft gets
// no Uptime Kuma check (it has no public health path, so the check would see
// Tinyauth's login page; the engine refuses one too), and library writes
// only when it mounts a library folder.
func (p *Page) readDraftForm(ctx context.Context, r *http.Request, d engine.DraftView) (catalog.Settings, catalog.Choices, *settingsForm, error) {
	s, form, err := p.readForm(ctx, r)
	if err != nil {
		return catalog.Settings{}, catalog.Choices{}, nil, err
	}
	s.Kuma, form.Kuma = false, false
	c := catalog.Choices{
		LibraryWrite: mountsLibrary(d) && r.PostFormValue("library_write") == "on",
		StackNetwork: r.PostFormValue("stack_network") == "on",
	}
	return s, c, form, nil
}

// reviewDraft shows what an install of a waiting draft would do, with the
// form's settings and choices. It changes nothing; the engine runs its
// checks.
func (p *Page) reviewDraft(w http.ResponseWriter, r *http.Request) {
	d, nav, ok := p.findDraft(w, r)
	if !ok {
		return
	}
	s, c, form, err := p.readDraftForm(r.Context(), r, d)
	if err != nil {
		p.engineDown(w, r, err)
		return
	}
	// The app as the engine builds it with these choices: what it can reach
	// changes with library writes.
	a, dp := draftViews(d, c, p.Settings.Domain)
	v := p.draftBase(r, a, dp, nav)
	v.Form = form
	running, attention, err := p.state(r.Context())
	if err != nil {
		p.engineDown(w, r, err)
		return
	}
	p.withState(r.Context(), &v, running, attention)
	if len(form.Errors) > 0 || running != nil {
		p.render(w, r, http.StatusOK, "draft", v)
		return
	}
	rv, err := p.Engine.ReviewDraft(r.Context(), d.ID, c, s, signedIn(r))
	if err != nil {
		if p.engineRefused(w, r, &v, err, "The engine didn't review it") {
			p.render(w, r, http.StatusOK, "draft", v)
		}
		return
	}
	if rv.Draft == nil || rv.Draft.ID != d.ID || rv.App != a.ID || rv.Draft.Choices != c {
		// Not the review asked for: nothing of it is shown.
		p.logf("engine: a draft's review named another draft or app")
		v.Notices = append(v.Notices, notice{Tone: "bad", Title: "The engine didn't review it",
			Message: "Its answer was for another draft, or other choices, so it isn't shown. Nothing was changed."})
		p.render(w, r, http.StatusOK, "draft", v)
		return
	}
	// What it can reach, and what to know, as the engine says them.
	a.Notes, a.Risks = rv.Notes, rv.Risks
	v.Review = newReview(rv, a)
	v.Review.Rows = append(v.Review.Rows, draftRows(rv.Draft.Choices, dp)...)
	p.render(w, r, http.StatusOK, "draft", v)
}

// draftRows are what a draft's review adds to its summary: the image it
// pulls, a desktop's shared memory and port, and the two choices as the
// engine reviewed them.
func draftRows(c catalog.Choices, dp *draftPage) []reviewRow {
	rows := []reviewRow{{Icon: "box", Title: "Its image, from LinuxServer", Detail: dp.Image + ", as it is when you install",
		Note: "LinuxServer's version was " + dp.Version + " (built " + dp.Built + ") when it was proposed. The install pulls whatever :latest is then, which may be newer, and records the image it pulled."}}
	if dp.ShmMiB != 0 {
		rows = append(rows, reviewRow{Icon: "chip", Title: "Shared memory", Detail: shmWords(dp.ShmMiB),
			Note: "Its container's /dev/shm, which a browser needs more of than Docker's 64 MB. The Store gives at most 2 GB."})
	}
	if https, ok := catalog.DesktopHTTPSPort(dp.Port); dp.Desktop && ok {
		rows = append(rows, reviewRow{Icon: "plug", Title: "Its port", Detail: strconv.Itoa(dp.Port) + ", behind Caddy's HTTPS",
			Note: "LinuxServer also lists " + strconv.Itoa(https) + " (HTTPS with its own certificate), which the Store doesn't publish."})
	}
	if dp.Library {
		row := reviewRow{Icon: "folder", Title: "Its library and downloads folders", Detail: "Read-only: it can read them, not change them"}
		if c.LibraryWrite {
			row.Detail = "Read and write: you turned writes on"
		}
		rows = append(rows, row)
	}
	row := reviewRow{Icon: "network", Title: "The stack's network", Detail: "Not joined: it reaches none of the stack's apps by name"}
	if c.StackNetwork {
		row.Detail = "Joined (mediastack_default): you turned it on. It can reach the stack's apps' web ports, and they can reach it"
	}
	return append(rows, row)
}

// shmWords is shared memory in MiB as the review says it: whole GB as GB,
// otherwise MB.
func shmWords(mib int) string {
	if mib%1024 == 0 {
		return strconv.Itoa(mib/1024) + " GB"
	}
	return strconv.Itoa(mib) + " MB"
}

// installDraft starts the install of a waiting draft, as reviewed (its
// hash), with the form's settings and two choices, and goes to its op's page.
func (p *Page) installDraft(w http.ResponseWriter, r *http.Request) {
	d, nav, ok := p.findDraft(w, r)
	if !ok {
		return
	}
	s, c, form, err := p.readDraftForm(r.Context(), r, d)
	if err != nil {
		p.engineDown(w, r, err)
		return
	}
	a, dp := draftViews(d, c, p.Settings.Domain)
	hash := r.PostFormValue("hash")
	if len(form.Errors) > 0 || !hashRE.MatchString(hash) {
		v := p.draftBase(r, a, dp, nav)
		v.Form = form
		v.Notices = append(v.Notices, notice{Tone: "bad", Title: "That install didn't come from a review", Message: "Review the settings first; Install starts only what a review showed. Nothing was changed."})
		p.render(w, r, http.StatusOK, "draft", v)
		return
	}
	op, err := p.Engine.InstallDraft(r.Context(), d.ID, c, s, hash, signedIn(r))
	if err != nil {
		if p.maybeStarted(w, r, a, nav, err, "install") {
			return
		}
		v := p.draftBase(r, a, dp, nav)
		v.Form = form
		if p.engineRefused(w, r, &v, err, "The install didn't start") {
			p.render(w, r, http.StatusOK, "draft", v)
		}
		return
	}
	p.logf("draft install started: %q", op)
	http.Redirect(w, r, "/apps/"+d.App+"/ops/"+url.PathEscape(op), http.StatusSeeOther)
}

// discardDraft marks a waiting draft discarded, and goes to its page, which
// says so. Nothing on the server changes but the draft's own file.
func (p *Page) discardDraft(w http.ResponseWriter, r *http.Request) {
	d, nav, ok := p.findDraft(w, r)
	if !ok {
		return
	}
	err := p.Engine.Discard(r.Context(), d.ID, signedIn(r))
	if err == nil {
		p.logf("draft discarded: %q", d.ID)
		http.Redirect(w, r, "/drafts/"+d.ID, http.StatusSeeOther)
		return
	}
	a, dp := draftViews(d, catalog.Choices{}, p.Settings.Domain)
	v := p.draftBase(r, a, dp, nav)
	var ae *api.Error
	if !errors.As(err, &ae) || (ae.Status >= 500 && ae.Reason != api.ReasonPageOff) {
		// No answer, or a failure on the engine's side: the mark may have
		// been saved all the same.
		p.logEngine(err)
		v.quiet = true
		v.Title = "No answer from the engine"
		v.Problem = &problem{Code: 504, Kind: "No answer", Title: "The engine didn't say whether the draft was discarded",
			Message: "Its answer didn't come back, so the draft may have been discarded anyway, or not. Its page says which. Nothing more was sent from here.",
			Hint:    "aurora-store drafts", HintSays: "On the server, the drafts and their states",
			Back: "/drafts/" + d.ID, BackText: "Go to the draft's page"}
		p.render(w, r, http.StatusGatewayTimeout, "problem", v)
		return
	}
	// No longer a draft to discard (installed, discarded or gone since its
	// page was drawn): its page says what it is now.
	if strings.HasPrefix(ae.Reason, "draft_") {
		p.logf("engine refused: %d %s", ae.Status, ae.Reason)
		http.Redirect(w, r, "/drafts/"+d.ID, http.StatusSeeOther)
		return
	}
	// Refused otherwise (an op running): its page again, with why.
	if !p.engineRefused(w, r, &v, err, "The draft wasn't discarded") {
		return
	}
	if v.Form, err = p.defaultForm(r.Context(), a); err != nil {
		p.engineDown(w, r, err)
		return
	}
	running, attention, err := p.state(r.Context())
	if err != nil {
		p.engineDown(w, r, err)
		return
	}
	p.withState(r.Context(), &v, running, attention)
	p.render(w, r, http.StatusOK, "draft", v)
}

// draftList is the engine's drafts, or none when it doesn't list them (an
// installed draft is then shown from its record alone).
func (p *Page) draftList(ctx context.Context) []engine.DraftView {
	ds, err := p.Engine.Drafts(ctx)
	if err != nil {
		p.logEngine(err)
		return nil
	}
	return ds
}

// isDraftRecord says whether an installed record is a draft's: the engine
// undoes it from its record alone (engine.Removable), and the page shows it
// as an app of its own.
func isDraftRecord(rec api.InstalledApp) bool {
	return rec.Draft != "" && engine.ValidDraftID(rec.Draft) && catalog.ValidID(rec.App)
}

// installedDraftView is an installed draft as the page shows it: from its
// record, with what its draft (in ds, when the engine lists it) says of what
// it can reach. Its summary is the Store's words, never the proposer's,
// which stay on the draft's page.
func (p *Page) installedDraftView(ctx context.Context, rec api.InstalledApp, ds []engine.DraftView) appView {
	if ds == nil {
		ds = p.draftList(ctx)
	}
	a := appView{ID: rec.App, DraftID: rec.Draft, PageURL: "/apps/" + rec.App, Name: rec.App, Image: rec.Image,
		Login: "none", Badge: initials(rec.App), Tone: draftTone(rec.App), Installed: true,
		Group: rec.Settings.Group, Kuma: rec.Settings.Kuma, InstalledAt: rec.Installed, AppData: rec.AppData,
		InstallOp: rec.Op, Tile: rec.Tile, Defaults: rec.Settings}
	a.Host = rec.Settings.Subdomain + "." + p.Settings.Domain
	a.Address = "https://" + a.Host
	a.Summary = "Installed from a draft: an app from LinuxServer's list that nobody has written a Store entry for."
	a.Notes = []string{"Its draft isn't listed by the engine any more, so this page shows what the Store's record of the install says."}
	a.Risks = []string{"Whether it has a login of its own is unknown: from outside the server, Tinyauth may be the only thing in front of it."}
	if rec.Choices.LibraryWrite {
		a.Risks = append(a.Risks, "It can read and change everything in the library and downloads folders it mounts, as you chose.")
	}
	for _, d := range ds {
		if d.ID == rec.Draft && d.App == rec.App {
			built := d.Draft.App(rec.HostPort, rec.Choices, d.By)
			a.Notes, a.Risks, a.Desktop = nil, built.Risks, built.Desktop
			for _, n := range built.Notes {
				if !strings.HasPrefix(n, "The install pulls") { // said before an install, not after
					a.Notes = append(a.Notes, n)
				}
			}
			break
		}
	}
	if rec.Choices.StackNetwork {
		if a.Desktop {
			a.Risks = append(a.Risks, "It's on the stack's network (mediastack_default), as you chose. "+catalog.DesktopStackNetwork)
		} else {
			a.Risks = append(a.Risks, "It's on the stack's network (mediastack_default), as you chose: it can reach the stack's apps' web ports, and they can reach it.")
		}
	}
	a.Search = strings.ToLower(strings.Join([]string{a.Name, a.ID, a.Group}, " "))
	return a
}

// entryOpApp is an update's or an apply-settings' page for an entry the
// catalog doesn't have (the stack's sonarr, plex: container updates 1.2c),
// found by the op itself, whose app is the update list entry's name. Not the
// list: GET /v1/updates is root's until the Updates tab (step 2.1).
func (p *Page) entryOpApp(ctx context.Context, id, op string) (*appView, error) {
	if !opIDRE.MatchString(op) || !catalog.ValidID(id) {
		return nil, nil
	}
	st, err := p.Engine.Op(ctx, op)
	var ae *api.Error
	switch {
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		return nil, nil
	case err != nil:
		return nil, err
	case st.App != id || !entryKind(st.Kind):
		return nil, nil
	}
	return &appView{ID: id, Name: id, Login: "none", Badge: initials(id), Tone: draftTone(id), Group: "Updates"}, nil
}

// draftOpApp is the app of a draft's op the page can't find otherwise (an
// install before its record is written, or one that failed; an undo once
// it's done): built from its draft when the engine lists it, else from the
// op alone. nil: op isn't a draft's op of App ID id.
func (p *Page) draftOpApp(ctx context.Context, id, op string) (*appView, error) {
	if !opIDRE.MatchString(op) {
		return nil, nil
	}
	st, err := p.Engine.Op(ctx, op)
	var ae *api.Error
	switch {
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		return nil, nil
	case err != nil:
		return nil, err
	case st.App != id || !engine.ValidDraftID(st.Draft) || !catalog.ValidID(st.App):
		return nil, nil
	}
	for _, d := range p.draftList(ctx) {
		if d.ID == st.Draft && d.App == id {
			a, _ := draftViews(d, st.Choices, p.Settings.Domain)
			return a, nil
		}
	}
	return &appView{ID: id, DraftID: st.Draft, Name: id, Login: "none", Badge: initials(id), Tone: draftTone(id),
		Group: st.Settings.Group}, nil
}
