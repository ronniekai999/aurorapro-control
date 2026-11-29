package page

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

// TestScreenshots draws the page's screens with headless Chrome, for the
// PR's screenshots. It runs only when STORE_PAGE_SHOTS names a folder to put
// them in (STORE_PAGE_CHROME: the browser, default /usr/bin/google-chrome):
//
//	STORE_PAGE_SHOTS=/tmp/shots go test -run TestScreenshots ./store/page/
//
// Each screen is served by an httptest server that plays Caddy's part: it
// removes any Remote-* header and sets Remote-User, as the route does with
// Tinyauth's answer. Nothing here is in the page's binary.
func TestScreenshots(t *testing.T) {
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
	installedAt := time.Date(2026, 11, 28, 9, 41, 0, 0, time.Local)

	// serve plays Caddy for one screen. as is the Remote-User it sets ("" for
	// none); a GET of /post-* is sent on as a POST (Chrome draws only GETs):
	// /post-other-origin with another Origin, /post-stale with the page's
	// Origin and no token.
	serve := func(eng *fakeEngine, as string) string {
		p := &Page{
			Settings: Settings{Domain: "aurorapro.app", Dashboard: "dash.aurorapro.app", Allow: []string{name}, TokenKey: testKey},
			Engine:   eng,
		}
		h, err := p.Handler()
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for k := range r.Header {
				if strings.HasPrefix(strings.ToLower(k), "remote-") {
					r.Header.Del(k)
				}
			}
			if as != "" {
				r.Header.Set("Remote-User", as)
			}
			switch r.URL.Path {
			case "/post-other-origin":
				r.Method = "POST"
				r.Header.Set("Origin", "https://elsewhere.example")
			case "/post-stale":
				// As the page's own form would come: same origin, here
				// without a token. (Chrome's address-bar GET says
				// Sec-Fetch-Site: none, which the page would refuse first.)
				r.Method = "POST"
				r.Header.Set("Origin", "https://store.aurorapro.app")
				r.Header.Set("Sec-Fetch-Site", "same-origin")
			}
			h.ServeHTTP(w, r)
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	installed := func() *fakeEngine {
		e := catalogEngine()
		e.apps[0].Installed = true
		e.recs = []engine.Record{{App: "bazarr", Settings: catalog.Settings{Subdomain: "bazarr", Group: "Find and add", Kuma: true}, Installed: installedAt}}
		return e
	}
	fresh := serve(catalogEngine(), name)
	done := serve(installed(), name)
	empty := serve(&fakeEngine{apps: []api.CatalogApp{}}, name)
	stranger := serve(catalogEngine(), "someone-else")
	nobody := serve(catalogEngine(), "")
	down := serve(&fakeEngine{err: errEngineDown}, name)
	off := serve(&fakeEngine{err: &api.Error{Status: 503, Reason: api.ReasonPageOff,
		Message: "Tinyauth has an OAuth or LDAP setting (TINYAUTH_LDAP_ADDRESS); the page takes local Tinyauth users only, since another kind of login could carry the same name"}}, name)

	for _, s := range []struct {
		file, url string
		w, h      int
	}{
		{"catalog.png", fresh + "/", 1440, 900},
		{"catalog-installed.png", done + "/", 1440, 900},
		{"catalog-empty.png", empty + "/", 1440, 760},
		{"catalog-phone.png", fresh + "/", 390, 1100},
		{"app-bazarr.png", fresh + "/apps/bazarr", 1440, 1000},
		{"app-bazarr-installed.png", done + "/apps/bazarr", 1440, 1000},
		{"app-bazarr-phone.png", fresh + "/apps/bazarr", 390, 1900},
		{"refused-403.png", stranger + "/", 1440, 760},
		{"refused-403-phone.png", stranger + "/", 390, 844},
		{"refused-no-name-403.png", nobody + "/", 1440, 760},
		{"refused-form-stale-403.png", fresh + "/post-stale", 1440, 760},
		{"refused-form-origin-403.png", fresh + "/post-other-origin", 1440, 760},
		{"not-found-404.png", fresh + "/nowhere", 1440, 760},
		{"not-in-catalog-404.png", fresh + "/apps/portainer", 1440, 760},
		{"engine-down-503.png", down + "/", 1440, 760},
		{"page-off-503.png", off + "/", 1440, 820},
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

var errEngineDown = errorString("the Store's engine isn't answering (systemctl status aurora-store): dial unix /run/aurora-store/store.sock: connect: no such file or directory")

type errorString string

func (e errorString) Error() string { return string(e) }
