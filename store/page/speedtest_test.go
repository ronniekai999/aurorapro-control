package page

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

// Speedtest Tracker on the page (step 3.1): the first admin's password typed
// on the review's Install form, the Tile key on the app's page, and the
// page's times in the stack's zone. The password and the key go to the
// engine only: never into a page, a log line or the page's memory.

const (
	stInstall    = "20261129T093000123456789-install-speedtest-tracker"
	stTileKey    = "20261129T100000123456789-tilekey-speedtest-tracker"
	pagePassword = "fake page password $1"                      // obviously fake
	pageTileKey  = "7|fakefakefakefakefakefakefakefakefake0001" // obviously fake
)

func speedtestApp() api.CatalogApp {
	a, _ := catalog.Get("speedtest-tracker")
	return api.CatalogApp{ID: a.ID, Name: a.Name, Summary: a.Summary, Image: a.Image, Login: a.Login,
		Defaults: a.Defaults(), Notes: a.Notes, Risks: a.Risks,
		TileKey: a.Widget.Typed.Where, Admin: a.FirstLogin.User, Schedule: a.Schedule.Says}
}

// speedtestReview is the engine's review of Speedtest Tracker, asking for the
// first admin's password (ask) or not.
func speedtestReview(ask bool) *engine.Review {
	s := speedtestApp().Defaults
	r := passingReview("speedtest-tracker", s)
	r.Name = "Speedtest Tracker"
	r.FirstAdmin = &engine.FirstAdmin{Ask: ask, User: "admin@example.com"}
	r.AppDataKept = !ask
	return &r
}

func speedtestEngine() *fakeEngine {
	return &fakeEngine{apps: []api.CatalogApp{bazarr(), speedtestApp()}}
}

// speedtestInstalled is the engine with Speedtest Tracker installed, its
// tile on or not.
func speedtestInstalled(tile bool) *fakeEngine {
	eng := speedtestEngine()
	eng.apps[1].Installed = true
	s := speedtestApp().Defaults
	eng.recs = []api.InstalledApp{{Record: engine.Record{App: "speedtest-tracker", Settings: s, Op: stInstall, Tile: tile,
		Installed: time.Date(2026, 11, 29, 9, 30, 0, 0, time.UTC)},
		Address: "https://speedtest-tracker.example.org", AppData: "/srv/appdata/speedtest-tracker"}}
	return eng
}

func speedtestForm() url.Values {
	s := speedtestApp().Defaults
	return formOf(s.Subdomain, s.Group, s.Kuma)
}

func installForm(password, again string) url.Values {
	f := speedtestForm()
	f.Set("hash", fakeHash)
	f.Set("admin", "ask")
	f.Set("password", password)
	f.Set("password_again", again)
	return f
}

// noSecret fails if the password or the key is in the page or the log.
func (hs *harness) noSecret(page string, secrets ...string) {
	hs.t.Helper()
	hs.logMu.Lock()
	logs := strings.Join(hs.logs, "\n")
	hs.logMu.Unlock()
	for _, s := range secrets {
		if strings.Contains(page, s) || strings.Contains(page, url.QueryEscape(s)) || strings.Contains(logs, s) {
			hs.t.Errorf("a secret was shown or logged")
		}
	}
}

