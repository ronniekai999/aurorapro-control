// Package api is the engine's socket API, for the stack command and the
// Store page: JSON over HTTP on a Unix socket. What a caller can send is an
// app ID from the catalog and its Settings; a waiting draft's id with its
// Settings and two Choices, to review it, to install it (the page only), or
// to discard it; an installed draft's App ID, to undo it; or a draft to propose
// (catalog.Draft, which the engine checks and builds the app from itself):
// root on this socket, the proposer on its own (propose.go). Everything else
// is the engine's.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/engine"
	"github.com/ronniekai999/aurorapro-control/store/render"
	"github.com/ronniekai999/aurorapro-control/store/stack"
)

// CatalogApp is one app as the catalog lists it.
type CatalogApp struct {
	ID        string           `json:"id"`
	Name      string           `json:"name"`
	Summary   string           `json:"summary"`
	Image     string           `json:"image"`
	Login     string           `json:"login"`
	Defaults  catalog.Settings `json:"defaults"`
	Notes     []string         `json:"notes"`
	Risks     []string         `json:"risks"`
	Installed bool             `json:"installed"`
	// TileKey, for an app whose tile's key is typed on the Store page, says
	// where to make it ("" for any other app).
	TileKey string `json:"tile_key,omitempty"`
	// Admin is the login its first admin account has, for an app that makes
	// one from its settings ("" for any other).
	Admin string `json:"admin,omitempty"`
	// AdminFile is the login file the engine writes in its settings folder,
	// for a users-file login (catalog FirstLogin.Users: Dozzle's users.yml).
	AdminFile string `json:"admin_file,omitempty"`
	// Schedule is its schedule in words ("" for none).
	Schedule string `json:"schedule,omitempty"`
}

// Request is a review, install or remove request.
type Request struct {
	App      string            `json:"app"`
	Settings *catalog.Settings `json:"settings,omitempty"` // nil: the app's defaults
	Hash     string            `json:"hash,omitempty"`     // install: the review's
	// Draft names a waiting draft to review or install, by its draft id, in
	// place of App; Choices are Ronnie's two choices for it (nil: both off).
	// Only a review or an install takes them, and only the page installs a
	// draft.
	Draft   string           `json:"draft,omitempty"`
	Choices *catalog.Choices `json:"choices,omitempty"`
	// User is the Tinyauth name of the person signed in to the Store page,
	// passed by the page for the record only (engine.Who). An install, remove
	// or discard from the page must carry one. Root's requests (the command
	// line) are root's: a name in one is checked but not recorded.
	User string `json:"user,omitempty"`
	// Password is an install's first admin's password, typed at install,
	// for an app whose review asks for it (engine.FirstAdmin); never in a
	// review or a remove. The engine writes it into the app's .env only.
	Password string `json:"password,omitempty"`
}

// TileKeyRequest saves the key an installed app's tile needs, typed on the
// Store page (engine.SaveTileKey).
type TileKeyRequest struct {
	App  string `json:"app"`
	Key  string `json:"key"`
	User string `json:"user,omitempty"` // as Request's: the page must name who is signed in
}

// Started is the answer to an install or remove: the op runs on.
type Started struct {
	Op string `json:"op"`
}

// OpStatus is an op with its log.
type OpStatus struct {
	engine.Op
	Log []string `json:"log"`
}

// Groups lists the dashboard groups an app may join, with the stack's time
// zone (STACK_TZ), which the page shows its times in ("" when the stack's
// settings can't be read).
type Groups struct {
	Groups   []string `json:"groups"`
	TimeZone string   `json:"time_zone,omitempty"`
}

