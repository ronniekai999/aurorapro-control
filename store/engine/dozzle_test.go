package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/render"
)

// proxyRunner plays Docker's answers about Dozzle's proxy network and its
// proxy (as the stack's step 3.2a makes them, unless a test says otherwise),
// and hands every other command to the world's fakeRunner.
type proxyRunner struct {
	*fakeRunner
	net, proxy       string // the answers to the two inspects
	netErr, proxyErr error  // when set, those inspects fail with their answer
}

const (
	proxyNetOK = "mediastack_dozzleproxy|true|10.42.44.0/29,10.42.44.4/30 |dozzle-socket-proxy \n"
	proxyOK    = "mediastack|dozzle-socket-proxy|true|mediastack_dozzleproxy=10.42.44.2 \n"
)

func (p *proxyRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	cmd := name + " " + strings.Join(args, " ")
	switch {
	case strings.HasPrefix(cmd, "docker network inspect") && strings.HasSuffix(cmd, " mediastack_dozzleproxy"):
		p.fakeRunner.mu.Lock()
		p.fakeRunner.calls = append(p.fakeRunner.calls, cmd)
		p.fakeRunner.mu.Unlock()
		return p.net, p.netErr
	case strings.HasPrefix(cmd, "docker inspect --type container") && strings.HasSuffix(cmd, " dozzle-socket-proxy"):
		p.fakeRunner.mu.Lock()
		p.fakeRunner.calls = append(p.fakeRunner.calls, cmd)
		p.fakeRunner.mu.Unlock()
		return p.proxy, p.proxyErr
	}
	return p.fakeRunner.Run(ctx, name, args...)
}

func dozzleWorld(t *testing.T) (*world, *proxyRunner) {
	t.Helper()
	w := newWorld(t)
	pr := &proxyRunner{fakeRunner: w.run, net: proxyNetOK, proxy: proxyOK}
	w.e.Run = pr
	w.run.onUp = nil // Dozzle writes no key for a tile
	return w, pr
}

func dozzleDefaults(t *testing.T) catalog.Settings {
	a, ok := catalog.Get("dozzle")
	if !ok {
		t.Fatal("no dozzle")
	}
	return a.Defaults()
}

func checkNamed(r Review, prefix string) (Check, bool) {
	for _, c := range r.Checks {
		if strings.HasPrefix(c.Name, prefix) {
			return c, true
		}
	}
	return Check{}, false
}

func TestDozzlesReviewPassesWithItsProxyThere(t *testing.T) {
	w, _ := dozzleWorld(t)
	before := w.tree()
	r, err := w.e.Review(context.Background(), "dozzle", dozzleDefaults(t))
	if err != nil {
		t.Fatal(err)
	}
	if !r.OK {
		t.Fatalf("checks: %+v", r.Checks)
	}
	if got := w.tree(); strings.Join(got, "\n") != strings.Join(before, "\n") {
		t.Fatal("the review changed files")
	}
	for _, name := range []string{
		"Proxy network there: mediastack_dozzleproxy (10.42.44.0/29, internal)",
		"Its Docker proxy running: dozzle-socket-proxy, alone on mediastack_dozzleproxy at 10.42.44.2",
	} {
		if c, ok := checkNamed(r, name); !ok || !c.OK {
			t.Errorf("no passing check %q: %+v", name, r.Checks)
		}
	}
	if _, ok := checkNamed(r, "Stack network there"); ok {
		t.Error("Dozzle doesn't join the stack's network, so it isn't checked")
	}
	// The review says plainly what it reads, first.
	want := "Dozzle can read every container's logs and settings, their environment variables (API keys) included, and can change nothing: its proxy answers it reads only."
	if len(r.Risks) == 0 || r.Risks[0] != want {
		t.Errorf("the review's first risk: %q", r.Risks)
	}
	for _, x := range r.Risks {
		if strings.Contains(x, render.StackNetwork) {
			t.Errorf("a stack network risk for an app that doesn't join it: %q", x)
		}
	}
	compose := strings.Join(r.Files[0].Lines, "\n")
	if !strings.Contains(compose, `ipv4_address: "10.42.44.3"`) || !strings.Contains(compose, `name: "mediastack_dozzleproxy"`) || strings.Contains(compose, "docker.sock") {
		t.Errorf("the compose file shown:\n%s", compose)
	}
	if r.Files[0].Note != "" || !strings.Contains(r.Files[2].Note, "not shown") || strings.Contains(r.Files[2].Note, render.TileKeyVar) {
		t.Errorf("no widget, so no tile key: %+v", r.Files)
	}
}