func TestTheReviewAsksForTheFirstAdminsPassword(t *testing.T) {
	eng := speedtestEngine()
	eng.review = speedtestReview(true)
	hs := newHarness(t, eng)
	r := hs.post("/apps/speedtest-tracker/review", speedtestForm())
	page := body(r)
	if r.StatusCode != 200 {
		t.Fatalf("%d\n%s", r.StatusCode, page)
	}
	install := page[strings.Index(page, `action="/apps/speedtest-tracker/install"`):]
	install = install[:strings.Index(install, "</form>")]
	mustHave(t, "the review's Install form", install,
		`name="admin" value="ask"`, `name="password" type="password" required minlength="12" maxlength="128" autocomplete="new-password"`,
		`name="password_again" type="password"`, "admin@example.com", "Speedtest Tracker's first admin", "12 to 128 characters")
	mustNotHave(t, "the review's Install form", install, `name="password" value`, `type="text" name="password"`)
	mustHave(t, "the review", page, "Its first admin account", "admin@example.com, with the password you type below",
		"Its schedule", "Once a day at 4:30 AM, Indianapolis time", "its numbers once you save its Tile key")
	// The settings form has no password: it's the review's alone.
	settings := page[strings.Index(page, `action="/apps/speedtest-tracker/review"`):]
	settings = settings[:strings.Index(settings, "</form>")]
	mustNotHave(t, "the settings form", settings, "password")

	mustNotHave(t, "a first install's review", page, "unless its database already holds", "Its settings folder already holds a database")

	// Asked again over a database already there: the row and the form say
	// the app keeps an account it has, the form first (the S3.4 review's low
	// 5), and which account, as far as the review can say (its low 2).
	eng.review = speedtestReview(true)
	eng.review.FirstAdmin.Again, eng.review.FirstAdmin.MadeBy = true, engine.MadeByUnknown
	page = body(hs.post("/apps/speedtest-tracker/review", speedtestForm()))
	mustHave(t, "the review asked again", page, "admin@example.com, with the password you type below, unless its database already holds its admin account",
		`<p class="hint">Its settings folder already holds a database: if that holds its admin account, Speedtest Tracker keeps that account, with its login and password, and doesn't use the password you type here. If not, its own login, on top of Tinyauth, is <span class="mono">admin@example.com</span> with the password you type here. It goes into`)
	eng.review.FirstAdmin.MadeBy = engine.MadeByLast
	page = body(hs.post("/apps/speedtest-tracker/review", speedtestForm()))
	mustHave(t, "the review asked again over the last install's database", page,
		"admin@example.com, with the password you type below, unless Speedtest Tracker made it at the last install, with the password typed then",
		`<p class="hint">Its settings folder already holds the database the last install that asked for this password made: if Speedtest Tracker made its admin then, it keeps that account (admin@example.com, with the password typed for that install) and doesn't use the one you type here. If not, its own login`)
	mustNotHave(t, "the review asked again over the last install's database", page, "the Store's records don't show")

	// A kept settings folder: no field, and the install sends none.
	eng.review = speedtestReview(false)
	eng.review.FirstAdmin.MadeBy = engine.MadeByLast
	page = body(hs.post("/apps/speedtest-tracker/review", speedtestForm()))
	mustHave(t, "the review on a kept folder", page, "Its admin account, there already", "admin@example.com (or what you changed it to), in its kept settings folder", "No password is asked")
	mustNotHave(t, "the review on a kept folder", page, `type="password"`, `name="admin"`)
	// One whose database the Store can't say it made names no login (the
	// S3.4 review's low 1).
	eng.review.FirstAdmin.MadeBy = engine.MadeByUnknown
	page = body(hs.post("/apps/speedtest-tracker/review", speedtestForm()))
	mustHave(t, "the review on a kept database from elsewhere", page, "Its admin account, there already",
		"The one its kept database holds: admin@example.com if the Store made it (or what you changed it to), else one it held before the Store asked for its password", "so it can't name the login")
	mustNotHave(t, "the review on a kept database from elsewhere", page, "admin@example.com (or what you changed it to), in its kept settings folder", `type="password"`)

	// Bazarr makes no admin: no field.
	eng.review = nil
	page = body(hs.post("/apps/bazarr/review", formOf("bazarr", "Find and add", true)))
	mustNotHave(t, "Bazarr's review", page, `type="password"`, "first admin")
}

