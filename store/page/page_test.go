package page

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

// ---- harness ------------------------------------------------------------------

// fakeEngine answers the page from what a test gives it, and records what
// the page asked.
type fakeEngine struct {
	mu          sync.Mutex
	apps        []api.CatalogApp
	recs        []api.InstalledApp
	groups      []string // nil: catalog.Groups
	zone        string   // the stack's time zone the groups answer names ("": none)
	activity    []engine.Op
	drafts      []engine.DraftView
	draftErr    error // Drafts' own (after err)
	updates     engine.Updates
	updateReads []engine.Updates
	runReads    []engine.Run // UpdateRun's answers in turn, then the run in updates.Runs
	updateID    string
	ops         map[string]api.OpStatus
	seq         map[string][]api.OpStatus // an op's answers in turn, before ops' (the last one stays)
	review      *engine.Review            // nil: a passing review of what was asked
	err         error                     // every call's
	block       chan struct{}             // non-nil: Catalog waits until it's closed
	ctxAware    bool                      // Catalog fails, as the real client does, once its context has ended
	stepErr     error                     // review, install and remove's
	opID        string                    // what install and remove start
	calls       int
	asked       []string // every call, by name
	sent        []sent   // review, install and remove's arguments
}

type sent struct {
	Method, App string
	Update      api.ApplyRequest
	UpdateAll   *api.UpdateAllRequest
	Settings    catalog.Settings
	Hash, User  string
	Password    string          // an install's
	Key         string          // a tile key's
	Draft       string          // a draft's review: its draft id
	Choices     catalog.Choices // and its choices
}

func (f *fakeEngine) note(name string) {
	f.calls++
	f.asked = append(f.asked, name)
}

func (f *fakeEngine) Catalog(ctx context.Context) ([]api.CatalogApp, error) {
	f.mu.Lock()
	f.note("Catalog")
	block := f.block
	f.mu.Unlock()
	if block != nil {
		<-block
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ctxAware && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return f.apps, f.err
}

func (f *fakeEngine) Installed(context.Context) ([]api.InstalledApp, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("Installed")
	return f.recs, f.err
}

func (f *fakeEngine) Groups(context.Context) (api.Groups, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("Groups")
	if f.groups == nil {
		return api.Groups{Groups: catalog.Groups, TimeZone: f.zone}, f.err
	}
	return api.Groups{Groups: f.groups, TimeZone: f.zone}, f.err
}

func (f *fakeEngine) Drafts(context.Context) ([]engine.DraftView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("Drafts")
	if f.err != nil {
		return nil, f.err
	}
	return f.drafts, f.draftErr
}

func (f *fakeEngine) Activity(context.Context) ([]engine.Op, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("Activity")
	return f.activity, f.err
}

func (f *fakeEngine) Op(_ context.Context, id string) (api.OpStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("Op")
	if f.err != nil {
		return api.OpStatus{}, f.err
	}
	if q := f.seq[id]; len(q) > 0 {
		st := q[0]
		if len(q) > 1 {
			f.seq[id] = q[1:]
		}
		return st, nil
	}
	st, ok := f.ops[id]
	if !ok {
		return api.OpStatus{}, &api.Error{Status: 404, Message: "no such operation"}
	}
	return st, nil
}

func (f *fakeEngine) Review(_ context.Context, app string, s catalog.Settings, user string) (engine.Review, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("Review")
	f.sent = append(f.sent, sent{Method: "Review", App: app, Settings: s, User: user})
	if f.err != nil || f.stepErr != nil {
		return engine.Review{}, errors.Join(f.err, f.stepErr)
	}
	if f.review != nil {
		return *f.review, nil
	}
	return passingReview(app, s), nil
}

func (f *fakeEngine) ReviewDraft(_ context.Context, draft string, c catalog.Choices, s catalog.Settings, user string) (engine.Review, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("ReviewDraft")
	f.sent = append(f.sent, sent{Method: "ReviewDraft", Draft: draft, Choices: c, Settings: s, User: user})
	if f.err != nil || f.stepErr != nil {
		return engine.Review{}, errors.Join(f.err, f.stepErr)
	}
	if f.review != nil {
		return *f.review, nil
	}
	return passingDraftReview(f.drafts, draft, c, s), nil
}

func (f *fakeEngine) Install(_ context.Context, app string, s catalog.Settings, hash, password, user string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("Install")
	f.sent = append(f.sent, sent{Method: "Install", App: app, Settings: s, Hash: hash, User: user, Password: password})
	if f.err != nil || f.stepErr != nil {
		return "", errors.Join(f.err, f.stepErr)
	}
	return f.opID, nil
}

func (f *fakeEngine) InstallDraft(_ context.Context, draft string, c catalog.Choices, s catalog.Settings, hash, user string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("InstallDraft")
	f.sent = append(f.sent, sent{Method: "InstallDraft", Draft: draft, Choices: c, Settings: s, Hash: hash, User: user})
	if f.err != nil || f.stepErr != nil {
		return "", errors.Join(f.err, f.stepErr)
	}
	return f.opID, nil
}

func (f *fakeEngine) Discard(_ context.Context, draft, user string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("Discard")
	f.sent = append(f.sent, sent{Method: "Discard", Draft: draft, User: user})
	if f.err != nil || f.stepErr != nil {
		return errors.Join(f.err, f.stepErr)
	}
	for i := range f.drafts {
		if f.drafts[i].ID == draft {
			f.drafts[i].State = engine.DraftDiscarded
		}
	}
	return nil
}

func (f *fakeEngine) Remove(_ context.Context, app, user string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("Remove")
	f.sent = append(f.sent, sent{Method: "Remove", App: app, User: user})
	if f.err != nil || f.stepErr != nil {
		return "", errors.Join(f.err, f.stepErr)
	}
	return f.opID, nil
}

func (f *fakeEngine) SaveTileKey(_ context.Context, app, key, user string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("SaveTileKey")
	f.sent = append(f.sent, sent{Method: "SaveTileKey", App: app, User: user, Key: key})
	if f.err != nil || f.stepErr != nil {
		return "", errors.Join(f.err, f.stepErr)
	}
	return f.opID, nil
}

func (f *fakeEngine) count() int { f.mu.Lock(); defer f.mu.Unlock(); return f.calls }

// times says how many times the page asked for name.
func (f *fakeEngine) times(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, a := range f.asked {
		if a == name {
			n++
		}
	}
	return n
}

func (f *fakeEngine) sentNow() []sent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sent(nil), f.sent...)
}

