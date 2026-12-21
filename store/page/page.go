// Package page is the Store page (aurora-store-page): the Store's web page at
// store.<domain>, behind Caddy and Tinyauth. It runs as its own system user,
// listens only on a Unix socket that Caddy alone can open, and asks the
// engine only what the Store invariant allows (Engine).
//
// Every request passes the same checks, in this order, before any route:
//
//  1. Every response says it may not be framed (frame-ancestors 'none' and
//     X-Frame-Options: DENY) and carries a strict Content-Security-Policy.
//  2. Who: the request must carry exactly one Remote-User (which Caddy copies
//     from Tinyauth, having removed whatever the browser sent) naming one of
//     the settings' allowed names, and no Remote-Sub or Remote-Groups (sent
//     only for OAuth and LDAP logins, which could carry the same name).
//     Anything else is a 403, static files included. The one exception is
//     the dashboard tile's GET /api/summary (summary.go), exactly that path
//     (HEAD too, the same, since Go's mux serves a GET route's HEAD): two
//     counts, public by choice, which the route serves without Tinyauth.
//  3. Forms: any method but GET and HEAD needs the page's own Origin and a
//     token for the signed-in name and the day (Token), today's or
//     yesterday's. A GET never changes anything.
package page

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// Page serves the Store page.
type Page struct {
	Settings Settings
	Engine   Engine
	Now      func() time.Time     // nil: time.Now
	Log      func(string, ...any) // request lines: method, path, status; never a name or a token
	extra    func(*http.ServeMux) // tests add routes here
	pages    map[string]*template.Template
	static   map[string]staticFile
	version  string // of the static files, for their URLs
	refused  *template.Template
	bareCSS  template.CSS // the refusal page's own styles (it can't load the page's)
	bareHash string       // their hash, for its Content-Security-Policy
	summary  summaryCache // the tile's counts, kept summaryTTL
	sumLog   summaryLog   // the tile's requests, logged at most once a minute
	zones    zoneCache    // the stack's time zone, kept zoneTTL
}

type staticFile struct {
	body  []byte
	ctype string
}

// ReferrerPolicy is the page's, in its header and its pages' <meta>: a
// browser then sends the page's Origin with its own forms, and other sites
// get no Referer.
const ReferrerPolicy = "same-origin"

// CSP is every page's Content-Security-Policy: nothing but the page's own
// styles, script, fonts and forms, and no framing.
const CSP = "default-src 'none'; style-src 'self'; script-src 'self'; font-src 'self'; img-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"

// Token is the form token for name on day: an HMAC of both with the
// settings' key, so it's good for one name, and for a day and the next.
func Token(key []byte, name string, day time.Time) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte("aurora-store-page form token v1\x00" + name + "\x00" + day.UTC().Format("2006-01-02")))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (p *Page) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// tokenOK takes today's token (UTC) or yesterday's, so a form left open
// past midnight still works.
func (p *Page) tokenOK(name, tok string) bool {
	if tok == "" {
		return false
	}
	now := p.now()
	for _, day := range []time.Time{now, now.Add(-24 * time.Hour)} {
		if hmac.Equal([]byte(tok), []byte(Token(p.Settings.TokenKey, name, day))) {
			return true
		}
	}
	return false
}

func (p *Page) logf(format string, args ...any) {
	if p.Log != nil {
		p.Log(format, args...)
	}
}

