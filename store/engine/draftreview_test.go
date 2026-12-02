package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// mustCheck is the review's check whose name starts with prefix.
func mustCheck(t *testing.T, r Review, prefix string) Check {
	t.Helper()
	for _, c := range r.Checks {
		if strings.HasPrefix(c.Name, prefix) {
			return c
		}
	}
	t.Fatalf("no check %q in %+v", prefix, r.Checks)
	return Check{}
}

// fileNamed is the review's file whose path ends in suffix.
func fileNamed(t *testing.T, r Review, suffix string) FileChange {
	t.Helper()
	for _, f := range r.Files {
		if strings.HasSuffix(f.Path, suffix) {
			return f
		}
	}
	t.Fatalf("no file %q", suffix)
	return FileChange{}
}

// listen adds a listening socket on port to the fake /proc/net/tcp.
func (w *world) listen(port int) {
	f, err := os.OpenFile(filepath.Join(w.root, "proc/net/tcp"), os.O_APPEND|os.O_WRONLY, 0)
	must(w.t, err)
	defer f.Close()
	_, err = f.WriteString("   9: 0100007F:" + hex16(port) + " 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 1 1 0000000000000000 100 0 0 10 0\n")
	must(w.t, err)
}

func hex16(n int) string {
	const digits = "0123456789ABCDEF"
	out := ""
	for i := 0; i < 4; i++ {
		out = string(digits[n&15]) + out
		n >>= 4
	}
	return out
}

// installedDraftRecord writes the record a draft install leaves (Store
// drafts 1.4 writes it), for app id from draft draftID.
func (w *world) installedDraftRecord(id, draftID string, port int, c catalog.Choices) {
	rec := Record{App: id, Settings: catalog.Settings{Subdomain: id, Group: "Run the server"}, Image: catalog.DraftImage(id),
		Installed: w.e.Now(), Op: "20261128T090000000000000-install-" + id, Draft: draftID, HostPort: port, Choices: c}
	b, err := json.MarshalIndent(rec, "", "  ")
	must(w.t, err)
	must(w.t, os.MkdirAll(w.path("apps/"+id), 0o700))
	must(w.t, os.WriteFile(w.path("apps/"+id+"/store.json"), b, 0o600))
}

