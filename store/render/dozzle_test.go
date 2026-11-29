package render

import (
	"bufio"
	"fmt"
	"io"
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

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

func dozzle(t *testing.T) catalog.App {
	a, ok := catalog.Get("dozzle")
	if !ok {
		t.Fatal("no dozzle")
	}
	return a
}

func TestDozzleFiles(t *testing.T) {
	a := dozzle(t)
	golden(t, "dozzle.compose.yaml", Compose(a, a.Defaults(), st, false))
	golden(t, "dozzle.caddy", Caddy(a, a.Defaults()))
	if Compose(a, a.Defaults(), st, true) != Compose(a, a.Defaults(), st, false) {
		t.Error("Dozzle has no widget, so its compose file is the same with the tile")
	}
}

// An app on a Docker proxy's network joins it at its own fixed address, and
// its own project's network for its port; never the stack's network, never
// the socket.
func TestAProxyNetworksAppJoinsItAtItsAddress(t *testing.T) {
	a := dozzle(t)
	c := Compose(a, a.Defaults(), st, true)
	for _, want := range []string{
		"    networks:\n      default: {}\n      proxy:\n        ipv4_address: \"10.42.44.3\"\n    labels:\n",
		"\nnetworks:\n  proxy:\n    external: true\n    name: \"mediastack_dozzleproxy\"\n",
		`DOZZLE_REMOTE_HOST: "tcp://10.42.44.2:2375"`,
		`DOZZLE_ENABLE_ACTIONS: "false"`,
		`DOZZLE_ENABLE_SHELL: "false"`,
		`DOZZLE_AUTH_PROVIDER: "simple"`, `DOZZLE_AUTH_TTL: "12h"`,
	} {
		if !strings.Contains(c, want) {
			t.Errorf("compose lacks %q:\n%s", want, c)
		}
	}
	for _, never := range []string{StackNetwork, "dockerproxy", "docker.sock", "privileged", "cap_add", "network_mode"} {
		if strings.Contains(c, never) {
			t.Errorf("compose has %q:\n%s", never, c)
		}
	}
	if strings.Count(c, "\nnetworks:\n") != 1 {
		t.Errorf("one networks section, please:\n%s", c)
	}
}

// Every public health path is matched as sent, and nothing else gets past
// Tinyauth, in a real Caddy (STORE_CADDY names one): Caddy's "path" alone
// takes other cases, escapes, doubled slashes and dot segments, and sends
// them on as they came, which Dozzle (say) answers with its page, its
// settings in it.
//
//	STORE_CADDY=/path/to/caddy go test -run TestEveryPublicHealthPathIsExactThroughARealCaddy ./store/render/
func TestEveryPublicHealthPathIsExactThroughARealCaddy(t *testing.T) {
	bin := os.Getenv("STORE_CADDY")
	if bin == "" {
		t.Skip("set STORE_CADDY to a Caddy binary to run the routes in it")
	}
	tinyauth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized) // nobody is signed in
	}))
	defer tinyauth.Close()
	var mu sync.Mutex
	var reached []string
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reached = append(reached, r.RequestURI)
		mu.Unlock()
		io.WriteString(w, "the app")
	}))
	defer app.Close()

	for _, a := range catalog.Apps {
		if !a.Health.Public {
			continue
		}
		t.Run(a.ID, func(t *testing.T) {
			dir := t.TempDir()
			port := freePort(t)
			r := Caddy(a, a.Defaults())
			for from, to := range map[string]string{
				a.ID + ".{$DOMAIN} {": fmt.Sprintf("http://%s.example.org:%d {", a.ID, port),
				TinyauthAddr:          strings.TrimPrefix(tinyauth.URL, "http://"),
				fmt.Sprintf("127.0.0.1:%d", a.HostPort) + "\n": strings.TrimPrefix(app.URL, "http://") + "\n",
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
			ask := func(target string) int {
				t.Helper()
				c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close()
				// Written by hand, so the request-target goes as it is.
				fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: %s.example.org\r\nConnection: close\r\n\r\n", target, a.ID)
				resp, err := http.ReadResponse(bufio.NewReader(c), nil)
				if err != nil {
					t.Fatalf("%s: %v", target, err)
				}
				resp.Body.Close()
				return resp.StatusCode
			}
			p := a.Health.Path
			mu.Lock()
			reached = nil
			mu.Unlock()
			if code := ask(p); code != 200 {
				t.Errorf("%s: %d, want the app's 200", p, code)
			}
			up := strings.ToUpper(p)
			others := []string{up, "/" + p, p + "/", p + "?x=1", "/x/.." + p, "/%" + fmt.Sprintf("%02x", p[1]) + p[2:], "/", "/api/anything"}
			for _, target := range others {
				if code := ask(target); code != 401 {
					t.Errorf("%s: %d, want Tinyauth's 401", target, code)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if len(reached) != 1 || reached[0] != p {
				t.Errorf("the app got %q, want only %s", reached, p)
			}
		})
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
