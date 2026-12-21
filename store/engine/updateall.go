package engine

// Container updates (plans/pending/container-updates.md), step 1.4: Update
// all. A run (kind update_all) starts one update op per entry, one after
// another, each journaled and put back on its own, so a later failure or a
// crash never undoes an entry that finished. It holds the engine's one-op
// lock from its first update to its end. A run isn't journaled: its record is
// kept in updates.json (Updates.Runs) for a week after it ends, as long as
// its ops' copies.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// MaxRunEntries bounds a run's list: twice the Store's update list today
// (TestEveryEntryNameIsOneARunTakes keeps that room).
const MaxRunEntries = 64

// reasonStopping is an entry's reason when the engine's stop ended the run
// before it.
const reasonStopping = "the engine was stopping"

const runKind = "update_all"

// A run's states, and each entry's outcome in it.
const (
	RunRunning = "running"
	RunDone    = "done"
	RunStopped = "stopped"

	OutcomeDone       = "done"
	OutcomePutBack    = "put back"
	OutcomeNotPutBack = "not put back" // its op ended rollback_failed: aurora-store recover
	OutcomeLeft       = "left for recover"
	OutcomeSkipped    = "skipped"
	OutcomeNotReached = "not reached"
)

// runIDRE is a run's id: the time it began, then -update_all.
var runIDRE = regexp.MustCompile(`^[0-9]{8}T[0-9]{15}-update_all(-[0-9]{1,4})?$`)

// IsRunID says whether id names an Update all run rather than an op.
func IsRunID(id string) bool { return runIDRE.MatchString(id) }

// RunEntry is one entry of the list the caller showed: its name, and the
// running image and candidate ids it read from updates.json.
type RunEntry struct {
	Name      string `json:"name"`
	Running   string `json:"running"`
	Candidate string `json:"candidate"`
}

