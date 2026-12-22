package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

// The proposer's socket (Store drafts 1.5, D3): a second socket, root's and
// the aurora-store-propose group's (0660), in a folder of its own that
// systemd-tmpfiles makes at boot (/run/aurora-store-propose, root's and the
// group's, 0750), for Lumi's mcp-store alone. It answers one caller, the
// proposer's own system user, and routes on a positive list: the
// catalog's IDs and the names a draft can't take, what's installed (App IDs
// only), propose, the drafts list and the restricted single-update routes below.
// Every other route of the main socket,
// and every other caller (root included: root has the main socket), is
// refused. Its proposals are recorded as Lumi's.

// Where the proposer's socket is, and its user and group.
const (
	ProposeSocket = "/run/aurora-store-propose/propose.sock"
	ProposerUser  = "aurora-store-propose"
)

// nobodyUID is the uid of "nobody" in the images (65532, distroless's
// nonroot): never the proposer's, whatever the user database says.
const nobodyUID = 65532

// ProposeRoutes are the proposer's socket's routes, and the only ones it
// answers.
var ProposeRoutes = []string{"GET /v1/catalog", "GET /v1/installed", "POST /v1/propose", "GET /v1/drafts", "GET /v1/updates", "POST /v1/updates/check", "POST /v1/updates/preview", "POST /v1/updates/apply", "POST /v1/updates/lookup"}

// ProposeCatalog is the proposer's catalog: the catalog's App IDs, the
// names the stack and its neighbours use (catalog.Taken) and the
// subdomains kept for the server's own pages (catalog.Reserved), each
// sorted. A draft may take none of them. None of the catalog's text: no
// names, logins, hints, notes or risks.
type ProposeCatalog struct {
	IDs      []string `json:"ids"`
	Taken    []string `json:"taken"`
	Reserved []string `json:"reserved"`
}

// ProposeInstalled is an installed App ID, as the proposer's socket lists
// it: nothing else of its record.
type ProposeInstalled struct {
	App string `json:"app"`
}

type ProposeUpdate struct {
	App   string `json:"app"`
	State string `json:"state"`
}

type ProposeUpdates struct {
	Checking   bool            `json:"checking,omitempty"`
	Partial    bool            `json:"partial,omitempty"`
	CheckAgain time.Time       `json:"check_again,omitzero"`
	Checked    time.Time       `json:"checked,omitzero"`
	Entries    []ProposeUpdate `json:"entries"`
}

// ProposeServer answers the proposer's socket for Main's engine.
type ProposeServer struct {
	Main *Server
	// ProposerUID is the proposer's uid; 0 or less answers nobody.
	ProposerUID int
	// Peer, when set, says who is on the other end (tests); nil reads
	// ConnContext's SO_PEERCRED, as the main socket does.
	Peer func(r *http.Request) (int, error)
}

// Handler is the proposer's routes behind its caller check; anything else
// is refused, so a route added to the main socket is never answered here.
func (p *ProposeServer) Handler() http.Handler {
	mux := http.NewServeMux()
	handlers := map[string]http.HandlerFunc{
		"GET /v1/catalog":          p.catalog,
		"GET /v1/installed":        p.installed,
		"POST /v1/propose":         quiet500(p.propose, "the engine failed on its side, so the draft may or may not be kept (aurora-store drafts, on the server, says)"),
		"GET /v1/drafts":           quiet500(p.Main.drafts, "the engine couldn't read the drafts"),
		"GET /v1/updates":          p.updates,
		"POST /v1/updates/check":   p.check,
		"POST /v1/updates/preview": p.preview,
		"POST /v1/updates/apply":   p.apply,
		"POST /v1/updates/lookup":  p.lookup,
	}
	for _, pat := range ProposeRoutes {
		mux.HandleFunc(pat, p.guard(handlers[pat]))
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		fail(w, 403, errors.New("that route is unavailable to the proposer"))
	})
	return mux
}

