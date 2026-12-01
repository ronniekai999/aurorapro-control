package system

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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
