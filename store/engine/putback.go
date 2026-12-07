package engine

// Container updates, step 1.2: an update's one undo, put_back (rule 5). It
// decides everything from the op's record (Op.Update) and the containers'
// live state, never from which steps the journal marked done, so running it
// again (after a crash, an engine stop, or a failed pass and aurora-store
// recover) starts from the top and redoes only what isn't already so.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// errLeaveForRecover is a put-back whose probe wait the engine's stop ended:
// the op is left for the next start's recover (rule 5.4), never marked
// failed for it.
var errLeaveForRecover = errors.New("the engine is stopping during the put-back")

func (e *Engine) putBack(ctx context.Context, op *Op) error {
	run := op.Update
	if run == nil {
		return errors.New("the operation has no update record")
	}
	ent := run.Entry
	// 5.1: the copies, restored only once copies_complete is recorded.
	if run.CopiesComplete {
		if err := e.restoreCopies(ctx, op); err != nil {
			return err
		}
	}

	// 5.2: the old image back onto the reference its containers were made
	// from, and for a reference change, the new reference back as it was.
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

	// 5.3: each service judged on its own.
	if !ent.Own {
		if err := e.rootOnly(ent); err != nil {
			e.logf(op.ID, "✗ %v", err)
			return fixedErr("its project isn't root's alone now, so compose isn't run there")
		}
	}
	started, recreated := false, false
	var viaCompose []string
	for _, svc := range ent.Services {
		c, ok, err := e.inspectContainer(ctx, svc)
		if err != nil {
			return err
		}
		if ok && c.ID == run.Running {
			h, err := e.settingsHash(ctx, ent, svc, run.Made)
			if err != nil {
				return err
			}
			if h == c.Hash {
				// The old version, made from the old image with its settings
				// as they are: started if stopped, and no compose names it.
				if !c.Running {
					if _, err := e.Run.Run(ctx, "docker", "start", svc); err != nil {
						return fixedErr(svc + "'s old container couldn't be started")
					}
					started = true
					e.logf(op.ID, "✓ started %s's old container", svc)
				}
				continue
			}
			e.logf(op.ID, "! %s's compose settings changed since its container was made", svc)
		}
		viaCompose = append(viaCompose, svc)
	}
	if len(viaCompose) > 0 {
		image := ""
		if run.Ref != run.Made {
			image = run.Made
		}
		if gerr := e.dryRunGuard(ctx, ent, viaCompose, image, guardPutBack); gerr != nil {
			// Nothing compose would do is run: a container made from the old
			// image is started as it is; any other is left, and the op ends
			// rollback_failed.
			left := false
			for _, svc := range viaCompose {
				c, ok, err := e.inspectContainer(ctx, svc)
				if err == nil && ok && c.ID == run.Running {
					if !c.Running {
						if _, err := e.Run.Run(ctx, "docker", "start", svc); err != nil {
							left = true
							continue
						}
						started = true
					}
					e.logf(op.ID, "! %s was started as it was: the changed settings weren't applied", svc)
					continue
				}
				left = true
			}
			if left {
				return gerr
			}
		} else {
			if err := e.composeUp(ctx, ent, viaCompose, image); err != nil {
				return fixedErr("compose couldn't make its old containers")
			}
			recreated = true
			for _, svc := range viaCompose {
				c, ok, err := e.inspectContainer(ctx, svc)
				if err != nil {
					return err
				}
				if !ok || c.ID != run.Running {
					return fixedErr(svc + " wasn't made from its old image")
				}
			}
			e.logf(op.ID, "✓ made %s again from the old image", strings.Join(viaCompose, " and "))
		}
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
		untouched := (run.Phase == "" || run.Phase == phaseTagged) && !run.NewRan && !started && !recreated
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
}

func (e *Engine) live(ctx context.Context, svc string) (liveContainer, bool, error) {
	out, err := e.Run.Run(ctx, "docker", "inspect", "--type", "container", "--format",
		`{{json .Name}} {{json .Id}} {{json .Image}} {{json .State.Running}} {{json .State.FinishedAt}}`, svc)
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
	for _, v := range []any{&name, &c.ID, &c.Image, &c.Running, &c.Finished} {
		if err := dec.Decode(v); err != nil {
			return liveContainer{}, false, fixedErr("its container couldn't be read")
		}
	}
	if name != "/"+svc {
		return liveContainer{}, false, nil
	}
	return c, true, nil
}

// restoreCopies is rule 5.1 once copies_complete is recorded: stop each
// container whose restore isn't skipped, restore its copies, and check each
// is still stopped with the FinishedAt it stopped with. One found started is
// stopped and restored once more; started again, or a restore that fails,
// and the put-back stops here with the containers left stopped (down and
// intact beats up on a half-restored database). Once it passes, restored is
// saved with each container's id and FinishedAt.
//
// A later pass (restored already recorded) skips a container's restore when
// it's the one restored, still stopped with the same FinishedAt (nothing has
// run since), or one made from the rollback image (the old version, back on
// the restored files: what it wrote since stays), but never for an entry
// that updates itself (Plex), or when it's missing (nothing ran through it).
func (e *Engine) restoreCopies(ctx context.Context, op *Op) error {
	run := op.Update
	ent := run.Entry
	var todo []string
	for _, svc := range ent.Services {
		if run.Restored != nil {
			c, ok, err := e.live(ctx, svc)
			if err != nil {
				return err
			}
			r, was := run.Restored[svc]
			switch {
			case !ok:
				continue
			case c.Image == run.Running && !ent.SelfUpdating:
				continue
			case was && c.ID == r.ID && !c.Running && c.Finished == r.Finished:
				continue
			}
		}
		todo = append(todo, svc)
	}
	if len(todo) == 0 {
		return nil
	}
	for tries := 0; ; tries++ {
		if _, err := e.Run.Run(ctx, "docker", append([]string{"stop"}, todo...)...); err != nil {
			return fixedErr("its containers couldn't be stopped to restore its databases")
		}
		stopped := map[string]liveContainer{}
		for _, svc := range todo {
			c, ok, err := e.live(ctx, svc)
			if err != nil {
				return err
			}
			if ok {
				stopped[svc] = c
			}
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
			if was, had := stopped[svc]; ok && (c.Running || !had || c.ID != was.ID || c.Finished != was.Finished) {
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
			}
			e.logf(op.ID, "✓ its databases are restored")
			return e.save(op)
		}
		if tries > 0 {
			return fixedErr("its container was started while its databases were restored, twice, so it's left stopped; aurora-store recover tries again")
		}
		e.logf(op.ID, "! a container was started while its databases were restored: stopped and restored once more")
	}
}
