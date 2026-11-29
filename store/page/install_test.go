package page

import (
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"text/template"
)

// install.sh reads an existing settings file to keep its names and key
// (read_settings). It must read it as the page does, or a re-run could drop
// a name the page takes, or keep one it doesn't. This runs install.sh's own
// function (cut out between its markers) on files the page accepts and
// compares the two.
func TestInstallReadsTheSettingsAsThePageDoes(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash here")
	}
	b, err := os.ReadFile("../../deploy/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	start := strings.Index(src, "# >>> read_settings")
	end := strings.Index(src, "# <<< read_settings")
	if start < 0 || end < start {
		t.Fatal("install.sh has no read_settings between its markers")
	}
	fn := src[start:end]
	key := strings.Repeat("ab", 32)
	dir := t.TempDir()
	for name, file := range map[string]string{
		"as install.sh writes it": "# comment\ndomain=example.org\ndashboard=dash.example.org\nallow=tester\ntoken_key=" + key + "\n",
		"spaces around =":         "domain = example.org\nallow = tester\ntoken_key = " + key + "\n",
		"a comma list":            "domain=example.org\nallow=a.b@c, d-e ,f_g\nallow=h\ntoken_key=" + key + "\n",
		"tabs and indents":        "\tdomain=example.org\n  allow\t=\ttester , other \t\n\ttoken_key=" + key + "\n",
		"CRLF line ends":          "domain=example.org\r\nallow=tester,other\r\ntoken_key=" + key + "\r\n",
		"comments and blanks":     "\n# allow=commented-out\n\ndomain=example.org\n   # allow=also-out\nallow=tester\n\ntoken_key=" + key + "\n",
		"no newline at the end":   "domain=example.org\ntoken_key=" + key + "\nallow=tester",
		"a name set twice":        "domain=example.org\nallow=tester\nallow=tester, other\ntoken_key=" + key + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			want, err := ParseSettings([]byte(file))
			if err != nil {
				t.Fatalf("the page refuses the case itself: %v", err)
			}
			path := filepath.Join(dir, strings.ReplaceAll(name, " ", "-"))
			if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
				t.Fatal(err)
			}
			script := fn + "\nread_settings \"$1\"\nprintf 'allow %s\\n' \"${set_names[@]}\"\nprintf 'key %s\\n' \"$set_key\"\n"
			out, err := exec.Command(bash, "-c", script, "bash", path).CombinedOutput()
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			var names []string
			gotKey := ""
			for _, l := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
				switch {
				case strings.HasPrefix(l, "allow "):
					n := strings.TrimPrefix(l, "allow ")
					dup := false
					for _, x := range names {
						dup = dup || x == n
					}
					if !dup { // the page keeps a name once; so does install.sh's rewrite
						names = append(names, n)
					}
				case strings.HasPrefix(l, "key "):
					gotKey = strings.TrimPrefix(l, "key ")
				}
			}
			if strings.Join(names, " ") != strings.Join(want.Allow, " ") {
				t.Errorf("names: install.sh %q, the page %q", names, want.Allow)
			}
			if gotKey != hex.EncodeToString(want.TokenKey) {
				t.Errorf("the key differs")
			}
		})
	}
}

// install.sh asks Docker for Tinyauth's user names with a template that
// prints the user part of each entry and nothing else. This runs that
// template, cut out of install.sh, as Docker would (Go's text/template with
// Docker's split and join) over settings shaped like docker inspect's.
func TestInstallsTinyauthUsersTemplate(t *testing.T) {
	b, err := os.ReadFile("../../deploy/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`mapfile -t ta_users < <\(docker inspect --type container --format '([^']+)'`).FindSubmatch(b)
	if m == nil {
		t.Fatal("install.sh has no users template")
	}
	tmpl := template.Must(template.New("").Funcs(template.FuncMap{"split": strings.Split, "join": strings.Join}).Parse(string(m[1])))
	for name, c := range map[string]struct {
		env  []string
		want string
	}{
		"v5 users":                   {[]string{"PATH=/bin", "TINYAUTH_AUTH_USERS=tester:$2a$10$fakehash,other:$2a$10$fakehash2"}, "tester\nother\n"},
		"a secret padded with =":     {[]string{"TINYAUTH_AUTH_USERS=tester:$2a$10$fake:FAKETOTP==,other:$2a$10$fake2"}, "tester\nother\n"},
		"v4 users":                   {[]string{"USERS=tester:$2a$10$fakehash"}, "tester\n"},
		"no users in the settings":   {[]string{"PATH=/bin", "TINYAUTH_AUTH_USERSFILE=/data/users"}, ""},
		"a name that only starts so": {[]string{"TINYAUTH_AUTH_USERS_EXTRA=x:y"}, ""},
	} {
		var out strings.Builder
		if err := tmpl.Execute(&out, map[string]any{"Config": map[string]any{"Env": c.env}}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if out.String() != c.want {
			t.Errorf("%s: %q, want %q", name, out.String(), c.want)
		}
		if strings.Contains(out.String(), "fake") {
			t.Errorf("%s: a secret reached the output", name)
		}
	}
}