// Server serves the API for one engine.
type Server struct {
	Engine *engine.Engine
	Ctx    context.Context // the engine's lifetime: ops run on it, not on requests
	Logs   *LogBook

	// Peer says who is on the other end of a request's connection: its uid.
	// nil reads what ConnContext stored for the connection (SO_PEERCRED),
	// which is how the engine runs; tests set their own.
	Peer func(r *http.Request) (uid int, err error)
	// PageUID is the Store page's uid (aurora-store-page's): besides root,
	// the only caller the engine answers, and only on the page's routes.
	// 0 or less: there's no page, and every caller but root is refused.
	PageUID int
	// Gate is the last check of Tinyauth's settings: while it's closed (or
	// nil), the page's routes answer the page 503 with ReasonPageOff.
	Gate *Gate

	// runAll runs an Update all run: the engine's UpdateAll, or a test's.
	runAll func(ctx context.Context, list []engine.RunEntry, by engine.Who, hooks engine.RunHooks) (engine.Run, error)
	// beforeSelect, for tests, runs between an op's goroutine starting and
	// start() reading its channels (nil: nothing).
	beforeSelect func()

	wg      sync.WaitGroup
	mu      sync.Mutex
	running map[string]bool // ops whose goroutine hasn't returned (the engine still holds its lock)
	// recovered is the last recover's start, end and problems, kept in
	// memory until the next (GET /v1/recover).
	recovered RecoverStatus

	// journalRead, when set, runs right after a read of the journal and
	// before the second look at the held ops (heldAround): tests start an op
	// there.
	journalRead func()
}

// Wait waits for running ops to end.
func (s *Server) Wait() { s.wg.Wait() }

// route is one API route. page says whether the Store page may call it.
type route struct {
	pattern string
	page    bool
	h       http.HandlerFunc
}

// routes are the API's routes. The socket is root:aurora-store 0660, so
// root and the Store page (in the aurora-store group) can open it; root (uid
// 0: the command line and the stack command) may call every route, the page
// (PageUID) only the ones marked for it, the Store invariant's list, and any
// other caller none. A route added here is root's until it's marked.
func (s *Server) routes() []route {
	return []route{
		{"GET /v1/catalog", true, s.catalog},
		{"GET /v1/groups", true, s.groups},
		{"GET /v1/installed", true, s.installed},
		{"POST /v1/review", true, s.review},
		{"POST /v1/install", true, s.install},
		{"POST /v1/remove", true, s.remove},
		{"POST /v1/tilekey", true, s.tileKey},
		{"GET /v1/ops/{id}", true, s.op},
		{"GET /v1/activity", true, s.activity},
		{"POST /v1/recover", false, s.recover}, // the command line's; the page never offers it
		{"POST /v1/abandon", false, s.abandon}, // likewise
		{"POST /v1/propose", false, s.propose}, // root's; Lumi's comes over the proposer's socket (propose.go)
		{"GET /v1/drafts", true, s.drafts},     // the page lists the waiting ones (Store drafts 1.6)
		{"POST /v1/discard", true, s.discard},  // the page's Discard (Store drafts 1.7)
		{"GET /v1/updates", true, s.updates},
		{"POST /v1/updates/check", true, s.checkUpdates},
		{"POST /v1/updates/apply", true, s.applyUpdate},
		{"POST /v1/updates/apply-settings", false, s.applySettings},
		{"POST /v1/update-all", true, s.updateAll},
		{"GET /v1/recover", false, s.lastRecover}, // the last recover's start, end and problems
	}
}

// Handler is the API's routes, each behind the caller check.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, rt := range s.routes() {
		mux.HandleFunc(rt.pattern, s.guard(rt))
	}
	return mux
}

type callerKey struct{}

// guard answers a route only to a caller allowed it: root, or the page on
// its routes while the Tinyauth gate is open. A caller the engine can't
// identify, or any other, gets nothing.
func (s *Server) guard(rt route) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		uid, err := s.peer(r)
		switch {
		case err != nil || uid < 0:
			fail(w, 403, errors.New("the engine couldn't tell who is asking, so it doesn't answer"))
			return
		case uid == 0:
		case s.PageUID <= 0 || uid != s.PageUID:
			fail(w, 403, errors.New("the engine answers root and the Store page only"))
			return
		case !rt.page:
			fail(w, 403, errors.New("only root can do that (aurora-store, on the server)"))
			return
		default:
			w = pageResponse{ResponseWriter: w, stateDir: s.Engine.StateDir}
			if err := s.Gate.Err(); err != nil {
				reply(w, 503, apiError{Error: err.Error(), Reason: ReasonPageOff})
				return
			}
		}
		rt.h(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, uid)))
	}
}

func (s *Server) peer(r *http.Request) (int, error) {
	if s.Peer != nil {
		return s.Peer(r)
	}
	p, ok := r.Context().Value(peerKey{}).(peerInfo)
	if !ok {
		return -1, errors.New("no peer for this connection (the server needs api.ConnContext)")
	}
	return p.uid, p.err
}

