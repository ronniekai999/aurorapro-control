package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// ---- harness ------------------------------------------------------------------

const fakeKey = "0123456789abcdef0123456789abcdef" // obviously fake

// fakeRunner plays Docker and Caddy. fail makes the first command containing
// a substring fail (once, or always).
type fakeRunner struct {
	mu        sync.Mutex
	calls     []string
	names     string // docker ps -a output
	caddyUp   bool
	fail      map[string]error
	failOnce  map[string]bool
	onUp      func()                 // runs on every "up -d"
	onRun     func(cmd string) error // when it returns an error, the command fails
	proxyNets string                 // the networks socket-proxy is set to join; "" means there's none
	projects  string                 // docker ps -a's compose project labels, one a line (none without -a)
	networks  string                 // docker network ls's names
	bindings  string                 // docker inspect's HostConfig.PortBindings, one container a line
	ids       string                 // docker ps -aq's container ids ("" in newWorld: two fake ids)
	image     string                 // docker image inspect's digests and labels (a draft's install)
	// state answers docker inspect's restart count, status and exit code for
	// an app's container, the nth time it's asked (nil: no answer, so a
	// health wait goes on as if it couldn't tell).
	state      func(n int) (string, error)
	stateCalls int
	// pulling, when set, makes the image's pull wait for its context (or
	// 10 s) as a real one would, after closing pulling: a stop's cut shows.
	pulling chan struct{}
	// hang, when set, makes a command containing it wait for its context
	// (or 10 s) as one that never ends would, recording how its context
	// ended (hungErr): whether the engine bounds it shows.
	hang      string
	hungErr   error
	upCount   int
	reloads   int
	downCount int
}

func (f *fakeRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	cmd := name + " " + strings.Join(args, " ")
	if f.pulling != nil && strings.HasSuffix(cmd, " pull --quiet") {
		close(f.pulling)
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(10 * time.Second):
			return "", errors.New("the pull wasn't cut short")
		}
	}
	if f.hang != "" && strings.Contains(cmd, f.hang) {
		f.mu.Lock()
		f.calls = append(f.calls, cmd)
		f.mu.Unlock()
		select {
		case <-ctx.Done():
			f.mu.Lock()
			f.hungErr = ctx.Err()
			f.mu.Unlock()
			return "", ctx.Err()
		case <-time.After(10 * time.Second):
			return "", errors.New("it wasn't cut short")
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, cmd)
	if strings.Contains(cmd, "caddy reload") {
		f.reloads++ // every attempt, failed ones too
	}
	if f.onRun != nil {
		if err := f.onRun(cmd); err != nil {
			return "something broke\n" + err.Error(), err
		}
	}
	for sub, err := range f.fail {
		if strings.Contains(cmd, sub) {
			if f.failOnce[sub] {
				delete(f.fail, sub)
			}
			return "something broke\n" + err.Error(), err
		}
	}
	switch {
	case strings.HasPrefix(cmd, "docker inspect --type container --format {{.RestartCount}} "):
		f.stateCalls++
		if f.state == nil {
			return "", nil
		}
		return f.state(f.stateCalls)
	case strings.Contains(cmd, "com.docker.compose.project"):
		if strings.HasPrefix(cmd, "docker ps -a ") {
			return f.projects, nil // stopped containers are only listed with -a
		}
		return "", nil
	case strings.HasPrefix(cmd, "docker network ls"):
		return f.networks, nil
	case strings.HasPrefix(cmd, "docker ps -aq"):
		if f.ids == "" {
			return "0123456789ab\nabcdef012345\n", nil
		}
		return f.ids, nil
	case strings.Contains(cmd, "HostConfig.PortBindings"):
		return f.bindings, nil
	case strings.HasPrefix(cmd, "docker image inspect"):
		return f.image, nil
	case strings.HasPrefix(cmd, "docker ps -a"):
		return f.names, nil
	case strings.HasPrefix(cmd, "docker ps --filter name=^caddy$"):
		if f.caddyUp {
			return "caddy\n", nil
		}
		return "", nil
	case strings.HasPrefix(cmd, "docker network inspect"):
		return "mediastack_default\n", nil
	case strings.HasPrefix(cmd, "docker inspect --type container") && strings.HasSuffix(cmd, " socket-proxy"):
		if f.proxyNets == "" {
			return "Error: No such container: socket-proxy\n", errors.New("exit 1")
		}
		return f.proxyNets + "\n", nil
	case strings.HasSuffix(cmd, " up -d"):
		f.upCount++
		if f.onUp != nil {
			f.onUp()
		}
	case strings.HasSuffix(cmd, " down"):
		f.downCount++
	}
	return "", nil
}

func (f *fakeRunner) saw(sub string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if strings.Contains(c, sub) {
			return true
		}
	}
	return false
}

type fakeProbe struct {
	healthErr, addrErr error
	healthCalls        int
	frontCalls         int // FrontPage's (each also counted in healthCalls)
	addrHosts          []string
	onHealth           func(n int) error // when set, answers the nth health check
	onAddress          func()            // when set, runs on every address check
	keyCalls           int
	keyOK              string                        // the key the app takes ("": fakeTileKey)
	onKey              func(n int, key string) error // when set, answers the nth key check
}

// fakeTileKey is a typed tile key, obviously fake.
const fakeTileKey = "7|fakefakefakefakefakefakefakefakefake0001"

func (p *fakeProbe) Key(_ context.Context, _ int, _, key string) error {
	p.keyCalls++
	if p.onKey != nil {
		return p.onKey(p.keyCalls, key)
	}
	want := p.keyOK
	if want == "" {
		want = fakeTileKey
	}
	if key != want {
		return &KeyRefused{Status: 401}
	}
	return nil
}

func (p *fakeProbe) Health(context.Context, int, string) error {
	p.healthCalls++
	if p.onHealth != nil {
		return p.onHealth(p.healthCalls)
	}
	return p.healthErr
}

// FrontPage answers as Health does, and counts its calls apart.
func (p *fakeProbe) FrontPage(ctx context.Context, port int) error {
	p.frontCalls++
	return p.Health(ctx, port, "/")
}
func (p *fakeProbe) Address(_ context.Context, host, _ string, _ bool) error {
	p.addrHosts = append(p.addrHosts, host)
	if p.onAddress != nil {
		p.onAddress()
	}
	return p.addrErr
}

type world struct {
	t       *testing.T
	root    string
	stack   string
	appdata string
	e       *Engine
	run     *fakeRunner
	probe   *fakeProbe
	chowns  []string
	logs    []string
	// composesUp is Speedtest Tracker's compose file at each "up -d".
	composesUp []string
}

const caddyfile = `{$DOMAIN} {
	handle {
		import /etc/caddy/apps/root.conf
	}
}

{$EMBY_HOST} {
	reverse_proxy 127.0.0.1:8096
}

import /etc/caddy/apps/*.caddy
`

