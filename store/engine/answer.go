package engine

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// healthTimeout is how long a started app gets to answer its health check
// (Engine.HealthTimeout's default). A first start can be slow: LinuxServer's
// start-up hands every file of an image's app to its user, which copies each
// one into the container's own layer, and FreshRSS's took four minutes on
// the server, on a disk already busy (Dec 2, step 1.8a). A healthy app isn't
// held up by a long one, since the wait ends at its first answer; only a
// container that has stopped or keeps restarting is let go early
// (crashLoop), and every wait ends when the engine is stopping (Stopping).
const healthTimeout = 10 * time.Minute

// crashLoop is how many restarts, since the wait began, show a container
// that stops as it starts: waiting longer for it can't help. One or two are
// waited out (an image may restart itself once after writing its settings);
// Docker's restart policy brings a crashing one round again within a second
// at first, so three come within the time its start-up takes to fail three
// times.
const crashLoop = 3

// stateTimeout bounds one read of the container's state: a read that hangs
// counts as one that couldn't tell.
const stateTimeout = 15 * time.Second

// stopWait is a check's error that ends a wait at once (wait returns it).
type stopWait struct{ err error }

func (s *stopWait) Error() string { return s.err.Error() }
func (s *stopWait) Unwrap() error { return s.err }

// errStopping ends a wait when the engine is stopping (Engine.Stopping):
// the op then puts itself back, so a stop doesn't wait out a long wait.
var errStopping = errors.New("the Store engine is stopping, so it stopped waiting")

// errNotNow refuses an op once the engine is stopping: checked before the
// review and again right before the op is journaled, since a review takes
// seconds.
var errNotNow = errors.New("the Store engine is stopping; try again once it has started again")

// health is the app's health check: a draft's front page (D9), or its
// catalog health path's exact 200. Only waitAnswers calls it.
func (e *Engine) health(ctx context.Context, a catalog.App) error {
	if a.Health.FrontPage {
		return e.Probe.FrontPage(ctx, a.HostPort)
	}
	return e.Probe.Health(ctx, a.HostPort, a.Health.Path)
}

// waitAnswers waits for the app's health check, up to HealthTimeout, and
// lets the app go early once its container has stopped (exited, or dead)
// or has restarted crashLoop times since the wait began. Its error says
// which, or that the wait ran out, with the check's last error.
func (e *Engine) waitAnswers(ctx context.Context, a catalog.App) error {
	return e.waitFor(ctx, a.ID, e.healthCheck(a))
}

// healthCheck is the app's health check as a check waitFor can run (an
// update's one try runs it once too).
func (e *Engine) healthCheck(a catalog.App) func(context.Context) error {
	return func(c context.Context) error { return e.health(c, a) }
}

// waitFor waits for check, up to HealthTimeout, and lets the app go early
// once its container (named name) has stopped (exited, or dead) or has
// restarted crashLoop times since the wait began: every wait for an app to
// answer goes through it (an install's through waitAnswers, an update's
// through waitEntry).
func (e *Engine) waitFor(ctx context.Context, name string, check func(context.Context) error) error {
	// Restarts are counted from the first read that answers (after the
	// first check that fails: an app that answers at once is never read),
	// so a container compose didn't recreate isn't judged by its past ones.
	base, based := 0, false
	// The exit code of the last read that caught the container down: Docker
	// sets it to 0 again at every start, the restart policy's included.
	crashCode := -1
	err := e.wait(ctx, e.HealthTimeout, func(c context.Context) error {
		herr := check(c)
		if herr == nil {
			return nil
		}
		restarts, status, code, ok := e.containerState(c, name)
		if !ok {
			return herr // can't tell: the wait goes on
		}
		down := status == "exited" || status == "dead"
		if down || status == "restarting" {
			crashCode = code
		}
		if !based {
			base, based = restarts, true
		}
		switch {
		case down:
			return &stopWait{fmt.Errorf("its container stopped (exit code %d) before it answered; its last answer: %v", code, herr)}
		case restarts-base >= crashLoop:
			last := ""
			if crashCode >= 0 {
				last = fmt.Sprintf(" (last exit code %d)", crashCode)
			}
			return &stopWait{fmt.Errorf("its container restarted %d times without answering%s, so it stops as it starts; its last answer: %v", restarts-base, last, herr)}
		}
		return herr
	})
	var stop *stopWait
	if err == nil || errors.As(err, &stop) {
		return err
	}
	return fmt.Errorf("no answer in %s; the last: %v", waitWords(e.HealthTimeout), err)
}

// containerState reads the app's container (named for the app): how often
// Docker's restart policy has restarted it, its status, and its last exit
// code. ok is false when it can't be read (no container yet, Docker didn't
// answer, or not within stateTimeout), and the wait then goes on as before.
func (e *Engine) containerState(ctx context.Context, name string) (restarts int, status string, code int, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, stateTimeout)
	defer cancel()
	out, err := e.Run.Run(ctx, "docker", "inspect", "--type", "container", "--format", "{{.RestartCount}} {{.State.Status}} {{.State.ExitCode}}", name)
	if err != nil {
		return 0, "", 0, false
	}
	// The last line: the output is stdout and stderr together, and a
	// warning on stderr mustn't turn the early stop off.
	lines := strings.Split(strings.TrimSpace(out), "\n")
	f := strings.Fields(lines[len(lines)-1])
	if len(f) != 3 {
		return 0, "", 0, false
	}
	r, err1 := strconv.Atoi(f[0])
	c, err2 := strconv.Atoi(f[2])
	if err1 != nil || err2 != nil || r < 0 {
		return 0, "", 0, false
	}
	return r, f[1], c, true
}

// stopping says whether the engine is stopping (Stopping closed).
func (e *Engine) stopping() bool {
	select {
	case <-e.Stopping:
		return true
	default:
		return false
	}
}

// untilStopping is ctx, cancelled too once the engine is stopping: for a
// step that may run long (an image's pull) and that a stop can cut short,
// since the op then puts itself back.
func (e *Engine) untilStopping(ctx context.Context) (context.Context, context.CancelFunc) {
	c, cancel := context.WithCancel(ctx)
	if stop := e.Stopping; stop != nil {
		go func() {
			select {
			case <-stop:
				cancel()
			case <-c.Done():
			}
		}()
	}
	return c, cancel
}

// logWait says in the op's log what the app is waited for, and how long.
func (e *Engine) logWait(op *Op, a catalog.App, note string) {
	e.logf(op.ID, "→ waiting for %s to answer on 127.0.0.1:%d%s (%sthe Store waits up to %s)", a.Name, a.HostPort, a.Health.Path, note, waitWords(e.HealthTimeout))
}

// waitWords is a wait's length as the op's log says it: "10 minutes",
// "1 minute", or Go's own form for anything not whole minutes (the tests').
func waitWords(d time.Duration) string {
	if d <= 0 || d%time.Minute != 0 {
		return d.String()
	}
	if d == time.Minute {
		return "1 minute"
	}
	return fmt.Sprintf("%d minutes", d/time.Minute)
}
