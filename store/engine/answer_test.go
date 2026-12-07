package engine

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// The server's engine gives a started app ten minutes to answer (step
// 1.8a: FreshRSS's first start took four, on a busy disk).
func TestAStartedAppGetsTenMinutes(t *testing.T) {
	if got := New("", "", nil, nil).HealthTimeout; got != 10*time.Minute {
		t.Errorf("HealthTimeout %s", got)
	}
}

// failingDraftInstall installs FreshRSS's draft with a front page that never
// answers and a wait far longer than any test should take, so only the
// early stop can end it soon. It returns the op, how long it took, and the
// error.
func failingDraftInstall(t *testing.T, w *world) (Op, time.Duration, error) {
	t.Helper()
	sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	w.probe.healthErr = errors.New("connection reset by peer")
	w.e.HealthTimeout = time.Minute
	start := time.Now()
	op, _, err := w.installDraft(sd.ID, catalog.Choices{})
	return op, time.Since(start), err
}

// A container that has stopped won't answer however long the wait: the
// install is put back at once, saying so, not after the whole wait.
func TestAStoppedContainerEndsTheWait(t *testing.T) {
	w := newWorld(t)
	w.run.state = func(n int) (string, error) {
		if n == 1 {
			return "0 running 0\n", nil // after the first check that fails
		}
		return "0 exited 1\n", nil
	}
	op, took, err := failingDraftInstall(t, w)
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("install: %v %+v", err, op)
	}
	if !strings.Contains(err.Error(), "freshrss didn't answer its health check: its container stopped (exit code 1) before it answered; its last answer: connection reset by peer") {
		t.Errorf("error: %v", err)
	}
	if took > 10*time.Second || w.probe.healthCalls != 2 {
		t.Errorf("let go after %s and %d health checks", took, w.probe.healthCalls)
	}
	// A dead one too.
	w = newWorld(t)
	w.run.state = func(int) (string, error) { return "0 dead 137\n", nil }
	if _, took, err := failingDraftInstall(t, w); err == nil || !strings.Contains(err.Error(), "stopped (exit code 137)") || took > 10*time.Second {
		t.Errorf("dead: %v after %s", err, took)
	}
}

// One that keeps restarting is let go after three restarts since the wait
// began; restarts from before it don't count. The exit code it gives is the
// last one a read caught while the container was down: Docker sets it to 0
// again at every start, so a read that finds it running again says 0.
func TestACrashLoopEndsTheWait(t *testing.T) {
	for _, base := range []int{0, 5} {
		w := newWorld(t)
		// The wait reads it after each failed check: the first read sets the
		// count to start from.
		states := []string{"running 0", "restarting 2", "running 0", "running 0"}
		w.run.state = func(n int) (string, error) {
			return strconv.Itoa(base+n-1) + " " + states[min(n, len(states))-1] + "\n", nil
		}
		op, took, err := failingDraftInstall(t, w)
		if err == nil || op.State != "rolled_back" {
			t.Fatalf("base %d: %v %+v", base, err, op)
		}
		if !strings.Contains(err.Error(), "its container restarted 3 times without answering (last exit code 2), so it stops as it starts; its last answer: connection reset by peer") || took > 10*time.Second {
			t.Errorf("base %d: %v after %s", base, err, took)
		}
		if w.probe.healthCalls != 4 {
			t.Errorf("base %d: %d health checks", base, w.probe.healthCalls)
		}
	}
	// No read caught it down: no exit code is given.
	w := newWorld(t)
	w.run.state = func(n int) (string, error) { return strconv.Itoa(n-1) + " running 0\n", nil }
	if _, _, err := failingDraftInstall(t, w); err == nil || !strings.Contains(err.Error(), "restarted 3 times without answering, so it stops as it starts") {
		t.Errorf("never caught down: %v", err)
	}
}

// When the first read fails, restarts are counted from the first read that
// answers, so a container compose didn't recreate isn't judged by restarts
// from before the wait.
func TestRestartsCountFromTheFirstReadThatAnswers(t *testing.T) {
	w := newWorld(t)
	w.run.state = func(n int) (string, error) {
		if n == 1 {
			return "Cannot connect to the Docker daemon\n", errors.New("exit 1")
		}
		return strconv.Itoa(5+n-2) + " running 0\n", nil // 5, 6, 7, 8
	}
	op, took, err := failingDraftInstall(t, w)
	if err == nil || op.State != "rolled_back" || !strings.Contains(err.Error(), "restarted 3 times") || took > 10*time.Second {
		t.Fatalf("%v %+v after %s", err, op, took)
	}
	if w.probe.healthCalls != 5 {
		t.Errorf("%d health checks, not 5 (the read that failed, the one that set the count, then three restarts)", w.probe.healthCalls)
	}
}

