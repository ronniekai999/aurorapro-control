package page

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

// Container updates 1.2c: Phase 1 may deploy before the Updates tab, so the
// page as deployed names the new op kinds (update, apply_settings): in
// Activity, on an op's page, in the busy and attention notices, and in its op
// links, for an entry outside the catalog too.

const (
	opUpdateSonarr = "20261208T031700123456789-update-sonarr"
	opApplyPlex    = "20261208T031800123456789-apply_settings-plex"
	opUpdateBazarr = "20261208T031900123456789-update-bazarr"
)

// entryOp is an op of entry app, its log's first line as the engine writes
// one ("→ update sonarr (from the command line)").
func entryOp(id, kind, app, state, first string, steps ...string) api.OpStatus {
	at := time.Date(2026, 12, 8, 3, 17, 0, 0, time.UTC)
	op := engine.Op{ID: id, Kind: kind, App: app, State: state, Started: at, By: engine.Root}
	if kind == "update" {
		op.Update = &engine.UpdateRun{Entry: engine.UpdateEntry{Name: app, Group: engine.GroupMedia, Services: []string{app}}}
	}
	log := []string{"03:17:00 → " + first + " (from the command line)"}
	for _, s := range steps {
		op.Steps = append(op.Steps, engine.Step{Name: s})
		log = append(log, "03:17:01 ✓ "+s)
	}
	return api.OpStatus{Op: op, Log: log}
}

// puttingBack models the API during live rollback or recover. The journal
// records the cause before the first undo, and the API marks the put-back
// as active.
func puttingBack(id, app string, recover bool) api.OpStatus {
	st := entryOp(id, "update", app, "running", "update "+app, "kept the running image", "tagged the new image",
		"compose's dry run shows only this entry's containers recreated", "made the new containers")
	st.PuttingBack = true
	st.Update.Phase = "probing"
	st.Undo = []engine.Undo{{Kind: "put_back", App: app}}
	cause := app + ": no answer in 10m0s; the last: answered 500"
	if recover {
		cause = "the engine stopped during update " + app
		st.Log = append(st.Log, "03:30:00 → "+cause)
	} else {
		st.Update.Failed = true
		st.Log = append(st.Log, "03:17:02 → waiting for "+app+" to answer (the Store waits up to 10 minutes)")
	}
	st.Error = cause
	st.Log = append(st.Log, "03:30:00 ✗ "+cause, "03:30:00 → putting things back")
	return st
}

func entryEngine(ops ...api.OpStatus) *fakeEngine {
	eng := &fakeEngine{apps: []api.CatalogApp{bazarr()}, ops: map[string]api.OpStatus{}}
	for _, st := range ops {
		eng.ops[st.ID] = st
		eng.activity = append(eng.activity, st.Op)
	}
	return eng
}

func TestOpIDsOfTheNewKindsAreTheEnginesOwn(t *testing.T) {
	for _, id := range []string{opUpdateSonarr, opApplyPlex, opUpdateBazarr, "20261208T031700123456789-update-wg-easy-2"} {
		if !opIDRE.MatchString(id) {
			t.Errorf("%s isn't taken", id)
		}
	}
	for _, id := range []string{"20261208T031700123456789-updates-sonarr", "20261208T031700123456789-apply-plex", "20261208T031700123456789-update_all-x"} {
		if opIDRE.MatchString(id) {
			t.Errorf("%s is taken", id)
		}
	}
}

func TestTheActivityTabNamesUpdatesAndApplySettings(t *testing.T) {
	putBack := entryOp(opUpdateBazarr, "update", "bazarr", "rolled_back", "update bazarr")
	putBack.Undo = []engine.Undo{{Kind: "put_back", App: "bazarr", Done: true}}
	early := entryOp("20261208T031700123456790-update-sonarr", "update", "sonarr", "rolled_back", "update sonarr")
	eng := entryEngine(
		putBack,
		entryOp(opApplyPlex, "apply_settings", "plex", "running", "apply plex's settings"),
		entryOp(opUpdateSonarr, "update", "sonarr", "done", "update sonarr"),
		early,
	)
	page := text(newHarness(t, eng).do("GET", "/activity", "", as(allowed)))
	tbody := page[strings.Index(page, "<tbody>"):]
	rows := regexp.MustCompile(`(?s)<tr>(.*?)</tr>`).FindAllStringSubmatch(tbody, -1)
	want := []struct{ what, state, link string }{
		{"Update Bazarr", "Failed, put back", "/apps/bazarr/ops/" + opUpdateBazarr},
		{"Apply settings for plex", "Running", "/apps/plex/ops/" + opApplyPlex},
		{"Update sonarr", "Done", "/apps/sonarr/ops/" + opUpdateSonarr},
		{"Update sonarr", "Failed</span>", "/apps/sonarr/ops/" + early.ID},
	}
	if len(rows) != len(want) {
		t.Fatalf("%d rows\n%s", len(rows), page)
	}
	for i, wr := range want {
		mustHave(t, wr.what, rows[i][1], wr.what, wr.state, `href="`+wr.link+`"`)
		mustNotHave(t, wr.what, rows[i][1], "Install", "Undo")
	}
}

