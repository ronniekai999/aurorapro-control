package engine

// Container updates, step 1.2: an update's one undo, put_back (rule 5). It
// decides everything from the op's record (Op.Update) and the containers'
// live state, never from which steps the journal marked done, so running it
// again (after a crash, an engine stop, or a failed pass and aurora-store
// recover) starts from the top, redoes only what isn't already so, and never
// throws away what the old version has written since it was back.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// errLeaveForRecover is a put-back whose probe wait the engine's stop ended:
// the op is left for the next start's recover (rule 5.4), never marked
// failed for it.
var errLeaveForRecover = errors.New("the engine is stopping during the put-back")

// leaveStopped ends a put-back whose containers were started on their
// restored files once more than it allows: each of the entry's containers
// is stopped, so none runs on (rule 5.1's "left stopped"), and the op ends
// rollback_failed with errRestoredTwice.
func (e *Engine) leaveStopped(ctx context.Context, ent UpdateEntry) error {
	for _, svc := range ent.Services {
		if _, ok, _ := e.live(ctx, svc); ok {
			if _, err := e.Run.Run(ctx, "docker", "stop", svc); err != nil {
				return fixedErr("a container was started on its restored databases again and couldn't be stopped; stop it by hand, then run aurora-store recover")
			}
		}
	}
	return errRestoredTwice
}

// errRestoredTwice ends a put-back that would restore a second time beyond a
// pass's first (rule 5.1): the containers are left stopped.
const errRestoredTwice = fixedErr("a container was started on its restored databases again, so it's left stopped; aurora-store recover tries again")

// newRanWords is the op's log line when the new version ran before the
// update's own recreate, with no copies taken yet (rule 5.1).
const newRanWords = "the new version ran before its copies were complete, so the old version isn't started on its files"

// NewRanUncopied says the new version ran on the entry's files before their
// copies were complete (rule 5.1): its put-back never starts the old version
// on them. It advises setting the op aside only once leaveNewRan verifies
// that the containers are stopped.
func (r *UpdateRun) NewRanUncopied() bool {
	return r != nil && r.NewRan && !r.CopiesComplete && !r.Entry.Copies.empty()
}

// ConfirmedUncopiedStop is evidence for the page's set-aside instructions.
func (r *UpdateRun) ConfirmedUncopiedStop() bool {
	return r.NewRanUncopied() && r.UncopiedLeftStopped && r.hasUncopiedStopTargets()
}

func (r *UpdateRun) hasUncopiedStopTargets() bool {
	if len(r.Entry.Services) == 0 || len(r.Entry.Services) != len(r.Containers) {
		return false
	}
	seen := map[string]bool{}
	for _, svc := range r.Entry.Services {
		if !catalogTagRE.MatchString(svc) || idLike(svc) || r.Containers[svc] == "" || seen[svc] {
			return false
		}
		seen[svc] = true
	}
	return true
}

// leaveNewRan ends a put-back whose new version ran on files with no
// complete copy (rule 5.1; Ronnie, Dec 7): the old version is never started
// on what the new one may have migrated (Sonarr and Radarr refuse a newer
// database; an app that doesn't check could damage it). Each of the entry's
// containers is stopped and left; the tags stay as they are, so the app's
// reference still names what last ran on its files, and the rollback tag the
// old image; and the op ends rollback_failed, for a person.
func (e *Engine) leaveNewRan(ctx context.Context, op *Op) error {
	run := op.Update
	if !run.hasUncopiedStopTargets() {
		return fixedErr("its containers couldn't be verified from the update journal; read the operation on the server before changing its state")
	}
	for _, svc := range run.Entry.Services {
		c, ok, err := e.live(ctx, svc)
		if err != nil {
			return err
		}
		if ok && c.Running {
			if _, err := e.Run.Run(ctx, "docker", "stop", c.ID); err != nil {
				return fixedErr("the new version ran on its files before their copies were complete, and its containers couldn't be stopped: stop them by hand")
			}
		}
	}
	for _, svc := range run.Entry.Services {
		c, ok, err := e.live(ctx, svc)
		if err != nil {
			return err
		}
		if ok && c.Running {
			return fixedErr("a container is still running on files without complete copies: stop it by hand before running recover")
		}
	}
	run.UncopiedLeftStopped = true
	e.logf(op.ID, "✗ %s: its containers are left stopped", newRanWords)
	return fixedErr(fmt.Sprintf("the new version ran on its files before their copies were complete, so the old version isn't started on them and its containers are left stopped. Verify the containers are still stopped before running aurora-store abandon %s, then start the new version (its reference still names it) or put back your own backup of its files", op.ID))
}