func TestAnInstallSendsTheTypedPasswordToTheEngineOnly(t *testing.T) {
	eng := speedtestEngine()
	eng.review = speedtestReview(true)
	eng.opID = stInstall
	hs := newHarness(t, eng)
	r := hs.post("/apps/speedtest-tracker/install", installForm(pagePassword, pagePassword))
	if r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/apps/speedtest-tracker/ops/"+stInstall {
		t.Fatalf("%d %s\n%s", r.StatusCode, r.Header.Get("Location"), body(r))
	}
	sent := eng.sentNow()
	if len(sent) != 1 || sent[0].Method != "Install" || sent[0].Password != pagePassword || sent[0].User != allowed || sent[0].Hash != fakeHash {
		t.Fatalf("sent: %+v", sent)
	}
	hs.noSecret("", pagePassword)

	// A form without the review's ask sends no password, whatever it holds.
	eng.sent = nil
	f := speedtestForm()
	f.Set("hash", fakeHash)
	f.Set("password", pagePassword)
	if r := hs.post("/apps/speedtest-tracker/install", f); r.StatusCode != http.StatusSeeOther {
		t.Fatalf("%d", r.StatusCode)
	}
	if s := eng.sentNow(); len(s) != 1 || s[0].Password != "" {
		t.Fatalf("sent: %+v", s)
	}
}

// Decision 4: a password that doesn't pass is refused before anything is
// sent; the review is drawn again, the field empty, with why.
func TestAPasswordThatDoesntPassIsRefusedWithTheFieldEmpty(t *testing.T) {
	for name, c := range map[string]struct{ password, again, says string }{
		"none":            {"", "", "Type a password for its first admin."},
		"too short":       {"fake-short", "fake-short", "The password must be at least 12 characters."},
		"too long":        {strings.Repeat("f", 129), strings.Repeat("f", 129), "The password must be at most 128 characters."},
		"a line break":    {"fake\npassword-long", "fake\npassword-long", "can't hold control characters"},
		"in quotes":       {`"fake password"`, `"fake password"`, "can't start and end with the same quote mark"},
		"typed two ways":  {pagePassword, pagePassword + "x", "The two passwords don't match."},
		"the second none": {pagePassword, "", "The two passwords don't match."},
	} {
		t.Run(name, func(t *testing.T) {
			eng := speedtestEngine()
			eng.review = speedtestReview(true)
			hs := newHarness(t, eng)
			r := hs.post("/apps/speedtest-tracker/install", installForm(c.password, c.again))
			page := body(r)
			if r.StatusCode != 200 {
				t.Fatalf("%d\n%s", r.StatusCode, page)
			}
			mustHave(t, "the refusal", page, c.says, `id="admin-password-error" role="alert"`, `aria-invalid="true"`, `name="password" type="password"`, "Install Speedtest Tracker")
			if eng.askedFor("Install") {
				t.Fatal("the install was sent")
			}
			if eng.times("Review") != 1 {
				t.Errorf("the review was asked %d times", eng.times("Review"))
			}
			if c.password != "" {
				hs.noSecret(page, c.password)
			}
			if c.again != "" {
				hs.noSecret(page, c.again)
			}
		})
	}
}