// A draft's review: by its draft id, at the lowest free draft port, with the
// three checks only a draft gets, the proposer's words set apart and
// labelled as recorded, and its record as 1.4 will write it.
func TestADraftsReview(t *testing.T) {
	w := newWorld(t)
	sd, err := w.e.Propose(freshRSSDraft(), ProposerLumi)
	must(t, err)
	r, err := w.e.ReviewDraft(t.Context(), sd.ID, catalog.Choices{}, nil)
	must(t, err)
	if !r.OK {
		t.Fatalf("checks: %+v", r.Checks)
	}
	if r.App != "freshrss" || r.Draft == nil || r.Draft.ID != sd.ID || r.Draft.HostPort != catalog.DraftPortMin || r.Draft.Choices != (catalog.Choices{}) {
		t.Fatalf("review: %+v %+v", r, r.Draft)
	}
	if p := r.Draft.Proposed; p.Label != "Suggested by Lumi" || p.Summary != sd.Draft.Summary || p.Version != sd.Draft.Version || p.Built != sd.Draft.Built {
		t.Errorf("proposer's words: %+v", p)
	}
	if strings.Contains(strings.Join(r.Notes, " "), sd.Draft.Summary) {
		t.Errorf("the proposer's summary is in the Store's notes: %q", r.Notes)
	}
	if r.Settings.Kuma || r.Settings.Subdomain != "freshrss" {
		t.Errorf("default settings: %+v", r.Settings)
	}
	for _, name := range []string{"Settings folder new", "No compose project freshrss", "No network freshrss_default", "Port 127.0.0.1:9100 free"} {
		if c := mustCheck(t, r, name); !c.OK {
			t.Errorf("%s: %s", c.Name, c.Detail)
		}
	}
	if !strings.Contains(strings.Join(fileNamed(t, r, "compose.yaml").Lines, "\n"), `"127.0.0.1:9100:80"`) {
		t.Error("the compose file doesn't publish the picked port")
	}
	rec := strings.Join(fileNamed(t, r, "store.json").Lines, "\n")
	for _, want := range []string{`"draft": "` + sd.ID + `"`, `"host_port": 9100`} {
		if !strings.Contains(rec, want) {
			t.Errorf("record lines lack %s:\n%s", want, rec)
		}
	}
	if strings.Contains(rec, `"choices"`) {
		t.Errorf("both choices off are left out, as Record writes them:\n%s", rec)
	}
	// A hand-made app's review is as before: no draft part, none of the
	// draft's checks.
	ba, _ := catalog.Get("bazarr")
	b, err := w.e.Review(t.Context(), "bazarr", ba.Defaults())
	must(t, err)
	if b.Draft != nil {
		t.Error("a catalog app's review has a draft part")
	}
	for _, c := range b.Checks {
		if strings.HasPrefix(c.Name, "No compose project") || strings.HasPrefix(c.Name, "Settings folder new") {
			t.Errorf("a catalog app's review has %q", c.Name)
		}
	}
	// Proposed from the command line, it says so.
	must(t, w.e.Discard(sd.ID, Root))
	sd2, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	r2, err := w.e.ReviewDraft(t.Context(), sd2.ID, catalog.Choices{}, nil)
	must(t, err)
	if r2.Draft.Proposed.Label != "Proposed from the command line" || !strings.HasPrefix(r2.Notes[0], "Proposed from the command line") {
		t.Errorf("label %q, note %q", r2.Draft.Proposed.Label, r2.Notes[0])
	}
}

// The port is the lowest in the draft range that nothing holds: a listening
// socket, a container's published port or range, an installed draft's port
// from its record. With none left, there's no review.
func TestADraftsReviewPicksTheLowestFreePort(t *testing.T) {
	w := newWorld(t)
	sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	w.listen(9100)
	// Containers' bindings, running or stopped: a port, a range, an unset
	// port (Docker's pick), a container with none.
	w.run.bindings = `{"80/tcp":[{"HostIp":"127.0.0.1","HostPort":"9101"}]}
{"9102/tcp":[{"HostIp":"0.0.0.0","HostPort":"9102-9103"}],"9200/tcp":[{"HostIp":"","HostPort":""}]}
null
{}
`
	w.installedDraftRecord("grocy", "20261128T090000000000000-grocy", 9104, catalog.Choices{})
	r, err := w.e.ReviewDraft(t.Context(), sd.ID, catalog.Choices{}, nil)
	must(t, err)
	if r.Draft.HostPort != 9105 || !mustCheck(t, r, "Port 127.0.0.1:9105 free").OK {
		t.Fatalf("port %d, checks %+v", r.Draft.HostPort, r.Checks)
	}
	w.run.bindings = `{"80/tcp":[{"HostIp":"0.0.0.0","HostPort":"9100-9199"}]}` + "\n"
	if _, err := w.e.ReviewDraft(t.Context(), sd.ID, catalog.Choices{}, nil); err == nil || !strings.Contains(err.Error(), "no host port is free") {
		t.Errorf("a full range: %v", err)
	}
	// Docker's lists unread, or a binding that isn't JSON, is no free port
	// (the safe side).
	w.run.bindings = ""
	for _, fail := range []string{"docker ps -aq", "HostConfig.PortBindings"} {
		w.run.fail[fail] = errors.New("exit 1")
		if _, err := w.e.ReviewDraft(t.Context(), sd.ID, catalog.Choices{}, nil); err == nil {
			t.Errorf("reviewed with %q failing", fail)
		}
		delete(w.run.fail, fail)
	}
	w.run.bindings = "{not json\n"
	if _, err := w.e.ReviewDraft(t.Context(), sd.ID, catalog.Choices{}, nil); err == nil {
		t.Error("reviewed with a binding that isn't JSON")
	}
	w.run.bindings = ""
	// An IPv6 listener counts too; /proc unread is no free port.
	must(t, os.WriteFile(filepath.Join(w.root, "proc/net/tcp6"), []byte("  sl  local_address rem_address   st\n   0: 00000000000000000000000001000000:238D 00000000000000000000000000000000:0000 0A 0\n"), 0o644))
	r, err = w.e.ReviewDraft(t.Context(), sd.ID, catalog.Choices{}, nil)
	must(t, err)
	if r.Draft.HostPort != 9102 {
		t.Errorf("with 9100 listening on IPv4 and 9101 on IPv6: port %d", r.Draft.HostPort)
	}
	must(t, os.Remove(filepath.Join(w.root, "proc/net/tcp")))
	if _, err := w.e.ReviewDraft(t.Context(), sd.ID, catalog.Choices{}, nil); err == nil {
		t.Error("reviewed with /proc/net/tcp unread")
	}
	// A catalog app's port check sees an installed draft's port.
	if err := w.e.checkPort(catalog.App{ID: "x", HostPort: 9104}); err == nil || !strings.Contains(err.Error(), "grocy uses that port") {
		t.Errorf("an installed draft's port: %v", err)
	}
}