// pass is one run of rules 5.1 to 5.3: what it restored, and whether it
// started or made anything.
type pass struct {
	restored  map[string]bool // services this pass restored
	extra     int             // restores beyond the first (one is allowed, rule 5.1)
	started   bool
	recreated bool
	caddy     *ApplyRun // verified project and old image for staged Caddy recovery
}

func (e *Engine) putBack(ctx context.Context, op *Op) (err error) {
	run := op.Update
	if run == nil {
		return errors.New("the operation has no update record")
	}
	if run.UncopiedLeftStopped {
		// Clear the last attempt's evidence before a retry can fail or stop.
		run.UncopiedLeftStopped = false
		if err := e.save(op); err != nil {
			return err
		}
	}
	ent := run.Entry
	p := &pass{restored: map[string]bool{}}
	if plumbingKind(ent) == probeCaddy {
		p.caddy, err = e.caddyPutBackPlan(ctx, op)
		if err != nil {
			return err
		}
		ent = p.caddy.composeEntry()
	}
	if gate := e.tinyauthGate(ent); gate != nil {
		gate.Suspend()
		defer func() { e.gateAfterPutBack(ctx, op, gate, err) }()
	}
	if e.recovering && run.CopiesComplete {
		if err := e.verifyRestoreFolders(ctx, run); err != nil {
			return err
		}
	}
	if err := e.halfMade(ctx, op, ent, putBackNext); err != nil {
		return err
	}
	// 5.1's new_ran: a container made from another image than the old one
	// while the update was still before its own recreate (a stack update,
	// or compose up from the moved tag; a pull may have moved it to a third
	// image). With complete copies (or nothing to copy) it's put back like
	// any other; without, it's left stopped (leaveNewRan).
	if run.Phase == "" || run.Phase == phaseTagged || run.Phase == phaseStopping || run.Phase == phaseCopying {
		for _, svc := range ent.Services {
			c, ok, err := e.live(ctx, svc)
			if err != nil {
				return err
			}
			if ok && c.Image != run.Running && !run.NewRan {
				run.NewRan = true
				switch {
				case ent.Copies.empty():
				case run.CopiesComplete:
					// Saved complete while the phase still read copying: the
					// copies are restored as for any other run of the new image.
					e.logf(op.ID, "! the new version ran before the update's own recreate; its copies are restored")
				default:
					e.logf(op.ID, "! %s was made from another image before the update's copies were complete", svc)
				}
				if err := e.save(op); err != nil {
					return err
				}
			}
		}
	}
	if run.NewRanUncopied() {
		return e.leaveNewRan(ctx, op)
	}
	// A stop can be under way only once the update has stopped something
	// (rule 4.6) or recreated (4.7): before, nothing of the engine's or its
	// compose touched a container, so there's nothing to settle, and a stop
	// and start of the app would be the Store's own change (PR #47's review).
	if e.recovering && run.Phase != "" && run.Phase != phaseTagged {
		if p.caddy != nil {
			if err := e.verifyApplyProject(ctx, p.caddy); err != nil {
				return err
			}
		}
		if err := e.settle(ctx, op, ent, settleRecover); err != nil {
			if errors.Is(err, errSettle) {
				return fixedErr("its running containers couldn't be stopped first, so it isn't put back yet")
			}
			return err
		}
	}
	force := map[string]bool{}
	for {
		// 5.1: the copies, restored only once copies_complete is recorded.
		if run.CopiesComplete {
			if err := e.restoreCopies(ctx, op, p, force); err != nil {
				return err
			}
		}
		// 5.2: the old image back onto the reference its containers were
		// made from, and, for a reference change, the new reference as it
		// was.
		if err := e.retagBack(ctx, op); err != nil {
			return err
		}
		// 5.3: each service judged on its own.
		again, err := e.bringBack(ctx, op, p)
		if err != nil {
			return err
		}
		if len(again) == 0 {
			break
		}
		// A container that may have run the new image on the restored files:
		// back to 5.1, which counts as its one more restore.
		if p.extra++; p.extra > 1 {
			return e.leaveStopped(ctx, ent)
		}
		force = again
		e.logf(op.ID, "! a container may have run the new image on its restored files: restoring it again")
	}
	// 5.4: wait for the probe.
	for _, svc := range ent.Services {
		err := e.waitEntry(ctx, ent, svc)
		if err == nil {
			continue
		}
		if errors.Is(err, errStopping) {
			return errLeaveForRecover
		}
		untouched := (run.Phase == "" || run.Phase == phaseTagged) && !run.NewRan && !p.started && !p.recreated
		if untouched {
			// It ran its old image throughout (a dry-run guard refusal):
			// rule 4.1 saw it answer, and nothing the Store did changed it.
			w := fmt.Sprintf("%s didn't answer after the update was put back, but it ran its old image throughout: %v", svc, err)
			op.Warnings = append(op.Warnings, w)
			e.logf(op.ID, "! %s", w)
			continue
		}
		return fmt.Errorf("%s didn't answer after it was put back: %v", svc, err)
	}
	mayHaveRun := run.NewRan || run.Phase == phaseRecreating || run.Phase == phaseProbing
	if ent.PutBackNote != "" && mayHaveRun {
		op.Warnings = append(op.Warnings, ent.PutBackNote)
		e.logf(op.ID, "! %s", ent.PutBackNote)
	}
	return nil
}

