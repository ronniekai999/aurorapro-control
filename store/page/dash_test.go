package page

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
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
	cmd := exec.Command(bash, "-c", "set -Eeuo pipefail\n"+tileFuncs(t)+"\nexport FAKE_SECRET=not-for-the-child HOME=/root\nexec 3</dev/null 4</dev/null 5</dev/null 6</dev/null 7</dev/null 8</dev/null 9</dev/null\n"+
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
for n in 2 3 4 5 6 7 8 9; do [ -e /proc/$$/fd/$n ] && echo "fd$n=$(readlink /proc/$$/fd/$n)"; done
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
		for _, fd := range []string{"fd3", "fd4", "fd5", "fd6", "fd7", "fd8", "fd9"} {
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

// The child runs with its owner's own group, from /etc/passwd, whatever group
// the folder has; a folder whose owner isn't a user here is left alone.
func TestTheDashboardChildTakesItsOwnersOwnGroup(t *testing.T) {
	dir := otherUsersFolder(t)
	os.Chown(dir, 65534, 0) // nobody's folder, root's group
	if out := dashChild(t, dir, "echo gid=$(id -g)"); !strings.Contains(out, "gid=65534\n") {
		t.Errorf("the child took the folder's group, not its owner's:\n%s", out)
	}
	os.Chown(dir, 4242, 4242) // no such user here (made up)
	file := filepath.Join(dir, "services.yaml")
	os.WriteFile(file, []byte(dashboard), 0o644)
	os.Chown(file, 4242, 4242)
	ok, said := runTile(t, file, "example.org", filepath.Join(filepath.Dir(dir), "b"), "")
	if ok != "1" || !strings.Contains(said, "(uid 4242) isn't a user on this server") {
		t.Fatalf("ok=%s said=%q", ok, said)
	}
	if got, _ := os.ReadFile(file); string(got) != dashboard {
		t.Fatal("the file changed")
	}
}

// Root's own timeout stops a child that never ends, whatever its owner does
// to it (here it stops itself), and root's own head takes no more than
// DASH_MAX+1 bytes of what it reads.
func TestTheDashboardLimitsAreRoots(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash here")
	}
	dir := otherUsersFolder(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	cmd := exec.CommandContext(ctx, bash, "-c", tileFuncs(t)+"\nDASH_SECONDS=1\n"+`dash_as_owner "$1/services.yaml" sh -c 'kill -STOP $$' </dev/null`, "bash", dir)
	if out, err := cmd.CombinedOutput(); err == nil || ctx.Err() != nil {
		t.Fatalf("a stopped child: %v %q (after %v)", err, out, time.Since(start))
	}
	if d := time.Since(start); d > 15*time.Second {
		t.Errorf("root's timeout took %v", d)
	}
	file := filepath.Join(dir, "services.yaml")
	big := strings.Repeat("x", 3<<20)
	os.WriteFile(file, []byte(big), 0o644)
	os.Chown(file, 65534, 65534)
	out, _ := tileShell(t, `set +e; dash_read "$1" | wc -c; echo "status=${PIPESTATUS[0]}"`, file)
	if want := "1048577\nstatus=3\n"; out != want {
		t.Errorf("reading 3 MiB: %q, want %q", out, want)
	}
}

// When a write and its put-back both fail, the message gives the command
// that puts the file back as its folder's owner (never root's own copy over
// a path the owner controls), and that command works; through a link the
// owner swapped in, it can't reach root's files.
func TestTheDashboardPutBackCommandIsTheOwners(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash here")
	}
	dir := otherUsersFolder(t)
	file := filepath.Join(dir, "services.yaml")
	os.WriteFile(file, []byte("broken\n"), 0o640)
	os.Chown(file, 65534, 65534)
	bak := filepath.Join(filepath.Dir(dir), "services.yaml.bak")
	os.WriteFile(bak, []byte(dashboard), 0o600)
	out, err := tileShell(t, `dash_file="$1" dash_bak="$2"; dash_put_back_command`, file, bak)
	want := "setsid -w env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin setpriv --reuid=65534 --regid=65534 --clear-groups --no-new-privs -- sh -c 'cat > \"$1\"' sh " + file + " < " + bak
	if err != nil || out != want {
		t.Fatalf("%v\n%q\nwant\n%q", err, out, want)
	}
	if b, err := exec.Command(bash, "-c", out).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, b)
	}
	if got, _ := os.ReadFile(file); string(got) != dashboard {
		t.Fatalf("not put back: %q", got)
	}
	if fi, _ := os.Stat(file); fi.Sys().(*syscall.Stat_t).Uid != 65534 {
		t.Error("the file changed hands")
	}
	secret := filepath.Join(filepath.Dir(dir), "roots-only")
	os.WriteFile(secret, []byte("root's alone\n"), 0o600)
	os.Remove(file)
	os.Symlink(secret, file)
	if err := exec.Command(bash, "-c", out).Run(); err == nil {
		t.Error("the command wrote through a link")
	}
	if got, _ := os.ReadFile(secret); string(got) != "root's alone\n" {
		t.Errorf("root's file changed: %q", got)
	}
	// And dash_update's message carries it.
	os.Remove(file)
	os.WriteFile(file, []byte(dashboard), 0o640)
	os.Chown(file, 65534, 65534)
	ok, said := runTile(t, file, "example.org", filepath.Join(filepath.Dir(dir), "b"),
		`dash_write() { return 1; }; dash_copy_in() { return 1; }`)
	if ok != "0" || !strings.Contains(said, "nor put it back; put it back as its folder's owner with: setsid -w env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin setpriv --reuid=65534 --regid=65534 --clear-groups --no-new-privs -- sh -c 'cat > \"$1\"' sh "+file+" < ") || strings.Contains(said, "copy ") {
		t.Fatalf("ok=%s said=%q", ok, said)
	}
}

