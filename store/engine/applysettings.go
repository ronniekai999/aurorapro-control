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
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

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
	// Project is the Compose project name on the original containers.
	Project string `json:"project,omitempty"`
}

func (run *ApplyRun) composeEntry() UpdateEntry {
	ent := run.Entry
	ent.composeProject = run.Project
	return ent
}

const (
	errSettingsSame = fixedErr("its settings haven't changed since its containers were made, so there's nothing to apply")
	// errApplyRefMoved is rule 3's refusal: compose would make the
	// containers from what the reference names now, a new image brought in
	// with no copies.
	errApplyRefMoved = fixedErr("its reference names another image than its containers run now, so applying its settings would bring that image in with no copies; check for updates and update it instead")
	errApplyStopped  = fixedErr("its container isn't running (apply-settings never starts one)")
	errCreateApplied = fixedErr("its containers couldn't be made with the new settings")
	errStartApplied  = fixedErr("its containers couldn't be started with the new settings")
)

// ApplySettings makes entry name's containers again with the compose
// settings changed by hand since they were made (rule 3). The precheck and
// dry-run guard run before journaling; drift discovered later ends the op
// with a warning.
func (e *Engine) ApplySettings(ctx context.Context, name string, by Who, started func(opID string)) (Op, error) {
	if by != Root {
		return Op{}, fixedErr("only root can apply settings")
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
	var made, running, project string
	cs := map[string]liveContainer{}
	for i, svc := range ent.Services {
		c, ok, err := e.live(ctx, svc)
		switch {
		case err != nil:
			return nil, err
		case !ok:
			return nil, fixedErr("its container isn't there")
		case !c.inProject(ent, svc, project):
			return nil, fixedErr(svc + "'s container isn't from the entry's compose project")
		case !c.Running:
			return nil, errApplyStopped
		case i > 0 && c.Made != made:
			return nil, fixedErr("its containers were made from different image references")
		case i > 0 && c.Image != running:
			return nil, fixedErr("its containers run different images")
		}
		made, running, project, cs[svc] = c.Made, c.Image, c.Project, c
	}
	if !validRef(made) {
		return nil, fixedErr("its image reference can't be read")
	}
	if err := e.verifyApplyReference(ctx, made, running); err != nil {
		return nil, err
	}
	run := &ApplyRun{Entry: ent, Made: made, Running: running, Project: project}
	if err := e.verifyApplyProject(ctx, run); err != nil {
		return nil, err
	}
	ent = run.composeEntry()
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
	// A container a recreate cut short left under compose's temporary name
	// (settings_up's own compose that failed, say): compose's dry run names
	// it, and the guard would refuse with nothing naming it (PR #49's
	// review). Read only: the person removes it.
	temps, err := e.leftTemps(ctx, ent)
	if err != nil {
		return nil, err
	}
	for _, t := range temps {
		if t.ran {
			return nil, fixedErr(fmt.Sprintf("compose left %s's container %s from a recreate cut short, and it has run, so compose's dry run would refuse: docker rm it once you know what it ran on, then run aurora-store updates apply-settings %s again", t.svc, t.name, ent.Name))
		}
		return nil, fixedErr(fmt.Sprintf("compose left %s's container %s from a recreate cut short (it never started), so compose's dry run would refuse: docker rm %s, then run aurora-store updates apply-settings %s again", t.svc, t.name, t.name, ent.Name))
	}
	// For a pair, both services together: the one whose settings didn't
	// change reads Running.
	if err := e.dryRunGuard(ctx, ent, ent.Services, made, guardApply); err != nil {
		return nil, err
	}
	return run, nil
}

// verifyApplyProject asks Compose to resolve its project without overriding
// its name. The resolved project must match the original containers. Start
// hooks and API socket setup cannot be reproduced by Docker's raw start.
func (e *Engine) verifyApplyProject(ctx context.Context, run *ApplyRun) error {
	ent := run.Entry
	if !ent.Own {
		if err := e.rootOnly(ent); err != nil {
			e.logf("", "apply-settings %s: %v", ent.Name, err)
			return fixedErr(ReasonNotRoots)
		}
	}
	if err := e.verifyComposeVersion(ctx); err != nil {
		return err
	}
	var cfg struct {
		Name     string `json:"name"`
		Services map[string]struct {
			PreStart     []json.RawMessage `json:"pre_start"`
			PostStart    []json.RawMessage `json:"post_start"`
			UseAPISocket bool              `json:"use_api_socket"`
		} `json:"services"`
	}
	if err := e.readComposeConfig(ctx, ent, &cfg, ent.Services...); err != nil {
		return err
	}
	if cfg.Name == "" || cfg.Name != run.Project {
		return fixedErr("the compose project name doesn't match the original containers, so the Store left them alone")
	}
	for _, svc := range ent.Services {
		service, ok := cfg.Services[svc]
		if !ok {
			return fixedErr(svc + " isn't in the resolved compose project")
		}
		if len(service.PreStart) != 0 || len(service.PostStart) != 0 || service.UseAPISocket {
			return fixedErr(svc + " requires compose startup (pre_start, post_start or use_api_socket), so the Store left it alone")
		}
	}
	return nil
}

func (e *Engine) verifyApplyReference(ctx context.Context, made, running string) error {
	id, ok, err := e.imageID(ctx, made)
	if err != nil {
		return err
	}
	if !ok || id != running {
		return errApplyRefMoved
	}
	return nil
}

func (c liveContainer) inProject(ent UpdateEntry, svc, project string) bool {
	return c.Project != "" && (project == "" || c.Project == project) && c.Service == svc &&
		filepath.Clean(c.ProjectDir) == filepath.Clean(ent.Dir)
}

func (e *Engine) appliedContainer(ctx context.Context, run *ApplyRun, svc string) (liveContainer, bool, error) {
	c, ok, err := e.live(ctx, svc)
	if err != nil || !ok {
		return c, ok, err
	}
	if !c.inProject(run.Entry, svc, run.Project) {
		return c, false, fixedErr(svc + "'s container isn't from the entry's compose project")
	}
	if c.Image != run.Running || c.Made != run.Made {
		return c, false, fixedErr(svc + "'s container uses another image or reference, so the Store left it alone; point the original reference back to the recorded image and recreate the container before starting it")
	}
	return c, true, nil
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
	if err := e.makeAndStartApplied(ctx, run); err != nil {
		return err
	}
	if err := e.step(op, "made "+ent.Name+"'s containers with their new settings"); err != nil {
		return err
	}
	e.probeApplied(ctx, op, "")
	return nil
}

// Compose uses the declared reference to keep its config hash. Its local tag
// can still move after the last check, so create without starting and verify
// each container's immutable image ID before starting any of them by ID.
func (e *Engine) makeAndStartApplied(ctx context.Context, run *ApplyRun) error {
	if err := e.verifyApplyProject(ctx, run); err != nil {
		return err
	}
	ent := run.composeEntry()
	if err := e.verifyApplyReference(ctx, run.Made, run.Running); err != nil {
		return err
	}
	if err := e.composeUp(ctx, ent, ent.Services, run.Made, "--no-start", "--no-build"); err != nil {
		return errCreateApplied
	}
	var stopped []string
	for _, svc := range ent.Services {
		c, ok, err := e.appliedContainer(ctx, run, svc)
		if err != nil {
			return err
		}
		if !ok {
			return fixedErr(svc + "'s container isn't there after compose made it")
		}
		if !c.Running {
			stopped = append(stopped, c.ID)
		}
	}
	if len(stopped) != 0 {
		if err := e.verifyApplyProject(ctx, run); err != nil {
			return err
		}
	}
	for _, id := range stopped {
		if _, err := e.Run.Run(ctx, "docker", "start", id); err != nil {
			return errStartApplied
		}
	}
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
	e.gateAfterApply(ctx, op)
	e.recheckEntry(ctx, op.App)
	return e.finish(op)
}

// settingsUp is apply-settings' undo: first what a recreate cut short left
// under compose's temporary name (halfMade, as a put-back does: removed when
// it never started, else left and named), then the same guarded recreate,
// verification, start and probe as apply-settings. When Compose can't run,
// only stopped containers verified to belong to this op's entry and image
// are started as they are. A recovery problem ends the op with a warning.
func (e *Engine) settingsUp(ctx context.Context, op *Op) {
	run := op.Apply
	if gate := e.tinyauthGate(run.Entry); gate != nil {
		gate.Suspend()
	}
	if err := e.inferApplyProject(ctx, op); err != nil {
		e.applyWarn(op, err.Error())
		return
	}
	if err := e.verifyApplyProject(ctx, run); err != nil {
		e.applyWarn(op, err.Error())
		return
	}
	ent := run.composeEntry()
	why := ""
	worded := map[string]bool{} // missing containers a warning already says what to do with
	if err := e.halfMade(ctx, op, ent, applyNext(run, true)); err != nil {
		why = err.Error()
		var h halfErr
		if errors.As(err, &h) && h.missing {
			worded[h.svc] = true
		}
	} else if err := e.verifyApplyReference(ctx, run.Made, run.Running); err != nil {
		why = "its reference names another image than it ran (or can't be read), so compose wasn't run: that would bring the image in with no copies"
	} else if err := e.dryRunGuard(ctx, ent, ent.Services, run.Made, guardPutBack); err != nil {
		why = err.Error()
	} else if err := e.makeAndStartApplied(ctx, run); err != nil {
		why = err.Error()
		if errors.Is(err, errCreateApplied) {
			why = "compose couldn't bring it up" + e.leftWords(ctx, run, worded)
		}
	}
	if why != "" {
		e.applyWarn(op, why)
		e.startStopped(ctx, op, worded)
		return
	}
	e.logf(op.ID, "✓ brought %s up with what its compose files name", ent.Name)
	e.probeApplied(ctx, op, " and settings_up brought it up")
}

// settleApplyRecover is settle's reason in recover's settings_up.
const settleApplyRecover = "a stop under way when the engine went down could otherwise land once the op reads done"

// applyNext is halfMade's words for an apply-settings op, which has ended
// done by the time a person reads them (aurora-store recover would do
// nothing): what finishes it by hand. A container that has run is removed
// by the person; then, with the old one there (started below if it was
// stopped), apply-settings again, or, with it gone, compose makes it. One
// holding the old one's anonymous volume, the old one gone, was made with
// the new settings from the image it ran: renamed and started, it's what
// compose's recreate would have left.
func applyNext(run *ApplyRun, rawStartOK bool) halfNext {
	return halfNext{
		ran: func(svc string, oldThere bool) string {
			if oldThere {
				return "aurora-store updates apply-settings " + run.Entry.Name
			}
			return "make " + svc + " with docker compose up -d --no-deps " + svc + " in its project"
		},
		anon: func(t leftTemp) string {
			if t.image != run.Running || t.made != run.Made {
				return "restore the original image reference and recreate it with Compose before starting it, keeping the volume"
			}
			if !rawStartOK {
				return "finish starting it with Compose once you have checked the project and its startup options"
			}
			return "docker start " + t.svc
		},
	}
}

// leftWords names, for settings_up's warning once its own compose failed,
// what that compose left under its temporary name (its dry run names each
// until it's gone, so every later apply-settings would be refused), with
// what to do; a missing container named here goes in worded.
func (e *Engine) leftWords(ctx context.Context, run *ApplyRun, worded map[string]bool) string {
	temps, err := e.leftTemps(ctx, run.composeEntry())
	if err != nil {
		return ""
	}
	next := applyNext(run, e.verifyApplyProject(ctx, run) == nil)
	var b strings.Builder
	for _, t := range temps {
		fmt.Fprintf(&b, "; it left %s's container %s under compose's temporary name, ", t.svc, t.name)
		switch {
		case t.ran:
			fmt.Fprintf(&b, "and it has run (docker rm it once you know what it ran on, then %s)", next.ran(t.svc, t.oldThere))
		case t.oldThere:
			fmt.Fprintf(&b, "never started, which compose's dry run names until it's gone (docker rm %s, then %s)", t.name, next.ran(t.svc, true))
		default:
			fmt.Fprintf(&b, "never started (rename it %s, then %s)", t.svc, next.anon(t))
		}
		if !t.oldThere {
			worded[t.svc] = true
		}
	}
	return b.String()
}

// Older journal records omit Project. Infer it from surviving containers
// with the original image and expected service and working directory. At
// least one must have existed before the operation. The current Compose
// files are not evidence of the previous project name.
func (e *Engine) inferApplyProject(ctx context.Context, op *Op) error {
	run := op.Apply
	if run.Project != "" {
		return nil
	}
	project := ""
	originalSurvives := false
	for _, svc := range run.Entry.Services {
		c, ok, err := e.appliedContainer(ctx, run, svc)
		if err != nil {
			return err
		}
		if ok {
			if project != "" && project != c.Project {
				return fixedErr("the surviving containers disagree on the original compose project")
			}
			project = c.Project
			originalSurvives = originalSurvives || (!c.Created.IsZero() && c.Created.Before(op.Started))
		}
	}
	if !originalSurvives {
		return fixedErr("the journal and surviving containers don't identify the original compose project, so the Store left it alone")
	}
	run.Project = project
	return nil
}

// startStopped starts each of the entry's containers that's stopped, as it
// is, and names one that isn't there.
func (e *Engine) startStopped(ctx context.Context, op *Op, worded map[string]bool) {
	run := op.Apply
	if err := e.verifyApplyProject(ctx, run); err != nil {
		e.applyWarn(op, err.Error())
		return
	}
	// Docker can still be stopping a service after Compose returns or
	// its client is killed. Wait for those stops before starting again.
	// A live recreate of a single service runs its steps sequentially.
	if e.recovering || len(run.Entry.Services) > 1 {
		because := settleCompose
		if e.recovering {
			because = settleApplyRecover
		}
		if err := e.settle(ctx, op, run.Entry, because); err != nil {
			e.applyWarn(op, fmt.Sprintf("%v, so a stop under way may still take %s down after recovery: check that it is running", err, run.Entry.Name))
		}
		if err := e.verifyApplyProject(ctx, run); err != nil {
			e.applyWarn(op, err.Error())
			return
		}
	}
	for _, svc := range run.Entry.Services {
		c, ok, err := e.appliedContainer(ctx, run, svc)
		switch {
		case err != nil:
			e.applyWarn(op, err.Error())
		case !ok && worded[svc]:
		case !ok:
			e.applyWarn(op, svc+"'s container isn't there: once what's above is fixed, make it with docker compose up -d --no-deps "+svc+" in its project after checking that its reference still names the original image")
		case !c.Running:
			if _, err := e.Run.Run(ctx, "docker", "start", c.ID); err != nil {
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
	i := slices.IndexFunc(u.Entries, func(s EntryState) bool { return s.Name == name })
	var previous EntryState
	if i >= 0 {
		previous = u.Entries[i]
	}
	entries := []EntryState{e.checkEntry(ctx, ent, previous, &pullRoom{e: e})}
	e.setImageMetadata(ctx, entries)
	s := entries[0]
	if e.stopping() {
		e.logf("", "! %s: the engine is stopping, so the update list wasn't read again; the next check reads it", name)
		return
	}
	if i < 0 {
		u.Entries = append(u.Entries, s)
	} else {
		u.Entries[i] = s
	}
	if err := e.writeUpdates(u); err != nil {
		e.logf("", "! %s: the update list couldn't be written (%v); the next check reads it again", name, err)
	}
}
