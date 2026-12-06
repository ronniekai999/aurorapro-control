package page

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

const (
	draftFresh   = "20261128T110000123456789-freshrss"
	draftLidarr  = "20261128T113000123456789-lidarr"
	draftFirefox = "20261205T120000123456789-firefox"
	draftBOINC   = "20261205T121500123456789-boinc"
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

// firefoxDraft is a waiting desktop draft Lumi proposed: the HTTP port of
// LinuxServer's 3000/3001 pair, and 1 GB of shared memory.
func firefoxDraft() engine.DraftView {
	return engine.DraftView{ID: draftFirefox, App: "firefox", State: engine.DraftWaiting, Proposed: noon.Add(-20 * time.Minute), By: catalog.ProposerLumi,
		Draft: catalog.Draft{Image: "firefox", Summary: "Firefox Browser is a free and open-source web browser.", Category: "Web Browser",
			Version: "1460.0.0-ls12", Built: "2026-12-01", Port: 3000, Volumes: []string{"/config"}, Desktop: true, ShmMiB: 1024}}
}

// boincDraft is BOINC's: the 8080/8181 pair, and shared memory that isn't
// a whole number of GB.
func boincDraft() engine.DraftView {
	return engine.DraftView{ID: draftBOINC, App: "boinc", State: engine.DraftWaiting, Proposed: noon.Add(-10 * time.Minute), By: catalog.ProposerRoot,
		Draft: catalog.Draft{Image: "boinc", Summary: "BOINC is a platform for high-throughput computing.", Category: "Science",
			Version: "8.2.4-ls247", Built: "2026-12-01", Port: 8080, Volumes: []string{"/config"}, Desktop: true, ShmMiB: 1536}}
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
	if a.Desktop && c.StackNetwork {
		// The engine's own sentence (stackNetworkRisk), so the layout test
		// draws the longest review a desktop gets.
		a.Risks = append(a.Risks, "It joins the stack's network (mediastack_default) as you chose in the review, to reach the stack's apps by name. "+catalog.DesktopStackNetwork)
	}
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
		"A draft is reviewed and installed on this page only",
		// Its Discard, by its draft id.
		`action="/drafts/`+draftFresh+`/discard"`, "Discard the draft")
	mustNotHave(t, "FreshRSS's draft", page, `name="kuma"`, "stack review freshrss", "checked", `action="/apps/`)
	if !eng.askedFor("Drafts") || eng.askedFor("Review", "ReviewDraft", "Install", "InstallDraft", "Discard") {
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
		withHash := draftForm("freshrss", "Run the server")
		withHash.Set("hash", fakeHash)
		for _, rq := range []struct{ method, path, body string }{
			{"GET", "/drafts/" + draftFresh, ""},
			{"POST", "/drafts/" + draftFresh + "/review", draftForm("freshrss", "Run the server").Encode()},
			{"POST", "/drafts/" + draftFresh + "/install", withHash.Encode()},
			{"POST", "/drafts/" + draftFresh + "/discard", draftForm("", "").Encode()},
		} {
			w := hs.do(rq.method, rq.path, rq.body, as(allowed), "Origin: "+origin)
			if w.Code != http.StatusGone {
				t.Errorf("%s %s %s: %d", state, rq.method, rq.path, w.Code)
			}
			mustHave(t, state, text(w), want)
		}
		if eng.askedFor("ReviewDraft", "InstallDraft", "Discard") {
			t.Errorf("%s: the page asked the engine to act: %v", state, eng.asked)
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
		// Its Install, by its draft id, with the choices as the engine
		// reviewed them and the review's hash; and Cancel.
		`action="/drafts/`+draftFresh+`/install"`, `name="hash" value="`+fakeHash+`"`, `name="stack_network" value="on"`,
		"Install freshrss", `href="/drafts/`+draftFresh+`">Cancel`,
		// The form keeps the choices.
		`name="stack_network" checked`, "Review again")
	mustNotHave(t, "the review", page, `action="/apps/freshrss/install"`, "Its library and downloads folders", `name="kuma"`,
		`name="library_write" value="on"`, `name="password"`, "Installing a draft from this page comes with",
		"Shared memory", "Its port", "behind Caddy's HTTPS")

	// Lidarr: library writes on; what it can reach says so, from the
	// engine's review.
	r = hs.post("/drafts/"+draftLidarr+"/review", draftForm("lidarr", "Find and add", "library_write"))
	page = body(r)
	sent = eng.sentNow()
	if last := sent[len(sent)-1]; last.Draft != draftLidarr || last.Choices != (catalog.Choices{LibraryWrite: true}) {
		t.Fatalf("sent: %+v", last)
	}
	mustHave(t, "Lidarr's review", page, "Read and write: you turned writes on", "It can read and change everything under /music (the library folder).",
		"Not joined: it reaches none of the stack's apps by name", `name="library_write" checked`, `name="library_write" value="on"`)
	mustNotHave(t, "Lidarr's review", page, "but not change it", `name="stack_network" value="on"`)
}

// A desktop draft's review says its shared memory and which of
// LinuxServer's pair of ports it publishes; neither is in the proposer's
// words or in what it left out.
func TestADesktopDraftsReview(t *testing.T) {
	eng := draftsEngine(firefoxDraft(), boincDraft())
	hs := newHarness(t, eng)
	for _, c := range []struct {
		id, sub string
		want    []string
		not     []string
	}{
		{draftFirefox, "firefox", []string{"Shared memory", `<span class="row-detail">1 GB</span>`, "Its port", "3000, behind Caddy's HTTPS",
			"LinuxServer also lists 3001 (HTTPS with its own certificate), which the Store doesn't publish."},
			[]string{"8181", "1024 MB"}},
		{draftBOINC, "boinc", []string{"Shared memory", "1536 MB", "8080, behind Caddy's HTTPS", "LinuxServer also lists 8181"},
			[]string{"3001", "1.5 GB"}},
	} {
		r := hs.post("/drafts/"+c.id+"/review", draftForm(c.sub, "Run the server"))
		page := body(r)
		if r.StatusCode != 200 {
			t.Fatalf("%s: %d\n%s", c.sub, r.StatusCode, page)
		}
		mustHave(t, c.sub+"'s review", page, c.want...)
		mustNotHave(t, c.sub+"'s review", page, c.not...)
		// The rows are the review's, after the image's, not in the
		// proposer's words or what it left out.
		page = strings.ReplaceAll(page, "&#39;", "'")
		img := strings.Index(page, "Its image, from LinuxServer")
		shm := strings.Index(page, "Shared memory")
		port := strings.Index(page, "Its port")
		netw := strings.Index(page, "The stack's network")
		if img < 0 || !(img < shm && shm < port && port < netw) {
			t.Errorf("%s: rows out of order: image %d, shared memory %d, port %d, network %d", c.sub, img, shm, port, netw)
		}
	}
	// A draft that isn't a desktop has neither row, though its port is one
	// of a desktop pair's.
	plain := freshRSSDraft()
	plain.Draft.Port = 8080
	hs = newHarness(t, draftsEngine(plain))
	r := hs.post("/drafts/"+draftFresh+"/review", draftForm("rss", "Run the server"))
	if page := body(r); r.StatusCode != 200 || !strings.Contains(page, "Its image, from LinuxServer") {
		t.Fatalf("a draft on 8080: %d\n%s", r.StatusCode, page)
	} else {
		mustNotHave(t, "a draft on 8080", page, "Shared memory", "Its port", "8181")
	}
	// The draft's page, before a review, has neither row.
	hs = newHarness(t, eng)
	w := hs.do("GET", "/drafts/"+draftFirefox, "", as(allowed))
	if w.Code != 200 {
		t.Fatalf("Firefox's page: %d", w.Code)
	}
	mustNotHave(t, "Firefox's page", text(w), "Shared memory", "Its port")
}

// A desktop draft's login chip says it has none, and its risks are a
// desktop's (desktop drafts, step 1.2): on its page, and on an installed
// one's, where the stack network's sentence is the desktop's too, and its
// install's done screen says so. An installed desktop the engine no longer
// lists reads as any such draft.
func TestADesktopDraftSaysItHasNoLogin(t *testing.T) {
	risks := []string{"It runs a whole desktop on the server with no login of its own.",
		"Whoever gets past Tinyauth gets a root terminal in its container (passwordless sudo)",
		"A page or file opened in it is one passwordless sudo away from root in its container.",
		"Its /config is the desktop's home",
		"From it, the server's home network is reachable",
		"they stay after an undo (the Store never deletes app data)."}
	generic := "Whether it has a login of its own is unknown"

	hs := newHarness(t, draftsEngine(firefoxDraft(), freshRSSDraft()))
	page := text(hs.do("GET", "/drafts/"+draftFirefox, "", as(allowed)))
	mustHave(t, "Firefox's page", page, append([]string{"Its own login: none"}, risks...)...)
	mustNotHave(t, "Firefox's page", page, "Its own login: not known", generic)
	r := hs.post("/drafts/"+draftFirefox+"/review", draftForm("firefox", "Run the server"))
	page = body(r)
	if r.StatusCode != 200 {
		t.Fatalf("Firefox's review: %d\n%s", r.StatusCode, page)
	}
	mustHave(t, "Firefox's review", page, "Its own login: none")
	mustNotHave(t, "Firefox's review", page, "Its own login: not known")
	page = text(hs.do("GET", "/drafts/"+draftFresh, "", as(allowed)))
	mustHave(t, "FreshRSS's page", page, "Its own login: not known", generic)
	mustNotHave(t, "FreshRSS's page", page, "Its own login: none", "root terminal")

	stack := "It's on the stack's network (mediastack_default), as you chose. Every app there (the arrs, Seerr, Lumi and its tools, " +
		"other Store apps) can open its desktop directly, without Tinyauth: it has no login of its own, so they get a root terminal in it."
	plainStack := "It's on the stack's network (mediastack_default), as you chose: it can reach the stack's apps' web ports"
	for _, listed := range []bool{true, false} {
		d := firefoxDraft()
		d.State = engine.DraftInstalled
		eng := draftsEngine(freshRSSDraft())
		if listed {
			eng.drafts = append(eng.drafts, d)
		}
		c := catalog.Choices{StackNetwork: true}
		set := catalog.Settings{Subdomain: "firefox", Group: "Run the server"}
		const opFirefox = "20261205T121000123456789-install-firefox"
		eng.recs = []api.InstalledApp{{Record: engine.Record{App: "firefox", Settings: set,
			Image: "lscr.io/linuxserver/firefox:latest", Installed: noon, Op: opFirefox, Draft: draftFirefox, HostPort: catalog.DraftPortMin, Choices: c},
			Address: "https://firefox.example.org", AppData: "/srv/appdata/firefox"}}
		st := fakeOp(opFirefox, "install", "done", "Image pulled: lscr.io/linuxserver/firefox:latest", "Started: firefox")
		st.Draft, st.Choices, st.Settings = draftFirefox, c, set
		eng.ops = map[string]api.OpStatus{opFirefox: st}
		eng.activity = []engine.Op{st.Op}
		hs := newHarness(t, eng)
		w := hs.do("GET", "/apps/firefox", "", as(allowed))
		page := text(w)
		if w.Code != 200 {
			t.Fatalf("installed Firefox (listed %v): %d\n%s", listed, w.Code, page)
		}
		w = hs.do("GET", "/apps/firefox/ops/"+opFirefox, "", as(allowed))
		done := text(w)
		if w.Code != 200 {
			t.Fatalf("Firefox's install (listed %v): %d\n%s", listed, w.Code, done)
		}
		if listed {
			mustHave(t, "installed Firefox", page, append([]string{"Its own login: none", stack}, risks...)...)
			mustNotHave(t, "installed Firefox", page, "Its own login: not known", generic, plainStack)
			mustHave(t, "Firefox's install", done, "It has no login of its own: Tinyauth is the only thing in front of it, and past it is a root terminal.")
			mustNotHave(t, "Firefox's install", done, "Whether it has a login of its own is unknown")
		} else {
			mustHave(t, "installed Firefox, no longer listed", page, "Its own login: not known", generic, plainStack)
			mustNotHave(t, "installed Firefox, no longer listed", page, "Its own login: none", "root terminal")
			mustHave(t, "Firefox's install, no longer listed", done, "Whether it has a login of its own is unknown: until it has one")
			mustNotHave(t, "Firefox's install, no longer listed", done, "root terminal")
		}
	}
}

func TestShmWords(t *testing.T) {
	for mib, want := range map[int]string{64: "64 MB", 1024: "1 GB", 1536: "1536 MB", 2048: "2 GB"} {
		if got := shmWords(mib); got != want {
			t.Errorf("%d MiB: %q, want %q", mib, got, want)
		}
	}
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
	eng.opID = opDraftInstall
	hs.do("GET", "/drafts/"+draftFresh, "", as(allowed))
	hs.post("/drafts/"+draftFresh+"/review", draftForm("freshrss", "Run the server"))
	f := draftForm("freshrss", "Run the server")
	f.Set("hash", fakeHash)
	hs.post("/drafts/"+draftFresh+"/install", f)
	hs.post("/drafts/"+draftFresh+"/discard", url.Values{})
	if eng.times("InstallDraft") != 1 || eng.times("Discard") != 1 {
		t.Fatalf("asked: %v", eng.asked)
	}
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
	mustNotHave(t, "the failing review", page, "stack review", "secret.example", "hush", `/install"`, `name="hash"`)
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

// ---- a draft's install, discard and undo (Store drafts 1.7) ----------------------

// draftOp is an op of lidarr's draft (draftLidarr), with its choices and
// settings as the engine journals them.
func draftOp(id, kind, state string, c catalog.Choices, steps ...string) api.OpStatus {
	st := fakeOp(id, kind, state, steps...)
	st.Draft, st.Settings = draftLidarr, catalog.Settings{Subdomain: "music", Group: "Find and add"}
	if kind == "install" {
		st.Choices = c
	}
	return st
}

// installedDraftEngine has lidarr installed from its draft, with the stack
// network on and the library read-only, by op opDraftInstall.
func installedDraftEngine() *fakeEngine {
	d := lidarrDraft()
	d.State = engine.DraftInstalled
	eng := draftsEngine(freshRSSDraft(), d)
	c := catalog.Choices{StackNetwork: true}
	eng.recs = []api.InstalledApp{{Record: engine.Record{App: "lidarr", Settings: catalog.Settings{Subdomain: "music", Group: "Find and add"},
		Image: "lscr.io/linuxserver/lidarr:latest", Installed: noon, Op: opDraftInstall, Draft: draftLidarr, HostPort: catalog.DraftPortMin, Choices: c},
		Address: "https://music.example.org", AppData: "/srv/appdata/lidarr"}}
	st := draftOp(opDraftInstall, "install", "done", c, "Image pulled: lscr.io/linuxserver/lidarr:latest", "Started: lidarr")
	eng.ops = map[string]api.OpStatus{opDraftInstall: st}
	eng.activity = []engine.Op{st.Op}
	eng.opID = opDraftRemove
	return eng
}

func TestADraftsInstall(t *testing.T) {
	eng := draftsEngine(freshRSSDraft(), lidarrDraft())
	eng.opID = opDraftInstall
	hs := newHarness(t, eng)

	// Lidarr's, as reviewed: both choices and the hash, by its draft id;
	// a Kuma box sent anyway is dropped (a draft gets no check).
	f := draftForm("music", "Find and add", "library_write", "stack_network", "kuma")
	f.Set("hash", fakeHash)
	r := hs.post("/drafts/"+draftLidarr+"/install", f)
	if r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/apps/lidarr/ops/"+opDraftInstall {
		t.Fatalf("install: %d %q\n%s", r.StatusCode, r.Header.Get("Location"), body(r))
	}
	want := sent{Method: "InstallDraft", Draft: draftLidarr, Choices: catalog.Choices{LibraryWrite: true, StackNetwork: true},
		Settings: catalog.Settings{Subdomain: "music", Group: "Find and add"}, Hash: fakeHash, User: allowed}
	if s := eng.sentNow(); len(s) != 1 || s[0] != want {
		t.Fatalf("sent: %+v", s)
	}

	// FreshRSS mounts no library folder: library writes sent anyway aren't
	// passed on.
	f = draftForm("rss", "Run the server", "library_write")
	f.Set("hash", fakeHash)
	hs.post("/drafts/"+draftFresh+"/install", f)
	if s := eng.sentNow(); len(s) != 2 || s[1].Draft != draftFresh || s[1].Choices != (catalog.Choices{}) {
		t.Fatalf("sent: %+v", s)
	}

	// Not from a review (no hash, or not one), or settings that fail:
	// nothing is sent, and the draft's page says why.
	bad := map[string]url.Values{"no hash": draftForm("music", "Find and add"), "not a hash": draftForm("music", "Find and add"), "a bad address": draftForm("-music", "Find and add")}
	bad["not a hash"].Set("hash", "abc")
	bad["a bad address"].Set("hash", fakeHash)
	for name, f := range bad {
		r := hs.post("/drafts/"+draftLidarr+"/install", f)
		page := body(r)
		if r.StatusCode != 200 {
			t.Errorf("%s: %d", name, r.StatusCode)
		}
		mustHave(t, name, page, "That install didn't come from a review", `id="proposed"`)
	}
	if n := len(eng.sentNow()); n != 2 {
		t.Errorf("%d sent", n)
	}
}

func TestADraftsInstallRefused(t *testing.T) {
	form := func() url.Values {
		f := draftForm("lidarr", "Find and add")
		f.Set("hash", fakeHash)
		return f
	}
	for _, c := range []struct {
		name string
		err  error
		code int
		want []string
	}{
		{"an op running", &api.Error{Status: 409, Message: "busy"}, 200, []string{"Another Store operation is running", `id="proposed"`}},
		{"installed meanwhile", &api.Error{Status: 409, Reason: engine.ReasonDraftInstalled, Message: "draft " + draftLidarr + " is being installed"},
			200, []string{"The install didn't start", "is being installed"}},
		{"its week over", &api.Error{Status: 409, Reason: engine.ReasonDraftExpired, Message: "draft " + draftLidarr + " has expired"},
			200, []string{"The install didn't start", "has expired"}},
		{"its checks fail now", &api.Error{Status: 400, Message: "the review's checks don't pass: Caddy config valid: DOMAIN=secret.example"},
			200, []string{"The install didn't start", "review it again to see which"}},
		{"no answer", errors.New("read unix: i/o timeout"), 504,
			[]string{"The engine didn't say whether the install started", "The draft's page says so if it did", `href="/drafts/` + draftLidarr + `">Go to the draft's page`}},
		{"a failure on its side", &api.Error{Status: 500, Message: "something broke"}, 504, []string{"The engine didn't say whether the install started"}},
		{"the page off", &api.Error{Status: 503, Reason: api.ReasonPageOff, Message: "Tinyauth has an OAuth setting"}, 503, []string{"switched off"}},
	} {
		eng := draftsEngine(lidarrDraft())
		eng.stepErr = c.err
		hs := newHarness(t, eng)
		r := hs.post("/drafts/"+draftLidarr+"/install", form())
		page := body(r)
		if r.StatusCode != c.code {
			t.Errorf("%s: %d", c.name, r.StatusCode)
		}
		mustHave(t, c.name, page, c.want...)
		mustNotHave(t, c.name, page, "secret.example", "something broke", `href="/apps/lidarr"`)
	}
}

func TestADraftsDiscard(t *testing.T) {
	eng := draftsEngine(freshRSSDraft(), lidarrDraft())
	hs := newHarness(t, eng)
	r := hs.post("/drafts/"+draftFresh+"/discard", url.Values{})
	if r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/drafts/"+draftFresh {
		t.Fatalf("discard: %d %q", r.StatusCode, r.Header.Get("Location"))
	}
	if s := eng.sentNow(); len(s) != 1 || s[0] != (sent{Method: "Discard", Draft: draftFresh, User: allowed}) {
		t.Fatalf("sent: %+v", s)
	}
	// Its page says so; the catalog lists only the other.
	if w := hs.do("GET", "/drafts/"+draftFresh, "", as(allowed)); w.Code != http.StatusGone || !strings.Contains(text(w), "This draft was discarded") {
		t.Errorf("its page: %d", w.Code)
	}
	page := hs.do("GET", "/", "", as(allowed)).Body.String()
	mustNotHave(t, "the catalog", page, draftFresh)
	mustHave(t, "the catalog", page, draftLidarr)

	for _, c := range []struct {
		name string
		err  error
		code int
		want []string
	}{
		{"an op running", &api.Error{Status: 409, Message: "busy"}, 200, []string{"Another Store operation is running", `id="proposed"`, "Discard the draft"}},
		{"no answer", errors.New("read unix: i/o timeout"), 504,
			[]string{"The engine didn't say whether the draft was discarded", `href="/drafts/` + draftLidarr + `">Go to the draft's page`, "aurora-store drafts"}},
		{"a failure on its side", &api.Error{Status: 500, Message: "/var/lib/aurora-store/drafts: no space"}, 504, []string{"may have been discarded anyway"}},
		{"the page off", &api.Error{Status: 503, Reason: api.ReasonPageOff, Message: "Tinyauth has an OAuth setting"}, 503, []string{"switched off"}},
	} {
		eng := draftsEngine(lidarrDraft())
		eng.stepErr = c.err
		hs := newHarness(t, eng)
		r := hs.post("/drafts/"+draftLidarr+"/discard", url.Values{})
		page := body(r)
		if r.StatusCode != c.code {
			t.Errorf("%s: %d", c.name, r.StatusCode)
		}
		mustHave(t, c.name, page, c.want...)
		mustNotHave(t, c.name, page, "/var/lib", "no space")
	}

	// No longer a draft to discard (installed, or discarded on the command
	// line, since its page was drawn): its page, which says what it is now.
	for _, reason := range []string{engine.ReasonDraftInstalled, engine.ReasonDraftDiscarded, engine.ReasonDraftUnknown} {
		eng := draftsEngine(lidarrDraft())
		eng.stepErr = &api.Error{Status: 409, Reason: reason, Message: "draft " + draftLidarr + ": no"}
		r := newHarness(t, eng).post("/drafts/"+draftLidarr+"/discard", url.Values{})
		if r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/drafts/"+draftLidarr {
			t.Errorf("%s: %d %q", reason, r.StatusCode, r.Header.Get("Location"))
		}
	}

	// While an op runs, Discard waits, as Review does.
	eng = draftsEngine(lidarrDraft())
	eng.activity = []engine.Op{fakeOp(opOther, "install", "running").Op}
	page = newHarness(t, eng).do("GET", "/drafts/"+draftLidarr, "", as(allowed)).Body.String()
	mustHave(t, "the draft's page while an op runs", page, `disabled aria-describedby="discard-locked"`, "Discarding waits until the operation above has ended")
}