// An op's page for an entry the catalog doesn't have is found by the op
// itself; for a Store app it's the app's. Each state says what happened in
// the update's or apply-settings' own words, never an install's or undo's.
func TestAnUpdatesOrApplySettingsOpPage(t *testing.T) {
	failed := entryOp(opUpdateSonarr, "update", "sonarr", "rolled_back", "update sonarr", "kept the running image")
	failed.Error = "sonarr: it didn't answer"
	failed.Undo = []engine.Undo{{Kind: "put_back", App: "sonarr", Done: true}}
	early := entryOp(opUpdateSonarr, "update", "sonarr", "rolled_back", "update sonarr")
	early.Error = "its running image couldn't be tagged to keep it"
	stuck := entryOp(opUpdateSonarr, "update", "sonarr", "rollback_failed", "update sonarr")
	stuck.Undo = []engine.Undo{{Kind: "put_back", App: "sonarr"}}
	stuck.Error = "sonarr: no answer in 10m0s; the last: answered 500"
	stuck.Left = []string{"put_back sonarr: its databases couldn't be restored, so it's left stopped; aurora-store recover tries again"}
	checked := entryOp(opUpdateSonarr, "update", "sonarr", "rolled_back", "update sonarr", "kept the running image")
	checked.Undo = []engine.Undo{{Kind: "put_back", App: "sonarr", Done: true}}
	// Recover can record a completed restore check without writing any files.
	checked.Update.Restored = map[string]engine.RestoredContainer{"sonarr": {ID: "c1"}}
	cleaned := entryOp(opUpdateSonarr, "update", "sonarr", "done", "update sonarr", "the new version answers")
	cleaned.Update.Cleaned = time.Date(2026, 12, 15, 3, 17, 0, 0, time.UTC)
	warned := entryOp(opApplyPlex, "apply_settings", "plex", "done", "apply plex's settings", "made plex's containers with their new settings")
	warned.Warnings = []string{"plex didn't answer after its settings were applied: 500"}
	broughtUp := entryOp(opApplyPlex, "apply_settings", "plex", "interrupted", "apply plex's settings")
	broughtUp.Undo = []engine.Undo{{Kind: "settings_up", App: "plex"}}
	guarded := entryOp(opUpdateSonarr, "update", "sonarr", "rolled_back", "update sonarr", "kept the running image", "tagged the new image")
	guarded.Error = "compose's dry run showed something besides this entry's own containers, so nothing was run"
	guarded.Undo = []engine.Undo{{Kind: "put_back", App: "sonarr", Done: true}}
	guarded.Warnings = []string{"sonarr didn't answer after the update was put back, but it ran its old image throughout: 500"}
	for name, c := range map[string]struct {
		st    api.OpStatus
		path  string
		wants []string
		never []string
	}{
		"an update running": {entryOp(opUpdateSonarr, "update", "sonarr", "running", "update sonarr"), "/apps/sonarr/ops/" + opUpdateSonarr,
			[]string{"In progress", "Updating sonarr", `<span aria-current="page">Update</span>`, "Starting…"}, nil},
		"an update done": {entryOp(opUpdateSonarr, "update", "sonarr", "done", "update sonarr", "the new version answers"), "/apps/sonarr/ops/" + opUpdateSonarr,
			[]string{"Updated", "sonarr runs its new image", "Back to the catalog"}, []string{"Install it again"}},
		"an update put back": {failed, "/apps/sonarr/ops/" + opUpdateSonarr,
			[]string{"Not updated", "The update was put back", "put the old image back on its tag", "What failed", "Put the update back", "then put back"},
			[]string{"its databases back"}},
		"an update that failed before the put-back was recorded": {early, "/apps/sonarr/ops/" + opUpdateSonarr,
			[]string{"Not updated", "The update didn't finish", "stopped before it changed the app's image tag or containers", "Its running image couldn't be tagged to keep it"},
			[]string{"The update was put back", "old image back on its tag", "tag still names that image", "then put back"}},
		"an update put back, with a recorded restore check": {checked, "/apps/sonarr/ops/" + opUpdateSonarr,
			[]string{"Put the update back", "then put back"}, []string{"its databases back", "databases restored"}},
		"an update whose rollback tag and any copies are gone": {cleaned, "/apps/sonarr/ops/" + opUpdateSonarr,
			[]string{"The rollback tag and any database copies from this update are gone"}, []string{"old image", "for at least a week", "The Store removed"}},
		// What to run is in what wasn't put back yet (Left), not in what
		// failed (the update's own cause).
		"a put-back that failed": {stuck, "/apps/sonarr/ops/" + opUpdateSonarr,
			[]string{"Needs you on the server", "</span>aurora-store status " + opUpdateSonarr, "</span>aurora-store recover", "The update failed", "before recover or abandon",
				"what wasn't put back yet, below, says what to run", "Not put back yet", "What failed"},
			[]string{"then put back", "what failed, below", "aurora-store abandon"}},
		// Its put-back, as the engine's record is while it runs: live, and
		// recover's (PR #51's review, round 3).
		"an update being put back": {puttingBack(opUpdateSonarr, "sonarr", false), "/apps/sonarr/ops/" + opUpdateSonarr,
			[]string{"Putting sonarr's update back", "Putting things back…"}, []string{"Updating sonarr"}},
		"an update recover is putting back": {puttingBack(opUpdateSonarr, "sonarr", true), "/apps/sonarr/ops/" + opUpdateSonarr,
			[]string{"Putting sonarr's update back", "Putting things back…"}, []string{"Updating sonarr"}},
		"a Store app's update": {entryOp(opUpdateBazarr, "update", "bazarr", "done", "update bazarr"), "/apps/bazarr/ops/" + opUpdateBazarr,
			[]string{"Updated", "Bazarr runs its new image", "Back to Bazarr"}, nil},
		"apply-settings running": {entryOp(opApplyPlex, "apply_settings", "plex", "running", "apply plex's settings"), "/apps/plex/ops/" + opApplyPlex,
			[]string{"Applying plex's settings", `<span aria-current="page">Apply settings</span>`, "Starting…"}, nil},
		// A done apply-settings with warnings may not have applied anything,
		// or may have left no container (PR #51's review): never "applied".
		"apply-settings done, with a warning": {warned, "/apps/plex/ops/" + opApplyPlex,
			[]string{"Ended with warnings", "plex's settings change needs a look", "Plex didn't answer after its settings were applied", "Read what's below"},
			[]string{"Install it again", "Settings applied", "runs with its compose settings", "were made again"}},
		"apply-settings done": {entryOp(opApplyPlex, "apply_settings", "plex", "done", "apply plex's settings", "made plex's containers with their new settings"), "/apps/plex/ops/" + opApplyPlex,
			[]string{"Settings applied", "plex runs with its compose settings"}, []string{"Read what's below"}},
		// Recover brings it up (settings_up): nothing is put back.
		"apply-settings interrupted, its settings_up to run": {broughtUp, "/apps/plex/ops/" + opApplyPlex,
			[]string{"Recovery will try to start the app with its Compose settings", "Start the app with its Compose settings", "aurora-store recover"}, []string{"then put back", "Put back, last change first", "settings up"}},
		// A put-back after a refusal (the guard's, Caddy's validate) made
		// nothing again and restored nothing (PR #51's review).
		"an update put back by the guard": {guarded, "/apps/sonarr/ops/" + opUpdateSonarr,
			[]string{"Not updated", "put the old image back on its tag", "Read what's below"},
			[]string{"containers made again from it", "its databases back"}},
		"an update interrupted": {entryOp(opUpdateSonarr, "update", "sonarr", "interrupted", "update sonarr"), "/apps/sonarr/ops/" + opUpdateSonarr,
			[]string{"It stopped before it ended", "aurora-store recover", "aurora-store status " + opUpdateSonarr}, nil},
		"apply-settings interrupted": {entryOp(opApplyPlex, "apply_settings", "plex", "interrupted", "apply plex's settings"), "/apps/plex/ops/" + opApplyPlex,
			[]string{"It stopped before it ended", "aurora-store recover"}, []string{"put it back"}},
		"an update set aside": {entryOp(opUpdateSonarr, "update", "sonarr", "abandoned", "update sonarr"), "/apps/sonarr/ops/" + opUpdateSonarr,
			[]string{"Set aside", "set aside on the server"}, []string{"aurora-store recover"}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newHarness(t, entryEngine(c.st)).do("GET", c.path, "", as(allowed))
			if w.Code != 200 {
				t.Fatalf("%d\n%s", w.Code, w.Body.String())
			}
			page := w.Body.String()
			mustHave(t, name, page, c.wants...)
			mustNotHave(t, name, page, append(c.never, "Installing", "Undoing", "Undo install", "The install", "The undo",
				`<span aria-current="page">Install</span>`)...)
		})
	}
	// Its status, which the page's script polls.
	w := newHarness(t, entryEngine(entryOp(opUpdateSonarr, "update", "sonarr", "running", "update sonarr"))).do("GET", "/apps/sonarr/ops/"+opUpdateSonarr+"/status", "", as(allowed))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"working":"Starting"`) {
		t.Errorf("its status: %d %s", w.Code, w.Body.String())
	}
	// Not an entry's op: still not in the catalog.
	if w := newHarness(t, entryEngine(entryOp(opUpdateSonarr, "update", "sonarr", "done", "update sonarr"))).do("GET", "/apps/radarr/ops/"+opUpdateSonarr, "", as(allowed)); w.Code != 404 {
		t.Errorf("another entry's path: %d", w.Code)
	}
}

// The poll reports that the update is being put back while the API's
// journal error is still empty; the initial page carries its next heading.
func TestAnUpdateSignalsItsPutBackOnTheNextPoll(t *testing.T) {
	st := entryOp(opUpdateBazarr, "update", "bazarr", "running", "update bazarr")
	eng := entryEngine(st)
	h := newHarness(t, eng)
	path := "/apps/bazarr/ops/" + opUpdateBazarr
	page := text(h.do("GET", path, "", as(allowed)))
	mustHave(t, "initial page", page, "Updating Bazarr", `data-put-back-title="Putting Bazarr's update back"`)

	before := h.do("GET", path+"/status", "", as(allowed))
	if before.Code != 200 || strings.Contains(before.Body.String(), `"putting_back"`) {
		t.Fatalf("before put-back: %d %s", before.Code, before.Body.String())
	}
	st.PuttingBack = true
	eng.ops[st.ID] = st
	after := h.do("GET", path+"/status", "", as(allowed))
	if after.Code != 200 || !strings.Contains(after.Body.String(), `"putting_back":true`) {
		t.Fatalf("while putting back: %d %s", after.Code, after.Body.String())
	}
	page = text(h.do("GET", path, "", as(allowed)))
	mustHave(t, "reopened page", page, ">Putting Bazarr's update back</h1>")
	mustNotHave(t, "reopened page", page, "What failed")
}

// The notices on an app's page while an update or apply-settings runs, or
// needs the server.
func TestTheNoticesNameUpdatesAndApplySettings(t *testing.T) {
	for name, c := range map[string]struct {
		st   api.OpStatus
		want string
	}{
		"an update running":      {entryOp(opUpdateSonarr, "update", "sonarr", "running", "update sonarr"), "The engine is updating sonarr"},
		"apply-settings running": {entryOp(opApplyPlex, "apply_settings", "plex", "running", "apply plex's settings"), "The engine is applying plex's settings"},
		"an update not put back": {entryOp(opUpdateSonarr, "update", "sonarr", "rollback_failed", "update sonarr"), "until it's dealt with"},
		// Its put-back, as the engine's record is while it runs (PR #51's
		// review, round 3).
		"an update being put back":          {puttingBack(opUpdateSonarr, "sonarr", false), "The engine is putting sonarr's update back"},
		"an update recover is putting back": {puttingBack(opUpdateSonarr, "sonarr", true), "The engine is putting sonarr's update back"},
		// Recover ends an apply-settings done, bringing the app up: nothing
		// is put back (PR #51's review).
		"apply-settings interrupted": {entryOp(opApplyPlex, "apply_settings", "plex", "interrupted", "apply plex's settings"), "until recover has ended it"},
		// The app's own page is then the op's.
		"a Store app's update runs": {entryOp(opUpdateBazarr, "update", "bazarr", "running", "update bazarr"), "Updating Bazarr"},
	} {
		t.Run(name, func(t *testing.T) {
			page := text(newHarness(t, entryEngine(c.st)).do("GET", "/apps/bazarr", "", as(allowed)))
			mustHave(t, name, page, c.want)
			mustNotHave(t, name, page, "installing sonarr", "installing plex", "install of sonarr")
			if strings.Contains(name, "putting back") || strings.Contains(name, "being put back") {
				mustNotHave(t, name, page, "The engine is updating sonarr")
			}
			if strings.Contains(name, "apply-settings") {
				mustNotHave(t, name, page, "put it back", "it's put back")
			}
		})
	}
}

// A done apply-settings or update with warnings reads so in Activity, in the
// warn tone (PR #51's review): it may not have applied anything.
func TestActivitySaysWhenAnEntryOpEndedWithWarnings(t *testing.T) {
	warned := entryOp(opApplyPlex, "apply_settings", "plex", "done", "apply plex's settings")
	warned.Warnings = []string{"plex's container isn't there"}
	eng := entryEngine(warned, entryOp(opUpdateSonarr, "update", "sonarr", "done", "update sonarr"))
	page := text(newHarness(t, eng).do("GET", "/activity", "", as(allowed)))
	tbody := page[strings.Index(page, "<tbody>"):]
	rows := regexp.MustCompile(`(?s)<tr>(.*?)</tr>`).FindAllStringSubmatch(tbody, -1)
	if len(rows) != 2 {
		t.Fatalf("%d rows", len(rows))
	}
	for _, r := range rows {
		switch {
		case strings.Contains(r[1], "plex"):
			mustHave(t, "plex", r[1], "Done, with warnings", "state-warn")
		default:
			mustHave(t, "sonarr", r[1], "Done", "state-ok")
			mustNotHave(t, "sonarr", r[1], "with warnings")
		}
	}
	mustNotHave(t, "the intro", page, "Its installs, undos and tile keys,")
}

// Every kind of op the engine starts has the page's own words and op links
// (PR #51's review: any other kind read as an install). A kind it doesn't
// know reads as an operation, never an install.
func TestEveryOpKindTheEngineStartsHasThePagesWords(t *testing.T) {
	kinds := map[string]bool{}
	files, err := filepath.Glob("../engine/*.go")
	if err != nil || len(files) == 0 {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`newOp\("([a-z_]+)"`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			kinds[m[1]] = true
		}
	}
	if len(kinds) < 4 {
		t.Fatalf("found only %v", kinds)
	}
	for k := range kinds {
		if verb(k) == verb("an unknown kind") || opWhat(&engine.Op{Kind: k, App: "x"}) == opWhat(&engine.Op{Kind: "an unknown kind", App: "x"}) {
			t.Errorf("%s has no words of its own", k)
		}
		if !opIDRE.MatchString("20261208T031700123456789-" + k + "-sonarr") {
			t.Errorf("%s's op ids aren't taken", k)
		}
	}
	for _, w := range []string{verb("an unknown kind"), opWhat(&engine.Op{Kind: "an unknown kind", App: "x"}),
		busyNotice(&engine.Op{Kind: "an unknown kind", App: "x"}, nil, "", zone{}).Message} {
		if strings.Contains(strings.ToLower(w), "install") {
			t.Errorf("an unknown kind reads as an install: %q", w)
		}
	}
}

// A kind the page doesn't know never reads as an install or an undo: in
// Activity, and on an op's page were one ever shown (PR #51's review).
func TestAnUnknownKindIsNeverAnInstallOrAnUndo(t *testing.T) {
	st := entryOp("20261208T031700123456789-later_kind-bazarr", "later_kind", "bazarr", "done", "later")
	page := text(newHarness(t, entryEngine(st)).do("GET", "/activity", "", as(allowed)))
	tbody := page[strings.Index(page, "<tbody>"):]
	mustNotHave(t, "activity", tbody, "Install", "Undo")
	mustHave(t, "activity", tbody, "Operation")
	for _, state := range []string{"running", "done", "rolled_back"} {
		st.State = state
		v := newOpView(st, &appView{ID: "bazarr", Name: "Bazarr"}, "example.com", zone{})
		for _, w := range []string{v.Eyebrow, v.Headline, v.Lede} {
			if strings.Contains(strings.ToLower(w), "install") || strings.Contains(strings.ToLower(w), "undo") {
				t.Errorf("%s: %q", state, w)
			}
		}
	}
}

// An update that was part of an Update all run (step 1.4) says so, in
// Activity and on its page; one started alone doesn't. A run has no
// Activity line of its own (it isn't journaled).
func TestARunsOpsSayTheyWerePartOfUpdateAll(t *testing.T) {
	inRun := entryOp(opUpdateSonarr, "update", "sonarr", "done", "update sonarr")
	inRun.Run = "20261208T031700000000000-update_all"
	alone := entryOp(opUpdateBazarr, "update", "bazarr", "done", "update bazarr")
	h := newHarness(t, entryEngine(inRun, alone))
	page := text(h.do("GET", "/activity", "", as(allowed)))
	tbody := page[strings.Index(page, "<tbody>"):]
	rows := regexp.MustCompile(`(?s)<tr>(.*?)</tr>`).FindAllStringSubmatch(tbody, -1)
	if len(rows) != 2 {
		t.Fatalf("%d rows\n%s", len(rows), page)
	}
	mustHave(t, "the run's op", rows[0][1], "Update sonarr, part of Update all")
	mustNotHave(t, "the op alone", rows[1][1], "Update all")
	mustHave(t, "the run's op page", text(h.do("GET", "/apps/sonarr/ops/"+opUpdateSonarr, "", as(allowed))), "It was part of an Update all run")
	mustNotHave(t, "the op page alone", text(h.do("GET", "/apps/bazarr/ops/"+opUpdateBazarr, "", as(allowed))), "Update all")
}

// A run's id is never read as an app's op: the op pages and their status
// answer it 404 without asking the engine (a run has no app; step 2.1 adds
// its view).
func TestARunsIDIsNoAppsOp(t *testing.T) {
	const run = "20261208T031700000000000-update_all"
	h := newHarness(t, entryEngine())
	for _, path := range []string{"/apps/sonarr/ops/" + run, "/apps/sonarr/ops/" + run + "/status", "/apps/bazarr/ops/" + run} {
		if w := h.do("GET", path, "", as(allowed)); w.Code != 404 {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}

// A failed put-back whose new version ran on its files before their copies
// were complete ends rollback_failed for a person to abandon (engine
// leaveNewRan), once the stop is confirmed. Both the page and the attention
// notice offer recover while the stop is uncertain.
func TestAFailedPutBackGivesTheCommandItsLeftNames(t *testing.T) {
	newRan := func(copies engine.CopyRow, complete bool) api.OpStatus {
		st := entryOp(opUpdateSonarr, "update", "sonarr", "rollback_failed", "update sonarr", "kept the running image", "tagged the new image")
		st.Error = "compose's dry run showed something besides this entry's own containers, so nothing was run"
		st.Undo = []engine.Undo{{Kind: "put_back", App: "sonarr"}}
		st.Update.Entry.Copies, st.Update.NewRan, st.Update.CopiesComplete = copies, true, complete
		st.Update.UncopiedLeftStopped = true
		st.Update.Containers = map[string]string{"sonarr": "original-sonarr"}
		st.Left = []string{"put_back sonarr: the new version ran on its files before their copies were complete, so the old version isn't started on them and its containers are left stopped. Run aurora-store abandon " +
			opUpdateSonarr + ", then start the new version (its reference still names it) or put back your own backup of its files"}
		return st
	}
	db := engine.CopyRow{Files: []string{"sonarr.db"}}
	for name, c := range map[string]struct {
		st      api.OpStatus
		abandon bool
	}{
		"its new version ran before its copies were complete": {newRan(db, false), true},
		"a whole copy's":                   {newRan(engine.CopyRow{Whole: true}, false), true},
		"its copies were complete":         {newRan(db, true), false},
		"an entry with nothing to copy":    {newRan(engine.CopyRow{}, false), false},
		"a put-back that failed otherwise": {func() api.OpStatus { st := newRan(db, false); st.Update.NewRan = false; return st }(), false},
		"docker failed to stop a container with no complete copy": {func() api.OpStatus {
			st := newRan(db, false)
			st.Update.UncopiedLeftStopped = false
			st.Left = []string{"put_back sonarr: the new version ran on its files before their copies were complete, and its containers couldn't be stopped: stop them by hand"}
			return st
		}(), false},
		"the journal has no recorded services": {func() api.OpStatus {
			st := newRan(db, false)
			st.Update.Entry.Services = nil
			return st
		}(), false},
		// Interrupted, recover runs its put-back first: it stops the new
		// version and ends rollback_failed, saying to abandon it.
		"interrupted, its new version ran before its copies were complete": {func() api.OpStatus {
			st := newRan(db, false)
			st.State, st.Left = "interrupted", nil
			return st
		}(), false},
	} {
		t.Run(name, func(t *testing.T) {
			eng := entryEngine(c.st)
			opPage := text(newHarness(t, eng).do("GET", "/apps/sonarr/ops/"+opUpdateSonarr, "", as(allowed)))
			notice := text(newHarness(t, eng).do("GET", "/apps/bazarr", "", as(allowed)))
			for what, page := range map[string]string{"its page": opPage, "the notice": notice} {
				mustHave(t, what, page, "</span>aurora-store status "+opUpdateSonarr)
				if c.abandon {
					mustHave(t, what, page, "</span>aurora-store abandon "+opUpdateSonarr, "before their copies were complete", "Verify its containers are still stopped", "start the new version")
					mustNotHave(t, what, page, "</span>aurora-store recover")
				} else {
					mustHave(t, what, page, "</span>aurora-store recover")
					mustNotHave(t, what, page, "</span>aurora-store abandon")
				}
			}
			if c.st.State == "rollback_failed" {
				mustHave(t, "its page", opPage, "Not put back yet")
			}
		})
	}
}

// Only an update's or an apply-settings' op is found by the op itself
// (entryOpApp): an install, undo or tile key of an App ID that's neither in
// the catalog nor a draft is no app's, and its page isn't there.
func TestOnlyAnEntrysOpIsFoundByTheOp(t *testing.T) {
	for _, kind := range []string{"install", "remove", "tilekey"} {
		id := "20261208T031700123456789-" + kind + "-sonarr"
		st := entryOp(id, kind, "sonarr", "done", kind+" sonarr", "a step")
		st.Update = nil
		w := newHarness(t, entryEngine(st)).do("GET", "/apps/sonarr/ops/"+id, "", as(allowed))
		if w.Code != 404 {
			t.Errorf("%s: %d", kind, w.Code)
		}
		mustHave(t, kind, text(w), "That app isn't in the catalog")
	}
}

// An apply-settings' undo brings its app up: the panel says recover does
// that only while recover still runs it (an op interrupted, or whose
// put-back failed), never once it's set aside.
func TestTheBringUpPanelSaysRecoverOnlyWhileRecoverRunsIt(t *testing.T) {
	for state, c := range map[string]struct {
		done  bool
		wants []string
		never []string
	}{
		"interrupted":                        {false, []string{"Recovery will try to start the app with its Compose settings"}, nil},
		"rollback_failed":                    {false, []string{"Recovery will try to start the app with its Compose settings"}, nil},
		"abandoned":                          {false, []string{"Not brought up: nothing more runs on it"}, []string{"Recovery will try"}},
		"abandoned, after it was brought up": {true, []string{"Recovery finished its attempt. Check the log for the result."}, []string{"Recovery will try", "Not brought up"}},
	} {
		t.Run(state, func(t *testing.T) {
			st := entryOp(opApplyPlex, "apply_settings", "plex", strings.TrimSuffix(state, ", after it was brought up"), "apply plex's settings")
			st.Undo = []engine.Undo{{Kind: "settings_up", App: "plex", Done: c.done}}
			page := text(newHarness(t, entryEngine(st)).do("GET", "/apps/plex/ops/"+opApplyPlex, "", as(allowed)))
			mustHave(t, state, page, c.wants...)
			mustNotHave(t, state, page, append(c.never, "Put back, last change first", "then put back")...)
		})
	}
}

func TestAbandonedUpdateDoesNotOfferPreviousRecoveryCommands(t *testing.T) {
	st := entryOp(opUpdateSonarr, "update", "sonarr", "abandoned", "update sonarr")
	st.Left = []string{"aurora-store recover tries again"}
	page := text(newHarness(t, entryEngine(st)).do("GET", "/apps/sonarr/ops/"+opUpdateSonarr, "", as(allowed)))
	mustHave(t, "abandoned", page, "Set aside")
	mustNotHave(t, "abandoned", page, "Not put back yet", "aurora-store recover")
}
