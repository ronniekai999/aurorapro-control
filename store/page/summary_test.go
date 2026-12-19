package page

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

// summaryEngine has two catalog apps, one of them installed.
func summaryEngine() *fakeEngine {
	eng := installed("subs", "Download", true)
	eng.apps = append(eng.apps, api.CatalogApp{ID: "dozzle", Name: "Dozzle", Defaults: catalog.Settings{Subdomain: "dozzle", Group: "Run the server"}})
	return eng
}

// The dashboard tile's GET /api/summary is the one request the page answers
// without an allowed name. Before the first check it has just the installed
// and catalog counts, with every header the page's other answers carry.
func TestTheSummaryIsTheOneRequestWithoutAName(t *testing.T) {
	for name, headers := range map[string][]string{
		"no name":                  nil,
		"a name not on the list":   {as("intruder")},
		"two names":                {as(allowed), as("intruder")},
		"OAuth's and LDAP's marks": {as(allowed), "Remote-Sub: 1", "Remote-Groups: g"},
		"an allowed name":          {as(allowed)},
	} {
		t.Run(name, func(t *testing.T) {
			hs := newHarness(t, summaryEngine())
			w := hs.do("GET", "/api/summary", "", headers...)
			if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("%d %q: %s", w.Code, w.Header().Get("Content-Type"), w.Body.String())
			}
			if w.Body.String() != `{"installed":1,"catalog":2}` {
				t.Fatalf("the body: %s", w.Body.String())
			}
			var got map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got) != 2 {
				t.Fatalf("not exactly two counts: %v %v", got, err)
			}
			h := w.Header()
			for k, want := range map[string]string{"X-Frame-Options": "DENY", "X-Content-Type-Options": "nosniff", "Referrer-Policy": "same-origin",
				"Cache-Control": "no-store", "Content-Security-Policy": CSP} {
				if v := h.Values(k); len(v) != 1 || v[0] != want {
					t.Errorf("%s: %q", k, v)
				}
			}
			checkSummaryReads(t, hs.eng, 1)
		})
	}

	// HEAD answers the same, without the body (Go's mux serves a GET route's
	// HEAD; the page does the same here).
	hs := newHarness(t, summaryEngine())
	get := hs.do("GET", "/api/summary", "")
	head := hs.do("HEAD", "/api/summary", "")
	if head.Code != get.Code || head.Body.Len() != 0 {
		t.Fatalf("HEAD: %d, %d bytes", head.Code, head.Body.Len())
	}
	for k := range get.Header() {
		if head.Header().Get(k) != get.Header().Get(k) {
			t.Errorf("HEAD's %s: %q, GET's %q", k, head.Header().Get(k), get.Header().Get(k))
		}
	}
	// A query is no part of the path: the same counts.
	if w := hs.do("GET", "/api/summary?x=1", ""); w.Code != 200 || w.Body.String() != `{"installed":1,"catalog":2}` {
		t.Fatalf("with a query: %d %s", w.Code, w.Body.String())
	}
}

// Every refresh reads each list once. In particular neither GET nor HEAD
// may start a check or ask the engine to apply anything.
func checkSummaryReads(t *testing.T, eng *fakeEngine, n int) {
	t.Helper()
	if eng.count() != 3*n || eng.times("Catalog") != n || eng.times("Installed") != n || eng.times("Updates") != n {
		t.Fatalf("wanted %d reads of each list, engine was asked %v", n, eng.asked)
	}
}

