package engine

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Container updates 1.4: Update all, against the fake Docker.

// runFixture is plumbingFixture with an update found for each of names,
// each candidate an image of its own.
func runFixture(t *testing.T, names ...string) (*Engine, *updDocker, *updProbe) {
	t.Helper()
	e, d, p, _ := plumbingFixture(t, names[0])
	reg := e.Reg.(*updRegistry)
	for i, n := range names[1:] {
		reg.mu.Lock()
		reg.digests["example.com/"+n+":latest"] = dg("b")
		reg.mu.Unlock()
		d.mu.Lock()
		d.pulls["example.com/"+n+"@"+dg("b")] = iid(string("fdc"[i]))
		d.mu.Unlock()
	}
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if s := stateOf(t, e, n); s.State != StateUpdate {
			t.Fatalf("%s: %+v", n, s)
		}
	}
	return e, d, p
}

// runList is the list a caller shows: each entry's running image and
// candidate as the list has them now.
func runList(t *testing.T, e *Engine, names ...string) []RunEntry {
	t.Helper()
	var out []RunEntry
	for _, n := range names {
		s := stateOf(t, e, n)
		out = append(out, RunEntry{Name: n, Running: s.Running, Candidate: s.Candidate})
	}
	return out
}

func outcomes(r Run) string {
	var b []string
	for _, o := range r.Entries {
		s := o.Entry + ":" + o.Outcome
		if o.Op != "" {
			s += "+op"
		}
		b = append(b, s)
	}
	return strings.Join(b, " ")
}

// An all-good run updates each entry in Update all's order (Store apps,
// media, monitoring, then Caddy, Tinyauth, wg-easy), one op each, every op
// marked as the run's, and the run is kept in updates.json.
func TestUpdateAllUpdatesEachEntryInOrder(t *testing.T) {
	e, d, _ := runFixture(t, "homepage", "beszel-agent", "wg-easy")
	var started string
	var ops []string
	r, err := e.UpdateAll(context.Background(), runList(t, e, "wg-easy", "beszel-agent", "homepage"), Root, RunHooks{
		Started:   func(id string) { started = id },
		OpStarted: func(id string) { ops = append(ops, id) },
	})
	if err != nil || r.State != "done" {
		t.Fatalf("update all: %v (%+v)", err, r)
	}
	if got := outcomes(r); got != "homepage:done+op beszel-agent:done+op wg-easy:done+op" {
		t.Errorf("outcomes: %s", got)
	}
	if !strings.HasSuffix(r.ID, "-update_all") || started != r.ID || r.Kind != "update_all" || r.Ended.IsZero() {
		t.Errorf("the run: %+v (started %q)", r, started)
	}
	if len(ops) != 3 {
		t.Fatalf("ops: %v", ops)
	}
	for i, n := range []string{"homepage", "beszel-agent", "wg-easy"} {
		op, ok, _ := e.OpByID(ops[i])
		if !ok || op.App != n || op.Run != r.ID || op.State != "done" {
			t.Errorf("op %d: %+v", i, op)
		}
		if s := stateOf(t, e, n); s.State != StateCurrent {
			t.Errorf("%s after it: %+v", n, s)
		}
	}
	if c := d.container("beszel-agent"); c.id != iid("f") {
		t.Errorf("beszel-agent runs %s", c.id)
	}
	kept, ok, err := e.RunByID(r.ID)
	if err != nil || !ok || outcomes(kept) != outcomes(r) || kept.State != "done" {
		t.Errorf("the record: %v %+v", err, kept)
	}
}

// The first update that fails is put back and the run stops there: the
// entries before it stay updated, the rest aren't reached.
func TestUpdateAllStopsAtTheFirstFailure(t *testing.T) {
	e, d, _ := runFixture(t, "homepage", "beszel-agent", "wg-easy")
	d.onUp = func([]string) {
		if c := d.containers["beszel-agent"]; c.id == iid("f") {
			c.running = false // the new beszel-agent exits at once
			d.containers["beszel-agent"] = c
		}
	}
	r, err := e.UpdateAll(context.Background(), runList(t, e, "homepage", "beszel-agent", "wg-easy"), Root, RunHooks{})
	if err != nil || r.State != "stopped" {
		t.Fatalf("update all: %v (%+v)", err, r)
	}
	if got := outcomes(r); got != "homepage:done+op beszel-agent:put back+op wg-easy:not reached" {
		t.Errorf("outcomes: %s", got)
	}
	if s := stateOf(t, e, "homepage"); s.State != StateCurrent {
		t.Errorf("homepage: %+v", s)
	}
	if s := stateOf(t, e, "wg-easy"); s.State != StateUpdate {
		t.Errorf("wg-easy: %+v", s)
	}
	if c := d.container("wg-easy"); c.id == iid("d") {
		t.Error("wg-easy was updated")
	}
}

