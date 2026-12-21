package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// ---- the fake Docker's update commands (called with its lock held) ----

func (d *updDocker) updateCmd(args []string) (string, error, bool) {
	last := args[len(args)-1]
	noSuch := func() (string, error, bool) {
		return "Error: No such container: " + last, errors.New("exit 1"), true
	}
	if args[0] == "start" && d.preStart != nil {
		d.preStart(last)
	}
	last = d.containerName(last)
	for name := range d.temps {
		if last == "c-"+name {
			last = name
			break
		}
	}
	if _, ok := d.temps[last]; ok && args[0] == "rm" {
		if d.temps[last].running {
			return "Error response from daemon: cannot remove container: container is running", errors.New("exit 1"), true
		}
		delete(d.temps, last)
		return last + "\n", nil, true
	}
	switch {
	case len(args) == 3 && args[0] == "compose" && args[1] == "version" && args[2] == "--short":
		if d.composeVersion == "!" {
			return "", errors.New("exit 1"), true
		}
		if d.composeVersion != "" {
			return d.composeVersion + "\n", nil, true
		}
		return "5.8.1\n", nil, true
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
	case args[0] == "inspect" && len(args) > 4 && args[4] == runFormat:
		if other, ok := d.answerAs[last]; ok {
			last = other // Docker read the name as the start of another's id
		}
		c, ok := d.containers[last]
		if !ok {
			return noSuch()
		}
		status, started := "running", c.started
		if !c.running {
			status = "exited"
		}
		if started == "" {
			started = "2026-12-07T00:00:00Z"
		}
		return fmt.Sprintf("%q %d %q %q\n", "/"+last, c.restarts, status, started), nil, true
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
	case args[0] == "inspect" && len(args) > 4 && args[4] == "{{json .Mounts}}":
		if d.onMounts != nil {
			d.onMounts(last)
		}
		_, ok := d.containers[last]
		if _, temp := d.temps[last]; !ok && !temp {
			return noSuch()
		}
		m := d.mounts[last]
		if m == "" {
			m = "[]"
		}
		return m + "\n", nil, true
	case args[0] == "inspect" && len(args) > 4 && args[4] == "{{json .State.Running}} {{json .State.FinishedAt}}":
		c, ok := d.containers[last]
		if !ok {
			return noSuch()
		}
		return fmt.Sprintf("%t %q\n", c.running, c.finished), nil, true
	case args[0] == "inspect" && len(args) > 4 && strings.HasPrefix(args[4], "{{json .Name}} {{json .Id}}"):
		if d.onLive != nil {
			d.onLive(last)
		}
		c, ok := d.containers[last]
		if !ok {
			return noSuch()
		}
		dir := c.projectDir
		if dir == "" {
			dir = d.projectDirs[last]
		}
		project := c.project
		if project == "" {
			project = filepath.Base(dir)
		}
		service := c.service
		if service == "" {
			service = last
		}
		return fmt.Sprintf("%q %q %q %t %q %q %q %q %q %q %q\n", "/"+last, c.inspectID(last), c.id, c.running, c.finished, c.hash, c.image, project, service, dir,
			c.created.UTC().Format(time.RFC3339Nano)), nil, true
	case args[0] == "stop":
		var names []string
		for _, id := range args[1:] {
			n := d.containerName(id)
			if d.failStop[n] {
				return "Docker couldn't stop " + n, errors.New("exit 1"), true
			}
			c, ok := d.containers[n]
			if !ok {
				return noSuch()
			}
			if c.running {
				// Docker records FinishedAt when a container stops; a stop of
				// one already stopped changes nothing.
				d.seq++
				c.running, c.finished = false, fmt.Sprintf("2026-12-07T00:00:%02dZ", d.seq)
				d.containers[n] = c
			}
			names = append(names, n)
		}
		if d.onStop != nil {
			d.onStop(names)
		}
		return strings.Join(args[1:], "\n") + "\n", nil, true
	case args[0] == "inspect" && len(args) > 4 && strings.HasPrefix(args[4], "{{range .Config.Env}}"):
		c, ok := d.containers[last]
		if !ok {
			return noSuch()
		}
		if c.version == "" {
			return "\n", nil, true
		}
		return "VERSION=" + c.version + "\n", nil, true
	case args[0] == "rm":
		c, ok := d.containers[last]
		if !ok {
			return noSuch()
		}
		if c.running {
			return "Error response from daemon: cannot remove container: container is running", errors.New("exit 1"), true
		}
		delete(d.containers, last)
		return last + "\n", nil, true
	case args[0] == "start":
		c, ok := d.containers[last]
		if !ok {
			return noSuch()
		}
		if !c.running {
			// Docker records StartedAt at every start; RestartCount counts only
			// its restart policy's restarts (a docker start resets it).
			d.seq++
			c.running, c.restarts, c.started = true, 0, fmt.Sprintf("2026-12-07T01:00:%02dZ", d.seq)
		}
		d.containers[last] = c
		return last + "\n", nil, true
	case args[0] == "compose" && hasArg(args, "up"):
		return d.composeUp(args)
	case args[0] == "compose" && hasArg(args, "run"):
		return d.composeRun(args)
	case args[0] == "ps" && len(args) > 3 && strings.HasPrefix(args[3], "name=_"):
		svc := strings.TrimSuffix(strings.TrimPrefix(args[3], "name=_"), "$")
		var names []string
		for n := range d.temps {
			if strings.HasSuffix(n, "_"+svc) {
				names = append(names, n)
			}
		}
		return strings.Join(names, "\n"), nil, true
	case args[0] == "inspect" && len(args) > 4 && strings.HasPrefix(args[4], `{{json (index .Config.Labels "com.docker.compose.service")}}`):
		tc, ok := d.temps[last]
		if !ok {
			return noSuch()
		}
		at := "0001-01-01T00:00:00Z"
		if tc.started {
			at = "2026-12-07T00:00:00Z"
		}
		project, image, made := tc.project, tc.image, tc.made
		if project == "" {
			project = filepath.Base(tc.dir)
		}
		if made == "" {
			made = d.compose[tc.service]
		}
		if image == "" {
			image = d.images[made]
		}
		return fmt.Sprintf("%q %q %t %q %q %q %q %q\n", tc.service, tc.dir, tc.running, at, "c-"+last, project, image, made), nil, true
	case args[0] == "exec":
		c, ok := d.containers[args[1]]
		if !ok || !c.running {
			return "Error response from daemon: container " + args[1] + " is not running", errors.New("exit 1"), true
		}
		if d.pending[c.id] {
			return "  2026_12_01_000000_add_admin ........ Pending\n", errors.New("exit 1"), true
		}
		return "", nil, true
	}
	return "", nil, false
}

// exitStatus is a command's exit status as system.Exec's error carries it
// (*exec.ExitError's ExitCode); the fake's other failures carry none.
type exitStatus int

func (s exitStatus) Error() string { return "exit status " + strconv.Itoa(int(s)) }
func (s exitStatus) ExitCode() int { return int(s) }

// composeRun is compose's run --rm --no-deps -T --pull=never --entrypoint
// /bin/sh <service> -c <validateScript>, Caddy's validate (step 1.3): it
// refuses (the script's validateRefused, as caddy validate's exit 1 makes it)
// when the image it runs, the one its compose files (or a scratch override of
// the engine's) name, is in refuses. Compose's own errors exit 1.
func (d *updDocker) composeRun(args []string) (string, error, bool) {
	run := slices.Index(args, "run")
	rest := args[run+1:]
	entrypoint := ""
	for len(rest) > 0 && strings.HasPrefix(rest[0], "-") {
		switch rest[0] {
		case "--pull=never", "--rm", "--no-deps", "-T":
		case "--entrypoint":
			if len(rest) < 2 {
				return "--entrypoint needs a value", exitStatus(1), true
			}
			entrypoint, rest = rest[1], rest[1:]
		default:
			return "unexpected flag " + rest[0], exitStatus(1), true
		}
		rest = rest[1:]
	}
	if !hasArg(args[run:], "--pull=never") {
		return "compose run without --pull=never: it may pull", exitStatus(1), true
	}
	if len(rest) == 0 {
		return "no service", exitStatus(1), true
	}
	if entrypoint != "/bin/sh" || len(rest) != 3 || rest[1] != "-c" || rest[2] != validateScript {
		return "not Caddy's validate in its shell", exitStatus(1), true
	}
	image, err := validateImage(args[:run])
	if err != nil {
		return "", err, true
	}
	if !strings.HasPrefix(image, "sha256:") || !d.known(image) {
		return "validate needs a known immutable image", exitStatus(1), true
	}
	if d.refuses[image] {
		return "Error: adapting config using caddyfile: something", exitStatus(validateRefused), true
	}
	return "Valid configuration\n", nil, true
}

func validateImage(args []string) (string, error) {
	for i, a := range args {
		if a == "-f" && strings.Contains(args[i+1], string(filepath.Separator)+"compose-") {
			b, err := os.ReadFile(args[i+1])
			if err != nil {
				return "", err
			}
			for _, l := range strings.Split(string(b), "\n") {
				if v, ok := strings.CutPrefix(l, "    image: "); ok {
					return strconv.Unquote(v)
				}
			}
		}
	}
	return "", errors.New("validate has no image override")
}

func (c updContainer) inspectID(name string) string {
	if c.cid != "" {
		return c.cid
	}
	return "c-" + name
}

func (d *updDocker) containerName(id string) string {
	for name, c := range d.containers {
		if id == c.inspectID(name) {
			return name
		}
	}
	return id
}

// composeUp is compose's up -d --no-deps [--dry-run|--no-start] <services>: each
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
	dry, never, noStart := false, false, false
	for _, a := range args[up+1:] {
		switch a {
		case "-d", "--no-deps", "--no-build":
		case "--no-start":
			noStart = true
		case "--pull=never":
			never = true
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
	if !never {
		return "compose up without --pull=never: it may pull", errors.New("exit 1"), true
	}
	if !dry && d.preUp != nil {
		d.preUp(svcs)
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
		if dry && d.dryOmit[s] {
			continue // compose said nothing of it
		}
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
		if ok && c.id == id && c.hash == d.hashes[s] {
			// Compose leaves an up-to-date container as it is, starting it
			// when it's stopped (its dry run's Starting and Started): it makes
			// one afresh only when the image or the settings differ.
			if !c.running && !noStart {
				d.seq++
				c.running, c.restarts, c.started = true, 0, fmt.Sprintf("2026-12-07T01:00:%02dZ", d.seq)
			}
			d.containers[s] = c
			continue
		}
		d.seq++
		c = updContainer{image: ref, id: id, hash: d.hashes[s], running: !noStart, cid: fmt.Sprintf("c-%s-%d", s, d.seq), version: d.versions[s],
			project: d.composeProjectName(args), created: time.Now()}
		if !noStart {
			c.started = fmt.Sprintf("2026-12-07T01:00:%02dZ", d.seq)
		}
		d.containers[s] = c
	}
	if dry {
		// Compose's dry run names a container a cut-short recreate left in
		// the project under its temporary name (5.8.1), so the guard refuses
		// while one is there.
		dir := ""
		for i, a := range args[:up] {
			if a == "--project-directory" && i+1 < up {
				dir = args[i+1]
			}
		}
		for name, tc := range d.temps {
			if tc.dir == dir && (tc.project == "" || tc.project == d.composeProjectName(args)) && slices.Contains(svcs, tc.service) {
				line(name, "Recreate")
			}
		}
		out.WriteString(d.dryExtra)
	} else if d.onUp != nil {
		d.onUp(svcs)
	}
	return out.String(), nil, true
}

// ---- a prober for updates ----

type updProbe struct {
	mu      sync.Mutex
	calls   []string
	answer  func(addr, path string) error // nil: every app answers 200
	version string                        // what Plex's /identity reports
	guard   func(host, path string) error // nil: Tinyauth guards every path asked (step 1.3)
}

func (p *updProbe) Health(ctx context.Context, port int, path string) error {
	return p.HealthAt(ctx, "127.0.0.1:"+strconv.Itoa(port), path)
}
func (p *updProbe) FrontPage(ctx context.Context, port int) error { return p.Health(ctx, port, "/") }
func (p *updProbe) Key(context.Context, int, string, string) error {
	return nil
}
func (p *updProbe) Address(context.Context, string, string, bool) error { return nil }
func (p *updProbe) PlexVersion(_ context.Context, addr string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, addr+"/identity")
	return p.version, nil
}
func (p *updProbe) HealthAt(_ context.Context, addr, path string) error {
	p.mu.Lock()
	p.calls = append(p.calls, addr+path)
	f := p.answer
	p.mu.Unlock()
	// Tinyauth answers its health path alone, as the live v5.2.0 does (Dec
	// 10): v3's /api/healthcheck gets 404 there. Written out, not the
	// engine's constant, so every ask of Tinyauth is pinned to the path.
	if addr == "127.0.0.1:3010" && path != "/api/healthz" {
		return errors.New("404 Not Found")
	}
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

// callIndexFrom is the first call from from on that contains sub (-1).
func (d *updDocker) callIndexFrom(from int, sub string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := from; i < len(d.calls); i++ {
		if strings.Contains(d.calls[i], sub) {
			return i
		}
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

// Compose's lines are pinned for one version: any other, or none read,
// refuses before the dry run, an update's and a put-back's alike.
func TestAComposeOtherThanThePinnedVersionRefuses(t *testing.T) {
	for _, v := range []string{"5.9.0", "v5.8.1", "5.8.10", "!"} {
		t.Run(v, func(t *testing.T) {
			e, d, _, oldID := updateFixture(t)
			d.composeVersion = v
			s := stateOf(t, e, "homepage")
			op, err := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
			if err == nil || op.State != "rolled_back" || !strings.Contains(err.Error(), string(errComposeVersion)) {
				t.Fatalf("update: %v (%s)", err, op.State)
			}
			if d.callIndex([]string{"--dry-run"}, "") >= 0 || d.callIndex([]string{"stop"}, "") >= 0 {
				t.Error("compose's dry run, or a stop, ran on an unpinned compose")
			}
			if c := d.container("homepage"); c.id != oldID || !c.running {
				t.Errorf("homepage runs %s", c.id)
			}
		})
	}
	t.Run("a put-back's", func(t *testing.T) {
		e, d, p, _ := updateFixture(t)
		failNew(p, d, "homepage")
		d.onUp = func([]string) { d.composeVersion = "5.9.0" }
		s := stateOf(t, e, "homepage")
		op, _ := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
		got, _, _ := e.OpByID(op.ID)
		if got.State != "rollback_failed" {
			t.Fatalf("%s", got.State)
		}
		if d.container("homepage").id != iid("e") {
			t.Error("compose ran on an unpinned compose")
		}
	})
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
		{name: "a name not on the list",
			run:  func(s EntryState) (string, string, string) { return "lumi", s.Running, s.Candidate },
			want: "isn't on the Store's update list"},
		{name: "the candidate tag moved",
			set: func(_ *Engine, d *updDocker, _ *updProbe) {
				d.mu.Lock()
				d.images[candidateTag("homepage")] = iid("9")
				d.mu.Unlock()
			},
			want: "changed since"},
		{name: "what to copy isn't known",
			set: func(e *Engine, _ *updDocker, _ *updProbe) {
				// An installed draft whose draft file is gone: no catalog
				// entry, no row.
				must(t, os.MkdirAll(e.appDir("ghost"), 0o755))
				must(t, os.WriteFile(e.recordPath("ghost"), []byte(`{"app":"ghost"}`), 0o600))
			},
			run:  func(s EntryState) (string, string, string) { return "ghost", s.Running, s.Candidate },
			want: string(errSettingsUnknown)},
		// Docker reads a name it doesn't know as the start of an id: a
		// docker stop, start or rm of a container named "cafe" that isn't
		// there names another container whose id starts so (the plan's 1.2
		// lows, item 8). Refused before any docker command names it.
		{name: "a container named like an id",
			set: func(e *Engine, _ *updDocker, _ *updProbe) {
				must(t, os.MkdirAll(e.appDir("cafe"), 0o755))
				must(t, os.WriteFile(e.recordPath("cafe"), []byte(`{"app":"cafe"}`), 0o600))
			},
			run:  func(s EntryState) (string, string, string) { return "cafe", s.Running, s.Candidate },
			want: string(errIDLike)},
		// Each reference on its own (the 1.2 lows' review, L3): the one
		// its compose files name (an update to another reference), and the
		// one its container was made from.
		{name: "a compose reference like an id",
			set: func(_ *Engine, d *updDocker, _ *updProbe) {
				d.mu.Lock()
				defer d.mu.Unlock()
				d.compose["homepage"] = "abcdef"
			},
			want: string(errIDLike)},
		{name: "a container made from a reference like an id",
			set: func(_ *Engine, d *updDocker, _ *updProbe) {
				d.mu.Lock()
				defer d.mu.Unlock()
				c := d.containers["homepage"]
				d.images["abcdef"], c.image = c.id, "abcdef"
				d.containers["homepage"] = c
			},
			want: string(errIDLike)},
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
			if name == "cafe" && d.callIndex([]string{"cafe"}, "") >= 0 {
				t.Error("a docker command named a container whose name reads as an id")
			}
		})
	}
}

