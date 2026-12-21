package engine

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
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
		"unknown phase":         func(o *Op) { o.Update.Phase = "unknown" },
		"only backup remains":   func(o *Op) { o.Update, o.Undo, o.Steps = nil, nil, nil },
		"lost update and undo":  func(o *Op) { o.Update, o.Undo = nil, nil },
		"lost rollback tag":     func(o *Op) { o.Update.Rollback = "" },
		"other rollback tag":    func(o *Op) { o.Update.Rollback += "-2" },
		"missing reference":     func(o *Op) { o.Update.Ref = "" },
		"pinned reference":      func(o *Op) { o.Update.Made += "@" + iid("b") },
		"invalid reference":     func(o *Op) { o.Update.Ref = "-a" },
		"lost previous tag":     func(o *Op) { o.Update.RefNamed = true; o.Update.Ref = "example.org/other:latest" },
		"invalid running image": func(o *Op) { o.Update.Running = "old" },
		"invalid candidate":     func(o *Op) { o.Update.Candidate = "candidate" },
		"same image":            func(o *Op) { o.Update.Candidate = o.Update.Running },
		"missing undo":          func(o *Op) { o.Undo = nil },
		"missing backup":        func(o *Op) { o.Update.CopiesComplete = false },
		"partial restore":       func(o *Op) { o.Update.Restored = map[string]RestoredContainer{"sonarr": {}} },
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

func TestRecoveryHoldsGateUntilLaterTinyauthOpIsExamined(t *testing.T) {
	e, _, _, g := plumbingFixture(t, "tinyauth")
	first, err := e.newOp("apply_settings", "homepage", catalog.Settings{}, Root)
	must(t, err)
	next, err := e.newOp("update", "tinyauth", catalog.Settings{}, Root)
	must(t, err)
	pendingUpdateRecord(t, e, next)
	next.State = "rollback_failed"
	must(t, e.save(next))
	e.failSave = func(*Op) error { return errors.New("full disk") }
	if errs := e.RecoverAtStart(t.Context()); len(errs) != 1 || !e.unsavedIs(first.ID) || !g.journalUnreadable {
		t.Fatalf("startup left the gate open before checking Tinyauth: %v", errs)
	}
	e.failSave = nil
	if errs := e.RecoverAtStart(t.Context()); len(errs) != 1 || g.journalUnreadable || !g.isSuspended() {
		t.Fatalf("a complete pass should keep only the Tinyauth hold: %v", errs)
	}
}

func TestRecoveryValidatesBothServicesAndTheirBackupsBeforeActing(t *testing.T) {
	e, d, _, root, old := copyFixture(t)
	migrate(t, root, d)
	e.crash = func(step string) bool { return step == "phase "+phaseProbing }
	op, err := updateOf(t, e, "sonarr")
	if !errors.Is(err, errCrash) || !op.Update.CopiesComplete {
		t.Fatalf("expected a crash after the complete backup: %v", err)
	}
	e.crash = nil
	record := filepath.Join(e.opDir(op.ID), "op.json")
	original := read(t, record)
	calls := len(d.calls)
	db := filepath.Join(root, "sonarr4k", "sonarr.db")
	for name, edit := range map[string]func(*UpdateRun){
		"lost service":      func(u *UpdateRun) { u.Entry.Services = u.Entry.Services[:1] },
		"duplicate service": func(u *UpdateRun) { u.Entry.Services[1] = "sonarr" },
		"lost stop":         func(u *UpdateRun) { delete(u.Stopped, "sonarr4k") },
		"lost container":    func(u *UpdateRun) { delete(u.Containers, "sonarr4k") },
		"lost probe":        func(u *UpdateRun) { delete(u.Entry.Probes, "sonarr4k") },
		"lost folder":       func(u *UpdateRun) { delete(u.Folders, "sonarr4k") },
		"lost database": func(u *UpdateRun) {
			u.Copies = slices.DeleteFunc(u.Copies, func(c CopiedFile) bool {
				return c.Service == "sonarr4k" && c.Rel == "sonarr.db"
			})
		},
		"duplicate file": func(u *UpdateRun) { u.Copies = append(u.Copies, u.Copies[0]) },
		"wrong checksum": func(u *UpdateRun) { u.Copies[0].SHA256 = strings.Repeat("0", 64) },
		"missing copy":   func(u *UpdateRun) { u.Copies[0].Rel = "missing.db" },
	} {
		t.Run(name, func(t *testing.T) {
			var bad Op
			must(t, json.Unmarshal([]byte(original), &bad))
			edit(bad.Update)
			must(t, e.save(&bad))
			before := read(t, record)
			for _, recover := range []func() []error{
				func() []error { return e.RecoverAtStart(t.Context()) },
				func() []error { return e.RecoverRestoreAgain(t.Context(), op.ID) },
			} {
				if errs := recover(); len(errs) != 1 || len(d.calls) != calls || read(t, record) != before || read(t, db) != "v2 sonarr4k" {
					t.Fatalf("unsafe recovery: %v", errs)
				}
			}
		})
	}
	must(t, os.WriteFile(record, []byte(original), 0o600))
	if errs := e.RecoverNow(t.Context()); len(errs) != 0 {
		t.Fatalf("after repair: %v", errs)
	}
	for _, svc := range op.Update.Entry.Services {
		if d.container(svc).id != old || read(t, filepath.Join(root, svc, "sonarr.db")) != "v1 "+svc {
			t.Fatalf("%s wasn't restored after repair", svc)
		}
	}
}