// Without the stack's step 3.2a deployed, or with its network or proxy not
// as it makes them, the review fails, saying what to do; the install refuses.
func TestDozzlesReviewFailsWithoutItsProxy(t *testing.T) {
	gone := errors.New("exit status 1")
	for name, c := range map[string]struct {
		net, proxy       string
		netErr, proxyErr error
		check, says      string
	}{
		"no network (new Docker)": {"Error response from daemon: network mediastack_dozzleproxy not found\n", proxyOK, gone, nil,
			"Proxy network there", "Docker has no network mediastack_dozzleproxy: deploy the stack's step 3.2a (Dozzle's Docker proxy) first"},
		"no network (old Docker)": {"Error: No such network: mediastack_dozzleproxy\n", proxyOK, gone, nil,
			"Proxy network there", "Docker has no network mediastack_dozzleproxy: deploy the stack's step 3.2a (Dozzle's Docker proxy) first"},
		"no proxy": {proxyNetOK, "Error: No such container: dozzle-socket-proxy\n", nil, gone,
			"Its Docker proxy running", "there's no dozzle-socket-proxy container: deploy the stack's step 3.2a (Dozzle's Docker proxy) first"},
		"no proxy (older Docker)": {proxyNetOK, "Error: No such object: dozzle-socket-proxy\n", nil, gone,
			"Its Docker proxy running", "there's no dozzle-socket-proxy container: deploy the stack's step 3.2a (Dozzle's Docker proxy) first"},
		"another thing not found": {"Error response from daemon: plugin \"bridge\" not found\n", proxyOK, gone, nil,
			"Proxy network there", "couldn't ask Docker about mediastack_dozzleproxy: Error response from daemon: plugin"},
		"another network missing": {"Error: No such network: mediastack_dozzleproxy2\n", proxyOK, gone, nil,
			"Proxy network there", "couldn't ask Docker about mediastack_dozzleproxy"},
		"another container missing": {proxyNetOK, "Error: No such container: dozzle-socket-proxy-old\n", nil, gone,
			"Its Docker proxy running", "couldn't ask Docker about dozzle-socket-proxy"},
		"the proxy stopped": {"mediastack_dozzleproxy|true|10.42.44.0/29,10.42.44.4/30 |\n", "mediastack|dozzle-socket-proxy|false|mediastack_dozzleproxy=10.42.44.2 \n", nil, nil,
			"Its Docker proxy running", "dozzle-socket-proxy isn't running: start it in the stack's folder (docker compose up -d dozzle-socket-proxy), or deploy the stack's step 3.2a (Dozzle's Docker proxy) first"},
		"a container of another project by its name": {proxyNetOK, "lookalike|dozzle-socket-proxy|true|mediastack_dozzleproxy=10.42.44.2 \n", nil, nil,
			"Its Docker proxy running", "the dozzle-socket-proxy container isn't the stack's (compose project mediastack, service dozzle-socket-proxy): deploy the stack's step 3.2a (Dozzle's Docker proxy) first"},
		"another of the stack's services by its name": {proxyNetOK, "mediastack|socket-proxy|true|mediastack_dozzleproxy=10.42.44.2 \n", nil, nil,
			"Its Docker proxy running", "isn't the stack's"},
		"a container not compose's": {proxyNetOK, "||true|mediastack_dozzleproxy=10.42.44.2 \n", nil, nil,
			"Its Docker proxy running", "isn't the stack's"},
		"the network not internal": {"mediastack_dozzleproxy|false|10.42.44.0/29,10.42.44.4/30 |dozzle-socket-proxy \n", proxyOK, nil, nil,
			"Proxy network there", "mediastack_dozzleproxy isn't as the stack makes it (internal, 10.42.44.0/29 alone, Docker's own addresses from a range that leaves out 10.42.44.2 and 10.42.44.3): deploy the stack's step 3.2a (Dozzle's Docker proxy) first"},
		"another subnet": {"mediastack_dozzleproxy|true|10.42.45.0/29,10.42.45.4/30 |dozzle-socket-proxy \n", proxyOK, nil, nil,
			"Proxy network there", "isn't as the stack makes it"},
		"no ip_range": {"mediastack_dozzleproxy|true|10.42.44.0/29, |dozzle-socket-proxy \n", proxyOK, nil, nil,
			"Proxy network there", "isn't as the stack makes it"},
		"an ip_range holding Dozzle's address": {"mediastack_dozzleproxy|true|10.42.44.0/29,10.42.44.0/30 |dozzle-socket-proxy \n", proxyOK, nil, nil,
			"Proxy network there", "isn't as the stack makes it"},
		"an ip_range holding the proxy's address": {"mediastack_dozzleproxy|true|10.42.44.0/29,10.42.44.2/31 |dozzle-socket-proxy \n", proxyOK, nil, nil,
			"Proxy network there", "isn't as the stack makes it"},
		"an ip_range outside the subnet": {"mediastack_dozzleproxy|true|10.42.44.0/29,10.42.45.4/30 |dozzle-socket-proxy \n", proxyOK, nil, nil,
			"Proxy network there", "isn't as the stack makes it"},
		"two subnets": {"mediastack_dozzleproxy|true|10.42.44.0/29,10.42.44.4/30 10.42.46.0/29,10.42.46.4/30 |dozzle-socket-proxy \n", proxyOK, nil, nil,
			"Proxy network there", "isn't as the stack makes it"},
		"something else on the network": {"mediastack_dozzleproxy|true|10.42.44.0/29,10.42.44.4/30 |dozzle-socket-proxy someapp \n", proxyOK, nil, nil,
			"Proxy network there", "mediastack_dozzleproxy has someapp on it: only dozzle-socket-proxy belongs there, since it answers by address"},
		"the proxy on another network too": {proxyNetOK, "mediastack|dozzle-socket-proxy|true|mediastack_default=172.18.0.9 mediastack_dozzleproxy=10.42.44.2 \n", nil, nil,
			"Its Docker proxy running", "dozzle-socket-proxy isn't as the stack makes it (on mediastack_dozzleproxy alone, at 10.42.44.2)"},
		"the proxy at another address": {proxyNetOK, "mediastack|dozzle-socket-proxy|true|mediastack_dozzleproxy=10.42.44.4 \n", nil, nil,
			"Its Docker proxy running", "isn't as the stack makes it"},
		"Docker not answering": {"Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?\n", proxyOK, gone, nil,
			"Proxy network there", "couldn't ask Docker about mediastack_dozzleproxy: Cannot connect to the Docker daemon"},
	} {
		t.Run(name, func(t *testing.T) {
			w, pr := dozzleWorld(t)
			pr.net, pr.proxy, pr.netErr, pr.proxyErr = c.net, c.proxy, c.netErr, c.proxyErr
			r, err := w.e.Review(context.Background(), "dozzle", dozzleDefaults(t))
			if err != nil {
				t.Fatal(err)
			}
			got, ok := checkNamed(r, c.check)
			if r.OK || !ok || got.OK || !strings.Contains(got.Detail, c.says) {
				t.Fatalf("ok=%v %q: %+v", r.OK, c.check, r.Checks)
			}
			if _, err := w.e.Install(context.Background(), "dozzle", dozzleDefaults(t), r.Hash, Root, nil); err == nil || !strings.Contains(err.Error(), "checks don't pass") {
				t.Fatalf("install: %v", err)
			}
			if w.exists(w.path("apps/dozzle")) || w.run.upCount != 0 {
				t.Fatal("the install changed something")
			}
		})
	}
}

