package page

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
)

// TestTheRouteThroughARealCaddy runs deploy/store.caddy in a real Caddy, in
// front of a fake Tinyauth and the real page on a Unix socket, and checks
// what the page gets and what a visitor gets back. It runs only when
// STORE_CADDY names a Caddy binary (the server runs 2.11.9):
//
//	STORE_CADDY=/path/to/caddy go test -run TestTheRouteThroughARealCaddy ./store/page/
//
// The route is used as written, with three things swapped for the test: the
// site address (plain HTTP on a free port), Tinyauth's address and the
// page's socket path.
func TestTheRouteThroughARealCaddy(t *testing.T) {
	bin := os.Getenv("STORE_CADDY")
	if bin == "" {
		t.Skip("set STORE_CADDY to a Caddy binary to run the route end to end")
	}
	dir := t.TempDir()

	// The fake Tinyauth: who is signed in comes from its cookie.
	var asks atomic.Int64 // how often Caddy asked it
	tinyauth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asks.Add(1)
		c, err := r.Cookie("tinyauth-session-test")
		if err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Remote-User", allowed)
		w.Header().Set("Remote-Email", allowed+"@example.org")
		switch c.Value {
		case "oauth":
			w.Header().Set("Remote-Sub", "12345")
			w.Header().Set("Remote-Groups", "admins")
		case "oauth-sub-only":
			w.Header().Set("Remote-Sub", "12345")
		case "ldap":
			w.Header().Set("Remote-Groups", "admins")
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer tinyauth.Close()

	// The real page, on a socket, recording what each request carried.
	hs := newHarness(t, catalogEngine())
	var mu sync.Mutex
	var got []http.Header
	sock := filepath.Join(dir, "page.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	pageSrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Header.Clone())
		mu.Unlock()
		hs.h.ServeHTTP(w, r)
	})}
	go pageSrv.Serve(ln)
	defer pageSrv.Close()

	// The route, as written but for the three swaps.
	port := freePort(t)
	route, err := os.ReadFile("../../deploy/store.caddy")
	if err != nil {
		t.Fatal(err)
	}
	r := string(route)
	for from, to := range map[string]string{
		"store.{$DOMAIN} {": fmt.Sprintf("http://store.example.org:%d {", port),
		"127.0.0.1:3010":    strings.TrimPrefix(tinyauth.URL, "http://"),
		"unix//var/lib/aurora-store-page/sock/page.sock": "unix/" + sock,
	} {
		if !strings.Contains(r, from) {
			t.Fatalf("the route has no %q", from)
		}
		r = strings.ReplaceAll(r, from, to)
	}
	conf := "{\n\tadmin off\n\tauto_https off\n\tpersist_config off\n}\n\n" + r
	if err := os.WriteFile(filepath.Join(dir, "Caddyfile"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "run", "--config", filepath.Join(dir, "Caddyfile"), "--adapter", "caddyfile")
	cmd.Env = append(os.Environ(), "HOME="+dir, "XDG_DATA_HOME="+dir, "XDG_CONFIG_HOME="+dir)
	var caddyOut strings.Builder
	cmd.Stdout, cmd.Stderr = &caddyOut, &caddyOut
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	deadline := time.Now().Add(15 * time.Second)
	for {
		if c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Caddy didn't start:\n%s", caddyOut.String())
		}
		time.Sleep(100 * time.Millisecond)
	}

	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	// sendAs sends a request with no body; it returns the answer, its body,
	// and the headers the page got (nil: it never reached the page).
	sendAs := func(name, method, path string, headers ...string) (*http.Response, string, http.Header) {
		t.Helper()
		mu.Lock()
		before := len(got)
		mu.Unlock()
		req, err := http.NewRequest(method, base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = fmt.Sprintf("store.example.org:%d", port)
		for _, h := range headers {
			k, v, _ := strings.Cut(h, ": ")
			req.Header.Add(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		mu.Lock()
		defer mu.Unlock()
		if len(got) > before {
			return resp, string(b), got[len(got)-1]
		}
		return resp, string(b), nil
	}
	send := func(name, path string, headers ...string) (*http.Response, http.Header) {
		t.Helper()
		resp, _, seen := sendAs(name, "GET", path, headers...)
		return resp, seen
	}
	framed := func(name string, resp *http.Response) {
		t.Helper()
		if v := resp.Header.Values("X-Frame-Options"); len(v) != 1 || v[0] != "DENY" {
			t.Errorf("%s (%d): X-Frame-Options %q", name, resp.StatusCode, v)
		}
		if v := resp.Header.Values("Content-Security-Policy"); len(v) != 1 || !strings.Contains(v[0], "frame-ancestors 'none'") {
			t.Errorf("%s (%d): Content-Security-Policy %q", name, resp.StatusCode, v)
		}
	}
	local := "Cookie: tinyauth-session-test=local; keep=1"

	// Not signed in: Tinyauth answers, the page never sees it.
	resp, seen := send("not signed in", "/")
	if resp.StatusCode != 401 || seen != nil {
		t.Errorf("not signed in: %d, reached the page: %v", resp.StatusCode, seen != nil)
	}
	framed("not signed in", resp)
	resp, seen = send("not signed in, forging a name", "/", "Remote-User: "+allowed, "Remote-Sub: 1")
	if resp.StatusCode != 401 || seen != nil {
		t.Errorf("not signed in, forging a name: %d, reached the page: %v", resp.StatusCode, seen != nil)
	}

	// Signed in locally: the page gets Tinyauth's name and nothing the browser
	// made up, and no Tinyauth cookie.
	for name, extra := range map[string][]string{
		"local":                                nil,
		"local, forging headers":               {"Remote-User: intruder", "Remote-Sub: 1", "Remote-Groups: g", "Remote-Name: x", "remote-email: x@example.org"},
		"local, Connection naming Remote-User": {"Connection: Remote-User"},
		"local, Connection naming Cookie":      {"Connection: Cookie, Remote-User"},
	} {
		resp, seen := send(name, "/", append([]string{local}, extra...)...)
		if resp.StatusCode != 200 || seen == nil {
			t.Errorf("%s: %d, reached the page: %v", name, resp.StatusCode, seen != nil)
			continue
		}
		framed(name, resp)
		if v := seen.Values("Remote-User"); len(v) != 1 || v[0] != allowed {
			t.Errorf("%s: the page got Remote-User %q", name, v)
		}
		for _, h := range []string{"Remote-Sub", "Remote-Groups", "Remote-Name", "Connection"} {
			if _, ok := seen[h]; ok {
				t.Errorf("%s: the page got %s", name, h)
			}
		}
		if c := seen.Get("Cookie"); strings.Contains(c, "tinyauth-") || !strings.Contains(c, "keep=1") {
			t.Errorf("%s: the page got Cookie %q", name, c)
		}
	}

	// OAuth and LDAP logins are refused by Caddy itself, whatever the browser
	// asks the proxy to drop.
	for name, hdrs := range map[string][]string{
		"oauth":                             {"Cookie: tinyauth-session-test=oauth"},
		"oauth, Connection naming them":     {"Cookie: tinyauth-session-test=oauth", "Connection: Remote-Sub, Remote-Groups"},
		"oauth with a sub only":             {"Cookie: tinyauth-session-test=oauth-sub-only"},
		"oauth with a sub only, Connection": {"Cookie: tinyauth-session-test=oauth-sub-only", "Connection: Remote-Sub"},
		"ldap":                              {"Cookie: tinyauth-session-test=ldap"},
		"ldap, Connection naming it":        {"Cookie: tinyauth-session-test=ldap", "Connection: Remote-Groups"},
	} {
		resp, seen := send(name, "/", hdrs...)
		if resp.StatusCode != 403 || seen != nil {
			t.Errorf("%s: %d, reached the page: %v", name, resp.StatusCode, seen != nil)
		}
		framed(name, resp)
	}

	// 2.2's forms and the script's poll go through as the browser sent them:
	// the body, the Origin and Sec-Fetch-Site reach the page past Tinyauth.
	post := func(name, path, body string, headers ...string) *http.Response {
		t.Helper()
		req, err := http.NewRequest("POST", base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = fmt.Sprintf("store.example.org:%d", port)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for _, h := range headers {
			k, v, _ := strings.Cut(h, ": ")
			req.Header.Add(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return resp
	}
	form := "subdomain=subs&group=Download&kuma=on&token=" + url.QueryEscape(Token(testKey, allowed, noon))
	resp = post("a review", "/apps/bazarr/review", form, local, "Origin: "+origin, "Sec-Fetch-Site: same-origin")
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(b), "Every check passed") || len(hs.eng.sentNow()) != 1 || hs.eng.sentNow()[0].User != allowed {
		t.Errorf("a review through Caddy: %d, the engine got %+v", resp.StatusCode, hs.eng.sentNow())
	}
	framed("a review", resp)
	resp = post("a review from elsewhere", "/apps/bazarr/review", form, local, "Origin: https://evil.example")
	resp.Body.Close()
	if resp.StatusCode != 403 || len(hs.eng.sentNow()) != 1 {
		t.Errorf("a review from elsewhere through Caddy: %d", resp.StatusCode)
	}
	resp = post("a review not signed in", "/apps/bazarr/review", form, "Origin: "+origin, "Remote-User: "+allowed)
	resp.Body.Close()
	if resp.StatusCode != 401 || len(hs.eng.sentNow()) != 1 {
		t.Errorf("a review not signed in, through Caddy: %d", resp.StatusCode)
	}
	hs.eng.mu.Lock()
	hs.eng.ops = map[string]api.OpStatus{opInstall: fakeOp(opInstall, "install", "running")}
	hs.eng.mu.Unlock()
	resp, _ = send("the poll", "/apps/bazarr/ops/"+opInstall+"/status", local, "Accept: application/json")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/json" {
		t.Errorf("the poll through Caddy: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	resp, _ = send("the poll not signed in", "/apps/bazarr/ops/"+opInstall+"/status")
	if resp.StatusCode != 401 {
		t.Errorf("the poll not signed in, through Caddy: %d", resp.StatusCode)
	}

	// The dashboard tile: exactly GET /api/summary reaches the page without
	// Tinyauth (never asked), with no Remote-* header, Connection or cookie
	// the browser sent, and the page answers its two counts.
	for name, hdrs := range map[string][]string{
		"the tile, not signed in":                 nil,
		"the tile, forging a name":                {"Remote-User: " + allowed, "Remote-Sub: 1", "Remote-Groups: g", "remote-email: x@example.org", "Remote-Name: x"},
		"the tile, Connection naming Remote-User": {"Connection: Remote-User", "Remote-User: " + allowed},
		"the tile, signed in":                     {local},
		"the tile, an OAuth login's cookie":       {"Cookie: tinyauth-session-test=oauth"},
		"the tile, with a query":                  nil,
	} {
		path := "/api/summary"
		if strings.HasSuffix(name, "query") {
			path += "?x=1"
		}
		before := asks.Load()
		resp, body, seen := sendAs(name, "GET", path, hdrs...)
		if resp.StatusCode != 200 || body != `{"installed":0,"catalog":1}` || seen == nil {
			t.Errorf("%s: %d %q, reached the page: %v", name, resp.StatusCode, body, seen != nil)
			continue
		}
		if asks.Load() != before {
			t.Errorf("%s: Caddy asked Tinyauth", name)
		}
		framed(name, resp)
		for h := range seen {
			if strings.HasPrefix(strings.ToLower(h), "remote-") || h == "Cookie" || h == "Connection" {
				t.Errorf("%s: the page got %s", name, h)
			}
		}
	}
	// Any other method on that path goes to Tinyauth, which stops a visitor
	// who isn't signed in: HEAD too (the route lets GET past, nothing else).
	for _, method := range []string{"HEAD", "POST", "PUT", "DELETE", "PATCH", "OPTIONS"} {
		before := asks.Load()
		resp, _, seen := sendAs("the tile's path, "+method, method, "/api/summary", "Remote-User: "+allowed)
		if resp.StatusCode != 401 || seen != nil || asks.Load() == before {
			t.Errorf("%s /api/summary, not signed in: %d, reached the page: %v, Tinyauth asked: %v", method, resp.StatusCode, seen != nil, asks.Load() != before)
		}
		framed(method+" /api/summary", resp)
	}
	// Signed in, a POST there reaches the page as any form does, which
	// refuses it without its Origin and token.
	if resp, _, seen := sendAs("a POST to the tile's path, signed in", "POST", "/api/summary", local); resp.StatusCode != 403 || seen == nil {
		t.Errorf("a POST to the tile's path, signed in: %d, reached the page: %v", resp.StatusCode, seen != nil)
	}
	// Any other path goes to Tinyauth, which stops a visitor who isn't
	// signed in before the page.
	for _, path := range []string{"/", "/installed", "/activity", "/static/style.css", "/api/summary/", "/api/summaryx", "/api", "/api/",
		"/api/summary%2F", "/api/summary/x", "/apps/bazarr/ops/" + opInstall + "/status"} {
		before := asks.Load()
		resp, body, seen := sendAs("not signed in, "+path, "GET", path, "Remote-User: "+allowed)
		if resp.StatusCode != 401 || seen != nil || asks.Load() == before || strings.Contains(body, `"installed"`) {
			t.Errorf("%s, not signed in: %d, reached the page: %v, Tinyauth asked: %v", path, resp.StatusCode, seen != nil, asks.Load() != before)
		}
	}
	// Spellings Caddy's path matcher takes for /api/summary too (it ignores
	// case, reads escapes and merges slashes) reach the page with no name,
	// which refuses them: never the counts.
	for _, path := range []string{"/API/SUMMARY", "/api/Summary", "/api/%73ummary", "/api//summary", "//api/summary"} {
		resp, body, seen := sendAs("not signed in, "+path, "GET", path, "Remote-User: "+allowed)
		switch {
		case resp.StatusCode == 200 || strings.Contains(body, `"installed"`):
			t.Errorf("%s, not signed in: %d %q", path, resp.StatusCode, body)
		case seen == nil && resp.StatusCode != 401:
			t.Errorf("%s, not signed in: %d without the page", path, resp.StatusCode)
		case seen != nil && (resp.StatusCode != 403 || seen.Get("Remote-User") != ""):
			t.Errorf("%s, not signed in, reached the page: %d, Remote-User %q", path, resp.StatusCode, seen.Get("Remote-User"))
		case seen != nil:
			t.Logf("%s, not signed in: Caddy let it past Tinyauth; the page refused it (%d)", path, resp.StatusCode)
		}
	}

	// Caddy's own error, with the page down, still forbids framing.
	pageSrv.Close()
	resp, _ = send("the page down", "/", local)
	if resp.StatusCode != 502 {
		t.Errorf("the page down: %d", resp.StatusCode)
	}
	framed("the page down", resp)
	if t.Failed() {
		t.Logf("Caddy's output:\n%s", caddyOut.String())
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}
