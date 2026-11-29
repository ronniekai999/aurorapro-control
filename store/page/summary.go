package page

// The dashboard's Store tile reads GET /api/summary: two counts, the apps
// installed and the apps in the catalog, and nothing else. It is the one
// request the page answers without an allowed name (Caddy's route serves it
// without Tinyauth too): the counts are public by choice. Exactly GET (and
// HEAD, the same answer without its body: Go's mux serves a GET route's
// HEAD, so the page does here too) on exactly that path; any other method
// or path, however close, passes every check as before.
//
// The counts are kept for summaryTTL, so however often anyone asks, the
// engine is asked at most about twice a minute. A failure is kept as long.

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

// SummaryPath is the tile's path, the one the page answers without a name.
const SummaryPath = "/api/summary"

// summaryTTL is how long the counts (or a failure to read them) are kept.
const summaryTTL = 30 * time.Second

// summaryTimeout bounds the engine's answer for the counts, which no
// visitor's leaving cuts short (it's kept for the others).
const summaryTimeout = 15 * time.Second

// summaryDown is the answer while the engine refuses or isn't answering:
// fixed, never the engine's words.
const summaryDown = `{"error":"the Store's counts aren't available"}`

// summary is the tile's answer: exactly two counts.
type summary struct {
	Installed int `json:"installed"`
	Catalog   int `json:"catalog"`
}

// summaryRequest says whether r is the tile's: GET or HEAD of exactly
// SummaryPath, as sent (no other spelling of it: an escaped letter, a double
// or trailing slash or another case is another path, and is checked as one).
// A query is no part of the path, and is ignored.
func summaryRequest(r *http.Request) bool {
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		r.URL.Path == SummaryPath && r.URL.RawPath == ""
}

// summaryCache keeps the last answer, and lets one read of the engine run
// at a time: requests that come while it runs wait for its answer.
type summaryCache struct {
	mu      sync.Mutex
	at      time.Time
	have    bool
	body    []byte        // nil: the engine refused or didn't answer
	pending chan struct{} // closed when the read under way ends
}

// counts returns the tile's answer (nil: the engine failed), from the cache
// while it's fresh.
func (p *Page) counts(ctx context.Context) ([]byte, bool) {
	c := &p.summary
	for {
		c.mu.Lock()
		if c.have && p.now().Sub(c.at) < summaryTTL && !p.now().Before(c.at) {
			body := c.body
			c.mu.Unlock()
			return body, true
		}
		if c.pending != nil {
			wait := c.pending
			c.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, false
			}
		}
		done := make(chan struct{})
		c.pending = done
		c.mu.Unlock()

		// A read that panics (net/http recovers the request) must not leave
		// the next ones waiting on it: it frees the slot and is kept as a
		// failure, so a read that always panics still runs twice a minute.
		finished := false
		defer func() {
			if !finished {
				c.mu.Lock()
				c.at, c.have, c.body, c.pending = p.now(), true, nil, nil
				c.mu.Unlock()
				close(done)
			}
		}()
		body := p.readCounts(ctx)

		c.mu.Lock()
		c.at, c.have, c.body, c.pending = p.now(), true, body, nil
		c.mu.Unlock()
		finished = true
		close(done)
		return body, true
	}
}

// readCounts asks the engine for the catalog and what's installed, on its
// own bound: the visitor that happens to ask first can't cut it short.
func (p *Page) readCounts(ctx context.Context) []byte {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), summaryTimeout)
	defer cancel()
	cat, err := p.Engine.Catalog(ctx)
	if err != nil {
		p.logEngine(err)
		return nil
	}
	recs, err := p.Engine.Installed(ctx)
	if err != nil {
		p.logEngine(err)
		return nil
	}
	b, err := json.Marshal(summary{Installed: len(recs), Catalog: len(cat)})
	if err != nil {
		return nil
	}
	return b
}

// serveSummary answers the tile. The checks' headers are already set; the
// request is logged like any other, by its path.
func (p *Page) serveSummary(w http.ResponseWriter, r *http.Request) {
	body, ok := p.counts(r.Context())
	code := http.StatusOK
	if !ok || body == nil {
		body, code = []byte(summaryDown), http.StatusServiceUnavailable
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}
