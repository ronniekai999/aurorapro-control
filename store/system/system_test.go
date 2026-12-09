package system

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/ronniekai999/aurorapro-control/store/engine"
)

func port(t *testing.T, url string) int {
	t.Helper()
	p, err := strconv.Atoi(url[strings.LastIndex(url, ":")+1:])
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestHealth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.WriteHeader(200)
		case "/moved":
			http.Redirect(w, r, "/ok", http.StatusFound)
		default:
			w.WriteHeader(500)
		}
	}))
	defer srv.Close()
	h := HTTP{}
	p := port(t, srv.URL)
	if err := h.Health(context.Background(), p, "/ok"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/moved", "/broken"} {
		if err := h.Health(context.Background(), p, path); err == nil {
			t.Errorf("%s passed", path)
		}
	}
}

// A draft's front page passes on 2xx, 3xx (not followed), 401 and 403, and
// fails on anything else; a hand-made app's health check stays exact-200.
func TestFrontPage(t *testing.T) {
	code := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			w.WriteHeader(418)
			return
		}
		if code == 302 {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		w.WriteHeader(code)
	}))
	defer srv.Close()
	h := HTTP{}
	p := port(t, srv.URL)
	for _, c := range []struct {
		code int
		ok   bool
	}{{200, true}, {204, true}, {302, true}, {307, true}, {401, true}, {403, true}, {400, false}, {404, false}, {405, false}, {500, false}, {503, false}} {
		code = c.code
		if err := h.FrontPage(context.Background(), p); (err == nil) != c.ok {
			t.Errorf("%d: %v", c.code, err)
		}
		if c.code != 200 {
			if err := h.Health(context.Background(), p, "/"); err == nil {
				t.Errorf("%d passed a hand-made app's health check", c.code)
			}
		}
	}
	srv.Close()
	if err := h.FrontPage(context.Background(), p); err == nil {
		t.Error("no answer passed")
	}
}

// Address must see Tinyauth's answer at the root (a redirect to auth.* or a
// 401), never the app's, and the app's 200 at the public health path.
func TestAddress(t *testing.T) {
	cases := map[string]struct {
		root   func(w http.ResponseWriter, r *http.Request)
		health int
		public bool
		ok     bool
	}{
		"tinyauth redirect": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://auth.example.org/login?redirect_uri=https%3A%2F%2Fexample.com%2F", http.StatusTemporaryRedirect)
		}, 200, true, true},
		"tinyauth on another host": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://login.example.net/login?redirect_uri=https%3A%2F%2Fexample.com%2F", http.StatusFound)
		}, 200, true, true},
		"another page naming this address": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://auth.example.org/signup?redirect_uri=https%3A%2F%2Fexample.com%2F", http.StatusFound)
		}, 200, true, false},
		"tinyauth's error page": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://auth.example.org/error", http.StatusFound)
		}, 200, true, false},
		"login for another address": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://auth.example.org/login?redirect_uri=https%3A%2F%2Fother.example.com%2F", http.StatusFound)
		}, 200, true, false},
		"tinyauth 401": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Tinyauth-Location", "https://auth.example.org/login")
			w.WriteHeader(401)
		}, 200, true, true},
		"some other 401 (an app's own login)": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) }, 200, true, false},
		"the app itself":                      {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }, 200, true, false},
		"redirect elsewhere": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://evil.example.net/", http.StatusFound)
		}, 200, true, false},
		"health behind the login": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://auth.example.org/login?redirect_uri=https%3A%2F%2Fexample.com%2F", http.StatusFound)
		}, 401, true, false},
		"no public health": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://auth.example.org/login?redirect_uri=https%3A%2F%2Fexample.com%2F", http.StatusFound)
		}, 500, false, true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var sawHost string
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sawHost = r.Host
				if r.URL.Path == "/api/system/ping" {
					w.WriteHeader(c.health)
					return
				}
				if !strings.Contains(r.UserAgent(), "Mozilla/5.0") {
					w.WriteHeader(418) // Tinyauth answers browsers with its login page; the check must ask as one
					return
				}
				c.root(w, r)
			}))
			defer srv.Close()
			pool := srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
			// httptest's certificate is for example.com.
			h := HTTP{CaddyAddr: srv.Listener.Addr().String(), RootCAs: pool}
			err := h.Address(context.Background(), "example.com", "/api/system/ping", c.public)
			if (err == nil) != c.ok {
				t.Fatalf("got %v, want ok=%v", err, c.ok)
			}
			if sawHost != "" && sawHost != "example.com" {
				t.Fatalf("asked for host %q", sawHost)
			}
		})
	}
	// A certificate that isn't for the name fails.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) }))
	defer srv.Close()
	pool := srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	h := HTTP{CaddyAddr: srv.Listener.Addr().String(), RootCAs: pool}
	if err := h.Address(context.Background(), "bazarr.aurorapro.app", "/", false); err == nil {
		t.Fatal("a wrong certificate passed")
	}
}

