package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

const proposerUID = 991

// proposeHandler is the proposer's socket for a test engine, the caller's
// uid a knob (the proposer's to start).
func proposeHandler(t *testing.T) (http.Handler, *engine.Engine, *atomic.Int64) {
	t.Helper()
	_, e, srv := setupServer(t, slowProbe{})
	uid := &atomic.Int64{}
	uid.Store(proposerUID)
	p := &ProposeServer{Main: srv, ProposerUID: proposerUID, Peer: func(*http.Request) (int, error) { return int(uid.Load()), nil }}
	return p.Handler(), e, uid
}

func call(h http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	var b bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&b).Encode(body)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, path, &b))
	return w
}

// Only the proposer's uid is answered: never root (it has the main socket),
// nobody (65532), the page or anyone else.
func TestTheProposersSocketAnswersTheProposerOnly(t *testing.T) {
	h, _, uid := proposeHandler(t)
	for _, caller := range []int64{0, 65532, pageUID, 1234, -1} {
		uid.Store(caller)
		for _, pat := range ProposeRoutes {
			method, path, _ := strings.Cut(pat, " ")
			if w := call(h, method, path, freshRSS()); w.Code != 403 {
				t.Errorf("uid %d %s: %d", caller, pat, w.Code)
			}
		}
	}
	// Neither missing peer credentials nor an errored read returning the
	// expected UID authenticates a request.
	for _, peer := range []func(*http.Request) (int, error){
		nil, func(*http.Request) (int, error) { return proposerUID, errors.New("no credentials") },
	} {
		p := (&ProposeServer{Main: &Server{}, ProposerUID: proposerUID, Peer: peer}).Handler()
		for _, pat := range ProposeRoutes {
			method, path, _ := strings.Cut(pat, " ")
			if w := call(p, method, path, nil); w.Code != 403 {
				t.Errorf("unidentified peer %s: %d", pat, w.Code)
			}
		}
	}
	uid.Store(proposerUID)
	for _, pat := range []string{"GET /v1/catalog", "GET /v1/installed", "GET /v1/drafts", "GET /v1/updates"} {
		method, path, _ := strings.Cut(pat, " ")
		if w := call(h, method, path, nil); w.Code != 200 {
			t.Errorf("the proposer's %s: %d %s", pat, w.Code, w.Body)
		}
	}
	// A proposer uid of root or nobody answers nobody, the uid's own caller
	// included.
	for _, bad := range []int{0, 65532, -1} {
		_, _, srv := setupServer(t, slowProbe{})
		p := (&ProposeServer{Main: srv, ProposerUID: bad, Peer: func(*http.Request) (int, error) { return bad, nil }}).Handler()
		if w := call(p, "GET", "/v1/catalog", nil); w.Code != 403 {
			t.Errorf("proposer uid %d: %d", bad, w.Code)
		}
	}
}

// The positive list is written out: a route added to it is a
// change to this test, never a slip.
func TestTheProposersRoutes(t *testing.T) {
	want := []string{"GET /v1/catalog", "GET /v1/installed", "POST /v1/propose", "GET /v1/drafts", "GET /v1/updates", "POST /v1/updates/check", "POST /v1/updates/preview", "POST /v1/updates/apply", "POST /v1/updates/lookup"}
	if strings.Join(ProposeRoutes, "|") != strings.Join(want, "|") {
		t.Errorf("ProposeRoutes: %q", ProposeRoutes)
	}
}

// As the proposer, every main socket route outside the positive list is refused,
// read from the main socket's own list, so a route added there later is
// refused here too; so is any other path or method.
func TestTheProposersSocketRefusesEveryOtherRoute(t *testing.T) {
	h, _, _ := proposeHandler(t)
	_, _, srv := setupServer(t, slowProbe{})
	allowed := map[string]bool{}
	for _, pat := range ProposeRoutes {
		allowed[pat] = true
	}
	n := 0
	for _, rt := range srv.routes() {
		if allowed[rt.pattern] {
			continue
		}
		n++
		method, path, _ := strings.Cut(rt.pattern, " ")
		path = strings.ReplaceAll(path, "{id}", "20261128T090000000000000-install-bazarr")
		if w := call(h, method, path, Request{App: "bazarr"}); w.Code != 403 {
			t.Errorf("%s: %d %s", rt.pattern, w.Code, w.Body)
		}
	}
	if n < 10 {
		t.Fatalf("only %d other routes checked", n)
	}
	for _, rq := range [][2]string{{"POST", "/v1/catalog"}, {"DELETE", "/v1/drafts"}, {"GET", "/v1/propose"}, {"GET", "/"}, {"GET", "/v1/catalog/x"}, {"GET", "/V1/CATALOG"}, {"POST", "/v1/update-all"}, {"POST", "/v1/updates"}} {
		if w := call(h, rq[0], rq[1], nil); w.Code != 403 {
			t.Errorf("%s %s: %d", rq[0], rq[1], w.Code)
		}
	}
}

