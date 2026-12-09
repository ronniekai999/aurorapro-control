package page

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

// recordedName is the Tinyauth name an op was started with, as the engine
// keeps it: never the signed-in name in these tests, so a page that showed
// it couldn't pass for showing who is signed in.
const recordedName = "recorded.name@example.org"

func byPage() engine.Who { return engine.Who{Via: "page", UID: 990, Name: recordedName} }

// main is a page's <main>: what it shows under the top bar (which says who
// is signed in).
func mainOf(page string) string {
	i, j := strings.Index(page, "<main"), strings.Index(page, "</main>")
	if i < 0 || j < i {
		return ""
	}
	return page[i:j]
}

func activityEngine() *fakeEngine {
	eng := installed("subs", "Download", true)
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	eng.activity = []engine.Op{
		{ID: opRemove, Kind: "remove", App: "bazarr", State: "running", Started: at.Add(10 * time.Minute), By: byPage()},
		{ID: opInstall, Kind: "install", App: "bazarr", State: "done", Started: at, Ended: at.Add(35 * time.Second), By: byPage()},
		{ID: "20261128T110000123456789-install-bazarr", Kind: "install", App: "bazarr", State: "rolled_back", Started: at.Add(-time.Hour), Ended: at.Add(-time.Hour + 3*time.Minute + 2*time.Second), By: engine.Root},
		{ID: opOther, Kind: "install", App: "dozzle", State: "interrupted", Started: at.Add(-time.Minute), By: engine.Root},
		{ID: "20261127T090000123456789-install-bazarr", Kind: "install", App: "bazarr", State: "rollback_failed", Started: at.Add(-27 * time.Hour)},
		{ID: "20261127T080000123456789-remove-bazarr", Kind: "remove", App: "bazarr", State: "abandoned", Started: at.Add(-28 * time.Hour), By: byPage()},
		{ID: "not-an-id-the-engine-makes", Kind: "install", App: "bazarr", State: "done", Started: at.Add(-29 * time.Hour), By: engine.Root},
	}
	return eng
}

// The Installed tab reads the engine's installed records: each app's
// address, group, check, settings folder and install, with Open and Undo.
func TestTheInstalledTab(t *testing.T) {
	eng := installed("subs", "Download", true)
	eng.zone = "America/Indiana/Indianapolis"
	at := time.Date(2026, 11, 28, 9, 30, 0, 0, time.UTC)
	eng.recs[0].Installed = at
	// An app the catalog no longer has: listed, with no page or undo here.
	eng.recs = append(eng.recs, api.InstalledApp{Record: engine.Record{App: "oldapp", Settings: catalog.Settings{Subdomain: "old", Group: "Watch"}, Op: "20261101T000000000000000-install-oldapp"}})
	hs := newHarness(t, eng)
	w := hs.do("GET", "/installed", "", as(allowed))
	page := w.Body.String()
	if w.Code != 200 {
		t.Fatalf("%d\n%s", w.Code, page)
	}
	mustHave(t, "the Installed tab", page,
		`href="/installed" aria-current="page">Installed<span class="count">2</span>`, "Installed · 2 apps",
		`<a href="/apps/bazarr">Bazarr</a>`, "Finds and downloads subtitles", `href="https://subs.example.org"`, ">subs.example.org<", "Download",
		"Uptime Kuma check</dt><dd>Yes", "/srv/appdata/bazarr", `href="/apps/bazarr/ops/`+opInstall+`">28 Nov 2026, 4:30 AM EST`,
		`href="/apps/bazarr/undo"`, "Undo", "Open",
		// The app the catalog no longer has.
		">oldapp<", "https://old.example.org", "isn't in the Store's catalog any more", "the Store can't undo it", "Watch")
	mustNotHave(t, "the Installed tab", page, `href="/apps/oldapp`, "Nothing installed", "Manage", `action="/updates`, "Update all")
	if !eng.askedFor("Installed") || eng.askedFor("Review", "Install", "Remove") {
		t.Errorf("the engine was asked %v", eng.asked)
	}
	// Nothing installed.
	page = newHarness(t, catalogEngine()).do("GET", "/installed", "", as(allowed)).Body.String()
	mustHave(t, "the empty Installed tab", page, "Nothing installed from the Store yet", "Installed · 0 apps", `href="/">Go to the catalog`,
		`>Installed<span class="count">0</span>`)
	// The engine down.
	if w := newHarness(t, &fakeEngine{err: errors.New("dial unix: no such file")}).do("GET", "/installed", "", as(allowed)); w.Code != 503 {
		t.Fatalf("the engine down: %d", w.Code)
	}
}