func (f *fakeEngine) askedFor(names ...string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, a := range f.asked {
		for _, n := range names {
			if a == n {
				return true
			}
		}
	}
	return false
}

var testKey = bytes.Repeat([]byte{0x42}, 32) // obviously fake

const (
	allowed = "tester"
	other   = "second.user@example.org"
	origin  = "https://store.example.org"
)

var noon = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

func bazarr() api.CatalogApp {
	a, _ := catalog.Get("bazarr")
	return api.CatalogApp{ID: a.ID, Name: a.Name, Summary: a.Summary, Image: a.Image, Login: a.Login,
		Defaults: a.Defaults(), Notes: a.Notes, Risks: a.Risks}
}

type harness struct {
	t       *testing.T
	p       *Page
	eng     *fakeEngine
	h       http.Handler
	reached int // the test form route's hits
	logMu   sync.Mutex
	logs    []string
}

func newHarness(t *testing.T, eng *fakeEngine) *harness {
	t.Helper()
	hs := newPageHarness(t, eng)
	hs.eng = eng
	return hs
}

// newPageHarness serves the page with any engine (the real one, over its
// socket, in e2e_test.go).
func newPageHarness(t *testing.T, eng Engine) *harness {
	t.Helper()
	hs := &harness{t: t}
	hs.p = &Page{
		Settings: Settings{Domain: "example.org", Dashboard: "dash.example.org", Allow: []string{allowed, other}, TokenKey: testKey},
		Engine:   eng,
		Now:      func() time.Time { return noon },
		Log: func(f string, a ...any) {
			hs.logMu.Lock()
			defer hs.logMu.Unlock()
			hs.logs = append(hs.logs, fmt.Sprintf(f, a...))
		},
	}
	// The forms check is tested on a route only tests have, which the
	// engine plays no part in.
	hs.p.extra = func(mux *http.ServeMux) {
		mux.HandleFunc("POST /test-form", func(w http.ResponseWriter, r *http.Request) {
			hs.reached++
			fmt.Fprint(w, "reached as ", signedIn(r))
		})
	}
	h, err := hs.p.Handler()
	if err != nil {
		t.Fatal(err)
	}
	hs.h = h
	return hs
}

func catalogEngine() *fakeEngine { return &fakeEngine{apps: []api.CatalogApp{bazarr()}} }

// do sends a request with headers ("Name: value" pairs; a name may repeat).
func (hs *harness) do(method, target, body string, headers ...string) *httptest.ResponseRecorder {
	hs.t.Helper()
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	for _, h := range headers {
		k, v, _ := strings.Cut(h, ": ")
		r.Header.Add(k, v)
	}
	w := httptest.NewRecorder()
	hs.h.ServeHTTP(w, r)
	return w
}

func as(name string) string { return "Remote-User: " + name }

// text is a response's body with the HTML escapes undone.
func text(w *httptest.ResponseRecorder) string { return html.UnescapeString(w.Body.String()) }

// ---- who may use it ----------------------------------------------------------------