func TestTheTileKeyForm(t *testing.T) {
	hs := newHarness(t, speedtestInstalled(false))
	page := hs.do("GET", "/apps/speedtest-tracker", "", as(allowed)).Body.String()
	form := page[strings.Index(page, `action="/apps/speedtest-tracker/tilekey"`):]
	form = form[:strings.Index(form, "</form>")]
	mustHave(t, "the Tile key form", form, `name="install" value="`+stInstall+`"`, `name="key" type="password" required minlength="16" maxlength="256" autocomplete="one-time-code"`,
		"Save the tile key")
	mustHave(t, "the app's page", page, `id="tile-key"`, "None yet: the tile shows no numbers", "/admin/api-tokens", "Read Results",
		"Its first login</dt><dd class=\"mono\">admin@example.com", "Once a day at 4:30 AM, Indianapolis time")
	// An admin the Store can't say it made: no login named as the admin's
	// (the S3.4 review's low 1).
	eng := speedtestInstalled(false)
	eng.recs[0].AdminOther = true
	page = newHarness(t, eng).do("GET", "/apps/speedtest-tracker", "", as(allowed)).Body.String()
	mustHave(t, "the app's page, its admin unnamed", page, `Its first login</dt><dd><span class="mono">admin@example.com</span> if the Store made it, or one its database held before</dd>`)

	hs = newHarness(t, speedtestInstalled(true))
	page = hs.do("GET", "/apps/speedtest-tracker", "", as(allowed)).Body.String()
	mustHave(t, "the app's page, its tile on", page, "Saved: the tile shows numbers", "A new key")

	// Bazarr reads its own key: no form.
	hs = newHarness(t, installed("subs", "Download", true))
	page = hs.do("GET", "/apps/bazarr", "", as(allowed)).Body.String()
	mustNotHave(t, "Bazarr's page", page, "tilekey", "Tile key")

	// The Installed tab says where the tile stands.
	hs = newHarness(t, speedtestInstalled(false))
	page = hs.do("GET", "/installed", "", as(allowed)).Body.String()
	mustHave(t, "the Installed tab", page, "Tile numbers</dt><dd>", `href="/apps/speedtest-tracker#tile-key">Waiting for its Tile key`)
}

func TestSavingTheTileKeyFromThePage(t *testing.T) {
	eng := speedtestInstalled(false)
	eng.opID = stTileKey
	hs := newHarness(t, eng)
	r := hs.post("/apps/speedtest-tracker/tilekey", url.Values{"install": {stInstall}, "key": {" " + pageTileKey + "\n"}})
	if r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/apps/speedtest-tracker/ops/"+stTileKey {
		t.Fatalf("%d %s\n%s", r.StatusCode, r.Header.Get("Location"), body(r))
	}
	if s := eng.sentNow(); len(s) != 1 || s[0].Method != "SaveTileKey" || s[0].Key != pageTileKey || s[0].User != allowed || s[0].App != "speedtest-tracker" {
		t.Fatalf("sent: %+v", s)
	}
	hs.noSecret("", pageTileKey)

	for name, c := range map[string]struct {
		eng  func() *fakeEngine
		form url.Values
		code int
		says string
	}{
		"no key":                 {func() *fakeEngine { return speedtestInstalled(false) }, url.Values{"install": {stInstall}}, 200, "Paste the key first."},
		"a key with a space":     {func() *fakeEngine { return speedtestInstalled(false) }, url.Values{"install": {stInstall}, "key": {"fake key with a space"}}, 200, "isn't a key the Store takes"},
		"a short key":            {func() *fakeEngine { return speedtestInstalled(false) }, url.Values{"install": {stInstall}, "key": {"short-key"}}, 200, "isn't a key the Store takes"},
		"another install's form": {func() *fakeEngine { return speedtestInstalled(false) }, url.Values{"install": {opInstall}, "key": {pageTileKey}}, 409, "install changed since that screen"},
		"an op running": {func() *fakeEngine {
			e := speedtestInstalled(false)
			e.activity = []engine.Op{{ID: opInstall, Kind: "install", App: "bazarr", State: "running", Started: noon}}
			return e
		}, url.Values{"install": {stInstall}, "key": {pageTileKey}}, 200, "Another Store operation is running"},
	} {
		t.Run(name, func(t *testing.T) {
			e := c.eng()
			hs := newHarness(t, e)
			r := hs.post("/apps/speedtest-tracker/tilekey", c.form)
			page := body(r)
			if r.StatusCode != c.code || !strings.Contains(strings.ReplaceAll(page, "&#39;", "'"), c.says) {
				t.Fatalf("%d\n%s", r.StatusCode, page)
			}
			if e.askedFor("SaveTileKey") {
				t.Fatal("the key was sent")
			}
			if k := c.form.Get("key"); k != "" {
				hs.noSecret(page, k)
			}
			mustNotHave(t, "the page", page, `name="key" type="password" value`)
		})
	}

	// Not installed, or an app whose tile reads its own key: nothing sent.
	for path, e := range map[string]*fakeEngine{"/apps/speedtest-tracker/tilekey": speedtestEngine(), "/apps/bazarr/tilekey": installed("subs", "Download", true)} {
		hs := newHarness(t, e)
		if r := hs.post(path, url.Values{"install": {opInstall}, "key": {pageTileKey}}); r.StatusCode != http.StatusSeeOther || e.askedFor("SaveTileKey") {
			t.Errorf("%s: %d", path, r.StatusCode)
		}
	}
	// The engine refusing: a notice, nothing more.
	e := speedtestInstalled(false)
	e.stepErr = &api.Error{Status: 400, Message: "the key didn't open Speedtest Tracker's API at /api/v1/results: the app refused the key (401)"}
	hs = newHarness(t, e)
	page := body(hs.post("/apps/speedtest-tracker/tilekey", url.Values{"install": {stInstall}, "key": {pageTileKey}}))
	mustHave(t, "the engine's refusal", page, "The tile key wasn't saved", "refused the key (401)")
	hs.noSecret(page, pageTileKey)
}