func newWorld(t *testing.T) *world {
	t.Helper()
	root := t.TempDir()
	w := &world{t: t, root: root, stack: filepath.Join(root, "opt/mediastack"), appdata: filepath.Join(root, "srv/appdata")}
	must(t, os.MkdirAll(filepath.Join(w.stack, "caddy-apps"), 0o755))
	must(t, os.MkdirAll(w.appdata, 0o755))
	must(t, os.MkdirAll(filepath.Join(root, "proc/net"), 0o755))
	env := fmt.Sprintf("COMPOSE_PROFILES=proxy\nPUID=999\nPGID=986\nSTACK_TZ=America/Indiana/Indianapolis\nAPPDATA=%s\nDATA_ROOT=/data\nDOMAIN=example.org\nEMBY_HOST=emby.example.org\nDASH_HOST=dash.example.org\nSONARR_API_KEY=not-read-by-the-store\n", w.appdata)
	must(t, os.WriteFile(filepath.Join(w.stack, ".env"), []byte(env), 0o640))
	must(t, os.WriteFile(filepath.Join(w.stack, "Caddyfile"), []byte(caddyfile), 0o644))
	must(t, os.WriteFile(filepath.Join(w.stack, "caddy-apps/seerr.caddy"), []byte("requests.{$DOMAIN} {\n\treverse_proxy 127.0.0.1:5055\n}\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(w.stack, "caddy-apps/root.conf"), []byte("reverse_proxy 127.0.0.1:8484\n"), 0o644))
	header := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
	must(t, os.WriteFile(filepath.Join(root, "proc/net/tcp"), []byte(header+"   0: 0100007F:0BB8 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 1 1 0000000000000000 100 0 0 10 0\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(root, "proc/net/tcp6"), []byte(header), 0o644))

	w.run = &fakeRunner{caddyUp: true, names: "sonarr\nradarr\ncaddy\n", fail: map[string]error{}, failOnce: map[string]bool{}}
	w.probe = &fakeProbe{}
	// Bazarr writes its settings (with its key) once it starts; Speedtest
	// Tracker makes its database (with its first admin).
	w.run.onUp = func() {
		dir := filepath.Join(w.appdata, "bazarr/config")
		_ = os.MkdirAll(dir, 0o755)
		_ = os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("analytics:\n  enabled: false\nauth:\n  apikey: "+fakeKey+"\n  type: null\ngeneral:\n  port: 6767\n"), 0o644)
		if b, err := os.ReadFile(w.path("apps/speedtest-tracker/compose.yaml")); err == nil {
			w.composesUp = append(w.composesUp, string(b))
		}
		if st := filepath.Join(w.appdata, "speedtest-tracker"); w.exists(st) {
			_ = os.WriteFile(filepath.Join(st, "database.sqlite"), []byte("SQLite format 3\x00 (a stand-in)"), 0o644)
		}
	}
	e := New(w.stack, filepath.Join(root, "var/lib/aurora-store"), w.run, w.probe)
	e.ProcNet = filepath.Join(root, "proc/net")
	e.Chown = func(p string, uid, gid int) error {
		w.chowns = append(w.chowns, fmt.Sprintf("%s %d:%d", p, uid, gid))
		return nil
	}
	e.Log = func(op, line string) { w.logs = append(w.logs, line) }
	e.HealthTimeout, e.AddressTimeout, e.KeyTimeout, e.Poll = 50*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond, 5*time.Millisecond
	e.Now = func() time.Time { return time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC) }
	w.e = e
	return w
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (w *world) path(rel string) string { return filepath.Join(w.stack, rel) }

// secretsSnapshot is Speedtest Tracker's secrets folder and .env, as they are.
func (w *world) secretsSnapshot() string {
	var b strings.Builder
	for _, f := range []string{".env", "secrets/app_key", "secrets/admin_password"} {
		c, err := os.ReadFile(w.path("apps/speedtest-tracker/" + f))
		fmt.Fprintf(&b, "%s %v %q\n", f, err == nil, c)
	}
	return b.String()
}

func (w *world) exists(p string) bool { _, err := os.Lstat(p); return err == nil }

// tree lists every file under the stack and appdata folders (not the state).
func (w *world) tree() []string {
	var out []string
	for _, base := range []string{w.stack, w.appdata} {
		_ = filepath.Walk(base, func(p string, fi os.FileInfo, err error) error {
			if err == nil {
				rel, _ := filepath.Rel(w.root, p)
				if fi.IsDir() {
					rel += "/"
				}
				out = append(out, rel)
			}
			return nil
		})
	}
	sort.Strings(out)
	return out
}

func defaults() catalog.Settings { a, _ := catalog.Get("bazarr"); return a.Defaults() }

func (w *world) review() Review {
	w.t.Helper()
	r, err := w.e.Review(context.Background(), "bazarr", defaults())
	must(w.t, err)
	return r
}

func (w *world) install() (Op, error) {
	w.t.Helper()
	r := w.review()
	if !r.OK {
		w.t.Fatalf("review checks: %+v", r.Checks)
	}
	return w.e.Install(context.Background(), "bazarr", defaults(), r.Hash, Root, nil)
}

// ---- review -------------------------------------------------------------------

func TestReviewChangesNothingAndPasses(t *testing.T) {
	w := newWorld(t)
	before := w.tree()
	r := w.review()
	if !r.OK {
		t.Fatalf("checks: %+v", r.Checks)
	}
	if got := w.tree(); strings.Join(got, "\n") != strings.Join(before, "\n") {
		t.Fatalf("the review changed files:\nbefore %v\nafter  %v", before, got)
	}
	if r.Address != "https://bazarr.example.org" || r.AppDataKept {
		t.Fatalf("review: %+v", r)
	}
	var paths []string
	for _, f := range r.Files {
		paths = append(paths, f.Path+":"+f.Action)
	}
	if strings.Join(paths, " ") != "apps/bazarr/compose.yaml:new caddy-apps/bazarr.caddy:new apps/bazarr/.env:new apps/bazarr/store.json:new" {
		t.Fatalf("files: %v", paths)
	}
	if !strings.Contains(strings.Join(r.Files[0].Lines, "\n"), "homepage.widget.key") || !strings.Contains(r.Files[2].Note, "STORE_TILE_KEY") {
		t.Fatalf("the review doesn't show the compose file as it ends up, or what goes into .env: %+v", r.Files)
	}
	if !w.run.saw("caddy validate --config /etc/caddy/apps/.aurora-store-check/Caddyfile") || !w.run.saw(" config -q") {
		t.Fatalf("the review didn't validate both files: %v", w.run.calls)
	}
	if r2 := w.review(); r2.Hash != r.Hash {
		t.Fatal("the same review gave another hash")
	}
	s := defaults()
	s.Kuma = false
	r3, err := w.e.Review(context.Background(), "bazarr", s)
	must(t, err)
	if r3.Hash == r.Hash {
		t.Fatal("other settings gave the same hash")
	}
}

func TestReviewValidatesTheWholeCaddyConfigWithTheNewRoute(t *testing.T) {
	w := newWorld(t)
	var copied []string
	w.run.onUp = nil
	orig := w.run
	check := &checkingRunner{fakeRunner: orig, inspect: func() {
		dir := w.path("caddy-apps/.aurora-store-check")
		// Root's alone while it's there: the folder 0700, every copy 0600.
		if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("the check folder's mode: %v %v", fi.Mode(), err)
		}
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			copied = append(copied, e.Name())
			if fi, err := e.Info(); err != nil || fi.Mode().Perm() != 0o600 {
				t.Errorf("%s's mode: %v %v", e.Name(), fi.Mode(), err)
			}
		}
		b, _ := os.ReadFile(filepath.Join(dir, "Caddyfile"))
		if !strings.Contains(string(b), "import /etc/caddy/apps/.aurora-store-check/*.caddy") || strings.Contains(string(b), "import /etc/caddy/apps/*.caddy") {
			t.Errorf("the check's Caddyfile imports the wrong folder:\n%s", b)
		}
	}}
	w.e.Run = check
	w.review()
	sort.Strings(copied)
	if strings.Join(copied, " ") != "Caddyfile bazarr.caddy seerr.caddy" {
		t.Fatalf("check folder held %v", copied)
	}
	if w.exists(w.path("caddy-apps/.aurora-store-check")) {
		t.Fatal("the check folder was left behind")
	}
}

type checkingRunner struct {
	*fakeRunner
	inspect func()
}

func (c *checkingRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	if strings.Contains(strings.Join(args, " "), "caddy validate") {
		c.inspect()
	}
	return c.fakeRunner.Run(ctx, name, args...)
}

func failing(r Review) []string {
	var out []string
	for _, c := range r.Checks {
		if !c.OK {
			out = append(out, c.Name)
		}
	}
	return out
}

func TestReviewChecksFail(t *testing.T) {
	cases := map[string]struct {
		setup func(w *world)
		want  string
	}{
		"a container has the name": {func(w *world) { w.run.names = "bazarr\n" }, "Not installed yet"},
		"its compose file exists": {func(w *world) {
			must(w.t, os.MkdirAll(w.path("apps/bazarr"), 0o755))
			must(w.t, os.WriteFile(w.path("apps/bazarr/compose.yaml"), nil, 0o644))
		}, "Not installed yet"},
		"its route exists": {func(w *world) {
			must(w.t, os.WriteFile(w.path("caddy-apps/bazarr.caddy"), []byte("bazarr.{$DOMAIN} {\n}\n"), 0o644))
		}, "Not installed yet"},
		"another caddy file serves the name": {func(w *world) {
			must(w.t, os.WriteFile(w.path("caddy-apps/subs.caddy"), []byte("# old\nbazarr.{$DOMAIN}, subs.example.org {\n}\n"), 0o644))
		}, "Address free"},
		"the Caddyfile serves the literal name": {func(w *world) {
			must(w.t, os.WriteFile(w.path("Caddyfile"), []byte(caddyfile+"\nbazarr.example.org {\n\trespond hi\n}\n"), 0o644))
		}, "Address free"},
		"the port is in use": {func(w *world) {
			b, _ := os.ReadFile(filepath.Join(w.root, "proc/net/tcp6"))
			b = append(b, []byte("   1: 00000000000000000000000001000000:1A6F 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 2 1\n")...)
			must(w.t, os.WriteFile(filepath.Join(w.root, "proc/net/tcp6"), b, 0o644))
		}, "Port 127.0.0.1:6767 free"},
		"caddy is down":            {func(w *world) { w.run.caddyUp = false }, "Caddy running"},
		"caddy refuses the config": {func(w *world) { w.run.fail["caddy validate"] = errors.New("exit status 1") }, "Caddy config valid"},
		"compose refuses the file": {func(w *world) { w.run.fail[" config -q"] = errors.New("exit status 15") }, "Compose file valid"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			c.setup(w)
			r := w.review()
			if r.OK || len(failing(r)) != 1 || !strings.HasPrefix(failing(r)[0], c.want) {
				t.Fatalf("failing checks %v, want just %q", failing(r), c.want)
			}
			if _, err := w.e.Install(context.Background(), "bazarr", defaults(), r.Hash, Root, nil); err == nil || !strings.Contains(err.Error(), "checks don't pass") {
				t.Fatalf("install of a failing review: %v", err)
			}
		})
	}
}

func TestReviewRefusesBadSettings(t *testing.T) {
	w := newWorld(t)
	for _, s := range []catalog.Settings{
		{Subdomain: "auth", Group: "Download"},
		{Subdomain: "Bad_Name", Group: "Download"},
		{Subdomain: "-x", Group: "Download"},
		{Subdomain: "ok", Group: "Not a group"},
		{Subdomain: "a.b", Group: "Download"},
	} {
		if _, err := w.e.Review(context.Background(), "bazarr", s); err == nil {
			t.Errorf("settings %+v passed", s)
		}
	}
	if _, err := w.e.Review(context.Background(), "../etc", defaults()); err == nil {
		t.Error("an app outside the catalog passed")
	}
}

// ---- install ------------------------------------------------------------------

func TestInstallEndToEnd(t *testing.T) {
	w := newWorld(t)
	op, err := w.install()
	if err != nil {
		t.Fatalf("install: %v\nlog:\n%s", err, strings.Join(w.logs, "\n"))
	}
	if op.State != "done" || len(op.Warnings) != 0 {
		t.Fatalf("op: %+v", op)
	}
	compose, _ := os.ReadFile(w.path("apps/bazarr/compose.yaml"))
	for _, want := range []string{`homepage.widget.key: "${STORE_TILE_KEY}"`, `"127.0.0.1:6767:6767"`, `kuma.bazarr.http.url: "https://bazarr.example.org/api/system/ping"`} {
		if !strings.Contains(string(compose), want) {
			t.Errorf("compose lacks %s:\n%s", want, compose)
		}
	}
	if strings.Contains(string(compose), fakeKey) {
		t.Fatal("the key is in the compose file")
	}
	env, _ := os.ReadFile(w.path("apps/bazarr/.env"))
	if !strings.Contains(string(env), "STORE_TILE_KEY="+fakeKey) {
		t.Fatalf(".env: %q", env)
	}
	for p, mode := range map[string]os.FileMode{"apps/bazarr/.env": 0o600, "apps/bazarr/compose.yaml": 0o644, "caddy-apps/bazarr.caddy": 0o644, "apps/bazarr/store.json": 0o644} {
		fi, err := os.Stat(w.path(p))
		must(t, err)
		if fi.Mode().Perm() != mode {
			t.Errorf("%s is %v, want %v", p, fi.Mode().Perm(), mode)
		}
	}
	if len(w.chowns) != 1 || !strings.HasSuffix(w.chowns[0], "srv/appdata/bazarr 999:986") {
		t.Fatalf("chowns: %v", w.chowns)
	}
	if w.run.upCount != 2 || w.run.reloads != 1 || w.run.downCount != 0 {
		t.Fatalf("up %d reload %d down %d", w.run.upCount, w.run.reloads, w.run.downCount)
	}
	recs, err := w.e.Installed()
	must(t, err)
	if len(recs) != 1 || !recs[0].Tile || recs[0].Settings.Subdomain != "bazarr" || recs[0].Op != op.ID {
		t.Fatalf("records: %+v", recs)
	}
	if len(w.probe.addrHosts) == 0 || w.probe.addrHosts[0] != "bazarr.example.org" {
		t.Fatalf("address checked: %v", w.probe.addrHosts)
	}
	for _, l := range w.logs {
		if strings.Contains(l, fakeKey) {
			t.Fatalf("the key was logged: %s", l)
		}
	}
	got, ok, err := w.e.OpByID(op.ID)
	if err != nil || !ok || got.State != "done" {
		t.Fatalf("journal: %+v %v %v", got, ok, err)
	}
	// Installed: a second review says so, and install refuses.
	if r := w.review(); r.OK {
		t.Fatal("the review of an installed app passed")
	}
}

func TestInstallRefusesAStaleReview(t *testing.T) {
	w := newWorld(t)
	r := w.review()
	// Its settings folder appeared since the review: the install would now
	// start with other settings than the review said.
	must(t, os.MkdirAll(filepath.Join(w.appdata, "bazarr"), 0o755))
	if _, err := w.e.Install(context.Background(), "bazarr", defaults(), r.Hash, Root, nil); err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatalf("stale review: %v", err)
	}
	if w.exists(w.path("apps")) {
		t.Fatal("a refused install wrote files")
	}
}

func TestInstallIsOneAtATime(t *testing.T) {
	w := newWorld(t)
	r := w.review()
	w.e.mu.Lock()
	_, err := w.e.Install(context.Background(), "bazarr", defaults(), r.Hash, Root, nil)
	w.e.mu.Unlock()
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("got %v, want ErrBusy", err)
	}
}

