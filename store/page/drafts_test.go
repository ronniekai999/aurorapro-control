package page

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

const (
	draftFresh  = "20261128T110000123456789-freshrss"
	draftLidarr = "20261128T113000123456789-lidarr"
)

// freshRSSDraft is a waiting draft Lumi proposed: one folder, /config.
func freshRSSDraft() engine.DraftView {
	return engine.DraftView{ID: draftFresh, App: "freshrss", State: engine.DraftWaiting, Proposed: noon.Add(-time.Hour), By: catalog.ProposerLumi,
		Draft: catalog.Draft{Image: "freshrss", Summary: "A free, self-hostable aggregator for RSS feeds.", Category: "RSS",
			Version: "1.30.4-ls331", Built: "2026-11-15", Port: 80, Volumes: []string{"/config"}, LeftOut: []string{"port 443: its HTTPS port"}}}
}

// lidarrDraft is a waiting draft root proposed on the command line, with the
// library and downloads folders.
func lidarrDraft() engine.DraftView {
	return engine.DraftView{ID: draftLidarr, App: "lidarr", State: engine.DraftWaiting, Proposed: noon.Add(-30 * time.Minute), By: catalog.ProposerRoot,
		Draft: catalog.Draft{Image: "lidarr", Summary: "A music collection manager for Usenet and BitTorrent users.", Category: "Media Management, Music",
			Version: "2.13.3.4711-ls52", Built: "2026-11-20", Port: 8686, Volumes: []string{"/config", "/music", "/downloads"}}}
}

func draftsEngine(ds ...engine.DraftView) *fakeEngine {
	eng := catalogEngine()
	eng.drafts = ds
	return eng
}

// passingDraftReview is a passing review of draft id, as the engine builds
// it, at port 9100.
func passingDraftReview(ds []engine.DraftView, id string, c catalog.Choices, s catalog.Settings) engine.Review {
	var d engine.DraftView
	for _, x := range ds {
		if x.ID == id {
			d = x
		}
	}
	a := d.Draft.App(catalog.DraftPortMin, c, d.By)
	return engine.Review{
		App: a.ID, Name: a.Name, Settings: s,
		Address: "https://" + s.Subdomain + ".example.org", AppData: "/srv/appdata/" + a.ID,
		Files: []engine.FileChange{
			{Path: "apps/" + a.ID + "/compose.yaml", Action: "new", Lines: []string{"services:", "  " + a.ID + ":", "    image: " + a.Image}},
			{Path: "caddy-apps/" + a.ID + ".caddy", Action: "new", Lines: []string{s.Subdomain + ".{$DOMAIN} {", "  import tinyauth", "}"}},
			{Path: "apps/" + a.ID + "/store.json", Action: "new", Lines: []string{"{", `  "app": "` + a.ID + `"`, "}"}},
		},
		Checks: []engine.Check{{Name: "Not installed yet", OK: true}, {Name: "No compose project " + a.ID + " yet", OK: true}, {Name: "Port 127.0.0.1:9100 free", OK: true}},
		Notes:  a.Notes, Risks: a.Risks,
		OK: true, Hash: fakeHash,
		Draft: &engine.DraftInfo{ID: id, HostPort: catalog.DraftPortMin, Choices: c, Proposed: *a.Proposed},
	}
}

func draftForm(sub, group string, extra ...string) url.Values {
	f := url.Values{"token": {Token(testKey, allowed, noon)}, "subdomain": {sub}, "group": {group}}
	for _, e := range extra {
		f.Set(e, "on")
	}
	return f
}

