package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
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

func setupServer(t *testing.T, probe engine.Prober) (*Client, *engine.Engine, *Server) {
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
	srv := &Server{Engine: e, Ctx: context.Background(), Logs: logs}

	sock := filepath.Join(root, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: srv.Handler()}
	go hs.Serve(ln)
	t.Cleanup(func() { hs.Close(); srv.Wait() })
	return &Client{Socket: sock}, e, srv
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
