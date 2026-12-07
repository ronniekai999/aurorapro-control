package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- the fake Docker's update commands (called with its lock held) ----

func (d *updDocker) updateCmd(args []string) (string, error, bool) {
	last := args[len(args)-1]
	noSuch := func() (string, error, bool) {
		return "Error: No such container: " + last, errors.New("exit 1"), true
	}
	switch {
	case args[0] == "inspect" && len(args) > 4 && args[4] == "{{.RestartCount}} {{.State.Status}} {{.State.ExitCode}}":
		c, ok := d.containers[last]
		if !ok {
			return noSuch()
		}
		status, code := "running", 0
		if !c.running {
			status, code = "exited", 1
		}
		return fmt.Sprintf("%d %s %d\n", c.restarts, status, code), nil, true
	case args[0] == "inspect" && len(args) > 4 && args[4] == "{{json .NetworkSettings.Ports}}":
		if _, ok := d.containers[last]; !ok {
			return noSuch()
		}
		p := d.ports[last]
		if p == "" {
			p = "{}"
		}
		return p + "\n", nil, true
	case args[0] == "tag":
		if d.failTag {
			return "Error response from daemon: no", errors.New("exit 1"), true
		}
		src := args[1]
		if id, ok := d.images[src]; ok && !strings.HasPrefix(src, "sha256:") {
			src = id // a tag names what its source names
		}
		d.images[args[2]] = src
		return "", nil, true
	case args[0] == "start":
		c, ok := d.containers[last]
		if !ok {
			return noSuch()
		}
		c.running = true
		d.containers[last] = c
		return last + "\n", nil, true
	case args[0] == "compose" && hasArg(args, "up"):
		return d.composeUp(args)
	}
	return "", nil, false
}

// composeUp is compose's up -d --no-deps [--dry-run] <services>: each
// service's container made from the image its compose files (or a scratch
// override of the engine's) name, or, for a dry run, the lines compose 5.8.1
// prints.
func (d *updDocker) composeUp(args []string) (string, error, bool) {
	up := 0
	for i, a := range args {
		if a == "up" {
			up = i
		}
	}
	var svcs []string
	dry := false
	for _, a := range args[up+1:] {
		switch a {
		case "-d", "--no-deps":
		case "--dry-run":
			dry = true
		default:
			svcs = append(svcs, a)
		}
	}
	over := map[string]string{}
	for i, a := range args[:up] {
		if a == "-f" && strings.Contains(args[i+1], string(filepath.Separator)+"compose-") {
			b, err := os.ReadFile(args[i+1])
			if err != nil {
				return "", err, true
			}
			cur := ""
			for _, l := range strings.Split(string(b), "\n") {
				switch {
				case strings.HasPrefix(l, "  ") && !strings.HasPrefix(l, "    ") && strings.HasSuffix(l, ":"):
					cur = strings.TrimSuffix(strings.TrimSpace(l), ":")
				case strings.HasPrefix(l, "    image: "):
					ref, err := strconv.Unquote(strings.TrimPrefix(l, "    image: "))
					if err != nil {
						return "", err, true
					}
					over[cur] = ref
				}
			}
		}
	}
	var out strings.Builder
	line := func(s, verb string) { fmt.Fprintf(&out, " Container %s %s \n", s, verb) }
	for _, s := range svcs {
		ref := over[s]
		if ref == "" {
			ref = d.compose[s]
		}
		id := d.images[ref]
		if id == "" {
			return "no such image " + ref, errors.New("exit 1"), true
		}
		c, ok := d.containers[s]
		if dry {
			switch {
			case !ok:
				line(s, "Creating")
				line(s, "Created")
				line(s, "Starting")
				line(s, "Started")
			case c.id == id && c.hash == d.hashes[s] && c.running:
				line(s, "Running")
			case c.id == id && c.hash == d.hashes[s]:
				line(s, "Starting")
				line(s, "Started")
			default:
				line(s, "Recreate")
				line(s, "Recreated")
				line(s, "Starting")
				line(s, "Started")
			}
			continue
		}
		if d.failUp {
			return "Error response from daemon: no", errors.New("exit 1"), true
		}
		d.containers[s] = updContainer{image: ref, id: id, hash: d.hashes[s], running: true}
	}
	if dry {
		out.WriteString(d.dryExtra)
	} else if d.onUp != nil {
		d.onUp(svcs)
	}
	return out.String(), nil, true
}

// ---- a prober for updates ----

type updProbe struct {
	mu     sync.Mutex
	calls  []string
	answer func(addr, path string) error // nil: every app answers 200
}

func (p *updProbe) Health(ctx context.Context, port int, path string) error {
	return p.HealthAt(ctx, "127.0.0.1:"+strconv.Itoa(port), path)
}
func (p *updProbe) FrontPage(ctx context.Context, port int) error { return p.Health(ctx, port, "/") }
func (p *updProbe) Key(context.Context, int, string, string) error {
	return nil
}
func (p *updProbe) Address(context.Context, string, string, bool) error { return nil }
func (p *updProbe) HealthAt(_ context.Context, addr, path string) error {
	p.mu.Lock()
	p.calls = append(p.calls, addr+path)
	f := p.answer
	p.mu.Unlock()
	if f != nil {
		return f(addr, path)
	}
	return nil
}

