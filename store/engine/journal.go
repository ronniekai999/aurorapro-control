package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// Record is apps/<id>/store.json: an app the Store installed, and how.
type Record struct {
	App       string           `json:"app"`
	Settings  catalog.Settings `json:"settings"`
	Image     string           `json:"image"`
	Installed time.Time        `json:"installed"`
	Op        string           `json:"op"`   // the install's journal ID
	Tile      bool             `json:"tile"` // its tile shows numbers (the key is in its .env)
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

// Op is one journaled operation: what it set out to do, the steps it did,
// and how to take each one back. It is saved after every step, so a crash
// leaves enough to put things back at the next start.
type Op struct {
	ID       string           `json:"id"`
	Kind     string           `json:"kind"` // install or remove
	App      string           `json:"app"`
	Settings catalog.Settings `json:"settings"`
	State    string           `json:"state"` // running, done, rolled_back, rollback_failed
	Started  time.Time        `json:"started"`
	Ended    time.Time        `json:"ended,omitzero"`
	Steps    []Step           `json:"steps"`
	Undo     []Undo           `json:"undo"` // taken back last first
	Error    string           `json:"error,omitempty"`
	Warnings []string         `json:"warnings,omitempty"`
}

// Step is one finished step.
type Step struct {
	Name string    `json:"name"`
	At   time.Time `json:"at"`
}

// Undo is how to take one change back.
type Undo struct {
	Kind   string `json:"kind"`             // remove_file, restore_file, remove_dir, compose_down, compose_up, caddy_reload
	Path   string `json:"path,omitempty"`   // the file or folder
	Backup string `json:"backup,omitempty"` // restore_file: the copy in the op's folder
	App    string `json:"app,omitempty"`    // compose_down, compose_up
}

func (e *Engine) opDir(id string) string { return filepath.Join(e.journalDir(), id) }

func (e *Engine) newOp(kind, app string, s catalog.Settings) (*Op, error) {
	now := e.Now().UTC()
	op := &Op{
		ID:   now.Format("20060102T150405.000000000") + "-" + kind + "-" + app,
		Kind: kind, App: app, Settings: s, State: "running", Started: now,
	}
	op.ID = strings.ReplaceAll(op.ID, ".", "")
	if err := os.MkdirAll(e.opDir(op.ID), 0o700); err != nil {
		return nil, err
	}
	return op, e.save(op)
}

// save writes the op's record atomically.
func (e *Engine) save(op *Op) error {
	b, err := json.MarshalIndent(op, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(e.opDir(op.ID), "op.json"), b, 0o600)
}

func (e *Engine) step(op *Op, name string) error {
	op.Steps = append(op.Steps, Step{Name: name, At: e.Now().UTC()})
	e.logf(op.ID, "✓ %s", name)
	return e.save(op)
}

func (e *Engine) push(op *Op, u Undo) error {
	op.Undo = append(op.Undo, u)
	return e.save(op)
}

// backup copies path into the op's folder and returns the copy's path.
func (e *Engine) backup(op *Op, path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	name := strings.ReplaceAll(strings.TrimPrefix(path, "/"), "/", "__")
	dst := filepath.Join(e.opDir(op.ID), "backup", name)
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return "", err
	}
	return dst, writeAtomic(dst, b, 0o600)
}

// rollback takes the op's changes back, last first. It goes on past a
// failure, so as much as possible is put back, and reports every failure.
func (e *Engine) rollback(ctx context.Context, op *Op, cause error) error {
	op.Error = cause.Error()
	e.logf(op.ID, "✗ %s", cause)
	e.logf(op.ID, "→ putting things back")
	var failed []string
	for i := len(op.Undo) - 1; i >= 0; i-- {
		u := op.Undo[i]
		if err := e.undo(ctx, u); err != nil {
			failed = append(failed, fmt.Sprintf("%s %s: %v", u.Kind, u.Path+u.App, err))
			e.logf(op.ID, "✗ couldn't %s %s: %v", strings.ReplaceAll(u.Kind, "_", " "), u.Path+u.App, err)
			continue
		}
		e.logf(op.ID, "✓ %s %s", strings.ReplaceAll(u.Kind, "_", " "), u.Path+u.App)
	}
	op.Ended = e.Now().UTC()
	op.State = "rolled_back"
	var err error
	if len(failed) > 0 {
		op.State = "rollback_failed"
		op.Warnings = append(op.Warnings, failed...)
		err = fmt.Errorf("%v; and putting things back failed: %s", cause, strings.Join(failed, "; "))
	} else {
		err = fmt.Errorf("%v (everything was put back)", cause)
	}
	if serr := e.save(op); serr != nil {
		return fmt.Errorf("%v; and the journal couldn't be saved: %v", err, serr)
	}
	return err
}