func TestTheCatalogListsTheWaitingDrafts(t *testing.T) {
	gone := func(d engine.DraftView, state string) engine.DraftView {
		d.State = state
		d.ID = strings.Replace(d.ID, "T11", "T09", 1)
		return d
	}
	eng := draftsEngine(gone(freshRSSDraft(), engine.DraftDiscarded), freshRSSDraft(), gone(lidarrDraft(), engine.DraftExpired),
		lidarrDraft(), gone(lidarrDraft(), engine.DraftInstalled))
	hs := newHarness(t, eng)
	w := hs.do("GET", "/", "", as(allowed))
	if w.Code != 200 {
		t.Fatalf("catalog: %d", w.Code)
	}
	page := text(w)
	mustHave(t, "the catalog", page, `id="drafts"`, "2 waiting to be reviewed", `href="/drafts/`+draftFresh+`"`, `href="/drafts/`+draftLidarr+`"`,
		"Suggested by Lumi", "Proposed from the command line", "A free, self-hostable aggregator for RSS feeds.", "1.30.4-ls331",
		"Proposed 28 Nov 2026, 11:00 AM UTC · waits until 5 Dec 2026, 11:00 AM UTC", "All apps", `href="/apps/bazarr"`)
	// Only the waiting ones, newest first.
	if strings.Count(page, `href="/drafts/`)/2 != 2 || strings.Index(page, draftLidarr) > strings.Index(page, draftFresh) {
		t.Errorf("the drafts listed, or their order:\n%s", page)
	}
	mustNotHave(t, "the catalog", page, "T09")
	// The catalog's search counts its apps, not the drafts.
	mustHave(t, "the search", page, "Showing 1 of 1")

	// No drafts: no section.
	page = text(newHarness(t, catalogEngine()).do("GET", "/", "", as(allowed)))
	mustNotHave(t, "the catalog with no drafts", page, `id="drafts"`, "The drafts couldn't be read")
}

func TestTheCatalogShowsWithoutTheDrafts(t *testing.T) {
	// An engine that won't list the drafts (an older one, or a broken
	// draft file): the catalog shows, with a notice.
	eng := catalogEngine()
	eng.draftErr = &api.Error{Status: 403, Message: "only root can do that (aurora-store, on the server)"}
	hs := newHarness(t, eng)
	w := hs.do("GET", "/", "", as(allowed))
	page := text(w)
	if w.Code != 200 {
		t.Fatalf("catalog: %d", w.Code)
	}
	mustHave(t, "the catalog", page, "The drafts couldn't be read", "aurora-store drafts", `href="/apps/bazarr"`)
	mustNotHave(t, "the catalog", page, "only root can do that")
	for _, l := range hs.logs {
		if strings.Contains(l, "only root") {
			t.Errorf("the engine's words were logged: %q", l)
		}
	}
}

func TestADraftsPage(t *testing.T) {
	eng := draftsEngine(freshRSSDraft(), lidarrDraft())
	hs := newHarness(t, eng)

	w := hs.do("GET", "/drafts/"+draftFresh, "", as(allowed))
	page := text(w)
	if w.Code != 200 {
		t.Fatalf("the draft's page: %d\n%s", w.Code, page)
	}
	mustHave(t, "FreshRSS's draft", page,
		"<h1>freshrss</h1>", "lscr.io/linuxserver/freshrss:latest", "Its own login: not known",
		// The proposer's words, set apart, with who proposed them.
		`id="proposed"`, "Suggested by Lumi", "The proposer's words", `class="words words-quote">A free, self-hostable aggregator for RSS feeds.`,
		"1.30.4-ls331", "2026-11-15", "What it left out", "port 443: its HTTPS port",
		"The install pulls <span class=\"words mono\">lscr.io/linuxserver/freshrss:latest</span> as it is when you install",
		// The form: by the draft id, the two choices both off, no Kuma.
		`action="/drafts/`+draftFresh+`/review"`, `name="library_write" disabled`, "It mounts no library or downloads folder",
		`name="stack_network">`, "No Uptime Kuma check",
		// The Store's own words, below.
		"Before you install", "Suggested by Lumi from LinuxServer's list",
		"A draft is reviewed on this page only")
	mustNotHave(t, "FreshRSS's draft", page, `name="kuma"`, "stack review freshrss", "checked", `action="/apps/`)
	if !eng.askedFor("Drafts") || eng.askedFor("Review", "ReviewDraft", "Install") {
		t.Errorf("the draft's page asked: %v", eng.asked)
	}

	// Lidarr's mounts the library: its switch is there to turn on.
	page = text(hs.do("GET", "/drafts/"+draftLidarr, "", as(allowed)))
	mustHave(t, "Lidarr's draft", page, "Proposed from the command line", `name="library_write">`, "It can read everything under /music (the library folder), but not change it.")
	mustNotHave(t, "Lidarr's draft", page, "What it left out", "It mounts no library")
}