func TestRecoveryAcceptsEmptyLegacyBackup(t *testing.T) {
	e, d, _, root, old := copyFixture(t)
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		for _, file := range []string{"config.xml", "logs.db", "sonarr.db", "sonarr.db-wal"} {
			must(t, os.Remove(filepath.Join(root, svc, file)))
		}
	}
	migrate(t, root, d)
	e.crash = func(step string) bool { return step == "phase "+phaseProbing }
	op, err := updateOf(t, e, "sonarr")
	if !errors.Is(err, errCrash) || !op.Update.CopiesComplete || len(op.Update.Copies) != 0 {
		t.Fatalf("expected a complete empty backup: %v", err)
	}
	e.crash = nil
	op.Update.Containers = nil
	op.Update.Stopped = nil
	must(t, e.save(&op))
	if errs := e.RecoverNow(t.Context()); len(errs) != 0 {
		t.Fatal(errs)
	}
	for _, svc := range op.Update.Entry.Services {
		if _, err := os.Stat(filepath.Join(root, svc, "sonarr.db")); !os.IsNotExist(err) || d.container(svc).id != old {
			t.Fatalf("%s didn't recover to its initial empty state: %v", svc, err)
		}
	}
}

func TestRecoveryRejectsDamagedTinyauthProbeBeforeOpeningGate(t *testing.T) {
	e, d, _, g := plumbingFixture(t, "tinyauth")
	op, err := e.newOp("update", "tinyauth", catalog.Settings{}, Root)
	must(t, err)
	pendingUpdateRecord(t, e, op)
	op.State = "rollback_failed"
	op.Update.Entry.Probes[op.App] = probeRunning
	must(t, e.save(op))
	calls := len(d.calls)
	if errs := e.RecoverAtStart(t.Context()); len(errs) != 1 || !g.journalUnreadable || len(d.calls) != calls {
		t.Fatalf("a damaged probe bypassed Tinyauth recovery: %v", errs)
	}
	op.Update.Entry.Probes[op.App] = UpdateProbe{Kind: probeTinyauth, Path: tinyauthHealth}
	must(t, e.save(op))
	if errs := e.RecoverAtStart(t.Context()); len(errs) != 1 || g.journalUnreadable || !g.isSuspended() {
		t.Fatalf("repaired journal lost the pending Tinyauth hold: %v", errs)
	}
}

