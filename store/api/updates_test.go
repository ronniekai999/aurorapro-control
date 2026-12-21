package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/engine"
)

func TestThePageMayReadUpdatesAndCheckNowRunsInTheBackground(t *testing.T) {
	c, _, _, uid := setupAs(t, nil)
	ctx := context.Background()
	uid.Store(pageUID)
	var u engine.Updates
	var ae *Error
	if err := c.Do(ctx, "GET", "/v1/updates", nil, &u); err != nil || u.Entries == nil {
		t.Fatalf("the page cannot read the list: %+v %v", u, err)
	}
	if err := c.Do(ctx, "POST", "/v1/updates/check", CheckRequest{}, nil); !errors.As(err, &ae) || ae.Status != 400 {
		t.Fatalf("the page must name its signed-in user: %v", err)
	}
	if err := c.Do(ctx, "GET", "/v1/updates", nil, &u); err != nil || !u.Checked.IsZero() || u.Entries == nil {
		t.Fatalf("before any check: %+v %v", u, err)
	}
	var started CheckStarted
	if err := c.Do(ctx, "POST", "/v1/updates/check", CheckRequest{User: "page-tester"}, &started); err != nil || !started.Checking {
		t.Fatalf("Check now: %+v %v", started, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if err := c.Do(ctx, "GET", "/v1/updates", nil, &u); err != nil {
			t.Fatal(err)
		}
		if !u.Checking {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the check never ended")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if u.Checked.IsZero() || u.Asked != "person" || len(u.Entries) == 0 {
		t.Fatalf("after it: %+v", u)
	}
	if u.CheckAgain.Sub(started.Started) != 15*time.Minute {
		t.Fatalf("cooldown doesn't start at the check: %+v", u)
	}
	if err := c.Do(ctx, "POST", "/v1/updates/check", CheckRequest{User: "page-tester"}, nil); !errors.As(err, &ae) || ae.Status != 429 || ae.RetryAfter <= 0 || ae.RetryAfter > 15*time.Minute {
		t.Fatalf("a second within 15 minutes: %+v %v", ae, err)
	}
}

func TestTheNightlyCheckRunsAtItsTimeAndStopsWithTheEngine(t *testing.T) {
	_, e, srv, _ := setupAs(t, nil)
	// A clock 50 ms short of the next 03:17 in Indianapolis.
	shift := engine.NextNightly(time.Now()).Sub(time.Now()) - 50*time.Millisecond
	now := func() time.Time { return time.Now().Add(shift) }
	stop, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); srv.Nightly(stop, context.Background(), now) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		u, err := e.UpdateList()
		if err != nil {
			t.Fatal(err)
		}
		if !u.Checked.IsZero() && !u.Checking {
			if u.Asked != "schedule" {
				t.Fatalf("the nightly's list: %+v", u)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the nightly check never ran")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Nightly doesn't return once stopped")
	}
}

// blockRun holds every command until release is closed.
type blockRun struct{ release chan struct{} }

func (b blockRun) Run(ctx context.Context, _ string, _ ...string) (string, error) {
	select {
	case <-b.release:
	case <-ctx.Done():
	}
	return "", nil
}

func TestCheckNowAnswersAtOnceAndAStopWaitsForIt(t *testing.T) {
	c, e, srv, _ := setupAs(t, nil)
	release := make(chan struct{})
	e.Run = blockRun{release}
	var started CheckStarted
	if err := c.Do(context.Background(), "POST", "/v1/updates/check", struct{}{}, &started); err != nil || !started.Checking || started.Started.IsZero() {
		t.Fatalf("Check now answered %+v %v while its check runs on", started, err)
	}
	waited := make(chan struct{})
	go func() { srv.Wait(); close(waited) }()
	select {
	case <-waited:
		t.Fatal("a stop didn't wait for the check under way")
	case <-time.After(100 * time.Millisecond):
	}
	var ae *Error
	if err := c.Do(context.Background(), "POST", "/v1/updates/check", struct{}{}, nil); !errors.As(err, &ae) || ae.Status != 409 {
		t.Errorf("Check now while a check holds the lock: %v", err)
	}
	close(release)
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("the check never ended")
	}
}