// Every step that can fail puts everything back: no Store file is left, the
// container is removed once it was started, Caddy is reloaded once its route
// was written, and the settings folder stays.
func TestInstallFailureAtEveryStepPutsEverythingBack(t *testing.T) {
	cases := map[string]struct {
		breakIt              func(w *world)
		wantDown, wantReload bool
		wantErr              string
	}{
		"pull":   {func(w *world) { w.run.fail["pull --quiet"] = errors.New("exit 1") }, false, false, "pulling"},
		"start":  {func(w *world) { w.run.fail[" up -d"] = errors.New("exit 1") }, true, false, "starting"},
		"health": {func(w *world) { w.probe.healthErr = errors.New("connection refused") }, true, false, "health check"},
		"reload": {func(w *world) {
			w.run.fail["caddy reload"] = errors.New("exit 1")
			w.run.failOnce["caddy reload"] = true
		}, true, true, "Caddy refused"},
		"address": {func(w *world) { w.probe.addrErr = errors.New("answered 200 without asking for the Tinyauth login") }, true, true, "behind Tinyauth"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			before := w.tree()
			r := w.review()
			c.breakIt(w)
			op, err := w.e.Install(context.Background(), "bazarr", defaults(), r.Hash, Root, nil)
			if err == nil || !strings.Contains(err.Error(), c.wantErr) || !strings.Contains(err.Error(), "everything was put back") {
				t.Fatalf("error: %v", err)
			}
			if op.State != "rolled_back" {
				t.Fatalf("state %q", op.State)
			}
			after := w.tree()
			// Only the settings folder may stay (never deleted), with what the app wrote into it.
			var extra []string
			for _, p := range after {
				if !contains(before, p) && !strings.HasPrefix(p, "srv/appdata/bazarr") {
					extra = append(extra, p)
				}
			}
			if len(extra) > 0 {
				t.Fatalf("left behind: %v", extra)
			}
			if !w.exists(filepath.Join(w.appdata, "bazarr")) {
				t.Fatal("the settings folder was removed")
			}
			if got := w.run.downCount > 0; got != c.wantDown {
				t.Fatalf("container removed: %v, want %v", got, c.wantDown)
			}
			// The install's own reload (when it got that far), then the put-back's.
			wantReloads := 0
			if c.wantReload {
				wantReloads = 2
			}
			if w.run.reloads != wantReloads {
				t.Fatalf("Caddy reloaded %d times, want %d", w.run.reloads, wantReloads)
			}
			saved, ok, err := w.e.OpByID(op.ID)
			if err != nil || !ok || saved.State != "rolled_back" || saved.Error == "" {
				t.Fatalf("journal: %+v", saved)
			}
		})
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func TestInstallKeepsAnEarlierInstallsSettingsAndEnv(t *testing.T) {
	w := newWorld(t)
	must(t, os.MkdirAll(filepath.Join(w.appdata, "bazarr"), 0o755))
	must(t, os.MkdirAll(w.path("apps/bazarr"), 0o755))
	must(t, os.WriteFile(w.path("apps/bazarr/.env"), []byte("KEEP=me\n"), 0o600))
	r := w.review()
	if !r.AppDataKept || r.Files[2].Action != "keep" {
		t.Fatalf("review: kept %v, env %q", r.AppDataKept, r.Files[2].Action)
	}
	w.probe.healthErr = errors.New("down")
	if _, err := w.e.Install(context.Background(), "bazarr", defaults(), r.Hash, Root, nil); err == nil {
		t.Fatal("install passed")
	}
	env, _ := os.ReadFile(w.path("apps/bazarr/.env"))
	if string(env) != "KEEP=me\n" || !w.exists(w.path("apps/bazarr")) {
		t.Fatalf("the earlier .env wasn't kept: %q", env)
	}
	if len(w.chowns) != 0 {
		t.Fatal("an existing settings folder was chowned")
	}
}

func TestTileKeyProblems(t *testing.T) {
	t.Run("no key written: runs without numbers", func(t *testing.T) {
		w := newWorld(t)
		w.run.onUp = nil
		op, err := w.install()
		if err != nil || op.State != "done" || len(op.Warnings) != 1 || !strings.Contains(op.Warnings[0], "Tile numbers") {
			t.Fatalf("op %+v err %v", op, err)
		}
		compose, _ := os.ReadFile(w.path("apps/bazarr/compose.yaml"))
		if strings.Contains(string(compose), "homepage.widget") {
			t.Fatal("widget labels without a key")
		}
	})
	t.Run("restart with the widget fails: the install is put back", func(t *testing.T) {
		w := newWorld(t)
		// The second "up -d" (with the widget) fails.
		r := w.review()
		w.run.fail = map[string]error{}
		wrapped := &upFailer{fakeRunner: w.run, failAt: 2}
		w.e.Run = wrapped
		op, err := w.e.Install(context.Background(), "bazarr", defaults(), r.Hash, Root, nil)
		if err == nil || op.State != "rolled_back" || !strings.Contains(err.Error(), "tile's widget") {
			t.Fatalf("op %q err %v", op.State, err)
		}
		if w.exists(w.path("apps")) || w.exists(w.path("caddy-apps/bazarr.caddy")) {
			t.Fatal("not put back")
		}
		if !w.run.saw("docker compose -f "+w.path("apps/bazarr/compose.yaml")+" down") && !w.run.saw("docker rm -f bazarr") {
			t.Fatal("the container wasn't removed")
		}
	})
}

type upFailer struct {
	*fakeRunner
	failAt, ups int
}

func (u *upFailer) Run(ctx context.Context, name string, args ...string) (string, error) {
	if strings.HasSuffix(strings.Join(args, " "), " up -d") {
		u.ups++
		if u.ups == u.failAt {
			return "boom", errors.New("exit 1")
		}
	}
	return u.fakeRunner.Run(ctx, name, args...)
}

// ---- remove -------------------------------------------------------------------

func TestRemoveTakesItOutAndKeepsItsSettings(t *testing.T) {
	w := newWorld(t)
	if _, err := w.install(); err != nil {
		t.Fatal(err)
	}
	reloads, downs := w.run.reloads, w.run.downCount
	op, err := w.e.Remove(context.Background(), "bazarr", Root, nil)
	if err != nil || op.State != "done" {
		t.Fatalf("remove: %v %+v", err, op)
	}
	if w.exists(w.path("caddy-apps/bazarr.caddy")) || w.exists(w.path("apps/bazarr/compose.yaml")) || w.exists(w.path("apps/bazarr/store.json")) {
		t.Fatal("files left")
	}
	if !w.exists(w.path("apps/bazarr/.env")) || !w.exists(filepath.Join(w.appdata, "bazarr/config/config.yaml")) {
		t.Fatal("settings not kept")
	}
	if w.run.reloads != reloads+1 || w.run.downCount != downs+1 {
		t.Fatalf("reload %d down %d", w.run.reloads-reloads, w.run.downCount-downs)
	}
	// Installed again: the kept settings and .env are used.
	r := w.review()
	if !r.OK || !r.AppDataKept || r.Files[2].Action != "keep" {
		t.Fatalf("reinstall review: %+v", r)
	}
	if _, err := w.e.Install(context.Background(), "bazarr", defaults(), r.Hash, Root, nil); err != nil {
		t.Fatal(err)
	}
}

// Each op records who started it: root, or the page with the Tinyauth name
// it passed. The name is in the record only, never in the op's log.
func TestAnOpRecordsWhoStartedIt(t *testing.T) {
	w := newWorld(t)
	op, err := w.install()
	if err != nil || op.By != Root {
		t.Fatalf("install by root: %v %+v", err, op.By)
	}
	page := Who{Via: "page", UID: 990, Name: "tester.one@example-org"}
	logsBefore := len(w.logs)
	op, err = w.e.Remove(context.Background(), "bazarr", page, nil)
	if err != nil || op.By != page {
		t.Fatalf("remove by the page: %v %+v", err, op.By)
	}
	saved, ok, err := w.e.OpByID(op.ID)
	if err != nil || !ok || saved.By != page {
		t.Fatalf("the journal's record: %v %v %+v", err, ok, saved.By)
	}
	for _, l := range w.logs[logsBefore:] {
		if strings.Contains(l, page.Name) {
			t.Fatalf("the name reached the op's log: %q", l)
		}
	}
	if !strings.Contains(strings.Join(w.logs[logsBefore:], "\n"), "from the Store page") {
		t.Fatalf("the log doesn't say where it came from: %v", w.logs[logsBefore:])
	}
}

// A Who that's wrong is refused before anything is journaled or changed.
func TestAnOpWithAWhoThatsWrongIsRefused(t *testing.T) {
	long := strings.Repeat("a", 65)
	for name, by := range map[string]Who{
		"no one":                {},
		"a name over 64":        {Via: "page", UID: 990, Name: long},
		"a space":               {Via: "page", UID: 990, Name: "two words"},
		"a slash":               {Via: "page", UID: 990, Name: "a/b"},
		"a line break":          {Via: "page", UID: 990, Name: "a\nb"},
		"markup":                {Via: "page", UID: 990, Name: "<b>"},
		"no name from the page": {Via: "page", UID: 990},
		"the page as root":      {Via: "page", UID: 0, Name: "tester"},
		"root with a name":      {Via: "root", UID: 0, Name: "tester"},
		"root with another uid": {Via: "root", UID: 990},
		"something else":        {Via: "cron", UID: 0},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			before := w.tree()
			r := w.review()
			if _, err := w.e.Install(context.Background(), "bazarr", defaults(), r.Hash, by, nil); err == nil {
				t.Fatal("install accepted it")
			}
			if ops, _ := w.e.Activity(10); len(ops) != 0 {
				t.Fatalf("journaled: %+v", ops)
			}
			if got := w.tree(); strings.Join(got, "\n") != strings.Join(before, "\n") {
				t.Fatalf("files changed: %v", got)
			}
			// Installed (by root), a remove with it is refused too.
			if _, err := w.install(); err != nil {
				t.Fatal(err)
			}
			installed := w.tree()
			if _, err := w.e.Remove(context.Background(), "bazarr", by, nil); err == nil {
				t.Fatal("remove accepted it")
			}
			if ops, _ := w.e.Activity(10); len(ops) != 1 {
				t.Fatalf("journaled: %+v", ops)
			}
			if got := w.tree(); strings.Join(got, "\n") != strings.Join(installed, "\n") {
				t.Fatalf("files changed: %v", got)
			}
		})
	}
	// newOp holds every op to it too, whoever calls it.
	w := newWorld(t)
	if _, err := w.e.newOp("install", "bazarr", defaults(), Who{Via: "page", UID: 990}); err == nil {
		t.Fatal("newOp journaled an op with a Who that's wrong")
	}
	if !ValidName(strings.Repeat("a", 64)) || !ValidName("A.b_c-d@e9") {
		t.Fatal("a name the rule allows was refused")
	}
}

