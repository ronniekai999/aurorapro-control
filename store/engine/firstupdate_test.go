package engine

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Finish one real update against the fake Docker, then have the next
// check find a different image. A later update must still pass preflight.
func firstUpdateByRoot(t *testing.T, e *Engine, d *updDocker, name string) {
	t.Helper()
	op, err := updateOf(t, e, name)
	if err != nil || op.State != "done" || op.By != Root || op.Run != "" {
		t.Fatalf("manual update of %s: %v (%+v)", name, err, op)
	}
	repo := "example.com/" + name
	e.Reg.(*updRegistry).digests[repo+":latest"] = dg("7")
	d.pulls[repo+"@"+dg("7")] = iid("7")
	must(t, e.NightlyCheck(t.Context()))
	if s := stateOf(t, e, name); s.State != StateUpdate || s.Candidate != iid("7") || s.FirstUpdateRequired {
		t.Fatalf("after the first manual update: %+v", s)
	}
}

func TestFirstUpdateRequiresRootEvenOnRetry(t *testing.T) {
	names := []string{"caddy", "tinyauth", "wg-easy"}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			e, d, p := runFixture(t, names...)
			refusePage := func(want string) {
				t.Helper()
				s := stateOf(t, e, name)
				if s.State != want || !s.FirstUpdateRequired {
					t.Fatalf("want %s with a manual update required: %+v", want, s)
				}
				ops, calls := len(updateOps(t, e)), len(d.calls)
				op, err := e.Update(t.Context(), name, s.Running, s.Candidate, ronnie, func(string) {
					t.Fatal("the page started an update")
				})
				if !errors.Is(err, errFirstUpdate) || RefusalWords(err) != string(errFirstUpdate) || op.ID != "" {
					t.Fatalf("page %s: %v (%+v)", want, err, op)
				}
				if len(updateOps(t, e)) != ops || len(d.calls) != calls {
					t.Fatal("the refused update wrote an op or called Docker")
				}
			}
			refusePage(StateUpdate)

			// Only the new image fails its health check. Putting it back
			// must leave Try again under the same rule as Update.
			candidate := stateOf(t, e, name).Candidate
			p.answer = func(_, _ string) error {
				if d.container(name).id == candidate {
					return errors.New("new version didn't answer")
				}
				return nil
			}
			op, err := updateOf(t, e, name)
			if err == nil || op.State != "rolled_back" {
				t.Fatalf("first root attempt: %v (%+v)", err, op)
			}
			p.answer = nil
			refusePage(StateFailed)
			// Same timestamp: newOp gives the retry a suffixed journal ID.
			e.Now = func() time.Time { return op.Started }
			firstUpdateByRoot(t, e, d, name)

			// Reopen the same journal and cache in a fresh engine.
			fresh := New(e.StackDir, e.StateDir, d, p)
			fresh.Gate, fresh.Reg, fresh.ownerUID, fresh.freeSpace = e.Gate, e.Reg, e.ownerUID, e.freeSpace
			fresh.Poll, fresh.HealthTimeout, fresh.RunningFor = e.Poll, e.HealthTimeout, e.RunningFor
			for _, n := range names {
				if s := stateOf(t, fresh, n); s.FirstUpdateRequired != (n != name) {
					t.Fatalf("after %s succeeded and the engine restarted: %+v", name, s)
				}
			}
			s := stateOf(t, fresh, name)
			if card, enabled := fresh.LumiPreview(name); enabled || card != "" {
				t.Fatalf("Lumi offered %s after its first update", name)
			}
			lumi := Who{Via: "lumi", UID: 991, Name: "123456789012345678", Approval: strings.Repeat("a", 32)}
			must(t, lumi.Check())
			if op, err := fresh.Update(t.Context(), name, s.Running, s.Candidate, lumi, nil); !errors.Is(err, errLumiDenied) || op.ID != "" {
				t.Fatalf("Lumi after the first update: %v (%+v)", err, op)
			}
			op, err = fresh.Update(t.Context(), name, s.Running, s.Candidate, ronnie, nil)
			if err != nil || op.State != "done" || op.By != ronnie || d.container(name).id != s.Candidate {
				t.Fatalf("later page update: %v (%+v)", err, op)
			}
		})
	}
}

func TestFirstUpdateSkippedByUpdateAll(t *testing.T) {
	for _, by := range []Who{Root, ronnie} {
		t.Run(by.Via, func(t *testing.T) {
			names := []string{"homepage", "caddy", "tinyauth", "wg-easy"}
			e, d, _ := runFixture(t, names...)
			if stateOf(t, e, "homepage").FirstUpdateRequired {
				t.Fatal("homepage was held for a manual update")
			}
			list := runList(t, e, names...)
			run, err := e.UpdateAll(t.Context(), list, by, RunHooks{})
			if err != nil || run.State != RunDone || outcomes(run) != "homepage:done+op caddy:skipped tinyauth:skipped wg-easy:skipped" {
				t.Fatalf("first batch: %v (%+v)", err, run)
			}
			for i, o := range run.Entries[1:] {
				if o.Reason != string(errFirstUpdate) || d.container(o.Entry).id != list[i+1].Running {
					t.Errorf("first update wasn't safely skipped: %+v", o)
				}
			}
			if ops := updateOps(t, e); len(ops) != 1 || ops[0].App != "homepage" || ops[0].By != by {
				t.Fatalf("unexpected updates in journal: %+v", ops)
			}

			// After skips the run still reaches a later eligible entry.
			firstUpdateByRoot(t, e, d, "wg-easy")
			run, err = e.UpdateAll(t.Context(), runList(t, e, names[1:]...), by, RunHooks{})
			if err != nil || run.State != RunDone || outcomes(run) != "caddy:skipped tinyauth:skipped wg-easy:done+op" {
				t.Fatalf("later batch: %v (%+v)", err, run)
			}
		})
	}
}

