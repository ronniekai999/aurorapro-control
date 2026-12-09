package page

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

func (f *fakeEngine) Updates(context.Context) (engine.Updates, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("Updates")
	if len(f.updateReads) != 0 {
		snapshot := f.updateReads[0]
		f.updateReads = f.updateReads[1:]
		return snapshot, f.err
	}
	return f.updates, f.err
}

func (f *fakeEngine) CheckUpdates(_ context.Context, user string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("CheckUpdates")
	f.sent = append(f.sent, sent{Method: "CheckUpdates", User: user})
	return f.stepErr
}

func (f *fakeEngine) ApplyUpdate(_ context.Context, req api.ApplyRequest) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("ApplyUpdate")
	f.sent = append(f.sent, sent{Method: "ApplyUpdate", User: req.User, Update: req})
	return f.opID, f.stepErr
}

func (f *fakeEngine) ApplyAll(_ context.Context, req api.UpdateAllRequest) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("ApplyAll")
	f.sent = append(f.sent, sent{Method: "ApplyAll", User: req.User, UpdateAll: &req})
	return f.updateID, f.stepErr
}

func (f *fakeEngine) UpdateRun(_ context.Context, id string) (engine.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("UpdateRun")
	for _, run := range f.updates.Runs {
		if run.ID == id {
			return run, f.err
		}
	}
	return engine.Run{}, &api.Error{Status: http.StatusNotFound, Message: "no such run"}
}

const testUpdateRun = "20261208T031700123456789-update_all"

var (
	oldImage     = "sha256:" + strings.Repeat("a", 64)
	newImage     = "sha256:" + strings.Repeat("b", 64)
	bazarrUpdate = engine.EntryState{Name: "bazarr", Group: engine.GroupStore, State: engine.StateUpdate,
		Reason: engine.ReasonNewImage, Running: oldImage, Candidate: newImage,
		RunningCreated: noon.AddDate(0, 0, -10), CandidateCreated: noon.AddDate(0, 0, -1)}
)

func TestUpdatesPageShowsGroupsDatesAndOnlyEligibleActions(t *testing.T) {
	second := bazarrUpdate
	second.Name, second.Group, second.State = "sonarr", engine.GroupMedia, engine.StateFailed
	eng := &fakeEngine{updates: engine.Updates{Checked: noon, Asked: "schedule", Entries: []engine.EntryState{
		bazarrUpdate, second,
		{Name: "diun", Group: engine.GroupMonitoring, State: engine.StatePinned},
		{Name: "caddy", Group: engine.GroupPlumbing, State: engine.StateSettings},
	}}}
	h := newHarness(t, eng)
	w := h.do("GET", updatesPath, "", as(allowed))
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	body := text(w)
	for _, label := range []string{"Store apps", "Media apps", "Monitoring", "Plumbing", "Nightly check",
		"18 Nov 2026", "27 Nov 2026", "A newer image for its tag", "Try again", "Update all (1)", "settings changed"} {
		if !strings.Contains(body, label) {
			t.Errorf("missing %q", label)
		}
	}
	bulk := strings.SplitN(strings.SplitN(body, `action="/updates/apply-all"`, 2)[1], "</form>", 2)[0]
	if !strings.Contains(bulk, `name="entry" value="bazarr"`) || strings.Contains(bulk, "sonarr") {
		t.Fatalf("the batch must exclude failed entries: %s", bulk)
	}
}

func TestUpdateFormsCarryTheShownImagesAndSignedInName(t *testing.T) {
	eng := &fakeEngine{opID: opUpdateBazarr, updateID: testUpdateRun}
	h := newHarness(t, eng)
	form := url.Values{"token": {Token(testKey, allowed, noon)}, "entry": {"bazarr"}, "running": {oldImage},
		"candidate": {newImage}, "user": {"someone-else"}}
	for _, tc := range []struct {
		headers []string
	}{
		{[]string{as(allowed), "Origin: https://elsewhere.example"}},
		{[]string{as("unauthorised"), "Origin: " + origin}},
		{[]string{as(other), "Origin: " + origin}},
		{[]string{as(allowed), "Remote-Sub: oauth", "Origin: " + origin}},
	} {
		if w := h.do("POST", "/updates/apply", form.Encode(), tc.headers...); w.Code != http.StatusForbidden {
			t.Fatalf("unguarded form: %d", w.Code)
		}
	}
	if eng.times("ApplyUpdate") != 0 {
		t.Fatal("a refused form reached the engine")
	}
	// Neither a GET nor a submit with an invalid image ID can start work.
	h.do("GET", "/updates/apply", "", as(allowed))
	form.Set("candidate", "latest")
	if w := h.do("POST", "/updates/apply", form.Encode(), as(allowed), "Origin: "+origin); w.Code != http.StatusBadRequest {
		t.Fatalf("an invalid image: %d", w.Code)
	}
	form.Set("candidate", newImage)
	w := h.do("POST", "/updates/apply", form.Encode(), as(allowed), "Origin: "+origin)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/apps/bazarr/ops/"+opUpdateBazarr {
		t.Fatalf("update: %d %s", w.Code, w.Header().Get("Location"))
	}
	form.Add("entry", "sonarr")
	form.Add("running", newImage)
	form.Add("candidate", oldImage)
	w = h.do("POST", "/updates/apply-all", form.Encode(), as(allowed), "Origin: "+origin)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/updates/runs/"+testUpdateRun {
		t.Fatalf("run: %d %s", w.Code, w.Header().Get("Location"))
	}
	got := eng.sentNow()
	want := []sent{
		{Method: "ApplyUpdate", User: allowed, Update: api.ApplyRequest{Name: "bazarr", Running: oldImage, Candidate: newImage, User: allowed}},
		{Method: "ApplyAll", User: allowed, UpdateAll: &api.UpdateAllRequest{
			User: allowed, Entries: []engine.RunEntry{{Name: "bazarr", Running: oldImage, Candidate: newImage},
				{Name: "sonarr", Running: newImage, Candidate: oldImage}},
		}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sent %+v, want %+v", got, want)
	}
}