func TestTheTileKeysOpPage(t *testing.T) {
	done := fakeOp(stTileKey, "tilekey", "done", "The key opens Speedtest Tracker's API: /api/v1/results", "Saved the tile key in apps/speedtest-tracker/.env (not shown)")
	failed := fakeOp(stTileKey, "tilekey", "rolled_back", "The key opens Speedtest Tracker's API: /api/v1/results")
	failed.Error = "after the restart, the key didn't open Speedtest Tracker's API"
	for name, c := range map[string]struct {
		st    api.OpStatus
		wants []string
	}{
		"done":     {done, []string{"Saved", "Speedtest Tracker's tile key is saved", "once a day at 4:30 AM", "you can run one now in Speedtest Tracker", "Back to Speedtest Tracker", "See it on the dashboard", `<span aria-current="page">Tile key</span>`}},
		"put back": {failed, []string{"Not saved", "The tile key wasn't saved", "its tile is as it was", "What failed"}},
	} {
		t.Run(name, func(t *testing.T) {
			eng := speedtestInstalled(true)
			eng.ops = map[string]api.OpStatus{stTileKey: c.st}
			hs := newHarness(t, eng)
			w := hs.do("GET", "/apps/speedtest-tracker/ops/"+stTileKey, "", as(allowed))
			if w.Code != 200 {
				t.Fatalf("%d\n%s", w.Code, w.Body.String())
			}
			mustHave(t, "the op's page", w.Body.String(), c.wants...)
			mustNotHave(t, "the op's page", w.Body.String(), "Undo install", "Install it again")
		})
	}
	// The Activity tab names it.
	eng := speedtestInstalled(true)
	eng.activity = []engine.Op{done.Op}
	hs := newHarness(t, eng)
	mustHave(t, "the Activity tab", hs.do("GET", "/activity", "", as(allowed)).Body.String(), "Tile key for Speedtest Tracker", `href="/apps/speedtest-tracker/ops/`+stTileKey+`"`)
}