func TestFirstUpdateNeedsACompletedIndividualRootOp(t *testing.T) {
	e, d, _, _ := plumbingFixture(t, "caddy")
	firstUpdateByRoot(t, e, d, "caddy")
	good := *updateOps(t, e)[0]
	for _, tc := range []struct {
		name string
		edit func(*Op)
	}{
		{"page", func(o *Op) { o.By = ronnie }},
		{"unknown caller", func(o *Op) { o.By = Who{} }},
		{"wrong uid", func(o *Op) { o.By.UID = 991 }},
		{"root Update all", func(o *Op) { o.Run = e.runID(o.Started) }},
		{"running", func(o *Op) { o.State = "running" }},
		{"rolled back", func(o *Op) { o.State = "rolled_back" }},
		{"failed rollback", func(o *Op) { o.State = "rollback_failed" }},
		{"abandoned", func(o *Op) { o.State = "abandoned" }},
		{"wrong kind", func(o *Op) { o.Kind = "apply_settings" }},
		{"wrong journal ID", func(o *Op) { o.ID += "-2" }},
		{"no update record", func(o *Op) { o.Update = nil }},
		{"another entry", func(o *Op) { o.Update.Entry.Name = "wg-easy" }},
		{"failed candidate", func(o *Op) { o.Update.Failed = true }},
		{"same image", func(o *Op) { o.Update.Candidate = o.Update.Running }},
		{"no ending", func(o *Op) { o.Ended = time.Time{} }},
		{"backwards", func(o *Op) { o.Ended = o.Started.Add(-time.Second) }},
		{"early phase", func(o *Op) { o.Update.Phase = phaseRecreating }},
		{"no steps", func(o *Op) { o.Steps = nil }},
		{"missing probe", func(o *Op) { o.Steps = slices.Delete(o.Steps, len(o.Steps)-2, len(o.Steps)-1) }},
		{"missing guard", func(o *Op) { o.Steps = o.Steps[:len(o.Steps)-1] }},
		{"guard after end", func(o *Op) { o.Steps[len(o.Steps)-1].At = o.Ended.Add(time.Second) }},
		{"completed put-back", func(o *Op) { o.Undo[0].Done = true }},
		{"pending put-back", func(o *Op) { o.Left = []string{"put_back"} }},
		{"guard refusal", func(o *Op) { o.Update.Reason = "guard refused" }},
		{"missing services", func(o *Op) { o.Update.Entry.Services = nil }},
		{"other service", func(o *Op) { o.Update.Entry.Services = []string{"tinyauth"} }},
		{"missing container", func(o *Op) { o.Update.Containers = nil }},
		{"bad running image", func(o *Op) { o.Update.Running = "old" }},
		{"bad candidate", func(o *Op) { o.Update.Candidate = "new" }},
		{"missing undo", func(o *Op) { o.Undo = nil }},
		{"missing image", func(o *Op) { o.Update.Candidate = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op, update := good, *good.Update
			op.Update = &update
			op.Steps, op.Undo = slices.Clone(good.Steps), slices.Clone(good.Undo)
			tc.edit(&op)
			record, err := json.Marshal(op)
			must(t, err)
			must(t, writeAtomic(filepath.Join(e.opDir(good.ID), "op.json"), record, 0o600))
			if !stateOf(t, e, "caddy").FirstUpdateRequired {
				t.Fatal("this journal record let Caddy through")
			}
		})
	}
}

func TestFirstUpdateRequiresFinalChecksAndNoRestore(t *testing.T) {
	for _, name := range []string{"tinyauth", "wg-easy"} {
		t.Run(name, func(t *testing.T) {
			e, d, _, _ := plumbingFixture(t, name)
			firstUpdateByRoot(t, e, d, name)
			op := updateOps(t, e)[0]
			last := op.Steps
			op.Steps = last[:len(last)-1] // guard for Tinyauth, probe for wg-easy
			must(t, e.save(op))
			if !e.firstUpdateRequired(name) {
				t.Fatal("accepted missing final check")
			}
			op.Steps = last
			op.Update.Restored = map[string]RestoredContainer{name: {ID: op.Update.Containers[name], Finished: op.Update.Stopped[name]}}
			must(t, e.save(op))
			if !e.firstUpdateRequired(name) {
				t.Fatal("accepted an update that restored the previous version's settings")
			}
		})
	}
}

func TestFirstUpdateCountsOnlyOnceItsEndIsSaved(t *testing.T) {
	e, _, _, _ := plumbingFixture(t, "caddy")
	e.failSave = func(op *Op) error {
		if op.State == "done" {
			return errors.New("disk full")
		}
		return nil
	}
	op, err := updateOf(t, e, "caddy")
	if err == nil || op.State != "done" || !stateOf(t, e, "caddy").FirstUpdateRequired {
		t.Fatalf("unsaved ending: %v (%+v)", err, op)
	}
	e.failSave = nil
	if errs := e.Recover(t.Context()); len(errs) != 0 || stateOf(t, e, "caddy").FirstUpdateRequired {
		t.Fatalf("recording the successful ending: %v", errs)
	}
}