// Two backups in the same second don't overwrite each other: the second is
// numbered (the clock is fixed here, so they always fall in one second).
func TestTheDashboardBackupsInOneSecondAreKeptApart(t *testing.T) {
	dir := tileDir(t)
	file := filepath.Join(dir, "services.yaml")
	backups := filepath.Join(dir, "b")
	os.WriteFile(file, []byte(dashboard), 0o644)
	fixed := `date() { echo 20261129-120000; }`
	if ok, said := runTile(t, file, "example.org", backups, fixed); ok != "1" || !strings.Contains(said, "added") {
		t.Fatalf("ok=%s said=%q", ok, said)
	}
	if ok, said := runTile(t, file, "example.net", backups, fixed); ok != "1" || !strings.Contains(said, "brought up to date") {
		t.Fatalf("ok=%s said=%q", ok, said)
	}
	first, _ := os.ReadFile(filepath.Join(backups, "services.yaml.20261129-120000"))
	second, _ := os.ReadFile(filepath.Join(backups, "services.yaml.20261129-120000.2"))
	if string(first) != dashboard || !strings.Contains(string(second), "https://store.example.org") {
		t.Errorf("the backups: %v", backupsIn(t, backups))
	}
}

// The owner is looked up once per update: a folder that changes owner
// between the read and the write stops the write (3.2a's review, N1), and
// the file is left as it was, never written as another user. The new owner
// is a real user here (one the old per-call lookup would have written as).
func TestTheDashboardBlockStopsWhenTheFoldersOwnerChanges(t *testing.T) {
	dir := otherUsersFolder(t)
	if out, err := exec.Command("setsid", "--help").CombinedOutput(); err != nil || !strings.Contains(string(out), "--wait") {
		t.Skip("no setsid with --wait here")
	}
	var other *user.User
	for _, id := range []string{"1", "2", "3"} {
		if u, err := user.LookupId(id); err == nil {
			other = u
			break
		}
	}
	if other == nil {
		t.Skip("no system user with a low uid here")
	}
	file := filepath.Join(dir, "services.yaml")
	if err := os.WriteFile(file, []byte("a: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(file, 65534, 65534); err != nil {
		t.Fatal(err)
	}
	backups := filepath.Join(filepath.Dir(dir), "backups")
	out, err := tileShell(t, `u="$3" g="$4"; change() { chown "$u:$g" "${dash_file%/*}" "$dash_file"; printf 'a: 2\n' > "$2"; }
dash_update "$1" "$2" change; printf '%s|%s\n' "$dash_state" "$dash_said"`, file, backups, other.Uid, other.Gid)
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if !strings.HasPrefix(out, "fail|"+dir+" changed owner during the update; nothing was changed") {
		t.Errorf("an owner changed mid-update: %q", out)
	}
	if b, _ := os.ReadFile(file); string(b) != "a: 1\n" {
		t.Errorf("written as another user: %q", b)
	}
}