// With its proxy there, Dozzle installs as any app does (no tile key: its
// tile is a link) and an undo takes it out, keeping its settings folder.
func TestDozzleInstallsAndUndoes(t *testing.T) {
	w, _ := dozzleWorld(t)
	s := dozzleDefaults(t)
	r, err := w.e.Review(context.Background(), "dozzle", s)
	if err != nil || !r.OK {
		t.Fatalf("%v %+v", err, r.Checks)
	}
	op, err := w.e.InstallWithPassword(context.Background(), "dozzle", s, r.Hash, fakeDozzlePassword, Root, nil)
	if err != nil {
		t.Fatalf("install: %v (%+v)", err, op)
	}
	a, _ := catalog.Get("dozzle")
	b, _ := os.ReadFile(w.path("apps/dozzle/compose.yaml"))
	st, _ := w.e.stack()
	if string(b) != render.Compose(a, s, st, false) {
		t.Fatalf("compose.yaml:\n%s", b)
	}
	if len(op.Warnings) != 0 || w.run.upCount != 1 {
		t.Fatalf("warnings %v, %d starts", op.Warnings, w.run.upCount)
	}
	if w.run.saw("docker exec dozzle") {
		t.Fatal("a users-file login is the engine's own file: nothing to check in the container")
	}
	if env, _ := os.ReadFile(w.path("apps/dozzle/.env")); strings.Contains(string(env), render.TileKeyVar) {
		t.Fatal("a tile key for an app with no widget")
	}
	if _, err := w.e.Remove(context.Background(), "dozzle", Root, nil); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if w.exists(w.path("apps/dozzle/compose.yaml")) || w.exists(w.path("caddy-apps/dozzle.caddy")) || !w.exists(w.appdata+"/dozzle") || !w.exists(w.appdata+"/dozzle/users.yml") {
		t.Fatalf("after the undo (its settings folder and login kept): %v", w.tree())
	}
}