type peerKey struct{}

type peerInfo struct {
	uid int
	err error
}

// ConnContext reads each connection's peer when it is accepted, for the
// caller check: set it as the http.Server's ConnContext.
func ConnContext(ctx context.Context, c net.Conn) context.Context {
	uid, err := PeerUID(c)
	return context.WithValue(ctx, peerKey{}, peerInfo{uid, err})
}

// who is who a request comes from, for the record: root, or the page with
// the name it passed. Only a page's install, remove, discard, tile key,
// update check, update or Update all (need) must name one.
func who(r *http.Request, user string, need bool) (engine.Who, error) {
	if user != "" && !engine.ValidName(user) {
		return engine.Who{}, errors.New("the user name must be 1 to 64 letters, digits and ._@-")
	}
	uid, ok := r.Context().Value(callerKey{}).(int)
	switch {
	case !ok || uid < 0:
		return engine.Who{}, errors.New("the engine couldn't tell who is asking")
	case uid == 0:
		return engine.Root, nil
	case user == "" && need:
		return engine.Who{}, errors.New("a request from the Store page names who is signed in")
	}
	return engine.Who{Via: "page", UID: uid, Name: user}, nil
}

type apiError struct {
	Error  string `json:"error"`
	Reason string `json:"reason,omitempty"` // for an answer a caller acts on: ReasonPageOff, or a draft's (engine.ReasonDraft*)
}

// Error is an error the engine answered with.
type Error struct {
	Status     int
	Reason     string // ReasonPageOff, a draft's (engine.ReasonDraft*), or ""
	Message    string
	RetryAfter time.Duration // the engine's Retry-After delay, when present
}

// draftFail answers a draft's refusal with its reason: 400 for a draft that
// breaks a rule, 404 for one that isn't there, 409 for the rest (one that
// can't be acted on now). It says whether err was one.
func draftFail(w http.ResponseWriter, err error) bool {
	de, ok := engine.IsDraftError(err)
	if !ok {
		return false
	}
	code := 409
	switch de.Reason {
	case engine.ReasonDraftInvalid:
		code = 400
	case engine.ReasonDraftUnknown:
		code = 404
	}
	reply(w, code, apiError{Error: de.Msg, Reason: de.Reason})
	return true
}

func (e *Error) Error() string { return e.Message }

// Some actions (including draft review and removal) read the journal
// indirectly. Keep operator filesystem diagnostics off every page route,
// including refusals returned by the shared operation starter.
type pageResponse struct {
	http.ResponseWriter
	stateDir string
}

func reply(w http.ResponseWriter, code int, v any) {
	if page, ok := w.(pageResponse); ok && page.stateDir != "" {
		if failure, ok := v.(apiError); ok && strings.Contains(failure.Error, filepath.Clean(page.stateDir)) {
			v = apiError{Error: "the Store couldn't access its saved state", Reason: failure.Reason}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, err error) { reply(w, code, apiError{Error: err.Error()}) }

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("bad request: %v", err)
	}
	return nil
}

func (s *Server) settings(req Request) (catalog.App, catalog.Settings, error) {
	a, err := s.Engine.App(req.App)
	if err != nil {
		return catalog.App{}, catalog.Settings{}, err
	}
	if req.Settings == nil {
		return a, a.Defaults(), nil
	}
	return a, *req.Settings, req.Settings.Validate()
}

func (s *Server) catalog(w http.ResponseWriter, _ *http.Request) {
	recs, err := s.Engine.Installed()
	if err != nil {
		fail(w, 500, err)
		return
	}
	installed := map[string]bool{}
	for _, r := range recs {
		installed[r.App] = true
	}
	var out []CatalogApp
	for _, a := range catalog.Apps {
		ca := CatalogApp{ID: a.ID, Name: a.Name, Summary: a.Summary, Image: a.Image,
			Login: a.Login, Defaults: a.Defaults(), Notes: a.Notes, Risks: a.Risks, Installed: installed[a.ID]}
		if a.Widget != nil && a.Widget.Typed != nil {
			ca.TileKey = a.Widget.Typed.Where
		}
		if a.FirstLogin != nil {
			ca.Admin = a.FirstLogin.User
			if a.FirstLogin.Users {
				ca.AdminFile = a.FirstLogin.Database
			}
		}
		if a.Schedule != nil {
			ca.Schedule = a.Schedule.Says
		}
		out = append(out, ca)
	}
	reply(w, 200, out)
}