// The Activity tab: the engine's ops, newest first as it lists them, each
// with its kind, app, state, when and where it was started from, linked to
// its op page. Never who started it: the name stays in the engine's record.
func TestTheActivityTab(t *testing.T) {
	eng := activityEngine()
	eng.apps = append(eng.apps, api.CatalogApp{ID: "dozzle", Name: "Dozzle", Defaults: catalog.Settings{Subdomain: "dozzle", Group: "Run the server"}})
	hs := newHarness(t, eng)
	w := hs.do("GET", "/activity", "", as(allowed))
	page := text(w)
	if w.Code != 200 {
		t.Fatalf("%d\n%s", w.Code, page)
	}
	if strings.Contains(w.Body.String(), recordedName) || strings.Contains(page, recordedName) || strings.Contains(page, "990") {
		t.Fatal("the Activity tab shows who started an op")
	}
	tbody := page[strings.Index(page, "<tbody>"):]
	rows := regexp.MustCompile(`(?s)<tr>(.*?)</tr>`).FindAllStringSubmatch(tbody, -1)
	want := []struct{ what, state, from, took, link string }{
		{"Undo Bazarr", "Running", "Store page", "", "/apps/bazarr/ops/" + opRemove},
		{"Install Bazarr", "Done", "Store page", "took 35 s", "/apps/bazarr/ops/" + opInstall},
		{"Install Bazarr", "Failed, put back", "Command line", "took 3 min 2 s", "/apps/bazarr/ops/20261128T110000123456789-install-bazarr"},
		{"Install Dozzle", "Stopped before it ended: needs the server", "Command line", "", "/apps/dozzle/ops/" + opOther},
		{"Install Bazarr", "Put-back failed: needs the server", "Not recorded", "", "/apps/bazarr/ops/20261127T090000123456789-install-bazarr"},
		{"Undo Bazarr", "Set aside", "Store page", "", "/apps/bazarr/ops/20261127T080000123456789-remove-bazarr"},
		{"Install Bazarr", "Done", "Command line", "", ""},
	}
	if len(rows) != len(want) {
		t.Fatalf("%d rows, want %d\n%s", len(rows), len(want), page)
	}
	for i, wr := range want {
		row := rows[i][1]
		mustHave(t, fmt.Sprintf("row %d", i), row, wr.what, wr.state, "Started from: </span>"+wr.from, eng.activity[i].ID,
			zone{}.Date(eng.activity[i].Started))
		if wr.took != "" {
			mustHave(t, fmt.Sprintf("row %d", i), row, wr.took)
		} else {
			mustNotHave(t, fmt.Sprintf("row %d", i), row, "took ")
		}
		if wr.link != "" {
			mustHave(t, fmt.Sprintf("row %d", i), row, `href="`+wr.link+`"`, "Steps and log")
		} else {
			mustNotHave(t, fmt.Sprintf("row %d", i), row, "href=")
		}
	}
	mustHave(t, "the Activity tab", page, `href="/activity" aria-current="page">Activity<span class="count">7</span>`, "Activity · 7 operations")
	// The Activity is read once for the tab and its count.
	if eng.times("Activity") != 1 {
		t.Errorf("the activity was read %d times", eng.times("Activity"))
	}
	// An op of an app the catalog doesn't have isn't linked: its page is the
	// app's.
	eng = activityEngine()
	page = newHarness(t, eng).do("GET", "/activity", "", as(allowed)).Body.String()
	if strings.Contains(page, `href="/apps/dozzle`) || !strings.Contains(page, "Install dozzle") {
		t.Error("an app the catalog doesn't have")
	}
	// None yet.
	page = newHarness(t, catalogEngine()).do("GET", "/activity", "", as(allowed)).Body.String()
	mustHave(t, "the empty Activity tab", page, "No operations yet", `>Activity<span class="count">0</span>`)
	// The engine down, or refusing the activity.
	for name, err := range map[string]error{"down": errors.New("dial unix: no such file"), "off": &api.Error{Status: 503, Reason: api.ReasonPageOff, Message: "no answer from Docker"}} {
		if w := newHarness(t, &fakeEngine{apps: []api.CatalogApp{bazarr()}, err: err}).do("GET", "/activity", "", as(allowed)); w.Code != 503 {
			t.Errorf("the engine %s: %d", name, w.Code)
		}
	}
	// The log names no one.
	for _, l := range hs.logs {
		if strings.Contains(l, recordedName) || strings.Contains(l, allowed) {
			t.Errorf("the log line %q", l)
		}
	}
}

// No page shows who started an op: not the op's page, not its status, not
// the app's page while it runs.
func TestNoPageShowsWhoStartedAnOp(t *testing.T) {
	eng := activityEngine()
	run := fakeOp(opRemove, "remove", "running", "Caddy route removed")
	run.By = byPage()
	done := fakeOp(opInstall, "install", "done", "Image ready")
	done.By = byPage()
	eng.ops = map[string]api.OpStatus{opRemove: run, opInstall: done}
	hs := newHarness(t, eng)
	for _, path := range []string{"/", "/installed", "/activity", "/apps/bazarr", "/apps/bazarr/undo", "/apps/bazarr/ops/" + opRemove,
		"/apps/bazarr/ops/" + opRemove + "/status", "/apps/bazarr/ops/" + opInstall, "/api/summary"} {
		w := hs.do("GET", path, "", as(allowed))
		if w.Code != 200 {
			t.Errorf("%s: %d", path, w.Code)
		}
		if strings.Contains(text(w), recordedName) {
			t.Errorf("%s shows who started an op", path)
		}
	}
}