// Skips: an entry whose images changed since the list was shown, one that
// failed last time (its own Update tries it again), one off the list, and
// one refused before anything changed (rule 4.1's probe): each is skipped
// with fixed words, and the run goes on.
func TestUpdateAllSkipsWhatItShouldntUpdateAndGoesOn(t *testing.T) {
	e, d, p := runFixture(t, "homepage", "beszel-agent", "diun", "wg-easy")
	u, err := e.readUpdates()
	must(t, err)
	for i := range u.Entries {
		if u.Entries[i].Name == "diun" {
			s := &u.Entries[i]
			s.State, s.Failed = StateFailed, s.candidateKey()
		}
	}
	list := runList(t, e, "homepage", "beszel-agent", "diun", "wg-easy")
	must(t, e.writeUpdates(u))
	list[0].Running = iid("9")                  // homepage: not what the list says now
	list = append(list, RunEntry{Name: "lumi"}) // not on the list
	p.answer = func(addr, path string) error {
		if addr == "front 127.0.0.1:51821" || strings.HasSuffix(addr, ":51821") {
			return errors.New("connection refused")
		}
		return nil
	}
	_ = d
	r, err := e.UpdateAll(context.Background(), list, Root, RunHooks{})
	if err != nil || r.State != "done" {
		t.Fatalf("update all: %v (%+v)", err, r)
	}
	if got := outcomes(r); got != "homepage:skipped beszel-agent:done+op diun:skipped wg-easy:skipped lumi:skipped" {
		t.Errorf("outcomes: %s", got)
	}
	for _, o := range r.Entries {
		if o.Outcome == OutcomeSkipped && o.Reason == "" {
			t.Errorf("%s was skipped with no reason", o.Entry)
		}
	}
	reasons := map[string]string{}
	for _, o := range r.Entries {
		reasons[o.Entry] = o.Reason
	}
	for entry, want := range map[string]string{"homepage": "changed since", "diun": "failed last time", "wg-easy": "isn't answering now", "lumi": "isn't on the Store's update list"} {
		if !strings.Contains(reasons[entry], want) {
			t.Errorf("%s's reason: %q", entry, reasons[entry])
		}
	}
	if n := len(updateOps(t, e)); n != 1 {
		t.Errorf("%d ops journaled, want 1", n)
	}
}

// While a run holds the engine's lock, Check now and every other write
// answer busy, and the nightly check is skipped and says so (the list's note,
// once the run ends).
func TestARunHoldsTheLockAndTheNightlyCheckIsSkipped(t *testing.T) {
	e, d, _ := runFixture(t, "homepage", "beszel-agent")
	var during atomic.Bool
	d.onUp = func([]string) {
		if during.Swap(true) {
			return
		}
		d.mu.Unlock() // the fake calls this with its lock held
		defer d.mu.Lock()
		if _, _, err := e.CheckNow(); !errors.Is(err, ErrBusy) {
			t.Errorf("check now during the run: %v", err)
		}
		if _, err := e.ApplySettings(context.Background(), "homepage", Root, nil); !errors.Is(err, ErrBusy) {
			t.Errorf("apply-settings during the run: %v", err)
		}
		if err := e.NightlyCheck(context.Background()); err == nil || !strings.Contains(err.Error(), "Update all") {
			t.Errorf("the nightly check during the run: %v", err)
		}
	}
	r, err := e.UpdateAll(context.Background(), runList(t, e, "homepage", "beszel-agent"), Root, RunHooks{})
	if err != nil || r.State != "done" || !during.Load() {
		t.Fatalf("update all: %v (%+v)", err, r)
	}
	u, err := e.UpdateList()
	must(t, err)
	if !strings.Contains(u.Note, "skipped") || !strings.Contains(u.Note, "Update all") {
		t.Errorf("the list's note: %q", u.Note)
	}
	// A check keeps the runs.
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := e.RunByID(r.ID); !ok {
		t.Error("a check dropped the run's record")
	}
}

