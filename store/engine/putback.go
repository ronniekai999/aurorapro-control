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
	"regexp"
	"strings"
)

// errLeaveForRecover is a put-back whose probe wait the engine's stop ended:
// the op is left for the next start's recover (rule 5.4), never marked
// failed for it.
var errLeaveForRecover = errors.New("the engine is stopping during the put-back")

// errRestoredTwice ends a put-back that would restore a second time beyond a
// pass's first (rule 5.1): the containers are left stopped.
const errRestoredTwice = fixedErr("a container was started on its restored databases again, so it's left stopped; aurora-store recover tries again")

// newRanWords is the op's log line when the new version ran before the
// update's own recreate, with no copies taken yet (rule 5.1).
const newRanWords = "the new version ran before its copies were complete, so its files weren't restored"

// pass is one run of rules 5.1 to 5.3: what it restored, and whether it
// started or made anything.
type pass struct {
	restored  map[string]bool // services this pass restored
	extra     int             // restores beyond the first (one is allowed, rule 5.1)
	started   bool
	recreated bool
}

func (e *Engine) putBack(ctx context.Context, op *Op) error {
	run := op.Update
	if run == nil {
		return errors.New("the operation has no update record")
	}
	ent := run.Entry
	// 5.1's new_ran: a container made from the new image while the update
	// was still before its own recreate (a stack update, or compose up from
	// the moved tag). It's put back like any other.
	if run.Phase == "" || run.Phase == phaseTagged || run.Phase == phaseStopping || run.Phase == phaseCopying {
		for _, svc := range ent.Services {
			c, ok, err := e.live(ctx, svc)
			if err != nil {
				return err
			}
			if ok && c.Image == run.Candidate && !run.NewRan {
				run.NewRan = true
				if !ent.Copies.empty() {
					e.logf(op.ID, "! %s", newRanWords)
				}
				if err := e.save(op); err != nil {
					return err
				}
			}
		}
	}
	p := &pass{restored: map[string]bool{}}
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
			return errRestoredTwice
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
	return nil
}

// retagBack is rule 5.2.
func (e *Engine) retagBack(ctx context.Context, op *Op) error {
	run := op.Update
	if _, err := e.Run.Run(ctx, "docker", "tag", run.Rollback, run.Made); err != nil {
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
			stopped[svc], there[svc] = c, ok
		}
		for _, svc := range todo {
			if err := e.restoreDir(op, svc); err != nil {
				e.logf(op.ID, "✗ %s's copies couldn't be restored: %v", svc, err)
				return fixedErr("its databases couldn't be restored, so it's left stopped; aurora-store recover tries again")
			}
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
			return errRestoredTwice
		}
		e.logf(op.ID, "! a container was started while its databases were restored: stopped and restored once more")
	}
}

// bringBack is rule 5.3. It returns the services to send back to 5.1 (a
// container that may have run the new image on the restored files), or none.
func (e *Engine) bringBack(ctx context.Context, op *Op, p *pass) (map[string]bool, error) {
	run := op.Update
	ent := run.Entry
	if !ent.Own {
		if err := e.rootOnly(ent); err != nil {
			e.logf(op.ID, "✗ %v", err)
			return nil, fixedErr("its project isn't root's alone now, so compose isn't run there")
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
			h, err := e.settingsHash(ctx, ent, svc, run.Made)
			if err != nil {
				return nil, err
			}
			switch {
			case self && p.restored[svc]:
				// Its start could download the failed version onto the
				// restored files: made afresh by compose, with the settings
				// compose names (a VERSION pinned for recover).
			case h == c.Hash:
				if !c.Running {
					if _, err := e.Run.Run(ctx, "docker", "start", svc); err != nil {
						return nil, fixedErr(svc + "'s old container couldn't be started")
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
	image := ""
	if run.Ref != run.Made {
		image = run.Made
	}
	if gerr := e.dryRunGuard(ctx, ent, viaCompose, image, guardPutBack); gerr != nil {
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
					if _, err := e.Run.Run(ctx, "docker", "start", svc); err != nil {
						left = true
						continue
					}
					p.started = true
				}
				e.logf(op.ID, "! %s was started as it was: the changed settings weren't applied", svc)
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
		if out, err := e.Run.Run(ctx, "docker", "rm", svc); err != nil && !strings.Contains(out, "No such") {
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
	if err := e.composeUp(ctx, ent, viaCompose, image); err != nil {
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

// composeUp runs compose up -d --no-deps for svcs in the entry's project, with
// the scratch override naming image when image isn't "". Its output is never
// logged (rule 9).
func (e *Engine) composeUp(ctx context.Context, ent UpdateEntry, svcs []string, image string) error {
	args := ent.composeArgs()
	if image != "" {
		scratch, err := e.scratchOverride(ent, svcs, image)
		if err != nil {
			return err
		}
		defer os.Remove(scratch)
		args = append(args, "-f", scratch)
	}
	_, err := e.Run.Run(ctx, "docker", append(append(args, "up", "-d", "--no-deps"), svcs...)...)
	return err
}

// liveContainer is what rule 5 reads of a container now: its own id, the
// image it was made from, whether it runs and when it last stopped.
type liveContainer struct {
	ID, Image, Finished string
	Running             bool
	Hash                string // com.docker.compose.config-hash
}

func (e *Engine) live(ctx context.Context, svc string) (liveContainer, bool, error) {
	out, err := e.Run.Run(ctx, "docker", "inspect", "--type", "container", "--format",
		`{{json .Name}} {{json .Id}} {{json .Image}} {{json .State.Running}} {{json .State.FinishedAt}} {{json (index .Config.Labels "com.docker.compose.config-hash")}}`, svc)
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
	for _, v := range []any{&name, &c.ID, &c.Image, &c.Running, &c.Finished, &c.Hash} {
		if err := dec.Decode(v); err != nil {
			return liveContainer{}, false, fixedErr("its container couldn't be read")
		}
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