// Handler is the page: the checks, then its routes.
func (p *Page) Handler() (http.Handler, error) {
	if err := p.load(); err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", p.catalog)
	mux.HandleFunc("GET /installed", p.installedList)
	mux.HandleFunc("GET /activity", p.activityList)
	mux.HandleFunc("GET /updates", p.updatesPage)
	mux.HandleFunc("POST /updates/check", p.checkUpdates)
	mux.HandleFunc("GET /updates/check/status", p.updateStatus)
	mux.HandleFunc("POST /updates/apply", p.applyUpdate)
	mux.HandleFunc("POST /updates/apply-all", p.applyAll)
	mux.HandleFunc("GET /updates/runs/{run}", p.updateRunPage)
	mux.HandleFunc("GET /updates/runs/{run}/status", p.updateRunStatus)
	mux.HandleFunc("GET /apps/{id}", p.app)
	mux.HandleFunc("POST /apps/{id}/review", p.review)
	mux.HandleFunc("POST /apps/{id}/install", p.install)
	mux.HandleFunc("GET /apps/{id}/undo", p.undoConfirm)
	mux.HandleFunc("POST /apps/{id}/remove", p.remove)
	mux.HandleFunc("POST /apps/{id}/tilekey", p.tileKey)
	mux.HandleFunc("GET /apps/{id}/ops/{op}", p.opPage)
	mux.HandleFunc("GET /apps/{id}/ops/{op}/status", p.opStatusJSON)
	mux.HandleFunc("GET /drafts/{draft}", p.draft)
	mux.HandleFunc("POST /drafts/{draft}/review", p.reviewDraft)
	mux.HandleFunc("POST /drafts/{draft}/install", p.installDraft)
	mux.HandleFunc("POST /drafts/{draft}/discard", p.discardDraft)
	mux.HandleFunc("GET /static/{file...}", p.staticFile)
	mux.HandleFunc("/", p.notFound)
	if p.extra != nil {
		p.extra(mux)
	}
	return p.checks(mux), nil
}

type ctxKey struct{}

// signedIn is the allowed name the checks let through.
func signedIn(r *http.Request) string {
	name, _ := r.Context().Value(ctxKey{}).(string)
	return name
}