func TestRecoveryVerifiesEachSettingsFolderBeforeRestore(t *testing.T) {
	for _, scenario := range []string{"swapped folders", "changed mount", "no containers", "forced restore"} {
		t.Run(scenario, func(t *testing.T) {
			e, d, _, root, _ := copyFixture(t)
			migrate(t, root, d)
			e.crash = func(step string) bool { return step == "phase "+phaseProbing }
			op, err := updateOf(t, e, "sonarr")
			if !errors.Is(err, errCrash) || !op.Update.CopiesComplete {
				t.Fatalf("expected a crash after the complete backup: %v", err)
			}
			e.crash = nil
			folders := op.Update.Folders
			if scenario == "changed mount" {
				d.mounts["sonarr4k"] = d.mounts["sonarr"]
			} else {
				folders["sonarr"], folders["sonarr4k"] = folders["sonarr4k"], folders["sonarr"]
			}
			if scenario == "no containers" {
				delete(d.containers, "sonarr")
				delete(d.containers, "sonarr4k")
			}
			if scenario == "forced restore" {
				op.Update.Restored = map[string]RestoredContainer{"sonarr": {}, "sonarr4k": {}}
			}
			must(t, e.save(&op))
			var errs []error
			if scenario == "forced restore" {
				errs = e.RecoverRestoreAgain(t.Context(), op.ID)
			} else {
				errs = e.RecoverAtStart(t.Context())
			}
			if len(errs) != 1 || !strings.Contains(errs[0].Error(), "settings folder") {
				t.Fatalf("didn't refuse a mismatched restore: %v", errs)
			}
			stored, _, err := e.OpByID(op.ID)
			must(t, err)
			if stored.State == "rolled_back" || len(stored.Update.SetAside) != 0 || len(stored.Update.Restored) != len(op.Update.Restored) {
				t.Fatalf("mismatched restore changed the operation: %+v", stored.Update)
			}
			for _, svc := range op.Update.Entry.Services {
				if read(t, filepath.Join(root, svc, "sonarr.db")) != "v2 "+svc {
					t.Fatalf("%s's database changed", svc)
				}
				if scenario != "no containers" && !d.container(svc).running {
					t.Fatalf("%s was stopped before its restore target was verified", svc)
				}
			}
		})
	}
}

func TestRecoveryRejectsOrphanedAndLinkedJournalEntries(t *testing.T) {
	for _, scenario := range []string{"orphaned backup", "linked folder", "linked record"} {
		t.Run(scenario, func(t *testing.T) {
			e, d, _, g := plumbingFixture(t, "tinyauth")
			dir := e.opDir("interrupted")
			must(t, os.MkdirAll(dir, 0o700))
			if errs := e.RecoverAtStart(t.Context()); len(errs) != 0 {
				t.Fatalf("empty operation folder: %v", errs)
			}
			switch scenario {
			case "orphaned backup":
				must(t, os.MkdirAll(filepath.Join(dir, "copies"), 0o700))
				must(t, os.WriteFile(filepath.Join(dir, "copies", "active.db"), []byte("backup"), 0o600))
			case "linked folder":
				must(t, os.Symlink(dir, e.opDir("alias")))
			case "linked record":
				file := filepath.Join(t.TempDir(), "original")
				must(t, os.WriteFile(file, []byte(`{"id":"interrupted","app":"tinyauth","kind":"update","state":"done"}`), 0o600))
				must(t, os.Symlink(file, filepath.Join(dir, "op.json")))
			}
			calls := len(d.calls)
			if errs := e.RecoverAtStart(t.Context()); len(errs) != 1 || !g.journalUnreadable || len(d.calls) != calls || e.ready() == nil {
				t.Fatalf("inconsistent journal accepted: %v", errs)
			}
		})
	}
}

// pendingUpdateRecord supplies the image and undo fields recorded before
// the first tag change in tests that construct a journal directly.
func pendingUpdateRecord(t *testing.T, e *Engine, op *Op) {
	t.Helper()
	entry, ok, err := e.Entry(op.App)
	if err != nil || !ok {
		t.Fatalf("fixture entry %s: %v", op.App, err)
	}
	ref := "example.com/" + op.App + ":latest"
	op.Update = &UpdateRun{
		Entry: entry, Ref: ref, Made: ref, Running: iid("a"), Candidate: iid("b"),
		Phase: phaseTagged, Rollback: rollbackTag(op.App, op.ID),
	}
	op.Undo = []Undo{{Kind: "put_back", App: op.App}}
}

