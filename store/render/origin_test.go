package render

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// Every catalog app's route is pinned byte for byte: the origin check is a
// draft's alone (desktop drafts, step 1.2).
func TestEveryCatalogAppsRouteIsPinned(t *testing.T) {
	for _, a := range catalog.Apps {
		r := Caddy(a, a.Defaults())
		golden(t, a.ID+".caddy", r)
		if strings.Contains(r, "other_origin") {
			t.Errorf("%s: a catalog app's route has the origin check", a.ID)
		}
	}
}

// Every draft's route starts with the origin check, for its own subdomain,
// before any other handle; the rest is a route as before.
func TestADraftsRouteRefusesOtherOriginsFirst(t *testing.T) {
	a := firefox().App(9107, catalog.Choices{}, catalog.ProposerLumi)
	golden(t, "draft-firefox.caddy", Caddy(a, a.Defaults()))
	a = freshRSS().App(9105, catalog.Choices{StackNetwork: true}, catalog.ProposerRoot)
	golden(t, "draft-freshrss.caddy", Caddy(a, a.Defaults()))

	for _, d := range []catalog.Draft{firefox(), freshRSS(), lidarr()} {
		a := d.App(9108, catalog.Choices{LibraryWrite: true}, catalog.ProposerLumi)
		s := a.Defaults()
		s.Subdomain = "elsewhere"
		r := Caddy(a, s)
		block := strings.Index(r, "\t@other_origin {\n")
		if strings.Count(r, "@other_origin") != 2 || block < 0 || block > strings.Index(r, "\thandle") {
			t.Fatalf("%s: the origin check isn't first:\n%s", a.ID, r)
		}
		if !strings.Contains(r, "\t\tnot header Origin https://elsewhere.{$DOMAIN}\n") || strings.Contains(r, "https://"+a.ID+".") {
			t.Errorf("%s: the origin check isn't for its own subdomain:\n%s", a.ID, r)
		}
		without := strings.Replace(r, r[strings.Index(r, "\t# Only this app's own pages"):strings.Index(r, "\t# Everything else needs")], "", 1)
		plain := a
		plain.Proposed = nil
		if without != Caddy(plain, s) {
			t.Errorf("%s: more than the origin check differs:\n%s", a.ID, r)
		}
	}
}

