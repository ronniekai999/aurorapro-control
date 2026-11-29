package page

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
)

// install.sh adds the Store's card to Homepage's services.yaml (store_tile,
// cut out between its markers and run here with bash under install.sh's own
// shell options and an ERR trap). The card goes in the "Run the server"
// group, between marker lines, the way the stack command adds its cards; it
// is backed up first, put in once, kept up to date, and the file is put back
// if the write doesn't come out as meant.

// tileFuncs are install.sh's store_tile functions.
func tileFuncs(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../deploy/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	start, end := strings.Index(src, "# >>> store_tile"), strings.Index(src, "# <<< store_tile")
	if start < 0 || end < start {
		t.Fatal("install.sh has no store_tile between its markers")
	}
	return src[start:end]
}

// runTile runs store_tile on file for domain, after extra (shell that may
// replace a function), and returns tile_ok and tile_said.
func runTile(t *testing.T, file, domain, backups, extra string) (string, string) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash here")
	}
	script := "set -Eeuo pipefail\ntrap 'echo \"ERR trap at $LINENO: $BASH_COMMAND\" >&2; exit 3' ERR\n" + tileFuncs(t) + "\n" + extra +
		"\nstore_tile \"$1\" \"$2\" \"$3\"\nprintf 'ok=%s\\nsaid=%s\\n' \"$tile_ok\" \"$tile_said\"\n"
	out, err := exec.Command(bash, "-c", script, "bash", file, domain, backups).CombinedOutput()
	if err != nil {
		t.Fatalf("store_tile: %v\n%s", err, out)
	}
	ok, said, _ := strings.Cut(strings.TrimSuffix(string(out), "\n"), "\n")
	return strings.TrimPrefix(ok, "ok="), strings.TrimPrefix(said, "said=")
}

// card is the Store's card as install.sh writes it, at indent i.
func card(i, domain string) string {
	lines := []string{"# aurora-store:tile begin", "- Store:", "    icon: mdi-storefront", "    href: https://store." + domain,
		"    description: Install apps from the catalog", "    widget:", "      type: customapi",
		"      url: https://store." + domain + "/api/summary", "      refreshInterval: 30000", "      mappings:",
		"        - field: installed", "          label: Installed", "        - field: catalog", "          label: Catalog",
		"# aurora-store:tile end"}
	for n := range lines {
		lines[n] = i + lines[n]
	}
	return strings.Join(lines, "\n") + "\n"
}

// dashboard is services.yaml as install-dashboard.sh writes it: the groups
// nested, cards at 8 spaces. The key is obviously fake.
const dashboard = `# AuroraPro dashboard
- Apps:
    - Watch:
        - Emby:
            icon: emby.png
            widget:
              key: fake-emby-key
    - Run the server:
        - Caddy:
            icon: caddy.png
            container: caddy

- Media apps:
    - Emby:
        icon: emby.png
`

