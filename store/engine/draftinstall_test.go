package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

var ronnie = Who{Via: "page", UID: 990, Name: "ronnie"}

// fakeDigest is an image digest, obviously fake.
const fakeDigest = "sha256:" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// draftImage is docker image inspect's answer for a draft's image.
func draftImage(name, version string) string {
	return `["lscr.io/linuxserver/` + name + `@` + fakeDigest + `"]` + "\n" + `{"build_version":"Linuxserver.io version: x","org.opencontainers.image.version":"` + version + `"}` + "\n"
}

// installDraft reviews a draft and installs it as reviewed, from the page.
func (w *world) installDraft(id string, c catalog.Choices) (Op, Review, error) {
	w.t.Helper()
	r, err := w.e.ReviewDraft(w.t.Context(), id, c, nil)
	if err != nil {
		return Op{}, Review{}, err
	}
	op, err := w.e.InstallDraft(context.Background(), id, c, nil, r.Hash, ronnie, nil)
	return op, r, err
}

func (w *world) draftState(id string) string {
	w.t.Helper()
	ds, err := w.e.Drafts()
	must(w.t, err)
	for _, d := range ds {
		if d.ID == id {
			return d.State
		}
	}
	w.t.Fatalf("no draft %s", id)
	return ""
}

// A draft installs as reviewed: its op and record carry its draft id, port
// and choices, the op the pulled image's digest and version and that it
// made the settings folder; its front page is its health check. Installed,
// it can't be discarded, reviewed again or proposed again; undone from its
// record alone (its draft's file gone), it's undone, and a new draft for
// the same App ID may use the folder it made.
func TestADraftIsInstalledAndUndone(t *testing.T) {
	w := newWorld(t)
	w.run.image = draftImage("freshrss", "1.30.4-ls331")
	sd, err := w.e.Propose(freshRSSDraft(), ProposerLumi)
	must(t, err)
	op, r, err := w.installDraft(sd.ID, catalog.Choices{LibraryWrite: true})
	if err != nil || op.State != "done" {
		t.Fatalf("install: %v %+v", err, op)
	}
	if op.Draft != sd.ID || op.HostPort != 9100 || !op.Choices.LibraryWrite || !op.MadeAppData || op.ImageDigest != fakeDigest || op.ImageVersion != "1.30.4-ls331" || op.By != ronnie {
		t.Errorf("op: %+v", op)
	}
	if w.probe.frontCalls == 0 || w.probe.frontCalls != w.probe.healthCalls {
		t.Errorf("health checks: %d front page of %d", w.probe.frontCalls, w.probe.healthCalls)
	}
	// The record is what the review showed (but for the time and the op).
	var shown, written map[string]any
	must(t, json.Unmarshal([]byte(strings.Join(fileNamed(t, r, "store.json").Lines, "\n")), &shown))
	b, err := os.ReadFile(w.path("apps/freshrss/store.json"))
	must(t, err)
	must(t, json.Unmarshal(b, &written))
	for _, k := range []string{"installed", "op"} {
		delete(shown, k)
		delete(written, k)
	}
	if !reflect.DeepEqual(shown, written) {
		t.Errorf("the record isn't the one reviewed:\nshown   %v\nwritten %v", shown, written)
	}
	if !strings.Contains(string(b), `"draft": "`+sd.ID+`"`) || !w.exists(filepath.Join(w.appdata, "freshrss")) {
		t.Errorf("record: %s", b)
	}
	if st := w.draftState(sd.ID); st != DraftInstalled {
		t.Errorf("state %s", st)
	}
	if err := w.e.Discard(sd.ID, ronnie); reasonOf(err) != ReasonDraftInstalled {
		t.Errorf("discard of an installed draft: %v", err)
	}
	if _, err := w.e.ReviewDraft(t.Context(), sd.ID, catalog.Choices{}, nil); reasonOf(err) != ReasonDraftInstalled {
		t.Errorf("review of an installed draft: %v", err)
	}
	if _, err := w.e.Propose(freshRSSDraft(), ProposerLumi); reasonOf(err) != ReasonDraftLive {
		t.Errorf("a second draft for an installed one: %v", err)
	}
	// Undo, from the record alone.
	must(t, os.Remove(w.e.draftPath(sd.ID)))
	if op, err := w.e.Remove(context.Background(), "freshrss", ronnie, nil); err != nil || op.State != "done" {
		t.Fatalf("undo: %v %+v", err, op)
	}
	// The file back (as from a backup): undone, not waiting.
	b0, _ := json.Marshal(sd)
	must(t, os.WriteFile(w.e.draftPath(sd.ID), b0, 0o600))
	if st := w.draftState(sd.ID); st != DraftUndone {
		t.Errorf("state after undo %s", st)
	}
	if _, err := w.e.ReviewDraft(t.Context(), sd.ID, catalog.Choices{}, nil); reasonOf(err) != ReasonDraftUndone {
		t.Errorf("review of an undone draft: %v", err)
	}
	if f, ok, err := w.e.Lookup("freshrss"); ok || err != nil {
		t.Errorf("an undone draft is found: %+v %v", f, err)
	}
	// Proposed again: its review takes the folder the first install made.
	sd2, err := w.e.Propose(freshRSSDraft(), ProposerLumi)
	must(t, err)
	r2, err := w.e.ReviewDraft(t.Context(), sd2.ID, catalog.Choices{}, nil)
	must(t, err)
	if !r2.OK || !r2.AppDataKept {
		t.Errorf("a new draft over the folder a draft install made: %+v", r2.Checks)
	}
	if op, _, err := w.installDraft(sd2.ID, catalog.Choices{}); err != nil || op.State != "done" || op.MadeAppData {
		t.Errorf("installed again: %v %+v", err, op)
	}
}

