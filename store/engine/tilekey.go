package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/render"
)

// SaveTileKey saves key as the tile's key of an installed app whose key is
// typed on the Store page (catalog Widget.Typed): an op of its own (kind
// "tilekey"), journaled, one at a time, put back if any step fails. It checks
// the key opens the app's API, writes it into the app's .env (backed up
// first), puts the widget's labels in its compose file if they weren't,
// brings the container up again so Homepage reads them, and checks the app
// answers, and the key opens its API, once more. The key goes into the .env
// only: never a log line, the journal's record or an error. by is who asked,
// as for Install.
func (e *Engine) SaveTileKey(ctx context.Context, id, key string, by Who, started func(opID string)) (Op, error) {
	if err := by.Check(); err != nil {
		return Op{}, err
	}
	a, err := e.TileKeyApp(id)
	if err != nil {
		return Op{}, err
	}
	if a.Widget == nil || a.Widget.Typed == nil {
		return Op{}, fmt.Errorf("%s's tile takes no typed key", a.Name)
	}
	if !catalog.ValidTileKey(key) {
		return Op{}, errors.New("the tile key must be 16 to 256 letters, digits and |._~+/=-")
	}
	if !e.mu.TryLock() {
		return Op{}, ErrBusy
	}
	defer e.mu.Unlock()
	if err := e.ready(); err != nil {
		return Op{}, err
	}
	if err := a.Check(); err != nil {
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
	if _, err := os.Stat(e.composePath(id)); err != nil {
		return Op{}, fmt.Errorf("%s's compose file isn't there: %v", id, err)
	}
	op, err := e.newOp("tilekey", id, rec.Settings, by)
	if err != nil {
		return Op{}, fmt.Errorf("couldn't start the journal: %v", err)
	}
	if started != nil {
		started(op.ID)
	}
	e.logf(op.ID, "→ save the tile key for %s (%s)", a.Name, by.from())
	if err := e.saveTileKey(ctx, op, a, rec, key); err != nil {
		if errors.Is(err, errCrash) {
			return *op, err
		}
		return *op, e.rollback(ctx, op, err)
	}
	e.logf(op.ID, "done: %s's tile reads its numbers with the new key", a.Name)
	return *op, e.finish(op)
}

func (e *Engine) saveTileKey(ctx context.Context, op *Op, a catalog.App, rec Record, key string) error {
	st, err := e.stack()
	if err != nil {
		return err
	}
	check := a.Widget.Typed.Check

	// 1. The key opens the app's API as it runs now: a wrong key changes
	// nothing.
	e.logf(op.ID, "→ checking the key opens %s's API (127.0.0.1:%d%s)", a.Name, a.HostPort, check)
	if err := e.waitKey(ctx, a, key); err != nil {
		if errors.Is(err, errStopping) {
			return fmt.Errorf("checking the key on %s's API: %v", a.Name, err)
		}
		return fmt.Errorf("the key didn't open %s's API at %s: %v", a.Name, check, err)
	}
	if err := e.step(op, "The key opens "+a.Name+"'s API: "+check); err != nil {
		return err
	}

	// 2. Its files, each backed up first. The container is brought up again
	// with the files as they were (compose_up, pushed first, so it runs
	// last) if anything after this fails.
	if err := e.push(op, Undo{Kind: "compose_up", App: a.ID}); err != nil {
		return err
	}
	if _, err := os.Lstat(e.envPath(a.ID)); err == nil {
		bk, err := e.backup(op, e.envPath(a.ID))
		if err != nil {
			return err
		}
		if err := e.push(op, Undo{Kind: "restore_file", Path: e.envPath(a.ID), Backup: bk}); err != nil {
			return err
		}
	} else if os.IsNotExist(err) {
		if err := e.push(op, Undo{Kind: "remove_file", Path: e.envPath(a.ID)}); err != nil {
			return err
		}
	} else {
		return err
	}
	if err := setEnv(e.envPath(a.ID), render.TileKeyVar, key); err != nil {
		return err
	}
	if err := e.step(op, "Saved the tile key in apps/"+a.ID+"/.env (not shown)"); err != nil {
		return err
	}
	if !rec.Tile {
		if err := e.writeNew(op, e.composePath(a.ID), []byte(render.Compose(a, rec.Settings, st, true)), 0o644); err != nil {
			return err
		}
		rec.Tile = true
		if err := e.writeRecord(op, rec, true); err != nil {
			return err
		}
		if err := e.step(op, "Wrote apps/"+a.ID+"/compose.yaml with the tile's widget"); err != nil {
			return err
		}
	}

	// 3. Up again, so the container's labels carry the new key.
	if out, err := e.compose(ctx, a.ID, "up", "-d"); err != nil {
		return fmt.Errorf("restarting %s with the tile's key: %s", a.ID, lastLine(out, err))
	}
	if err := e.step(op, "Restarted container "+a.ID+" with the tile's key"); err != nil {
		return err
	}
	e.logWait(op, a, "its new container's start can take several minutes; ")
	if err := e.waitAnswers(ctx, a); err != nil {
		return fmt.Errorf("%s didn't answer after the restart: %v", a.Name, err)
	}
	if err := e.step(op, fmt.Sprintf("Health check passed: 127.0.0.1:%d%s", a.HostPort, a.Health.Path)); err != nil {
		return err
	}

	// 4. The widget's read answers: the key opens the API of the app as it
	// now runs.
	if err := e.waitKey(ctx, a, key); err != nil {
		if errors.Is(err, errStopping) {
			return fmt.Errorf("after the restart, checking the key on %s's API: %v", a.Name, err)
		}
		return fmt.Errorf("after the restart, the key didn't open %s's API at %s: %v", a.Name, check, err)
	}
	return e.step(op, "Tile numbers on: "+rec.Settings.Group+" / "+a.Name+" (the key opens "+check+")")
}

// TileKeyApp is the catalog app whose tile key may be saved: a draft's tile
// shows no numbers, so it has none.
func (e *Engine) TileKeyApp(id string) (catalog.App, error) {
	f, ok, err := e.Lookup(id)
	switch {
	case err != nil:
		return catalog.App{}, err
	case !ok:
		return catalog.App{}, fmt.Errorf("%s isn't in the Store's catalog", clipID(id))
	case f.IsDraft():
		return catalog.App{}, fmt.Errorf("%s is a draft, whose tile takes no key", id)
	}
	return f.App, nil
}
