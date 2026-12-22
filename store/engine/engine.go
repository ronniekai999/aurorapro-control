// Package engine reviews, installs and removes catalog apps on the server,
// and keeps the drafts a proposer suggests (drafts.go). It runs as root
// (aurora-store.service) and is the only part of the Store that changes
// anything. On the server it writes only apps/<id>/, caddy-apps/<id>.caddy
// and APPDATA/<id>, its own state (the journal, drafts/, updates.json), and,
// for the update check, Docker's image store (images it pulls by digest and
// its own aurora-store/candidate tags); every
// change to an app is journaled first, so a failure, or a crash, puts
// things back as they were. It never deletes app data, and it runs one
// operation at a time.
package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/stack"
)

// Runner runs a command and returns its combined output.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) (string, error)
}

// Prober checks an app from outside its container.
type Prober interface {
	// Health asks the app itself: GET http://127.0.0.1:<port><path> answers 200.
	Health(ctx context.Context, port int, path string) error
	// FrontPage asks a draft's app (catalog Health.FrontPage, D9): GET
	// http://127.0.0.1:<port>/ answers 2xx, 3xx (not followed), 401 or 403,
	// as an app that sends its front page to its login does. Anything else,
	// or no answer, fails.
	FrontPage(ctx context.Context, port int) error
	// Key asks the app's API with a key: GET http://127.0.0.1:<port><path>
	// with "Authorization: Bearer <key>" answers 200. An answer that refuses
	// the key (401 or 403) is a *KeyRefused, which waiting won't change.
	Key(ctx context.Context, port int, path, key string) error
	// Address asks through Caddy, as a visitor would: https://<host>/ must be
	// answered by Tinyauth (a redirect to its login or a 401, never the app),
	// and, when public, https://<host><healthPath> by the app with a 200.
	Address(ctx context.Context, host, healthPath string, public bool) error
}

// Registry asks the registry, through the Docker daemon (GET
// /distribution/{ref}/json over its own socket), for the digest a reference
// names now, without pulling: a manifest list's index digest for a
// multi-platform image.
type Registry interface {
	// LocalManifest returns an unambiguous native manifest digest or "".
	LocalManifest(ctx context.Context, id string) string
	Digest(ctx context.Context, ref string) (string, error)
}