func TestRemoveFailurePutsItBack(t *testing.T) {
	for name, breakIt := range map[string]func(*world){
		"reload": func(w *world) {
			w.run.fail["caddy reload"] = errors.New("exit 1")
			w.run.failOnce["caddy reload"] = true
		},
		"down": func(w *world) { w.run.fail[" down"] = errors.New("exit 1"); w.run.failOnce[" down"] = true },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			if _, err := w.install(); err != nil {
				t.Fatal(err)
			}
			before := w.tree()
			reloads, ups := w.run.reloads, w.run.upCount
			breakIt(w)
			op, err := w.e.Remove(context.Background(), "bazarr", Root, nil)
			if err == nil || op.State != "rolled_back" {
				t.Fatalf("remove: %v %+v", err, op)
			}
			if got := w.tree(); strings.Join(got, "\n") != strings.Join(before, "\n") {
				t.Fatalf("not put back:\nbefore %v\nafter  %v", before, got)
			}
			// The route came back, so Caddy was reloaded with it; and the
			// container, once taken down, was started again.
			if w.run.reloads != reloads+2 {
				t.Fatalf("reloads %d, want 2 (the remove's, the put-back's)", w.run.reloads-reloads)
			}
			if wantUp := name == "down"; (w.run.upCount > ups) != wantUp {
				t.Fatalf("compose up after the put-back: %v, want %v", w.run.upCount > ups, wantUp)
			}
		})
	}
}

