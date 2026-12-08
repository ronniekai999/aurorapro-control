package page

import (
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
	eng := entryEngine(
		entryOp(opUpdateBazarr, "update", "bazarr", "rolled_back", "update bazarr"),
		entryOp(opApplyPlex, "apply_settings", "plex", "running", "apply plex's settings"),
		entryOp(opUpdateSonarr, "update", "sonarr", "done", "update sonarr"),
	)
	page := text(newHarness(t, eng).do("GET", "/activity", "", as(allowed)))
	tbody := page[strings.Index(page, "<tbody>"):]
	rows := regexp.MustCompile(`(?s)<tr>(.*?)</tr>`).FindAllStringSubmatch(tbody, -1)
	want := []struct{ what, state, link string }{
		{"Update Bazarr", "Failed, put back", "/apps/bazarr/ops/" + opUpdateBazarr},
		{"Apply settings for plex", "Running", "/apps/plex/ops/" + opApplyPlex},
		{"Update sonarr", "Done", "/apps/sonarr/ops/" + opUpdateSonarr},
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
	stuck := entryOp(opUpdateSonarr, "update", "sonarr", "rollback_failed", "update sonarr")
	warned := entryOp(opApplyPlex, "apply_settings", "plex", "done", "apply plex's settings", "made plex's containers with their new settings")
	warned.Warnings = []string{"plex didn't answer after its settings were applied: 500"}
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
			[]string{"Not updated", "The update was put back", "its old image", "What failed", "Put the old image and its databases back"}, nil},
		"a put-back that failed": {stuck, "/apps/sonarr/ops/" + opUpdateSonarr,
			[]string{"Needs you on the server", "aurora-store status " + opUpdateSonarr, "aurora-store recover", "The update failed"}, nil},
		"a Store app's update": {entryOp(opUpdateBazarr, "update", "bazarr", "done", "update bazarr"), "/apps/bazarr/ops/" + opUpdateBazarr,
			[]string{"Updated", "Bazarr runs its new image", "Back to Bazarr"}, nil},
		"apply-settings running": {entryOp(opApplyPlex, "apply_settings", "plex", "running", "apply plex's settings"), "/apps/plex/ops/" + opApplyPlex,
			[]string{"Applying plex's settings", `<span aria-current="page">Apply settings</span>`, "Starting…"}, nil},
		"apply-settings done, with a warning": {warned, "/apps/plex/ops/" + opApplyPlex,
			[]string{"Settings applied", "plex runs with its compose settings", "Plex didn't answer after its settings were applied", "Read what's below"}, []string{"Install it again"}},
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

// The notices on an app's page while an update or apply-settings runs, or
// needs the server.
func TestTheNoticesNameUpdatesAndApplySettings(t *testing.T) {
	for name, c := range map[string]struct {
		st   api.OpStatus
		want string
	}{
		"an update running":      {entryOp(opUpdateSonarr, "update", "sonarr", "running", "update sonarr"), "The engine is updating sonarr"},
		"apply-settings running": {entryOp(opApplyPlex, "apply_settings", "plex", "running", "apply plex's settings"), "The engine is applying plex's settings"},
		"an update not put back": {entryOp(opUpdateSonarr, "update", "sonarr", "rollback_failed", "update sonarr"), "Its update of sonarr failed"},
		// The app's own page is then the op's.
		"a Store app's update runs": {entryOp(opUpdateBazarr, "update", "bazarr", "running", "update bazarr"), "Updating Bazarr"},
	} {
		t.Run(name, func(t *testing.T) {
			page := text(newHarness(t, entryEngine(c.st)).do("GET", "/apps/bazarr", "", as(allowed)))
			mustHave(t, name, page, c.want)
			mustNotHave(t, name, page, "installing sonarr", "installing plex", "install of sonarr")
		})
	}
}