// Engine does the Store's work.
type Engine struct {
	StackDir string // /opt/mediastack
	StateDir string // /var/lib/aurora-store: journal and review scratch
	ProcNet  string // /proc/net, for the port check

	Run   Runner
	Probe Prober
	Now   func() time.Time
	Chown func(path string, uid, gid int) error
	// Rand is where generated keys come from (nil: crypto/rand). A test
	// seam: the engine's secret generation.
	Rand io.Reader

	// Log receives an operation's progress lines (op ID, line). Lines name
	// files, steps and commands, never secret values.
	Log func(op, line string)

	HealthTimeout  time.Duration // how long a started app gets to answer (healthTimeout; a stopped or crash-looping container is let go early)
	RunningFor     time.Duration // an update's probe for an entry with no published port: running this long without a restart (0: runningFor)
	AddressTimeout time.Duration // how long Caddy gets to serve the address (certificate included)
	KeyTimeout     time.Duration // how long the app gets to write its API key
	MadeTimeout    time.Duration // how long the app's check that its first admin is made gets (madeTimeout)
	// ValidateTimeout bounds each of Caddy's validates in its update
	// (container updates 1.3; 0: validateTimeout).
	ValidateTimeout time.Duration
	Poll            time.Duration // between health, address and key checks
	// Stopping, once closed, ends every wait at once (errStopping), so an
	// op a stop finds waiting on the app puts itself back rather than
	// holding the stop for up to HealthTimeout. The server closes it on
	// SIGTERM; nil never ends a wait.
	Stopping <-chan struct{}
	// Gate closes Store page access while Tinyauth changes and checks the
	// active container before resuming access. Operations that would change
	// Tinyauth require a gate.
	Gate PageGate
	// runActive is set while an Update all run holds the lock (step 1.4): the
	// nightly check is skipped then, and nightlySkippedAt (when it was due,
	// Unix nanoseconds) tells the run to say so in the list's note.
	runActive        atomic.Bool
	nightlySkippedAt atomic.Int64
	// endedRuns holds each run this engine ended whose end the list
	// couldn't record, by id, until recover records it.
	endedMu   sync.Mutex
	endedRuns map[string]Run
	// nightlyPoll is how often a nightly check waiting for another op's
	// lock looks again (whether a run has taken it meanwhile); nightlyMarked
	// is a test's look between its skip mark and its second read.
	nightlyPoll   time.Duration
	nightlyMarked func()

	mu sync.Mutex // one operation at a time
	// dmu guards the drafts folder: every read and write of it (propose's
	// checks and write, a discard, a lookup or review's read). Taken after
	// mu wherever both are held, so the two never deadlock, and held only
	// around the folder's own reads and writes: Lookup, waitingDraft,
	// installedDraft, draftForReview, Drafts, Propose and Discard each take
	// it themselves, and a sync.Mutex can't be taken twice, so nothing calls
	// them with it held. An install needs none: it holds mu from its review
	// to its op, and only Discard (which needs mu) changes a draft's file.
	dmu sync.Mutex

	// broken is set when the journal couldn't record how an op ended: until
	// the engine restarts (and Recover reads the journal again), no new op
	// starts, so nothing is built on a record that's wrong.
	broken  error
	unsaved *Op // the op whose ending couldn't be saved, tried again by Recover
	// recovering is set while recover puts ops back (with mu held): an
	// update's put-back then stops the entry's running containers first
	// (settle).
	recovering bool
	umu        sync.Mutex // guards broken and unsaved for their readers without mu (OpByID, unfinished)
	// The active update put-back's ID, read by status without the engine lock.
	puttingBackUpdate atomic.Pointer[string]

	// Reg asks the registry, through the Docker daemon, for a reference's
	// current digest (container updates, rule 1); nil: every entry reads
	// unreadable.
	Reg Registry
	// CheckLog receives an update check's lines (fixed words only, rule 9):
	// a check isn't an op, so it has no op log.
	CheckLog func(line string)
	checks   checkState
	// lumiLogged holds each approval whose refusal is in the log
	// (logLumiRefusal). Only a genuine approval adds one.
	lumiLogged sync.Map
	// freeSpace is the bytes free on the filesystem holding path (nil:
	// statfs); ownerUID is whom rule 9 wants a project to belong to (0, root;
	// tests set their own uid).
	freeSpace func(path string) (uint64, error)
	// checkUnlocked is a test's hook, run once a check has released the
	// engine's lock and before it clears its mark.
	checkUnlocked func()
	ownerUID      int
	// precheckFor is rule 4.1's bound in tests (0: updatePrecheck).
	precheckFor time.Duration
	// ranSince is when an update's wait first saw each container running
	// (ranFor), by service and run (its restart count and StartedAt); used
	// with mu held.
	ranSince map[string]time.Time

	// Test seams: crash makes a step return as if the process died there
	// (no rollback); failSave fails a journal save.
	crash func(step string) bool
	// crashUndo does the same just before a put-back runs an undo.
	crashUndo func(u Undo) bool
	// lumiChecked runs between LumiUpdate's two looks at an approval.
	lumiChecked func()
	failSave    func(op *Op) error
}

// setUnsaved records an ending the journal couldn't save (called with mu held).
func (e *Engine) setUnsaved(op *Op, err error) {
	e.umu.Lock()
	defer e.umu.Unlock()
	cp := *op
	cp.Undo = append([]Undo(nil), op.Undo...)
	e.broken, e.unsaved = err, &cp
}

// unsavedIs says whether the ending the journal couldn't save is op id's.
func (e *Engine) unsavedIs(id string) bool {
	e.umu.Lock()
	defer e.umu.Unlock()
	return e.unsaved != nil && e.unsaved.ID == id
}

// clearUnsaved forgets it once saved (called with mu held).
func (e *Engine) clearUnsaved() {
	e.umu.Lock()
	defer e.umu.Unlock()
	e.broken, e.unsaved = nil, nil
}

// errCrash is the test seam's "the process died here".
var errCrash = errors.New("simulated crash")

// unfinishedOp is ready's refusal for an op not finished or put back.
type unfinishedOp struct{ *Op }

func (u *unfinishedOp) Error() string {
	return fmt.Sprintf("operation %s (%s %s) wasn't finished or put back fully; see aurora-store status %s, then run aurora-store recover to put it back (or, once you've looked, aurora-store abandon %s)", u.ID, u.Kind, u.App, u.ID, u.ID)
}

