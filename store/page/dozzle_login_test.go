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

const (
	dzInstall       = "20261129T120000123456789-install-dozzle"
	dzLoginFile     = "/srv/appdata/dozzle/users.yml"
	dzPagePassword  = "fake dozzle page password $1" // obviously fake
	dzPasswordShort = "fake-short"
)

func dozzleApp() api.CatalogApp {
	a, _ := catalog.Get("dozzle")
	return api.CatalogApp{ID: a.ID, Name: a.Name, Summary: a.Summary, Image: a.Image, Login: a.Login,
		Defaults: a.Defaults(), Notes: a.Notes, Risks: a.Risks, Admin: a.FirstLogin.User, AdminFile: a.FirstLogin.Database}
}

// dozzleReview is the engine's review of Dozzle, asking for its login's
// password (ask) or keeping the login there.
func dozzleReview(ask bool) *engine.Review {
	r := passingReview("dozzle", dozzleApp().Defaults)
	r.Name = "Dozzle"
	r.FirstAdmin = &engine.FirstAdmin{Ask: ask, User: "admin", File: dzLoginFile, Max: 72}
	r.AppDataKept = !ask
	return &r
}

func dozzleEngine() *fakeEngine {
	return &fakeEngine{apps: []api.CatalogApp{bazarr(), dozzleApp()}}
}

func dozzleInstallForm(password, again string) url.Values {
	s := dozzleApp().Defaults
	f := formOf(s.Subdomain, s.Group, s.Kuma)
	f.Set("hash", fakeHash)
	f.Set("admin", "ask")
	f.Set("password", password)
	f.Set("password_again", again)
	return f
}

// Dozzle's review asks for its login's password by Install (H1), twice,
// saying only its bcrypt hash is kept, in its login file; a kept login
// asks none.
func TestDozzlesReviewAsksForItsLoginsPassword(t *testing.T) {
	eng := dozzleEngine()
	eng.review = dozzleReview(true)
	hs := newHarness(t, eng)
	s := dozzleApp().Defaults
	page := body(hs.post("/apps/dozzle/review", formOf(s.Subdomain, s.Group, s.Kuma)))
	install := page[strings.Index(page, `action="/apps/dozzle/install"`):]
	install = install[:strings.Index(install, "</form>")]
	mustHave(t, "the review's Install form", install,
		`name="admin" value="ask"`, `name="password" type="password" required minlength="12" maxlength="72" autocomplete="new-password"`,
		`name="password_again" type="password" required minlength="12" maxlength="72"`, "Dozzle's login", "Only its bcrypt hash is kept, in <span class=\"mono\">"+dzLoginFile+"</span>",
		"12 to 72 characters (fewer with accented letters, emoji or other non-English characters")
	mustNotHave(t, "the review's Install form", install, "secrets/admin_password", "first start only", `name="password" value`)
	mustHave(t, "the review", page, "Its login", "admin, with the password you type below", "Only its bcrypt hash is kept, in "+dzLoginFile)

	eng.review = dozzleReview(false)
	page = body(hs.post("/apps/dozzle/review", formOf(s.Subdomain, s.Group, s.Kuma)))
	mustHave(t, "the review on a kept folder", page, "Its login, there already", "admin, in "+dzLoginFile+", kept from before", "No password is asked")
	mustNotHave(t, "the review on a kept folder", page, `type="password"`, `name="admin"`)
}

// Typed twice and passing, the password goes to the engine alone; one that
// doesn't pass (Dozzle's limit is 72 bytes) is refused before anything is
// sent, the review drawn again with the field empty, and never shown or
// logged.
func TestDozzlesLoginPasswordIsSentOrRefusedWithTheFieldEmpty(t *testing.T) {
	eng := dozzleEngine()
	eng.review = dozzleReview(true)
	eng.opID = dzInstall
	hs := newHarness(t, eng)
	r := hs.post("/apps/dozzle/install", dozzleInstallForm(dzPagePassword, dzPagePassword))
	if r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/apps/dozzle/ops/"+dzInstall {
		t.Fatalf("%d %s\n%s", r.StatusCode, r.Header.Get("Location"), body(r))
	}
	if sent := eng.sentNow(); len(sent) != 1 || sent[0].Method != "Install" || sent[0].Password != dzPagePassword {
		t.Fatalf("sent: %+v", sent)
	}
	hs.noSecret("", dzPagePassword)

	long73 := strings.Repeat("f", 73)
	accents := strings.Repeat("é", 37) // 37 characters, 74 bytes
	for name, c := range map[string]struct{ password, again, says string }{
		"too short":          {dzPasswordShort, dzPasswordShort, "The password must be at least 12 characters."},
		"over 72 bytes":      {long73, long73, "The password must be at most 72 bytes"},
		"72 bytes, accented": {accents, accents, "fewer with accented letters, emoji or other non-English characters"},
		"typed two ways":     {dzPagePassword, dzPagePassword + "x", "The two passwords don't match."},
		"in quotes is fine":  {`"` + dzPagePassword + `"`, `"` + dzPagePassword + `"`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			eng := dozzleEngine()
			eng.review = dozzleReview(true)
			eng.opID = dzInstall
			hs := newHarness(t, eng)
			r := hs.post("/apps/dozzle/install", dozzleInstallForm(c.password, c.again))
			page := body(r)
			if c.says == "" {
				if r.StatusCode != http.StatusSeeOther || !eng.askedFor("Install") {
					t.Fatalf("a password Dozzle takes was refused: %d", r.StatusCode)
				}
				return
			}
			mustHave(t, "the refusal", page, c.says, `id="admin-password-error" role="alert"`, `aria-invalid="true"`, "Install Dozzle")
			mustNotHave(t, "the refusal", page, `name="password" value`, `name="password_again" value`)
			if eng.askedFor("Install") {
				t.Fatal("the install was sent")
			}
			hs.noSecret(page, c.password, c.again)
		})
	}
}

// The done screen says how to sign in to Dozzle: after Tinyauth, as admin,
// with the password just typed (or the kept login's).
func TestDozzlesDoneScreenSaysHowToSignIn(t *testing.T) {
	for admin, says := range map[string]string{
		"typed": "Sign in at https://dozzle.example.org as admin, after Tinyauth, with the password you just typed. Only its bcrypt hash is kept, in its settings folder's users.yml (root's alone).",
		"kept":  "It kept the login its settings folder already had (users.yml): sign in at https://dozzle.example.org as admin, after Tinyauth, with that login's password.",
	} {
		eng := dozzleEngine()
		eng.apps[1].Installed = true
		eng.recs = []api.InstalledApp{{Record: engine.Record{App: "dozzle", Settings: dozzleApp().Defaults, Op: dzInstall,
			Installed: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)},
			Address: "https://dozzle.example.org", AppData: "/srv/appdata/dozzle"}}
		st := fakeOp(dzInstall, "install", "done", "Started container dozzle")
		st.App, st.Settings, st.Admin = "dozzle", dozzleApp().Defaults, admin
		eng.ops = map[string]api.OpStatus{dzInstall: st}
		hs := newHarness(t, eng)
		page := hs.do("GET", "/apps/dozzle/ops/"+dzInstall, "", as(allowed)).Body.String()
		mustHave(t, admin, page, says)
		mustNotHave(t, admin, page, "secrets/admin_password", "profile page")
	}
}
