package page

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

const (
	opInstall = "20261128T120000123456789-install-bazarr"
	opRemove  = "20261128T121000123456789-remove-bazarr"
	opOther   = "20261128T115900123456789-install-dozzle"
	// A draft's ops (lidarr's, from draftLidarr).
	opDraftInstall = "20261128T120500123456789-install-lidarr"
	opDraftRemove  = "20261128T121500123456789-remove-lidarr"
	fakeHash       = "abababababababababababababababababababababababababababababababab"
)

// passingReview is a review whose checks all pass, as the engine draws one.
func passingReview(app string, s catalog.Settings) engine.Review {
	return engine.Review{
		App: app, Name: "Bazarr", Settings: s,
		Address: "https://" + s.Subdomain + ".example.org", AppData: "/srv/appdata/" + app,
		Files: []engine.FileChange{
			{Path: "apps/" + app + "/compose.yaml", Action: "new", Lines: []string{"services:", "  " + app + ":", "    image: lscr.io/linuxserver/bazarr:latest", "    labels:", "      homepage.description: <subtitles> & more"},
				Note: "Starts without the homepage.widget labels; they go in, with the restart, once Bazarr has written its API key."},
			{Path: "caddy-apps/" + app + ".caddy", Action: "new", Lines: []string{s.Subdomain + ".{$DOMAIN} {", "  import tinyauth", "}"}},
			{Path: "apps/" + app + "/.env", Action: "new", Note: "HOMEPAGE_KEY: Bazarr's API key, read from its settings for the tile. Mode 0600; not shown."},
			{Path: "apps/" + app + "/store.json", Action: "new", Lines: []string{"{", `  "app": "bazarr"`, "}"}, Note: "The Store's record of the install."},
		},
		Checks: []engine.Check{{Name: "Not installed yet", OK: true}, {Name: "Address free: " + s.Subdomain + ".example.org", OK: true}, {Name: "Compose file valid", OK: true}},
		Risks:  []string{"It joins the stack's network, mediastack_default, where it can reach the arrs' web ports."},
		OK:     true, Hash: fakeHash,
	}
}

func installed(sub, group string, kuma bool) *fakeEngine {
	eng := catalogEngine()
	eng.apps[0].Installed = true
	eng.recs = []api.InstalledApp{{Record: engine.Record{App: "bazarr", Settings: catalog.Settings{Subdomain: sub, Group: group, Kuma: kuma}, Op: opInstall},
		Address: "https://" + sub + ".example.org", AppData: "/srv/appdata/bazarr"}}
	return eng
}

// undoForm is the undo's confirm as sent: the install it describes.
func undoForm() url.Values { return url.Values{"install": {opInstall}} }

func fakeOp(id, kind, state string, steps ...string) api.OpStatus {
	op := engine.Op{ID: id, Kind: kind, App: strings.SplitN(id, "-", 3)[2], State: state,
		Settings: catalog.Settings{Subdomain: "subs", Group: "Download", Kuma: true},
		Started:  time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)}
	log := []string{"12:00:00 → " + kind + " bazarr (from the Store page)"}
	for _, s := range steps {
		op.Steps = append(op.Steps, engine.Step{Name: s})
		log = append(log, "12:00:01 ✓ "+s)
	}
	return api.OpStatus{Op: op, Log: log}
}

// post sends a form as the page's own would: the page's Origin and token.
func (hs *harness) post(path string, form url.Values) *http.Response {
	hs.t.Helper()
	form.Set("token", Token(testKey, allowed, noon))
	w := hs.do("POST", path, form.Encode(), as(allowed), "Origin: "+origin, "Sec-Fetch-Site: same-origin")
	return w.Result()
}

func body(r *http.Response) string {
	var b strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := r.Body.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return b.String()
}

func formOf(sub, group string, kuma bool) url.Values {
	v := url.Values{"subdomain": {sub}, "group": {group}}
	if kuma {
		v.Set("kuma", "on")
	}
	return v
}

// mustHave checks that page shows each of wants. An apostrophe is matched
// whether html/template escaped it (in data) or not (in the template's own
// words); every other escape must be as written.
func mustHave(t *testing.T, what, page string, wants ...string) {
	t.Helper()
	page = strings.ReplaceAll(page, "&#39;", "'")
	for _, w := range wants {
		if !strings.Contains(page, w) {
			t.Errorf("%s doesn't show %q", what, w)
		}
	}
}

func mustNotHave(t *testing.T, what, page string, nevers ...string) {
	t.Helper()
	page = strings.ReplaceAll(page, "&#39;", "'")
	for _, n := range nevers {
		if strings.Contains(page, n) {
			t.Errorf("%s shows %q", what, n)
		}
	}
}

// ---- the settings form and the review --------------------------------------------

