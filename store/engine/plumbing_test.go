package engine

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// Container updates 1.3: Caddy, Tinyauth, wg-easy and the monitoring entries,
// against the fake Docker.

// fakeGate is the Store page's Tinyauth check as the engine sees it: each
// CheckNow answers the next of states (the last one stays).
type fakeGate struct {
	mu                sync.Mutex
	states            []GateState
	calls             int
	suspended         bool
	journalUnreadable bool
}

func (g *fakeGate) CheckNow(context.Context) GateState {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls++
	if len(g.states) == 0 {
		return GateOn
	}
	s := g.states[0]
	if len(g.states) > 1 {
		g.states = g.states[1:]
	}
	return s
}

func (g *fakeGate) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls
}

func (g *fakeGate) Suspend() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.suspended = true
}

func (g *fakeGate) Resume() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.suspended = false
}

func (g *fakeGate) SetJournalReadable(readable bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.journalUnreadable = !readable
}

func (g *fakeGate) isSuspended() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.suspended
}

// plumbingFixture is updFixture with a prober, short waits, the stack's
// domain, a gate, and an update for entry name found by a check: its
// candidate iid("e").
func plumbingFixture(t *testing.T, name string) (*Engine, *updDocker, *updProbe, *fakeGate) {
	t.Helper()
	e, d, reg := updFixture(t)
	appdata := t.TempDir()
	must(t, os.WriteFile(filepath.Join(e.StackDir, ".env"), []byte("APPDATA="+appdata+"\nDATA_ROOT=/data\nDOMAIN=example.com\nPUID=1000\nPGID=1000\nSTACK_TZ=America/Indiana/Indianapolis\n"), 0o644))
	p := &updProbe{}
	g := &fakeGate{}
	e.Probe, e.Gate = p, g
	e.Poll, e.HealthTimeout, e.RunningFor = time.Millisecond, 100*time.Millisecond, 10*time.Millisecond
	d.ports = map[string]string{"wg-easy": `{"51821/tcp":[{"HostIp":"127.0.0.1","HostPort":"51821"}]}`}
	// The settings folders of those that copy one (rule 6), each with what
	// its row lists.
	d.mounts = map[string]string{}
	for svc, m := range map[string]struct{ dest, file string }{
		"tinyauth": {"/data", "tinyauth.db"}, "wg-easy": {"/etc/wireguard", "wg-easy.db"},
		"diun": {"/data", "diun.db"}, "autokuma": {"/data", "monitors.toml"},
	} {
		dir := filepath.Join(appdata, svc)
		must(t, os.MkdirAll(dir, 0o755))
		must(t, os.WriteFile(filepath.Join(dir, m.file), []byte("v1"), 0o600))
		d.mounts[svc] = `[{"Type":"bind","Source":"` + dir + `","Destination":"` + m.dest + `"}]`
	}
	ref := "example.com/" + name + ":latest"
	reg.digests[ref] = dg("b")
	d.pulls["example.com/"+name+"@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, name); s.State != StateUpdate || s.Candidate != iid("e") {
		t.Fatalf("%s: %+v", name, s)
	}
	return e, d, p, g
}

func updateOf(t *testing.T, e *Engine, name string) (Op, error) {
	t.Helper()
	s := stateOf(t, e, name)
	return e.Update(context.Background(), name, s.Running, s.Candidate, Root, nil)
}

// Answers, Guarded and FrontPageAt are system.HTTP's ways of asking Caddy's
// routes and a front page (step 1.3).
func (p *updProbe) Answers(_ context.Context, host, path string) error {
	p.mu.Lock()
	p.calls = append(p.calls, "https://"+host+path)
	f := p.answer
	p.mu.Unlock()
	if f != nil {
		return f("https://"+host, path)
	}
	return nil
}

func (p *updProbe) Guarded(_ context.Context, host, path string) error {
	p.mu.Lock()
	p.calls = append(p.calls, "guarded https://"+host+path)
	f := p.guard
	p.mu.Unlock()
	if f != nil {
		return f(host, path)
	}
	return nil
}

func (p *updProbe) FrontPageAt(_ context.Context, addr string) error {
	p.mu.Lock()
	p.calls = append(p.calls, "front "+addr)
	f := p.answer
	p.mu.Unlock()
	if f != nil {
		return f(addr, "/")
	}
	return nil
}

func (p *updProbe) asked() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(p.calls, " ")
}

// askedAll says whether each of want was asked, as a whole entry: never as
// part of a longer one ("guarded https://store.example.com/" is the start of
// ".../API/SUMMARY").
func (p *updProbe) askedAll(t *testing.T, want ...string) {
	t.Helper()
	p.mu.Lock()
	calls := slices.Clone(p.calls)
	p.mu.Unlock()
	for _, w := range want {
		if !slices.Contains(calls, w) {
			t.Errorf("it didn't ask %s: %q", w, calls)
		}
	}
}

// theGuardedURLs are the guard checks' addresses, written out here rather
// than read from the engine, so one dropped there fails a test: the Store
// page's host, its tile's route in another case and with a query (its route's
// forward_auth is inside an explicit route), and the stack's own domain's
// /sonarr/ (its forward_auth has a matcher and runs first only by Caddy's
// default directive order, as every other guarded site's does).
var theGuardedURLs = []string{
	"https://store.example.com/",
	"https://store.example.com/API/SUMMARY",
	"https://store.example.com/api/summary?x",
	"https://example.com/sonarr/",
}

func guardedAsks() []string {
	var asks []string
	for _, u := range theGuardedURLs {
		asks = append(asks, "guarded "+u)
	}
	return asks
}