// Decision 4's done screen: sign in with admin@example.com and the password
// just typed; change both in the app; the Store's copy is for the first start
// only. And the tile's next step.
func TestTheDoneScreenSaysHowToSignIn(t *testing.T) {
	st := fakeOp(stInstall, "install", "done", "Started container speedtest-tracker")
	st.Settings = speedtestApp().Defaults
	for name, c := range map[string]struct {
		admin  string
		again  bool   // asked again over a database already there
		madeBy string // what its review said made a database there
		tile   bool
		wants  []string
		never  []string
	}{
		"typed": {"typed", false, "", false, []string{"Sign in at https://speedtest-tracker.example.org as admin@example.com with the password you just typed",
			"You can change both in Speedtest Tracker", "apps/speedtest-tracker/secrets/admin_password (root's alone), is used only for Speedtest Tracker's first start",
			"was started again without it", "apps/speedtest-tracker/secrets/app_key",
			"Its tile shows numbers once you save its Tile key", `href="/apps/speedtest-tracker#tile-key">Save it on Speedtest Tracker's page`}, nil},
		"kept":        {"kept", false, "", false, []string{"It kept the admin account its settings folder already had: sign in at https://speedtest-tracker.example.org as that one (admin@example.com, unless you changed it)."}, []string{"you just typed"}},
		"the tile on": {"typed", false, "", true, []string{"you just typed"}, []string{"Its tile shows numbers once"}},
		// The database may hold its admin already: it keeps that password.
		"typed, asked again": {"typed", true, "", false, []string{"Its settings folder already had a database",
			"kept that account, with its login and password: sign in at https://speedtest-tracker.example.org with those (admin@example.com if the Store made it, unless you changed it).",
			"If not, it made admin@example.com with the password you just typed", "If Speedtest Tracker kept its account, it never used it",
			"if Speedtest Tracker's default one (password) signs in, change it now"},
			[]string{"as admin@example.com with the password you just typed", "is used only for Speedtest Tracker's first start", "most likely"}},
		"typed, asked again from elsewhere": {"typed", true, engine.MadeByUnknown, false, []string{"Its settings folder already had a database",
			"(admin@example.com if the Store made it, unless you changed it)", "if Speedtest Tracker's default one (password) signs in, change it now"}, nil},
		// Over the database the last install made: the login is the Store's
		// either way, with one of the two passwords (the S3.4 review's low 2).
		"typed, asked again over the last install's": {"typed", true, engine.MadeByLast, false, []string{
			"Its settings folder already had the database made by the install before this one that asked for its password. If Speedtest Tracker made its admin then, it kept that account: sign in at https://speedtest-tracker.example.org as admin@example.com with the password typed for that install. If not, it made admin@example.com now, with the password you just typed.",
			"If Speedtest Tracker kept its account, it never used it"},
			[]string{"if the Store made it", "default one (password)"}},
		"typed, asked again over earlier installs'": {"typed", true, engine.MadeByStore, false, []string{
			"Its settings folder already had a database from earlier installs. If Speedtest Tracker made its admin at one of them, it kept that account: sign in at https://speedtest-tracker.example.org as admin@example.com with the password typed for that one."},
			[]string{"if the Store made it", "default one (password)"}},
		// Kept over a database the Store can't say it made: no login named
		// (the S3.4 review's low 1).
		"kept, from elsewhere": {"kept", false, engine.MadeByUnknown, false, []string{"It kept the admin account its settings folder already had: sign in at https://speedtest-tracker.example.org with that account's login and password. The Store can't name them",
			"admin@example.com with the password typed then if Speedtest Tracker made it at that install (unless you changed them), or else one the database already held"},
			[]string{"as that one (admin@example.com, unless you changed it)"}},
		"kept, the Store's": {"kept", false, engine.MadeByStore, false, []string{"as that one (admin@example.com, unless you changed it)"}, []string{"can't name"}},
	} {
		t.Run(name, func(t *testing.T) {
			s := st
			s.Admin = c.admin
			s.AdminAgain = c.again
			s.AdminMadeBy = c.madeBy
			eng := speedtestInstalled(c.tile)
			eng.ops = map[string]api.OpStatus{stInstall: s}
			hs := newHarness(t, eng)
			page := hs.do("GET", "/apps/speedtest-tracker/ops/"+stInstall, "", as(allowed)).Body.String()
			mustHave(t, "the done screen", page, c.wants...)
			mustNotHave(t, "the done screen", page, c.never...)
		})
	}
}

