package engine

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// Container updates 1.2b: apply-settings (rule 3) against the fake Docker.

// applyFixture is updFixture with a prober and short waits, and Homepage's
// compose settings changed by hand since its container was made, as the
// check reads it.
func applyFixture(t *testing.T) (e *Engine, d *updDocker, p *updProbe) {
	t.Helper()
	e, d, _ = updFixture(t)
	p = &updProbe{}
	e.Probe = p
	e.Poll, e.HealthTimeout, e.RunningFor = time.Millisecond, 100*time.Millisecond, 10*time.Millisecond
	d.ports = map[string]string{"homepage": `{"3000/tcp":[{"HostIp":"0.0.0.0","HostPort":"3000"}]}`}
	d.hashes["homepage"] = hh("d")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "homepage"); s.State != StateSettings {
		t.Fatalf("homepage: %+v", s)
	}
	return e, d, p
}

func applyOps(t *testing.T, e *Engine) []*Op {
	t.Helper()
	ops, err := e.ops()
	if err != nil {
		t.Fatal(err)
	}
	var out []*Op
	for _, op := range ops {
		if op.Kind == "apply_settings" {
			out = append(out, op)
		}
	}
	return out
}

func TestApplySettingsMakesTheContainerWithItsNewSettings(t *testing.T) {
	e, d, p := applyFixture(t)
	old := d.container("homepage")
	op, err := e.ApplySettings(context.Background(), "homepage", Root, nil)
	if err != nil || op.State != "done" || len(op.Warnings) != 0 {
		t.Fatalf("apply-settings: %v (%s, %q)", err, op.State, op.Warnings)
	}
	c := d.container("homepage")
	if c.hash != hh("d") || !c.running || c.id != old.id || c.cid == old.cid {
		t.Errorf("homepage after it: %+v (was %+v)", c, old)
	}
	// Made from the reference its container was made from, named in the
	// engine's scratch override (never the project's own files), behind the
	// dry run.
	dry := d.callIndex([]string{"up -d --no-deps --dry-run homepage"}, "")
	up := d.callIndex([]string{"up -d --no-deps homepage"}, "--dry-run")
	if dry < 0 || up < 0 || dry > up {
		t.Errorf("the dry run comes before the recreate: %d, %d", dry, up)
	}
	if !d.saw("/compose-homepage.yaml up -d --no-deps homepage") {
		t.Error("the recreate names the scratch override")
	}
	if !d.saw("--pull=never --no-start --no-build") || !d.saw("docker start "+c.inspectID("homepage")) {
		t.Error("compose must leave the container stopped so the engine can inspect and start it by ID")
	}
	if len(op.Undo) != 1 || op.Undo[0].Kind != "settings_up" || op.Undo[0].App != "homepage" {
		t.Errorf("its undo: %+v", op.Undo)
	}
	if op.Apply == nil || op.Apply.Made != "example.com/homepage:latest" || op.Apply.Running != old.id {
		t.Fatalf("its record: %+v", op.Apply)
	}
	if name := "--project-name " + op.Apply.Project; d.count(name+" -f", " config ") < 2 {
		t.Error("both the dry run and recreate must use the verified project name")
	}
	if !strings.Contains(strings.Join(p.calls, " "), "127.0.0.1:3000/api/healthcheck") {
		t.Errorf("Homepage is asked once it's made: %v", p.calls)
	}
	// The list reads the entry again as it is now.
	if s := stateOf(t, e, "homepage"); s.State != StateCurrent {
		t.Errorf("the list after it: %+v", s)
	}
	if err := e.ready(); err != nil {
		t.Errorf("the Store after it: %v", err)
	}
}

func TestApplySettingsRefusesBeforeAnythingIsJournaled(t *testing.T) {
	type refusal struct {
		set  func(e *Engine, d *updDocker)
		name string
		want string
		// noCompose: refused before compose runs at all (rule 9: its
		// settings' hash and its dry run come after).
		noCompose bool
	}
	cases := map[string]refusal{
		"settings unchanged": {
			set:  func(_ *Engine, d *updDocker) { d.hashes["homepage"] = hh("c") },
			want: "its settings haven't changed",
		},
		"its reference names another image": {
			set:  func(_ *Engine, d *updDocker) { d.images["example.com/homepage:latest"] = iid("f") },
			want: "its reference names another image",
		},
		"its container stopped": {
			set: func(_ *Engine, d *updDocker) {
				c := d.containers["homepage"]
				c.running = false
				d.containers["homepage"] = c
			},
			want: "isn't running",
		},
		"its container gone": {
			set:  func(_ *Engine, d *updDocker) { delete(d.containers, "homepage") },
			want: "isn't there",
		},
		"a same-name container from another project": {
			set: func(_ *Engine, d *updDocker) {
				c := d.containers["homepage"]
				c.projectDir = "/other"
				d.containers["homepage"] = c
			},
			want: "isn't from the entry's compose project",
		},
		"a changed project name": {
			set:  func(e *Engine, d *updDocker) { d.projectNames = map[string]string{e.StackDir: "different-project"} },
			want: "project name doesn't match",
		},
		"the dry run shows something else": {
			set:  func(_ *Engine, d *updDocker) { d.dryExtra = " Container socket-proxy Recreate \n" },
			want: "compose's dry run",
		},
		"another compose": {
			set:  func(_ *Engine, d *updDocker) { d.composeVersion = "5.9.0" },
			want: "isn't 5.8.1",
		},
		"its project isn't root's alone": {
			set:       func(e *Engine, _ *updDocker) { e.ownerUID = os.Getuid() + 1 },
			want:      ReasonNotRoots,
			noCompose: true,
		},
		"a pair running two images": {
			set: func(_ *Engine, d *updDocker) {
				d.hashes["sonarr"], d.hashes["sonarr4k"] = hh("d"), hh("d")
				c := d.containers["sonarr4k"]
				c.id = iid("9")
				d.containers["sonarr4k"] = c
			},
			name: "sonarr",
			want: "run different images",
		},
		"not on the list":               {name: "nothing-like-it", want: "isn't on the Store's update list"},
		"caddy before 1.3":              {name: "caddy", want: "comes with a later step"},
		"a monitoring entry before 1.3": {name: "diun", want: "comes with a later step"},
	}
	for option, value := range composeStartupOptions() {
		cases[option] = refusal{set: func(_ *Engine, d *updDocker) {
			d.startOptions = map[string]map[string]any{"homepage": {option: value}}
		}, want: "requires compose startup"}
	}
	for what, c := range cases {
		t.Run(what, func(t *testing.T) {
			e, d, _ := applyFixture(t)
			d.mu.Lock()
			if c.set != nil {
				c.set(e, d)
			}
			d.mu.Unlock()
			name := c.name
			if name == "" {
				name = "homepage"
			}
			before := d.container("homepage")
			d.mu.Lock()
			n := len(d.calls)
			d.mu.Unlock()
			_, err := e.ApplySettings(context.Background(), name, Root, nil)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
			if i := d.callIndexFrom(n, "docker compose"); c.noCompose && i >= 0 {
				t.Errorf("compose ran before the refusal: %q", d.calls[i])
			}
			if ops := applyOps(t, e); len(ops) != 0 {
				t.Errorf("a refusal journaled %d ops", len(ops))
			}
			if d.callIndex([]string{"up -d --no-deps"}, "--dry-run") >= 0 {
				t.Error("a refusal ran compose up")
			}
			if after := d.container("homepage"); after != before {
				t.Errorf("homepage changed: %+v", after)
			}
		})
	}
}