func TestIDLikeNamesAreThoseDockerCouldReadAsAnID(t *testing.T) {
	for s, want := range map[string]bool{"cafe": true, "0123abcdef": true, "sha256:" + hh("a"): true, "sha256:ab": true,
		"sonarr": false, "speedtest-tracker": false, "CAFE": false, "cafe-1": false, "abcdef:latest": false,
		"lscr.io/linuxserver/sonarr:latest": false, "aurora-store/rollback:cafe-op": false, "": false} {
		if idLike(s) != want {
			t.Errorf("idLike(%q) = %v", s, !want)
		}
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

// A put-back's record names its cause from before its first undo: the page
// and aurora-store status read the journal, and a put-back that saves
// nothing before its probe (an entry with nothing to copy, Homepage) read as
// the update itself, its error empty, until it ended (PR #51's review, round
// 3). Live and in recover alike; a save that fails then never stops it.
func TestAPutBacksRecordNamesItsCauseFromItsFirstUndo(t *testing.T) {
	// midPutBack reads the op's record each time the old version is probed
	// (the put-back's wait: rule 4.1's probe comes before the op exists).
	midPutBack := func(e *Engine, d *updDocker, p *updProbe, oldID string, id *string) *[]Op {
		seen := &[]Op{}
		p.answer = func(string, string) error {
			if d.container("homepage").id == iid("e") {
				return errors.New("answered 500")
			}
			if d.container("homepage").id == oldID && *id != "" {
				got, ok, err := e.OpByID(*id)
				if err != nil || !ok {
					return fmt.Errorf("the op can't be read: %v", err)
				}
				*seen = append(*seen, got)
			}
			return nil
		}
		return seen
	}
	putBackRead := func(t *testing.T, seen []Op, cause string) {
		t.Helper()
		if len(seen) == 0 {
			t.Fatal("the put-back's probe never ran")
		}
		for _, got := range seen {
			if got.State != "running" || !strings.Contains(got.Error, cause) {
				t.Errorf("mid put-back the journal says %s, error %q", got.State, got.Error)
			}
		}
	}
	t.Run("live, an entry with nothing to copy", func(t *testing.T) {
		e, d, p, oldID := updateFixture(t)
		var id string
		seen := midPutBack(e, d, p, oldID, &id)
		s := stateOf(t, e, "homepage")
		op, err := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, func(opID string) { id = opID })
		if err == nil || op.State != "rolled_back" {
			t.Fatalf("update: %v (%s)", err, op.State)
		}
		putBackRead(t, *seen, "answered 500")
	})
	t.Run("recover, of an update the engine went down during", func(t *testing.T) {
		e, d, p, oldID := updateFixture(t)
		e.crash = func(step string) bool { return step == "phase "+phaseProbing }
		s := stateOf(t, e, "homepage")
		op, err := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
		if !errors.Is(err, errCrash) || op.State != "running" {
			t.Fatalf("update: %v (%s)", err, op.State)
		}
		if got, _, _ := e.OpByID(op.ID); got.Error != "" {
			t.Fatalf("the crash left an error: %q", got.Error)
		}
		e.crash = nil
		id := op.ID
		seen := midPutBack(e, d, p, oldID, &id)
		if errs := e.RecoverWith(context.Background(), RecoverOpts{}); len(errs) != 0 {
			t.Fatalf("recover: %v", errs)
		}
		putBackRead(t, *seen, "the engine stopped during update homepage")
		if got, _, _ := e.OpByID(op.ID); got.State != "rolled_back" {
			t.Errorf("recover ends it %s", got.State)
		}
	})
	// A crash during a live put-back that followed a failed probe: recover
	// finishes it, and the candidate reads failed last time, as it does when
	// a stop ends the put-back's wait, and when a restore saved the record
	// first. Before, an entry with nothing to copy had saved neither its
	// error nor that its candidate failed, and read update.
	t.Run("a crash mid put-back, after a failed probe", func(t *testing.T) {
		e, d, p, oldID := updateFixture(t)
		failNew(p, d, "homepage")
		e.crash = func(step string) bool { return step == "put back: compose" }
		s := stateOf(t, e, "homepage")
		op, err := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
		if !errors.Is(err, errCrash) {
			t.Fatalf("update: %v (%s)", err, op.State)
		}
		got, _, _ := e.OpByID(op.ID)
		if got.State != "running" || !strings.Contains(got.Error, "answered 500") || got.Update == nil || !got.Update.Failed {
			t.Fatalf("the crash left %s, error %q, update %+v", got.State, got.Error, got.Update)
		}
		e.crash = nil
		if errs := e.Recover(context.Background()); len(errs) != 0 {
			t.Fatalf("recover: %v", errs)
		}
		if got, _, _ := e.OpByID(op.ID); got.State != "rolled_back" || !strings.Contains(got.Error, "answered 500") {
			t.Errorf("recover ends it %s, error %q", got.State, got.Error)
		}
		if c := d.container("homepage"); c.id != oldID || !c.running {
			t.Errorf("homepage runs %s", c.id)
		}
		if after := stateOf(t, e, "homepage"); after.State != StateFailed {
			t.Errorf("its probe failed before the crash: %+v", after)
		}
	})
	t.Run("a save that fails then never stops the put-back", func(t *testing.T) {
		e, d, p, oldID := updateFixture(t)
		lines := logLines(e)
		failNew(p, d, "homepage")
		failed := false
		e.failSave = func(o *Op) error {
			if o.Error != "" && !failed {
				failed = true // the first save with its cause: the one before the first undo
				return errors.New("no space left on device")
			}
			return nil
		}
		s := stateOf(t, e, "homepage")
		op, err := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
		if !failed {
			t.Fatal("no save had its cause")
		}
		if err == nil || op.State != "rolled_back" {
			t.Fatalf("update: %v (%s)", err, op.State)
		}
		if got, _, _ := e.OpByID(op.ID); got.State != "rolled_back" {
			t.Errorf("the journal says %s", got.State)
		}
		if c := d.container("homepage"); c.id != oldID || !c.running {
			t.Errorf("homepage runs %s", c.id)
		}
		if !hasLine(*lines, "couldn't record that it's putting things back") {
			t.Errorf("the failed save isn't logged: %v", *lines)
		}
	})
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

// A stop during a person's recover of a rollback_failed update leaves it so,
// and the engine's start leaves those as they are: its error says to run
// recover again, never that the next start puts it back.
func TestAStopDuringARecoverOfARollbackFailedUpdateSaysToRunItAgain(t *testing.T) {
	e, d, p, oldID := updateFixture(t)
	failNew(p, d, "homepage")
	d.onUp = func([]string) { d.dryExtra = " Network mediastack_default Creating \n" }
	s := stateOf(t, e, "homepage")
	op, _ := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
	if got, _, _ := e.OpByID(op.ID); got.State != "rollback_failed" {
		t.Fatalf("%s", got.State)
	}
	stop := make(chan struct{})
	e.Stopping = stop
	d.dryExtra = ""
	p.answer = func(string, string) error { return errors.New("answered 500") }
	d.onUp = func([]string) {
		if d.containers["homepage"].id == oldID {
			close(stop)
		}
	}
	errs := e.RecoverNow(context.Background())
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "run aurora-store recover again") || strings.Contains(errs[0].Error(), "next start puts it back") {
		t.Fatalf("recover: %v", errs)
	}
	if got, _, _ := e.OpByID(op.ID); got.State != "rollback_failed" {
		t.Fatalf("a stop during the wait leaves it rollback_failed, not %s", got.State)
	}
	e.Stopping, d.onUp, p.answer = nil, nil, nil
	if errs := e.RecoverAtStart(context.Background()); len(errs) != 1 {
		t.Fatalf("the engine's start: %v", errs)
	}
	if errs := e.RecoverNow(context.Background()); len(errs) != 0 {
		t.Fatalf("recover again: %v", errs)
	}
	if got, _, _ := e.OpByID(op.ID); got.State != "rolled_back" {
		t.Errorf("recover again ends it %s", got.State)
	}
}

// ---- copies (rule 6) ----

// copyFixture is updateFixture for the Sonarr pair, with a real APPDATA: each
// container's settings folder holds a database with its -wal, a logs
// database, config.xml and a MediaCover folder (never copied). The pair has
// an update to iid("e").
func copyFixture(t *testing.T) (e *Engine, d *updDocker, p *updProbe, appdata, oldID string) {
	t.Helper()
	e, d, reg := updFixture(t)
	appdata = t.TempDir()
	env := "APPDATA=" + appdata + "\nDATA_ROOT=/data\nDOMAIN=example.com\nPUID=1000\nPGID=1000\nSTACK_TZ=America/Indiana/Indianapolis\n"
	must(t, os.WriteFile(filepath.Join(e.StackDir, ".env"), []byte(env), 0o644))
	p = &updProbe{}
	e.Probe = p
	e.Poll, e.HealthTimeout, e.RunningFor = time.Millisecond, 100*time.Millisecond, 10*time.Millisecond
	d.ports, d.mounts = map[string]string{}, map[string]string{}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		dir := filepath.Join(appdata, svc)
		must(t, os.MkdirAll(filepath.Join(dir, "MediaCover"), 0o755))
		for name, body := range map[string]string{"sonarr.db": "v1 " + svc, "sonarr.db-wal": "wal " + svc,
			"logs.db": "logs", "config.xml": "<Config/>", "MediaCover/1.jpg": "jpeg"} {
			must(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o640))
		}
		d.ports[svc] = `{"8989/tcp":[{"HostIp":"127.0.0.1","HostPort":"8989"}]}`
		d.mounts[svc] = `[{"Type":"bind","Source":"` + dir + `","Destination":"/config"}]`
	}
	ref := "example.com/sonarr:latest"
	oldID = d.images[ref]
	reg.digests[ref] = dg("b")
	d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateUpdate || s.Candidate != iid("e") {
		t.Fatalf("sonarr: %+v", s)
	}
	return e, d, p, appdata, oldID
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// migrate is what the new version does to its folder when it starts: it
// rewrites its database, leaves a -shm and makes a database of its own.
func migrate(t *testing.T, appdata string, d *updDocker) {
	d.onUp = func(svcs []string) {
		for _, svc := range svcs {
			if d.containers[svc].id != iid("e") {
				continue
			}
			dir := filepath.Join(appdata, svc)
			for name, body := range map[string]string{"sonarr.db": "v2 " + svc, "sonarr.db-shm": "shm", "new.db": "new"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
					t.Error(err)
				}
			}
		}
	}
}

func TestAnUpdateCopiesEachDatabaseOfAPairBeforeItsNewVersionStarts(t *testing.T) {
	e, d, _, appdata, _ := copyFixture(t)
	lines := logLines(e)
	migrate(t, appdata, d)
	s := stateOf(t, e, "sonarr")
	op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if err != nil || op.State != "done" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	if !op.Update.CopiesComplete || len(op.Update.Copies) != 8 {
		t.Fatalf("copies: %+v", op.Update.Copies)
	}
	if !hasLine(*lines, "copied its databases (8 files)") || hasLine(*lines, "left out") {
		t.Errorf("the op's log: %q", *lines)
	}
	for _, c := range op.Update.Copies {
		if strings.HasPrefix(c.Rel, "MediaCover") {
			t.Errorf("%s was copied", c.Rel)
		}
		fi, err := os.Stat(e.copyPath(&op, c.Service, c.Rel))
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s's copy: %v %v", c.Rel, fi, err)
		}
	}
	if got := read(t, e.copyPath(&op, "sonarr4k", "sonarr.db")); got != "v1 sonarr4k" {
		t.Errorf("the copy holds %q", got)
	}
	if got := read(t, filepath.Join(appdata, "sonarr", "sonarr.db")); got != "v2 sonarr" {
		t.Errorf("a done update keeps what the new version wrote, not %q", got)
	}
	stop := d.callIndex([]string{"docker stop sonarr sonarr4k"}, "")
	up := d.callIndex([]string{"up -d --no-deps sonarr sonarr4k"}, "--dry-run")
	if stop < 0 || stop > up {
		t.Errorf("stopped (%d) before the recreate (%d)", stop, up)
	}
	ents, _ := os.ReadDir(filepath.Join(appdata, "sonarr"))
	for _, en := range ents {
		if strings.HasPrefix(en.Name(), checkPrefix) {
			t.Errorf("rule 4.1's scratch file %s was left", en.Name())
		}
	}
}

func TestAFailedUpdatesDatabasesAreRestoredAndWhatItWroteSetAside(t *testing.T) {
	e, d, p, appdata, oldID := copyFixture(t)
	migrate(t, appdata, d)
	p.answer = func(string, string) error {
		if d.container("sonarr").id == iid("e") {
			return errors.New("answered 500")
		}
		return nil
	}
	s := stateOf(t, e, "sonarr")
	op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		dir := filepath.Join(appdata, svc)
		if got := read(t, filepath.Join(dir, "sonarr.db")); got != "v1 "+svc {
			t.Errorf("%s's database holds %q", svc, got)
		}
		fi, _ := os.Stat(filepath.Join(dir, "sonarr.db"))
		if fi.Mode().Perm() != 0o640 {
			t.Errorf("its mode is back: %v", fi.Mode())
		}
		for _, name := range []string{"sonarr.db", "sonarr.db-shm", "new.db"} {
			aside := filepath.Join(dir, name+setAsideMark+op.ID)
			if _, err := os.Stat(aside); err != nil {
				t.Errorf("%s's %s wasn't set aside: %v", svc, name, err)
			}
			if name != "sonarr.db" {
				if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
					t.Errorf("%s's %s is still in place", svc, name)
				}
			}
		}
		if got := read(t, filepath.Join(dir, "sonarr.db-wal")); got != "wal "+svc {
			t.Errorf("an identical -wal is left alone, got %q", got)
		}
		if got := read(t, filepath.Join(dir, "MediaCover", "1.jpg")); got != "jpeg" {
			t.Error("a file off the row was touched")
		}
		if c := d.container(svc); c.id != oldID || !c.running {
			t.Errorf("%s runs %s", svc, c.id)
		}
	}
	if len(op.Update.Restored) != 2 || len(op.Update.SetAside) != 6 {
		t.Errorf("restored %v, set aside %v", op.Update.Restored, op.Update.SetAside)
	}
	if after := stateOf(t, e, "sonarr"); after.State != StateFailed {
		t.Errorf("the list: %+v", after)
	}
}

// A file the new version wrote under a long name (a desktop draft's whole
// folder holds whatever names its app chose) is set aside under a name that
// fits: <name>.aurora-store-<op> past NAME_MAX failed with ENAMETOOLONG on
// every pass, leaving the app stopped for good (PR #47's review). Two long
// names alike up to the cut never meet.
func TestALongNameIsSetAsideUnderANameThatFits(t *testing.T) {
	e, d, p, appdata, oldID := copyFixture(t)
	long := []string{strings.Repeat("a", 236) + "-one.db", strings.Repeat("a", 236) + "-two.db", strings.Repeat("é", 120) + ".db"}
	d.onUp = func(svcs []string) {
		if d.containers["sonarr"].id != iid("e") {
			return
		}
		for _, n := range long {
			must(t, os.WriteFile(filepath.Join(appdata, "sonarr", n), []byte("new"), 0o600))
		}
	}
	failNew(p, d, "sonarr")
	s := stateOf(t, e, "sonarr")
	op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	seen := map[string]bool{}
	for _, n := range long {
		if _, err := os.Lstat(filepath.Join(appdata, "sonarr", n)); err == nil {
			t.Errorf("%.20s… is still in place", n)
		}
		aside := asideName(n, op.ID)
		if len(aside) > nameMax-len("-1000") || !utf8.ValidString(aside) || !strings.HasSuffix(aside, setAsideMark+op.ID) || seen[aside] {
			t.Errorf("set aside as %q (%d bytes)", aside, len(aside))
		}
		seen[aside] = true
		if got := read(t, filepath.Join(appdata, "sonarr", aside)); got != "new" {
			t.Errorf("%.20s…'s set-aside copy holds %q", n, got)
		}
		if !strings.HasPrefix(aside, n[:100]) {
			t.Errorf("%q doesn't start with the name it was", aside)
		}
	}
	if c := d.container("sonarr"); c.id != oldID || !c.running {
		t.Errorf("sonarr runs %s", c.id)
	}
	if got := asideName("sonarr.db", op.ID); got != "sonarr.db"+setAsideMark+op.ID {
		t.Errorf("a short name is set aside as %q", got)
	}
}

// On a filesystem whose names are shorter than NAME_MAX (eCryptfs takes 143
// bytes) a name the cut still leaves too long is set aside under the
// shortest form, numbered on a clash as any other.
func TestASetAsideNameTooLongForItsFilesystemFallsBackToTheShortest(t *testing.T) {
	defer func(f func(int, string, int, string) error) { renameAside = f }(renameAside)
	renameAside = func(od int, on string, nd int, nn string) error {
		if len(nn) > 143 {
			return syscall.ENAMETOOLONG
		}
		return renameNoReplace(od, on, nd, nn)
	}
	dir := t.TempDir()
	name := strings.Repeat("b", 140)
	for _, n := range []string{name, asideShort(name, "op-1")} {
		must(t, os.WriteFile(filepath.Join(dir, n), []byte(n[:1]), 0o600))
	}
	fd, err := openDirNoLinks(dir)
	must(t, err)
	defer syscall.Close(fd)
	e := &Engine{Log: func(string, string) {}}
	op := &Op{ID: "op-1", Update: &UpdateRun{}}
	must(t, e.setAside(op, "svc", fd, name))
	want := asideShort(name, "op-1") + "-2"
	if got := read(t, filepath.Join(dir, want)); got != "b" || len(op.Update.SetAside) != 1 || op.Update.SetAside[0] != "svc: "+want {
		t.Errorf("set aside %v; %s holds %q", op.Update.SetAside, want, got)
	}
}

// A side file in the copy and in the folder, which the new version changed
// along with its main file, is judged on its own and written back: left,
// the old version would open its restored database with the new one's -wal
// (PR #47's review: no test held a side file both copied and changed).
func TestAChangedSideFileIsRestoredWithItsMainFile(t *testing.T) {
	e, d, p, appdata, _ := copyFixture(t)
	d.onUp = func(svcs []string) {
		for _, svc := range svcs {
			if d.containers[svc].id != iid("e") {
				continue
			}
			for name, body := range map[string]string{"sonarr.db": "v2 " + svc, "sonarr.db-wal": "wal of v2"} {
				must(t, os.WriteFile(filepath.Join(appdata, svc, name), []byte(body), 0o640))
			}
		}
	}
	failNew(p, d, "sonarr")
	s := stateOf(t, e, "sonarr")
	op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		dir := filepath.Join(appdata, svc)
		if got := read(t, filepath.Join(dir, "sonarr.db-wal")); got != "wal "+svc {
			t.Errorf("%s's -wal holds %q", svc, got)
		}
		if got := read(t, filepath.Join(dir, "sonarr.db-wal"+setAsideMark+op.ID)); got != "wal of v2" {
			t.Errorf("%s's -wal of v2 was set aside as %q", svc, got)
		}
	}
}