func TestUpdatesCheckShowsProgressAndRespectsRetryAfter(t *testing.T) {
	eng := &fakeEngine{updates: engine.Updates{Checking: true}}
	h := newHarness(t, eng)
	w := h.do("GET", updatesPath, "", as(allowed))
	body := text(w)
	if !strings.Contains(body, `data-update-poll="/updates/check/status"`) || !strings.Contains(body, " disabled>Check now") {
		t.Fatal(body)
	}
	w = h.do("GET", "/updates/check/status", "", as(allowed))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"running":true`) {
		t.Fatal(w.Code, w.Body.String())
	}
	eng.updates.Checking = false
	eng.stepErr = &api.Error{Status: http.StatusTooManyRequests, RetryAfter: 4 * time.Minute}
	form := url.Values{"token": {Token(testKey, allowed, noon)}}
	w = h.do("POST", "/updates/check", form.Encode(), as(allowed), "Origin: "+origin)
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "240" ||
		!strings.Contains(text(w), "You can check again at 12:04 PM") {
		t.Fatal(w.Code, w.Header(), w.Body.String())
	}
	w = h.do("GET", updatesPath, "", as(allowed))
	if strings.Contains(text(w), " disabled>Check now") {
		t.Fatal("a fresh list without an active cooldown is still disabled")
	}
}

func TestUpdatesRunShowsTheRecordedOutcomesAndLinks(t *testing.T) {
	eng := &fakeEngine{updates: engine.Updates{Runs: []engine.Run{{ID: testUpdateRun, State: engine.RunStopped, Started: noon,
		Entries: []engine.RunOutcome{
			{Entry: "bazarr", Op: opUpdateBazarr, Outcome: engine.OutcomeDone},
			{Entry: "sonarr", Op: opUpdateSonarr, Outcome: engine.OutcomePutBack},
			{Entry: "caddy", Outcome: engine.OutcomeNotReached},
		}}}}}
	h := newHarness(t, eng)
	w := h.do("GET", updatesPath+"/runs/"+testUpdateRun, "", as(allowed))
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, label := range []string{"Update all stopped", "put back", "not reached", "/apps/bazarr/ops/" + opUpdateBazarr} {
		if !strings.Contains(text(w), label) {
			t.Errorf("missing %q", label)
		}
	}
}

func TestUpdatesRunDistinguishesActiveAndWaitingEntries(t *testing.T) {
	run := engine.Run{ID: testUpdateRun, State: engine.RunRunning, Started: noon,
		Entries: []engine.RunOutcome{
			{Entry: "bazarr", Op: opUpdateBazarr, Outcome: engine.OutcomeNotReached},
			{Entry: "sonarr", Outcome: engine.OutcomeNotReached},
		}}
	h := newHarness(t, &fakeEngine{updates: engine.Updates{Runs: []engine.Run{run}}})
	w := h.do("GET", updatesPath+"/runs/"+testUpdateRun, "", as(allowed))
	body := text(w)
	if w.Code != http.StatusOK || !strings.Contains(body, ">In progress<") ||
		!strings.Contains(body, ">Waiting<") || strings.Contains(body, ">not reached<") {
		t.Fatalf("running update: %d %s", w.Code, body)
	}
	w = h.do("GET", updatesPath+"/runs/"+testUpdateRun+"/status", "", as(allowed))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"progress":1`) {
		t.Fatalf("status: %d %s", w.Code, w.Body.String())
	}
}
