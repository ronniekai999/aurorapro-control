package engine

// Container updates, step 1.2: an update's one undo, put_back (rule 5). It
// decides everything from the op's record (Op.Update) and the containers'
// live state, never from which steps the journal marked done, so running it
// again (after a crash, an engine stop, or a failed pass and aurora-store
// recover) starts from the top and redoes only what isn't already so.

import (
	"context"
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
	// 5.1: the copies are restored only once copies_complete is recorded
	// (rule 6's copies come with this step's next part).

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
