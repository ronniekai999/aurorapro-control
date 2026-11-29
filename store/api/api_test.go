package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/engine"
)

// fakeRun answers every command with success; docker ps lists nothing but
// Caddy, which is running.
type fakeRun struct{}

func (fakeRun) Run(_ context.Context, name string, args ...string) (string, error) {
	cmd := strings.Join(args, " ")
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

func setup(t *testing.T, probe engine.Prober) (*Client, *engine.Engine) {
	c, e, _ := setupServer(t, probe)
	return c, e
}

// setupServer serves the API to root: the caller check reads a uid the test
// sets (setupAs) instead of the socket's peer.
func setupServer(t *testing.T, probe engine.Prober) (*Client, *engine.Engine, *Server) {
	c, e, srv, _ := setupAs(t, probe)
	return c, e, srv
}

// setupAs is setupServer with the caller's uid as a knob (0 to start).
func setupAs(t *testing.T, probe engine.Prober) (*Client, *engine.Engine, *Server, *atomic.Int64) {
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
	e := engine.New(stack, filepath.Join(root, "state"), fakeRun{}, probe)
	e.ProcNet = filepath.Join(root, "proc")
	e.Chown = func(string, int, int) error { return nil }
	e.HealthTimeout, e.AddressTimeout, e.KeyTimeout, e.Poll = 5*time.Second, time.Second, 20*time.Millisecond, 5*time.Millisecond
	logs := &LogBook{Dir: filepath.Join(root, "state/journal")}
	e.Log = logs.Append
	uid := &atomic.Int64{}
	srv := &Server{Engine: e, Ctx: context.Background(), Logs: logs,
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
	var recs []engine.Record
	if err := c.Do(ctx, "GET", "/v1/installed", nil, &recs); err != nil || len(recs) != 1 {
		t.Fatalf("installed: %v %+v", err, recs)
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
	want := "GET /v1/catalog GET /v1/groups GET /v1/installed POST /v1/review POST /v1/install POST /v1/remove GET /v1/ops/{id} GET /v1/activity"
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
	// recover and abandon, as the page would send them.
	uid.Store(990)
	if got := status(t, c, "POST", "/v1/recover", ""); got != 403 {
		t.Errorf("recover from the page: %d", got)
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
		want = 200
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
