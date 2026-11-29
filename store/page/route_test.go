package page

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/ronniekai999/aurorapro-control/store/render"
)

// deploy/store.caddy is the page's route, which install.sh writes into
// caddy-apps. Its order is what the page's trust rests on: inside one route
// block (a bare forward_auth would run before request_header), the browser's
// Remote-* headers go, then Tinyauth's forward_auth copies its own, then its
// cookies go, then the request reaches the page's socket. Nothing else.
func TestThePagesRoute(t *testing.T) {
	b, err := os.ReadFile("../../deploy/store.caddy")
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			lines = append(lines, l)
		}
	}
	want := []string{
		"store.{$DOMAIN} {",
		"route {",
		"request_header -Remote-*",
		"forward_auth " + render.TinyauthAddr + " {",
		"uri /api/auth/caddy",
		"copy_headers Remote-User Remote-Email Remote-Sub Remote-Groups",
		"}",
		render.NoTinyauthCookie[0],
		render.NoTinyauthCookie[1],
		"reverse_proxy unix//var/lib/aurora-store-page/sock/page.sock",
		"}",
		"}",
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("deploy/store.caddy:\n%s\n\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	// Formatted as caddy fmt writes it: tabs, no trailing spaces.
	if regexp.MustCompile(`(?m)^ +\S|[ \t]+$`).Match(b) {
		t.Fatal("deploy/store.caddy has space indents or trailing spaces")
	}
}

// The page listens where the route sends requests, and the unit lets it
// write only there.
func TestThePageListensWhereTheRouteSends(t *testing.T) {
	main, err := os.ReadFile("../../cmd/aurora-store-page/main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(main), `defaultListen = "/var/lib/aurora-store-page/sock/page.sock"`) {
		t.Fatal("the page's default socket isn't the route's")
	}
	unit, err := os.ReadFile("../../deploy/aurora-store-page.service")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"\nUser=aurora-store-page\n", "\nSupplementaryGroups=aurora-store\n",
		"\nLoadCredential=settings:/etc/aurora-store-page/settings\n",
		"\nReadWritePaths=/var/lib/aurora-store-page/sock\n",
		"\nProtectSystem=strict\n", "\nNoNewPrivileges=yes\n", "\nRestrictAddressFamilies=AF_UNIX\n",
		"\nPrivateNetwork=yes\n", "\nCapabilityBoundingSet=\n",
	} {
		if !strings.Contains(string(unit), want) {
			t.Errorf("the page's unit lacks %q", strings.TrimSpace(want))
		}
	}
	for _, never := range []string{"DynamicUser=yes", "docker.sock:", "AF_INET", "User=root"} {
		if strings.Contains(string(unit), never) {
			t.Errorf("the page's unit has %q", never)
		}
	}
}