// groups answers the dashboard groups and the stack's time zone, which is
// a zone name (stack.Load checks it), never anything secret.
func (s *Server) groups(w http.ResponseWriter, _ *http.Request) {
	g := Groups{Groups: catalog.Groups}
	if st, err := stack.Load(s.Engine.StackDir); err == nil {
		g.TimeZone = st.TZ
	}
	reply(w, 200, g)
}

// InstalledApp is an app the Store installed, with where it is: its address
// and its settings folder (kept when it's removed).
type InstalledApp struct {
	engine.Record
	Address string `json:"address"` // https://<subdomain>.<domain>
	AppData string `json:"appdata"` // APPDATA/<id>
	// AdminOther says its first admin may be another account than its
	// catalog's login (engine AdminOther), so the page doesn't name one.
	AdminOther bool `json:"admin_other,omitempty"`
}

func (s *Server) installed(w http.ResponseWriter, _ *http.Request) {
	recs, err := s.Engine.Installed()
	if err != nil {
		fail(w, 500, err)
		return
	}
	st, err := stack.Load(s.Engine.StackDir)
	if err != nil {
		fail(w, 500, err)
		return
	}
	out := []InstalledApp{}
	for _, r := range recs {
		ia := InstalledApp{Record: r}
		// A catalog app, or a draft from its record alone (its draft's file
		// may be gone): either way its App ID names its folder.
		if _, err := s.Engine.Removable(r.App); err == nil {
			ia.Address = "https://" + render.Host(r.Settings, st)
			ia.AppData = render.AppDataDir(catalog.App{ID: r.App}, st)
			ia.AdminOther = s.Engine.AdminOther(r.App)
		}
		out = append(out, ia)
	}
	reply(w, 200, out)
}

func (s *Server) review(w http.ResponseWriter, r *http.Request) {
	var req Request
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	if _, err := who(r, req.User, false); err != nil {
		fail(w, 400, err)
		return
	}
	if req.Password != "" {
		fail(w, 400, errors.New("a review takes no password"))
		return
	}
	var rv engine.Review
	var err error
	switch {
	case req.Draft != "" && req.App != "":
		fail(w, 400, errors.New("a draft's review names its draft, not an app"))
		return
	case req.Draft != "":
		var c catalog.Choices
		if req.Choices != nil {
			c = *req.Choices
		}
		rv, err = s.Engine.ReviewDraft(r.Context(), req.Draft, c, req.Settings)
		if draftFail(w, err) {
			return
		}
	case req.Choices != nil:
		fail(w, 400, errors.New("only a draft's review takes choices"))
		return
	default:
		var set catalog.Settings
		if _, set, err = s.settings(req); err != nil {
			fail(w, 400, err)
			return
		}
		rv, err = s.Engine.Review(r.Context(), req.App, set)
	}
	if errors.Is(err, engine.ErrBusy) {
		fail(w, 409, err)
		return
	}
	if err != nil {
		fail(w, 400, err)
		return
	}
	reply(w, 200, rv)
}

// start runs an op on the engine's lifetime and answers once it is journaled
// (or refused before that).
func (s *Server) start(w http.ResponseWriter, run func(started func(string)) error) {
	startedCh := make(chan string, 1)
	errCh := make(chan error, 1)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		var id string
		err := run(func(opID string) {
			id = opID
			s.mu.Lock()
			if s.running == nil {
				s.running = map[string]bool{}
			}
			s.running[opID] = true
			s.mu.Unlock()
			startedCh <- opID
		})
		if id != "" {
			s.mu.Lock()
			delete(s.running, id)
			s.mu.Unlock()
		}
		errCh <- err
	}()
	if s.beforeSelect != nil {
		s.beforeSelect()
	}
	select {
	case id := <-startedCh:
		reply(w, 202, Started{Op: id})
	case err := <-errCh:
		// An op that reached its journal may have finished before the
		// caller read either channel. Its ID is still the answer.
		select {
		case id := <-startedCh:
			reply(w, 202, Started{Op: id})
			return
		default:
		}
		if draftFail(w, err) || failRefusal(w, err) {
			return
		}
		code := 400
		if errors.Is(err, engine.ErrBusy) {
			code = 409
		}
		fail(w, code, err)
	}
}

