package page

// The dashboard's Store tile reads GET /api/summary: counts of installed
// apps, catalog apps and, when available, updates. It is the one
// request the page answers without an allowed name (Caddy's route serves it
// without Tinyauth too): the counts are public by choice. Exactly GET (and
// HEAD, the same answer without its body: Go's mux serves a GET route's
// HEAD, so the page does here too) on exactly that path; any other method
// or path, however close, passes every check as before.
//
// The counts are kept for summaryTTL, so however often anyone asks, the
// engine is asked at most about twice a minute. A failure is kept as long.
//
// Its requests aren't logged one line each, as every other request is: a
// request that read the engine, or failed, is logged at once (with how many
// were answered from the kept counts since the last line); the others are
// counted, and logged at most once a minute.

import (
	"context"
	"encoding/json"
	"fmt"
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

// A slow read of the saved list should hold up the other counts only briefly.
const summaryUpdatesTimeout = time.Second

// summaryDown is the answer while the engine refuses or isn't answering:
// fixed, never the engine's words.
const summaryDown = `{"error":"the Store's counts aren't available"}`

// summary holds only public counts. A nil Updates omits the field, so a
// checked list with no updates can still report zero.
type summary struct {
	Installed int  `json:"installed"`
	Catalog   int  `json:"catalog"`
	Updates   *int `json:"updates,omitempty"`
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
// while it's fresh, and whether this request read the engine.
func (p *Page) counts(ctx context.Context) (body []byte, ok, read bool) {
	c := &p.summary
	for {
		c.mu.Lock()
		if c.have && p.now().Sub(c.at) < summaryTTL && !p.now().Before(c.at) {
			body := c.body
			c.mu.Unlock()
			return body, true, false
		}
		if c.pending != nil {
			wait := c.pending
			c.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, false, false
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
		return body, true, true
	}
}

// readCounts asks the engine for the counts on its own deadline. The
// visitor that happens to ask first can't cut it short.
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
	counts := summary{Installed: len(recs), Catalog: len(cat)}

	// A check in progress or a note about a skipped check can accompany
	// the last saved list. Only its count belongs in the public answer.
	updateCtx, stop := context.WithTimeout(ctx, summaryUpdatesTimeout)
	defer stop()
	if list, err := p.Engine.Updates(updateCtx); err == nil && updateCtx.Err() == nil && !list.Checked.IsZero() {
		n := list.UpdateCount()
		counts.Updates = &n
	}
	b, err := json.Marshal(counts)
	if err != nil {
		return nil
	}
	return b
}

// serveSummary answers the tile, and says whether it read the engine. The
// checks' headers are already set; checks logs the request (logSummary).
func (p *Page) serveSummary(w http.ResponseWriter, r *http.Request) (read bool) {
	body, ok, read := p.counts(r.Context())
	code := http.StatusOK
	if !ok || body == nil {
		body, code = []byte(summaryDown), http.StatusServiceUnavailable
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
	return read
}

// summaryLogEvery is how often, at most, the tile's requests answered from
// the kept counts are logged.
const summaryLogEvery = time.Minute

// summaryLog counts the tile's requests between its log lines.
type summaryLog struct {
	mu    sync.Mutex
	last  time.Time // the last line's time (zero: none yet)
	since time.Time // when the first request not yet logged came
	n     int       // the requests answered from the kept counts since the last line
}

// logSummary logs a request for the tile's counts (line is the request's
// line, as checks writes it for any request): at once when it read the
// engine or didn't answer 200, with the count of those answered from the
// kept counts since the last line; otherwise it's counted, and the count is
// logged when a minute has passed since the last line.
func (p *Page) logSummary(line string, read bool, code int) {
	c := &p.sumLog
	now := p.now()
	c.mu.Lock()
	if read || code != http.StatusOK {
		n, since := c.n, c.since
		c.n, c.last = 0, now
		c.mu.Unlock()
		if n > 0 {
			line += fmt.Sprintf(" (read the engine; %d more answered from the kept counts since %s)", n, since.UTC().Format("15:04:05"))
		} else if read {
			line += " (read the engine)"
		}
		p.logf("%s", line)
		return
	}
	if c.n == 0 {
		c.since = now
	}
	c.n++
	if !c.last.IsZero() && now.Sub(c.last) < summaryLogEvery && !now.Before(c.last) {
		c.mu.Unlock()
		return
	}
	n, since := c.n, c.since
	c.n, c.last = 0, now
	c.mu.Unlock()
	p.logf("%q: %d %s answered from the kept counts since %s", SummaryPath, n, plural(n, "request", "requests"), since.UTC().Format("15:04:05"))
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