// Answers (container updates 1.3: Caddy's probe) takes any HTTP answer at
// the path, through Caddy on the host with the real certificate, as asked
// (no browser's headers): the Store page's own 503 and Caddy's own 502 too.
func TestAnswers(t *testing.T) {
	code := 200
	var saw string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		saw = r.Host + " " + r.RequestURI + " " + r.Header.Get("Accept")
		w.WriteHeader(code)
	}))
	defer srv.Close()
	pool := srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	h := HTTP{CaddyAddr: srv.Listener.Addr().String(), RootCAs: pool}
	for _, code = range []int{200, 401, 404, 502, 503} {
		if err := h.Answers(context.Background(), "example.com", "/api/summary"); err != nil {
			t.Errorf("%d: %v", code, err)
		}
		if saw != "example.com /api/summary " {
			t.Errorf("it asked %q", saw)
		}
	}
	if err := h.Answers(context.Background(), "bazarr.aurorapro.app", "/api/summary"); err == nil {
		t.Error("a wrong certificate passed")
	}
	srv.Close()
	if err := h.Answers(context.Background(), "example.com", "/api/summary"); err == nil {
		t.Error("no answer passed")
	}
}

// Guarded (container updates 1.3: the guard checks) asks a path as sent, as a
// browser would, and takes only Tinyauth's answer for this address: its login
// naming this host and path to come back to (the stack's domain itself, for
// its /sonarr/, as much as the Store page's host).
func TestGuarded(t *testing.T) {
	for name, c := range map[string]struct {
		answer func(w http.ResponseWriter, r *http.Request)
		ok     bool
	}{
		"tinyauth's login for it": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://auth.example.org/login?redirect_uri="+url.QueryEscape("https://example.com"+r.RequestURI), http.StatusTemporaryRedirect)
		}, true},
		"tinyauth's 401": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Tinyauth-Location", "https://auth.example.org/login")
			w.WriteHeader(401)
		}, true},
		"the page itself": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }, false},
		"the page's 503":  {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }, false},
		"a login for another address": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://auth.example.org/login?redirect_uri=https%3A%2F%2Fother.example.com%2F", http.StatusFound)
		}, false},
		// The stack's domain is asked itself (its /sonarr/): a login for a
		// host under it, or for a longer name, isn't its own.
		"a login for a host under it": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://auth.example.org/login?redirect_uri="+url.QueryEscape("https://store.example.com"+r.RequestURI), http.StatusFound)
		}, false},
		"a login for a longer name": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://auth.example.org/login?redirect_uri="+url.QueryEscape("https://example.com.example.org"+r.RequestURI), http.StatusFound)
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			var asked []string
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked = append(asked, r.RequestURI)
				if !strings.Contains(r.UserAgent(), "Mozilla/5.0") || !strings.Contains(r.Header.Get("Accept"), "text/html") {
					w.WriteHeader(418) // Tinyauth answers browsers with its login page
					return
				}
				c.answer(w, r)
			}))
			defer srv.Close()
			pool := srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
			h := HTTP{CaddyAddr: srv.Listener.Addr().String(), RootCAs: pool}
			for _, path := range []string{"/", "/API/SUMMARY", "/api/summary?x", "/sonarr/"} {
				if err := h.Guarded(context.Background(), "example.com", path); (err == nil) != c.ok || errors.Is(err, engine.ErrGuardUnavailable) {
					t.Errorf("%s: %v", path, err)
				}
			}
			if strings.Join(asked, " ") != "/ /API/SUMMARY /api/summary?x /sonarr/" {
				t.Errorf("it asked %q", asked)
			}
			srv.Close()
			if err := h.Guarded(context.Background(), "example.com", "/"); !errors.Is(err, engine.ErrGuardUnavailable) {
				t.Errorf("without an HTTP response: %v", err)
			}
		})
	}
}

// FrontPageAt is FrontPage on a published address (container updates 1.3:
// wg-easy's web port).
func TestFrontPageAt(t *testing.T) {
	code := 302
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			w.WriteHeader(418)
			return
		}
		w.WriteHeader(code)
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	h := HTTP{}
	for _, c := range []struct {
		code int
		ok   bool
	}{{200, true}, {302, true}, {401, true}, {404, false}, {502, false}} {
		code = c.code
		if err := h.FrontPageAt(context.Background(), addr); (err == nil) != c.ok {
			t.Errorf("%d: %v", c.code, err)
		}
	}
	if err := h.FrontPageAt(context.Background(), "example.com:80"); err == nil {
		t.Error("a name that isn't an address passed")
	}
	srv.Close()
	if err := h.FrontPageAt(context.Background(), addr); err == nil {
		t.Error("no answer passed")
	}
}