// A draft's settings folder must be new, or one a draft install of the same
// App ID made (the journal's MadeAppData): never one something else made,
// nor a link or a file.
func TestADraftsSettingsFolder(t *testing.T) {
	w := newWorld(t)
	sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	folder := filepath.Join(w.appdata, "freshrss")
	review := func() Review {
		t.Helper()
		r, err := w.e.ReviewDraft(t.Context(), sd.ID, catalog.Choices{}, nil)
		must(t, err)
		return r
	}
	must(t, os.MkdirAll(folder, 0o755))
	if c := mustCheck(t, review(), "Settings folder new"); c.OK || !strings.Contains(c.Detail, "no draft install of freshrss made it") {
		t.Errorf("a foreign folder: %+v", c)
	}
	op := func(app, draft string, made bool) {
		t.Helper()
		o, err := w.e.newOp("install", app, catalog.Settings{Subdomain: app, Group: "Run the server"}, Root)
		must(t, err)
		o.State, o.Draft, o.MadeAppData = "rolled_back", draft, made
		must(t, w.e.save(o))
	}
	op("freshrss", sd.ID, false) // didn't make it
	op("grocy", "20261128T090000000000000-grocy", true)
	op("freshrss", "", true) // not a draft's install
	if c := mustCheck(t, review(), "Settings folder new"); c.OK {
		t.Errorf("a folder no draft install of freshrss made: %+v", c)
	}
	op("freshrss", "20261101T090000000000000-freshrss", true) // an earlier draft of the same ID
	r := review()
	if c := mustCheck(t, r, "Settings folder new"); !c.OK || !r.AppDataKept {
		t.Errorf("a folder an earlier draft install made: %+v kept %v", c, r.AppDataKept)
	}
	// A link or a file in its place is never the Store's.
	must(t, os.Remove(folder))
	must(t, os.Symlink(w.appdata, folder))
	if c := mustCheck(t, review(), "Settings folder new"); c.OK {
		t.Errorf("a link: %+v", c)
	}
	must(t, os.Remove(folder))
	must(t, os.WriteFile(folder, nil, 0o600))
	if c := mustCheck(t, review(), "Settings folder new"); c.OK {
		t.Errorf("a file: %+v", c)
	}
	must(t, os.Remove(folder))
	// The journal unread: no folder is vouched for.
	must(t, os.MkdirAll(folder, 0o755))
	broken := filepath.Join(w.e.journalDir(), "20261128T090000000000000-install-broken")
	must(t, os.MkdirAll(broken, 0o700))
	must(t, os.WriteFile(filepath.Join(broken, "op.json"), []byte("{"), 0o600))
	if _, err := w.e.ReviewDraft(t.Context(), sd.ID, catalog.Choices{}, nil); err == nil {
		t.Error("reviewed with the journal unread")
	}
	st, err := w.e.stack()
	must(t, err)
	if err := w.e.checkDraftFolder(catalog.App{ID: "freshrss"}, st); err == nil || !strings.Contains(err.Error(), "couldn't read the journal") {
		t.Errorf("the folder check with the journal unread: %v", err)
	}
}

