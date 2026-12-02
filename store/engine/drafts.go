package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// Drafts (Store drafts): apps a proposer suggests from LinuxServer's list,
// for Ronnie to review and install on the Store page. A draft is kept in
// drafts/<draft id>.json under the engine's state folder, root's alone. The
// engine assigns draft ids and never reuses them, and the draft itself never
// changes once proposed: only a discard mark is added beside it. Proposing
// runs no docker or caddy, and takes no op lock.

// Who proposed a draft (catalog's: Draft.App labels the proposer's words
// with it).
const (
	ProposerLumi = catalog.ProposerLumi // the proposer's socket (Lumi's mcp-store)
	ProposerRoot = catalog.ProposerRoot // the command line
)

// Draft limits.
const (
	MaxWaitingDrafts = 10
	DraftLife        = 7 * 24 * time.Hour
)

// Draft states. Waiting, discarded and expired come from the draft's
// file; installing, installed and undone from the journal's install ops that
// name it and the records (journalStates), never written anywhere, so a
// crash leaves nothing to reconcile (D14). A failed or abandoned install
// leaves the draft waiting.
const (
	DraftWaiting    = "waiting"
	DraftDiscarded  = "discarded"
	DraftExpired    = "expired"
	DraftInstalling = "installing" // an install of it is running, or its put-back failed
	DraftInstalled  = "installed"  // a record names it
	DraftUndone     = "undone"     // an install of it finished, and no record names it now
)

// Reasons a draft's proposal, review, install or discard is refused, for a
// caller that acts on them (DraftError).
const (
	ReasonDraftLive      = "draft_live"      // the app already has a live draft
	ReasonDraftsFull     = "drafts_full"     // MaxWaitingDrafts are waiting
	ReasonDraftInvalid   = "draft_invalid"   // the draft breaks a rule (catalog.CheckDraft)
	ReasonDraftUnknown   = "draft_unknown"   // no draft has that id
	ReasonDraftDiscarded = "draft_discarded" // discarded already
	ReasonDraftExpired   = "draft_expired"   // proposed more than DraftLife ago
	ReasonDraftInstalled = "draft_installed" // installing or installed: undo it first
	ReasonDraftUndone    = "draft_undone"    // installed and undone since: propose it again
)

// DraftError is a refusal with a reason a caller can act on.
type DraftError struct {
	Reason string
	Msg    string
}

func (e *DraftError) Error() string { return e.Msg }

// StoredDraft is drafts/<id>.json. DiscardedBy is for the record only: no
// listing shows it (DraftView leaves it out).
type StoredDraft struct {
	ID          string        `json:"id"`
	Draft       catalog.Draft `json:"draft"`
	Proposed    time.Time     `json:"proposed"`
	By          string        `json:"by"` // ProposerLumi or ProposerRoot
	Discarded   time.Time     `json:"discarded,omitzero"`
	DiscardedBy Who           `json:"discarded_by,omitzero"`
}

// DraftView is a draft as a listing shows it: never who discarded it.
type DraftView struct {
	ID       string        `json:"id"`
	App      string        `json:"app"`
	State    string        `json:"state"`
	Proposed time.Time     `json:"proposed"`
	By       string        `json:"by"`
	Draft    catalog.Draft `json:"draft"`
}

func (e *Engine) draftsDir() string { return filepath.Join(e.StateDir, "drafts") }

var draftIDRE = regexp.MustCompile(`^[0-9]{8}T[0-9]{15}-[a-z][a-z0-9-]{1,30}(-[0-9]{1,4})?$`)

// ValidDraftID says whether id is a draft id as the engine makes them: the
// time it was proposed, its App ID, and "-2" and so on when two are proposed
// in the same instant. Nothing that fails it is ever made into a path.
func ValidDraftID(id string) bool { return draftIDRE.MatchString(id) }

func (e *Engine) draftPath(id string) string {
	return filepath.Join(e.draftsDir(), id+".json")
}

// state is a stored draft's state now, from its file alone (Store drafts
// 1.4 adds the journal's).
func (d StoredDraft) state(now time.Time) string {
	switch {
	case !d.Discarded.IsZero():
		return DraftDiscarded
	case now.Sub(d.Proposed) > DraftLife:
		return DraftExpired
	}
	return DraftWaiting
}

