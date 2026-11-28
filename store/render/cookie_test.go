package render

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// stripCookies does to a Cookie header what the two request_header lines do
// in Caddy, whose header replace runs ReplaceAllString with the pattern.
func stripCookies(t *testing.T, cookie string) string {
	t.Helper()
	pat := regexp.MustCompile("`([^`]*)`")
	for _, l := range NoTinyauthCookie {
		m := pat.FindStringSubmatch(l)
		if m == nil {
			t.Fatalf("no pattern in %q", l)
		}
		cookie = regexp.MustCompile(m[1]).ReplaceAllString(cookie, "")
	}
	return cookie
}

func TestNoTinyauthCookieKeepsTheAppsCookies(t *testing.T) {
	for in, want := range map[string]string{
		"tinyauth-session-1a2b3c4d=abc":                                   "",
		"tinyauth-session-1a2b3c4d=abc; sonarr=1":                         "sonarr=1",
		"sonarr=1; tinyauth-session-1a2b3c4d=abc":                         "sonarr=1",
		"a=1; tinyauth-session-1a2b3c4d=abc; b=2":                         "a=1; b=2",
		"tinyauth-oauth-1a2b3c4d=x; a=1; tinyauth-session-1a2b3c4d=y":     "a=1",
		"tinyauth-session=old; tinyauth-csrf=c; tinyauth-redirect=r; z=9": "z=9", // v3/v4 names
		"a=1;tinyauth-session-1a2b3c4d=abc;b=2":                           "a=1;b=2",
		"mytinyauth-session=keep; a=1":                                    "mytinyauth-session=keep; a=1",
		"a=tinyauth-session-x":                                            "a=tinyauth-session-x", // a value, not a name
		"a=1; b=2":                                                        "a=1; b=2",
		"":                                                                "",
	} {
		if got := stripCookies(t, in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

func TestEveryStoreHandleStripsTheCookieAfterAuth(t *testing.T) {
	for _, a := range catalog.Apps {
		r := Caddy(a, a.Defaults())
		for _, h := range strings.Split(r, "handle")[1:] {
			body := h[:strings.Index(h, "\n\t}")]
			for _, l := range NoTinyauthCookie {
				if !strings.Contains(body, l) {
					t.Errorf("%s: a handle without %q:\n%s", a.ID, l, body)
				}
			}
			// Tinyauth needs the cookie: in a handle with forward_auth, the strip
			// is written after it (Caddy runs forward_auth first either way) and
			// before the app.
			if fa := strings.Index(body, "forward_auth"); fa >= 0 && strings.Index(body, "request_header") < fa {
				t.Errorf("%s: the cookie is stripped before forward_auth:\n%s", a.ID, body)
			}
			if strings.Index(body, "reverse_proxy") < strings.LastIndex(body, "request_header") {
				t.Errorf("%s: the app is reached before the strip:\n%s", a.ID, body)
			}
		}
	}
}

// The stack's routes carry the same lines: the Caddyfile through its snippet,
// stack's own templates, and the route files other installers wrote.
func TestTheStacksRoutesStripTheCookie(t *testing.T) {
	root := filepath.Join("..", "..", "server")
	cf, err := os.ReadFile(filepath.Join(root, "Caddyfile"))
	if err != nil {
		t.Fatal(err)
	}
	caddyfile := string(cf)

	// The admin API is a socket in the container, in the global options,
	// which must come first.
	if !strings.HasPrefix(strings.TrimLeft(stripComments(caddyfile), "\n"), "{\n\tadmin unix//run/caddy-admin.sock\n}") {
		t.Error("the Caddyfile doesn't open with the global options moving the admin API to a socket")
	}

	snippet := regexp.MustCompile(`(?s)\(no_tinyauth_cookie\) \{\n(.*?)\n\}`).FindStringSubmatch(caddyfile)
	if snippet == nil {
		t.Fatal("no no_tinyauth_cookie snippet")
	}
	if got := strings.TrimSpace(strings.ReplaceAll(snippet[1], "\t", "")); got != strings.Join(NoTinyauthCookie, "\n") {
		t.Errorf("the snippet differs from the Store's lines:\n%s", got)
	}
	// Every site block imports it as its first line.
	sites := regexp.MustCompile(`(?m)^(\{\$[A-Z_]+\}) \{\n(.*)\n`).FindAllStringSubmatch(caddyfile, -1)
	if len(sites) < 4 {
		t.Fatalf("found %d sites", len(sites))
	}
	for _, s := range sites {
		if strings.TrimSpace(s[2]) != "import no_tinyauth_cookie" {
			t.Errorf("site %s doesn't import no_tinyauth_cookie first", s[1])
		}
	}

	files, _ := filepath.Glob(filepath.Join(root, "caddy-apps", "*.caddy"))
	if len(files) == 0 {
		t.Fatal("no route files")
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range NoTinyauthCookie {
			if !strings.Contains(string(b), "\t"+l+"\n") {
				t.Errorf("%s doesn't strip the cookie (%q)", filepath.Base(f), l)
			}
		}
	}

	// stack's templates are unquoted heredocs: \` is a backtick, \\ a backslash.
	st, err := os.ReadFile(filepath.Join(root, "stack"))
	if err != nil {
		t.Fatal(err)
	}
	unq := strings.NewReplacer("\\`", "`", `\\`, `\`).Replace(string(st))
	for _, app := range []string{"plex", "dockge"} {
		m := regexp.MustCompile(`(?s)snippet_write ` + app + ` <<EOF\n(.*?)\nEOF`).FindStringSubmatch(unq)
		if m == nil {
			t.Fatalf("no %s route in stack", app)
		}
		for _, l := range NoTinyauthCookie {
			if !strings.Contains(m[1], "\t"+l+"\n") {
				t.Errorf("stack's %s route doesn't strip the cookie (%q)", app, l)
			}
		}
	}
}

func stripComments(s string) string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), "#") {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}