// retagBack is rule 5.2.
func (e *Engine) retagBack(ctx context.Context, op *Op) error {
	run := op.Update
	source := run.Rollback
	if plumbingKind(run.Entry) == probeCaddy {
		source = run.Running
	}
	if _, err := e.Run.Run(ctx, "docker", "tag", source, run.Made); err != nil {
		return fixedErr("its old image couldn't be tagged back onto its reference")
	}
	if run.Ref != run.Made {
		if run.RefNamed {
			if _, err := e.Run.Run(ctx, "docker", "tag", run.RefTag, run.Ref); err != nil {
				return fixedErr("its new reference couldn't be put back on the image it named")
			}
		} else if out, err := e.Run.Run(ctx, "docker", "image", "rm", run.Ref); err != nil && !strings.Contains(out, "No such") {
			return fixedErr("its new reference couldn't be untagged")
		}
	}
	e.logf(op.ID, "✓ its old image is back on %s", run.Made)
	return nil
}

// stands says whether a container needs no restore (rule 5.1's skip, and
// 5.3's check of it): it's missing (nothing has run through it); or made from
// the rollback image (the old version, back on the restored files), unless
// it updates itself (Plex on VERSION latest or public, which may run the
// failed version); or the one restored names, still stopped with the
// FinishedAt recorded.
func (e *Engine) stands(ctx context.Context, op *Op, svc string, c liveContainer, ok bool) (bool, error) {
	run := op.Update
	if !ok {
		return true, nil
	}
	if c.Image == run.Running {
		self, err := e.selfUpdating(ctx, run.Entry, svc)
		if err != nil {
			return false, err
		}
		if !self {
			return true, nil
		}
	}
	r, was := run.Restored[svc]
	return was && c.ID == r.ID && !c.Running && c.Finished == r.Finished, nil
}