func TestAReviewShowsWhatAnInstallWouldDo(t *testing.T) {
	eng := catalogEngine()
	hs := newHarness(t, eng)
	r := hs.post("/apps/bazarr/review", formOf("subs", "Download", true))
	page := body(r)
	if r.StatusCode != 200 {
		t.Fatalf("%d\n%s", r.StatusCode, page)
	}
	if len(eng.sent) != 1 || eng.sent[0] != (sent{Method: "Review", App: "bazarr", Settings: catalog.Settings{Subdomain: "subs", Group: "Download", Kuma: true}, User: allowed}) {
		t.Fatalf("the engine was asked %+v", eng.sent)
	}
	mustHave(t, "the review", page,
		"Every check passed", "Nothing has run yet",
		"New compose file", "apps/bazarr/compose.yaml", "+5", "New Caddy route", "caddy-apps/bazarr.caddy", "+3",
		"Its keys (not shown)", "HOMEPAGE_KEY", "The Store's record",
		"Dashboard tile", "Download → Bazarr", "Uptime Kuma check", "HTTP · subs.example.org", "New settings folder", "/srv/appdata/bazarr",
		"Checks · 3 run, 0 failed", "Address free: subs.example.org", "mediastack_default",
		"homepage.description: &lt;subtitles&gt; &amp; more", "Starts without the homepage.widget labels",
		`action="/apps/bazarr/install"`, `name="hash" value="`+fakeHash+`"`, `name="subdomain" value="subs"`, `name="group" value="Download"`, `name="kuma" value="on"`,
		"Install Bazarr", `href="/apps/bazarr">Cancel`,
		// The form keeps what was sent.
		`id="subdomain" name="subdomain" type="text" value="subs"`, "<option selected>Download</option>", "Review again")
	mustNotHave(t, "the review", page, "<subtitles>", "data-install disabled", "didn't pass")

	// Without the Kuma check, the review and the install say so.
	eng = catalogEngine()
	hs = newHarness(t, eng)
	page = body(hs.post("/apps/bazarr/review", formOf("subs", "Download", false)))
	if eng.sent[0].Settings.Kuma {
		t.Fatal("the review asked for a Kuma check")
	}
	mustNotHave(t, "a review without Kuma", page, "HTTP · subs.example.org", `name="kuma" value="on"`, `name="kuma" checked`)

	// A settings folder kept from an earlier install says so.
	rv := passingReview("bazarr", catalog.Settings{Subdomain: "bazarr", Group: "Find and add"})
	rv.AppDataKept = true
	rv.Files[2].Action = "keep"
	eng = catalogEngine()
	eng.review = &rv
	page = body(newHarness(t, eng).post("/apps/bazarr/review", formOf("bazarr", "Find and add", false)))
	mustHave(t, "a review that keeps its settings", page, "Settings folder, kept from before", "it starts with those settings", "Its keys, kept from before")
}

func TestAReviewWhoseChecksFail(t *testing.T) {
	rv := passingReview("bazarr", catalog.Settings{Subdomain: "bazarr", Group: "Find and add", Kuma: true})
	rv.OK = false
	rv.Checks[0] = engine.Check{Name: "Not installed yet", Detail: "a container named bazarr exists already"}
	rv.Checks[1] = engine.Check{Name: "Address free: bazarr.example.org", Detail: "plex.caddy serves <bazarr>.example.org"}
	rv.Checks = append(rv.Checks,
		engine.Check{Name: "Caddy config valid with the new route", Detail: "caddy validate: Error: adapting config: {$SECRET=fake} in /etc/caddy/Caddyfile:12"},
		engine.Check{Name: "Compose file valid", Detail: "invalid interpolation: TOKEN=fake-compose-value"})
	eng := catalogEngine()
	eng.review = &rv
	hs := newHarness(t, eng)
	page := body(hs.post("/apps/bazarr/review", formOf("bazarr", "Find and add", true)))
	mustHave(t, "a failing review", page, "4 checks didn't pass", "Install waits until every check passes",
		"A container named bazarr exists already", "Plex.caddy serves &lt;bazarr&gt;.example.org", "Checks · 5 run, 4 failed", `<details class="checks" open>`,
		"Caddy refused the route. Its reason isn't shown here", "Docker compose refused the file", "on the server: stack review bazarr",
		`href="#settings">Review again in Settings`, `id="settings"`, "columns-review")
	mustNotHave(t, "a failing review", page, `action="/apps/bazarr/install"`, `name="hash"`, "Every check passed", "SECRET=fake", "fake-compose-value")
	// One Review again only: the form's, which sends what the form holds.
	if n := strings.Count(page, `action="/apps/bazarr/review"`); n != 1 {
		t.Errorf("%d forms send a review", n)
	}
}

func TestTheSettingsFormChecksItsFields(t *testing.T) {
	for _, c := range []struct {
		name  string
		form  url.Values
		says  string
		field string
	}{
		{"an address with capitals", formOf("Bad_Name!", "Download", true), "The address must be lowercase letters", "subdomain"},
		{"an address the server keeps", formOf("store", "Download", true), "Store is kept for the server's own pages", "subdomain"},
		{"no address", formOf("", "Download", true), "The address must be", "subdomain"},
		{"a group the dashboard hasn't", formOf("subs", "Hacking", true), "Choose one of the dashboard's groups", "group"},
		{"a group sent twice, the second one bad", url.Values{"subdomain": {"subs"}, "group": {"", "Download"}}, "Choose one of the dashboard's groups", "group"},
	} {
		t.Run(c.name, func(t *testing.T) {
			eng := catalogEngine()
			hs := newHarness(t, eng)
			r := hs.post("/apps/bazarr/review", c.form)
			page := body(r)
			if r.StatusCode != 200 || eng.askedFor("Review", "Install", "Remove") {
				t.Fatalf("%d, asked %v", r.StatusCode, eng.asked)
			}
			mustHave(t, "the form", page, c.says, `aria-invalid="true"`, c.field+"-error")
			mustNotHave(t, "the form", page, "data-review")
		})
	}
	// The groups are the engine's.
	eng := catalogEngine()
	eng.groups = []string{"Only <this>"}
	hs := newHarness(t, eng)
	page := hs.do("GET", "/apps/bazarr", "", as(allowed)).Body.String()
	mustHave(t, "the form", page, "<option>Only &lt;this&gt;</option>")
	if r := hs.post("/apps/bazarr/review", formOf("subs", "Only <this>", true)); r.StatusCode != 200 || len(eng.sent) != 1 || eng.sent[0].Settings.Group != "Only <this>" {
		t.Fatalf("a group from the engine: %d %+v", r.StatusCode, eng.sent)
	}
	// Capitals and spaces in the address are tidied, as the engine wants it.
	eng = catalogEngine()
	newHarness(t, eng).post("/apps/bazarr/review", formOf("  Subs ", "Download", true))
	if len(eng.sent) != 1 || eng.sent[0].Settings.Subdomain != "subs" {
		t.Fatalf("%+v", eng.sent)
	}
}