// A draft's ID that is already a compose project (a stopped container
// counts: docker ps -a) or has a network <id>_default fails its review; the
// names are compared whole.
func TestADraftsComposeProjectAndNetwork(t *testing.T) {
	w := newWorld(t)
	sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	review := func() Review {
		t.Helper()
		r, err := w.e.ReviewDraft(t.Context(), sd.ID, catalog.Choices{}, nil)
		must(t, err)
		return r
	}
	w.run.projects = "mediastack\n\nfreshrss2\nfresh\n"
	w.run.networks = "bridge\nmediastack_default\nfreshrss_default2\n"
	if r := review(); !r.OK {
		t.Fatalf("names that only look alike: %+v", r.Checks)
	}
	w.run.projects += "freshrss\n"
	if r := review(); r.OK || mustCheck(t, r, "No compose project").OK {
		t.Errorf("a foreign compose project: %+v", r.Checks)
	}
	w.run.projects = ""
	w.run.networks += "freshrss_default\n"
	if r := review(); r.OK || mustCheck(t, r, "No network").OK {
		t.Errorf("a foreign network: %+v", r.Checks)
	}
	w.run.networks = ""
	w.run.fail["docker network ls"] = errors.New("exit 1")
	if r := review(); r.OK {
		t.Error("passed without Docker's networks")
	}
}

// Only a waiting draft that still passes CheckDraft is reviewed: a
// discarded, expired, unknown or badly named one is refused with its reason,
// and so is one whose name became a taken one since it was kept.
func TestADraftsReviewRefuses(t *testing.T) {
	w := newWorld(t)
	sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	reason := func(id string) string {
		t.Helper()
		_, err := w.e.ReviewDraft(t.Context(), id, catalog.Choices{}, nil)
		return reasonOf(err)
	}
	if r := reason("20261128T090000000000000-nope"); r != ReasonDraftUnknown {
		t.Errorf("unknown: %s", r)
	}
	if r := reason("../journal"); r != ReasonDraftUnknown {
		t.Errorf("a bad id: %s", r)
	}
	// A file holding another id's draft (moved or restored by hand).
	b0, _ := os.ReadFile(w.e.draftPath(sd.ID))
	moved := "20261127T090000000000000-freshrss"
	must(t, os.WriteFile(w.e.draftPath(moved), b0, 0o600))
	if _, err := w.e.ReviewDraft(t.Context(), moved, catalog.Choices{}, nil); err == nil || !strings.Contains(err.Error(), "holds draft") {
		t.Errorf("a file holding another id's draft: %v", err)
	}
	must(t, os.Remove(w.e.draftPath(moved)))
	now := w.e.Now
	w.e.Now = func() time.Time { return now().Add(DraftLife + time.Minute) }
	if r := reason(sd.ID); r != ReasonDraftExpired {
		t.Errorf("expired: %s", r)
	}
	w.e.Now = now
	must(t, w.e.Discard(sd.ID, Root))
	if r := reason(sd.ID); r != ReasonDraftDiscarded {
		t.Errorf("discarded: %s", r)
	}
	// A draft kept under a name taken since (written here by hand: Propose
	// refuses it).
	taken := StoredDraft{ID: "20261128T090000000000000-sonarr", Draft: draftOf("sonarr"), Proposed: w.e.Now(), By: ProposerRoot}
	b, _ := json.Marshal(taken)
	must(t, os.WriteFile(w.e.draftPath(taken.ID), b, 0o600))
	if r := reason(taken.ID); r != ReasonDraftInvalid {
		t.Errorf("a taken name: %s", r)
	}
	// While an op runs: busy.
	sd2, err := w.e.Propose(draftOf("grocy"), ProposerRoot)
	must(t, err)
	w.e.mu.Lock()
	if _, err := w.e.ReviewDraft(t.Context(), sd2.ID, catalog.Choices{}, nil); !errors.Is(err, ErrBusy) {
		t.Errorf("during an op: %v", err)
	}
	w.e.mu.Unlock()
}