func TestRemoveRefusesWhatTheStoreDidntInstall(t *testing.T) {
	w := newWorld(t)
	if _, err := w.e.Remove(context.Background(), "bazarr", Root, nil); err == nil || !strings.Contains(err.Error(), "isn't installed by the Store") {
		t.Fatalf("got %v", err)
	}
	if _, err := w.e.Remove(context.Background(), "seerr", Root, nil); err == nil {
		t.Fatal("removed something outside the catalog")
	}
}

// ---- recovery -----------------------------------------------------------------

func TestRecoverRollsBackAnInterruptedInstall(t *testing.T) {
	w := newWorld(t)
	r := w.review()
	// The engine "dies" right after starting the container: the address check never returns.
	w.probe.healthErr = errStop
	_, err := w.e.Install(context.Background(), "bazarr", defaults(), r.Hash, Root, func(string) {})
	if err == nil {
		t.Fatal("expected the install to fail")
	}
	// Make the journal look like a crash at that point: running, nothing undone yet.
	ops, _ := w.e.ops()
	op := ops[len(ops)-1]
	op.State, op.Error, op.Left = "running", "", nil
	for i := range op.Undo {
		op.Undo[i].Done = false
	}
	must(t, w.e.save(op))
	must(t, os.MkdirAll(w.path("apps/bazarr"), 0o755))
	must(t, os.WriteFile(w.path("apps/bazarr/compose.yaml"), []byte("x"), 0o644))
	must(t, os.WriteFile(w.path("apps/bazarr/store.json"), []byte(`{"app":"bazarr"}`), 0o644))
	downs := w.run.downCount

	if errs := w.e.Recover(context.Background()); len(errs) != 0 {
		t.Fatal(errs)
	}
	got, _, _ := w.e.OpByID(op.ID)
	if got.State != "rolled_back" || !strings.Contains(got.Error, "engine stopped") {
		t.Fatalf("recovered op: %+v", got)
	}
	if w.exists(w.path("apps/bazarr/compose.yaml")) || w.exists(w.path("apps/bazarr/store.json")) {
		t.Fatal("recovery left the files")
	}
	if w.run.downCount != downs+1 {
		t.Fatal("recovery didn't remove the container")
	}
}

var errStop = errors.New("the engine stopped here")

// ---- helpers ------------------------------------------------------------------

func TestReadYAMLKey(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "c.yaml")
	cases := map[string]struct {
		body, want string
		ok         bool
	}{
		"plain":        {"auth:\n  apikey: " + fakeKey + "\n", fakeKey, true},
		"quoted":       {"auth:\n  apikey: '" + fakeKey + "'\n", fakeKey, true},
		"other first":  {"general:\n  apikey: wrong\nauth:\n  type: form\n  apikey: \"" + fakeKey + "\"\n", fakeKey, true},
		"empty":        {"auth:\n  apikey: ''\n", "", false},
		"missing":      {"auth:\n  type: null\n", "", false},
		"nested field": {"auth:\n  sub:\n    apikey: x\n", "", false},
		"top level":    {"apikey: " + fakeKey + "\n", "", false},
	}
	for name, c := range cases {
		must(t, os.WriteFile(f, []byte(c.body), 0o600))
		got, err := readYAMLKey(dir, "c.yaml", "auth", "apikey")
		if (err == nil) != c.ok || got != c.want {
			t.Errorf("%s: got %q, %v", name, got, err)
		}
	}
}

// The app controls its folder, and the engine reads it as root.
func TestReadYAMLKeyRefusesWhatTheAppCouldPlant(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(t.TempDir(), "root-only.yaml")
	must(t, os.WriteFile(secret, []byte("auth:\n  apikey: "+fakeKey+"\n"), 0o600))
	must(t, os.Symlink(secret, filepath.Join(dir, "link.yaml")))
	must(t, os.MkdirAll(filepath.Join(dir, "real"), 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "real/c.yaml"), []byte("auth:\n  apikey: "+fakeKey+"\n"), 0o600))
	must(t, os.Symlink(filepath.Join(dir, "real"), filepath.Join(dir, "linkdir")))
	must(t, syscall.Mkfifo(filepath.Join(dir, "fifo.yaml"), 0o600))
	big := "auth:\n" + strings.Repeat("  # padding\n", 200000) + "  apikey: " + fakeKey + "\n"
	must(t, os.WriteFile(filepath.Join(dir, "big.yaml"), []byte(big), 0o600))
	outside, err := filepath.Rel(dir, secret) // ../<other temp dir>/root-only.yaml
	must(t, err)
	for _, rel := range []string{"link.yaml", "linkdir/c.yaml", "fifo.yaml", "big.yaml", outside} {
		done := make(chan error, 1)
		go func() { _, err := readYAMLKey(dir, rel, "auth", "apikey"); done <- err }()
		select {
		case err := <-done:
			if err == nil {
				t.Errorf("%s was read", rel)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s made it wait", rel)
		}
	}
	if got, err := readYAMLKey(dir, "real/c.yaml", "auth", "apikey"); err != nil || got != fakeKey {
		t.Fatalf("the real file: %q %v", got, err)
	}
}

func TestSetEnvKeepsOtherLines(t *testing.T) {
	f := filepath.Join(t.TempDir(), ".env")
	must(t, os.WriteFile(f, []byte("# head\nA=1\nSTORE_TILE_KEY=old\nSTORE_TILE_KEY=dup\nB=2\n"), 0o600))
	must(t, setEnv(f, "STORE_TILE_KEY", "new"))
	b, _ := os.ReadFile(f)
	if string(b) != "# head\nA=1\nSTORE_TILE_KEY=new\nB=2\n" {
		t.Fatalf("%q", b)
	}
	fi, _ := os.Stat(f)
	if fi.Mode().Perm() != 0o600 {
		t.Fatal(fi.Mode())
	}
}

func TestListening(t *testing.T) {
	f := filepath.Join(t.TempDir(), "tcp")
	body := "  sl  local_address rem_address   st\n" +
		"   0: 0100007F:1A6F 00000000:0000 0A 0\n" + // 127.0.0.1:6767 LISTEN
		"   1: 0100007F:1F90 0100007F:9C40 01 0\n" // 127.0.0.1:8080, ESTABLISHED: not listening
	must(t, os.WriteFile(f, []byte(body), 0o644))
	for port, want := range map[int]bool{6767: true, 8080: false, 3000: false} {
		if got, err := listening(f, port); err != nil || got != want {
			t.Errorf("port %d: %v %v", port, got, err)
		}
	}
}

func TestAPutBackThatFailsIsReportedAsSuch(t *testing.T) {
	w := newWorld(t)
	r := w.review()
	// Caddy refuses every reload: the install's, and the put-back's.
	w.run.fail["caddy reload"] = errors.New("exit 1")
	op, err := w.e.Install(context.Background(), "bazarr", defaults(), r.Hash, Root, nil)
	if err == nil || op.State != "rollback_failed" || !strings.Contains(err.Error(), "putting things back failed") {
		t.Fatalf("op %q err %v", op.State, err)
	}
	saved, _, _ := w.e.OpByID(op.ID)
	if saved.State != "rollback_failed" || len(saved.Left) == 0 {
		t.Fatalf("journal: %+v", saved)
	}
	// The rest was still put back.
	if w.exists(w.path("caddy-apps/bazarr.caddy")) || w.exists(w.path("apps/bazarr/compose.yaml")) || w.run.downCount != 1 {
		t.Fatal("the other changes weren't put back")
	}
}

func TestReviewRefusesACaddyfileItCantAddRoutesTo(t *testing.T) {
	w := newWorld(t)
	must(t, os.WriteFile(w.path("Caddyfile"), []byte(strings.ReplaceAll(caddyfile, "import /etc/caddy/apps/*.caddy\n", "")), 0o644))
	r := w.review()
	if r.OK || len(failing(r)) != 1 || !strings.HasPrefix(failing(r)[0], "Caddy config valid") {
		t.Fatalf("failing: %v", failing(r))
	}
}