// Every screen that reads the catalog shows the nav's three counts; the 504
// shows the two it read before sending, and asks for no activity.
func TestTheNavCountsOnEveryScreen(t *testing.T) {
	counts := func(t *testing.T, what, page string, activity bool) {
		t.Helper()
		mustHave(t, what, page, `>Catalog<span class="count">1</span>`, `>Installed<span class="count">1</span>`)
		if activity {
			mustHave(t, what, page, `>Activity<span class="count">2</span>`)
		} else {
			mustHave(t, what, page, `>Activity</a>`)
		}
	}
	two := func() *fakeEngine {
		eng := installed("subs", "Download", true)
		eng.activity = []engine.Op{fakeOp(opInstall, "install", "done").Op, fakeOp(opOther, "install", "done").Op}
		eng.ops = map[string]api.OpStatus{opInstall: fakeOp(opInstall, "install", "done")}
		return eng
	}
	for _, c := range []struct {
		name, method, path string
		current            string
	}{
		{"the catalog", "GET", "/", "catalog"},
		{"the Installed tab", "GET", "/installed", "installed"},
		{"the Activity tab", "GET", "/activity", "activity"},
		{"an app's page", "GET", "/apps/bazarr", "catalog"},
		{"the undo's confirm", "GET", "/apps/bazarr/undo", "catalog"},
		{"an op's page", "GET", "/apps/bazarr/ops/" + opInstall, "activity"},
		{"an app not in the catalog", "GET", "/apps/portainer", "catalog"},
	} {
		eng := two()
		w := newHarness(t, eng).do(c.method, c.path, "", as(allowed))
		counts(t, c.name, w.Body.String(), true)
		if !regexp.MustCompile(`href="[^"]*" aria-current="page">` + map[string]string{"catalog": "Catalog", "installed": "Installed", "activity": "Activity"}[c.current]).MatchString(w.Body.String()) {
			t.Errorf("%s isn't under %s", c.name, c.current)
		}
		if n := eng.times("Activity"); n > 1 {
			t.Errorf("%s read the activity %d times", c.name, n)
		}
	}
	// A review, an install refused, and an undo whose install changed.
	eng := catalogEngine()
	eng.activity = []engine.Op{fakeOp(opInstall, "install", "done").Op, fakeOp(opOther, "install", "done").Op}
	r := newHarness(t, eng).post("/apps/bazarr/review", formOf("subs", "Download", true))
	mustHave(t, "a review", body(r), `>Catalog<span class="count">1</span>`, `>Installed<span class="count">0</span>`, `>Activity<span class="count">2</span>`)
	eng = two()
	eng.apps[0].Installed = false
	eng.recs = nil
	eng.stepErr = &api.Error{Status: 400, Message: "the server changed since this review was made; review it again"}
	form := formOf("subs", "Download", true)
	form.Set("hash", fakeHash)
	r = newHarness(t, eng).post("/apps/bazarr/install", form)
	mustHave(t, "an install refused", body(r), `>Catalog<span class="count">1</span>`, `>Activity<span class="count">2</span>`)
	r = newHarness(t, two()).post("/apps/bazarr/remove", map[string][]string{"install": {"20261128T130000123456789-install-bazarr"}})
	counts(t, "an undo whose install changed", body(r), true)

	// The 504 (no answer to an install or an undo): the catalog's and the
	// installed counts, read before it was sent; the activity's isn't asked
	// for, since the engine has just not answered.
	for name, path := range map[string]string{"install": "/apps/bazarr/install", "undo": "/apps/bazarr/remove"} {
		eng := two()
		if name == "install" {
			eng.apps[0].Installed = false
			eng.recs = nil
		}
		eng.stepErr = context.DeadlineExceeded
		form := formOf("subs", "Download", true)
		form.Set("hash", fakeHash)
		form.Set("install", opInstall)
		r := newHarness(t, eng).post(path, form)
		page := body(r)
		if r.StatusCode != 504 {
			t.Fatalf("%s: %d", name, r.StatusCode)
		}
		installedN := "1"
		if name == "install" {
			installedN = "0"
		}
		mustHave(t, "the 504 after an "+name, page, `>Catalog<span class="count">1</span>`, `>Installed<span class="count">`+installedN+`</span>`, `>Activity</a>`)
		if eng.askedFor("Activity") {
			t.Errorf("the 504 after an %s asked for the activity", name)
		}
	}
	// A page with no engine answer has no counts.
	page := newHarness(t, &fakeEngine{err: errors.New("dial unix: no such file")}).do("GET", "/", "", as(allowed)).Body.String()
	mustNotHave(t, "the engine down", page, `class="count"`)
	page = newHarness(t, catalogEngine()).do("GET", "/nowhere", "", as(allowed)).Body.String()
	mustNotHave(t, "a page that isn't there", page, `class="count"`)
}