func TestWhoMayUseThePage(t *testing.T) {
	cases := []struct {
		name    string
		path    string
		headers []string
		want    int
	}{
		{"an allowed name", "/", []string{as(allowed)}, 200},
		{"the second allowed name", "/", []string{as(other)}, 200},
		{"an allowed name, its app's page", "/apps/bazarr", []string{as(allowed)}, 200},
		{"an allowed name, a static file", "/static/style.css", []string{as(allowed)}, 200},
		{"another name", "/", []string{as("intruder")}, 403},
		{"another case", "/", []string{as("Tester")}, 403},
		{"a name with a space after it", "/", []string{as(allowed + " ")}, 403},
		{"no name", "/", nil, 403},
		{"an empty name", "/", []string{"Remote-User: "}, 403},
		{"two names", "/", []string{as(allowed), as(allowed)}, 403},
		{"an allowed name and another", "/", []string{as(allowed), as("intruder")}, 403},
		{"OAuth's Remote-Sub", "/", []string{as(allowed), "Remote-Sub: 12345"}, 403},
		{"LDAP's Remote-Groups", "/", []string{as(allowed), "Remote-Groups: admins"}, 403},
		{"an empty Remote-Groups", "/", []string{as(allowed), "Remote-Groups: "}, 403},
		{"an empty Remote-Sub", "/", []string{as(allowed), "Remote-Sub: "}, 403},
		{"no name, a static file", "/static/style.css", nil, 403},
		{"no name, a font", "/static/fonts/outfit-latin-400-normal.woff2", nil, 403},
		{"another name, an app's page", "/apps/bazarr", []string{as("intruder")}, 403},
		{"no name, a page that isn't there", "/nowhere", nil, 403},
		{"no name, HEAD", "/", nil, 403},
		{"an allowed name, the Installed tab", "/installed", []string{as(allowed)}, 200},
		{"an allowed name, the Activity tab", "/activity", []string{as(allowed)}, 200},
		{"no name, the Installed tab", "/installed", nil, 403},
		{"no name, the Activity tab", "/activity", nil, 403},
		{"another name, the Activity tab", "/activity", []string{as("intruder")}, 403},
		// The dashboard tile's counts are the one exception (summary_test.go).
		{"no name, the tile's counts", "/api/summary", nil, 200},
		{"another name, the tile's counts", "/api/summary", []string{as("intruder")}, 200},
		{"no name, next to the tile's counts", "/api/summary/", nil, 403},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hs := newHarness(t, catalogEngine())
			method := "GET"
			if strings.HasSuffix(c.name, "HEAD") {
				method = "HEAD"
			}
			w := hs.do(method, c.path, "", c.headers...)
			if w.Code != c.want {
				t.Fatalf("got %d, want %d", w.Code, c.want)
			}
			if c.want == 403 {
				if hs.eng.count() != 0 {
					t.Fatal("a refused request reached the engine")
				}
				if strings.Contains(w.Body.String(), "store-token") || strings.Contains(w.Body.String(), Token(testKey, allowed, noon)) {
					t.Fatal("a refusal carries a form token")
				}
			}
		})
	}
}

func TestTheRefusalSaysWhy(t *testing.T) {
	hs := newHarness(t, catalogEngine())
	for _, c := range []struct {
		headers []string
		says    string
	}{
		{[]string{as("intruder")}, "isn't one of them"},
		{[]string{as(allowed), "Remote-Sub: 1"}, "OAuth or LDAP"},
		{[]string{as(allowed), "Remote-Groups: g"}, "OAuth or LDAP"},
		{nil, "Tinyauth didn't say who you are"},
	} {
		w := hs.do("GET", "/", "", c.headers...)
		if w.Code != 403 || !strings.Contains(text(w), c.says) {
			t.Errorf("%v: %d, doesn't say %q", c.headers, w.Code, c.says)
		}
	}
	// The name Tinyauth sent is shown back escaped, and cut at 64.
	w := hs.do("GET", "/", "", as("<script>x</script>"+strings.Repeat("y", 80)))
	if strings.Contains(w.Body.String(), "<script>x") || !strings.Contains(w.Body.String(), "&lt;script&gt;") {
		t.Fatalf("the name isn't escaped: %s", w.Body.String())
	}
	if strings.Contains(w.Body.String(), strings.Repeat("y", 70)) {
		t.Fatal("the name isn't cut")
	}
}

// ---- every response says it may not be framed ----------------------------------

func TestFramingHeadersOnEveryResponse(t *testing.T) {
	down := &fakeEngine{err: errors.New("the Store's engine isn't answering")}
	hsDown := newHarness(t, down)
	hs := newHarness(t, draftsEngine(freshRSSDraft()))
	tok := Token(testKey, allowed, noon)
	for name, w := range map[string]*httptest.ResponseRecorder{
		"the catalog":           hs.do("GET", "/", "", as(allowed)),
		"a draft's page":        hs.do("GET", "/drafts/"+draftFresh, "", as(allowed)),
		"a draft not there":     hs.do("GET", "/drafts/20261128T110000123456789-nope", "", as(allowed)),
		"a draft's review":      hs.do("POST", "/drafts/"+draftFresh+"/review", "subdomain=freshrss&group=Run+the+server&token="+tok, as(allowed), "Origin: "+origin),
		"an app's page":         hs.do("GET", "/apps/bazarr", "", as(allowed)),
		"an app not there":      hs.do("GET", "/apps/portainer", "", as(allowed)),
		"a page not there":      hs.do("GET", "/nowhere", "", as(allowed)),
		"a static file":         hs.do("GET", "/static/app.js", "", as(allowed)),
		"a font":                hs.do("GET", "/static/fonts/orbitron-latin-600-normal.woff2", "", as(allowed)),
		"a static file absent":  hs.do("GET", "/static/nope.css", "", as(allowed)),
		"HEAD":                  hs.do("HEAD", "/", "", as(allowed)),
		"a refused name":        hs.do("GET", "/", "", as("intruder")),
		"no name":               hs.do("GET", "/static/style.css", ""),
		"a refused form":        hs.do("POST", "/test-form", "token=x", as(allowed), "Origin: "+origin),
		"a form taken":          hs.do("POST", "/test-form", "token="+tok, as(allowed), "Origin: "+origin),
		"a method not allowed":  hs.do("PUT", "/apps/bazarr", "token="+tok, as(allowed), "Origin: "+origin),
		"the engine down":       hsDown.do("GET", "/", "", as(allowed)),
		"the Installed tab":     hs.do("GET", "/installed", "", as(allowed)),
		"the Activity tab":      hs.do("GET", "/activity", "", as(allowed)),
		"the tile's counts":     hs.do("GET", "/api/summary", ""),
		"the tile's HEAD":       hs.do("HEAD", "/api/summary", ""),
		"the tile, engine down": hsDown.do("GET", "/api/summary", ""),
		"a POST to the tile":    hs.do("POST", "/api/summary", ""),
	} {
		h := w.Header()
		if h.Get("X-Frame-Options") != "DENY" {
			t.Errorf("%s (%d): X-Frame-Options %q", name, w.Code, h.Get("X-Frame-Options"))
		}
		csp := h.Values("Content-Security-Policy")
		if len(csp) != 1 || !strings.Contains(csp[0], "frame-ancestors 'none'") || strings.Contains(csp[0], "unsafe") {
			t.Errorf("%s (%d): CSP %q", name, w.Code, csp)
		}
		if h.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: no nosniff", name)
		}
		// No no-referrer: under it a browser sends "Origin: null" with the
		// page's own forms, which formCheck refuses (browser_test.go).
		if rp := h.Values("Referrer-Policy"); len(rp) != 1 || rp[0] != "same-origin" {
			t.Errorf("%s (%d): Referrer-Policy %q", name, w.Code, rp)
		}
	}
}

