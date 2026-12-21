package page

import (
	"context"
	"fmt"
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
	if len(f.runReads) != 0 {
		run := f.runReads[0]
		f.runReads = f.runReads[1:]
		return run, f.err
	}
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

func TestUpdatesPageFollowsEachFirstUpdateGuard(t *testing.T) {
	caddy := bazarrUpdate
	caddy.Name, caddy.Group, caddy.FirstUpdateRequired = "caddy", engine.GroupPlumbing, true
	auth, vpn := caddy, caddy
	auth.Name, auth.State, auth.Reason = "tinyauth", engine.StateFailed, ""
	vpn.Name = "wg-easy"
	eng := &fakeEngine{updates: engine.Updates{Checked: noon, Entries: []engine.EntryState{caddy, auth, vpn}}}
	h := newHarness(t, eng)
	page := text(h.do("GET", updatesPath, "", as(allowed)))
	mustHave(t, "guarded list", page, "Update all skips caddy, tinyauth, wg-easy.", `aria-describedby="manual-updates" disabled>Update all`,
		"Before you can update caddy here", "Before you can update tinyauth here", "Before you can update wg-easy here",
		"Run it separately as root on the server’s command line.", "A newer image for its tag", "failed last time",
		"18 Nov 2026", "27 Nov 2026", `action="/updates/check"`)
	mustNotHave(t, "guarded list", page, `action="/updates/apply`, "Try again", ">Update<", `name="entry"`)

	// Later checks can offer an update and a retry for two entries while
	// the third still needs its own first successful command-line update.
	caddy.FirstUpdateRequired, auth.FirstUpdateRequired = false, false
	eng.updates.Entries = []engine.EntryState{bazarrUpdate, caddy, auth, vpn}
	page = text(h.do("GET", updatesPath, "", as(allowed)))
	mustHave(t, "mixed list", page, `aria-describedby="manual-updates">Update all (2)`, `id="manual-updates">Update all skips wg-easy.`,
		`>Update<span class="sr-only"> caddy</span>`, `>Try again<span class="sr-only"> tinyauth</span>`,
		"Before you can update wg-easy here")
	mustNotHave(t, "mixed list", page, "Before you can update caddy here", "Before you can update tinyauth here",
		`name="entry" value="wg-easy"`, "<li>wg-easy</li>")
	_, after, ok := strings.Cut(page, `action="/updates/apply-all"`)
	if !ok {
		t.Fatal("missing Update all form")
	}
	bulk, _, _ := strings.Cut(after, "</form>")
	mustHave(t, "Update all form", bulk, `name="entry" value="bazarr"`, `name="entry" value="caddy"`)
	mustNotHave(t, "Update all form", bulk, "tinyauth", "wg-easy")

	// A first update isn't due just because there's no success on record.
	vpn.State, vpn.Reason, vpn.Candidate = engine.StateCurrent, "", ""
	eng.updates.Entries = []engine.EntryState{vpn}
	page = text(h.do("GET", updatesPath, "", as(allowed)))
	mustHave(t, "no candidate", page, "wg-easy", ">current<")
	mustNotHave(t, "no candidate", page, "manual-updates", "first update", `action="/updates/apply`)
}

// A stale form can name an entry the engine now guards. Both a refused
// single update and a skipped run entry show the engine's fixed reason.
func TestFirstUpdateReasonOnStaleForms(t *testing.T) {
	const reason = "the first successful update must run on its own from the command line as root"
	eng := &fakeEngine{stepErr: &api.Error{Status: http.StatusBadRequest, Reason: api.ReasonRefused, Message: reason}}
	h := newHarness(t, eng)
	form := url.Values{"token": {Token(testKey, allowed, noon)}, "entry": {"caddy"}, "running": {oldImage}, "candidate": {newImage}}
	w := h.do("POST", "/updates/apply", form.Encode(), as(allowed), "Origin: "+origin)
	if w.Code != http.StatusBadRequest {
		t.Fatal(w.Code, w.Body.String())
	}
	mustHave(t, "refused update", text(w), sentence(reason), "Reload the Updates tab", "Back to Updates")

	eng.updates.Runs = []engine.Run{{ID: testUpdateRun, State: engine.RunDone, Started: noon,
		Entries: []engine.RunOutcome{{Entry: "caddy", Outcome: engine.OutcomeSkipped, Reason: reason}}}}
	w = h.do("GET", updatesPath+"/runs/"+testUpdateRun, "", as(allowed))
	mustHave(t, "skipped update", text(w), "caddy", "skipped", sentence(reason))
	mustNotHave(t, "skipped update", text(w), "Steps and log")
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

// An entry the check found too big to update says so up front, with no
// button and no place in Update all (Ronnie, Dec 6).
func TestATooBigEntryHasNoUpdateButton(t *testing.T) {
	big := bazarrUpdate
	big.Name, big.TooBig = "firefox", true
	failed := big
	failed.Name, failed.State = "chrome", engine.StateFailed
	eng := &fakeEngine{updates: engine.Updates{Checked: noon, Entries: []engine.EntryState{bazarrUpdate, big, failed}}}
	w := newHarness(t, eng).do("GET", updatesPath, "", as(allowed))
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	page := w.Body.String()
	for _, name := range []string{"firefox", "chrome"} {
		row := strings.SplitN(strings.SplitN(page, "<h3>"+name+"</h3>", 2)[1], "</li>", 2)[0]
		if !strings.Contains(row, "more than 2 GiB") || strings.Contains(row, `action="/updates/apply"`) {
			t.Errorf("%s's row:\n%s", name, row)
		}
	}
	bulk := strings.SplitN(strings.SplitN(page, `action="/updates/apply-all"`, 2)[1], "</form>", 2)[0]
	if !strings.Contains(bulk, `value="bazarr"`) || strings.Contains(bulk, "firefox") || !strings.Contains(page, "Update all (1)") {
		t.Errorf("Update all:\n%s", bulk)
	}
}

// A refusal in the engine's fixed words (ReasonRefused) is shown as they
// are; any other refusal keeps the page's own sentence, never the engine's
// text.
func TestARefusedUpdateShowsTheEnginesFixedWordsAlone(t *testing.T) {
	form := url.Values{"token": {Token(testKey, allowed, noon)}, "entry": {"bazarr"}, "running": {oldImage}, "candidate": {newImage}}
	for _, tc := range []struct {
		err         error
		want, never string
	}{
		{&api.Error{Status: 400, Reason: api.ReasonRefused, Message: "its container isn't running (an update never starts one)"},
			"Its container isn't running (an update never starts one). Reload", "check the engine log"},
		{&api.Error{Status: 400, Message: "couldn't read /srv/appdata/bazarr: permission denied"},
			"check the engine log", "/srv/appdata"},
	} {
		eng := &fakeEngine{opID: opUpdateBazarr, stepErr: tc.err}
		w := newHarness(t, eng).do("POST", "/updates/apply", form.Encode(), as(allowed), "Origin: "+origin)
		if w.Code != http.StatusBadRequest || !strings.Contains(text(w), tc.want) || strings.Contains(text(w), tc.never) {
			t.Errorf("%v: %d\n%s", tc.err, w.Code, text(w))
		}
	}
}

// An image's date is its day in the stack's zone, as every time on the page
// is: one built at 02:00 UTC on 6 Dec is 5 Dec in Indianapolis.
func TestImageDatesAreInTheStacksZone(t *testing.T) {
	late := bazarrUpdate
	late.RunningCreated = time.Date(2026, 12, 6, 2, 0, 0, 0, time.UTC)
	eng := &fakeEngine{zone: "America/Indiana/Indianapolis", updates: engine.Updates{Checked: noon, Entries: []engine.EntryState{late}}}
	page := newHarness(t, eng).do("GET", updatesPath, "", as(allowed)).Body.String()
	if !strings.Contains(page, `<time datetime="2026-12-05">5 Dec 2026</time>`) || strings.Contains(page, "6 Dec 2026") {
		t.Errorf("the running image's date:\n%s", strings.SplitN(strings.SplitN(page, "Running image", 2)[1], "</dd>", 2)[0])
	}
}

// checkNowButton is the Check now button's tag.
func checkNowButton(t *testing.T, page string) string {
	t.Helper()
	form := strings.SplitN(strings.SplitN(page, `action="/updates/check"`, 2)[1], "</form>", 2)[0]
	return strings.SplitN(strings.SplitN(form, "<button", 2)[1], ">", 2)[0]
}

// Check now is greyed for the wait the engine gives, and offered again after.
func TestCheckNowIsGreyedForTheEnginesWait(t *testing.T) {
	for _, tc := range []struct {
		again    time.Time
		disabled bool
	}{{noon.Add(10 * time.Minute), true}, {noon.Add(-time.Minute), false}} {
		eng := &fakeEngine{updates: engine.Updates{Checked: noon.Add(-5 * time.Minute), CheckAgain: tc.again, Entries: []engine.EntryState{bazarrUpdate}}}
		page := newHarness(t, eng).do("GET", updatesPath, "", as(allowed)).Body.String()
		if got := strings.Contains(checkNowButton(t, page), "disabled"); got != tc.disabled {
			t.Errorf("check again at %v: disabled %v", tc.again, got)
		}
	}
}

// While an Update all run runs, the tab is busy: Check now, each entry's
// Update and Update all are offered to nobody, and it says why.
func TestARunningRunMakesTheTabBusy(t *testing.T) {
	eng := &fakeEngine{updates: engine.Updates{Checked: noon, Entries: []engine.EntryState{bazarrUpdate},
		Runs: []engine.Run{{ID: testUpdateRun, State: engine.RunRunning, Started: noon}}}}
	page := newHarness(t, eng).do("GET", updatesPath, "", as(allowed)).Body.String()
	if !strings.Contains(checkNowButton(t, page), "disabled") || !strings.Contains(page, "Update all is running.") ||
		strings.Contains(page, `action="/updates/apply"`) || strings.Contains(page, `action="/updates/apply-all"`) ||
		!strings.Contains(page, `href="/updates/runs/`+testUpdateRun+`">View running update`) {
		t.Errorf("a running run's tab:\n%s", page)
	}
}

// Only an entry reading update or failed last time gets a button, whatever
// image ids it carries.
func TestOnlyAnUpdateOrAFailureGetsAButton(t *testing.T) {
	var entries []engine.EntryState
	for _, state := range []string{engine.StateCurrent, engine.StatePinned, engine.StateSettings, engine.StateMissing,
		engine.StateStopped, engine.StateUnreadable, engine.StateSplit, engine.StateNotRoots} {
		e := bazarrUpdate
		e.Name, e.State = strings.ReplaceAll(strings.ReplaceAll(state, " ", "-"), "'", ""), state
		entries = append(entries, e)
	}
	eng := &fakeEngine{updates: engine.Updates{Checked: noon, Entries: entries}}
	page := newHarness(t, eng).do("GET", updatesPath, "", as(allowed)).Body.String()
	if strings.Contains(page, `action="/updates/apply"`) || strings.Contains(page, `action="/updates/apply-all"`) {
		t.Errorf("an entry in another state has a button:\n%s", page)
	}
}

// A forged form is refused before the engine is asked: fields that don't
// line up, a name twice, more than a run takes, or one entry for a single
// update that names two.
func TestAMalformedUpdateFormNeverReachesTheEngine(t *testing.T) {
	tok := Token(testKey, allowed, noon)
	img := func(i int) string { return fmt.Sprintf("sha256:%064x", i) }
	many := url.Values{"token": {tok}}
	for i := 0; i <= engine.MaxRunEntries; i++ {
		many.Add("entry", fmt.Sprintf("app%d", i))
		many.Add("running", img(2*i+1))
		many.Add("candidate", img(2*i+2))
	}
	for name, tc := range map[string]struct {
		path string
		form url.Values
	}{
		"fewer images than names": {"/updates/apply-all", url.Values{"token": {tok}, "entry": {"bazarr", "sonarr"}, "running": {oldImage}, "candidate": {newImage}}},
		"more images than names":  {"/updates/apply", url.Values{"token": {tok}, "entry": {"bazarr"}, "running": {oldImage, newImage}, "candidate": {newImage}}},
		"a name twice":            {"/updates/apply-all", url.Values{"token": {tok}, "entry": {"bazarr", "bazarr"}, "running": {oldImage, oldImage}, "candidate": {newImage, newImage}}},
		"past a run's limit":      {"/updates/apply-all", many},
		"two for one update":      {"/updates/apply", url.Values{"token": {tok}, "entry": {"bazarr", "sonarr"}, "running": {oldImage, img(7)}, "candidate": {newImage, img(8)}}},
		"the same image twice":    {"/updates/apply", url.Values{"token": {tok}, "entry": {"bazarr"}, "running": {oldImage}, "candidate": {oldImage}}},
	} {
		eng := &fakeEngine{opID: opUpdateBazarr, updateID: testUpdateRun}
		w := newHarness(t, eng).do("POST", tc.path, tc.form.Encode(), as(allowed), "Origin: "+origin)
		if w.Code != http.StatusBadRequest || eng.times("ApplyUpdate")+eng.times("ApplyAll") != 0 {
			t.Errorf("%s: %d, the engine asked %d times", name, w.Code, eng.times("ApplyUpdate")+eng.times("ApplyAll"))
		}
	}
}

func TestUpdateRoutesKeepDiagnosticDetailsPrivate(t *testing.T) {
	const secret = "PRIVATE_FILE_NAME"
	form := url.Values{"token": {Token(testKey, allowed, noon)}, "entry": {"bazarr"}, "running": {oldImage}, "candidate": {newImage}}.Encode()
	run := "/updates/runs/" + testUpdateRun
	for _, tc := range []struct {
		method, path string
		err          error
		code         int
		want         string
	}{
		{"GET", updatesPath, fmt.Errorf("dial %s", secret), 503, "Updates are unavailable"},
		{"GET", run, &api.Error{Status: 500, Message: secret}, 503, "Updates are unavailable"},
		{"GET", run + "/status", fmt.Errorf("read %s", secret), 503, "status is unavailable"},
		{"GET", "/updates/check/status", fmt.Errorf("read %s", secret), 503, "status is unavailable"},
		{"POST", "/updates/check", &api.Error{Status: 409, Message: secret}, 409, "The update check couldn't start"},
		{"POST", "/updates/apply", &api.Error{Status: 503, Reason: api.ReasonPageOff, Message: secret}, 503, "switched off"},
		{"POST", "/updates/apply-all", &api.Error{Status: 400, Message: secret}, 400, "Update all didn't start"},
		{"POST", "/updates/apply-all", fmt.Errorf("timeout %s", secret), 503, "Update all may have started"},
	} {
		eng := &fakeEngine{stepErr: tc.err, err: tc.err, updates: engine.Updates{Runs: []engine.Run{{ID: testUpdateRun}}}}
		h := newHarness(t, eng)
		w := h.do(tc.method, tc.path, form, as(allowed), "Origin: "+origin)
		if w.Code != tc.code || !strings.Contains(text(w), tc.want) || strings.Contains(text(w)+strings.Join(h.logs, " "), secret) {
			t.Errorf("%s: %d %s %q", tc.path, w.Code, text(w), h.logs)
		}
	}
}

func TestUpdateRoutesRejectWrongIdentifiersAndPartialForms(t *testing.T) {
	form := url.Values{"token": {Token(testKey, allowed, noon)}, "entry": {"bazarr"}, "running": {oldImage}, "candidate": {newImage}}.Encode()
	eng := &fakeEngine{opID: opUpdateSonarr, updateID: testUpdateRun}
	h := newHarness(t, eng)
	for _, path := range []string{"/updates/apply", "/updates/apply-all", "/updates/check"} {
		w := h.do("POST", path, form+"&entry=%zz", as(allowed), "Origin: "+origin)
		if w.Code != 403 || len(eng.sentNow()) != 0 {
			t.Fatalf("malformed form triggered %s: %d", path, w.Code)
		}
	}
	for _, id := range []string{opUpdateSonarr, strings.Replace(opUpdateBazarr, "-update-", "-remove-", 1)} {
		eng.opID = id
		w := h.do("POST", "/updates/apply", form, as(allowed), "Origin: "+origin)
		if w.Code != 503 || w.Header().Get("Location") != "" || !strings.Contains(text(w), "may have started") {
			t.Errorf("redirected to unrelated operation %q: %d", id, w.Code)
		}
	}
	if link := updateOpLink("bazarr", opUpdateBazarr+"-2"); link != "/apps/bazarr/ops/"+opUpdateBazarr+"-2" {
		t.Errorf("collision suffix lost: %q", link)
	}
	for _, suffix := range []string{"", "/status"} {
		eng.runReads = []engine.Run{{ID: testUpdateRun + "-2", State: engine.RunRunning}}
		w := h.do("GET", "/updates/runs/"+testUpdateRun+suffix, "", as(allowed))
		if w.Code != 503 || strings.Contains(text(w), testUpdateRun+"-2") {
			t.Errorf("displayed a different run: %d %s", w.Code, text(w))
		}
	}
}
