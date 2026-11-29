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
	dir := t.TempDir()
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
			dir := t.TempDir()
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
			dir := t.TempDir()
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
			dir := t.TempDir()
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
