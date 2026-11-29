package page

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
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
	tinyauth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	send := func(name, path string, headers ...string) (*http.Response, http.Header) {
		t.Helper()
		mu.Lock()
		before := len(got)
		mu.Unlock()
		req, err := http.NewRequest("GET", base+path, nil)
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
		resp.Body.Close()
		mu.Lock()
		defer mu.Unlock()
		if len(got) > before {
			return resp, got[len(got)-1]
		}
		return resp, nil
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