func composeStartupOptions() map[string]any {
	hook := []map[string]string{{"command": "true"}}
	return map[string]any{"pre_start": hook, "post_start": hook, "use_api_socket": true}
}

func TestApplySettingsRefreshesAnEntryBeforeTheFirstCheck(t *testing.T) {
	e, _, _ := applyFixture(t)
	must(t, os.Remove(e.updatesPath()))
	op, err := e.ApplySettings(context.Background(), "homepage", Root, nil)
	if err != nil || op.State != "done" || len(op.Warnings) != 0 {
		t.Fatalf("apply-settings: %v (%s, %q)", err, op.State, op.Warnings)
	}
	u, err := e.readUpdates()
	must(t, err)
	if !u.Checked.IsZero() || len(u.Entries) != 1 || u.Entries[0].Name != "homepage" || u.Entries[0].State != StateCurrent {
		t.Fatalf("the first refresh: %+v", u)
	}
}

// A failed probe keeps the new settings (there's nothing to put back: the
// engine never wrote them) and ends the op done with a warning, never
// rollback_failed, so the Store stays open.
func TestApplySettingsWhoseAppDoesntAnswerEndsDoneWithAWarning(t *testing.T) {
	e, d, p := applyFixture(t)
	p.answer = func(addr, path string) error { return errors.New("500 Internal Server Error") }
	op, err := e.ApplySettings(context.Background(), "homepage", Root, nil)
	if err != nil || op.State != "done" {
		t.Fatalf("apply-settings: %v (%s)", err, op.State)
	}
	if len(op.Warnings) != 1 || !strings.Contains(op.Warnings[0], "didn't answer") {
		t.Errorf("its warnings: %q", op.Warnings)
	}
	if c := d.container("homepage"); c.hash != hh("d") || !c.running {
		t.Errorf("the new settings stay: %+v", c)
	}
	if !op.Undo[0].Done {
		t.Error("its settings_up reads done")
	}
	if err := e.ready(); err != nil {
		t.Errorf("the Store is locked: %v", err)
	}
	if errs := e.Recover(context.Background()); len(errs) != 0 {
		t.Errorf("recover after it: %v", errs)
	}
	if got := applyOps(t, e); len(got) != 1 || got[0].State != "done" {
		t.Errorf("after recover: %+v", got)
	}
}

// A recreate that fails (the old container gone, the new one not made) is
// brought up by settings_up: compose makes the missing container with the
// new settings, and the op ends done with a warning, never rolled_back.
func TestARecreateThatFailsIsBroughtUpBySettingsUp(t *testing.T) {
	e, d, _ := applyFixture(t)
	d.preUp = func([]string) {
		delete(d.containers, "homepage")
		d.failUp = true
		d.preUp = func([]string) { d.failUp = false }
	}
	op, err := e.ApplySettings(context.Background(), "homepage", Root, nil)
	if err != nil || op.State != "done" {
		t.Fatalf("apply-settings: %v (%s, %s)", err, op.State, op.Error)
	}
	if len(op.Warnings) == 0 || !strings.Contains(strings.Join(op.Warnings, " "), "couldn't be made") {
		t.Errorf("its warnings: %q", op.Warnings)
	}
	if c := d.container("homepage"); c.hash != hh("d") || !c.running {
		t.Errorf("homepage: %+v", c)
	}
	if !op.Undo[0].Done {
		t.Error("its settings_up reads done")
	}
}

func TestApplySettingsNeverStartsAContainerMadeAfterTheTagMoved(t *testing.T) {
	for _, recovery := range []bool{false, true} {
		t.Run(map[bool]string{false: "live", true: "recover"}[recovery], func(t *testing.T) {
			var e *Engine
			var d *updDocker
			var op Op
			if recovery {
				e, d, _, op = crashedApply(t, false)
			} else {
				e, d, _ = applyFixture(t)
			}
			// The tag moves after the last daemon read of its image, when
			// Compose is about to make the container.
			d.preUp = func([]string) { d.images["example.com/homepage:latest"] = iid("f") }
			if recovery {
				if errs := e.Recover(context.Background()); len(errs) != 0 {
					t.Fatal(errs)
				}
				op, _, _ = e.OpByID(op.ID)
			} else {
				var err error
				op, err = e.ApplySettings(context.Background(), "homepage", Root, nil)
				must(t, err)
			}
			if op.State != "done" || !strings.Contains(strings.Join(op.Warnings, " "), "another image") {
				t.Fatalf("after apply-settings: %s %q", op.State, op.Warnings)
			}
			if c := d.container("homepage"); c.id != iid("f") || c.running || c.started != "" || d.saw("docker start ") {
				t.Fatalf("the container from the unexpected image was started: %+v", c)
			}
		})
	}
}

func TestApplySettingsBindsComposeToTheVerifiedProject(t *testing.T) {
	e, d, _ := applyFixture(t)
	d.preUp = func([]string) {
		d.projectNames = map[string]string{e.StackDir: "different-project"}
	}
	op, err := e.ApplySettings(context.Background(), "homepage", Root, nil)
	if err != nil || op.State != "done" || !strings.Contains(strings.Join(op.Warnings, " "), "project name doesn't match") {
		t.Fatalf("apply-settings: %v (%s, %q)", err, op.State, op.Warnings)
	}
	if c := d.container("homepage"); c.project != op.Apply.Project || c.running || d.saw("docker start ") {
		t.Fatalf("the moved project name changed the operation's scope: %+v", c)
	}
}