// referrerMetas are the referrer policies a page's <meta> tags set: every
// <meta> naming the referrer (name="referrer", or http-equiv
// "Referrer-Policy"), whatever its attributes' order, case and quoting,
// with its content.
func referrerMetas(page string) []string {
	var out []string
	attr := regexp.MustCompile(`([A-Za-z_:][-A-Za-z0-9_:.]*)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>` + "`" + `]+)))?`)
	for _, tag := range regexp.MustCompile(`(?is)<meta\b([^>]*)>`).FindAllStringSubmatch(page, -1) {
		attrs := map[string]string{}
		for _, a := range attr.FindAllStringSubmatch(tag[1], -1) {
			attrs[strings.ToLower(a[1])] = a[2] + a[3] + a[4]
		}
		if strings.EqualFold(strings.TrimSpace(attrs["name"]), "referrer") || strings.EqualFold(strings.TrimSpace(attrs["http-equiv"]), "referrer-policy") {
			out = append(out, html.UnescapeString(attrs["content"]))
		}
	}
	return out
}

func TestReferrerMetas(t *testing.T) {
	for page, want := range map[string]string{
		`<meta name="referrer" content="same-origin">`:                                         "same-origin",
		`<meta content="no-referrer" name="referrer">`:                                         "no-referrer",
		`<META NAME=referrer CONTENT=no-referrer>`:                                             "no-referrer",
		`<meta name='referrer' content='unsafe-url'>`:                                          "unsafe-url",
		"<meta\n  charset=utf-8 content = \"origin\"\tname = 'Referrer' />":                    "origin",
		`<meta http-equiv="Referrer-Policy" content="no-referrer">`:                            "no-referrer",
		`<meta name="referrer" content="same-origin"><meta name=referrer content=no-referrer>`: "same-origin,no-referrer",
		`<meta name="viewport" content="referrer"><meta name="store-token" content="x">`:       "",
	} {
		if got := strings.Join(referrerMetas(page), ","); got != want {
			t.Errorf("%s: %q, want %q", page, got, want)
		}
	}
}

// A page's <meta name="referrer"> overrides the header, and a form's
// rel="noreferrer" overrides both: each page says same-origin once, and no
// form says noreferrer, so the browser sends the page's Origin with it.
// (Chrome sends the Origin under a form's noreferrer all the same; Safari
// sends "Origin: null", so only this test guards the forms against it.)
func TestThePagesLetTheirFormsCarryTheirOrigin(t *testing.T) {
	form := regexp.MustCompile(`(?is)<form\b[^>]*>`)
	forms := 0
	for name, w := range map[string]*httptest.ResponseRecorder{
		"the catalog":        newHarness(t, catalogEngine()).do("GET", "/", "", as(allowed)),
		"an app's form":      newHarness(t, catalogEngine()).do("GET", "/apps/bazarr", "", as(allowed)),
		"the undo's confirm": newHarness(t, installed("subs", "Download", true)).do("GET", "/apps/bazarr/undo", "", as(allowed)),
		"a review": newHarness(t, catalogEngine()).do("POST", "/apps/bazarr/review",
			"subdomain=subs&group=Download&kuma=on&token="+Token(testKey, allowed, noon), as(allowed), "Origin: "+origin),
		"a refusal":         newHarness(t, catalogEngine()).do("GET", "/", "", as("intruder")),
		"the Installed tab": newHarness(t, installed("subs", "Download", true)).do("GET", "/installed", "", as(allowed)),
		"the Activity tab":  newHarness(t, catalogEngine()).do("GET", "/activity", "", as(allowed)),
		"a draft's page":    newHarness(t, draftsEngine(freshRSSDraft())).do("GET", "/drafts/"+draftFresh, "", as(allowed)),
		"a draft's review": newHarness(t, draftsEngine(freshRSSDraft())).do("POST", "/drafts/"+draftFresh+"/review",
			"subdomain=rss&group=Run+the+server&token="+Token(testKey, allowed, noon), as(allowed), "Origin: "+origin),
	} {
		page := w.Body.String()
		if m := referrerMetas(page); len(m) != 1 || m[0] != "same-origin" {
			t.Errorf("%s (%d): referrer <meta> %q", name, w.Code, m)
		}
		for _, f := range form.FindAllString(page, -1) {
			forms++
			if strings.Contains(strings.ToLower(f), "noreferrer") {
				t.Errorf("%s: %s", name, f)
			}
		}
	}
	// The settings form, the review's Install, the undo's confirm; a
	// draft's settings form and Discard (twice), and its review's Install.
	if forms < 7 {
		t.Errorf("only %d forms looked at", forms)
	}
}

