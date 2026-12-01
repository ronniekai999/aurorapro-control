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

	"github.com/ronniekai999/aurorapro-control/store/api"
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

// install.sh's proposer block (cut out between its markers), against fake
// getent, groupadd, useradd and id on PATH: it makes the proposer's system
// user and group when they aren't there, leaves them when they are, and
// stops on a proposer that isn't one the engine may answer, or that shares
// its group.
func TestInstallMakesTheProposerAlone(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash here")
	}
	b, err := os.ReadFile("../../deploy/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	start, end := strings.Index(src, "# >>> proposer"), strings.Index(src, "# <<< proposer")
	if start < 0 || end < start {
		t.Fatal("install.sh has no proposer block between its markers")
	}
	block := src[start:end]
	fakes := map[string]string{
		"getent":   `f="$FAKE_DIR/$1"; touch "$f"; if [[ -z "${2:-}" ]]; then cat "$f"; exit 0; fi; grep -E "^$2:" "$f" || exit 2`,
		"groupadd": `echo "groupadd $*" >> "$FAKE_DIR/calls"; echo "${@: -1}:x:${FAKE_GID:-990}:" >> "$FAKE_DIR/group"`,
		"useradd":  `echo "useradd $*" >> "$FAKE_DIR/calls"; n="${@: -1}"; g="$(grep -E "^$n:" "$FAKE_DIR/group" | cut -d: -f3)"; echo "$n:x:${FAKE_UID:-991}:$g::/nonexistent:/usr/sbin/nologin" >> "$FAKE_DIR/passwd"`,
		"id": `line="$(grep -E "^$2:" "$FAKE_DIR/passwd")" || exit 1
case "$1" in
  -u) cut -d: -f3 <<<"$line" ;;
  -g) cut -d: -f4 <<<"$line" ;;
  -nG) g="$(cut -d: -f4 <<<"$line")"; out="$(awk -F: -v g="$g" '$3 == g {print $1}' "$FAKE_DIR/group")"
       for x in $(awk -F: -v u="$2" '{n=split($4, m, ","); for (i=1;i<=n;i++) if (m[i]==u) print $1}' "$FAKE_DIR/group"); do out="$out $x"; done
       echo $out ;;
esac`,
	}
	run := func(t *testing.T, group, passwd string) (string, string, error) {
		t.Helper()
		dir := t.TempDir()
		bin := filepath.Join(dir, "bin")
		if err := os.Mkdir(bin, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, body := range fakes {
			if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/usr/bin/env bash\n"+body+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		for f, c := range map[string]string{"group": group, "passwd": passwd, "calls": ""} {
			if err := os.WriteFile(filepath.Join(dir, f), []byte(c), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		script := "set -Eeuo pipefail\nPROPOSER=" + api.ProposerUser + "\nok() { :; }\ndie() { echo \"DIE: $*\"; exit 3; }\n" + block + "\nmake_proposer\n"
		cmd := exec.Command(bash, "-c", script)
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "FAKE_DIR="+dir)
		out, err := cmd.CombinedOutput()
		calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
		return string(out), string(calls), err
	}
	const me = api.ProposerUser
	good := me + ":x:990:\n"
	goodUser := me + ":x:991:990::/nonexistent:/usr/sbin/nologin\n"

	out, calls, err := run(t, "media:x:986:\n", "root:x:0:0::/root:/bin/bash\n")
	if err != nil {
		t.Fatalf("from nothing: %v %s", err, out)
	}
	want := "groupadd --system " + me + "\nuseradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin --comment AuroraPro Store proposer (Lumi's mcp-store) --gid " + me + " " + me + "\n"
	if calls != want {
		t.Errorf("from nothing, calls:\n%s\nwant:\n%s", calls, want)
	}
	if out, calls, err := run(t, good, goodUser); err != nil || calls != "" {
		t.Errorf("already there: %v %q %s", err, calls, out)
	}
	for name, c := range map[string][2]string{
		"in another group":          {good + "docker:x:999:" + me + "\n", goodUser},
		"a member in its group":     {me + ":x:990:alice\n", goodUser},
		"another user's own group":  {good, goodUser + "alice:x:1001:990::/home/alice:/bin/bash\n"},
		"root's uid":                {good, me + ":x:0:990::/nonexistent:/usr/sbin/nologin\n"},
		"nobody's uid":              {good, me + ":x:65532:990::/nonexistent:/usr/sbin/nologin\n"},
		"a login's uid":             {good, me + ":x:1000:990::/nonexistent:/usr/sbin/nologin\n"},
		"another own group":         {good + "media:x:986:\n", me + ":x:991:986::/nonexistent:/usr/sbin/nologin\n"},
		"a group that isn't system": {me + ":x:1000:\n", me + ":x:991:1000::/nonexistent:/usr/sbin/nologin\n"},
	} {
		out, _, err := run(t, c[0], c[1])
		if err == nil || !strings.Contains(out, "DIE:") {
			t.Errorf("%s: passed (%v) %s", name, err, out)
		}
	}
}

// The tmpfiles entry makes the proposer's folder (the engine's socket's
// folder) root's and its group's, 0750, at every boot, and nothing else.
func TestTheProposersTmpfilesEntry(t *testing.T) {
	b, err := os.ReadFile("../../deploy/aurora-store-propose.conf")
	if err != nil {
		t.Fatal(err)
	}
	if want := "d " + filepath.Dir(api.ProposeSocket) + " 0750 root " + api.ProposerUser + " -\n"; string(b) != want {
		t.Errorf("tmpfiles entry: %q, want %q", b, want)
	}
}

// install.sh's names for the proposer are the engine's: its user and group
// (api.ProposerUser), its socket (api.ProposeSocket, in the folder the
// tmpfiles entry makes), and the entry it installs and creates before the
// new engine goes in. A drift would leave the engine's socket unopened, and
// show only at deploy's last check.
func TestInstallsProposerNamesAreTheEngines(t *testing.T) {
	b, err := os.ReadFile("../../deploy/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := string(b)
	value := func(name string) string {
		t.Helper()
		m := regexp.MustCompile(`(?m)^` + name + `=(\S+)`).FindStringSubmatch(script)
		if m == nil {
			t.Fatalf("install.sh sets no %s", name)
		}
		return m[1]
	}
	dir := value("PROPOSE_DIR")
	if dir != filepath.Dir(api.ProposeSocket) {
		t.Errorf("PROPOSE_DIR=%s, the engine's socket is in %s", dir, filepath.Dir(api.ProposeSocket))
	}
	if got := value("PROPOSER"); got != api.ProposerUser {
		t.Errorf("PROPOSER=%s, the engine's is %s", got, api.ProposerUser)
	}
	if got := strings.ReplaceAll(value("PROPOSE_SOCKET"), "$PROPOSE_DIR", dir); got != api.ProposeSocket {
		t.Errorf("PROPOSE_SOCKET=%s, the engine's is %s", got, api.ProposeSocket)
	}
	// The entry install.sh installs is the repo's own file, under the same
	// name in tmpfiles.d.
	if got := value("TMPFILES_CONF"); got != "/etc/tmpfiles.d/aurora-store-propose.conf" {
		t.Errorf("TMPFILES_CONF=%s", got)
	}
	if _, err := os.Stat(filepath.Join("../../deploy", filepath.Base(value("TMPFILES_CONF")))); err != nil {
		t.Errorf("install.sh's TMPFILES_CONF isn't deploy's file: %v", err)
	}
	installEntry := strings.Index(script, "\ninstall -m 0644 \"$SRC/deploy/aurora-store-propose.conf\" \"$TMPFILES_CONF\"\n")
	create := strings.Index(script, "\nsystemd-tmpfiles --create \"$TMPFILES_CONF\"\n")
	engine := strings.Index(script, "\nmv -f \"$BIN.new\" \"$BIN\"\n")
	if installEntry < 0 || create < installEntry || engine < create {
		t.Errorf("install.sh doesn't install the entry, then create its folder, before the new engine goes in (%d, %d, %d)", installEntry, create, engine)
	}
}