// RunOutcome is one entry's part in a run: its op, once one was journaled,
// and how it ended (a skip's reason in fixed words).
type RunOutcome struct {
	Entry   string `json:"entry"`
	Op      string `json:"op,omitempty"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
}

// Run is an Update all run's record, as GET /v1/ops/{id} answers it.
type Run struct {
	ID      string       `json:"id"`
	Kind    string       `json:"kind"`
	State   string       `json:"state"`
	Started time.Time    `json:"started"`
	Ended   time.Time    `json:"ended,omitzero"`
	Entries []RunOutcome `json:"entries"`
}

// RunHooks tell the caller when the run has started (its id), and when each
// of its ops starts and ends: the API reads each op as running meanwhile.
type RunHooks struct {
	Started   func(runID string)
	OpStarted func(opID string)
	OpEnded   func(opID string)
}

// UpdateAll runs one update per entry of list, in Update all's order (the
// Store's apps, the media apps, monitoring, then Caddy, Tinyauth and wg-easy
// last: Entries' order). An entry that reads anything but `update` (failed
// last time too: its own Update tries it again), whose images changed since
// list was read, or whose update is refused before anything changed (rule
// 4.1), is skipped and the run goes on; the first update that fails is put
// back and the run stops there, the rest not reached. An engine stop ends it
// stopped, the entries after it not reached. It returns once the run ends;
// hooks.Started tells the caller its id once it's recorded.
func (e *Engine) UpdateAll(ctx context.Context, list []RunEntry, by Who, hooks RunHooks) (Run, error) {
	run, err := e.updateAll(ctx, list, by, hooks)
	if err != nil && run.ID == "" && !errors.Is(err, ErrBusy) {
		e.logRefusal("update all", err)
	}
	return run, err
}

func (e *Engine) updateAll(ctx context.Context, list []RunEntry, by Who, hooks RunHooks) (Run, error) {
	if err := by.Check(); err != nil {
		return Run{}, err
	}
	if len(list) == 0 {
		return Run{}, fixedErr("there's nothing on the list to update")
	}
	if !e.mu.TryLock() {
		return Run{}, ErrBusy
	}
	defer e.mu.Unlock()
	// The run counts as under way from the lock on, so a nightly check that
	// comes meanwhile is skipped rather than waiting hours for the lock; one
	// skipped while the run was refused is noted on its own.
	e.runActive.Store(true)
	defer func() { // before the unlock: the lock is still held
		e.runActive.Store(false)
		if at := e.nightlySkippedAt.Swap(0); at != 0 {
			e.noteNightlySkipped(at)
		}
	}()
	if len(list) > MaxRunEntries {
		return Run{}, fmt.Errorf("a run takes at most %d entries", MaxRunEntries)
	}
	for _, w := range list {
		// The run's record holds each name: never the caller's own text.
		if !catalog.ValidID(w.Name) {
			return Run{}, fmt.Errorf("%s isn't an entry's name", clipID(w.Name))
		}
	}
	if err := e.ready(); err != nil {
		return Run{}, err
	}
	if e.stopping() {
		return Run{}, errNotNow
	}
	ents, err := e.Entries()
	if err != nil {
		return Run{}, err
	}
	order := map[string]int{}
	for i, ent := range ents {
		order[ent.Name] = i
	}
	wanted := map[string]RunEntry{}
	var names []string
	for _, w := range list {
		if _, twice := wanted[w.Name]; twice {
			continue
		}
		wanted[w.Name] = w
		names = append(names, w.Name)
	}
	// Update all's order; names off the list last, as the caller gave them.
	sortByOrder(names, order)
	now := e.Now().UTC()
	run := Run{ID: e.runID(now), Kind: runKind, State: RunRunning, Started: now}
	for _, n := range names {
		run.Entries = append(run.Entries, RunOutcome{Entry: n, Outcome: OutcomeNotReached})
	}
	if err := e.saveRun(run, ""); err != nil {
		return Run{}, fmt.Errorf("the run couldn't be recorded in the update list: %v", err)
	}
	if hooks.Started != nil {
		hooks.Started(run.ID)
	}
	for i := range run.Entries {
		o := &run.Entries[i]
		if e.stopping() {
			o.Reason = reasonStopping
			run.State = RunStopped
			break
		}
		if err := e.ready(); err != nil {
			// Each entry starts only as a lone Update would: never with the
			// journal broken or an op left unfinished.
			o.Reason = "a new operation couldn't start: " + readyWords(err)
			e.logf("", "update all %s: stopped before %s: %v", run.ID, o.Entry, err)
			run.State = RunStopped
			break
		}
		w := wanted[o.Entry]
		if reason := e.runSkip(w); reason != "" {
			o.Outcome, o.Reason = OutcomeSkipped, reason
			e.saveRunLogged(run)
			continue
		}
		held := false
		op, err := e.updateLocked(ctx, w.Name, w.Running, w.Candidate, by, run.ID, func(id string) {
			o.Op = id
			// Held before the run's record is written: Activity reads an
			// op the journal shows running and nobody holds as interrupted.
			if hooks.OpStarted != nil {
				hooks.OpStarted(id)
			}
			held = true
			e.saveRunLogged(run)
		})
		if held && hooks.OpEnded != nil {
			hooks.OpEnded(o.Op)
		}
		if errors.Is(err, errCrash) {
			return run, err // a test's crash: the run is left as the journal has it
		}
		if o.Op == "" && op.ID != "" {
			// Journaled, but its first save failed before its start was
			// told: never a skip.
			o.Op = op.ID
		}
		stop := true
		switch {
		case o.Op == "" && e.stopping():
			// ready()'s refusal while stopping isn't a skip.
			o.Reason = reasonStopping
			run.State = RunStopped
		case o.Op == "":
			o.Outcome, o.Reason, stop = OutcomeSkipped, skipWords(err), false
			e.logf("", "update all %s: %s skipped: %v", run.ID, o.Entry, err)
		case op.State == "done" && err != nil:
			// Updated, but the journal couldn't record its end: recover
			// records it (and it alone, so nothing more starts).
			o.Outcome, o.Reason = OutcomeDone, "its end couldn't be recorded in the journal; aurora-store recover records it"
			e.logf("", "update all %s: %s: %v", run.ID, o.Entry, err)
		case op.State == "done":
			o.Outcome, stop = OutcomeDone, false
		case op.State == "rolled_back":
			o.Outcome = OutcomePutBack
		case op.State == "rollback_failed":
			o.Outcome = OutcomeNotPutBack
		default:
			o.Outcome = OutcomeLeft // the engine stopping: its next start puts it back
		}
		e.saveRunLogged(run)
		if stop {
			run.State = RunStopped
			break
		}
	}
	if run.State == RunRunning {
		run.State = RunDone
	}
	run.Ended = e.Now().UTC()
	e.runActive.Store(false)
	note := ""
	if at := e.nightlySkippedAt.Swap(0); at != 0 {
		note = skippedNote(at)
	}
	if err := e.saveRun(run, note); err != nil {
		// Kept in memory: it still reads as ended to its follower, and
		// recover records it as it ended.
		e.logf("", "! update all %s: its end couldn't be recorded in the update list (%v)", run.ID, err)
		ended := run
		ended.Entries = append([]RunOutcome(nil), run.Entries...)
		e.endedMu.Lock()
		if e.endedRuns == nil {
			e.endedRuns = map[string]Run{}
		}
		e.endedRuns[run.ID] = ended
		e.endedMu.Unlock()
	}
	return run, nil
}

// skippedNote is the list's note for a nightly check a run kept from
// running (at: when it was due, in Unix nanoseconds).
func skippedNote(at int64) string {
	return "The nightly check of " + time.Unix(0, at).In(nightlyLoc()).Format("Jan 2") + " was skipped: an Update all run was under way."
}

// noteNightlySkipped puts skippedNote in the list's note when no run record
// carries it (called with mu held).
func (e *Engine) noteNightlySkipped(at int64) {
	u, err := e.readUpdates()
	if err == nil {
		u.Note = joinNotes(u.Note, skippedNote(at))
		err = e.writeUpdates(u)
	}
	if err != nil {
		e.logf("", "! the nightly check's skip couldn't be noted in the update list (%v)", err)
	}
}

func joinNotes(a, b string) string {
	switch {
	case a == "":
		return b
	case strings.Contains(a, b):
		return a
	}
	return a + " " + b
}

// readyWords is ready()'s refusal in fixed words, for a run's record.
func readyWords(err error) string {
	switch {
	case errors.Is(err, errNotNow):
		return "the engine is stopping"
	case strings.HasPrefix(err.Error(), "the journal couldn't record"):
		return "the journal couldn't record how an operation ended (aurora-store recover records it)"
	case strings.HasPrefix(err.Error(), "couldn't read the journal"):
		return "the journal couldn't be read (the engine's log says why)"
	}
	return "an operation wasn't finished or put back (aurora-store activity says which)"
}

// runID is a run's id, like an op's: the time it began, then -update_all.
func (e *Engine) runID(now time.Time) string {
	return strings.ReplaceAll(now.Format("20060102T150405.000000000"), ".", "") + "-" + runKind
}

func sortByOrder(names []string, order map[string]int) {
	rank := func(n string) int {
		if i, ok := order[n]; ok {
			return i
		}
		return len(order) // off the list: last, in the caller's order
	}
	// A stable insertion sort: the list is a few dozen names.
	for i := 1; i < len(names); i++ {
		for j := i; j > 0 && rank(names[j]) < rank(names[j-1]); j-- {
			names[j], names[j-1] = names[j-1], names[j]
		}
	}
}

// runSkip is why an entry of a run is skipped before its update is asked
// (fixed words), or "".
func (e *Engine) runSkip(w RunEntry) string {
	// Even a one-entry run from root isn't a manual first update.
	if e.firstUpdateRequired(w.Name) {
		return string(errFirstUpdate)
	}
	if _, ok, err := e.Entry(w.Name); err != nil || !ok {
		return "it isn't on the Store's update list"
	}
	u, err := e.readUpdates()
	if err != nil {
		return "the update list couldn't be read"
	}
	for _, s := range u.Entries {
		if s.Name != w.Name {
			continue
		}
		switch {
		case s.State == StateFailed:
			return "it failed last time: its own Update tries it again"
		case s.State != StateUpdate:
			return "it reads " + s.State + " now"
		case s.Running != w.Running || s.Candidate != w.Candidate || w.Running == "" || w.Candidate == "":
			return "its images changed since the list was shown"
		}
		return ""
	}
	return "the last check didn't read it"
}

// RefusalWords is skipWords for a caller that may show only fixed words
// (the Store page): an update refused before anything changed.
func RefusalWords(err error) string { return skipWords(err) }

// skipWords is an update's refusal before anything changed, in fixed words
// for the run's record (the engine's log has the whole of it: logRefusal,
// and Update all's own lines).
func skipWords(err error) string {
	var f fixedErr
	switch {
	case err == nil:
		return "it was refused before anything changed"
	case errors.As(err, &f):
		return string(f)
	case strings.HasPrefix(err.Error(), notAnsweringNow):
		return notAnsweringNow
	}
	return "it was refused before anything changed (the engine's log says why)"
}

// saveRun writes run into updates.json (replacing its earlier record), and
// note as the list's note when it isn't "". Runs that ended over a week ago
// go (updateKeep), as their ops' copies do.
func (e *Engine) saveRun(run Run, note string) error {
	u, err := e.readUpdates()
	if err != nil {
		return err
	}
	u.Runs = keepRuns(append(dropRun(u.Runs, run.ID), run), e.Now())
	if note != "" {
		u.Note = joinNotes(u.Note, note)
	}
	return e.writeUpdates(u)
}

func (e *Engine) saveRunLogged(run Run) {
	if err := e.saveRun(run, ""); err != nil {
		e.logf("", "! update all %s: the update list couldn't be written (%v)", run.ID, err)
	}
}

func dropRun(runs []Run, id string) []Run {
	var out []Run
	for _, r := range runs {
		if r.ID != id {
			out = append(out, r)
		}
	}
	return out
}

// keepRuns drops the runs that ended over a week ago.
func keepRuns(runs []Run, now time.Time) []Run {
	var out []Run
	for _, r := range runs {
		if !r.Ended.IsZero() && now.Sub(r.Ended) > updateKeep {
			continue
		}
		out = append(out, r)
	}
	return out
}

// RunByID is a run's record, from updates.json (no lock: it answers while
// the run runs).
func (e *Engine) RunByID(id string) (Run, bool, error) {
	if !IsRunID(id) {
		return Run{}, false, nil
	}
	// A run this engine ended reads as it ended even when the list couldn't
	// record that (or can't be read now).
	ended := func() (Run, bool) { return e.endedRun(id) }
	u, err := e.readUpdates()
	if err != nil {
		if r, ok := ended(); ok {
			return r, true, nil
		}
		return Run{}, false, err
	}
	for _, r := range u.Runs {
		if r.ID == id {
			if last, ok := ended(); ok && r.State == RunRunning {
				return last, true, nil
			}
			return r, true, nil
		}
	}
	return Run{}, false, nil
}

// endedRun is a run this engine ended whose end the list couldn't record.
func (e *Engine) endedRun(id string) (Run, bool) {
	e.endedMu.Lock()
	defer e.endedMu.Unlock()
	r, ok := e.endedRuns[id]
	if ok {
		r.Entries = append([]RunOutcome(nil), r.Entries...)
	}
	return r, ok
}

// reconcileStaleEntries checks both directions. The journal can be ahead
// of the list if a crash interrupted a save, but a saved operation ID must
// identify that entry's only update in this run.
func (r *Run) reconcileStaleEntries(ops []*Op) error {
	if len(r.Entries) == 0 || len(r.Entries) > MaxRunEntries {
		return errors.New("invalid Update all entry count")
	}
	byApp := make(map[string]*Op)
	for _, op := range ops {
		if op.Run != r.ID {
			continue
		}
		if op.Kind != "update" || byApp[op.App] != nil || (op.Update != nil && op.Update.Entry.Name != op.App) {
			return errors.New("inconsistent Update all journal operations")
		}
		byApp[op.App] = op
	}
	seen := make(map[string]bool)
	for i := range r.Entries {
		o := &r.Entries[i]
		if !catalog.ValidID(o.Entry) || seen[o.Entry] {
			return errors.New("invalid or duplicate Update all entry")
		}
		seen[o.Entry] = true
		op := byApp[o.Entry]
		if o.Op != "" && (op == nil || op.ID != o.Op) {
			return errors.New("Update all operation does not match its journal entry")
		}
		switch o.Outcome {
		case OutcomeSkipped:
			if op != nil {
				return errors.New("skipped Update all entry has an operation")
			}
		case OutcomeNotReached:
			// An operation may already have started or even ended.
		case OutcomeDone, OutcomePutBack, OutcomeNotPutBack, OutcomeLeft:
			if op == nil || o.Op == "" {
				return errors.New("Update all outcome has no matching operation")
			}
		default:
			return errors.New("unknown Update all outcome")
		}
		if op == nil {
			continue
		}
		delete(byApp, o.Entry)
		o.Op = op.ID
		switch op.State {
		case "done":
			o.Outcome = OutcomeDone
		case "rolled_back":
			o.Outcome = OutcomePutBack
		case "rollback_failed", "abandoned":
			o.Outcome = OutcomeNotPutBack
		default:
			o.Outcome = OutcomeLeft
		}
	}
	if len(byApp) != 0 {
		return errors.New("Update all journal operation has no entry in the run")
	}
	return nil
}

// stopStaleRuns marks every run still running stopped (called by recover,
// with the lock held: a run holds it from its start to its end, so one
// recover finds running was cut short by a crash). Each entry with an op of
// the run takes its outcome from that op as recover left it; a run this
// engine ended (endedRuns) is recorded as it ended.
func (e *Engine) stopStaleRuns() error {
	u, err := e.readUpdates()
	if err != nil {
		return fmt.Errorf("couldn't read the update list: %w", err)
	}
	stale := false
	seen := make(map[string]bool)
	for _, r := range u.Runs {
		if !IsRunID(r.ID) || seen[r.ID] || r.Kind != runKind ||
			(r.State != RunRunning && r.State != RunDone && r.State != RunStopped) {
			return errors.New("invalid Update all record, leaving the list unchanged")
		}
		seen[r.ID] = true
		stale = stale || r.State == RunRunning
	}
	if !stale {
		return nil
	}
	ops, err := e.ops()
	if err != nil {
		return err
	}
	for i := range u.Runs {
		r := &u.Runs[i]
		if r.State == RunRunning {
			if err := r.reconcileStaleEntries(ops); err != nil {
				return fmt.Errorf("update all %s: %w, leaving the list unchanged", r.ID, err)
			}
		}
	}
	for i := range u.Runs {
		r := &u.Runs[i]
		if r.State != RunRunning {
			continue
		}
		if last, ok := e.endedRun(r.ID); ok {
			// It ended in this engine, but the list couldn't record that.
			*r = last
			e.logf("", "→ update all %s: its end recorded", r.ID)
			continue
		}
		r.State, r.Ended = RunStopped, e.Now().UTC()
		e.logf("", "→ update all %s was cut short (the engine stopped or went down during it): marked stopped", r.ID)
	}
	if err := e.writeUpdates(u); err != nil {
		return err
	}
	e.endedMu.Lock()
	for _, r := range u.Runs {
		delete(e.endedRuns, r.ID) // recorded now
	}
	e.endedMu.Unlock()
	return nil
}