// The refusal page carries its own styles; its policy allows exactly them.
func TestTheRefusalsStylesAreAllowedByTheirHash(t *testing.T) {
	hs := newHarness(t, catalogEngine())
	w := hs.do("GET", "/", "", as("intruder"))
	m := regexp.MustCompile(`(?s)<style>(.*?)</style>`).FindStringSubmatch(w.Body.String())
	if m == nil {
		t.Fatal("no styles in the refusal")
	}
	sum := sha256.Sum256([]byte(m[1]))
	want := "style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, want) || strings.Contains(csp, "script-src") {
		t.Fatalf("CSP %q doesn't allow exactly the page's styles (%s)", csp, want)
	}
	if !strings.Contains(m[1], "data:font/woff2;base64,") {
		t.Fatal("the refusal's fonts aren't inlined")
	}
}

// ---- forms ----------------------------------------------------------------------

func TestFormsNeedThePagesOriginAndToken(t *testing.T) {
	today := Token(testKey, allowed, noon)
	yesterday := Token(testKey, allowed, noon.Add(-24*time.Hour))
	cases := []struct {
		name    string
		method  string
		body    string
		headers []string
		reached bool
	}{
		{"today's token in the form", "POST", "token=" + today, []string{as(allowed), "Origin: " + origin}, true},
		{"yesterday's token", "POST", "token=" + yesterday, []string{as(allowed), "Origin: " + origin}, true},
		{"the token in the header", "POST", "", []string{as(allowed), "Origin: " + origin, "X-Store-Token: " + today}, true},
		{"from the same origin, says the browser", "POST", "token=" + today, []string{as(allowed), "Origin: " + origin, "Sec-Fetch-Site: same-origin"}, true},
		{"no Origin", "POST", "token=" + today, []string{as(allowed)}, false},
		{"another Origin", "POST", "token=" + today, []string{as(allowed), "Origin: https://evil.example"}, false},
		{"a look-alike Origin", "POST", "token=" + today, []string{as(allowed), "Origin: https://store.example.org.evil.example"}, false},
		{"plain http", "POST", "token=" + today, []string{as(allowed), "Origin: http://store.example.org"}, false},
		{"a null Origin", "POST", "token=" + today, []string{as(allowed), "Origin: null"}, false},
		{"two Origins", "POST", "token=" + today, []string{as(allowed), "Origin: " + origin, "Origin: " + origin}, false},
		{"cross-site, says the browser", "POST", "token=" + today, []string{as(allowed), "Origin: " + origin, "Sec-Fetch-Site: cross-site"}, false},
		{"same-site, says the browser", "POST", "token=" + today, []string{as(allowed), "Origin: " + origin, "Sec-Fetch-Site: same-site"}, false},
		{"no token", "POST", "x=1", []string{as(allowed), "Origin: " + origin}, false},
		{"a wrong token", "POST", "token=" + strings.Repeat("A", 43), []string{as(allowed), "Origin: " + origin}, false},
		{"another name's token", "POST", "token=" + Token(testKey, other, noon), []string{as(allowed), "Origin: " + origin}, false},
		{"another key's token", "POST", "token=" + Token(bytes.Repeat([]byte{1}, 32), allowed, noon), []string{as(allowed), "Origin: " + origin}, false},
		{"a token two days old", "POST", "token=" + Token(testKey, allowed, noon.Add(-48*time.Hour)), []string{as(allowed), "Origin: " + origin}, false},
		{"tomorrow's token", "POST", "token=" + Token(testKey, allowed, noon.Add(24*time.Hour)), []string{as(allowed), "Origin: " + origin}, false},
		{"a token in the query only", "POST", "", []string{as(allowed), "Origin: " + origin}, false},
		{"a body too big", "POST", "pad=" + strings.Repeat("x", 70<<10) + "&token=" + today, []string{as(allowed), "Origin: " + origin}, false},
		{"another name, with its own good token", "POST", "token=" + Token(testKey, "intruder", noon), []string{as("intruder"), "Origin: " + origin}, false},
		{"PUT without a token", "PUT", "", []string{as(allowed), "Origin: " + origin}, false},
		{"DELETE without a token", "DELETE", "", []string{as(allowed), "Origin: " + origin}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hs := newHarness(t, catalogEngine())
			target := "/test-form"
			if c.name == "a token in the query only" {
				target += "?token=" + url.QueryEscape(today)
			}
			w := hs.do(c.method, target, c.body, c.headers...)
			if c.reached != (hs.reached == 1) {
				t.Fatalf("reached %d times (status %d), want reached=%v", hs.reached, w.Code, c.reached)
			}
			if !c.reached && w.Code != 403 {
				t.Fatalf("refused with %d, want 403", w.Code)
			}
			if c.reached && w.Body.String() != "reached as "+allowed {
				t.Fatalf("the route saw %q", w.Body.String())
			}
		})
	}
}

