package page

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

// These tests run the page against the real engine, over its socket: page →
// Client → the engine's API (its caller check, its Tinyauth gate) → the
// engine, with Docker and the probes faked. The caller's uid is stubbed
// (Server.Peer says every caller is the page's user), so SO_PEERCRED itself
// isn't read here: store/api's TestTheCallerIsTheSocketsPeer and TestPeerUID
// read it.

// e2eRun plays Docker; on "up -d", Speedtest Tracker makes its database in
// its settings folder (under appdata), as its first start does.
type e2eRun struct{ appdata string }

func (r e2eRun) Run(_ context.Context, _ string, args ...string) (string, error) {
	cmd := strings.Join(args, " ")
	if strings.Contains(cmd, "/speedtest-tracker/compose.yaml up -d") && r.appdata != "" {
		_ = os.WriteFile(filepath.Join(r.appdata, "speedtest-tracker", "database.sqlite"), []byte("SQLite format 3\x00 (a stand-in)"), 0o644)
	}
	switch {
	case strings.HasPrefix(cmd, "ps --filter name=^caddy$"):
		return "caddy\n", nil
	case strings.HasPrefix(cmd, "network inspect"):
		return "mediastack_default\n", nil
	}
	return "", nil
}

// e2eProbe holds the app's health check until released, or fails it.
type e2eProbe struct {
	mu      sync.Mutex
	hold    chan struct{}
	failing bool
}

func (p *e2eProbe) FrontPage(ctx context.Context, port int) error { return p.Health(ctx, port, "/") }

func (p *e2eProbe) Health(ctx context.Context, _ int, _ string) error {
	p.mu.Lock()
	hold, failing := p.hold, p.failing
	p.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if failing {
		return errors.New("connection refused")
	}
	return nil
}

func (p *e2eProbe) Address(context.Context, string, string, bool) error { return nil }

// e2eTileKey is the only key the fake app's API takes; obviously fake.
const e2eTileKey = "7|fakefakefakefakefakefakefakefakefake0001"

func (p *e2eProbe) Key(_ context.Context, _ int, _, key string) error {
	if key != e2eTileKey {
		return &engine.KeyRefused{Status: 401}
	}
	return nil
}

func (p *e2eProbe) set(hold chan struct{}, failing bool) {
	p.mu.Lock()
	p.hold, p.failing = hold, failing
	p.mu.Unlock()
}

type e2e struct {
	*harness
	eng     *engine.Engine
	srv     *api.Server
	probe   *e2eProbe
	appdata string
	stack   string
}

const e2ePageUID = 990

func newE2E(t *testing.T) *e2e { return newE2EAt(t, "example.org", "") }