// A stop (SIGTERM, closing Stopping) ends any wait at once, so the op puts
// itself back rather than holding the stop for up to ten minutes; the
// address's wait says so without a length it didn't wait.
func TestAStopEndsTheWaits(t *testing.T) {
	w := newWorld(t)
	stopping := make(chan struct{})
	w.e.Stopping = stopping
	w.probe.onHealth = func(n int) error {
		if n == 2 {
			close(stopping)
		}
		return errors.New("connection refused")
	}
	sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	w.e.HealthTimeout = time.Minute
	start := time.Now()
	op, _, err := w.installDraft(sd.ID, catalog.Choices{})
	if err == nil || op.State != "rolled_back" || time.Since(start) > 10*time.Second {
		t.Fatalf("%v %+v after %s", err, op, time.Since(start))
	}
	if !strings.Contains(err.Error(), "freshrss didn't answer its health check: the Store engine is stopping, so it stopped waiting (the last check: connection refused)") {
		t.Errorf("error: %v", err)
	}

	w = newWorld(t)
	stopping = make(chan struct{})
	w.e.Stopping = stopping
	w.probe.onAddress = func() { close(stopping); w.probe.onAddress = nil }
	w.probe.addrErr = errors.New("answered 502")
	sd, err = w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	w.e.AddressTimeout = time.Minute
	op, _, err = w.installDraft(sd.ID, catalog.Choices{})
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("address: %v %+v", err, op)
	}
	if !strings.Contains(err.Error(), "https://freshrss.example.org: the Store engine is stopping, so it stopped waiting (the last check: answered 502)") {
		t.Errorf("address: %v", err)
	}
}

// The tile key's restart is waited for the same way: a container that has
// stopped ends the wait at once, and the op is put back.
func TestATileKeysRestartThatStopsEndsTheWait(t *testing.T) {
	w := newWorld(t)
	w.installedSpeedtest()
	before := w.snapshot()
	w.probe.healthErr = errors.New("connection refused")
	w.run.state = func(int) (string, error) { return "0 exited 1\n", nil }
	w.e.HealthTimeout = time.Minute
	start := time.Now()
	op, err := w.e.SaveTileKey(t.Context(), "speedtest-tracker", fakeTileKey, Root, nil)
	if err == nil || op.State != "rolled_back" || time.Since(start) > 10*time.Second {
		t.Fatalf("%v %+v after %s", err, op, time.Since(start))
	}
	if !strings.Contains(err.Error(), "didn't answer after the restart: its container stopped (exit code 1) before it answered") {
		t.Errorf("error: %v", err)
	}
	if got := w.snapshot(); got != before {
		t.Errorf("not put back:\n%s\nwant:\n%s", got, before)
	}
	found := false
	for _, l := range w.logs {
		found = found || strings.HasPrefix(l, "→ waiting for Speedtest Tracker to answer on 127.0.0.1:")
	}
	if !found {
		t.Errorf("the tile key's wait isn't in the log:\n%s", strings.Join(w.logs, "\n"))
	}
}

// A restart or two is waited out (an image may restart itself once after
// writing its settings), and so is a container still being created or
// restarting.
func TestARestartOrTwoIsWaitedOut(t *testing.T) {
	w := newWorld(t)
	sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	states := []string{"0 created 0", "0 created 0", "1 restarting 1", "2 running 1", "2 running 1"}
	w.run.state = func(n int) (string, error) { return states[min(n, len(states))-1] + "\n", nil }
	w.probe.onHealth = func(n int) error {
		if n < 5 {
			return errors.New("connection reset by peer")
		}
		return nil
	}
	w.e.HealthTimeout = time.Minute
	op, _, err := w.installDraft(sd.ID, catalog.Choices{})
	if err != nil || op.State != "done" {
		t.Fatalf("install: %v %+v", err, op)
	}
}

// When Docker can't say how the container is (it doesn't answer, or
// answers something else), the wait goes on until it runs out, as before,
// and says how long it waited and what the last check said.
func TestAContainerThatCantBeReadIsWaitedFor(t *testing.T) {
	for name, state := range map[string]func(int) (string, error){
		"docker fails":   func(int) (string, error) { return "Error: No such container: freshrss\n", errors.New("exit 1") },
		"no answer":      nil,
		"something else": func(int) (string, error) { return "running\n", nil },
		"not a number":   func(int) (string, error) { return "x exited 1\n", nil },
	} {
		w := newWorld(t)
		w.run.state = state
		sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
		must(t, err)
		w.probe.healthErr = errors.New("connection reset by peer")
		w.e.HealthTimeout = 100 * time.Millisecond
		op, _, err := w.installDraft(sd.ID, catalog.Choices{})
		if err == nil || op.State != "rolled_back" {
			t.Fatalf("%s: %v %+v", name, err, op)
		}
		if !strings.Contains(err.Error(), "freshrss didn't answer its health check: no answer in 100ms; the last: connection reset by peer") || w.probe.healthCalls < 2 {
			t.Errorf("%s: %v after %d checks", name, err, w.probe.healthCalls)
		}
	}
}