func (s *Server) install(w http.ResponseWriter, r *http.Request) {
	var req Request
	if err := decode(r, &req); err != nil {
		fail(w, 400, errors.New("bad request: an install names an app, its settings, its review's hash and who asked")) // never the decoder's words, which could quote a password
		return
	}
	switch {
	case req.Draft != "":
		s.installDraft(w, r, req)
		return
	case req.Choices != nil:
		fail(w, 400, errors.New("only a draft's install takes choices"))
		return
	}
	_, set, err := s.settings(req)
	if err != nil {
		fail(w, 400, err)
		return
	}
	if req.Hash == "" {
		fail(w, 400, errors.New("an install needs its review's hash: review it first"))
		return
	}
	by, err := who(r, req.User, true)
	if err != nil {
		fail(w, 400, err)
		return
	}
	if !s.pageMayChange(w, r, by) {
		return
	}
	s.start(w, func(started func(string)) error {
		_, err := s.Engine.InstallWithPassword(s.Ctx, req.App, set, req.Hash, req.Password, by, started)
		return err
	})
}

// installDraft installs a waiting draft, named by its draft id, as its
// review showed it (hash), with Ronnie's two choices and its settings (nil:
// the draft's defaults). Only the page installs a draft (D2): the engine
// refuses root's.
func (s *Server) installDraft(w http.ResponseWriter, r *http.Request, req Request) {
	switch {
	case req.App != "":
		fail(w, 400, errors.New("a draft's install names its draft, not an app"))
		return
	case req.Password != "":
		fail(w, 400, errors.New("a draft's install takes no password"))
		return
	case req.Hash == "":
		fail(w, 400, errors.New("an install needs its review's hash: review it first"))
		return
	}
	if req.Settings != nil {
		if err := req.Settings.Validate(); err != nil {
			fail(w, 400, err)
			return
		}
	}
	var c catalog.Choices
	if req.Choices != nil {
		c = *req.Choices
	}
	by, err := who(r, req.User, true)
	if err != nil {
		fail(w, 400, err)
		return
	}
	if !s.pageMayChange(w, r, by) {
		return
	}
	s.start(w, func(started func(string)) error {
		_, err := s.Engine.InstallDraft(s.Ctx, req.Draft, c, req.Settings, req.Hash, by, started)
		return err
	})
}

func (s *Server) tileKey(w http.ResponseWriter, r *http.Request) {
	var req TileKeyRequest
	if err := decode(r, &req); err != nil {
		fail(w, 400, errors.New("bad request: a tile key request names an app, its key and who asked")) // never the decoder's words, which could quote the key
		return
	}
	if _, err := s.Engine.TileKeyApp(req.App); err != nil {
		fail(w, 400, err)
		return
	}
	if !catalog.ValidTileKey(req.Key) {
		fail(w, 400, errors.New("the tile key must be 16 to 256 letters, digits and |._~+/=-"))
		return
	}
	by, err := who(r, req.User, true)
	if err != nil {
		fail(w, 400, err)
		return
	}
	if !s.pageMayChange(w, r, by) {
		return
	}
	s.start(w, func(started func(string)) error {
		_, err := s.Engine.SaveTileKey(s.Ctx, req.App, req.Key, by, started)
		return err
	})
}

func (s *Server) remove(w http.ResponseWriter, r *http.Request) {
	var req Request
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	if req.Draft != "" || req.Choices != nil || req.Settings != nil || req.Hash != "" {
		fail(w, 400, errors.New("an undo names the app only"))
		return
	}
	if err := s.undoable(req.App); err != nil {
		fail(w, 400, err)
		return
	}
	if req.Password != "" {
		fail(w, 400, errors.New("a remove takes no password"))
		return
	}
	by, err := who(r, req.User, true)
	if err != nil {
		fail(w, 400, err)
		return
	}
	if !s.pageMayChange(w, r, by) {
		return
	}
	s.start(w, func(started func(string)) error {
		_, err := s.Engine.Remove(s.Ctx, req.App, by, started)
		return err
	})
}