// No Uptime Kuma check for a front-page app, whatever the request says.
func TestADraftGetsNoKumaCheck(t *testing.T) {
	w := newWorld(t)
	sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	s := catalog.Settings{Subdomain: "rss", Group: "Run the server", Kuma: true}
	if _, err := w.e.ReviewDraft(t.Context(), sd.ID, catalog.Choices{}, &s); err == nil || !strings.Contains(err.Error(), "no Uptime Kuma check") {
		t.Errorf("Kuma asked for: %v", err)
	}
	s.Kuma = false
	r, err := w.e.ReviewDraft(t.Context(), sd.ID, catalog.Choices{}, &s)
	if err != nil || r.Settings != s || r.Address != "https://rss.example.org" {
		t.Errorf("chosen settings: %v %+v", err, r.Settings)
	}
}

// The hash covers the draft id, the port and the choices: a change to any
// of them is another review.
func TestADraftsReviewHash(t *testing.T) {
	w := newWorld(t)
	sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	hash := func(id string, c catalog.Choices) string {
		t.Helper()
		r, err := w.e.ReviewDraft(t.Context(), id, c, nil)
		must(t, err)
		return r.Hash
	}
	base := hash(sd.ID, catalog.Choices{})
	if hash(sd.ID, catalog.Choices{}) != base {
		t.Fatal("the same review hashes differently")
	}
	for _, c := range []catalog.Choices{{LibraryWrite: true}, {StackNetwork: true}} {
		if hash(sd.ID, c) == base {
			t.Errorf("choices %+v: same hash", c)
		}
	}
	w.listen(9100)
	if hash(sd.ID, catalog.Choices{}) == base {
		t.Error("another port: same hash")
	}
	// Another draft of the same app, everything else alike.
	must(t, w.e.Discard(sd.ID, Root))
	sd2, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	got := hash(sd2.ID, catalog.Choices{})
	if got == base {
		t.Error("another draft id: same hash")
	}
	// The draft id alone changes it: the same review with another id.
	r, err := w.e.ReviewDraft(t.Context(), sd2.ID, catalog.Choices{}, nil)
	must(t, err)
	r.Draft.ID = sd.ID
	if reviewHash(r) == got {
		t.Error("the hash doesn't cover the draft id")
	}
}