// ---- install and remove ------------------------------------------------------------

func TestInstallStartsTheReviewedInstall(t *testing.T) {
	eng := catalogEngine()
	eng.opID = opInstall
	hs := newHarness(t, eng)
	form := formOf("subs", "Download", true)
	form.Set("hash", fakeHash)
	r := hs.post("/apps/bazarr/install", form)
	if r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/apps/bazarr/ops/"+opInstall {
		t.Fatalf("%d %q", r.StatusCode, r.Header.Get("Location"))
	}
	want := sent{Method: "Install", App: "bazarr", Settings: catalog.Settings{Subdomain: "subs", Group: "Download", Kuma: true}, Hash: fakeHash, User: allowed}
	if len(eng.sent) != 1 || eng.sent[0] != want {
		t.Fatalf("the engine was asked %+v", eng.sent)
	}
	// An install that didn't come from a review starts nothing.
	for name, form := range map[string]url.Values{
		"no hash":         formOf("subs", "Download", true),
		"a hash not hex":  {"subdomain": {"subs"}, "group": {"Download"}, "hash": {strings.Repeat("z", 64)}},
		"a short hash":    {"subdomain": {"subs"}, "group": {"Download"}, "hash": {"abab"}},
		"a bad address":   {"subdomain": {"Bad!"}, "group": {"Download"}, "hash": {fakeHash}},
		"a group unknown": {"subdomain": {"subs"}, "group": {"Hacking"}, "hash": {fakeHash}},
	} {
		eng := catalogEngine()
		r := newHarness(t, eng).post("/apps/bazarr/install", form)
		page := body(r)
		if r.StatusCode != 200 || eng.askedFor("Install", "Review", "Remove") || !strings.Contains(page, "That install didn&#39;t come from a review") {
			t.Errorf("%s: %d, asked %v", name, r.StatusCode, eng.asked)
		}
	}
	// An installed app's install goes back to its page.
	eng = installed("subs", "Download", true)
	form = formOf("subs", "Download", true)
	form.Set("hash", fakeHash)
	if r := newHarness(t, eng).post("/apps/bazarr/install", form); r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/apps/bazarr" || eng.askedFor("Install") {
		t.Fatalf("installing an installed app: %d %q", r.StatusCode, r.Header.Get("Location"))
	}
	// An app the catalog doesn't have.
	eng = catalogEngine()
	if r := newHarness(t, eng).post("/apps/portainer/install", form); r.StatusCode != 404 || eng.askedFor("Install") {
		t.Fatalf("an app not in the catalog: %d", r.StatusCode)
	}
}

func TestUndoAsksFirst(t *testing.T) {
	eng := installed("subs", "Download", true)
	hs := newHarness(t, eng)
	w := hs.do("GET", "/apps/bazarr/undo", "", as(allowed))
	page := w.Body.String()
	if w.Code != 200 {
		t.Fatalf("%d", w.Code)
	}
	mustHave(t, "the undo's confirm", page, "Take Bazarr out?", "What goes", "What stays",
		"Its container", ">bazarr<", "Its address", "subs.example.org", "caddy-apps/bazarr.caddy", "Its dashboard tile</strong> in Download",
		"Its Uptime Kuma check", "Its compose file and the Store's record", "apps/bazarr/compose.yaml",
		"Its settings folder", "/srv/appdata/bazarr", "the Store never deletes an app's data", "apps/bazarr/.env", "its keys",
		`action="/apps/bazarr/remove"`, `name="token" value="`+Token(testKey, allowed, noon)+`"`, "Undo install", `href="/apps/bazarr">Cancel`)
	mustNotHave(t, "the undo's confirm", page, "disabled", "type the name")
	if strings.Count(page, `type="submit"`) != 1 {
		t.Error("the confirm has more than one button that sends")
	}
	if eng.askedFor("Remove", "Install", "Review") {
		t.Fatal("asking changed something")
	}
	// Without a Kuma check, it doesn't say one goes.
	page = newHarness(t, installed("subs", "Download", false)).do("GET", "/apps/bazarr/undo", "", as(allowed)).Body.String()
	mustNotHave(t, "an undo without Kuma", page, "Uptime Kuma check")
	// An app that isn't installed has nothing to undo.
	w = newHarness(t, catalogEngine()).do("GET", "/apps/bazarr/undo", "", as(allowed))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/apps/bazarr" {
		t.Fatalf("undo of an app not installed: %d", w.Code)
	}
}

