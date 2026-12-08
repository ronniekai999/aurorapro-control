package engine

// Pins for container updates 1.2's review lows (PR #47; ClickUp's "tests, CI
// and the CLI" part): what the phase crash hook means, recover
// --restore-again on an op whose restored marks weren't saved, the owner a
// restore makes a folder again with, and the order a restore takes side
// files in.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// The crash hook at "phase <p>" (setPhase) comes before <p> is saved and
// before the command it names runs: the record on disk still reads the phase
// before it ("" before tagged), as TestARealCrashAtEachPhaseIsPutBackByRecover's
// "before <p>" subtests take it. Recover reads that phase (a put-back past
// tagged stops what runs first; one before copying never sees new_ran's
// copies), so a hook moved after the save would test other crashes than the
// ones the tests name.
func TestAPhaseCrashComesBeforeItsPhaseIsSaved(t *testing.T) {
	cases := []struct {
		phase string
		ran   func(e *Engine, d *updDocker, op Op, oldID string) string // what of the phase's own command ran ("" for nothing)
	}{
		{phaseTagged, func(_ *Engine, d *updDocker, _ Op, oldID string) string {
			if d.image("example.com/sonarr:latest") != oldID {
				return "the candidate was tagged onto its reference"
			}
			return ""
		}},
		{phaseStopping, func(_ *Engine, d *updDocker, _ Op, _ string) string {
			if d.callIndex([]string{"docker stop sonarr sonarr4k"}, "") >= 0 {
				return "its containers were stopped"
			}
			return ""
		}},
		{phaseCopying, func(e *Engine, _ *updDocker, op Op, _ string) string {
			if _, err := os.Lstat(filepath.Join(e.opDir(op.ID), "copies")); err == nil {
				return "a copy was taken"
			}
			return ""
		}},
		{phaseRecreating, func(_ *Engine, d *updDocker, _ Op, _ string) string {
			if d.callIndex([]string{"up -d --no-deps sonarr sonarr4k"}, "--dry-run") >= 0 {
				return "compose recreated its containers"
			}
			return ""
		}},
		{phase: phaseProbing},
	}
	order := []string{"", phaseTagged, phaseStopping, phaseCopying, phaseRecreating, phaseProbing}
	for _, c := range cases {
		t.Run("before "+c.phase, func(t *testing.T) {
			e, d, p, _, oldID := copyFixture(t)
			e.crash = func(step string) bool { return step == "phase "+c.phase }
			s := stateOf(t, e, "sonarr")
			var probedCandidate bool
			p.answer = func(_, _ string) error {
				// The precheck probes the running version, which is expected.
				if d.container("sonarr").id == s.Candidate || d.container("sonarr4k").id == s.Candidate {
					probedCandidate = true
				}
				return nil
			}
			op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
			e.crash = nil
			if !errors.Is(err, errCrash) {
				t.Fatalf("update: %v", err)
			}
			// A fresh engine on the same folders reads what was saved.
			saved, ok, err := New(e.StackDir, e.StateDir, d, nil).OpByID(op.ID)
			if err != nil || !ok {
				t.Fatalf("the op's record: %v %v", ok, err)
			}
			want := order[slices.Index(order, c.phase)-1]
			if saved.State != "running" || saved.Update == nil || saved.Update.Phase != want {
				t.Fatalf("saved %s at phase %q, want running at %q", saved.State, saved.Update.Phase, want)
			}
			if c.ran != nil {
				if what := c.ran(e, d, op, oldID); what != "" {
					t.Errorf("crashed before %s, but %s", c.phase, what)
				}
			}
			if probedCandidate {
				t.Errorf("crashed before %s, but the candidate was probed", c.phase)
			}
		})
	}
}

// recover --restore-again on an update whose put-back restored its copies
// but whose restored marks never reached the journal restores them again,
// as asked. Two ways the marks go unsaved: the engine killed at their save
// (the journal reads running, with no marks), and a save that failed (the
// journal can't be written: the engine keeps the op's ending, marks and all,
// in memory, and recover writes that first, so it must lose the marks too).
// Each time, the new version then writes to its restored database where the
// engine can't see it (its container stopped as the restore left it): what
// --restore-again is for.
func TestRestoreAgainRestoresAnOpWhoseRestoredMarksWerentSaved(t *testing.T) {
	cases := []struct {
		name string
		fail error // what the marks' save returns
	}{
		{"the engine killed at their save", errCrash},
		{"their save failed", errors.New("no space left on device")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, d, p, appdata, oldID := copyFixture(t)
			migrate(t, appdata, d)
			failNew(p, d, "sonarr")
			e.failSave = func(op *Op) error {
				if op.Update != nil && op.Update.Restored != nil {
					return c.fail
				}
				return nil
			}
			s := stateOf(t, e, "sonarr")
			op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
			e.failSave = nil
			if err == nil {
				t.Fatal("the update ended well")
			}
			if kept := e.unsavedIs(op.ID); kept != !errors.Is(c.fail, errCrash) {
				t.Fatalf("the ending kept in memory: %v", kept)
			}
			if disk, ok, err := New(e.StackDir, e.StateDir, d, nil).OpByID(op.ID); err != nil || !ok || disk.Update.Restored != nil || !disk.Update.CopiesComplete {
				t.Fatalf("the journal holds %+v (%v %v)", disk.Update, ok, err)
			}
			db := filepath.Join(appdata, "sonarr", "sonarr.db")
			if got := read(t, db); got != "v1 sonarr" {
				t.Fatalf("the put-back didn't restore it: %q", got)
			}
			if c := d.container("sonarr"); c.id != iid("e") || c.running {
				t.Fatalf("sonarr: %+v", c)
			}
			// The new version ran on the restored files where the engine
			// couldn't see it.
			must(t, os.WriteFile(db, []byte("the new version wrote, unseen"), 0o640))
			if errs := e.RecoverRestoreAgain(context.Background(), op.ID); len(errs) != 0 {
				t.Fatalf("recover: %v", errs)
			}
			got, _, _ := e.OpByID(op.ID)
			if got.State != "rolled_back" || read(t, db) != "v1 sonarr" {
				t.Errorf("%s, holding %q", got.State, read(t, db))
			}
			for _, svc := range []string{"sonarr", "sonarr4k"} {
				if c := d.container(svc); c.id != oldID || !c.running {
					t.Errorf("%s: %+v", svc, c)
				}
			}
		})
	}
}