// Verify the whole set before settling a pair or clearing restore marks.
// A valid backup alone doesn't tell us where it belongs on the host.
func (e *Engine) verifyRestoreFolders(ctx context.Context, run *UpdateRun) error {
	for _, svc := range run.Entry.Services {
		c, ok, err := e.live(ctx, svc)
		if err != nil {
			return err
		}
		if err := e.verifyRestoreFolder(ctx, run, svc, c, ok); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) verifyRestoreFolder(ctx context.Context, run *UpdateRun, svc string, c liveContainer, present bool) error {
	var folder string
	if present {
		// Inspect the exact container whose state we just verified.
		var err error
		folder, err = e.settingsFolder(ctx, run.Entry, c.ID)
		if err != nil {
			return err
		}
	} else {
		// A crash between removal and Compose can leave no mount to
		// inspect. Only accept the stack's standard service directory.
		st, err := e.stack()
		if err != nil {
			return err
		}
		folder = filepath.Join(st.AppData, svc)
	}
	if run.Folders[svc] != folder {
		return fixedErr(svc + "'s settings folder doesn't match the update journal, so its backup can't be restored safely")
	}
	return nil
}

// restoreCopies is rule 5.1 once copies_complete is recorded: stop each
// container whose restore isn't skipped, restore its copies, and check each
// is still stopped with the FinishedAt it stopped with. One found started is
// stopped and restored once more (the pass's one extra restore); started
// again, or a restore that fails, and the put-back stops here with the
// containers left stopped (down and intact beats up on a half-restored
// database). Once it passes, restored is saved with each container's id and
// FinishedAt, before 5.2. A first pass restores every container; a later one
// skips those that stand, but for force (5.3 sent it back).
func (e *Engine) restoreCopies(ctx context.Context, op *Op, p *pass, force map[string]bool) error {
	run := op.Update
	ent := run.Entry
	var todo []string
	for _, svc := range ent.Services {
		if run.Restored != nil && !force[svc] {
			c, ok, err := e.live(ctx, svc)
			if err != nil {
				return err
			}
			st, err := e.stands(ctx, op, svc, c, ok)
			if err != nil {
				return err
			}
			if st {
				continue
			}
		}
		todo = append(todo, svc)
	}
	if len(todo) == 0 {
		return nil
	}
	for {
		for _, svc := range todo {
			// One at a time: a missing one has nothing to stop.
			if _, ok, _ := e.live(ctx, svc); ok {
				if _, err := e.Run.Run(ctx, "docker", "stop", svc); err != nil {
					return fixedErr("its containers couldn't be stopped to restore its databases")
				}
			}
		}
		stopped := map[string]liveContainer{}
		there := map[string]bool{}
		for _, svc := range todo {
			c, ok, err := e.live(ctx, svc)
			if err != nil {
				return err
			}
			if ok && c.Running {
				// Its stop didn't take (or it was started at once): nothing
				// is written under a running app.
				return fixedErr("its containers couldn't be stopped to restore its databases")
			}
			if err := e.verifyRestoreFolder(ctx, run, svc, c, ok); err != nil {
				return err
			}
			stopped[svc], there[svc] = c, ok
		}
		if svc, err := e.restoreDirs(op, todo); err != nil {
			e.logf(op.ID, "✗ %s's copies couldn't be restored: %v", svc, err)
			return fixedErr("its databases couldn't be restored, so it's left stopped; aurora-store recover tries again")
		}
		started := false
		for _, svc := range todo {
			c, ok, err := e.live(ctx, svc)
			if err != nil {
				return err
			}
			was := stopped[svc]
			if ok != there[svc] || (ok && (c.Running || c.ID != was.ID || c.Finished != was.Finished)) {
				started = true
			}
		}
		if !started {
			if run.Restored == nil {
				run.Restored = map[string]RestoredContainer{}
			}
			for _, svc := range todo {
				c := stopped[svc]
				run.Restored[svc] = RestoredContainer{ID: c.ID, Finished: c.Finished}
				p.restored[svc] = true
			}
			e.logf(op.ID, "✓ its databases are restored")
			return e.save(op)
		}
		if p.extra++; p.extra > 1 {
			return e.leaveStopped(ctx, ent)
		}
		e.logf(op.ID, "! a container was started while its databases were restored: stopped and restored once more")
	}
}

// bringBack is rule 5.3. It returns the services to send back to 5.1 (a
// container that may have run the new image on the restored files), or none.
func (e *Engine) bringBack(ctx context.Context, op *Op, p *pass) (map[string]bool, error) {
	run := op.Update
	ent := run.Entry
	if p.caddy != nil {
		ent = p.caddy.composeEntry()
	}
	// noCompose is why compose can't be asked (rule 9, or its settings' hash
	// can't be read): each old container is then started as it is, as after
	// the guard's refusal below, so a recover's settle never leaves a
	// working old version down (PR #47's review).
	var noCompose error
	if !ent.Own {
		if err := e.rootOnly(ent); err != nil {
			e.logf(op.ID, "✗ %v", err)
			noCompose = fixedErr("its project isn't root's alone now, so compose isn't run there")
		}
	}
	// With restored recorded, first each container as 5.1's skip judges it:
	// one that no longer stands may have run the new image on the restored
	// files (an ops.restart or a docker restart since 5.1).
	again := map[string]bool{}
	at := map[string]liveContainer{} // each container as 5.3 first reads it
	there := map[string]bool{}
	for _, svc := range ent.Services {
		c, ok, err := e.live(ctx, svc)
		if err != nil {
			return nil, err
		}
		if ok && p.caddy != nil && !c.inProject(ent, svc, p.caddy.Project) {
			return nil, fixedErr("Caddy's container isn't from the original Compose project, so it was left alone")
		}
		at[svc], there[svc] = c, ok
		if _, restored := run.Restored[svc]; restored {
			st, err := e.stands(ctx, op, svc, c, ok)
			if err != nil {
				return nil, err
			}
			if !st {
				again[svc] = true
			}
		}
	}
	if len(again) > 0 {
		return again, nil
	}
	var viaCompose []string
	for _, svc := range ent.Services {
		c, ok := at[svc], there[svc]
		if ok && c.Image == run.Running {
			self, err := e.selfUpdating(ctx, ent, svc)
			if err != nil {
				return nil, err
			}
			var h string
			if noCompose == nil {
				if h, err = e.settingsHash(ctx, ent, svc, run.Made); err != nil {
					noCompose = err
				}
			}
			switch {
			case self && p.restored[svc]:
				// Its start could download the failed version onto the
				// restored files: made afresh by compose, with the settings
				// compose names (a VERSION pinned for recover).
			case noCompose != nil:
				// Judged with the guard's refusal below.
			case h == c.Hash:
				if !c.Running {
					if err := e.startOldContainer(ctx, p, svc, c); err != nil {
						return nil, err
					}
					p.started = true
					e.logf(op.ID, "✓ started %s's old container", svc)
				}
				continue
			default:
				e.logf(op.ID, "! %s's compose settings changed since its container was made: compose makes it again with them", svc)
			}
		}
		viaCompose = append(viaCompose, svc)
	}
	if len(viaCompose) == 0 {
		return nil, nil
	}
	// Always the reference the containers were made from (the scratch
	// override naming it): the compose files may name another since the
	// update began (an override moved to :beta while the op was
	// rollback_failed), and compose would make the container from that,
	// an image no copy was taken for (PR #47's review). The settings hash
	// above is taken with the same reference.
	image := run.Made
	gerr := noCompose
	if gerr == nil && p.caddy != nil {
		gerr = e.verifyApplyProject(ctx, p.caddy)
	}
	if gerr == nil {
		gerr = e.dryRunGuard(ctx, ent, viaCompose, image, guardPutBack)
	}
	if gerr != nil {
		// Nothing compose would do is run: a container made from the old
		// image is started as it is, but never one that updates itself and
		// that this pass restored; any other is left, and the op ends
		// rollback_failed.
		left := false
		for _, svc := range viaCompose {
			c, ok := at[svc], there[svc]
			self, _ := e.selfUpdating(ctx, ent, svc)
			if ok && c.Image == run.Running && !(self && p.restored[svc]) {
				if !c.Running {
					if err := e.startOldContainer(ctx, p, svc, c); err != nil {
						left = true
						continue
					}
					p.started = true
				}
				if noCompose != nil {
					how := "started"
					if c.Running {
						how = "left running"
					}
					w := fmt.Sprintf("%s was %s as it was: compose couldn't be asked whether its settings changed (%v)", svc, how, noCompose)
					op.Warnings = append(op.Warnings, w)
					e.logf(op.ID, "! %s", w)
				} else {
					e.logf(op.ID, "! %s was started as it was: the changed settings weren't applied", svc)
				}
				continue
			}
			left = true
		}
		if left {
			return nil, gerr
		}
		return nil, nil
	}
	// Each stopped container not made from the old image, and each stopped
	// self-updating one this pass restored, is removed (never forced, never
	// its volumes) so compose makes it afresh from the old image and no start
	// from outside can run the new image on the restored files. One with an
	// anonymous volume is left for compose's own recreate, which carries the
	// volume over.
	for _, svc := range viaCompose {
		c, ok := at[svc], there[svc]
		if !ok || c.Running {
			continue
		}
		self, err := e.selfUpdating(ctx, ent, svc)
		if err != nil {
			return nil, err
		}
		if c.Image == run.Running && !(self && p.restored[svc]) {
			continue
		}
		anon, err := e.anonVolume(ctx, svc)
		if err != nil {
			return nil, err
		}
		if anon {
			continue
		}
		now, still, err := e.live(ctx, svc)
		if err != nil {
			return nil, err
		}
		if !still {
			continue
		}
		if now.ID != c.ID || now.Running || now.Finished != c.Finished {
			if run.Restored != nil {
				return map[string]bool{svc: true}, nil
			}
			continue // nothing was restored: compose simply makes it again
		}
		target := svc
		if p.caddy != nil {
			target = now.ID
		}
		if out, err := e.Run.Run(ctx, "docker", "rm", target); err != nil && !strings.Contains(out, "No such") {
			if run.Restored != nil {
				return map[string]bool{svc: true}, nil // started meanwhile: Docker refuses a running one
			}
			return nil, fixedErr(svc + "'s container couldn't be removed to make it again")
		}
		e.logf(op.ID, "✓ removed %s's stopped container, so compose makes it afresh", svc)
	}
	if e.crash != nil && e.crash("put back: compose") {
		return nil, errCrash // a test's crash between the removals and compose
	}
	if p.caddy != nil {
		if err := e.makeAndStartApplied(ctx, p.caddy); err != nil {
			return nil, fmt.Errorf("couldn't restore Caddy from its old image: %w", err)
		}
	} else if err := e.composeUp(ctx, ent, viaCompose, image); err != nil {
		return nil, fixedErr("compose couldn't make its old containers")
	}
	p.recreated = true
	for _, svc := range viaCompose {
		c, ok, err := e.live(ctx, svc)
		if err != nil {
			return nil, err
		}
		if !ok || c.Image != run.Running {
			// A tag moved meanwhile by a pull outside the Store would put
			// the new image on the restored files: treated as one that ran.
			if run.Restored != nil {
				return map[string]bool{svc: true}, nil
			}
			return nil, fixedErr(svc + " wasn't made from its old image")
		}
	}
	e.logf(op.ID, "✓ made %s again from the old image", strings.Join(viaCompose, " and "))
	return nil, nil
}

func (e *Engine) startOldContainer(ctx context.Context, p *pass, svc string, c liveContainer) error {
	target := svc
	if p.caddy != nil {
		if err := e.verifyApplyProject(ctx, p.caddy); err != nil {
			return err
		}
		if c.Made != p.caddy.Made {
			return fixedErr("Caddy's old container wasn't made from its recorded reference, so it was left stopped")
		}
		target = c.ID
	}
	if _, err := e.Run.Run(ctx, "docker", "start", target); err != nil {
		return fixedErr(svc + "'s old container couldn't be started")
	}
	return nil
}

// composeUp runs compose up -d --no-deps for svcs in the entry's project, with
// the scratch override naming image when image isn't "". Its output is never
// logged (rule 9).
func (e *Engine) composeUp(ctx context.Context, ent UpdateEntry, svcs []string, image string, flags ...string) error {
	args := ent.composeArgs()
	if image != "" {
		scratch, err := e.scratchOverride(ent, svcs, image)
		if err != nil {
			return err
		}
		defer os.Remove(scratch)
		args = append(args, "-f", scratch)
	}
	args = append(append(append(args, "up", "-d", "--no-deps"), svcs...), pullNever)
	_, err := e.Run.Run(ctx, "docker", append(args, flags...)...)
	return err
}

// pullNever ends every compose up of an update or a put-back, and its dry
// run: compose never pulls then, whatever a service's pull_policy says
// (always would pull over the candidate or the old image just tagged back,
// and its dry run's Pulling line refused every update), and a reference
// that names no local image fails instead of being fetched. After the
// services (compose 5.8.1 takes flags there), so the commands read as
// before up to them.
const pullNever = "--pull=never"

// liveContainer is what rule 5 reads of a container now: its own id, the
// image it was made from, whether it runs and when it last stopped.
type liveContainer struct {
	ID, Image, Finished string
	Running             bool
	Hash                string // com.docker.compose.config-hash
	Made                string // .Config.Image: the reference it was made from
	Project, Service    string // Compose labels
	ProjectDir          string // com.docker.compose.project.working_dir
	Created             time.Time
}

func (e *Engine) live(ctx context.Context, svc string) (liveContainer, bool, error) {
	out, err := e.Run.Run(ctx, "docker", "inspect", "--type", "container", "--format",
		`{{json .Name}} {{json .Id}} {{json .Image}} {{json .State.Running}} {{json .State.FinishedAt}} {{json (index .Config.Labels "com.docker.compose.config-hash")}} {{json .Config.Image}} {{json (index .Config.Labels "com.docker.compose.project")}} {{json (index .Config.Labels "com.docker.compose.service")}} {{json (index .Config.Labels "com.docker.compose.project.working_dir")}} {{json .Created}}`, svc)
	if err != nil {
		if strings.Contains(out, "No such") {
			return liveContainer{}, false, nil
		}
		return liveContainer{}, false, fixedErr("its container couldn't be read")
	}
	line := ""
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, `"/`) {
			line = l
		}
	}
	var name string
	var c liveContainer
	dec := json.NewDecoder(strings.NewReader(line))
	for _, v := range []any{&name, &c.ID, &c.Image, &c.Running, &c.Finished, &c.Hash, &c.Made, &c.Project, &c.Service, &c.ProjectDir, &c.Created} {
		if err := dec.Decode(v); err != nil {
			return liveContainer{}, false, fixedErr("its container couldn't be read")
		}
	}
	if c.ID == "" {
		return liveContainer{}, false, fixedErr("its container couldn't be read")
	}
	if name != "/"+svc {
		return liveContainer{}, false, nil
	}
	return c, true, nil
}