func TestApplySettingsDoesNotStartWhenComposeStartupChangesAfterCreate(t *testing.T) {
	e, d, _ := applyFixture(t)
	d.onUp = func([]string) {
		d.startOptions = map[string]map[string]any{"homepage": {"use_api_socket": true}}
	}
	op, err := e.ApplySettings(context.Background(), "homepage", Root, nil)
	if err != nil || op.State != "done" || !strings.Contains(strings.Join(op.Warnings, " "), "requires compose startup") {
		t.Fatalf("apply-settings: %v (%s, %q)", err, op.State, op.Warnings)
	}
	if c := d.container("homepage"); c.running || d.saw("docker start ") {
		t.Fatalf("raw start bypassed the updated compose startup: %+v", c)
	}
}

// crashedApply leaves an apply-settings op running, as an engine killed
// mid-recreate does: without made, compose's recreate removed the old
// container and the engine died before the new one was made (or settings_up
// ran); with made, it died once the new container was made, before its probe.
func crashedApply(t *testing.T, made bool) (*Engine, *updDocker, *updProbe, Op) {
	t.Helper()
	e, d, p := applyFixture(t)
	if made {
		e.crash = func(step string) bool { return strings.HasPrefix(step, "made homepage's containers") }
	} else {
		d.preUp = func([]string) {
			delete(d.containers, "homepage")
			d.failUp = true
			d.preUp = nil
		}
		e.crashUndo = func(u Undo) bool { return u.Kind == "settings_up" }
	}
	op, err := e.ApplySettings(context.Background(), "homepage", Root, nil)
	if !errors.Is(err, errCrash) || op.State != "running" {
		t.Fatalf("apply-settings: %v (%s)", err, op.State)
	}
	e.crash, e.crashUndo = nil, nil
	d.mu.Lock()
	d.failUp = false
	d.mu.Unlock()
	return e, d, p, op
}

// count is how many calls contain sub and not not.
func (d *updDocker) count(sub, not string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, c := range d.calls {
		if strings.Contains(c, sub) && (not == "" || !strings.Contains(c, not)) {
			n++
		}
	}
	return n
}

func TestACrashMidRecreateIsBroughtUpByRecover(t *testing.T) {
	e, d, _, op := crashedApply(t, false)
	if _, ok := d.containers["homepage"]; ok {
		t.Fatal("the old container should be gone")
	}
	if errs := e.Recover(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	got, _, _ := e.OpByID(op.ID)
	if got.State != "done" {
		t.Fatalf("after recover: %s (%s)", got.State, got.Error)
	}
	if c := d.container("homepage"); c.hash != hh("d") || !c.running {
		t.Errorf("homepage: %+v", c)
	}
	if d.callIndex([]string{"--dry-run homepage"}, "") < 0 {
		t.Error("recover's compose ran without the dry run")
	}
}

// An engine killed mid-recreate leaves what compose 5.8.1's recreate made
// under its temporary name (PR #49's review): settings_up removes it when it
// never started, as a put-back does, so the guard passes and compose makes
// the container. One that has run is left, named in a warning, and the op
// still ends done.
func TestSettingsUpRemovesWhatACutShortRecreateLeft(t *testing.T) {
	const temp = "0123456789ab_homepage"
	for _, c := range []struct {
		name         string
		oldThere     bool
		started      bool
		madeAfter    bool
		tempAfter    bool
		warningAbout string
	}{
		{name: "the old container gone", madeAfter: true},
		{name: "the old container still there", oldThere: true, madeAfter: true},
		{name: "one that has run", oldThere: true, started: true, tempAfter: true, warningAbout: "it has run"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, d, _, op := crashedApply(t, false)
			d.mu.Lock()
			d.temps = map[string]tempContainer{temp: {service: "homepage", dir: e.StackDir, started: c.started}}
			if c.oldThere {
				d.containers["homepage"] = updContainer{image: "example.com/homepage:latest", id: op.Apply.Running, hash: hh("c"), running: true}
			}
			d.mu.Unlock()
			if errs := e.Recover(context.Background()); len(errs) != 0 {
				t.Fatalf("recover: %v", errs)
			}
			got, _, _ := e.OpByID(op.ID)
			if got.State != "done" {
				t.Fatalf("after recover: %s (%s)", got.State, got.Error)
			}
			d.mu.Lock()
			_, tempThere := d.temps[temp]
			d.mu.Unlock()
			if tempThere != c.tempAfter {
				t.Errorf("the temporary container there after: %v", tempThere)
			}
			if after := d.container("homepage"); c.madeAfter && (after.hash != hh("d") || !after.running) {
				t.Errorf("homepage: %+v", after)
			}
			if c.warningAbout != "" && !strings.Contains(strings.Join(got.Warnings, " "), c.warningAbout) {
				t.Errorf("its warnings: %q", got.Warnings)
			}
		})
	}
}