func TestADraftsPageWhenItIsntWaiting(t *testing.T) {
	for state, want := range map[string]string{
		engine.DraftDiscarded:  "This draft was discarded",
		engine.DraftExpired:    "This draft has expired",
		engine.DraftInstalling: "This draft is being installed",
		engine.DraftInstalled:  "This draft is installed",
		engine.DraftUndone:     "This draft was installed and undone",
		"strange":              "The engine says it's strange.",
	} {
		d := freshRSSDraft()
		d.State = state
		eng := draftsEngine(d)
		hs := newHarness(t, eng)
		for _, rq := range []struct{ method, path, body string }{
			{"GET", "/drafts/" + draftFresh, ""},
			{"POST", "/drafts/" + draftFresh + "/review", draftForm("freshrss", "Run the server").Encode()},
		} {
			w := hs.do(rq.method, rq.path, rq.body, as(allowed), "Origin: "+origin)
			if w.Code != http.StatusGone {
				t.Errorf("%s %s %s: %d", state, rq.method, rq.path, w.Code)
			}
			mustHave(t, state, text(w), want)
		}
		if eng.askedFor("ReviewDraft") {
			t.Errorf("%s: the page asked for a review", state)
		}
	}

	// No such draft, or not a draft id: 404, and a bad id asks the engine
	// for no drafts.
	eng := draftsEngine(freshRSSDraft())
	hs := newHarness(t, eng)
	if w := hs.do("GET", "/drafts/20261128T110000123456789-nope", "", as(allowed)); w.Code != 404 || !strings.Contains(text(w), "There's no draft here") {
		t.Errorf("an unknown draft: %d", w.Code)
	}
	before := eng.times("Drafts")
	for _, bad := range []string{"freshrss", "..%2f..%2fetc", "20261128T110000123456789-Fresh", "20261128T110000123456789-" + strings.Repeat("f", 32), "20261128T11000012345678-freshrss"} {
		if w := hs.do("GET", "/drafts/"+bad, "", as(allowed)); w.Code != 404 {
			t.Errorf("%q: %d", bad, w.Code)
		}
	}
	if eng.times("Drafts") != before {
		t.Error("a bad draft id was looked for")
	}
}

func TestADraftsReview(t *testing.T) {
	eng := draftsEngine(freshRSSDraft(), lidarrDraft())
	hs := newHarness(t, eng)

	// FreshRSS: the stack network on; library writes and Kuma sent anyway
	// (it mounts no library folder, and a draft gets no Kuma check).
	r := hs.post("/drafts/"+draftFresh+"/review", draftForm("rss", "Run the server", "stack_network", "library_write", "kuma"))
	page := body(r)
	if r.StatusCode != 200 {
		t.Fatalf("review: %d\n%s", r.StatusCode, page)
	}
	sent := eng.sentNow()
	if len(sent) != 1 || sent[0].Method != "ReviewDraft" || sent[0].Draft != draftFresh || sent[0].App != "" || sent[0].User != allowed ||
		sent[0].Settings != (catalog.Settings{Subdomain: "rss", Group: "Run the server"}) ||
		sent[0].Choices != (catalog.Choices{StackNetwork: true}) {
		t.Fatalf("sent: %+v", sent)
	}
	mustHave(t, "the review", page, "Every check passed", "apps/freshrss/compose.yaml", "image: lscr.io/linuxserver/freshrss:latest",
		"Its image, from LinuxServer", "lscr.io/linuxserver/freshrss:latest, as it is when you install", "LinuxServer's version was 1.30.4-ls331 (built 2026-11-15)",
		"Joined (mediastack_default): you turned it on",
		"Installing a draft from this page comes with the Store's next update", `href="/drafts/`+draftFresh+`">Cancel`,
		// The form keeps the choices.
		`name="stack_network" checked`, "Review again")
	mustNotHave(t, "the review", page, `action="/apps/freshrss/install"`, `name="hash"`, "Its library and downloads folders", `name="kuma"`)

	// Lidarr: library writes on; what it can reach says so, from the
	// engine's review.
	r = hs.post("/drafts/"+draftLidarr+"/review", draftForm("lidarr", "Find and add", "library_write"))
	page = body(r)
	sent = eng.sentNow()
	if last := sent[len(sent)-1]; last.Draft != draftLidarr || last.Choices != (catalog.Choices{LibraryWrite: true}) {
		t.Fatalf("sent: %+v", last)
	}
	mustHave(t, "Lidarr's review", page, "Read and write: you turned writes on", "It can read and change everything under /music (the library folder).",
		"Not joined: it reaches none of the stack's apps by name", `name="library_write" checked`)
	mustNotHave(t, "Lidarr's review", page, "but not change it")
}