// updateFixture is updFixture with a prober, short waits, and an update for
// Homepage (an entry with nothing to copy) found by a check: its old image
// is oldID, its candidate iid("e").
func updateFixture(t *testing.T) (e *Engine, d *updDocker, p *updProbe, oldID string) {
	t.Helper()
	e, d, reg := updFixture(t)
	p = &updProbe{}
	e.Probe = p
	e.Poll, e.HealthTimeout, e.RunningFor = time.Millisecond, 100*time.Millisecond, 10*time.Millisecond
	d.ports = map[string]string{"homepage": `{"3000/tcp":[{"HostIp":"0.0.0.0","HostPort":"3000"}]}`}
	ref := "example.com/homepage:latest"
	oldID = d.images[ref]
	reg.digests[ref] = dg("b")
	d.pulls["example.com/homepage@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "homepage"); s.State != StateUpdate || s.Candidate != iid("e") {
		t.Fatalf("homepage: %+v", s)
	}
	return e, d, p, oldID
}

// callIndex is the first call containing all of subs and none of not (-1).
func (d *updDocker) callIndex(subs []string, not string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
next:
	for i, c := range d.calls {
		for _, s := range subs {
			if !strings.Contains(c, s) {
				continue next
			}
		}
		if not != "" && strings.Contains(c, not) {
			continue
		}
		return i
	}
	return -1
}

func (d *updDocker) container(name string) updContainer {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.containers[name]
}

func (d *updDocker) image(ref string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.images[ref]
}

func updateOps(t *testing.T, e *Engine) []*Op {
	t.Helper()
	ops, err := e.ops()
	if err != nil {
		t.Fatal(err)
	}
	var out []*Op
	for _, op := range ops {
		if op.Kind == "update" {
			out = append(out, op)
		}
	}
	return out
}

func TestAnUpdateThatAnswersRunsItsNewImageAndKeepsTheOld(t *testing.T) {
	e, d, p, oldID := updateFixture(t)
	s := stateOf(t, e, "homepage")
	op, err := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
	if err != nil || op.State != "done" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	if c := d.container("homepage"); c.id != iid("e") || !c.running {
		t.Errorf("homepage runs %s", c.id)
	}
	if d.image("example.com/homepage:latest") != iid("e") {
		t.Error("the new image is on the app's reference")
	}
	if d.image(rollbackTag("homepage", op.ID)) != oldID {
		t.Error("the old image is kept under the op's rollback tag")
	}
	dry := d.callIndex([]string{"up -d --no-deps --dry-run homepage"}, "")
	up := d.callIndex([]string{"up -d --no-deps homepage"}, "--dry-run")
	if dry < 0 || up < 0 || dry > up {
		t.Errorf("the dry run comes before the recreate: %d, %d", dry, up)
	}
	if !strings.Contains(strings.Join(p.calls, " "), "127.0.0.1:3000/api/healthcheck") {
		t.Errorf("Homepage is asked on its published address: %v", p.calls)
	}
	after := stateOf(t, e, "homepage")
	if after.State != StateCurrent || after.Running != iid("e") || after.Candidate != "" || after.Failed != "" {
		t.Errorf("the list after it: %+v", after)
	}
	if op.Update == nil || op.Update.Phase != phaseProbing {
		t.Errorf("its record: %+v", op.Update)
	}
}

func TestANewImageThatDoesntAnswerIsPutBackAndMarkedFailed(t *testing.T) {
	e, d, p, oldID := updateFixture(t)
	p.answer = func(string, string) error {
		if d.container("homepage").id == iid("e") {
			return errors.New("answered 500")
		}
		return nil
	}
	s := stateOf(t, e, "homepage")
	op, err := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	if c := d.container("homepage"); c.id != oldID || !c.running {
		t.Errorf("homepage runs %s after the put-back", c.id)
	}
	if d.image("example.com/homepage:latest") != oldID {
		t.Error("the old image is back on the app's reference")
	}
	after := stateOf(t, e, "homepage")
	if after.State != StateFailed || after.Failed != dg("b") || after.Running != oldID || after.Candidate != iid("e") {
		t.Errorf("the list after it: %+v", after)
	}
}

