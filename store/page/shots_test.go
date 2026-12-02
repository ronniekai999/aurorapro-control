package page

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

// TestScreenshots draws the page's screens with headless Chrome, for the
// PR's screenshots. It runs only when STORE_PAGE_SHOTS names a folder to put
// them in (STORE_PAGE_CHROME: the browser, default /usr/bin/google-chrome):
//
//	STORE_PAGE_SHOTS=/tmp/shots go test -run TestScreenshots ./store/page/
//
// Each screen is served by an httptest server that plays Caddy's part: it
// removes any Remote-* header and sets Remote-User, as the route does with
// Tinyauth's answer. The review is the real engine's (with Docker faked);
// the ops are written as the engine logs them. Nothing here is in the page's
// binary.
func TestScreenshots(t *testing.T) {
	dir := os.Getenv("STORE_PAGE_SHOTS")
	if dir == "" {
		t.Skip("set STORE_PAGE_SHOTS to a folder to draw the screenshots")
	}
	chrome := os.Getenv("STORE_PAGE_CHROME")
	if chrome == "" {
		chrome = "/usr/bin/google-chrome"
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	const name = "demo" // a stand-in name for the screenshots
	// The engine's times are UTC; the page shows them in the stack's zone
	// (every fake engine here names Indianapolis's, as the server's .env does).
	at := func(hms string) time.Time {
		t, _ := time.ParseInLocation("2006-01-02 15:04:05", "2026-11-28 "+hms, time.UTC)
		return t
	}

	// serve plays Caddy for one screen. as is the Remote-User it sets ("" for
	// none). Chrome draws only GETs, so a GET of /post/<path>?<form> is sent
	// on as the page's own form would come: a POST of <form> to /<path>, with
	// the page's Origin and token. /post-other-origin and /post-stale are the
	// refused forms.
	serve := func(eng Engine, as string) string {
		if fe, ok := eng.(*fakeEngine); ok && fe.zone == "" {
			fe.zone = "America/Indiana/Indianapolis"
		}
		p := &Page{
			Settings: Settings{Domain: "aurorapro.app", Dashboard: "dash.aurorapro.app", Allow: []string{name}, TokenKey: testKey},
			Engine:   eng,
		}
		h, err := p.Handler()
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for k := range r.Header {
				if strings.HasPrefix(strings.ToLower(k), "remote-") {
					r.Header.Del(k)
				}
			}
			if as != "" {
				r.Header.Set("Remote-User", as)
			}
			switch {
			case r.URL.Path == "/post-other-origin":
				r.Method = "POST"
				r.Header.Set("Origin", "https://elsewhere.example")
			case r.URL.Path == "/post-stale":
				r.Method = "POST"
				r.Header.Set("Origin", "https://store.aurorapro.app")
				r.Header.Set("Sec-Fetch-Site", "same-origin")
			case strings.HasPrefix(r.URL.Path, "/post/"):
				form := r.URL.Query()
				form.Set("token", Token(testKey, name, time.Now()))
				r.Method = "POST"
				r.URL.Path = strings.TrimPrefix(r.URL.Path, "/post")
				r.URL.RawQuery = ""
				r.Body = io.NopCloser(strings.NewReader(form.Encode()))
				r.ContentLength = int64(len(form.Encode()))
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				r.Header.Set("Origin", "https://store.aurorapro.app")
				r.Header.Set("Sec-Fetch-Site", "same-origin")
			}
			h.ServeHTTP(w, r)
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}

	// The review, as the real engine draws it for this server.
	settings := catalog.Settings{Subdomain: "bazarr", Group: "Find and add", Kuma: true}
	x := newE2EAt(t, "aurorapro.app", "/srv/appdata")
	review, err := x.eng.Review(context.Background(), "bazarr", settings)
	if err != nil || !review.OK {
		t.Fatalf("the engine's review: %v %+v", err, review.Checks)
	}
	failing := review
	failing.Checks = append([]engine.Check(nil), review.Checks...)
	failing.Checks[0] = engine.Check{Name: "Not installed yet", Detail: "a container named bazarr exists already"}
	failing.Checks[2] = engine.Check{Name: failing.Checks[2].Name, Detail: "something is listening on 127.0.0.1:6767 already"}
	failing.OK = false

	// The ops, as the engine logs them.
	const (
		installID = "20261128T210410482113907-install-bazarr"
		removeID  = "20261128T211502113907482-remove-bazarr"
		otherID   = "20261128T212001907482113-install-speedtest-tracker"
	)
	installedApp := func() *fakeEngine {
		e := catalogEngine()
		e.apps[0].Installed = true
		e.recs = []api.InstalledApp{{Record: engine.Record{App: "bazarr", Settings: settings, Installed: at("21:04:45"), Op: installID},
			Address: "https://bazarr.aurorapro.app", AppData: "/srv/appdata/bazarr"}}
		return e
	}
	withReview := func(e *fakeEngine, r engine.Review) *fakeEngine { e.review = &r; return e }

	installLog := []string{
		"21:04:10 → install Bazarr at https://bazarr.aurorapro.app (from the Store page)",
		"21:04:10 ✓ Made /srv/appdata/bazarr",
		"21:04:10 ✓ Wrote apps/bazarr/compose.yaml",
		"21:04:11 → pulling lscr.io/linuxserver/bazarr:latest",
		"21:04:29 ✓ Image ready: lscr.io/linuxserver/bazarr:latest",
		"21:04:31 ✓ Started container bazarr",
		"21:04:31 → waiting for Bazarr to answer on 127.0.0.1:6767/api/system/ping (a first start can take several minutes; the Store waits up to 10 minutes)",
	}
	installDone := append(append([]string(nil), installLog...),
		"21:04:39 ✓ Health check passed: 127.0.0.1:6767/api/system/ping",
		"21:04:39 ✓ Caddy route added: caddy-apps/bazarr.caddy",
		"21:04:40 → checking https://bazarr.aurorapro.app (Caddy gets its certificate on the first visit)",
		"21:04:44 ✓ https://bazarr.aurorapro.app answers, behind Tinyauth",
		"21:04:45 ✓ Tile numbers on: Find and add / Bazarr",
		"21:04:45 done: Bazarr is running at https://bazarr.aurorapro.app",
	)
	installFailed := append(append([]string(nil), installLog...),
		"21:14:31 ✗ Bazarr didn't answer its health check: no answer in 10 minutes; the last: connection refused",
		"21:14:31 → putting things back",
		"21:14:33 ✓ compose down bazarr",
		"21:14:33 ✓ remove file /opt/mediastack/apps/bazarr/compose.yaml",
		"21:14:33 ✓ remove file /opt/mediastack/apps/bazarr/.env",
		"21:14:33 ✓ remove dir /opt/mediastack/apps/bazarr",
	)
	op := func(id, kind, state string, log []string, errText string) api.OpStatus {
		o := engine.Op{ID: id, Kind: kind, App: "bazarr", Settings: settings, State: state, Started: at(log[0][:8]), Error: errText}
		for _, l := range log {
			if strings.HasPrefix(l[9:], "✓ ") && !strings.Contains(l, "putting") && (o.Error == "" || !strings.Contains(strings.Join(log, "\n"), "✗") || !afterFailure(log, l)) {
				o.Steps = append(o.Steps, engine.Step{Name: l[9+len("✓ "):]})
			}
		}
		return api.OpStatus{Op: o, Log: log}
	}
	running := op(installID, "install", "running", installLog, "")
	failedInstall := op(installID, "install", "rolled_back", installFailed, "Bazarr didn't answer its health check: no answer in 10 minutes; the last: connection refused")
	failedInstall.Undo = installUndo(true)
	opsEngine := func(e *fakeEngine, sts ...api.OpStatus) *fakeEngine {
		e.ops = map[string]api.OpStatus{}
		for _, st := range sts {
			e.ops[st.ID] = st
			e.activity = append(e.activity, st.Op) // as the engine lists it
		}
		return e
	}
	removeDone := op(removeID, "remove", "done", []string{
		"21:15:02 → remove bazarr (from the Store page)",
		"21:15:02 ✓ Caddy route removed: caddy-apps/bazarr.caddy",
		"21:15:05 ✓ Stopped and removed container bazarr",
		"21:15:05 ✓ Removed apps/bazarr/compose.yaml (kept its .env and settings)",
		"21:15:05 done: bazarr is removed; its settings folder and .env are kept",
	}, "")
	removeFailed := op(removeID, "remove", "rolled_back", []string{
		"21:15:02 → remove bazarr (from the Store page)",
		"21:15:02 ✓ Caddy route removed: caddy-apps/bazarr.caddy",
		"21:15:32 ✗ stopping bazarr: Error response from daemon: cannot stop container: bazarr: tried to kill container, but did not receive an exit event",
		"21:15:32 → putting things back",
		"21:15:32 ✓ compose up bazarr",
		"21:15:33 ✓ restore file /opt/mediastack/caddy-apps/bazarr.caddy",
		"21:15:33 ✓ caddy reload",
	}, "stopping bazarr: Error response from daemon: cannot stop container: bazarr: tried to kill container, but did not receive an exit event")
	removeFailed.Undo = []engine.Undo{
		{Kind: "caddy_reload", Done: true},
		{Kind: "restore_file", Path: "/opt/mediastack/caddy-apps/bazarr.caddy", Done: true},
		{Kind: "compose_up", App: "bazarr", Done: true},
	}
	// (A copy: appending to installFailed's own array would overwrite its
	// last line.)
	stuckLog := append(append([]string(nil), installFailed[:len(installFailed)-1]...),
		"21:14:33 ✗ couldn't remove dir /opt/mediastack/apps/bazarr: directory not empty")
	rollbackFailed := op(installID, "install", "rollback_failed", stuckLog, "Bazarr didn't answer its health check: no answer in 10 minutes; the last: connection refused")
	rollbackFailed.Left = []string{"remove_dir /opt/mediastack/apps/bazarr: directory not empty"}
	rollbackFailed.Undo = installUndo(false)

	// Another app, so the screenshot has one running.
	speedtest := speedtestApp()
	busy := opsEngine(catalogEngine(), api.OpStatus{Op: engine.Op{ID: otherID, Kind: "install", App: "speedtest-tracker", State: "running", Started: at("21:20:01")}})
	busy.apps = append(busy.apps, speedtest)

	fresh := serve(catalogEngine(), name)
	done := serve(installedApp(), name)
	reviewed := serve(withReview(catalogEngine(), review), name)
	reviewedFail := serve(withReview(catalogEngine(), failing), name)
	live := serve(opsEngine(catalogEngine(), running), name)
	finished := serve(opsEngine(installedApp(), op(installID, "install", "done", installDone, "")), name)
	undone := serve(opsEngine(catalogEngine(), removeDone), name)
	failed := serve(opsEngine(catalogEngine(), failedInstall), name)
	noAnswer := func() string {
		e := withReview(catalogEngine(), review)
		e.stepErr = context.DeadlineExceeded
		return serve(e, name)
	}()
	installedAgain := func() string {
		e := installedApp()
		e.recs[0].Op = "20261128T221500113907482-install-bazarr" // installed again since the confirm was drawn
		return serve(e, name)
	}()
	cantTell := serve(&fakeEngine{err: &api.Error{Status: 503, Reason: api.ReasonPageOff, Message: "couldn't read Tinyauth's settings (docker inspect tinyauth): exit status 1"}}, name)
	undoFailed := serve(opsEngine(installedApp(), removeFailed), name)
	stuck := serve(opsEngine(catalogEngine(), rollbackFailed), name)
	other := serve(busy, name)
	refusing := func() string {
		e := withReview(catalogEngine(), review)
		e.stepErr = &api.Error{Status: 400, Message: "the server changed since this review was made; review it again"}
		return serve(e, name)
	}()
	off := serve(&fakeEngine{err: &api.Error{Status: 503, Reason: api.ReasonPageOff,
		Message: "Tinyauth has an OAuth or LDAP setting (TINYAUTH_LDAP_ADDRESS); the page takes local Tinyauth users only, since another kind of login could carry the same name"}}, name)
	stranger := serve(catalogEngine(), "someone-else")

	// The Installed and Activity tabs: Bazarr installed from the page, after
	// an undo and an earlier install that was put back; another app (an
	// example) installed from the command line.
	listed := func() *fakeEngine {
		e := installedApp()
		ex := speedtest
		ex.Installed = true
		e.apps = append(e.apps, ex)
		e.recs = append(e.recs, api.InstalledApp{Record: engine.Record{App: "speedtest-tracker", Settings: speedtest.Defaults,
			Installed: at("18:42:10"), Op: "20261128T184151000000000-install-speedtest-tracker", Tile: true}, Address: "https://speedtest-tracker.aurorapro.app", AppData: "/srv/appdata/speedtest-tracker"})
		page := engine.Who{Via: "page", UID: 990, Name: name}
		ended := func(o engine.Op, d time.Duration) engine.Op { o.Ended = o.Started.Add(d); return o }
		e.activity = []engine.Op{
			ended(engine.Op{ID: "20261128T214500000000000-tilekey-speedtest-tracker", Kind: "tilekey", App: "speedtest-tracker", State: "done", Started: at("21:45:00"), By: page}, 9*time.Second),
			ended(engine.Op{ID: installID, Kind: "install", App: "bazarr", State: "done", Started: at("21:04:10"), By: page}, 35*time.Second),
			ended(engine.Op{ID: "20261128T203002113907482-remove-bazarr", Kind: "remove", App: "bazarr", State: "done", Started: at("20:30:02"), By: page}, 4*time.Second),
			ended(engine.Op{ID: "20261128T191500000000000-install-bazarr", Kind: "install", App: "bazarr", State: "done", Started: at("19:15:00"), By: engine.Root}, 41*time.Second),
			ended(engine.Op{ID: "20261128T184151000000000-install-speedtest-tracker", Kind: "install", App: "speedtest-tracker", State: "done", Started: at("18:41:51"), By: engine.Root}, 19*time.Second),
			ended(engine.Op{ID: "20261128T183000000000000-install-bazarr", Kind: "install", App: "bazarr", State: "rolled_back", Started: at("18:30:00"), By: engine.Root}, 3*time.Minute+2*time.Second),
			ended(engine.Op{ID: "20261127T221200000000000-install-bazarr", Kind: "install", App: "bazarr", State: "done", Started: at("09:12:00").Add(-24 * time.Hour)}, 52*time.Second),
		}
		return e
	}
	lists := serve(listed(), name)
	listsBusy := func() string {
		e := listed()
		e.activity = append([]engine.Op{{ID: otherID, Kind: "install", App: "speedtest-tracker", State: "running", Started: at("21:20:01"), By: engine.Who{Via: "page", UID: 990, Name: name}}}, e.activity...)
		e.activity[1].State = "interrupted"
		e.activity[1].Ended = time.Time{}
		return serve(e, name)
	}()
	empty := serve(catalogEngine(), name)

	// Speedtest Tracker (step 3.1): its review, as the real engine draws it
	// for this server (a new settings folder: the first admin's password is
	// asked), and as it draws it on a kept folder (no password).
	stSettings := speedtest.Defaults
	stReview, err := x.eng.Review(context.Background(), "speedtest-tracker", stSettings)
	if err != nil || !stReview.OK || stReview.FirstAdmin == nil || !stReview.FirstAdmin.Ask {
		t.Fatalf("the engine's Speedtest review: %v %+v %+v", err, stReview.Checks, stReview.FirstAdmin)
	}
	// The test's stack folder stands in for /opt/mediastack: the compose
	// file's secret mounts are drawn as on the server.
	for i, f := range stReview.Files {
		lines := append([]string(nil), f.Lines...)
		for j := range lines {
			lines[j] = strings.ReplaceAll(lines[j], x.stack, "/opt/mediastack")
		}
		stReview.Files[i].Lines = lines
	}
	stKept := stReview
	stKept.FirstAdmin = &engine.FirstAdmin{Ask: false, User: "admin@example.com"}
	stKept.AppDataKept = true
	stKept.Files = append([]engine.FileChange(nil), stReview.Files...)
	// As the engine draws the files an earlier install kept (its .env, with
	// a tile key, and its secrets folder), and the compose file's note
	// without the first start's password.
	for i, f := range stKept.Files {
		switch {
		case strings.HasSuffix(f.Path, "/compose.yaml"):
			stKept.Files[i].Note = "Starts without the homepage.widget labels; they go in, with a restart, once you save its Tile key on its Store page (a key made in Speedtest Tracker)."
		case strings.HasSuffix(f.Path, "/.env"):
			stKept.Files[i].Action = "keep"
			stKept.Files[i].Note = "Kept from an earlier install. STORE_TILE_KEY: the tile's key, kept from before: if it still opens Speedtest Tracker's API, the tile shows numbers at once; not shown. Mode 0600."
		case strings.HasSuffix(f.Path, "/secrets/app_key"):
			stKept.Files[i].Action = "keep"
			stKept.Files[i].Note = "Kept from an earlier install. APP_KEY: Speedtest Tracker's key, kept as it is (it's never changed: its stored data needs it); not shown. Root's alone (0600, in a 0700 folder), mounted read-only into its container, whose FILE__APP_KEY names it."
		case strings.HasSuffix(f.Path, "/secrets/admin_password"):
			stKept.Files[i].Action = "keep"
			stKept.Files[i].Note = "Kept from before, and not mounted: its admin account is there already, in its kept database; not shown."
		}
	}
	const (
		stInstallID = "20261128T213001482113907-install-speedtest-tracker"
		stTileID    = "20261128T214500113907482-tilekey-speedtest-tracker"
	)
	stEngine := func() *fakeEngine { return &fakeEngine{apps: []api.CatalogApp{bazarr(), speedtest}} }
	stInstalled := func(tile bool) *fakeEngine {
		e := stEngine()
		e.apps[1].Installed = true
		e.recs = []api.InstalledApp{{Record: engine.Record{App: "speedtest-tracker", Settings: stSettings, Installed: at("21:31:02"), Op: stInstallID, Tile: tile},
			Address: "https://speedtest-tracker.aurorapro.app", AppData: "/srv/appdata/speedtest-tracker"}}
		return e
	}
	stOp := func(id, kind, state string, log []string, errText string) api.OpStatus {
		st := op(id, kind, state, log, errText)
		st.App, st.Settings = "speedtest-tracker", stSettings
		return st
	}
	stInstallDone := stOp(stInstallID, "install", "done", []string{
		"21:30:01 → install Speedtest Tracker at https://speedtest-tracker.aurorapro.app (from the Store page)",
		"21:30:01 ✓ Made /srv/appdata/speedtest-tracker",
		"21:30:01 ✓ Wrote apps/speedtest-tracker/secrets/: app_key generated, admin_password as typed (not shown)",
		"21:30:01 ✓ Wrote apps/speedtest-tracker/compose.yaml",
		"21:30:02 → pulling lscr.io/linuxserver/speedtest-tracker:latest",
		"21:30:31 ✓ Image ready: lscr.io/linuxserver/speedtest-tracker:latest",
		"21:30:33 ✓ Started container speedtest-tracker",
		"21:30:33 → waiting for Speedtest Tracker to answer on 127.0.0.1:8765/api/healthcheck",
		"21:30:52 ✓ Health check passed: 127.0.0.1:8765/api/healthcheck",
		"21:30:52 → asking Speedtest Tracker, in its container, whether its first admin is made",
		"21:30:53 ✓ Its first admin is made (checked in its container)",
		"21:30:53 ✓ Caddy route added: caddy-apps/speedtest-tracker.caddy",
		"21:30:53 → checking https://speedtest-tracker.aurorapro.app (Caddy gets its certificate on the first visit)",
		"21:31:01 ✓ https://speedtest-tracker.aurorapro.app answers, behind Tinyauth",
		"21:31:01 → the tile waits for its key, typed on Speedtest Tracker's Store page",
		"21:31:02 ✓ Started container speedtest-tracker again without its first admin's password (it said its admin is made)",
		"21:31:02 done: Speedtest Tracker is running at https://speedtest-tracker.aurorapro.app",
	}, "")
	stInstallDone.Admin = "typed"
	stTileLog := []string{
		"21:45:00 → save the tile key for Speedtest Tracker (from the Store page)",
		"21:45:00 → checking the key opens Speedtest Tracker's API (127.0.0.1:8765/api/v1/results)",
		"21:45:00 ✓ The key opens Speedtest Tracker's API: /api/v1/results",
		"21:45:00 ✓ Saved the tile key in apps/speedtest-tracker/.env (not shown)",
		"21:45:00 ✓ Wrote apps/speedtest-tracker/compose.yaml with the tile's widget",
		"21:45:03 ✓ Restarted container speedtest-tracker with the tile's key",
		"21:45:08 ✓ Health check passed: 127.0.0.1:8765/api/healthcheck",
		"21:45:09 ✓ Tile numbers on: Run the server / Speedtest Tracker (the key opens /api/v1/results)",
		"21:45:09 done: Speedtest Tracker's tile reads its numbers with the new key",
	}
	stTileDone := stOp(stTileID, "tilekey", "done", stTileLog, "")
	stTileRunning := stOp(stTileID, "tilekey", "running", stTileLog[:5], "")
	stTileRefused := stOp(stTileID, "tilekey", "rolled_back", []string{
		"21:45:00 → save the tile key for Speedtest Tracker (from the Store page)",
		"21:45:00 → checking the key opens Speedtest Tracker's API (127.0.0.1:8765/api/v1/results)",
		"21:45:00 ✗ the key didn't open Speedtest Tracker's API at /api/v1/results: the app knows the key but says it isn't allowed what the tile reads (403): make one with the ability its page names",
		"21:45:00 → putting things back",
	}, "the key didn't open Speedtest Tracker's API at /api/v1/results: the app knows the key but says it isn't allowed what the tile reads (403): make one with the ability its page names")
	stFresh := serve(stEngine(), name)
	stReviewed := serve(withReview(stEngine(), stReview), name)
	stReviewedKept := serve(withReview(stEngine(), stKept), name)
	stDone := serve(opsEngine(stInstalled(false), stInstallDone), name)
	stNoKey := serve(stInstalled(false), name)
	stTileOn := serve(stInstalled(true), name)
	stTileOps := serve(opsEngine(stInstalled(true), stTileDone), name)
	stTileLive := serve(opsEngine(stInstalled(false), stTileRunning), name)
	stTileBad := serve(opsEngine(stInstalled(false), stTileRefused), name)
	stQ := url.Values{"subdomain": {stSettings.Subdomain}, "group": {stSettings.Group}, "kuma": {"on"}}.Encode()
	stShort := stQ + "&" + url.Values{"hash": {stReview.Hash}, "admin": {"ask"}, "password": {"fake-short"}, "password_again": {"fake-short"}}.Encode()
	stBadKey := url.Values{"install": {stInstallID}, "key": {"not a key"}}.Encode()

	// Drafts (Store drafts 1.6): Lidarr's proposed by Lumi and FreshRSS's
	// from the command line, as the real engine keeps and reviews them.
	lidarr := lidarrDraft().Draft
	lidarr.LeftOut = []string{"port 6881: torrent port", "/data: its own storage"}
	ldSD, err := x.eng.Propose(lidarr, engine.ProposerLumi)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x.eng.Propose(freshRSSDraft().Draft, engine.ProposerRoot); err != nil {
		t.Fatal(err)
	}
	ldSettings := catalog.Settings{Subdomain: "lidarr", Group: "Find and add"}
	ldReview, err := x.eng.ReviewDraft(context.Background(), ldSD.ID, catalog.Choices{LibraryWrite: true, StackNetwork: true}, &ldSettings)
	if err != nil || !ldReview.OK {
		t.Fatalf("the engine's draft review: %v %+v", err, ldReview.Checks)
	}
	for i, f := range ldReview.Files {
		lines := append([]string(nil), f.Lines...)
		for j := range lines {
			lines[j] = strings.ReplaceAll(lines[j], x.stack, "/opt/mediastack")
		}
		ldReview.Files[i].Lines = lines
	}
	ds, err := x.eng.Drafts()
	if err != nil {
		t.Fatal(err)
	}
	for i := range ds {
		ds[i].Proposed = at("20:15:00").Add(time.Duration(i) * 40 * time.Minute)
	}
	draftEng := func() *fakeEngine { e := catalogEngine(); e.drafts = ds; return e }
	drafted := serve(draftEng(), name)
	draftReviewed := serve(withReview(draftEng(), ldReview), name)
	draftGone := func() string {
		e := draftEng()
		e.drafts = append([]engine.DraftView(nil), ds...)
		e.drafts[0].State = engine.DraftDiscarded
		return serve(e, name)
	}()
	ldQ := url.Values{"subdomain": {"lidarr"}, "group": {"Find and add"}, "library_write": {"on"}, "stack_network": {"on"}}.Encode()

	q := url.Values{"subdomain": {"bazarr"}, "group": {"Find and add"}, "kuma": {"on"}}.Encode()
	installQ := q + "&hash=" + review.Hash
	for _, s := range []struct {
		file, url string
		w, h      int
	}{
		{"01-catalog.png", fresh + "/", 1440, 900},
		{"02-settings.png", fresh + "/apps/bazarr", 1440, 1240},
		{"03-settings-invalid.png", fresh + "/post/apps/bazarr/review?subdomain=Bazarr+App&group=Find+and+add&kuma=on", 1440, 1000},
		{"04-review-passing.png", reviewed + "/post/apps/bazarr/review?" + q, 1440, 2350},
		{"05-review-checks-fail.png", reviewedFail + "/post/apps/bazarr/review?" + q, 1440, 1500},
		{"06-install-live-steps.png", live + "/apps/bazarr/ops/" + installID, 1440, 1000},
		{"07-installed.png", finished + "/apps/bazarr/ops/" + installID, 1440, 1100},
		{"08-app-installed.png", done + "/apps/bazarr", 1440, 1000},
		{"09-undo-confirm.png", done + "/apps/bazarr/undo", 1440, 960},
		{"10-undone.png", undone + "/apps/bazarr/ops/" + removeID, 1440, 900},
		{"11-install-failed-put-back.png", failed + "/apps/bazarr/ops/" + installID, 1440, 1200},
		{"12-undo-failed-put-back.png", undoFailed + "/apps/bazarr/ops/" + removeID, 1440, 1100},
		{"13-putback-failed.png", stuck + "/apps/bazarr/ops/" + installID, 1440, 1300},
		{"14-another-op-running.png", other + "/apps/bazarr", 1440, 1200},
		{"15-back-while-it-runs.png", live + "/apps/bazarr", 1440, 1000},
		{"16-engine-refused.png", refusing + "/post/apps/bazarr/install?" + installQ, 1440, 1240},
		{"17-page-off-503.png", off + "/apps/bazarr", 1440, 820},
		{"18-refused-403.png", stranger + "/", 1440, 760},
		{"19-no-answer-504.png", noAnswer + "/post/apps/bazarr/install?" + installQ, 1440, 760},
		{"20-undo-install-changed.png", installedAgain + "/post/apps/bazarr/remove?install=" + installID, 1440, 1100},
		{"21-page-off-cant-tell-503.png", cantTell + "/apps/bazarr", 1440, 820},
		{"22-installed-tab.png", lists + "/installed", 1440, 900},
		{"23-activity-tab.png", lists + "/activity", 1440, 980},
		{"24-activity-running-and-stopped.png", listsBusy + "/activity", 1440, 1040},
		{"25-installed-empty.png", empty + "/installed", 1440, 700},
		{"26-activity-empty.png", empty + "/activity", 1440, 700},
		{"27-speedtest-catalog.png", stFresh + "/", 1440, 900},
		{"28-speedtest-app.png", stFresh + "/apps/speedtest-tracker", 1440, 1400},
		{"29-speedtest-review-password.png", stReviewed + "/post/apps/speedtest-tracker/review?" + stQ, 1440, 3700},
		{"30-speedtest-review-kept-no-password.png", stReviewedKept + "/post/apps/speedtest-tracker/review?" + stQ, 1440, 3500},
		{"31-speedtest-password-too-short.png", stReviewed + "/post/apps/speedtest-tracker/install?" + stShort, 1440, 3800},
		{"32-speedtest-installed-sign-in.png", stDone + "/apps/speedtest-tracker/ops/" + stInstallID, 1440, 1300},
		{"33-speedtest-tile-key-form.png", stNoKey + "/apps/speedtest-tracker", 1440, 1500},
		{"34-speedtest-tile-key-saving.png", stTileLive + "/apps/speedtest-tracker/ops/" + stTileID, 1440, 1000},
		{"35-speedtest-tile-key-saved.png", stTileOps + "/apps/speedtest-tracker/ops/" + stTileID, 1440, 1100},
		{"36-speedtest-tile-key-refused-by-the-app.png", stTileBad + "/apps/speedtest-tracker/ops/" + stTileID, 1440, 1200},
		{"37-speedtest-tile-key-not-a-key.png", stNoKey + "/post/apps/speedtest-tracker/tilekey?" + stBadKey, 1440, 1500},
		{"38-speedtest-app-tile-on.png", stTileOn + "/apps/speedtest-tracker", 1440, 1500},
		{"39-local-times-installed-tab.png", lists + "/installed", 1440, 1000},
		{"40-local-times-activity-tab.png", lists + "/activity", 1440, 1060},
		{"41-catalog-with-drafts.png", drafted + "/", 1440, 1300},
		{"42-draft-page.png", drafted + "/drafts/" + ldSD.ID, 1440, 2000},
		{"43-draft-review-both-on.png", draftReviewed + "/post/drafts/" + ldSD.ID + "/review?" + ldQ, 1440, 3300},
		{"44-draft-discarded-410.png", draftGone + "/drafts/" + ldSD.ID, 1440, 760},
		{"phone-01-catalog.png", fresh + "/", 390, 1100},
		{"phone-02-settings.png", fresh + "/apps/bazarr", 390, 2000},
		{"phone-03-review-passing.png", reviewed + "/post/apps/bazarr/review?" + q, 390, 4400},
		{"phone-04-review-checks-fail.png", reviewedFail + "/post/apps/bazarr/review?" + q, 390, 3000},
		{"phone-05-install-live-steps.png", live + "/apps/bazarr/ops/" + installID, 390, 1700},
		{"phone-06-installed.png", finished + "/apps/bazarr/ops/" + installID, 390, 2000},
		{"phone-07-undo-confirm.png", done + "/apps/bazarr/undo", 390, 1700},
		{"phone-08-install-failed-put-back.png", failed + "/apps/bazarr/ops/" + installID, 390, 2200},
		{"phone-09-another-op-running.png", other + "/apps/bazarr", 390, 2300},
		{"phone-10-undone.png", undone + "/apps/bazarr/ops/" + removeID, 390, 1700},
		{"phone-11-undo-failed-put-back.png", undoFailed + "/apps/bazarr/ops/" + removeID, 390, 2300},
		{"phone-12-engine-refused.png", refusing + "/post/apps/bazarr/install?" + installQ, 390, 2300},
		{"phone-13-page-off-503.png", off + "/apps/bazarr", 390, 1100},
		{"phone-14-installed-tab.png", lists + "/installed", 390, 1900},
		{"phone-15-activity-tab.png", lists + "/activity", 390, 2400},
		{"phone-16-no-answer-504.png", noAnswer + "/post/apps/bazarr/install?" + installQ, 390, 1000},
		{"phone-17-speedtest-app.png", stFresh + "/apps/speedtest-tracker", 390, 2600},
		{"phone-18-speedtest-review-password.png", stReviewed + "/post/apps/speedtest-tracker/review?" + stQ, 390, 6200},
		{"phone-19-speedtest-password-too-short.png", stReviewed + "/post/apps/speedtest-tracker/install?" + stShort, 390, 6200},
		{"phone-20-speedtest-installed-sign-in.png", stDone + "/apps/speedtest-tracker/ops/" + stInstallID, 390, 2600},
		{"phone-21-speedtest-tile-key-form.png", stNoKey + "/apps/speedtest-tracker", 390, 2800},
		{"phone-22-speedtest-tile-key-saved.png", stTileOps + "/apps/speedtest-tracker/ops/" + stTileID, 390, 2200},
		{"phone-23-catalog-with-drafts.png", drafted + "/", 390, 2200},
		{"phone-24-draft-page.png", drafted + "/drafts/" + ldSD.ID, 390, 3600},
		{"phone-25-draft-review-both-on.png", draftReviewed + "/post/drafts/" + ldSD.ID + "/review?" + ldQ, 390, 6400},
	} {
		out := filepath.Join(dir, s.file)
		cmd := exec.Command(chrome, "--headless=new", "--no-sandbox", "--disable-gpu", "--hide-scrollbars",
			"--force-device-scale-factor=1", "--virtual-time-budget=3000",
			"--window-size="+strconv.Itoa(s.w)+","+strconv.Itoa(s.h), "--screenshot="+out, s.url)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", s.file, err, b)
		}
		t.Logf("%s", out)
	}

	// The script follows a running op: its status says running twice, then
	// done, and the page it ends on is the op's result.
	follow := opsEngine(installedApp(), op(installID, "install", "done", installDone, ""))
	follow.seq = map[string][]api.OpStatus{installID: {running, running, running, op(installID, "install", "done", installDone, "")}}
	followURL := serve(follow, name)
	dom, err := exec.Command(chrome, "--headless=new", "--no-sandbox", "--disable-gpu", "--virtual-time-budget=8000", "--dump-dom", followURL+"/apps/bazarr/ops/"+installID).Output()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(dom), "Bazarr is running") || strings.Contains(string(dom), "data-running") {
		t.Fatalf("the script didn't follow the op to its end:\n%s", dom)
	}
	t.Log("the script followed a running op to its result")
}

// installUndo is a failed Bazarr install's undo list, as the engine journals
// it, each done (or not).
func installUndo(done bool) []engine.Undo {
	return []engine.Undo{
		{Kind: "remove_dir", Path: "/opt/mediastack/apps/bazarr", Done: done},
		{Kind: "remove_file", Path: "/opt/mediastack/apps/bazarr/.env", Done: true},
		{Kind: "remove_file", Path: "/opt/mediastack/apps/bazarr/compose.yaml", Done: true},
		{Kind: "compose_down", App: "bazarr", Done: true},
	}
}

// afterFailure says whether line l comes after the log's first ✗ (a
// put-back's lines, which aren't the op's steps).
func afterFailure(log []string, l string) bool {
	seen := false
	for _, x := range log {
		if strings.Contains(x, "✗") {
			seen = true
		}
		if x == l {
			return seen
		}
	}
	return false
}