func TestRemoveStartsTheUndo(t *testing.T) {
	eng := installed("subs", "Download", true)
	eng.opID = opRemove
	r := newHarness(t, eng).post("/apps/bazarr/remove", undoForm())
	if r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/apps/bazarr/ops/"+opRemove {
		t.Fatalf("%d %q", r.StatusCode, r.Header.Get("Location"))
	}
	if len(eng.sent) != 1 || eng.sent[0] != (sent{Method: "Remove", App: "bazarr", User: allowed}) {
		t.Fatalf("the engine was asked %+v", eng.sent)
	}
	// Nothing to undo: back to its page, nothing asked.
	eng = catalogEngine()
	if r := newHarness(t, eng).post("/apps/bazarr/remove", undoForm()); r.StatusCode != http.StatusSeeOther || eng.askedFor("Remove") {
		t.Fatalf("removing an app not installed: %d", r.StatusCode)
	}
	// The undo is of the install its confirm described: installed again
	// since (or a form that names none), it asks again and undoes nothing.
	for name, form := range map[string]url.Values{
		"another install":  {"install": {"20261128T130000123456789-install-bazarr"}},
		"no install named": {},
	} {
		eng := installed("subs", "Download", true)
		eng.opID = opRemove
		r := newHarness(t, eng).post("/apps/bazarr/remove", form)
		page := body(r)
		if r.StatusCode != http.StatusConflict || eng.askedFor("Remove") {
			t.Errorf("%s: %d, asked %v", name, r.StatusCode, eng.asked)
		}
		mustHave(t, name, page, "Bazarr's install changed since that screen", "nothing was undone", `name="install" value="`+opInstall+`"`)
	}
}

// What the engine refuses is said on the page, and changes nothing.
func TestTheEnginesRefusals(t *testing.T) {
	installForm := formOf("subs", "Download", true)
	installForm.Set("hash", fakeHash)
	for _, c := range []struct {
		name     string
		eng      func() *fakeEngine
		path     string
		form     url.Values
		err      error
		code     int
		says     []string
		disabled bool
	}{
		{"the install while another runs", catalogEngine, "/apps/bazarr/install", installForm,
			&api.Error{Status: 409, Message: "another Store operation is running"}, 200, []string{"Another Store operation is running", "Another Store operation is running"}, false},
		{"an install whose review is out of date", catalogEngine, "/apps/bazarr/install", installForm,
			&api.Error{Status: 400, Message: "the server changed since this review was made; review it again"}, 200, []string{"The install didn't start", "Nothing was changed", "The server changed since this review was made"}, false},
		{"an install the gate stops", catalogEngine, "/apps/bazarr/install", installForm,
			&api.Error{Status: 503, Reason: api.ReasonPageOff, Message: "Tinyauth has an OAuth or LDAP setting (OAUTH_PROVIDERS_GITHUB_CLIENT_ID)"}, 503, []string{"The Store page is switched off", "OAUTH_PROVIDERS_GITHUB_CLIENT_ID"}, false},
		{"an install when the engine is gone", catalogEngine, "/apps/bazarr/install", installForm,
			errors.New("the Store's engine isn't answering (systemctl status aurora-store): dial unix: no such file"), 504, []string{"The engine didn't say whether the install started", "may have started anyway", `href="/apps/bazarr">Go to Bazarr's page`}, false},
		{"an install whose answer took too long", catalogEngine, "/apps/bazarr/install", installForm,
			context.DeadlineExceeded, 504, []string{"The engine didn't say whether the install started"}, false},
		{"an install the engine failed on", catalogEngine, "/apps/bazarr/install", installForm,
			&api.Error{Status: 500, Message: "something in /opt/mediastack/.env: SECRET=fake"}, 504, []string{"The engine didn't say whether the install started"}, false},
		{"an undo whose answer took too long", func() *fakeEngine { return installed("subs", "Download", true) }, "/apps/bazarr/remove", undoForm(),
			context.DeadlineExceeded, 504, []string{"The engine didn't say whether the undo started", "Nothing more was sent"}, false},
		{"an install whose checks don't pass now", catalogEngine, "/apps/bazarr/install", installForm,
			&api.Error{Status: 400, Message: "the review's checks don't pass: Caddy config valid with the new route: caddy validate: Error: SECRET=fake"}, 200, []string{"The install didn't start", "The review's checks don't pass now; review it again to see which"}, false},
		{"a review while another runs", catalogEngine, "/apps/bazarr/review", formOf("subs", "Download", true),
			&api.Error{Status: 409, Message: "another Store operation is running"}, 200, []string{"Another Store operation is running"}, false},
		{"a review the engine refuses", catalogEngine, "/apps/bazarr/review", formOf("subs", "Download", true),
			&api.Error{Status: 400, Message: "couldn't read the stack's .env"}, 200, []string{"The engine didn't review it", "Couldn't read the stack's .env"}, false},
		{"an undo while another runs", func() *fakeEngine { return installed("subs", "Download", true) }, "/apps/bazarr/remove", undoForm(),
			&api.Error{Status: 409, Message: "another Store operation is running"}, 200, []string{"Another Store operation is running", "Take Bazarr out?"}, false},
		{"an undo the engine refuses", func() *fakeEngine { return installed("subs", "Download", true) }, "/apps/bazarr/remove", undoForm(),
			&api.Error{Status: 400, Message: "operation x wasn't finished or put back fully; see aurora-store status x"}, 200, []string{"The undo didn't start", "Operation x wasn't finished"}, false},
		{"an undo the gate stops", func() *fakeEngine { return installed("subs", "Download", true) }, "/apps/bazarr/remove", undoForm(),
			&api.Error{Status: 503, Reason: api.ReasonPageOff, Message: "no answer from Docker"}, 503, []string{"The Store page is switched off"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			eng := c.eng()
			eng.stepErr = c.err
			hs := newHarness(t, eng)
			r := hs.post(c.path, c.form)
			page := body(r)
			if r.StatusCode != c.code {
				t.Fatalf("%d, want %d\n%s", r.StatusCode, c.code, page)
			}
			mustHave(t, c.name, page, c.says...)
			mustNotHave(t, c.name, page, "SECRET=fake")
			for _, l := range hs.logs {
				if strings.Contains(l, allowed) || strings.Contains(l, "SECRET") || strings.Contains(l, "/opt/mediastack") {
					t.Errorf("the log line %q names who's signed in, or the engine's words", l)
				}
			}
		})
	}
}