func TestReviewNamesTheStackNetworksReach(t *testing.T) {
	w := newWorld(t)
	r := w.review()
	found := false
	for _, x := range r.Risks {
		found = found || (strings.Contains(x, "mediastack_default") && strings.Contains(x, "without Tinyauth") && strings.Contains(x, "Bazarr has no login"))
	}
	if !found {
		t.Fatalf("risks: %v", r.Risks)
	}
}

func TestPutBackNeverEmptiesAFolder(t *testing.T) {
	w := newWorld(t)
	dir := w.path("apps/bazarr")
	must(t, os.MkdirAll(dir, 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "someone-elses.txt"), []byte("x"), 0o644))
	if err := w.e.undo(context.Background(), Undo{Kind: "remove_dir", Path: dir}); !errors.Is(err, errLeftInPlace) {
		t.Fatalf("a folder with something in it: %v", err)
	}
	if !w.exists(filepath.Join(dir, "someone-elses.txt")) {
		t.Fatal("a folder with something in it was emptied")
	}
}

func TestAKeyThatDoesntLookLikeOneIsNotUsed(t *testing.T) {
	w := newWorld(t)
	w.run.onUp = func() {
		dir := filepath.Join(w.appdata, "bazarr/config")
		_ = os.MkdirAll(dir, 0o755)
		_ = os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("auth:\n  apikey: ${HOME}\" \n"), 0o644)
	}
	op, err := w.install()
	if err != nil || len(op.Warnings) != 1 || !strings.Contains(op.Warnings[0], "doesn't look like") {
		t.Fatalf("op %+v err %v", op, err)
	}
	env, _ := os.ReadFile(w.path("apps/bazarr/.env"))
	if strings.Contains(string(env), "HOME") {
		t.Fatalf(".env: %q", env)
	}
}

// ---- the journal can't be trusted: no new op ----------------------------------

func TestAnEndingTheJournalCouldntSaveStopsNewOps(t *testing.T) {
	w := newWorld(t)
	r := w.review()
	// The install works, but recording "done" fails (a full disk).
	w.e.failSave = func(op *Op) error {
		if op.State == "done" {
			return errors.New("no space left on device")
		}
		return nil
	}
	if _, err := w.e.Install(context.Background(), "bazarr", defaults(), r.Hash, Root, nil); err == nil || !strings.Contains(err.Error(), "couldn't record") {
		t.Fatalf("install: %v", err)
	}
	// Nothing new starts on a record that's wrong.
	if _, err := w.e.Remove(context.Background(), "bazarr", Root, nil); err == nil || !strings.Contains(err.Error(), "couldn't record how the last operation ended") {
		t.Fatalf("remove while broken: %v", err)
	}
	// Once the disk is fine, recover records the real ending (done) instead
	// of putting a working install back.
	w.e.failSave = nil
	downs := w.run.downCount
	if errs := w.e.Recover(context.Background()); len(errs) != 0 {
		t.Fatal(errs)
	}
	if w.run.downCount != downs || !w.exists(w.path("apps/bazarr/compose.yaml")) {
		t.Fatal("recover put back an install that had worked")
	}
	ops, _ := w.e.ops()
	if ops[len(ops)-1].State != "done" {
		t.Fatalf("recorded %q", ops[len(ops)-1].State)
	}
	if _, err := w.e.Remove(context.Background(), "bazarr", Root, nil); err != nil {
		t.Fatalf("remove after recover: %v", err)
	}
}

func TestAStaleRunningOpBlocksNewOpsAndIsntReplayedOverNewerOnes(t *testing.T) {
	w := newWorld(t)
	// An install whose rollback ran but couldn't be recorded.
	r := w.review()
	w.probe.healthErr = errors.New("down")
	w.e.failSave = func(op *Op) error {
		if op.State == "rolled_back" {
			return errors.New("no space left on device")
		}
		return nil
	}
	if _, err := w.e.Install(context.Background(), "bazarr", defaults(), r.Hash, Root, nil); err == nil {
		t.Fatal("install passed")
	}
	// A new engine (a restart) reads the journal: the op still says running.
	e2 := New(w.stack, w.e.StateDir, w.run, w.probe)
	e2.ProcNet, e2.Chown, e2.Now = w.e.ProcNet, w.e.Chown, w.e.Now
	e2.HealthTimeout, e2.AddressTimeout, e2.KeyTimeout, e2.Poll = w.e.HealthTimeout, w.e.AddressTimeout, w.e.KeyTimeout, w.e.Poll
	if _, err := e2.Install(context.Background(), "bazarr", defaults(), "x", Root, nil); err == nil || !strings.Contains(err.Error(), "aurora-store recover") {
		t.Fatalf("install over a running op: %v", err)
	}
	// Recover puts it back (each undo is safe a second time) and new ops start again.
	if errs := e2.Recover(context.Background()); len(errs) != 0 {
		t.Fatal(errs)
	}
	w.probe.healthErr = nil
	w.e = e2
	if _, err := w.install(); err != nil {
		t.Fatalf("install after recover: %v", err)
	}
	// A hand-made older "running" op for the same app isn't replayed over the newer one.
	old, err := e2.newOp("install", "bazarr", defaults(), Root)
	must(t, err)
	old.ID = "00000000T000000000000-install-bazarr"
	must(t, os.MkdirAll(e2.opDir(old.ID), 0o700))
	old.Undo = []Undo{{Kind: "remove_file", Path: w.path("apps/bazarr/compose.yaml")}}
	must(t, e2.save(old))
	errs := e2.Recover(context.Background())
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "newer one") {
		t.Fatalf("errs: %v", errs)
	}
	if !w.exists(w.path("apps/bazarr/compose.yaml")) {
		t.Fatal("an older op was replayed over the newer install")
	}
}

func TestAFailedPutBackBlocksNewOpsUntilRecoverPutsItBack(t *testing.T) {
	w := newWorld(t)
	r := w.review()
	w.run.fail["caddy reload"] = errors.New("exit 1") // Caddy refuses: the install's reload and the put-back's
	if op, _ := w.e.Install(context.Background(), "bazarr", defaults(), r.Hash, Root, nil); op.State != "rollback_failed" {
		t.Fatalf("state %q", op.State)
	}
	if _, err := w.e.Review(context.Background(), "bazarr", defaults()); err != nil {
		t.Fatalf("a review should still work: %v", err)
	}
	if _, err := w.e.Install(context.Background(), "bazarr", defaults(), r.Hash, Root, nil); err == nil || !strings.Contains(err.Error(), "aurora-store recover") {
		t.Fatalf("install: %v", err)
	}
	// Caddy is fine again: recover finishes the put-back.
	delete(w.run.fail, "caddy reload")
	if errs := w.e.Recover(context.Background()); len(errs) != 0 {
		t.Fatal(errs)
	}
	if _, err := w.install(); err != nil {
		t.Fatalf("install after recover: %v", err)
	}
}

func TestReviewDoesntWaitBehindARunningOp(t *testing.T) {
	w := newWorld(t)
	w.e.mu.Lock()
	defer w.e.mu.Unlock()
	if _, err := w.e.Review(context.Background(), "bazarr", defaults()); !errors.Is(err, ErrBusy) {
		t.Fatalf("got %v", err)
	}
}

// ---- crashes: Recover puts back whatever a crash at any step left -----------

func TestRecoverAfterACrashAtAnyInstallStep(t *testing.T) {
	steps := []string{"Made ", "Wrote apps/", "Image ready", "Started container", "Health check passed", "Caddy route added", "answers, behind Tinyauth", "Tile numbers on"}
	for _, at := range steps {
		t.Run(at, func(t *testing.T) {
			w := newWorld(t)
			before := w.tree()
			r := w.review()
			w.e.crash = func(step string) bool { return strings.HasPrefix(step, at) || strings.Contains(step, at) }
			if _, err := w.e.Install(context.Background(), "bazarr", defaults(), r.Hash, Root, nil); !errors.Is(err, errCrash) {
				t.Fatalf("no crash: %v", err)
			}
			w.e.crash = nil
			// The restarted engine.
			if errs := w.e.Recover(context.Background()); len(errs) != 0 {
				t.Fatal(errs)
			}
			for _, p := range w.tree() {
				if !contains(before, p) && !strings.HasPrefix(p, "srv/appdata/bazarr") {
					t.Fatalf("left behind: %s", p)
				}
			}
			if w.run.saw(" up -d") && !w.run.saw(" down") && !w.run.saw("docker rm -f bazarr") {
				t.Fatal("a started container wasn't removed")
			}
			if _, err := w.install(); err != nil {
				t.Fatalf("install after recovery: %v", err)
			}
		})
	}
}

