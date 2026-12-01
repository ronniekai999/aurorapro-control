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

// Who proposed a draft.
const (
	ProposerLumi = "lumi" // the proposer's socket (Lumi's mcp-store)
	ProposerRoot = "root" // the command line
)

// Draft limits.
const (
	MaxWaitingDrafts = 10
	DraftLife        = 7 * 24 * time.Hour
)

// Draft states. Installing, installed and undone come from the journal
// (Store drafts 1.4); waiting, discarded and expired from the draft's file.
const (
	DraftWaiting   = "waiting"
	DraftDiscarded = "discarded"
	DraftExpired   = "expired"
)

// Reasons a proposal or a discard is refused, for a caller that acts on
// them (DraftError).
const (
	ReasonDraftLive      = "draft_live"      // the app already has a live draft
	ReasonDraftsFull     = "drafts_full"     // MaxWaitingDrafts are waiting
	ReasonDraftInvalid   = "draft_invalid"   // the draft breaks a rule (catalog.CheckDraft)
	ReasonDraftUnknown   = "draft_unknown"   // no draft has that id
	ReasonDraftDiscarded = "draft_discarded" // discarded already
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

// live says whether a draft holds its App ID: waiting and not expired.
func (d StoredDraft) live(now time.Time) bool { return d.state(now) == DraftWaiting }

// readDrafts reads every stored draft, oldest first. Called with dmu held.
func (e *Engine) readDrafts() ([]StoredDraft, error) {
	files, err := filepath.Glob(filepath.Join(e.draftsDir(), "*.json"))
	if err != nil {
		return nil, err
	}
	var out []StoredDraft
	for _, f := range files {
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
	now := e.Now().UTC()
	waiting := 0
	for _, o := range all {
		if !o.live(now) {
			continue
		}
		waiting++
		if o.Draft.Image == d.Image {
			return StoredDraft{}, &DraftError{Reason: ReasonDraftLive, Msg: fmt.Sprintf("%s already has a draft waiting (%s)", d.Image, o.ID)}
		}
	}
	if waiting >= MaxWaitingDrafts {
		return StoredDraft{}, &DraftError{Reason: ReasonDraftsFull, Msg: fmt.Sprintf("%d drafts are waiting already; install or discard one first", waiting)}
	}
	if err := os.MkdirAll(e.draftsDir(), 0o700); err != nil {
		return StoredDraft{}, err
	}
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

// saveDraft rewrites a kept draft's file (Discard's mark), re-encoded from
// what DecodeDraft read, as Propose writes it:
// never the proposer's bytes, which Go's JSON reads case-insensitively and
// last-key-wins, so nothing that reads the file reads another draft.
func (e *Engine) saveDraft(sd StoredDraft) error {
	b, err := json.MarshalIndent(sd, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(e.draftPath(sd.ID), b, 0o600)
}

// Drafts lists every draft, oldest first, as a listing shows it.
func (e *Engine) Drafts() ([]DraftView, error) {
	e.dmu.Lock()
	all, err := e.readDrafts()
	e.dmu.Unlock()
	if err != nil {
		return nil, err
	}
	now := e.Now().UTC()
	out := []DraftView{}
	for _, d := range all {
		out = append(out, DraftView{ID: d.ID, App: d.Draft.Image, State: d.state(now), Proposed: d.Proposed, By: d.By, Draft: d.Draft})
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
	now := e.Now().UTC()
	for _, d := range all {
		if d.Draft.Image == id && d.live(now) {
			return d, true, nil
		}
	}
	return StoredDraft{}, false, nil
}

// Discard marks a draft discarded, by who. It takes the op lock with
// TryLock, as Abandon does, so it never lands inside an install (ErrBusy
// while one runs). A waiting or expired draft can be discarded (nothing
// changes but the mark); one already discarded is refused.
func (e *Engine) Discard(id string, by Who) error {
	if err := by.Check(); err != nil {
		return err
	}
	if !draftIDRE.MatchString(id) {
		return &DraftError{Reason: ReasonDraftUnknown, Msg: fmt.Sprintf("no draft %q", id)}
	}
	if !e.mu.TryLock() {
		return ErrBusy
	}
	defer e.mu.Unlock()
	e.dmu.Lock()
	defer e.dmu.Unlock()
	b, err := os.ReadFile(e.draftPath(id))
	if os.IsNotExist(err) {
		return &DraftError{Reason: ReasonDraftUnknown, Msg: fmt.Sprintf("no draft %q", id)}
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
	sd.Discarded, sd.DiscardedBy = e.Now().UTC(), by
	return e.saveDraft(sd)
}

// errDraftOnPage is what a draft's review or install from anywhere but the
// Store page gets: Ronnie reviews and installs drafts on the page (D2).
func errDraftOnPage(id string) error {
	return fmt.Errorf("%q is a draft: drafts are reviewed and installed on the Store page", id)
}

// Found is what an App ID names: a catalog app, or else a waiting draft
// (Store drafts 1.3 adds installed ones). The catalog always wins.
type Found struct {
	App   catalog.App
	Draft *StoredDraft
}

// Lookup finds an App ID: the catalog's app, else its waiting draft.
func (e *Engine) Lookup(id string) (Found, bool, error) {
	if a, ok := catalog.Get(id); ok {
		return Found{App: a}, true, nil
	}
	d, ok, err := e.waitingDraft(id)
	if err != nil || !ok {
		return Found{}, false, err
	}
	return Found{Draft: &d}, true, nil
}

// App is Lookup for the sites that act on catalog apps only (a draft's
// review and install come from the Store page, its tile key never): a draft
// gets errDraftOnPage, anything else "isn't in the Store's catalog".
func (e *Engine) App(id string) (catalog.App, error) {
	f, ok, err := e.Lookup(id)
	switch {
	case err != nil:
		return catalog.App{}, err
	case !ok:
		return catalog.App{}, fmt.Errorf("%q isn't in the Store's catalog", id)
	case f.Draft != nil:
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
