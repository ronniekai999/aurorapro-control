package engine

// Container updates (plans/pending/container-updates.md), step 1.2b:
// apply-settings (rule 3). An entry whose compose settings were changed by hand
// reads `settings changed`, and an update refuses it: aurora-store updates
// apply-settings <name> (root's alone, the command line's; the page and Lumi
// never offer it) makes its containers again with those settings, from the
// image they already run. It copies nothing and puts nothing back: there's
// nothing of the engine's to take back, so its one undo, settings_up, only
// brings the service up with what its compose files name now, and the op
// always ends done, never rolled_back or rollback_failed, so it never locks
// the Store.

import (
	"context"
	"errors"
	"fmt"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// ApplyRun is an apply-settings op's record (Op.Apply), read by its
// settings_up with the containers' live state.
type ApplyRun struct {
	// Entry is the entry as the list had it when the op began.
	Entry UpdateEntry `json:"entry"`
	// Made is the reference its containers were made from: the engine's
	// scratch override names it (compose hashes that string, rule 3).
	// Running is the image they ran, which Made must still name.
	Made    string `json:"made"`
	Running string `json:"running"`
}

const (
	errSettingsSame = fixedErr("its settings haven't changed since its containers were made, so there's nothing to apply")
	// errApplyRefMoved is rule 3's refusal: compose would make the
	// containers from what the reference names now, a new image brought in
	// with no copies.
	errApplyRefMoved = fixedErr("its reference names another image than its containers run now, so applying its settings would bring that image in with no copies; check for updates and update it instead")
	errApplyStopped  = fixedErr("its container isn't running (apply-settings never starts one)")
)

// ApplySettings makes entry name's containers again with the compose
// settings changed by hand since they were made (rule 3). Every refusal comes
// before the op is journaled, its dry-run guard's included, so a refusal
// never reads done.
func (e *Engine) ApplySettings(ctx context.Context, name string, by Who, started func(opID string)) (Op, error) {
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
	run, err := e.applyPrecheck(ctx, name)
	if err != nil {
		return Op{}, err
	}
	if e.stopping() {
		return Op{}, errNotNow
	}
	op, err := e.newOp("apply_settings", name, catalog.Settings{}, by)
	if err != nil {
		return Op{}, fmt.Errorf("couldn't start the journal: %v", err)
	}
	// Its one undo, in the same save as its record, before anything is made
	// again: a crash mid-recreate is brought up and probed by recover, never
	// left missing or stopped.
	op.Apply = run
	op.Undo = []Undo{{Kind: "settings_up", App: name}}
	if err := e.save(op); err != nil {
		// Nothing was recorded or made again: nothing to bring up. The op
		// ends done with a warning, so the error is said here (PR #49's
		// review: the API took a nil error for a refusal it had to word).
		op.Apply, op.Undo = nil, nil
		if rerr := e.rollback(ctx, op, err); rerr != nil {
			// Its end couldn't be saved either: still, nothing was made
			// again (never "it worked"; PR #49's review).
			return *op, fmt.Errorf("its record couldn't be saved (%v), so nothing was made again, and its end couldn't be recorded either: no new operation starts until aurora-store recover can record it", err)
		}
		return *op, fmt.Errorf("its record couldn't be saved (%v), so nothing was made again", err)
	}
	if started != nil {
		started(op.ID)
	}
	e.logf(op.ID, "→ apply %s's settings (%s)", name, by.from())
	if err := e.applySettings(ctx, op); err != nil {
		if errors.Is(err, errCrash) {
			return *op, err
		}
		return *op, e.rollback(ctx, op, err)
	}
	return *op, e.endApply(ctx, op)
}

// applyPrecheck is apply-settings' checks, before anything is journaled and
// within updatePrecheck.
func (e *Engine) applyPrecheck(ctx context.Context, name string) (*ApplyRun, error) {
	ctx, cancel := context.WithTimeout(ctx, updatePrecheck)
	defer cancel()
	ent, ok, err := e.Entry(name)
	switch {
	case err != nil:
		return nil, err
	case !ok:
		return nil, fmt.Errorf("%s isn't on the Store's update list", clipID(name))
	case plumbingKind(ent) == probeTinyauth && e.Gate == nil:
		return nil, errNoGate
	}
	var made, running string
	cs := map[string]container{}
	for i, svc := range ent.Services {
		c, ok, err := e.inspectContainer(ctx, svc)
		switch {
		case err != nil:
			return nil, err
		case !ok:
			return nil, fixedErr("its container isn't there")
		case !c.Running:
			return nil, errApplyStopped
		case i > 0 && c.Image != made:
			return nil, fixedErr("its containers were made from different image references")
		case i > 0 && c.ID != running:
			return nil, fixedErr("its containers run different images")
		}
		made, running, cs[svc] = c.Image, c.ID, c
	}
	if !validRef(made) {
		return nil, fixedErr("its image reference can't be read")
	}
	if id, ok, err := e.imageID(ctx, made); err != nil {
		return nil, err
	} else if !ok || id != running {
		return nil, errApplyRefMoved
	}
	if !ent.Own {
		if err := e.rootOnly(ent); err != nil {
			e.logf("", "apply-settings %s: %v", name, err)
			return nil, fixedErr(ReasonNotRoots)
		}
	}
	changed := false
	for _, svc := range ent.Services {
		h, err := e.settingsHash(ctx, ent, svc, made)
		if err != nil {
			return nil, err
		}
		changed = changed || h != cs[svc].Hash
	}
	if !changed {
		return nil, errSettingsSame
	}
	// For a pair, both services together: the one whose settings didn't
	// change reads Running.
	if err := e.dryRunGuard(ctx, ent, ent.Services, made, guardApply); err != nil {
		return nil, err
	}
	return &ApplyRun{Entry: ent, Made: made, Running: running}, nil
}

// applySettings makes the containers again and waits for the probe. A probe
// that fails is a warning: the settings stay (the engine never wrote them).
func (e *Engine) applySettings(ctx context.Context, op *Op) error {
	run := op.Apply
	ent := run.Entry
	if gate := e.tinyauthGate(ent); gate != nil {
		gate.Suspend()
	}
	// No stop check here: none could start it (ApplySettings checks before
	// journaling), and compose's recreate is a step that finishes; the probe
	// wait ends early on a stop.
	if err := e.composeUp(ctx, ent, ent.Services, run.Made); err != nil {
		return fixedErr("its containers couldn't be made with the new settings")
	}
	for _, svc := range ent.Services {
		c, ok, err := e.live(ctx, svc)
		if err != nil {
			return err
		}
		if !ok {
			return fixedErr(svc + "'s container isn't there after compose made it")
		}
		if c.Image != run.Running {
			// Its reference moved between the check above and compose (a
			// pull outside the Store): the settings are applied, but on
			// another image, with no copies. Nothing can put it back.
			e.applyWarn(op, svc+"'s container was made from another image than it ran (its reference moved meanwhile, through something outside the Store), with no copies of its databases: check it")
		}
	}
	if err := e.step(op, "made "+ent.Name+"'s containers with their new settings"); err != nil {
		return err
	}
	e.probeApplied(ctx, op, "")
	return nil
}

// probeApplied waits for each service's probe; a failure is a warning.
func (e *Engine) probeApplied(ctx context.Context, op *Op, when string) {
	ent := op.Apply.Entry
	for _, svc := range ent.Services {
		e.logf(op.ID, "→ waiting for %s to answer (the Store waits up to %s)", svc, waitWords(e.HealthTimeout))
		err := e.waitEntry(ctx, ent, svc)
		switch {
		case err == nil:
			e.logf(op.ID, "✓ %s answers", svc)
		case errors.Is(err, errStopping):
			e.applyWarn(op, fmt.Sprintf("the engine stopped before %s answered%s; its new settings stay", svc, when))
			return
		default:
			e.applyWarn(op, fmt.Sprintf("%s didn't answer after its settings were applied%s: %v; its new settings stay (there's nothing to put back: fix them and run apply-settings again)", svc, when, err))
		}
	}
	e.plumbingApplied(ctx, op)
}

func (e *Engine) applyWarn(op *Op, w string) {
	op.Warnings = append(op.Warnings, w)
	e.logf(op.ID, "! %s", w)
}

// endApply ends an apply-settings op done (rule 3: never rolled_back or
// rollback_failed): its settings_up reads done, and the list reads the
// entry again from its containers as they are.
func (e *Engine) endApply(ctx context.Context, op *Op) error {
	e.gateAfterApply(ctx, op)
	for i := range op.Undo {
		op.Undo[i].Done = true
	}
	e.recheckEntry(ctx, op.App)
	e.logf(op.ID, "done: %s's containers run with what its compose files name", op.App)
	return e.finish(op)
}

// rollbackApply is rollback for an apply-settings op: its settings_up, then
// done, with cause as a warning.
func (e *Engine) rollbackApply(ctx context.Context, op *Op, cause error) error {
	if op.Apply == nil {
		// Journaled without its record (a crash or a failed save right after
		// it began): nothing was made again.
		e.applyWarn(op, fmt.Sprintf("apply-settings stopped before it made anything again (%v), so its settings weren't applied", cause))
		e.recheckEntry(ctx, op.App)
		return e.finish(op)
	}
	e.applyWarn(op, fmt.Sprintf("apply-settings didn't finish (%v), so its settings_up ran", cause))
	for i, u := range op.Undo {
		if u.Done || u.Kind != "settings_up" {
			continue
		}
		if e.crashUndo != nil && e.crashUndo(u) {
			return errCrash
		}
		e.settingsUp(ctx, op)
		op.Undo[i].Done = true
	}
	e.recheckEntry(ctx, op.App)
	e.gateAfterApply(ctx, op)
	return e.finish(op)
}

// settingsUp is apply-settings' undo: first what a recreate cut short left
// under compose's temporary name (halfMade, as a put-back does: removed when
// it never started, else left and named), then docker compose up -d
// --no-deps for the entry's services with the scratch override naming the
// reference they were made from, which makes a container compose's
// recreate left missing, starts one left stopped, and makes again one whose
// old settings it still runs (compose's own stop then ends a stop the
// killed recreate left under way), behind the dry-run guard, then the
// probe. It never fails the op: whatever stops it is a warning. When
// compose can't be run (the temporary container, the reference names
// another image now, rule 9, or the guard), a container left stopped is
// started as it is (docker start, no compose).
func (e *Engine) settingsUp(ctx context.Context, op *Op) {
	run := op.Apply
	ent := run.Entry
	if gate := e.tinyauthGate(ent); gate != nil {
		gate.Suspend()
	}
	why := ""
	if err := e.halfMade(ctx, op, ent); err != nil {
		why = err.Error()
	} else if id, ok, err := e.imageID(ctx, run.Made); err != nil || !ok || id != run.Running {
		why = "its reference names another image than it ran (or can't be read), so compose wasn't run: that would bring the image in with no copies"
	} else if !ent.Own && e.rootOnly(ent) != nil {
		why = ReasonNotRoots + ", so compose wasn't run"
	} else if err := e.dryRunGuard(ctx, ent, ent.Services, run.Made, guardPutBack); err != nil {
		why = err.Error()
	} else if err := e.composeUp(ctx, ent, ent.Services, run.Made); err != nil {
		why = "compose couldn't bring it up"
	}
	if why != "" {
		e.applyWarn(op, why)
		e.startStopped(ctx, op, ent)
		return
	}
	e.logf(op.ID, "✓ brought %s up with what its compose files name", ent.Name)
	e.probeApplied(ctx, op, " and settings_up brought it up")
}

// startStopped starts each of the entry's containers that's stopped, as it
// is, and names one that isn't there.
func (e *Engine) startStopped(ctx context.Context, op *Op, ent UpdateEntry) {
	for _, svc := range ent.Services {
		c, ok, err := e.live(ctx, svc)
		switch {
		case err != nil:
			e.applyWarn(op, svc+"'s container couldn't be read")
		case !ok:
			e.applyWarn(op, svc+"'s container isn't there: once what's above is fixed, make it with docker compose up -d "+svc+" in its project")
		case !c.Running:
			if _, err := e.Run.Run(ctx, "docker", "start", svc); err != nil {
				e.applyWarn(op, svc+"'s container couldn't be started")
				continue
			}
			e.logf(op.ID, "✓ started %s as it was", svc)
		}
	}
}

// recheckEntry reads one entry again as a check does (rule 2: every op that
// touches an entry rewrites it in updates.json when it ends), so the list
// never offers settings already applied. An engine stop cuts it short, as it
// cuts a check's download (PR #49's review), and then the list stays as it
// was: the next check reads the entry again.
func (e *Engine) recheckEntry(ctx context.Context, name string) {
	ctx, cancel := e.untilStopping(ctx)
	defer cancel()
	ent, ok, err := e.Entry(name)
	if err != nil || !ok {
		return
	}
	u, err := e.readUpdates()
	if err != nil {
		e.logf("", "! %s: the update list couldn't be read (%v); the next check reads it again", name, err)
		return
	}
	for i := range u.Entries {
		if u.Entries[i].Name == name {
			s := e.checkEntry(ctx, ent, u.Entries[i], &pullRoom{e: e})
			if e.stopping() {
				e.logf("", "! %s: the engine is stopping, so the update list wasn't read again; the next check reads it", name)
				return
			}
			u.Entries[i] = s
			if err := e.writeUpdates(u); err != nil {
				e.logf("", "! %s: the update list couldn't be written (%v); the next check reads it again", name, err)
			}
			return
		}
	}
}