// Rule 4.6's checks once the containers are stopped, each a refusal put back
// with nothing restored and the entry still reading update: the settings
// folder isn't the one rule 4.1 checked, the room isn't there now, or a
// restore wouldn't fit once the copies are written (PR #47's review: each
// could go with every test green; a real disk short at the last check had
// 1.4 GiB of copies written by then).
func TestRule46sChecksAfterTheStopRefuse(t *testing.T) {
	for _, c := range []struct {
		name, says string
		set        func(e *Engine, d *updDocker, appdata string, short func())
	}{
		{"another settings folder", "isn't the one it had", func(e *Engine, d *updDocker, appdata string, _ func()) {
			elsewhere := filepath.Join(appdata, "elsewhere")
			must(t, os.MkdirAll(elsewhere, 0o755))
			d.onStop = func(svcs []string) {
				if len(svcs) == 2 {
					d.mounts["sonarr4k"] = `[{"Type":"bind","Source":"` + elsewhere + `","Destination":"/config"}]`
				}
			}
		}},
		{"no room after the stop", "room", func(e *Engine, d *updDocker, _ string, short func()) {
			d.onStop = func(svcs []string) {
				if len(svcs) == 2 {
					short()
				}
			}
		}},
		{"no room for a restore once copied", "room", func(e *Engine, d *updDocker, _ string, short func()) {
			e.crash = func(step string) bool {
				if strings.HasPrefix(step, "copied ") {
					short()
				}
				return false
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, d, _, appdata, oldID := copyFixture(t)
			var mu sync.Mutex
			low := false
			e.freeSpace = func(string) (uint64, error) {
				mu.Lock()
				defer mu.Unlock()
				if low {
					return 1 << 20, nil
				}
				return 1 << 40, nil
			}
			c.set(e, d, appdata, func() { mu.Lock(); low = true; mu.Unlock() })
			s := stateOf(t, e, "sonarr")
			op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
			if err == nil || !strings.Contains(err.Error(), c.says) || op.State != "rolled_back" || op.Update.CopiesComplete {
				t.Fatalf("update: %v (%s, copies complete %v)", err, op.State, op.Update.CopiesComplete)
			}
			if op.Update.Phase != phaseCopying || len(op.Update.SetAside) != 0 {
				t.Errorf("phase %s, set aside %v", op.Update.Phase, op.Update.SetAside)
			}
			for _, svc := range []string{"sonarr", "sonarr4k"} {
				if c := d.container(svc); c.id != oldID || !c.running {
					t.Errorf("%s runs %s", svc, c.id)
				}
			}
			if after := stateOf(t, e, "sonarr"); after.State != StateUpdate {
				t.Errorf("nothing was wrong with the image: %+v", after)
			}
		})
	}
}

// A name the op's record can't hold as it is (not UTF-8, or a control
// character): JSON would write it with U+FFFD, and a restore read back from
// the journal would look for its copy under another name, set the real file
// aside and fail at every pass (PR #47's review). A copy refuses it before
// anything stops; a file the new version made under such a name is set
// aside, shown quoted, also by a recover reading the op from the journal.
func TestANameTheRecordCantHoldIsRefusedOrSetAside(t *testing.T) {
	for _, bad := range []string{"caf\xe9.db", "a\nb.db"} {
		t.Run(strconv.Quote(bad)+" refused", func(t *testing.T) {
			e, d, _, appdata, _ := copyFixture(t)
			must(t, os.WriteFile(filepath.Join(appdata, "sonarr4k", bad), []byte("old"), 0o640))
			s := stateOf(t, e, "sonarr")
			_, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
			if err == nil || err.Error() != string(errBadName) || len(updateOps(t, e)) != 0 || d.callIndex([]string{"docker stop"}, "") >= 0 {
				t.Fatalf("got %v", err)
			}
		})
	}
	t.Run("a whole folder", func(t *testing.T) {
		dir := t.TempDir()
		must(t, os.MkdirAll(filepath.Join(dir, "Desktop", "caf\xe9"), 0o755))
		fd, err := openDirNoLinks(dir)
		must(t, err)
		defer syscall.Close(fd)
		if _, _, err := listCopies(context.Background(), fd, CopyRow{Whole: true}); err == nil || err.Error() != string(errBadName) {
			t.Errorf("got %v", err)
		}
	})
	t.Run("made by the new version, put back by recover", func(t *testing.T) {
		e, d, p, appdata, oldID := copyFixture(t)
		lines := logLines(e)
		bad := "new\xff.db"
		d.onUp = func(svcs []string) {
			for _, svc := range svcs {
				if d.containers[svc].id == iid("e") {
					must(t, os.WriteFile(filepath.Join(appdata, svc, bad), []byte("made by v2"), 0o640))
				}
			}
		}
		failNew(p, d, "sonarr")
		e.crash = func(step string) bool { return step == "phase "+phaseProbing }
		s := stateOf(t, e, "sonarr")
		op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
		if !errors.Is(err, errCrash) {
			t.Fatalf("update: %v", err)
		}
		e.crash = nil
		if errs := e.Recover(context.Background()); len(errs) != 0 {
			t.Fatalf("recover: %v", errs)
		}
		got, _, _ := e.OpByID(op.ID)
		if got.State != "rolled_back" {
			t.Fatalf("%s: %s", got.State, got.Error)
		}
		for _, svc := range []string{"sonarr", "sonarr4k"} {
			if c := d.container(svc); c.id != oldID || !c.running {
				t.Errorf("%s runs %s", svc, c.id)
			}
			if _, err := os.Lstat(filepath.Join(appdata, svc, bad)); err == nil {
				t.Errorf("%s: v2's oddly named file is still in place", svc)
			}
			if got := read(t, filepath.Join(appdata, svc, bad+setAsideMark+op.ID)); got != "made by v2" {
				t.Errorf("%s: set aside as %q", svc, got)
			}
		}
		quoted := strconv.Quote(bad + setAsideMark + op.ID)
		if !hasLine(*lines, quoted) || !strings.Contains(strings.Join(got.Update.SetAside, "\n"), quoted) {
			t.Errorf("the log and record don't show it quoted: %q, %q", *lines, got.Update.SetAside)
		}
	})
}

func TestALinkWhereADatabaseShouldBeRefusesBeforeAnythingStops(t *testing.T) {
	e, d, _, appdata, oldID := copyFixture(t)
	outside := filepath.Join(t.TempDir(), "elsewhere.db")
	must(t, os.WriteFile(outside, []byte("not sonarr's"), 0o600))
	db := filepath.Join(appdata, "sonarr4k", "sonarr.db")
	must(t, os.Remove(db))
	must(t, os.Symlink(outside, db))
	s := stateOf(t, e, "sonarr")
	_, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if err == nil || err.Error() != string(errNotPlain) {
		t.Fatalf("got %v", err)
	}
	if len(updateOps(t, e)) != 0 || d.callIndex([]string{"docker stop"}, "") >= 0 {
		t.Error("a refusal stopped something or journaled an op")
	}
	if got := read(t, outside); got != "not sonarr's" || d.container("sonarr").id != oldID {
		t.Error("the link was followed")
	}
}

func TestAContainerStartedMidCopyIsPutBackAndRestoresNothing(t *testing.T) {
	e, d, _, appdata, oldID := copyFixture(t)
	d.onStop = func(svcs []string) {
		if len(svcs) == 2 && d.containers["sonarr4k"].id == oldID {
			c := d.containers["sonarr4k"] // Lumi's ops.restart, say
			c.running, c.finished = true, "later"
			d.containers["sonarr4k"] = c
			d.onStop = nil
		}
	}
	s := stateOf(t, e, "sonarr")
	op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	if op.Update.CopiesComplete || len(op.Update.SetAside) != 0 {
		t.Errorf("nothing is restored without complete copies: %+v", op.Update)
	}
	if got := read(t, filepath.Join(appdata, "sonarr", "sonarr.db")); got != "v1 sonarr" {
		t.Errorf("the database holds %q", got)
	}
	if after := stateOf(t, e, "sonarr"); after.State != StateUpdate {
		t.Errorf("nothing was wrong with the image: %+v", after)
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		if c := d.container(svc); c.id != oldID || !c.running {
			t.Errorf("%s runs %s (%v)", svc, c.id, c.running)
		}
	}
}

func TestAWholeCopyLeavesOutADesktopsCacheAndSkipsWhatIsntAFile(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{".config/mozilla/places.sqlite": "places", ".cache/mozilla/big": "cache",
		"Desktop/note.txt": "note", "a.db.aurora-store-old": "set aside before"} {
		must(t, os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o755))
		must(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600))
	}
	must(t, os.Symlink("/etc/passwd", filepath.Join(dir, "link")))
	must(t, syscall.Mkfifo(filepath.Join(dir, "fifo"), 0o600))
	fd, err := openDirNoLinks(dir)
	must(t, err)
	defer syscall.Close(fd)
	files, skipped, err := listCopies(context.Background(), fd, CopyRow{Whole: true, Skip: []string{".cache"}})
	must(t, err)
	var got []string
	for _, f := range files {
		got = append(got, f.rel)
	}
	if strings.Join(got, ",") != ".config/mozilla/places.sqlite,Desktop/note.txt" {
		t.Errorf("copied %v", got)
	}
	if strings.Join(skipped, ",") != "fifo,link" {
		t.Errorf("skipped %v", skipped)
	}
}

// Rule 4.1's checks run within one bound (20 s), so a write on the
// proposer's socket answers inside its 30 s: the walk of a settings folder
// and the room check are inside it too, not only the docker commands (the
// plan's 1.2 lows, item 5: a large desktop folder could take past it). Once
// the bound has passed, the walk stops and room isn't asked; nothing is
// journaled.
func TestTheChecksBeforeTheStopStopReadingAFolderAtTheirBound(t *testing.T) {
	e, d, _, _, oldID := copyFixture(t)
	e.precheckFor = time.Nanosecond // passed by the time the folders are read
	asked := false
	e.freeSpace = func(string) (uint64, error) { asked = true; return 1 << 40, nil }
	s := stateOf(t, e, "sonarr")
	_, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if !errors.Is(err, errSlowFolder) {
		t.Fatalf("got %v", err)
	}
	if asked {
		t.Error("room was asked after the bound")
	}
	if ops := updateOps(t, e); len(ops) != 0 {
		t.Errorf("a refusal journaled %d ops", len(ops))
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		if c := d.container(svc); c.id != oldID || !c.running {
			t.Errorf("%s: %+v", svc, c)
		}
	}
}

// countdown is a context whose Err reads as done from its n+1st look on:
// rule 4.1's bound running out partway through a folder's walk, at a point
// the test chooses. It counts its looks.
type countdown struct {
	context.Context
	n, looks int
}

func (c *countdown) Err() error {
	c.looks++
	if c.looks > c.n {
		return context.DeadlineExceeded
	}
	return nil
}

func newCountdown(n int) *countdown { return &countdown{Context: context.Background(), n: n} }

// manyFolders is a settings folder of 50 folders of 10 files each (a whole
// row's: a desktop draft's), with an "a.db" and a "b.db" at its top.
func manyFolders(t *testing.T) (dir string, fd int) {
	t.Helper()
	dir = t.TempDir()
	for i := range 50 {
		sub := filepath.Join(dir, fmt.Sprintf("d%02d", i))
		must(t, os.MkdirAll(sub, 0o755))
		for j := range 10 {
			must(t, os.WriteFile(filepath.Join(sub, fmt.Sprintf("f%d", j)), []byte("x"), 0o600))
		}
	}
	for _, n := range []string{"a.db", "b.db"} {
		must(t, os.WriteFile(filepath.Join(dir, n), []byte("db"), 0o600))
	}
	fd, err := openDirNoLinks(dir)
	must(t, err)
	t.Cleanup(func() { syscall.Close(fd) })
	return dir, fd
}

// The walk of a settings folder stops at the first look after rule 4.1's
// bound has run out, wherever it is: in a whole row's walk, in a row's
// listed files, in its patterns (the 1.2 lows' review, L1: only the look
// after the walk was pinned).
func TestAFoldersWalkStopsWhereTheBoundRunsOut(t *testing.T) {
	_, fd := manyFolders(t)
	for _, c := range []struct {
		name string
		row  CopyRow
		n    int
	}{
		{"a whole row, mid-walk", CopyRow{Whole: true}, 100},
		{"listed files", CopyRow{Files: []string{"a.db", "b.db"}}, 0},
		{"patterns, none matching", CopyRow{Globs: []string{"*.sqlite"}}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := newCountdown(c.n)
			if _, _, err := listCopies(ctx, fd, c.row); !errors.Is(err, errSlowFolder) {
				t.Fatalf("got %v", err)
			}
			if ctx.looks != c.n+1 {
				t.Errorf("it went on past the bound: %d looks, the bound ran out at %d", ctx.looks, c.n+1)
			}
		})
	}
}

// After the walk, rule 4.1 goes through the folders the listed files are in
// (each once: a map, not a list searched for each of 100,000 files, which
// took minutes on a desktop's folder; the 1.2 lows' review, M1), opening
// each for its filesystem and the rename check. Both passes stop at the
// first look after the bound has run out.
func TestTheFoldersPassStopsWhereTheBoundRunsOut(t *testing.T) {
	_, fd := manyFolders(t)
	files, _, err := listCopies(context.Background(), fd, CopyRow{Whole: true})
	must(t, err)
	if len(files) != 502 {
		t.Fatalf("listed %d files", len(files))
	}
	for _, c := range []struct {
		name   string
		n      int
		visits int
	}{
		{"while it gathers the folders", len(files) / 2, 0},
		{"while it opens them", len(files) + 3, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := newCountdown(c.n)
			visits := 0
			_, err := folderDevs(ctx, fd, files, func(int, uint64) error { visits++; return nil })
			if !errors.Is(err, errSlowFolder) || visits != c.visits {
				t.Errorf("got %v after %d folders, want the bound's refusal after %d", err, visits, c.visits)
			}
		})
	}
	// Without the bound: every folder once, "." first, each with its
	// filesystem.
	var opened int
	devs, err := folderDevs(context.Background(), fd, files, func(int, uint64) error { opened++; return nil })
	if err != nil || opened != 51 || len(devs) != 51 {
		t.Errorf("%v: %d opened, %d read", err, opened, len(devs))
	}
}

func TestEveryCatalogAppAndStackEntryHasACopyRow(t *testing.T) {
	for _, id := range catalog.IDs() {
		if _, ok := storeRows[id]; !ok {
			t.Errorf("catalog app %s has no row in storeRows", id)
		}
	}
	e, _, _ := updFixture(t)
	ents, err := e.Entries()
	must(t, err)
	for _, ent := range ents {
		if ent.Own {
			continue
		}
		_, ok := stackRows[ent.Name]
		switch ent.Settings {
		case "":
			if ok {
				t.Errorf("%s copies nothing but has a row", ent.Name)
			}
		default:
			if !ok || ent.Copies.empty() {
				t.Errorf("%s has settings at %s but no row", ent.Name, ent.Settings)
			}
		}
	}
}

// ---- the put-back in full (rule 5) ----

// logLines collects an engine's op log.
func logLines(e *Engine) *[]string {
	var mu sync.Mutex
	lines := &[]string{}
	e.Log = func(_, l string) { mu.Lock(); *lines = append(*lines, l); mu.Unlock() }
	return lines
}

func hasLine(lines []string, sub string) bool {
	for _, l := range lines {
		if strings.Contains(l, sub) {
			return true
		}
	}
	return false
}

// A file the new version left with the same bytes but another mode: a
// restore writes it back with the recorded owner, group and mode.
func TestAFileWithTheSameBytesButAnotherModeIsWrittenBack(t *testing.T) {
	e, d, p, appdata, _ := copyFixture(t)
	d.onUp = func(svcs []string) {
		for _, svc := range svcs {
			if d.containers[svc].id == iid("e") {
				must(t, os.Chmod(filepath.Join(appdata, svc, "config.xml"), 0o600))
			}
		}
	}
	failNew(p, d, "sonarr")
	s := stateOf(t, e, "sonarr")
	op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		f := filepath.Join(appdata, svc, "config.xml")
		st, err := os.Stat(f)
		must(t, err)
		if st.Mode().Perm() != 0o640 || read(t, f) != "<Config/>" {
			t.Errorf("%s's config.xml: %o %q", svc, st.Mode().Perm(), read(t, f))
		}
	}
}

// The rename check renames a scratch file to a name not there (a rename
// onto one that is there can't tell a filesystem with no rename flags: the
// kernel answers EEXIST first), and leaves none behind, stale ones included.
func TestTheRenameCheckLeavesNoScratchFiles(t *testing.T) {
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, checkPrefix+"0123-a"), nil, 0o600)) // an engine that died left it
	fd, err := openDirNoLinks(dir)
	must(t, err)
	defer syscall.Close(fd)
	must(t, renameCheck(fd))
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Errorf("left %v", ents)
	}
}

// Rule 7: a week after an update ended, done or put back, its rollback tag
// goes (and the image it alone held), and so do its database copies; never
// sooner, and never while it's rollback_failed, abandoned or running.
func TestAWeekAfterAnUpdateItsRollbackImageAndCopiesGo(t *testing.T) {
	e, d, _, appdata, oldID := copyFixture(t)
	migrate(t, appdata, d)
	s := stateOf(t, e, "sonarr")
	op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if err != nil || op.State != "done" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	copies := filepath.Join(e.opDir(op.ID), "copies")
	for _, c := range []struct {
		after time.Duration
		state string
		gone  bool
	}{
		{6 * 24 * time.Hour, "done", false},
		{8 * 24 * time.Hour, "rollback_failed", false},
		// Abandon sets Ended too: its copies may be the only copy of the
		// database from before the update.
		{8 * 24 * time.Hour, "abandoned", false},
		{8 * 24 * time.Hour, "running", false},
		{8 * 24 * time.Hour, "done", true},
	} {
		got, _, _ := e.OpByID(op.ID)
		got.State = c.state
		must(t, e.save(&got))
		e.Now = func() time.Time { return op.Ended.Add(c.after) }
		must(t, e.cleanUpdates(context.Background()))
		d.mu.Lock()
		_, tagged := d.images[op.Update.Rollback]
		removed := d.removed[oldID]
		d.mu.Unlock()
		_, cerr := os.Stat(copies)
		if tagged == c.gone || removed != c.gone || (cerr == nil) == c.gone {
			t.Errorf("%s after %s: tagged %v, image removed %v, copies there %v", c.state, c.after, tagged, removed, cerr == nil)
		}
	}
	got, _, _ := e.OpByID(op.ID)
	if got.Update.Cleaned.IsZero() {
		t.Error("the op doesn't record its clean-up")
	}
	if _, err := os.Stat(filepath.Join(appdata, "sonarr", "sonarr.db")); err != nil {
		t.Errorf("the app's own database: %v", err)
	}
}

// A container made again from the candidate between rule 4.1 and the
// update's own stop (a stack update during the dry-run guard), whose new
// version migrates its database: nothing is copied as the old version's
// (PR #47's review: its migrated files were copied and then restored under
// the old image), and the put-back sees new_ran and leaves it stopped.
func TestAContainerMadeAgainBeforeTheStopIsntCopied(t *testing.T) {
	e, d, p, appdata, _ := copyFixture(t)
	lines := logLines(e)
	failNew(p, d, "sonarr")
	e.crash = func(step string) bool {
		if step == "phase "+phaseStopping {
			d.mu.Lock()
			c := d.containers["sonarr"]
			c.id, c.cid, c.running = iid("e"), "made-again", true
			d.containers["sonarr"] = c
			d.mu.Unlock()
			must(t, os.WriteFile(filepath.Join(appdata, "sonarr", "sonarr.db"), []byte("migrated by the new version"), 0o640))
		}
		return false
	}
	s := stateOf(t, e, "sonarr")
	op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	e.crash = nil
	if err == nil || op.State != "rollback_failed" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	if !op.Update.NewRan || op.Update.CopiesComplete || len(op.Update.Copies) != 0 {
		t.Errorf("new ran %v, copies complete %v, %d copies", op.Update.NewRan, op.Update.CopiesComplete, len(op.Update.Copies))
	}
	if _, err := os.Stat(filepath.Join(e.opDir(op.ID), "copies")); err == nil {
		t.Error("the new version's files were copied")
	}
	leftForAPerson(t, e, d, op, *lines, map[string]string{"sonarr": "migrated by the new version", "sonarr4k": "v1 sonarr4k"}, appdata)
}

// leftForAPerson checks an update whose new version ran on files with no
// complete copy (Ronnie, Dec 7): rollback_failed, saying so and what to do;
// both containers stopped, neither started again nor made from the old image;
// nothing restored or set aside; the app's reference still naming the new
// image and the rollback tag the old; and a recover after leaves it the same.
func leftForAPerson(t *testing.T, e *Engine, d *updDocker, op Op, lines []string, dbs map[string]string, appdata string) {
	t.Helper()
	if !hasLine(lines, newRanWords) || !hasLine(lines, "aurora-store abandon "+op.ID) {
		t.Errorf("the log %q", lines)
	}
	check := func(when string) {
		t.Helper()
		for svc, want := range dbs {
			if c := d.container(svc); c.running {
				t.Errorf("%s: %s is running (%s)", when, svc, c.id)
			}
			if got := read(t, filepath.Join(appdata, svc, "sonarr.db")); got != want {
				t.Errorf("%s: %s's database holds %q", when, svc, got)
			}
		}
		got, _, _ := e.OpByID(op.ID)
		if got.State != "rollback_failed" || !got.Update.UncopiedLeftStopped || len(got.Update.SetAside) != 0 || got.Update.Restored != nil {
			t.Errorf("%s: %s, stopped %v, set aside %v, restored %v", when, got.State, got.Update.UncopiedLeftStopped, got.Update.SetAside, got.Update.Restored)
		}
		if d.image("example.com/sonarr:latest") != iid("e") || d.image(op.Update.Rollback) == iid("e") {
			t.Errorf("%s: the reference names %s, the rollback tag %s", when, d.image("example.com/sonarr:latest"), d.image(op.Update.Rollback))
		}
	}
	check("the update")
	d.mu.Lock()
	before := len(d.calls)
	d.mu.Unlock()
	if errs := e.RecoverNow(context.Background()); len(errs) != 1 {
		t.Errorf("recover: %v", errs)
	}
	check("a recover")
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, c := range d.calls[before:] {
		if strings.Contains(c, "docker start") || strings.Contains(c, " up ") {
			t.Errorf("a recover ran %s", c)
		}
	}
}