// A fake password for Dozzle's login, obviously not a real one, with
// characters YAML or a shell would treat specially.
const fakeDozzlePassword = `fake: dozzle #pass "word" $HOME`

// dozzleLogin reads Dozzle's login file and its folder's and file's modes.
func dozzleLogin(t *testing.T, w *world) (body string, dirMode, fileMode os.FileMode) {
	t.Helper()
	dir := filepath.Join(w.appdata, "dozzle")
	di, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(filepath.Join(dir, "users.yml"))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "users.yml"))
	return string(b), di.Mode(), fi.Mode()
}

// loginHash is the bcrypt hash in a login file Dozzle's form.
func loginHash(t *testing.T, body string) string {
	t.Helper()
	for _, l := range strings.Split(body, "\n") {
		if h, ok := strings.CutPrefix(l, "    password: "); ok {
			return h
		}
	}
	t.Fatalf("no password line in\n%s", body)
	return ""
}

// Dozzle's first install asks for its login's password (H1, Ronnie Nov 29),
// shows its file as typed at install and not shown, and writes it before
// Dozzle's first start: the folder root's 0700, the file root's 0600, the
// password as its bcrypt hash only. Neither the password nor the hash is
// in a log line, the journal, the review or the compose file.
func TestDozzlesFirstInstallWritesItsLogin(t *testing.T) {
	w, _ := dozzleWorld(t)
	s := dozzleDefaults(t)
	r, err := w.e.Review(context.Background(), "dozzle", s)
	if err != nil || !r.OK {
		t.Fatalf("%v %+v", err, r.Checks)
	}
	file := filepath.Join(w.appdata, "dozzle", "users.yml")
	if fa := r.FirstAdmin; fa == nil || *fa != (FirstAdmin{Ask: true, User: "admin", File: file, Max: 72}) {
		t.Fatalf("first admin: %+v", r.FirstAdmin)
	}
	var shown *FileChange
	for i, f := range r.Files {
		if f.Path == file {
			shown = &r.Files[i]
		}
		if strings.Contains(f.Path, "secrets") {
			t.Errorf("a secrets file for a users-file login: %+v", f)
		}
	}
	if shown == nil || shown.Action != "new" || len(shown.Lines) != 0 || !strings.Contains(shown.Note, "typed at install, not shown") {
		t.Fatalf("the login file in the review: %+v", shown)
	}
	if _, ok := checkNamed(r, "Settings folder root's alone"); ok {
		t.Error("a folder check with no folder yet")
	}
	// Refused without the password, or with one it can't take: nothing
	// changes, and its words never quote it.
	for pw, says := range map[string]string{
		"":                      "needs the first admin's password",
		"too-short":             "at least 12 characters",
		strings.Repeat("x", 73): "at most 72 bytes",
	} {
		if _, err := w.e.InstallWithPassword(context.Background(), "dozzle", s, r.Hash, pw, Root, nil); err == nil || !strings.Contains(err.Error(), says) || (pw != "" && strings.Contains(err.Error(), pw)) {
			t.Fatalf("%q: %v", pw, err)
		}
		if w.exists(filepath.Join(w.appdata, "dozzle")) || w.run.upCount != 0 {
			t.Fatalf("a refused install changed something: %v", w.tree())
		}
	}
	upsBefore := 0
	w.run.onUp = func() {
		upsBefore++
		if !w.exists(file) {
			t.Error("Dozzle started before its login file was written")
		}
	}
	op, err := w.e.InstallWithPassword(context.Background(), "dozzle", s, r.Hash, fakeDozzlePassword, Root, nil)
	if err != nil || op.State != "done" || op.Admin != "typed" || upsBefore != 1 {
		t.Fatalf("install: %v %+v (%d starts)", err, op, upsBefore)
	}
	body, dm, fm := dozzleLogin(t, w)
	if dm.Perm() != 0o700 || fm.Perm() != 0o600 || !fm.IsRegular() {
		t.Errorf("folder %v, file %v: want root's 0700 and 0600", dm, fm)
	}
	hash := loginHash(t, body)
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(fakeDozzlePassword)) != nil || !strings.HasPrefix(hash, "$2a$11$") {
		t.Errorf("the hash doesn't take the password typed, or isn't cost 11: %q", hash[:7])
	}
	if strings.Contains(body, fakeDozzlePassword) || strings.Contains(body, "fake: dozzle") {
		t.Error("the login file holds the password itself")
	}
	saw := false
	for _, st := range op.Steps {
		saw = saw || st.Name == "Wrote "+file+": Dozzle's login, admin, the password's bcrypt hash (not shown)"
	}
	if !saw {
		t.Errorf("no step for the login file: %+v", op.Steps)
	}
	if b, _ := os.ReadFile(w.path("apps/dozzle/compose.yaml")); strings.Contains(string(b), "users.yml") || strings.Contains(string(b), "FILE__") || strings.Contains(string(b), fakeDozzlePassword) {
		t.Errorf("compose.yaml:\n%s", b)
	}
	if w.exists(w.path("apps/dozzle/secrets")) {
		t.Errorf("a secrets folder for a users-file login: %v", w.tree())
	}
	w.secretsLeft(r, fakeDozzlePassword, "fake: dozzle", hash, hash[7:29])
}