// ---- an op's page and its status ---------------------------------------------------

func TestAnOpsPage(t *testing.T) {
	steps := []string{"Made /srv/appdata/bazarr", "Wrote apps/bazarr/compose.yaml", "Image ready: lscr.io/linuxserver/bazarr:latest", "Health check passed: 127.0.0.1:6767/api/system/ping"}
	for _, c := range []struct {
		name      string
		st        api.OpStatus
		installed bool
		says      []string
		never     []string
	}{
		{"an install running", fakeOp(opInstall, "install", "running", steps[:2]...), false,
			[]string{"Installing Bazarr", "data-running", `data-status-url="/apps/bazarr/ops/` + opInstall + `/status"`, "2 done", "Wrote apps/bazarr/compose.yaml", "Working on the next step…", "You can leave this page", "reload it"},
			[]string{"Open Bazarr", "Undo install", "What failed"}},
		{"an install done", fakeOp(opInstall, "install", "done", steps...), true,
			[]string{"Bazarr is running", "subs.example.org", "tile added to Download", "Open Bazarr", "See it on the dashboard", `href="/apps/bazarr/undo"`,
				"4 done", `<span class="step-title">Image ready</span><span class="step-detail">lscr.io/linuxserver/bazarr:latest</span>`, `class="line line-ok"`, "aurora-store status " + opInstall},
			[]string{"data-running", "Starting…"}},
		{"an install done, since undone", fakeOp(opInstall, "install", "done", steps...), false,
			[]string{"Bazarr is running", "Bazarr's page"},
			[]string{"Open Bazarr", "Undo install"}},
		{"an install done, since installed again", fakeOp("20261128T090000123456789-install-bazarr", "install", "done", steps...), true,
			[]string{"Bazarr is running", "Bazarr's page"},
			[]string{"Open Bazarr", "Undo install"}},
		{"an undo done", fakeOp(opRemove, "remove", "done", "Caddy route removed: caddy-apps/bazarr.caddy", "Stopped and removed container bazarr"), false,
			[]string{"Bazarr is removed", "settings folder and its keys (its .env, and its secrets folder when it has one) are kept", "Install it again", "Back to the catalog"},
			[]string{"Open Bazarr", "data-running"}},
		{"an install put back", withUndo(withError(fakeOp(opInstall, "install", "rolled_back", steps[:3]...), "health check: bazarr didn't answer on 127.0.0.1:6767 within 2m0s"), true,
			engine.Undo{Kind: "remove_dir", Path: "/opt/mediastack/apps/bazarr"}, engine.Undo{Kind: "remove_file", Path: "/opt/mediastack/apps/bazarr/compose.yaml"}, engine.Undo{Kind: "compose_down", App: "bazarr"}), false,
			[]string{"The install didn't finish", "everything the install had changed was put back", "What failed", "Health check: bazarr didn't answer", "Back to Bazarr",
				"3 done, then put back", "steps-undone", "Put back, last change first", "Stopped and removed the container", "Removed the new file", "/opt/mediastack/apps/bazarr/compose.yaml", "Removed the new folder"},
			[]string{"Open Bazarr", "aurora-store recover", "(not done)"}},
		{"an undo put back", withError(fakeOp(opRemove, "remove", "rolled_back", "Caddy route removed: caddy-apps/bazarr.caddy"), "stopping bazarr: exit status 1"), true,
			[]string{"The undo didn't finish", "installed and running as before", "Stopping bazarr: exit status 1"},
			[]string{"aurora-store recover"}},
		{"a put-back that failed", withLeft(withUndo(withError(fakeOp(opInstall, "install", "rollback_failed", steps[:2]...), "pulling: no space left"), false,
			engine.Undo{Kind: "remove_dir", Path: "/opt/mediastack/apps/bazarr"}), "remove_dir /opt/mediastack/apps/bazarr"), false,
			[]string{"Putting things back didn't finish", "aurora-store status " + opInstall, "aurora-store recover", "Not put back yet", "remove_dir /opt/mediastack/apps/bazarr",
				"Removed the new folder (not done)"},
			nil},
		{"an op the engine stopped during", fakeOp(opInstall, "install", "interrupted", steps[:1]...), false,
			[]string{"It stopped before it ended", "aurora-store recover"}, []string{"data-running"}},
		{"an install just started", fakeOp(opInstall, "install", "running"), false,
			[]string{"In progress", "Installing Bazarr", "Starting…", "Live log", "0 done"}, []string{"No step had finished"}},
		{"an op set aside", fakeOp(opInstall, "install", "abandoned"), false,
			[]string{"This was set aside on the server", "No step had finished"}, []string{"aurora-store recover"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			eng := catalogEngine()
			if c.installed {
				eng = installed("subs", "Download", true)
			}
			eng.ops = map[string]api.OpStatus{c.st.ID: c.st}
			hs := newHarness(t, eng)
			w := hs.do("GET", "/apps/bazarr/ops/"+c.st.ID, "", as(allowed))
			if w.Code != 200 {
				t.Fatalf("%d", w.Code)
			}
			mustHave(t, c.name, w.Body.String(), c.says...)
			mustNotHave(t, c.name, w.Body.String(), c.never...)
		})
	}

	// Only the app's own ops, and only op IDs the engine makes.
	eng := catalogEngine()
	eng.ops = map[string]api.OpStatus{opOther: fakeOp(opOther, "install", "done")}
	hs := newHarness(t, eng)
	for _, path := range []string{"/apps/bazarr/ops/" + opOther, "/apps/bazarr/ops/" + opInstall, "/apps/bazarr/ops/..%2F..%2Fetc", "/apps/bazarr/ops/x", "/apps/portainer/ops/" + opOther} {
		if w := hs.do("GET", path, "", as(allowed)); w.Code != 404 {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	calls := eng.count()
	hs.do("GET", "/apps/bazarr/ops/not-an-op-id", "", as(allowed))
	if eng.askedFor("Op") && eng.count() > calls+3 {
		t.Error("an ID the engine never makes was asked for")
	}
}

func withError(st api.OpStatus, e string) api.OpStatus {
	st.Error = e
	st.Log = append(st.Log, "12:00:02 ✗ "+e, "12:00:02 → putting things back", "12:00:03 ✓ remove file apps/bazarr/compose.yaml")
	return st
}

func withLeft(st api.OpStatus, left ...string) api.OpStatus { st.Left = left; return st }

// withUndo gives an op its undo list, each one done (or not).
func withUndo(st api.OpStatus, done bool, undo ...engine.Undo) api.OpStatus {
	for _, u := range undo {
		u.Done = done
		st.Undo = append(st.Undo, u)
	}
	return st
}

func TestTheOpsStatus(t *testing.T) {
	st := fakeOp(opInstall, "install", "running", "Made /srv/appdata/bazarr", "Image ready: lscr.io/linuxserver/bazarr:latest")
	st.Log = append(st.Log, "12:00:02 → waiting for Bazarr to answer on 127.0.0.1:6767/api/system/ping", "12:00:03 ! tile numbers: no key yet")
	eng := catalogEngine()
	eng.ops = map[string]api.OpStatus{opInstall: st, opOther: fakeOp(opOther, "install", "done")}
	hs := newHarness(t, eng)
	w := hs.do("GET", "/apps/bazarr/ops/"+opInstall+"/status", "", as(allowed))
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	var got opStatus
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Running || got.State != "running" || len(got.Steps) != 2 || got.Steps[1] != (stepView{"Image ready", "lscr.io/linuxserver/bazarr:latest"}) ||
		got.Steps[0] != (stepView{"Made /srv/appdata/bazarr", ""}) {
		t.Fatalf("%+v", got)
	}
	if got.Working != "Waiting for Bazarr to answer on 127.0.0.1:6767/api/system/ping" {
		t.Fatalf("working: %q", got.Working)
	}
	tones := []string{}
	for _, l := range got.Log {
		tones = append(tones, l.Tone)
	}
	// The engine's stamps (UTC) are shown in the stack's zone (here none was
	// named: UTC).
	if strings.Join(tones, ",") != "step,ok,ok,step,warn" || got.Log[0].Text != "12:00:00 PM"+st.Log[0][8:] {
		t.Fatalf("log: %+v", got.Log)
	}
	// Once a step is done, nothing is "working" until the next arrow.
	st.Log = st.Log[:3]
	eng.ops[opInstall] = st
	json.Unmarshal(hs.do("GET", "/apps/bazarr/ops/"+opInstall+"/status", "", as(allowed)).Body.Bytes(), &got)
	if got.Working != "Working on the next step" {
		t.Fatalf("working: %q", got.Working)
	}
	// An op that has ended isn't running, whatever its log says.
	st.State = "done"
	eng.ops[opInstall] = st
	got = opStatus{}
	json.Unmarshal(hs.do("GET", "/apps/bazarr/ops/"+opInstall+"/status", "", as(allowed)).Body.Bytes(), &got)
	if got.Running || got.State != "done" || got.Working != "" {
		t.Fatalf("%+v", got)
	}
	// Another app's op, an ID the engine never makes, an op that isn't there.
	for _, path := range []string{"/apps/bazarr/ops/" + opOther + "/status", "/apps/bazarr/ops/x/status", "/apps/bazarr/ops/" + opRemove + "/status"} {
		if w := hs.do("GET", path, "", as(allowed)); w.Code != 404 || w.Header().Get("Content-Type") != "application/json" {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	// The engine down.
	eng.err = errors.New("dial unix: no such file")
	if w := hs.do("GET", "/apps/bazarr/ops/"+opInstall+"/status", "", as(allowed)); w.Code != 503 {
		t.Fatalf("the engine down: %d", w.Code)
	}
	// The poll is the page's like any other request: an allowed name only.
	if w := hs.do("GET", "/apps/bazarr/ops/"+opInstall+"/status", "", as("intruder")); w.Code != 403 {
		t.Fatalf("another name: %d", w.Code)
	}
}

// ---- what the engine is doing, on an app's page ------------------------------------

func TestTheAppsPageShowsItsRunningOp(t *testing.T) {
	// Back on the app's page while its install runs: the live steps.
	eng := catalogEngine()
	run := fakeOp(opInstall, "install", "running", "Made /srv/appdata/bazarr")
	eng.activity = []engine.Op{run.Op, fakeOp(opOther, "install", "done").Op}
	eng.ops = map[string]api.OpStatus{opInstall: run}
	hs := newHarness(t, eng)
	page := hs.do("GET", "/apps/bazarr", "", as(allowed)).Body.String()
	mustHave(t, "the app's page while it installs", page, "Installing Bazarr", "data-running", `data-page-url="/apps/bazarr/ops/`+opInstall+`"`, "Made /srv/appdata/bazarr")
	mustNotHave(t, "the app's page while it installs", page, `action="/apps/bazarr/review"`)

	// Its undo running: the same, on the installed app's page.
	eng = installed("subs", "Download", true)
	run = fakeOp(opRemove, "remove", "running")
	eng.activity = []engine.Op{run.Op}
	eng.ops = map[string]api.OpStatus{opRemove: run}
	page = newHarness(t, eng).do("GET", "/apps/bazarr", "", as(allowed)).Body.String()
	mustHave(t, "the app's page while it's undone", page, "Undoing Bazarr's install", "data-running")

	// Another app's op running: a notice, and Review waits.
	eng = catalogEngine()
	other := fakeOp(opOther, "install", "running")
	eng.activity = []engine.Op{other.Op}
	eng.apps = append(eng.apps, api.CatalogApp{ID: "dozzle", Name: "Dozzle", Defaults: catalog.Settings{Subdomain: "dozzle", Group: "Run the server"}})
	hs = newHarness(t, eng)
	page = hs.do("GET", "/apps/bazarr", "", as(allowed)).Body.String()
	mustHave(t, "the app's page while another installs", page, "Another Store operation is running", "installing Dozzle", `href="/apps/dozzle/ops/`+opOther+`"`,
		"disabled", "Review waits until the operation above has ended")
	r := hs.post("/apps/bazarr/review", formOf("subs", "Download", true))
	if page := body(r); r.StatusCode != 200 || eng.askedFor("Review") || !strings.Contains(page, "Another Store operation is running") {
		t.Fatalf("a review while another op runs: %d, asked %v", r.StatusCode, eng.asked)
	}
	// The undo's confirm waits too.
	eng2 := installed("subs", "Download", true)
	eng2.activity = []engine.Op{other.Op}
	page = newHarness(t, eng2).do("GET", "/apps/bazarr/undo", "", as(allowed)).Body.String()
	mustHave(t, "the undo's confirm while another op runs", page, "Another Store operation is running", "disabled", "Undo waits until the operation above has ended")

	// An op that needs the server: a notice with the commands, and Install waits.
	for _, state := range []string{"interrupted", "rollback_failed"} {
		eng := catalogEngine()
		eng.activity = []engine.Op{fakeOp(opInstall, "install", state).Op}
		hs := newHarness(t, eng)
		page := hs.do("GET", "/apps/bazarr", "", as(allowed)).Body.String()
		mustHave(t, state, page, "An earlier operation didn't end cleanly", "aurora-store status "+opInstall, "aurora-store recover", `href="/apps/bazarr/ops/`+opInstall+`"`)
		page = body(hs.post("/apps/bazarr/review", formOf("subs", "Download", true)))
		if !regexp.MustCompile(`data-install[^>]*disabled|disabled[^>]*data-install`).MatchString(page) {
			t.Errorf("%s: Install doesn't wait", state)
		}
	}
	// What has ended long ago doesn't hold anything up.
	eng = catalogEngine()
	eng.activity = []engine.Op{fakeOp(opOther, "install", "done").Op, fakeOp(opInstall, "install", "rolled_back").Op, fakeOp(opRemove, "remove", "abandoned").Op}
	page = newHarness(t, eng).do("GET", "/apps/bazarr", "", as(allowed)).Body.String()
	mustNotHave(t, "the app's page after ops that ended", page, "notice-", "disabled")
}

// ---- what a GET may do -------------------------------------------------------------

// A GET never changes anything: no page the page draws asks the engine for a
// review, an install or a remove.
func TestGETsChangeNothing(t *testing.T) {
	for name, eng := range map[string]*fakeEngine{
		"not installed": catalogEngine(),
		"installed":     installed("subs", "Download", true),
	} {
		eng.drafts = []engine.DraftView{freshRSSDraft()}
		eng.opID = opInstall
		run := fakeOp(opInstall, "install", "running")
		eng.ops = map[string]api.OpStatus{opInstall: run, opRemove: fakeOp(opRemove, "remove", "done")}
		hs := newHarness(t, eng)
		for _, path := range []string{"/", "/apps/bazarr", "/apps/bazarr/undo", "/apps/bazarr/ops/" + opInstall, "/apps/bazarr/ops/" + opInstall + "/status",
			"/apps/bazarr/ops/" + opRemove, "/apps/bazarr/review", "/apps/bazarr/install", "/apps/bazarr/remove",
			"/installed", "/activity", "/api/summary", "/drafts/" + draftFresh, "/drafts/" + draftFresh + "/review",
			"/drafts/" + draftFresh + "/install", "/drafts/" + draftFresh + "/discard"} {
			for _, method := range []string{"GET", "HEAD"} {
				hs.do(method, path, "", as(allowed))
			}
		}
		eng.activity = []engine.Op{run.Op}
		hs.do("GET", "/apps/bazarr", "", as(allowed))
		if eng.askedFor("Review", "ReviewDraft", "Install", "InstallDraft", "Discard", "Remove") {
			t.Errorf("%s: a GET asked %v", name, eng.asked)
		}
	}
}

// The flow's forms pass the same checks as any: no review, install, remove
// or discard reaches the engine without the page's Origin and token.
func TestTheFlowsFormsNeedTheOriginAndToken(t *testing.T) {
	tok := Token(testKey, allowed, noon)
	installForm := "subdomain=subs&group=Download&kuma=on&hash=" + fakeHash
	for _, path := range []string{"/apps/bazarr/review", "/apps/bazarr/install", "/apps/bazarr/remove",
		"/drafts/" + draftFresh + "/review", "/drafts/" + draftFresh + "/install", "/drafts/" + draftFresh + "/discard"} {
		for name, headers := range map[string][]string{
			"no token":       {as(allowed), "Origin: " + origin},
			"another Origin": {as(allowed), "Origin: https://evil.example", "token: " + tok},
			"no Origin":      {as(allowed)},
			"another name":   {as("intruder"), "Origin: " + origin},
		} {
			eng := installed("subs", "Download", true)
			if path != "/apps/bazarr/remove" {
				eng = draftsEngine(freshRSSDraft())
			}
			hs := newHarness(t, eng)
			form := installForm
			if name != "no token" {
				form += "&token=" + tok
			}
			w := hs.do("POST", path, form, headers...)
			if w.Code != 403 || eng.count() != 0 {
				t.Errorf("%s, %s: %d, the engine asked %d times", path, name, w.Code, eng.count())
			}
		}
	}
}

// The flow's log lines name no one, and the name goes to the engine for the
// record only.
func TestTheFlowLogsNoName(t *testing.T) {
	eng := catalogEngine()
	eng.opID = opInstall
	hs := newHarness(t, eng)
	hs.post("/apps/bazarr/review", formOf("subs", "Download", true))
	form := formOf("subs", "Download", true)
	form.Set("hash", fakeHash)
	hs.post("/apps/bazarr/install", form)
	eng.stepErr = &api.Error{Status: 400, Message: "refused"}
	hs.post("/apps/bazarr/install", form)
	if len(hs.logs) < 4 {
		t.Fatalf("log: %v", hs.logs)
	}
	for _, l := range hs.logs {
		if strings.Contains(l, allowed) || strings.Contains(l, Token(testKey, allowed, noon)) || strings.Contains(l, fakeHash) {
			t.Errorf("the log line %q names someone or a token", l)
		}
	}
	for _, s := range eng.sent {
		if s.User != allowed {
			t.Errorf("%s went without the signed-in name: %+v", s.Method, s)
		}
	}
}

// A password asked again over a kept database says why on the review's
// first-admin row, and that the app may keep its own.
func TestTheFirstAdminRowSaysWhyThePasswordIsAskedAgain(t *testing.T) {
	a := &appView{ID: "speedtest-tracker", Name: "Speedtest Tracker"}
	rv := engine.Review{FirstAdmin: &engine.FirstAdmin{Ask: true, User: "admin@example.com"}}
	note := func(rv engine.Review) string {
		for _, r := range newReview(rv, a).Rows {
			if r.Title == "Its first admin account" {
				return r.Note
			}
		}
		t.Fatalf("no first admin row: %+v", newReview(rv, a).Rows)
		return ""
	}
	if n := note(rv); strings.Contains(n, "asked again") {
		t.Errorf("a first install says it's asked again: %q", n)
	}
	rv.FirstAdmin.Again, rv.FirstAdmin.MadeBy = true, engine.MadeByUnknown
	if n := note(rv); !strings.Contains(n, "so it's asked again") || !strings.Contains(n, "keeps that account, with its login and password") {
		t.Errorf("asked again over a kept database: %q", n)
	}
	// Over a database a Store install made: whose password an admin in it
	// has (the S3.4 review's low 2).
	rv.FirstAdmin.MadeBy = engine.MadeByLast
	if n := note(rv); !strings.Contains(n, "so it's asked again") || !strings.Contains(n, "that's admin@example.com with the password typed for that install") || strings.Contains(n, "records don't show") {
		t.Errorf("asked again over the last install's database: %q", n)
	}
	rv.FirstAdmin.MadeBy = engine.MadeByStore
	if n := note(rv); !strings.Contains(n, "an earlier install from the Store made") || !strings.Contains(n, "that's admin@example.com with the password typed for one of those installs") {
		t.Errorf("asked again over an earlier install's database: %q", n)
	}
}

// Every undo the engine pushes has its own title on an op's page, the
// update's put_back included (PR #47's review: a missing one fell back to its
// kind's words without anything noticing).
func TestEveryUndoTheEnginePushesHasATitle(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "engine", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`Undo\{\{?Kind: "([a-z_]+)"`) // Undo{Kind: or []Undo{{Kind:
	seen := map[string]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			seen[m[1]] = true
		}
	}
	if !seen["put_back"] || len(seen) < 8 {
		t.Fatalf("read the engine's undo kinds as %v", seen)
	}
	for k := range seen {
		if putBackTitles[k] == "" {
			t.Errorf("undo %s has no title", k)
		}
	}
}
