package api

import (
	"errors"
	"net"
	"net/http"
	"sort"
	"sync"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// The proposer's socket (Store drafts 1.5, D3): a second socket, root's and
// the aurora-store-propose group's (0660), in a folder of its own that
// systemd-tmpfiles makes at boot (/run/aurora-store-propose, root's and the
// group's, 0750), for Lumi's mcp-store alone. It answers one caller, the
// proposer's own system user, and four routes on a positive list: the
// catalog's IDs and the names a draft can't take, what's installed (App IDs
// only), propose and the drafts list. Every other route of the main socket,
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
var ProposeRoutes = []string{"GET /v1/catalog", "GET /v1/installed", "POST /v1/propose", "GET /v1/drafts"}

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
		"GET /v1/catalog":   p.catalog,
		"GET /v1/installed": p.installed,
		"POST /v1/propose":  p.propose,
		"GET /v1/drafts":    p.Main.drafts,
	}
	for _, pat := range ProposeRoutes {
		mux.HandleFunc(pat, p.guard(handlers[pat]))
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		fail(w, 403, errors.New("the proposer's socket answers the catalog, installed, propose and drafts only"))
	})
	return mux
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