// An installed draft is found from its record (before a waiting draft of the
// same ID), with its App rebuilt at the record's port and choices; with its
// draft's file gone, from the record alone, which is all its undo needs.
func TestAnInstalledDraftIsFoundFromItsRecord(t *testing.T) {
	w := newWorld(t)
	sd, err := w.e.Propose(freshRSSDraft(), ProposerLumi)
	must(t, err)
	w.installedDraftRecord("freshrss", sd.ID, 9104, catalog.Choices{StackNetwork: true})
	f, ok, err := w.e.Lookup("freshrss")
	if err != nil || !ok || f.Installed == nil || f.Draft == nil || f.App.HostPort != 9104 || !f.App.StackNetwork || f.App.Proposed.By != ProposerLumi {
		t.Fatalf("%+v %v %v", f, ok, err)
	}
	if _, err := w.e.App("freshrss"); err == nil || !strings.Contains(err.Error(), "Store page") {
		t.Errorf("App: %v", err)
	}
	if w.e.keyInUse("freshrss") {
		t.Error("an installed draft has a key in use")
	}
	must(t, os.Remove(w.e.draftPath(sd.ID)))
	f, ok, err = w.e.Lookup("freshrss")
	if err != nil || !ok || f.Installed == nil || f.Draft != nil || f.App.ID != "" || !f.IsDraft() {
		t.Fatalf("file gone: %+v %v %v", f, ok, err)
	}
	if _, err := w.e.Removable("freshrss"); err != nil {
		t.Errorf("removable with its file gone: %v", err)
	}
	if _, err := w.e.App("freshrss"); err == nil || !strings.Contains(err.Error(), "Store page") {
		t.Errorf("App with its file gone: %v", err)
	}
	// Its undo runs from the record alone.
	must(t, os.WriteFile(w.path("apps/freshrss/compose.yaml"), []byte("services: {}\n"), 0o600))
	must(t, os.WriteFile(w.path("caddy-apps/freshrss.caddy"), []byte("freshrss.{$DOMAIN} {\n}\n"), 0o644))
	op, err := w.e.Remove(t.Context(), "freshrss", Root, nil)
	if err != nil || op.State != "done" || w.exists(w.path("apps/freshrss/store.json")) || w.exists(w.path("caddy-apps/freshrss.caddy")) {
		t.Fatalf("undo: %v %+v", err, op)
	}
	// A draft never installed isn't removable; nor is a record that names a
	// bad draft id, nor one for another app.
	if _, err := w.e.Removable("grocy"); err == nil || !strings.Contains(err.Error(), "isn't installed by the Store") {
		t.Errorf("never installed: %v", err)
	}
	w.installedDraftRecord("grocy", "../../x", 9105, catalog.Choices{})
	if _, err := w.e.Removable("grocy"); err == nil {
		t.Error("a bad draft id")
	}
	if _, _, err := w.e.Lookup("grocy"); err == nil {
		t.Error("Lookup of a bad draft id")
	}
	w.installedDraftRecord("lidarr", "20261128T090000000000000-lidarr", 9106, catalog.Choices{})
	b, _ := os.ReadFile(w.path("apps/lidarr/store.json"))
	must(t, os.MkdirAll(w.path("apps/nzbget"), 0o700))
	must(t, os.WriteFile(w.path("apps/nzbget/store.json"), b, 0o600))
	if _, err := w.e.Removable("nzbget"); err == nil {
		t.Error("a record for another app")
	}
	// A draft's file that holds another app's draft is an error.
	other := StoredDraft{ID: "20261128T090000000000000-lidarr", Draft: draftOf("grocy"), Proposed: w.e.Now(), By: ProposerRoot}
	ob, _ := json.Marshal(other)
	must(t, os.WriteFile(w.e.draftPath(other.ID), ob, 0o600))
	if _, _, err := w.e.Lookup("lidarr"); err == nil {
		t.Error("a draft file holding another app's draft")
	}
	// An id that is a path is refused before it's made into one, even with
	// a record there that names it.
	odd := Record{App: "x/../sabnzbd", Draft: "20261128T090000000000000-sabnzbd", HostPort: 9107}
	ob2, _ := json.Marshal(odd)
	must(t, os.MkdirAll(w.path("apps/sabnzbd"), 0o700))
	must(t, os.WriteFile(w.path("apps/sabnzbd/store.json"), ob2, 0o600))
	if _, err := w.e.Removable("x/../sabnzbd"); err == nil {
		t.Error("a path for an id")
	}
}

// The catalog always wins: a draft's file or an installed draft's record
// for a catalog app's ID (written by hand: Propose refuses one) is never
// what that ID names.
func TestTheCatalogWinsOverADraft(t *testing.T) {
	w := newWorld(t)
	sd := StoredDraft{ID: "20261128T090000000000000-bazarr", Draft: draftOf("bazarr"), Proposed: w.e.Now(), By: ProposerRoot}
	b, _ := json.Marshal(sd)
	must(t, w.e.makeDraftsDir())
	must(t, os.WriteFile(w.e.draftPath(sd.ID), b, 0o600))
	w.installedDraftRecord("bazarr", sd.ID, 9100, catalog.Choices{})
	f, ok, err := w.e.Lookup("bazarr")
	if err != nil || !ok || f.IsDraft() || f.App.HostPort != 6767 {
		t.Errorf("%+v %v %v", f, ok, err)
	}
	// Its port is the catalog's too: the record's 9100 is free for a draft.
	other, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	r, err := w.e.ReviewDraft(t.Context(), other.ID, catalog.Choices{}, nil)
	must(t, err)
	if r.Draft.HostPort != 9100 {
		t.Errorf("a catalog app's record held the draft port %d", r.Draft.HostPort)
	}
}