// An install put back after its first start began with the password typed
// for it doesn't say everything was put back: its database stays, with the
// key it made, and an admin in it has that password, or, over a database
// already there, may be its own (the S3.4 review's low 2).
func TestAPutBackInstallSaysItsDatabaseStays(t *testing.T) {
	st := fakeOp(stInstall, "install", "rolled_back", "Started container speedtest-tracker", "Health check passed: 127.0.0.1:8765/api/healthcheck")
	st.Settings = speedtestApp().Defaults
	st.Admin, st.AdminMadeBy = "typed", engine.MadeByNone
	st.Error = "Speedtest Tracker answers, but it doesn't say its first admin is made"
	st.Undo = []engine.Undo{{Kind: "remove_key", Path: "/opt/mediastack/apps/speedtest-tracker/secrets/app_key", App: "speedtest-tracker", Done: true}}
	for name, c := range map[string]struct {
		left, again, made bool
		madeBy            string // what its review said made a database there ("": none)
		wants, never      []string
	}{
		"nothing left": {false, false, false, "", []string{"everything the install had changed was put back"}, []string{"keeps the database"}},
		"its check failed": {true, false, false, "", []string{"A step failed, so the install was put back: nothing of Speedtest Tracker is left running. Its settings folder keeps the database its first start made, and the key this install made for it (the Store never deletes app data): if it holds Speedtest Tracker's first admin, that's admin@example.com with the password you typed for this install. Its next install asks for the password again, and Speedtest Tracker keeps that account if it has it, without using the new one. What failed is below."},
			[]string{"everything the install had changed", "held before"}},
		"after its check":              {true, false, true, "", []string{"Speedtest Tracker said its first admin is made in it: admin@example.com with the password you typed for this install. Its next install asks for no password, and Speedtest Tracker keeps that account."}, []string{"asks for the password again"}},
		"over a database there before": {true, true, false, engine.MadeByLast, []string{"Its settings folder keeps its database, which was there before this install, and the key this install made for it (the Store never deletes app data): if it holds Speedtest Tracker's first admin, that's the one it held before, or admin@example.com with the password you typed for this install."}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			s := st
			s.DatabaseLeft, s.AdminAgain, s.AdminMade = c.left, c.again, c.made
			if c.madeBy != "" {
				s.AdminMadeBy = c.madeBy
			}
			eng := speedtestEngine()
			eng.ops = map[string]api.OpStatus{stInstall: s}
			page := newHarness(t, eng).do("GET", "/apps/speedtest-tracker/ops/"+stInstall, "", as(allowed)).Body.String()
			mustHave(t, "the put-back's page", page, append([]string{"The install didn't finish", "What failed"}, c.wants...)...)
			mustNotHave(t, "the put-back's page", page, c.never...)
		})
	}
	// No key of its own made: none named.
	s := st
	s.DatabaseLeft, s.Undo = true, nil
	eng := speedtestEngine()
	eng.ops = map[string]api.OpStatus{stInstall: s}
	page := newHarness(t, eng).do("GET", "/apps/speedtest-tracker/ops/"+stInstall, "", as(allowed)).Body.String()
	mustHave(t, "a put-back that made no key", page, "Its settings folder keeps the database its first start made (the Store never deletes app data)")
}

