package engine

import (
	"context"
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
	"github.com/ronniekai999/aurorapro-control/store/render"
)

// Record is apps/<id>/store.json: an app the Store installed, and how.
type Record struct {
	App       string           `json:"app"`
	Settings  catalog.Settings `json:"settings"`
	Image     string           `json:"image"`
	Installed time.Time        `json:"installed"`
	Op        string           `json:"op"`   // the install's journal ID
	Tile      bool             `json:"tile"` // its tile shows numbers (the key is in its .env)
	// For a draft (Store drafts 1.4 writes them): its draft id, and the host
	// port and choices it was installed with, which with the draft rebuild
	// its App (Draft.App). Undo needs only these, never the draft's file.
	Draft    string          `json:"draft,omitempty"`
	HostPort int             `json:"host_port,omitempty"`
	Choices  catalog.Choices `json:"choices,omitzero"`
}

// record reads App ID id's record (id already a valid App ID); ok is false
// when it isn't installed by the Store.
func (e *Engine) record(id string) (Record, bool, error) {
	b, err := os.ReadFile(e.recordPath(id))
	if errors.Is(err, fs.ErrNotExist) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, err
	}
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		return Record{}, false, fmt.Errorf("%s: %v", e.recordPath(id), err)
	}
	return r, true, nil
}

// records lists the Store's installed apps.
func (e *Engine) records() ([]Record, error) {
	files, err := filepath.Glob(filepath.Join(e.appsDir(), "*", "store.json"))
	if err != nil {
		return nil, err
	}
	var out []Record
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var r Record
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, fmt.Errorf("%s: %v", f, err)
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].App < out[j].App })
	return out, nil
}

// Installed lists the Store's installed apps.
func (e *Engine) Installed() ([]Record, error) { return e.records() }

// Who says who started an op: root (the command line, through the stack
// command), or the Store page, which passes the Tinyauth name of the person
// signed in. The name is kept for the record only: nothing is decided on it
// (the page decides who may use it), and it never goes into a log line.
type Who struct {
	Approval string `json:"approval,omitempty"`
	Via      string `json:"via"`            // "root" or "page"
	UID      int    `json:"uid"`            // the caller's uid, from its socket
	Name     string `json:"name,omitempty"` // the page's Tinyauth name; root's ops have none
}