func TestADryRunShowingAnythingElseRefusesAndChangesNothing(t *testing.T) {
	e, d, _, oldID := updateFixture(t)
	d.dryExtra = " Container socket-proxy Recreate \n"
	s := stateOf(t, e, "homepage")
	op, err := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
	if err == nil || op.State != "rolled_back" || !strings.Contains(err.Error(), string(errGuard)) {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	if d.callIndex([]string{"up -d --no-deps"}, "--dry-run") >= 0 {
		t.Error("compose ran for real after its dry run refused")
	}
	if c := d.container("homepage"); c.id != oldID || !c.running {
		t.Errorf("homepage runs %s", c.id)
	}
	if d.image("example.com/homepage:latest") != oldID {
		t.Error("the old image is back on the app's reference")
	}
	after := stateOf(t, e, "homepage")
	if after.State != StateUpdate || after.Reason != string(errGuard) || after.Failed != "" {
		t.Errorf("the list after it: %+v", after)
	}
}

func TestRefusalsBeforeAnythingChangesJournalNothing(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name string
		set  func(e *Engine, d *updDocker, p *updProbe)
		run  func(s EntryState) (string, string, string)
		want string
	}{
		{name: "images changed since",
			run:  func(s EntryState) (string, string, string) { return "homepage", iid("9"), s.Candidate },
			want: "changed since"},
		{name: "not answering now",
			set: func(_ *Engine, _ *updDocker, p *updProbe) {
				p.answer = func(string, string) error { return errors.New("no") }
			},
			want: "isn't answering now"},
		{name: "settings changed",
			set:  func(_ *Engine, d *updDocker, _ *updProbe) { d.mu.Lock(); d.hashes["homepage"] = hh("d"); d.mu.Unlock() },
			want: "settings changed"},
		{name: "a stopped container",
			set: func(_ *Engine, d *updDocker, _ *updProbe) {
				d.mu.Lock()
				c := d.containers["homepage"]
				c.running = false
				d.containers["homepage"] = c
				d.mu.Unlock()
			},
			want: "isn't running"},
		{name: "plumbing waits for its probes",
			run:  func(s EntryState) (string, string, string) { return "caddy", s.Running, s.Candidate },
			want: string(errLaterProbes)},
		{name: "a name not on the list",
			run:  func(s EntryState) (string, string, string) { return "lumi", s.Running, s.Candidate },
			want: "isn't on the Store's update list"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, d, p, oldID := updateFixture(t)
			if c.set != nil {
				c.set(e, d, p)
			}
			s := stateOf(t, e, "homepage")
			name, running, cand := "homepage", s.Running, s.Candidate
			if c.run != nil {
				name, running, cand = c.run(s)
			}
			_, err := e.Update(ctx, name, running, cand, Root, nil)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
			if ops := updateOps(t, e); len(ops) != 0 {
				t.Errorf("a refusal journaled %d ops", len(ops))
			}
			if d.image("example.com/homepage:latest") != oldID || d.callIndex([]string{" tag "}, "candidate") >= 0 {
				t.Error("a refusal moved a tag")
			}
		})
	}
}

func TestACrashAfterTheRecreateIsPutBackByRecover(t *testing.T) {
	e, d, _, oldID := updateFixture(t)
	e.crash = func(step string) bool { return step == "phase "+phaseProbing }
	s := stateOf(t, e, "homepage")
	op, err := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
	if !errors.Is(err, errCrash) || op.State != "running" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	if d.container("homepage").id != iid("e") {
		t.Fatal("the crash came after the recreate")
	}
	e.crash = nil
	if errs := e.Recover(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	got, _, _ := e.OpByID(op.ID)
	if got.State != "rolled_back" {
		t.Errorf("the op ends %s", got.State)
	}
	if c := d.container("homepage"); c.id != oldID || !c.running {
		t.Errorf("homepage runs %s after recover", c.id)
	}
	if after := stateOf(t, e, "homepage"); after.State != StateUpdate || after.Failed != "" {
		t.Errorf("a crash isn't the image's fault: %+v", after)
	}
}

func TestAStopDuringThePutBacksWaitLeavesItToRecover(t *testing.T) {
	e, d, p, oldID := updateFixture(t)
	stop := make(chan struct{})
	e.Stopping = stop
	failing := false // it answers until the update's own recreate
	p.answer = func(string, string) error {
		if failing {
			return errors.New("answered 500")
		}
		return nil
	}
	d.onUp = func(svcs []string) {
		failing = true
		if d.containers["homepage"].id == oldID {
			close(stop) // the old container is back: the engine stops now
		}
	}
	s := stateOf(t, e, "homepage")
	op, err := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
	if err == nil {
		t.Fatal("the update didn't answer")
	}
	got, _, _ := e.OpByID(op.ID)
	if got.State != "running" {
		t.Fatalf("an engine stop during the put-back's wait leaves the op as it was, not %s", got.State)
	}
	e.Stopping, d.onUp, failing = nil, nil, false
	if errs := e.Recover(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	got, _, _ = e.OpByID(op.ID)
	if got.State != "rolled_back" {
		t.Errorf("recover ends it %s", got.State)
	}
	if c := d.container("homepage"); c.id != oldID || !c.running {
		t.Errorf("homepage runs %s", c.id)
	}
	if after := stateOf(t, e, "homepage"); after.State != StateFailed {
		t.Errorf("its probe failed before the stop: %+v", after)
	}
}

func TestAnEntryWithDatabasesWaitsForItsCopies(t *testing.T) {
	e, d, reg := updFixture(t)
	e.Probe = &updProbe{}
	d.ports = map[string]string{}
	ref := "example.com/sonarr:latest"
	reg.digests[ref] = dg("b")
	d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := stateOf(t, e, "sonarr")
	if _, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil); err == nil || err.Error() != string(errCopiesNotYet) {
		t.Fatalf("got %v", err)
	}
	if len(updateOps(t, e)) != 0 {
		t.Error("journaled")
	}
}