// undoable is remove's first check, before who asked and Tinyauth's: the
// app is a catalog app (whether it's installed is the engine's check), or an
// installed draft, from its record alone.
func (s *Server) undoable(id string) error {
	if _, ok := catalog.Get(id); ok {
		return nil
	}
	_, err := s.Engine.Removable(id)
	return err
}

// preOpCheck bounds the check right before a page's install, remove,
// discard, tile key, update check, update or Update all.
const preOpCheck = time.Minute

// pageMayChange checks Tinyauth's settings again, right before the page's
// install, remove, discard, tile key, update check, update or Update all runs, rather than trusting a check up
// to an hour old. It answers 503 page_off (and says no) when the check finds
// an OAuth or LDAP setting, can't tell, or doesn't finish. The check runs on
// the engine's lifetime, with its own bound, so a caller that leaves can't
// cut it short; and only a check that found local users only lets the change
// run. Root's don't wait on it.
func (s *Server) pageMayChange(w http.ResponseWriter, r *http.Request, by engine.Who) bool {
	if by.Via != "page" {
		return true
	}
	base := s.Ctx
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithTimeout(base, preOpCheck)
	defer cancel()
	if err := s.Gate.Check(ctx); err != nil {
		reply(w, 503, apiError{Error: err.Error(), Reason: ReasonPageOff})
		return false
	}
	return true
}

// A journal read failure can include server paths and file contents.
func journalFailure(w http.ResponseWriter, r *http.Request, err error) {
	if uid, ok := r.Context().Value(callerKey{}).(int); !ok || uid != 0 {
		err = errors.New("the operation journal couldn't be read")
	}
	fail(w, 500, err)
}

func (s *Server) op(w http.ResponseWriter, r *http.Request) {
	if id := r.PathValue("id"); engine.IsRunID(id) {
		// An Update all run (step 1.4): its record, from the update list.
		run, ok, err := s.Engine.RunByID(id)
		switch {
		case err != nil:
			fail(w, 500, errors.New("the update list couldn't be read"))
		case !ok:
			fail(w, 404, errors.New("no such run"))
		default:
			reply(w, 200, run)
		}
		return
	}
	var op engine.Op
	var ok bool
	held, err := s.heldAround(func() (err error) {
		op, ok, err = s.Engine.OpByID(r.PathValue("id"))
		return err
	})
	if err != nil {
		journalFailure(w, r, err)
		return
	}
	if !ok {
		fail(w, 404, errors.New("no such operation"))
		return
	}
	s.shownState(&op, held)
	forCaller(r, &op)
	reply(w, 200, OpStatus{Op: op, Log: s.Logs.Lines(op.ID)})
}

// RecoverRequest is a recover's body, all of it optional: an update op whose
// put-back restores its copies again regardless (--restore-again).
type RecoverRequest struct {
	RestoreAgain string `json:"restore_again,omitempty"`
}

// RecoverStatus is a recover's start, end and what still couldn't be put
// back (GET /v1/recover answers the last one's).
type RecoverStatus struct {
	Started  time.Time `json:"started,omitzero"`
	Ended    time.Time `json:"ended,omitzero"`
	Running  bool      `json:"running"`
	Problems []string  `json:"problems"`
}

// recover starts a recover on the engine's lifetime and answers 202 once it
// holds the engine's lock (409 while another op does): an update's put-back
// can outlast a request (a restore, then up to 10 minutes' probe). Each op it
// puts back reads as running meanwhile (s.running), and its problems are kept
// for GET /v1/recover.
func (s *Server) recover(w http.ResponseWriter, r *http.Request) {
	var req RecoverRequest
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			fail(w, 400, errors.New("bad request: a recover names, at most, an op to restore again"))
			return
		}
	}
	started := make(chan time.Time, 1)
	refused := make(chan error, 1)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		var began time.Time
		errs := s.Engine.RecoverWith(s.Ctx, engine.RecoverOpts{
			RestoreAgain: req.RestoreAgain,
			Started: func() {
				began = time.Now().UTC()
				s.mu.Lock()
				s.recovered = RecoverStatus{Started: began, Running: true, Problems: []string{}}
				s.mu.Unlock()
				started <- began
			},
			Op: func(id string, on bool) {
				s.mu.Lock()
				defer s.mu.Unlock()
				if s.running == nil {
					s.running = map[string]bool{}
				}
				if on {
					s.running[id] = true
				} else {
					delete(s.running, id)
				}
			},
		})
		if began.IsZero() {
			refused <- errors.Join(errs...)
			return
		}
		problems := []string{}
		for _, err := range errs {
			problems = append(problems, err.Error())
		}
		s.mu.Lock()
		s.recovered = RecoverStatus{Started: began, Ended: time.Now().UTC(), Problems: problems}
		s.mu.Unlock()
	}()
	select {
	case began := <-started:
		reply(w, 202, RecoverStatus{Started: began, Running: true, Problems: []string{}})
	case err := <-refused:
		code := 409
		if !errors.Is(err, engine.ErrBusy) {
			code = 500
		}
		fail(w, code, err)
	}
}