// Only the page installs a draft (D2), only as reviewed, and only while
// it's waiting.
func TestADraftsInstallRefuses(t *testing.T) {
	w := newWorld(t)
	sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	r, err := w.e.ReviewDraft(t.Context(), sd.ID, catalog.Choices{}, nil)
	must(t, err)
	if _, err := w.e.InstallDraft(context.Background(), sd.ID, catalog.Choices{}, nil, r.Hash, Root, nil); err == nil || !strings.Contains(err.Error(), "Store page only") {
		t.Errorf("root's install: %v", err)
	}
	if _, err := w.e.InstallDraft(context.Background(), sd.ID, catalog.Choices{StackNetwork: true}, nil, r.Hash, ronnie, nil); err == nil || !strings.Contains(err.Error(), "review it again") {
		t.Errorf("other choices than reviewed: %v", err)
	}
	must(t, w.e.Discard(sd.ID, ronnie))
	if _, err := w.e.InstallDraft(context.Background(), sd.ID, catalog.Choices{}, nil, r.Hash, ronnie, nil); reasonOf(err) != ReasonDraftDiscarded {
		t.Errorf("a draft discarded after its review: %v", err)
	}
	if w.exists(w.path("apps/freshrss")) || w.exists(filepath.Join(w.appdata, "freshrss")) {
		t.Error("a refused install left something")
	}
}

// A discard while an install runs is refused (it needs the op lock), and the
// install goes on.
func TestADiscardDuringADraftsInstallIsBusy(t *testing.T) {
	w := newWorld(t)
	sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	var discardErr error
	w.probe.onHealth = func(n int) error {
		if n == 1 {
			discardErr = w.e.Discard(sd.ID, ronnie)
		}
		return nil
	}
	if op, _, err := w.installDraft(sd.ID, catalog.Choices{}); err != nil || op.State != "done" {
		t.Fatalf("install: %v %+v", err, op)
	}
	if !errors.Is(discardErr, ErrBusy) {
		t.Errorf("discard during the install: %v", discardErr)
	}
	if st := w.draftState(sd.ID); st != DraftInstalled {
		t.Errorf("state %s", st)
	}
}

// A failed install is put back and leaves the draft waiting, so it can be
// tried again, over the folder it made.
func TestAFailedDraftInstallIsTriedAgain(t *testing.T) {
	w := newWorld(t)
	sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	w.probe.healthErr = errors.New("answered 404")
	op, _, err := w.installDraft(sd.ID, catalog.Choices{})
	if err == nil || op.State != "rolled_back" || !op.MadeAppData {
		t.Fatalf("a failing front page: %v %+v", err, op)
	}
	if st := w.draftState(sd.ID); st != DraftWaiting {
		t.Errorf("state after a failed install %s", st)
	}
	if w.exists(w.path("apps/freshrss/store.json")) || !w.exists(filepath.Join(w.appdata, "freshrss")) {
		t.Error("put back: the record stays, or the folder went")
	}
	w.probe.healthErr = nil
	if op, _, err := w.installDraft(sd.ID, catalog.Choices{}); err != nil || op.State != "done" {
		t.Fatalf("tried again: %v %+v", err, op)
	}
}

// A crash at any step is put back by the restarted engine's Recover, the
// draft is waiting again, and installs.
func TestRecoverAfterACrashInADraftsInstall(t *testing.T) {
	for _, at := range []string{"Made ", "Wrote apps/", "Image ready", "Started container", "Health check passed", "Caddy route added", "answers, behind Tinyauth"} {
		t.Run(at, func(t *testing.T) {
			w := newWorld(t)
			sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
			must(t, err)
			w.e.crash = func(step string) bool { return strings.HasPrefix(step, at) || strings.Contains(step, at) }
			if _, _, err := w.installDraft(sd.ID, catalog.Choices{}); !errors.Is(err, errCrash) {
				t.Fatalf("no crash: %v", err)
			}
			w.e.crash = nil
			if st := w.draftState(sd.ID); st != DraftInstalling {
				t.Errorf("state after the crash %s", st)
			}
			if errs := w.e.Recover(context.Background()); len(errs) != 0 {
				t.Fatal(errs)
			}
			if st := w.draftState(sd.ID); st != DraftWaiting {
				t.Errorf("state after recovery %s", st)
			}
			if op, _, err := w.installDraft(sd.ID, catalog.Choices{}); err != nil || op.State != "done" {
				t.Fatalf("install after recovery: %v %+v", err, op)
			}
		})
	}
}