func backupsIn(t *testing.T, dir string) []string {
	t.Helper()
	entries, _ := os.ReadDir(dir)
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func TestInstallAddsTheStoreTile(t *testing.T) {
	dir := tileDir(t)
	file := filepath.Join(dir, "services.yaml")
	backups := filepath.Join(dir, "backups")
	if err := os.WriteFile(file, []byte(dashboard), 0o640); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(file)

	ok, said := runTile(t, file, "example.org", backups, "")
	if ok != "1" || !strings.Contains(said, "the Store tile added to "+file) || !strings.Contains(said, `"Run the server"`) {
		t.Fatalf("ok=%s said=%q", ok, said)
	}
	got, _ := os.ReadFile(file)
	want := strings.Replace(dashboard, "    - Run the server:\n", "    - Run the server:\n"+card("        ", "example.org"), 1)
	if string(got) != want {
		t.Fatalf("services.yaml:\n%s\nwant:\n%s", got, want)
	}
	// Written through the file itself: the same file, owner and mode.
	after, _ := os.Stat(file)
	if !os.SameFile(before, after) || after.Mode().Perm() != 0o640 ||
		after.Sys().(*syscall.Stat_t).Uid != before.Sys().(*syscall.Stat_t).Uid {
		t.Errorf("the file was replaced, or its mode changed: %v", after.Mode())
	}
	// Backed up first, root's alone.
	bk := backupsIn(t, backups)
	if len(bk) != 1 || !strings.HasPrefix(bk[0], "services.yaml.") {
		t.Fatalf("backups: %v", bk)
	}
	if b, _ := os.ReadFile(filepath.Join(backups, bk[0])); string(b) != dashboard {
		t.Error("the backup isn't the file as it was")
	}
	if fi, _ := os.Stat(filepath.Join(backups, bk[0])); fi.Mode().Perm() != 0o600 {
		t.Errorf("the backup is %v", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(backups); fi.Mode().Perm() != 0o700 {
		t.Errorf("the backups' folder is %v", fi.Mode().Perm())
	}
	if !strings.Contains(said, filepath.Join(backups, bk[0])) {
		t.Errorf("it doesn't say where the backup is: %q", said)
	}

	// Run again: nothing changes, no new backup.
	ok, said = runTile(t, file, "example.org", backups, "")
	if again, _ := os.ReadFile(file); ok != "1" || !strings.Contains(said, "unchanged") || string(again) != want || len(backupsIn(t, backups)) != 1 {
		t.Fatalf("again: ok=%s said=%q, backups %v", ok, said, backupsIn(t, backups))
	}

	// Another domain: the card is brought up to date, in place, once.
	ok, said = runTile(t, file, "example.net", backups, "")
	got, _ = os.ReadFile(file)
	want2 := strings.Replace(dashboard, "    - Run the server:\n", "    - Run the server:\n"+card("        ", "example.net"), 1)
	if ok != "1" || !strings.Contains(said, "brought up to date") || string(got) != want2 {
		t.Fatalf("another domain: ok=%s said=%q\n%s", ok, said, got)
	}
	// Moved by hand into another group: back into its own.
	moved := strings.Replace(want2, card("        ", "example.net"), "", 1)
	moved = strings.Replace(moved, "    - Watch:\n", "    - Watch:\n"+card("        ", "example.net"), 1)
	os.WriteFile(file, []byte(moved), 0o640)
	if ok, _ := runTile(t, file, "example.net", backups, ""); ok != "1" {
		t.Fatal("moved by hand")
	}
	if got, _ := os.ReadFile(file); string(got) != want2 {
		t.Fatalf("a card moved by hand:\n%s", got)
	}
}

func TestInstallsTileInOtherLayouts(t *testing.T) {
	for name, c := range map[string]struct{ file, want string }{
		// The stack command's layout: groups at the top, cards at 4 spaces.
		"a top-level group": {"- Server:\n    - Caddy:\n        icon: caddy.png\n- Run the server:\n    - Beszel:\n        icon: beszel.png\n",
			"- Server:\n    - Caddy:\n        icon: caddy.png\n- Run the server:\n" + card("    ", "example.org") + "    - Beszel:\n        icon: beszel.png\n"},
		// No such group: a new one at the end, as stack makes one.
		"no group":                 {"- Server:\n    - Caddy:\n        icon: caddy.png\n", "- Server:\n    - Caddy:\n        icon: caddy.png\n\n- Run the server:\n" + card("    ", "example.org")},
		"no newline at the end":    {"- Server:\n    - Caddy: {}", "- Server:\n    - Caddy: {}\n\n- Run the server:\n" + card("    ", "example.org")},
		"an empty file":            {"", "\n- Run the server:\n" + card("    ", "example.org")},
		"spaces after the group":   {"- Apps:\n    - Run the server:   \n        - Caddy: {}\n", "- Apps:\n    - Run the server:   \n" + card("        ", "example.org") + "        - Caddy: {}\n"},
		"a group that only starts": {"- Run the server too:\n    - X: {}\n", "- Run the server too:\n    - X: {}\n\n- Run the server:\n" + card("    ", "example.org")},
	} {
		t.Run(name, func(t *testing.T) {
			dir := tileDir(t)
			file := filepath.Join(dir, "services.yaml")
			os.WriteFile(file, []byte(c.file), 0o644)
			if ok, said := runTile(t, file, "example.org", filepath.Join(dir, "b"), ""); ok != "1" || !strings.Contains(said, "added") {
				t.Fatalf("ok=%s said=%q", ok, said)
			}
			got, _ := os.ReadFile(file)
			if string(got) != c.want {
				t.Fatalf("got:\n%q\nwant:\n%q", got, c.want)
			}
			if ok, said := runTile(t, file, "example.org", filepath.Join(dir, "b"), ""); ok != "1" || !strings.Contains(said, "unchanged") {
				t.Fatalf("again: ok=%s said=%q", ok, said)
			}
		})
	}
}

// What store_tile leaves alone, and what it puts back.
func TestInstallsTileLeavesAloneOrPutsBack(t *testing.T) {
	added := strings.Replace(dashboard, "    - Run the server:\n", "    - Run the server:\n"+card("        ", "example.org"), 1)
	for name, c := range map[string]struct {
		file  string // "": no file
		extra string
		ok    string
		says  string
	}{
		"no file":                      {"", "", "1", "skipped: no dashboard config"},
		"a card it didn't add":         {dashboard + "- Mine:\n    - Store:\n        href: https://store.example.org\n", "", "1", "skipped: " + "%s already has a card for https://store.example.org"},
		"two begin markers":            {added + "    # aurora-store:tile begin\n", "", "0", "markers more than once"},
		"two cards":                    {added + card("    ", "example.org"), "", "0", "markers more than once"},
		"an end before its begin":      {"    # aurora-store:tile end\n" + strings.Replace(added, "        # aurora-store:tile end\n", "", 1), "", "0", "out of order"},
		"a begin with no end":          {strings.Replace(added, "        # aurora-store:tile end\n", "", 1), "", "0", "unpaired"},
		"a write that fails halfway":   {dashboard, `tile_write() { head -c 20 "$1" > "$2"; return 1; }`, "0", "it was put back as it was"},
		"a write that comes out wrong": {dashboard, `tile_write() { cat "$1" > "$2"; echo extra >> "$2"; }`, "0", "it was put back as it was"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := tileDir(t)
			file := filepath.Join(dir, "services.yaml")
			if c.file != "" {
				os.WriteFile(file, []byte(c.file), 0o644)
			}
			ok, said := runTile(t, file, "example.org", filepath.Join(dir, "b"), c.extra)
			if ok != c.ok || !strings.Contains(said, strings.ReplaceAll(c.says, "%s", file)) {
				t.Fatalf("ok=%s said=%q", ok, said)
			}
			got, err := os.ReadFile(file)
			if c.file == "" {
				if err == nil {
					t.Fatal("a file was made")
				}
				return
			}
			if string(got) != c.file {
				t.Fatalf("the file changed:\n%s", got)
			}
			// Nothing of its work is left beside the backup.
			for _, n := range backupsIn(t, filepath.Join(dir, "b")) {
				if strings.HasPrefix(n, ".tile.") {
					t.Errorf("left %s", n)
				}
			}
		})
	}
}

// The file is where the stack command adds its cards: the first APPDATA=
// line of the stack's .env, as written, then homepage/services.yaml.
func TestInstallFindsServicesYamlAsStackDoes(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash here")
	}
	b, err := os.ReadFile("../../server/stack")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `services_yaml() { printf '%s/homepage/services.yaml\n' "$(env_get APPDATA)"; }`) ||
		!strings.Contains(string(b), `env_get() { { sed -n "s/^$1=//p" "$ENV_FILE" 2>/dev/null || true; } | head -n1; }`) {
		t.Fatal("stack finds services.yaml another way now: change tile_services_yaml with it")
	}
	for env, want := range map[string]string{
		"DOMAIN=example.org\nAPPDATA=/srv/appdata\n":     "/srv/appdata/homepage/services.yaml",
		"APPDATA=/first\nAPPDATA=/second\n":              "/first/homepage/services.yaml",
		"#APPDATA=/commented\nAPPDATA=/srv/x\n":          "/srv/x/homepage/services.yaml",
		"DOMAIN=example.org\n":                           "",
		"XAPPDATA=/no\n":                                 "",
		"APPDATA=/srv/appdata\r\nDOMAIN=example.org\r\n": "/srv/appdata\r/homepage/services.yaml",
		"APPDATA=\"/quoted\"\n":                          "\"/quoted\"/homepage/services.yaml",
	} {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, ".env"), []byte(env), 0o600)
		out, err := exec.Command(bash, "-c", "set -Eeuo pipefail\n"+tileFuncs(t)+"\ntile_services_yaml \"$1\"", "bash", dir).Output()
		if err != nil {
			t.Fatalf("%q: %v", env, err)
		}
		if got := strings.TrimSuffix(string(out), "\n"); got != want {
			t.Errorf("%q: %q, want %q", env, got, want)
		}
	}
}

