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
// Remote-* and Connection headers go (a Connection header names headers the
// proxy then drops, Tinyauth's among them), Tinyauth's forward_auth copies
// its own, an OAuth or LDAP login is refused there and then, its cookies go,
// and the request reaches the page's socket. The one request that skips
// Tinyauth is the dashboard tile's: exactly GET of exactly /api/summary, after
// the Remote-* and Connection headers have gone, with no cookie. Responses
// default to no framing, Caddy's own errors included.
// TestTheRouteThroughARealCaddy runs it in Caddy itself.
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
		"header ?X-Frame-Options DENY",
		`header ?Content-Security-Policy "frame-ancestors 'none'"`,
		"request_header -Remote-*",
		"request_header -Connection",
		"@summary {",
		"method GET",
		"path /api/summary",
		"expression `{http.request.orig_uri} == '/api/summary'`",
		"}",
		"request_header @summary -Cookie",
		"reverse_proxy @summary unix//var/lib/aurora-store-page/sock/page.sock",
		"forward_auth " + render.TinyauthAddr + " {",
		"uri /api/auth/caddy",
		"copy_headers Remote-User Remote-Email Remote-Sub Remote-Groups",
		"}",
		"@oauth header Remote-Sub *",
		`respond @oauth "The Store takes local Tinyauth users only." 403`,
		"@ldap header Remote-Groups *",
		`respond @ldap "The Store takes local Tinyauth users only." 403`,
		render.NoTinyauthCookie[0],
		render.NoTinyauthCookie[1],
		"reverse_proxy unix//var/lib/aurora-store-page/sock/page.sock",
		"}",
		"handle_errors {",
		"header X-Frame-Options DENY",
		`header Content-Security-Policy "default-src 'none'; frame-ancestors 'none'"`,
		`respond "{err.status_code} {err.status_text}" {err.status_code}`,
		"}",
		"}",
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("deploy/store.caddy:\n%s\n\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	// The path the route lets past Tinyauth is the one the page answers
	// without a name.
	if !strings.Contains(string(b), "\t\t\tpath "+SummaryPath+"\n") || !strings.Contains(string(b), "{http.request.orig_uri} == '"+SummaryPath+"'") {
		t.Fatalf("the route's summary path isn't the page's %s", SummaryPath)
	}
	// Formatted as caddy fmt writes it: tabs, no trailing spaces.
	if regexp.MustCompile(`(?m)^ +\S|[ \t]+$`).Match(b) {
		t.Fatal("deploy/store.caddy has space indents or trailing spaces")
	}
}

// The page's socket is systemd's, where the route sends requests: root's,
// 0600, in the root-owned folder Caddy mounts. The page writes nowhere.
func TestThePagesSocketAndUnit(t *testing.T) {
	sock, err := os.ReadFile("../../deploy/aurora-store-page.socket")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"\nListenStream=/var/lib/aurora-store-page/sock/page.sock\n", "\nSocketUser=root\n", "\nSocketGroup=root\n",
		"\nSocketMode=0600\n", "\nDirectoryMode=0755\n", "\nAccept=no\n", "\nService=aurora-store-page.service\n",
	} {
		if !strings.Contains(string(sock), want) {
			t.Errorf("the page's socket unit lacks %q", strings.TrimSpace(want))
		}
	}
	unit, err := os.ReadFile("../../deploy/aurora-store-page.service")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"\nRequires=aurora-store-page.socket\n",
		"\nUser=aurora-store-page\n", "\nSupplementaryGroups=aurora-store\n",
		"\nLoadCredential=settings:/etc/aurora-store-page/settings\n",
		"\nProtectSystem=strict\n", "\nNoNewPrivileges=yes\n", "\nRestrictAddressFamilies=AF_UNIX\n",
		"\nPrivateNetwork=yes\n", "\nCapabilityBoundingSet=\n", " -/var/lib/aurora-store-page ", " -/run/docker.sock ",
	} {
		if !strings.Contains(string(unit), want) {
			t.Errorf("the page's unit lacks %q", strings.TrimSpace(want))
		}
	}
	for _, never := range []string{"DynamicUser=yes", "ReadWritePaths", "StateDirectory", "AF_INET", "User=root"} {
		if strings.Contains(string(unit), never) {
			t.Errorf("the page's unit has %q", never)
		}
	}
}
