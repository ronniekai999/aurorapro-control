package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// freshRSSDraft is LinuxServer's FreshRSS as a proposer would send it.
func freshRSSDraft() catalog.Draft {
	return catalog.Draft{Image: "freshrss", Summary: "A free, self-hostable aggregator for RSS feeds.",
		Category: "RSS", Version: "1.30.4-ls331", Built: "2026-11-15", Port: 80, Volumes: []string{"/config"}}
}

func draftOf(image string) catalog.Draft {
	d := freshRSSDraft()
	d.Image = image
	return d
}

func reasonOf(err error) string {
	if de, ok := IsDraftError(err); ok {
		return de.Reason
	}
	return ""
}

func TestAProposedDraftIsKeptRootsAloneAndListed(t *testing.T) {
	w := newWorld(t)
	sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	if err != nil {
		t.Fatal(err)
	}
	if !draftIDRE.MatchString(sd.ID) || !strings.HasSuffix(sd.ID, "-freshrss") {
		t.Errorf("draft id %q", sd.ID)
	}
	for p, want := range map[string]os.FileMode{w.e.draftsDir(): 0o700, w.e.draftPath(sd.ID): 0o600} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != want {
			t.Errorf("%s: mode %v, want %v", p, fi.Mode().Perm(), want)
		}
	}
	ds, err := w.e.Drafts()
	if err != nil || len(ds) != 1 {
		t.Fatalf("drafts: %v %+v", err, ds)
	}
	if d := ds[0]; d.ID != sd.ID || d.App != "freshrss" || d.State != DraftWaiting || d.By != ProposerRoot || !d.Proposed.Equal(w.e.Now().UTC()) {
		t.Errorf("listed as %+v", d)
	}
	// A new engine (a restart) reads it back.
	e2 := New(w.stack, w.e.StateDir, w.run, w.probe)
	e2.Now = w.e.Now
	ds2, err := e2.Drafts()
	if err != nil || len(ds2) != 1 || ds2[0].ID != sd.ID || ds2[0].State != DraftWaiting {
		t.Fatalf("after a restart: %v %+v", err, ds2)
	}
}