// install.sh's section around store_tile, as it runs: its ok, WARN and FAIL
// lines, with install.sh's own say, ok, warn and die.
func TestInstallsTileSection(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash here")
	}
	b, err := os.ReadFile("../../deploy/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	start, end := strings.Index(src, `say "the dashboard's Store tile"`), strings.Index(src, `say "the catalog"`)
	helpers := regexp.MustCompile(`(?m)^(say|ok|warn|die)\(\) .*$`).FindAllString(src, -1)
	if start < 0 || end < start || len(helpers) != 4 {
		t.Fatal("install.sh's tile section or its helpers moved")
	}
	for name, c := range map[string]struct {
		env, file string // file "": none
		code      int
		says      string
	}{
		"added":          {"APPDATA=%s\n", dashboard, 0, "ok    the Store tile added to"},
		"unchanged":      {"APPDATA=%s\n", strings.Replace(dashboard, "    - Run the server:\n", "    - Run the server:\n"+card("        ", "example.org"), 1), 0, "ok    %s/homepage/services.yaml: the Store tile unchanged"},
		"no APPDATA":     {"DOMAIN=example.org\n", dashboard, 0, "WARN\x1b[0m  no APPDATA in"},
		"no file":        {"APPDATA=%s\n", "", 0, "WARN\x1b[0m  no dashboard config at"},
		"broken markers": {"APPDATA=%s\n", dashboard + "# aurora-store:tile end\n", 1, "FAIL\x1b[0m  %s/homepage/services.yaml has its Store tile markers"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := tileDir(t)
			appdata := filepath.Join(dir, "appdata")
			os.MkdirAll(filepath.Join(appdata, "homepage"), 0o755)
			os.WriteFile(filepath.Join(dir, ".env"), []byte(strings.ReplaceAll(c.env, "%s", appdata)), 0o600)
			if c.file != "" {
				os.WriteFile(filepath.Join(appdata, "homepage/services.yaml"), []byte(c.file), 0o644)
			}
			script := "set -Eeuo pipefail\n" + strings.Join(helpers, "\n") + "\ntrap 'die \"stopped at line $LINENO: $BASH_COMMAND\"' ERR\n" +
				"STACK_DIR=\"$1\" DOMAIN=example.org BIN=/nonexistent PAGE_BIN=/nonexistent\n" +
				strings.ReplaceAll(src[start:end], "/var/backups/aurora-store", "\"$1/backups\"")
			out, err := exec.Command(bash, "-c", script, "bash", dir).CombinedOutput()
			code := 0
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			if code != c.code || !strings.Contains(string(out), strings.ReplaceAll(c.says, "%s", appdata)) {
				t.Fatalf("exit %d, want %d:\n%s", code, c.code, out)
			}
			if c.file != "" && name != "added" {
				if got, _ := os.ReadFile(filepath.Join(appdata, "homepage/services.yaml")); string(got) != c.file {
					t.Errorf("services.yaml changed:\n%s", got)
				}
			}
		})
	}
}

