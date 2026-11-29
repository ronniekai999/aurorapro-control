package page

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

// dozzleRun plays Docker for Dozzle's screenshots: Caddy running, the
// stack's network there, and Dozzle's proxy network and proxy as the stack's
// step 3.2a makes them, or (deployed false) neither there yet.
type dozzleRun struct{ deployed bool }

func (d dozzleRun) Run(_ context.Context, _ string, args ...string) (string, error) {
	cmd := strings.Join(args, " ")
	switch {
	case strings.HasPrefix(cmd, "ps --filter name=^caddy$"):
		return "caddy\n", nil
	case strings.HasPrefix(cmd, "network inspect") && strings.HasSuffix(cmd, " mediastack_dozzleproxy"):
		if !d.deployed {
			return "Error response from daemon: network mediastack_dozzleproxy not found\n", errExit
		}
		return "mediastack_dozzleproxy|true|10.42.44.0/29,10.42.44.4/30 |dozzle-socket-proxy \n", nil
	case strings.HasPrefix(cmd, "inspect --type container") && strings.HasSuffix(cmd, " dozzle-socket-proxy"):
		if !d.deployed {
			return "Error: No such container: dozzle-socket-proxy\n", errExit
		}
		return "mediastack|dozzle-socket-proxy|true|mediastack_dozzleproxy=10.42.44.2 \n", nil
	case strings.HasPrefix(cmd, "network inspect"):
		return "mediastack_default\n", nil
	}
	return "", nil
}

type exitErr struct{}

func (exitErr) Error() string { return "exit status 1" }

var errExit error = exitErr{}