func TestAnUncopiedUpdateRecordsOnlyAConfirmedStop(t *testing.T) {
	e, d, _ := updFixture(t)
	ctx := context.Background()
	entry, ok, err := e.Entry("sonarr")
	if err != nil || !ok {
		t.Fatalf("find sonarr: %v", err)
	}
	op, err := e.newOp("update", "sonarr", catalog.Settings{}, Root)
	must(t, err)
	op.Update = &UpdateRun{Entry: entry, Running: d.container("sonarr").id, NewRan: true,
		Ref: d.container("sonarr").image, Made: d.container("sonarr").image, Candidate: iid("e"), Rollback: rollbackTag(op.App, op.ID),
		Containers: map[string]string{"sonarr": d.container("sonarr").inspectID("sonarr"), "sonarr4k": d.container("sonarr4k").inspectID("sonarr4k")}}
	op.Undo = []Undo{{Kind: "put_back", App: "sonarr"}}
	d.failStop = map[string]bool{"sonarr": true}

	check := func(stopped bool, want string) {
		t.Helper()
		stored, ok, err := e.OpByID(op.ID)
		if err != nil || !ok {
			t.Fatalf("read the op: %v", err)
		}
		if stored.State != "rollback_failed" || stored.Update.ConfirmedUncopiedStop() != stopped ||
			!strings.Contains(strings.Join(stored.Left, " "), want) || d.container("sonarr").running == stopped {
			t.Fatalf("state %s, confirmed stop %v, sonarr running %v, left %q", stored.State,
				stored.Update.UncopiedLeftStopped, d.container("sonarr").running, stored.Left)
		}
		activity, err := e.Activity(1)
		if err != nil || len(activity) != 1 || activity[0].Update.ConfirmedUncopiedStop() != stopped ||
			!strings.Contains(strings.Join(activity[0].Left, " "), want) {
			t.Fatalf("activity didn't report the current outcome: %+v, %v", activity, err)
		}
	}
	if err := e.rollback(ctx, op, errors.New("update stopped before copying")); err == nil {
		t.Fatal("the stop failure was not reported")
	}
	check(false, "its containers couldn't be stopped")

	d.failStop = nil
	if errs := e.RecoverNow(ctx); len(errs) != 1 {
		t.Fatalf("recover: %v", errs)
	}
	check(true, "Verify the containers are still stopped")

	d.mu.Lock()
	c := d.containers["sonarr"]
	c.running = true
	d.containers["sonarr"] = c
	d.failStop = map[string]bool{"sonarr": true}
	d.mu.Unlock()
	e.failSave = func(*Op) error { return errors.New("journal is read-only") }
	if errs := e.RecoverNow(ctx); len(errs) != 1 {
		t.Fatalf("recover after sonarr restarted: %v", errs)
	}
	check(false, "journal is read-only")
	e.failSave = nil
	if errs := e.RecoverNow(ctx); len(errs) != 1 {
		t.Fatalf("recover after the journal is writable: %v", errs)
	}
	check(false, "its containers couldn't be stopped")
}

func TestAnUncopiedUpdateCannotConfirmAnEmptyServiceList(t *testing.T) {
	e, d, _ := updFixture(t)
	op, err := e.newOp("update", "sonarr", catalog.Settings{}, Root)
	must(t, err)
	op.Update = &UpdateRun{Entry: UpdateEntry{Name: "sonarr", Copies: CopyRow{Files: []string{"sonarr.db"}}}, NewRan: true}
	op.Undo = []Undo{{Kind: "put_back", App: "sonarr"}}
	if err := e.rollback(context.Background(), op, errors.New("update stopped before copying")); err == nil ||
		!strings.Contains(err.Error(), "couldn't be verified from the update journal") {
		t.Fatalf("rollback: %v", err)
	}
	if _, _, err := e.OpByID(op.ID); err == nil {
		t.Fatal("an empty service list was accepted for recovery")
	}
	var stored Op
	must(t, json.Unmarshal([]byte(read(t, filepath.Join(e.opDir(op.ID), "op.json"))), &stored))
	if stored.Update == nil || stored.Update.UncopiedLeftStopped || !d.container("sonarr").running {
		t.Fatalf("rollback changed its status or stopped the container: %+v", stored)
	}
}

// A whole folder that grew past the copy's 2 GiB limit since its copy is
// still listed for its restore (PR #47's review: the restore refused it,
// leaving the app stopped for good).
func TestARestoreListsAWholeFolderPastTheCopysLimit(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "big"))
	must(t, err)
	must(t, f.Truncate(wholeLimit+1)) // sparse
	f.Close()
	fd, err := openDirNoLinks(dir)
	must(t, err)
	defer syscall.Close(fd)
	if _, _, err := listCopies(context.Background(), fd, CopyRow{Whole: true}); !errors.Is(err, errTooBig) {
		t.Errorf("a copy: %v", err)
	}
	var odd []string
	files, _, err := listCopiesTo(fd, CopyRow{Whole: true}, &odd)
	if err != nil || len(files) != 1 {
		t.Errorf("a restore: %v %v", files, err)
	}
}

// onAnotherDisk makes the folder dir, and every folder in it, read as
// another filesystem (fsOf), as a mount there would (Plex's Library on
// another disk); the tests can't mount one.
func onAnotherDisk(t *testing.T, dir string) {
	t.Helper()
	inodes := map[uint64]bool{}
	must(t, filepath.WalkDir(dir, func(p string, de os.DirEntry, err error) error {
		if err != nil || !de.IsDir() {
			return err
		}
		var st syscall.Stat_t
		must(t, syscall.Stat(p, &st))
		inodes[uint64(st.Ino)] = true
		return nil
	}))
	real := fsOf
	t.Cleanup(func() { fsOf = real })
	fsOf = func(fd int) (uint64, error) {
		var st syscall.Stat_t
		if err := syscall.Fstat(fd, &st); err != nil {
			return 0, err
		}
		if inodes[uint64(st.Ino)] {
			return uint64(st.Dev) ^ 0xfeed, nil
		}
		return real(fd)
	}
}

// Room is counted on the filesystem each listed file's folder is on: a
// mount inside the settings folder (Plex's Library on another disk) that
// can't hold its files with 5 GiB left over is refused before anything
// stops (rule 4.1), while the settings folder's and the journal's own disk
// has room. Counted by the settings folder alone, it passed, and a full
// nested disk was found only mid-restore (the plan's 1.2 lows, item 15).
func TestRoomIsCountedOnAMountInsideTheSettingsFolder(t *testing.T) {
	e, d, _, appdata, oldID := plexFixture(t)
	lib := filepath.Join(appdata, "plex", "Library")
	onAnotherDisk(t, lib)
	var asked []string
	e.freeSpace = func(path string) (uint64, error) {
		asked = append(asked, path)
		if strings.HasPrefix(path, lib) {
			return copyMargin, nil // its files don't fit with the margin
		}
		return 1 << 40, nil
	}
	s := stateOf(t, e, "plex")
	_, err := e.Update(context.Background(), "plex", s.Running, s.Candidate, Root, nil)
	if !errors.Is(err, errNoRoom) {
		t.Fatalf("got %v (asked %v)", err, asked)
	}
	if ops := updateOps(t, e); len(ops) != 0 {
		t.Errorf("a refusal journaled %d ops", len(ops))
	}
	if c := d.container("plex"); c.id != oldID || !c.running {
		t.Errorf("plex: %+v", c)
	}
}

// The same for a restore (rule 5.1): a mount inside the settings folder
// short of what the restore writes there, with restoreFloor left over, is
// refused before anything is written or set aside, and the op ends
// rollback_failed with the app stopped, rather than meeting ENOSPC halfway
// through the folder.
func TestARestoreCountsRoomOnAMountInsideTheSettingsFolder(t *testing.T) {
	e, d, p, appdata, _ := plexFixture(t)
	dir := filepath.Join(appdata, "plex")
	lib := filepath.Join(dir, "Library")
	onAnotherDisk(t, lib)
	d.onUp = func(svcs []string) {
		if d.containers["plex"].id != iid("e") {
			return
		}
		for _, f := range stackRows["plex"].Files {
			must(t, os.WriteFile(filepath.Join(dir, f), []byte("v2"), 0o644))
		}
	}
	failNew(p, d, "plex")
	e.freeSpace = func(path string) (uint64, error) {
		if d.container("plex").id == iid("e") && strings.HasPrefix(path, lib) {
			return restoreFloor, nil // no room for what it writes back there
		}
		return 1 << 40, nil
	}
	lines := logLines(e)
	s := stateOf(t, e, "plex")
	op, err := e.Update(context.Background(), "plex", s.Running, s.Candidate, Root, nil)
	if err == nil || op.State != "rollback_failed" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	for _, f := range stackRows["plex"].Files {
		if got := read(t, filepath.Join(dir, f)); got != "v2" {
			t.Errorf("%s holds %q: written before the refusal", f, got)
		}
	}
	if len(op.Update.SetAside) != 0 {
		t.Errorf("set aside before the refusal: %v", op.Update.SetAside)
	}
	if !hasLine(*lines, "plex's copies couldn't be restored: "+string(errNoRestoreRoom)) {
		t.Errorf("the op's log: %q", *lines)
	}
	if d.container("plex").running {
		t.Error("plex was left running on files it wasn't restored to")
	}
}

// A folder a copied file is in that's still there, but whose owner, group or
// mode the new version changed, is set back to the recorded ones: the old
// version may not be able to open its databases' folder otherwise, as with
// a file's (the plan's 1.2 lows, item 2). Both a folder a restored file is
// written into (Plex Media Server, its Preferences.xml changed) and one
// whose files are all as copied (the databases' folder).
func TestARestoreSetsBackAFoldersOwnerGroupAndMode(t *testing.T) {
	e, d, p, appdata, _ := plexFixture(t)
	dir := filepath.Join(appdata, "plex")
	pms := filepath.Join(dir, plexDB)
	dbDir := filepath.Join(pms, "Plug-in Support", "Databases")
	for _, f := range []string{pms, dbDir} {
		must(t, os.Chmod(f, 0o750))
	}
	var before syscall.Stat_t
	must(t, syscall.Stat(dbDir, &before))
	root := os.Getuid() == 0
	d.onUp = func(svcs []string) {
		if d.containers["plex"].id != iid("e") {
			return
		}
		must(t, os.WriteFile(filepath.Join(pms, "Preferences.xml"), []byte("v2"), 0o644))
		for _, f := range []string{pms, dbDir} {
			must(t, os.Chmod(f, 0o700))
			if root {
				must(t, os.Chown(f, 4321, 4321))
			}
		}
	}
	failNew(p, d, "plex")
	lines := logLines(e)
	s := stateOf(t, e, "plex")
	op, err := e.Update(context.Background(), "plex", s.Running, s.Candidate, Root, nil)
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	// What the new version had left is in the op's log (the 1.2 lows'
	// review, L5): set back, it's otherwise lost.
	was := fmt.Sprintf("%d:%d 0700", before.Uid, before.Gid)
	if root {
		was = "4321:4321 0700"
	}
	want := fmt.Sprintf("plex's folder Library/Application Support/Plex Media Server/Plug-in Support/Databases back to %d:%d 0750 (the new version had left it %s)", before.Uid, before.Gid, was)
	if !hasLine(*lines, want) {
		t.Errorf("the op's log, without %q: %q", want, *lines)
	}
	if got := read(t, filepath.Join(pms, "Preferences.xml")); got != "v1" {
		t.Errorf("Preferences.xml holds %q", got)
	}
	for _, f := range []string{pms, dbDir} {
		var st syscall.Stat_t
		must(t, syscall.Stat(f, &st))
		if st.Mode&0o7777 != 0o750 || st.Uid != before.Uid || st.Gid != before.Gid {
			t.Errorf("%s: mode %o, owner %d:%d", f, st.Mode&0o7777, st.Uid, st.Gid)
		}
	}
}

// A new version that removed a copied file's folder, and left a file where
// another folder was: the put-back sets that file aside, makes the folders
// again with their recorded modes, and restores every file (PR #47's
// review: it was left rollback_failed for good).
func TestARestoreMakesTheFoldersTheNewVersionRemoved(t *testing.T) {
	e, d, p, appdata, oldID := plexFixture(t)
	dir := filepath.Join(appdata, "plex")
	dbDir := filepath.Join(dir, plexDB, "Plug-in Support", "Databases")
	must(t, os.Chmod(dbDir, 0o750))
	d.onUp = func(svcs []string) {
		if d.containers["plex"].id == oldID {
			return
		}
		must(t, os.RemoveAll(filepath.Join(dir, plexDB, "Plug-in Support")))
		must(t, os.WriteFile(filepath.Join(dir, plexDB, "Plug-in Support"), []byte("not a folder"), 0o644))
	}
	failNew(p, d, "plex")
	s := stateOf(t, e, "plex")
	lines := logLines(e)
	op, err := e.Update(context.Background(), "plex", s.Running, s.Candidate, Root, nil)
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("update: %v (%s)\n%s", err, op.State, strings.Join(*lines, "\n"))
	}
	for _, f := range stackRows["plex"].Files {
		if got := read(t, filepath.Join(dir, f)); got != "v1" {
			t.Errorf("%s holds %q", f, got)
		}
	}
	st, err := os.Stat(dbDir)
	must(t, err)
	if !st.IsDir() || st.Mode().Perm() != 0o750 {
		t.Errorf("the databases' folder: %v", st.Mode())
	}
	if got := read(t, filepath.Join(dir, plexDB, "Plug-in Support"+setAsideMark+op.ID)); got != "not a folder" {
		t.Errorf("what stood in the folder's place, set aside: %q", got)
	}
}