// anonVolume says whether a container has an anonymous volume (one Docker
// named with 64 hex characters), which compose's recreate carries over and
// a removal would orphan.
func (e *Engine) anonVolume(ctx context.Context, svc string) (bool, error) {
	out, err := e.stdout(ctx, "docker", "inspect", "--type", "container", "--format", "{{json .Mounts}}", svc)
	if err != nil {
		return false, fixedErr("its container couldn't be read")
	}
	line := strings.TrimSpace(out)
	if i := strings.LastIndex(line, "\n"); i >= 0 {
		line = line[i+1:]
	}
	var mounts []struct{ Type, Name string }
	if err := json.Unmarshal([]byte(line), &mounts); err != nil {
		return false, fixedErr("its container couldn't be read")
	}
	for _, m := range mounts {
		if m.Type == "volume" && anonNameRE.MatchString(m.Name) {
			return true, nil
		}
	}
	return false, nil
}

var anonNameRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// selfUpdating says whether svc's container updates itself at each start:
// an entry the list marks so (Plex alone), whose container was made with
// VERSION latest or public (LinuxServer's Plex downloads that version on its
// own). Only VERSION is read of its environment (it also holds PLEX_CLAIM,
// rule 9), and from the container, never the compose files. One that can't
// be read counts as updating itself (the safe side).
func (e *Engine) selfUpdating(ctx context.Context, ent UpdateEntry, svc string) (bool, error) {
	if !ent.SelfUpdating {
		return false, nil
	}
	v, err := e.containerVersion(ctx, svc)
	if err != nil {
		return true, nil
	}
	return v == "latest" || v == "public", nil
}