// A draft's route refuses another origin before Tinyauth, in a real Caddy
// (STORE_CADDY names one), with only its own pages' calls let through: a
// request with no Origin, its own, or a null POST the browser doesn't mark
// as from another site. Its own origin's websocket still reaches the app
// through Tinyauth.
//
//	STORE_CADDY=/path/to/caddy go test -run TestTheDraftRouteRefusesOtherOrigins ./store/render/
func TestTheDraftRouteRefusesOtherOrigins(t *testing.T) {
	bin := os.Getenv("STORE_CADDY")
	if bin == "" {
		t.Skip("set STORE_CADDY to a Caddy binary to run the route in it")
	}
	var asked, reached atomic.Int32
	tinyauth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1) // signed in, but for one path: Tinyauth's 401 carries the frame rule too
		if r.Header.Get("X-Forwarded-Uri") == "/tinyauth-refuses" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
	}))
	defer tinyauth.Close()
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		if r.URL.Path == "/own-frame-rule" {
			w.Header().Set("X-Frame-Options", "DENY")
		}
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			io.WriteString(w, "the app")
			return
		}
		sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		c, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer c.Close()
		fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n",
			base64.StdEncoding.EncodeToString(sum[:]))
		rw.Flush()
	}))
	defer app.Close()

	a := firefox().App(9107, catalog.Choices{}, catalog.ProposerLumi)
	route := Caddy(a, a.Defaults())
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "route.caddy"), []byte(route), 0o600); err != nil {
		t.Fatal(err)
	}
	// As caddy fmt writes it, so a reload doesn't warn.
	if out, err := exec.Command(bin, "fmt", filepath.Join(dir, "route.caddy")).CombinedOutput(); err != nil || string(out) != route {
		t.Errorf("caddy fmt (%v) would write it as:\n%s", err, out)
	}
	port := freePort(t)
	r := route
	for from, to := range map[string]string{
		"firefox.{$DOMAIN} {": fmt.Sprintf("http://firefox.example.org:%d {", port),
		TinyauthAddr:          strings.TrimPrefix(tinyauth.URL, "http://"),
		"127.0.0.1:9107\n":    strings.TrimPrefix(app.URL, "http://") + "\n",
	} {
		if !strings.Contains(r, from) {
			t.Fatalf("the route has no %q", from)
		}
		r = strings.ReplaceAll(r, from, to)
	}
	if !strings.Contains(r, "not header Origin https://firefox.{$DOMAIN}\n") {
		t.Fatalf("the origin check isn't as written:\n%s", r)
	}
	conf := "{\n\tadmin off\n\tauto_https off\n\tpersist_config off\n}\n\n" + r
	if err := os.WriteFile(filepath.Join(dir, "Caddyfile"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "run", "--config", filepath.Join(dir, "Caddyfile"), "--adapter", "caddyfile")
	// The stack's .env sets DOMAIN; unset, the app's own origin is refused.
	cmd.Env = append(os.Environ(), "HOME="+dir, "XDG_DATA_HOME="+dir, "XDG_CONFIG_HOME="+dir, "DOMAIN=example.org")
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Caddy didn't start:\n%s", out.String())
		}
		time.Sleep(100 * time.Millisecond)
	}

	const (
		own   = "https://firefox.example.org"
		other = "https://music.example.org"
		ws    = "Upgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n"
		form  = "Content-Type: application/x-www-form-urlencoded\r\nContent-Length: 3\r\n"
	)
	cases := []struct {
		name, method, target, headers, body string
		want                                int    // 403: refused before Tinyauth
		frame                               string // X-Frame-Options, when not SAMEORIGIN
	}{
		{"another origin's GET", "GET", "/", "Origin: " + other + "\r\n", "", 403, ""},
		{"another origin's POST", "POST", "/", "Origin: " + other + "\r\n" + form, "a=b", 403, ""},
		{"another origin's websocket", "GET", "/websockify", "Origin: " + other + "\r\n" + ws, "", 403, ""},
		{"http:// of its own host", "GET", "/", "Origin: http://firefox.example.org\r\n", "", 403, ""},
		{"its host in capitals", "GET", "/", "Origin: https://FIREFOX.EXAMPLE.ORG\r\n", "", 403, ""},
		{"null on a GET", "GET", "/", "Origin: null\r\n", "", 403, ""},
		{"null on a websocket", "GET", "/websockify", "Origin: null\r\n" + ws, "", 403, ""},
		{"a null POST marked same-site", "POST", "/", "Origin: null\r\nSec-Fetch-Site: same-site\r\n" + form, "a=b", 403, ""},
		{"a null POST marked cross-site", "POST", "/", "Origin: null\r\nSec-Fetch-Site: cross-site\r\n" + form, "a=b", 403, ""},
		{"a null CONNECT", "CONNECT", "firefox.example.org:443", "Origin: null\r\n", "", 403, ""},
		{"a null PUT", "PUT", "/", "Origin: null\r\n" + form, "a=b", 403, ""},
		{"a null DELETE", "DELETE", "/", "Origin: null\r\n", "", 403, ""},
		{"no origin", "GET", "/", "", "", 200, ""},
		{"its own origin", "GET", "/", "Origin: " + own + "\r\n", "", 200, ""},
		{"its own origin's POST", "POST", "/", "Origin: " + own + "\r\n" + form, "a=b", 200, ""},
		{"a null form POST marked same-origin", "POST", "/", "Origin: null\r\nSec-Fetch-Site: same-origin\r\n" + form, "a=b", 200, ""},
		{"a null form POST with no Sec-Fetch-Site", "POST", "/", "Origin: null\r\n" + form, "a=b", 200, ""},
		{"its own origin's websocket", "GET", "/websockify", "Origin: " + own + "\r\n" + ws, "", 101, ""},
		{"Tinyauth refusing its own origin", "GET", "/tinyauth-refuses", "Origin: " + own + "\r\n", "", 401, ""},
		{"the app's own frame rule", "GET", "/own-frame-rule", "Origin: " + own + "\r\n", "", 200, "DENY"},
	}
	for _, c := range cases {
		asked.Store(0)
		reached.Store(0)
		conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			t.Fatal(err)
		}
		closing := "Connection: close\r\n"
		if strings.Contains(c.headers, "Upgrade:") {
			closing = ""
		}
		// Written by hand, so every header goes as it is.
		fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: firefox.example.org\r\n%s%s\r\n%s", c.method, c.target, c.headers, closing, c.body)
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: c.method})
		if err != nil {
			conn.Close()
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		resp.Body.Close()
		conn.Close()
		// Every answer, refused or passed, carries the frame rule: Caddy's
		// (SAMEORIGIN), or the app's own, never both.
		frame := c.frame
		if frame == "" {
			frame = "SAMEORIGIN"
		}
		if got := resp.Header.Values("X-Frame-Options"); len(got) != 1 || got[0] != frame {
			t.Errorf("%s: X-Frame-Options %q, want %q", c.name, got, frame)
		}
		gotAsked, gotReached := asked.Load(), reached.Load()
		switch {
		case resp.StatusCode != c.want:
			t.Errorf("%s: %d, want %d", c.name, resp.StatusCode, c.want)
		case c.want == 403 && (gotAsked != 0 || gotReached != 0):
			t.Errorf("%s: refused, but Tinyauth was asked %d times and the app reached %d", c.name, gotAsked, gotReached)
		case c.want == 401 && (gotAsked != 1 || gotReached != 0):
			t.Errorf("%s: Tinyauth was asked %d times and the app reached %d, want Tinyauth once and the app never", c.name, gotAsked, gotReached)
		case c.want != 403 && c.want != 401 && (gotAsked != 1 || gotReached != 1):
			t.Errorf("%s: Tinyauth was asked %d times and the app reached %d, want once each", c.name, gotAsked, gotReached)
		}
	}
}