// Containers made from a digest-pinned reference (its compose files since
// unpinned): refused before anything changes, since a put-back couldn't tag
// the old image back onto a digest (PR #47's review).
func TestAContainerMadeFromAPinnedReferenceIsRefused(t *testing.T) {
	e, d, _, _ := updateFixture(t)
	d.mu.Lock()
	c := d.containers["homepage"]
	c.image = "example.com/homepage@" + dg("a")
	d.containers["homepage"] = c
	d.mu.Unlock()
	s := stateOf(t, e, "homepage")
	d.mu.Lock()
	before := len(d.calls)
	d.mu.Unlock()
	op, err := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
	if err == nil || !strings.Contains(err.Error(), "digest-pinned") || op.ID != "" {
		t.Fatalf("update: %v (op %q)", err, op.ID)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, c := range d.calls[before:] {
		if f := strings.Fields(c); len(f) > 1 && (f[1] == "tag" || f[1] == "stop" || f[1] == "compose" && strings.Contains(c, " up ")) {
			t.Errorf("changed something: %s", c)
		}
	}
}

// A container started on its restored files after each of the put-back's
// retags, once more than a put-back allows: the op ends rollback_failed with
// every container stopped, as its words say (PR #47's review: the last one
// was left running the new image on the restored database).
func TestASecondStartDuringAPutBackLeavesItStopped(t *testing.T) {
	e, d, p, appdata, _ := copyFixture(t)
	migrate(t, appdata, d)
	failNew(p, d, "sonarr")
	// The update tags twice (the rollback tag, then the candidate onto the
	// reference); the next two tags are put-back passes' retags, each
	// followed by a start from outside of the stopped new sonarr. Two starts
	// are one more restore than rule 5.1 allows; a third pass would find
	// none, so a looser limit would end rolled_back.
	tags := 0
	d.onTag = func() {
		if tags++; tags < 3 || tags > 4 {
			return
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		if c, ok := d.containers["sonarr"]; ok && c.id == iid("e") && !c.running {
			c.running = true
			d.containers["sonarr"] = c
		}
	}
	s := stateOf(t, e, "sonarr")
	op, _ := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	d.onTag = nil
	got, _, _ := e.OpByID(op.ID)
	if got.State != "rollback_failed" || !strings.Contains(got.Error, "left stopped") && !strings.Contains(strings.Join(got.Left, " "), "left stopped") {
		t.Fatalf("%s: %q %v", got.State, got.Error, got.Left)
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		if c := d.container(svc); c.running {
			t.Errorf("%s is left running %s", svc, c.id)
		}
	}
}

// failNew makes svc's app fail its probe while it runs the new image.
func failNew(p *updProbe, d *updDocker, svc string) {
	p.answer = func(string, string) error {
		if d.container(svc).id == iid("e") {
			return errors.New("answered 500")
		}
		return nil
	}
}

func TestANewVersionStartedBeforeItsCopiesIsLeftStopped(t *testing.T) {
	e, d, _, appdata, _ := copyFixture(t)
	lines := logLines(e)
	d.onStop = func(svcs []string) {
		if len(svcs) == 2 {
			// A stack update makes sonarr4k from the moved tag, mid-update.
			d.seq++
			d.containers["sonarr4k"] = updContainer{image: "example.com/sonarr:latest", id: iid("e"), hash: d.hashes["sonarr4k"],
				running: true, cid: fmt.Sprintf("c-sonarr4k-%d", d.seq)}
			d.onStop = nil
		}
	}
	s := stateOf(t, e, "sonarr")
	op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if err == nil || op.State != "rollback_failed" || !op.Update.NewRan {
		t.Fatalf("update: %v (%s, new_ran %v)", err, op.State, op.Update.NewRan)
	}
	leftForAPerson(t, e, d, op, *lines, map[string]string{"sonarr": "v1 sonarr", "sonarr4k": "v1 sonarr4k"}, appdata)
}

func TestARestoreThatFailsLeavesItStoppedAndRecoverFinishesIt(t *testing.T) {
	e, d, p, appdata, oldID := copyFixture(t)
	migrate(t, appdata, d)
	failNew(p, d, "sonarr")
	noRoom := false
	up := d.onUp
	d.onUp = func(svcs []string) { up(svcs); noRoom = true }
	e.freeSpace = func(path string) (uint64, error) {
		if noRoom && strings.HasPrefix(path, appdata) {
			return 0, nil
		}
		return 100 << 30, nil
	}
	s := stateOf(t, e, "sonarr")
	op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if err == nil || op.State != "rollback_failed" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		if d.container(svc).running {
			t.Errorf("%s runs on half-restored files", svc)
		}
	}
	if err := e.ready(); err == nil {
		t.Error("no new op starts while it's rollback_failed")
	}
	noRoom = false
	if errs := e.Recover(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	got, _, _ := e.OpByID(op.ID)
	if got.State != "rolled_back" {
		t.Fatalf("recover ends it %s", got.State)
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		if c := d.container(svc); c.id != oldID || !c.running {
			t.Errorf("%s runs %s", svc, c.id)
		}
		if got := read(t, filepath.Join(appdata, svc, "sonarr.db")); got != "v1 "+svc {
			t.Errorf("%s holds %q", svc, got)
		}
	}
}

func TestWhatTheOldVersionWroteSinceItCameBackIsKept(t *testing.T) {
	for _, again := range []bool{false, true} {
		t.Run(fmt.Sprintf("restore-again %v", again), func(t *testing.T) {
			e, d, p, appdata, oldID := copyFixture(t)
			migrate(t, appdata, d)
			late := false // the old version answers late, once the update has begun
			up := d.onUp
			d.onUp = func(svcs []string) { up(svcs); late = true }
			p.answer = func(string, string) error {
				if d.container("sonarr").id == iid("e") || late {
					return errors.New("answered 503")
				}
				return nil
			}
			s := stateOf(t, e, "sonarr")
			op, _ := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
			if got, _, _ := e.OpByID(op.ID); got.State != "rollback_failed" {
				t.Fatalf("the put-back's probe failed: %s", got.State)
			}
			// The old version, back and running, writes to its database.
			db := filepath.Join(appdata, "sonarr", "sonarr.db")
			must(t, os.WriteFile(db, []byte("the old version wrote"), 0o640))
			d.onUp, late = nil, false
			var errs []error
			if again {
				errs = e.RecoverRestoreAgain(context.Background(), op.ID)
			} else {
				errs = e.Recover(context.Background())
			}
			if len(errs) != 0 {
				t.Fatalf("recover: %v", errs)
			}
			got, _, _ := e.OpByID(op.ID)
			want := "the old version wrote"
			if again {
				want = "v1 sonarr"
			}
			if got.State != "rolled_back" || read(t, db) != want {
				t.Errorf("%s, holding %q", got.State, read(t, db))
			}
			if c := d.container("sonarr"); c.id != oldID || !c.running {
				t.Errorf("sonarr runs %s", c.id)
			}
		})
	}
}

func TestAContainerStartedBetweenTheRestoreAndTheRecreateIsRestoredAgain(t *testing.T) {
	e, d, p, appdata, oldID := copyFixture(t)
	lines := logLines(e)
	migrate(t, appdata, d)
	failNew(p, d, "sonarr")
	db := filepath.Join(appdata, "sonarr", "sonarr.db")
	d.onTag = func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		c := d.containers["sonarr"]
		if c.id == iid("e") && !c.running && read(t, db) == "v1 sonarr" {
			// Lumi's ops.restart starts the new version on the restored files.
			c.running, c.finished = true, "restarted"
			d.containers["sonarr"] = c
			must(t, os.WriteFile(db, []byte("v3 ran on the restored files"), 0o640))
			d.onTag = nil
		}
	}
	s := stateOf(t, e, "sonarr")
	op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	if !hasLine(*lines, "restoring it again") || read(t, db) != "v1 sonarr" {
		t.Errorf("restored again? %q", read(t, db))
	}
	if c := d.container("sonarr"); c.id != oldID || !c.running {
		t.Errorf("sonarr runs %s", c.id)
	}
	// Both runs' files are set aside, the second never over the first: a
	// set-aside never replaces another (renameAside, RENAME_NOREPLACE).
	ents, err := os.ReadDir(filepath.Dir(db))
	must(t, err)
	kept := map[string]bool{}
	for _, de := range ents {
		if strings.HasPrefix(de.Name(), "sonarr.db.aurora-store-") {
			kept[read(t, filepath.Join(filepath.Dir(db), de.Name()))] = true
		}
	}
	if !kept["v2 sonarr"] || !kept["v3 ran on the restored files"] {
		t.Errorf("set aside: %v", kept)
	}
}

// A stop that arrives once the last file is copied (here, during the room
// check after the copies) never recreates from the new image: the old
// containers are started again, and recover finishes the put-back.
func TestAStopAfterTheCopiesNeverRecreates(t *testing.T) {
	e, d, _, _, oldID := copyFixture(t)
	stop := make(chan struct{})
	e.Stopping = stop
	copied, once := false, sync.Once{}
	e.crash = func(step string) bool {
		copied = copied || strings.HasPrefix(step, "copied ")
		return false
	}
	free := e.freeSpace
	e.freeSpace = func(path string) (uint64, error) {
		if copied {
			once.Do(func() { close(stop) })
		}
		if free != nil {
			return free(path)
		}
		return 1 << 40, nil
	}
	s := stateOf(t, e, "sonarr")
	op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if err == nil {
		t.Fatal("the update didn't answer")
	}
	if !copied {
		t.Fatal("nothing was copied: this test no longer covers the case")
	}
	if d.callIndex([]string{"up -d --no-deps"}, "--dry-run") >= 0 {
		t.Error("compose recreated it after the stop")
	}
	e.Stopping, e.crash = nil, nil
	if errs := e.Recover(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	if got, _, _ := e.OpByID(op.ID); got.State != "rolled_back" {
		t.Errorf("recover ends it %s", got.State)
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		if c := d.container(svc); c.id != oldID || !c.running {
			t.Errorf("%s runs %s", svc, c.id)
		}
	}
}

// An engine killed after the list read current and before the op was saved
// done is put back at its next start: the list then shows the candidate
// again, so the entry is an update that can be applied (PR #47's review).
func TestAPutBackAfterTheListReadCurrentShowsTheCandidateAgain(t *testing.T) {
	e, _, _, oldID := updateFixture(t)
	s := stateOf(t, e, "homepage")
	op, err := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if now := stateOf(t, e, "homepage"); now.State != StateCurrent || now.Candidate != "" {
		t.Fatalf("after the update: %+v", now)
	}
	op.Update.Running = oldID // as the put-back has it
	must(t, e.setEntryAfter(&op, StateUpdate))
	after := stateOf(t, e, "homepage")
	if after.State != StateUpdate || after.Candidate != s.Candidate || after.Digest != s.Digest || after.Running != oldID {
		t.Errorf("after the put-back: %+v (before the update: %+v)", after, s)
	}
}

func TestComposeFailingAfterARemovalIsFinishedByRecoverWithoutRestoringAgain(t *testing.T) {
	e, d, p, appdata, oldID := copyFixture(t)
	migrate(t, appdata, d)
	failNew(p, d, "sonarr")
	up := d.onUp
	d.onUp = func(svcs []string) { up(svcs); d.failUp = true }
	s := stateOf(t, e, "sonarr")
	op, _ := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	got, _, _ := e.OpByID(op.ID)
	if got.State != "rollback_failed" {
		t.Fatalf("%s", got.State)
	}
	if _, ok := d.containers["sonarr"]; ok {
		t.Fatal("the stopped new container was removed before compose")
	}
	asideBefore := len(got.Update.SetAside)
	d.mu.Lock()
	d.failUp = false
	d.mu.Unlock()
	writeSince(t, appdata)
	if errs := e.Recover(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	got, _, _ = e.OpByID(op.ID)
	if got.State != "rolled_back" || len(got.Update.SetAside) != asideBefore {
		t.Errorf("%s; set aside %d then %d", got.State, asideBefore, len(got.Update.SetAside))
	}
	sinceKept(t, appdata)
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		if c := d.container(svc); c.id != oldID || !c.running {
			t.Errorf("%s runs %s", svc, c.id)
		}
	}
}

// writtenSince is what the old version writes to a copied file after the
// put-back's first restore (config.xml, which the fake never touches
// itself): a second restore would put the copy back over it and set it
// aside, so sinceKept proves there was none.
const writtenSince = "<Config written since the restore/>"

func writeSince(t *testing.T, appdata string) {
	t.Helper()
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		must(t, os.WriteFile(filepath.Join(appdata, svc, "config.xml"), []byte(writtenSince), 0o640))
	}
}

func sinceKept(t *testing.T, appdata string) {
	t.Helper()
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		if got := read(t, filepath.Join(appdata, svc, "config.xml")); got != writtenSince {
			t.Errorf("%s's config.xml holds %q: it was restored again", svc, got)
		}
	}
}

// A crash between the put-back's removal of a stopped new container and
// compose: recover makes it from the old image, restoring nothing again.
func TestACrashBetweenARemovalAndComposeIsFinishedByRecover(t *testing.T) {
	e, d, p, appdata, oldID := copyFixture(t)
	migrate(t, appdata, d)
	failNew(p, d, "sonarr")
	e.crash = func(step string) bool { return step == "put back: compose" }
	s := stateOf(t, e, "sonarr")
	op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if !errors.Is(err, errCrash) {
		t.Fatalf("update: %v", err)
	}
	e.crash = nil
	got, _, _ := e.OpByID(op.ID)
	if got.State != "running" {
		t.Fatalf("the crash leaves it %s", got.State)
	}
	if _, ok := d.containers["sonarr"]; ok {
		t.Fatal("the stopped new container was removed before compose")
	}
	asideBefore := len(got.Update.SetAside)
	writeSince(t, appdata)
	if errs := e.Recover(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	got, _, _ = e.OpByID(op.ID)
	if got.State != "rolled_back" || len(got.Update.SetAside) != asideBefore {
		t.Errorf("%s; set aside %d then %d", got.State, asideBefore, len(got.Update.SetAside))
	}
	sinceKept(t, appdata)
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		if c := d.container(svc); c.id != oldID || !c.running {
			t.Errorf("%s runs %s", svc, c.id)
		}
		if got := read(t, filepath.Join(appdata, svc, "sonarr.db")); got != "v1 "+svc {
			t.Errorf("%s holds %q", svc, got)
		}
	}
}

func TestAPutBacksGuardRefusalLeavesItAndEndsRollbackFailed(t *testing.T) {
	e, d, p, _ := updateFixture(t)
	failNew(p, d, "homepage")
	d.onUp = func([]string) { d.dryExtra = " Network mediastack_default Creating \n" }
	s := stateOf(t, e, "homepage")
	op, _ := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
	got, _, _ := e.OpByID(op.ID)
	if got.State != "rollback_failed" {
		t.Fatalf("%s", got.State)
	}
	if d.container("homepage").id != iid("e") {
		t.Error("compose ran after its dry run refused")
	}
}