// A backup that fails, or comes out short, is never put back over the file:
// store_tile stops before writing, and the file stays as it was.
func TestInstallsTileBackupThatFails(t *testing.T) {
	for name, extra := range map[string]string{
		"a copy that fails halfway":   `cp() { head -c 100 "$1" > "$2"; return 1; }`,
		"a copy that comes out short": `cp() { head -c 100 "$1" > "$2"; }`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := tileDir(t)
			file := filepath.Join(dir, "services.yaml")
			os.WriteFile(file, []byte(dashboard), 0o644)
			ok, said := runTile(t, file, "example.org", filepath.Join(dir, "b"), extra)
			if ok != "0" || !strings.Contains(said, "couldn't back up") {
				t.Fatalf("ok=%s said=%q", ok, said)
			}
			if got, _ := os.ReadFile(file); string(got) != dashboard {
				t.Fatalf("the file changed:\n%s", got)
			}
			for _, n := range backupsIn(t, filepath.Join(dir, "b")) {
				t.Errorf("left %s", n)
			}
		})
	}
}

// tileDir is a folder for store_tile's tests to write in. Run as root, the
// file's folder is root's, and store_tile writes there only when every
// folder above it is root's alone to change too (2.3's review, N3), which
// t.TempDir's /tmp isn't (everyone may write in it): the folder is made
// under one whose every folder up to / is root's, 0755 or narrower. Not run
// as root, it's t.TempDir (the folder is the test's user's, as whom
// store_tile writes).
func tileDir(t *testing.T) string {
	t.Helper()
	if os.Geteuid() != 0 {
		return t.TempDir()
	}
	for _, base := range []string{"/root", "/var/lib", "/opt", "/"} {
		if !rootsAlone(base) {
			continue
		}
		dir, err := os.MkdirTemp(base, "aurora-tile-test-")
		if err != nil {
			continue
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		return dir
	}
	t.Skip("no folder here whose every folder above is root's alone")
	return ""
}

// rootsAlone says whether dir and every folder above it are root's, not
// links, and not writable by group or others.
func rootsAlone(dir string) bool {
	for d := dir; ; d = filepath.Dir(d) {
		fi, err := os.Lstat(d)
		if err != nil || !fi.IsDir() || fi.Mode().Perm()&0o022 != 0 || fi.Sys().(*syscall.Stat_t).Uid != 0 {
			return false
		}
		if d == "/" {
			return true
		}
	}
}

// tileShell runs install.sh's store_tile functions, then script, with args.
func tileShell(t *testing.T, script string, args ...string) (string, error) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash here")
	}
	out, err := exec.Command(bash, append([]string{"-c", "set -Eeuo pipefail\n" + tileFuncs(t) + "\n" + script, "bash"}, args...)...).CombinedOutput()
	return string(out), err
}