// The file holds the draft as DecodeDraft read it, re-encoded: never the
// proposer's bytes, which Go reads case-insensitively, last key winning,
// and with folded letters (ſ for s).
func TestADraftIsStoredReEncoded(t *testing.T) {
	w := newWorld(t)
	raw := `{"IMAGE":"bazarr","image":"freshrss","ſummary":"A folded key.","Category":"RSS","version":"1.30.4-ls331","built":"2026-11-15","port":80,"volumes":["/config"]}`
	d, err := catalog.DecodeDraft(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	sd, err := w.e.Propose(d, ProposerRoot)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(w.e.draftPath(sd.ID))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, bad := range []string{"IMAGE", "bazarr", "ſummary", `"Category"`} {
		if strings.Contains(s, bad) {
			t.Errorf("the stored draft holds %q:\n%s", bad, s)
		}
	}
	for _, want := range []string{`"image": "freshrss"`, `"summary": "A folded key."`, `"category": "RSS"`} {
		if !strings.Contains(s, want) {
			t.Errorf("the stored draft lacks %s:\n%s", want, s)
		}
	}
}

func TestProposeRefuses(t *testing.T) {
	w := newWorld(t)
	if _, err := w.e.Propose(draftOf("bazarr"), ProposerRoot); reasonOf(err) != ReasonDraftInvalid {
		t.Errorf("a catalog app's name: %v", err)
	}
	if _, err := w.e.Propose(draftOf("sonarr"), ProposerRoot); reasonOf(err) != ReasonDraftInvalid {
		t.Errorf("a taken name: %v", err)
	}
	if _, err := w.e.Propose(freshRSSDraft(), "someone"); err == nil {
		t.Error("an unknown proposer")
	}
	if _, err := w.e.Propose(freshRSSDraft(), ProposerLumi); err != nil {
		t.Fatal(err)
	}
	if _, err := w.e.Propose(freshRSSDraft(), ProposerRoot); reasonOf(err) != ReasonDraftLive {
		t.Errorf("a second live draft for one app: %v", err)
	}
	if ds, _ := w.e.Drafts(); len(ds) != 1 {
		t.Errorf("refusals kept drafts: %+v", ds)
	}
}

func TestTheTenthWaitingDraftIsTheLast(t *testing.T) {
	w := newWorld(t)
	for i := range MaxWaitingDrafts {
		if _, err := w.e.Propose(draftOf(fmt.Sprintf("app%d", i)), ProposerRoot); err != nil {
			t.Fatalf("draft %d: %v", i, err)
		}
	}
	if _, err := w.e.Propose(draftOf("one-more"), ProposerRoot); reasonOf(err) != ReasonDraftsFull {
		t.Fatalf("an 11th: %v", err)
	}
	// A discarded draft doesn't count.
	ds, _ := w.e.Drafts()
	must(t, w.e.Discard(ds[0].ID, Root))
	if _, err := w.e.Propose(draftOf("one-more"), ProposerRoot); err != nil {
		t.Fatalf("after a discard: %v", err)
	}
}

// An expired draft is not live: it holds neither its name nor a place in
// the ten.
func TestAnExpiredDraftIsNotLive(t *testing.T) {
	w := newWorld(t)
	start := w.e.Now()
	for i := range MaxWaitingDrafts {
		if _, err := w.e.Propose(draftOf(fmt.Sprintf("app%d", i)), ProposerRoot); err != nil {
			t.Fatal(err)
		}
	}
	w.e.Now = func() time.Time { return start.Add(DraftLife + time.Minute) }
	ds, _ := w.e.Drafts()
	for _, d := range ds {
		if d.State != DraftExpired {
			t.Errorf("%s: %s after a week", d.ID, d.State)
		}
	}
	if _, err := w.e.Propose(draftOf("app0"), ProposerRoot); err != nil {
		t.Fatalf("the same app again, after its draft expired: %v", err)
	}
	if _, ok, _ := w.e.Lookup("app1"); ok {
		t.Error("an expired draft is found")
	}
	// Exactly a week is still waiting.
	w.e.Now = func() time.Time { return start.Add(DraftLife) }
	if f, ok, _ := w.e.Lookup("app1"); !ok || f.Draft == nil {
		t.Error("a draft is gone before its week is up")
	}
}

// Ids are never reused: the same app proposed at the same instant, after a
// discard, gets a new one.
func TestADraftIDIsNeverReused(t *testing.T) {
	w := newWorld(t)
	a, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	must(t, w.e.Discard(a.ID, Root))
	b, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	if a.ID == b.ID || !strings.HasSuffix(b.ID, "-2") {
		t.Fatalf("ids %q and %q", a.ID, b.ID)
	}
	ds, _ := w.e.Drafts()
	if len(ds) != 2 || ds[0].State != DraftDiscarded || ds[1].State != DraftWaiting {
		t.Fatalf("%+v", ds)
	}
}

func TestDiscard(t *testing.T) {
	w := newWorld(t)
	sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	page := Who{Via: "page", UID: 990, Name: "ronnie"}
	for _, c := range []struct {
		id, reason string
	}{{"nope", ReasonDraftUnknown}, {"../journal/x", ReasonDraftUnknown}, {strings.Replace(sd.ID, "freshrss", "grocy", 1), ReasonDraftUnknown}} {
		if err := w.e.Discard(c.id, page); reasonOf(err) != c.reason {
			t.Errorf("%q: %v", c.id, err)
		}
	}
	// An id that would climb out of the drafts folder is no draft, even with
	// a draft's file waiting where it would land.
	b0, _ := os.ReadFile(w.e.draftPath(sd.ID))
	outside := filepath.Join(w.e.StateDir, "outside.json")
	must(t, os.WriteFile(outside, b0, 0o600))
	if err := w.e.Discard("../outside", page); reasonOf(err) != ReasonDraftUnknown {
		t.Errorf("a climbing id: %v", err)
	}
	if b1, _ := os.ReadFile(outside); string(b1) != string(b0) {
		t.Error("a climbing id changed a file outside the drafts folder")
	}
	if err := w.e.Discard(sd.ID, Who{Via: "page", UID: 990, Name: "a b"}); err == nil {
		t.Error("a bad name")
	}
	// Not while an op runs: a discard never lands inside an install.
	w.e.mu.Lock()
	if err := w.e.Discard(sd.ID, page); !errors.Is(err, ErrBusy) {
		t.Errorf("during an op: %v", err)
	}
	w.e.mu.Unlock()
	must(t, w.e.Discard(sd.ID, page))
	if err := w.e.Discard(sd.ID, page); reasonOf(err) != ReasonDraftDiscarded {
		t.Errorf("twice: %v", err)
	}
	// The name is kept in the file, for the record, and in no listing.
	b, _ := os.ReadFile(w.e.draftPath(sd.ID))
	var stored StoredDraft
	must(t, json.Unmarshal(b, &stored))
	if stored.DiscardedBy != page || stored.Discarded.IsZero() {
		t.Errorf("stored %+v", stored)
	}
	ds, _ := w.e.Drafts()
	j, _ := json.Marshal(ds)
	if strings.Contains(string(j), "ronnie") {
		t.Errorf("the listing shows who discarded it: %s", j)
	}
	if ds[0].State != DraftDiscarded {
		t.Errorf("state %s", ds[0].State)
	}
	if _, ok, _ := w.e.Lookup("freshrss"); ok {
		t.Error("a discarded draft is found")
	}
}

// Proposing takes no op lock: it works while an install runs.
func TestProposingWaitsForNoOp(t *testing.T) {
	w := newWorld(t)
	w.e.mu.Lock()
	defer w.e.mu.Unlock()
	done := make(chan error, 1)
	go func() { _, err := w.e.Propose(freshRSSDraft(), ProposerRoot); done <- err }()
	select {
	case err := <-done:
		must(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("propose waited for the op lock")
	}
}

// Proposals at once still keep one live draft per app and at most ten.
func TestProposalsAtOnceKeepTheLimits(t *testing.T) {
	w := newWorld(t)
	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := w.e.Propose(draftOf(fmt.Sprintf("app%d", i%15)), ProposerRoot)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	kept := 0
	for err := range errs {
		switch {
		case err == nil:
			kept++
		case reasonOf(err) != ReasonDraftLive && reasonOf(err) != ReasonDraftsFull:
			t.Errorf("unexpected: %v", err)
		}
	}
	ds, _ := w.e.Drafts()
	apps := map[string]bool{}
	for _, d := range ds {
		if apps[d.App] {
			t.Errorf("two drafts for %s", d.App)
		}
		apps[d.App] = true
	}
	if kept != MaxWaitingDrafts || len(ds) != MaxWaitingDrafts {
		t.Errorf("kept %d, listed %d, want %d", kept, len(ds), MaxWaitingDrafts)
	}
}

func TestLookupFindsCatalogAppsThenWaitingDrafts(t *testing.T) {
	w := newWorld(t)
	_, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	if f, ok, err := w.e.Lookup("bazarr"); err != nil || !ok || f.Draft != nil || f.App.ID != "bazarr" {
		t.Errorf("bazarr: %+v %v %v", f, ok, err)
	}
	if f, ok, err := w.e.Lookup("freshrss"); err != nil || !ok || f.Draft == nil || f.Draft.Draft.Image != "freshrss" {
		t.Errorf("freshrss: %+v %v %v", f, ok, err)
	}
	if _, ok, err := w.e.Lookup("grocy"); err != nil || ok {
		t.Errorf("grocy: %v %v", ok, err)
	}
	// A draft is reviewed and installed on the Store page only (D2): the
	// command line's review and install are refused, and a draft's tile
	// takes no key.
	if _, err := w.e.App("freshrss"); err == nil || !strings.Contains(err.Error(), "Store page") {
		t.Errorf("App(freshrss): %v", err)
	}
	if _, err := w.e.Review(t.Context(), "freshrss", catalog.Settings{Subdomain: "freshrss", Group: "Run the server"}); err == nil || !strings.Contains(err.Error(), "Store page") {
		t.Errorf("review: %v", err)
	}
	if _, err := w.e.SaveTileKey(t.Context(), "freshrss", "x", Root, nil); err == nil || !strings.Contains(err.Error(), "is a draft, whose tile takes no key") {
		t.Errorf("tile key: %v", err)
	}
	if _, err := w.e.App("grocy"); err == nil || !strings.Contains(err.Error(), "isn't in the Store's catalog") {
		t.Errorf("App(grocy): %v", err)
	}
}

// A draft folder holding a file under another draft's name is an error,
// not a draft that answers to a name it doesn't hold.
func TestAMisnamedDraftFileIsAnError(t *testing.T) {
	w := newWorld(t)
	sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	b, _ := os.ReadFile(w.e.draftPath(sd.ID))
	must(t, os.WriteFile(filepath.Join(w.e.draftsDir(), "20260101T000000000000000-grocy.json"), b, 0o600))
	if _, err := w.e.Drafts(); err == nil {
		t.Error("a misnamed file was read")
	}
}

// Discard marks the draft it was asked for, never the one a file holds under
// another id's name (one moved or restored by hand).
func TestADiscardMarksOnlyTheDraftItNames(t *testing.T) {
	w := newWorld(t)
	sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	b0, _ := os.ReadFile(w.e.draftPath(sd.ID))
	other := strings.Replace(sd.ID, "freshrss", "grocy", 1)
	must(t, os.WriteFile(w.e.draftPath(other), b0, 0o600))
	if err := w.e.Discard(other, Root); err == nil {
		t.Error("a file holding another id's draft was discarded")
	}
	if b1, _ := os.ReadFile(w.e.draftPath(sd.ID)); string(b1) != string(b0) {
		t.Error("discarding one id marked another's draft")
	}
}

// A draft's file appears whole or not at all: writeNew never writes over a
// file that's there, and what a crash in the middle leaves (a temporary
// file) is read by nothing.
func TestADraftIsWrittenWhole(t *testing.T) {
	w := newWorld(t)
	sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	b0, _ := os.ReadFile(w.e.draftPath(sd.ID))
	if err := writeNew(w.e.draftPath(sd.ID), []byte("{}"), 0o600); !errors.Is(err, fs.ErrExist) {
		t.Errorf("over a kept draft: %v", err)
	}
	if b1, _ := os.ReadFile(w.e.draftPath(sd.ID)); string(b1) != string(b0) {
		t.Error("writeNew wrote over a kept draft")
	}
	tmps, _ := filepath.Glob(filepath.Join(w.e.draftsDir(), ".*"))
	if len(tmps) != 0 {
		t.Errorf("temporary files left: %v", tmps)
	}
	// What a crash between the write and the link leaves: read by nothing,
	// and cleaned up by the next write.
	leftover := filepath.Join(w.e.draftsDir(), "."+filepath.Base(w.e.draftPath(sd.ID))+".tmp-1")
	must(t, os.WriteFile(leftover, []byte(`{"id":`), 0o600))
	if ds, err := w.e.Drafts(); err != nil || len(ds) != 1 {
		t.Fatalf("drafts: %v %+v", err, ds)
	}
	if _, err := w.e.Propose(draftOf("grocy"), ProposerRoot); err != nil {
		t.Fatal(err)
	}
	if w.exists(leftover) {
		t.Error("a crash's temporary file is still there")
	}
}

// keyInUse keeps an app's key when it can't tell (the drafts can't be
// read), and a draft has none in use.
func TestKeyInUseKeepsTheKeyWhenItCantTell(t *testing.T) {
	w := newWorld(t)
	if w.e.keyInUse("nope") {
		t.Error("a name nothing knows has a key in use")
	}
	_, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	if w.e.keyInUse("freshrss") {
		t.Error("a draft has a key in use")
	}
	must(t, os.WriteFile(filepath.Join(w.e.draftsDir(), "20260101T000000000000000-grocy.json"), []byte("{"), 0o600))
	if !w.e.keyInUse("nope") {
		t.Error("with the drafts unreadable, the key isn't kept")
	}
}

// ValidDraftID is the engine's own draft-id check, which the page uses: an
// id the engine makes, with or without its "-N" suffix, even with the
// longest App ID, and nothing else.
func TestValidDraftID(t *testing.T) {
	long := strings.Repeat("a", 31)
	for id, want := range map[string]bool{
		"20261128T090000000000000-freshrss":          true,
		"20261128T090000000000000-freshrss-2":        true,
		"20261128T090000000000000-" + long:           true,
		"20261128T090000000000000-" + long + "-9999": true,
		"20261128T090000000000000-" + long + "a":     false,
		"20261128T090000000000000-freshrss-99999":    true, // the App ID "freshrss-99999"
		"20261128T090000000000000-Freshrss":          false,
		"2026112xT090000000000000-freshrss":          false,
		"20261128T090000000000000-../x":              false,
		"20261128T090000000000000-freshrss\n":        false,
		"":                                           false,
	} {
		if got := ValidDraftID(id); got != want {
			t.Errorf("ValidDraftID(%q) = %v", id, got)
		}
	}
}