// journalStates is each draft's state from the journal and the records,
// for the drafts that have one: installing while an install op of it runs
// or its put-back failed, installed while a record names it, undone once an
// install of it finished and no record names it.
func (e *Engine) journalStates() (map[string]string, error) {
	ops, err := e.ops()
	if err != nil {
		return nil, err
	}
	recs, err := e.records()
	if err != nil {
		return nil, err
	}
	installing, finished := map[string]bool{}, map[string]bool{}
	for _, op := range ops {
		if op.Kind != "install" || op.Draft == "" {
			continue
		}
		switch op.State {
		case "running", "rollback_failed":
			installing[op.Draft] = true
		case "done":
			finished[op.Draft] = true
		}
	}
	out := map[string]string{}
	for id := range finished {
		out[id] = DraftUndone
	}
	for _, r := range recs {
		// A record names its own App's draft: one naming a draft of another
		// App (edited by hand) makes nothing installed.
		if r.Draft != "" && draftIsFor(r.Draft, r.App) {
			out[r.Draft] = DraftInstalled
		}
	}
	for id := range installing {
		out[id] = DraftInstalling
	}
	return out, nil
}

// stateWith is a draft's state now: the journal's installing or installed
// first, then discarded, then undone, then the file's expired or waiting.
func (d StoredDraft) stateWith(now time.Time, js map[string]string) string {
	j := js[d.ID]
	if j == DraftInstalling || j == DraftInstalled {
		return j
	}
	if !d.Discarded.IsZero() {
		return DraftDiscarded
	}
	if j == DraftUndone {
		return DraftUndone
	}
	return d.state(now)
}

// draftIsFor says whether draft id id was made for App ID app: a valid
// draft id whose name part is app, with or without its "-N" suffix.
func draftIsFor(id, app string) bool {
	if !draftIDRE.MatchString(id) || len(id) <= 25 {
		return false
	}
	rest := id[25:] // past "YYYYMMDDThhmmss<9 digits>-"
	if rest == app {
		return true
	}
	n, ok := strings.CutPrefix(rest, app+"-")
	return ok && n != "" && strings.Trim(n, "0123456789") == ""
}

// idHeld says, when App ID id is held by something no draft file shows,
// what: installed (a record names a draft for it), or installing (an
// install op of it is running or its put-back failed). "" when neither.
func (e *Engine) idHeld(id string) (string, error) {
	if rec, ok, err := e.record(id); err != nil {
		return "", err
	} else if ok && rec.Draft != "" {
		return "installed (from draft " + rec.Draft + ")", nil
	}
	ops, err := e.ops()
	if err != nil {
		return "", err
	}
	for _, op := range ops {
		if op.Kind == "install" && op.App == id && (op.State == "running" || op.State == "rollback_failed") {
			return "being installed (" + op.ID + ")", nil
		}
	}
	return "", nil
}

// holdsID says whether a draft in state st holds its App ID, so another
// draft for it can't be proposed: waiting, installing or installed.
func holdsID(st string) bool {
	return st == DraftWaiting || st == DraftInstalling || st == DraftInstalled
}