func TestCheckNowIsRefusedWhileAnOpWasntPutBack(t *testing.T) {
	c, e, _, _ := setupAs(t, nil)
	dir := filepath.Join(e.StateDir, "journal", "20261205-000000-abcd")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "op.json"), []byte(`{"id":"20261205-000000-abcd","kind":"install","app":"bazarr","state":"rollback_failed"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var ae *Error
	if err := c.Do(context.Background(), "POST", "/v1/updates/check", struct{}{}, nil); !errors.As(err, &ae) || ae.Status != 409 || !strings.Contains(ae.Message, "put back") {
		t.Fatalf("Check now with an op not put back: %v", err)
	}
}

// An update through the API:
// its body checked, the image ids it names passed to the engine (which
// refuses ones that changed since the list was shown), and 409 while an
// op holds the engine's lock.
func TestTheApplyRoutePassesItsImagesToTheEngine(t *testing.T) {
	release := make(chan struct{})
	c, e, srv, uid := setupAs(t, slowProbe{release: release})
	ctx := context.Background()
	var ae *Error
	uid.Store(pageUID)
	if err := c.Do(ctx, "POST", "/v1/updates/apply", ApplyRequest{Name: "sonarr"}, nil); !errors.As(err, &ae) || ae.Status != 400 {
		t.Fatalf("the page can't apply without naming its user: %v", err)
	}
	uid.Store(0)
	if err := c.Do(ctx, "POST", "/v1/updates/apply", struct{ Name int }{1}, nil); !errors.As(err, &ae) || ae.Status != 400 {
		t.Fatalf("a bad body: %v", err)
	}
	if err := c.Do(ctx, "POST", "/v1/updates/apply", ApplyRequest{Name: "nothing-like-it"}, nil); !errors.As(err, &ae) || ae.Status != 400 || !strings.Contains(ae.Message, "isn't on the Store's update list") {
		t.Fatalf("an entry not on the list: %v", err)
	}
	// The list as a check left it: sonarr has an update from a to b.
	a, b := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	list := `{"checked":"2026-12-07T08:17:00Z","entries":[{"name":"sonarr","state":"update","running":"` + a + `","candidate":"` + b + `"}]}`
	if err := os.MkdirAll(e.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.StateDir, "updates.json"), []byte(list), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Do(ctx, "POST", "/v1/updates/apply", ApplyRequest{Name: "sonarr", Running: b, Candidate: a}, nil); !errors.As(err, &ae) || ae.Status != 400 || !strings.Contains(ae.Message, "changed since the list was shown") {
		t.Fatalf("the ids swapped: %v", err)
	}
	// In their places, they're the list's: the engine goes on to read the
	// containers (which this fake has none of).
	if err := c.Do(ctx, "POST", "/v1/updates/apply", ApplyRequest{Name: "sonarr", Running: a, Candidate: b}, nil); !errors.As(err, &ae) || !strings.Contains(ae.Message, "its container couldn't be read") {
		t.Fatalf("the list's ids didn't get past the id check: %v", err)
	}
	// An install holding the engine's lock (its probe waits): 409.
	var rv engine.Review
	if err := c.Do(ctx, "POST", "/v1/review", Request{App: "bazarr"}, &rv); err != nil {
		t.Fatal(err)
	}
	var started Started
	if err := c.Do(ctx, "POST", "/v1/install", Request{App: "bazarr", Settings: &rv.Settings, Hash: rv.Hash}, &started); err != nil {
		t.Fatal(err)
	}
	err := c.Do(ctx, "POST", "/v1/updates/apply", ApplyRequest{Name: "sonarr", Running: a, Candidate: b}, nil)
	close(release)
	srv.Wait()
	if !errors.As(err, &ae) || ae.Status != 409 {
		t.Fatalf("while an install runs: %v", err)
	}
}

// A page can send the POST directly or from an old tab. Even a signed-in
// user named "root" is a page caller. Only the socket peer grants CLI access.
func TestFirstUpdateChecksTheSocketPeer(t *testing.T) {
	c, e, srv, uid := setupAs(t, nil)
	srv.Gate.Probe = func(context.Context) error { return nil }
	ctx := t.Context()
	const reason = "the first successful update must run on its own from the command line as root"
	a, b := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	list := engine.Updates{Entries: []engine.EntryState{
		{Name: "caddy", State: engine.StateUpdate, Running: a, Candidate: b},
		{Name: "wg-easy", State: engine.StateFailed, Running: a, Candidate: b},
	}}
	data, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(e.StateDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.StateDir, "updates.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	uid.Store(pageUID)
	var got engine.Updates
	if err := c.Do(ctx, "GET", "/v1/updates", nil, &got); err != nil || len(got.Entries) != 2 {
		t.Fatalf("read the saved list: %+v, %v", got, err)
	}
	for _, st := range got.Entries {
		if !st.FirstUpdateRequired {
			t.Fatalf("page was offered a first update: %+v", st)
		}
		req := ApplyRequest{Name: st.Name, Running: a, Candidate: b, User: "root"}
		var ae *Error
		err := c.Do(ctx, "POST", "/v1/updates/apply", req, nil)
		if !errors.As(err, &ae) || ae.Status != 400 || ae.Reason != ReasonRefused || ae.Message != reason {
			t.Fatalf("page %s: %+v, %v", st.Name, ae, err)
		}
	}
	// The CLI gets past this guard to normal preflight. The fake has no container.
	uid.Store(0)
	var ae *Error
	err = c.Do(ctx, "POST", "/v1/updates/apply", ApplyRequest{Name: "caddy", Running: a, Candidate: b}, nil)
	if !errors.As(err, &ae) || ae.Status != 400 || !strings.Contains(ae.Message, "its container couldn't be read") {
		t.Fatalf("individual CLI update: %v", err)
	}
	for _, peer := range []int64{0, pageUID} {
		uid.Store(peer)
		req := UpdateAllRequest{Entries: []engine.RunEntry{{Name: "caddy", Running: a, Candidate: b}}}
		if peer != 0 {
			req.User = "root"
		}
		var start RunStarted
		if err := c.Do(ctx, "POST", "/v1/update-all", req, &start); err != nil {
			t.Fatal(err)
		}
		srv.Wait()
		var run engine.Run
		if err := c.Do(ctx, "GET", "/v1/ops/"+start.Run, nil, &run); err != nil || len(run.Entries) != 1 {
			t.Fatalf("bulk result: %+v, %v", run, err)
		}
		if o := run.Entries[0]; o.Outcome != engine.OutcomeSkipped || o.Op != "" || o.Reason != reason {
			t.Fatalf("peer %d bulk: %+v", peer, o)
		}
	}
	if ops, err := e.Activity(10); err != nil || len(ops) != 0 {
		t.Fatalf("unexpected operation: %+v, %v", ops, err)
	}
}

// Apply-settings through the API (step 1.2b): root's alone (the page and
// Lumi never offer it), its body checked, the entry's name passed to the
// engine, and 409 while an op holds the engine's lock.
func TestTheApplySettingsRouteIsRoots(t *testing.T) {
	release := make(chan struct{})
	c, _, srv, uid := setupAs(t, slowProbe{release: release})
	ctx := context.Background()
	var ae *Error
	uid.Store(pageUID)
	if err := c.Do(ctx, "POST", "/v1/updates/apply-settings", ApplySettingsRequest{Name: "sonarr"}, nil); !errors.As(err, &ae) || ae.Status != 403 {
		t.Fatalf("the page can't apply settings: %v", err)
	}
	uid.Store(0)
	if err := c.Do(ctx, "POST", "/v1/updates/apply-settings", struct{ Name int }{1}, nil); !errors.As(err, &ae) || ae.Status != 400 {
		t.Fatalf("a bad body: %v", err)
	}
	if err := c.Do(ctx, "POST", "/v1/updates/apply-settings", ApplySettingsRequest{}, nil); !errors.As(err, &ae) || ae.Status != 400 {
		t.Fatalf("no name: %v", err)
	}
	if err := c.Do(ctx, "POST", "/v1/updates/apply-settings", ApplySettingsRequest{Name: "nothing-like-it"}, nil); !errors.As(err, &ae) || ae.Status != 400 || !strings.Contains(ae.Message, "isn't on the Store's update list") {
		t.Fatalf("an entry not on the list: %v", err)
	}
	// The engine reads the containers (which this fake has none of).
	if err := c.Do(ctx, "POST", "/v1/updates/apply-settings", ApplySettingsRequest{Name: "sonarr"}, nil); !errors.As(err, &ae) || ae.Status != 400 || !strings.Contains(ae.Message, "its container couldn't be read") {
		t.Fatalf("sonarr: %v", err)
	}
	var rv engine.Review
	if err := c.Do(ctx, "POST", "/v1/review", Request{App: "bazarr"}, &rv); err != nil {
		t.Fatal(err)
	}
	var started Started
	if err := c.Do(ctx, "POST", "/v1/install", Request{App: "bazarr", Settings: &rv.Settings, Hash: rv.Hash}, &started); err != nil {
		t.Fatal(err)
	}
	err := c.Do(ctx, "POST", "/v1/updates/apply-settings", ApplySettingsRequest{Name: "sonarr"}, nil)
	close(release)
	srv.Wait()
	if !errors.As(err, &ae) || ae.Status != 409 {
		t.Fatalf("while an install runs: %v", err)
	}
}

// heldRmRun is fakeRun whose docker rm -f waits for release (reached closed
// once it does): a put-back held mid-way.
type heldRmRun struct {
	fakeRun
	reached, release chan struct{}
	once             *sync.Once
}

func (r heldRmRun) Run(ctx context.Context, name string, args ...string) (string, error) {
	if len(args) > 1 && args[0] == "rm" && args[1] == "-f" {
		r.once.Do(func() { close(r.reached) })
		select {
		case <-r.release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return r.fakeRun.Run(ctx, name, args...)
}

// An op recover is putting back reads as running while it does (an op left
// running by a crash reads interrupted before), then as it ended.
func TestAnOpRecoverPutsBackReadsAsRunningMeanwhile(t *testing.T) {
	run := heldRmRun{reached: make(chan struct{}), release: make(chan struct{}), once: &sync.Once{}}
	c, e, srv, _ := setupRun(t, slowProbe{}, run)
	var let sync.Once
	letGo := func() { let.Do(func() { close(run.release) }) }
	t.Cleanup(letGo) // before setupRun's srv.Wait, so a failed check doesn't hang it
	ctx := context.Background()
	const id = "20261207-000000-abcd"
	dir := filepath.Join(e.StateDir, "journal", id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	op := `{"id":"` + id + `","kind":"install","app":"bazarr","state":"running","undo":[{"kind":"compose_down","app":"bazarr"}]}`
	if err := os.WriteFile(filepath.Join(dir, "op.json"), []byte(op), 0o600); err != nil {
		t.Fatal(err)
	}
	var st OpStatus
	if err := c.Do(ctx, "GET", "/v1/ops/"+id, nil, &st); err != nil || st.State != "interrupted" {
		t.Fatalf("before recover: %s %v", st.State, err)
	}
	if err := c.Do(ctx, "POST", "/v1/recover", RecoverRequest{}, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-run.reached:
	case <-time.After(10 * time.Second):
		t.Fatal("recover never reached the op's undo")
	}
	if err := c.Do(ctx, "GET", "/v1/ops/"+id, nil, &st); err != nil || st.State != "running" {
		t.Fatalf("while recover puts it back: %s %v", st.State, err)
	}
	var ae *Error
	if err := c.Do(ctx, "POST", "/v1/recover", RecoverRequest{}, nil); !errors.As(err, &ae) || ae.Status != 409 {
		t.Fatalf("a second recover meanwhile: %v", err)
	}
	letGo()
	srv.Wait()
	if err := c.Do(ctx, "GET", "/v1/ops/"+id, nil, &st); err != nil || st.State != "rolled_back" {
		t.Fatalf("after recover: %s %v", st.State, err)
	}
}

// Update all through the API: 202 with the run's id once it's recorded, and the run's
// record from GET /v1/ops/{id} (the page may read it there).
func TestTheUpdateAllRouteStartsARunAndAnswersIt(t *testing.T) {
	release := make(chan struct{})
	c, _, srv, uid := setupAs(t, slowProbe{release: release})
	ctx := context.Background()
	var ae *Error
	uid.Store(pageUID)
	if err := c.Do(ctx, "POST", "/v1/update-all", UpdateAllRequest{Entries: []engine.RunEntry{{Name: "sonarr"}}}, nil); !errors.As(err, &ae) || ae.Status != 400 {
		t.Fatalf("the page can't start a run without naming its user: %v", err)
	}
	uid.Store(0)
	if err := c.Do(ctx, "POST", "/v1/update-all", struct{ Entries int }{1}, nil); !errors.As(err, &ae) || ae.Status != 400 {
		t.Fatalf("a bad body: %v", err)
	}
	if err := c.Do(ctx, "POST", "/v1/update-all", UpdateAllRequest{}, nil); !errors.As(err, &ae) || ae.Status != 400 {
		t.Fatalf("an empty list: %v", err)
	}
	uid.Store(pageUID)
	var started RunStarted
	if err := c.Do(ctx, "POST", "/v1/update-all", UpdateAllRequest{User: "page-tester", Entries: []engine.RunEntry{{Name: "nothing-like-it"}}}, &started); err != nil || !engine.IsRunID(started.Run) {
		t.Fatalf("a run: %+v %v", started, err)
	}
	srv.Wait()
	uid.Store(pageUID)
	var r engine.Run
	if err := c.Do(ctx, "GET", "/v1/ops/"+started.Run, nil, &r); err != nil || r.ID != started.Run || r.Kind != "update_all" || r.State != "done" ||
		len(r.Entries) != 1 || r.Entries[0].Outcome != engine.OutcomeSkipped {
		t.Fatalf("the run's record: %+v %v", r, err)
	}
	if err := c.Do(ctx, "GET", "/v1/ops/20261208T031700123456789-update_all", nil, &r); !errors.As(err, &ae) || ae.Status != 404 {
		t.Fatalf("a run that isn't there: %v", err)
	}
	// An install holding the engine's lock (its probe waits): 409, and no
	// run is recorded.
	uid.Store(0)
	var rv engine.Review
	if err := c.Do(ctx, "POST", "/v1/review", Request{App: "bazarr"}, &rv); err != nil {
		t.Fatal(err)
	}
	var started2 Started
	if err := c.Do(ctx, "POST", "/v1/install", Request{App: "bazarr", Settings: &rv.Settings, Hash: rv.Hash}, &started2); err != nil {
		t.Fatal(err)
	}
	err := c.Do(ctx, "POST", "/v1/update-all", UpdateAllRequest{Entries: []engine.RunEntry{{Name: "nothing-like-it"}}}, nil)
	close(release)
	srv.Wait()
	if !errors.As(err, &ae) || ae.Status != 409 {
		t.Fatalf("while an install runs: %v", err)
	}
}

// A run's ops read as running in Activity while the run holds them, and as
// interrupted once it doesn't (the hooks the run gets register each with the
// API's set of running ops, as start does).
func TestARunsOpsReadAsRunningInActivityWhileTheRunHoldsThem(t *testing.T) {
	c, e, srv, _ := setupAs(t, nil)
	ctx := context.Background()
	const id = "20261208T031700123456789-update-sonarr"
	dir := filepath.Join(e.StateDir, "journal", id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	op := `{"id":"` + id + `","kind":"update","app":"sonarr","state":"running","run":"20261208T031700000000000-update_all","undo":[]}`
	if err := os.WriteFile(filepath.Join(dir, "op.json"), []byte(op), 0o600); err != nil {
		t.Fatal(err)
	}
	read := func() string {
		var ops []engine.Op
		if err := c.Do(ctx, "GET", "/v1/activity", nil, &ops); err != nil || len(ops) != 1 {
			t.Fatalf("activity: %v %+v", err, ops)
		}
		if ops[0].Run == "" {
			t.Error("Activity doesn't say it's a run's")
		}
		return ops[0].State
	}
	hooks := srv.runHooks(func(string) {})
	hooks.OpStarted(id)
	if got := read(); got != "running" {
		t.Errorf("while the run holds it: %s", got)
	}
	hooks.OpEnded(id)
	if got := read(); got != "interrupted" {
		t.Errorf("once it doesn't: %s", got)
	}
	// An op left unfinished refuses a run before it starts: 400, not busy.
	var ae *Error
	if err := c.Do(ctx, "POST", "/v1/update-all", UpdateAllRequest{Entries: []engine.RunEntry{{Name: "sonarr"}}}, nil); !errors.As(err, &ae) || ae.Status != 400 || !strings.Contains(ae.Message, "wasn't finished") {
		t.Fatalf("with an op unfinished: %v", err)
	}
	srv.Wait()
}

// The route hands the run hooks that hold each op while it runs: Activity,
// read in the middle of a run, reads the run's op as running, and once the
// run lets it go (its record still saying running) as interrupted.
func TestActivityInTheMiddleOfARunReadsItsOpRunning(t *testing.T) {
	c, e, srv, _ := setupAs(t, nil)
	ctx := context.Background()
	const run, id = "20261208T031700000000000-update_all", "20261208T031700123456789-update-sonarr"
	dir := filepath.Join(e.StateDir, "journal", id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	op := `{"id":"` + id + `","kind":"update","app":"sonarr","state":"running","run":"` + run + `","undo":[]}`
	if err := os.WriteFile(filepath.Join(dir, "op.json"), []byte(op), 0o600); err != nil {
		t.Fatal(err)
	}
	held, release := make(chan struct{}), make(chan struct{})
	srv.runAll = func(_ context.Context, _ []engine.RunEntry, _ engine.Who, h engine.RunHooks) (engine.Run, error) {
		h.Started(run)
		h.OpStarted(id)
		close(held)
		<-release
		h.OpEnded(id)
		return engine.Run{ID: run, State: engine.RunDone}, nil
	}
	read := func() string {
		var ops []engine.Op
		if err := c.Do(ctx, "GET", "/v1/activity", nil, &ops); err != nil || len(ops) != 1 {
			t.Fatalf("activity: %v %+v", err, ops)
		}
		return ops[0].State
	}
	var started RunStarted
	if err := c.Do(ctx, "POST", "/v1/update-all", UpdateAllRequest{Entries: []engine.RunEntry{{Name: "sonarr"}}}, &started); err != nil || started.Run != run {
		t.Fatalf("%+v %v", started, err)
	}
	<-held
	if got := read(); got != "running" {
		t.Errorf("in the middle of the run: %s", got)
	}
	close(release)
	srv.Wait()
	if got := read(); got != "interrupted" {
		t.Errorf("once the run let it go: %s", got)
	}
}

// A run that ends before the handler reads its start is still answered 202
// with its id, never as refused (both channels ready: Go picks at random).
func TestARunThatEndsAtOnceIsStillAnsweredStarted(t *testing.T) {
	c, _, srv, _ := setupAs(t, nil)
	const run = "20261208T031700000000000-update_all"
	srv.runAll = func(_ context.Context, _ []engine.RunEntry, _ engine.Who, h engine.RunHooks) (engine.Run, error) {
		h.Started(run)
		return engine.Run{ID: run, State: engine.RunDone}, nil
	}
	for i := 0; i < 50; i++ {
		var started RunStarted
		if err := c.Do(context.Background(), "POST", "/v1/update-all", UpdateAllRequest{Entries: []engine.RunEntry{{Name: "sonarr"}}}, &started); err != nil || started.Run != run {
			t.Fatalf("try %d: %+v %v", i, started, err)
		}
		srv.Wait()
	}
}

func TestUpdatePutBackShowsInStatusBeforeTheJournalRecordsTheError(t *testing.T) {
	root := t.TempDir()
	e := engine.New(root, root, fakeRun{}, nil)
	logs := &LogBook{Dir: filepath.Join(root, "journal")}
	gate := &Gate{}
	gate.Set(nil)
	uid := 0
	srv := &Server{Engine: e, Ctx: context.Background(), Logs: logs, PageUID: pageUID, Gate: gate,
		Peer: func(*http.Request) (int, error) { return uid, nil }}
	t.Cleanup(srv.Wait)
	handler := srv.Handler()
	read := func(path string, out any) {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, w.Code, w.Body.String())
		}
		if err := json.NewDecoder(w.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
	const id = "20261208T031700123456789-update-sonarr"
	dir := filepath.Join(logs.Dir, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	op := `{"id":"` + id + `","kind":"update","app":"sonarr","state":"running"}`
	if err := os.WriteFile(filepath.Join(dir, "op.json"), []byte(op), 0o600); err != nil {
		t.Fatal(err)
	}

	reached, release := make(chan struct{}), make(chan struct{})
	var let sync.Once
	letGo := func() { let.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	e.Log = func(op, line string) {
		logs.Append(op, line)
		if op == id && line == "→ putting things back" {
			close(reached)
			<-release
		}
	}

	path := "/v1/ops/" + id
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("POST", "/v1/recover", nil))
	if w.Code != http.StatusAccepted {
		t.Fatalf("POST /v1/recover: %d %s", w.Code, w.Body.String())
	}
	select {
	case <-reached:
	case <-time.After(10 * time.Second):
		t.Fatal("recover never reached the update's put-back")
	}

	uid = pageUID
	var during OpStatus
	read(path, &during)
	if during.State != "running" || !during.PuttingBack || during.Error != "" {
		t.Fatalf("while recover starts putting back: %+v", during)
	}
	var ops []engine.Op
	read("/v1/activity", &ops)
	if len(ops) != 1 || !ops[0].PuttingBack {
		t.Fatalf("activity while recover starts putting back: %+v", ops)
	}

	letGo()
	srv.Wait()
	var after OpStatus
	read(path, &after)
	if after.State != "rolled_back" || after.PuttingBack || after.Error == "" {
		t.Fatalf("after recover: %+v", after)
	}
}

// The ops routes hand the page an update op without its copies' record (each
// copied file's name, size, owner, mode and hash) or its folders': the page
// shows neither, and they're root's (the plan's 1.2 lows, item 26). Root's
// answer keeps them, and the page's keeps what an op's page shows (what was
// set aside, what a whole copy left out). The engine's own record is left
// whole.
func TestThePagesOpsLeaveOutAnUpdatesCopies(t *testing.T) {
	c, e, _, uid := setupAs(t, nil)
	ctx := context.Background()
	const id = "20261207T000000000000000-update-sonarr"
	dir := filepath.Join(e.StateDir, "journal", id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sum := strings.Repeat("ab", 32)
	op := `{"id":"` + id + `","kind":"update","app":"sonarr","state":"rolled_back","update":{"entry":{"name":"sonarr"},` +
		`"copies":[{"service":"sonarr","rel":"sonarr.db","uid":1000,"gid":1000,"mode":416,"size":2,"sha256":"` + sum + `"}],` +
		`"dirs":[{"service":"sonarr","rel":"db","uid":1000,"gid":1000,"mode":493}],` +
		`"set_aside":["sonarr: sonarr.db.aurora-store-x"],"skipped":["sonarr: fifo"]}}`
	if err := os.WriteFile(filepath.Join(dir, "op.json"), []byte(op), 0o600); err != nil {
		t.Fatal(err)
	}
	read := func(who int64) (OpStatus, []engine.Op) {
		t.Helper()
		uid.Store(who)
		var st OpStatus
		if err := c.Do(ctx, "GET", "/v1/ops/"+id, nil, &st); err != nil || st.Update == nil {
			t.Fatalf("as %d: %v %+v", who, err, st)
		}
		var ops []engine.Op
		if err := c.Do(ctx, "GET", "/v1/activity", nil, &ops); err != nil || len(ops) != 1 || ops[0].Update == nil {
			t.Fatalf("activity as %d: %v %+v", who, err, ops)
		}
		return st, ops
	}
	st, ops := read(pageUID)
	for _, u := range []*engine.UpdateRun{st.Update, ops[0].Update} {
		if u.Copies != nil || u.Dirs != nil {
			t.Errorf("the page was handed the copies' record: %+v %+v", u.Copies, u.Dirs)
		}
		if len(u.SetAside) != 1 || len(u.Skipped) != 1 {
			t.Errorf("the page lost what an op's page shows: %+v", u)
		}
	}
	st, ops = read(0)
	for _, u := range []*engine.UpdateRun{st.Update, ops[0].Update} {
		if len(u.Copies) != 1 || u.Copies[0].SHA256 != sum || len(u.Dirs) != 1 {
			t.Errorf("root's answer: %+v %+v", u.Copies, u.Dirs)
		}
	}
}

// forCaller copies an update's record before trimming it for the page: the
// engine can hand out its own in-memory op (OpByID's ending the journal
// couldn't save, which recover saves later), and trimmed in place, the
// copies its put-back restores from would be gone from its record (the 1.2
// lows' review, L2: the test above reads the op from the journal's file, so
// it couldn't tell). Root's answer is the record as it is; a request whose
// caller isn't known is trimmed.
func TestForCallerNeverTrimsTheEnginesOwnRecord(t *testing.T) {
	run := &engine.UpdateRun{Copies: []engine.CopiedFile{{Service: "sonarr", Rel: "sonarr.db"}},
		Dirs: []engine.CopiedDir{{Service: "sonarr", Rel: "db"}}, SetAside: []string{"sonarr: x"}}
	req := httptest.NewRequest("GET", "/v1/ops/x", nil)
	as := func(uid int) *http.Request {
		return req.WithContext(context.WithValue(req.Context(), callerKey{}, uid))
	}
	for name, r := range map[string]*http.Request{"the page": as(pageUID), "no caller": req} {
		op := engine.Op{ID: "x", Kind: "update", Update: run}
		forCaller(r, &op)
		if op.Update == run || op.Update.Copies != nil || op.Update.Dirs != nil || len(op.Update.SetAside) != 1 {
			t.Errorf("%s was handed %+v", name, op.Update)
		}
		if len(run.Copies) != 1 || len(run.Dirs) != 1 {
			t.Fatalf("%s's answer trimmed the engine's own record: %+v", name, run)
		}
	}
	op := engine.Op{ID: "x", Kind: "update", Update: run}
	if forCaller(as(0), &op); op.Update != run {
		t.Error("root's answer isn't the record as it is")
	}
}

func TestEveryUpdateWriteRechecksThePageGate(t *testing.T) {
	c, e, srv, uid := setupAs(t, nil)
	uid.Store(pageUID)
	probes := 0
	srv.Gate.Probe = func(context.Context) error {
		probes++
		return NotLocalError{Setting: "OAUTH_PROVIDERS_test"}
	}
	ctx := context.Background()
	for _, request := range []struct {
		path string
		body any
	}{
		{"/v1/updates/check", CheckRequest{User: "page-tester"}},
		{"/v1/updates/apply", ApplyRequest{Name: "bazarr", User: "page-tester"}},
		{"/v1/update-all", UpdateAllRequest{Entries: []engine.RunEntry{{Name: "bazarr"}}, User: "page-tester"}},
	} {
		srv.Gate.Set(nil) // the hourly check's previous, now stale, result
		err := c.Do(ctx, "POST", request.path, request.body, nil)
		var ae *Error
		if !errors.As(err, &ae) || ae.Status != 503 || ae.Reason != ReasonPageOff {
			t.Errorf("%s did not fail closed: %v", request.path, err)
		}
	}
	list, err := e.UpdateList()
	if err != nil || list.Checking || !list.Checked.IsZero() || len(list.Runs) != 0 || probes != 3 {
		t.Fatalf("probes=%d, list=%+v, err=%v", probes, list, err)
	}
}

// A check asked with no caller on the request (a route wired somewhere the
// guard didn't set one, as step 3.1 will wire the proposer's) is refused,
// never run as root's.
func TestACheckWithNoCallerIsRefusedNotRunAsRoots(t *testing.T) {
	_, e, srv, _ := setupAs(t, nil)
	w := httptest.NewRecorder()
	srv.checkUpdates(w, httptest.NewRequest("POST", "/v1/updates/check", strings.NewReader("{}")))
	if w.Code != 400 {
		t.Fatalf("a check with no caller: %d %s", w.Code, w.Body.String())
	}
	srv.wg.Wait()
	if list, err := e.UpdateList(); err != nil || list.Checking || !list.Checked.IsZero() {
		t.Fatalf("a check ran: %+v, %v", list, err)
	}
}

// The page is told why its update was refused in the engine's fixed words
// alone (ReasonRefused), never an error's own text; root's command line
// gets the error as it was.
func TestThePagesRefusedUpdateGetsTheEnginesFixedWords(t *testing.T) {
	c, _, srv, uid := setupAs(t, nil)
	srv.Gate.Probe = func(context.Context) error { return nil }
	ctx := context.Background()
	img := "sha256:" + strings.Repeat("a", 64)
	cand := "sha256:" + strings.Repeat("b", 64)
	refused := func(name string) *Error {
		t.Helper()
		err := c.Do(ctx, "POST", "/v1/updates/apply", ApplyRequest{Name: name, Running: img, Candidate: cand, User: "page-tester"}, nil)
		var ae *Error
		if !errors.As(err, &ae) || ae.Status != 400 {
			t.Fatalf("%s: %v", name, err)
		}
		return ae
	}
	uid.Store(pageUID)
	// Not on the list: a plain error, whose text names the entry. The page
	// gets the generic fixed words.
	if ae := refused("nosuchapp"); ae.Reason != ReasonRefused || ae.Message != engine.RefusalWords(errors.New("x")) || strings.Contains(ae.Message, "nosuchapp") {
		t.Errorf("an unknown entry: %+v", ae)
	}
	// Root's command line gets the engine's own words.
	uid.Store(0)
	if ae := refused("nosuchapp"); ae.Reason != "" || !strings.Contains(ae.Message, "isn't on the Store's update list") {
		t.Errorf("root's: %+v", ae)
	}
	// Update all refused before its run is recorded: the same for the page.
	uid.Store(pageUID)
	err := c.Do(ctx, "POST", "/v1/update-all", UpdateAllRequest{Entries: []engine.RunEntry{{Name: "Not An ID"}}, User: "page-tester"}, nil)
	var ae *Error
	if !errors.As(err, &ae) || ae.Status != 400 || ae.Reason != ReasonRefused || strings.Contains(ae.Message, "Not An ID") {
		t.Errorf("update all: %v", err)
	}
}

// An op that was journaled (its start told) and then failed at once is
// answered 202 with its id, never with its error, however the two arrive:
// beforeSelect lets both land before start() reads either.
func TestAnOpThatStartedAndFailedAtOnceIsStillAnsweredWithItsID(t *testing.T) {
	_, _, srv, _ := setupAs(t, nil)
	srv.beforeSelect = srv.wg.Wait
	for i := 0; i < 64; i++ {
		w := httptest.NewRecorder()
		srv.start(w, func(started func(string)) error {
			started("20261209T010000000000000-update-bazarr")
			return errors.New("put back at once")
		})
		if w.Code != 202 || !strings.Contains(w.Body.String(), "20261209T010000000000000-update-bazarr") {
			t.Fatalf("try %d: %d %s", i, w.Code, w.Body.String())
		}
	}
}

// Busy stays busy for the page (409, "The Store is busy"), never a refusal;
// root's errors are left as they are.
func TestBusyIsNotTurnedIntoARefusal(t *testing.T) {
	page := engine.Who{Via: "page", UID: pageUID, Name: "page-tester"}
	if err := pageRefusal(page, engine.ErrBusy); err != engine.ErrBusy {
		t.Errorf("busy for the page: %v", err)
	}
	if err := pageRefusal(engine.Root, errors.New("whole words")); err == nil || err.Error() != "whole words" {
		t.Errorf("root's: %v", err)
	}
	var rf refusal
	if err := pageRefusal(page, errors.New("whole words")); !errors.As(err, &rf) || strings.Contains(err.Error(), "whole") {
		t.Errorf("the page's: %v", err)
	}
}

// An update journaled whose start was never told (its first save after the
// op's own failed) is an op, not a refusal: the page is answered with its
// id, as Update all records it, and never told nothing happened.
func TestAJournaledUpdateWhoseStartWasntToldIsAnsweredWithItsID(t *testing.T) {
	page := engine.Who{Via: "page", UID: pageUID, Name: "page-tester"}
	var told []string
	started := func(id string) { told = append(told, id) }
	err := journaled(page, engine.Op{ID: "20261209T010000000000000-update-homepage"}, errors.New("put back"), false, started)
	if len(told) != 1 || told[0] != "20261209T010000000000000-update-homepage" {
		t.Errorf("its start wasn't told: %v", told)
	}
	var rf refusal
	if errors.As(err, &rf) {
		t.Errorf("a journaled update read as refused: %v", err)
	}
	// Told already: nothing more. Never journaled: the page's fixed words.
	told = nil
	journaled(page, engine.Op{ID: "x"}, errors.New("put back"), true, started)
	if err := journaled(page, engine.Op{}, errors.New("not on the list"), false, started); len(told) != 0 || !errors.As(err, &rf) {
		t.Errorf("told %v, refusal %v", told, err)
	}
}

func TestJournalReadFailuresStayOnServer(t *testing.T) {
	c, e, srv, uid := setupAs(t, nil)
	srv.Gate.Probe = func(context.Context) error { return nil }
	const id = "20261207T010203456789123-update-homepage"
	dir := filepath.Join(e.StateDir, "journal", id, "op.json")
	// A directory instead of the file produces a diagnostic containing
	// the full path. Only the operator should receive it.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path string
		req          any
		code         int
	}{
		{"GET", "/v1/ops/" + id, nil, 500},
		{"GET", "/v1/drafts", nil, 500},
		{"POST", "/v1/remove", Request{App: "bazarr", User: "page-tester"}, 400},
		{"GET", "/v1/activity", nil, 500},
		{"POST", "/v1/updates/check", CheckRequest{User: "page-tester"}, 409},
		{"POST", "/v1/updates/apply", ApplyRequest{Name: "homepage", User: "page-tester"}, 400},
		{"POST", "/v1/update-all", UpdateAllRequest{Entries: []engine.RunEntry{{Name: "homepage"}}, User: "page-tester"}, 400},
	} {
		for _, peer := range []int64{0, pageUID} {
			uid.Store(peer)
			err := c.Do(t.Context(), tc.method, tc.path, tc.req, nil)
			var ae *Error
			if !errors.As(err, &ae) || ae.Status != tc.code || strings.Contains(ae.Message, e.StateDir) != (peer == 0) {
				t.Errorf("%s peer %d: %v", tc.path, peer, err)
			}
		}
	}
}