// otherUsersFolder makes a folder owned by uid and gid 65534 (nobody) that
// that user can reach, for the tests of reading and writing as the folder's
// owner. It needs root and a setpriv that takes --reuid.
func otherUsersFolder(t *testing.T) string {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root, to give a folder to another user")
	}
	if out, err := exec.Command("setpriv", "--help").CombinedOutput(); err != nil || !strings.Contains(string(out), "--reuid") {
		t.Skip("no setpriv with --reuid here")
	}
	top := t.TempDir()
	for d := top; d != filepath.Dir(d) && d != os.TempDir(); d = filepath.Dir(d) {
		os.Chmod(d, 0o755) // t.TempDir's folders are 0700
	}
	dir := filepath.Join(top, "homepage")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(dir, 65534, 65534); err != nil {
		t.Fatal(err)
	}
	return dir
}

// In a folder of the apps' user, the file is read and written as that user:
// it keeps its owner, and the backup is root's.
func TestInstallsTileAsTheFoldersOwner(t *testing.T) {
	dir := otherUsersFolder(t)
	file := filepath.Join(dir, "services.yaml")
	os.WriteFile(file, []byte(dashboard), 0o640)
	os.Chown(file, 65534, 65534)
	before, _ := os.Stat(file)
	backups := filepath.Join(filepath.Dir(dir), "b")

	ok, said := runTile(t, file, "example.org", backups, "")
	if ok != "1" || !strings.Contains(said, "added") {
		t.Fatalf("ok=%s said=%q", ok, said)
	}
	got, _ := os.ReadFile(file)
	if want := strings.Replace(dashboard, "    - Run the server:\n", "    - Run the server:\n"+card("        ", "example.org"), 1); string(got) != want {
		t.Fatalf("services.yaml:\n%s", got)
	}
	after, _ := os.Stat(file)
	if st := after.Sys().(*syscall.Stat_t); !os.SameFile(before, after) || st.Uid != 65534 || st.Gid != 65534 || after.Mode().Perm() != 0o640 {
		t.Errorf("the file was replaced or changed hands: %d:%d %v", st.Uid, st.Gid, after.Mode())
	}
	bk := backupsIn(t, backups)
	if len(bk) != 1 {
		t.Fatalf("backups: %v", bk)
	}
	fi, _ := os.Stat(filepath.Join(backups, bk[0]))
	if st := fi.Sys().(*syscall.Stat_t); st.Uid != 0 || st.Gid != 0 || fi.Mode().Perm() != 0o600 {
		t.Errorf("the backup is %d:%d %v, want root's 0600", st.Uid, st.Gid, fi.Mode().Perm())
	}
}

