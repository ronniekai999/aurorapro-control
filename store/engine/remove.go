package engine

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// Remove takes out an app the Store installed: its route, its container, its
// compose file and record. Its settings folder and .env are kept, so
// installing it again picks up where it was. by is who asked, as for Install.
func (e *Engine) Remove(ctx context.Context, id string, by Who, started func(opID string)) (Op, error) {
	if err := by.Check(); err != nil {
		return Op{}, err
	}
	if !e.mu.TryLock() {
		return Op{}, ErrBusy
	}
	defer e.mu.Unlock()
	if err := e.ready(); err != nil {
		return Op{}, err
	}

	rec, err := e.Removable(id)
	if err != nil {
		return Op{}, err
	}
	op, err := e.newOp("remove", id, rec.Settings, by)
	if err != nil {
		return Op{}, fmt.Errorf("couldn't start the journal: %v", err)
	}
	if rec.Draft != "" {
		// Which draft this undoes, for the page (its op's page, once the
		// record is gone) and the record. A draft's state reads install ops
		// only (journalStates), so this changes none.
		op.Draft = rec.Draft
		if err := e.save(op); err != nil {
			return *op, e.rollback(ctx, op, err)
		}
	}
	if started != nil {
		started(op.ID)
	}
	e.logf(op.ID, "→ remove %s (%s)", id, by.from())
	if err := e.remove(ctx, op, id); err != nil {
		if errors.Is(err, errCrash) {
			return *op, err
		}
		return *op, e.rollback(ctx, op, err)
	}
	e.logf(op.ID, "done: %s is removed; its settings folder and .env are kept", id)
	return *op, e.finish(op)
}

// Removable is App ID id's record when the Store can undo it: a catalog
// app it installed, or a draft it installed, from the record alone (the
// draft's file may be gone). Anything else is refused: an app it didn't
// install, or one whose record names no draft and the catalog no longer has
// (an older engine can't undo an app it doesn't know).
func (e *Engine) Removable(id string) (Record, error) {
	if !catalog.ValidID(id) {
		return Record{}, fmt.Errorf("%s isn't installed by the Store", clipID(id))
	}
	rec, ok, err := e.record(id)
	switch {
	case err != nil:
		return Record{}, err
	case !ok:
		return Record{}, fmt.Errorf("%s isn't installed by the Store", id)
	case rec.App != id:
		return Record{}, fmt.Errorf("%s names app %q", e.recordPath(id), rec.App)
	}
	if _, ok := catalog.Get(id); ok {
		return rec, nil // the catalog always wins, as in Lookup
	}
	if rec.Draft == "" {
		return Record{}, fmt.Errorf("%s isn't in the Store's catalog", id)
	}
	if !draftIDRE.MatchString(rec.Draft) {
		return Record{}, fmt.Errorf("%s names draft %q", e.recordPath(id), rec.Draft)
	}
	return rec, nil
}

func (e *Engine) remove(ctx context.Context, op *Op, id string) error {
	// 1. The route first, so nobody reaches a container that's going away.
	if _, err := os.Lstat(e.routePath(id)); err == nil {
		bk, err := e.backup(op, e.routePath(id))
		if err != nil {
			return err
		}
		// Taken back last first: put the file back, then reload.
		if err := e.push(op, Undo{Kind: "caddy_reload"}); err != nil {
			return err
		}
		if err := e.push(op, Undo{Kind: "restore_file", Path: e.routePath(id), Backup: bk}); err != nil {
			return err
		}
		if err := os.Remove(e.routePath(id)); err != nil {
			return err
		}
		if err := e.reloadCaddy(ctx); err != nil {
			return err
		}
		if err := e.step(op, "Caddy route removed: caddy-apps/"+id+".caddy"); err != nil {
			return err
		}
	}

	// 2. The container.
	if _, err := os.Stat(e.composePath(id)); err == nil {
		if err := e.push(op, Undo{Kind: "compose_up", App: id}); err != nil {
			return err
		}
		if out, err := e.compose(ctx, id, "down"); err != nil {
			return fmt.Errorf("stopping %s: %s", id, lastLine(out, err))
		}
		if err := e.step(op, "Stopped and removed container "+id); err != nil {
			return err
		}
	}

	// 3. Its compose file and record (copies kept in the journal).
	for _, p := range []string{e.composePath(id), e.recordPath(id)} {
		if _, err := os.Lstat(p); err != nil {
			continue
		}
		bk, err := e.backup(op, p)
		if err != nil {
			return err
		}
		if err := e.push(op, Undo{Kind: "restore_file", Path: p, Backup: bk}); err != nil {
			return err
		}
		if err := os.Remove(p); err != nil {
			return err
		}
	}
	return e.step(op, "Removed apps/"+id+"/compose.yaml (kept its .env and settings)")
}