// plexFixture is Plex on VERSION latest, with its databases under APPDATA and
// an update to iid("e"); /identity reports 1.40.0.
func plexFixture(t *testing.T) (e *Engine, d *updDocker, p *updProbe, appdata, oldID string) {
	t.Helper()
	e, d, reg := updFixture(t)
	appdata = t.TempDir()
	env := "APPDATA=" + appdata + "\nDATA_ROOT=/data\nDOMAIN=example.com\nPUID=1000\nPGID=1000\nSTACK_TZ=America/Indiana/Indianapolis\n"
	must(t, os.WriteFile(filepath.Join(e.StackDir, ".env"), []byte(env), 0o644))
	p = &updProbe{version: "1.40.0"}
	e.Probe = p
	e.Poll, e.HealthTimeout, e.RunningFor = time.Millisecond, 100*time.Millisecond, 10*time.Millisecond
	dir := filepath.Join(appdata, "plex")
	for _, f := range stackRows["plex"].Files {
		must(t, os.MkdirAll(filepath.Join(dir, filepath.Dir(f)), 0o755))
		must(t, os.WriteFile(filepath.Join(dir, f), []byte("v1"), 0o644))
	}
	d.ports = map[string]string{"plex": `{"32400/tcp":[{"HostIp":"127.0.0.1","HostPort":"32400"}]}`}
	d.mounts = map[string]string{"plex": `[{"Type":"bind","Source":"` + dir + `","Destination":"/config"}]`}
	d.versions = map[string]string{"plex": "latest"}
	c := d.containers["plex"]
	c.version = "latest"
	d.containers["plex"] = c
	ref := "example.com/plex:latest"
	oldID = d.images[ref]
	reg.digests[ref] = dg("b")
	d.pulls["example.com/plex@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	return e, d, p, appdata, oldID
}

// The list says when Plex's VERSION isn't docker: latest (it updates itself
// at every start) or a pinned version (the plan's Plex paragraph; PR #42's
// review 7 left reading it to this step).
func TestTheListSaysPlexsVersion(t *testing.T) {
	e, d, _, _, _ := plexFixture(t)
	if s := stateOf(t, e, "plex"); s.Version != "latest" {
		t.Errorf("on latest: %q", s.Version)
	}
	for _, c := range []struct{ version, want string }{{"docker", ""}, {"1.40.0", "1.40.0"}} {
		d.mu.Lock()
		p := d.containers["plex"]
		p.version = c.version
		d.containers["plex"] = p
		d.versions["plex"] = c.version
		d.mu.Unlock()
		must(t, e.NightlyCheck(context.Background()))
		if s := stateOf(t, e, "plex"); s.Version != c.want {
			t.Errorf("on %s: %q", c.version, s.Version)
		}
	}
	if s := stateOf(t, e, "emby"); s.Version != "" {
		t.Errorf("emby, which doesn't update itself: %q", s.Version)
	}
	// Of any container's environment the check reads Plex's VERSION alone,
	// picked out by Docker's own template (rule 9).
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, c := range d.calls {
		if strings.Contains(c, ".Config.Env") && (!strings.Contains(c, `"VERSION="`) || !strings.HasSuffix(c, " plex")) {
			t.Errorf("an environment read: %s", c)
		}
	}
}

func TestPlexOnLatestIsRestoredAgainAndMadeWithAVersionPinnedForRecover(t *testing.T) {
	e, d, p, appdata, oldID := plexFixture(t)
	lines := logLines(e)
	db := filepath.Join(appdata, "plex", stackRows["plex"].Files[0])
	// Each start on VERSION latest downloads the version that fails, which
	// writes its migration; a pinned version doesn't.
	failed := false // Plex answered before the update; from its first start on, latest is the failing version
	d.onUp = func(svcs []string) {
		if d.containers["plex"].version == "latest" {
			failed = true
			must(t, os.WriteFile(db, []byte("migrated by the failed version"), 0o644))
		}
	}
	p.answer = func(string, string) error {
		if failed && d.container("plex").version == "latest" {
			return errors.New("answered 500")
		}
		return nil
	}
	s := stateOf(t, e, "plex")
	op, _ := e.Update(context.Background(), "plex", s.Running, s.Candidate, Root, nil)
	got, _, _ := e.OpByID(op.ID)
	if got.State != "rollback_failed" || got.Update.SelfVersion != "1.40.0" {
		t.Fatalf("%s, recorded %q", got.State, got.Update.SelfVersion)
	}
	if !hasLine(*lines, "before the update it ran version 1.40.0") {
		t.Errorf("the op's log doesn't say the version to pin: %q", *lines)
	}
	// The runbook's fix: VERSION pinned to the recorded version, then recover.
	d.mu.Lock()
	d.versions["plex"], d.hashes["plex"] = "1.40.0", hh("d")
	d.mu.Unlock()
	if errs := e.Recover(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	got, _, _ = e.OpByID(op.ID)
	c := d.container("plex")
	if got.State != "rolled_back" || c.id != oldID || c.version != "1.40.0" || !c.running {
		t.Errorf("%s; plex runs %s on VERSION %s", got.State, c.id, c.version)
	}
	if read(t, db) != "v1" {
		t.Errorf("its database holds %q", read(t, db))
	}
}

// The engine's own start leaves an update that already ended rollback_failed
// as it is (PR #47's review): its pass would stop Plex, brought up by hand
// and used since, and restore its week-old copies over what it wrote. An
// update the engine went down during is put back as before, and aurora-store
// recover still runs the rollback_failed one.
func TestTheEnginesStartLeavesARollbackFailedUpdateAsItIs(t *testing.T) {
	e, d, p, appdata, oldID := plexFixture(t)
	db := filepath.Join(appdata, "plex", stackRows["plex"].Files[0])
	// From the update's own recreate on, Plex doesn't answer: the new
	// version, then the old one on latest, which downloads it again.
	failing := false
	d.onUp = func([]string) { failing = true }
	p.answer = func(string, string) error {
		if failing {
			return errors.New("answered 500")
		}
		return nil
	}
	s := stateOf(t, e, "plex")
	op, err := e.Update(context.Background(), "plex", s.Running, s.Candidate, Root, nil)
	if got, _, _ := e.OpByID(op.ID); got.State != "rollback_failed" {
		t.Fatalf("%v (%s)", err, got.State)
	}
	// Someone brings Plex up by hand; it's used for days.
	p.answer, d.onUp = nil, nil
	d.mu.Lock()
	c := d.containers["plex"]
	c.running = true
	d.containers["plex"] = c
	before := len(d.calls)
	d.mu.Unlock()
	must(t, os.WriteFile(db, []byte("watched since"), 0o644))
	errs := e.RecoverAtStart(context.Background())
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "aurora-store recover") {
		t.Fatalf("recover at start: %v", errs)
	}
	d.mu.Lock()
	for _, call := range d.calls[before:] {
		if !strings.HasPrefix(call, "docker inspect") && !strings.HasPrefix(call, "docker image inspect") {
			t.Errorf("the start ran %s", call)
		}
	}
	d.mu.Unlock()
	if got, _, _ := e.OpByID(op.ID); got.State != "rollback_failed" || read(t, db) != "watched since" || !d.container("plex").running {
		t.Errorf("%s; its database holds %q", got.State, read(t, db))
	}
	// A person's recover runs it.
	if errs := e.RecoverNow(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	if got, _, _ := e.OpByID(op.ID); got.State != "rolled_back" || d.container("plex").id != oldID {
		t.Errorf("after a person's recover: %s, plex on %s", got.State, d.container("plex").id)
	}

	// An update the engine went down during: put back at start.
	e2, _, _, _ := updateFixture(t)
	e2.crash = func(step string) bool { return step == "phase "+phaseProbing }
	s2 := stateOf(t, e2, "homepage")
	op2, err := e2.Update(context.Background(), "homepage", s2.Running, s2.Candidate, Root, nil)
	if !errors.Is(err, errCrash) {
		t.Fatalf("update: %v", err)
	}
	e2.crash = nil
	if errs := e2.RecoverAtStart(context.Background()); len(errs) != 0 {
		t.Fatalf("recover at start: %v", errs)
	}
	if got, _, _ := e2.OpByID(op2.ID); got.State != "rolled_back" {
		t.Errorf("an interrupted update: %s", got.State)
	}
}

// Rule 5.3 for a container that updates itself and that this pass restored
// (Plex on VERSION latest, with no VERSION pinned before the recover, so its
// settings are as they were): never started, since its start could download
// the failed version onto the restored files, but removed and made afresh by
// compose (which, left the container, would only start it: its image and
// settings are up to date); and after a dry-run guard refusal, left stopped
// (PR #47's review: each branch could go with every test green).
func TestAPlexRestoredAgainIsMadeAfreshNeverStarted(t *testing.T) {
	setup := func(t *testing.T) (*Engine, *updDocker, Op, string, int) {
		e, d, p, _, _ := plexFixture(t)
		failing := false
		d.onUp = func([]string) { failing = true }
		p.answer = func(string, string) error {
			if failing {
				return errors.New("answered 500")
			}
			return nil
		}
		s := stateOf(t, e, "plex")
		op, err := e.Update(context.Background(), "plex", s.Running, s.Candidate, Root, nil)
		if got, _, _ := e.OpByID(op.ID); got.State != "rollback_failed" || d.container("plex").id != s.Running {
			t.Fatalf("%v (%s)", err, got.State)
		}
		p.answer, d.onUp = nil, nil // Plex's own fix is out
		d.mu.Lock()
		defer d.mu.Unlock()
		return e, d, op, d.containers["plex"].cid, len(d.calls)
	}
	t.Run("made afresh", func(t *testing.T) {
		e, d, op, was, before := setup(t)
		if errs := e.RecoverNow(context.Background()); len(errs) != 0 {
			t.Fatalf("recover: %v", errs)
		}
		got, _, _ := e.OpByID(op.ID)
		c := d.container("plex")
		if got.State != "rolled_back" || c.id != op.Update.Running || !c.running || c.cid == was {
			t.Errorf("%s; plex %+v (it was %s)", got.State, c, was)
		}
		rm, up := d.callIndexFrom(before, "docker rm plex"), d.callIndexFrom(before, "up -d --no-deps plex --pull=never")
		if rm < 0 || up < rm || d.callIndexFrom(before, "docker start plex") >= 0 {
			t.Errorf("removed at %d, made at %d; started at %d", rm, up, d.callIndexFrom(before, "docker start plex"))
		}
	})
	t.Run("left stopped after a guard refusal", func(t *testing.T) {
		e, d, op, _, before := setup(t)
		d.mu.Lock()
		d.dryExtra = " Network mediastack_default Creating \n"
		d.mu.Unlock()
		e.RecoverNow(context.Background())
		got, _, _ := e.OpByID(op.ID)
		if got.State != "rollback_failed" || d.container("plex").running || d.callIndexFrom(before, "docker start plex") >= 0 {
			t.Errorf("%s; plex running %v", got.State, d.container("plex").running)
		}
	})
}

func TestATagMovedBeforeThePutBacksComposeIsTreatedAsRanAndRestoredAgain(t *testing.T) {
	e, d, p, appdata, oldID := copyFixture(t)
	lines := logLines(e)
	migrate(t, appdata, d)
	failNew(p, d, "sonarr")
	ref := "example.com/sonarr:latest"
	d.preUp = func([]string) {
		if d.images[ref] == oldID && d.containers["sonarr"].id != oldID {
			d.images[ref] = iid("e") // a stack update's pull moves the tag back
			d.preUp = nil
		}
	}
	s := stateOf(t, e, "sonarr")
	op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	if !hasLine(*lines, "restoring it again") {
		t.Error("the containers made from the moved tag count as ones that ran")
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		if c := d.container(svc); c.id != oldID || !c.running {
			t.Errorf("%s runs %s", svc, c.id)
		}
		if got := read(t, filepath.Join(appdata, svc, "sonarr.db")); got != "v1 "+svc {
			t.Errorf("%s holds %q", svc, got)
		}
	}
}

func TestAPairWithOneOldContainerUpAndOneMissingMakesOnlyTheMissingOne(t *testing.T) {
	e, d, _, appdata, oldID := copyFixture(t)
	migrate(t, appdata, d)
	e.crash = func(step string) bool { return step == "phase "+phaseProbing }
	s := stateOf(t, e, "sonarr")
	op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if !errors.Is(err, errCrash) {
		t.Fatalf("update: %v", err)
	}
	e.crash = nil
	d.mu.Lock()
	d.seq++
	d.containers["sonarr"] = updContainer{image: "example.com/sonarr:latest", id: oldID, hash: d.hashes["sonarr"], running: true, cid: "c-sonarr-old"}
	delete(d.containers, "sonarr4k")
	n := len(d.calls)
	d.mu.Unlock()
	if errs := e.Recover(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	got, _, _ := e.OpByID(op.ID)
	if got.State != "rolled_back" {
		t.Fatalf("%s", got.State)
	}
	d.mu.Lock()
	var ups []string
	for _, c := range d.calls[n:] {
		if strings.Contains(c, " up -d --no-deps ") {
			ups = append(ups, c[strings.Index(c, " up -d"):])
		}
	}
	d.mu.Unlock()
	if strings.Join(ups, "|") != " up -d --no-deps --dry-run sonarr4k --pull=never| up -d --no-deps sonarr4k --pull=never" {
		t.Errorf("compose ran %v", ups)
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		if c := d.container(svc); c.id != oldID || !c.running {
			t.Errorf("%s runs %s", svc, c.id)
		}
	}
}

// speedtestFixture is updateFixture for Speedtest Tracker, a Store app whose
// catalog entry has FirstLogin.Made: installed, its settings folder holding
// its database, with an update to iid("e").
func speedtestFixture(t *testing.T) (e *Engine, d *updDocker, p *updProbe, dir string) {
	t.Helper()
	e, d, reg := updFixture(t)
	appdata := t.TempDir()
	env := "APPDATA=" + appdata + "\nDATA_ROOT=/data\nDOMAIN=example.com\nPUID=1000\nPGID=1000\nSTACK_TZ=America/Indiana/Indianapolis\n"
	must(t, os.WriteFile(filepath.Join(e.StackDir, ".env"), []byte(env), 0o644))
	const app = "speedtest-tracker"
	must(t, os.MkdirAll(e.appDir(app), 0o755))
	must(t, os.WriteFile(e.recordPath(app), []byte(`{"app":"speedtest-tracker"}`), 0o600))
	dir = filepath.Join(appdata, app)
	must(t, os.MkdirAll(dir, 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "database.sqlite"), []byte("v1"), 0o640))
	p = &updProbe{}
	e.Probe = p
	e.Poll, e.HealthTimeout, e.RunningFor = time.Millisecond, 100*time.Millisecond, 10*time.Millisecond
	ref := "example.com/speedtest-tracker:latest"
	id := fmt.Sprintf("sha256:%064x", 0x2000)
	d.images[ref] = id
	d.digests[id] = []string{"example.com/speedtest-tracker@" + dg("a")}
	d.containers[app] = updContainer{image: ref, id: id, hash: hh("c"), running: true}
	d.compose[app], d.hashes[app] = ref, hh("c")
	d.ports = map[string]string{app: `{"80/tcp":[{"HostIp":"127.0.0.1","HostPort":"8765"}]}`}
	d.mounts = map[string]string{app: `[{"Type":"bind","Source":"` + dir + `","Destination":"/config"}]`}
	d.pending = map[string]bool{}
	reg.digests[ref] = dg("b")
	d.pulls["example.com/speedtest-tracker@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, app); s.State != StateUpdate || s.Candidate != iid("e") {
		t.Fatalf("%s: %+v", app, s)
	}
	return e, d, p, dir
}

// Rule 8: a Store app with FirstLogin.Made answers only when its database is
// there and its own check passes, after the new version answers its health
// path (LinuxServer's start answers it even after a failed migration).
func TestAStoreAppsUpdateAsksTheAppsOwnCheck(t *testing.T) {
	update := func(t *testing.T, e *Engine) Op {
		t.Helper()
		s := stateOf(t, e, "speedtest-tracker")
		op, _ := e.Update(context.Background(), "speedtest-tracker", s.Running, s.Candidate, Root, nil)
		return op
	}
	exec := func(d *updDocker) []int {
		d.mu.Lock()
		defer d.mu.Unlock()
		var at []int
		for i, c := range d.calls {
			if strings.HasPrefix(c, "docker exec speedtest-tracker ") && strings.Contains(c, "migrate:status --pending=1") {
				at = append(at, i)
			}
		}
		return at
	}
	t.Run("passes", func(t *testing.T) {
		e, d, _, _ := speedtestFixture(t)
		op := update(t, e)
		if op.State != "done" {
			t.Fatalf("update: %s %s", op.State, op.Error)
		}
		up := d.callIndex([]string{"up -d --no-deps speedtest-tracker"}, "--dry-run")
		if at := exec(d); len(at) != 1 || at[0] < up {
			t.Errorf("the app's check ran at %v, the recreate at %d", at, up)
		}
	})
	t.Run("a migration still to run", func(t *testing.T) {
		e, d, _, dir := speedtestFixture(t)
		d.pending[iid("e")] = true
		d.onUp = func(svcs []string) {
			if d.containers["speedtest-tracker"].id == iid("e") {
				if err := os.WriteFile(filepath.Join(dir, "database.sqlite"), []byte("v2 half"), 0o640); err != nil {
					t.Error(err)
				}
			}
		}
		op := update(t, e)
		if op.State != "rolled_back" || !strings.Contains(op.Error, "Pending") {
			t.Fatalf("update: %s %q", op.State, op.Error)
		}
		if got := read(t, filepath.Join(dir, "database.sqlite")); got != "v1" {
			t.Errorf("the database holds %q, not the copy", got)
		}
		if c := d.container("speedtest-tracker"); c.id == iid("e") {
			t.Errorf("the new version still runs")
		}
		if s := stateOf(t, e, "speedtest-tracker"); s.State != StateFailed {
			t.Errorf("not marked failed last time: %+v", s)
		}
		// Once for the new version, once for the old one it put back.
		if at := exec(d); len(at) != 2 {
			t.Errorf("the app's check ran %d times", len(at))
		}
	})
	t.Run("no database", func(t *testing.T) {
		e, d, _, dir := speedtestFixture(t)
		d.onUp = func(svcs []string) {
			if d.containers["speedtest-tracker"].id == iid("e") {
				if err := os.Truncate(filepath.Join(dir, "database.sqlite"), 0); err != nil {
					t.Error(err)
				}
			}
		}
		op := update(t, e)
		if op.State != "rolled_back" || !strings.Contains(op.Error, "database") {
			t.Fatalf("update: %s %q", op.State, op.Error)
		}
		if got := read(t, filepath.Join(dir, "database.sqlite")); got != "v1" {
			t.Errorf("the database holds %q, not the copy", got)
		}
		if at := exec(d); len(at) != 1 {
			t.Errorf("the app's check ran %d times (only for the old version put back)", len(at))
		}
	})
}

// A crash before the recreate leaves the old containers (stopped, copied).
// A setting changed in one's compose files before recover (Plex's VERSION
// pinned, say): the put-back makes that one again with it, behind the
// dry-run guard, and starts the other as it is.
func TestASettingChangedWhileTheOldContainerIsThereIsMadeWithItByRecover(t *testing.T) {
	e, d, _, _, oldID := copyFixture(t)
	lines := logLines(e)
	e.crash = func(step string) bool { return step == "phase "+phaseRecreating }
	s := stateOf(t, e, "sonarr")
	op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if !errors.Is(err, errCrash) {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		if c := d.container(svc); c.id != oldID || c.running {
			t.Fatalf("%s before recover: %+v", svc, c)
		}
	}
	e.crash = nil
	d.mu.Lock()
	d.hashes["sonarr"] = hh("d")
	before := len(d.calls)
	d.mu.Unlock()
	if errs := e.Recover(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	got, _, _ := e.OpByID(op.ID)
	if got.State != "rolled_back" {
		t.Fatalf("the op ends %s", got.State)
	}
	c := d.container("sonarr")
	if c.id != oldID || !c.running || c.hash != hh("d") || c.cid == "" {
		t.Errorf("sonarr wasn't made again with its changed settings: %+v", c)
	}
	if c := d.container("sonarr4k"); c.id != oldID || !c.running || c.cid != "" {
		t.Errorf("sonarr4k should be started as it was: %+v", c)
	}
	if !hasLine(*lines, "sonarr's compose settings changed since its container was made") {
		t.Errorf("the op's log: %q", *lines)
	}
	d.mu.Lock()
	calls := d.calls[before:]
	d.mu.Unlock()
	var ups []string
	for _, call := range calls {
		if strings.Contains(call, " up -d --no-deps ") {
			ups = append(ups, call[strings.Index(call, " up -d --no-deps "):])
		}
	}
	if len(ups) != 2 || ups[0] != " up -d --no-deps --dry-run sonarr --pull=never" || ups[1] != " up -d --no-deps sonarr --pull=never" {
		t.Errorf("compose ran %q; want a dry run and an up of sonarr alone", ups)
	}
	if after := stateOf(t, e, "sonarr"); after.State != StateUpdate || after.Failed != "" {
		t.Errorf("a crash isn't the image's fault: %+v", after)
	}
}

// A recreate cut short (compose 5.8.1 makes the new container under a
// temporary name first) leaves <12 hex>_<service>: the put-back removes one
// of this entry's project that never started, leaves another project's, and
// stops at one that has started.
func TestAPutBackRemovesTheContainerACutShortRecreateLeft(t *testing.T) {
	crashed := func(t *testing.T) (*Engine, *updDocker, Op, string) {
		e, d, _, _, _ := copyFixture(t)
		e.crash = func(step string) bool { return step == "phase "+phaseRecreating }
		s := stateOf(t, e, "sonarr")
		op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
		if !errors.Is(err, errCrash) {
			t.Fatalf("update: %v", err)
		}
		e.crash = nil
		return e, d, op, e.StackDir
	}
	const temp = "0123456789ab_sonarr"
	t.Run("never started", func(t *testing.T) {
		e, d, op, dir := crashed(t)
		lines := logLines(e)
		d.temps = map[string]tempContainer{temp: {service: "sonarr", dir: dir}, "0123456789ab_sonarr4kx": {service: "sonarr4kx", dir: dir}}
		if errs := e.Recover(context.Background()); len(errs) != 0 {
			t.Fatalf("recover: %v", errs)
		}
		if got, _, _ := e.OpByID(op.ID); got.State != "rolled_back" {
			t.Fatalf("%s", got.State)
		}
		if _, ok := d.temps[temp]; ok {
			t.Error("it wasn't removed")
		}
		if _, ok := d.temps["0123456789ab_sonarr4kx"]; !ok {
			t.Error("another service's was removed")
		}
		if d.callIndex([]string{"docker rm c-" + temp}, "-f") < 0 || d.callIndex([]string{"rm", "-v", "c-" + temp}, "") >= 0 {
			t.Error("it wasn't removed plainly (never forced, never its volumes)")
		}
		if !hasLine(*lines, "removed "+temp+", which compose made for sonarr and never started") {
			t.Errorf("the op's log: %q", *lines)
		}
	})
	t.Run("another project's", func(t *testing.T) {
		e, d, op, _ := crashed(t)
		d.temps = map[string]tempContainer{temp: {service: "sonarr", dir: "/elsewhere"}}
		if errs := e.Recover(context.Background()); len(errs) != 0 {
			t.Fatalf("recover: %v", errs)
		}
		if got, _, _ := e.OpByID(op.ID); got.State != "rolled_back" {
			t.Fatalf("%s", got.State)
		}
		if _, ok := d.temps[temp]; !ok {
			t.Error("another project's container was removed")
		}
	})
	t.Run("holding an anonymous volume, its old container gone", func(t *testing.T) {
		e, d, op, dir := crashed(t)
		d.temps = map[string]tempContainer{temp: {service: "sonarr", dir: dir}}
		d.mu.Lock()
		delete(d.containers, "sonarr")
		d.mounts[temp] = `[{"Type":"volume","Name":"` + strings.Repeat("cd", 32) + `","Destination":"/cache"}]`
		d.mu.Unlock()
		errs := e.Recover(context.Background())
		got, _, _ := e.OpByID(op.ID)
		if got.State != "rollback_failed" || len(errs) != 1 || !strings.Contains(errs[0].Error(), "anonymous volume") ||
			!strings.Contains(errs[0].Error(), "(rename it sonarr, then aurora-store recover)") {
			t.Fatalf("%s: %v", got.State, errs)
		}
		if _, ok := d.temps[temp]; !ok {
			t.Error("the only holder of an anonymous volume was removed")
		}
	})
	t.Run("started", func(t *testing.T) {
		e, d, op, dir := crashed(t)
		d.temps = map[string]tempContainer{temp: {service: "sonarr", dir: dir, started: true}}
		errs := e.Recover(context.Background())
		got, _, _ := e.OpByID(op.ID)
		if got.State != "rollback_failed" || len(errs) != 1 || !strings.Contains(errs[0].Error(), temp) ||
			!strings.Contains(errs[0].Error(), "it has run, so it's left for you (docker rm it once you know what it ran on, then aurora-store recover)") {
			t.Fatalf("%s: %v", got.State, errs)
		}
		if _, ok := d.temps[temp]; !ok {
			t.Error("a container that has run was removed")
		}
	})
}

// A crash between two files of the copy (the engine killed mid-copy): the
// copies aren't complete, so recover restores nothing and starts the old
// containers as they are.
func TestACrashMidCopyIsPutBackWithoutARestore(t *testing.T) {
	e, d, _, appdata, oldID := copyFixture(t)
	n := 0
	e.crash = func(step string) bool {
		if strings.HasPrefix(step, "copied sonarr4k/") {
			n++
		}
		return n == 1
	}
	s := stateOf(t, e, "sonarr")
	op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if !errors.Is(err, errCrash) || op.Update.CopiesComplete {
		t.Fatalf("update: %v, complete %v", err, op.Update.CopiesComplete)
	}
	e.crash = nil
	if errs := e.Recover(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	got, _, _ := e.OpByID(op.ID)
	if got.State != "rolled_back" || got.Update.Restored != nil {
		t.Fatalf("%s, restored %v", got.State, got.Update.Restored)
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		if c := d.container(svc); c.id != oldID || !c.running || c.cid != "" {
			t.Errorf("%s: %+v (its old container, started)", svc, c)
		}
		if got := read(t, filepath.Join(appdata, svc, "sonarr.db")); got != "v1 "+svc {
			t.Errorf("%s holds %q", svc, got)
		}
	}
}

// A container seen running, then stopped, then started again (docker start
// leaves RestartCount as it was) has run only since it was started again.
func TestRanForCountsFromTheLastStart(t *testing.T) {
	e, d, _, _ := updateFixture(t)
	now := time.Unix(0, 0)
	e.Now = func() time.Time { return now }
	e.RunningFor = 10 * time.Second
	e.ranSince = map[string]time.Time{}
	ctx := context.Background()
	if err := e.ranFor(ctx, "homepage"); err == nil {
		t.Fatal("it ran long enough at once")
	}
	now = now.Add(20 * time.Second)
	set := func(running bool) {
		d.mu.Lock()
		c := d.containers["homepage"]
		c.running = running
		d.containers["homepage"] = c
		d.mu.Unlock()
	}
	set(false)
	if err := e.ranFor(ctx, "homepage"); err == nil {
		t.Fatal("a stopped container ran long enough")
	}
	set(true)
	if err := e.ranFor(ctx, "homepage"); err == nil {
		t.Fatal("started again, it counted the run before its stop")
	}
	now = now.Add(11 * time.Second)
	if err := e.ranFor(ctx, "homepage"); err != nil {
		t.Fatalf("after its own 10 seconds: %v", err)
	}
}

// ranFor reads a run from its own container's answer alone: docker inspect
// falls back to the start of an id for a name it doesn't find, so a missing
// container called "cafe" would read as running on another one's run (the
// 1.2 lows' review, L3).
func TestRanForIsntAnsweredForByAnotherContainer(t *testing.T) {
	e, d, _, _ := updateFixture(t)
	now := time.Unix(0, 0)
	e.Now = func() time.Time { return now }
	e.RunningFor = 10 * time.Second
	e.ranSince = map[string]time.Time{}
	d.mu.Lock()
	d.answerAs = map[string]string{"cafe": "homepage"} // homepage's id starts so, say
	d.mu.Unlock()
	for range 3 {
		if err := e.ranFor(context.Background(), "cafe"); err == nil || !strings.Contains(err.Error(), "isn't running") {
			t.Fatalf("got %v", err)
		}
		now = now.Add(20 * time.Second)
	}
}

// A docker restart by hand between two looks can leave RestartCount where it
// was (Docker counts only its restart policy's restarts, and a manual start
// sets the count to 0, which it already was here), so the run is told by its
// StartedAt too: on the count alone, the run before the restart counted
// toward the new one (the plan's 1.2 lows, item 1).
func TestRanForCountsADockerRestartAsANewRun(t *testing.T) {
	e, d, _, _ := updateFixture(t)
	now := time.Unix(0, 0)
	e.Now = func() time.Time { return now }
	e.RunningFor = 10 * time.Second
	e.ranSince = map[string]time.Time{}
	ctx := context.Background()
	if err := e.ranFor(ctx, "homepage"); err == nil {
		t.Fatal("it ran long enough at once")
	}
	now = now.Add(20 * time.Second)
	d.mu.Lock()
	c := d.containers["homepage"]
	c.started = "2026-12-07T02:00:00Z" // restarted between the looks: running both times, the count the same
	d.containers["homepage"] = c
	d.mu.Unlock()
	if err := e.ranFor(ctx, "homepage"); err == nil {
		t.Fatal("restarted, it counted the run before the restart")
	}
	now = now.Add(11 * time.Second)
	if err := e.ranFor(ctx, "homepage"); err != nil {
		t.Fatalf("after its own 10 seconds: %v", err)
	}
}

// The list after a put-back for something other than the image: the check's
// reason stays (a crash has none of its own), and a candidate that failed
// before reads failed last time again (a Try again the guard refused).
func TestAPutBackForSomethingElseKeepsWhatTheListSaid(t *testing.T) {
	t.Run("a crash", func(t *testing.T) {
		e, _, _, _ := updateFixture(t)
		before := stateOf(t, e, "homepage")
		if before.Reason == "" {
			t.Fatal("the check gave no reason")
		}
		e.crash = func(step string) bool { return step == "phase "+phaseProbing }
		op, _ := e.Update(context.Background(), "homepage", before.Running, before.Candidate, Root, nil)
		e.crash = nil
		if errs := e.Recover(context.Background()); len(errs) != 0 {
			t.Fatalf("recover: %v", errs)
		}
		if got, _, _ := e.OpByID(op.ID); got.State != "rolled_back" {
			t.Fatalf("%s", got.State)
		}
		if after := stateOf(t, e, "homepage"); after.State != StateUpdate || after.Reason != before.Reason {
			t.Errorf("before %+v, after %+v", before, after)
		}
	})
	t.Run("a Try again refused by the guard", func(t *testing.T) {
		e, d, p, _ := updateFixture(t)
		failNew(p, d, "homepage")
		s := stateOf(t, e, "homepage")
		e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
		failed := stateOf(t, e, "homepage")
		if failed.State != StateFailed || failed.Reason != s.Reason {
			t.Fatalf("after the failed update: %+v (the check's reason was %q)", failed, s.Reason)
		}
		d.mu.Lock()
		d.dryExtra = " Container socket-proxy Recreate \n"
		d.mu.Unlock()
		op, _ := e.Update(context.Background(), "homepage", failed.Running, failed.Candidate, Root, nil)
		if op.State != "rolled_back" {
			t.Fatalf("%s", op.State)
		}
		after := stateOf(t, e, "homepage")
		if after.State != StateFailed || after.Reason != string(errGuard) || after.Failed != failed.Failed {
			t.Errorf("after the refused Try again: %+v", after)
		}
	})
}

// The reference moved between the guard and the recreate (a pull outside
// the Store): compose makes the containers from that image, which isn't the
// update's, so the update is put back, and the candidate isn't blamed.
func TestANewContainerFromAnotherImageIsPutBack(t *testing.T) {
	e, d, _, oldID := updateFixture(t)
	d.preUp = func(svcs []string) {
		if d.images["example.com/homepage:latest"] == iid("e") {
			d.images["example.com/homepage:latest"] = iid("f")
		}
	}
	s := stateOf(t, e, "homepage")
	op, err := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
	if err == nil || op.State != "rolled_back" || !strings.Contains(err.Error(), "wasn't made from the update's image") {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	if c := d.container("homepage"); c.id != oldID || !c.running {
		t.Errorf("homepage runs %s", c.id)
	}
	if after := stateOf(t, e, "homepage"); after.State != StateUpdate || after.Failed != "" {
		t.Errorf("the candidate was blamed: %+v", after)
	}
}

// Recover's put-back stops the entry's running containers first (settle):
// a stop the engine before had under way would otherwise land once the app
// is back. Only once the update got past tagged: before, nothing of the
// engine's stopped or recreated anything, so it settles nothing, and a probe
// that then fails, on an op the guard left untouched, is a warning, not
// rollback_failed. A live put-back stops nothing first.
func TestRecoversPutBackStopsRunningContainersFirst(t *testing.T) {
	t.Run("recover", func(t *testing.T) {
		e, d, _, _, oldID := copyFixture(t)
		lines := logLines(e)
		// The engine went down during its own stop: the daemon's stop goes
		// on, and the containers still run when recover reads them.
		e.crash = func(step string) bool {
			if step != "phase "+phaseCopying {
				return false
			}
			d.mu.Lock()
			for _, svc := range []string{"sonarr", "sonarr4k"} {
				c := d.containers[svc]
				c.running = true
				d.containers[svc] = c
			}
			d.mu.Unlock()
			return true
		}
		s := stateOf(t, e, "sonarr")
		op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
		if !errors.Is(err, errCrash) {
			t.Fatalf("update: %v", err)
		}
		e.crash = nil
		d.mu.Lock()
		before := len(d.calls)
		d.mu.Unlock()
		if errs := e.Recover(context.Background()); len(errs) != 0 {
			t.Fatalf("recover: %v", errs)
		}
		if got, _, _ := e.OpByID(op.ID); got.State != "rolled_back" {
			t.Fatalf("%s", got.State)
		}
		stop := d.callIndexFrom(before, "docker stop sonarr sonarr4k")
		start := d.callIndexFrom(before, "docker start sonarr4k")
		if stop < 0 || start < stop {
			t.Errorf("stopped at %d, started at %d (recover began at %d)", stop, start, before)
		}
		for _, svc := range []string{"sonarr", "sonarr4k"} {
			if c := d.container(svc); c.id != oldID || !c.running {
				t.Errorf("%s: %+v", svc, c)
			}
		}
		if !hasLine(*lines, "stopped sonarr and sonarr4k first") {
			t.Errorf("the op's log: %q", *lines)
		}
	})
	t.Run("an untouched op stays untouched", func(t *testing.T) {
		e, d, p, _ := updateFixture(t)
		e.crash = func(step string) bool { return step == "phase "+phaseRecreating }
		s := stateOf(t, e, "homepage")
		op, _ := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
		e.crash = nil
		if op.Update.Phase != phaseTagged {
			t.Fatalf("the crash left phase %q", op.Update.Phase)
		}
		p.answer = func(string, string) error { return errors.New("answered 500") }
		d.mu.Lock()
		before := len(d.calls)
		d.mu.Unlock()
		if errs := e.Recover(context.Background()); len(errs) != 0 {
			t.Fatalf("recover: %v", errs)
		}
		got, _, _ := e.OpByID(op.ID)
		if got.State != "rolled_back" || len(got.Warnings) != 1 {
			t.Fatalf("%s, warnings %q", got.State, got.Warnings)
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		for _, c := range d.calls[before:] {
			if strings.Contains(c, "docker stop") || strings.Contains(c, "docker start") {
				t.Errorf("recover of an op that never got past tagged ran %s", c)
			}
		}
	})
	t.Run("a live put-back", func(t *testing.T) {
		e, d, _, _ := updateFixture(t)
		d.dryExtra = " Container socket-proxy Recreate \n"
		s := stateOf(t, e, "homepage")
		if op, _ := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil); op.State != "rolled_back" {
			t.Fatalf("%s", op.State)
		}
		if d.callIndex([]string{"docker stop homepage"}, "") >= 0 {
			t.Error("a live put-back stopped the running app")
		}
	})
}

// A side file the new version left beside a main file it removed is set
// aside too, for a pattern row (Sonarr's *.db) and a named one (Speedtest
// Tracker's database.sqlite): left, SQLite would play it onto the restored
// database.
func TestASideFileWithoutItsMainFileIsSetAside(t *testing.T) {
	check := func(t *testing.T, e *Engine, op Op, dir, main string) {
		t.Helper()
		if op.State != "rolled_back" {
			t.Fatalf("%s: %s", op.State, op.Error)
		}
		if _, err := os.Lstat(filepath.Join(dir, main+"-journal")); err == nil {
			t.Errorf("%s-journal, which the new version left, is still in place", main)
		}
		if _, err := os.Lstat(filepath.Join(dir, main+"-journal"+setAsideMark+op.ID)); err != nil {
			t.Errorf("%s-journal wasn't set aside: %v", main, err)
		}
	}
	t.Run("a pattern row", func(t *testing.T) {
		e, d, p, appdata, _ := copyFixture(t)
		failNew(p, d, "sonarr")
		dir := filepath.Join(appdata, "sonarr")
		d.onUp = func(svcs []string) {
			if d.containers["sonarr"].id == iid("e") {
				must(t, os.Remove(filepath.Join(dir, "sonarr.db")))
				must(t, os.WriteFile(filepath.Join(dir, "sonarr.db-journal"), []byte("hot"), 0o640))
			}
		}
		s := stateOf(t, e, "sonarr")
		op, _ := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
		check(t, e, op, dir, "sonarr.db")
		if got := read(t, filepath.Join(dir, "sonarr.db")); got != "v1 sonarr" {
			t.Errorf("sonarr.db holds %q", got)
		}
	})
	t.Run("a named row", func(t *testing.T) {
		e, d, _, dir := speedtestFixture(t)
		d.onUp = func(svcs []string) {
			if d.containers["speedtest-tracker"].id == iid("e") {
				must(t, os.Remove(filepath.Join(dir, "database.sqlite")))
				must(t, os.WriteFile(filepath.Join(dir, "database.sqlite-journal"), []byte("hot"), 0o640))
			}
		}
		s := stateOf(t, e, "speedtest-tracker")
		op, _ := e.Update(context.Background(), "speedtest-tracker", s.Running, s.Candidate, Root, nil)
		check(t, e, op, dir, "database.sqlite")
		if got := read(t, filepath.Join(dir, "database.sqlite")); got != "v1" {
			t.Errorf("database.sqlite holds %q", got)
		}
	})
}

// A stopped new container with an anonymous volume isn't removed by the
// put-back (compose's own recreate carries the volume over); its pair's,
// with none, is.
func TestAPutBackLeavesAContainerWithAnAnonymousVolumeToCompose(t *testing.T) {
	e, d, p, appdata, oldID := copyFixture(t)
	failNew(p, d, "sonarr")
	d.mounts["sonarr"] = `[{"Type":"bind","Source":"` + filepath.Join(appdata, "sonarr") + `","Destination":"/config"},` +
		`{"Type":"volume","Name":"` + strings.Repeat("ab", 32) + `","Destination":"/cache"}]`
	s := stateOf(t, e, "sonarr")
	op, _ := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if op.State != "rolled_back" {
		t.Fatalf("%s: %s", op.State, op.Error)
	}
	if d.callIndex([]string{"docker rm sonarr"}, "sonarr4k") >= 0 {
		t.Error("the container with an anonymous volume was removed")
	}
	if d.callIndex([]string{"docker rm sonarr4k"}, "") < 0 {
		t.Error("its pair's container, with none, wasn't removed")
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		if c := d.container(svc); c.id != oldID || !c.running {
			t.Errorf("%s: %+v", svc, c)
		}
	}
}

// A put-back that sets aside many files saves the op's record once per
// folder, not once per file: the record lists every copied file, so a whole
// folder's put-back rewrote megabytes per file (PR #47's review).
func TestAPutBackSavesItsRecordOncePerFolder(t *testing.T) {
	e, d, p, appdata, _ := copyFixture(t)
	failNew(p, d, "sonarr")
	d.onUp = func(svcs []string) {
		for _, svc := range svcs {
			if d.containers[svc].id != iid("e") {
				continue
			}
			for i := range 60 {
				must(t, os.WriteFile(filepath.Join(appdata, svc, fmt.Sprintf("new%02d.db", i)), []byte("new"), 0o640))
			}
		}
	}
	saves := 0
	e.failSave = func(*Op) error { saves++; return nil }
	s := stateOf(t, e, "sonarr")
	op, _ := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if op.State != "rolled_back" || len(op.Update.SetAside) != 120 {
		t.Fatalf("%s, set aside %d", op.State, len(op.Update.SetAside))
	}
	if saves > 40 {
		t.Errorf("the op's record was saved %d times for 120 set-asides", saves)
	}
}

// Copies saved complete while the phase still read copying, then a compose
// up from outside ran the new image before recover: the copies are
// restored, and the op's log says so rather than that they weren't.
func TestANewVersionStartedAfterTheCopiesSaysTheyAreRestored(t *testing.T) {
	e, d, _, appdata, oldID := copyFixture(t)
	lines := logLines(e)
	e.crash = func(step string) bool { return step == "phase "+phaseRecreating }
	s := stateOf(t, e, "sonarr")
	op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if !errors.Is(err, errCrash) || !op.Update.CopiesComplete || op.Update.Phase != phaseCopying {
		t.Fatalf("update: %v, complete %v, phase %s", err, op.Update.CopiesComplete, op.Update.Phase)
	}
	e.crash = nil
	d.mu.Lock()
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		c := d.containers[svc]
		c.id, c.running, c.cid = iid("e"), true, "c-outside-"+svc
		d.containers[svc] = c
		must(t, os.WriteFile(filepath.Join(appdata, svc, "sonarr.db"), []byte("v2 "+svc), 0o640))
	}
	d.mu.Unlock()
	if errs := e.Recover(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	got, _, _ := e.OpByID(op.ID)
	if got.State != "rolled_back" || !got.Update.NewRan {
		t.Fatalf("%s, new_ran %v", got.State, got.Update.NewRan)
	}
	if hasLine(*lines, newRanWords) || !hasLine(*lines, "its copies are restored") {
		t.Errorf("the op's log: %q", *lines)
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		if got := read(t, filepath.Join(appdata, svc, "sonarr.db")); got != "v1 "+svc {
			t.Errorf("%s holds %q", svc, got)
		}
		if c := d.container(svc); c.id != oldID || !c.running {
			t.Errorf("%s: %+v", svc, c)
		}
	}
}

// The compose files name another reference since the update began (an
// override moved to :beta while it was rollback_failed, say): the put-back
// still makes the containers from the reference they were made from, the
// old image, never from the new one.
func TestAPutBackMakesContainersFromTheReferenceTheyWereMadeFrom(t *testing.T) {
	e, d, _, oldID := updateFixture(t)
	e.crash = func(step string) bool { return step == "phase "+phaseProbing }
	s := stateOf(t, e, "homepage")
	op, err := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
	if !errors.Is(err, errCrash) {
		t.Fatalf("update: %v", err)
	}
	e.crash = nil
	d.mu.Lock()
	d.compose["homepage"] = "example.com/homepage:beta"
	d.images["example.com/homepage:beta"] = iid("f")
	d.mu.Unlock()
	if errs := e.Recover(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	if got, _, _ := e.OpByID(op.ID); got.State != "rolled_back" {
		t.Fatalf("%s", got.State)
	}
	if c := d.container("homepage"); c.id != oldID || c.image != "example.com/homepage:latest" {
		t.Errorf("homepage was made from %s (%s)", c.image, c.id)
	}
}

// A container that starts and exits again (a version that migrates its
// database and then crashes) changes only its State.FinishedAt: each of
// the four checks that nothing ran on the files must see that, not only a
// container still running.
func TestAContainerThatRanAndExitedIsSeenByEveryCheck(t *testing.T) {
	ranAndExited := func(d *updDocker, svc, db string) {
		c := d.containers[svc]
		d.seq++
		c.running, c.finished = false, fmt.Sprintf("ran and exited %d", d.seq)
		d.containers[svc] = c
		if db != "" {
			must(t, os.WriteFile(db, []byte("v3 ran and exited"), 0o640))
		}
	}
	t.Run("mid-copy (rule 4.6)", func(t *testing.T) {
		e, d, _, appdata, oldID := copyFixture(t)
		stopped, reads := false, 0
		d.onStop = func(svcs []string) { stopped = len(svcs) == 2 }
		d.onLive = func(name string) {
			if stopped && name == "sonarr4k" {
				if reads++; reads == 2 { // after the read that records its stop
					ranAndExited(d, "sonarr4k", "")
				}
			}
		}
		s := stateOf(t, e, "sonarr")
		op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
		if err == nil || op.State != "rolled_back" || op.Update.CopiesComplete {
			t.Fatalf("update: %v (%s), complete %v", err, op.State, op.Update.CopiesComplete)
		}
		for _, svc := range []string{"sonarr", "sonarr4k"} {
			if c := d.container(svc); c.id != oldID || !c.running {
				t.Errorf("%s: %+v", svc, c)
			}
		}
		if got := read(t, filepath.Join(appdata, "sonarr", "sonarr.db")); got != "v1 sonarr" {
			t.Errorf("sonarr.db holds %q", got)
		}
	})
	t.Run("after the restore (rule 5.1)", func(t *testing.T) {
		e, d, p, appdata, _ := copyFixture(t)
		lines := logLines(e)
		migrate(t, appdata, d)
		failNew(p, d, "sonarr")
		db := filepath.Join(appdata, "sonarr", "sonarr.db")
		done := false
		d.onLive = func(name string) {
			c := d.containers[name]
			if !done && name == "sonarr" && c.id == iid("e") && !c.running && read(t, db) == "v1 sonarr" {
				done = true
				ranAndExited(d, "sonarr", db)
			}
		}
		s := stateOf(t, e, "sonarr")
		op, _ := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
		if op.State != "rolled_back" || !done {
			t.Fatalf("%s, ran %v", op.State, done)
		}
		if !hasLine(*lines, "was started while its databases were restored") {
			t.Errorf("the restore's own check missed it: %q", *lines)
		}
		if got := read(t, db); got != "v1 sonarr" {
			t.Errorf("sonarr.db holds %q", got)
		}
	})
	t.Run("between passes (rule 5.1's skip)", func(t *testing.T) {
		e, d, p, appdata, _ := copyFixture(t)
		migrate(t, appdata, d)
		failNew(p, d, "sonarr")
		up := d.onUp
		d.onUp = func(svcs []string) { up(svcs); d.dryExtra = " Network mediastack_default Creating \n" }
		s := stateOf(t, e, "sonarr")
		op, _ := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
		if got, _, _ := e.OpByID(op.ID); got.State != "rollback_failed" || got.Update.Restored == nil {
			t.Fatalf("%s, restored %v", got.State, got.Update.Restored)
		}
		db := filepath.Join(appdata, "sonarr", "sonarr.db")
		d.mu.Lock()
		if c := d.containers["sonarr"]; c.id != iid("e") || c.running {
			d.mu.Unlock()
			t.Fatalf("sonarr after the refusal: %+v", c)
		}
		ranAndExited(d, "sonarr", db)
		d.dryExtra = ""
		d.mu.Unlock()
		if errs := e.Recover(context.Background()); len(errs) != 0 {
			t.Fatalf("recover: %v", errs)
		}
		if got, _, _ := e.OpByID(op.ID); got.State != "rolled_back" {
			t.Fatalf("%s", got.State)
		}
		if got := read(t, db); got != "v1 sonarr" {
			t.Errorf("sonarr.db holds %q: not restored again", got)
		}
	})
	t.Run("before its removal (rule 5.3)", func(t *testing.T) {
		e, d, p, appdata, _ := copyFixture(t)
		migrate(t, appdata, d)
		failNew(p, d, "sonarr")
		db := filepath.Join(appdata, "sonarr", "sonarr.db")
		done := false
		d.onMounts = func(name string) {
			c := d.containers[name]
			if !done && name == "sonarr" && c.id == iid("e") && !c.running {
				done = true
				ranAndExited(d, "sonarr", db)
			}
		}
		s := stateOf(t, e, "sonarr")
		op, _ := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
		if op.State != "rolled_back" || !done {
			t.Fatalf("%s, ran %v", op.State, done)
		}
		if got := read(t, db); got != "v1 sonarr" {
			t.Errorf("sonarr.db holds %q: not restored again", got)
		}
	})
}

// Rule 9 on an update and on its put-back: a stack project that isn't
// root's alone (here: its files not the owner the engine takes for root's)
// gets no compose run, before anything is journaled, and on the way back.
func TestAProjectNotRootsAloneGetsNoComposeRun(t *testing.T) {
	t.Run("the update", func(t *testing.T) {
		e, d, _, oldID := updateFixture(t)
		s := stateOf(t, e, "homepage")
		e.ownerUID = os.Getuid() + 1
		op, err := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
		if err == nil || op.ID != "" || !strings.Contains(err.Error(), ReasonNotRoots) {
			t.Fatalf("update: %v (op %q)", err, op.ID)
		}
		if len(updateOps(t, e)) != 0 || d.callIndex([]string{"compose", " up "}, "") >= 0 {
			t.Error("something was journaled or run")
		}
		if c := d.container("homepage"); c.id != oldID || !c.running {
			t.Errorf("homepage: %+v", c)
		}
	})
	t.Run("the put-back", func(t *testing.T) {
		e, d, _, _ := updateFixture(t)
		e.crash = func(step string) bool { return step == "phase "+phaseProbing }
		s := stateOf(t, e, "homepage")
		op, err := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
		if !errors.Is(err, errCrash) {
			t.Fatalf("update: %v", err)
		}
		e.crash = nil
		e.ownerUID = os.Getuid() + 1
		d.mu.Lock()
		before := len(d.calls)
		d.mu.Unlock()
		errs := e.Recover(context.Background())
		got, _, _ := e.OpByID(op.ID)
		if got.State != "rollback_failed" || len(errs) != 1 || !strings.Contains(errs[0].Error(), "isn't root's alone now") {
			t.Fatalf("%s: %v", got.State, errs)
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		for _, c := range d.calls[before:] {
			if strings.Contains(c, " compose ") && (strings.Contains(c, " up ") || strings.Contains(c, " config ")) {
				t.Errorf("compose ran in the project: %s", c)
			}
		}
	})
}

// A recover's settle stops the entry's running containers first; when
// compose then can't be asked (the project isn't root's alone, or its
// settings' hash can't be read), the old version it stopped is started
// again as it was, never left down (PR #47's review).
func TestARecoverThatCantAskComposeStartsTheOldVersionAgain(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(e *Engine, d *updDocker)
	}{
		{"not root's alone", func(e *Engine, d *updDocker) { e.ownerUID = os.Getuid() + 1 }},
		{"no settings hash", func(e *Engine, d *updDocker) { d.failHash = true }},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, d, p, oldID := updateFixture(t)
			// The new version fails, and the old one answers late: the
			// put-back's probe fails too.
			late := false
			p.answer = func(string, string) error {
				if d.container("homepage").id == iid("e") {
					late = true
				}
				if late {
					return errors.New("answered 500")
				}
				return nil
			}
			s := stateOf(t, e, "homepage")
			op, _ := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
			if got, _, _ := e.OpByID(op.ID); got.State != "rollback_failed" {
				t.Fatalf("%s", got.State)
			}
			if c := d.container("homepage"); c.id != oldID || !c.running {
				t.Fatalf("homepage before recover: %+v", c)
			}
			late = false
			c.set(e, d)
			d.mu.Lock()
			before := len(d.calls)
			d.mu.Unlock()
			errs := e.RecoverNow(context.Background())
			if len(errs) != 0 {
				t.Fatalf("recover: %v", errs)
			}
			got, _, _ := e.OpByID(op.ID)
			if got.State != "rolled_back" || len(got.Warnings) == 0 || !strings.Contains(strings.Join(got.Warnings, "\n"), "compose couldn't be asked") {
				t.Errorf("%s, warnings %q", got.State, got.Warnings)
			}
			if c := d.container("homepage"); c.id != oldID || !c.running {
				t.Errorf("homepage after recover: %+v", c)
			}
			d.mu.Lock()
			defer d.mu.Unlock()
			stopped := false
			for _, call := range d.calls[before:] {
				stopped = stopped || strings.HasPrefix(call, "docker stop")
				if strings.Contains(call, " compose ") && strings.Contains(call, " up ") {
					t.Errorf("compose ran: %s", call)
				}
			}
			if !stopped {
				t.Error("recover's settle didn't stop it first: this test no longer covers the case")
			}
		})
	}
}

// Rule 6: the engine reads and writes a settings folder only through no
// link at all, and only one under APPDATA. A link as the folder, or as a
// folder above a listed file, or a folder elsewhere, is refused before
// anything stops (PR #47's review: nothing pinned either).
func TestASettingsFolderThroughALinkOrOutsideAppdataIsRefused(t *testing.T) {
	refused := func(t *testing.T, e *Engine, d *updDocker, name, oldID, want string) {
		t.Helper()
		s := stateOf(t, e, name)
		d.mu.Lock()
		before := len(d.calls)
		d.mu.Unlock()
		op, err := e.Update(context.Background(), name, s.Running, s.Candidate, Root, nil)
		if err == nil || op.ID != "" || !strings.Contains(err.Error(), want) {
			t.Fatalf("update: %v (op %q)", err, op.ID)
		}
		d.mu.Lock()
		for _, c := range d.calls[before:] {
			if strings.HasPrefix(c, "docker stop") || strings.HasPrefix(c, "docker tag") {
				t.Errorf("ran: %s", c)
			}
		}
		d.mu.Unlock()
		for svc, c := range d.containers {
			if c.id != oldID && strings.HasPrefix(svc, name) {
				t.Errorf("%s runs %s", svc, c.id)
			}
		}
	}
	t.Run("the folder a link", func(t *testing.T) {
		e, d, _, appdata, oldID := copyFixture(t)
		real := filepath.Join(t.TempDir(), "sonarr4k")
		must(t, os.Rename(filepath.Join(appdata, "sonarr4k"), real))
		must(t, os.Symlink(real, filepath.Join(appdata, "sonarr4k")))
		refused(t, e, d, "sonarr", oldID, string(errNotPlain))
	})
	t.Run("a folder above a listed file a link", func(t *testing.T) {
		e, d, _, appdata, oldID := plexFixture(t)
		lib := filepath.Join(appdata, "plex", "Library")
		real := filepath.Join(t.TempDir(), "Library")
		must(t, os.Rename(lib, real))
		must(t, os.Symlink(real, lib))
		refused(t, e, d, "plex", oldID, string(errNotPlain))
	})
	t.Run("a folder outside APPDATA", func(t *testing.T) {
		e, d, _, appdata, oldID := copyFixture(t)
		out := filepath.Join(t.TempDir(), "sonarr")
		must(t, os.Rename(filepath.Join(appdata, "sonarr"), out))
		d.mounts["sonarr"] = `[{"Type":"bind","Source":"` + out + `","Destination":"/config"}]`
		refused(t, e, d, "sonarr", oldID, "its settings aren't a folder under APPDATA")
	})
}

// An update never starts while an op wasn't finished or put back, whatever
// its kind or app (ready(): PR #47's review).
func TestAnUpdateWaitsForAnOpNotFinishedOrPutBack(t *testing.T) {
	for _, state := range []string{"rollback_failed", "running"} {
		t.Run(state, func(t *testing.T) {
			e, d, _, oldID := updateFixture(t)
			op, err := e.newOp("install", "bazarr", catalog.Settings{}, Root)
			must(t, err)
			op.State = state
			must(t, e.save(op))
			s := stateOf(t, e, "homepage")
			got, err := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
			if err == nil || got.ID != "" || !strings.Contains(err.Error(), "wasn't finished or put back fully") {
				t.Fatalf("update: %v (op %q)", err, got.ID)
			}
			if c := d.container("homepage"); c.id != oldID || !c.running {
				t.Errorf("homepage: %+v", c)
			}
		})
	}
}

// The guard refuses a dry run that names one of the entry's services and
// says nothing of the other: compose would do something else with it.
func TestTheGuardWantsEveryServiceNamed(t *testing.T) {
	e, d, _, _, oldID := copyFixture(t)
	d.dryOmit = map[string]bool{"sonarr4k": true}
	s := stateOf(t, e, "sonarr")
	op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if err == nil || op.State != "rolled_back" || !strings.Contains(err.Error(), string(errGuard)) {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	if d.callIndex([]string{"up -d --no-deps"}, "--dry-run") >= 0 {
		t.Error("compose ran for real")
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		if c := d.container(svc); c.id != oldID || !c.running {
			t.Errorf("%s: %+v", svc, c)
		}
	}
}

// An engine stop during the update's own probe wait (a deploy's restart,
// say) isn't the image's fault: once put back, the entry reads update,
// never failed last time (rule 5).
func TestAStopDuringTheUpdatesOwnWaitDoesntBlameTheImage(t *testing.T) {
	e, d, p, oldID := updateFixture(t)
	stop := make(chan struct{})
	e.Stopping = stop
	p.answer = func(string, string) error {
		if d.container("homepage").id == iid("e") {
			return errors.New("not up yet")
		}
		return nil
	}
	d.onUp = func(svcs []string) {
		if d.containers["homepage"].id == iid("e") {
			close(stop) // the new container is made: the engine stops now
		}
	}
	s := stateOf(t, e, "homepage")
	op, _ := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
	if op.Update.Failed {
		t.Error("a stop during the probe wait marked the image failed")
	}
	e.Stopping, d.onUp = nil, nil
	if errs := e.Recover(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	got, _, _ := e.OpByID(op.ID)
	if got.State != "rolled_back" {
		t.Fatalf("%s", got.State)
	}
	if c := d.container("homepage"); c.id != oldID || !c.running {
		t.Errorf("homepage: %+v", c)
	}
	if after := stateOf(t, e, "homepage"); after.State != StateUpdate || after.Failed != "" {
		t.Errorf("the image was blamed for the stop: %+v", after)
	}
}

// Refusals and readings no other test reached (PR #47's review): each could
// go with every test green.
func TestPlexReportingNoVersionIsRefused(t *testing.T) {
	e, d, p, _, oldID := plexFixture(t)
	p.version = ""
	s := stateOf(t, e, "plex")
	_, err := e.Update(context.Background(), "plex", s.Running, s.Candidate, Root, nil)
	if err == nil || !strings.Contains(err.Error(), "reports no version") || len(updateOps(t, e)) != 0 || d.image("example.com/plex:latest") != oldID {
		t.Fatalf("got %v", err)
	}
}

func TestAPairSharingOneSettingsFolderIsRefused(t *testing.T) {
	e, d, _, _, _ := copyFixture(t)
	d.mu.Lock()
	d.mounts["sonarr4k"] = d.mounts["sonarr"]
	d.mu.Unlock()
	s := stateOf(t, e, "sonarr")
	_, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if err == nil || !strings.Contains(err.Error(), "share one settings folder") || len(updateOps(t, e)) != 0 || d.callIndex([]string{"docker stop"}, "") >= 0 {
		t.Fatalf("got %v", err)
	}
}

func TestRestoreAgainIsRefusedWhenThereIsNothingToRestore(t *testing.T) {
	e, d, _, appdata, _ := copyFixture(t)
	migrate(t, appdata, d)
	s := stateOf(t, e, "sonarr")
	done, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if err != nil || done.State != "done" {
		t.Fatalf("update: %v (%s)", err, done.State)
	}
	for _, c := range []struct{ id, want string }{
		{done.ID, "ended (done)"},
		{"20261207T000000000000000-update-nothing", "no operation"},
	} {
		if errs := e.RecoverRestoreAgain(context.Background(), c.id); len(errs) != 1 || !strings.Contains(errs[0].Error(), c.want) {
			t.Errorf("%s: %v", c.id, errs)
		}
	}
	// An update whose copies were never complete (here: an entry with
	// nothing to copy) has none to restore again.
	e2, d2, p2, _ := updateFixture(t)
	failNew(p2, d2, "homepage")
	d2.onUp = func([]string) { d2.dryExtra = " Network mediastack_default Creating \n" }
	s2 := stateOf(t, e2, "homepage")
	op, _ := e2.Update(context.Background(), "homepage", s2.Running, s2.Candidate, Root, nil)
	if op.State != "rollback_failed" {
		t.Fatalf("%s", op.State)
	}
	if errs := e2.RecoverRestoreAgain(context.Background(), op.ID); len(errs) != 1 || !strings.Contains(errs[0].Error(), "no update with copies") {
		t.Errorf("no copies: %v", errs)
	}
}

func TestANewContainerComposeCouldntMakeReadsFailedLastTime(t *testing.T) {
	e, d, _, oldID := updateFixture(t)
	d.mu.Lock()
	d.failUp = true
	d.mu.Unlock()
	s := stateOf(t, e, "homepage")
	op, err := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
	if err == nil || op.State != "rolled_back" || d.container("homepage").id != oldID {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	if after := stateOf(t, e, "homepage"); after.State != StateFailed {
		t.Errorf("a new version that couldn't even be made: %+v", after)
	}
}

func TestAVersionThatCantBeReadCountsAsUpdatingItself(t *testing.T) {
	e, d, _, _, _ := plexFixture(t)
	ents, err := e.Entries()
	must(t, err)
	var plex UpdateEntry
	for _, ent := range ents {
		if ent.Name == "plex" {
			plex = ent
		}
	}
	for v, want := range map[string]bool{"latest": true, "public": true, "1.40.0": false, "docker": false, "not a version!": true} {
		d.mu.Lock()
		c := d.containers["plex"]
		c.version = v
		d.containers["plex"] = c
		d.mu.Unlock()
		if got, err := e.selfUpdating(context.Background(), plex, "plex"); err != nil || got != want {
			t.Errorf("VERSION %q: %v %v", v, got, err)
		}
	}
}

// Rule 5.4's untouched case is only an app that ran its old image
// throughout: a put-back after a guard refusal that started or made a
// container (someone stopped or removed it meanwhile) and whose probe then
// fails ends rollback_failed, not a warning.
func TestAPutBackThatStartedOrMadeTheAppIsntUntouched(t *testing.T) {
	for _, c := range []struct {
		name  string
		touch func(d *updDocker)
	}{
		{"started", func(d *updDocker) {
			c := d.containers["homepage"]
			c.running = false
			d.containers["homepage"] = c
		}},
		{"made", func(d *updDocker) { delete(d.containers, "homepage") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, d, p, _ := updateFixture(t)
			var mu sync.Mutex
			failing := false
			p.answer = func(string, string) error {
				mu.Lock()
				defer mu.Unlock()
				if failing {
					return errors.New("answered 500")
				}
				return nil
			}
			d.dryExtra = " Network mediastack_default Creating \n" // the update's guard refuses
			d.onLive = func(string) {
				// The put-back's first read (the new image already on the
				// reference): someone stopped or removed it meanwhile, and
				// the guard would pass now.
				if d.images["example.com/homepage:latest"] != iid("e") {
					return
				}
				c.touch(d)
				d.dryExtra, d.onLive = "", nil
				mu.Lock()
				failing = true
				mu.Unlock()
			}
			s := stateOf(t, e, "homepage")
			op, _ := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
			if op.State != "rollback_failed" || len(op.Warnings) != 0 || op.Update.Phase != phaseTagged {
				t.Errorf("%s (phase %s), warnings %q", op.State, op.Update.Phase, op.Warnings)
			}
		})
	}
}

// A put-back's restore that sees a container started while it restored stops
// and restores it once more; started again, the put-back stops there and
// leaves both stopped (rule 5.1's "left stopped", inside the restore; PR
// #47's review: only 5.3's limit was pinned).
func TestAContainerStartedTwiceDuringItsRestoreIsLeftStopped(t *testing.T) {
	e, d, p, appdata, _ := copyFixture(t)
	migrate(t, appdata, d)
	failNew(p, d, "sonarr")
	var mu sync.Mutex
	restores := 0
	e.freeSpace = func(path string) (uint64, error) {
		// The restore's own room check, in each folder: the containers are
		// on the new image then (rule 4.1's and 4.6's are on the old).
		if d.container("sonarr").id == iid("e") && strings.HasSuffix(path, string(filepath.Separator)+"sonarr") {
			mu.Lock()
			restores++
			mu.Unlock()
			d.mu.Lock()
			c := d.containers["sonarr"]
			c.running = true // Lumi's ops.restart, say, as the restore writes
			d.containers["sonarr"] = c
			d.mu.Unlock()
		}
		return 1 << 40, nil
	}
	s := stateOf(t, e, "sonarr")
	op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
	if err == nil || op.State != "rollback_failed" || !strings.Contains(err.Error(), string(errRestoredTwice)) {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	mu.Lock()
	defer mu.Unlock()
	if restores != 2 {
		t.Errorf("restored %d times, want the first and one more", restores)
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		if c := d.container(svc); c.running {
			t.Errorf("%s was left running", svc)
		}
	}
}

// A restore's room check counts only the copies it will write (those that
// differ from the file in place) plus restoreFloor, on each filesystem, and
// the pair's two folders on one filesystem count its free space once: their
// writes added up. Exactly that much free restores both; a byte less refuses
// before either folder is written (rule 5.1; PR #47's review: neither half
// was pinned; the plan's 1.2 lows, item 3: each folder counted the same free
// space, so the pair passed with room for one).
func TestARestoreNeedsRoomForWhatItWritesAndItsFloor(t *testing.T) {
	for _, short := range []bool{false, true} {
		t.Run(fmt.Sprintf("short %v", short), func(t *testing.T) {
			e, d, p, appdata, _ := copyFixture(t)
			migrate(t, appdata, d)
			failNew(p, d, "sonarr")
			lines := logLines(e)
			e.freeSpace = func(path string) (uint64, error) {
				if d.container("sonarr").id != iid("e") {
					return 1 << 40, nil // rules 4.1 and 4.6
				}
				// Only sonarr.db differs in each ("v1 <svc>" in its copy, v2
				// in place), and both folders are on one filesystem.
				need := uint64(len("v1 sonarr") + len("v1 sonarr4k"))
				if short {
					need--
				}
				return need + restoreFloor, nil
			}
			s := stateOf(t, e, "sonarr")
			op, err := e.Update(context.Background(), "sonarr", s.Running, s.Candidate, Root, nil)
			for _, svc := range []string{"sonarr", "sonarr4k"} {
				db := read(t, filepath.Join(appdata, svc, "sonarr.db"))
				if short {
					if err == nil || op.State != "rollback_failed" || !strings.Contains(err.Error(), "couldn't be restored") || db != "v2 "+svc {
						t.Errorf("update: %v (%s), %s's sonarr.db holds %q", err, op.State, svc, db)
					}
					continue
				}
				if err == nil || op.State != "rolled_back" || db != "v1 "+svc {
					t.Errorf("update: %v (%s), %s's sonarr.db holds %q", err, op.State, svc, db)
				}
			}
			if short {
				if len(op.Update.SetAside) != 0 {
					t.Errorf("set aside before the refusal: %v", op.Update.SetAside)
				}
				if !hasLine(*lines, "sonarr and sonarr4k's copies couldn't be restored: "+string(errNoRestoreRoom)) {
					t.Errorf("the op's log: %q", *lines)
				}
			}
		})
	}
}

// Rule 5.4's untouched case needs the op's record to have no new_ran: an
// entry with nothing to copy whose container was made from the new image
// during the guard, put back (made again from the old) and then not
// answering, is still rollback_failed at the next recover, though that pass
// starts and makes nothing.
func TestANewRanOpIsNeverUntouched(t *testing.T) {
	e, d, p, _ := updateFixture(t)
	var mu sync.Mutex
	failing := false
	p.answer = func(string, string) error {
		mu.Lock()
		defer mu.Unlock()
		if failing {
			return errors.New("answered 500")
		}
		return nil
	}
	d.dryExtra = " Network mediastack_default Creating \n" // the update's guard refuses
	d.onLive = func(string) {
		if d.images["example.com/homepage:latest"] != iid("e") {
			return
		}
		// A stack update made it from the moved tag during the guard.
		d.seq++
		d.containers["homepage"] = updContainer{image: "example.com/homepage:latest", id: iid("e"), hash: d.hashes["homepage"],
			running: true, cid: fmt.Sprintf("c-homepage-%d", d.seq)}
		d.dryExtra, d.onLive = "", nil
		mu.Lock()
		failing = true
		mu.Unlock()
	}
	s := stateOf(t, e, "homepage")
	op, _ := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
	if op.State != "rollback_failed" || !op.Update.NewRan || op.Update.Phase != phaseTagged {
		t.Fatalf("%s, new_ran %v, phase %s", op.State, op.Update.NewRan, op.Update.Phase)
	}
	if errs := e.RecoverNow(context.Background()); len(errs) != 1 {
		t.Errorf("recover: %v", errs)
	}
	if got, _, _ := e.OpByID(op.ID); got.State != "rollback_failed" || len(got.Warnings) != 0 {
		t.Errorf("after recover: %s, warnings %q", got.State, got.Warnings)
	}
}