// Decision 6: every time the page prints is in the stack's zone, named; UTC,
// labelled, when the zone can't be told. The zone is read with the groups,
// kept a while.
func TestTimesAreShownInTheStacksZone(t *testing.T) {
	st := fakeOp(opInstall, "install", "running", "Made /srv/appdata/bazarr")
	eng := installed("subs", "Download", true)
	eng.zone = "America/Indiana/Indianapolis"
	eng.ops = map[string]api.OpStatus{opInstall: st}
	eng.recs[0].Installed = time.Date(2026, 11, 29, 4, 27, 0, 0, time.UTC)
	hs := newHarness(t, eng)

	page := hs.do("GET", "/apps/bazarr/ops/"+opInstall, "", as(allowed)).Body.String()
	mustHave(t, "the op's page", page, "started 28 Nov 2026, 7:00 AM EST", "the log's times are EST (America/Indiana/Indianapolis)", ">7:00:00 AM → install bazarr", ">7:00:01 AM ✓ Made")
	mustHave(t, "the app's page", hs.do("GET", "/apps/bazarr", "", as(allowed)).Body.String(), "<dd>28 Nov 2026, 11:27 PM EST</dd>")
	mustHave(t, "the Installed tab", hs.do("GET", "/installed", "", as(allowed)).Body.String(), "28 Nov 2026, 11:27 PM EST")
	w := hs.do("GET", "/apps/bazarr/ops/"+opInstall+"/status", "", as(allowed))
	mustHave(t, "the op's status", w.Body.String(), `"text":"7:00:00 AM → install bazarr`)
	if n := eng.times("Groups"); n != 1 {
		t.Errorf("the zone was read %d times in four requests", n)
	}

	// Another op running: the notice names its start in the zone.
	eng.activity = []engine.Op{{ID: opOther, Kind: "install", App: "dozzle", State: "running", Started: noon}}
	mustHave(t, "the busy notice", hs.do("GET", "/apps/bazarr", "", as(allowed)).Body.String(), "started 7:00 AM EST")

	// The zone can't be told: UTC, labelled.
	eng = installed("subs", "Download", true)
	eng.recs[0].Installed = time.Date(2026, 11, 29, 4, 27, 0, 0, time.UTC)
	eng.zone = "Not/A_Zone"
	hs = newHarness(t, eng)
	mustHave(t, "an unknown zone", hs.do("GET", "/installed", "", as(allowed)).Body.String(), "29 Nov 2026, 4:27 AM UTC")
}

func TestTheZoneIsKeptAndAFailureRetried(t *testing.T) {
	eng := installed("subs", "Download", true)
	eng.zone = "America/Indiana/Indianapolis"
	hs := newHarness(t, eng)
	now := noon
	hs.p.Now = func() time.Time { return now }
	hs.p.zone(t.Context())
	now = now.Add(9 * time.Minute)
	if z := hs.p.zone(t.Context()); z.Name() != "America/Indiana/Indianapolis" || eng.times("Groups") != 1 {
		t.Fatalf("kept: %s, %d reads", z.Name(), eng.times("Groups"))
	}
	now = now.Add(2 * time.Minute) // 11 minutes: read again
	eng.err = &api.Error{Status: 500, Message: "fake failure"}
	if z := hs.p.zone(t.Context()); z.Name() != "UTC" || eng.times("Groups") != 2 {
		t.Fatalf("a failure: %s, %d reads", z.Name(), eng.times("Groups"))
	}
	now = now.Add(30 * time.Second)
	hs.p.zone(t.Context())
	if eng.times("Groups") != 2 {
		t.Fatal("a failure was asked again within the minute")
	}
	eng.err = nil
	now = now.Add(31 * time.Second)
	if z := hs.p.zone(t.Context()); z.Name() != "America/Indiana/Indianapolis" || eng.times("Groups") != 3 {
		t.Fatalf("after a failure: %s, %d reads", z.Name(), eng.times("Groups"))
	}
}

// The engine stamps its log lines HH:MM:SS (UTC) with no date: the page
// reads them on the op's start's date, and the next day's once they wrap.
func TestLogStampsAcrossMidnight(t *testing.T) {
	indy, _ := time.LoadLocation("America/Indiana/Indianapolis")
	s := logStamps{z: zone{indy}, day: time.Date(2026, 3, 7, 23, 59, 58, 0, time.UTC)}
	got := []string{s.shown("23:59:57"), s.shown("23:59:59"), s.shown("00:00:01"), s.shown("06:59:59"), s.shown("07:00:00")}
	// The stamps after midnight UTC are 8 March's, the day Indianapolis's
	// clocks went forward, at 2 AM local (07:00 UTC). (The first stamp is a
	// moment before the op's recorded start: the same day.)
	want := []string{"6:59:57 PM", "6:59:59 PM", "7:00:01 PM", "1:59:59 AM", "3:00:00 AM"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("%q, want %q", got, want)
	}
	if (&logStamps{z: zone{indy}}).shown("12:00:00") != "12:00:00" {
		t.Error("an op with no start: its stamps as they were")
	}
}