// containerVersion reads the VERSION its container was made with, alone:
// docker's own template picks it out of the environment, so nothing else of
// it leaves Docker.
func (e *Engine) containerVersion(ctx context.Context, svc string) (string, error) {
	out, err := e.stdout(ctx, "docker", "inspect", "--type", "container", "--format",
		`{{range .Config.Env}}{{if eq (printf "%.8s" .) "VERSION="}}{{.}}{{"\n"}}{{end}}{{end}}`, svc)
	if err != nil {
		return "", fixedErr("its container couldn't be read")
	}
	for _, l := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "VERSION="); ok {
			if !versionRE.MatchString(v) {
				return "", fixedErr("its VERSION can't be read")
			}
			return v, nil
		}
	}
	return "docker", nil // no VERSION: the image's own bundled version
}

var versionRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// composeTemp is the name compose's recreate gives the container it makes
// before the old one goes (compose 5.8.1: create <old id's first 12>_<name>,
// stop and remove the old, rename the new to <name>, start it).
var composeTemp = regexp.MustCompile(`^[0-9a-f]{12}_(.+)$`)

// leftTemp is a container a recreate cut short left under compose's
// temporary name in the entry's project: its service, its name, whether it
// has run (started, or runs), and whether the service's own container is
// there beside it.
type leftTemp struct {
	svc, name, id string
	image, made   string
	ran, oldThere bool
}

