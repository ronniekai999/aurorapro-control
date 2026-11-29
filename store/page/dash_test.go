package page

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// The dash_file block reads and writes Homepage's services.yaml as its
// folder's owner, for install.sh's Store tile and for the stack command's
// cards (step 3.2a). It is one block, byte for byte, in both scripts; these
// tests run install.sh's copy (tileFuncs), and the first holds stack's to it.

// dashBlock is the dash_file block in a script, between its markers.
func dashBlock(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	const begin, end = "\n# >>> dash_file", "\n# <<< dash_file\n"
	if strings.Count(src, begin) != 1 || strings.Count(src, end) != 1 {
		t.Fatalf("%s: the dash_file block isn't there exactly once", file)
	}
	i, j := strings.Index(src, begin), strings.Index(src, end)
	if j < i {
		t.Fatalf("%s: the dash_file block's markers are out of order", file)
	}
	return src[i : j+len(end)]
}

func TestTheDashboardBlockIsTheSameInBoth(t *testing.T) {
	inInstall, inStack := dashBlock(t, "../../deploy/install.sh"), dashBlock(t, "../../server/stack")
	if inInstall != inStack {
		t.Fatal("deploy/install.sh and server/stack have different dash_file blocks: change both the same way (stack's needs a new line in deploy/stack.known.sha256)")
	}
	// install.sh's tile uses it, and these tests run it from there.
	if !strings.Contains(tileFuncs(t), inInstall) {
		t.Fatal("install.sh's dash_file block isn't inside its store_tile functions, which the tests run")
	}
	// Nothing outside the block reaches the file another way.
	for _, f := range []string{"../../deploy/install.sh", "../../server/stack"} {
		b, _ := os.ReadFile(f)
		rest := strings.Replace(string(b), dashBlock(t, f), "", 1)
		for _, banned := range []string{"setpriv", "dash_as_owner"} {
			if strings.Contains(rest, banned) {
				t.Errorf("%s uses %s outside the dash_file block", f, banned)
			}
		}
	}
}

// dashChild runs dash_as_owner on a file in dir with script as the child (a
// sh -c script), from a shell that holds a secret in its environment and an
// extra file open, with the child's input /dev/null and its output a pipe.
// As root, the shell also holds a supplementary group (4242, made up), which
// the child must not keep.
func dashChild(t *testing.T, dir, script string) string {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash here")
	}
	cmd := exec.Command(bash, "-c", "set -Eeuo pipefail\n"+tileFuncs(t)+"\nexport FAKE_SECRET=not-for-the-child HOME=/root\nexec 3</dev/null\n"+
		`dash_as_owner "$1/services.yaml" sh -c "$2" </dev/null`, "bash", dir, script)
	if os.Geteuid() == 0 {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 0, Gid: 0, Groups: []uint32{0, 4242}}}
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("dash_as_owner: %v\n%s", err, out)
	}
	return string(out)
}

// The child runs as the folder's owner with no groups and no way to gain
// privileges, in a session of its own, with PATH alone in its environment,
// nothing open but its input and output, and its errors going nowhere.
func TestTheDashboardChildIsCutOff(t *testing.T) {
	const probe = `echo "uid=$(id -u) gid=$(id -g) groups=$(id -G)"
echo "pid=$$ sid=$(cut -d' ' -f6 /proc/$$/stat)"
grep '^NoNewPrivs:' /proc/$$/status
for n in 2 3 4 9; do [ -e /proc/$$/fd/$n ] && echo "fd$n=$(readlink /proc/$$/fd/$n)"; done
echo "env=$(env | sed 's/=.*//' | sort | tr '\n' ' ')"
echo "path=$PATH"
echo "an error line" >&2`
	check := func(t *testing.T, out, who string) {
		t.Helper()
		lines := map[string]string{}
		for _, l := range strings.Split(out, "\n") {
			if k, v, ok := strings.Cut(l, "="); ok && !strings.Contains(k, " ") {
				lines[k] = v
			}
		}
		if !strings.Contains(out, "uid="+who) {
			t.Errorf("the child isn't uid %s:\n%s", who, out)
		}
		pid, sid, _ := strings.Cut(lines["pid"], " sid=")
		if pid == "" || pid != sid {
			t.Errorf("the child isn't in a session of its own (pid %q, session %q)", pid, sid)
		}
		if lines["path"] != "/usr/sbin:/usr/bin:/sbin:/bin" {
			t.Errorf("the child's PATH is %q", lines["path"])
		}
		if lines["env"] == "" {
			t.Errorf("no env line:\n%s", out)
		}
		for _, name := range strings.Fields(lines["env"]) {
			switch name {
			case "PATH", "PWD", "SHLVL", "_", "OLDPWD": // set by the child's own shell, or env -i's PATH
			default:
				t.Errorf("the child's environment has %s", name)
			}
		}
		if strings.Contains(out, "not-for-the-child") || strings.Contains(out, "FAKE_SECRET") {
			t.Errorf("the child sees the caller's environment:\n%s", out)
		}
		if lines["fd2"] != "/dev/null" {
			t.Errorf("the child's errors go to %q, not nowhere", lines["fd2"])
		}
		for _, fd := range []string{"fd3", "fd4", "fd9"} {
			if v, ok := lines[fd]; ok {
				t.Errorf("the child has %s open (%s)", fd, v)
			}
		}
		if strings.Contains(out, "an error line") {
			t.Errorf("the child's errors reach the caller:\n%s", out)
		}
	}
	t.Run("a folder of root's", func(t *testing.T) {
		dir := t.TempDir()
		out := dashChild(t, dir, probe)
		check(t, out, "0")
	})
	t.Run("the apps' user's folder", func(t *testing.T) {
		dir := otherUsersFolder(t)
		out := dashChild(t, dir, probe)
		check(t, out, "65534")
		if !strings.Contains(out, "uid=65534 gid=65534 groups=65534\n") {
			t.Errorf("the child keeps other groups:\n%s", out)
		}
		if !strings.Contains(out, "NoNewPrivs:\t1") {
			t.Errorf("the child could gain privileges:\n%s", out)
		}
	})
}