func (e *Engine) undo(ctx context.Context, u Undo) error {
	switch u.Kind {
	case "remove_file":
		if err := os.Remove(u.Path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	case "restore_file":
		b, err := os.ReadFile(u.Backup)
		if err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if filepath.Base(u.Path) == ".env" {
			mode = 0o600
		}
		return writeAtomic(u.Path, b, mode)
	case "remove_dir":
		// Only an empty folder: the Store never deletes what's inside one.
		if err := os.Remove(u.Path); err != nil && !os.IsNotExist(err) {
			if entries, rerr := os.ReadDir(u.Path); rerr == nil && len(entries) > 0 {
				return nil // something else is in it now; leave it
			}
			return err
		}
		return nil
	case "compose_down":
		if _, err := os.Stat(e.composePath(u.App)); os.IsNotExist(err) {
			// The compose file is gone already (its own undo ran first or a
			// crash came between): remove the container by name.
			out, err := e.Run.Run(ctx, "docker", "rm", "-f", u.App)
			if err != nil && !strings.Contains(out, "No such container") {
				return fmt.Errorf("%s", firstLine(out, err))
			}
			return nil
		}
		out, err := e.compose(ctx, u.App, "down")
		if err != nil {
			return fmt.Errorf("%s", lastLine(out, err))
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

// Recover finishes what a crash cut off: every op still "running" is rolled
// back. The engine calls it once at start, before it takes requests.
func (e *Engine) Recover(ctx context.Context) []error {
	e.mu.Lock()
	defer e.mu.Unlock()
	ops, err := e.ops()
	if err != nil {
		return []error{err}
	}
	var errs []error
	for _, op := range ops {
		if op.State != "running" {
			continue
		}
		e.logf(op.ID, "→ the engine stopped during this %s; putting things back", op.Kind)
		if err := e.rollback(ctx, op, fmt.Errorf("the engine stopped during %s %s", op.Kind, op.App)); err != nil && op.State == "rollback_failed" {
			errs = append(errs, err)
		}
	}
	return errs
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
		if !d.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(e.journalDir(), d.Name(), "op.json"))
		if err != nil {
			continue // an op folder whose record was never written has nothing to undo
		}
		var op Op
		if err := json.Unmarshal(b, &op); err != nil {
			return nil, fmt.Errorf("journal %s: %v", d.Name(), err)
		}
		out = append(out, &op)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Activity lists the most recent ops, newest first.
func (e *Engine) Activity(n int) ([]Op, error) {
	ops, err := e.ops()
	if err != nil {
		return nil, err
	}
	var out []Op
	for i := len(ops) - 1; i >= 0 && len(out) < n; i-- {
		out = append(out, *ops[i])
	}
	return out, nil
}

// OpByID reads one op.
func (e *Engine) OpByID(id string) (Op, bool, error) {
	if id == "" || strings.ContainsAny(id, "/\\") || strings.HasPrefix(id, ".") {
		return Op{}, false, nil
	}
	b, err := os.ReadFile(filepath.Join(e.opDir(id), "op.json"))
	if os.IsNotExist(err) {
		return Op{}, false, nil
	}
	if err != nil {
		return Op{}, false, err
	}
	var op Op
	return op, true, json.Unmarshal(b, &op)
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
	return os.Rename(name, path)
}