// leftTemps finds, read only, each of the entry's services' containers a
// recreate cut short left under compose's temporary name: one that carries
// the service's compose labels in the entry's project (another's is never
// the entry's, and compose's dry run, if it names it, refuses).
func (e *Engine) leftTemps(ctx context.Context, ent UpdateEntry) ([]leftTemp, error) {
	var out []leftTemp
	for _, svc := range ent.Services {
		ps, err := e.stdout(ctx, "docker", "ps", "-a", "--filter", "name=_"+svc+"$", "--format", "{{.Names}}")
		if err != nil {
			return nil, fixedErr("its containers couldn't be listed")
		}
		for _, name := range strings.Fields(ps) {
			if m := composeTemp.FindStringSubmatch(name); m == nil || m[1] != svc {
				continue
			}
			info, err := e.stdout(ctx, "docker", "inspect", "--type", "container", "--format",
				`{{json (index .Config.Labels "com.docker.compose.service")}} {{json (index .Config.Labels "com.docker.compose.project.working_dir")}} {{json .State.Running}} {{json .State.StartedAt}} {{json .Id}} {{json (index .Config.Labels "com.docker.compose.project")}} {{json .Image}} {{json .Config.Image}}`, name)
			if err != nil {
				return nil, fixedErr("a container named " + name + " couldn't be read")
			}
			var service, dir, started, id, project, image, made string
			var running bool
			dec := json.NewDecoder(strings.NewReader(info))
			for _, v := range []any{&service, &dir, &running, &started, &id, &project, &image, &made} {
				if err := dec.Decode(v); err != nil {
					return nil, fixedErr("a container named " + name + " couldn't be read")
				}
			}
			if service != svc || dir != ent.Dir || (ent.composeProject != "" && project != ent.composeProject) {
				continue
			}
			if id == "" {
				return nil, fixedErr("a container named " + name + " couldn't be read")
			}
			c, there, err := e.live(ctx, svc)
			if err != nil {
				return nil, err
			}
			if ent.composeProject != "" {
				there = there && c.inProject(ent, svc, ent.composeProject)
			}
			out = append(out, leftTemp{svc: svc, name: name, id: id, image: image, made: made, oldThere: there,
				ran: running || !strings.HasPrefix(started, "0001-01-01")})
		}
	}
	return out, nil
}

// halfNext words what a person does next with a container halfMade leaves
// for them: ran after "docker rm it once you know what it ran on, then", for
// one that has run (oldThere: the service's own container is there beside
// it); anon after "rename it <svc>, then", for one holding an anonymous
// volume its old container had, the old one gone. A put-back's next step is
// recover; an apply-settings op has already ended done by then, so its words
// say what finishes it by hand (PR #49's review).
type halfNext struct {
	ran  func(svc string, oldThere bool) string
	anon func(t leftTemp) string
}