// quiet500 answers h's failures on its side (5xx) with msg instead of the
// engine's own words, which can name the server's paths and draft files: the
// proposer gets a fixed sentence, as installed's failure is, and root reads
// the rest on the server. Refusals (4xx, with their reasons) go out as they
// are.
func quiet500(h http.HandlerFunc, msg string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h(&quietWriter{ResponseWriter: w, msg: msg}, r)
	}
}

type quietWriter struct {
	http.ResponseWriter
	msg      string
	wrote    bool
	replaced bool
}

func (q *quietWriter) WriteHeader(code int) {
	if q.wrote {
		return
	}
	q.wrote = true
	if code >= 500 {
		q.replaced = true
		fail(q.ResponseWriter, code, errors.New(q.msg))
		return
	}
	q.ResponseWriter.WriteHeader(code)
}

func (q *quietWriter) Write(b []byte) (int, error) {
	if !q.wrote {
		q.WriteHeader(http.StatusOK)
	}
	if q.replaced {
		return len(b), nil // the engine's own words: dropped
	}
	return q.ResponseWriter.Write(b)
}

func (p *ProposeServer) guard(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var uid int
		var err error
		if p.Peer != nil {
			uid, err = p.Peer(r)
		} else if pi, ok := r.Context().Value(peerKey{}).(peerInfo); ok {
			uid, err = pi.uid, pi.err
		} else {
			err = errors.New("no peer")
		}
		switch {
		case err != nil || uid <= 0 || uid == nobodyUID:
			fail(w, 403, errors.New("the proposer's socket answers the proposer only"))
			return
		case p.ProposerUID <= 0 || p.ProposerUID == nobodyUID || uid != p.ProposerUID:
			fail(w, 403, errors.New("the proposer's socket answers the proposer only"))
			return
		}
		h(w, r)
	}
}

func (p *ProposeServer) catalog(w http.ResponseWriter, _ *http.Request) {
	out := ProposeCatalog{IDs: []string{}, Taken: append([]string{}, catalog.Taken...), Reserved: append([]string{}, catalog.Reserved...)}
	for _, a := range catalog.Apps {
		out.IDs = append(out.IDs, a.ID)
	}
	sort.Strings(out.IDs)
	sort.Strings(out.Taken)
	sort.Strings(out.Reserved)
	reply(w, 200, out)
}

func (p *ProposeServer) installed(w http.ResponseWriter, _ *http.Request) {
	recs, err := p.Main.Engine.Installed()
	if err != nil {
		fail(w, 500, errors.New("the engine couldn't read what's installed"))
		return
	}
	out := []ProposeInstalled{}
	for _, r := range recs {
		out = append(out, ProposeInstalled{App: r.App})
	}
	reply(w, 200, out)
}

func (p *ProposeServer) propose(w http.ResponseWriter, r *http.Request) {
	p.Main.proposeAs(catalog.ProposerLumi, w, r) // DecodeDraft reads at most MaxDraftBytes+1
}

// The proposer sees only the cached states, check times and completeness.
func (p *ProposeServer) updates(w http.ResponseWriter, _ *http.Request) {
	u, err := p.Main.Engine.UpdateList()
	if err != nil {
		fail(w, 500, errors.New("the update list couldn't be read"))
		return
	}
	out := ProposeUpdates{Checking: u.Checking, Partial: u.Note != "", CheckAgain: u.CheckAgain, Checked: u.Checked, Entries: []ProposeUpdate{}}
	for _, entry := range u.Entries {
		if !catalog.ValidID(entry.Name) {
			fail(w, 500, errors.New("the update list couldn't be read"))
			return
		}
		state := entry.State
		switch state {
		case engine.StateMissing, engine.StateStopped, engine.StateNotRoots, engine.StatePinned,
			engine.StateUnreadable, engine.StateSplit, engine.StateSettings, engine.StateFailed,
			engine.StateUpdate, engine.StateCurrent:
		default:
			state = "unknown"
		}
		out.Entries = append(out.Entries, ProposeUpdate{App: entry.Name, State: state})
	}
	reply(w, 200, out)
}