func TestADraftsReviewRefused(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want []string
		not  []string
	}{
		{"an op running", &api.Error{Status: 409, Message: "busy"}, []string{"Another Store operation is running"}, nil},
		{"discarded meanwhile", &api.Error{Status: 409, Reason: engine.ReasonDraftDiscarded, Message: "draft " + draftFresh + " is discarded"},
			[]string{"The engine didn't review it", "is discarded"}, []string{"Another Store operation is running"}},
		{"a rule it breaks now", &api.Error{Status: 400, Reason: engine.ReasonDraftInvalid, Message: "freshrss is taken"},
			[]string{"The engine didn't review it", "Freshrss is taken"}, nil},
	}
	for _, c := range cases {
		eng := draftsEngine(freshRSSDraft())
		eng.stepErr = c.err
		hs := newHarness(t, eng)
		r := hs.post("/drafts/"+draftFresh+"/review", draftForm("freshrss", "Run the server"))
		page := body(r)
		if r.StatusCode != 200 {
			t.Errorf("%s: %d", c.name, r.StatusCode)
		}
		mustHave(t, c.name, page, c.want...)
		mustNotHave(t, c.name, page, c.not...)
	}

	// A review answered for another draft isn't shown: another draft and
	// App, another draft of the same App (an older one), or this draft's id
	// with another App.
	for name, edit := range map[string]func(*engine.Review){
		"another draft and app": func(rv *engine.Review) {
			*rv = passingDraftReview([]engine.DraftView{lidarrDraft()}, draftLidarr, catalog.Choices{}, catalog.Settings{Subdomain: "lidarr", Group: "Find and add"})
		},
		"another draft of the same app": func(rv *engine.Review) { rv.Draft.ID = "20261120T110000123456789-freshrss" },
		"this draft, another app":       func(rv *engine.Review) { rv.App = "lidarr" },
		"no draft at all":               func(rv *engine.Review) { rv.Draft = nil },
		"other choices":                 func(rv *engine.Review) { rv.Draft.Choices.StackNetwork = true },
	} {
		eng := draftsEngine(freshRSSDraft(), lidarrDraft())
		rv := passingDraftReview(eng.drafts, draftFresh, catalog.Choices{}, catalog.Settings{Subdomain: "freshrss", Group: "Run the server"})
		edit(&rv)
		eng.review = &rv
		hs := newHarness(t, eng)
		page := body(hs.post("/drafts/"+draftFresh+"/review", draftForm("freshrss", "Run the server")))
		mustHave(t, name, page, "Its answer was for another draft")
		mustNotHave(t, name, page, "/compose.yaml", "Every check passed")
	}

	// The engine down: the usual screen.
	eng := draftsEngine(freshRSSDraft())
	eng.stepErr = errors.New("dial unix: no such file")
	hs := newHarness(t, eng)
	if r := hs.post("/drafts/"+draftFresh+"/review", draftForm("freshrss", "Run the server")); r.StatusCode != 503 {
		t.Errorf("the engine down: %d", r.StatusCode)
	}
}

func TestADraftsFormIsChecked(t *testing.T) {
	eng := draftsEngine(freshRSSDraft())
	hs := newHarness(t, eng)
	page := body(hs.post("/drafts/"+draftFresh+"/review", draftForm("Not An Address!", "Nowhere", "stack_network")))
	mustHave(t, "a bad form", page, "The address must be", "Choose one of the dashboard's groups.", `name="stack_network" checked`)
	if eng.askedFor("ReviewDraft") {
		t.Error("a bad form was reviewed")
	}
	// Without the page's origin and token, nothing.
	f := draftForm("freshrss", "Run the server")
	f.Del("token")
	if w := hs.do("POST", "/drafts/"+draftFresh+"/review", f.Encode(), as(allowed), "Origin: "+origin); w.Code != 403 {
		t.Errorf("no token: %d", w.Code)
	}
	if w := hs.do("POST", "/drafts/"+draftFresh+"/review", draftForm("freshrss", "Run the server").Encode(), as(allowed), "Origin: https://evil.example"); w.Code != 403 {
		t.Errorf("another origin: %d", w.Code)
	}
	if eng.askedFor("ReviewDraft") {
		t.Error("a refused form was reviewed")
	}
}