// A drafts folder that can't be read is an error, never "no drafts", so no
// limit is skipped on a folder the engine couldn't see.
func TestAnUnreadableDraftsFolderIsAnError(t *testing.T) {
	w := newWorld(t)
	must(t, os.MkdirAll(w.e.StateDir, 0o700))
	must(t, os.WriteFile(w.e.draftsDir(), nil, 0o600)) // not a folder
	if _, err := w.e.Drafts(); err == nil {
		t.Error("Drafts read a folder that isn't one")
	}
	if _, err := w.e.Propose(freshRSSDraft(), ProposerRoot); err == nil {
		t.Error("proposed into a folder that isn't one")
	}
	if _, _, err := w.e.Lookup("freshrss"); err == nil {
		t.Error("Lookup read a folder that isn't one")
	}
}

// Ids that are paths, or records and files that disagree with what names
// them, are never followed: Lookup's id rule, installedDraft's app check,
// the review's draft id rule, each with a file waiting where the path would
// land.
func TestOddIDsAndRecordsAreNeverFollowed(t *testing.T) {
	w := newWorld(t)
	// A record where Lookup("../x") would read one, naming that id.
	must(t, os.MkdirAll(w.path("x"), 0o700))
	b, _ := json.Marshal(Record{App: "../x", Draft: "20261128T090000000000000-x", HostPort: 9100})
	must(t, os.WriteFile(w.path("x/store.json"), b, 0o600))
	if f, ok, err := w.e.Lookup("../x"); ok || err != nil {
		t.Errorf("Lookup(../x): %+v %v %v", f, ok, err)
	}
	// A record under one app's name that names another.
	w.installedDraftRecord("grocy", "20261128T090000000000000-grocy", 9101, catalog.Choices{})
	b, _ = os.ReadFile(w.path("apps/grocy/store.json"))
	must(t, os.MkdirAll(w.path("apps/lidarr"), 0o700))
	must(t, os.WriteFile(w.path("apps/lidarr/store.json"), b, 0o600))
	if _, _, err := w.e.Lookup("lidarr"); err == nil {
		t.Error("a record naming another app was taken")
	}
	// A draft's file where draftPath("../x") lands, holding that id.
	must(t, w.e.makeDraftsDir())
	odd := StoredDraft{ID: "../x", Draft: freshRSSDraft(), Proposed: w.e.Now(), By: ProposerRoot}
	b, _ = json.Marshal(odd)
	must(t, os.WriteFile(filepath.Join(w.e.StateDir, "x.json"), b, 0o600))
	if _, err := w.e.ReviewDraft(t.Context(), "../x", catalog.Choices{}, nil); reasonOf(err) != ReasonDraftUnknown {
		t.Errorf("a review of ../x: %v", err)
	}
	if err := w.e.Discard("../x", Root); reasonOf(err) != ReasonDraftUnknown {
		t.Errorf("a discard of ../x: %v", err)
	}
}