// nameRE is what a Tinyauth name may be, for the record: at most 64
// letters, digits and ._@- (no spaces, quotes, slashes or line breaks).
var nameRE = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,64}$`)

// ValidName says whether name may be recorded as who started an op. The
// page holds the names in its settings to the same rule.
func ValidName(name string) bool { return nameRE.MatchString(name) }

// Check says what is wrong with a Who; an op is never journaled with one
// that's wrong.
func (w Who) Check() error {
	if w.Via == "lumi" && w.UID > 0 && lumiOwner.MatchString(w.Name) && lumiID.MatchString(w.Approval) {
		return nil
	}
	if w.Approval != "" {
		return errLumiDenied
	}
	switch {
	case w.Via == "root" && w.UID == 0 && w.Name == "":
		return nil
	case w.Via == "page" && w.UID > 0 && ValidName(w.Name):
		return nil
	case w.Via == "page" && w.UID > 0:
		return errors.New("the page's Tinyauth name must be 1 to 64 letters, digits and ._@-")
	}
	return fmt.Errorf("who started it isn't one the Store knows (%s, uid %d)", w.Via, w.UID)
}

// from says where an op came from, for its log; never the name, which is
// in the op's record only.
func (w Who) from() string {
	if w.Via == "lumi" {
		return "from Lumi"
	}
	if w.Via == "page" {
		return "from the Store page"
	}
	return "from the command line"
}

// Root is who the command line is: the stack command and aurora-store run
// as root.
var Root = Who{Via: "root", UID: 0}

// Op is one journaled operation: what it set out to do, the steps it did,
// and how to take each one back. It is saved after every step, so a crash
// leaves enough to put things back at the next start.
type Op struct {
	ID       string           `json:"id"`
	Kind     string           `json:"kind"` // install, remove, tilekey, update or apply_settings
	App      string           `json:"app"`
	Settings catalog.Settings `json:"settings"`
	State    string           `json:"state"` // running, done, rolled_back, rollback_failed
	Started  time.Time        `json:"started"`
	Ended    time.Time        `json:"ended,omitzero"`
	Steps    []Step           `json:"steps"`
	Undo     []Undo           `json:"undo"` // taken back last first
	Error    string           `json:"error,omitempty"`
	// PuttingBack is live status from the API, never set in the journal.
	PuttingBack bool     `json:"putting_back,omitempty"`
	Warnings    []string `json:"warnings,omitempty"`
	// Left is what a failed put-back couldn't take back yet. A retry
	// replaces it, and clears it once everything is back.
	Left []string `json:"left,omitempty"`
	// By is who started it (ops journaled before the Store page have none).
	By Who `json:"by,omitzero"`
	// Run is the Update all run an update op was part of (step 1.4).
	Run string `json:"run,omitempty"`
	// Admin is, for an install of an app that makes its first admin account
	// from its settings, whether this install gave it the password typed at
	// install ("typed") or found the account there ("kept"). Never the
	// password.
	Admin string `json:"admin,omitempty"`
	// AdminMade is, for such an install that typed the password, that the app
	// answered its health check with its database made and then said its
	// first admin is made (catalog FirstLogin.Made, run in its container), so
	// the admin is in it (firstAdminMade reads it, from a put-back op too).
	// Its key isn't "admin_made", which the 3.3 engine wrote on its health
	// check with the database there: so that engine's ops, put back or
	// finished, count as no record (asked again), as older engines' do.
	AdminMade bool `json:"admin_confirmed,omitempty"`
	// AdminMade33 is the 3.3 engine's "admin_made" (set on its health check
	// with the database there), kept as it was read when a later engine
	// writes the op again (a recover's put-back, an abandon), so the op's
	// record keeps its history. Never read: it vouches for nothing.
	AdminMade33 bool `json:"admin_made,omitempty"`
	// AdminAgain is, for an install that typed the password, that its review
	// asked again over a database already there (FirstAdmin.Again): if that
	// database held its admin, the app kept that account's password.
	AdminAgain bool `json:"admin_again,omitempty"`
	// AdminMadeBy is, for an install of an app that makes its first admin
	// from its settings, what its review said made the database it found
	// there (FirstAdmin.MadeBy: MadeByNone when there was none, MadeByLast,
	// MadeByStore or MadeByUnknown), for its done screen and later reviews
	// (madeByOf). "" for a users file, and for every op from an engine
	// before it was recorded, which later reviews then can't tell apart
	// (MadeByUnknown).
	AdminMadeBy string `json:"admin_made_by,omitempty"`
	// DatabaseLeft is, for such an install that typed the password, that it
	// was put back once its first start, with the password, was under way
	// (its undo pushed), and the app's database stays in its settings folder
	// (the Store never deletes app data): a first admin the app made in it
	// then has that password (set by the put-back, leftDatabase;
	// firstAdminMade reads it).
	DatabaseLeft bool `json:"database_left,omitempty"`
	// For an install of a draft (Store drafts 1.4 writes them): its draft
	// id, host port and choices, as the record has them (an undo of a draft
	// writes its draft id only, since 1.7), and MadeAppData,
	// that this install made the app's settings folder (APPDATA/<id>), which
	// is then the Store's own for that App ID: a later draft of the same ID
	// may use it (the review's folder check).
	Draft       string          `json:"draft,omitempty"`
	HostPort    int             `json:"host_port,omitempty"`
	Choices     catalog.Choices `json:"choices,omitzero"`
	MadeAppData bool            `json:"made_appdata,omitempty"`
	// ImageDigest and ImageVersion are, for a draft's install, what its
	// :latest was when it was pulled (D8): the image's digest (sha256:<hex>)
	// and its org.opencontainers.image.version label, each "" when it
	// couldn't be read or failed its rule.
	ImageDigest  string `json:"image_digest,omitempty"`
	ImageVersion string `json:"image_version,omitempty"`
	// Update is an update's record (container updates, rule 4): App is then
	// the entry's name, and its one undo, put_back, reads this with the
	// containers' live state.
	Update *UpdateRun `json:"update,omitempty"`
	// Apply is an apply-settings op's record (step 1.2b, rule 3): App is the
	// entry's name, and its one undo, settings_up, reads this.
	Apply *ApplyRun `json:"apply,omitempty"`
}

// Step is one finished step.
type Step struct {
	Name string    `json:"name"`
	At   time.Time `json:"at"`
}

// Undo is how to take one change back.
type Undo struct {
	Kind   string `json:"kind"`             // remove_file, remove_key, remove_login, restore_file, remove_dir, compose_down, compose_up, caddy_reload, put_back (an update's, rule 5), settings_up (an apply-settings', rule 3)
	Path   string `json:"path,omitempty"`   // the file or folder
	Backup string `json:"backup,omitempty"` // restore_file: the copy in the op's folder
	App    string `json:"app,omitempty"`    // compose_down, compose_up, remove_key (whose database decides)
	// Done is set (and saved) as soon as this undo has run, so a put-back
	// that's retried, or that a crash cut off, runs only what's left.
	Done bool `json:"done,omitempty"`
}

// What is what an undo acts on, for a log line: its path, or its app.
func (u Undo) What() string {
	if u.Path != "" {
		return u.Path
	}
	return u.App
}

func (e *Engine) opDir(id string) string { return filepath.Join(e.journalDir(), id) }

func (e *Engine) newOp(kind, app string, s catalog.Settings, by Who, with ...func(*Op)) (*Op, error) {
	if err := by.Check(); err != nil {
		return nil, err
	}
	now := e.Now().UTC()
	base := strings.ReplaceAll(now.Format("20060102T150405.000000000"), ".", "") + "-" + kind + "-" + app
	op := &Op{ID: base, Kind: kind, App: app, Settings: s, By: by, State: "running", Started: now}
	for _, f := range with {
		f(op) // set before its first save (an update's run)
	}
	if err := os.MkdirAll(e.journalDir(), 0o700); err != nil {
		return nil, err
	}
	// The folder is made with Mkdir, so two ops never share one.
	for i := 2; ; i++ {
		err := os.Mkdir(e.opDir(op.ID), 0o700)
		if err == nil {
			break
		}
		if !os.IsExist(err) || i > 1000 {
			return nil, err
		}
		op.ID = fmt.Sprintf("%s-%d", base, i)
	}
	// Sync the new directory entries too. Syncing op.json and its
	// immediate directory alone cannot make the new journal path durable.
	for _, dir := range []string{e.journalDir(), e.StateDir, filepath.Dir(e.StateDir)} {
		if err := syncDir(dir); err != nil {
			return nil, err
		}
	}
	return op, e.save(op)
}

// save writes the op's record atomically.
func (e *Engine) save(op *Op) error {
	if e.failSave != nil {
		if err := e.failSave(op); err != nil {
			return err
		}
	}
	b, err := json.MarshalIndent(op, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(e.opDir(op.ID), "op.json"), b, 0o600)
}

func (e *Engine) step(op *Op, name string) error {
	if e.crash != nil && e.crash(name) {
		return errCrash
	}
	op.Steps = append(op.Steps, Step{Name: name, At: e.Now().UTC()})
	e.logf(op.ID, "✓ %s", name)
	return e.save(op)
}

func (e *Engine) push(op *Op, u Undo) error {
	op.Undo = append(op.Undo, u)
	return e.save(op)
}

// backup copies path into the op's folder and returns the copy's path. Each
// copy in an op has its own name (a number first), so a file backed up twice
// in one op keeps both copies: its put-back, last first, ends on the first.
func (e *Engine) backup(op *Op, path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(e.opDir(op.ID), "backup")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	name := strings.ReplaceAll(strings.TrimPrefix(path, "/"), "/", "__")
	for n := 1; ; n++ {
		dst := filepath.Join(dir, fmt.Sprintf("%03d-%s", n, name))
		f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // a name no copy has
		if os.IsExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		f.Close()
		return dst, writeAtomic(dst, b, 0o600)
	}
}

// UpdatePutBackRunning reports whether the engine is putting this update
// back, including before the rollback has saved its first journal change.
func (e *Engine) UpdatePutBackRunning(id string) bool {
	active := e.puttingBackUpdate.Load()
	return active != nil && *active == id
}

// rollback takes the op's changes back, last first. It goes on past a
// failure, so as much as possible is put back, and reports every failure.
func (e *Engine) rollback(ctx context.Context, op *Op, cause error) error {
	if op.Kind == "apply_settings" {
		// Never rolled_back: there's nothing of the engine's to take back
		// (rule 3). Its settings_up ends it done, with cause as a warning.
		e.logf(op.ID, "✗ %s", cause)
		return e.rollbackApply(ctx, op, cause)
	}
	update := op.Kind == "update"
	if update {
		id := op.ID
		e.puttingBackUpdate.Store(&id)
		defer e.puttingBackUpdate.Store(nil)
	}
	firstFailure := op.Error == ""
	if firstFailure {
		op.Error = cause.Error() // a retry keeps the first cause
	}
	e.logf(op.ID, "✗ %s", cause)
	e.logf(op.ID, "→ putting things back")
	if update && op.Update != nil && firstFailure {
		// Preserve the first cause and any failed-candidate mark for recover.
		// With nothing to copy, the put-back may save nothing before its
		// probe. This save is best effort so a failure cannot stop the undo.
		if err := e.save(op); err != nil {
			e.logf(op.ID, "! the journal couldn't record that it's putting things back (%v); it goes on", err)
		}
	}
	var failed []string
	kept := false // something it left in place: a key in use, a folder not empty
	for i := len(op.Undo) - 1; i >= 0; i-- {
		u := op.Undo[i]
		if u.Done {
			continue // ran before this retry, or before a crash
		}
		if e.crashUndo != nil && e.crashUndo(u) {
			return errCrash
		}
		if u.Kind == "remove_key" && e.keyInUse(u.App) {
			// The app made its database with this key: taking it out would
			// leave what it stored unreadable. Kept, as its settings folder is.
			op.Undo[i].Done = true
			if err := e.save(op); err != nil {
				e.setUnsaved(op, err)
				return fmt.Errorf("%v; and the journal couldn't be saved while putting things back: %v", cause, err)
			}
			e.logf(op.ID, "✓ kept %s: %s made its database with it", u.Path, u.App)
			kept = true
			continue
		}
		var uerr error
		if u.Kind == "put_back" {
			uerr = e.putBack(ctx, op)
			if errors.Is(uerr, errCrash) {
				return errCrash // a test's crash inside the put-back: left as saved
			}
			if errors.Is(uerr, errLeaveForRecover) {
				// The engine is stopping during the put-back's probe wait:
				// the op is left as it is, and the next start's recover runs
				// the put-back again (rule 5.4), never marked failed for it.
				if serr := e.save(op); serr != nil {
					e.setUnsaved(op, serr)
				}
				if op.Kind == "update" && op.State == "rollback_failed" {
					// A person's recover of a rollback_failed update: the
					// engine's start leaves those as they are, so it's theirs
					// to run again.
					e.logf(op.ID, "→ the engine is stopping: run aurora-store recover again once it's back to put %s back", op.App)
					return fmt.Errorf("%v; the engine stopped while putting it back, and its start leaves a rollback_failed update as it is: run aurora-store recover again once it's back", cause)
				}
				e.logf(op.ID, "→ the engine is stopping: its next start puts %s back", op.App)
				return fmt.Errorf("%v; the engine stopped while putting it back, so its next start puts it back", cause)
			}
		} else {
			uerr = e.undo(ctx, u)
		}
		leftIn := errors.Is(uerr, errLeftInPlace)
		if uerr != nil && !leftIn {
			failed = append(failed, fmt.Sprintf("%s %s: %v", u.Kind, u.What(), uerr))
			e.logf(op.ID, "✗ couldn't %s %s: %v", strings.ReplaceAll(u.Kind, "_", " "), u.What(), uerr)
			continue
		}
		op.Undo[i].Done = true
		if err := e.save(op); err != nil {
			e.setUnsaved(op, err)
			return fmt.Errorf("%v; and the journal couldn't be saved while putting things back: %v", cause, err)
		}
		if leftIn {
			kept = true
			e.logf(op.ID, "✓ kept %s: it isn't empty (the Store never empties a folder)", u.What())
		} else {
			e.logf(op.ID, "✓ %s %s", strings.ReplaceAll(u.Kind, "_", " "), u.What())
		}
	}
	e.leftDatabase(op)
	kept = kept || op.DatabaseLeft
	op.Ended = e.Now().UTC()
	op.State = "rolled_back"
	op.Left = failed
	var err error
	if len(failed) > 0 {
		op.State = "rollback_failed"
		err = fmt.Errorf("%v; and putting things back failed: %s", cause, strings.Join(failed, "; "))
	} else if kept {
		// The app's data stays, and what was made with it: its log names it.
		err = fmt.Errorf("%v (everything was put back but what its log says is kept)", cause)
	} else {
		err = fmt.Errorf("%v (everything was put back)", cause)
	}
	if op.Update != nil && op.State == "rolled_back" {
		state := StateUpdate
		if op.Update.Failed {
			state = StateFailed
		}
		if uerr := e.setEntryAfter(op, state); uerr != nil {
			e.logf(op.ID, "! the update list couldn't be written (%v); the next check reads it again", uerr)
		}
	}
	if serr := e.save(op); serr != nil {
		e.setUnsaved(op, serr)
		return fmt.Errorf("%v; and the journal couldn't be saved: %v", err, serr)
	}
	return err
}

// finish records an op that ended well.
func (e *Engine) finish(op *Op) error {
	op.State = "done"
	op.Ended = e.Now().UTC()
	if err := e.save(op); err != nil {
		e.setUnsaved(op, err)
		return fmt.Errorf("it worked, but the journal couldn't record that (%v); no new operation starts until aurora-store recover can record it", err)
	}
	return nil
}

// errLeftInPlace is an undo that found its folder holding something else
// now and left it: done, and logged as kept, not as removed.
var errLeftInPlace = errors.New("left in place: it isn't empty")

func (e *Engine) undo(ctx context.Context, u Undo) error {
	switch u.Kind {
	case "remove_file", "remove_key":
		if err := os.Remove(u.Path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	case "remove_login":
		return removeLogin(u.Path)
	case "restore_file":
		b, err := os.ReadFile(u.Backup)
		if err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if filepath.Base(u.Path) == ".env" || filepath.Base(filepath.Dir(u.Path)) == "secrets" {
			mode = 0o600 // an app's .env and its secret files are root's alone
		}
		return writeAtomic(u.Path, b, mode)
	case "remove_dir":
		// Only an empty folder: the Store never deletes what's inside one.
		if err := os.Remove(u.Path); err != nil && !os.IsNotExist(err) {
			if entries, rerr := os.ReadDir(u.Path); rerr == nil && len(entries) > 0 {
				return errLeftInPlace // something else is in it now; leave it
			}
			return err
		}
		return nil
	case "compose_down":
		if _, err := os.Stat(e.composePath(u.App)); err == nil {
			if _, err := e.compose(ctx, u.App, "down"); err == nil {
				return nil
			}
		}
		// No compose file (a crash came between), or compose couldn't take
		// it down: remove the container by name, so none is left running
		// once its files are gone.
		out, err := e.Run.Run(ctx, "docker", "rm", "-f", u.App)
		if err != nil && !strings.Contains(out, "No such container") {
			return fmt.Errorf("%s", firstLine(out, err))
		}
		return nil
	case "compose_up":
		out, err := e.compose(ctx, u.App, "up", "-d")
		if err != nil {
			return fmt.Errorf("%s", lastLine(out, err))
		}
		return nil
	case "caddy_reload":
		return e.reloadCaddy(ctx)
	}
	return fmt.Errorf("unknown undo %q", u.Kind)
}

// keyInUse says whether app id's settings folder holds the database its
// first start makes (catalog FirstLogin): its key, made with it, is kept.
func (e *Engine) keyInUse(id string) bool {
	f, ok, err := e.Lookup(id)
	if err != nil {
		return true // can't tell: keep the key, the safe side
	}
	if !ok || f.IsDraft() {
		return false // a draft has no first login, so no key made with a database
	}
	a := f.App
	st, err := e.stack()
	if err != nil {
		return true // can't tell: keep the key, the safe side
	}
	return e.hasDatabase(a, st)
}

// leftDatabase records and logs, for an install that typed its first
// admin's password (an app that makes the admin from its settings) and is
// being put back, that the app's database stays in its settings folder once
// its first start, with that password, was under way (the start's undo,
// compose_down, is pushed just before it): the Store never deletes app
// data, so the put-back leaves it, and a first admin the app made in it
// then has that password (Op.DatabaseLeft). There, a database the install's
// review found none of was made by that start; one already there
// (Op.AdminAgain) may hold an admin of its own instead.
//
// Only for an op this engine or a later one started, which records what its
// review found (Op.AdminMadeBy): one from an engine before it (3.3's has no
// AdminAgain either) can't say whether the database was there before it, so
// nothing is claimed for it, and its page reads as it did.
func (e *Engine) leftDatabase(op *Op) {
	if op.Kind != "install" || op.Admin != "typed" || op.DatabaseLeft || op.AdminMadeBy == "" || !firstStartBegan(op) {
		return
	}
	a, ok := catalog.Get(op.App)
	if !ok || a.FirstLogin == nil || a.FirstLogin.Users {
		return
	}
	st, err := e.stack()
	if err != nil || !e.hasDatabase(a, st) {
		return
	}
	op.DatabaseLeft = true
	db := filepath.Join(render.AppDataDir(a, st), a.FirstLogin.Database)
	if op.AdminMadeBy == MadeByNone && !op.AdminAgain {
		e.logf(op.ID, "✓ kept %s: this install's first start made it, with the password typed for it (the Store never deletes app data)", db)
		return
	}
	e.logf(op.ID, "✓ kept %s: it was there before this install, whose first start may have run over it with the password typed for it (the Store never deletes app data)", db)
}

// Recover puts back what didn't end cleanly: an op still "running" (the
// engine stopped during it) and one whose put-back failed earlier (each undo
// is safe to run again). Only an app's newest op is replayed: an older one
// never runs over what came after it. "aurora-store recover" runs it
// (RecoverWith); the engine's own start runs RecoverAtStart.
func (e *Engine) Recover(ctx context.Context) []error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.recoverLocked(ctx, RecoverOpts{}, false)
}

// RecoverAtStart is Recover as the engine runs it once at start, before it
// takes requests, with no person asking: an update whose put-back already
// ended rollback_failed is left as it is, and named, for aurora-store
// recover. A put-back's pass is for a person who has read the op: it stops
// the app if it's running (a recover's settle), and restores a self-updating
// container's copies again, setting aside whatever it wrote since, which an
// app brought up by hand and used for days would lose at a reboot (PR #47's
// review). An op still running (the engine went down during it) and any
// other kind's rollback_failed are put back as Recover puts them.
func (e *Engine) RecoverAtStart(ctx context.Context) []error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.recoverLocked(ctx, RecoverOpts{}, true)
}

// RecoverNow is Recover for a request: it doesn't wait behind a running op.
func (e *Engine) RecoverNow(ctx context.Context) []error {
	return e.RecoverWith(ctx, RecoverOpts{})
}

// RecoverOpts is how a request's recover runs (aurora-store recover).
type RecoverOpts struct {
	// RestoreAgain names an update op whose put-back restores its copies
	// again regardless of what it restored before (--restore-again).
	RestoreAgain string
	// Started is called once the engine's lock is held, before anything is
	// put back: the request answers then rather than when it ends.
	Started func()
	// Op is called with true before an op's put-back and false after, so the
	// API reads it as running meanwhile.
	Op func(id string, on bool)
}

// RecoverWith is Recover for a request: it doesn't wait behind a running op,
// says when it has started, and says which op it's putting back.
func (e *Engine) RecoverWith(ctx context.Context, o RecoverOpts) []error {
	if !e.mu.TryLock() {
		return []error{ErrBusy}
	}
	defer e.mu.Unlock()
	if o.Started != nil {
		o.Started()
	}
	return e.recoverLocked(ctx, o, false)
}

// RecoverRestoreAgain is aurora-store recover --restore-again <op>: the
// update op's put-back restores its copies again regardless of what it
// restored before (rule 5.1; the runbook says when: only if the new image ran
// on the restored files where the engine couldn't see it), then recover runs.
func (e *Engine) RecoverRestoreAgain(ctx context.Context, id string) []error {
	return e.RecoverWith(ctx, RecoverOpts{RestoreAgain: id})
}

// markRestoreAgain clears an update op's restored record (called with mu
// held), so its put-back's next pass restores every container.
func (e *Engine) markRestoreAgain(ctx context.Context, id string, ops []*Op, newest map[string]string) error {
	for _, op := range ops {
		if op.ID != id {
			continue
		}
		switch {
		case op.Kind != "update" || op.Update == nil || !op.Update.CopiesComplete:
			return fmt.Errorf("operation %s is no update with copies to restore", op.ID)
		case op.State != "running" && op.State != "rollback_failed":
			return fmt.Errorf("operation %s ended (%s); there's nothing to put back", op.ID, op.State)
		case newest[op.App] != id:
			return fmt.Errorf("a newer operation for %s came after %s, so its copies won't be restored", op.App, id)
		case len(op.Undo) != 1 || op.Undo[0].Kind != "put_back" || op.Undo[0].Done:
			return fmt.Errorf("operation %s has no pending put-back", id)
		}
		if err := e.verifyRestoreFolders(ctx, op.Update); err != nil {
			return err
		}
		op.Update.Restored = nil
		if err := e.save(op); err != nil {
			return err
		}
		e.logf(op.ID, "→ asked to restore its copies again")
		return nil
	}
	return fmt.Errorf("no operation %s", clipID(id))
}

func (e *Engine) recoverLocked(ctx context.Context, o RecoverOpts, atStart bool) []error {
	hook := o.Op
	e.recovering = true
	defer func() {
		e.recovering = false
		// A failed save can leave a later Tinyauth op unexamined,
		// including at startup when the gate has no previous hold.
		if e.unsaved != nil && e.Gate != nil {
			e.Gate.SetJournalReadable(false)
		}
	}()
	// First, the ending this engine couldn't save: the engine knows how that
	// op ended, so it records it rather than putting it back.
	if e.unsaved != nil {
		if err := e.save(e.unsaved); err != nil {
			return []error{fmt.Errorf("the journal still can't be saved: %v", err)}
		}
		e.clearUnsaved()
	}
	// An op the journal still shows as running after a restart is put back:
	// the engine can't tell whether it ended well, so it takes the safe side.
	ops, err := e.recoveryOps()
	if err != nil {
		if e.Gate != nil {
			e.Gate.SetJournalReadable(false)
		}
		return []error{err}
	}
	newest := map[string]string{}
	for _, op := range ops {
		newest[op.App] = op.ID // ops are oldest first
	}
	// Only edit the fresh disk record after saving any in-memory ending
	// and checking the whole journal. OpByID can share an unsaved update
	// with concurrent readers and adds a display-only warning.
	if o.RestoreAgain != "" {
		if err := e.markRestoreAgain(ctx, o.RestoreAgain, ops, newest); err != nil {
			return []error{err}
		}
	}
	var errs []error
	for _, op := range ops {
		if op.State != "running" && op.State != "rollback_failed" {
			continue
		}
		if newest[op.App] != op.ID {
			if e.Gate != nil && op.changesTinyauth() {
				e.Gate.Suspend()
			}
			errs = append(errs, fmt.Errorf("operation %s didn't end cleanly, but a newer one for %s came after it, so it isn't replayed; look at it (aurora-store status %s), then set it aside: aurora-store abandon %s", op.ID, op.App, op.ID, op.ID))
			continue
		}
		if atStart && op.Kind == "update" && op.State == "rollback_failed" {
			if op.Update != nil {
				if gate := e.tinyauthGate(op.Update.Entry); gate != nil {
					gate.Suspend()
				}
			}
			errs = append(errs, fmt.Errorf("update %s ended rollback_failed, and the engine's start leaves it as it is; read aurora-store status %s, then run aurora-store recover", op.App, op.ID))
			continue
		}
		cause := fmt.Errorf("the engine stopped during %s %s", op.Kind, op.App)
		if op.State == "rollback_failed" {
			cause = fmt.Errorf("putting back %s %s again", op.Kind, op.App)
		}
		e.logf(op.ID, "→ %v", cause)
		if hook != nil {
			hook(op.ID, true)
		}
		err := e.rollback(ctx, op, cause)
		if hook != nil {
			hook(op.ID, false)
		}
		// Reported unless everything went back and the journal says so: a
		// put-back that failed, or one that stopped because the journal
		// couldn't be saved (the op still reads as running).
		if err != nil && (op.State != "rolled_back" || e.unsavedIs(op.ID)) {
			errs = append(errs, err)
		}
		if e.unsavedIs(op.ID) {
			// There is only one slot for an ending the journal couldn't
			// save. Preserve it and leave later ops and runs for the retry.
			return errs
		}
	}
	if e.Gate != nil {
		// A rejected restore request or a failed journal save above may
		// have left a pending Tinyauth operation unexamined.
		e.Gate.SetJournalReadable(true)
	}
	// An Update all run a crash or a stop cut short (step 1.4): stopped,
	// each entry's outcome read from its op as it's left now.
	if err := e.stopStaleRuns(); err != nil {
		errs = append(errs, fmt.Errorf("an Update all run cut short couldn't be marked stopped: %v", err))
	}
	return errs
}

// recoveryOps checks the private backup trees before any operation is
// replayed or --restore-again clears a restore record. Do this once per
// recovery, not on every status poll while an update is running.
func (e *Engine) recoveryOps() ([]*Op, error) {
	ops, err := e.ops()
	if err != nil {
		return nil, err
	}
	var pendingAuth string
	for _, op := range ops {
		if op.State != "running" && op.State != "rollback_failed" {
			continue
		}
		// A later update or settings apply could resume the gate while
		// an earlier Tinyauth operation is still awaiting recovery.
		if op.changesTinyauth() {
			if pendingAuth != "" {
				return nil, fmt.Errorf("two unfinished Tinyauth operations: %s and %s", pendingAuth, op.ID)
			}
			pendingAuth = op.ID
		}
		if op.Kind == "update" && op.Update == nil {
			// Even if the steps are gone too, a backup cannot belong to
			// the initial save, which precedes any change to the service.
			if _, err := os.Lstat(filepath.Join(e.opDir(op.ID), "copies")); !os.IsNotExist(err) {
				return nil, fmt.Errorf("journal %s: can't rule out backups for a missing update record", op.ID)
			}
		}
		if op.Update != nil && op.Update.CopiesComplete {
			if err := e.checkBackup(op); err != nil {
				return nil, fmt.Errorf("journal %s: %w", op.ID, err)
			}
		}
	}
	return ops, nil
}

// ops reads every journaled op, oldest first.
func (e *Engine) ops() ([]*Op, error) {
	dirs, err := os.ReadDir(e.journalDir())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []*Op
	for _, d := range dirs {
		if d.Type()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("journal %s: unexpected symbolic link", d.Name())
		}
		if !d.IsDir() {
			continue
		}
		op, ok, err := e.readOp(d.Name())
		if err != nil {
			return nil, fmt.Errorf("journal %s: %w", d.Name(), err)
		}
		if !ok {
			entries, err := os.ReadDir(e.opDir(d.Name()))
			if err != nil {
				return nil, err
			}
			if len(entries) != 0 {
				return nil, fmt.Errorf("journal %s: non-empty operation folder is missing op.json", d.Name())
			}
			continue // a crash between making the folder and recording the op
		}
		out = append(out, &op)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Abandon sets aside an op that didn't end cleanly, once a person has looked
// at what it left: new ops start again. It changes nothing on the server.
func (e *Engine) Abandon(id, note string) error {
	if !e.mu.TryLock() {
		return ErrBusy
	}
	defer e.mu.Unlock()
	var op Op
	var ok bool
	var err error
	if e.unsaved != nil && e.unsaved.ID == id {
		// The ending only this engine knows (OpByID would add a note to it).
		op, ok = *e.unsaved, true
		op.Undo = append([]Undo(nil), e.unsaved.Undo...)
		op.Warnings = append([]string(nil), e.unsaved.Warnings...)
		op.Left = append([]string(nil), e.unsaved.Left...)
	} else if op, ok, err = e.OpByID(id); err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no operation %s", id)
	}
	if op.State != "running" && op.State != "rollback_failed" {
		return fmt.Errorf("operation %s ended (%s); there's nothing to set aside", id, op.State)
	}
	op.State = "abandoned"
	op.Ended = e.Now().UTC()
	op.Warnings = append(op.Warnings, "Set aside by hand: "+note)
	if err := e.save(&op); err != nil {
		return err
	}
	if e.unsaved != nil && e.unsaved.ID == id {
		e.clearUnsaved()
	}
	if op.changesTinyauth() && e.Gate != nil {
		// Discard any result left by the interrupted operation. The next
		// gate check will inspect the container the operator leaves in place.
		e.Gate.Suspend()
		e.Gate.Resume()
	}
	return nil
}

// Activity lists the most recent ops, newest first.
func (e *Engine) Activity(n int) ([]Op, error) {
	e.umu.Lock()
	defer e.umu.Unlock()
	ops, err := e.ops()
	if err != nil {
		return nil, err
	}
	var out []Op
	for i := len(ops) - 1; i >= 0 && len(out) < n; i-- {
		op := ops[i]
		if e.unsaved != nil && e.unsaved.ID == op.ID && op.Update != nil && op.Update.UncopiedLeftStopped {
			// A newer failure may have invalidated this confirmation.
			op.Update.UncopiedLeftStopped = false
			op.Left = append([]string(nil), e.unsaved.Left...)
		}
		out = append(out, *op)
	}
	return out, nil
}

// OpByID reads one op. An ending the journal couldn't save is read from
// memory, so a caller following the op sees how it really ended.
func (e *Engine) OpByID(id string) (Op, bool, error) {
	if id == "" || strings.ContainsAny(id, "/\\") || strings.HasPrefix(id, ".") {
		return Op{}, false, nil
	}
	e.umu.Lock()
	if e.unsaved != nil && e.unsaved.ID == id {
		op := *e.unsaved
		op.Warnings = append(append([]string(nil), e.unsaved.Warnings...), "The journal couldn't record this ending; aurora-store recover records it.")
		if op.Update != nil && op.Update.UncopiedLeftStopped {
			u := *op.Update
			u.UncopiedLeftStopped = false
			op.Update = &u
		}
		e.umu.Unlock()
		return op, true, nil
	}
	e.umu.Unlock()
	return e.readOp(id)
}

// readOp reads only what's on disk, never an unsaved ending.
func (e *Engine) readOp(id string) (Op, bool, error) {
	dir := e.opDir(id)
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return Op{}, false, nil
	}
	if err != nil {
		return Op{}, false, err
	}
	if !info.IsDir() {
		return Op{}, false, errors.New("the operation folder isn't a plain directory")
	}
	file := filepath.Join(dir, "op.json")
	info, err = os.Lstat(file)
	if os.IsNotExist(err) {
		return Op{}, false, nil
	}
	if err != nil {
		return Op{}, false, err
	}
	if !info.Mode().IsRegular() {
		return Op{}, false, fmt.Errorf("the operation record %s isn't a plain file", file)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return Op{}, false, err
	}
	var op Op
	if err := json.Unmarshal(b, &op); err != nil {
		return Op{}, false, err
	}
	// Recovery writes to the recorded ID. Never let a misplaced or
	// incomplete record redirect a save or silently count as finished.
	if op.ID != id || op.App == "" || op.Kind == "" {
		return Op{}, false, errors.New("the operation's identity is missing or doesn't match its journal folder")
	}
	switch op.State {
	case "running", "rollback_failed":
		if err := op.checkRecovery(); err != nil {
			return Op{}, false, err
		}
	case "rolled_back", "done", "abandoned":
	default:
		return Op{}, false, errors.New("the journal has no recognized operation state")
	}
	return op, true, nil
}

// Classify even an initial save consistently when placing and releasing a hold.
func (op *Op) changesTinyauth() bool {
	return op.App == probeTinyauth && (op.Kind == "update" || op.Kind == "apply_settings")
}

// checkRecovery distinguishes a crash before the first action from an
// incomplete record that would otherwise skip recovery or act on another app.
// Older records can lack optional project and caller information.
func (op *Op) checkRecovery() error {
	oneUndo := func(kind string) bool {
		return len(op.Undo) == 1 && op.Undo[0].Kind == kind && op.Undo[0].App == op.App
	}
	initial := op.State == "running" && len(op.Steps) == 0 && op.Ended.IsZero() &&
		op.Error == "" && len(op.Left) == 0 && len(op.Warnings) == 0 && !op.PuttingBack && len(op.Undo) == 0
	switch op.Kind {
	case "update":
		if op.Apply != nil || (len(op.Undo) != 0 && (!oneUndo("put_back") || op.Update == nil)) {
			return errors.New("inconsistent update recovery record")
		}
		// Only the initial save can lack both the update and its undo.
		// A failed rollback, in particular, always had a put-back.
		if op.Update == nil && !initial {
			return errors.New("the update is missing its recovery record")
		}
		if op.State == "rollback_failed" && !oneUndo("put_back") {
			return errors.New("the failed update is missing its put-back")
		}
		if u := op.Update; u != nil {
			if u.Entry.Name != op.App {
				return errors.New("the update entry doesn't match the operation")
			}
			if !u.Entry.validRecoveryServices() || !u.validRecoveryTargets() {
				return errors.New("inconsistent update services in the journal")
			}
			if oneUndo("put_back") && !u.validRecoveryImages(op.ID) {
				return errors.New("inconsistent update image IDs, references or rollback tags")
			}
			// A restore saves all services together. A partial record
			// would let restoreCopies skip a service that never finished.
			if u.Restored != nil {
				if !u.CopiesComplete || len(u.Restored) != len(u.Entry.Services) {
					return errors.New("incomplete restore record")
				}
				for _, svc := range u.Entry.Services {
					if _, ok := u.Restored[svc]; !ok {
						return errors.New("incomplete restore record")
					}
				}
			}
			if (u.Phase == phaseRecreating || u.Phase == phaseProbing) && !u.Entry.Copies.empty() && !u.CopiesComplete {
				return errors.New("the update advanced without a complete backup")
			}
			switch u.Phase {
			case "":
			case phaseTagged, phaseStopping, phaseCopying, phaseRecreating, phaseProbing:
				if !oneUndo("put_back") {
					return errors.New("the update is missing its put-back")
				}
			default:
				return errors.New("unknown update phase")
			}
		}
	case "apply_settings":
		if op.Update != nil || (op.Apply == nil && !initial) ||
			(op.Apply != nil && (op.Apply.Entry.Name != op.App || !op.Apply.Entry.validRecoveryServices() || !oneUndo("settings_up"))) {
			return errors.New("inconsistent settings recovery record")
		}
	case "install", "remove", "tilekey":
		if op.Update != nil || op.Apply != nil {
			return errors.New("unexpected update or settings record")
		}
	default:
		return errors.New("unknown operation kind")
	}
	return nil
}

// Check the inputs to retagBack before recovery stops a service or
// restores any files. A reference change can have a second saved tag.
func (u *UpdateRun) validRecoveryImages(id string) bool {
	if u.Rollback != rollbackTag(u.Entry.Name, id) ||
		!digestRE.MatchString(u.Running) || !digestRE.MatchString(u.Candidate) || u.Running == u.Candidate {
		return false
	}
	for _, ref := range []string{u.Ref, u.Made} {
		if !validRef(ref) || pinned(ref) || idLike(ref) {
			return false
		}
	}
	if u.RefNamed {
		return u.Ref != u.Made && u.RefTag == u.Rollback+"-ref"
	}
	return u.RefTag == ""
}

// Check the snapshot against its own service records. The installed list
// may have changed since this operation started.
func (ent UpdateEntry) validRecoveryServices() bool {
	if len(ent.Services) == 0 || len(ent.Services) != len(ent.Probes) {
		return false
	}
	seen := map[string]bool{}
	for _, svc := range ent.Services {
		if !catalogTagRE.MatchString(svc) || seen[svc] || ent.Probes[svc].Kind == "" {
			return false
		}
		// These probes select the gate and the guarded recovery steps.
		// A damaged record must never turn them into ordinary services.
		p := ent.Probes[svc]
		switch svc {
		case probeTinyauth:
			// Both versions use the fixed host address, never a published
			// port. Earlier journals kept the v3 health path.
			if len(ent.Services) != 1 || p.Kind != probeTinyauth || p.Port != 0 ||
				(p.Path != tinyauthHealth && p.Path != "/api/healthcheck") {
				return false
			}
		case probeCaddy:
			if len(ent.Services) != 1 || p != (UpdateProbe{Kind: probeCaddy}) {
				return false
			}
		case "wg-easy":
			if len(ent.Services) != 1 || p != (UpdateProbe{Kind: probeFront, Port: 51821}) {
				return false
			}
		}
		seen[svc] = true
	}
	return seen[ent.Name]
}

func (u *UpdateRun) validRecoveryTargets() bool {
	// A legacy record can omit container IDs. A stop interrupted while
	// inspecting the containers can have only some FinishedAt values.
	if u.Containers != nil && !u.hasUncopiedStopTargets() {
		return false
	}
	if u.Stopped != nil && u.Phase != phaseStopping && len(u.Stopped) != len(u.Entry.Services) {
		return false
	}
	for svc := range u.Stopped {
		if _, ok := u.Entry.Probes[svc]; !ok {
			return false
		}
	}
	if u.CopiesComplete && u.Phase != phaseCopying && u.Phase != phaseRecreating && u.Phase != phaseProbing {
		return false
	}
	if u.Folders != nil || u.CopiesComplete {
		if len(u.Folders) != len(u.Entry.Services) || u.Entry.Copies.empty() {
			return false
		}
		seen := map[string]bool{}
		for _, svc := range u.Entry.Services {
			dir := u.Folders[svc]
			if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || dir == "/" || seen[dir] {
				return false
			}
			seen[dir] = true
		}
	}
	return true
}

// writeAtomic writes a file through a temporary file in the same folder.
func writeAtomic(path string, b []byte, mode os.FileMode) error {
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
	if err := os.Rename(name, path); err != nil {
		return err
	}
	// The folder too, so the rename survives a power cut: an update's
	// phase is saved before the command it names runs (rule 4.3), and a
	// journal that went back a step after one would put it back wrongly
	// (PR #47's review).
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