// Installed again over its kept settings folder, Dozzle keeps its login as
// it is and asks no password; one sent anyway is refused.
func TestDozzlesReinstallKeepsItsLogin(t *testing.T) {
	w, _ := dozzleWorld(t)
	s := dozzleDefaults(t)
	r, _ := w.e.Review(context.Background(), "dozzle", s)
	if _, err := w.e.InstallWithPassword(context.Background(), "dozzle", s, r.Hash, fakeDozzlePassword, Root, nil); err != nil {
		t.Fatal(err)
	}
	before, _, _ := dozzleLogin(t, w)
	if _, err := w.e.Remove(context.Background(), "dozzle", Root, nil); err != nil {
		t.Fatal(err)
	}
	r, err := w.e.Review(context.Background(), "dozzle", s)
	if err != nil || !r.OK || !r.AppDataKept {
		t.Fatalf("%v %+v", err, r.Checks)
	}
	if fa := r.FirstAdmin; fa == nil || fa.Ask || fa.File == "" {
		t.Fatalf("first admin: %+v", r.FirstAdmin)
	}
	if c, ok := checkNamed(r, "Settings folder root's alone (its login file is there)"); !ok || !c.OK {
		t.Errorf("the kept folder's check: %+v", r.Checks)
	}
	for _, f := range r.Files {
		if strings.HasSuffix(f.Path, "/users.yml") && (f.Action != "keep" || !strings.Contains(f.Note, "no password is asked")) {
			t.Errorf("the kept login file in the review: %+v", f)
		}
	}
	if _, err := w.e.InstallWithPassword(context.Background(), "dozzle", s, r.Hash, fakeDozzlePassword, Root, nil); err == nil || !strings.Contains(err.Error(), "takes no password") {
		t.Fatalf("a password for a kept login: %v", err)
	}
	op, err := w.e.InstallWithPassword(context.Background(), "dozzle", s, r.Hash, "", Root, nil)
	if err != nil || op.State != "done" || op.Admin != "kept" {
		t.Fatalf("reinstall: %v %+v", err, op)
	}
	if after, _, _ := dozzleLogin(t, w); after != before {
		t.Error("the reinstall changed the login file")
	}
}