// What the image says is recorded only when it holds to its rule; anything
// else is recorded as absent, with a warning, and the install goes on.
func TestADraftsImageIsRecordedOnlyWhenItHoldsToItsRule(t *testing.T) {
	for name, c := range map[string]struct {
		image           string
		digest, version string
	}{
		"both":                 {draftImage("freshrss", "1.30.4-ls331"), fakeDigest, "1.30.4-ls331"},
		"a version with space": {draftImage("freshrss", "1.30 beta"), fakeDigest, ""},
		"another image's":      {strings.Replace(draftImage("freshrss", "1"), "linuxserver/freshrss@", "linuxserver/other@", 1), "", "1"},
		"a short digest":       {strings.Replace(draftImage("freshrss", "1"), fakeDigest, "sha256:abc", 1), "", "1"},
		"nothing":              {"", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.run.image = c.image
			sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
			must(t, err)
			op, _, err := w.installDraft(sd.ID, catalog.Choices{})
			if err != nil || op.State != "done" || op.ImageDigest != c.digest || op.ImageVersion != c.version {
				t.Fatalf("%v %+v", err, op)
			}
			want := 0
			for _, absent := range []bool{c.digest == "", c.version == ""} {
				if absent {
					want++
				}
			}
			if len(op.Warnings) != want {
				t.Errorf("warnings %q", op.Warnings)
			}
		})
	}
}

// A hand-made app's health check stays its exact path's 200: no front page.
func TestACatalogAppsHealthCheckIsNotTheFrontPage(t *testing.T) {
	w := newWorld(t)
	if _, err := w.install(); err != nil {
		t.Fatal(err)
	}
	if w.probe.healthCalls == 0 || w.probe.frontCalls != 0 {
		t.Errorf("%d health checks, %d front page", w.probe.healthCalls, w.probe.frontCalls)
	}
}

// A draft's journal state, from ops alone: running and a failed put-back
// are installing; done is undone unless a record names it (installed);
// rolled back and abandoned leave it to its file. Other ops never count.
func TestJournalStates(t *testing.T) {
	w := newWorld(t)
	op := func(kind, draft, state string) {
		t.Helper()
		o, err := w.e.newOp(kind, "freshrss", catalog.Settings{Subdomain: "freshrss", Group: "Run the server"}, Root)
		must(t, err)
		o.Draft, o.State = draft, state
		must(t, w.e.save(o))
	}
	op("install", "d-running", "running")
	op("install", "d-failed", "rollback_failed")
	op("install", "d-done", "done")
	op("install", "d-back", "rolled_back")
	op("install", "d-abandoned", "abandoned")
	op("remove", "d-remove", "running")
	op("install", "d-installed", "done")
	w.installedDraftRecord("freshrss", "d-installed", 9100, catalog.Choices{})
	js, err := w.e.journalStates()
	must(t, err)
	want := map[string]string{"d-running": DraftInstalling, "d-failed": DraftInstalling, "d-done": DraftUndone, "d-installed": DraftInstalled}
	if !reflect.DeepEqual(js, want) {
		t.Errorf("got %v\nwant %v", js, want)
	}
}

// A settings folder that turns up after the review's check, during the
// install's own review, isn't taken: the install is put back, and the folder
// (not the Store's) is left as it is, never vouched for.
func TestAFolderThatTurnsUpDuringTheInstallIsNotTaken(t *testing.T) {
	w := newWorld(t)
	sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	r, err := w.e.ReviewDraft(t.Context(), sd.ID, catalog.Choices{}, nil)
	must(t, err)
	folder := filepath.Join(w.appdata, "freshrss")
	w.run.onRun = func(cmd string) error {
		if strings.Contains(cmd, "caddy validate") && !w.exists(folder) {
			_ = os.Mkdir(folder, 0o755) // during the install's own review, after its folder check
		}
		return nil
	}
	op, err := w.e.InstallDraft(context.Background(), sd.ID, catalog.Choices{}, nil, r.Hash, ronnie, nil)
	if err == nil || op.MadeAppData || !w.exists(folder) || w.exists(w.path("apps/freshrss/store.json")) {
		t.Fatalf("a folder that turned up: %v %+v", err, op)
	}
	if st := w.draftState(sd.ID); st != DraftWaiting {
		t.Errorf("state %s", st)
	}
}

// The cap counts waiting drafts only: an installed one doesn't take a slot.
func TestAnInstalledDraftTakesNoWaitingSlot(t *testing.T) {
	w := newWorld(t)
	sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	if op, _, err := w.installDraft(sd.ID, catalog.Choices{}); err != nil || op.State != "done" {
		t.Fatalf("install: %v %+v", err, op)
	}
	for i := 0; i < MaxWaitingDrafts; i++ {
		if _, err := w.e.Propose(draftOf(fmt.Sprintf("app-%d", i)), ProposerRoot); err != nil {
			t.Fatalf("waiting draft %d: %v", i+1, err)
		}
	}
	if _, err := w.e.Propose(draftOf("one-more"), ProposerRoot); reasonOf(err) != ReasonDraftsFull {
		t.Errorf("past the cap: %v", err)
	}
}