// An engine stop ends the run stopped: the entries after it aren't reached
// (never skipped).
func TestAnEngineStopEndsTheRunStopped(t *testing.T) {
	e, _, _ := runFixture(t, "homepage", "beszel-agent", "wg-easy")
	stop := make(chan struct{})
	e.Stopping = stop
	r, err := e.UpdateAll(context.Background(), runList(t, e, "homepage", "beszel-agent", "wg-easy"), Root, RunHooks{
		OpEnded: func(string) {
			select {
			case <-stop:
			default:
				close(stop) // once the first update has ended
			}
		},
	})
	if err != nil || r.State != "stopped" {
		t.Fatalf("update all: %v (%+v)", err, r)
	}
	if got := outcomes(r); got != "homepage:done+op beszel-agent:not reached wg-easy:not reached" {
		t.Errorf("outcomes: %s", got)
	}
}

// After a crash mid-run, the next start recovers the open op (put back) and
// marks the run stopped, the entry before it still updated.
func TestACrashMidRunIsRecoveredAndTheRunStopped(t *testing.T) {
	e, _, _ := runFixture(t, "homepage", "beszel-agent", "wg-easy")
	n := 0
	e.crash = func(step string) bool {
		if step == "phase "+phaseProbing {
			n++
		}
		return n == 2 // beszel-agent's
	}
	r, err := e.UpdateAll(context.Background(), runList(t, e, "homepage", "beszel-agent", "wg-easy"), Root, RunHooks{})
	if !errors.Is(err, errCrash) {
		t.Fatalf("update all: %v (%+v)", err, r)
	}
	e.crash = nil
	if kept, _, _ := e.RunByID(r.ID); kept.State != "running" {
		t.Fatalf("before the start: %+v", kept)
	}
	if errs := e.RecoverAtStart(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	kept, ok, err := e.RunByID(r.ID)
	if err != nil || !ok || kept.State != "stopped" || kept.Ended.IsZero() {
		t.Fatalf("after the start: %v %+v", err, kept)
	}
	if got := outcomes(kept); got != "homepage:done+op beszel-agent:put back+op wg-easy:not reached" {
		t.Errorf("outcomes: %s", got)
	}
}

// A run is refused before anything starts with nothing on its list, while an
// op wasn't finished or put back, or while the engine is busy.
func TestUpdateAllRefusesBeforeItStarts(t *testing.T) {
	e, _, _ := runFixture(t, "homepage")
	if _, err := e.UpdateAll(context.Background(), nil, Root, RunHooks{}); err == nil {
		t.Error("an empty list was taken")
	}
	e.mu.Lock()
	_, err := e.UpdateAll(context.Background(), runList(t, e, "homepage"), Root, RunHooks{})
	e.mu.Unlock()
	if !errors.Is(err, ErrBusy) {
		t.Errorf("while busy: %v", err)
	}
	u, err := e.readUpdates()
	must(t, err)
	if len(u.Runs) != 0 {
		t.Errorf("a refused run was recorded: %+v", u.Runs)
	}
}

// A run's record is kept seven days after it ended, as its ops' copies are.
func TestARunsRecordIsKeptAWeek(t *testing.T) {
	e, _, _ := runFixture(t, "homepage")
	r, err := e.UpdateAll(context.Background(), runList(t, e, "homepage"), Root, RunHooks{})
	must(t, err)
	now := e.Now
	e.Now = func() time.Time { return now().Add(updateKeep + time.Hour) }
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := e.RunByID(r.ID); ok {
		t.Error("a run that ended over a week ago is still kept")
	}
}

// A stop that comes during an entry's checks before anything changed leaves
// it not reached, never skipped (ready()'s refusal while stopping isn't a
// skip).
func TestAStopDuringAnEntrysChecksLeavesItNotReached(t *testing.T) {
	e, d, p := runFixture(t, "homepage", "beszel-agent")
	d.mu.Lock()
	d.ports["homepage"] = `{"3000/tcp":[{"HostIp":"127.0.0.1","HostPort":"3000"}]}`
	d.mu.Unlock()
	stop := make(chan struct{})
	e.Stopping = stop
	var once atomic.Bool
	p.answer = func(addr, path string) error {
		if addr == "127.0.0.1:3000" && path == "/api/healthcheck" && !once.Swap(true) {
			close(stop) // homepage's one try, rule 4.1
		}
		return nil
	}
	r, err := e.UpdateAll(context.Background(), runList(t, e, "homepage", "beszel-agent"), Root, RunHooks{})
	if err != nil || r.State != "stopped" {
		t.Fatalf("update all: %v (%+v)", err, r)
	}
	if got := outcomes(r); got != "homepage:not reached beszel-agent:not reached" {
		t.Errorf("outcomes: %s", got)
	}
	if !once.Load() {
		t.Error("homepage's one try wasn't asked: the stop came from elsewhere")
	}
}
