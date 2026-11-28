// Package api is the engine's socket API, for the stack command and the
// Store page: JSON over HTTP on a Unix socket. What a caller can send is an
// app ID from the catalog and its Settings; everything else is the engine's.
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
	"strings"
	"sync"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/engine"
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
}

// Request is a review, install or remove request.
type Request struct {
	App      string            `json:"app"`
	Settings *catalog.Settings `json:"settings,omitempty"` // nil: the app's defaults
	Hash     string            `json:"hash,omitempty"`     // install: the review's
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

// Groups lists the dashboard groups an app may join.
type Groups struct {
	Groups []string `json:"groups"`
}

// Server serves the API for one engine.
type Server struct {
	Engine *engine.Engine
	Ctx    context.Context // the engine's lifetime: ops run on it, not on requests
	Logs   *LogBook

	wg      sync.WaitGroup
	mu      sync.Mutex
	running map[string]bool // ops whose goroutine hasn't returned (the engine still holds its lock)
}

// Wait waits for running ops to end.
func (s *Server) Wait() { s.wg.Wait() }

// Handler is the API's routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/catalog", s.catalog)
	mux.HandleFunc("GET /v1/groups", func(w http.ResponseWriter, _ *http.Request) { reply(w, 200, Groups{catalog.Groups}) })
	mux.HandleFunc("GET /v1/installed", s.installed)
	mux.HandleFunc("POST /v1/review", s.review)
	mux.HandleFunc("POST /v1/install", s.install)
	mux.HandleFunc("POST /v1/remove", s.remove)
	mux.HandleFunc("GET /v1/ops/{id}", s.op)
	mux.HandleFunc("GET /v1/activity", s.activity)
	mux.HandleFunc("POST /v1/recover", s.recover) // the command line's; the page never offers it
	mux.HandleFunc("POST /v1/abandon", s.abandon) // likewise
	return mux
}

type apiError struct {
	Error string `json:"error"`
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, err error) { reply(w, code, apiError{err.Error()}) }

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("bad request: %v", err)
	}
	return nil
}

func (s *Server) settings(req Request) (catalog.App, catalog.Settings, error) {
	a, ok := catalog.Get(req.App)
	if !ok {
		return catalog.App{}, catalog.Settings{}, fmt.Errorf("%q isn't in the Store's catalog", req.App)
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
		out = append(out, CatalogApp{ID: a.ID, Name: a.Name, Summary: a.Summary, Image: a.Image,
			Login: a.Login, Defaults: a.Defaults(), Notes: a.Notes, Risks: a.Risks, Installed: installed[a.ID]})
	}
	reply(w, 200, out)
}

func (s *Server) installed(w http.ResponseWriter, _ *http.Request) {
	recs, err := s.Engine.Installed()
	if err != nil {
		fail(w, 500, err)
		return
	}
	if recs == nil {
		recs = []engine.Record{}
	}
	reply(w, 200, recs)
}

func (s *Server) review(w http.ResponseWriter, r *http.Request) {
	var req Request
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	_, set, err := s.settings(req)
	if err != nil {
		fail(w, 400, err)
		return
	}
	rv, err := s.Engine.Review(r.Context(), req.App, set)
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
	select {
	case id := <-startedCh:
		reply(w, 202, Started{Op: id})
	case err := <-errCh:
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
		fail(w, 400, err)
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
	s.start(w, func(started func(string)) error {
		_, err := s.Engine.Install(s.Ctx, req.App, set, req.Hash, started)
		return err
	})
}

func (s *Server) remove(w http.ResponseWriter, r *http.Request) {
	var req Request
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	if _, ok := catalog.Get(req.App); !ok {
		fail(w, 400, fmt.Errorf("%q isn't in the Store's catalog", req.App))
		return
	}
	s.start(w, func(started func(string)) error {
		_, err := s.Engine.Remove(s.Ctx, req.App, started)
		return err
	})
}

func (s *Server) op(w http.ResponseWriter, r *http.Request) {
	op, ok, err := s.Engine.OpByID(r.PathValue("id"))
	if err != nil {
		fail(w, 500, err)
		return
	}
	if !ok {
		fail(w, 404, errors.New("no such operation"))
		return
	}
	s.shown(&op)
	reply(w, 200, OpStatus{Op: op, Log: s.Logs.Lines(op.ID)})
}

// Recovered is the answer to a recover: what still couldn't be put back.
type Recovered struct {
	Problems []string `json:"problems"`
}

func (s *Server) recover(w http.ResponseWriter, _ *http.Request) {
	out := Recovered{Problems: []string{}}
	// Tracked like an op, so a stop waits for it rather than cutting a
	// put-back short.
	s.wg.Add(1)
	errs := s.Engine.RecoverNow(s.Ctx)
	s.wg.Done()
	for _, err := range errs {
		if errors.Is(err, engine.ErrBusy) {
			fail(w, 409, err)
			return
		}
		out.Problems = append(out.Problems, err.Error())
	}
	reply(w, 200, out)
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

func (s *Server) activity(w http.ResponseWriter, _ *http.Request) {
	ops, err := s.Engine.Activity(50)
	if err != nil {
		fail(w, 500, err)
		return
	}
	if ops == nil {
		ops = []engine.Op{}
	}
	for i := range ops {
		s.shown(&ops[i])
	}
	reply(w, 200, ops)
}

// shown sets the state an op is shown with. It reads as running until the
// engine has let go of it, so a caller that sees it end can start the next
// one at once. One the journal still shows as running that nothing is
// working on reads as interrupted: the engine stopped during it, its
// put-back stopped, or recover is putting it back now.
func (s *Server) shown(op *engine.Op) {
	s.mu.Lock()
	held := s.running[op.ID]
	s.mu.Unlock()
	switch {
	case held:
		op.State = "running"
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
			return errors.New(e.Error)
		}
		return fmt.Errorf("the engine answered %d", resp.StatusCode)
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}