// An app that answers at once is never asked about its container, and the
// op's log says the wait can be long.
func TestTheWaitSaysAFirstStartCanBeSlow(t *testing.T) {
	w := newWorld(t)
	sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	w.e.HealthTimeout = 10 * time.Minute
	op, _, err := w.installDraft(sd.ID, catalog.Choices{})
	if err != nil || op.State != "done" {
		t.Fatalf("install: %v %+v", err, op)
	}
	if w.run.stateCalls != 0 {
		t.Errorf("the container was read %d times", w.run.stateCalls)
	}
	want := "→ waiting for freshrss to answer on 127.0.0.1:9100/ (a first start can take several minutes; the Store waits up to 10 minutes)"
	found := false
	for _, l := range w.logs {
		found = found || l == want
	}
	if !found {
		t.Errorf("no %q in the log:\n%s", want, strings.Join(w.logs, "\n"))
	}
}

func TestWaitWords(t *testing.T) {
	for d, want := range map[time.Duration]string{
		10 * time.Minute:       "10 minutes",
		time.Minute:            "1 minute",
		90 * time.Second:       "1m30s",
		100 * time.Millisecond: "100ms",
		0:                      "0s",
	} {
		if got := waitWords(d); got != want {
			t.Errorf("%s: %q", d, got)
		}
	}
}

// Every wait for an app's health check goes through waitAnswers, so each
// gets the early stop: the install's first start, the start again without
// the first admin's password, and the restarts for a tile's key.
func TestEveryHealthWaitCanStopEarly(t *testing.T) {
	files, err := filepath.Glob("*.go")
	must(t, err)
	direct := regexp.MustCompile(`e\.wait\([^,]*,\s*e\.HealthTimeout|e\.health\(`)
	uses := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		must(t, err)
		src := string(b)
		if f != "answer.go" && direct.MatchString(src) {
			t.Errorf("%s waits on HealthTimeout, or calls health, without waitAnswers", f)
		}
		if f != "answer.go" {
			uses += strings.Count(src, "e.waitAnswers(ctx, a)")
		}
	}
	if uses != 4 {
		t.Errorf("waitAnswers used %d times, not 4 (install, firstOver, tileOn, SaveTileKey)", uses)
	}
	// An update's waits (its own and its put-back's) go through waitFor too.
	b, err := os.ReadFile("update.go")
	must(t, err)
	if n := strings.Count(string(b), "e.waitFor(ctx, svc, probe)"); n != 1 {
		t.Errorf("waitEntry waits through waitFor %d times, not once", n)
	}
}

// A stop during the tile key's wait puts the install back, rather than
// finishing it without its tile (Bazarr's key is read only at install).
func TestAStopDuringTheTileKeysWaitPutsTheInstallBack(t *testing.T) {
	w := newWorld(t)
	w.run.onUp = nil // Bazarr hasn't written its key
	stopping := make(chan struct{})
	w.e.Stopping = stopping
	w.probe.onAddress = func() { close(stopping); w.probe.onAddress = nil }
	w.e.KeyTimeout = time.Minute
	start := time.Now()
	op, err := w.install()
	if err == nil || op.State != "rolled_back" || len(op.Warnings) != 0 || time.Since(start) > 10*time.Second {
		t.Fatalf("%v %+v after %s", err, op, time.Since(start))
	}
	if !strings.Contains(err.Error(), "Bazarr's tile key: the Store engine is stopping, so it stopped waiting") {
		t.Errorf("error: %v", err)
	}
}

// A stop during a saved tile key's first check says so, not that the key
// didn't open the API.
func TestAStopDuringATileKeysCheckSaysSo(t *testing.T) {
	w := newWorld(t)
	w.installedSpeedtest()
	stopping := make(chan struct{})
	w.e.Stopping = stopping
	w.probe.onKey = func(int, string) error {
		close(stopping)
		w.probe.onKey = func(int, string) error { return errors.New("connection refused") }
		return errors.New("connection refused")
	}
	w.e.KeyTimeout = time.Minute
	op, err := w.e.SaveTileKey(t.Context(), "speedtest-tracker", fakeTileKey, Root, nil)
	if err == nil || op.State != "rolled_back" || !strings.Contains(err.Error(), "checking the key on Speedtest Tracker's API: the Store engine is stopping") || strings.Contains(err.Error(), "didn't open") {
		t.Fatalf("%v %+v", err, op)
	}
}