func TestRecoverAfterACrashDuringRemove(t *testing.T) {
	for _, at := range []string{"Caddy route removed", "Stopped and removed container", "Removed apps/"} {
		t.Run(at, func(t *testing.T) {
			w := newWorld(t)
			if _, err := w.install(); err != nil {
				t.Fatal(err)
			}
			before := w.tree()
			reloads, ups := w.run.reloads, w.run.upCount
			w.e.crash = func(step string) bool { return strings.HasPrefix(step, at) }
			if _, err := w.e.Remove(context.Background(), "bazarr", Root, nil); !errors.Is(err, errCrash) {
				t.Fatalf("no crash: %v", err)
			}
			w.e.crash = nil
			if errs := w.e.Recover(context.Background()); len(errs) != 0 {
				t.Fatal(errs)
			}
			if got := w.tree(); strings.Join(got, "\n") != strings.Join(before, "\n") {
				t.Fatalf("not put back:\nbefore %v\nafter  %v", before, got)
			}
			if w.run.reloads < reloads+2 {
				t.Fatal("Caddy wasn't reloaded with the route back")
			}
			if at != "Caddy route removed" && w.run.upCount == ups {
				t.Fatal("the container wasn't started again")
			}
		})
	}
}

func TestAPutBackWhoseComposeDownFailsStillRemovesTheContainer(t *testing.T) {
	w := newWorld(t)
	r := w.review()
	w.probe.healthErr = errors.New("down")
	w.run.fail[" down"] = errors.New("exit 1")
	op, err := w.e.Install(context.Background(), "bazarr", defaults(), r.Hash, Root, nil)
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("op %q err %v", op.State, err)
	}
	if !w.run.saw("docker rm -f bazarr") {
		t.Fatal("no container removal after compose down failed")
	}
}

// ---- put-backs that are retried, cut off or set aside -------------------------

// failTileHealth makes the next install's tile step fail: its health
// checks (every one after the install's first) fail, and then() runs at the
// first of them. Health checks are counted from here.
func (w *world) failTileHealth(then func()) {
	w.probe.healthCalls = 0
	w.probe.onHealth = func(n int) error {
		if n == 1 {
			return nil
		}
		if n == 2 && then != nil {
			then()
		}
		return errors.New("not healthy with the tile")
	}
}

func (w *world) failRunner(sub string, err error) {
	w.run.mu.Lock()
	defer w.run.mu.Unlock()
	if err == nil {
		delete(w.run.fail, sub)
		return
	}
	w.run.fail[sub] = err
}

func TestARetriedPutBackOfAnInstallThatReachedTheTileStepFinishes(t *testing.T) {
	w := newWorld(t)
	before := w.tree()
	r := w.review()
	// The tile step fails, and so does Caddy's reload while putting back.
	w.failTileHealth(func() { w.failRunner("caddy reload", errors.New("exit 1")) })
	op, err := w.e.Install(context.Background(), "bazarr", defaults(), r.Hash, Root, nil)
	if err == nil || op.State != "rollback_failed" {
		t.Fatalf("op %q err %v", op.State, err)
	}
	if len(op.Left) != 1 || !strings.Contains(op.Left[0], "caddy_reload") {
		t.Fatalf("left: %v", op.Left)
	}
	if _, err := w.e.Remove(context.Background(), "bazarr", Root, nil); err == nil || !strings.Contains(err.Error(), "aurora-store recover") {
		t.Fatalf("remove while a put-back is unfinished: %v", err)
	}
	// Caddy is fine again: the retry runs only what was left, and finishes.
	w.failRunner("caddy reload", nil)
	w.probe.onHealth = nil
	downs := w.run.downCount
	if errs := w.e.Recover(context.Background()); len(errs) != 0 {
		t.Fatal(errs)
	}
	got, _, _ := w.e.OpByID(op.ID)
	if got.State != "rolled_back" || len(got.Left) != 0 || !strings.Contains(got.Error, "not healthy with the tile") {
		t.Fatalf("op after recover: %+v", got)
	}
	for _, u := range got.Undo {
		if !u.Done {
			t.Fatalf("undo left: %+v", u)
		}
	}
	if w.run.downCount != downs {
		t.Fatal("the retry took the container down a second time")
	}
	for _, p := range w.tree() {
		if !contains(before, p) && !strings.HasPrefix(p, "srv/appdata/bazarr") {
			t.Fatalf("left behind: %s", p)
		}
	}
	if _, err := w.install(); err != nil {
		t.Fatalf("install after recover: %v", err)
	}
}

func TestATileFailurePutsBackTheEnvAnEarlierInstallKept(t *testing.T) {
	w := newWorld(t)
	if _, err := w.install(); err != nil {
		t.Fatal(err)
	}
	if _, err := w.e.Remove(context.Background(), "bazarr", Root, nil); err != nil {
		t.Fatal(err)
	}
	// The kept .env, with a line someone added by hand.
	kept := "STORE_TILE_KEY=an-older-key-0000000000\nEXTRA=kept\n"
	must(t, os.WriteFile(w.path("apps/bazarr/.env"), []byte(kept), 0o600))
	r := w.review()
	w.failTileHealth(nil)
	op, err := w.e.Install(context.Background(), "bazarr", defaults(), r.Hash, Root, nil)
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("op %q err %v", op.State, err)
	}
	got, err := os.ReadFile(w.path("apps/bazarr/.env"))
	if err != nil || string(got) != kept {
		t.Fatalf(".env after the put-back: %q %v", got, err)
	}
	if w.exists(w.path("apps/bazarr/compose.yaml")) || w.exists(w.path("apps/bazarr/store.json")) {
		t.Fatal("the install's files were left")
	}
}

func TestACrashDuringAPutBackIsFinishedWithoutRepeatingWhatRan(t *testing.T) {
	w := newWorld(t)
	before := w.tree()
	r := w.review()
	w.probe.healthErr = errors.New("down")
	// The container is taken down, then the engine dies before the next undo.
	ran := 0
	w.e.crashUndo = func(Undo) bool { ran++; return ran == 2 }
	if _, err := w.e.Install(context.Background(), "bazarr", defaults(), r.Hash, Root, nil); !errors.Is(err, errCrash) {
		t.Fatalf("no crash: %v", err)
	}
	w.e.crashUndo = nil
	ops, _ := w.e.ops()
	op := ops[len(ops)-1]
	if op.State != "running" || op.Undo[len(op.Undo)-1].Kind != "compose_down" || !op.Undo[len(op.Undo)-1].Done {
		t.Fatalf("journal after the crash: %+v", op)
	}
	downs, rms := w.run.downCount, w.run.saw("docker rm -f")
	if errs := w.e.Recover(context.Background()); len(errs) != 0 {
		t.Fatal(errs)
	}
	if w.run.downCount != downs || w.run.saw("docker rm -f") != rms {
		t.Fatal("the recovery ran the container's undo again")
	}
	got, _, _ := w.e.OpByID(op.ID)
	if got.State != "rolled_back" {
		t.Fatalf("state %q", got.State)
	}
	for _, p := range w.tree() {
		if !contains(before, p) && !strings.HasPrefix(p, "srv/appdata/bazarr") {
			t.Fatalf("left behind: %s", p)
		}
	}
}

func TestAbandonSetsAsideAnUnfinishedOpSoNewOpsStart(t *testing.T) {
	w := newWorld(t)
	r := w.review()
	w.failRunner("caddy reload", errors.New("exit 1"))
	op, _ := w.e.Install(context.Background(), "bazarr", defaults(), r.Hash, Root, nil)
	if op.State != "rollback_failed" {
		t.Fatalf("state %q", op.State)
	}
	if err := w.e.Abandon("no-such-op", "x"); err == nil {
		t.Fatal("abandoned an op that doesn't exist")
	}
	w.e.mu.Lock()
	if err := w.e.Abandon(op.ID, "x"); !errors.Is(err, ErrBusy) {
		t.Fatalf("abandon while busy: %v", err)
	}
	w.e.mu.Unlock()
	reloads := w.run.reloads
	must(t, w.e.Abandon(op.ID, "route removed by hand"))
	if w.run.reloads != reloads {
		t.Fatal("abandon changed something on the server")
	}
	got, _, _ := w.e.OpByID(op.ID)
	if got.State != "abandoned" || !strings.Contains(strings.Join(got.Warnings, "|"), "route removed by hand") {
		t.Fatalf("op: %+v", got)
	}
	if err := w.e.Abandon(op.ID, "again"); err == nil {
		t.Fatal("abandoned an op twice")
	}
	// New ops start again, and recover leaves it alone.
	if _, err := w.e.Remove(context.Background(), "bazarr", Root, nil); err == nil || !strings.Contains(err.Error(), "isn't installed by the Store") {
		t.Fatalf("remove after abandon: %v", err)
	}
	w.failRunner("caddy reload", nil)
	reloads = w.run.reloads
	if errs := w.e.Recover(context.Background()); len(errs) != 0 || w.run.reloads != reloads {
		t.Fatalf("recover replayed an abandoned op: %v", errs)
	}
	// A finished op isn't set aside.
	done, err := w.install()
	if err != nil {
		t.Fatal(err)
	}
	if err := w.e.Abandon(done.ID, "x"); err == nil || !strings.Contains(err.Error(), "ended") {
		t.Fatalf("abandon a done op: %v", err)
	}
}