// statusWriter keeps the status, for the request's log line.
type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.code == 0 {
		w.code = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// checks runs every request through the headers, who and forms checks.
func (p *Page) checks(next http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		start := time.Now()
		w := &statusWriter{ResponseWriter: rw}
		reason := ""
		summary, read := false, false
		defer func() {
			// The path only (quoted, so a request can't write a line of its
			// own): no query, no name, no token.
			line := fmt.Sprintf("%s %q %d %s", r.Method, r.URL.Path, w.code, time.Since(start).Round(time.Millisecond))
			if reason != "" {
				line += " refused: " + reason
			}
			if summary {
				p.logSummary(line, read, w.code) // at most once a minute, but for a read or a failure
				return
			}
			p.logf("%s", line)
		}()

		h := w.Header()
		h.Set("Content-Security-Policy", CSP)
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		// same-origin, never no-referrer: under no-referrer a browser sends
		// "Origin: null" with a form POST, even to the page itself, and
		// formCheck refuses every form (the 2.2 deploy found it). Other
		// sites still get no Referer: same-origin sends one only here.
		h.Set("Referrer-Policy", ReferrerPolicy)
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")

		// The dashboard tile's counts: the one request answered without a
		// name, served here and by no route of the mux, so nothing else can
		// be reached this way.
		if summaryRequest(r) {
			summary = true
			read = p.serveSummary(w, r)
			return
		}
		name, why := p.who(r)
		if why != "" {
			reason = why
			p.refuse(w, why, r.Header.Get("Remote-User"))
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if why := p.formCheck(w, r, name); why != "" {
				reason = why
				p.refuse(w, why, "")
				return
			}
		}
		ctx := context.WithValue(r.Context(), ctxKey{}, name)
		ctx = context.WithValue(ctx, readsKey{}, &reads{})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// reads keeps what a request has read from the engine that another part of
// the same request reads again: the activity (the running op, the nav's
// count).
type reads struct {
	mu       sync.Mutex
	done     bool
	activity []engine.Op
	err      error
}

type readsKey struct{}

// activity is the engine's recent ops, newest first, read once a request.
func (p *Page) activity(ctx context.Context) ([]engine.Op, error) {
	rd, _ := ctx.Value(readsKey{}).(*reads)
	if rd == nil {
		return p.Engine.Activity(ctx)
	}
	rd.mu.Lock()
	defer rd.mu.Unlock()
	if !rd.done {
		rd.activity, rd.err = p.Engine.Activity(ctx)
		rd.done = true
	}
	return rd.activity, rd.err
}

// who checks who is asking, from the headers Caddy copied from Tinyauth. It
// returns the name, or why it's refused.
func (p *Page) who(r *http.Request) (string, string) {
	if _, ok := r.Header["Remote-Sub"]; ok {
		return "", "oauth"
	}
	if _, ok := r.Header["Remote-Groups"]; ok {
		return "", "groups"
	}
	users := r.Header.Values("Remote-User")
	switch {
	case len(users) == 0 || users[0] == "":
		return "", "no-name"
	case len(users) > 1:
		return "", "two-names"
	case !p.Settings.Allowed(users[0]):
		return "", "not-allowed"
	}
	return users[0], ""
}

// formCheck checks a request that could change something: it must come
// from the page itself (its Origin, and Sec-Fetch-Site when the browser
// sends one) with the token for the signed-in name, in the X-Store-Token
// header or the form's "token" field.
func (p *Page) formCheck(w http.ResponseWriter, r *http.Request, name string) string {
	if o := r.Header.Values("Origin"); len(o) != 1 || o[0] != p.Settings.Origin() {
		return "origin"
	}
	if s := r.Header.Get("Sec-Fetch-Site"); s != "" && s != "same-origin" {
		return "fetch-site"
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	// PostFormValue discards parsing errors and caches partial results.
	// An incomplete Update all request must never submit a partial list.
	if strings.HasPrefix(r.URL.Path, "/updates/") && r.ParseForm() != nil {
		return "invalid-update"
	}
	tok := r.Header.Get("X-Store-Token")
	if tok == "" {
		tok = r.PostFormValue("token")
	}
	if !p.tokenOK(name, tok) {
		return "token"
	}
	return ""
}

// ---- views ---------------------------------------------------------------

// view is what every page's template gets.
type view struct {
	Title     string
	Name      string    // the signed-in name
	Token     string    // the forms' token, for the page's scripts and forms
	Static    string    // the static files' version
	Dashboard string    // the dashboard's URL, or ""
	Nav       navCounts // the nav's counts
	Current   string    // the nav entry this page is under
	Domain    string    // the stack's domain: an app's address is <subdomain>.<Domain>
	Zone      zone      // the stack's time zone, which every time on the page is shown in

	Apps    []appView
	App     *appView
	Problem *problem

	Installed []installedView // the Installed tab's apps
	Activity  []activityView  // the Activity tab's ops
	Updates   *updatesView
	UpdateRun *engine.Run

	Drafts  []draftCard   // the catalog's waiting drafts, newest first
	Draft   *draftPage    // a draft's page: its proposer's words and its choices
	Form    *settingsForm // an app's settings, before an install
	Review  *reviewView   // what an install would do
	Notices []notice      // an op running, one that needs the server, a refusal
	Locked  bool          // an op runs or needs the server: nothing new starts
	Undo    *undoView     // what an undo takes out and keeps
	Op      *opView       // an op's steps and log

	// PasswordError is why the first admin's password typed with an
	// install was refused; the field is drawn empty again.
	PasswordError string
	// TileKeyError is why a tile key was refused; the field is drawn empty.
	TileKeyError string

	// quiet: render asks the engine nothing more for the nav (the 504
	// screen: the engine has just not answered, and asking again could keep
	// the screen waiting as long).
	quiet bool
}

// navCounts are the nav's counts: the catalog's apps, the apps installed,
// and the recent ops the Activity tab lists (-1: unknown, not shown).
type navCounts struct {
	Catalog, Installed, Activity int
}

var noCounts = navCounts{-1, -1, -1}

// appView is one catalog app as the page shows it.
type appView struct {
	ID, Name, Summary, Image string
	// DraftID is set for a draft (drafts.go): its draft id, which its forms
	// name in place of its App ID.
	DraftID string
	// Desktop is set for a desktop draft (desktop drafts, step 1.2), from
	// its draft as the engine lists it: its own login is then none, not
	// unknown. An installed draft the engine no longer lists has it unset.
	Desktop bool
	// PageURL is its page: /apps/<id> for a catalog app or an installed
	// draft, /drafts/<draft id> for a draft that isn't installed ("" for
	// one the engine no longer lists).
	PageURL      string
	Group        string // its dashboard group: the install's, else its default
	Badge, Tone  string // its initials and colour
	Login        string // "none" or "own"
	Installed    bool
	Address      string // https://<subdomain>.<domain>: the install's, else the default
	Host         string // the address without https://
	Kuma         bool
	InstalledAt  time.Time
	AppData      string // its settings folder, once installed
	InstallOp    string // the install's journal ID, once installed (an undo names it)
	Defaults     catalog.Settings
	Notes, Risks []string
	Search       string // what the catalog's search matches
	// TileKey, for an app whose tile's key is typed here, says where to
	// make it; Tile says its tile shows numbers (its key is saved).
	TileKey string
	Tile    bool
	Admin   string // its first admin's login, for an app that makes one from its settings
	// AdminFile is its login file, in its settings folder, for a users-file
	// login (Dozzle's users.yml): the engine writes it, with the password's
	// bcrypt hash.
	AdminFile string
	// AdminOther, once installed, says its first admin may be another
	// account than Admin (the engine's AdminOther): the journal doesn't vouch
	// for an admin a Store install made in its database. The Installed panel
	// then names Admin only as what the Store would have made.
	AdminOther bool
	Schedule   string // its schedule in words, for an app that has one
}

type problem struct {
	Code     int
	Kind     string // a word or two after the code
	Title    string
	Message  string
	Detail   string // the engine's own words, when it gave some
	Hint     string // a command to run on the server
	HintSays string // the words before it
	Back     string // where its first button goes ("": none)
	BackText string
	Alone    bool // no "Back to the catalog": the catalog would say the same
}

// badges are the apps' initials and colours, as the mockups show them; an
// app not listed gets its first letter and next consonant.
var badges = map[string][2]string{
	"bazarr":            {"BZ", "purple"},
	"speedtest-tracker": {"SP", "teal"},
	"dozzle":            {"DZ", "amber"},
}

var tones = []string{"teal", "blue", "purple", "amber"}

func badge(a api.CatalogApp, i int) (string, string) {
	if b, ok := badges[a.ID]; ok {
		return b[0], b[1]
	}
	name := strings.ToUpper(a.Name)
	out := ""
	for _, r := range name {
		if r < 'A' || r > 'Z' {
			continue
		}
		if out == "" {
			out = string(r)
			continue
		}
		if !strings.ContainsRune("AEIOU", r) {
			out += string(r)
			break
		}
	}
	if len(out) < 2 && len(name) > 1 {
		out = name[:2]
	}
	return out, tones[i%len(tones)]
}

func (p *Page) base(r *http.Request, title string) view {
	v := view{Title: title, Name: signedIn(r), Static: p.version, Nav: noCounts, Domain: p.Settings.Domain}
	v.Token = Token(p.Settings.TokenKey, v.Name, p.now())
	if p.Settings.Dashboard != "" {
		v.Dashboard = "https://" + p.Settings.Dashboard
	}
	return v
}

// apps reads the catalog and what's installed, as the page shows them: the
// catalog's apps, the engine's installed records, and the nav's counts of
// both (its activity count is render's).
func (p *Page) apps(ctx context.Context) ([]appView, []api.InstalledApp, navCounts, error) {
	cat, err := p.Engine.Catalog(ctx)
	if err != nil {
		return nil, nil, noCounts, err
	}
	recs, err := p.Engine.Installed(ctx)
	if err != nil {
		return nil, nil, noCounts, err
	}
	installed := map[string]api.InstalledApp{}
	for _, r := range recs {
		installed[r.App] = r
	}
	out := make([]appView, 0, len(cat))
	for i, a := range cat {
		v := appView{ID: a.ID, PageURL: "/apps/" + a.ID, Name: a.Name, Summary: a.Summary, Image: a.Image, Login: a.Login,
			Group: a.Defaults.Group, Kuma: a.Defaults.Kuma, Defaults: a.Defaults, Notes: a.Notes, Risks: a.Risks,
			TileKey: a.TileKey, Admin: a.Admin, AdminFile: a.AdminFile, Schedule: a.Schedule}
		v.Badge, v.Tone = badge(a, i)
		sub := a.Defaults.Subdomain
		if rec, ok := installed[a.ID]; ok && a.Installed {
			v.Installed = true
			v.Group, v.Kuma, v.InstalledAt, v.AppData, v.InstallOp = rec.Settings.Group, rec.Settings.Kuma, rec.Installed, rec.AppData, rec.Op
			v.Tile, v.AdminOther = rec.Tile, rec.AdminOther
			sub = rec.Settings.Subdomain
		}
		v.Host = sub + "." + p.Settings.Domain
		v.Address = "https://" + v.Host
		v.Search = strings.ToLower(strings.Join([]string{a.Name, a.ID, a.Summary, v.Group}, " "))
		out = append(out, v)
	}
	return out, recs, navCounts{Catalog: len(cat), Installed: len(recs), Activity: -1}, nil
}

func (p *Page) catalog(w http.ResponseWriter, r *http.Request) {
	v := p.base(r, "Catalog")
	v.Current = "catalog"
	apps, _, nav, err := p.apps(r.Context())
	if err != nil {
		p.engineDown(w, r, err)
		return
	}
	v.Apps, v.Nav = apps, nav
	drafts, n := p.waitingDrafts(r.Context())
	v.Drafts = drafts
	if n != nil {
		v.Notices = append(v.Notices, *n)
	}
	if len(drafts) > 0 {
		v.Zone = p.zone(r.Context()) // their dates
	}
	p.render(w, r, http.StatusOK, "catalog", v)
}

// notFound asks the engine nothing (a path that isn't there needn't), so
// its nav has no counts.
func (p *Page) notFound(w http.ResponseWriter, r *http.Request) {
	v := p.base(r, "Not found")
	v.Problem = &problem{Code: 404, Kind: "Not found", Title: "There's no page here", Message: "The Store page has the catalog, its drafts, what's installed, the activity, each app's page and its installs and undos; nothing else lives at this address."}
	p.render(w, r, http.StatusNotFound, "problem", v)
}

// logEngine logs an engine error: its status and reason only, never its
// words, which can quote the server's files.
func (p *Page) logEngine(err error) {
	var ae *api.Error
	if errors.As(err, &ae) {
		p.logf("engine: %d %s", ae.Status, ae.Reason)
		return
	}
	p.logf("engine: %q", err.Error()) // the page's own: no answer from the socket
}

// notLocalPrefix starts the engine's message for an OAuth or LDAP setting
// found (api.NotLocalError); any other page_off is "can't tell".
var notLocalPrefix = strings.SplitN(api.NotLocalError{}.Error(), "(", 2)[0]

// again is where a problem screen's "Try again" goes: the same page for a
// GET, the app's (or the catalog) for a form, which isn't sent again.
func again(r *http.Request) string {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return r.URL.EscapedPath()
	}
	if id := r.PathValue("id"); id != "" {
		return "/apps/" + url.PathEscape(id)
	}
	if d := r.PathValue("draft"); engine.ValidDraftID(d) {
		return "/drafts/" + d
	}
	if strings.HasPrefix(r.URL.Path, "/updates/") {
		return "/updates"
	}
	return "/"
}

func (p *Page) engineDown(w http.ResponseWriter, r *http.Request, err error) {
	p.logEngine(err)
	var ae *api.Error
	if errors.As(err, &ae) && ae.Reason == api.ReasonPageOff {
		// The engine checks Tinyauth's settings at its start, every hour
		// (every minute while it can't tell) and right before a page install,
		// remove, discard, tile key, update check, update or Update all, and
		// answers the page nothing while one
		// is an OAuth or LDAP setting, or it can't tell.
		v := p.base(r, "The Store page is off")
		v.Problem = &problem{Code: 503, Kind: "Switched off", Title: "The Store page is switched off",
			Message: "The engine checks Tinyauth's settings before it answers this page, and it takes local Tinyauth users only, since an OAuth or LDAP login could carry the same name. Until that's so, the page shows nothing. Nothing was changed.",
			Detail:  ae.Message, Back: again(r), BackText: "Try again", Alone: true}
		if strings.HasPrefix(ae.Message, notLocalPrefix) {
			v.Problem.HintSays, v.Problem.Hint = "Once that setting is out of Tinyauth, the engine sees it at its next hourly check, or at once after", "systemctl restart aurora-store"
		} else {
			v.Problem.HintSays, v.Problem.Hint = "The engine couldn't tell, so it checks again every minute, and this page comes back once it can. To see why, on the server", "journalctl -u aurora-store -n 20"
		}
		p.render(w, r, http.StatusServiceUnavailable, "problem", v)
		return
	}
	v := p.base(r, "The engine isn't answering")
	detail := err.Error()
	if ae != nil {
		detail = "" // its words stay on the server (journalctl -u aurora-store)
	}
	v.Problem = &problem{Code: 503, Kind: "Engine down", Title: "The Store's engine isn't answering",
		Message: "The page asks the engine for the catalog, and it didn't answer. Nothing was changed.",
		Detail:  detail, Hint: "systemctl status aurora-store", HintSays: "To see why, on the server",
		Back: again(r), BackText: "Try again", Alone: true}
	p.render(w, r, http.StatusServiceUnavailable, "problem", v)
}

// render draws a page. A page that has read the catalog shows the nav's
// counts: the activity's is read here when the page hasn't read it already
// (unknown, and left out, if the engine doesn't answer that).
func (p *Page) render(w http.ResponseWriter, r *http.Request, code int, name string, v view) {
	if v.Nav.Catalog >= 0 && v.Nav.Activity < 0 && !v.quiet {
		if ops, err := p.activity(r.Context()); err == nil {
			v.Nav.Activity = len(ops)
		}
	}
	if timed[name] && !v.quiet {
		v.Zone = p.zone(r.Context())
	}
	t := p.pages[name]
	var b strings.Builder
	if err := t.ExecuteTemplate(&b, "layout", v); err != nil {
		p.logf("template %s: %v", name, err)
		http.Error(w, "the page couldn't be drawn", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write([]byte(b.String()))
}

// timed are the pages that show a time, so render reads the zone for them.
var timed = map[string]bool{"installed": true, "activity": true, "app": true, "undo": true, "op": true, "draft": true, "updates": true, "update-run": true}

// refusal is what a 403 says, by reason.
type refusal struct {
	Title, Message string
	Name           string // the name Tinyauth sent, when it's not on the list
	Back           bool   // offer the way back to the Store (a form's refusal)
	CSS            template.CSS
}

func (p *Page) refuse(w http.ResponseWriter, why, name string) {
	var v refusal
	switch why {
	case "not-allowed":
		v = refusal{Title: "This sign-in can't use the Store",
			Message: "The Store page installs containers on the server, so it answers only the Tinyauth names in its settings, and this isn't one of them.",
			Name:    name}
		if len(v.Name) > 64 {
			v.Name = v.Name[:64] + "…"
		}
	case "oauth", "groups":
		v = refusal{Title: "This sign-in can't use the Store",
			Message: "This sign-in came through OAuth or LDAP. The Store page takes local Tinyauth users only, since another kind of login could carry the same name."}
	case "origin", "fetch-site":
		v = refusal{Title: "That form didn't come from the Store",
			Message: "The Store page only takes forms sent from its own pages. Nothing was changed.", Back: true}
	case "invalid-update":
		v = refusal{Title: "Invalid update request", Message: "Reload the Updates tab and choose the apps again.", Back: true}
	case "token":
		v = refusal{Title: "That form is out of date",
			Message: "Its token is missing, or more than a day old. Nothing was changed: go back to the Store, reload the page and try again.", Back: true}
	default: // no-name, two-names
		v = refusal{Title: "Tinyauth didn't say who you are",
			Message: "The Store page answers only through Tinyauth, signed in as one of the names in its settings."}
	}
	v.CSS = p.bareCSS
	var b strings.Builder
	if err := p.refused.Execute(&b, v); err != nil {
		p.logf("template refused: %v", err)
		http.Error(w, "refused", http.StatusForbidden)
		return
	}
	// The refusal carries its own styles (a refused request gets no static
	// files), allowed by their hash and nothing else.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src '"+p.bareHash+"'; font-src data:; form-action 'none'; base-uri 'none'; frame-ancestors 'none'")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte(b.String()))
}

// sentence starts s with a capital letter: the engine's errors start with a
// small one, to read well after a colon.
func sentence(s string) string {
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// ---- static files and templates --------------------------------------------

var ctypes = map[string]string{
	".css":   "text/css; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".woff2": "font/woff2",
	".svg":   "image/svg+xml",
	".txt":   "text/plain; charset=utf-8",
}

func (p *Page) staticFile(w http.ResponseWriter, r *http.Request) {
	f, ok := p.static[r.PathValue("file")]
	if !ok {
		p.notFound(w, r)
		return
	}
	w.Header().Set("Content-Type", f.ctype)
	w.Header().Set("Cache-Control", "private, max-age=86400")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(f.body)
}

// load reads the templates and static files once.
func (p *Page) load() error {
	if p.pages != nil {
		return nil
	}
	if p.Engine == nil {
		return fmt.Errorf("the page needs the engine")
	}
	if err := p.Settings.Check(); err != nil {
		return fmt.Errorf("settings: %v", err)
	}
	p.static = map[string]staticFile{}
	sum := sha256.New()
	var names []string
	err := fs.WalkDir(staticFS, "static", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		names = append(names, name)
		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(names)
	for _, name := range names {
		b, err := staticFS.ReadFile(name)
		if err != nil {
			return err
		}
		ctype, ok := ctypes[path.Ext(name)]
		if !ok {
			return fmt.Errorf("static file %s: no content type for it", name)
		}
		p.static[strings.TrimPrefix(name, "static/")] = staticFile{b, ctype}
		sum.Write([]byte(name))
		sum.Write(b)
	}
	p.version = fmt.Sprintf("%x", sum.Sum(nil))[:12]

	funcs := template.FuncMap{
		"plural": func(n int, one, many string) string {
			if n == 1 {
				return one
			}
			return many
		},
		"sentence":     sentence,
		"inc":          func(i int) int { return i + 1 },
		"updateOpLink": updateOpLink,
		"runProgress":  runProgress,
		"args":         func(v ...any) []any { return v },
	}
	p.pages = map[string]*template.Template{}
	for _, name := range []string{"catalog", "installed", "activity", "app", "draft", "undo", "op", "problem", "updates", "update-run"} {
		t, err := template.New(name).Funcs(funcs).ParseFS(templateFS, "templates/layout.html", "templates/icons.html", "templates/parts.html", "templates/forms.html", "templates/"+name+".html")
		if err != nil {
			return err
		}
		p.pages[name] = t
	}
	p.refused, err = template.New("refused.html").Funcs(funcs).ParseFS(templateFS, "templates/refused.html", "templates/icons.html")
	if err != nil {
		return err
	}
	css, err := bareStyles()
	if err != nil {
		return err
	}
	p.bareCSS = template.CSS(css)
	h := sha256.Sum256([]byte(css))
	p.bareHash = "sha256-" + base64.StdEncoding.EncodeToString(h[:])
	return nil
}

// bareStyles are the refusal page's styles: refused.css, with the two
// fonts it uses inlined (a refused request can't fetch the page's own).
func bareStyles() (string, error) {
	css, err := staticFS.ReadFile("static/refused.css")
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, f := range []struct{ family, file, weight string }{
		{"Orbitron", "orbitron-latin-600-normal.woff2", "600"},
		{"Outfit", "outfit-latin-400-normal.woff2", "400"},
	} {
		font, err := staticFS.ReadFile("static/fonts/" + f.file)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "@font-face{font-family:'%s';font-style:normal;font-weight:%s;font-display:swap;src:url(data:font/woff2;base64,%s) format('woff2')}\n",
			f.family, f.weight, base64.StdEncoding.EncodeToString(font))
	}
	b.Write(css)
	return b.String(), nil
}