// Output reads stdout only: what a command says on stderr isn't output.
func TestOutputIsStdoutOnly(t *testing.T) {
	out, err := Exec{}.Output(context.Background(), "sh", "-c", "echo NAME_ONE; echo 'Error: something' >&2; echo NAME_TWO")
	if err != nil || out != "NAME_ONE\nNAME_TWO\n" {
		t.Fatalf("%q %v", out, err)
	}
}

// The key check sends the key as a bearer token (and asks for JSON, as a
// Laravel API wants); a 401 or 403 is the engine's KeyRefused, and nothing
// it returns carries the key or what the app said.
func TestKey(t *testing.T) {
	const key = "7|fakefakefakefakefakefakefakefakefake0001" // obviously fake
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Accept") != "application/json":
			w.WriteHeader(406)
		case r.URL.Path == "/api/v1/results" && r.Header.Get("Authorization") == "Bearer "+key:
			w.WriteHeader(200)
		case r.URL.Path == "/api/v1/results" && r.Header.Get("Authorization") == "Bearer no-ability-key-0000000":
			w.WriteHeader(403)
		case r.URL.Path == "/api/v1/results":
			w.WriteHeader(401)
			w.Write([]byte(`{"message":"` + r.Header.Get("Authorization") + `"}`))
		default:
			w.WriteHeader(500)
		}
	}))
	defer srv.Close()
	h := HTTP{}
	p := port(t, srv.URL)
	if err := h.Key(context.Background(), p, "/api/v1/results", key); err != nil {
		t.Fatal(err)
	}
	for k, status := range map[string]int{"wrong-key-0000000000": 401, "no-ability-key-0000000": 403} {
		err := h.Key(context.Background(), p, "/api/v1/results", k)
		var kr *engine.KeyRefused
		if !errors.As(err, &kr) || kr.Status != status || strings.Contains(err.Error(), k) {
			t.Errorf("%d: %v", status, err)
		}
	}
	if err := h.Key(context.Background(), p, "/elsewhere", key); err == nil || strings.Contains(err.Error(), key) {
		t.Errorf("a 500: %v", err)
	}
	srv.Close()
	if err := h.Key(context.Background(), p, "/api/v1/results", key); err == nil || strings.Contains(err.Error(), key) {
		t.Errorf("no answer: %v", err)
	}
}

// HealthAt asks an address an update read from Docker (rule 4.8): only a
// 200 answers, a redirect isn't followed, and anything but an IP address
// and port, or a path, is refused before a request is made.
func TestHealthAt(t *testing.T) {
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		switch r.URL.Path {
		case "/ok":
			w.WriteHeader(200)
		case "/moved":
			http.Redirect(w, r, "/ok", http.StatusFound)
		default:
			w.WriteHeader(500)
		}
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	ctx := context.Background()
	if err := (HTTP{}).HealthAt(ctx, addr, "/ok"); err != nil {
		t.Errorf("a 200: %v", err)
	}
	for path, want := range map[string]string{"/broken": "answered 500", "/moved": "answered 302"} {
		if err := (HTTP{}).HealthAt(ctx, addr, path); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", path, err, want)
		}
	}
	n := asked
	for _, c := range [][2]string{{"localhost:" + strconv.Itoa(port(t, srv.URL)), "/ok"}, {"127.0.0.1:0", "/ok"}, {"127.0.0.1", "/ok"}, {addr, "ok"}} {
		if err := (HTTP{}).HealthAt(ctx, c[0], c[1]); err == nil {
			t.Errorf("%q %q was asked", c[0], c[1])
		}
	}
	if asked != n {
		t.Errorf("a refused address or path made %d requests", asked-n)
	}
}

// PlexVersion reads the version attribute of Plex's /identity answer, and
// nothing else: another answer, a redirect, or another element is no version.
func TestPlexVersion(t *testing.T) {
	body := map[string]string{
		"plex":  `<?xml version="1.0" encoding="UTF-8"?><MediaContainer size="0" claimed="1" version="1.41.3.9314-a0bfb8370"></MediaContainer>`,
		"other": `<?xml version="1.0"?><Response version="9.9"/>`,
		"text":  `not xml`,
	}
	var serve string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/identity" {
			w.WriteHeader(404)
			return
		}
		switch serve {
		case "moved":
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		case "500":
			w.WriteHeader(500)
		default:
			w.Write([]byte(body[serve]))
		}
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	ctx := context.Background()
	serve = "plex"
	if v, err := (HTTP{}).PlexVersion(ctx, addr); err != nil || v != "1.41.3.9314-a0bfb8370" {
		t.Errorf("Plex's answer: %q %v", v, err)
	}
	for _, s := range []string{"other", "text", "moved", "500"} {
		serve = s
		if v, err := (HTTP{}).PlexVersion(ctx, addr); err == nil {
			t.Errorf("%s read as version %q", s, v)
		}
	}
	if _, err := (HTTP{}).PlexVersion(ctx, "localhost:32400"); err == nil {
		t.Error("a name, not an address, was asked")
	}
}