// An installed draft is an app of its own on the page: its page (from its
// record, with the Store's words, not the proposer's), its undo, the
// Installed tab and the Activity tab, and its install's op page.
func TestAnInstalledDraftsPages(t *testing.T) {
	eng := installedDraftEngine()
	hs := newHarness(t, eng)

	w := hs.do("GET", "/apps/lidarr", "", as(allowed))
	page := text(w)
	if w.Code != 200 {
		t.Fatalf("its page: %d\n%s", w.Code, page)
	}
	mustHave(t, "its page", page, "<h1>lidarr</h1>", "Installed from a draft: an app from LinuxServer's list", "Its own login: not known",
		`href="https://music.example.org"`, "Open lidarr", `href="/apps/lidarr/undo"`, "stack undo lidarr", "What to know",
		"Proposed from the command line from LinuxServer's list", "It can read everything under /music (the library folder), but not change it.",
		"It's on the stack's network (mediastack_default), as you chose")
	mustNotHave(t, "its page", page, "A music collection manager", "No login of its own", `action="/drafts/`, `name="subdomain"`,
		"The install pulls whatever", "Uptime Kuma check</dt><dd>Yes", "tile and check")

	page = text(hs.do("GET", "/apps/lidarr/undo", "", as(allowed)))
	mustHave(t, "its undo", page, "Take lidarr out?", `action="/apps/lidarr/remove"`, `name="install" value="`+opDraftInstall+`"`,
		"It was installed from a draft, which can't be installed again once undone")
	r := hs.post("/apps/lidarr/remove", url.Values{"install": {opDraftInstall}})
	if r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/apps/lidarr/ops/"+opDraftRemove {
		t.Fatalf("its undo: %d %q", r.StatusCode, r.Header.Get("Location"))
	}
	if s := eng.sentNow(); len(s) != 1 || s[0] != (sent{Method: "Remove", App: "lidarr", User: allowed}) {
		t.Fatalf("sent: %+v", s)
	}

	page = text(hs.do("GET", "/installed", "", as(allowed)))
	mustHave(t, "the Installed tab", page, `<a href="/apps/lidarr">lidarr</a>`, "Find and add · from a draft", `href="/apps/lidarr/undo"`,
		`href="/apps/lidarr/ops/`+opDraftInstall+`"`, "Installed from a draft")
	mustNotHave(t, "the Installed tab", page, "isn't in the Store's catalog any more")

	page = text(hs.do("GET", "/activity", "", as(allowed)))
	mustHave(t, "the Activity tab", page, "Install lidarr, from a draft", `href="/apps/lidarr/ops/`+opDraftInstall+`"`)

	page = text(hs.do("GET", "/apps/lidarr/ops/"+opDraftInstall, "", as(allowed)))
	mustHave(t, "its install's op page", page, "lidarr is running", "Nobody has written a Store entry for it", "Open lidarr",
		`href="/apps/lidarr/undo"`, `<a href="/apps/lidarr">lidarr</a>`)
	mustNotHave(t, "its install's op page", page, "Sign in at")

	// Its draft no longer listed (the engine won't list them, or the file
	// is gone): its page, from its record alone.
	for name, edit := range map[string]func(*fakeEngine){
		"not listed":     func(e *fakeEngine) { e.drafts = nil },
		"drafts refused": func(e *fakeEngine) { e.draftErr = &api.Error{Status: 403, Message: "only root can do that"} },
	} {
		eng := installedDraftEngine()
		eng.recs[0].Choices.LibraryWrite = true
		edit(eng)
		hs := newHarness(t, eng)
		w := hs.do("GET", "/apps/lidarr", "", as(allowed))
		if w.Code != 200 {
			t.Fatalf("%s: %d", name, w.Code)
		}
		// What its record says it can reach: both choices.
		mustHave(t, name, text(w), "Its draft isn't listed by the engine any more", "Whether it has a login of its own is unknown",
			"It's on the stack's network", "It can read and change everything in the library and downloads folders it mounts", `href="/apps/lidarr/undo"`)
		mustHave(t, name+": the Installed tab", text(hs.do("GET", "/installed", "", as(allowed))), `<a href="/apps/lidarr">lidarr</a>`, "from a draft")
		for _, l := range hs.logs {
			if strings.Contains(l, "only root") {
				t.Errorf("%s: the engine's words were logged: %q", name, l)
			}
		}
	}
}