func (s *Server) lastRecover(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	out := s.recovered
	s.mu.Unlock()
	if out.Problems == nil {
		out.Problems = []string{}
	}
	reply(w, 200, out)
}

// Proposed is the answer to a proposal: the draft's id.
type Proposed struct {
	ID string `json:"id"`
}

// DiscardRequest discards a draft by its id.
type DiscardRequest struct {
	ID   string `json:"id"`
	User string `json:"user,omitempty"` // as Request's
}

// propose keeps a draft proposed by root (the command line). The body is
// one draft as catalog.DecodeDraft reads it; a refusal carries its reason.
func (s *Server) propose(w http.ResponseWriter, r *http.Request) {
	s.proposeAs(engine.ProposerRoot, w, r)
}

// proposeAs keeps a draft proposed by by (engine.ProposerRoot, or
// engine.ProposerLumi from the proposer's socket).
func (s *Server) proposeAs(by string, w http.ResponseWriter, r *http.Request) {
	d, err := catalog.DecodeDraft(r.Body)
	if err != nil {
		reply(w, 400, apiError{Error: err.Error(), Reason: engine.ReasonDraftInvalid})
		return
	}
	sd, err := s.Engine.Propose(d, by)
	if draftFail(w, err) {
		return
	}
	if err != nil {
		fail(w, 500, err)
		return
	}
	reply(w, 200, Proposed{ID: sd.ID})
}

func (s *Server) drafts(w http.ResponseWriter, _ *http.Request) {
	ds, err := s.Engine.Drafts()
	if err != nil {
		fail(w, 500, err)
		return
	}
	reply(w, 200, ds)
}

func (s *Server) discard(w http.ResponseWriter, r *http.Request) {
	var req DiscardRequest
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	by, err := who(r, req.User, true) // the page names who's signed in, for the record
	if err != nil {
		fail(w, 400, err)
		return
	}
	if !s.pageMayChange(w, r, by) {
		return
	}
	err = s.Engine.Discard(req.ID, by)
	if draftFail(w, err) {
		return
	}
	switch {
	case errors.Is(err, engine.ErrBusy):
		fail(w, 409, err)
	case err != nil:
		fail(w, 500, err)
	default:
		reply(w, 200, struct{}{})
	}
}

// AbandonRequest sets aside an op that didn't end cleanly.
type AbandonRequest struct {
	Op   string `json:"op"`
	Note string `json:"note"`
}

func (s *Server) abandon(w http.ResponseWriter, r *http.Request) {
	var req AbandonRequest
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	if len(req.Note) > 300 || strings.ContainsAny(req.Note, "\n\r") {
		fail(w, 400, errors.New("the note is one line, up to 300 characters"))
		return
	}
	err := s.Engine.Abandon(req.Op, req.Note)
	switch {
	case errors.Is(err, engine.ErrBusy):
		fail(w, 409, err)
	case err != nil:
		fail(w, 400, err)
	default:
		reply(w, 200, struct{}{})
	}
}

func (s *Server) activity(w http.ResponseWriter, r *http.Request) {
	var ops []engine.Op
	held, err := s.heldAround(func() (err error) {
		ops, err = s.Engine.Activity(50)
		return err
	})
	if err != nil {
		journalFailure(w, r, err)
		return
	}
	if ops == nil {
		ops = []engine.Op{}
	}
	for i := range ops {
		s.shownState(&ops[i], held)
		forCaller(r, &ops[i])
	}
	reply(w, 200, ops)
}