// A stop cuts the image's pull short (its context is cancelled), and the
// op says so.
func TestAStopCutsThePullShort(t *testing.T) {
	w := newWorld(t)
	stopping := make(chan struct{})
	w.e.Stopping = stopping
	w.run.pulling = make(chan struct{})
	go func() { <-w.run.pulling; close(stopping) }()
	start := time.Now()
	op, err := w.install()
	if err == nil || op.State != "rolled_back" || !strings.Contains(err.Error(), "pulling lscr.io/linuxserver/bazarr:latest: cut short, since the Store engine is stopping") || time.Since(start) > 5*time.Second {
		t.Fatalf("%v %+v after %s", err, op, time.Since(start))
	}
	if c, cancel := (&Engine{}).untilStopping(t.Context()); c.Err() != nil {
		t.Error("cancelled without a stop")
	} else {
		cancel()
	}
}

// A stop during a reinstall's check of the tile key kept from before puts
// the install back: not a warning that the key didn't open the API, and
// not an install finished without its tile.
func TestAStopDuringAKeptKeysCheckPutsTheInstallBack(t *testing.T) {
	w := newWorld(t)
	w.installedSpeedtest()
	if _, err := w.e.SaveTileKey(t.Context(), "speedtest-tracker", fakeTileKey, Root, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := w.e.Remove(t.Context(), "speedtest-tracker", Root, nil); err != nil {
		t.Fatal(err)
	}
	stopping := make(chan struct{})
	w.e.Stopping = stopping
	w.probe.onKey = func(int, string) error {
		close(stopping)
		w.probe.onKey = func(int, string) error { return errors.New("connection refused") }
		return errors.New("connection refused")
	}
	w.e.KeyTimeout = time.Minute
	r := w.speedtestReview()
	op, err := w.e.InstallWithPassword(t.Context(), "speedtest-tracker", speedtestDefaults(), r.Hash, "", Root, nil)
	if err == nil || op.State != "rolled_back" || len(op.Warnings) != 0 || !strings.Contains(err.Error(), "Speedtest Tracker's tile key: the Store engine is stopping") {
		t.Fatalf("%v %+v", err, op)
	}
}

// Once the engine is stopping, no new op starts.
func TestNoOpStartsOnceStopping(t *testing.T) {
	w := newWorld(t)
	r := w.review()
	stopping := make(chan struct{})
	close(stopping)
	w.e.Stopping = stopping
	if _, err := w.e.Install(t.Context(), "bazarr", defaults(), r.Hash, Root, nil); err == nil || !strings.Contains(err.Error(), "the Store engine is stopping; try again") {
		t.Fatalf("install while stopping: %v", err)
	}
	if w.exists(w.path("apps/bazarr")) {
		t.Error("it began anyway")
	}
	// A stop during the install's own review: no op is journaled.
	for _, draft := range []bool{false, true} {
		w := newWorld(t)
		stopping := make(chan struct{})
		w.e.Stopping = stopping
		var id string
		if draft {
			sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
			must(t, err)
			id = sd.ID
		}
		r := w.review()
		var rd Review
		if draft {
			var err error
			rd, err = w.e.ReviewDraft(t.Context(), id, catalog.Choices{}, nil)
			must(t, err)
		}
		w.run.onRun = func(cmd string) error {
			if strings.Contains(cmd, "caddy validate") {
				select {
				case <-stopping:
				default:
					close(stopping)
				}
			}
			return nil
		}
		var err error
		if draft {
			_, err = w.e.InstallDraft(t.Context(), id, catalog.Choices{}, nil, rd.Hash, ronnie, nil)
		} else {
			_, err = w.e.Install(t.Context(), "bazarr", defaults(), r.Hash, Root, nil)
		}
		if !errors.Is(err, errNotNow) {
			t.Errorf("draft %v: a stop during the review: %v", draft, err)
		}
		if ops, _ := w.e.ops(); len(ops) != 0 {
			t.Errorf("draft %v: %d ops journaled", draft, len(ops))
		}
	}
}

// A warning Docker prints before the answer doesn't hide the answer.
func TestTheContainersStateIsItsLastLine(t *testing.T) {
	w := newWorld(t)
	w.run.state = func(int) (string, error) {
		return "WARNING: something Docker wants said\n3 restarting 1\n", nil
	}
	r, st, code, ok := w.e.containerState(t.Context(), "freshrss")
	if !ok || r != 3 || st != "restarting" || code != 1 {
		t.Errorf("%d %q %d %v", r, st, code, ok)
	}
}