// A folder the new version removed is made again with its recorded owner
// and group, as well as its mode (ensureDir's Fchown: the old version, as
// its PUID, may not be able to write to a folder of root's). Root alone can
// hand a folder to another user, so it runs as root, as CI's test job does
// (its own step needs this test's PASS line).
func TestARestoreMakesAFolderAgainWithItsRecordedOwner(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("handing a folder to another user needs root")
	}
	const uid, gid = 4242, 4343
	e, d, p, appdata, oldID := plexFixture(t)
	dir := filepath.Join(appdata, "plex")
	support := filepath.Join(dir, plexDB, "Plug-in Support")
	dbDir := filepath.Join(support, "Databases")
	for _, f := range []string{support, dbDir} {
		must(t, os.Chown(f, uid, gid))
	}
	must(t, os.Chmod(dbDir, 0o750))
	d.onUp = func(svcs []string) {
		if d.containers["plex"].id == oldID {
			return
		}
		must(t, os.RemoveAll(support))
	}
	failNew(p, d, "plex")
	s := stateOf(t, e, "plex")
	op, err := e.Update(context.Background(), "plex", s.Running, s.Candidate, Root, nil)
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	for f, mode := range map[string]os.FileMode{support: 0o755, dbDir: 0o750} {
		fi, err := os.Lstat(f)
		must(t, err)
		st := fi.Sys().(*syscall.Stat_t)
		if !fi.IsDir() || st.Uid != uid || st.Gid != gid || fi.Mode().Perm() != mode {
			t.Errorf("%s: a folder %v, %o %d:%d; want a folder, %o %d:%d", strings.TrimPrefix(f, dir+"/"), fi.IsDir(), fi.Mode().Perm(), st.Uid, st.Gid, mode, uid, gid)
		}
	}
	for _, f := range stackRows["plex"].Files {
		if got := read(t, filepath.Join(dir, f)); got != "v1" {
			t.Errorf("%s holds %q", f, got)
		}
	}
}

// A restore takes side files before their main files (restoreDir's
// sideFirst): what it sets aside (a database the copy lacks, here new.db,
// with its -wal) and what it writes back (sonarr.db and its -wal, both
// changed). A crash between the two leaves a main file with no side file of
// another version beside it: a restored sonarr.db opened with the new
// version's -wal would have it replayed onto it.
func TestARestoreTakesSideFilesBeforeTheirMainFiles(t *testing.T) {
	e, d, p, appdata, _ := copyFixture(t)
	lines := logLines(e)
	d.onUp = func(svcs []string) {
		for _, svc := range svcs {
			if d.containers[svc].id != iid("e") {
				continue
			}
			for name, body := range map[string]string{"sonarr.db": "v2 " + svc, "sonarr.db-wal": "wal of v2",
				"new.db": "new", "new.db-wal": "new wal"} {
				must(t, os.WriteFile(filepath.Join(appdata, svc, name), []byte(body), 0o640))
			}
		}
	}
	failNew(p, d, "sonarr")
	s := stateOf(t, e, "sonarr")
	op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	at := func(svc, name string) int {
		t.Helper()
		for i, l := range *lines {
			if strings.HasPrefix(l, "✓ set aside "+svc+"'s "+name+" as ") {
				return i
			}
		}
		t.Fatalf("%s's %s was never set aside: %q", svc, name, *lines)
		return -1
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		for _, main := range []string{"new.db", "sonarr.db"} {
			if side, m := at(svc, main+"-wal"), at(svc, main); side > m {
				t.Errorf("%s's %s was set aside (line %d) before its -wal (line %d)", svc, main, m, side)
			}
		}
		if got := read(t, filepath.Join(appdata, svc, "sonarr.db-wal")); got != "wal "+svc {
			t.Errorf("%s's -wal holds %q", svc, got)
		}
	}
}