// newE2EAt is newE2E with the stack's DOMAIN and APPDATA ("": a folder of
// the test's).
func newE2EAt(t *testing.T, domain, appdata string) *e2e {
	t.Helper()
	root := t.TempDir()
	stack := filepath.Join(root, "stack")
	for _, d := range []string{"caddy-apps", "../appdata", "../proc"} {
		if err := os.MkdirAll(filepath.Join(stack, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if appdata == "" {
		appdata = filepath.Join(root, "appdata")
	}
	files := map[string]string{
		filepath.Join(stack, ".env"):      "PUID=1\nPGID=1\nSTACK_TZ=UTC\nDOMAIN=" + domain + "\nAPPDATA=" + appdata + "\n",
		filepath.Join(stack, "Caddyfile"): "import /etc/caddy/apps/*.caddy\n",
		filepath.Join(root, "proc/tcp"):   "  sl  local_address rem_address   st\n",
	}
	for f, b := range files {
		if err := os.WriteFile(f, []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	probe := &e2eProbe{}
	e := engine.New(stack, filepath.Join(root, "state"), e2eRun{appdata: appdata}, probe)
	e.ProcNet = filepath.Join(root, "proc")
	e.Chown = func(string, int, int) error { return nil }
	e.HealthTimeout, e.AddressTimeout, e.KeyTimeout, e.Poll = 5*time.Second, time.Second, 20*time.Millisecond, 5*time.Millisecond
	logs := &api.LogBook{Dir: filepath.Join(root, "state/journal")}
	e.Log = logs.Append
	gate := &api.Gate{}
	gate.Set(nil) // Tinyauth has local users only
	srv := &api.Server{Engine: e, Ctx: context.Background(), Logs: logs, PageUID: e2ePageUID, Gate: gate,
		Peer: func(*http.Request) (int, error) { return e2ePageUID, nil }} // every caller is the page's user

	sock := filepath.Join(root, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	hsrv := &http.Server{Handler: srv.Handler()}
	go hsrv.Serve(ln)
	t.Cleanup(func() { hsrv.Close(); srv.Wait() })

	return &e2e{harness: newPageHarness(t, Client{API: &api.Client{Socket: sock}}), eng: e, srv: srv, probe: probe, appdata: appdata, stack: stack}
}

var hashFieldRE = regexp.MustCompile(`name="hash" value="([0-9a-f]{64})"`)

// review reviews Bazarr from the page and returns the page and its hash.
func (x *e2e) review(form url.Values) (string, string) {
	x.t.Helper()
	r := x.post("/apps/bazarr/review", form)
	page := body(r)
	if r.StatusCode != 200 {
		x.t.Fatalf("review: %d\n%s", r.StatusCode, page)
	}
	m := hashFieldRE.FindStringSubmatch(page)
	if m == nil {
		return page, ""
	}
	return page, m[1]
}

// start sends a form that starts an op, and returns the op's ID.
func (x *e2e) start(path string, form url.Values) string {
	x.t.Helper()
	r := x.post(path, form)
	loc := r.Header.Get("Location")
	if r.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, "/apps/bazarr/ops/") {
		x.t.Fatalf("%s: %d %q\n%s", path, r.StatusCode, loc, body(r))
	}
	return strings.TrimPrefix(loc, "/apps/bazarr/ops/")
}

// status reads an op's status as the page's script does.
func (x *e2e) status(id string) opStatus {
	x.t.Helper()
	w := x.do("GET", "/apps/bazarr/ops/"+id+"/status", "", as(allowed))
	if w.Code != 200 {
		x.t.Fatalf("status: %d %s", w.Code, w.Body.String())
	}
	var st opStatus
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		x.t.Fatal(err)
	}
	return st
}

// wait polls an op's status once every few milliseconds until it has ended.
func (x *e2e) wait(id string) opStatus {
	x.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if st := x.status(id); !st.Running {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	x.t.Fatalf("op %s didn't end", id)
	return opStatus{}
}

func TestTheFlowThroughTheRealEngine(t *testing.T) {
	x := newE2E(t)

	// The app's page: the form, with the engine's groups.
	page := x.do("GET", "/apps/bazarr", "", as(allowed)).Body.String()
	mustHave(t, "the app's page", page, `action="/apps/bazarr/review"`, "<option>Run the server</option>", "Nothing has run yet")

	// Review: the engine's own files and checks.
	page, hash := x.review(formOf("bazarr", "Find and add", true))
	if hash == "" {
		t.Fatalf("no Install in the review:\n%s", page)
	}
	mustHave(t, "the review", page, "Every check passed", "apps/bazarr/compose.yaml", "caddy-apps/bazarr.caddy", "forward_auth",
		"image: &#34;lscr.io/linuxserver/bazarr:latest&#34;", "Address free: bazarr.example.org", "Compose file valid", "Caddy config valid with the new route", "New settings folder")

	// Install, with its health check held: the app's page shows it live.
	hold := make(chan struct{})
	x.probe.set(hold, false)
	id := x.start("/apps/bazarr/install", url.Values{"subdomain": {"bazarr"}, "group": {"Find and add"}, "kuma": {"on"}, "hash": {hash}})
	if !opIDRE.MatchString(id) {
		t.Fatalf("op ID %q isn't one the page takes", id)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		st := x.status(id)
		if !st.Running {
			t.Fatalf("the op ended while held: %+v", st)
		}
		if len(st.Steps) >= 3 && strings.Contains(st.Working, "Waiting for Bazarr") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the op never reached its health check: %+v", st)
		}
		time.Sleep(10 * time.Millisecond)
	}
	page = x.do("GET", "/apps/bazarr", "", as(allowed)).Body.String()
	mustHave(t, "the app's page mid-install", page, "Installing Bazarr", "data-running", "Started container", "Waiting for Bazarr to answer")
	// Its record is written mid-install, so another review goes back to
	// the app's page (which shows the live steps), asking nothing.
	if r := x.post("/apps/bazarr/review", formOf("bazarr", "Find and add", true)); r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/apps/bazarr" {
		t.Fatalf("a review mid-install: %d", r.StatusCode)
	}
	// The undo waits for it.
	page = x.do("GET", "/apps/bazarr/undo", "", as(allowed)).Body.String()
	mustHave(t, "the undo mid-install", page, "Installing Bazarr now", "Undo waits until the operation above has ended")
	close(hold)
	if st := x.wait(id); st.State != "done" {
		t.Fatalf("install: %+v", st)
	}
	page = x.do("GET", "/apps/bazarr/ops/"+id, "", as(allowed)).Body.String()
	mustHave(t, "the installed screen", page, "Bazarr is running", "bazarr.example.org", "tile added to Find and add", "Open Bazarr", `href="/apps/bazarr/undo"`,
		"Health check passed", "answers, behind Tinyauth")
	page = x.do("GET", "/apps/bazarr", "", as(allowed)).Body.String()
	mustHave(t, "the installed app's page", page, "Installed", "Undo install", filepath.Join(x.appdata, "bazarr"))

	// Undo, from its confirm.
	page = x.do("GET", "/apps/bazarr/undo", "", as(allowed)).Body.String()
	mustHave(t, "the undo's confirm", page, "Take Bazarr out?", filepath.Join(x.appdata, "bazarr"), "Its Uptime Kuma check")
	// An undo whose confirm named another install undoes nothing.
	if r := x.post("/apps/bazarr/remove", url.Values{"install": {"20261128T000000000000000-install-bazarr"}}); r.StatusCode != http.StatusConflict {
		t.Fatalf("an undo of another install: %d", r.StatusCode)
	}
	if ops, _ := x.eng.Activity(10); len(ops) != 1 {
		t.Fatalf("it started an op: %d ops", len(ops))
	}
	rid := x.start("/apps/bazarr/remove", url.Values{"install": {id}})
	if st := x.wait(rid); st.State != "done" {
		t.Fatalf("remove: %+v", st)
	}
	page = x.do("GET", "/apps/bazarr/ops/"+rid, "", as(allowed)).Body.String()
	mustHave(t, "the undone screen", page, "Bazarr is removed", "Install it again")
	for _, keep := range []string{filepath.Join(x.appdata, "bazarr"), filepath.Join(x.stack, "apps/bazarr/.env")} {
		if _, err := os.Stat(keep); err != nil {
			t.Errorf("the undo didn't keep %s: %v", keep, err)
		}
	}

	// Again: the review says what's kept, and the install takes it.
	page, hash = x.review(formOf("bazarr", "Find and add", true))
	mustHave(t, "the review after an undo", page, "Settings folder, kept from before", "Its keys, kept from before")
	id2 := x.start("/apps/bazarr/install", url.Values{"subdomain": {"bazarr"}, "group": {"Find and add"}, "kuma": {"on"}, "hash": {hash}})
	if st := x.wait(id2); st.State != "done" {
		t.Fatalf("reinstall: %+v", st)
	}

	// Each op records that the page started it, with the signed-in name.
	ops, err := x.eng.Activity(10)
	if err != nil || len(ops) != 3 {
		t.Fatalf("activity: %v %d", err, len(ops))
	}
	for _, op := range ops {
		if op.By != (engine.Who{Via: "page", UID: e2ePageUID, Name: allowed}) {
			t.Errorf("%s %s was recorded as started by %+v", op.Kind, op.ID, op.By)
		}
	}
	for _, l := range x.logs {
		if strings.Contains(l, allowed) {
			t.Errorf("the page's log line %q names who's signed in", l)
		}
	}
}

// A failed install is put back, and its page says what failed.
func TestAFailedInstallThroughTheRealEngine(t *testing.T) {
	x := newE2E(t)
	x.probe.set(nil, true)
	x.eng.HealthTimeout = 50 * time.Millisecond
	_, hash := x.review(formOf("bazarr", "Find and add", true))
	id := x.start("/apps/bazarr/install", url.Values{"subdomain": {"bazarr"}, "group": {"Find and add"}, "kuma": {"on"}, "hash": {hash}})
	if st := x.wait(id); st.State != "rolled_back" {
		t.Fatalf("a failed install: %+v", st)
	}
	page := x.do("GET", "/apps/bazarr/ops/"+id, "", as(allowed)).Body.String()
	mustHave(t, "the failed install", page, "The install didn't finish", "What failed", "putting things back", "Back to Bazarr")
	page = x.do("GET", "/apps/bazarr", "", as(allowed)).Body.String()
	mustHave(t, "the app's page after it", page, `action="/apps/bazarr/review"`)
	mustNotHave(t, "the app's page after it", page, "notice-", "Undo install")
}

// The engine checks Tinyauth again right before the page's install: a
// setting that came since the last check stops it, and the page says so.
func TestTheEngineRechecksTinyauthBeforeThePagesInstall(t *testing.T) {
	x := newE2E(t)
	_, hash := x.review(formOf("bazarr", "Find and add", true))
	x.srv.Gate.Probe = func(context.Context) error { return api.NotLocalError{Setting: "TINYAUTH_LDAP_ADDRESS"} }
	r := x.post("/apps/bazarr/install", url.Values{"subdomain": {"bazarr"}, "group": {"Find and add"}, "kuma": {"on"}, "hash": {hash}})
	page := body(r)
	if r.StatusCode != 503 || !strings.Contains(page, "The Store page is switched off") || !strings.Contains(page, "TINYAUTH_LDAP_ADDRESS") {
		t.Fatalf("%d\n%s", r.StatusCode, page)
	}
	if ops, _ := x.eng.Activity(10); len(ops) != 0 {
		t.Fatalf("an op started: %+v", ops)
	}
	// And from then on the page is off, until the check says otherwise.
	if w := x.do("GET", "/apps/bazarr", "", as(allowed)); w.Code != 503 {
		t.Fatalf("the page after the check: %d", w.Code)
	}
}

// The public tile reads the engine's saved list without changing it. A bad
// file drops just the update count until the next successful refresh.
func TestSummaryReadsTheSavedListThroughTheEngine(t *testing.T) {
	x := newE2E(t)
	if err := os.MkdirAll(x.eng.StateDir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(x.eng.StateDir, "updates.json")
	now := noon
	x.p.Now = func() time.Time { return now }
	for _, tc := range []struct{ saved, field string }{
		{`{"checked":"2026-11-27T00:00:00Z","entries":[{"name":"caddy","state":"update"},{"name":"plex","state":"failed last time"}]}`, `,"updates":1`},
		{`{"entries":[`, ""},
		{`{"checked":"2026-11-28T00:00:00Z","entries":[{"name":"caddy","state":"current"}]}`, `,"updates":0`},
	} {
		if err := os.WriteFile(path, []byte(tc.saved), 0600); err != nil {
			t.Fatal(err)
		}
		now = now.Add(31 * time.Second)
		w := x.do("GET", "/api/summary", "")
		want := fmt.Sprintf(`{"installed":0,"catalog":%d%s}`, len(catalog.Apps), tc.field)
		if w.Code != 200 || w.Body.String() != want {
			t.Fatalf("got %d %s, want %s", w.Code, w.Body.String(), want)
		}
		if b, err := os.ReadFile(path); err != nil || string(b) != tc.saved {
			t.Fatalf("saved list changed: %v", err)
		}
	}
}

// The tile's counts and the Installed and Activity tabs, through the real
// engine: what an install from the page shows, and that no list shows who
// started it (the engine records the name; only aurora-store status shows
// it).
func TestTheListsAndTheTileThroughTheRealEngine(t *testing.T) {
	x := newE2E(t)
	var mu sync.Mutex
	now := noon
	x.p.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	n := len(catalog.Apps)

	if w := x.do("GET", "/api/summary", ""); w.Code != 200 || w.Body.String() != fmt.Sprintf(`{"installed":0,"catalog":%d}`, n) {
		t.Fatalf("the tile before: %d %s", w.Code, w.Body.String())
	}
	page := x.do("GET", "/activity", "", as(allowed)).Body.String()
	mustHave(t, "the Activity tab before", page, "No operations yet", `>Activity<span class="count">0</span>`)

	_, hash := x.review(formOf("bazarr", "Find and add", true))
	id := x.start("/apps/bazarr/install", url.Values{"subdomain": {"bazarr"}, "group": {"Find and add"}, "kuma": {"on"}, "hash": {hash}})
	if st := x.wait(id); st.State != "done" {
		t.Fatalf("install: %+v", st)
	}

	// The tile keeps its counts 30 s, then sees the install.
	if w := x.do("GET", "/api/summary", ""); w.Body.String() != fmt.Sprintf(`{"installed":0,"catalog":%d}`, n) {
		t.Fatalf("the tile within 30 s: %s", w.Body.String())
	}
	mu.Lock()
	now = noon.Add(31 * time.Second)
	mu.Unlock()
	if w := x.do("GET", "/api/summary", ""); w.Body.String() != fmt.Sprintf(`{"installed":1,"catalog":%d}`, n) {
		t.Fatalf("the tile after: %s", w.Body.String())
	}

	page = x.do("GET", "/installed", "", as(allowed)).Body.String()
	mustHave(t, "the Installed tab", page, `<a href="/apps/bazarr">Bazarr</a>`, `href="https://bazarr.example.org"`, "Find and add",
		filepath.Join(x.appdata, "bazarr"), `href="/apps/bazarr/ops/`+id+`"`, `href="/apps/bazarr/undo"`, `>Installed<span class="count">1</span>`)
	page = x.do("GET", "/activity", "", as(allowed)).Body.String()
	mustHave(t, "the Activity tab", page, "Install Bazarr", "Done", "Started from: </span>Store page", `href="/apps/bazarr/ops/`+id+`"`, id,
		`>Activity<span class="count">1</span>`)
	// The engine has the name on record; the tab shows none (the signed-in
	// name is in the top bar only, outside <main>).
	if ops, _ := x.eng.Activity(10); len(ops) != 1 || ops[0].By.Name != allowed {
		t.Fatalf("the engine's record: %+v", ops)
	}
	for _, path := range []string{"/activity", "/installed", "/apps/bazarr/ops/" + id, "/apps/bazarr/ops/" + id + "/status", "/api/summary"} {
		w := x.do("GET", path, "", as(allowed))
		body := w.Body.String()
		if strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
			body = mainOf(body)
			if body == "" {
				t.Fatalf("%s has no <main>", path)
			}
		}
		if strings.Contains(body, allowed) {
			t.Errorf("%s shows who started the op", path)
		}
	}
}

// Speedtest Tracker through the real engine: the review asks for its first
// admin's password, the install takes it to the app's .env, the done screen
// says how to sign in, and the Tile key saves the tile's key. Neither secret
// is in a page, the page's log, or the journal's records and logs.
func TestSpeedtestThroughTheRealEngine(t *testing.T) {
	x := newE2E(t)
	const password = "fake e2e password \"$x\"" // obviously fake
	form := url.Values{"subdomain": {"speedtest-tracker"}, "group": {"Run the server"}, "kuma": {"on"}}
	r := x.post("/apps/speedtest-tracker/review", form)
	page := body(r)
	m := hashFieldRE.FindStringSubmatch(page)
	if r.StatusCode != 200 || m == nil {
		t.Fatalf("review: %d\n%s", r.StatusCode, page)
	}
	mustHave(t, "the review", page, `name="admin" value="ask"`, `name="password" type="password"`,
		"apps/speedtest-tracker/secrets/admin_password", "ADMIN_PASSWORD: the first admin's password (admin@example.com), typed at install, not shown.",
		"apps/speedtest-tracker/secrets/app_key", "APP_KEY: Speedtest Tracker's key, generated at its first install and never changed after; not shown.",
		"Its tile key (not shown)", "Its key (not shown)", "Its first admin's password (not shown)")
	mustNotHave(t, "the review (its .env holds the tile key only)", page, "Its keys")
	f := url.Values{"subdomain": {"speedtest-tracker"}, "group": {"Run the server"}, "kuma": {"on"}, "hash": {m[1]},
		"admin": {"ask"}, "password": {password}, "password_again": {password}}
	r = x.post("/apps/speedtest-tracker/install", f)
	loc := r.Header.Get("Location")
	if r.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, "/apps/speedtest-tracker/ops/") {
		t.Fatalf("install: %d %q\n%s", r.StatusCode, loc, body(r))
	}
	until := func(path string) string {
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			w := x.do("GET", path+"/status", "", as(allowed))
			var st opStatus
			json.Unmarshal(w.Body.Bytes(), &st)
			if w.Code == 200 && !st.Running {
				return st.State
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("%s didn't end", path)
		return ""
	}
	if s := until(loc); s != "done" {
		t.Fatalf("install: %s", s)
	}
	page = x.do("GET", loc, "", as(allowed)).Body.String()
	mustHave(t, "the done screen", page, "Sign in at https://speedtest-tracker.example.org as admin@example.com with the password you just typed",
		"Its tile shows numbers once you save its Tile key", "#tile-key")
	// The key and the password, in the app's secrets folder, as they are
	// (one value a file, no line break).
	pw, err := os.ReadFile(filepath.Join(x.stack, "apps/speedtest-tracker/secrets/admin_password"))
	key, err2 := os.ReadFile(filepath.Join(x.stack, "apps/speedtest-tracker/secrets/app_key"))
	if err != nil || err2 != nil || string(pw) != password || !strings.HasPrefix(string(key), "base64:") || strings.Contains(string(key), "\n") {
		t.Fatalf("the secret files: %v %v", err, err2)
	}
	if compose, _ := os.ReadFile(filepath.Join(x.stack, "apps/speedtest-tracker/compose.yaml")); strings.Contains(string(compose), "admin_password") {
		t.Fatal("the running compose file still mounts the first admin's password")
	}

	// The tile key, from the app's page.
	page = x.do("GET", "/apps/speedtest-tracker", "", as(allowed)).Body.String()
	install := regexp.MustCompile(`name="install" value="([^"]+)"`).FindStringSubmatch(page)
	if install == nil {
		t.Fatalf("no Tile key form:\n%s", page)
	}
	r = x.post("/apps/speedtest-tracker/tilekey", url.Values{"install": {install[1]}, "key": {e2eTileKey}})
	loc = r.Header.Get("Location")
	if r.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, "/apps/speedtest-tracker/ops/") || !strings.Contains(loc, "-tilekey-") {
		t.Fatalf("tile key: %d %q\n%s", r.StatusCode, loc, body(r))
	}
	if s := until(loc); s != "done" {
		t.Fatalf("tile key: %s", s)
	}
	mustHave(t, "the tile key's page", x.do("GET", loc, "", as(allowed)).Body.String(), "Speedtest Tracker's tile key is saved")
	mustHave(t, "the app's page", x.do("GET", "/apps/speedtest-tracker", "", as(allowed)).Body.String(), "Saved: the tile shows numbers")
	recs, _ := x.eng.Installed()
	if len(recs) != 1 || !recs[0].Tile {
		t.Fatalf("records: %+v", recs)
	}
	// A key the app refuses: the op says so, and nothing changed.
	r = x.post("/apps/speedtest-tracker/tilekey", url.Values{"install": {install[1]}, "key": {"8|fakefakefakefakefakefakefakefakewrong"}})
	if s := until(r.Header.Get("Location")); s != "rolled_back" {
		t.Fatalf("a refused key: %s", s)
	}
	if after, _ := os.ReadFile(filepath.Join(x.stack, "apps/speedtest-tracker/.env")); !strings.Contains(string(after), "STORE_TILE_KEY="+e2eTileKey+"\n") {
		t.Fatal("a refused key changed the .env")
	}

	// Neither secret anywhere but the .env (and the journal's file copies).
	x.noSecret("", password, e2eTileKey, "fake e2e password")
	filepath.Walk(filepath.Join(filepath.Dir(x.stack), "state"), func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() && !strings.Contains(p, "/backup/") {
			b, _ := os.ReadFile(p)
			if strings.Contains(string(b), e2eTileKey) || strings.Contains(string(b), "fake e2e password") {
				t.Errorf("a secret in %s", p)
			}
		}
		return nil
	})
}

// An installed draft counts in the tile's installed count, not in its
// catalog count, and the Installed tab lists it, with its page and undo.
func TestAnInstalledDraftOnTheTileAndTheInstalledTab(t *testing.T) {
	x := newE2E(t)
	sd, err := x.eng.Propose(catalog.Draft{Image: "freshrss", Summary: "A free, self-hostable aggregator for RSS feeds.",
		Category: "RSS", Version: "1.30.4-ls331", Built: "2026-11-15", Port: 80, Volumes: []string{"/config"}}, engine.ProposerRoot)
	if err != nil {
		t.Fatal(err)
	}
	rv, err := x.eng.ReviewDraft(context.Background(), sd.ID, catalog.Choices{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if op, err := x.eng.InstallDraft(context.Background(), sd.ID, catalog.Choices{}, nil, rv.Hash, engine.Who{Via: "page", UID: e2ePageUID, Name: allowed}, nil); err != nil || op.State != "done" {
		t.Fatalf("install: %v %+v", err, op)
	}
	if w := x.do("GET", "/api/summary", ""); w.Body.String() != fmt.Sprintf(`{"installed":1,"catalog":%d}`, len(catalog.Apps)) {
		t.Fatalf("the tile: %s", w.Body.String())
	}
	w := x.do("GET", "/installed", "", as(allowed))
	if w.Code != 200 {
		t.Fatalf("the Installed tab: %d", w.Code)
	}
	mustHave(t, "the Installed tab", w.Body.String(), `<a href="/apps/freshrss">freshrss</a>`, `href="https://freshrss.example.org"`, `>Installed<span class="count">1</span>`,
		`href="/apps/freshrss/undo"`)
	// Installed, it's no longer a draft waiting to be reviewed.
	mustNotHave(t, "the catalog", x.do("GET", "/", "", as(allowed)).Body.String(), `id="drafts"`, sd.ID)
	if w := x.do("GET", "/drafts/"+sd.ID, "", as(allowed)); w.Code != http.StatusGone || !strings.Contains(w.Body.String(), "This draft is installed") ||
		!strings.Contains(w.Body.String(), `href="/apps/freshrss"`) {
		t.Fatalf("the installed draft's page: %d", w.Code)
	}
}

// A draft through the page and the real engine: listed in the catalog,
// its page, and its review by draft id with each choice; installed from the
// page with both off, then (a new draft of it, once undone) with both on,
// each undone from the page; and another discarded from the page, gone from
// the catalog, its page saying so.
func TestADraftOnThePageThroughTheRealEngine(t *testing.T) {
	x := newE2E(t)
	lidarr := catalog.Draft{Image: "lidarr", Summary: "A music collection manager for Usenet and BitTorrent users.",
		Category: "Media Management, Music", Version: "2.13.3.4711-ls52", Built: "2026-11-20", Port: 8686,
		Volumes: []string{"/config", "/music", "/downloads"}, LeftOut: []string{"port 6881: torrent"}}
	sd, err := x.eng.Propose(lidarr, engine.ProposerLumi)
	if err != nil {
		t.Fatal(err)
	}
	page := x.do("GET", "/", "", as(allowed)).Body.String()
	mustHave(t, "the catalog", page, `id="drafts"`, `href="/drafts/`+sd.ID+`"`, "Suggested by Lumi", "A music collection manager")

	w := x.do("GET", "/drafts/"+sd.ID, "", as(allowed))
	if w.Code != 200 {
		t.Fatalf("the draft's page: %d\n%s", w.Code, w.Body.String())
	}
	mustHave(t, "the draft's page", w.Body.String(), "<h1>lidarr</h1>", "port 6881: torrent", `action="/drafts/`+sd.ID+`/review"`,
		`name="library_write">`, "<option selected>Find and add</option>", `action="/drafts/`+sd.ID+`/discard"`)

	review := func(id string, form url.Values) (string, url.Values) {
		t.Helper()
		form.Set("token", Token(testKey, allowed, noon))
		r := x.do("POST", "/drafts/"+id+"/review", form.Encode(), as(allowed), "Origin: "+origin, "Sec-Fetch-Site: same-origin")
		if r.Code != 200 {
			t.Fatalf("review: %d\n%s", r.Code, r.Body.String())
		}
		page := r.Body.String()
		// The review's Install form, as a browser would send it.
		at := strings.Index(page, `action="/drafts/`+id+`/install"`)
		if at < 0 {
			t.Fatalf("the review has no Install:\n%s", page)
		}
		install := url.Values{}
		for _, m := range hiddenRE.FindAllStringSubmatch(page[at:], -1) {
			if m[1] != "token" {
				install.Set(m[1], html.UnescapeString(m[2]))
			}
		}
		return page, install
	}
	installed := func(id string, install url.Values) string {
		t.Helper()
		r := x.post("/drafts/"+id+"/install", install)
		loc := r.Header.Get("Location")
		if r.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, "/apps/lidarr/ops/") {
			t.Fatalf("install: %d %q\n%s", r.StatusCode, loc, body(r))
		}
		op := strings.TrimPrefix(loc, "/apps/lidarr/ops/")
		if st := x.waitApp("lidarr", op); st.State != "done" {
			t.Fatalf("install: %+v", st)
		}
		return op
	}
	undone := func(op string) {
		t.Helper()
		page := x.do("GET", "/apps/lidarr/undo", "", as(allowed)).Body.String()
		mustHave(t, "the undo's confirm", page, "Take lidarr out?", `name="install" value="`+op+`"`, "It was installed from a draft")
		r := x.post("/apps/lidarr/remove", url.Values{"install": {op}})
		loc := r.Header.Get("Location")
		if r.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, "/apps/lidarr/ops/") {
			t.Fatalf("undo: %d %q\n%s", r.StatusCode, loc, body(r))
		}
		rid := strings.TrimPrefix(loc, "/apps/lidarr/ops/")
		if st := x.waitApp("lidarr", rid); st.State != "done" {
			t.Fatalf("undo: %+v", st)
		}
		// Its record gone, the undo's page is found by the op.
		page = x.do("GET", loc, "", as(allowed)).Body.String()
		mustHave(t, "the undone screen", page, "lidarr is removed", "This draft can't be installed again")
		mustNotHave(t, "the undone screen", page, "Install it again")
		if w := x.do("GET", "/apps/lidarr", "", as(allowed)); w.Code != 404 {
			t.Fatalf("lidarr's page once undone: %d", w.Code)
		}
	}
	compose := func() string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(x.stack, "apps/lidarr/compose.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	// Both choices off: the library read-only, no stack network.
	page, install := review(sd.ID, url.Values{"subdomain": {"lidarr"}, "group": {"Find and add"}})
	mustHave(t, "the review", page, "Every check passed", "apps/lidarr/compose.yaml", "lscr.io/linuxserver/lidarr:latest",
		"No compose project lidarr yet", "No network lidarr_default yet", "Port 127.0.0.1:9100 free", "127.0.0.1:9100:8686",
		"/music:ro&#34;", "/downloads:ro&#34;", "Read-only: it can read them", "Not joined", `action="/drafts/`+sd.ID+`/install"`)
	mustNotHave(t, "the review", page, "networks: [stack]")
	if install.Get("hash") == "" || install.Has("library_write") || install.Has("stack_network") || install.Has("kuma") {
		t.Fatalf("the review's Install form: %v", install)
	}
	op := installed(sd.ID, install)
	if c := compose(); !strings.Contains(c, "/music:ro") || strings.Contains(c, "networks:") {
		t.Errorf("the compose file with both off:\n%s", c)
	}
	page = x.do("GET", "/apps/lidarr/ops/"+op, "", as(allowed)).Body.String()
	mustHave(t, "the installed screen", page, "lidarr is running", "Nobody has written a Store entry for it", "Open lidarr", `href="/apps/lidarr/undo"`)
	page = x.do("GET", "/apps/lidarr", "", as(allowed)).Body.String()
	mustHave(t, "the installed draft's page", page, "Installed from a draft", "stack undo lidarr", filepath.Join(x.appdata, "lidarr"))
	mustHave(t, "the Installed tab", x.do("GET", "/installed", "", as(allowed)).Body.String(), `<a href="/apps/lidarr">lidarr</a>`, "from a draft", `href="/apps/lidarr/undo"`)
	mustHave(t, "the Activity tab", x.do("GET", "/activity", "", as(allowed)).Body.String(), "Install lidarr, from a draft", `href="/apps/lidarr/ops/`+op+`"`)
	if w := x.do("GET", "/drafts/"+sd.ID, "", as(allowed)); w.Code != http.StatusGone || !strings.Contains(w.Body.String(), "This draft is installed") {
		t.Fatalf("the installed draft's page: %d", w.Code)
	}
	undone(op)
	if w := x.do("GET", "/drafts/"+sd.ID, "", as(allowed)); w.Code != http.StatusGone || !strings.Contains(w.Body.String(), "This draft was installed and undone") {
		t.Fatalf("the undone draft's page: %d", w.Code)
	}

	// A new draft of it, with both on: read-write, and the stack network
	// (with its check).
	sd2, err := x.eng.Propose(lidarr, engine.ProposerRoot)
	if err != nil {
		t.Fatal(err)
	}
	page, install = review(sd2.ID, url.Values{"subdomain": {"music"}, "group": {"Find and add"}, "library_write": {"on"}, "stack_network": {"on"}})
	mustHave(t, "the review with both on", page, "Every check passed", "networks: [stack]", "/music&#34;", "Address free: music.example.org",
		"Stack network there", "Read and write: you turned writes on", "Joined (mediastack_default)",
		"It can read and change everything under /music (the library folder).")
	mustNotHave(t, "the review with both on", page, "/music:ro")
	if install.Get("library_write") != "on" || install.Get("stack_network") != "on" {
		t.Fatalf("the review's Install form: %v", install)
	}
	op = installed(sd2.ID, install)
	if c := compose(); strings.Contains(c, "/music:ro") || !strings.Contains(c, "/music\"") || !strings.Contains(c, "networks:") {
		t.Errorf("the compose file with both on:\n%s", c)
	}
	page = x.do("GET", "/apps/lidarr", "", as(allowed)).Body.String()
	mustHave(t, "the installed draft's page", page, "music.example.org", "It can read and change everything under /music", "on the stack's network")
	undone(op)

	// Another, discarded from the page: the catalog no longer lists it, and
	// its page says why. Only its file records who discarded it.
	sd3, err := x.eng.Propose(catalog.Draft{Image: "freshrss", Summary: "A free, self-hostable aggregator for RSS feeds.",
		Category: "RSS", Version: "1.30.4-ls331", Built: "2026-11-15", Port: 80, Volumes: []string{"/config"}}, engine.ProposerLumi)
	if err != nil {
		t.Fatal(err)
	}
	if r := x.post("/drafts/"+sd3.ID+"/discard", url.Values{}); r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/drafts/"+sd3.ID {
		t.Fatalf("discard: %d %q\n%s", r.StatusCode, r.Header.Get("Location"), body(r))
	}
	mustNotHave(t, "the catalog", x.do("GET", "/", "", as(allowed)).Body.String(), `id="drafts"`)
	if w := x.do("GET", "/drafts/"+sd3.ID, "", as(allowed)); w.Code != http.StatusGone || !strings.Contains(w.Body.String(), "This draft was discarded") {
		t.Fatalf("the discarded draft's page: %d", w.Code)
	}
	b, err := os.ReadFile(filepath.Join(x.eng.StateDir, "drafts", sd3.ID+".json"))
	if err != nil || !strings.Contains(string(b), allowed) {
		t.Errorf("the draft's file doesn't record who discarded it: %v", err)
	}

	// Each op records that the page started it, with the signed-in name;
	// the page's log names no one.
	ops, err := x.eng.Activity(10)
	if err != nil || len(ops) != 4 {
		t.Fatalf("activity: %v %d", err, len(ops))
	}
	for _, op := range ops {
		if op.By != (engine.Who{Via: "page", UID: e2ePageUID, Name: allowed}) || op.Draft == "" {
			t.Errorf("%s %s: by %+v, draft %q", op.Kind, op.ID, op.By, op.Draft)
		}
	}
	for _, l := range x.logs {
		if strings.Contains(l, allowed) {
			t.Errorf("the page's log line %q names who's signed in", l)
		}
	}
}

// hiddenRE is a form's hidden field.
var hiddenRE = regexp.MustCompile(`<input type="hidden" name="([a-z_]+)" value="([^"]*)">`)

// waitApp polls an op of app's status, as the page's script does, until it
// has ended.
func (x *e2e) waitApp(app, id string) opStatus {
	x.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		w := x.do("GET", "/apps/"+app+"/ops/"+id+"/status", "", as(allowed))
		if w.Code != 200 {
			x.t.Fatalf("status: %d %s", w.Code, w.Body.String())
		}
		var st opStatus
		if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
			x.t.Fatal(err)
		}
		if !st.Running {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	x.t.Fatalf("op %s didn't end", id)
	return opStatus{}
}