// dozzleShotServer serves the page, for the screenshots, in front of the
// real engine (over its socket, Docker played by dozzleRun) and plays
// Caddy's part as TestScreenshots' servers do: Remote-User set, and a GET of
// /post/<path>?<form> sent on as the page's own form would come.
func dozzleShotServer(t *testing.T, deployed bool, name string) string {
	t.Helper()
	root := t.TempDir()
	stack := filepath.Join(root, "stack")
	for _, d := range []string{"caddy-apps", "../proc"} {
		if err := os.MkdirAll(filepath.Join(stack, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for f, b := range map[string]string{
		filepath.Join(stack, ".env"):      "PUID=999\nPGID=986\nSTACK_TZ=America/Indiana/Indianapolis\nDOMAIN=aurorapro.app\nAPPDATA=/srv/appdata\n",
		filepath.Join(stack, "Caddyfile"): "import /etc/caddy/apps/*.caddy\n",
		filepath.Join(root, "proc/tcp"):   "  sl  local_address rem_address   st\n",
	} {
		if err := os.WriteFile(f, []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e := engine.New(stack, filepath.Join(root, "state"), dozzleRun{deployed: deployed}, &e2eProbe{})
	e.ProcNet = filepath.Join(root, "proc")
	gate := &api.Gate{}
	gate.Set(nil)
	srv := &api.Server{Engine: e, Ctx: context.Background(), Logs: &api.LogBook{Dir: filepath.Join(root, "state/journal")}, PageUID: e2ePageUID, Gate: gate,
		Peer: func(*http.Request) (int, error) { return e2ePageUID, nil }}
	sock := filepath.Join(root, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	hsrv := &http.Server{Handler: srv.Handler()}
	go hsrv.Serve(ln)
	t.Cleanup(func() { hsrv.Close(); srv.Wait() })

	p := &Page{
		Settings: Settings{Domain: "aurorapro.app", Dashboard: "dash.aurorapro.app", Allow: []string{name}, TokenKey: testKey},
		Engine:   Client{API: &api.Client{Socket: sock}},
	}
	h, err := p.Handler()
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for k := range r.Header {
			if strings.HasPrefix(strings.ToLower(k), "remote-") {
				r.Header.Del(k)
			}
		}
		r.Header.Set("Remote-User", name)
		if strings.HasPrefix(r.URL.Path, "/post/") {
			form := r.URL.Query()
			form.Set("token", Token(testKey, name, time.Now()))
			r.Method = "POST"
			r.URL.Path = strings.TrimPrefix(r.URL.Path, "/post")
			r.URL.RawQuery = ""
			r.Body = io.NopCloser(strings.NewReader(form.Encode()))
			r.ContentLength = int64(len(form.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Origin", "https://store.aurorapro.app")
			r.Header.Set("Sec-Fetch-Site", "same-origin")
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	return front.URL
}

// TestScreenshotsDozzle draws Dozzle's screens (step 3.2) with headless
// Chrome, beside TestScreenshots' (the same STORE_PAGE_SHOTS folder and
// STORE_PAGE_CHROME browser; -run TestScreenshots runs both): the catalog
// with its card, its page, its review (what it reads, first; its login's
// password by Install), its review failing before the stack's step 3.2a is
// deployed, and its login's password refused (the fields empty).
func TestScreenshotsDozzle(t *testing.T) {
	dir := os.Getenv("STORE_PAGE_SHOTS")
	if dir == "" {
		t.Skip("set STORE_PAGE_SHOTS to a folder to draw the screenshots")
	}
	chrome := os.Getenv("STORE_PAGE_CHROME")
	if chrome == "" {
		chrome = "/usr/bin/google-chrome"
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	const name = "demo" // a stand-in name for the screenshots
	ready := dozzleShotServer(t, true, name)
	missing := dozzleShotServer(t, false, name)
	q := url.Values{"subdomain": {"dozzle"}, "group": {"Run the server"}, "kuma": {"on"}}.Encode()

	// The pages say what the screenshots should: checked before they're drawn.
	get := func(u string) string {
		resp, err := http.Get(u)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	if b := get(ready + "/post/apps/dozzle/review?" + q); !strings.Contains(b, "Its Docker proxy running") || !strings.Contains(b, "Every check passed") {
		t.Fatalf("the passing review isn't one:\n%s", b)
	}
	if b := get(missing + "/post/apps/dozzle/review?" + q); !strings.Contains(b, "deploy the stack&#39;s step 3.2a") {
		t.Fatalf("the failing review doesn't say to deploy 3.2a:\n%s", b)
	}
	if b := get(ready + "/post/apps/dozzle/review?" + q); !strings.Contains(b, "<legend>Dozzle's login</legend>") || !strings.Contains(b, `maxlength="72"`) {
		t.Fatalf("the review doesn't ask for its login's password:\n%s", b)
	}
	// Its login's password refused (typed two ways): the review again, the
	// fields empty. The passwords are obviously fake.
	refused := url.Values{"subdomain": {"dozzle"}, "group": {"Run the server"}, "kuma": {"on"}, "hash": {strings.Repeat("ab", 32)},
		"admin": {"ask"}, "password": {"fake-shot-password-1"}, "password_again": {"fake-shot-password-2"}}.Encode()
	if b := get(ready + "/post/apps/dozzle/install?" + refused); !strings.Contains(b, "The two passwords don") || strings.Contains(b, "fake-shot-password") {
		t.Fatalf("the refusal isn't one, or shows a password:\n%s", b)
	}

	for _, s := range []struct {
		file, url string
		w, h      int
	}{
		{"dozzle-01-catalog.png", ready + "/", 1440, 900},
		{"dozzle-02-app.png", ready + "/apps/dozzle", 1440, 1420},
		{"dozzle-03-review.png", ready + "/post/apps/dozzle/review?" + q, 1440, 3200},
		{"dozzle-05-login-refused.png", ready + "/post/apps/dozzle/install?" + refused, 1440, 3420},
		{"dozzle-04-review-no-proxy.png", missing + "/post/apps/dozzle/review?" + q, 1440, 1720},
		{"dozzle-phone-01-app.png", ready + "/apps/dozzle", 390, 2200},
		{"dozzle-phone-02-review.png", ready + "/post/apps/dozzle/review?" + q, 390, 5300},
		{"dozzle-phone-04-login-refused.png", ready + "/post/apps/dozzle/install?" + refused, 390, 5500},
		{"dozzle-phone-03-review-no-proxy.png", missing + "/post/apps/dozzle/review?" + q, 390, 3200},
	} {
		out := filepath.Join(dir, s.file)
		cmd := exec.Command(chrome, "--headless=new", "--no-sandbox", "--disable-gpu", "--hide-scrollbars",
			"--force-device-scale-factor=1", "--virtual-time-budget=3000",
			"--window-size="+strconv.Itoa(s.w)+","+strconv.Itoa(s.h), "--screenshot="+out, s.url)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", s.file, err, b)
		}
		t.Logf("%s", out)
	}
}
