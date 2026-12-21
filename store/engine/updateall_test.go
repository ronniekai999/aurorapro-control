package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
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
	firstUpdateByRoot(t, e, d, "wg-easy")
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
	firstUpdateByRoot(t, e, d, "wg-easy") // let the run reach its probe
	before := len(updateOps(t, e))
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
	if n := len(updateOps(t, e)) - before; n != 1 {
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

// An update whose end the journal couldn't record stops the run: the next
// entry is never started with the journal broken (a lone Update would be
// refused), and recover then records that ending rather than putting a
// finished update back (PR #55's review).
func TestAnUpdateWhoseEndCantBeRecordedStopsTheRun(t *testing.T) {
	e, _, _ := runFixture(t, "homepage", "beszel-agent", "wg-easy")
	e.failSave = func(op *Op) error {
		if op.App == "homepage" && op.State == "done" {
			return errors.New("no space left on device")
		}
		return nil
	}
	r, err := e.UpdateAll(context.Background(), runList(t, e, "homepage", "beszel-agent", "wg-easy"), Root, RunHooks{})
	if err != nil || r.State != "stopped" {
		t.Fatalf("update all: %v (%+v)", err, r)
	}
	if got := outcomes(r); got != "homepage:done+op beszel-agent:not reached wg-easy:not reached" {
		t.Errorf("outcomes: %s", got)
	}
	if !strings.Contains(r.Entries[0].Reason, "couldn't be recorded") {
		t.Errorf("homepage's reason: %q", r.Entries[0].Reason)
	}
	ops, err := e.ops()
	must(t, err)
	for _, op := range ops {
		if op.App != "homepage" {
			t.Errorf("%s was started with the journal broken", op.App)
		}
	}
	e.failSave = nil
	if errs := e.RecoverAtStart(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	if op, _, _ := e.OpByID(r.Entries[0].Op); op.State != "done" {
		t.Errorf("homepage's update after recover: %s", op.State)
	}
}

// An update whose save after its journal's start fails (journaled, its
// start never told) stops the run and is named in it, never read as skipped.
func TestAnUpdateWhoseRecordCantBeSavedStopsTheRun(t *testing.T) {
	e, _, _ := runFixture(t, "homepage", "beszel-agent")
	saves := 0
	e.failSave = func(op *Op) error {
		if op.App == "homepage" {
			if saves++; saves == 2 { // the first is newOp's
				return errors.New("no space left on device")
			}
		}
		return nil
	}
	r, err := e.UpdateAll(context.Background(), runList(t, e, "homepage", "beszel-agent"), Root, RunHooks{})
	if err != nil || r.State != "stopped" {
		t.Fatalf("update all: %v (%+v)", err, r)
	}
	if r.Entries[0].Op == "" || r.Entries[0].Outcome == OutcomeSkipped || r.Entries[1].Outcome != OutcomeNotReached {
		t.Errorf("outcomes: %+v", r.Entries)
	}
}

// Each op is held (OpStarted) before the run writes its record: Activity
// reads the journal, and an op between its journal save and its hold reads
// as interrupted (PR #55's review).
func TestARunHoldsEachOpBeforeItWritesItsRecord(t *testing.T) {
	e, _, _ := runFixture(t, "homepage")
	held := 0
	_, err := e.UpdateAll(context.Background(), runList(t, e, "homepage"), Root, RunHooks{
		OpStarted: func(id string) {
			held++
			u, err := e.readUpdates()
			must(t, err)
			for _, r := range u.Runs {
				for _, o := range r.Entries {
					if o.Op == id {
						t.Error("the run's record named the op before it was held")
					}
				}
			}
		},
	})
	if err != nil || held != 1 {
		t.Fatalf("%v, held %d", err, held)
	}
}

// An update ending rollback_failed stops the run as "not put back"; one the
// engine stopped during its put-back's probe is "left for recover".
func TestARunsOtherEndings(t *testing.T) {
	t.Run("not put back", func(t *testing.T) {
		e, d, p := runFixture(t, "homepage", "beszel-agent")
		d.mu.Lock()
		d.ports["homepage"] = `{"3000/tcp":[{"HostIp":"127.0.0.1","HostPort":"3000"}]}`
		d.mu.Unlock()
		failNew(p, d, "homepage")
		d.onUp = func([]string) { d.composeVersion = "5.9.0" } // the put-back's compose then refuses
		r, err := e.UpdateAll(context.Background(), runList(t, e, "homepage", "beszel-agent"), Root, RunHooks{})
		if err != nil || r.State != "stopped" {
			t.Fatalf("update all: %v (%+v)", err, r)
		}
		if got := outcomes(r); got != "homepage:not put back+op beszel-agent:not reached" {
			t.Errorf("outcomes: %s", got)
		}
	})
	t.Run("left for recover", func(t *testing.T) {
		e, d, p := runFixture(t, "homepage", "beszel-agent")
		d.mu.Lock()
		d.ports["homepage"] = `{"3000/tcp":[{"HostIp":"127.0.0.1","HostPort":"3000"}]}`
		d.mu.Unlock()
		stop := make(chan struct{})
		e.Stopping = stop
		var newSeen, once atomic.Bool
		p.answer = func(string, string) error {
			switch {
			case d.container("homepage").id == iid("e"):
				newSeen.Store(true)
				return errors.New("answered 500") // the new version
			case !newSeen.Load():
				return nil // rule 4.1's one try, of the old version
			}
			if !once.Swap(true) {
				close(stop) // the put-back's probe
			}
			return errors.New("not yet")
		}
		r, err := e.UpdateAll(context.Background(), runList(t, e, "homepage", "beszel-agent"), Root, RunHooks{})
		if err != nil || r.State != "stopped" {
			t.Fatalf("update all: %v (%+v)", err, r)
		}
		if got := outcomes(r); got != "homepage:left for recover+op beszel-agent:not reached" {
			t.Errorf("outcomes: %s", got)
		}
	})
}

// recover marks a run cut short stopped, each entry's outcome from its op.
func TestStopStaleRunsReadsEachOpsEnding(t *testing.T) {
	e, _, _ := runFixture(t, "homepage")
	const run = "20261208T031700000000000-update_all"
	states := map[string]string{"homepage": "done", "seerr": "rolled_back", "sonarr": "rollback_failed", "radarr": "abandoned", "plex": "running"}
	u, err := e.readUpdates()
	must(t, err)
	rec := Run{ID: run, Kind: runKind, State: RunRunning, Started: e.Now().UTC()}
	i := 0
	for _, app := range []string{"homepage", "seerr", "sonarr", "radarr", "plex", "emby"} {
		rec.Entries = append(rec.Entries, RunOutcome{Entry: app, Outcome: OutcomeNotReached})
		st, ok := states[app]
		if !ok {
			continue
		}
		i++
		op := &Op{ID: fmt.Sprintf("20261208T03170%d000000000-update-%s", i, app), Kind: "update", App: app, State: st, Run: run, Started: e.Now().UTC()}
		if st == "rollback_failed" {
			pendingUpdateRecord(t, e, op)
		}
		must(t, os.MkdirAll(e.opDir(op.ID), 0o700))
		must(t, e.save(op))
	}
	u.Runs = append(u.Runs, rec)
	must(t, e.writeUpdates(u))
	must(t, e.stopStaleRuns())
	got, _, _ := e.RunByID(run)
	if got.State != RunStopped || outcomes(got) != "homepage:done+op seerr:put back+op sonarr:not put back+op radarr:not put back+op plex:left for recover+op emby:not reached" {
		t.Errorf("%s: %s", got.State, outcomes(got))
	}
}

// A run whose end the list couldn't record still reads as it ended (its
// follower would otherwise wait for good), and recover records that end
// rather than marking it stopped (PR #55's review).
func TestARunWhoseEndCantBeRecordedStillReadsEnded(t *testing.T) {
	e, _, _ := runFixture(t, "homepage")
	path := filepath.Join(e.StateDir, updatesFile)
	var kept []byte
	r, err := e.UpdateAll(context.Background(), runList(t, e, "homepage"), Root, RunHooks{
		OpEnded: func(string) {
			// The list can't be written from here on (a folder in its place).
			b, err := os.ReadFile(path)
			must(t, err)
			kept = b
			must(t, os.Remove(path))
			must(t, os.MkdirAll(filepath.Join(path, "x"), 0o700))
		},
	})
	if err != nil || r.State != "done" {
		t.Fatalf("update all: %v (%+v)", err, r)
	}
	if got, ok, err := e.RunByID(r.ID); err != nil || !ok || got.State != "done" {
		t.Errorf("while the list can't be read: %v %v %+v", err, ok, got)
	}
	must(t, os.RemoveAll(path))
	must(t, os.WriteFile(path, kept, 0o600)) // as the run last recorded it: running
	if got, _, _ := e.RunByID(r.ID); got.State != "done" {
		t.Errorf("with the list as last recorded: %+v", got)
	}
	e.mu.Lock()
	err = e.stopStaleRuns()
	e.mu.Unlock()
	must(t, err)
	u, err := e.readUpdates()
	must(t, err)
	if len(u.Runs) != 1 || u.Runs[0].State != "done" || outcomes(u.Runs[0]) != "homepage:done+op" {
		t.Errorf("recover recorded %+v", u.Runs)
	}
}

// The run's note on a skipped nightly check joins a note the last check left.
func TestTheRunsNoteKeepsTheChecksNote(t *testing.T) {
	e, d, _ := runFixture(t, "homepage")
	u, err := e.readUpdates()
	must(t, err)
	u.Note = "The last check was short of space."
	must(t, e.writeUpdates(u))
	d.onUp = func([]string) {
		d.mu.Unlock()
		defer d.mu.Lock()
		_ = e.NightlyCheck(context.Background())
	}
	if _, err := e.UpdateAll(context.Background(), runList(t, e, "homepage"), Root, RunHooks{}); err != nil {
		t.Fatal(err)
	}
	u, err = e.readUpdates()
	must(t, err)
	if !strings.Contains(u.Note, "short of space") || !strings.Contains(u.Note, "was skipped") {
		t.Errorf("the note: %q", u.Note)
	}
}

// A nightly check that comes while a run is refused is skipped and noted
// by the refused run itself, never left for a later run to note.
func TestANightlyCheckSkippedDuringARefusedRunIsNoted(t *testing.T) {
	e, _, _ := runFixture(t, "homepage")
	// The run is refused at ready(): an op left unfinished.
	_, err := e.newOp("update", "seerr", catalog.Settings{}, Root)
	must(t, err)
	// A nightly check that came while the run held the lock.
	e.runActive.Store(true)
	if err := e.NightlyCheck(context.Background()); err == nil || !strings.Contains(err.Error(), "Update all") {
		t.Fatalf("the nightly check: %v", err)
	}
	e.runActive.Store(false)
	if _, err := e.UpdateAll(context.Background(), runList(t, e, "homepage"), Root, RunHooks{}); err == nil {
		t.Fatal("a run with an op unfinished started")
	}
	u, err := e.readUpdates()
	must(t, err)
	if !strings.Contains(u.Note, "was skipped") || e.nightlySkippedAt.Load() != 0 {
		t.Errorf("the note: %q (mark %d)", u.Note, e.nightlySkippedAt.Load())
	}
}

// Each entry starts only as a lone Update would: with an op left unfinished
// meanwhile, the run stops before the next entry, saying why.
func TestARunChecksTheJournalBeforeEachEntry(t *testing.T) {
	e, _, _ := runFixture(t, "homepage", "beszel-agent")
	r, err := e.UpdateAll(context.Background(), runList(t, e, "homepage", "beszel-agent"), Root, RunHooks{
		OpEnded: func(string) {
			// Something left an op unfinished (as a crash of another
			// engine's op would).
			_, err := e.newOp("update", "seerr", catalog.Settings{}, Root)
			must(t, err)
		},
	})
	if err != nil || r.State != "stopped" {
		t.Fatalf("update all: %v (%+v)", err, r)
	}
	if got := outcomes(r); got != "homepage:done+op beszel-agent:not reached" {
		t.Errorf("outcomes: %s", got)
	}
	if !strings.Contains(r.Entries[1].Reason, "wasn't finished") {
		t.Errorf("the reason: %q", r.Entries[1].Reason)
	}
}

// ---- PR #55's review, round 2 ----

// A run's caller names only entries' names: anything else (no App ID's
// shape, or a list longer than the Store's could be) refuses the run before
// anything is recorded, so its record never carries the caller's text.
func TestUpdateAllRefusesNamesThatArentEntryNames(t *testing.T) {
	e, _, _ := runFixture(t, "homepage")
	long := make([]RunEntry, MaxRunEntries+1)
	for i := range long {
		long[i] = RunEntry{Name: fmt.Sprintf("app%d", i)}
	}
	for what, list := range map[string][]RunEntry{
		"a name with spaces": {{Name: "home page"}},
		"a long name":        {{Name: strings.Repeat("a", 40)}},
		"capitals":           {{Name: "Homepage"}},
		"too many":           long,
	} {
		if _, err := e.UpdateAll(context.Background(), list, Root, RunHooks{}); err == nil {
			t.Errorf("%s was taken", what)
		}
	}
	u, err := e.readUpdates()
	must(t, err)
	if len(u.Runs) != 0 {
		t.Errorf("a refused run was recorded: %+v", u.Runs)
	}
}

// An update op names its run from its first save, so one cut short before
// its second save is still found as the run's.
func TestARunsOpNamesItsRunFromItsFirstSave(t *testing.T) {
	e, _, _ := runFixture(t, "homepage")
	var first *Op
	e.failSave = func(op *Op) error {
		if first == nil && op.Kind == "update" {
			c := *op
			first = &c
		}
		return nil
	}
	r, err := e.UpdateAll(context.Background(), runList(t, e, "homepage"), Root, RunHooks{})
	must(t, err)
	if first == nil || first.Run != r.ID {
		t.Errorf("the first save: %+v", first)
	}
}

// Each run whose end the list couldn't record reads as it ended, a later
// run's end replacing none of them, and recover records each.
func TestEveryRunWhoseEndCantBeRecordedReadsEnded(t *testing.T) {
	e, _, _ := runFixture(t, "homepage", "beszel-agent")
	path := filepath.Join(e.StateDir, updatesFile)
	var kept []byte
	broken := func(string) {
		b, err := os.ReadFile(path)
		must(t, err)
		kept = b
		must(t, os.Remove(path))
		must(t, os.MkdirAll(filepath.Join(path, "x"), 0o700))
	}
	first, err := e.UpdateAll(context.Background(), runList(t, e, "homepage"), Root, RunHooks{OpEnded: broken})
	must(t, err)
	must(t, os.RemoveAll(path))
	must(t, os.WriteFile(path, kept, 0o600)) // the first run's record: running
	second, err := e.UpdateAll(context.Background(), runList(t, e, "beszel-agent"), Root, RunHooks{})
	must(t, err)
	for _, id := range []string{first.ID, second.ID} {
		if r, _, _ := e.RunByID(id); r.State != RunDone {
			t.Errorf("%s: %s", id, r.State)
		}
	}
	e.mu.Lock()
	err = e.stopStaleRuns()
	e.mu.Unlock()
	must(t, err)
	u, err := e.readUpdates()
	must(t, err)
	for _, r := range u.Runs {
		if r.State != RunDone {
			t.Errorf("recover recorded %s as %s", r.ID, r.State)
		}
	}
}

// The caller must know recovery could not examine interrupted runs.
func TestRecoverReportsUnreadableUpdateList(t *testing.T) {
	e, _, _ := runFixture(t, "homepage")
	must(t, os.WriteFile(e.updatesPath(), []byte("{not json"), 0o600))
	if errs := e.Recover(t.Context()); len(errs) == 0 {
		t.Fatal("recovery silently skipped the update list")
	}
}

// ready()'s refusals in the run's fixed words.
func TestReadyWords(t *testing.T) {
	for err, want := range map[error]string{
		errNotNow: "stopping",
		fmt.Errorf("the journal couldn't record how the last operation ended (x)"): "couldn't record how an operation ended",
		fmt.Errorf("couldn't read the journal: x"):                                 "journal couldn't be read",
		fmt.Errorf("operation x (update y) wasn't finished or put back fully"):     "wasn't finished",
	} {
		if got := readyWords(err); !strings.Contains(got, want) {
			t.Errorf("%v: %q", err, got)
		}
	}
}

// A nightly check that comes while a run is under way is skipped, also one
// already waiting for another op's lock when a run takes it; one whose run
// ended as it marked the skip is checked after all, unless the run took the
// mark to note it.
func TestTheNightlyCheckDuringARun(t *testing.T) {
	t.Run("waiting behind another op, then a run", func(t *testing.T) {
		e, _, _ := runFixture(t, "homepage")
		e.nightlyPoll = time.Millisecond
		e.mu.Lock() // another op
		done := make(chan error, 1)
		go func() { done <- e.NightlyCheck(context.Background()) }()
		time.Sleep(20 * time.Millisecond)
		e.runActive.Store(true) // a run took the lock as that op let go
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "Update all") {
				t.Errorf("%v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("the nightly check waited out the run")
		}
		e.runActive.Store(false)
		e.mu.Unlock()
	})
	t.Run("the run ended as it was marked", func(t *testing.T) {
		e, _, _ := runFixture(t, "homepage")
		e.runActive.Store(true)
		e.nightlyMarked = func() { e.runActive.Store(false) }
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Errorf("not checked after all: %v", err)
		}
		if e.nightlySkippedAt.Load() != 0 {
			t.Error("the mark stayed")
		}
	})
	t.Run("the run took the mark", func(t *testing.T) {
		e, _, _ := runFixture(t, "homepage")
		e.runActive.Store(true)
		e.nightlyMarked = func() {
			e.runActive.Store(false)
			e.nightlySkippedAt.Swap(0) // the run noted it
		}
		if err := e.NightlyCheck(context.Background()); err == nil || !strings.Contains(err.Error(), "was under way") {
			t.Errorf("%v", err)
		}
	})
}

// ---- PR #55's review, round 3 ----

// The list's answer overlays a run whose end it couldn't record, so the
// command line never says a finished run is under way.
func TestTheListReadsARunWhoseEndItCouldntRecordAsEnded(t *testing.T) {
	e, _, _ := runFixture(t, "homepage")
	path := filepath.Join(e.StateDir, updatesFile)
	var kept []byte
	r, err := e.UpdateAll(context.Background(), runList(t, e, "homepage"), Root, RunHooks{OpEnded: func(string) {
		b, err := os.ReadFile(path)
		must(t, err)
		kept = b
		must(t, os.Remove(path))
		must(t, os.MkdirAll(filepath.Join(path, "x"), 0o700))
	}})
	must(t, err)
	must(t, os.RemoveAll(path))
	must(t, os.WriteFile(path, kept, 0o600))
	u, err := e.UpdateList()
	must(t, err)
	for _, run := range u.Runs {
		if run.ID == r.ID && run.State != RunDone {
			t.Errorf("the list reads it %s", run.State)
		}
	}
}

// Two runs whose ends the list couldn't record both read as ended.
func TestTwoRunsWhoseEndsCantBeRecordedBothReadEnded(t *testing.T) {
	e, _, _ := runFixture(t, "homepage", "beszel-agent")
	path := filepath.Join(e.StateDir, updatesFile)
	var kept []byte
	broken := func(string) {
		b, err := os.ReadFile(path)
		must(t, err)
		kept = b
		must(t, os.Remove(path))
		must(t, os.MkdirAll(filepath.Join(path, "x"), 0o700))
	}
	restore := func() {
		must(t, os.RemoveAll(path))
		must(t, os.WriteFile(path, kept, 0o600))
	}
	first, err := e.UpdateAll(context.Background(), runList(t, e, "homepage"), Root, RunHooks{OpEnded: broken})
	must(t, err)
	restore()
	second, err := e.UpdateAll(context.Background(), runList(t, e, "beszel-agent"), Root, RunHooks{OpEnded: broken})
	must(t, err)
	restore()
	for _, id := range []string{first.ID, second.ID} {
		if r, _, _ := e.RunByID(id); r.State != RunDone {
			t.Errorf("%s: %s", id, r.State)
		}
	}
}

// A run the engine's stop ends says so on the entry it didn't reach.
func TestARunStoppedByTheEngineSaysSo(t *testing.T) {
	e, _, _ := runFixture(t, "homepage", "beszel-agent")
	stop := make(chan struct{})
	e.Stopping = stop
	r, err := e.UpdateAll(context.Background(), runList(t, e, "homepage", "beszel-agent"), Root, RunHooks{
		OpEnded: func(string) { close(stop) },
	})
	must(t, err)
	if r.State != RunStopped || r.Entries[1].Outcome != OutcomeNotReached || !strings.Contains(r.Entries[1].Reason, "stopping") {
		t.Errorf("%+v", r)
	}
}

// Every entry of the Store's update list has a name a run takes: one that
// didn't would refuse every Update all from the command line.
func TestEveryEntryNameIsOneARunTakes(t *testing.T) {
	e, _, _ := runFixture(t, "homepage")
	ents, err := e.Entries()
	must(t, err)
	for _, ent := range ents {
		if !catalog.ValidID(ent.Name) {
			t.Errorf("%q", ent.Name)
		}
	}
	if len(ents) > MaxRunEntries/2 {
		t.Errorf("%d entries: the bound (%d) has too little room", len(ents), MaxRunEntries)
	}
}

// A nightly check waiting for another op's lock ends at the engine's stop
// and at its context's end, without waiting out its poll.
func TestANightlyCheckWaitingForTheLockEnds(t *testing.T) {
	for _, what := range []string{"stop", "context"} {
		t.Run(what, func(t *testing.T) {
			e, _, _ := runFixture(t, "homepage")
			e.nightlyPoll = time.Hour
			stop := make(chan struct{})
			e.Stopping = stop
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			e.mu.Lock()
			defer e.mu.Unlock()
			done := make(chan error, 1)
			go func() { done <- e.NightlyCheck(ctx) }()
			time.Sleep(20 * time.Millisecond)
			if what == "stop" {
				close(stop)
			} else {
				cancel()
			}
			select {
			case err := <-done:
				if err == nil {
					t.Error("no error")
				}
			case <-time.After(5 * time.Second):
				t.Error("it waited out its poll")
			}
		})
	}
}

func TestStopStaleRunsPreservesInvalidRecords(t *testing.T) {
	e, _, _ := runFixture(t, "homepage")
	good := `{"id":"20261208T031700000000000-update_all","kind":"update_all","state":"running"}`
	for _, raw := range []string{
		"{", `{"runs":[{"kind":"update_all","state":"running"}]}`,
		`{"runs":[` + good + `,` + good + `]}`,
		`{"runs":[` + strings.Replace(good, "running", "unknown", 1) + `]}`,
		`{"runs":[` + strings.Replace(good, "20261208", "nonsense", 1) + `]}`,
	} {
		must(t, os.WriteFile(e.updatesPath(), []byte(raw), 0600))
		if err := e.stopStaleRuns(); err == nil {
			t.Fatalf("accepted %q", raw)
		}
		got, err := os.ReadFile(e.updatesPath())
		must(t, err)
		if string(got) != raw {
			t.Fatal("changed invalid record")
		}
	}
}

func TestStopStaleRunsRejectsUnsupportedEntries(t *testing.T) {
	e, _, _ := runFixture(t, "homepage")
	run, err := e.UpdateAll(t.Context(), runList(t, e, "homepage"), Root, RunHooks{})
	must(t, err)
	u, err := e.readUpdates()
	must(t, err)
	good := run.Entries[0]
	next := RunOutcome{Entry: "sonarr", Outcome: OutcomeNotReached}
	run.State, run.Ended = RunRunning, time.Time{}
	for _, tc := range []struct {
		name    string
		entries []RunOutcome
	}{
		{"empty", nil},
		{"duplicate", []RunOutcome{good, good}},
		{"invalid name", []RunOutcome{good, {Entry: "../sonarr", Outcome: OutcomeNotReached}}},
		{"unknown outcome", []RunOutcome{good, {Entry: "sonarr", Outcome: "unknown"}}},
		{"unsupported success", []RunOutcome{good, {Entry: "sonarr", Outcome: OutcomeDone}}},
		{"missing journal op", []RunOutcome{good, {Entry: "sonarr", Outcome: OutcomeDone, Op: "missing"}}},
		{"borrowed operation", []RunOutcome{good, {Entry: "sonarr", Outcome: OutcomeDone, Op: good.Op}}},
		{"wrong reference", []RunOutcome{{Entry: good.Entry, Outcome: OutcomeDone, Op: good.Op + "-1"}}},
		{"skipped update", []RunOutcome{{Entry: good.Entry, Outcome: OutcomeSkipped}}},
		{"unlisted operation", []RunOutcome{next}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run.Entries = tc.entries
			u.Runs = []Run{run}
			must(t, e.writeUpdates(u))
			before, err := os.ReadFile(e.updatesPath())
			must(t, err)
			if err := e.stopStaleRuns(); err == nil {
				t.Fatal("accepted invalid stale entries")
			}
			after, err := os.ReadFile(e.updatesPath())
			must(t, err)
			if string(after) != string(before) {
				t.Fatal("rewrote the update list")
			}
		})
	}
	run.Entries = []RunOutcome{good, next}
	u.Runs = []Run{run}
	must(t, e.writeUpdates(u))
	must(t, e.stopStaleRuns())
	got, ok, err := e.RunByID(run.ID)
	if err != nil || !ok || got.State != RunStopped || outcomes(got) != "homepage:done+op sonarr:not reached" {
		t.Fatalf("valid stale run: %v %+v", err, got)
	}
}