// A link swapped in for the file between store_tile's look and its read or
// write (the folder's owner can do that at any moment) gets root nothing: the
// read and the write run as that owner, so a link to a file of root's fails.
func TestInstallsTileThroughASwappedLink(t *testing.T) {
	dir := otherUsersFolder(t)
	secret := filepath.Join(filepath.Dir(dir), "roots-only")
	os.WriteFile(secret, []byte("root's alone\n"), 0o600)
	src := filepath.Join(filepath.Dir(dir), "new")
	os.WriteFile(src, []byte("written\n"), 0o600)
	link := filepath.Join(dir, "services.yaml")
	if err := os.Symlink(secret, link); err != nil {
		t.Fatal(err)
	}
	if out, err := tileShell(t, `tile_read "$1"`, link); err == nil || strings.Contains(out, "root's alone") {
		t.Errorf("read through the link: %v %q", err, out)
	}
	if out, err := tileShell(t, `tile_write "$1" "$2"`, src, link); err == nil {
		t.Errorf("wrote through the link: %q", out)
	}
	if out, err := tileShell(t, `tile_bak="$1" tile_file="$2"; tile_put_back`, src, link); err == nil {
		t.Errorf("put back through the link: %q", out)
	}
	if got, _ := os.ReadFile(secret); string(got) != "root's alone\n" {
		t.Errorf("root's file changed: %q", got)
	}
}

// A link where the file should be, and a folder of root's that others may
// write in, are left alone with a word why.
func TestInstallsTileLeavesUnsafePlacesAlone(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.yaml")
	os.WriteFile(real, []byte(dashboard), 0o644)
	os.Symlink(real, filepath.Join(dir, "services.yaml"))
	if ok, said := runTile(t, filepath.Join(dir, "services.yaml"), "example.org", filepath.Join(dir, "b"), ""); ok != "1" || !strings.Contains(said, "is a link") {
		t.Fatalf("a link: ok=%s said=%q", ok, said)
	}
	if got, _ := os.ReadFile(real); string(got) != dashboard {
		t.Fatal("wrote through a link")
	}
	if os.Geteuid() != 0 {
		return
	}
	open := filepath.Join(dir, "open")
	os.Mkdir(open, 0o777)
	os.Chmod(open, 0o777)
	file := filepath.Join(open, "services.yaml")
	os.WriteFile(file, []byte(dashboard), 0o644)
	if ok, said := runTile(t, file, "example.org", filepath.Join(dir, "b"), ""); ok != "1" || !strings.Contains(said, "others may write in it") {
		t.Fatalf("a folder others may write in: ok=%s said=%q", ok, said)
	}
	if got, _ := os.ReadFile(file); string(got) != dashboard {
		t.Fatal("wrote in a folder others may write in")
	}
}

// The read takes a plain file only, and not much of one: a device or a pipe
// swapped in for the file can't fill root's disk or hold install.sh up, and
// a file bigger than any dashboard's is left alone.
func TestInstallsTileReadsOnlyAPlainFileOfASaneSize(t *testing.T) {
	if out, err := tileShell(t, `tile_read /dev/zero | wc -c`); strings.TrimSpace(out) != "0" {
		t.Errorf("read a device: %v %q", err, out)
	}
	dir := tileDir(t)
	fifo := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := tileShell(t, `tile_read "$1" | wc -c`, fifo); strings.TrimSpace(out) != "0" {
		t.Errorf("read a pipe: %v %q", err, out)
	}
	file := filepath.Join(dir, "services.yaml")
	big := dashboard + strings.Repeat("# padding\n", 110000) // over 1 MiB
	os.WriteFile(file, []byte(big), 0o644)
	if ok, said := runTile(t, file, "example.org", filepath.Join(dir, "b"), ""); ok != "0" || !strings.Contains(said, "bigger than 1 MiB") {
		t.Fatalf("a big file: ok=%s said=%q", ok, said)
	}
	if got, _ := os.ReadFile(file); string(got) != big {
		t.Fatal("a big file changed")
	}
}

// A file the folder's owner doesn't own can't be written as that owner: it is
// left alone with a word why, not failed and "put back".
func TestInstallsTileLeavesAFileOfAnotherOwnerAlone(t *testing.T) {
	dir := otherUsersFolder(t)
	file := filepath.Join(dir, "services.yaml")
	os.WriteFile(file, []byte(dashboard), 0o644) // root's, in nobody's folder
	ok, said := runTile(t, file, "example.org", filepath.Join(filepath.Dir(dir), "b"), "")
	if ok != "1" || !strings.Contains(said, "isn't owned by its folder's owner") {
		t.Fatalf("ok=%s said=%q", ok, said)
	}
	if got, _ := os.ReadFile(file); string(got) != dashboard {
		t.Fatal("the file changed")
	}
}