func TestAbandonAnOpOnlyThisEngineKnowsTheEndingOf(t *testing.T) {
	w := newWorld(t)
	r := w.review()
	w.failRunner("caddy reload", errors.New("exit 1"))
	w.e.failSave = func(op *Op) error {
		if op.State == "rollback_failed" {
			return errors.New("no space left on device")
		}
		return nil
	}
	op, _ := w.e.Install(context.Background(), "bazarr", defaults(), r.Hash, Root, nil)
	w.e.failSave = nil
	must(t, w.e.Abandon(op.ID, "looked"))
	got, _, _ := w.e.OpByID(op.ID)
	if got.State != "abandoned" || strings.Contains(strings.Join(got.Warnings, "|"), "couldn't record this ending") {
		t.Fatalf("op: %+v", got)
	}
	if _, err := w.e.Remove(context.Background(), "bazarr", Root, nil); err == nil || !strings.Contains(err.Error(), "isn't installed by the Store") {
		t.Fatalf("remove after abandon: %v", err)
	}
}

func TestReviewValidatesTheComposeFileWithAndWithoutTheTile(t *testing.T) {
	w := newWorld(t)
	var configs []string
	w.run.onRun = func(cmd string) error {
		if strings.Contains(cmd, " config -q") {
			b, _ := os.ReadFile(strings.Fields(cmd)[3])
			configs = append(configs, string(b))
			if len(configs) == 2 && strings.Contains(string(b), "homepage.widget.key") {
				return errors.New("the widget's labels don't parse")
			}
		}
		return nil
	}
	r := w.review()
	if len(configs) != 2 || strings.Contains(configs[0], "homepage.widget.key") || !strings.Contains(configs[1], "homepage.widget.key") {
		t.Fatalf("validated: %q", configs)
	}
	for _, c := range r.Checks {
		if c.Name == "Compose file valid" && c.OK {
			t.Fatalf("check: %+v", c)
		}
	}
	if r.OK {
		t.Fatal("a review whose tile version doesn't validate passed")
	}
}

func TestReviewShowsTheRecordItWillWrite(t *testing.T) {
	w := newWorld(t)
	r := w.review()
	for _, f := range r.Files {
		if strings.HasSuffix(f.Path, "store.json") {
			body := strings.Join(f.Lines, "\n")
			for _, want := range []string{`"app": "bazarr"`, `"subdomain": "bazarr"`, `"image": "lscr.io/linuxserver/bazarr:latest"`} {
				if !strings.Contains(body, want) {
					t.Fatalf("store.json lines miss %s:\n%s", want, body)
				}
			}
			return
		}
	}
	t.Fatal("no store.json in the review")
}

func TestATileFailureReachesTheTileStep(t *testing.T) {
	w := newWorld(t)
	if _, err := w.install(); err != nil {
		t.Fatal(err)
	}
	if _, err := w.e.Remove(context.Background(), "bazarr", Root, nil); err != nil {
		t.Fatal(err)
	}
	r := w.review()
	w.failTileHealth(nil)
	op, _ := w.e.Install(context.Background(), "bazarr", defaults(), r.Hash, Root, nil)
	if !strings.Contains(op.Error, "with the tile's widget") {
		t.Fatalf("the second install didn't fail at the tile step: %q", op.Error)
	}
}

func TestAJournalThatCantBeSavedPartwayThroughAPutBack(t *testing.T) {
	w := newWorld(t)
	before := w.tree()
	r := w.review()
	w.probe.healthErr = errors.New("down")
	full := true
	// The first undo runs (the container goes), then recording it fails.
	w.e.failSave = func(op *Op) error {
		if full && op.State == "running" && len(op.Undo) > 0 && op.Undo[len(op.Undo)-1].Done {
			return errors.New("no space left on device")
		}
		return nil
	}
	op, err := w.e.Install(context.Background(), "bazarr", defaults(), r.Hash, Root, nil)
	if err == nil || !strings.Contains(err.Error(), "while putting things back") {
		t.Fatalf("install: %v", err)
	}
	if _, err := w.e.Remove(context.Background(), "bazarr", Root, nil); err == nil || !strings.Contains(err.Error(), "couldn't record how the last operation ended") {
		t.Fatalf("remove while the journal is behind: %v", err)
	}
	// Recover while the disk is still full says so.
	if errs := w.e.Recover(context.Background()); len(errs) == 0 {
		t.Fatal("recover reported nothing while the journal still couldn't be saved")
	}
	// Once it can be saved: the engine's copy (with the container's undo
	// done) is recorded first, then the rest is put back, the container's
	// undo not again.
	full = false
	downs := w.run.downCount
	if errs := w.e.Recover(context.Background()); len(errs) != 0 {
		t.Fatal(errs)
	}
	if w.run.downCount != downs {
		t.Fatal("the container's undo ran again")
	}
	got, _, _ := w.e.OpByID(op.ID)
	if got.State != "rolled_back" {
		t.Fatalf("state %q", got.State)
	}
	for _, p := range w.tree() {
		if !contains(before, p) && !strings.HasPrefix(p, "srv/appdata/bazarr") {
			t.Fatalf("left behind: %s", p)
		}
	}
	w.probe.healthErr = nil
	if _, err := w.install(); err != nil {
		t.Fatalf("install after recover: %v", err)
	}
}

func TestRecoverReportsAPutBackTheJournalStopped(t *testing.T) {
	w := newWorld(t)
	r := w.review()
	w.e.crash = func(step string) bool { return strings.HasPrefix(step, "Caddy route added") }
	if _, err := w.e.Install(context.Background(), "bazarr", defaults(), r.Hash, Root, nil); !errors.Is(err, errCrash) {
		t.Fatalf("no crash: %v", err)
	}
	w.e.crash = nil
	w.e.failSave = func(*Op) error { return errors.New("no space left on device") }
	if errs := w.e.Recover(context.Background()); len(errs) != 1 || !strings.Contains(errs[0].Error(), "couldn't be saved") {
		t.Fatalf("errs: %v", errs)
	}
	// Everything goes back, but the ending can't be recorded: reported too.
	w.e.failSave = func(op *Op) error {
		if op.State == "rolled_back" {
			return errors.New("no space left on device")
		}
		return nil
	}
	if errs := w.e.Recover(context.Background()); len(errs) != 1 || !strings.Contains(errs[0].Error(), "couldn't be saved") {
		t.Fatalf("errs when only the ending can't be saved: %v", errs)
	}
}

func TestReviewRefusesAStackNetworkTheDockerProxyIsOn(t *testing.T) {
	w := newWorld(t)
	// Set to join the stack's network (stopped or not: its own settings are read).
	w.run.proxyNets = "mediastack_default mediastack_dockerproxy"
	r := w.review()
	if r.OK {
		t.Fatal("review passed with the Docker proxy on the stack network")
	}
	found := false
	for _, c := range r.Checks {
		if strings.HasPrefix(c.Name, "Stack network there") {
			found = true
			if c.OK || !strings.Contains(c.Detail, "socket-proxy") {
				t.Fatalf("check: %+v", c)
			}
		}
	}
	if !found {
		t.Fatal("no stack network check")
	}
	w.run.proxyNets = "mediastack_dockerproxy"
	if r := w.review(); !r.OK {
		t.Fatalf("the proxy on its own network failed it: %+v", r.Checks)
	}
	w.run.proxyNets = "mediastack_defaults"
	if r := w.review(); !r.OK {
		t.Fatalf("a network named like it failed it: %+v", r.Checks)
	}
	// Docker can't say: the check fails rather than guess.
	w.run.proxyNets = ""
	w.failRunner("docker inspect --type container", errors.New("permission denied"))
	if r := w.review(); r.OK {
		t.Fatal("review passed when Docker couldn't say where the proxy is")
	}
}