// A form past the checks still changes nothing where the page has no POST
// route: a GET route answers no other method.
func TestTheGETRoutesTakeNoForm(t *testing.T) {
	hs := newHarness(t, catalogEngine())
	tok := Token(testKey, allowed, noon)
	for _, path := range []string{"/", "/apps/bazarr", "/drafts/" + draftFresh, "/static/style.css"} {
		w := hs.do("POST", path, "token="+tok, as(allowed), "Origin: "+origin)
		if w.Code == 200 || w.Code == 403 {
			t.Errorf("POST %s: %d", path, w.Code)
		}
	}
}

func TestTokens(t *testing.T) {
	a := Token(testKey, allowed, noon)
	if a != Token(testKey, allowed, noon.Add(-11*time.Hour)) {
		t.Fatal("the same UTC day gave another token")
	}
	if a == Token(testKey, allowed, noon.Add(12*time.Hour)) || a == Token(testKey, other, noon) || a == Token(bytes.Repeat([]byte{1}, 32), allowed, noon) {
		t.Fatal("a token isn't tied to its day, name and key")
	}
	// The page carries today's token for the signed-in name.
	hs := newHarness(t, catalogEngine())
	if body := hs.do("GET", "/", "", as(other)).Body.String(); !strings.Contains(body, `<meta name="store-token" content="`+Token(testKey, other, noon)+`">`) {
		t.Fatal("the page doesn't carry the signed-in name's token")
	}
}

// ---- what it shows -------------------------------------------------------------

func TestTheCatalog(t *testing.T) {
	odd := api.CatalogApp{ID: "speedtest-tracker", Name: "Speedtest <Tracker>", Summary: `Tests "speed" & keeps <b>history</b>.`, Image: "lscr.io/linuxserver/speedtest-tracker:latest",
		Login: "own", Defaults: catalog.Settings{Subdomain: "speedtest-tracker", Group: "Run the server", Kuma: true}, Installed: true}
	eng := &fakeEngine{apps: []api.CatalogApp{bazarr(), odd},
		recs: []api.InstalledApp{{Record: engine.Record{App: "speedtest-tracker", Settings: catalog.Settings{Subdomain: "speed", Group: "Run the server", Kuma: true}}}}}
	hs := newHarness(t, eng)
	w := hs.do("GET", "/", "", as(allowed))
	body := w.Body.String()
	if w.Code != 200 || w.Header().Get("Content-Type") != "text/html; charset=utf-8" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	for _, want := range []string{
		"Catalog · 2 apps", `<span class="count">2</span>`, "Bazarr", `href="/apps/bazarr"`, "bazarr.example.org",
		"Speedtest &lt;Tracker&gt;", "&lt;b&gt;history&lt;/b&gt;", `href="https://speed.example.org"`, "Installed",
		"No login of its own", "Its own login too", `href="https://dash.example.org"`, "Signed in · <span class=\"who\">tester</span>",
		`/static/style.css?v=` + hs.p.version,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the catalog doesn't show %q", want)
		}
	}
	// A card's button opens the app's page, where its install starts.
	if !strings.Contains(body, `href="/apps/bazarr">Install`) {
		t.Error("the card's button isn't Install")
	}
	for _, never := range []string{"<b>history", "Speedtest <Tracker>", "Paste your own compose", `action="/updates`, "Update all", "Recommended", "recover", "abandon", "Details"} {
		if strings.Contains(body, never) {
			t.Errorf("the catalog shows %q", never)
		}
	}
	if hs.do("GET", "/", "", as(allowed)).Body.String() != body {
		t.Error("the same catalog drew differently")
	}
}

func TestAnEmptyCatalog(t *testing.T) {
	hs := newHarness(t, &fakeEngine{})
	body := hs.do("GET", "/", "", as(allowed)).Body.String()
	if !strings.Contains(body, "No apps in the catalog yet") || !strings.Contains(body, "Catalog · 0 apps") || strings.Contains(body, "data-search") {
		t.Fatalf("empty catalog:\n%s", body)
	}
	hs = newHarness(t, catalogEngine())
	if body := hs.do("GET", "/", "", as(allowed)).Body.String(); !strings.Contains(body, "Catalog · 1 app<") {
		t.Fatal("one app isn't 'apps'")
	}
}