// N3 (2.3's review): in a folder of root's, store_tile writes only when
// every folder above it is root's too, not a link, and not writable by group
// or others; otherwise it leaves the file alone, saying which folder.
func TestInstallsTileWantsEveryFolderAboveRootsAlone(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root, for folders of root's and others'")
	}
	base := tileDir(t)
	for name, c := range map[string]struct {
		make func(t *testing.T) (file, says string)
	}{
		"under /tmp": {func(t *testing.T) (string, string) {
			dir := filepath.Join(t.TempDir(), "homepage")
			os.Mkdir(dir, 0o755)
			return filepath.Join(dir, "services.yaml"), "/tmp above it isn't root's alone to change"
		}},
		"a folder above of another owner": {func(t *testing.T) (string, string) {
			mid := filepath.Join(base, "theirs")
			os.Mkdir(mid, 0o755)
			os.Chown(mid, 65534, 65534)
			dir := filepath.Join(mid, "homepage")
			os.Mkdir(dir, 0o755)
			return filepath.Join(dir, "services.yaml"), mid + " above it isn't root's alone to change"
		}},
		"a folder above its group may write in": {func(t *testing.T) (string, string) {
			mid := filepath.Join(base, "grouped")
			os.Mkdir(mid, 0o775)
			os.Chmod(mid, 0o775)
			dir := filepath.Join(mid, "homepage")
			os.Mkdir(dir, 0o755)
			return filepath.Join(dir, "services.yaml"), mid + " above it"
		}},
		"a link above": {func(t *testing.T) (string, string) {
			real := filepath.Join(base, "real")
			os.MkdirAll(filepath.Join(real, "homepage"), 0o755)
			link := filepath.Join(base, "linked")
			os.Symlink(real, link)
			return filepath.Join(link, "homepage", "services.yaml"), link + " above it"
		}},
	} {
		t.Run(name, func(t *testing.T) {
			file, says := c.make(t)
			if err := os.WriteFile(file, []byte(dashboard), 0o644); err != nil {
				t.Fatal(err)
			}
			ok, said := runTile(t, file, "example.org", filepath.Join(base, "b-"+strings.ReplaceAll(name, " ", "-")), "")
			if ok != "1" || !strings.HasPrefix(said, "skipped: ") || !strings.Contains(said, says) {
				t.Fatalf("ok=%s said=%q", ok, said)
			}
			if got, _ := os.ReadFile(file); string(got) != dashboard {
				t.Fatal("the file changed")
			}
		})
	}
	// Every folder above root's alone: written (the other tests' case).
	dir := filepath.Join(base, "safe", "homepage")
	os.MkdirAll(dir, 0o755)
	file := filepath.Join(dir, "services.yaml")
	os.WriteFile(file, []byte(dashboard), 0o644)
	if ok, said := runTile(t, file, "example.org", filepath.Join(base, "b"), ""); ok != "1" || !strings.Contains(said, "added") {
		t.Fatalf("a safe chain: ok=%s said=%q", ok, said)
	}
}