// Caddy (rule 4.5): its config validated with the candidate's image ID while
// the old Caddy runs, before anything is stopped or made; then its probe is
// the Store tile's summary route through Caddy, and the guard checks:
// Tinyauth answering first, then the Store page, and its summary route in
// other cases and with a query, still going to Tinyauth's login.
func TestCaddysUpdateValidatesItsConfigThenChecksTheGuards(t *testing.T) {
	e, d, p, _ := plumbingFixture(t, "caddy")
	op, err := updateOf(t, e, "caddy")
	if err != nil || op.State != "done" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	tag := d.callIndex([]string{"tag " + iid("e") + " example.com/caddy:latest"}, "")
	validate := d.callIndex([]string{"run --rm --no-deps -T --pull=never --entrypoint /bin/sh caddy -c " + validateScript}, "")
	up := d.callIndex([]string{"up -d --no-deps caddy"}, "--dry-run")
	if tag < 0 || validate < tag || up < validate {
		t.Errorf("the tag, the validate and the recreate: %d, %d, %d", tag, validate, up)
	}
	if !d.saw("compose-caddy.yaml run") {
		t.Error("the first validate didn't pin the candidate in a scratch override")
	}
	p.askedAll(t, append([]string{"https://store.example.com/api/summary", "127.0.0.1:3010/api/healthz"}, guardedAsks()...)...)
	if s := stateOf(t, e, "caddy"); s.State != StateCurrent {
		t.Errorf("the list after it: %+v", s)
	}
}