func TestRecoveryRejectsIncompleteAndOverlappingTinyauthOperations(t *testing.T) {
	e, d, _, g := plumbingFixture(t, "tinyauth")
	op, err := e.newOp("update", "tinyauth", catalog.Settings{}, Root)
	must(t, err)
	calls := len(d.calls)
	check := func() {
		t.Helper()
		if errs := e.RecoverAtStart(t.Context()); len(errs) != 1 || !g.journalUnreadable || len(d.calls) != calls {
			t.Fatalf("unsafe Tinyauth journal allowed recovery: %v", errs)
		}
	}
	op.State = "rollback_failed"
	must(t, e.save(op))
	check()
	pendingUpdateRecord(t, e, op)
	op.Update.Phase, op.Undo = "", nil
	must(t, e.save(op))
	check()
	pendingUpdateRecord(t, e, op)
	must(t, e.save(op))
	next, err := e.newOp("apply_settings", "tinyauth", catalog.Settings{}, Root)
	must(t, err)
	next.Apply = &ApplyRun{Entry: op.Update.Entry, Running: op.Update.Running, Made: op.Update.Made}
	next.Undo = []Undo{{Kind: "settings_up", App: next.App}}
	must(t, e.save(next))
	check()
	if got, _, err := e.OpByID(next.ID); err != nil || got.State != "running" {
		t.Fatalf("overlapping settings operation changed: %v (%s)", err, got.State)
	}
}

func TestRecoveryChecksProtectedProbeEndpoints(t *testing.T) {
	e, _, _ := updFixture(t)
	for _, tc := range []struct {
		name  string
		probe UpdateProbe
		valid bool
	}{
		{"tinyauth", UpdateProbe{Kind: probeTinyauth, Path: "/api/healthcheck"}, true},
		{"tinyauth", UpdateProbe{Kind: probeTinyauth, Path: tinyauthHealth}, true},
		{"tinyauth", UpdateProbe{Kind: probeTinyauth, Path: "/"}, false},
		{"tinyauth", UpdateProbe{Kind: probeTinyauth, Port: 9999, Path: tinyauthHealth}, false},
		{"wg-easy", UpdateProbe{Kind: probeFront, Port: 51821}, true},
		{"wg-easy", UpdateProbe{Kind: probeFront}, false},
		{"wg-easy", UpdateProbe{Kind: probeFront, Port: 51820}, false},
	} {
		entry, _, err := e.Entry(tc.name)
		must(t, err)
		entry.Probes[tc.name] = tc.probe
		if entry.validRecoveryServices() != tc.valid {
			t.Errorf("%s probe %+v: expected valid=%v", tc.name, tc.probe, tc.valid)
		}
	}
}

func TestRecoveryKeepsInterruptedTinyauthSettingsClosed(t *testing.T) {
	for _, superseded := range []bool{false, true} {
		e, d, _, g := plumbingFixture(t, "tinyauth")
		op, err := e.newOp("apply_settings", "tinyauth", catalog.Settings{}, Root)
		must(t, err)
		if superseded {
			entry, ok, err := e.Entry("tinyauth")
			if !ok || err != nil {
				t.Fatal("missing Tinyauth fixture")
			}
			op.Apply = &ApplyRun{Entry: entry, Running: iid("a"), Made: "example.com/tinyauth:latest"}
			op.Undo = []Undo{{Kind: "settings_up", App: op.App}}
			later, err := e.newOp("apply_settings", "tinyauth", catalog.Settings{}, Root)
			must(t, err)
			must(t, e.finish(later))
		}
		must(t, e.step(op, "made tinyauth's containers with their new settings"))
		calls := len(d.calls)
		errs := e.RecoverAtStart(t.Context())
		if len(errs) != 1 || len(d.calls) != calls || (superseded && !g.isSuspended()) || (!superseded && !g.journalUnreadable) {
			t.Fatalf("superseded=%v, incomplete settings allowed through: %v", superseded, errs)
		}
	}
}

func TestRecoveryAbandonSupersededInitialTinyauth(t *testing.T) {
	for _, kind := range []string{"apply_settings", "update"} {
		e, _, _, g := plumbingFixture(t, "tinyauth")
		op, err := e.newOp(kind, "tinyauth", catalog.Settings{}, Root)
		must(t, err)
		later, err := e.newOp(kind, "tinyauth", catalog.Settings{}, Root)
		must(t, err)
		must(t, e.finish(later))
		if errs := e.RecoverAtStart(t.Context()); len(errs) != 1 || !g.isSuspended() {
			t.Fatalf("%s missing superseded hold: %v", kind, errs)
		}
		must(t, e.Abandon(op.ID, "reviewed initial save"))
		if g.isSuspended() {
			t.Fatalf("%s still suspended after abandon", kind)
		}
	}
}
