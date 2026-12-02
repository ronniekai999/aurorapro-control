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
			return "0 running 0\n", nil // as the wait begins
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
	if took > 10*time.Second || w.probe.healthCalls != 1 {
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
// began; restarts from before it don't count.
func TestACrashLoopEndsTheWait(t *testing.T) {
	for _, base := range []int{0, 5} {
		w := newWorld(t)
		w.run.state = func(n int) (string, error) {
			// The wait reads it first (n 1), then after each failed check:
			// restarting, then running again, one restart a check.
			status := "running"
			if n%2 == 0 {
				status = "restarting"
			}
			return strings.Join([]string{strconv.Itoa(base + n - 1), status, "2"}, " ") + "\n", nil
		}
		op, took, err := failingDraftInstall(t, w)
		if err == nil || op.State != "rolled_back" {
			t.Fatalf("base %d: %v %+v", base, err, op)
		}
		if !strings.Contains(err.Error(), "its container restarted 3 times without answering (last exit code 2), so it stops as it starts") || took > 10*time.Second {
			t.Errorf("base %d: %v after %s", base, err, took)
		}
		if w.probe.healthCalls != 3 {
			t.Errorf("base %d: %d health checks", base, w.probe.healthCalls)
		}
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

// An app that answers at once is never asked about its container but as
// the wait begins, and the op's log says the wait can be long.
func TestTheWaitSaysAFirstStartCanBeSlow(t *testing.T) {
	w := newWorld(t)
	sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	w.e.HealthTimeout = 10 * time.Minute
	op, _, err := w.installDraft(sd.ID, catalog.Choices{})
	if err != nil || op.State != "done" {
		t.Fatalf("install: %v %+v", err, op)
	}
	if w.run.stateCalls != 1 {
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
	direct := regexp.MustCompile(`e\.wait\([^,]*,\s*e\.HealthTimeout`)
	uses := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		must(t, err)
		src := string(b)
		if f != "answer.go" && direct.MatchString(src) {
			t.Errorf("%s waits on HealthTimeout without waitAnswers", f)
		}
		if f != "answer.go" {
			uses += strings.Count(src, "e.waitAnswers(ctx, a)")
		}
	}
	if uses != 4 {
		t.Errorf("waitAnswers used %d times, not 4 (install, firstOver, tileOn, SaveTileKey)", uses)
	}
}