func TestAnAppsPage(t *testing.T) {
	hs := newHarness(t, catalogEngine())
	body := hs.do("GET", "/apps/bazarr", "", as(allowed)).Body.String()
	b := bazarr()
	for _, want := range append([]string{"Bazarr", "Find and add", "lscr.io/linuxserver/bazarr:latest", "What it can reach", "Nothing has run yet",
		`action="/apps/bazarr/review"`, `value="bazarr"`, ".example.org", "<option selected>Find and add</option>", `name="kuma" checked`,
		"stack review bazarr", "stack install bazarr"}, strings.ReplaceAll(b.Risks[0], "'", "&#39;")) {
		if !strings.Contains(body, want) {
			t.Errorf("the app's page doesn't show %q", want)
		}
	}
	// Installed: where, since when, and how to take it out.
	at := time.Date(2026, 11, 28, 9, 30, 0, 0, time.UTC)
	eng := catalogEngine()
	eng.apps[0].Installed = true
	eng.recs = []api.InstalledApp{{Record: engine.Record{App: "bazarr", Settings: catalog.Settings{Subdomain: "subs", Group: "Download", Kuma: false}, Installed: at},
		Address: "https://subs.example.org", AppData: "/srv/appdata/bazarr"}}
	hs = newHarness(t, eng)
	body = hs.do("GET", "/apps/bazarr", "", as(allowed)).Body.String()
	for _, want := range []string{"Installed", `href="https://subs.example.org"`, "Download", "stack undo bazarr", at.Local().Format("2 Jan 2006"),
		`href="/apps/bazarr/undo"`, "Undo install", "/srv/appdata/bazarr", `href="https://dash.example.org" target="_blank"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the installed app's page doesn't show %q", want)
		}
	}
	if strings.Contains(body, "stack install bazarr") || strings.Contains(body, `action="/apps/bazarr/review"`) {
		t.Error("an installed app's page says to install it")
	}
	// An app the catalog doesn't have.
	w := hs.do("GET", "/apps/portainer", "", as(allowed))
	if w.Code != 404 || !strings.Contains(text(w), "isn't in the catalog") {
		t.Fatalf("an app not in the catalog: %d", w.Code)
	}
}

func TestWhenTheEngineIsDown(t *testing.T) {
	hs := newHarness(t, &fakeEngine{err: errors.New("the Store's engine isn't answering (systemctl status aurora-store): dial unix: no such file")})
	for _, path := range []string{"/", "/apps/bazarr"} {
		w := hs.do("GET", path, "", as(allowed))
		if w.Code != 503 || !strings.Contains(text(w), "engine isn't answering") || !strings.Contains(text(w), "systemctl status aurora-store") {
			t.Fatalf("%s: %d\n%s", path, w.Code, w.Body.String())
		}
	}
}

func TestStaticFiles(t *testing.T) {
	hs := newHarness(t, catalogEngine())
	for path, ctype := range map[string]string{
		"/static/style.css": "text/css; charset=utf-8",
		"/static/app.js":    "text/javascript; charset=utf-8",
		"/static/icon.svg":  "image/svg+xml",
		"/static/fonts/jetbrains-mono-latin-400-normal.woff2": "font/woff2",
		"/static/fonts/OFL-Outfit.txt":                        "text/plain; charset=utf-8",
	} {
		w := hs.do("GET", path, "", as(allowed))
		if w.Code != 200 || w.Header().Get("Content-Type") != ctype || w.Body.Len() == 0 {
			t.Errorf("%s: %d %q", path, w.Code, w.Header().Get("Content-Type"))
		}
	}
	for _, path := range []string{"/static/", "/static/fonts/", "/static/../page.go", "/static/fonts/../../page.go", "/static/nope.css"} {
		if w := hs.do("GET", path, "", as(allowed)); w.Code == 200 {
			t.Errorf("%s: 200", path)
		}
	}
	// Every font the style sheet names is there.
	css := string(hs.p.static["style.css"].body)
	for _, m := range regexp.MustCompile(`url\(/static/([^)]+)\)`).FindAllStringSubmatch(css, -1) {
		if _, ok := hs.p.static[m[1]]; !ok {
			t.Errorf("style.css names %s, which isn't there", m[1])
		}
	}
}

// The page's log lines name the method, path and status, never a name or
// a token.
func TestTheLogNamesNoOne(t *testing.T) {
	hs := newHarness(t, catalogEngine())
	tok := Token(testKey, allowed, noon)
	hs.do("GET", "/", "", as(allowed))
	hs.do("GET", "/?token="+tok, "", as(allowed))
	hs.do("GET", "/", "", as("intruder-name"))
	hs.do("POST", "/test-form", "token="+tok, as(allowed), "Origin: "+origin)
	hs.do("POST", "/test-form", "token=bad", as(allowed), "Origin: "+origin)
	hs.do("GET", "/api/summary?token="+tok, "", as("intruder-name"))
	if len(hs.logs) != 6 {
		t.Fatalf("log lines: %v", hs.logs)
	}
	for _, l := range hs.logs {
		for _, secret := range []string{allowed, "intruder", tok, "bad"} {
			if strings.Contains(l, secret) {
				t.Errorf("the log line %q names %q", l, secret)
			}
		}
	}
	if !strings.Contains(hs.logs[2], "refused: not-allowed") || !strings.Contains(hs.logs[4], "refused: token") {
		t.Errorf("refusals don't say why: %v", hs.logs)
	}
	// A path can't write a line of its own: it's quoted, whoever sends it.
	hs.logs = nil
	hs.do("GET", "/x%0AGET%20%2F%20200%201ms", "", as("intruder-name"))
	hs.do("GET", "/x%0D%0Afake", "", as(allowed))
	for _, l := range hs.logs {
		if strings.ContainsAny(l, "\r\n") || !strings.Contains(l, `"/x\n`) && !strings.Contains(l, `"/x\r\n`) {
			t.Errorf("the log line %q", l)
		}
	}
}

// When the engine says the page is off (Tinyauth has an OAuth or LDAP
// setting, or it can't tell), the page says so, with the setting's name.
func TestWhenTheEngineSaysThePageIsOff(t *testing.T) {
	msg := api.NotLocalError{Setting: "TINYAUTH_LDAP_ADDRESS"}.Error()
	hs := newHarness(t, &fakeEngine{err: &api.Error{Status: 503, Reason: api.ReasonPageOff, Message: msg}})
	for _, path := range []string{"/", "/apps/bazarr"} {
		w := hs.do("GET", path, "", as(allowed))
		if w.Code != 503 || !strings.Contains(text(w), "The Store page is switched off") || !strings.Contains(text(w), "TINYAUTH_LDAP_ADDRESS") ||
			!strings.Contains(text(w), "its next hourly check") || !strings.Contains(text(w), "systemctl restart aurora-store") {
			t.Fatalf("%s: %d\n%s", path, w.Code, text(w))
		}
		// Its one button tries again; the catalog would say the same.
		if !strings.Contains(w.Body.String(), `href="`+path+`">Try again`) || strings.Contains(w.Body.String(), "Back to the catalog") {
			t.Fatalf("%s: its buttons:\n%s", path, w.Body.String())
		}
	}
	// "Can't tell": the engine checks again every minute.
	hs = newHarness(t, &fakeEngine{err: &api.Error{Status: 503, Reason: api.ReasonPageOff, Message: "couldn't read Tinyauth's settings: exit status 1"}})
	w := hs.do("GET", "/apps/bazarr", "", as(allowed))
	if w.Code != 503 || !strings.Contains(text(w), "checks again every minute") || strings.Contains(text(w), "systemctl restart") {
		t.Fatalf("can't tell: %d\n%s", w.Code, text(w))
	}
}

// The page can ask the engine only what the Store invariant lists: the
// catalog, what's installed, the groups, the drafts, an op and the activity,
// a review, install or remove, a draft's review, install or discard, saving
// a tile's key, and (container updates 2.1) the update list, a check, one
// entry's update, Update all and a run; never recover, abandon, propose or
// apply-settings.
func TestThePageAsksTheEngineOnlyItsList(t *testing.T) {
	allowedMethods := map[string]bool{"Catalog": true, "Installed": true, "Groups": true, "Drafts": true, "Activity": true, "Op": true,
		"Review": true, "ReviewDraft": true, "Install": true, "InstallDraft": true, "Discard": true, "Remove": true, "SaveTileKey": true,
		"Updates": true, "CheckUpdates": true, "ApplyUpdate": true, "ApplyAll": true, "UpdateRun": true}
	e := reflect.TypeOf((*Engine)(nil)).Elem()
	for i := 0; i < e.NumMethod(); i++ {
		if m := e.Method(i).Name; !allowedMethods[m] {
			t.Errorf("the page's Engine has %s", m)
		}
	}
}

func TestSettings(t *testing.T) {
	key := strings.Repeat("ab", 32)
	good := "# a comment\n\ndomain=example.org\ndashboard = dash.example.org\nallow=tester\nallow=b.c@d, e-f\ntoken_key=" + key + "\n"
	s, err := ParseSettings([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if s.Domain != "example.org" || s.Dashboard != "dash.example.org" || strings.Join(s.Allow, " ") != "tester b.c@d e-f" || len(s.TokenKey) != 32 || s.Origin() != origin {
		t.Fatalf("%+v", s)
	}
	secretName := "hidden-name"
	for name, file := range map[string]string{
		"no domain":                 "allow=tester\ntoken_key=" + key,
		"a bad domain":              "domain=Example.org/x\nallow=tester\ntoken_key=" + key,
		"a bad dashboard":           "domain=example.org\ndashboard=http://x\nallow=tester\ntoken_key=" + key,
		"no name":                   "domain=example.org\ntoken_key=" + key,
		"an empty name":             "domain=example.org\nallow=\ntoken_key=" + key,
		"a name with space":         "domain=example.org\nallow=" + secretName + " x\ntoken_key=" + key,
		"a name over 64":            "domain=example.org\nallow=" + secretName + strings.Repeat("x", 60) + "\ntoken_key=" + key,
		"no key":                    "domain=example.org\nallow=tester",
		"a short key":               "domain=example.org\nallow=tester\ntoken_key=" + strings.Repeat("ab", 31),
		"a key not hex":             "domain=example.org\nallow=tester\ntoken_key=" + strings.Repeat("zz", 32),
		"a setting it doesn't know": "domain=example.org\nallow=tester\ntoken_key=" + key + "\n" + secretName + "=1",
		"domain twice":              "domain=example.org\ndomain=example.org\nallow=tester\ntoken_key=" + key,
		"a line without =":          "domain=example.org\nallow=tester\ntoken_key=" + key + "\n" + secretName,
	} {
		_, err := ParseSettings([]byte(file))
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if strings.Contains(err.Error(), secretName) || strings.Contains(err.Error(), "abab") || strings.Contains(err.Error(), "zzzz") {
			t.Errorf("%s: the error shows a value: %v", name, err)
		}
	}
	// A Page with settings that are wrong doesn't start.
	p := &Page{Settings: Settings{Domain: "example.org", TokenKey: testKey}, Engine: &fakeEngine{}}
	if _, err := p.Handler(); err == nil {
		t.Fatal("a page nobody may use started")
	}
}
