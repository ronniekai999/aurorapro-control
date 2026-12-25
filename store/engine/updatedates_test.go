package engine

import (
	"context"
	"errors"
	"testing"
	"time"
)

// The Updates tab shows when each image was built (step 2.1). The engine
// reads both dates at a check and at apply-settings' reread, and an update's
// end carries them: the candidate's date moves to the running slot when it
// ends done, and both stay where they were when it's put back.

const (
	runningBuilt   = "2026-11-20T08:00:00Z"
	candidateBuilt = "2026-12-06T02:00:00.123Z"
)

func built(t *testing.T, s string) time.Time {
	t.Helper()
	d, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// datedUpdateFixture is updateFixture with both images' dates known to
// Docker before the check reads them.
func datedUpdateFixture(t *testing.T) (e *Engine, d *updDocker, p *updProbe, oldID string) {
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
	d.created = map[string]string{oldID: runningBuilt, iid("e"): candidateBuilt}
	d.imageLabels = map[string]string{oldID: "v1.2.3", iid("e"): "1.2.4-ls331"}
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "homepage"); s.State != StateUpdate || s.Candidate != iid("e") {
		t.Fatalf("homepage: %+v", s)
	}
	return e, d, p, oldID
}

func TestACheckRecordsBothImagesDates(t *testing.T) {
	e, _, _, _ := datedUpdateFixture(t)
	s := stateOf(t, e, "homepage")
	if !s.RunningCreated.Equal(built(t, runningBuilt)) || !s.CandidateCreated.Equal(built(t, candidateBuilt)) {
		t.Fatalf("homepage's dates: running %v, candidate %v", s.RunningCreated, s.CandidateCreated)
	}
	// An entry whose images Docker has no date for keeps none, and the
	// check still reads it.
	if s := stateOf(t, e, "sonarr"); !s.RunningCreated.IsZero() || !s.CandidateCreated.IsZero() || s.State != StateCurrent {
		t.Errorf("sonarr, with no dates: %+v", s)
	}
}

func TestADoneUpdateGivesTheRunningImageTheCandidatesDate(t *testing.T) {
	e, _, _, _ := datedUpdateFixture(t)
	s := stateOf(t, e, "homepage")
	op, err := e.Update(context.Background(), "homepage", s.Running, s.Candidate, Root, nil)
	if err != nil || op.State != "done" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	after := stateOf(t, e, "homepage")
	if after.RunningImageVersion != "1.2.4-ls331" || after.CandidateImageVersion != "" ||
		after.Running != iid("e") || !after.RunningCreated.Equal(built(t, candidateBuilt)) || !after.CandidateCreated.IsZero() {
		t.Errorf("the list after it: running %s built %v, candidate built %v", after.Running, after.RunningCreated, after.CandidateCreated)
	}
}

func TestAPutBackKeepsBothDatesWhereTheyWere(t *testing.T) {
	e, d, p, oldID := datedUpdateFixture(t)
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
	after := stateOf(t, e, "homepage")
	if after.RunningImageVersion != "v1.2.3" || after.CandidateImageVersion != "1.2.4-ls331" ||
		after.Running != oldID || !after.RunningCreated.Equal(built(t, runningBuilt)) ||
		after.Candidate != iid("e") || !after.CandidateCreated.Equal(built(t, candidateBuilt)) {
		t.Errorf("the list after it: %+v", after)
	}
}

func TestApplySettingsRereadsTheRunningImagesDate(t *testing.T) {
	e, d, _ := applyFixture(t)
	s := stateOf(t, e, "homepage")
	if !s.RunningCreated.IsZero() {
		t.Fatalf("the fixture's check had no dates: %+v", s)
	}
	d.mu.Lock()
	d.created = map[string]string{s.Running: runningBuilt}
	d.mu.Unlock()
	op, err := e.ApplySettings(context.Background(), "homepage", Root, nil)
	if err != nil || op.State != "done" {
		t.Fatalf("apply-settings: %v (%s)", err, op.State)
	}
	if after := stateOf(t, e, "homepage"); !after.RunningCreated.Equal(built(t, runningBuilt)) {
		t.Errorf("the list after it: running built %v", after.RunningCreated)
	}
}

func TestOnlyBoundedImageVersionsAreDisplayed(t *testing.T) {
	for _, v := range []string{"1.2", "v3.4.5", "2026.12.31.4-ls3", "3.4.5-rc.1-ls2"} {
		if imageVersion(v) != v {
			t.Errorf("dropped %q", v)
		}
	}
	for _, v := range []string{"latest", "1.2\n", "1.2\n3.4", "1.2\t", "1.2-r<@1>", "1.2-rc-3`", "1.2-ls3 ", "1000000000.1000000000.1000000000.1000000000-build1000000000-build1000000000"} {
		if imageVersion(v) != "" {
			t.Errorf("accepted %q", v)
		}
	}
}