// A proposer's words are drawn as text, clipped, and inside boxes of their
// own: markup, a long unbroken run and right-to-left text stay where they
// are.
func TestAProposersWordsAreClippedAndContained(t *testing.T) {
	d := freshRSSDraft()
	d.Draft.Summary = `<script>alert(1)</script> ` + strings.Repeat("x", 250) + " ‏مرحبا‏ end"
	d.Draft.LeftOut = nil
	for i := 0; i < 25; i++ {
		d.Draft.LeftOut = append(d.Draft.LeftOut, "item "+strings.Repeat("y", 150))
	}
	eng := draftsEngine(d)
	hs := newHarness(t, eng)
	for _, path := range []string{"/", "/drafts/" + draftFresh} {
		raw := hs.do("GET", path, "", as(allowed)).Body.String()
		if strings.Contains(raw, "<script>alert") {
			t.Errorf("%s: the summary's markup was drawn", path)
		}
		if strings.Contains(raw, strings.Repeat("x", 201)) || !strings.Contains(raw, "…") {
			t.Errorf("%s: the summary wasn't clipped", path)
		}
	}
	page := hs.do("GET", "/drafts/"+draftFresh, "", as(allowed)).Body.String()
	if n := strings.Count(page, `<li class="words">`); n != maxShownLeftOut+1 || !strings.Contains(page, "…and more") || strings.Contains(page, strings.Repeat("y", 121)) {
		t.Errorf("left out: %d items", n)
	}
	// Every piece of the proposer's text is in a .words box.
	for _, want := range []string{`class="words words-quote"`, `class="summary words words-clamp"`, `<dd class="words mono">1.30.4-ls331</dd>`} {
		if !strings.Contains(page+hs.do("GET", "/", "", as(allowed)).Body.String(), want) {
			t.Errorf("no %s", want)
		}
	}
}

func TestTheDraftRoutesLogNoName(t *testing.T) {
	eng := draftsEngine(freshRSSDraft())
	hs := newHarness(t, eng)
	hs.do("GET", "/drafts/"+draftFresh, "", as(allowed))
	hs.post("/drafts/"+draftFresh+"/review", draftForm("freshrss", "Run the server"))
	for _, l := range hs.logs {
		if strings.Contains(l, allowed) {
			t.Errorf("logged the name: %q", l)
		}
	}
}

// A draft's failing Caddy or compose check holds its details back, as an
// app's does, but names no command: the command line can't review a draft.
func TestADraftsFailingChecksNameNoCommand(t *testing.T) {
	eng := draftsEngine(freshRSSDraft())
	rv := passingDraftReview(eng.drafts, draftFresh, catalog.Choices{}, catalog.Settings{Subdomain: "freshrss", Group: "Run the server"})
	rv.Checks = append(rv.Checks,
		engine.Check{Name: "Caddy config valid with the new route", Detail: "Error: adapting config: DOMAIN=secret.example"},
		engine.Check{Name: "Compose file valid", Detail: "services.freshrss: TOKEN=hush"})
	rv.OK = false
	eng.review = &rv
	hs := newHarness(t, eng)
	page := body(hs.post("/drafts/"+draftFresh+"/review", draftForm("freshrss", "Run the server")))
	mustHave(t, "the failing review", page, "2 checks didn't pass", "Caddy refused the route. Its reason isn't shown here", "Docker compose refused the file. Its reason isn't shown here")
	mustNotHave(t, "the failing review", page, "stack review", "secret.example", "hush", "Install waits")
}

