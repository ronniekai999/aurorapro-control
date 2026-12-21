package engine

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// An interruption before the first settings action is valid. Once the
// action is journaled it must still match the same app and operation.
func TestRecoveryRejectsInconsistentJournalBeforeActing(t *testing.T) {
	for name, change := range map[string]func(*Op){
		"other journal folder": func(o *Op) { o.ID += "-2" },
		"unknown state":        func(o *Op) { o.State = "interrupted" },
		"missing undo":         func(o *Op) { o.Undo = nil },
		"wrong undo":           func(o *Op) { o.Undo[0].App = "sonarr" },
		"wrong project entry":  func(o *Op) { o.Apply.Entry.Name = "sonarr" },
	} {
		t.Run(name, func(t *testing.T) {
			e, d, _, op := crashedApply(t, false)
			id := op.ID
			f := filepath.Join(e.opDir(id), "op.json")
			original, err := os.ReadFile(f)
			must(t, err)
			change(&op)
			changed, err := json.Marshal(op)
			must(t, err)
			must(t, os.WriteFile(f, changed, 0o600))
			calls := len(d.calls)
			if errs := e.RecoverAtStart(t.Context()); len(errs) != 1 || len(d.calls) != calls || e.ready() == nil {
				t.Fatalf("inconsistent record allowed recovery or new work: %v", errs)
			}
			if err := e.Abandon(id, "unverified"); err == nil || read(t, f) != string(changed) {
				t.Fatal("the inconsistent record could be rewritten")
			}
			must(t, os.WriteFile(f, original, 0o600))
			if errs := e.RecoverAtStart(t.Context()); len(errs) != 0 || !d.container("homepage").running {
				t.Fatalf("after repair: %v", errs)
			}
		})
	}
}

func TestRecoveryPreservesFirstUnsavedEnding(t *testing.T) {
	e, _, _ := applyFixture(t)
	first, err := e.newOp("apply_settings", "homepage", catalog.Settings{}, Root)
	must(t, err)
	next, err := e.newOp("update", "sonarr", catalog.Settings{}, Root)
	must(t, err)
	e.failSave = func(*Op) error { return errors.New("full disk") }
	if errs := e.RecoverAtStart(t.Context()); len(errs) != 1 || !e.unsavedIs(first.ID) {
		t.Fatalf("lost the first ending: %v", errs)
	}
	e.failSave = nil
	if errs := e.RecoverNow(t.Context()); len(errs) != 0 {
		t.Fatal(errs)
	}
	op, _, err := e.OpByID(first.ID)
	must(t, err)
	if op.State != "done" || len(op.Warnings) != 1 || !strings.Contains(op.Warnings[0], "weren't applied") {
		t.Fatalf("settings ended without an accurate warning: %+v", op)
	}
	op, _, err = e.OpByID(next.ID)
	must(t, err)
	if op.State != "rolled_back" || e.ready() != nil {
		t.Fatalf("retry didn't finish the next operation: %+v", op)
	}
}

// The old version is already back. A failed forced restore must not
// silently authorize the next ordinary recovery to overwrite its writes.
func TestRefusedRestoreAgainPreservesOldVersionWrites(t *testing.T) {
	e, d, p, root, _ := copyFixture(t)
	migrate(t, root, d)
	late := false
	up := d.onUp
	d.onUp = func(svcs []string) { up(svcs); late = true }
	p.answer = func(string, string) error {
		if late {
			return errors.New("no answer yet")
		}
		return nil
	}
	e.failSave = func(op *Op) error {
		if op.State == "rollback_failed" {
			return errors.New("full disk")
		}
		return nil
	}
	op, err := updateOf(t, e, "sonarr")
	if err == nil || op.State != "rollback_failed" || !e.unsavedIs(op.ID) || len(op.Update.Restored) != 2 {
		t.Fatalf("failed rollback not captured: %v (%s)", err, op.State)
	}
	db := filepath.Join(root, "sonarr", "sonarr.db")
	must(t, os.WriteFile(db, []byte("new watch history"), 0o640))
	calls := len(d.calls)
	if errs := e.RecoverRestoreAgain(t.Context(), op.ID); len(errs) != 1 || len(d.calls) != calls {
		t.Fatalf("restore on a full disk: %v", errs)
	}
	got, _, err := e.OpByID(op.ID)
	must(t, err)
	if len(got.Update.Restored) != 2 {
		t.Fatal("the rejected restore cleared the in-memory restore record")
	}
	e.failSave, d.onUp, late = nil, nil, false
	if errs := e.RecoverNow(t.Context()); len(errs) != 0 || read(t, db) != "new watch history" {
		t.Fatalf("ordinary recovery lost later writes: %v", errs)
	}
}

// Do not let a damaged restore record skip one service or replay a
// restore over a newer operation. Neither request may touch the app.
func TestRecoveryHoldsUncertainRestore(t *testing.T) {
	e, d, _, _, _ := copyFixture(t)
	e.crash = func(step string) bool { return step == "phase "+phaseProbing }
	op, err := updateOf(t, e, "sonarr")
	if !errors.Is(err, errCrash) || !op.Update.CopiesComplete {
		t.Fatalf("expected a crash after the complete backup: %v", err)
	}
	e.crash = nil
	calls := len(d.calls)
	for name, edit := range map[string]func(*Op){
		"unknown phase":   func(o *Op) { o.Update.Phase = "unknown" },
		"missing undo":    func(o *Op) { o.Undo = nil },
		"missing backup":  func(o *Op) { o.Update.CopiesComplete = false },
		"partial restore": func(o *Op) { o.Update.Restored = map[string]RestoredContainer{"sonarr": {}} },
	} {
		t.Run(name, func(t *testing.T) {
			bad, u := op, *op.Update
			bad.Update = &u
			edit(&bad)
			must(t, e.save(&bad))
			if errs := e.RecoverNow(t.Context()); len(errs) != 1 || len(d.calls) != calls || e.ready() == nil {
				t.Fatalf("unsafe recovery: %v", errs)
			}
		})
	}
	op.Update.Restored = map[string]RestoredContainer{"sonarr": {}, "sonarr4k": {}}
	must(t, e.save(&op))
	later, err := e.newOp("update", op.App, catalog.Settings{}, Root)
	must(t, err)
	must(t, e.finish(later))
	if errs := e.RecoverRestoreAgain(t.Context(), op.ID); len(errs) != 1 || !strings.Contains(errs[0].Error(), "newer operation") || len(d.calls) != calls {
		t.Fatalf("superseded restore: %v", errs)
	}
	got, _, err := e.OpByID(op.ID)
	must(t, err)
	if len(got.Update.Restored) != 2 {
		t.Fatal("superseded operation lost its restore record")
	}
}
