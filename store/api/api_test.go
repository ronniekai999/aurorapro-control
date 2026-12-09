package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"text/template"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/engine"
)

// fakeRun answers every command with success; docker ps lists nothing but
// Caddy, which is running. On "up -d", Speedtest Tracker makes its database
// in its settings folder (under appdata), as its first start does.
type fakeRun struct{ appdata string }

func (r fakeRun) Run(_ context.Context, name string, args ...string) (string, error) {
	cmd := strings.Join(args, " ")
	if strings.Contains(cmd, "/speedtest-tracker/compose.yaml up -d") && r.appdata != "" {
		_ = os.WriteFile(filepath.Join(r.appdata, "speedtest-tracker", "database.sqlite"), []byte("SQLite format 3\x00"), 0o644)
	}
	switch {
	case strings.HasPrefix(cmd, "ps --filter name=^caddy$"):
		return "caddy\n", nil
	case strings.HasPrefix(cmd, "network inspect"):
		return "mediastack_default\n", nil
	}
	return "", nil
}

type slowProbe struct{ release chan struct{} }

func (p slowProbe) Health(ctx context.Context, _ int, _ string) error {
	if p.release != nil {
		select {
		case <-p.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}
func (slowProbe) Address(context.Context, string, string, bool) error { return nil }
func (p slowProbe) FrontPage(ctx context.Context, port int) error     { return p.Health(ctx, port, "/") }

// Key takes fakeTileKey only, as the app's API would a token it made.
func (slowProbe) Key(_ context.Context, _ int, _, key string) error {
	if key != fakeTileKey {
		return &engine.KeyRefused{Status: 401}
	}
	return nil
}

// fakeTileKey and fakePassword are obviously fake.
const (
	fakeTileKey  = "7|fakefakefakefakefakefakefakefakefake0001"
	fakePassword = "fake-password-for-tests"
)

func setup(t *testing.T, probe engine.Prober) (*Client, *engine.Engine) {
	c, e, _ := setupServer(t, probe)
	return c, e
}

// pageUID is the Store page's uid in these tests.
const pageUID = 990

// setupServer serves the API to root: the caller check reads a uid the test
// sets (setupAs) instead of the socket's peer.
func setupServer(t *testing.T, probe engine.Prober) (*Client, *engine.Engine, *Server) {
	c, e, srv, _ := setupAs(t, probe)
	return c, e, srv
}

// setupAs is setupServer with the caller's uid as a knob (0 to start).
func setupAs(t *testing.T, probe engine.Prober) (*Client, *engine.Engine, *Server, *atomic.Int64) {
	t.Helper()
	return setupRun(t, probe, nil)
}

// setupRun is setupAs with the engine's runner given (nil: fakeRun).
func setupRun(t *testing.T, probe engine.Prober, run engine.Runner) (*Client, *engine.Engine, *Server, *atomic.Int64) {
	t.Helper()
	root := t.TempDir()
	stack := filepath.Join(root, "stack")
	for _, d := range []string{"caddy-apps", "../appdata", "../proc"} {
		if err := os.MkdirAll(filepath.Join(stack, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env := "PUID=1\nPGID=1\nSTACK_TZ=UTC\nDOMAIN=example.org\nAPPDATA=" + filepath.Join(root, "appdata") + "\n"
	files := map[string]string{
		".env":      env,
		"Caddyfile": "import /etc/caddy/apps/*.caddy\n",
	}
	if err := os.WriteFile(filepath.Join(root, "proc/tcp"), []byte("  sl  local_address rem_address   st\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for f, body := range files {
		if err := os.WriteFile(filepath.Join(stack, f), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if run == nil {
		run = fakeRun{appdata: filepath.Join(root, "appdata")}
	}
	e := engine.New(stack, filepath.Join(root, "state"), run, probe)
	e.ProcNet = filepath.Join(root, "proc")
	e.Chown = func(string, int, int) error { return nil }
	e.HealthTimeout, e.AddressTimeout, e.KeyTimeout, e.Poll = 5*time.Second, time.Second, 20*time.Millisecond, 5*time.Millisecond
	logs := &LogBook{Dir: filepath.Join(root, "state/journal")}
	e.Log = logs.Append
	uid := &atomic.Int64{}
	gate := &Gate{}
	gate.Set(nil) // Tinyauth has local users only
	srv := &Server{Engine: e, Ctx: context.Background(), Logs: logs, PageUID: pageUID, Gate: gate,
		Peer: func(*http.Request) (int, error) { return int(uid.Load()), nil }}

	sock := filepath.Join(root, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: srv.Handler()}
	go hs.Serve(ln)
	t.Cleanup(func() { hs.Close(); srv.Wait() })
	return &Client{Socket: sock}, e, srv, uid
}

func TestReviewInstallFollowRemove(t *testing.T) {
	c, _ := setup(t, slowProbe{})
	ctx := context.Background()
	var apps []CatalogApp
	if err := c.Do(ctx, "GET", "/v1/catalog", nil, &apps); err != nil || len(apps) == 0 || apps[0].Installed {
		t.Fatalf("catalog: %v %+v", err, apps)
	}
	var rv engine.Review
	if err := c.Do(ctx, "POST", "/v1/review", Request{App: "bazarr"}, &rv); err != nil {
		t.Fatal(err)
	}
	if !rv.OK {
		t.Fatalf("checks: %+v", rv.Checks)
	}
	var st Started
	if err := c.Do(ctx, "POST", "/v1/install", Request{App: "bazarr", Settings: &rv.Settings, Hash: rv.Hash}, &st); err != nil {
		t.Fatal(err)
	}
	s := waitOp(t, c, st.Op)
	if s.State != "done" || len(s.Log) == 0 {
		t.Fatalf("op: %+v", s)
	}
	var recs []InstalledApp
	if err := c.Do(ctx, "GET", "/v1/installed", nil, &recs); err != nil || len(recs) != 1 {
		t.Fatalf("installed: %v %+v", err, recs)
	}
	if recs[0].App != "bazarr" || recs[0].Address != "https://bazarr.example.org" || !strings.HasSuffix(recs[0].AppData, "/appdata/bazarr") {
		t.Fatalf("installed: %+v", recs[0])
	}
	if err := c.Do(ctx, "POST", "/v1/remove", Request{App: "bazarr"}, &st); err != nil {
		t.Fatal(err)
	}
	if s := waitOp(t, c, st.Op); s.State != "done" {
		t.Fatalf("remove: %+v", s)
	}
	var ops []engine.Op
	if err := c.Do(ctx, "GET", "/v1/activity", nil, &ops); err != nil || len(ops) != 2 || ops[0].Kind != "remove" {
		t.Fatalf("activity: %v %+v", err, ops)
	}
}

func waitOp(t *testing.T, c *Client, id string) OpStatus {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var s OpStatus
		if err := c.Do(context.Background(), "GET", "/v1/ops/"+id, nil, &s); err != nil {
			t.Fatal(err)
		}
		if s.State != "running" {
			return s
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("op didn't end")
	return OpStatus{}
}

func TestRequestsAreChecked(t *testing.T) {
	c, _ := setup(t, slowProbe{})
	ctx := context.Background()
	for name, req := range map[string]any{
		"unknown app":   Request{App: "portainer"},
		"path as app":   Request{App: "../../etc"},
		"bad subdomain": map[string]any{"app": "bazarr", "settings": map[string]any{"subdomain": "a.b", "group": "Download"}},
		"unknown field": map[string]any{"app": "bazarr", "image": "evil/image"},
		"compose text":  map[string]any{"app": "bazarr", "compose": "services: {}"},
	} {
		if err := c.Do(ctx, "POST", "/v1/review", req, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := c.Do(ctx, "POST", "/v1/install", Request{App: "bazarr"}, nil); err == nil || !strings.Contains(err.Error(), "needs its review's hash") {
		t.Errorf("install without a hash: %v", err)
	}
	if err := c.Do(ctx, "GET", "/v1/ops/..%2F..%2Fetc", nil, nil); err == nil {
		t.Error("an op path outside the journal was read")
	}
}

// A second install while one runs gets 409 and the op goes on.
func TestOneOperationAtATime(t *testing.T) {
	release := make(chan struct{})
	c, _ := setup(t, slowProbe{release: release})
	ctx := context.Background()
	var rv engine.Review
	if err := c.Do(ctx, "POST", "/v1/review", Request{App: "bazarr"}, &rv); err != nil {
		t.Fatal(err)
	}
	var st Started
	if err := c.Do(ctx, "POST", "/v1/install", Request{App: "bazarr", Settings: &rv.Settings, Hash: rv.Hash}, &st); err != nil {
		t.Fatal(err)
	}
	err := c.Do(ctx, "POST", "/v1/install", Request{App: "bazarr", Settings: &rv.Settings, Hash: rv.Hash}, nil)
	if err == nil || !strings.Contains(err.Error(), "another Store operation") {
		t.Fatalf("second install: %v", err)
	}
	close(release)
	if s := waitOp(t, c, st.Op); s.State != "done" {
		t.Fatalf("op: %+v", s)
	}
}

func TestLogBookKeepsARunningOpsLines(t *testing.T) {
	dir := t.TempDir()
	l := &LogBook{Dir: dir}
	if err := os.MkdirAll(filepath.Join(dir, "op-0"), 0o700); err != nil {
		t.Fatal(err)
	}
	l.Append("op-0", "first")
	for i := 1; i < 40; i++ {
		l.Append("other-"+string(rune('a'+i)), "x")
	}
	l.Append("op-0", "second")
	got := l.Lines("op-0")
	b, _ := json.Marshal(got)
	if !strings.Contains(string(b), "second") {
		t.Fatalf("lines: %v", got)
	}
	// The file keeps every line even after memory let go.
	f, _ := os.ReadFile(filepath.Join(dir, "op-0", "op.log"))
	if !strings.Contains(string(f), "first") || !strings.Contains(string(f), "second") {
		t.Fatalf("file: %q", f)
	}
}

// An op the engine still holds reads as running, even once its journal
// says it ended: the caller starts the next one only after the engine lets go.
func TestAnOpReadsAsRunningUntilTheEngineLetsGo(t *testing.T) {
	c, e, srv := setupServer(t, slowProbe{})
	id := "20261128T090000000000000-install-bazarr"
	dir := filepath.Join(e.StateDir, "journal", id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "op.json"), []byte(`{"id":"`+id+`","kind":"install","app":"bazarr","state":"done"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	srv.mu.Lock()
	srv.running = map[string]bool{id: true}
	srv.mu.Unlock()
	var s OpStatus
	if err := c.Do(context.Background(), "GET", "/v1/ops/"+id, nil, &s); err != nil || s.State != "running" {
		t.Fatalf("held op: %q %v", s.State, err)
	}
	srv.mu.Lock()
	delete(srv.running, id)
	srv.mu.Unlock()
	if err := c.Do(context.Background(), "GET", "/v1/ops/"+id, nil, &s); err != nil || s.State != "done" {
		t.Fatalf("released op: %q %v", s.State, err)
	}
}

// An op is journaled as running a moment before the engine holds it. A
// reader whose journal read catches it in that moment, after its first look
// at the held ops, still reads it as running: the second look, after the
// journal, sees it held. (Read as interrupted, it would lock the page's
// Install and Undo until the next read.)
func TestAnOpThatStartsDuringAReadReadsAsRunning(t *testing.T) {
	c, e, srv := setupServer(t, slowProbe{})
	id := "20261128T090000000000000-install-bazarr"
	dir := filepath.Join(e.StateDir, "journal", id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Journaled as running (newOp has saved it), not held yet.
	if err := os.WriteFile(filepath.Join(dir, "op.json"), []byte(`{"id":"`+id+`","kind":"install","app":"bazarr","state":"running"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// started() marks it held while the reader reads the journal.
	srv.journalRead = func() {
		srv.mu.Lock()
		srv.running = map[string]bool{id: true}
		srv.mu.Unlock()
	}
	var s OpStatus
	if err := c.Do(context.Background(), "GET", "/v1/ops/"+id, nil, &s); err != nil || s.State != "running" {
		t.Fatalf("an op that started during the read: %q %v", s.State, err)
	}
	srv.mu.Lock()
	srv.running = nil
	srv.mu.Unlock()
	var ops []engine.Op
	if err := c.Do(context.Background(), "GET", "/v1/activity", nil, &ops); err != nil || len(ops) != 1 || ops[0].State != "running" {
		t.Fatalf("activity, an op that started during the read: %v %+v", err, ops)
	}
	// Nothing holds it in either look: the engine stopped during it.
	srv.journalRead = nil
	srv.mu.Lock()
	srv.running = nil
	srv.mu.Unlock()
	if err := c.Do(context.Background(), "GET", "/v1/ops/"+id, nil, &s); err != nil || s.State != "interrupted" {
		t.Fatalf("an op nothing holds: %q %v", s.State, err)
	}
	if err := c.Do(context.Background(), "GET", "/v1/activity", nil, &ops); err != nil || len(ops) != 1 || ops[0].State != "interrupted" {
		t.Fatalf("activity, an op nothing holds: %v %+v", err, ops)
	}
}

// status sends a request and returns only its HTTP status.
func status(t *testing.T, c *Client, method, path string, body string) int {
	t.Helper()
	req, err := http.NewRequest(method, "http://aurora-store"+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.http().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestAReviewWhileAnOpRunsIsBusy(t *testing.T) {
	release := make(chan struct{})
	c, _ := setup(t, slowProbe{release: release})
	ctx := context.Background()
	var rv engine.Review
	if err := c.Do(ctx, "POST", "/v1/review", Request{App: "bazarr"}, &rv); err != nil {
		t.Fatal(err)
	}
	var st Started
	if err := c.Do(ctx, "POST", "/v1/install", Request{App: "bazarr", Settings: &rv.Settings, Hash: rv.Hash}, &st); err != nil {
		t.Fatal(err)
	}
	if got := status(t, c, "POST", "/v1/review", `{"app":"bazarr"}`); got != 409 {
		t.Fatalf("review while busy: %d", got)
	}
	if got := status(t, c, "POST", "/v1/abandon", `{"op":"`+st.Op+`","note":"x"}`); got != 409 {
		t.Fatalf("abandon while busy: %d", got)
	}
	close(release)
	waitOp(t, c, st.Op)
}

func TestAbandon(t *testing.T) {
	c, e := setup(t, slowProbe{})
	ctx := context.Background()
	// An op a crash left running, as the journal holds it.
	id := "20261128T090000000000000-install-bazarr"
	dir := filepath.Join(e.StateDir, "journal", id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rec := `{"id":"` + id + `","kind":"install","app":"bazarr","state":"running","steps":[],"undo":[]}`
	if err := os.WriteFile(filepath.Join(dir, "op.json"), []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"two lines":    `{"op":"` + id + `","note":"a\nb"}`,
		"unknown op":   `{"op":"20991231T000000-install-bazarr","note":"x"}`,
		"other fields": `{"op":"` + id + `","note":"x","state":"done"}`,
	} {
		if got := status(t, c, "POST", "/v1/abandon", body); got != 400 {
			t.Errorf("%s: %d", name, got)
		}
	}
	var before OpStatus
	if err := c.Do(ctx, "GET", "/v1/ops/"+id, nil, &before); err != nil || before.State != "interrupted" {
		t.Fatalf("an unfinished op nothing works on: %v %+v", err, before)
	}
	var ops []engine.Op
	if err := c.Do(ctx, "GET", "/v1/activity", nil, &ops); err != nil || len(ops) != 1 || ops[0].State != "interrupted" {
		t.Fatalf("activity: %v %+v", err, ops)
	}
	if err := c.Do(ctx, "POST", "/v1/abandon", AbandonRequest{Op: id, Note: "looked at it"}, nil); err != nil {
		t.Fatal(err)
	}
	var s OpStatus
	if err := c.Do(ctx, "GET", "/v1/ops/"+id, nil, &s); err != nil || s.State != "abandoned" {
		t.Fatalf("op: %v %+v", err, s)
	}
}

// The page's routes are exactly the Store invariant's list; root may call
// every route, any other caller only those.
func TestTheCallerCheck(t *testing.T) {
	c, _, srv, uid := setupAs(t, slowProbe{})
	want := "GET /v1/catalog GET /v1/groups GET /v1/installed POST /v1/review POST /v1/install POST /v1/remove POST /v1/tilekey GET /v1/ops/{id} GET /v1/activity GET /v1/drafts POST /v1/discard GET /v1/updates POST /v1/updates/check POST /v1/updates/apply POST /v1/update-all"
	var page []string
	for _, rt := range srv.routes() {
		if rt.page {
			page = append(page, rt.pattern)
		}
	}
	if got := strings.Join(page, " "); got != want {
		t.Fatalf("the page's routes:\n got %s\nwant %s", got, want)
	}
	for _, rt := range srv.routes() {
		method, path, _ := strings.Cut(rt.pattern, " ")
		path = strings.ReplaceAll(path, "{id}", "20261128T090000000000000-install-bazarr")
		body := `{"app":"nope"}`
		uid.Store(990)
		got := status(t, c, method, path, body)
		if rt.page && got == 403 {
			t.Errorf("the page was refused %s", rt.pattern)
		}
		if !rt.page && got != 403 {
			t.Errorf("the page got %d from %s, a root-only route", got, rt.pattern)
		}
		uid.Store(0)
		if got := status(t, c, method, path, body); got == 403 {
			t.Errorf("root was refused %s", rt.pattern)
		}
	}
	// recover and abandon, as the page would send them, and the last
	// recover's problems (they name ops and apps; the page never shows them).
	uid.Store(990)
	if got := status(t, c, "POST", "/v1/recover", ""); got != 403 {
		t.Errorf("recover from the page: %d", got)
	}
	if got := status(t, c, "GET", "/v1/recover", ""); got != 403 {
		t.Errorf("the last recover, read from the page: %d", got)
	}
	if got := status(t, c, "POST", "/v1/abandon", `{"op":"x","note":"y"}`); got != 403 {
		t.Errorf("abandon from the page: %d", got)
	}
}

// A caller the engine can't identify gets nothing, not even the catalog.
func TestACallerTheEngineCantIdentifyGetsNothing(t *testing.T) {
	c, _, srv := setupServer(t, slowProbe{})
	for name, peer := range map[string]func(*http.Request) (int, error){
		"an error":   func(*http.Request) (int, error) { return 0, errors.New("no peer") },
		"no uid":     func(*http.Request) (int, error) { return -1, nil },
		"no context": nil, // no Peer and no ConnContext: nothing to read
	} {
		srv.Peer = peer
		for _, rt := range srv.routes() {
			method, path, _ := strings.Cut(rt.pattern, " ")
			if got := status(t, c, method, strings.ReplaceAll(path, "{id}", "x"), `{"app":"bazarr"}`); got != 403 {
				t.Errorf("%s: %s answered %d", name, rt.pattern, got)
			}
		}
	}
}

// An install or remove records who asked: root, or the page with the name
// it passed, checked.
func TestTheAPIRecordsWhoStartedAnOp(t *testing.T) {
	c, e, _, uid := setupAs(t, slowProbe{})
	ctx := context.Background()
	var rv engine.Review
	if err := c.Do(ctx, "POST", "/v1/review", Request{App: "bazarr"}, &rv); err != nil {
		t.Fatal(err)
	}
	uid.Store(990)
	long := strings.Repeat("n", 65)
	for name, user := range map[string]string{"none": "", "over 64": long, "a space": "a b", "a slash": "a/b", "markup": "<b>x</b>", "a quote": `a"b`} {
		err := c.Do(ctx, "POST", "/v1/install", Request{App: "bazarr", Settings: &rv.Settings, Hash: rv.Hash, User: user}, nil)
		if err == nil {
			t.Fatalf("install with %s: accepted", name)
		}
		if err := c.Do(ctx, "POST", "/v1/remove", Request{App: "bazarr", User: user}, nil); err == nil {
			t.Fatalf("remove with %s: accepted", name)
		}
		if user != "" {
			if err := c.Do(ctx, "POST", "/v1/review", Request{App: "bazarr", User: user}, nil); err == nil {
				t.Fatalf("review with %s: accepted", name)
			}
		}
	}
	if ops, _ := e.Activity(10); len(ops) != 0 {
		t.Fatalf("journaled: %+v", ops)
	}
	// The API itself refuses a page's remove with no name, not only the engine behind it.
	if err := c.Do(ctx, "POST", "/v1/remove", Request{App: "bazarr"}, nil); err == nil || !strings.Contains(err.Error(), "names who is signed in") {
		t.Fatalf("a remove from the page with no name: %v", err)
	}
	// A review from the page needs no name: it records nothing.
	if err := c.Do(ctx, "POST", "/v1/review", Request{App: "bazarr"}, &rv); err != nil {
		t.Fatal(err)
	}
	var st Started
	if err := c.Do(ctx, "POST", "/v1/install", Request{App: "bazarr", Settings: &rv.Settings, Hash: rv.Hash, User: "tester@example.org"}, &st); err != nil {
		t.Fatal(err)
	}
	s := waitOp(t, c, st.Op)
	if s.State != "done" || s.By != (engine.Who{Via: "page", UID: 990, Name: "tester@example.org"}) {
		t.Fatalf("install by the page: %s %+v", s.State, s.By)
	}
	// Root's ops are root's, whatever name its request carries.
	uid.Store(0)
	if err := c.Do(ctx, "POST", "/v1/remove", Request{App: "bazarr", User: "tester"}, &st); err != nil {
		t.Fatal(err)
	}
	if s := waitOp(t, c, st.Op); s.State != "done" || s.By != engine.Root {
		t.Fatalf("remove by root: %s %+v", s.State, s.By)
	}
}

// With no Peer, the caller is the socket's peer, read when the connection
// is accepted.
func TestTheCallerIsTheSocketsPeer(t *testing.T) {
	_, _, srv := setupServer(t, slowProbe{})
	srv.Peer = nil
	sock := filepath.Join(t.TempDir(), "peer.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: srv.Handler(), ConnContext: ConnContext}
	go hs.Serve(ln)
	t.Cleanup(func() { hs.Close() })
	c := &Client{Socket: sock}
	if got := status(t, c, "GET", "/v1/groups", ""); got != 200 {
		t.Fatalf("groups: %d", got)
	}
	want := 403 // recover is root's
	if os.Getuid() == 0 {
		want = 202 // started; GET /v1/recover says how it ended
	}
	if got := status(t, c, "POST", "/v1/recover", ""); got != want {
		t.Fatalf("recover as uid %d: %d", os.Getuid(), got)
	}
}

func TestPeerUID(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "p.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan int, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			got <- -2
			return
		}
		defer conn.Close()
		uid, err := PeerUID(conn)
		if err != nil {
			uid = -3
		}
		got <- uid
	}()
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if uid := <-got; uid != os.Getuid() {
		t.Fatalf("peer uid %d, want %d", uid, os.Getuid())
	}
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	if _, err := PeerUID(a); err == nil {
		t.Fatal("a connection that isn't a Unix socket gave a uid")
	}
}

// Only the page's own uid gets the page's routes; any other uid that could
// open the socket gets nothing, and with no page user nobody but root does.
func TestOnlyThePagesUIDGetsThePagesRoutes(t *testing.T) {
	c, _, srv, uid := setupAs(t, slowProbe{})
	for _, other := range []int64{991, 1000, 65534} {
		uid.Store(other)
		for _, rt := range srv.routes() {
			method, path, _ := strings.Cut(rt.pattern, " ")
			if got := status(t, c, method, strings.ReplaceAll(path, "{id}", "x"), `{"app":"bazarr","user":"tester"}`); got != 403 {
				t.Errorf("uid %d got %d from %s", other, got, rt.pattern)
			}
		}
	}
	srv.PageUID = 0 // no aurora-store-page user on the server
	uid.Store(pageUID)
	if got := status(t, c, "GET", "/v1/catalog", ""); got != 403 {
		t.Errorf("with no page user, uid %d got %d", pageUID, got)
	}
	uid.Store(0)
	if got := status(t, c, "GET", "/v1/catalog", ""); got != 200 {
		t.Errorf("root got %d", got)
	}
}

// While the gate is closed (Tinyauth has an OAuth or LDAP setting, or the
// engine can't tell, or hasn't checked yet) the page's routes answer the page
// 503 with ReasonPageOff; root is answered as before.
func TestTheGateClosesThePagesRoutes(t *testing.T) {
	c, _, srv, uid := setupAs(t, slowProbe{})
	ctx := context.Background()
	for name, gate := range map[string]*Gate{"not local": {}, "can't tell": {}, "not checked yet": {}, "no gate": nil} {
		switch name {
		case "not local":
			gate.Set(NotLocalError{Setting: "TINYAUTH_OAUTH_PROVIDERS_GITHUB_CLIENTID"})
		case "can't tell":
			gate.Set(errors.New("couldn't read tinyauth's settings"))
		}
		srv.Gate = gate
		uid.Store(pageUID)
		for _, rt := range srv.routes() {
			if !rt.page {
				continue
			}
			method, path, _ := strings.Cut(rt.pattern, " ")
			if got := status(t, c, method, strings.ReplaceAll(path, "{id}", "x"), `{"app":"bazarr","user":"tester"}`); got != 503 {
				t.Errorf("%s: the page got %d from %s", name, got, rt.pattern)
			}
		}
		err := c.Do(ctx, "GET", "/v1/catalog", nil, nil)
		var ae *Error
		if !errors.As(err, &ae) || ae.Status != 503 || ae.Reason != ReasonPageOff {
			t.Errorf("%s: the client got %#v", name, err)
		}
		if name == "not local" && !strings.Contains(err.Error(), "TINYAUTH_OAUTH_PROVIDERS_GITHUB_CLIENTID") {
			t.Errorf("the refusal doesn't name the setting: %v", err)
		}
		uid.Store(0)
		if got := status(t, c, "GET", "/v1/catalog", ""); got != 200 {
			t.Errorf("%s: root got %d", name, got)
		}
	}
}

// fakeDocker answers the Tinyauth check's two docker inspect calls.
type fakeDocker struct {
	env, flags string
	err        error
	calls      []string
}

func (f *fakeDocker) Output(_ context.Context, name string, args ...string) (string, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	if f.err != nil {
		return "Error: No such container: tinyauth", f.err
	}
	if strings.Contains(strings.Join(args, " "), ".Config.Env") {
		return f.env, nil
	}
	return f.flags, nil
}

func TestTheTinyauthCheck(t *testing.T) {
	const base = "PATH\nTINYAUTH_APPURL\nTINYAUTH_AUTH_USERS\nTINYAUTH_SECRET_FILE\n"
	for name, c := range map[string]struct {
		env, flags string
		err        error
		local      bool   // nil: local users only
		notLocal   string // the setting a NotLocalError names
		config     string // the setting a ConfigFileError names
	}{
		"local users only":      {env: base, flags: "--log-level\n", local: true},
		"OAuth (v5)":            {env: base + "TINYAUTH_OAUTH_PROVIDERS_GITHUB_CLIENTID\n", notLocal: "TINYAUTH_OAUTH_PROVIDERS_GITHUB_CLIENTID"},
		"OAuth, lower case":     {env: base + "tinyauth_oauth_providers_google_clientsecretfile\n", notLocal: "tinyauth_oauth_providers_google_clientsecretfile"},
		"LDAP (v5)":             {env: base + "TINYAUTH_LDAP_ADDRESS\n", notLocal: "TINYAUTH_LDAP_ADDRESS"},
		"LDAP's bind DN alone":  {env: base + "TINYAUTH_LDAP_BINDDN\n", notLocal: "TINYAUTH_LDAP_BINDDN"},
		"LDAP's base DN (v4)":   {env: base + "LDAP_BASE_DN\n", notLocal: "LDAP_BASE_DN"},
		"OAuth (v4)":            {env: base + "GITHUB_CLIENT_ID\n", notLocal: "GITHUB_CLIENT_ID"},
		"LDAP by a flag":        {env: base, flags: "--ldap.address\n", notLocal: "--ldap.address"},
		"OAuth by a flag":       {env: base, flags: "--oauth.providers.github.clientid\n", notLocal: "--oauth.providers.github.clientid"},
		"a config file":         {env: base + "TINYAUTH_CONFIGFILE\n", config: "TINYAUTH_CONFIGFILE"},
		"a config file flag":    {env: base, flags: "--config-file\n", config: "--config-file"},
		"Docker doesn't answer": {err: errors.New("exit status 1")},
		"no settings listed":    {env: "\n"},
	} {
		t.Run(name, func(t *testing.T) {
			d := &fakeDocker{env: c.env, flags: c.flags, err: c.err}
			err := Tinyauth{Run: d, Container: "tinyauth"}.Check(context.Background())
			var nl NotLocalError
			var cf ConfigFileError
			switch {
			case c.local:
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
			case c.notLocal != "":
				if !errors.As(err, &nl) || nl.Setting != c.notLocal || !strings.Contains(err.Error(), c.notLocal) {
					t.Fatalf("got %v", err)
				}
			case c.config != "":
				if !errors.As(err, &cf) || cf.Setting != c.config || errors.As(err, &nl) || !strings.Contains(err.Error(), "reads a config file ("+c.config+")") {
					t.Fatalf("got %v", err)
				}
			default:
				if err == nil || errors.As(err, &nl) || errors.As(err, &cf) {
					t.Fatalf("can't tell, but got %v", err)
				}
			}
			for _, call := range d.calls {
				if !strings.HasPrefix(call, "docker inspect --type container --format ") || !strings.HasSuffix(call, " tinyauth") {
					t.Fatalf("ran %q", call)
				}
			}
		})
	}
	// A value that reached the output anyway (as if the template hadn't cut
	// it) is cut, and never named.
	d := &fakeDocker{env: "TINYAUTH_AUTH_USERS=tester:$2a$10$fakefakehash\nTINYAUTH_LDAP_ADDRESS=ldap://fake.example\n"}
	err := Tinyauth{Run: d, Container: "tinyauth"}.Check(context.Background())
	if err == nil || strings.Contains(err.Error(), "fakefakehash") || strings.Contains(err.Error(), "ldap://") || !strings.Contains(err.Error(), "TINYAUTH_LDAP_ADDRESS") {
		t.Fatalf("got %v", err)
	}
}

// The Docker templates print names only. Docker parses them with Go's
// text/template plus its own functions (split and join among them); the
// container here is shaped like docker inspect's.
func TestTheTinyauthTemplatesPrintNamesOnly(t *testing.T) {
	funcs := template.FuncMap{"split": strings.Split, "join": strings.Join}
	container := map[string]any{"Config": map[string]any{
		"Env":        []string{"PATH=/usr/bin", "TINYAUTH_AUTH_USERS=tester:$2a$10$fakefakehash", "TINYAUTH_LDAP_ADDRESS=ldap://fake.example", "EMPTY="},
		"Entrypoint": []string{"/tinyauth"},
		"Cmd":        []string{"--log-level=debug", "--oauth.providers.github.clientsecret", "fake-secret-value", "-x=fakevalue"},
	}}
	run := func(tmpl string) string {
		var b strings.Builder
		if err := template.Must(template.New("").Funcs(funcs).Parse(tmpl)).Execute(&b, container); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	if got := run(envNamesTemplate); got != "PATH\nTINYAUTH_AUTH_USERS\nTINYAUTH_LDAP_ADDRESS\nEMPTY\n" {
		t.Errorf("env names: %q", got)
	}
	if got := run(flagsTemplate); got != "--log-level\n--oauth.providers.github.clientsecret\n-x\n" {
		t.Errorf("flags: %q", got)
	}
	// With no entrypoint or command (null in docker inspect), it prints nothing.
	container["Config"].(map[string]any)["Entrypoint"] = nil
	container["Config"].(map[string]any)["Cmd"] = nil
	if got := run(flagsTemplate); got != "" {
		t.Errorf("no flags: %q", got)
	}
}

// CheckNow is the gate's check as the engine reads it (container updates 1.3:
// a Tinyauth update is judged by it): on, off for an OAuth or LDAP setting or
// a config file (the page is off either way, so a Tinyauth image that adds
// one fails its update rather than being put back as can't tell), can't tell
// otherwise, and the gate keeps each result.
func TestTheGateCheckNowAsTheEngineReadsIt(t *testing.T) {
	var result error
	g := &Gate{Probe: func(context.Context) error { return result }}
	var _ engine.PageGate = g
	for _, c := range []struct {
		result error
		want   engine.GateState
	}{
		{nil, engine.GateOn},
		{NotLocalError{Setting: "TINYAUTH_LDAP_ADDRESS"}, engine.GateOff},
		{ConfigFileError{Setting: "TINYAUTH_CONFIGFILE"}, engine.GateOff},
		{fmt.Errorf("the check: %w", ConfigFileError{Setting: "--config-file"}), engine.GateOff},
		{errors.New("Docker didn't answer"), engine.GateCantTell},
	} {
		result = c.result
		if got := g.CheckNow(context.Background()); got != c.want {
			t.Errorf("%v: %v", c.result, got)
		}
		if (g.Err() == nil) != (c.want == engine.GateOn) {
			t.Errorf("%v: the gate says %v", c.result, g.Err())
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := g.CheckNow(ctx); got != engine.GateCantTell {
		t.Errorf("a check cut short: %v", got)
	}
}

func TestGateStaysClosedDuringTinyauthChange(t *testing.T) {
	started, release, result := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	var calls atomic.Int32
	g := &Gate{Probe: func(context.Context) error {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		return nil
	}}
	g.Set(nil)
	go func() { result <- g.Check(context.Background()) }()
	<-started
	g.Suspend()
	close(release)
	if err := <-result; !errors.Is(err, errGateSuspended) {
		t.Fatalf("check of the old container finished with %v", err)
	}
	if err := g.Check(context.Background()); !errors.Is(err, errGateSuspended) || calls.Load() != 1 {
		t.Fatalf("ordinary check during replacement: %v, %d probes", err, calls.Load())
	}
	if state := g.CheckNow(context.Background()); state != engine.GateOn || !errors.Is(g.Err(), errGateSuspended) {
		t.Fatalf("explicit check during replacement: %v, page: %v", state, g.Err())
	}
	g.Resume()
	if err := g.Err(); err != nil {
		t.Fatalf("page after verified replacement: %v", err)
	}
	g.Suspend()
	g.Resume()
	if err := g.Err(); !errors.Is(err, errNotChecked) {
		t.Fatalf("page without a fresh result: %v", err)
	}
}

func TestGateCheckHonorsDeadlineWhileAnotherCheckRuns(t *testing.T) {
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	g := &Gate{Probe: func(context.Context) error {
		close(started)
		<-release
		return nil
	}}
	go func() {
		defer close(done)
		g.Check(context.Background())
	}()
	<-started
	defer func() { close(release); <-done }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	result := make(chan engine.GateState, 1)
	go func() { result <- g.CheckNow(ctx) }()
	select {
	case state := <-result:
		if state != engine.GateCantTell {
			t.Fatalf("check after its deadline: %v", state)
		}
	case <-time.After(time.Second):
		t.Fatal("the check waited for the earlier probe past its deadline")
	}
}

func TestGateKeepsJournalAndTinyauthHoldsSeparate(t *testing.T) {
	g := &Gate{Probe: func(context.Context) error { return nil }}
	g.Set(nil)
	g.SetJournalReadable(false)
	if err := g.Check(context.Background()); !errors.Is(err, errGateJournal) {
		t.Fatalf("ordinary check with an unreadable journal: %v", err)
	}
	g.SetJournalReadable(true)
	if err := g.Err(); !errors.Is(err, errNotChecked) {
		t.Fatalf("after reading the journal, before the fresh check: %v", err)
	}
	if err := g.Check(context.Background()); err != nil {
		t.Fatalf("a fresh check after the journal is readable: %v", err)
	}
	g.SetJournalReadable(false)
	g.Suspend()
	g.SetJournalReadable(true)
	if err := g.Check(context.Background()); !errors.Is(err, errGateSuspended) {
		t.Fatalf("journal repair reopened an unresolved Tinyauth change: %v", err)
	}
}

// Check logs one line per change of result, naming the setting only, and
// Watch checks again every interval, or within the retry while the last
// result was "can't tell".
func TestTheGateChecks(t *testing.T) {
	var mu sync.Mutex
	results := []error{nil, nil, NotLocalError{Setting: "TINYAUTH_LDAP_ADDRESS"}, NotLocalError{Setting: "TINYAUTH_LDAP_ADDRESS"}, nil}
	n := 0
	var logs []string
	g := &Gate{
		Probe: func(context.Context) error { mu.Lock(); defer mu.Unlock(); r := results[n%len(results)]; n++; return r },
		Log:   func(l string) { mu.Lock(); logs = append(logs, l); mu.Unlock() },
	}
	if g.Err() == nil {
		t.Fatal("a gate nobody checked is open")
	}
	for range results {
		g.Check(context.Background())
	}
	if len(logs) != 3 || !strings.HasPrefix(logs[0], "Store page: on") || !strings.Contains(logs[1], "off") || !strings.Contains(logs[1], "TINYAUTH_LDAP_ADDRESS") || !strings.HasPrefix(logs[2], "Store page: on") {
		t.Fatalf("logs: %q", logs)
	}
	if g.Err() != nil {
		t.Fatalf("the gate ended closed: %v", g.Err())
	}

	// Watch: "can't tell" is tried again after retry, a known answer after every.
	calls := make(chan time.Time, 10)
	answer := errors.New("Docker didn't answer")
	w := &Gate{Probe: func(context.Context) error {
		// The answer is read before the call is told, so the test's change
		// after a call is the next call's answer, never this one's.
		mu.Lock()
		a := answer
		mu.Unlock()
		calls <- time.Now()
		return a
	}}
	w.Set(answer) // the first check, before the engine serves: can't tell
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Watch(ctx, time.Hour, 20*time.Millisecond)
	select {
	case <-calls:
	case <-time.After(2 * time.Second):
		t.Fatal("a can't-tell result wasn't checked again within the retry")
	}
	mu.Lock()
	answer = nil // Tinyauth answers: local users only
	mu.Unlock()
	select {
	case <-calls:
	case <-time.After(2 * time.Second):
		t.Fatal("still can't tell, but it wasn't checked again")
	}
	select {
	case <-calls:
		t.Fatal("a known answer was checked again before the hour")
	case <-time.After(200 * time.Millisecond):
	}
	if w.Err() != nil {
		t.Fatalf("the gate: %v", w.Err())
	}
}

// install.sh's checks of Tinyauth's setting names say what the engine's say,
// name for name: its grep patterns are run here (as Go regular expressions,
// which read these POSIX ones the same) over the same names.
func TestInstallShChecksTheSameNames(t *testing.T) {
	b, err := os.ReadFile("../../deploy/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	pats := regexp.MustCompile(`(?m)^if grep -qiE '([^']+)' <<<"\$ta_names"; then$`).FindAllStringSubmatch(string(b), -1)
	if len(pats) != 2 {
		t.Fatalf("install.sh has %d name checks, want 2 (OAuth or LDAP, then a config file)", len(pats))
	}
	notLocal := regexp.MustCompile("(?i)" + pats[0][1])
	config := regexp.MustCompile("(?i)" + pats[1][1])
	for _, n := range []string{
		"TINYAUTH_OAUTH_PROVIDERS_GITHUB_CLIENTID", "tinyauth_oauth_providers_google_clientsecretfile", "OAUTH_PROVIDERS_X_CLIENTID",
		"PROVIDERS_GENERIC_CLIENTID", "TINYAUTH_PROVIDERS_X", "TINYAUTH_LDAP_ADDRESS", "TINYAUTH_LDAP_BINDDN", "LDAP_BASE_DN", "ldap_insecure",
		"GITHUB_CLIENT_ID", "GOOGLE_CLIENT_ID", "GENERIC_CLIENT_ID", "GITHUB_CLIENT_ID_FILE", "TINYAUTH_GITHUB_CLIENT_ID",
		"--ldap.address", "-ldap-binddn", "--oauth.providers.github.clientid", "--providers-x", "--ldapx", "--oauth",
		"TINYAUTH_CONFIGFILE", "CONFIG_FILE", "TINYAUTH_CONFIG_FILE", "CONFIGFILE_X", "--config-file", "-config", "--configx",
		"TINYAUTH_AUTH_USERS", "USERS", "TINYAUTH_APPURL", "PATH", "TINYAUTH_SECRET", "--log-level", "NOT_LDAP_X", "XLDAP_Y", "",
	} {
		goNotLocal := notLocalEnvRE.MatchString(n) || notLocalFlagRE.MatchString(n)
		goConfig := configEnvRE.MatchString(n) || configFlagRE.MatchString(n)
		if notLocal.MatchString(n) != goNotLocal {
			t.Errorf("%q: install.sh says OAuth or LDAP %v, the engine %v", n, notLocal.MatchString(n), goNotLocal)
		}
		if config.MatchString(n) != goConfig {
			t.Errorf("%q: install.sh says a config file %v, the engine %v", n, config.MatchString(n), goConfig)
		}
	}
}

// A "can't tell" from a check that isn't Watch's own (the one right before a
// page's install) wakes Watch, which checks again within its retry, not at
// the end of the hour it was waiting.
func TestACantTellFromAnyCheckWakesWatch(t *testing.T) {
	var mu sync.Mutex
	var answer error // local users only
	calls := 0
	g := &Gate{Probe: func(context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		calls++
		return answer
	}}
	g.Check(context.Background()) // before the engine serves: open
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go g.Watch(ctx, time.Hour, 20*time.Millisecond)
	time.Sleep(50 * time.Millisecond) // Watch is in its hour's wait

	mu.Lock()
	answer = errors.New("Docker didn't answer")
	mu.Unlock()
	if err := g.Check(context.Background()); err == nil || g.Err() == nil { // the pre-op check: can't tell
		t.Fatalf("the check: %v, the gate: %v", err, g.Err())
	}
	mu.Lock()
	answer = nil // Docker answers again
	before := calls
	mu.Unlock()
	deadline := time.Now().Add(2 * time.Second)
	for g.Err() != nil {
		if time.Now().After(deadline) {
			mu.Lock()
			defer mu.Unlock()
			t.Fatalf("Watch didn't check again after a can't-tell (%d checks since)", calls-before)
		}
		time.Sleep(5 * time.Millisecond)
	}
	// And once it can tell, it waits its hour again: no busy loop.
	mu.Lock()
	after := calls
	mu.Unlock()
	time.Sleep(150 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if calls != after {
		t.Fatalf("%d more checks after a known answer", calls-after)
	}
}

// The check right before a page's install fails closed: a caller that
// leaves mid-check can't cut it short (it runs on the engine's lifetime),
// and an install runs only on a check that found local users only.
func TestThePreOpCheckFailsClosed(t *testing.T) {
	c, e, srv, uid := setupAs(t, slowProbe{})
	var rv engine.Review
	if err := c.Do(context.Background(), "POST", "/v1/review", Request{App: "bazarr"}, &rv); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{}, 1)
	srv.Gate = &Gate{Probe: func(ctx context.Context) error {
		started <- struct{}{}
		select {
		case <-time.After(400 * time.Millisecond): // a slow Docker, then the answer
			return NotLocalError{Setting: "TINYAUTH_OAUTH_PROVIDERS_GITHUB_CLIENTID"}
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	srv.Gate.Set(nil) // the last check found local users only
	uid.Store(pageUID)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-started; time.Sleep(100 * time.Millisecond); cancel() }() // the caller leaves mid-check
	if err := c.Do(ctx, "POST", "/v1/install", Request{App: "bazarr", Settings: &rv.Settings, Hash: rv.Hash, User: "tester"}, nil); err == nil {
		t.Fatal("the install was answered as started")
	}
	deadline := time.Now().Add(3 * time.Second)
	for srv.Gate.Err() == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	var nl NotLocalError
	if !errors.As(srv.Gate.Err(), &nl) {
		t.Fatalf("the check didn't finish on its own: the gate says %v", srv.Gate.Err())
	}
	time.Sleep(100 * time.Millisecond)
	if ops, _ := e.Activity(10); len(ops) != 0 {
		t.Fatalf("an op ran: %+v", ops)
	}

	// A check whose own context ends records nothing and says no.
	g := &Gate{Probe: func(ctx context.Context) error { <-ctx.Done(); return nil }}
	g.Set(nil)
	cut, cancelCut := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancelCut()
	if err := g.Check(cut); err == nil || g.Err() != nil {
		t.Fatalf("a cut-short check: %v, the gate: %v", err, g.Err())
	}
}

// Checks run one at a time: a slow one can't record its result over a
// later one's.
func TestChecksRecordInOrder(t *testing.T) {
	slow := make(chan struct{})
	n := 0
	var mu sync.Mutex
	g := &Gate{Probe: func(context.Context) error {
		mu.Lock()
		n++
		first := n == 1
		mu.Unlock()
		if first {
			<-slow
			return NotLocalError{Setting: "LDAP_ADDRESS"} // the older answer
		}
		return nil // the newer one: local users only
	}}
	done := make(chan struct{})
	go func() { g.Check(context.Background()); close(done) }()
	for {
		mu.Lock()
		started := n == 1
		mu.Unlock()
		if started {
			break
		}
		time.Sleep(time.Millisecond)
	}
	second := make(chan error)
	go func() { second <- g.Check(context.Background()) }()
	time.Sleep(20 * time.Millisecond)
	close(slow)
	<-done
	if err := <-second; err != nil || g.Err() != nil {
		t.Fatalf("the later check: %v, the gate: %v", err, g.Err())
	}
}

// Right before the page's install or remove runs, the engine checks
// Tinyauth's settings again; root's ops don't wait on it.
func TestThePagesOpsRecheckTinyauth(t *testing.T) {
	c, e, srv, uid := setupAs(t, slowProbe{})
	ctx := context.Background()
	var rv engine.Review
	if err := c.Do(ctx, "POST", "/v1/review", Request{App: "bazarr"}, &rv); err != nil {
		t.Fatal(err)
	}
	probes := 0
	srv.Gate = &Gate{Probe: func(context.Context) error {
		probes++
		return NotLocalError{Setting: "TINYAUTH_OAUTH_PROVIDERS_GITHUB_CLIENTID"}
	}}
	srv.Gate.Set(nil) // the last check, an hour ago, found local users only
	uid.Store(pageUID)
	err := c.Do(ctx, "POST", "/v1/install", Request{App: "bazarr", Settings: &rv.Settings, Hash: rv.Hash, User: "tester"}, nil)
	var ae *Error
	if !errors.As(err, &ae) || ae.Reason != ReasonPageOff || probes != 1 {
		t.Fatalf("install from the page: %v (probes %d)", err, probes)
	}
	// (The check closed the gate; open it again, so the remove's own check
	// is what refuses it.)
	srv.Gate.Set(nil)
	err = c.Do(ctx, "POST", "/v1/remove", Request{App: "bazarr", User: "tester"}, nil)
	if !errors.As(err, &ae) || ae.Reason != ReasonPageOff || probes != 2 {
		t.Fatalf("remove from the page: %v (probes %d)", err, probes)
	}
	srv.Gate.Set(nil)
	err = c.Do(ctx, "POST", "/v1/tilekey", TileKeyRequest{App: "speedtest-tracker", Key: fakeTileKey, User: "tester"}, nil)
	if !errors.As(err, &ae) || ae.Reason != ReasonPageOff || probes != 3 {
		t.Fatalf("a tile key from the page: %v (probes %d)", err, probes)
	}
	// A draft's install and discard from the page, likewise (Store drafts
	// 1.7).
	sd, err := e.Propose(freshRSS(), engine.ProposerRoot)
	if err != nil {
		t.Fatal(err)
	}
	uid.Store(0)
	var drv engine.Review
	if err := c.Do(ctx, "POST", "/v1/review", Request{Draft: sd.ID}, &drv); err != nil {
		t.Fatal(err)
	}
	uid.Store(pageUID)
	srv.Gate.Set(nil)
	err = c.Do(ctx, "POST", "/v1/install", Request{Draft: sd.ID, Settings: &drv.Settings, Hash: drv.Hash, User: "tester"}, nil)
	if !errors.As(err, &ae) || ae.Reason != ReasonPageOff || probes != 4 {
		t.Fatalf("a draft's install from the page: %v (probes %d)", err, probes)
	}
	srv.Gate.Set(nil)
	err = c.Do(ctx, "POST", "/v1/discard", DiscardRequest{ID: sd.ID, User: "tester"}, nil)
	if !errors.As(err, &ae) || ae.Reason != ReasonPageOff || probes != 5 {
		t.Fatalf("a discard from the page: %v (probes %d)", err, probes)
	}
	if ds, _ := e.Drafts(); len(ds) != 1 || ds[0].State != engine.DraftWaiting {
		t.Fatalf("the draft: %+v", ds)
	}
	if ops, _ := e.Activity(10); len(ops) != 0 {
		t.Fatalf("journaled: %+v", ops)
	}
	uid.Store(0)
	// Root installs whatever the check says.
	var st Started
	if err := c.Do(ctx, "POST", "/v1/install", Request{App: "bazarr", Settings: &rv.Settings, Hash: rv.Hash}, &st); err != nil {
		t.Fatal(err)
	}
	if s := waitOp(t, c, st.Op); s.State != "done" || probes != 5 {
		t.Fatalf("root's install: %s (probes %d)", s.State, probes)
	}
}

// The installed list says when an app's first admin may be another account
// than its catalog login (engine AdminOther): not once the journal vouches
// for an admin a Store install made, and so as soon as it doesn't (here, a
// journal deleted).
func TestTheInstalledListSaysWhenItsAdminMayBeAnother(t *testing.T) {
	c, e, _, _ := setupAs(t, slowProbe{})
	ctx := context.Background()
	var rv engine.Review
	if err := c.Do(ctx, "POST", "/v1/review", Request{App: "speedtest-tracker"}, &rv); err != nil {
		t.Fatal(err)
	}
	var st Started
	if err := c.Do(ctx, "POST", "/v1/install", Request{App: "speedtest-tracker", Settings: &rv.Settings, Hash: rv.Hash, Password: fakePassword}, &st); err != nil {
		t.Fatal(err)
	}
	if s := waitOp(t, c, st.Op); s.State != "done" {
		t.Fatalf("install: %+v", s)
	}
	var apps []InstalledApp
	if err := c.Do(ctx, "GET", "/v1/installed", nil, &apps); err != nil || len(apps) != 1 || apps[0].AdminOther {
		t.Fatalf("a first install's admin: %v %+v", err, apps)
	}
	if err := os.RemoveAll(filepath.Join(e.StateDir, "journal")); err != nil {
		t.Fatal(err)
	}
	if err := c.Do(ctx, "GET", "/v1/installed", nil, &apps); err != nil || len(apps) != 1 || !apps[0].AdminOther {
		t.Fatalf("with no journal to vouch for it: %v %+v", err, apps)
	}
}

// The tile key route: the page may call it, with a name; it starts an op
// whose record and log never carry the key; a key the API refuses (or the
// engine does) is a 400 that doesn't quote it.
func TestTheTileKeyRoute(t *testing.T) {
	c, e, _, uid := setupAs(t, slowProbe{})
	ctx := context.Background()
	var rv engine.Review
	if err := c.Do(ctx, "POST", "/v1/review", Request{App: "speedtest-tracker"}, &rv); err != nil {
		t.Fatal(err)
	}
	if rv.FirstAdmin == nil || !rv.FirstAdmin.Ask {
		t.Fatalf("the review: %+v", rv.FirstAdmin)
	}
	var st Started
	if err := c.Do(ctx, "POST", "/v1/install", Request{App: "speedtest-tracker", Settings: &rv.Settings, Hash: rv.Hash, Password: fakePassword}, &st); err != nil {
		t.Fatal(err)
	}
	if s := waitOp(t, c, st.Op); s.State != "done" {
		t.Fatalf("install: %+v", s)
	}
	uid.Store(pageUID)
	for name, c2 := range map[string]struct {
		req  any
		says string
	}{
		"no name":                 {TileKeyRequest{App: "speedtest-tracker", Key: fakeTileKey}, "names who is signed in"},
		"a key with a space":      {TileKeyRequest{App: "speedtest-tracker", Key: "fake key with spaces", User: "tester"}, "16 to 256"},
		"not in the catalog":      {TileKeyRequest{App: "nope", Key: fakeTileKey, User: "tester"}, "isn't in the Store's catalog"},
		"Bazarr":                  {TileKeyRequest{App: "bazarr", Key: fakeTileKey, User: "tester"}, "takes no typed key"},
		"a field it doesn't take": {map[string]string{"app": "speedtest-tracker", "key": fakeTileKey, "user": "tester", "path": "/etc"}, "bad request"},
	} {
		err := c.Do(ctx, "POST", "/v1/tilekey", c2.req, nil)
		var ae *Error
		if !errors.As(err, &ae) || ae.Status != 400 || !strings.Contains(ae.Message, c2.says) || strings.Contains(ae.Message, fakeTileKey) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := c.Do(ctx, "POST", "/v1/tilekey", TileKeyRequest{App: "speedtest-tracker", Key: fakeTileKey, User: "tester"}, &st); err != nil {
		t.Fatal(err)
	}
	s := waitOp(t, c, st.Op)
	if s.State != "done" || s.Kind != "tilekey" || s.By != (engine.Who{Via: "page", UID: pageUID, Name: "tester"}) {
		t.Fatalf("the tile key: %+v", s)
	}
	b, _ := json.Marshal(s)
	if strings.Contains(string(b), fakeTileKey) || strings.Contains(string(b), fakePassword) {
		t.Fatalf("the op's status carries a secret: %s", b)
	}
	if ops, _ := e.Activity(10); len(ops) != 2 {
		t.Fatalf("%d ops", len(ops))
	}
}

// A password goes with an install only, and a malformed install's refusal
// never quotes what was sent.
func TestOnlyAnInstallCarriesAPassword(t *testing.T) {
	c, _, _, _ := setupAs(t, slowProbe{})
	ctx := context.Background()
	for path, req := range map[string]Request{
		"/v1/review": {App: "speedtest-tracker", Password: fakePassword},
		"/v1/remove": {App: "speedtest-tracker", Password: fakePassword},
	} {
		err := c.Do(ctx, "POST", path, req, nil)
		var ae *Error
		if !errors.As(err, &ae) || ae.Status != 400 || !strings.Contains(ae.Message, "takes no password") {
			t.Errorf("%s: %v", path, err)
		}
	}
	err := c.Do(ctx, "POST", "/v1/install", map[string]any{"app": "speedtest-tracker", "hash": "x", "password": fakePassword, "extra": 1}, nil)
	var ae *Error
	if !errors.As(err, &ae) || ae.Status != 400 || strings.Contains(ae.Message, fakePassword) {
		t.Errorf("a malformed install: %v", err)
	}
}

// The groups answer carries the stack's time zone, for the page's times.
func TestTheGroupsCarryTheStacksTimeZone(t *testing.T) {
	c, e := setup(t, slowProbe{})
	var g Groups
	if err := c.Do(context.Background(), "GET", "/v1/groups", nil, &g); err != nil {
		t.Fatal(err)
	}
	if g.TimeZone != "UTC" || len(g.Groups) != 4 {
		t.Fatalf("%+v", g)
	}
	// Settings it can't read: the groups, and no zone.
	os.WriteFile(filepath.Join(e.StackDir, ".env"), []byte("STACK_TZ=Bad Zone\n"), 0o644)
	g = Groups{}
	if err := c.Do(context.Background(), "GET", "/v1/groups", nil, &g); err != nil {
		t.Fatal(err)
	}
	if g.TimeZone != "" || len(g.Groups) != 4 {
		t.Fatalf("%+v", g)
	}
}

// A recover answers once it has started, and GET /v1/recover says how the
// last one ended: an update's put-back can outlast a request.
func TestARecoverAnswersOnceStartedAndSaysHowItEnded(t *testing.T) {
	c, _, srv := setupServer(t, slowProbe{})
	var started RecoverStatus
	if err := c.Do(context.Background(), "POST", "/v1/recover", RecoverRequest{}, &started); err != nil {
		t.Fatal(err)
	}
	if !started.Running || started.Started.IsZero() {
		t.Fatalf("started: %+v", started)
	}
	srv.Wait()
	var last RecoverStatus
	if err := c.Do(context.Background(), "GET", "/v1/recover", nil, &last); err != nil {
		t.Fatal(err)
	}
	if last.Running || last.Ended.Before(last.Started) || !last.Started.Equal(started.Started) || len(last.Problems) != 0 {
		t.Errorf("the last recover: %+v", last)
	}
	var e *Error
	err := c.Do(context.Background(), "POST", "/v1/recover", RecoverRequest{RestoreAgain: "nothing-like-it"}, &started)
	srv.Wait()
	if err != nil && !errors.As(err, &e) {
		t.Fatal(err)
	}
	if err := c.Do(context.Background(), "GET", "/v1/recover", nil, &last); err != nil {
		t.Fatal(err)
	}
	if len(last.Problems) != 1 || !strings.Contains(last.Problems[0], "no operation") {
		t.Errorf("a restore-again of no op is the recover's problem: %+v", last)
	}
}