// The catalog lists only drafts whose id is one the engine makes, and
// clips a version past the engine's rule.
func TestTheCatalogsDraftsAreChecked(t *testing.T) {
	odd := freshRSSDraft()
	odd.ID = "not a draft id"
	long := lidarrDraft()
	long.Draft.Version = strings.Repeat("7", 70)
	hs := newHarness(t, draftsEngine(odd, long))
	page := hs.do("GET", "/", "", as(allowed)).Body.String()
	mustNotHave(t, "the catalog", page, "not a draft id", "freshrss")
	mustHave(t, "the catalog", page, strings.Repeat("7", maxShownVersion)+"…")
	mustNotHave(t, "the catalog", page, strings.Repeat("7", maxShownVersion+1))
}

// A draft's badge is the same colour on the catalog and on its page.
func TestADraftsBadgeIsTheSameEverywhere(t *testing.T) {
	gone := freshRSSDraft()
	gone.ID, gone.State = "20261120T110000123456789-grocy", engine.DraftDiscarded
	gone.App, gone.Draft.Image = "grocy", "grocy"
	hs := newHarness(t, draftsEngine(gone, lidarrDraft(), freshRSSDraft()))
	catalogPage := hs.do("GET", "/", "", as(allowed)).Body.String()
	for _, d := range []engine.DraftView{lidarrDraft(), freshRSSDraft()} {
		tone := `badge tone-` + draftTone(d.App) + `" aria-hidden="true">` + initials(d.App)
		mustHave(t, "the catalog", catalogPage, tone)
		mustHave(t, d.App+"'s page", hs.do("GET", "/drafts/"+d.ID, "", as(allowed)).Body.String(), `badge badge-lg tone-`+draftTone(d.App)+`"`)
	}
}

// When the engine answers but won't list the drafts (an older one keeps
// them root's), a draft's page says so; when it doesn't answer, the usual
// screen.
func TestADraftsPageWhenTheDraftsCantBeRead(t *testing.T) {
	eng := draftsEngine()
	eng.draftErr = &api.Error{Status: 403, Message: "only root can do that (aurora-store, on the server)"}
	hs := newHarness(t, eng)
	w := hs.do("GET", "/drafts/"+draftFresh, "", as(allowed))
	if w.Code != 503 || !strings.Contains(text(w), "The drafts couldn't be read") || strings.Contains(text(w), "only root") || strings.Contains(text(w), "isn't answering") {
		t.Errorf("refused: %d\n%s", w.Code, text(w))
	}
	eng.draftErr = errors.New("dial unix: connection refused")
	if w := hs.do("GET", "/drafts/"+draftFresh, "", as(allowed)); w.Code != 503 || !strings.Contains(text(w), "isn't answering") {
		t.Errorf("no answer: %d", w.Code)
	}
	eng.draftErr = &api.Error{Status: 503, Reason: api.ReasonPageOff, Message: "Tinyauth has an OAuth setting"}
	if w := hs.do("GET", "/drafts/"+draftFresh, "", as(allowed)); w.Code != 503 || !strings.Contains(text(w), "switched off") {
		t.Errorf("page off: %d", w.Code)
	}
}

// A draft whose App ID isn't one (an engine edited by hand) is shown
// nowhere: not on the catalog, and its page is a 404.
func TestADraftWithABadAppIDIsShownNowhere(t *testing.T) {
	d := freshRSSDraft()
	d.App = "Fresh RSS"
	hs := newHarness(t, draftsEngine(d))
	mustNotHave(t, "the catalog", hs.do("GET", "/", "", as(allowed)).Body.String(), `id="drafts"`, draftFresh)
	if w := hs.do("GET", "/drafts/"+draftFresh, "", as(allowed)); w.Code != 404 {
		t.Errorf("its page: %d", w.Code)
	}
}

// "Try again" after a draft's review the engine didn't answer goes back to
// the draft's page.
func TestTryAgainGoesBackToTheDraft(t *testing.T) {
	eng := draftsEngine(freshRSSDraft())
	eng.stepErr = errors.New("dial unix: no such file")
	hs := newHarness(t, eng)
	page := body(hs.post("/drafts/"+draftFresh+"/review", draftForm("freshrss", "Run the server")))
	mustHave(t, "the engine down", page, `href="/drafts/`+draftFresh+`">Try again`)
}