// A first install that fails after the login was written takes the file
// out again (the next install asks again), keeping the settings folder.
func TestDozzlesFailedInstallTakesItsLoginBack(t *testing.T) {
	w, _ := dozzleWorld(t)
	w.probe.addrErr = errors.New("no certificate yet")
	s := dozzleDefaults(t)
	r, _ := w.e.Review(context.Background(), "dozzle", s)
	op, err := w.e.InstallWithPassword(context.Background(), "dozzle", s, r.Hash, fakeDozzlePassword, Root, nil)
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("install: %v %+v", err, op)
	}
	if w.exists(filepath.Join(w.appdata, "dozzle", "users.yml")) || !w.exists(filepath.Join(w.appdata, "dozzle")) {
		t.Fatalf("after the put-back: %v", w.tree())
	}
	w.probe.addrErr = nil
	if r, _ := w.e.Review(context.Background(), "dozzle", s); r.FirstAdmin == nil || !r.FirstAdmin.Ask {
		t.Fatalf("the next review must ask again: %+v", r.FirstAdmin)
	}
	w.secretsLeft(nil, fakeDozzlePassword, "fake: dozzle")
}

// A login file that turns up after the review (another program, a hand)
// isn't overwritten, and the failed install's put-back leaves it alone: it
// isn't the op's to remove.
func TestDozzlesPutBackLeavesALoginItDidntWrite(t *testing.T) {
	w, _ := dozzleWorld(t)
	s := dozzleDefaults(t)
	r, _ := w.e.Review(context.Background(), "dozzle", s)
	if r.FirstAdmin == nil || !r.FirstAdmin.Ask {
		t.Fatalf("the review must ask for a password: %+v", r.FirstAdmin)
	}
	file := filepath.Join(w.appdata, "dozzle", "users.yml")
	w.e.crash = func(step string) bool {
		if strings.HasPrefix(step, "Made ") && strings.HasSuffix(step, "/dozzle") {
			if err := os.WriteFile(file, []byte("theirs\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return false
	}
	op, err := w.e.InstallWithPassword(context.Background(), "dozzle", s, r.Hash, fakeDozzlePassword, Root, nil)
	w.e.crash = nil
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("install: %v %+v", err, op)
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "theirs\n" {
		t.Fatalf("the file it didn't write: %q %v", b, err)
	}
	for _, u := range op.Undo {
		if u.Kind == "remove_login" {
			t.Fatalf("the op kept an undo for a file it didn't write: %+v", op.Undo)
		}
	}
	w.secretsLeft(nil, fakeDozzlePassword, "fake: dozzle")
}

// A kept settings folder or login file that isn't root's alone fails the
// review (its login could have been swapped), and so does a link.
func TestDozzlesReviewWantsItsLoginRootsAlone(t *testing.T) {
	for name, make := range map[string]func(t *testing.T, dir string){
		"a folder others may write in": func(t *testing.T, dir string) {
			os.Mkdir(dir, 0o777)
			os.Chmod(dir, 0o777)
		},
		"a folder of another user's": func(t *testing.T, dir string) {
			if os.Geteuid() != 0 {
				t.Skip("needs root, to give the folder away")
			}
			os.Mkdir(dir, 0o700)
			os.Chown(dir, 65534, 65534)
		},
		"a login file others may read": func(t *testing.T, dir string) {
			os.Mkdir(dir, 0o700)
			os.WriteFile(filepath.Join(dir, "users.yml"), []byte("users:\n"), 0o644)
		},
		"a login file that's a link": func(t *testing.T, dir string) {
			os.Mkdir(dir, 0o700)
			os.WriteFile(filepath.Join(dir, "elsewhere.yml"), []byte("users:\n"), 0o600)
			os.Symlink(filepath.Join(dir, "elsewhere.yml"), filepath.Join(dir, "users.yml"))
		},
		"a folder that's a link": func(t *testing.T, dir string) {
			real := dir + ".real"
			os.Mkdir(real, 0o700)
			os.Symlink(real, dir)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w, _ := dozzleWorld(t)
			make(t, filepath.Join(w.appdata, "dozzle"))
			r, err := w.e.Review(context.Background(), "dozzle", dozzleDefaults(t))
			if err != nil {
				t.Fatal(err)
			}
			c, ok := checkNamed(r, "Settings folder root's alone")
			if r.OK || !ok || c.OK {
				t.Fatalf("ok=%v %+v", r.OK, r.Checks)
			}
		})
	}
}

// The login file is made through its folder, opened without following a
// link: a folder swapped for a link after the review is refused, and the
// file's undo goes through the folder the same way.
func TestDozzlesLoginIsntWrittenThroughALink(t *testing.T) {
	w, _ := dozzleWorld(t)
	a, _ := catalog.Get("dozzle")
	st, _ := w.e.stack()
	dir := filepath.Join(w.appdata, "dozzle")
	other := t.TempDir()
	if err := os.Symlink(other, dir); err != nil {
		t.Fatal(err)
	}
	op := &Op{ID: "x"}
	if err := w.e.writeLogin(op, a, st, fakeDozzlePassword); err == nil {
		t.Fatal("written through a link")
	}
	if entries, _ := os.ReadDir(other); len(entries) != 0 {
		t.Fatalf("something was written where the link points: %v", entries)
	}
	if err := os.WriteFile(filepath.Join(other, "users.yml"), []byte("theirs\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := removeLogin(filepath.Join(dir, "users.yml")); err == nil {
		t.Error("removed through a link")
	}
	if !w.exists(filepath.Join(other, "users.yml")) {
		t.Error("the file the link points at went")
	}
	// Nor into a folder others may write in (one could be swapped in after
	// the review), and nothing is left there.
	os.Remove(dir)
	os.Mkdir(dir, 0o777)
	os.Chmod(dir, 0o777)
	if err := w.e.writeLogin(op, a, st, fakeDozzlePassword); err == nil || !strings.Contains(err.Error(), "isn't root's alone") {
		t.Fatalf("written into a folder others may write in: %v", err)
	}
	if w.exists(filepath.Join(dir, "users.yml")) {
		t.Error("a login file was left there")
	}
}