// Only an install op vouches for a draft's settings folder: another kind
// of op naming the draft, with the flag set, doesn't.
func TestOnlyAnInstallVouchesForAFolder(t *testing.T) {
	w := newWorld(t)
	sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	must(t, os.MkdirAll(filepath.Join(w.appdata, "freshrss"), 0o755))
	o, err := w.e.newOp("remove", "freshrss", catalog.Settings{Subdomain: "freshrss", Group: "Run the server"}, Root)
	must(t, err)
	o.State, o.Draft, o.MadeAppData = "done", "20261101T090000000000000-freshrss", true
	must(t, w.e.save(o))
	r, err := w.e.ReviewDraft(t.Context(), sd.ID, catalog.Choices{}, nil)
	must(t, err)
	if mustCheck(t, r, "Settings folder new").OK {
		t.Error("a remove op vouched for the folder")
	}
}

// The compose project check reads stopped containers too, and Docker's
// answer unread fails it.
func TestTheProjectCheckReadsStoppedContainers(t *testing.T) {
	w := newWorld(t)
	sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	w.run.projects = "freshrss\n" // the fake lists it only with -a (a stopped container)
	r, err := w.e.ReviewDraft(t.Context(), sd.ID, catalog.Choices{}, nil)
	must(t, err)
	if mustCheck(t, r, "No compose project").OK {
		t.Error("a stopped container's project wasn't seen")
	}
	w.run.projects = ""
	w.run.fail["com.docker.compose.project"] = errors.New("exit 1")
	r, err = w.e.ReviewDraft(t.Context(), sd.ID, catalog.Choices{}, nil)
	must(t, err)
	if mustCheck(t, r, "No compose project").OK {
		t.Error("passed without Docker's answer")
	}
}

// A draft that was proposed and never installed isn't installed by the
// Store: its undo says so, not "use the Store page".
func TestAWaitingDraftIsNotRemovable(t *testing.T) {
	w := newWorld(t)
	_, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	if _, err := w.e.Removable("freshrss"); err == nil || !strings.Contains(err.Error(), "isn't installed by the Store") {
		t.Errorf("removable: %v", err)
	}
	if _, err := w.e.Remove(context.Background(), "freshrss", Root, nil); err == nil || !strings.Contains(err.Error(), "isn't installed by the Store") {
		t.Errorf("remove: %v", err)
	}
}

// An id a caller sent is quoted in an error at most 64 runes long, and a
// discard cleans up what a crash left in the drafts folder.
func TestALongIDIsClippedAndADiscardCleansUp(t *testing.T) {
	w := newWorld(t)
	long := strings.Repeat("a", 500)
	if err := w.e.Discard(long, Root); err == nil || len(err.Error()) > 120 || !strings.Contains(err.Error(), "…") {
		t.Errorf("discard of a long id: %v", err)
	}
	if _, err := w.e.App(long); err == nil || len(err.Error()) > 140 {
		t.Errorf("App of a long id: %v", err)
	}
	sd, err := w.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	leftover := filepath.Join(w.e.draftsDir(), "."+sd.ID+".json.tmp-7")
	must(t, os.WriteFile(leftover, []byte("{"), 0o600))
	must(t, w.e.Discard(sd.ID, Root))
	if w.exists(leftover) {
		t.Error("a discard left a crash's temporary file")
	}
}

// A draft's stack-network risk reads as a sentence, and says its login is
// unknown (its Login "none" is only that the Store makes none), never that
// it has none.
func TestADraftsStackNetworkRiskSaysItsLoginIsUnknown(t *testing.T) {
	a := freshRSSDraft().App(catalog.DraftPortMin, catalog.Choices{StackNetwork: true}, ProposerLumi)
	r := stackNetworkRisk(a)
	want := "It joins the stack's network (mediastack_default) as you chose in the review, to reach the stack's apps by name. " +
		"Every app there can reach freshrss directly, without Tinyauth, and whether freshrss has a login of its own is unknown"
	if !strings.HasPrefix(r, want) || strings.Contains(r, "has no login:") {
		t.Errorf("the risk: %q", r)
	}
	// A hand-made app with no login of its own still says so.
	ba, _ := catalog.Get("bazarr")
	if r := stackNetworkRisk(ba); !strings.Contains(r, "Bazarr has no login") {
		t.Errorf("Bazarr's risk: %q", r)
	}
}