// A child is never handed a terminal: with the caller's input or output one,
// dash_as_owner runs nothing.
func TestTheDashboardChildGetsNoTerminal(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash here")
	}
	tty := openPTY(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	for name, wire := range map[string]func(*exec.Cmd){
		"input":  func(c *exec.Cmd) { c.Stdin = tty },
		"output": func(c *exec.Cmd) { c.Stdout = tty },
	} {
		t.Run(name, func(t *testing.T) {
			os.Remove(marker)
			cmd := exec.Command(bash, "-c", tileFuncs(t)+"\n"+`dash_as_owner "$1/services.yaml" touch "$2"`, "bash", dir, marker)
			wire(cmd)
			if err := cmd.Run(); err == nil {
				t.Error("dash_as_owner ran with a terminal")
			}
			if _, err := os.Stat(marker); err == nil {
				t.Error("the child ran with a terminal")
			}
		})
	}
	// And with neither, it runs.
	cmd := exec.Command(bash, "-c", tileFuncs(t)+"\n"+`dash_as_owner "$1/services.yaml" touch "$2" </dev/null`, "bash", dir, marker)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Error("the child didn't run with a pipe and /dev/null")
	}
}

// In a folder of root's, the file is written only when every folder above it
// is root's alone to change (2.3's review, N3): otherwise one of them could
// be swapped for a link under it. As install.sh's tile sees it.
func TestTheDashboardFileWantsRootsFoldersAllTheWayUp(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root, for folders of root's and another user's")
	}
	base := tileDir(t)
	for name, c := range map[string]func() (file, says string){
		"under /tmp, which everyone may write in": func() (string, string) {
			dir := filepath.Join(t.TempDir(), "homepage")
			os.Mkdir(dir, 0o755)
			return filepath.Join(dir, "services.yaml"), "/tmp above it isn't root's alone to change"
		},
		"a folder above of another owner": func() (string, string) {
			mid := filepath.Join(base, "theirs")
			os.Mkdir(mid, 0o755)
			os.Chown(mid, 65534, 65534)
			os.Mkdir(filepath.Join(mid, "homepage"), 0o755)
			return filepath.Join(mid, "homepage", "services.yaml"), mid + " above it"
		},
		"a folder above its group may write in": func() (string, string) {
			mid := filepath.Join(base, "grouped")
			os.Mkdir(mid, 0o775)
			os.Chmod(mid, 0o775)
			os.Mkdir(filepath.Join(mid, "homepage"), 0o755)
			return filepath.Join(mid, "homepage", "services.yaml"), mid + " above it"
		},
		"a link above": func() (string, string) {
			os.MkdirAll(filepath.Join(base, "real", "homepage"), 0o755)
			os.Symlink(filepath.Join(base, "real"), filepath.Join(base, "linked"))
			return filepath.Join(base, "linked", "homepage", "services.yaml"), filepath.Join(base, "linked") + " above it"
		},
	} {
		t.Run(name, func(t *testing.T) {
			file, says := c()
			if err := os.WriteFile(file, []byte(dashboard), 0o644); err != nil {
				t.Fatal(err)
			}
			ok, said := runTile(t, file, "example.org", filepath.Join(base, "b"), "")
			if ok != "1" || !strings.HasPrefix(said, "skipped: "+filepath.Dir(file)+" is root's, but ") || !strings.Contains(said, says) {
				t.Fatalf("ok=%s said=%q", ok, said)
			}
			if got, _ := os.ReadFile(file); string(got) != dashboard {
				t.Fatal("the file changed")
			}
		})
	}
}

// A change that would take the file past what's read back to check the write
// (1 MiB) is refused before anything is written (2.3's review, L7), not
// written and "put back".
func TestTheDashboardFileIsntWrittenPastWhatsReadBack(t *testing.T) {
	dir := tileDir(t)
	file := filepath.Join(dir, "services.yaml")
	pad := strings.Repeat("#", 99) + "\n"
	big := dashboard + strings.Repeat(pad, (1048576-100-len(dashboard))/len(pad)) // under the limit by less than the card
	if err := os.WriteFile(file, []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	backups := filepath.Join(dir, "b")
	ok, said := runTile(t, file, "example.org", backups, "")
	if ok != "0" || said != file+" would be bigger than 1 MiB with this change, more than is read back to check a write; nothing was changed" {
		t.Fatalf("ok=%s said=%q", ok, said)
	}
	if got, _ := os.ReadFile(file); string(got) != big {
		t.Fatal("the file changed")
	}
	for _, n := range backupsIn(t, backups) {
		t.Errorf("left %s", n)
	}
}