func TestProposerUpdatesOnlyExposeCachedFacts(t *testing.T) {
	h, e, _ := proposeHandler(t)
	w := call(h, "GET", "/v1/updates", nil)
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"entries":[]}` {
		t.Fatalf("no saved check: %d %s", w.Code, w.Body)
	}
	const fixture = `{"checked":"2026-12-07T08:17:00Z","asked":"person","note":"internal",
		"entries":[{"name":"sonarr","state":"update","ref":"private.example/sonarr","candidate":"sha256:test","reason":"internal"},
		{"name":"radarr","state":"unrecognized internal text"}]}`
	if err := os.MkdirAll(e.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.StateDir, "updates.json"), []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}
	w = call(h, "GET", "/v1/updates", nil)
	const want = `{"partial":true,"checked":"2026-12-07T08:17:00Z","entries":[{"app":"sonarr","state":"update"},{"app":"radarr","state":"unknown"}]}`
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != want {
		t.Fatalf("cached update result: %d %s", w.Code, w.Body)
	}
}

// Its catalog is the App IDs and the names a draft can't take, nothing of
// the entries' text; its installed list is App IDs only; what it proposes is
// recorded as Lumi's.
func TestTheProposersAnswers(t *testing.T) {
	h, e, _ := proposeHandler(t)
	w := call(h, "GET", "/v1/catalog", nil)
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &keys); err != nil || len(keys) != 3 || keys["ids"] == nil || keys["taken"] == nil || keys["reserved"] == nil {
		t.Fatalf("catalog: %v %s", err, w.Body)
	}
	var cat ProposeCatalog
	_ = json.Unmarshal(w.Body.Bytes(), &cat)
	if len(cat.IDs) != len(catalog.Apps) || len(cat.Taken) != len(catalog.Taken) || len(cat.Reserved) != len(catalog.Reserved) || !contains(cat.Taken, "sonarr") || !contains(cat.Reserved, "store") {
		t.Errorf("catalog: %+v", cat)
	}
	for _, a := range catalog.Apps {
		for _, text := range append(append([]string{a.Name, a.Summary}, a.Notes...), a.Risks...) {
			if text != a.ID && strings.Contains(w.Body.String(), text) {
				t.Errorf("the proposer's catalog holds %q", text)
			}
		}
	}
	w = call(h, "POST", "/v1/propose", freshRSS())
	var p Proposed
	if err := json.Unmarshal(w.Body.Bytes(), &p); w.Code != 200 || err != nil || p.ID == "" {
		t.Fatalf("propose: %d %s", w.Code, w.Body)
	}
	ds, err := e.Drafts()
	if err != nil || len(ds) != 1 || ds[0].By != engine.ProposerLumi {
		t.Errorf("drafts: %v %+v", err, ds)
	}
	if w := call(h, "POST", "/v1/propose", freshRSS()); w.Code != 409 || !strings.Contains(w.Body.String(), engine.ReasonDraftLive) {
		t.Errorf("a second: %d %s", w.Code, w.Body)
	}
	if w := call(h, "GET", "/v1/drafts", nil); w.Code != 200 || !strings.Contains(w.Body.String(), p.ID) {
		t.Errorf("drafts: %d %s", w.Code, w.Body)
	}
	// A draft, as the proposer gets it: these fields and no other (never who
	// discarded one), whatever the page's list later gains.
	var listed []map[string]json.RawMessage
	_ = json.Unmarshal(call(h, "GET", "/v1/drafts", nil).Body.Bytes(), &listed)
	var keys2 []string
	for k := range listed[0] {
		keys2 = append(keys2, k)
	}
	sort.Strings(keys2)
	if strings.Join(keys2, ",") != "app,by,draft,id,proposed,state" {
		t.Errorf("a listed draft's fields: %v", keys2)
	}
	if !sort.StringsAreSorted(cat.Taken) || !sort.StringsAreSorted(cat.Reserved) || !sort.StringsAreSorted(cat.IDs) {
		t.Error("the catalog's lists aren't sorted")
	}
	// A body past the draft limit is refused before it's read whole.
	big := `{"image":"` + strings.Repeat("a", catalog.MaxDraftBytes+10) + `"}`
	wb := httptest.NewRecorder()
	h.ServeHTTP(wb, httptest.NewRequest("POST", "/v1/propose", strings.NewReader(big)))
	if wb.Code != 400 {
		t.Errorf("a big body: %d", wb.Code)
	}
	w = call(h, "GET", "/v1/installed", nil)
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != "[]" {
		t.Errorf("installed: %d %s", w.Code, w.Body)
	}
	// An installed app is its App ID, and nothing else of its record.
	dir := filepath.Join(e.StackDir, "apps", "bazarr")
	if err := mkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	rec, _ := json.Marshal(engine.Record{App: "bazarr", Settings: catalog.Settings{Subdomain: "subs", Group: "Download"}, Op: "20261128T090000000000000-install-bazarr", Image: "x"})
	if err := writeFile(filepath.Join(dir, "store.json"), rec); err != nil {
		t.Fatal(err)
	}
	w = call(h, "GET", "/v1/installed", nil)
	if strings.TrimSpace(w.Body.String()) != `[{"app":"bazarr"}]` {
		t.Errorf("installed: %s", w.Body)
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// LimitListener holds the connection past its cap until one closes, and
// its Close ends an Accept that waits.
func TestLimitListener(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "s.sock")
	raw, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ln := LimitListener(raw, 1)
	accepted := make(chan net.Conn, 2)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				close(accepted)
				return
			}
			accepted <- c
		}
	}()
	c1, _ := net.Dial("unix", sock)
	defer c1.Close()
	first := <-accepted
	c2, _ := net.Dial("unix", sock)
	defer c2.Close()
	select {
	case <-accepted:
		t.Fatal("a second connection past the cap")
	case <-time.After(100 * time.Millisecond):
	}
	first.Close()
	var second net.Conn
	select {
	case second = <-accepted:
		defer second.Close() // held, so the next one waits at the cap
	case <-time.After(2 * time.Second):
		t.Fatal("the second connection wasn't taken once the first closed")
	}
	c3, _ := net.Dial("unix", sock)
	defer c3.Close()
	ln.Close()
	select {
	case _, ok := <-accepted:
		if ok {
			t.Error("accepted past the cap after the close")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close didn't end the waiting Accept")
	}
}

// The main socket's undo of an installed draft goes through from its
// record alone, and a catalog app's record naming a draft (edited by hand)
// is still the catalog app's.
func TestTheAPIUndoesAnInstalledDraft(t *testing.T) {
	c, e := setup(t, slowProbe{})
	ctx := t.Context()
	var p Proposed
	if err := c.Do(ctx, "POST", "/v1/propose", freshRSS(), &p); err != nil {
		t.Fatal(err)
	}
	rv, err := e.ReviewDraft(ctx, p.ID, catalog.Choices{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	op, err := e.InstallDraft(ctx, p.ID, catalog.Choices{}, nil, rv.Hash, engine.Who{Via: "page", UID: pageUID, Name: "ronnie"}, nil)
	if err != nil || op.State != "done" {
		t.Fatalf("install: %v %+v", err, op)
	}
	var st Started
	if err := c.Do(ctx, "POST", "/v1/remove", Request{App: "freshrss"}, &st); err != nil || st.Op == "" {
		t.Fatalf("undo: %v %+v", err, st)
	}
	var ost OpStatus
	for i := 0; i < 100 && ost.State != "done"; i++ {
		if err := c.Do(ctx, "GET", "/v1/ops/"+st.Op, nil, &ost); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if ost.State != "done" {
		t.Fatalf("undo: %+v", ost)
	}
	// bazarr's record naming a draft with a bad id: the catalog's app wins.
	dir := filepath.Join(e.StackDir, "apps", "bazarr")
	_ = mkdirAll(dir)
	b, _ := json.Marshal(engine.Record{App: "bazarr", Draft: "../x", HostPort: 9100})
	if err := writeFile(filepath.Join(dir, "store.json"), b); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Removable("bazarr"); err != nil {
		t.Errorf("a catalog app's record naming a draft: %v", err)
	}
}

func mkdirAll(d string) error            { return os.MkdirAll(d, 0o700) }
func writeFile(p string, b []byte) error { return os.WriteFile(p, b, 0o600) }

// failingListener's Accept fails its first fails calls (as a full file table
// does, EMFILE), then hands out one end of a pipe each time.
type failingListener struct {
	mu    sync.Mutex
	fails int
}

func (l *failingListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fails > 0 {
		l.fails--
		return nil, errors.New("accept: too many open files")
	}
	a, b := net.Pipe()
	go func() { _, _ = io.Copy(io.Discard, b) }()
	return a, nil
}
func (l *failingListener) Close() error   { return nil }
func (l *failingListener) Addr() net.Addr { return &net.UnixAddr{Name: "fake", Net: "unix"} }

// A failed Accept gives its slot back: after more failures than the cap,
// the listener still takes as many connections as the cap. (Accepts run
// apart, so a leaked slot shows as a wait, not a hung test.)
func TestAFailedAcceptGivesItsSlotBack(t *testing.T) {
	ln := LimitListener(&failingListener{fails: 5}, 2)
	type accepted struct {
		c   net.Conn
		err error
	}
	got := make(chan accepted, 7)
	go func() {
		for i := 0; i < 7; i++ {
			c, err := ln.Accept()
			got <- accepted{c, err}
		}
	}()
	for i := 0; i < 7; i++ {
		select {
		case a := <-got:
			if (i < 5) != (a.err != nil) {
				t.Fatalf("accept %d: %v", i+1, a.err)
			}
			if a.c != nil {
				defer a.c.Close()
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("accept %d never came back: the failed accepts' slots weren't given back", i+1)
		}
	}
	ln.Close() // the goroutine has returned; nothing waits on it
}

// A connection LimitListener accepted still says who is on the other end.
func TestPeerUIDThroughTheCap(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "s.sock")
	raw, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ln := LimitListener(raw, 2)
	defer ln.Close()
	go func() {
		c, err := net.Dial("unix", sock)
		if err == nil {
			defer c.Close()
			time.Sleep(time.Second)
		}
	}()
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if uid, err := PeerUID(c); err != nil || uid != os.Getuid() {
		t.Errorf("PeerUID through the cap: %d %v", uid, err)
	}
}

// A failure on the engine's side reaches the proposer as a fixed sentence,
// never the engine's own words (which name the state folder's files);
// refusals keep theirs.
func TestTheProposerGetsNoEnginePaths(t *testing.T) {
	h, e, _ := proposeHandler(t)
	if w := call(h, "POST", "/v1/propose", catalog.Draft{Image: "nope"}); w.Code != 400 || !strings.Contains(w.Body.String(), engine.ReasonDraftInvalid) {
		t.Fatalf("a refusal: %d %s", w.Code, w.Body.String())
	}
	dir := filepath.Join(e.StateDir, "drafts")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "20261128T090000000000000-broken.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, rq := range []struct {
		method, path string
		body         any
	}{{"GET", "/v1/drafts", nil}, {"POST", "/v1/propose", freshRSS()}} {
		w := call(h, rq.method, rq.path, rq.body)
		if w.Code != 500 || strings.Contains(w.Body.String(), e.StateDir) || strings.Contains(w.Body.String(), "broken") {
			t.Errorf("%s %s: %d %s", rq.method, rq.path, w.Code, w.Body.String())
		}
		var got apiError
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Error == "" || w.Header().Get("Content-Type") != "application/json" {
			t.Errorf("%s %s: not one JSON error: %v %q", rq.method, rq.path, err, w.Body.String())
		}
	}
}

// A HEAD of the proposer's GET routes is answered as the GET, with no
// body (the server drops it); propose's isn't (it's a POST route), nor any
// other.
func TestTheProposersHEADs(t *testing.T) {
	h, _, _ := proposeHandler(t)
	srv := httptest.NewServer(h)
	defer srv.Close()
	head := func(path string) (int, int) {
		t.Helper()
		r, err := http.Head(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, len(b)
	}
	for _, path := range []string{"/v1/catalog", "/v1/installed", "/v1/drafts", "/v1/updates"} {
		if code, n := head(path); code != 200 || n != 0 {
			t.Errorf("HEAD %s: %d, %d bytes", path, code, n)
		}
	}
	for _, path := range []string{"/v1/propose", "/v1/activity", "/"} {
		if code, _ := head(path); code != 403 {
			t.Errorf("HEAD %s: %d", path, code)
		}
	}
}

// The proposer uses the same lock and manual scan window as the main socket.
func TestProposerCheckSharesLockAndCooldown(t *testing.T) {
	release := make(chan struct{})
	_, _, srv, uid := setupRun(t, slowProbe{}, blockRun{release})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	h := (&ProposeServer{Main: srv, ProposerUID: proposerUID, Peer: func(*http.Request) (int, error) { return proposerUID, nil }}).Handler()
	const path = "/v1/updates/check"
	if w := call(h, "POST", path, CheckRequest{User: "page"}); w.Code != 400 {
		t.Fatalf("proposer supplied a user: %d", w.Code)
	}
	var started CheckStarted
	if w := call(h, "POST", path, struct{}{}); w.Code != 202 || json.Unmarshal(w.Body.Bytes(), &started) != nil || !started.Checking || started.Started.IsZero() {
		t.Fatalf("scan: %d %s", w.Code, w.Body)
	}
	if w := call(srv.Handler(), "POST", path, nil); w.Code != 409 {
		t.Fatalf("CLI while scanning: %d", w.Code)
	}
	if w := call(h, "POST", path, struct{}{}); w.Code != 409 {
		t.Fatalf("proposer while scanning: %d", w.Code)
	}
	unblock()
	srv.Wait()
	var list ProposeUpdates
	if w := call(h, "GET", "/v1/updates", nil); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &list) != nil || list.Checking || list.CheckAgain.Sub(started.Started) != 15*time.Minute {
		t.Fatalf("scan window: %d %s", w.Code, w.Body)
	}
	uid.Store(pageUID)
	for _, w := range []*httptest.ResponseRecorder{
		call(h, "POST", path, struct{}{}),
		call(srv.Handler(), "POST", path, CheckRequest{User: "page"}),
	} {
		if w.Code != 429 || w.Header().Get("Retry-After") == "" {
			t.Errorf("cooldown: %d %s", w.Code, w.Body)
		}
	}
}

func TestProposerUpdateBodiesAndLookup(t *testing.T) {
	h, e, _ := proposeHandler(t)
	post := func(route string, body any, code int) string {
		t.Helper()
		w := call(h, "POST", "/v1/updates/"+route, body)
		if w.Code != code {
			t.Fatalf("%s: %d %s", route, w.Code, w.Body)
		}
		return strings.TrimSpace(w.Body.String())
	}
	const id = "aaaaaaaaaaaa"
	app := map[string]string{"app": "sonarr"}
	lookup := map[string]string{"app": "sonarr", "id": id}
	for _, route := range []string{"preview", "apply", "lookup"} {
		post(route, map[string]string{"app": "sonarr", "id": id, "candidate": "caller-selected"}, 400)
	}
	post("apply", ApplyRequest{Name: "sonarr", Running: "old", Candidate: "new"}, 400)
	post("preview", map[string]string{"app": "../sonarr"}, 400)
	post("lookup", map[string]string{"app": "sonarr", "id": "../bad"}, 400)

	running, candidate := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	list := `{"checked":"2026-12-07T08:17:00Z","entries":[{"name":"sonarr","state":"update","running":"` + running + `","candidate":"` + candidate + `","reason":"internal","ref":"private.example/sonarr"}]}`
	if err := mkdirAll(e.StateDir); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(filepath.Join(e.StateDir, "updates.json"), []byte(list)); err != nil {
		t.Fatal(err)
	}
	var preview map[string]json.RawMessage
	body := post("preview", app, 200)
	if err := json.Unmarshal([]byte(body), &preview); err != nil || len(preview) != 2 || string(preview["enabled"]) != "false" ||
		!strings.Contains(string(preview["card"]), "sonarr, sonarr4k") || !strings.Contains(body, running) || !strings.Contains(body, candidate) ||
		strings.Contains(body, "internal") || strings.Contains(body, "private.example") {
		t.Fatalf("disabled preview: %s", body)
	}
	var refused apiError
	body = post("apply", engine.LumiRequest{App: "sonarr", ID: id, Pressed: time.Now().Unix()}, 400)
	if err := json.Unmarshal([]byte(body), &refused); err != nil || refused.Reason != ReasonRefused || strings.Contains(body, e.StateDir) {
		t.Fatalf("disabled apply: %s", body)
	}
	if got := post("lookup", lookup, 200); got != `{"op":""}` {
		t.Fatalf("unexpected operation: %s", got)
	}

	// Only the operation ID and fixed states cross the socket.
	const op = "20261207T081700000000000-update-sonarr"
	dir := filepath.Join(e.StateDir, "journal", op)
	if err := mkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	record := `{"id":"` + op + `","kind":"update","app":"sonarr","state":"rolled_back","error":"internal","by":{"via":"lumi","approval":"` + id + `","uid":991,"name":"123456789012345678"}}`
	if err := writeFile(filepath.Join(dir, "op.json"), []byte(record)); err != nil {
		t.Fatal(err)
	}
	if got := post("lookup", lookup, 200); got != `{"op":"`+op+`","state":"rolled_back"}` {
		t.Fatalf("lookup: %s", got)
	}
	post("lookup", map[string]string{"app": "radarr", "id": id}, 400)
	for _, tc := range []struct{ state, phase, want string }{
		{"rolled_back", "probing", `,"phase":"probing"`},
		{"abandoned", "stopping", `,"phase":"stopping"`},
		{"done", "probing", ""},
		{"rolled_back", "private details", ""},
	} {
		row := strings.Replace(record, `"state":"rolled_back"`, `"state":"`+tc.state+`","update":{"phase":"`+tc.phase+`","reason":"private"}`, 1)
		if err := writeFile(filepath.Join(dir, "op.json"), []byte(row)); err != nil {
			t.Fatal(err)
		}
		if got := post("lookup", lookup, 200); got != `{"op":"`+op+`","state":"`+tc.state+`"`+tc.want+`}` {
			t.Fatalf("lookup state %s phase %s: %s", tc.state, tc.phase, got)
		}
	}
	if err := writeFile(filepath.Join(dir, "op.json"), []byte("{")); err != nil {
		t.Fatal(err)
	}
	if got := post("lookup", lookup, 400); strings.Contains(got, op) || strings.Contains(got, e.StateDir) {
		t.Fatalf("journal detail in lookup refusal: %s", got)
	}
}

func TestProposerUpdateRequiresOneBoundedObject(t *testing.T) {
	h, _, _ := proposeHandler(t)
	post := func(route, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/v1/updates/"+route, strings.NewReader(body)))
		return w
	}
	const limit = 64 << 10
	for route, object := range map[string]string{
		"check":   `{}`,
		"preview": `{"app":"sonarr"}`,
		"lookup":  `{"app":"sonarr","id":"aaaaaaaaaaaa"}`,
		"apply":   `{"app":"sonarr","id":"aaaaaaaaaaaa","pressed":1,"signature":"00"}`,
	} {
		for name, body := range map[string]string{
			"null": "null", "array": "[]", "unknown field": `{"image":"ignored"}`,
			"second object": object + "\n{}", "trailing junk": object + "x",
			"oversize": object + strings.Repeat(" ", limit-len(object)+1),
		} {
			w := post(route, body)
			var refusal apiError
			if w.Code != 400 || json.Unmarshal(w.Body.Bytes(), &refusal) != nil || refusal.Error == "" || refusal.Reason != "" {
				t.Errorf("%s %s reached the engine: %d %s", route, name, w.Code, w.Body)
			}
		}
	}
	for _, body := range []string{
		`{"app":"sonarr","app":"radarr"}`, `{"app":"sonarr","App":"radarr"}`, `{"APP":"sonarr"}`,
	} {
		if w := post("preview", body); w.Code != 400 {
			t.Errorf("ambiguous preview accepted: %s", body)
		}
	}
	const preview = " \n" + `{"app":"sonarr"}`
	if w := post("preview", preview+strings.Repeat(" ", limit-len(preview))); w.Code != 200 {
		t.Fatalf("single object at limit: %d %s", w.Code, w.Body)
	}
}