// The op's end reads the entry again as a check does, a download included,
// and an engine stop cuts that short as it cuts a check's (PR #49's review):
// the op still ends done, and the list isn't rewritten with what a cut-short
// read found.
func TestAStopCutsTheEndOfOpReadShort(t *testing.T) {
	e, d, _ := applyFixture(t)
	ref := "example.com/homepage:latest"
	d.mu.Lock()
	d.pulls["example.com/homepage@"+dg("b")] = iid("e")
	d.hangPull = make(chan struct{})
	d.mu.Unlock()
	e.Reg.(*updRegistry).digests[ref] = dg("b")
	stopping := make(chan struct{})
	e.Stopping = stopping
	go func() { <-d.hangPull; close(stopping) }()
	done := make(chan Op, 1)
	go func() {
		op, _ := e.ApplySettings(context.Background(), "homepage", Root, nil)
		done <- op
	}()
	select {
	case op := <-done:
		if op.State != "done" {
			t.Errorf("the op: %s %q", op.State, op.Warnings)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a stop didn't cut the download at the op's end short")
	}
	if s := stateOf(t, e, "homepage"); s.State != StateSettings {
		t.Errorf("the list was rewritten from a cut-short read: %+v", s)
	}
}

// A save of its record that fails is said as an error, never a nil one the
// API would have to word (PR #49's review), and nothing is made again.
func TestApplySettingsWhoseRecordCantBeSavedSaysSo(t *testing.T) {
	e, d, _ := applyFixture(t)
	n := 0
	e.failSave = func(op *Op) error {
		if n++; n == 2 {
			return errors.New("no space left on device")
		}
		return nil
	}
	op, err := e.ApplySettings(context.Background(), "homepage", Root, nil)
	if err == nil || !strings.Contains(err.Error(), "no space left") || strings.Contains(err.Error(), "it worked") {
		t.Fatalf("apply-settings: %v (%s)", err, op.State)
	}
	// It ends done, and the Store takes a new op.
	got, _, _ := e.OpByID(op.ID)
	if got.State != "done" {
		t.Errorf("the op: %s", got.State)
	}
	if err := e.ready(); err != nil {
		t.Errorf("the Store after it: %v", err)
	}
	if d.callIndex([]string{"up -d --no-deps homepage"}, "--dry-run") >= 0 {
		t.Error("something was made again")
	}
}

// settings_up leaves the container alone if it can't read the trusted
// Compose project and verify that a raw start is safe.
func TestSettingsUpRunsNoComposeInAProjectThatIsntRootsAlone(t *testing.T) {
	e, d, _, op := crashedApply(t, true)
	d.mu.Lock()
	c := d.containers["homepage"]
	c.running = false
	d.containers["homepage"] = c
	d.mu.Unlock()
	d.mu.Lock()
	n := len(d.calls)
	d.mu.Unlock()
	starts := d.count("docker start ", "")
	e.ownerUID = os.Getuid() + 1
	if errs := e.Recover(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	got, _, _ := e.OpByID(op.ID)
	if got.State != "done" || !strings.Contains(strings.Join(got.Warnings, " "), ReasonNotRoots) {
		t.Fatalf("after recover: %s %q", got.State, got.Warnings)
	}
	// No compose at all in it, its dry run and version included (PR #49's
	// review: the guard moved before rule 9's check passed the old test).
	if i := d.callIndexFrom(n, "docker compose"); i >= 0 {
		t.Errorf("compose ran in a project that isn't root's alone: %q", d.calls[i])
	}
	if d.count("docker start ", "") != starts || d.container("homepage").running {
		t.Error("the container was started without a verified startup configuration")
	}
}

func TestSettingsUpRefusesChangedProjectBeforeCreatingAMissingContainer(t *testing.T) {
	e, d, _, op := crashedApply(t, false)
	d.projectNames = map[string]string{e.StackDir: "different-project"}
	const temp = "0123456789ab_homepage"
	d.temps = map[string]tempContainer{temp: {service: "homepage", dir: e.StackDir}}
	ups := d.count("up -d --no-deps homepage", "--dry-run")
	if errs := e.Recover(context.Background()); len(errs) != 0 {
		t.Fatal(errs)
	}
	got, _, _ := e.OpByID(op.ID)
	if got.State != "done" || !strings.Contains(strings.Join(got.Warnings, " "), "project name doesn't match") {
		t.Fatalf("after recover: %s %q", got.State, got.Warnings)
	}
	if _, ok := d.temps[temp]; !ok || d.count("up -d --no-deps homepage", "--dry-run") != ups || d.saw("docker start ") {
		t.Fatal("recover changed a container in an unverified Compose project")
	}
}

func TestSettingsUpRefusesRawStartWhenComposeStartupIsRequired(t *testing.T) {
	for option, value := range composeStartupOptions() {
		t.Run(option, func(t *testing.T) {
			e, d, _, op := crashedApply(t, true)
			c := d.container("homepage")
			c.running = false
			d.containers["homepage"] = c
			d.startOptions = map[string]map[string]any{"homepage": {option: value}}
			d.dryExtra = " Container socket-proxy Recreate \n"
			ups := d.count("up -d --no-deps homepage", "--dry-run")
			starts := d.count("docker start ", "")
			if errs := e.Recover(context.Background()); len(errs) != 0 {
				t.Fatal(errs)
			}
			got, _, _ := e.OpByID(op.ID)
			if got.State != "done" || !strings.Contains(strings.Join(got.Warnings, " "), "requires compose startup") {
				t.Fatalf("after recover: %s %q", got.State, got.Warnings)
			}
			if d.count("docker start ", "") != starts || d.count("up -d --no-deps homepage", "--dry-run") != ups || d.container("homepage").running {
				t.Fatal("recovery bypassed Compose startup")
			}
		})
	}
}

func TestSettingsUpInfersLegacyProjectOnlyFromSurvivingContainers(t *testing.T) {
	for _, scenario := range []string{"original container exists", "replacement container exists", "all containers missing"} {
		t.Run(scenario, func(t *testing.T) {
			made := scenario == "replacement container exists"
			e, d, _, op := crashedApply(t, made)
			project := op.Apply.Project
			survives := scenario == "original container exists"
			if survives {
				d.containers["homepage"] = updContainer{image: op.Apply.Made, id: op.Apply.Running, hash: hh("c"), created: op.Started.Add(-time.Minute)}
			} else if made {
				c := d.container("homepage")
				c.running, c.created = false, op.Started.Add(time.Minute)
				d.containers["homepage"] = c
			}
			op.Apply.Project = ""
			must(t, e.save(&op))
			ups := d.count("up -d --no-deps homepage", "--dry-run")
			if errs := e.Recover(context.Background()); len(errs) != 0 {
				t.Fatal(errs)
			}
			got, _, _ := e.OpByID(op.ID)
			if got.State != "done" {
				t.Fatalf("after recover: %s %q", got.State, got.Warnings)
			}
			if survives {
				if got.Apply.Project != project || !d.container("homepage").running || d.count("up -d --no-deps homepage", "--dry-run") != ups+1 {
					t.Fatalf("failed to recover the known project: %+v", got)
				}
			} else if d.count("up -d --no-deps homepage", "--dry-run") != ups || d.container("homepage").running || !strings.Contains(strings.Join(got.Warnings, " "), "don't identify the original compose project") {
				t.Fatalf("recovery inferred the original project without evidence: %+v", got)
			}
		})
	}
}

// settings_up in recover with the container made but not started, and with
// it already running: the guard passes and the probe runs.
func TestSettingsUpInRecoverStartsOrLeavesTheNewContainer(t *testing.T) {
	for _, running := range []bool{false, true} {
		t.Run(map[bool]string{false: "made, not started", true: "already running"}[running], func(t *testing.T) {
			e, d, p, op := crashedApply(t, true)
			d.mu.Lock()
			c := d.containers["homepage"]
			c.running = running
			d.containers["homepage"] = c
			d.mu.Unlock()
			p.mu.Lock()
			p.calls = nil
			p.mu.Unlock()
			ups := d.count("up -d --no-deps homepage", "--dry-run")
			if errs := e.Recover(context.Background()); len(errs) != 0 {
				t.Fatalf("recover: %v", errs)
			}
			got, _, _ := e.OpByID(op.ID)
			if got.State != "done" || len(got.Warnings) == 0 {
				t.Fatalf("after recover: %s %q", got.State, got.Warnings)
			}
			if d.count("up -d --no-deps homepage", "--dry-run") != ups+1 || d.count("--dry-run homepage", "") < 2 {
				t.Error("recover's settings_up runs compose up once, behind the dry run")
			}
			if after := d.container("homepage"); !after.running || after.cid != c.cid {
				t.Errorf("homepage: %+v (was %+v)", after, c)
			}
			if !strings.Contains(strings.Join(p.calls, " "), "/api/healthcheck") {
				t.Errorf("the probe ran: %v", p.calls)
			}
		})
	}
}

// settings_up's guard refusal starts a container left stopped (docker start,
// no compose) and ends the op done with a warning naming the refusal; a
// missing container is named too.
func TestSettingsUpsGuardRefusalStartsAStoppedContainerAndSaysSo(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(map[bool]string{false: "stopped", true: "missing"}[missing], func(t *testing.T) {
			e, d, _, op := crashedApply(t, true)
			d.mu.Lock()
			if missing {
				delete(d.containers, "homepage")
			} else {
				c := d.containers["homepage"]
				c.running = false
				d.containers["homepage"] = c
			}
			d.dryExtra = " Container socket-proxy Recreate \n"
			d.mu.Unlock()
			ups := d.count("up -d --no-deps homepage", "--dry-run")
			if errs := e.Recover(context.Background()); len(errs) != 0 {
				t.Fatalf("recover: %v", errs)
			}
			got, _, _ := e.OpByID(op.ID)
			ws := strings.Join(got.Warnings, " ")
			if got.State != "done" || !strings.Contains(ws, "compose's dry run") {
				t.Fatalf("after recover: %s %q", got.State, got.Warnings)
			}
			if d.count("up -d --no-deps homepage", "--dry-run") != ups {
				t.Error("compose ran past the guard's refusal")
			}
			if missing {
				if _, ok := d.containers["homepage"]; ok || !strings.Contains(ws, "isn't there: once what's above is fixed, make it with docker compose up -d --no-deps homepage in its project") {
					t.Errorf("a missing container: %q", ws)
				}
				return
			}
			if c := d.container("homepage"); !c.running {
				t.Error("the stopped container was started")
			}
		})
	}
}

// A reference moved before recover's settings_up (a pull outside the Store)
// would bring a new image in with no copies: compose isn't run, a stopped
// container is started as it is, and the warning says why.
func TestSettingsUpRunsNoComposeOnceItsReferenceMoved(t *testing.T) {
	e, d, _, op := crashedApply(t, true)
	d.mu.Lock()
	c := d.containers["homepage"]
	c.running = false
	d.containers["homepage"] = c
	d.images["example.com/homepage:latest"] = iid("f")
	d.mu.Unlock()
	d.mu.Lock()
	n := len(d.calls)
	d.mu.Unlock()
	if errs := e.Recover(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	got, _, _ := e.OpByID(op.ID)
	if got.State != "done" || !strings.Contains(strings.Join(got.Warnings, " "), "names another image") {
		t.Fatalf("after recover: %s %q", got.State, got.Warnings)
	}
	if d.callIndexFrom(n, " up ") >= 0 {
		t.Error("compose up ran, or its dry run")
	}
	if after := d.container("homepage"); !after.running || after.id != c.id {
		t.Errorf("homepage: %+v", after)
	}
}

func TestSettingsUpDoesNotStartAReplacementContainer(t *testing.T) {
	for _, mismatch := range []string{"project", "service", "image", "after inspection"} {
		t.Run(mismatch, func(t *testing.T) {
			e, d, _, op := crashedApply(t, true)
			c := d.container("homepage")
			c.running = false
			switch mismatch {
			case "project":
				c.project = "different-project"
			case "service":
				c.service = "other-service"
			case "image":
				c.id = iid("f")
			case "after inspection":
				d.preStart = func(string) {
					c.cid, c.project = "replacement-id", "different-project"
					d.containers["homepage"] = c
				}
			}
			d.containers["homepage"] = c
			d.dryExtra = " Container socket-proxy Recreate \n"
			if errs := e.Recover(context.Background()); len(errs) != 0 {
				t.Fatal(errs)
			}
			got, _, _ := e.OpByID(op.ID)
			if got.State != "done" || len(got.Warnings) < 3 {
				t.Fatalf("after recover: %+v", got)
			}
			if after := d.container("homepage"); after.running || d.saw("docker start homepage") {
				t.Fatalf("the replacement container was started: %+v", after)
			}
		})
	}
}

func TestSettingsUpDoesNotSettleAnUnverifiedRunningContainer(t *testing.T) {
	for _, mismatch := range []string{"project", "reference", "image"} {
		t.Run(mismatch, func(t *testing.T) {
			e, d, _, _ := crashedApply(t, true)
			c := d.container("homepage")
			switch mismatch {
			case "project":
				c.project = "different-project"
			case "reference":
				c.image = "example.com/homepage:other"
			case "image":
				c.id = iid("f")
			}
			d.containers["homepage"] = c
			d.dryExtra = " Container socket-proxy Recreate \n"
			if errs := e.Recover(context.Background()); len(errs) != 0 {
				t.Fatal(errs)
			}
			if d.saw("docker stop ") || d.container("homepage") != c {
				t.Fatal("the fallback stopped a container outside the recorded project or image")
			}
		})
	}
}

func TestSettingsUpChecksStartupAgainAfterWaitingForStops(t *testing.T) {
	e, d, _, op := crashedApply(t, true)
	d.dryExtra = " Container socket-proxy Recreate \n"
	d.onStop = func([]string) {
		d.startOptions = map[string]map[string]any{"homepage": {"use_api_socket": true}}
	}
	starts := d.count("docker start ", "")
	if errs := e.Recover(context.Background()); len(errs) != 0 {
		t.Fatal(errs)
	}
	got, _, _ := e.OpByID(op.ID)
	if got.State != "done" || !strings.Contains(strings.Join(got.Warnings, " "), "requires compose startup") {
		t.Fatalf("after recover: %s %q", got.State, got.Warnings)
	}
	if d.count("docker start ", "") != starts || d.container("homepage").running {
		t.Fatal("fallback started after startup settings changed while waiting for Docker to stop")
	}
}

// For a pair, both services are applied together, in one compose up, and
// both are probed.
func TestApplySettingsAppliesAPairTogether(t *testing.T) {
	e, d, _ := updFixture(t)
	p := &updProbe{}
	e.Probe = p
	e.Poll, e.HealthTimeout, e.RunningFor = time.Millisecond, 100*time.Millisecond, 10*time.Millisecond
	d.ports = map[string]string{
		"sonarr":   `{"8989/tcp":[{"HostIp":"127.0.0.1","HostPort":"8989"}]}`,
		"sonarr4k": `{"8989/tcp":[{"HostIp":"127.0.0.1","HostPort":"8990"}]}`,
	}
	d.hashes["sonarr4k"] = hh("d") // one of the two changed
	op, err := e.ApplySettings(context.Background(), "sonarr", Root, nil)
	if err != nil || op.State != "done" || len(op.Warnings) != 0 {
		t.Fatalf("apply-settings: %v (%s %q)", err, op.State, op.Warnings)
	}
	if d.callIndex([]string{"up -d --no-deps sonarr sonarr4k --pull=never"}, "--dry-run") < 0 {
		t.Error("the pair is made in one compose up")
	}
	if c := d.container("sonarr4k"); c.hash != hh("d") {
		t.Errorf("sonarr4k: %+v", c)
	}
	calls := strings.Join(p.calls, " ")
	if !strings.Contains(calls, "127.0.0.1:8989/sonarr/ping") || !strings.Contains(calls, "127.0.0.1:8990/sonarr4k/ping") {
		t.Errorf("both are probed: %v", p.calls)
	}
}

// Who may start one, and a busy engine.
func TestApplySettingsChecksWhoAndTheLock(t *testing.T) {
	e, _, _ := applyFixture(t)
	if _, err := e.ApplySettings(context.Background(), "homepage", Who{Via: "page", UID: 1000, Name: "somebody"}, nil); err == nil {
		t.Error("a page caller could apply settings")
	}
	e.mu.Lock()
	_, err := e.ApplySettings(context.Background(), "homepage", Root, nil)
	e.mu.Unlock()
	if !errors.Is(err, ErrBusy) {
		t.Errorf("a busy engine: %v", err)
	}
}

// Both saves failing (the record's, then the end's) still says nothing was
// made again, never "it worked" (PR #49's review).
func TestApplySettingsWhoseSavesBothFailNeverSaysItWorked(t *testing.T) {
	e, _, _ := applyFixture(t)
	n := 0
	e.failSave = func(op *Op) error {
		if n++; n >= 2 {
			return errors.New("no space left on device")
		}
		return nil
	}
	_, err := e.ApplySettings(context.Background(), "homepage", Root, nil)
	if err == nil || strings.Contains(err.Error(), "it worked") || !strings.Contains(err.Error(), "nothing was made again") {
		t.Fatalf("apply-settings: %v", err)
	}
}

// ---- PR #49's review, round 3 ----

// M1: recover's settings_up that can't run compose (here: its reference
// moved by a pull outside the Store) first stops the entry's running
// containers, then starts them: a stop the killed recreate left under way
// in the daemon would otherwise land once the op reads done.
func TestSettingsUpInRecoverStopsWhatRunsBeforeStartingIt(t *testing.T) {
	e, d, _, op := crashedApply(t, true)
	lines := logLines(e)
	d.mu.Lock()
	d.images["example.com/homepage:latest"] = iid("f")
	n := len(d.calls)
	d.mu.Unlock()
	if errs := e.Recover(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	got, _, _ := e.OpByID(op.ID)
	if got.State != "done" || !strings.Contains(strings.Join(got.Warnings, " "), "names another image") {
		t.Fatalf("after recover: %s %q", got.State, got.Warnings)
	}
	stop, start := d.callIndexFrom(n, "docker stop "+d.container("homepage").inspectID("homepage")), d.callIndexFrom(n, "docker start "+d.container("homepage").inspectID("homepage"))
	if stop < 0 || start < 0 || stop > start {
		t.Errorf("stopped at %d, started at %d: it's stopped first, then started", stop, start)
	}
	if !d.container("homepage").running {
		t.Error("homepage was left stopped")
	}
	if !hasLine(*lines, "stopped homepage first") {
		t.Errorf("the op's log: %q", *lines)
	}
}

// failLiveApply makes the live apply-settings' compose up fail and then
// settings_up's guard refuse, so settings_up can't run compose.
func failLiveApply(d *updDocker) {
	d.preUp = func([]string) {
		d.failUp = true
		d.dryExtra = " Container socket-proxy Recreate \n"
		d.preUp = nil
	}
}

// The live path keeps its behaviour for one container: compose's recreate of
// one service runs its steps in turn and has ended when settings_up runs, so
// no stop of its is under way, and nothing is stopped.
func TestALiveSettingsUpOfOneContainerStopsNothing(t *testing.T) {
	e, d, _ := applyFixture(t)
	failLiveApply(d)
	op, err := e.ApplySettings(context.Background(), "homepage", Root, nil)
	if err != nil || op.State != "done" || !strings.Contains(strings.Join(op.Warnings, " "), "compose's dry run") {
		t.Fatalf("apply-settings: %v (%s %q)", err, op.State, op.Warnings)
	}
	if d.saw("docker stop") {
		t.Error("the live path stopped its container")
	}
	if !d.container("homepage").running {
		t.Error("homepage isn't running")
	}
}

// For a pair, compose's up makes both at once and ends at the first failure,
// when its stop of the other's old container can still be under way in the
// daemon: the live settings_up that can't run compose stops them first too.
func TestALiveSettingsUpOfAPairStopsWhatRunsBeforeStartingIt(t *testing.T) {
	e, d, _ := updFixture(t)
	e.Probe = &updProbe{}
	e.Poll, e.HealthTimeout, e.RunningFor = time.Millisecond, 100*time.Millisecond, 10*time.Millisecond
	d.hashes["sonarr4k"] = hh("d")
	failLiveApply(d)
	op, err := e.ApplySettings(context.Background(), "sonarr", Root, nil)
	if err != nil || op.State != "done" {
		t.Fatalf("apply-settings: %v (%s %q)", err, op.State, op.Warnings)
	}
	stop, start := d.callIndex([]string{"docker stop c-sonarr c-sonarr4k"}, ""), d.callIndex([]string{"docker start c-sonarr4k"}, "")
	if stop < 0 || start < 0 || stop > start {
		t.Errorf("stopped at %d, started at %d", stop, start)
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		if !d.container(svc).running {
			t.Errorf("%s was left stopped", svc)
		}
	}
}

// M2: settings_up's words for what a cut-short recreate left say what
// finishes an apply-settings op by hand (it has already ended done, so
// aurora-store recover would do nothing), and nothing after them says
// otherwise for that container.
func TestSettingsUpSaysWhatFinishesItByHand(t *testing.T) {
	const temp = "0123456789ab_homepage"
	for _, c := range []struct {
		name               string
		oldThere, started  bool
		anon               bool
		image              string
		want               string
		followApplySetting bool
	}{
		{name: "an anonymous volume, the old container gone", anon: true,
			want: "(rename it homepage, then docker start homepage)"},
		{name: "an anonymous volume on the wrong image", anon: true, image: iid("f"),
			want: "restore the original image reference and recreate it with Compose before starting it, keeping the volume"},
		{name: "one that has run, the old container there", oldThere: true, started: true,
			want: "(docker rm it once you know what it ran on, then aurora-store updates apply-settings homepage)", followApplySetting: true},
		{name: "one that has run, the old container gone", started: true,
			want: "(docker rm it once you know what it ran on, then make homepage with docker compose up -d --no-deps homepage in its project)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, d, _, op := crashedApply(t, false)
			d.mu.Lock()
			d.temps = map[string]tempContainer{temp: {service: "homepage", dir: e.StackDir, image: c.image, started: c.started}}
			if c.anon {
				d.mounts = map[string]string{temp: `[{"Type":"volume","Name":"` + strings.Repeat("cd", 32) + `","Destination":"/cache"}]`}
			}
			if c.oldThere {
				d.containers["homepage"] = updContainer{image: "example.com/homepage:latest", id: op.Apply.Running, hash: hh("c"), running: true}
			}
			d.mu.Unlock()
			if errs := e.Recover(context.Background()); len(errs) != 0 {
				t.Fatalf("recover: %v", errs)
			}
			got, _, _ := e.OpByID(op.ID)
			ws := strings.Join(got.Warnings, " | ")
			if got.State != "done" || !strings.Contains(ws, c.want) {
				t.Fatalf("after recover: %s %q", got.State, got.Warnings)
			}
			if strings.Contains(ws, "aurora-store recover") || strings.Contains(ws, "isn't there") {
				t.Errorf("its warnings say otherwise too: %q", got.Warnings)
			}
			if !c.followApplySetting {
				return
			}
			// Following them works: the container removed, apply-settings.
			d.mu.Lock()
			delete(d.temps, temp)
			d.mu.Unlock()
			again, err := e.ApplySettings(context.Background(), "homepage", Root, nil)
			if err != nil || again.State != "done" || d.container("homepage").hash != hh("d") {
				t.Errorf("apply-settings after it: %v (%s %q)", err, again.State, again.Warnings)
			}
		})
	}
}

// L1: a container compose's recreate left under its temporary name refuses
// apply-settings before anything is journaled, named with what to do (its
// dry run would refuse with nothing naming it); another project's doesn't.
func TestApplySettingsNamesAContainerACutShortRecreateLeft(t *testing.T) {
	const temp = "0123456789ab_homepage"
	for _, c := range []struct {
		name    string
		tc      func(dir string) tempContainer
		want    string
		refused bool
	}{
		{name: "never started", tc: func(dir string) tempContainer { return tempContainer{service: "homepage", dir: dir} },
			want: "docker rm " + temp + ", then run aurora-store updates apply-settings homepage again", refused: true},
		{name: "it has run", tc: func(dir string) tempContainer { return tempContainer{service: "homepage", dir: dir, started: true} },
			want: "and it has run, so compose's dry run would refuse: docker rm it once you know what it ran on, then run aurora-store updates apply-settings homepage again", refused: true},
		{name: "another project's", tc: func(string) tempContainer { return tempContainer{service: "homepage", dir: "/elsewhere"} }},
		{name: "another project in the same folder", tc: func(dir string) tempContainer {
			return tempContainer{service: "homepage", dir: dir, project: "different-project"}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, d, _ := applyFixture(t)
			d.mu.Lock()
			d.temps = map[string]tempContainer{temp: c.tc(e.StackDir)}
			d.mu.Unlock()
			op, err := e.ApplySettings(context.Background(), "homepage", Root, nil)
			if !c.refused {
				if err != nil || op.State != "done" {
					t.Fatalf("apply-settings: %v (%s)", err, op.State)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), temp) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
			if ops := applyOps(t, e); len(ops) != 0 {
				t.Errorf("a refusal journaled %d ops", len(ops))
			}
			if d.saw(" up -d ") {
				t.Error("a refusal ran compose up, or its dry run")
			}
		})
	}
}

// L1: settings_up's own compose that fails and leaves a container under
// compose's temporary name names it in its warning, with what to do.
func TestSettingsUpNamesWhatItsOwnComposeLeft(t *testing.T) {
	const temp = "0123456789ab_homepage"
	e, d, _, op := crashedApply(t, false)
	d.mu.Lock()
	// The old container there, on its old settings: compose recreates it,
	// and fails once it has made the new one under its temporary name.
	d.containers["homepage"] = updContainer{image: "example.com/homepage:latest", id: op.Apply.Running, hash: hh("c"), running: true}
	d.preUp = func([]string) {
		d.temps = map[string]tempContainer{temp: {service: "homepage", dir: e.StackDir}}
		d.failUp = true
		d.preUp = nil
	}
	d.mu.Unlock()
	if errs := e.Recover(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	got, _, _ := e.OpByID(op.ID)
	ws := strings.Join(got.Warnings, " | ")
	want := "compose couldn't bring it up; it left homepage's container " + temp + " under compose's temporary name, never started, which compose's dry run names until it's gone (docker rm " + temp + ", then aurora-store updates apply-settings homepage)"
	if got.State != "done" || !strings.Contains(ws, want) {
		t.Fatalf("after recover: %s %q", got.State, got.Warnings)
	}
}

// L4: the end of the op reads the entry again after recover's settings_up,
// and after an op that made nothing again.
func TestTheListIsReadAgainAfterRecoversSettingsUp(t *testing.T) {
	e, _, _, op := crashedApply(t, true)
	if s := stateOf(t, e, "homepage"); s.State != StateSettings {
		t.Fatalf("before recover: %+v", s)
	}
	if errs := e.Recover(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	if got, _, _ := e.OpByID(op.ID); got.State != "done" {
		t.Fatalf("after recover: %s", got.State)
	}
	if s := stateOf(t, e, "homepage"); s.State != StateCurrent {
		t.Errorf("the list after recover: %+v", s)
	}
}

func TestTheListIsReadAgainAfterAnOpThatMadeNothing(t *testing.T) {
	e, _, _ := applyFixture(t)
	u, err := e.readUpdates()
	must(t, err)
	for i := range u.Entries {
		if u.Entries[i].Name == "homepage" {
			u.Entries[i].State, u.Entries[i].Reason = StateUnreadable, "stale"
		}
	}
	must(t, e.writeUpdates(u))
	n := 0
	e.failSave = func(op *Op) error {
		if n++; n == 2 {
			return errors.New("no space left on device")
		}
		return nil
	}
	if _, err := e.ApplySettings(context.Background(), "homepage", Root, nil); err == nil {
		t.Fatal("apply-settings took a record that wasn't saved")
	}
	if s := stateOf(t, e, "homepage"); s.State != StateSettings {
		t.Errorf("the list after it: %+v", s)
	}
}

// L4: a container made from another image than it ran (its reference moved
// between the checks and compose) is said.
func TestApplySettingsSaysAContainerWasMadeFromAnotherImage(t *testing.T) {
	e, d, _ := applyFixture(t)
	d.preUp = func([]string) {
		d.images["example.com/homepage:latest"] = iid("f")
		d.preUp = nil
	}
	op, err := e.ApplySettings(context.Background(), "homepage", Root, nil)
	if err != nil || op.State != "done" || !strings.Contains(strings.Join(op.Warnings, " "), "uses another image or reference") {
		t.Fatalf("apply-settings: %v (%s %q)", err, op.State, op.Warnings)
	}
}

// L4: an engine stop during the probe's wait ends it, said as the stop.
func TestAStopDuringApplySettingsProbeIsSaid(t *testing.T) {
	e, _, p := applyFixture(t)
	stopping := make(chan struct{})
	e.Stopping = stopping
	var once sync.Once
	p.answer = func(addr, path string) error {
		once.Do(func() { close(stopping) })
		return errors.New("502 Bad Gateway")
	}
	op, err := e.ApplySettings(context.Background(), "homepage", Root, nil)
	if err != nil || op.State != "done" {
		t.Fatalf("apply-settings: %v (%s)", err, op.State)
	}
	if len(op.Warnings) != 1 || !strings.Contains(op.Warnings[0], "the engine stopped before homepage answered; its new settings stay") {
		t.Errorf("its warnings: %q", op.Warnings)
	}
}

// L4: a stop that comes during apply-settings' checks refuses it before
// anything is journaled.
func TestAStopDuringApplySettingsChecksRefusesIt(t *testing.T) {
	e, d, _ := applyFixture(t)
	stopping := make(chan struct{})
	e.Stopping = stopping
	var once sync.Once
	d.onInspect = func(string) { once.Do(func() { close(stopping) }) }
	_, err := e.ApplySettings(context.Background(), "homepage", Root, nil)
	if !errors.Is(err, errNotNow) {
		t.Fatalf("apply-settings: %v", err)
	}
	if ops := applyOps(t, e); len(ops) != 0 {
		t.Errorf("%d ops journaled", len(ops))
	}
	if d.callIndex([]string{"up -d --no-deps homepage"}, "--dry-run") >= 0 {
		t.Error("compose made it again")
	}
}

// L4: a pair whose two containers were made from different references (the
// same image) is refused, said so.
func TestApplySettingsRefusesAPairMadeFromTwoReferences(t *testing.T) {
	e, d, _ := updFixture(t)
	e.Probe = &updProbe{}
	e.Poll, e.HealthTimeout, e.RunningFor = time.Millisecond, 100*time.Millisecond, 10*time.Millisecond
	d.hashes["sonarr4k"] = hh("d")
	c := d.containers["sonarr4k"]
	c.image = "example.com/sonarr:4k"
	d.containers["sonarr4k"] = c
	d.images["example.com/sonarr:4k"] = c.id
	_, err := e.ApplySettings(context.Background(), "sonarr", Root, nil)
	if err == nil || !strings.Contains(err.Error(), "made from different image references") {
		t.Fatalf("apply-settings: %v", err)
	}
	if ops := applyOps(t, e); len(ops) != 0 {
		t.Errorf("%d ops journaled", len(ops))
	}
}

// L4: a probe that fails in recover's settings_up is a warning, and the op
// ends done with the Store open.
func TestAFailedProbeInRecoversSettingsUpEndsDone(t *testing.T) {
	e, _, p, op := crashedApply(t, true)
	p.mu.Lock()
	p.answer = func(addr, path string) error { return errors.New("500 Internal Server Error") }
	p.mu.Unlock()
	if errs := e.Recover(context.Background()); len(errs) != 0 {
		t.Fatalf("recover: %v", errs)
	}
	got, _, _ := e.OpByID(op.ID)
	if got.State != "done" || !strings.Contains(strings.Join(got.Warnings, " "), "homepage didn't answer after its settings were applied and settings_up brought it up") {
		t.Fatalf("after recover: %s %q", got.State, got.Warnings)
	}
	if err := e.ready(); err != nil {
		t.Errorf("the Store is locked: %v", err)
	}
	if errs := e.Recover(context.Background()); len(errs) != 0 {
		t.Errorf("recover again: %v", errs)
	}
}