// heldAround runs read (a read of the journal) between two looks at the ops
// the engine is working on, and returns every op held in either look. An op
// is journaled as running before the engine holds it (newOp saves it, then
// start's started marks it held), and journaled as ended before it lets go:
//   - an op that ends between the looks is held in the first, so it reads
//     as running (as it would have a moment before), never as interrupted;
//   - an op that starts between them is held in the second, so a reader
//     whose journal read caught it just journaled reads it as running,
//     not as interrupted (which would lock the page's Install and Undo).
//
// What's left is a reader whose second look comes in the instant between
// the op's journal save and its started call (no file read in between): it
// sees "interrupted" until its next read.
func (s *Server) heldAround(read func() error) (map[string]bool, error) {
	held := s.heldNow()
	if err := read(); err != nil {
		return nil, err
	}
	if s.journalRead != nil {
		s.journalRead()
	}
	for id := range s.heldNow() {
		held[id] = true
	}
	return held, nil
}

// heldNow is the ops the engine is working on now (heldAround looks twice).
func (s *Server) heldNow() map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]bool, len(s.running))
	for id := range s.running {
		out[id] = true
	}
	return out
}

// shownState sets the state an op is shown with. It reads as running until the
// engine has let go of it, so a caller that sees it end can start the next
// one at once. One the journal still shows as running that nothing is
// working on reads as interrupted: the engine stopped during it, its
// put-back stopped, or recover is putting it back now.
func (s *Server) shownState(op *engine.Op, held map[string]bool) {
	switch {
	case held[op.ID]:
		op.State = "running"
		// The running engine knows before the journal save completes, or if
		// that save fails. The journal also covers an op just released by it.
		op.PuttingBack = op.Kind == "update" && (op.Error != "" || s.Engine.UpdatePutBackRunning(op.ID))
	case op.State == "running":
		op.State = "interrupted"
	}
}

// LogBook keeps each op's progress lines in memory (the last ops) and in its
// journal folder (op.log), so a page that comes back later can read them.
type LogBook struct {
	Dir string // the journal folder

	mu    sync.Mutex
	lines map[string][]string
}

// Append adds a line to op's log.
func (l *LogBook) Append(op, line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lines == nil {
		l.lines = map[string][]string{}
	}
	if _, ok := l.lines[op]; !ok && len(l.lines) >= 20 {
		for k := range l.lines { // only recent ops stay in memory; the files keep every line
			delete(l.lines, k)
			break
		}
	}
	stamped := time.Now().UTC().Format("15:04:05") + " " + line
	if len(l.lines[op]) < 2000 {
		l.lines[op] = append(l.lines[op], stamped)
	}
	if strings.ContainsAny(op, "/\\") || op == "" {
		return
	}
	f, err := os.OpenFile(filepath.Join(l.Dir, op, "op.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintln(f, stamped)
}

// Lines returns op's log.
func (l *LogBook) Lines(op string) []string {
	l.mu.Lock()
	if ls, ok := l.lines[op]; ok {
		out := append([]string(nil), ls...)
		l.mu.Unlock()
		return out
	}
	l.mu.Unlock()
	b, err := os.ReadFile(filepath.Join(l.Dir, op, "op.log"))
	if err != nil {
		return []string{}
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// Client talks to the engine over its socket.
type Client struct {
	Socket string
	hc     *http.Client
}

func (c *Client) http() *http.Client {
	if c.hc == nil {
		c.hc = &http.Client{
			Timeout: 10 * time.Minute, // a review runs docker and caddy checks
			Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", c.Socket)
			}},
		}
	}
	return c.hc
}

// Do sends a request and decodes the answer into out.
func (c *Client) Do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = strings.NewReader(string(b))
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://aurora-store"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http().Do(req)
	if err != nil {
		return fmt.Errorf("the Store's engine isn't answering (systemctl status aurora-store): %v", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var e apiError
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			delay, _ := strconv.ParseUint(resp.Header.Get("Retry-After"), 10, 32)
			return &Error{Status: resp.StatusCode, Reason: e.Reason, Message: e.Error, RetryAfter: time.Duration(delay) * time.Second}
		}
		return &Error{Status: resp.StatusCode, Message: fmt.Sprintf("the engine answered %d", resp.StatusCode)}
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}