// ready says whether a new op may start: the journal must hold no op that
// wasn't finished or put back fully. Called with mu held.
func (e *Engine) ready() error { return e.unfinished() }

// unfinished is ready's answer without the engine's lock, which may be out of
// date by the time it's read: an op under way reads as unfinished.
func (e *Engine) unfinished() error {
	if e.stopping() {
		return errNotNow
	}
	e.umu.Lock()
	broken := e.broken
	e.umu.Unlock()
	if broken != nil {
		return fmt.Errorf("the journal couldn't record how the last operation ended (%v); fix that (disk space?), then run aurora-store recover to record it", broken)
	}
	ops, err := e.ops()
	if err != nil {
		return fmt.Errorf("couldn't read the journal: %v", err)
	}
	for _, op := range ops {
		switch op.State {
		case "running", "rollback_failed":
			return &unfinishedOp{op}
		}
	}
	return nil
}

// New returns an engine with the server's defaults.
func New(stackDir, stateDir string, run Runner, probe Prober) *Engine {
	return &Engine{
		StackDir: stackDir, StateDir: stateDir, ProcNet: "/proc/net",
		// Lchown: a settings folder the engine just made is handed over as
		// itself, never through a link something put in its place.
		Run: run, Probe: probe, Now: time.Now, Chown: os.Lchown,
		Log:           func(string, string) {},
		HealthTimeout: healthTimeout, AddressTimeout: 3 * time.Minute,
		KeyTimeout: 90 * time.Second, MadeTimeout: madeTimeout, Poll: 2 * time.Second,
	}
}

// KeyRefused is the app refusing a key (its API answered 401 or 403).
type KeyRefused struct{ Status int }

func (k *KeyRefused) Error() string {
	if k.Status == 403 {
		return "the app knows the key but says it isn't allowed what the tile reads (403): make one with the ability its page names"
	}
	return fmt.Sprintf("the app refused the key (%d): check it's the whole key", k.Status)
}

// ErrBusy is returned when another operation is running.
var ErrBusy = errors.New("another Store operation is running; try again when it's done")

func (e *Engine) appsDir() string         { return filepath.Join(e.StackDir, "apps") }
func (e *Engine) appDir(id string) string { return filepath.Join(e.appsDir(), id) }
func (e *Engine) composePath(id string) string {
	return filepath.Join(e.appDir(id), "compose.yaml")
}
func (e *Engine) envPath(id string) string    { return filepath.Join(e.appDir(id), ".env") }
func (e *Engine) recordPath(id string) string { return filepath.Join(e.appDir(id), "store.json") }
func (e *Engine) caddyDir() string            { return filepath.Join(e.StackDir, "caddy-apps") }
func (e *Engine) routePath(id string) string  { return filepath.Join(e.caddyDir(), id+".caddy") }
func (e *Engine) journalDir() string          { return filepath.Join(e.StateDir, "journal") }

func (e *Engine) stack() (stack.Stack, error) { return stack.Load(e.StackDir) }

func (e *Engine) app(id string) (catalog.App, error) {
	a, err := e.App(id)
	if err != nil {
		return catalog.App{}, err
	}
	return a, a.Check()
}

func (e *Engine) logf(op, format string, args ...any) {
	if e.Log != nil {
		e.Log(op, fmt.Sprintf(format, args...))
	}
}

// compose runs docker compose for an app's project.
func (e *Engine) compose(ctx context.Context, id string, args ...string) (string, error) {
	full := append([]string{"compose", "-f", e.composePath(id)}, args...)
	return e.Run.Run(ctx, "docker", full...)
}

// wait polls check until it succeeds or the timeout passes, returning the
// last error. A check's *stopWait ends it at once, and so does the engine
// stopping (a *stopWait wrapping errStopping, with the last error).
func (e *Engine) wait(ctx context.Context, timeout time.Duration, check func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var last error
	for {
		if last = check(ctx); last == nil {
			return nil
		}
		var stop *stopWait
		if errors.As(last, &stop) {
			return last
		}
		select {
		case <-ctx.Done():
			return last
		case <-e.Stopping:
			return &stopWait{fmt.Errorf("%w (the last check: %v)", errStopping, last)}
		case <-time.After(e.Poll):
		}
	}
}
