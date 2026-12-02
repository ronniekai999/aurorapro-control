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
// (crashLoop).
const healthTimeout = 10 * time.Minute

// crashLoop is how many restarts, since the wait began, show a container
// that stops as it starts: waiting longer for it can't help. One or two are
// waited out (an image may restart itself once after writing its settings);
// Docker's restart policy brings a crashing one round three times within a
// second or two.
const crashLoop = 3

// stopWait is a check's error that ends a wait at once (wait returns it).
type stopWait struct{ err error }

func (s *stopWait) Error() string { return s.err.Error() }
func (s *stopWait) Unwrap() error { return s.err }

// waitAnswers waits for the app's health check, up to HealthTimeout, and
// lets the app go early once its container has stopped (exited, or dead)
// or has restarted crashLoop times since the wait began. Its error says
// which, or that the wait ran out, with the check's last error.
func (e *Engine) waitAnswers(ctx context.Context, a catalog.App) error {
	base, _, _, _ := e.containerState(ctx, a.ID)
	err := e.wait(ctx, e.HealthTimeout, func(c context.Context) error {
		herr := e.health(c, a)
		if herr == nil {
			return nil
		}
		restarts, status, code, ok := e.containerState(c, a.ID)
		if !ok {
			return herr // can't tell: the wait goes on
		}
		switch {
		case status == "exited" || status == "dead":
			return &stopWait{fmt.Errorf("its container stopped (exit code %d) before it answered; its last answer: %v", code, herr)}
		case restarts-base >= crashLoop:
			return &stopWait{fmt.Errorf("its container restarted %d times without answering (last exit code %d), so it stops as it starts; its last answer: %v", restarts-base, code, herr)}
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
// code. ok is false when it can't be read (no container yet, or Docker
// didn't answer), and the wait then goes on as before.
func (e *Engine) containerState(ctx context.Context, name string) (restarts int, status string, code int, ok bool) {
	out, err := e.Run.Run(ctx, "docker", "inspect", "--type", "container", "--format", "{{.RestartCount}} {{.State.Status}} {{.State.ExitCode}}", name)
	if err != nil {
		return 0, "", 0, false
	}
	f := strings.Fields(out)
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