// A draft's op whose app nothing else knows (an install before its record
// is written, or one that failed; an undo once it's done) has its page all
// the same, found by the op.
func TestADraftsOpPagesWithoutItsRecord(t *testing.T) {
	both := catalog.Choices{LibraryWrite: true, StackNetwork: true}
	for _, c := range []struct {
		name  string
		state string // the draft's
		op    api.OpStatus
		want  []string
		not   []string
	}{
		{"installing", engine.DraftInstalling, draftOp(opDraftInstall, "install", "running", both, "Image pulled"),
			[]string{"Installing lidarr", "<span>lidarr</span>", "data-running"}, []string{`href="/drafts/`}},
		{"failed", engine.DraftWaiting, draftOp(opDraftInstall, "install", "rolled_back", both, "Image pulled"),
			[]string{"The install didn't finish", "The draft is still waiting", `href="/drafts/` + draftLidarr + `">Back to the draft`}, []string{"Open lidarr"}},
		{"undone", engine.DraftUndone, draftOp(opDraftRemove, "remove", "done", catalog.Choices{}, "Container removed"),
			[]string{"lidarr is removed", "This draft can't be installed again", "Back to the catalog"}, []string{"Install it again", "Uptime Kuma check are gone", `href="/drafts/`}},
	} {
		d := lidarrDraft()
		d.State = c.state
		eng := draftsEngine(d)
		eng.ops = map[string]api.OpStatus{c.op.ID: c.op}
		hs := newHarness(t, eng)
		w := hs.do("GET", "/apps/lidarr/ops/"+c.op.ID, "", as(allowed))
		page := text(w)
		if w.Code != 200 {
			t.Fatalf("%s: %d\n%s", c.name, w.Code, page)
		}
		mustHave(t, c.name, page, c.want...)
		mustNotHave(t, c.name, page, c.not...)
		if w := hs.do("GET", "/apps/lidarr/ops/"+c.op.ID+"/status", "", as(allowed)); w.Code != 200 {
			t.Errorf("%s: its status: %d", c.name, w.Code)
		}
		// Its app has no page until it's installed.
		if w := hs.do("GET", "/apps/lidarr", "", as(allowed)); w.Code != 404 {
			t.Errorf("%s: /apps/lidarr: %d", c.name, w.Code)
		}
	}

	// Its draft not listed: the op alone, with no link to a page.
	eng := draftsEngine()
	eng.ops = map[string]api.OpStatus{opDraftRemove: draftOp(opDraftRemove, "remove", "done", catalog.Choices{})}
	w := newHarness(t, eng).do("GET", "/apps/lidarr/ops/"+opDraftRemove, "", as(allowed))
	if w.Code != 200 {
		t.Fatalf("not listed: %d", w.Code)
	}
	mustHave(t, "not listed", text(w), "lidarr is removed", "<span>lidarr</span>")
	mustNotHave(t, "not listed", text(w), `href="/drafts/`, `href="/apps/lidarr"`)

	// Not a draft's op of that app: 404, as for any app the page doesn't
	// know.
	for name, st := range map[string]api.OpStatus{
		"no draft": fakeOp(opDraftInstall, "install", "done"),
		"another app's": func() api.OpStatus {
			s := draftOp(opDraftInstall, "install", "done", both)
			s.App = "freshrss"
			return s
		}(),
		"a bad draft id": func() api.OpStatus { s := draftOp(opDraftInstall, "install", "done", both); s.Draft = "../x"; return s }(),
	} {
		eng := draftsEngine(lidarrDraft())
		eng.ops = map[string]api.OpStatus{opDraftInstall: st}
		if w := newHarness(t, eng).do("GET", "/apps/lidarr/ops/"+opDraftInstall, "", as(allowed)); w.Code != 404 {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	eng = draftsEngine(lidarrDraft())
	if w := newHarness(t, eng).do("GET", "/apps/lidarr/ops/"+opDraftInstall, "", as(allowed)); w.Code != 404 {
		t.Errorf("no such op: %d", w.Code)
	}
}

// ---- step 1.6's lows -----------------------------------------------------------

// A draft's review waits while another op runs, as an app's does: the
// engine isn't asked, and the notice says why.
func TestADraftsReviewWaitsWhileAnOpRuns(t *testing.T) {
	eng := draftsEngine(lidarrDraft())
	eng.activity = []engine.Op{fakeOp(opOther, "install", "running").Op}
	hs := newHarness(t, eng)
	r := hs.post("/drafts/"+draftLidarr+"/review", draftForm("lidarr", "Find and add"))
	page := body(r)
	if r.StatusCode != 200 {
		t.Fatalf("review: %d", r.StatusCode)
	}
	mustHave(t, "the review while an op runs", page, "Another Store operation is running", "Review waits until the operation above has ended", `id="proposed"`)
	mustNotHave(t, "the review while an op runs", page, "Every check passed", `/install"`)
	if eng.askedFor("ReviewDraft") {
		t.Error("the engine was asked for a review")
	}
}

// A draft's dates are shown in the stack's time zone, on the catalog and on
// its page.
func TestADraftsDatesAreInTheStacksZone(t *testing.T) {
	eng := draftsEngine(freshRSSDraft())
	eng.zone = "America/Indiana/Indianapolis"
	hs := newHarness(t, eng)
	mustHave(t, "the catalog", text(hs.do("GET", "/", "", as(allowed))), "Proposed 28 Nov 2026, 6:00 AM EST · waits until 5 Dec 2026, 6:00 AM EST")
	page := text(hs.do("GET", "/drafts/"+draftFresh, "", as(allowed)))
	mustHave(t, "the draft's page", page, "28 Nov 2026, 6:00 AM EST", "5 Dec 2026, 6:00 AM EST")
	mustNotHave(t, "the draft's page", page, "11:00 AM UTC")
}

// "Try again" goes back to a draft's page only for a draft id the engine
// makes; anything else goes to the catalog.
func TestTryAgainNamesOnlyADraftID(t *testing.T) {
	eng := draftsEngine(freshRSSDraft())
	eng.err = errors.New("dial unix: no such file")
	hs := newHarness(t, eng)
	page := body(hs.post("/drafts/not-a-draft/review", draftForm("freshrss", "Run the server")))
	mustHave(t, "the engine down", page, `href="/">Try again`)
	mustNotHave(t, "the engine down", page, `href="/drafts/not-a-draft"`)
}

// A build date past the engine's rule is clipped on the page too.
func TestADraftsBuildDateIsClipped(t *testing.T) {
	d := freshRSSDraft()
	d.Draft.Built = "2026-11-15T23:59:59-and-more"
	page := text(newHarness(t, draftsEngine(d)).do("GET", "/", "", as(allowed)))
	mustHave(t, "the catalog", page, "2026-11-15…")
	mustNotHave(t, "the catalog", page, "23:59:59", "and-more")
}

// A draft's Install waits while an op needs the server, as an app's does.
func TestADraftsInstallWaitsForAnOpThatNeedsTheServer(t *testing.T) {
	eng := draftsEngine(lidarrDraft())
	eng.activity = []engine.Op{fakeOp(opOther, "install", "interrupted").Op}
	page := body(newHarness(t, eng).post("/drafts/"+draftLidarr+"/review", draftForm("lidarr", "Find and add")))
	mustHave(t, "the review", page, "An earlier operation didn't end cleanly", "Every check passed",
		`data-install data-busy="Starting…">`)
	if !regexp.MustCompile(`<button class="[^"]*" type="submit" disabled data-install`).MatchString(page) {
		t.Error("its Install isn't disabled")
	}
}

// An installed draft's undo that got no answer points to the Activity tab:
// its own page goes once it's undone.
func TestAnInstalledDraftsUndoWithNoAnswer(t *testing.T) {
	eng := installedDraftEngine()
	eng.stepErr = errors.New("read unix: i/o timeout")
	r := newHarness(t, eng).post("/apps/lidarr/remove", url.Values{"install": {opDraftInstall}})
	page := body(r)
	if r.StatusCode != http.StatusGatewayTimeout {
		t.Fatalf("%d", r.StatusCode)
	}
	mustHave(t, "the undo with no answer", page, "The engine didn't say whether the undo started", "The Activity tab shows it if it did", `href="/activity">See the activity`)
}

// A record that names no draft, or a draft id the engine doesn't make, for
// an app no longer in the catalog, isn't shown as an installed draft: the
// engine wouldn't undo it (engine.Removable), so it gets no page and no Undo.
func TestOnlyADraftsRecordMakesAnInstalledDraft(t *testing.T) {
	for name, draft := range map[string]string{"no draft": "", "not a draft id": "../" + draftLidarr} {
		eng := installedDraftEngine()
		eng.recs[0].Draft = draft
		hs := newHarness(t, eng)
		if w := hs.do("GET", "/apps/lidarr", "", as(allowed)); w.Code != 404 {
			t.Errorf("%s: its page: %d", name, w.Code)
		}
		page := text(hs.do("GET", "/installed", "", as(allowed)))
		mustHave(t, name+": the Installed tab", page, "isn't in the Store's catalog any more")
		mustNotHave(t, name+": the Installed tab", page, `href="/apps/lidarr/undo"`, "from a draft")
	}
}

// A failed install's page says its draft waits only while it does: once
// installed again (or discarded), it doesn't.
func TestAFailedDraftInstallSaysTheDraftWaitsOnlyWhenItDoes(t *testing.T) {
	failed := draftOp(opDraftInstall, "install", "rolled_back", catalog.Choices{}, "Image pulled")
	for state, waits := range map[string]bool{engine.DraftWaiting: true, engine.DraftDiscarded: false, engine.DraftInstalled: false} {
		eng := installedDraftEngine()
		eng.drafts[1].State = state
		if state != engine.DraftInstalled {
			eng.recs = nil
		}
		eng.ops[opDraftInstall] = failed
		page := text(newHarness(t, eng).do("GET", "/apps/lidarr/ops/"+opDraftInstall, "", as(allowed)))
		if got := strings.Contains(page, "The draft is still waiting"); got != waits {
			t.Errorf("%s: says it waits: %v", state, got)
		}
	}
}