func TestSummaryCountsOnlySavedUpdates(t *testing.T) {
	// A pair counts once, even if the settings are too big for Update all.
	pair := bazarrUpdate
	pair.Name, pair.Group, pair.Services, pair.TooBig = "sonarr", engine.GroupMedia, []string{"sonarr", "sonarr4k"}, true
	mixed := engine.Updates{
		Checked: noon.Add(-time.Hour), Asked: "schedule",
		Entries: []engine.EntryState{
			bazarrUpdate, pair,
			{Name: "diun", State: engine.StatePinned},
			{Name: "caddy", State: engine.StateSettings},
			{Name: "prowlarr", State: engine.StateFailed, Candidate: newImage},
			{Name: "radarr", State: engine.StateCurrent},
			{Name: "plex", State: engine.StateUnreadable},
		},
		Runs: []engine.Run{{ID: testUpdateRun}},
	}
	for _, tc := range []struct {
		name string
		list engine.Updates
		want string
	}{
		{"first check running", engine.Updates{Checking: true, Started: noon}, `{"installed":1,"catalog":2}`},
		{"no completed check", engine.Updates{Note: "check skipped", Entries: mixed.Entries}, `{"installed":1,"catalog":2}`},
		{"empty completed check", engine.Updates{Checked: noon}, `{"installed":1,"catalog":2,"updates":0}`},
		{"nothing new", engine.Updates{Checked: noon, Entries: mixed.Entries[2:]}, `{"installed":1,"catalog":2,"updates":0}`},
		{"mixed states", mixed, `{"installed":1,"catalog":2,"updates":2}`},
		{"new check running", engine.Updates{Checked: mixed.Checked, Entries: mixed.Entries, Checking: true, Started: noon}, `{"installed":1,"catalog":2,"updates":2}`},
		{"previous check kept", engine.Updates{Checked: mixed.Checked, Entries: mixed.Entries, Note: "last check was cut short"}, `{"installed":1,"catalog":2,"updates":2}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng := summaryEngine()
			eng.updates = tc.list
			hs := newHarness(t, eng)
			head := hs.do("HEAD", "/api/summary", "")
			get := hs.do("GET", "/api/summary?check=1", "")
			if head.Code != 200 || head.Body.Len() != 0 || get.Code != 200 || get.Body.String() != tc.want {
				t.Fatalf("HEAD: %d %q, GET: %d %q, want %s", head.Code, head.Body.String(), get.Code, get.Body.String(), tc.want)
			}
			checkSummaryReads(t, eng, 1)
			if len(hs.logs) != 1 || !matchesSummaryLog(hs.logs[0], `HEAD "/api/summary" 200`, " (read the engine)") {
				t.Fatalf("the log: %q", hs.logs)
			}
		})
	}
}

// Only the saved update list fails. Even an incomplete read that happened
// to return some data alongside the error cannot supply a count.
type summaryUpdateFailure struct {
	*fakeEngine
	errUpdates error
	late       bool
}

func (e *summaryUpdateFailure) Updates(ctx context.Context) (engine.Updates, error) {
	list, _ := e.fakeEngine.Updates(ctx)
	if e.late {
		<-ctx.Done()
	}
	return list, e.errUpdates
}

// Even if the client returns a list without an error just as its deadline
// expires, the tile keeps the other counts and omits the late result.
func TestSummaryBoundsTheSavedUpdatesRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		eng := &summaryUpdateFailure{fakeEngine: summaryEngine(), late: true}
		eng.updates = engine.Updates{Checked: noon, Entries: []engine.EntryState{bazarrUpdate}}
		hs := newPageHarness(t, eng)
		start := time.Now()
		w := hs.do("GET", "/api/summary", "")
		if elapsed := time.Since(start); elapsed != time.Second {
			t.Errorf("waited %s for the saved list", elapsed)
		}
		if w.Code != 200 || w.Body.String() != `{"installed":1,"catalog":2}` {
			t.Fatalf("late reply: %d %s", w.Code, w.Body.String())
		}
		checkSummaryReads(t, eng.fakeEngine, 1)
	})
}

func TestSummaryKeepsTheOtherCountsWhenUpdatesFail(t *testing.T) {
	for name, err := range map[string]error{
		"engine refused": &api.Error{Status: 500, Message: "SECRET_WORDS from updates.json"},
		"timeout":        context.DeadlineExceeded,
	} {
		t.Run(name, func(t *testing.T) {
			eng := &summaryUpdateFailure{fakeEngine: summaryEngine()}
			eng.updates = engine.Updates{Checked: noon, Entries: []engine.EntryState{bazarrUpdate}}
			hs := newPageHarness(t, eng)
			now := noon
			hs.p.Now = func() time.Time { return now }
			check := func(want string, reads int) {
				t.Helper()
				w := hs.do("GET", "/api/summary", "")
				if w.Code != 200 || w.Body.String() != want {
					t.Fatalf("got %d %s, want %s", w.Code, w.Body.String(), want)
				}
				checkSummaryReads(t, eng.fakeEngine, reads)
			}
			const complete = `{"installed":1,"catalog":2,"updates":1}`
			const partial = `{"installed":1,"catalog":2}`
			check(complete, 1)
			now = now.Add(30 * time.Second)
			eng.errUpdates = err
			check(partial, 2)
			eng.errUpdates = nil
			now = now.Add(29 * time.Second)
			check(partial, 2)
			now = now.Add(time.Second)
			check(complete, 3)
			if strings.Contains(strings.Join(hs.logs, "\n"), "SECRET_WORDS") {
				t.Fatalf("the log carries the engine's words: %q", hs.logs)
			}
		})
	}
}

// Any other method on that path, and any other path, however close, passes
// every check as before: without an allowed name it's refused, and the
// engine isn't asked.
func TestOnlyTheSummaryIsAnsweredWithoutAName(t *testing.T) {
	tok := Token(testKey, allowed, noon)
	for _, c := range []struct{ method, path string }{
		{"POST", "/api/summary"}, {"PUT", "/api/summary"}, {"DELETE", "/api/summary"}, {"PATCH", "/api/summary"}, {"OPTIONS", "/api/summary"},
		{"GET", "/api/summary/"}, {"GET", "/api/summary/x"}, {"GET", "/api//summary"}, {"GET", "//api/summary"}, {"GET", "/./api/summary"},
		{"GET", "/api/./summary"}, {"GET", "/api/summary/.."}, {"GET", "/API/SUMMARY"}, {"GET", "/api/Summary"}, {"GET", "/api/%73ummary"},
		{"GET", "/api/summary%2F"}, {"GET", "/api/summaryx"}, {"GET", "/api"}, {"GET", "/api/"}, {"GET", "/"}, {"GET", "/installed"},
		{"GET", "/activity"}, {"GET", "/apps/bazarr"}, {"GET", "/static/style.css"}, {"HEAD", "/installed"},
		{"GET", "/updates"}, {"HEAD", "/updates"}, {"POST", "/updates/check"}, {"GET", "/v1/updates"},
	} {
		for name, headers := range map[string][]string{
			"no name":        nil,
			"another name":   {as("intruder")},
			"OAuth's mark":   {as(allowed), "Remote-Sub: 1"},
			"with a form":    {"Origin: " + origin, "X-Store-Token: " + tok},
			"LDAP's mark":    {as(allowed), "Remote-Groups: g"},
			"an empty name":  {"Remote-User: "},
			"two names":      {as(allowed), as(allowed)},
			"a case variant": {as("TESTER")},
		} {
			hs := newHarness(t, summaryEngine())
			w := hs.do(c.method, c.path, "", headers...)
			if w.Code != 403 || hs.eng.count() != 0 {
				t.Errorf("%s %s, %s: %d, the engine asked %d times", c.method, c.path, name, w.Code, hs.eng.count())
			}
		}
	}
	// With an allowed name, the page's Origin and its token, a POST to that
	// path passes the checks, and changes nothing: no route takes it.
	hs := newHarness(t, summaryEngine())
	w := hs.do("POST", "/api/summary", "token="+tok, as(allowed), "Origin: "+origin)
	if w.Code == 200 || strings.Contains(w.Body.String(), `"installed"`) || hs.eng.askedFor("Review", "Install", "Remove") {
		t.Fatalf("a POST with a name: %d %s", w.Code, w.Body.String())
	}
}

// The counts are kept 30 seconds: however often the tile (or anyone) asks,
// the engine is asked at most about twice a minute.
func TestTheSummaryIsKeptThirtySeconds(t *testing.T) {
	eng := summaryEngine()
	eng.updateReads = []engine.Updates{
		{Checked: noon, Entries: []engine.EntryState{bazarrUpdate}},
		{Checked: noon.Add(30 * time.Second)},
		{},
	}
	eng.updates = engine.Updates{Checked: noon.Add(time.Hour), Entries: []engine.EntryState{bazarrUpdate}}
	hs := newHarness(t, eng)
	var mu sync.Mutex
	now := noon
	hs.p.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	at := func(d time.Duration) { mu.Lock(); now = noon.Add(d); mu.Unlock() }
	asks := func() int { return eng.times("Catalog") }

	for i := 0; i < 50; i++ {
		method := "GET"
		if i%5 == 0 {
			method = "HEAD"
		}
		if w := hs.do(method, "/api/summary", ""); w.Code != 200 {
			t.Fatalf("%d", w.Code)
		}
	}
	checkSummaryReads(t, eng, 1)
	at(29 * time.Second)
	hs.do("GET", "/api/summary", "")
	if asks() != 1 {
		t.Fatalf("after 29 s: asked %d times", asks())
	}
	// The installed and update counts change together once the 30 s are up.
	eng.mu.Lock()
	eng.recs = nil
	eng.mu.Unlock()
	if w := hs.do("GET", "/api/summary", ""); w.Body.String() != `{"installed":1,"catalog":2,"updates":1}` {
		t.Fatalf("within the 30 s: %s", w.Body.String())
	}
	checkSummaryReads(t, eng, 1)
	at(30 * time.Second)
	if w := hs.do("GET", "/api/summary", ""); w.Body.String() != `{"installed":0,"catalog":2,"updates":0}` {
		t.Fatalf("after 30 s: %s", w.Body.String())
	}
	checkSummaryReads(t, eng, 2)
	// A clock that goes back doesn't keep the counts for ever.
	at(-time.Hour)
	if w := hs.do("GET", "/api/summary", ""); w.Body.String() != `{"installed":0,"catalog":2}` {
		t.Fatalf("after the clock went back: %s", w.Body.String())
	}
	checkSummaryReads(t, eng, 3)

	// Requests that come while the engine is being asked wait for its
	// answer, and don't ask again.
	at(time.Hour)
	block := make(chan struct{})
	eng.mu.Lock()
	eng.block = block
	eng.mu.Unlock()
	var wg sync.WaitGroup
	replies := make(chan *httptest.ResponseRecorder, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			replies <- hs.do("GET", "/api/summary", "")
		}()
	}
	deadline := time.Now().Add(5 * time.Second)
	for asks() < 4 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // the others reach the wait
	close(block)
	wg.Wait()
	close(replies)
	for w := range replies {
		if w.Code != 200 || w.Body.String() != `{"installed":0,"catalog":2,"updates":1}` {
			t.Errorf("a request that waited: %d %s", w.Code, w.Body.String())
		}
	}
	checkSummaryReads(t, eng, 4)
}

// When the engine refuses (the page switched off included) or doesn't
// answer, the tile gets a 503 with a fixed body, never the engine's words;
// the failure is kept as long as counts would be. The request is logged like
// any other, by its path.
func TestWhenTheSummaryCantBeRead(t *testing.T) {
	for name, err := range map[string]error{
		"the page switched off": &api.Error{Status: 503, Reason: api.ReasonPageOff, Message: "Tinyauth has an OAuth or LDAP setting (SECRET_WORDS)"},
		"the engine refusing":   &api.Error{Status: 500, Message: "couldn't read /opt/mediastack/apps/x/store.json: SECRET_WORDS"},
		// The page's own words (no answer on the socket), which it logs as
		// the rest of the page does; never in the body.
		"the engine down": errors.New("the Store's engine isn't answering (systemctl status aurora-store): dial unix /run/aurora-store/store.sock: connect: SECRET_WORDS"),
	} {
		t.Run(name, func(t *testing.T) {
			eng := summaryEngine()
			eng.err = err
			hs := newHarness(t, eng)
			var mu sync.Mutex
			now := noon
			hs.p.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
			w := hs.do("GET", "/api/summary", "")
			if w.Code != 503 || w.Body.String() != summaryDown || w.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("%d %q", w.Code, w.Body.String())
			}
			if w.Header().Get("X-Frame-Options") != "DENY" || w.Header().Get("Content-Security-Policy") != CSP {
				t.Errorf("headers: %v", w.Header())
			}
			if w := hs.do("HEAD", "/api/summary", ""); w.Code != 503 || w.Body.Len() != 0 {
				t.Fatalf("HEAD: %d", w.Code)
			}
			if eng.times("Catalog") != 1 {
				t.Fatalf("the failure wasn't kept: asked %d times", eng.times("Catalog"))
			}
			var ae *api.Error
			for _, l := range hs.logs {
				if errors.As(err, &ae) && (strings.Contains(l, "SECRET_WORDS") || strings.Contains(l, "/opt/mediastack")) {
					t.Errorf("the log line %q carries the engine's words", l)
				}
			}
			if len(hs.logs) < 2 || !matchesSummaryLog(hs.logs[len(hs.logs)-1], `HEAD "/api/summary" 503`, "") {
				t.Errorf("the log: %q", hs.logs)
			}
			// Once the engine answers again, and the 30 s are up, the counts.
			eng.mu.Lock()
			eng.err = nil
			eng.mu.Unlock()
			mu.Lock()
			now = noon.Add(31 * time.Second)
			mu.Unlock()
			if w := hs.do("GET", "/api/summary", ""); w.Code != 200 || w.Body.String() != `{"installed":1,"catalog":2}` {
				t.Fatalf("after: %d %s", w.Code, w.Body.String())
			}
		})
	}
}

// The request timer uses real elapsed time even when the cache clock is
// fixed. Check the exact log format without assuming a sub-millisecond request.
func matchesSummaryLog(line, prefix, suffix string) bool {
	rest, ok := strings.CutPrefix(line, prefix+" ")
	if !ok {
		return false
	}
	elapsed, ok := strings.CutSuffix(rest, suffix)
	d, err := time.ParseDuration(elapsed)
	return ok && err == nil && d >= 0 && d%time.Millisecond == 0 && d.String() == elapsed
}

func TestMatchesSummaryLog(t *testing.T) {
	const prefix = `GET "/api/summary" 200`
	const suffix = " (read the engine)"
	for _, elapsed := range []string{"0s", "1ms", "1.234s"} {
		if !matchesSummaryLog(prefix+" "+elapsed+suffix, prefix, suffix) {
			t.Errorf("rejected %q", elapsed)
		}
	}
	for _, line := range []string{
		prefix + " -1ms" + suffix, prefix + " 1µs" + suffix, prefix + " bad" + suffix,
		prefix + " 1ms", prefix + " 1ms" + suffix + " extra",
		`GET "/api/summary?who=someone" 200 1ms` + suffix,
	} {
		if matchesSummaryLog(line, prefix, suffix) {
			t.Errorf("accepted %q", line)
		}
	}
}

// The tile's request is logged by its path, method and status, and that it
// read the engine.
func TestTheSummaryIsLoggedByItsPath(t *testing.T) {
	hs := newHarness(t, summaryEngine())
	hs.do("GET", "/api/summary?who=someone", "", as("someone-else"))
	if len(hs.logs) != 1 || !matchesSummaryLog(hs.logs[0], `GET "/api/summary" 200`, ` (read the engine)`) {
		t.Fatalf("the log: %q", hs.logs)
	}
}

// L1 (2.3's review): the tile's requests don't write a line each. One that
// reads the engine, or fails, is logged at once, with how many were
// answered from the kept counts since the last line; those are logged at
// most once a minute. Every other request is logged as before.
func TestTheSummaryIsLoggedAtMostOnceAMinute(t *testing.T) {
	eng := summaryEngine()
	hs := newHarness(t, eng)
	now := noon
	hs.p.Now = func() time.Time { return now }
	logged := func() []string { hs.logMu.Lock(); defer hs.logMu.Unlock(); return append([]string(nil), hs.logs...) }
	hs.do("GET", "/api/summary", "") // reads the engine: logged
	for i := 0; i < 5; i++ {         // the kept counts, within a minute: counted only
		now = now.Add(5 * time.Second)
		hs.do("GET", "/api/summary", "")
	}
	hs.do("HEAD", "/api/summary", "")
	if l := logged(); len(l) != 1 {
		t.Fatalf("logged %d lines: %q", len(l), l)
	}
	// Another request meanwhile is logged as always.
	hs.do("GET", "/", "", as(allowed))
	if l := logged(); len(l) != 2 || !strings.HasPrefix(l[1], `GET "/" 200`) {
		t.Fatalf("the log: %q", l)
	}
	// Past the counts' 30 s, the next request reads the engine: logged at
	// once, with the six answered from the kept counts since the last line.
	now = noon.Add(31 * time.Second)
	hs.do("GET", "/api/summary", "")
	l := logged()
	if len(l) != 3 || !matchesSummaryLog(l[2], `GET "/api/summary" 200`, ` (read the engine; 6 more answered from the kept counts since 12:00:05)`) {
		t.Fatalf("the log: %q", l)
	}
	// Answered from the kept counts within a minute of that line: counted
	// only.
	for i := 0; i < 2; i++ { // 12:00:41 and 12:00:51
		now = now.Add(10 * time.Second)
		hs.do("GET", "/api/summary", "")
	}
	if l := logged(); len(l) != 3 {
		t.Fatalf("logged within the minute: %q", l)
	}
	eng.mu.Lock()
	eng.err = errors.New("the engine went away")
	eng.mu.Unlock()
	hs.p.summary.mu.Lock()
	hs.p.summary.at = now // still fresh: answered from the kept counts
	hs.p.summary.mu.Unlock()
	now = now.Add(31 * time.Second) // the counts kept 31 s ago: read again, and it fails
	hs.do("GET", "/api/summary", "")
	l = logged()
	// (The engine's failure has its own line, before the request's.)
	if len(l) != 5 || l[3] != `engine: "the engine went away"` || !matchesSummaryLog(l[4], `GET "/api/summary" 503`, ` (read the engine; 2 more answered from the kept counts since 12:00:41)`) {
		t.Fatalf("a failure: %q", l)
	}
	// A failure answered from the kept failure is logged at once too.
	now = now.Add(time.Second)
	hs.do("GET", "/api/summary", "")
	if l := logged(); len(l) != 6 || !matchesSummaryLog(l[5], `GET "/api/summary" 503`, "") {
		t.Fatalf("a kept failure: %q", logged())
	}
	// Only kept counts, a minute on: one line with their count.
	eng.mu.Lock()
	eng.err = nil
	eng.mu.Unlock()
	now = now.Add(31 * time.Second)
	hs.do("GET", "/api/summary", "") // a read: logged
	now = now.Add(61 * time.Second)
	hs.p.summary.mu.Lock()
	hs.p.summary.at = now.Add(-time.Second)
	hs.p.summary.mu.Unlock()
	hs.do("GET", "/api/summary", "")
	if l := logged(); len(l) != 8 || l[7] != `"/api/summary": 1 request answered from the kept counts since `+now.UTC().Format("15:04:05") {
		t.Fatalf("the minute's line: %q", logged())
	}
}

// The engine's read for the counts is the page's, not the visitor's: one
// that leaves while it runs doesn't cut it short, and the counts are kept
// for the next.
func TestAVisitorWhoLeavesDoesntCutTheCountsShort(t *testing.T) {
	eng := summaryEngine()
	eng.ctxAware = true
	eng.updates = engine.Updates{Checked: noon, Entries: []engine.EntryState{bazarrUpdate}}
	hs := newHarness(t, eng)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // gone before the engine answers
	w := httptest.NewRecorder()
	hs.h.ServeHTTP(w, httptest.NewRequest("GET", "/api/summary", nil).WithContext(ctx))
	if w.Code != 200 || w.Body.String() != `{"installed":1,"catalog":2,"updates":1}` {
		t.Fatalf("the visitor who left: %d %s", w.Code, w.Body.String())
	}
	if next := hs.do("GET", "/api/summary", ""); next.Code != 200 || next.Body.String() != w.Body.String() {
		t.Fatalf("the next visitor: %d %s", next.Code, next.Body.String())
	}
	checkSummaryReads(t, eng, 1)
}

// panicOnce is an engine whose first catalog read panics.
type panicOnce struct {
	*fakeEngine
	done atomic.Bool
}

func (e *panicOnce) Catalog(ctx context.Context) ([]api.CatalogApp, error) {
	if e.done.CompareAndSwap(false, true) {
		panic("the engine's client blew up")
	}
	return e.fakeEngine.Catalog(ctx)
}

// A read that panics (net/http recovers it) frees its slot, kept as a failure
// for 30 s: the next request answers at once, without waiting on it for
// ever or reading the engine again, and once the 30 s are up the engine is
// read again.
func TestASummaryReadThatPanicsFreesItsSlot(t *testing.T) {
	eng := &panicOnce{fakeEngine: catalogEngine()}
	hs := newPageHarness(t, eng)
	now := noon
	hs.p.Now = func() time.Time { return now }
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("the first read didn't panic")
			}
		}()
		hs.do("GET", "/api/summary", "")
	}()
	got := make(chan *httptest.ResponseRecorder, 1)
	go func() { got <- hs.do("GET", "/api/summary", "") }()
	select {
	case w := <-got:
		if w.Code != 503 || strings.Contains(w.Body.String(), "blew up") || eng.askedFor("Installed") {
			t.Fatalf("after the panic: %d %q, engine asked again: %v", w.Code, w.Body.String(), eng.askedFor("Installed"))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the next request waited on the read that panicked")
	}
	now = now.Add(31 * time.Second)
	if w := hs.do("GET", "/api/summary", ""); w.Code != 200 || w.Body.String() != `{"installed":0,"catalog":1}` {
		t.Fatalf("30 s after the panic: %d %q", w.Code, w.Body.String())
	}
}