// LimitListener accepts at most n connections at once; more wait in the
// kernel's queue until one closes (or the listener does).
func LimitListener(l net.Listener, n int) net.Listener {
	return &limitListener{Listener: l, sem: make(chan struct{}, n), done: make(chan struct{})}
}

type limitListener struct {
	net.Listener
	sem       chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

func (l *limitListener) Close() error {
	l.closeOnce.Do(func() { close(l.done) })
	return l.Listener.Close()
}

func (l *limitListener) Accept() (net.Conn, error) {
	select {
	case l.sem <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.sem
		return nil, err
	}
	return &limitConn{Conn: c, release: func() { <-l.sem }}, nil
}

type limitConn struct {
	net.Conn
	once    sync.Once
	release func()
}

// NetConn is the connection it wraps, which PeerUID reads the caller from.
func (c *limitConn) NetConn() net.Conn { return c.Conn }

func (c *limitConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}

// The proposer sends one object. Read one byte past the limit so even a
// complete object followed by an oversized tail cannot start a check or apply.
// Each handler supplies its exact required fields. Consume each name once,
// avoiding the standard struct decoder's case folding and last-value wins.
func decodeProposerUpdate(r *http.Request, fields map[string]any) bool {
	const limit = 64 << 10
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil || len(body) > limit || !json.Valid(body) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	for dec.More() {
		tok, err := dec.Token()
		name, ok := tok.(string)
		if err != nil || !ok || fields[name] == nil {
			return false
		}
		var raw json.RawMessage
		if dec.Decode(&raw) != nil || bytes.Equal(raw, []byte("null")) || json.Unmarshal(raw, fields[name]) != nil {
			return false
		}
		delete(fields, name)
	}
	return len(fields) == 0
}

func (p *ProposeServer) check(w http.ResponseWriter, r *http.Request) {
	if !decodeProposerUpdate(r, nil) {
		fail(w, 400, errors.New("expected an empty object"))
		return
	}
	// Return fixed states. Never forward a diagnostic from the engine.
	p.Main.beginCheck(w, true, p.Main.Engine.LumiCheck)
}

func (p *ProposeServer) preview(w http.ResponseWriter, r *http.Request) {
	var app string
	if !decodeProposerUpdate(r, map[string]any{"app": &app}) || !catalog.ValidID(app) {
		fail(w, 400, errors.New("invalid app"))
		return
	}
	card, enabled := p.Main.Engine.LumiPreview(app)
	reply(w, 200, map[string]any{"card": card, "enabled": enabled})
}

func (p *ProposeServer) lookup(w http.ResponseWriter, r *http.Request) {
	var app, approval string
	if !decodeProposerUpdate(r, map[string]any{"app": &app, "id": &approval}) {
		fail(w, 400, errors.New("invalid request"))
		return
	}
	id, err := p.Main.Engine.LumiOperation(approval, app)
	if err != nil {
		fail(w, 400, errors.New("lookup unavailable"))
		return
	}
	reply(w, 200, Started{Op: id})
}

func (p *ProposeServer) apply(w http.ResponseWriter, r *http.Request) {
	var req engine.LumiRequest
	if !decodeProposerUpdate(r, map[string]any{
		"app": &req.App, "id": &req.ID, "pressed": &req.Pressed, "signature": &req.Signature,
	}) {
		fail(w, 400, errors.New("invalid request"))
		return
	}
	s := p.Main
	s.start(w, func(started func(string)) error {
		told := false
		op, err := s.Engine.LumiUpdate(s.Ctx, req, p.ProposerUID, func(id string) { told = true; started(id) })
		if op.ID != "" && !told {
			started(op.ID)
		}
		if err != nil {
			return refusal{"The Store declined this update. Review the latest check and request a new card."}
		}
		return nil
	})
}