func TestCaddyValidatesTheRecordedImageWhenTheTagMoves(t *testing.T) {
	e, d, _, _ := plumbingFixture(t, "caddy")
	old := d.container("caddy")
	other := iid("f")
	d.refuses = map[string]bool{other: true}
	d.validate = func(_ context.Context, image string) (string, error, bool) {
		if image != iid("e") {
			t.Errorf("validate used %s instead of the recorded candidate", image)
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		d.images["example.com/caddy:latest"] = other
		return "", nil, false
	}
	op, err := updateOf(t, e, "caddy")
	if err == nil || op.State != "rolled_back" || !strings.Contains(op.Error, string(errCaddyRefMoved)) {
		t.Fatalf("update: %v (%s %q)", err, op.State, op.Error)
	}
	nothingStopped(t, d, old)
	if s := stateOf(t, e, "caddy"); s.State != StateUpdate || s.Failed != "" {
		t.Fatalf("the unrelated image's validation affected the list: %+v", s)
	}
}

func TestCaddyNeverStartsAnUnvalidatedImageWhenTheTagMovesAtCreate(t *testing.T) {
	e, d, _, _ := plumbingFixture(t, "caddy")
	old := d.container("caddy")
	other := iid("f")
	var moved, staged bool
	d.preUp = func([]string) {
		if moved {
			return
		}
		moved = true
		if call := d.calls[len(d.calls)-1]; !strings.Contains(call, "--no-start") || !strings.Contains(call, "--no-build") {
			t.Errorf("the candidate wasn't staged: %s", call)
		}
		d.images["example.com/caddy:latest"] = other
	}
	d.onUp = func([]string) {
		c := d.containers["caddy"]
		if c.id == other {
			staged = true
			if c.running || c.image != old.image {
				t.Errorf("recreate started the unvalidated image or changed the service reference: %+v", c)
			}
		}
	}
	d.preStart = func(id string) {
		c := d.containers["caddy"]
		if c.id == other {
			t.Errorf("Docker start %q would start the unvalidated image", id)
		}
	}
	op, err := updateOf(t, e, "caddy")
	if err == nil || op.State != "rolled_back" || !moved || !staged {
		t.Fatalf("update: %v (%s %q), moved=%v, staged=%v", err, op.State, op.Error, moved, staged)
	}
	if c := d.container("caddy"); !c.running || c.id != old.id || d.images[old.image] != old.id {
		t.Fatalf("Caddy wasn't restored: %+v, reference now points to %s", c, d.images[old.image])
	}
	if s := stateOf(t, e, "caddy"); s.State != StateUpdate || s.Failed != "" {
		t.Fatalf("the candidate was blamed for the external retag: %+v", s)
	}
}

func TestCaddyPutBackLeavesAnUnexpectedImageStoppedAndRecovers(t *testing.T) {
	e, d, p, _ := plumbingFixture(t, "caddy")
	old := d.container("caddy")
	other := iid("f")
	var candidateStarted, stagedOther bool
	d.preStart = func(id string) {
		c := d.containers["caddy"]
		if c.id == other {
			t.Errorf("Docker start %q would start the unexpected rollback image", id)
		}
		candidateStarted = candidateStarted || c.id == iid("e")
	}
	p.guard = func(_, _ string) error {
		if candidateStarted {
			return errors.New("the candidate didn't request login")
		}
		return nil
	}
	creates := 0
	d.preUp = func([]string) {
		creates++
		if creates == 2 {
			d.images[old.image] = other
		}
	}
	d.onUp = func([]string) {
		c := d.containers["caddy"]
		if c.id == other {
			stagedOther = true
			if c.running || c.started != "" {
				t.Errorf("the unexpected rollback image started: %+v", c)
			}
		}
	}
	op, err := updateOf(t, e, "caddy")
	if err == nil || op.State != "rollback_failed" || !stagedOther {
		t.Fatalf("update: %v (%s %q), staged unexpected image: %v", err, op.State, op.Error, stagedOther)
	}
	if c := d.container("caddy"); c.id != other || c.running || c.started != "" {
		t.Fatalf("expected the unexpected image to remain stopped: %+v", c)
	}
	if errs := e.Recover(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	if c := d.container("caddy"); c.id != old.id || !c.running || d.images[old.image] != old.id {
		t.Fatalf("Caddy wasn't recovered: %+v, original reference now names %s", c, d.images[old.image])
	}
}

func TestCaddyPutBackInfersTheProjectForAnEarlierJournal(t *testing.T) {
	e, d, _, _ := plumbingFixture(t, "caddy")
	old, ok, err := e.live(context.Background(), "caddy")
	if err != nil || !ok {
		t.Fatalf("original Caddy: %v (%t)", err, ok)
	}
	e.crash = func(step string) bool { return step == "tagged the new image" }
	op, err := updateOf(t, e, "caddy")
	if !errors.Is(err, errCrash) {
		t.Fatalf("update: %v", err)
	}
	e.crash = nil
	op.Update.CaddyProject = ""
	op.Update.Phase = phaseRecreating // the journal advanced before Compose ran
	must(t, e.save(&op))
	if errs := e.RecoverAtStart(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	got, _, err := e.OpByID(op.ID)
	must(t, err)
	if c := d.container("caddy"); got.Update.CaddyProject != old.Project || got.State != "rolled_back" || c.inspectID("caddy") != old.ID || c.id != old.Image || !c.running {
		t.Fatalf("Caddy's legacy record wasn't recovered: %s, project %q, container %+v", got.State, got.Update.CaddyProject, c)
	}
}

func TestCaddyPutBackDoesNotInferTheProjectFromAReplacement(t *testing.T) {
	e, d, _, _ := plumbingFixture(t, "caddy")
	e.crash = func(step string) bool { return step == "tagged the new image" }
	op, err := updateOf(t, e, "caddy")
	if !errors.Is(err, errCrash) {
		t.Fatalf("update: %v", err)
	}
	e.crash = nil
	op.Update.CaddyProject = ""
	op.Update.Phase = phaseRecreating
	must(t, e.save(&op))
	replacement := d.container("caddy")
	replacement.cid = strings.Repeat("f", 64)
	replacement.project = "replacement-project"
	d.containers["caddy"] = replacement
	d.projectNames = map[string]string{e.StackDir: replacement.project}
	before := len(d.calls)
	if errs := e.RecoverAtStart(context.Background()); len(errs) != 1 || !strings.Contains(errs[0].Error(), "don't identify its original Compose project") {
		t.Fatalf("recover: %v", errs)
	}
	if got := d.container("caddy"); got != replacement {
		t.Fatalf("recovery changed Caddy in the replacement project: %+v", got)
	}
	for _, call := range d.calls[before:] {
		if !strings.HasPrefix(call, "docker inspect ") {
			t.Errorf("recovery touched Docker before identifying the original project: %s", call)
		}
	}
	got, _, err := e.OpByID(op.ID)
	must(t, err)
	if got.State != "rollback_failed" || got.Update.CaddyProject != "" {
		t.Fatalf("recover: %s, project %q", got.State, got.Update.CaddyProject)
	}
}

func TestCaddyRefusesComposeOnlyStartupBeforeRecreating(t *testing.T) {
	e, d, _, _ := plumbingFixture(t, "caddy")
	old := d.container("caddy")
	d.startOptions = map[string]map[string]any{"caddy": {"post_start": []any{map[string]any{"command": "true"}}}}
	op, err := updateOf(t, e, "caddy")
	if err == nil || op.State != "rolled_back" || !strings.Contains(op.Error, "requires compose startup") {
		t.Fatalf("update: %v (%s %q)", err, op.State, op.Error)
	}
	nothingStopped(t, d, old)
	if d.saw("compose-caddy.yaml run") {
		t.Error("the validation container ran despite Compose-only startup settings")
	}
}

// A validate the new image refuses is put back with nothing stopped or made
// again: the entry reads failed last time when the old image passes, and
// update ("Caddy's config doesn't validate") when it refuses too.
func TestCaddysValidateRefusingPutsItBackWithNothingStopped(t *testing.T) {
	for _, oldPasses := range []bool{true, false} {
		t.Run(map[bool]string{true: "the old image passes", false: "both refuse"}[oldPasses], func(t *testing.T) {
			e, d, _, _ := plumbingFixture(t, "caddy")
			old := d.container("caddy")
			d.mu.Lock()
			d.refuses = map[string]bool{iid("e"): true, old.id: !oldPasses}
			d.mu.Unlock()
			op, err := updateOf(t, e, "caddy")
			if err == nil || op.State != "rolled_back" || !strings.Contains(op.Error, "validate") {
				t.Fatalf("update: %v (%s %q)", err, op.State, op.Error)
			}
			if !d.saw("compose-caddy.yaml run --rm --no-deps -T --pull=never --entrypoint /bin/sh caddy -c " + validateScript) {
				t.Error("the old image wasn't asked")
			}
			if d.saw(" stop caddy") || d.callIndex([]string{"up -d --no-deps caddy"}, "--dry-run") >= 0 {
				t.Error("something was stopped or made again")
			}
			if c := d.container("caddy"); c != old {
				t.Errorf("caddy changed: %+v", c)
			}
			s := stateOf(t, e, "caddy")
			if oldPasses && (s.State != StateFailed || s.Failed == "") {
				t.Errorf("the old image passes: %+v", s)
			}
			if !oldPasses && (s.State != StateUpdate || s.Reason != string(errCaddyConfig) || s.Failed != "") {
				t.Errorf("both refuse: %+v", s)
			}
		})
	}
}

// A guard check that fails puts Caddy back and marks the image; one that
// can't tell (Tinyauth doesn't answer) puts it back with that reason and
// leaves the entry update: a Tinyauth outage never marks a good Caddy bad. The
// put-back's own probe is the summary route alone.
func TestCaddysGuardChecksFailOrCantTell(t *testing.T) {
	for _, cantTell := range []bool{false, true} {
		t.Run(map[bool]string{false: "a guard fails", true: "Tinyauth doesn't answer"}[cantTell], func(t *testing.T) {
			e, d, p, _ := plumbingFixture(t, "caddy")
			// From the new Caddy's start on: rule 4.1 saw it all answer.
			var after atomic.Bool
			d.onUp = func([]string) { after.Store(true) }
			p.mu.Lock()
			if cantTell {
				p.answer = func(addr, path string) error {
					if after.Load() && addr == "127.0.0.1:3010" {
						return errors.New("connection refused")
					}
					return nil
				}
			} else {
				p.guard = func(host, path string) error {
					if after.Load() && path == "/API/SUMMARY" {
						return errors.New("answered 200 without asking for the Tinyauth login")
					}
					return nil
				}
			}
			p.mu.Unlock()
			op, err := updateOf(t, e, "caddy")
			if err == nil || op.State != "rolled_back" {
				t.Fatalf("update: %v (%s %s)", err, op.State, op.Error)
			}
			if c := d.container("caddy"); c.id == iid("e") || !c.running {
				t.Errorf("caddy after the put-back: %+v", c)
			}
			s := stateOf(t, e, "caddy")
			if cantTell && (s.State != StateUpdate || s.Failed != "" || !strings.Contains(s.Reason, "couldn't tell")) {
				t.Errorf("can't tell: %+v", s)
			}
			if !cantTell && s.State != StateFailed {
				t.Errorf("a guard failing: %+v", s)
			}
		})
	}
}

// Tinyauth: its health path on 127.0.0.1:3010 (host network: no published
// port), the guard checks through Caddy, and the page's local-users check,
// run again before the op ends and handed to the gate. A page on before and
// off after is a failure, put back; off before doesn't count; can't tell
// puts it back with that reason, the entry left update. After a put-back the
// check runs once more, so the failed version's answer doesn't keep the page
// off for an hour.
func TestTinyauthsUpdateChecksTheGateBeforeAndAfter(t *testing.T) {
	for name, c := range map[string]struct {
		states []GateState
		state  string // the op's
		entry  string
		checks int // the gate's CheckNow calls
	}{
		"on, then on":          {[]GateState{GateOn, GateOn}, "done", StateCurrent, 2},
		"on, then off":         {[]GateState{GateOn, GateOff, GateOn}, "rolled_back", StateFailed, 3},
		"on, then can't tell":  {[]GateState{GateOn, GateCantTell, GateOn}, "rolled_back", StateUpdate, 3},
		"off before and after": {[]GateState{GateOff, GateOff}, "done", StateCurrent, 2},
		// The decision log's row: can't tell before doesn't count, as off
		// before doesn't (the update can't have changed what an earlier
		// check couldn't read).
		"can't tell, then off": {[]GateState{GateCantTell, GateOff}, "done", StateCurrent, 2},
	} {
		t.Run(name, func(t *testing.T) {
			e, d, p, g := plumbingFixture(t, "tinyauth")
			g.states = c.states
			d.onUp = func([]string) {
				if !g.isSuspended() {
					t.Error("the page was open while a Tinyauth container was coming up")
				}
			}
			op, _ := updateOf(t, e, "tinyauth")
			if op.State != c.state {
				t.Fatalf("update: %s (%s)", op.State, op.Error)
			}
			if s := stateOf(t, e, "tinyauth"); s.State != c.entry {
				t.Errorf("the list after it: %+v", s)
			}
			if n := g.count(); n != c.checks {
				t.Errorf("the gate was checked %d times, want %d", n, c.checks)
			}
			if g.isSuspended() {
				t.Error("the operation finished without restoring normal gate checks")
			}
			p.askedAll(t, append([]string{"127.0.0.1:3010/api/healthz", "https://store.example.com/api/summary"}, guardedAsks()...)...)
		})
	}
}

// Each guarded address, failing alone once the new version runs, fails the
// update (Caddy's and Tinyauth's): put back, the image marked failed last
// time, the address named. So a new Caddy that changes its directive order or
// matcher handling (the stack's domain's matcher-scoped forward_auth ahead of
// its handle blocks) is put back, even while the Store page's host, whose
// forward_auth is inside an explicit route, still asks for the login.
func TestEachGuardedAddressFailingFailsTheUpdate(t *testing.T) {
	for _, entry := range []string{"caddy", "tinyauth"} {
		for _, u := range theGuardedURLs {
			t.Run(entry+" "+u, func(t *testing.T) {
				e, d, p, _ := plumbingFixture(t, entry)
				// From the new version's start on: rule 4.1 saw it all guarded.
				var after atomic.Bool
				d.onUp = func([]string) { after.Store(true) }
				p.mu.Lock()
				p.guard = func(host, path string) error {
					if after.Load() && "https://"+host+path == u {
						return errors.New("answered 200 without asking for the Tinyauth login")
					}
					return nil
				}
				p.mu.Unlock()
				op, err := updateOf(t, e, entry)
				if err == nil || op.State != "rolled_back" || !strings.Contains(op.Error, u+" doesn't ask for Tinyauth's login") {
					t.Fatalf("update: %v (%s %q)", err, op.State, op.Error)
				}
				if s := stateOf(t, e, entry); s.State != StateFailed {
					t.Errorf("the list after it: %+v", s)
				}
			})
		}
	}
}

// A Tinyauth update the engine went down during is put back by the start-up
// recover, which hands the gate its check afterwards.
func TestATinyauthPutBackAtStartReachesTheGate(t *testing.T) {
	e, d, _, g := plumbingFixture(t, "tinyauth")
	e.crash = func(step string) bool { return step == "phase probing" }
	if _, err := updateOf(t, e, "tinyauth"); !errors.Is(err, errCrash) {
		t.Fatalf("update: %v", err)
	}
	if !g.isSuspended() {
		t.Fatal("the page was open during an interrupted update")
	}
	e.crash = nil
	before := g.count()
	if errs := e.RecoverAtStart(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	if g.count() <= before {
		t.Error("the start-up put-back didn't check the gate")
	}
	if g.isSuspended() {
		t.Error("normal gate checks didn't resume after recovery")
	}
	if c := d.container("tinyauth"); c.id == iid("e") || !c.running {
		t.Errorf("tinyauth: %+v", c)
	}
}

func TestAnUnresolvedTinyauthPutBackKeepsThePageClosedAfterRestart(t *testing.T) {
	e, _, _, g := plumbingFixture(t, "tinyauth")
	op, err := e.newOp("update", "tinyauth", catalog.Settings{}, Root)
	must(t, err)
	entry, _, err := e.Entry("tinyauth")
	must(t, err)
	op.Update = &UpdateRun{Entry: entry}
	op.State = "rollback_failed"
	must(t, e.save(op))
	corrupt, err := e.newOp("update", "homepage", catalog.Settings{}, Root)
	must(t, err)
	file := filepath.Join(e.journalDir(), corrupt.ID, "op.json")
	must(t, os.WriteFile(file, []byte("{"), 0o600))
	if errs := e.RecoverAtStart(context.Background()); len(errs) != 1 || !g.journalUnreadable {
		t.Fatalf("startup with a corrupt journal: %v, blocked: %v", errs, g.journalUnreadable)
	}
	must(t, os.Remove(file))
	if errs := e.RecoverAtStart(context.Background()); len(errs) != 1 || !g.isSuspended() {
		t.Fatalf("start with an unresolved Tinyauth update: %v, page closed: %v", errs, g.isSuspended())
	}
	if g.journalUnreadable {
		t.Error("the repaired journal still blocks the gate after recovery")
	}
	must(t, e.Abandon(op.ID, "handled by the operator"))
	if g.isSuspended() {
		t.Error("explicit abandonment did not resume normal gate checks")
	}
}

func TestAPlumbingDependencyCanDropDuringAGuardedRequest(t *testing.T) {
	for _, entry := range []string{"caddy", "tinyauth"} {
		t.Run(entry, func(t *testing.T) {
			e, d, p, _ := plumbingFixture(t, entry)
			var active, authDown atomic.Bool
			d.onUp = func([]string) { active.Store(true) }
			p.answer = func(addr, _ string) error {
				if addr == "127.0.0.1:3010" && authDown.Load() {
					return errors.New("connection refused")
				}
				return nil
			}
			p.guard = func(_, _ string) error {
				if !active.Load() {
					return nil
				}
				if entry == "caddy" {
					authDown.Store(true)
					return errors.New("answered 502 without asking for Tinyauth's login")
				}
				return ErrGuardUnavailable
			}
			op, err := updateOf(t, e, entry)
			if err == nil || op.State != "rolled_back" || !strings.Contains(op.Error, "couldn't tell") {
				t.Fatalf("update: %v (%s %q)", err, op.State, op.Error)
			}
			if s := stateOf(t, e, entry); s.State != StateUpdate || s.Failed != "" {
				t.Fatalf("the candidate was blamed for the dependency's outage: %+v", s)
			}
		})
	}
}

// wg-easy: its web port, published on 127.0.0.1:51821, answers (any of its
// front page's answers: it sends a visitor to its login).
func TestWgEasysUpdateAsksItsWebPort(t *testing.T) {
	e, _, p, _ := plumbingFixture(t, "wg-easy")
	op, err := updateOf(t, e, "wg-easy")
	if err != nil || op.State != "done" {
		t.Fatalf("update: %v (%s %s)", err, op.State, op.Error)
	}
	if !strings.Contains(p.asked(), "front 127.0.0.1:51821") {
		t.Errorf("it didn't ask wg-easy's web port: %s", p.asked())
	}
}

// The monitoring entries: running and not restarted for 60 s (here 10 ms).
// AutoKuma put back after its new version ran says its monitors were made
// again, their history lost.
func TestMonitoringEntriesUpdateAndAutoKumasPutBackSaysSo(t *testing.T) {
	e, _, _, _ := plumbingFixture(t, "diun")
	if op, err := updateOf(t, e, "diun"); err != nil || op.State != "done" {
		t.Fatalf("diun: %v (%s %s)", err, op.State, op.Error)
	}
	e, d, _, _ := plumbingFixture(t, "autokuma")
	d.onUp = func(svcs []string) {
		c := d.containers["autokuma"]
		if c.id == iid("e") {
			c.running = false // the new AutoKuma exits at once
			d.containers["autokuma"] = c
		}
	}
	op, err := updateOf(t, e, "autokuma")
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("autokuma: %v (%s)", err, op.State)
	}
	if !strings.Contains(strings.Join(op.Warnings, " "), "history") {
		t.Errorf("its warnings: %q", op.Warnings)
	}
}

// Apply-settings takes them too now (wg-easy's runbook applies its settings
// before its first update).
func TestApplySettingsTakesPlumbingNow(t *testing.T) {
	e, d, _, _ := plumbingFixture(t, "wg-easy")
	d.mu.Lock()
	d.hashes["wg-easy"] = hh("d")
	d.mu.Unlock()
	op, err := e.ApplySettings(context.Background(), "wg-easy", Root, nil)
	if err != nil || op.State != "done" || len(op.Warnings) != 0 {
		t.Fatalf("apply-settings: %v (%s %q)", err, op.State, op.Warnings)
	}
	if !stateOf(t, e, "wg-easy").FirstUpdateRequired {
		t.Error("applying settings counted as wg-easy's first image update")
	}
}

// Rule 4.1 for plumbing, before anything is journaled: Caddy isn't updated
// while Tinyauth doesn't answer now (its guard checks couldn't tell), nor
// while a guarded path isn't guarded now; Tinyauth isn't updated without the
// page's check to judge it by.
func TestPlumbingRefusesBeforeAnythingIsJournaled(t *testing.T) {
	for name, c := range map[string]struct {
		entry string
		set   func(e *Engine, p *updProbe)
		want  string
	}{
		"Caddy while Tinyauth doesn't answer": {"caddy", func(_ *Engine, p *updProbe) {
			p.answer = func(addr, _ string) error {
				if addr == "127.0.0.1:3010" {
					return errors.New("connection refused")
				}
				return nil
			}
		}, "isn't answering now"},
		"Caddy while a path isn't guarded now": {"caddy", func(_ *Engine, p *updProbe) {
			p.guard = func(_, path string) error {
				if path == "/api/summary?x" {
					return errors.New("answered 200 without asking for the Tinyauth login")
				}
				return nil
			}
		}, "isn't answering now"},
		"Tinyauth without the page's check": {"tinyauth", func(e *Engine, _ *updProbe) { e.Gate = nil }, "page's check"},
	} {
		t.Run(name, func(t *testing.T) {
			e, d, p, _ := plumbingFixture(t, c.entry)
			c.set(e, p)
			before := len(d.calls)
			op, err := updateOf(t, e, c.entry)
			if err == nil || !strings.Contains(err.Error(), c.want) || op.ID != "" {
				t.Fatalf("update: %v (%+v)", err, op)
			}
			if n := len(updateOps(t, e)); n != 0 {
				t.Errorf("%d ops journaled", n)
			}
			d.mu.Lock()
			for _, call := range d.calls[before:] {
				if strings.Contains(call, " tag ") || strings.Contains(call, " stop ") || strings.Contains(call, " run ") {
					t.Errorf("it changed something: %s", call)
				}
			}
			d.mu.Unlock()
		})
	}
}

// A Tinyauth update can't be judged while Caddy doesn't answer: put back
// with that reason, the entry left update, never failed last time (a Caddy
// outage never marks a good Tinyauth bad). Its put-back's probe is its health
// path alone, so it still ends rolled_back.
func TestATinyauthUpdateCantTellWhileCaddyDoesntAnswer(t *testing.T) {
	e, d, p, _ := plumbingFixture(t, "tinyauth")
	var after atomic.Bool
	d.onUp = func([]string) { after.Store(true) }
	p.answer = func(addr, _ string) error {
		if after.Load() && strings.HasPrefix(addr, "https://") {
			return errors.New("connection refused")
		}
		return nil
	}
	op, err := updateOf(t, e, "tinyauth")
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("update: %v (%s %s)", err, op.State, op.Error)
	}
	if s := stateOf(t, e, "tinyauth"); s.State != StateUpdate || s.Failed != "" || !strings.Contains(s.Reason, "couldn't tell") {
		t.Errorf("the list after it: %+v", s)
	}
}

// An engine stop while the guard checks run isn't the new version's fault:
// whatever the checks found then, the update is put back (or left to
// recover) with the entry `update`, never failed last time.
func TestAStopDuringTheGuardChecksDoesntMarkTheImage(t *testing.T) {
	e, d, p, _ := plumbingFixture(t, "caddy")
	stop := make(chan struct{})
	e.Stopping = stop
	var after atomic.Bool
	d.onUp = func([]string) { after.Store(true) }
	var once sync.Once
	p.mu.Lock()
	p.guard = func(_, path string) error {
		if after.Load() && path == "/API/SUMMARY" {
			once.Do(func() { close(stop) }) // the engine stops while it's asked
			return errors.New("connection reset: Caddy is stopping")
		}
		return nil
	}
	p.mu.Unlock()
	op, err := updateOf(t, e, "caddy")
	if err == nil {
		t.Fatalf("update: %s", op.State)
	}
	e.Stopping = nil
	if got, _, _ := e.OpByID(op.ID); got.State == "running" {
		if errs := e.Recover(context.Background()); len(errs) != 0 {
			t.Fatalf("recover: %v", errs)
		}
	}
	if got, _, _ := e.OpByID(op.ID); got.State != "rolled_back" {
		t.Fatalf("the op ends %s (%s)", got.State, got.Error)
	}
	if s := stateOf(t, e, "caddy"); s.State != StateUpdate || s.Failed != "" {
		t.Errorf("a stop isn't the image's fault: %+v", s)
	}
}

// Tinyauth's own health path, asked first by the guard checks, not answering
// there (after the new Tinyauth answered its probe) is "can't tell" today, for
// Tinyauth's update as for Caddy's: put back with those words, the entry left
// update, never failed last time.
func TestTinyauthNotAnsweringInTheGuardChecksCantTell(t *testing.T) {
	e, d, p, _ := plumbingFixture(t, "tinyauth")
	var after atomic.Bool
	var asks atomic.Int32
	d.onUp = func([]string) { after.Store(true) }
	p.mu.Lock()
	p.answer = func(addr, _ string) error {
		// The new Tinyauth answers its probe's first ask, then not the guard
		// checks' (and the old one, put back, answers again).
		if after.Load() && addr == "127.0.0.1:3010" && asks.Add(1) == 2 {
			return errors.New("connection refused")
		}
		return nil
	}
	p.mu.Unlock()
	op, err := updateOf(t, e, "tinyauth")
	if err == nil || op.State != "rolled_back" || !strings.Contains(op.Error, "Tinyauth didn't answer on 127.0.0.1:3010") {
		t.Fatalf("update: %v (%s %q)", err, op.State, op.Error)
	}
	if s := stateOf(t, e, "tinyauth"); s.State != StateUpdate || s.Failed != "" || !strings.Contains(s.Reason, "couldn't tell") {
		t.Errorf("the list after it: %+v", s)
	}
}

// applyPlumbing runs apply-settings of entry (Caddy or Tinyauth), whose
// settings read changed.
func applyPlumbing(t *testing.T, e *Engine, d *updDocker, entry string) Op {
	t.Helper()
	d.mu.Lock()
	d.hashes[entry] = hh("d")
	d.mu.Unlock()
	op, err := e.ApplySettings(context.Background(), entry, Root, nil)
	if err != nil || op.State != "done" {
		t.Fatalf("apply-settings: %v (%s %q)", err, op.State, op.Warnings)
	}
	return op
}

// Apply-settings of Tinyauth runs the guard checks and the Store page's
// check, handed to the gate, once it answers: what the check finds is a
// warning, and the op ends done whatever it says (apply-settings has nothing
// to put back).
func TestApplySettingsOfTinyauthChecksTheGuardsAndTheGate(t *testing.T) {
	for name, c := range map[string]struct {
		gate GateState
		warn string // "" for none
	}{
		"on":         {GateOn, ""},
		"off":        {GateOff, "finds an OAuth or LDAP setting or a config file in Tinyauth now"},
		"can't tell": {GateCantTell, "couldn't read Tinyauth's settings now"},
	} {
		t.Run(name, func(t *testing.T) {
			e, d, p, g := plumbingFixture(t, "tinyauth")
			g.states = []GateState{c.gate}
			d.onUp = func([]string) {
				if !g.isSuspended() {
					t.Error("the page was open while Tinyauth's settings were taking effect")
				}
			}
			d.preStart = func(string) {
				if !g.isSuspended() {
					t.Error("the page was open when Docker started Tinyauth with its new settings")
				}
			}
			before := g.count()
			op := applyPlumbing(t, e, d, "tinyauth")
			if n := g.count() - before; n != 1 {
				t.Errorf("the gate was checked %d times, want 1", n)
			}
			if g.isSuspended() {
				t.Error("apply-settings finished without restoring normal gate checks")
			}
			p.askedAll(t, append([]string{"127.0.0.1:3010/api/healthz", "https://store.example.com/api/summary"}, guardedAsks()...)...)
			warnings := strings.Join(op.Warnings, " | ")
			if c.warn == "" && warnings != "" || c.warn != "" && !strings.Contains(warnings, c.warn) {
				t.Errorf("its warnings: %q", op.Warnings)
			}
		})
	}
}

func TestRecoveringTinyauthChecksTheGateAfterStartingTheExistingContainer(t *testing.T) {
	e, d, _, g := plumbingFixture(t, "tinyauth")
	d.hashes["tinyauth"] = hh("d")
	e.crash = func(step string) bool { return step == "made tinyauth's containers with their new settings" }
	op, err := e.ApplySettings(context.Background(), "tinyauth", Root, nil)
	if !errors.Is(err, errCrash) || !g.isSuspended() {
		t.Fatalf("interrupted apply-settings: %v, page closed: %v", err, g.isSuspended())
	}
	e.crash = nil
	d.dryExtra = "unexpected dry-run output\n" // settings_up uses the verified existing container
	c := d.containers["tinyauth"]
	c.running = false
	d.containers["tinyauth"] = c
	startWhileClosed := false
	d.preStart = func(string) { startWhileClosed = g.isSuspended() }
	g.states = []GateState{GateOff}
	if errs := e.RecoverAtStart(context.Background()); len(errs) != 0 {
		t.Fatalf("recovery: %v", errs)
	}
	if !startWhileClosed || g.isSuspended() || g.count() != 1 {
		t.Fatalf("fallback: started closed=%v, still suspended=%v, %d checks", startWhileClosed, g.isSuspended(), g.count())
	}
	got, _, err := e.OpByID(op.ID)
	must(t, err)
	if got.State != "done" || !strings.Contains(strings.Join(got.Warnings, " "), "the page is off") {
		t.Fatalf("recovered apply-settings: %s %q", got.State, got.Warnings)
	}
}

// Apply-settings of Caddy runs the guard checks once it answers: one that
// fails is a warning, and the op ends done. The page's check isn't run for
// it.
func TestApplySettingsOfCaddyWarnsWhenAGuardFails(t *testing.T) {
	e, d, p, g := plumbingFixture(t, "caddy")
	p.mu.Lock()
	p.guard = func(host, path string) error {
		if host == "example.com" && path == "/sonarr/" {
			return errors.New("answered 200 without asking for the Tinyauth login")
		}
		return nil
	}
	p.mu.Unlock()
	before := g.count()
	op := applyPlumbing(t, e, d, "caddy")
	if w := strings.Join(op.Warnings, " | "); !strings.Contains(w, "after its settings were applied: https://example.com/sonarr/ doesn't ask for Tinyauth's login") {
		t.Errorf("its warnings: %q", op.Warnings)
	}
	if n := g.count() - before; n != 0 {
		t.Errorf("the gate was checked %d times for Caddy", n)
	}
}

// validateFixture is plumbingFixture for Caddy, with each validate answered by
// answer (old: the run names the old image), and what it reports: whether the
// old image was asked, and whether nothing was stopped or made again.
func validateFixture(t *testing.T, answer func(ctx context.Context, old bool) (string, error, bool)) (*Engine, *updDocker, *atomic.Bool) {
	t.Helper()
	e, d, _, _ := plumbingFixture(t, "caddy")
	var oldAsked atomic.Bool
	oldImage := d.container("caddy").id
	d.mu.Lock()
	d.validate = func(ctx context.Context, image string) (string, error, bool) {
		old := image == oldImage
		if old {
			oldAsked.Store(true)
		} else if image != iid("e") {
			t.Errorf("validate used an unexpected image %q", image)
		}
		return answer(ctx, old)
	}
	d.mu.Unlock()
	return e, d, &oldAsked
}

func nothingStopped(t *testing.T, d *updDocker, old updContainer) {
	t.Helper()
	if d.saw(" stop caddy") || d.callIndex([]string{"up -d --no-deps caddy"}, "--dry-run") >= 0 {
		t.Error("something was stopped or made again")
	}
	if c := d.container("caddy"); c != old {
		t.Errorf("caddy changed: %+v", c)
	}
}

// A validate that doesn't end with its script's refusal status (Docker or
// compose not run, a command killed, compose's or the docker CLI's own error,
// an image with no /bin/sh, any other status) can't tell whether the image
// takes the config: put back with nothing stopped, the entry left update with
// those words, never failed last time, whatever the old image would say (PR
// #54's review: an error on the first run followed by a pass on the second
// marked a good Caddy failed).
func TestACaddyValidateThatCantTellLeavesTheEntryUpdate(t *testing.T) {
	for name, c := range map[string]struct {
		first, second error // the new image's validate, the old one's
		oldAsked      bool
	}{
		"no exit status":                      {errors.New("exec: \"docker\": executable file not found in $PATH"), nil, false},
		"killed":                              {exitStatus(-1), nil, false},
		"compose's own error, or no /bin/sh":  {exitStatus(1), nil, false},
		"the docker CLI's own error":          {exitStatus(125), nil, false},
		"another exit status":                 {exitStatus(3), nil, false},
		"the new refuses, the old can't tell": {exitStatus(validateRefused), exitStatus(1), true},
	} {
		t.Run(name, func(t *testing.T) {
			e, d, oldAsked := validateFixture(t, func(_ context.Context, old bool) (string, error, bool) {
				if old {
					return "", c.second, true
				}
				return "", c.first, true
			})
			old := d.container("caddy")
			op, err := updateOf(t, e, "caddy")
			if err == nil || op.State != "rolled_back" || !strings.Contains(op.Error, "couldn't tell whether Caddy's config validates") {
				t.Fatalf("update: %v (%s %q)", err, op.State, op.Error)
			}
			if oldAsked.Load() != c.oldAsked {
				t.Errorf("the old image asked: %v", oldAsked.Load())
			}
			nothingStopped(t, d, old)
			if s := stateOf(t, e, "caddy"); s.State != StateUpdate || s.Failed != "" || !strings.Contains(s.Reason, "couldn't tell whether Caddy's config validates") {
				t.Errorf("the list after it: %+v", s)
			}
		})
	}
}

// Each validate is bounded (ValidateTimeout, 2 minutes on the server): one
// that hangs is cut short and can't tell, whatever its killed command
// reports (a signal's -1, or a status of its own), so a hung validate never
// holds the update, or a stop, until compose's own 15 minutes.
func TestAHungCaddyValidateIsCutShort(t *testing.T) {
	for _, killed := range []exitStatus{-1, validateRefused} {
		t.Run(killed.Error(), func(t *testing.T) {
			var cut atomic.Bool
			e, d, oldAsked := validateFixture(t, func(ctx context.Context, _ bool) (string, error, bool) {
				select {
				case <-ctx.Done():
					cut.Store(true)
					return "", killed, true
				case <-time.After(5 * time.Second):
					return "Valid configuration\n", nil, true // never cut short
				}
			})
			e.ValidateTimeout = 50 * time.Millisecond
			old := d.container("caddy")
			op, err := updateOf(t, e, "caddy")
			if err == nil || op.State != "rolled_back" || !cut.Load() {
				t.Fatalf("update: %v (%s %q), cut short: %v", err, op.State, op.Error, cut.Load())
			}
			if oldAsked.Load() {
				t.Error("the old image was asked after a validate that couldn't tell")
			}
			nothingStopped(t, d, old)
			if s := stateOf(t, e, "caddy"); s.State != StateUpdate || s.Failed != "" || !strings.Contains(s.Reason, "couldn't tell whether Caddy's config validates") {
				t.Errorf("the list after it: %+v", s)
			}
		})
	}
}

// An engine stop cuts a validate short (it runs through untilStopping), and
// the update is put back for the stop: the entry left update, without the
// validate's words, the old image never asked.
func TestAStopCutsACaddyValidateShort(t *testing.T) {
	stop := make(chan struct{})
	var cut atomic.Bool
	e, d, oldAsked := validateFixture(t, func(ctx context.Context, _ bool) (string, error, bool) {
		close(stop) // the engine stops while Caddy's config is validated
		select {
		case <-ctx.Done():
			cut.Store(true)
			return "", exitStatus(-1), true
		case <-time.After(5 * time.Second):
			return "", exitStatus(validateRefused), true
		}
	})
	e.Stopping, e.ValidateTimeout = stop, time.Minute
	old := d.container("caddy")
	op, err := updateOf(t, e, "caddy")
	if err == nil {
		t.Fatalf("update: %s", op.State)
	}
	if !cut.Load() {
		t.Error("the stop didn't cut the validate short")
	}
	assertStoppedValidate(t, e, d, op, old, oldAsked)
}

// The stop check after the new image's validate: a stop during it puts the
// update back for the stop, even when that validate ended with a refusal of
// its own, so the old image isn't asked and nothing is marked or worded.
func TestAStopDuringACaddyValidateThatRefusesAsksNoMore(t *testing.T) {
	stop := make(chan struct{})
	e, d, oldAsked := validateFixture(t, func(_ context.Context, old bool) (string, error, bool) {
		if !old {
			close(stop)
			return "Error: adapting config using caddyfile: something", exitStatus(validateRefused), true
		}
		return "Valid configuration\n", nil, true
	})
	e.Stopping = stop
	old := d.container("caddy")
	op, err := updateOf(t, e, "caddy")
	if err == nil {
		t.Fatalf("update: %s", op.State)
	}
	assertStoppedValidate(t, e, d, op, old, oldAsked)
}

func assertStoppedValidate(t *testing.T, e *Engine, d *updDocker, op Op, old updContainer, oldAsked *atomic.Bool) {
	t.Helper()
	e.Stopping = nil
	if oldAsked.Load() {
		t.Error("the old image was asked once the engine was stopping")
	}
	if got, _, _ := e.OpByID(op.ID); got.State == "running" {
		if errs := e.Recover(context.Background()); len(errs) != 0 {
			t.Fatalf("recover: %v", errs)
		}
	}
	if got, _, _ := e.OpByID(op.ID); got.State != "rolled_back" {
		t.Fatalf("the op ends %s (%s)", got.State, got.Error)
	}
	nothingStopped(t, d, old)
	if s := stateOf(t, e, "caddy"); s.State != StateUpdate || s.Failed != "" || strings.Contains(s.Reason, "validate") {
		t.Errorf("a stop isn't the image's fault, nor the config's: %+v", s)
	}
}

// The validate's shell script (Ronnie, Dec 8) maps caddy validate's own
// refusal, its exit status 1, to validateRefused, a status compose and the
// docker CLI never give for their own errors, and leaves every other status
// as it was: 0 passes, and caddy missing (the shell's 127), a panic (2) or a
// kill (137) stay can't tell. Run here by the host's /bin/sh with a fake
// caddy on the PATH; the real-Docker test runs it in Alpine's.
func TestTheCaddyValidateScriptMapsOnlyCaddysRefusal(t *testing.T) {
	if validateRefused == 1 || validateRefused == 2 || validateRefused >= 125 {
		t.Fatalf("validateRefused %d is a status compose, the docker CLI or a shell gives", validateRefused)
	}
	for _, c := range []struct {
		caddy string // the fake caddy's body; "" for none on the PATH
		want  int
	}{
		{"exit 0", 0},
		{"exit 1", validateRefused},
		{"exit 2", 2},
		{"exit 3", 3},
		{"kill -9 $$", 137},
		{"", 127},
	} {
		dir := t.TempDir()
		if c.caddy != "" {
			must(t, os.WriteFile(filepath.Join(dir, "caddy"), []byte("#!/bin/sh\n"+c.caddy+"\n"), 0o755))
		}
		cmd := exec.Command("/bin/sh", "-c", validateScript)
		cmd.Env = []string{"PATH=" + dir}
		err := cmd.Run()
		got := 0
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			got = ee.ExitCode()
		} else if err != nil {
			t.Fatalf("%q: %v", c.caddy, err)
		}
		if got != c.want {
			t.Errorf("caddy %q: the script exits %d, want %d", c.caddy, got, c.want)
		}
	}
	if !strings.HasPrefix(validateScript, "caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile;") {
		t.Errorf("the script doesn't run setup.sh's validate first: %q", validateScript)
	}
}
