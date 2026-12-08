package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Container updates 1.3: Caddy, Tinyauth, wg-easy and the monitoring entries,
// against the fake Docker.

// fakeGate is the Store page's Tinyauth check as the engine sees it: each
// CheckNow answers the next of states (the last one stays).
type fakeGate struct {
	mu     sync.Mutex
	states []GateState
	calls  int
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

// Caddy (rule 4.5): its config validated with the candidate on its tag while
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
	validate := d.callIndex([]string{"run --rm --no-deps -T --pull=never caddy caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile"}, "")
	up := d.callIndex([]string{"up -d --no-deps caddy"}, "--dry-run")
	if tag < 0 || validate < tag || up < validate {
		t.Errorf("the tag, the validate and the recreate: %d, %d, %d", tag, validate, up)
	}
	if d.saw("compose-caddy.yaml run") {
		t.Error("the first validate names a scratch override (it should use the candidate on the tag)")
	}
	asked := p.asked()
	for _, want := range []string{"https://store.example.com/api/summary", "127.0.0.1:3010/api/healthcheck",
		"guarded https://store.example.com/", "guarded https://store.example.com/API/SUMMARY", "guarded https://store.example.com/api/summary?x"} {
		if !strings.Contains(asked, want) {
			t.Errorf("it didn't ask %s: %s", want, asked)
		}
	}
	if s := stateOf(t, e, "caddy"); s.State != StateCurrent {
		t.Errorf("the list after it: %+v", s)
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
			if !d.saw("compose-caddy.yaml run --rm --no-deps -T --pull=never caddy caddy validate") {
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
	} {
		t.Run(name, func(t *testing.T) {
			e, _, p, g := plumbingFixture(t, "tinyauth")
			g.states = c.states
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
			asked := p.asked()
			for _, want := range []string{"127.0.0.1:3010/api/healthcheck", "https://store.example.com/api/summary", "guarded https://store.example.com/"} {
				if !strings.Contains(asked, want) {
					t.Errorf("it didn't ask %s: %s", want, asked)
				}
			}
		})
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
	e.crash = nil
	before := g.count()
	if errs := e.RecoverAtStart(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	if g.count() <= before {
		t.Error("the start-up put-back didn't check the gate")
	}
	if c := d.container("tinyauth"); c.id == iid("e") || !c.running {
		t.Errorf("tinyauth: %+v", c)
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
