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
	at := func(hms string) time.Time {
		t, _ := time.ParseInLocation("2006-01-02 15:04:05", "2026-11-28 "+hms, time.Local)
		return t
	}

	// serve plays Caddy for one screen. as is the Remote-User it sets ("" for
	// none). Chrome draws only GETs, so a GET of /post/<path>?<form> is sent
	// on as the page's own form would come: a POST of <form> to /<path>, with
	// the page's Origin and token. /post-other-origin and /post-stale are the
	// refused forms.
	serve := func(eng Engine, as string) string {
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
		"21:04:31 → waiting for Bazarr to answer on 127.0.0.1:6767/api/system/ping",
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
		"21:07:31 ✗ Bazarr didn't answer its health check in 3m0s: connection refused",
		"21:07:31 → putting things back",
		"21:07:33 ✓ compose down bazarr",
		"21:07:33 ✓ remove file /opt/mediastack/apps/bazarr/compose.yaml",
		"21:07:33 ✓ remove file /opt/mediastack/apps/bazarr/.env",
		"21:07:33 ✓ remove dir /opt/mediastack/apps/bazarr",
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
	failedInstall := op(installID, "install", "rolled_back", installFailed, "Bazarr didn't answer its health check in 3m0s: connection refused")
	failedInstall.Undo = installUndo(true)
	opsEngine := func(e *fakeEngine, sts ...api.OpStatus) *fakeEngine {
		e.ops = map[string]api.OpStatus{}
		for _, st := range sts {
			e.ops[st.ID] = st
			if st.State == "running" || st.State == "interrupted" || st.State == "rollback_failed" {
				e.activity = append(e.activity, st.Op)
			}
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
		"21:07:33 ✗ couldn't remove dir /opt/mediastack/apps/bazarr: directory not empty")
	rollbackFailed := op(installID, "install", "rollback_failed", stuckLog, "Bazarr didn't answer its health check in 3m0s: connection refused")
	rollbackFailed.Left = []string{"remove_dir /opt/mediastack/apps/bazarr: directory not empty"}
	rollbackFailed.Undo = installUndo(false)

	// Another app, so the screenshot has one running: not in the catalog yet,
	// so it's named as an example.
	speedtest := api.CatalogApp{ID: "speedtest-tracker", Name: "Speedtest Tracker (example)", Summary: "Runs speed tests on a schedule and keeps their history.",
		Image: "lscr.io/linuxserver/speedtest-tracker:latest", Login: "own", Defaults: catalog.Settings{Subdomain: "speedtest", Group: "Run the server", Kuma: true}}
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
		e.recs = append(e.recs, api.InstalledApp{Record: engine.Record{App: "speedtest-tracker", Settings: catalog.Settings{Subdomain: "speedtest", Group: "Run the server", Kuma: true},
			Installed: at("18:42:10"), Op: "20261128T184151000000000-install-speedtest-tracker"}, Address: "https://speedtest.aurorapro.app", AppData: "/srv/appdata/speedtest-tracker"})
		page := engine.Who{Via: "page", UID: 990, Name: name}
		ended := func(o engine.Op, d time.Duration) engine.Op { o.Ended = o.Started.Add(d); return o }
		e.activity = []engine.Op{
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
