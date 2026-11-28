// Package engine reviews, installs and removes catalog apps on the server.
// It runs as root (aurora-store.service) and is the only part of the Store
// that changes anything. It writes only apps/<id>/, caddy-apps/<id>.caddy and
// APPDATA/<id>; every change is journaled first, so a failure, or a crash,
// puts things back as they were. It never deletes app data, and it runs one
// operation at a time.
package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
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
	// Address asks through Caddy, as a visitor would: https://<host>/ must be
	// answered by Tinyauth (a redirect to its login or a 401, never the app),
	// and, when public, https://<host><healthPath> by the app with a 200.
	Address(ctx context.Context, host, healthPath string, public bool) error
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

	// Log receives an operation's progress lines (op ID, line). Lines name
	// files, steps and commands, never secret values.
	Log func(op, line string)

	HealthTimeout  time.Duration // how long a started app gets to answer
	AddressTimeout time.Duration // how long Caddy gets to serve the address (certificate included)
	KeyTimeout     time.Duration // how long the app gets to write its API key
	Poll           time.Duration // between health, address and key checks

	mu sync.Mutex // one operation at a time
}

// New returns an engine with the server's defaults.
func New(stackDir, stateDir string, run Runner, probe Prober) *Engine {
	return &Engine{
		StackDir: stackDir, StateDir: stateDir, ProcNet: "/proc/net",
		Run: run, Probe: probe, Now: time.Now, Chown: os.Chown,
		Log:           func(string, string) {},
		HealthTimeout: 3 * time.Minute, AddressTimeout: 3 * time.Minute,
		KeyTimeout: 90 * time.Second, Poll: 2 * time.Second,
	}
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
	a, ok := catalog.Get(id)
	if !ok {
		return catalog.App{}, fmt.Errorf("%q isn't in the Store's catalog", id)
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
// last error.
func (e *Engine) wait(ctx context.Context, timeout time.Duration, check func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var last error
	for {
		if last = check(ctx); last == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return last
		case <-time.After(e.Poll):
		}
	}
}