// L7 (2.3's review): a file the card would take past the 1 MiB that
// store_tile reads back is refused before anything is written, saying so,
// rather than written and "put back".
func TestInstallsTileRefusesAFileTheCardWouldTakePastTheLimit(t *testing.T) {
	dir := tileDir(t)
	file := filepath.Join(dir, "services.yaml")
	pad := strings.Repeat("#", 99) + "\n"
	big := dashboard + strings.Repeat(pad, (1048576-100-len(dashboard))/len(pad)) // under the limit, by less than the card
	if err := os.WriteFile(file, []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	backups := filepath.Join(dir, "b")
	ok, said := runTile(t, file, "example.org", backups, "")
	if ok != "0" || !strings.Contains(said, "with the Store's card would be bigger than 1 MiB") || !strings.Contains(said, "nothing was changed") || strings.Contains(said, "put back") {
		t.Fatalf("ok=%s said=%q", ok, said)
	}
	if got, _ := os.ReadFile(file); string(got) != big {
		t.Fatal("the file changed")
	}
	for _, n := range backupsIn(t, backups) {
		t.Errorf("left %s", n)
	}
}

// N5 (2.3's review): the children that read and write the file run with a
// clean environment (a minimal PATH, nothing else of install.sh's), in a
// session of their own (so no terminal), as root in a folder of root's and
// as the folder's owner in another's.
func TestInstallsTileChildrenGetACleanEnvironmentAndTheirOwnSession(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc here")
	}
	if out, err := exec.Command("setsid", "--help").CombinedOutput(); err != nil || !strings.Contains(string(out), "--wait") {
		t.Skip("no setsid with --wait here")
	}
	folders := map[string]string{"root's": tileDir(t)}
	if os.Geteuid() == 0 {
		if out, err := exec.Command("setpriv", "--help").CombinedOutput(); err == nil && strings.Contains(string(out), "--reuid") {
			folders["another user's"] = otherUsersFolder(t)
		}
	}
	for name, dir := range folders {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(dir, "services.yaml")
			script := `export TERM=xterm-fake FAKE_SECRET=fake HOME=/fake
read -r mine < /proc/self/stat
echo "mine=$mine"
tile_as_owner "$1" sh -c 'env; read -r l < /proc/self/stat; echo "child=$l"; id -u'`
			out, err := tileShell(t, script, file)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			sid := func(prefix string) string {
				for _, l := range strings.Split(out, "\n") {
					if rest, ok := strings.CutPrefix(l, prefix); ok {
						f := strings.Fields(rest[strings.LastIndex(rest, ")")+1:])
						if len(f) > 3 {
							return f[3] // state, ppid, pgrp, session
						}
					}
				}
				return ""
			}
			if m, c := sid("mine="), sid("child="); m == "" || c == "" || m == c {
				t.Errorf("the child's session %q, install.sh's %q:\n%s", c, m, out)
			}
			for _, never := range []string{"TERM=", "FAKE_SECRET", "HOME="} {
				if strings.Contains(out, never) {
					t.Errorf("the child got %s:\n%s", never, out)
				}
			}
			if !strings.Contains(out, "PATH=/usr/sbin:/usr/bin:/sbin:/bin\n") {
				t.Errorf("the child's PATH:\n%s", out)
			}
			if name == "another user's" && !strings.HasSuffix(strings.TrimSpace(out), "\n65534") {
				t.Errorf("not run as the folder's owner:\n%s", out)
			}
		})
	}
}

// When the write and its put-back both fail, store_tile says how to put the
// file back by hand as its folder's owner (the 3.2a review's point): never
// "copy it over", which as root would write through a link swapped in. The
// command it gives works.
func TestInstallsTileSaysHowToPutBackAsTheFoldersOwner(t *testing.T) {
	failing := `tile_copy_in() { return 1; }`
	check := func(t *testing.T, dir, want string) {
		file := filepath.Join(dir, "services.yaml")
		os.WriteFile(file, []byte(dashboard), 0o644)
		if want != "" {
			os.Chown(file, 65534, 65534)
		}
		backups := filepath.Join(filepath.Dir(dir), "b-"+filepath.Base(dir))
		ok, said := runTile(t, file, "example.org", backups, failing)
		bk := backupsIn(t, backups)
		if ok != "0" || len(bk) != 1 || !strings.Contains(said, "nor put it back") || strings.Contains(said, "copy ") || !strings.Contains(said, want+`sh -c 'cat > "$1"' sh `+file+" < "+filepath.Join(backups, bk[0])) {
			t.Fatalf("ok=%s said=%q", ok, said)
		}
		// The command, as given, puts the file back.
		os.WriteFile(file, []byte("broken\n"), 0o644)
		cmd := said[strings.Index(said, "): ")+3:]
		if out, err := exec.Command("bash", "-c", cmd).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s", cmd, err, out)
		}
		if got, _ := os.ReadFile(file); string(got) != dashboard {
			t.Fatalf("not put back: %q", got)
		}
	}
	t.Run("a folder of root's", func(t *testing.T) {
		if os.Geteuid() != 0 {
			t.Skip("needs root")
		}
		dir := filepath.Join(tileDir(t), "homepage")
		os.Mkdir(dir, 0o755)
		check(t, dir, "")
	})
	t.Run("the apps' user's folder", func(t *testing.T) {
		check(t, otherUsersFolder(t), "setpriv --reuid=65534 --regid=65534 --clear-groups -- ")
	})
}