var putBackNext = halfNext{
	ran:  func(string, bool) string { return "aurora-store recover" },
	anon: func(leftTemp) string { return "aurora-store recover" },
}

// halfErr is halfMade's refusal: fixed words, and the service whose
// container it left for a person (missing: its own container isn't there),
// so what follows doesn't word that one again.
type halfErr struct {
	fixedErr
	svc     string
	missing bool
}

func (h halfErr) Unwrap() error { return h.fixedErr }

// halfMade removes, for each of the entry's services, the container a
// recreate cut short left under its temporary name (the engine killed, or
// the server down, mid-recreate: the update's own or a put-back's, or
// apply-settings'): one that carries the service's compose labels in the
// entry's project and never started holds nothing the app wrote, and is
// removed (never forced, never its volumes). Left, compose's dry run names
// it, and the guard refuses every put-back after. One that has started is
// left, and the put-back stops: what it ran on isn't known. next words what
// the person does then.
func (e *Engine) halfMade(ctx context.Context, op *Op, ent UpdateEntry, next halfNext) error {
	temps, err := e.leftTemps(ctx, ent)
	if err != nil {
		return err
	}
	for _, t := range temps {
		if t.ran {
			return halfErr{fixedErr(fmt.Sprintf("compose left %s's container %s from a recreate cut short, and it has run, so it's left for you (docker rm it once you know what it ran on, then %s)", t.svc, t.name, next.ran(t.svc, t.oldThere))), t.svc, !t.oldThere}
		}
		// Compose's recreate mounts the old container's anonymous volumes
		// in the new one: with the old one gone, this one alone holds
		// them, and compose would make it afresh with new, empty ones.
		if !t.oldThere {
			anon, err := e.anonVolume(ctx, t.id)
			if err != nil {
				return err
			}
			if anon {
				return halfErr{fixedErr(fmt.Sprintf("compose left %s's container %s from a recreate cut short, holding an anonymous volume its old container had, so it's left for you (rename it %s, then %s)", t.svc, t.name, t.svc, next.anon(t))), t.svc, true}
			}
		}
		if _, err := e.Run.Run(ctx, "docker", "rm", t.id); err != nil {
			return fixedErr(fmt.Sprintf("%s's container %s, which compose made and never started, couldn't be removed", t.svc, t.name))
		}
		e.logf(op.ID, "✓ removed %s, which compose made for %s and never started (its recreate was cut short)", t.name, t.svc)
	}
	return nil
}

// settle is a recover's first step in an update's put-back: each of the
// entry's containers still running is stopped (docker stop, waiting out its
// grace period). An engine killed or stopped during a docker stop, or
// during compose's recreate (which stops the old container), leaves that
// stop under way in the daemon, which goes on after the client is gone and
// kills the container when its grace period ends: had recover found the
// old version running and left it, it would go down once the op read
// rolled_back. Stopped here, it's started again below, and no stop from
// before can land after. A live put-back has no such stop under way (its
// own commands finish before the next), so it skips this, and so does one
// whose update never got past tagged: nothing was stopped or recreated, so
// 5.4's untouched case (the app ran its old image throughout) stands.
// Apply-settings' settings_up runs it too, when compose can't be run
// (settingsUp). because is the log line's reason.
func (e *Engine) settle(ctx context.Context, op *Op, ent UpdateEntry, because string) error {
	var running, ids []string
	for _, svc := range ent.Services {
		if op.Apply != nil {
			c, ok, err := e.appliedContainer(ctx, op.Apply, svc)
			if err == nil && ok && c.Running {
				running, ids = append(running, svc), append(ids, c.ID)
			}
			continue // startStopped reads again and reports any mismatches
		}
		c, ok, err := e.live(ctx, svc)
		if err != nil {
			return err
		}
		if ok && c.Running {
			target := svc
			if ent.composeProject != "" {
				if !c.inProject(ent, svc, ent.composeProject) {
					return fixedErr(svc + "'s container isn't from the original Compose project, so it was left alone")
				}
				target = c.ID
			}
			running, ids = append(running, svc), append(ids, target)
		}
	}
	if len(running) == 0 {
		return nil
	}
	if _, err := e.Run.Run(ctx, "docker", append([]string{"stop"}, ids...)...); err != nil {
		return errSettle
	}
	e.logf(op.ID, "✓ stopped %s first: %s", strings.Join(running, " and "), because)
	return nil
}

// settle's reasons, for its log line, and its docker stop's failure.
const (
	errSettle     = fixedErr("its running containers couldn't be stopped first")
	settleRecover = "a stop under way when the engine went down could otherwise land once it's back"
	settleCompose = "a stop compose's recreate left under way could otherwise land once the op reads done"
)