// readDrafts reads every stored draft, oldest first. Called with dmu held.
// Only a drafts folder that isn't there is "no drafts": one that can't be
// read is an error, so a limit is never skipped on a folder it couldn't see.
func (e *Engine) readDrafts() ([]StoredDraft, error) {
	entries, err := os.ReadDir(e.draftsDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []StoredDraft
	for _, ent := range entries {
		name := ent.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue // a temporary file (writeNew, writeAtomic) or nothing of ours
		}
		f := filepath.Join(e.draftsDir(), name)
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var d StoredDraft
		if err := json.Unmarshal(b, &d); err != nil {
			return nil, fmt.Errorf("%s: %v", f, err)
		}
		if d.ID+".json" != filepath.Base(f) {
			return nil, fmt.Errorf("%s holds draft %q", f, d.ID)
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Propose keeps a draft, as by proposed it (ProposerLumi or ProposerRoot),
// and returns it. It refuses a draft that breaks a rule, an app that already
// has a live draft, and an 11th waiting one; an expired draft is not live
// and doesn't count.
func (e *Engine) Propose(d catalog.Draft, by string) (StoredDraft, error) {
	if by != ProposerLumi && by != ProposerRoot {
		return StoredDraft{}, fmt.Errorf("a draft is proposed by %q or %q", ProposerLumi, ProposerRoot)
	}
	if err := catalog.CheckDraft(d); err != nil {
		return StoredDraft{}, &DraftError{Reason: ReasonDraftInvalid, Msg: err.Error()}
	}
	e.dmu.Lock()
	defer e.dmu.Unlock()
	all, err := e.readDrafts()
	if err != nil {
		return StoredDraft{}, err
	}
	js, err := e.journalStates()
	if err != nil {
		return StoredDraft{}, err
	}
	now := e.Now().UTC()
	waiting := 0
	for _, o := range all {
		st := o.stateWith(now, js)
		if !holdsID(st) {
			continue
		}
		if st == DraftWaiting || st == DraftInstalling {
			waiting++ // an installing draft is waiting again if its install fails
		}
		if o.Draft.Image == d.Image {
			return StoredDraft{}, &DraftError{Reason: ReasonDraftLive, Msg: fmt.Sprintf("%s already has a draft %s (%s)", d.Image, st, o.ID)}
		}
	}
	// The App ID may be held with no draft file to show it: an installed
	// draft whose file is gone, or an install whose put-back failed.
	if held, err := e.idHeld(d.Image); err != nil {
		return StoredDraft{}, err
	} else if held != "" {
		return StoredDraft{}, &DraftError{Reason: ReasonDraftLive, Msg: fmt.Sprintf("%s is %s already", d.Image, held)}
	}
	if waiting >= MaxWaitingDrafts {
		return StoredDraft{}, &DraftError{Reason: ReasonDraftsFull, Msg: fmt.Sprintf("%d drafts are waiting or installing already; install or discard one first", waiting)}
	}
	if err := e.makeDraftsDir(); err != nil {
		return StoredDraft{}, err
	}
	e.cleanTemps()
	sd := StoredDraft{Draft: d, Proposed: now, By: by}
	base := strings.ReplaceAll(now.Format("20060102T150405.000000000"), ".", "") + "-" + d.Image
	// Each id's file appears whole or not at all (writeNew), and never over
	// one that's there, so an id is never reused, even after the draft is
	// discarded, and a crash leaves no empty or partial draft behind.
	for i := 1; ; i++ {
		sd.ID = base
		if i > 1 {
			sd.ID = fmt.Sprintf("%s-%d", base, i)
		}
		b, err := json.MarshalIndent(sd, "", "  ")
		if err != nil {
			return StoredDraft{}, err
		}
		err = writeNew(e.draftPath(sd.ID), b, 0o600)
		if err == nil {
			// The new name is kept through a power loss too.
			if err := syncDir(e.draftsDir()); err != nil {
				return sd, fmt.Errorf("draft %s is kept, but its folder couldn't be synced (a power loss could take it back): %v", sd.ID, err)
			}
			return sd, nil
		}
		if !errors.Is(err, fs.ErrExist) || i > 1000 {
			return StoredDraft{}, err
		}
	}
}

// writeNew writes a new file whole: written and synced under a temporary
// name, then linked to path, which fails (fs.ErrExist) when path is there.
// A crash leaves either the whole file or none at path (and perhaps the
// temporary file, which no glob of *.json reads).
func writeNew(path string, b []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Link(name, path)
}

// makeDraftsDir makes the drafts folder (root's 0700) if it isn't there,
// and keeps its name through a power loss.
func (e *Engine) makeDraftsDir() error {
	if _, err := os.Stat(e.draftsDir()); err == nil {
		return nil
	}
	if err := os.MkdirAll(e.draftsDir(), 0o700); err != nil {
		return err
	}
	// The state folder may be new too (the first draft on a fresh engine).
	if err := syncDir(e.StateDir); err != nil {
		return err
	}
	return syncDir(filepath.Dir(e.StateDir))
}

// syncDir flushes a folder's entries (a file linked or renamed into it), so
// a power loss right after doesn't take the change back.
func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// cleanTemps removes the temporary files a crash left in the drafts folder.
// Called with dmu held: every write there holds it, so any temporary file
// seen then is one a write that never finished left behind.
func (e *Engine) cleanTemps() {
	entries, _ := os.ReadDir(e.draftsDir())
	for _, ent := range entries {
		if name := ent.Name(); strings.HasPrefix(name, ".") && strings.Contains(name, ".tmp-") && ent.Type().IsRegular() {
			os.Remove(filepath.Join(e.draftsDir(), name))
		}
	}
}

// saveDraft rewrites a kept draft's file (Discard's mark), re-encoded from
// what DecodeDraft read, as Propose writes it:
// never the proposer's bytes, which Go's JSON reads case-insensitively and
// last-key-wins, so nothing that reads the file reads another draft.
func (e *Engine) saveDraft(sd StoredDraft) error {
	b, err := json.MarshalIndent(sd, "", "  ")
	if err != nil {
		return err
	}
	if err := writeAtomic(e.draftPath(sd.ID), b, 0o600); err != nil {
		return err
	}
	if err := syncDir(e.draftsDir()); err != nil {
		return fmt.Errorf("draft %s is saved, but its folder couldn't be synced (a power loss could take it back): %v", sd.ID, err)
	}
	return nil
}

// Drafts lists every draft, oldest first, as a listing shows it.
func (e *Engine) Drafts() ([]DraftView, error) {
	e.dmu.Lock()
	all, err := e.readDrafts()
	e.dmu.Unlock()
	if err != nil {
		return nil, err
	}
	js, err := e.journalStates()
	if err != nil {
		return nil, err
	}
	now := e.Now().UTC()
	out := []DraftView{}
	for _, d := range all {
		out = append(out, DraftView{ID: d.ID, App: d.Draft.Image, State: d.stateWith(now, js), Proposed: d.Proposed, By: d.By, Draft: d.Draft})
	}
	return out, nil
}

// waitingDraft is the live draft for an App ID, if there is one.
func (e *Engine) waitingDraft(id string) (StoredDraft, bool, error) {
	e.dmu.Lock()
	all, err := e.readDrafts()
	e.dmu.Unlock()
	if err != nil {
		return StoredDraft{}, false, err
	}
	js, err := e.journalStates()
	if err != nil {
		return StoredDraft{}, false, err
	}
	now := e.Now().UTC()
	for _, d := range all {
		if d.Draft.Image == id && d.stateWith(now, js) == DraftWaiting {
			return d, true, nil
		}
	}
	return StoredDraft{}, false, nil
}

// Discard marks a draft discarded, by who. It takes the op lock with
// TryLock, as Abandon does, so it never lands inside an install (ErrBusy
// while one runs). A waiting, expired or undone draft can be discarded
// (nothing changes but the mark); one already discarded is refused, and so
// is one installing or installed (undo it first).
func (e *Engine) Discard(id string, by Who) error {
	if err := by.Check(); err != nil {
		return err
	}
	if !draftIDRE.MatchString(id) {
		return &DraftError{Reason: ReasonDraftUnknown, Msg: fmt.Sprintf("no draft %s", clipID(id))}
	}
	if !e.mu.TryLock() {
		return ErrBusy
	}
	defer e.mu.Unlock()
	e.dmu.Lock()
	defer e.dmu.Unlock()
	e.cleanTemps()
	b, err := os.ReadFile(e.draftPath(id))
	if os.IsNotExist(err) {
		return &DraftError{Reason: ReasonDraftUnknown, Msg: fmt.Sprintf("no draft %s", clipID(id))}
	}
	if err != nil {
		return err
	}
	var sd StoredDraft
	if err := json.Unmarshal(b, &sd); err != nil {
		return fmt.Errorf("%s: %v", e.draftPath(id), err)
	}
	if sd.ID != id {
		// A file moved or restored by hand: saving it would mark another
		// id's draft. readDrafts refuses it too.
		return fmt.Errorf("%s holds draft %q", e.draftPath(id), sd.ID)
	}
	if !sd.Discarded.IsZero() {
		return &DraftError{Reason: ReasonDraftDiscarded, Msg: fmt.Sprintf("draft %s is discarded already", id)}
	}
	js, err := e.journalStates()
	if err != nil {
		return err
	}
	switch js[id] {
	case DraftInstalled:
		return &DraftError{Reason: ReasonDraftInstalled, Msg: fmt.Sprintf("draft %s is installed: undo it first", id)}
	case DraftInstalling:
		return &DraftError{Reason: ReasonDraftInstalled, Msg: fmt.Sprintf("draft %s is being installed, or its install's put-back failed (aurora-store activity; recover or abandon it first)", id)}
	}
	sd.Discarded, sd.DiscardedBy = e.Now().UTC(), by
	return e.saveDraft(sd)
}

// errDraftOnPage is what a draft's review or install from anywhere but the
// Store page gets: Ronnie reviews and installs drafts on the page (D2).
func errDraftOnPage(id string) error {
	return fmt.Errorf("%s is a draft: drafts are reviewed and installed on the Store page", clipID(id))
}

// clipID quotes an id a caller sent, for an error: at most 64 runes.
func clipID(id string) string {
	if r := []rune(id); len(r) > 64 {
		return fmt.Sprintf("%q…", string(r[:64]))
	}
	return fmt.Sprintf("%q", id)
}

// Found is what an App ID names, looked for in this order (the first wins):
// a catalog app; an installed draft (its record names a draft id); a waiting
// draft.
type Found struct {
	// App is the catalog app, or an installed draft's App as it was
	// installed (built from its draft at its record's port and choices); zero
	// for a waiting draft, and for an installed one whose draft's file is gone.
	App catalog.App
	// Draft is the draft, for a draft whose file is there.
	Draft *StoredDraft
	// Installed is an installed draft's record.
	Installed *Record
}

// IsDraft says whether the App ID names a draft, installed or waiting.
func (f Found) IsDraft() bool { return f.Draft != nil || f.Installed != nil }

// Lookup finds an App ID: the catalog's app, else its installed draft, else
// its waiting draft. An installed draft is found from its record alone, so
// its undo works once its draft's file is gone.
func (e *Engine) Lookup(id string) (Found, bool, error) {
	if a, ok := catalog.Get(id); ok {
		return Found{App: a}, true, nil
	}
	if !catalog.ValidID(id) {
		return Found{}, false, nil // made into no path
	}
	if f, ok, err := e.installedDraft(id); err != nil || ok {
		return f, ok, err
	}
	d, ok, err := e.waitingDraft(id)
	if err != nil || !ok {
		return Found{}, false, err
	}
	return Found{Draft: &d}, true, nil
}

// installedDraft is the Store's record of an installed draft for App ID id
// (a valid one), with its draft when the draft's file is still there.
func (e *Engine) installedDraft(id string) (Found, bool, error) {
	rec, ok, err := e.record(id)
	if err != nil || !ok || rec.Draft == "" {
		return Found{}, false, err
	}
	if rec.App != id || !draftIDRE.MatchString(rec.Draft) {
		return Found{}, false, fmt.Errorf("%s names draft %q for app %q", e.recordPath(id), rec.Draft, rec.App)
	}
	f := Found{Installed: &rec}
	e.dmu.Lock()
	b, err := os.ReadFile(e.draftPath(rec.Draft))
	e.dmu.Unlock()
	if errors.Is(err, fs.ErrNotExist) {
		return f, true, nil // its undo needs only the record
	}
	if err != nil {
		return Found{}, false, err
	}
	var sd StoredDraft
	if err := json.Unmarshal(b, &sd); err != nil {
		return Found{}, false, fmt.Errorf("%s: %v", e.draftPath(rec.Draft), err)
	}
	if sd.ID != rec.Draft || sd.Draft.Image != id {
		return Found{}, false, fmt.Errorf("%s holds draft %q of %q, not %s's", e.draftPath(rec.Draft), sd.ID, sd.Draft.Image, id)
	}
	f.Draft = &sd
	f.App = sd.Draft.App(rec.HostPort, rec.Choices, sd.By)
	return f, true, nil
}

// App is Lookup for the sites that review or install catalog apps by App
// ID: a draft gets errDraftOnPage (its review and install come from the
// Store page, by its draft id), anything else "isn't in the Store's
// catalog".
func (e *Engine) App(id string) (catalog.App, error) {
	f, ok, err := e.Lookup(id)
	switch {
	case err != nil:
		return catalog.App{}, err
	case !ok:
		return catalog.App{}, fmt.Errorf("%s isn't in the Store's catalog", clipID(id))
	case f.IsDraft():
		return catalog.App{}, errDraftOnPage(id)
	}
	return f.App, nil
}

// IsDraftError says whether err is a DraftError, and which.
func IsDraftError(err error) (*DraftError, bool) {
	var de *DraftError
	ok := errors.As(err, &de)
	return de, ok
}
