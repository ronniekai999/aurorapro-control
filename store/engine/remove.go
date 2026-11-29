package engine

import (
	"context"
	"encoding/json"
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

	b, err := os.ReadFile(e.recordPath(id))
	if os.IsNotExist(err) {
		return Op{}, fmt.Errorf("%s isn't installed by the Store", id)
	}
	if err != nil {
		return Op{}, err
	}
	var rec Record
	if err := json.Unmarshal(b, &rec); err != nil {
		return Op{}, fmt.Errorf("%s: %v", e.recordPath(id), err)
	}
	if _, ok := catalog.Get(id); !ok {
		return Op{}, fmt.Errorf("%q isn't in the Store's catalog", id)
	}
	op, err := e.newOp("remove", id, rec.Settings, by)
	if err != nil {
		return Op{}, fmt.Errorf("couldn't start the journal: %v", err)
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
