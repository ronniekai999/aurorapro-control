package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A whole-folder entry (AutoKuma's row, a draft's, a desktop's without
// .cache) whose folder holds more than 2 GiB to copy is refused at its
// update's rule 4.1. The check says so up front (Ronnie, Dec 6): the entry
// reads update as before, marked TooBig, so the Updates tab offers no
// button for it.
func tooBigFixture(t *testing.T, size int64) (*Engine, *updDocker) {
	t.Helper()
	e, d, reg := updFixture(t)
	appdata := t.TempDir()
	env := "APPDATA=" + appdata + "\nDATA_ROOT=/data\nDOMAIN=example.com\nPUID=1000\nPGID=1000\nSTACK_TZ=America/Indiana/Indianapolis\n"
	must(t, os.WriteFile(filepath.Join(e.StackDir, ".env"), []byte(env), 0o644))
	dir := filepath.Join(appdata, "autokuma")
	must(t, os.MkdirAll(dir, 0o755))
	f, err := os.Create(filepath.Join(dir, "monitors.db"))
	must(t, err)
	must(t, f.Truncate(size)) // sparse
	must(t, f.Close())
	d.mounts = map[string]string{"autokuma": `[{"Type":"bind","Source":"` + dir + `","Destination":"/data"}]`}
	ref := "example.com/autokuma:latest"
	reg.digests[ref] = dg("b")
	d.pulls["example.com/autokuma@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	return e, d
}

func TestTheCheckMarksAWholeFolderTooBigToUpdate(t *testing.T) {
	e, _ := tooBigFixture(t, wholeLimit+1)
	s := stateOf(t, e, "autokuma")
	if s.State != StateUpdate || s.Candidate != iid("e") || !s.TooBig {
		t.Fatalf("autokuma, over 2 GiB: %+v", s)
	}
}

func TestTheCheckLeavesAWholeFolderUnderTheLimitUnmarked(t *testing.T) {
	e, _ := tooBigFixture(t, 1<<20)
	if s := stateOf(t, e, "autokuma"); s.State != StateUpdate || s.TooBig {
		t.Fatalf("autokuma, 1 MiB: %+v", s)
	}
	// An entry whose row names files, not its whole folder, is never measured.
	if s := stateOf(t, e, "homepage"); s.TooBig {
		t.Errorf("homepage: %+v", s)
	}
}
