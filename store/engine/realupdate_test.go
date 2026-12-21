package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/internal/manifest"
)

// Container updates 1.2 against a real Docker daemon and a real compose: the
// plan's real-Docker scenarios (step 1.2's acceptance list; settings_up's
// two are step 1.2b's, with apply-settings). They run with
// STORE_SCRATCH_DOCKER naming a scratch daemon's socket (unix:///..., never
// the server's; the daemon must carry the label aurora-store-scratch=yes,
// and no container there may have a name a test uses), as root (rule 9
// wants the stack's project root's), with the
// docker CLI and its compose plugin on PATH (CI runs the server's compose
// version). The fake app is built here: a static Go program in images FROM
// scratch. Registry scenarios start their own loopback registry from the
// preloaded image below. Fixture builds use the scratch daemon's built-in
// BuildKit through buildx. A scenario that needs a mount (a FUSE filesystem
// through bindfs, a sized tmpfs) skips when it can't make one, unless
// STORE_REAL_ALL is set, as CI sets it: then it fails.
//
// CI's real-docker job runs them on Docker 29.10.1, the server's. On a
// scratch daemon of your own (as root, in a throwaway VM or container, with
// Go, the docker CLI, and compose 5.8.1 and buildx as CLI plugins in
// /tmp/dk/cfg/cli-plugins):
//
//	mkdir -p /tmp/dk/cfg/cli-plugins
//	dockerd --data-root /tmp/dk/root --exec-root /tmp/dk/exec \
//	  -H unix:///tmp/dk/docker.sock --pidfile /tmp/dk/docker.pid \
//	  --feature containerd-snapshotter=true --label aurora-store-scratch=yes &
//	export DOCKER_HOST=unix:///tmp/dk/docker.sock DOCKER_CONFIG=/tmp/dk/cfg
//	docker --host "$DOCKER_HOST" pull registry@sha256:a3d8aaa63ed8681a604f1dea0aa03f100d5895b6a58ace528858a7b332415373
//	STORE_SCRATCH_DOCKER=$DOCKER_HOST \
//	  STORE_COMPOSE=docker STORE_REAL_ALL=1 \
//	  go test -count=1 -timeout 25m -v -run 'TestAReal|TestOldCandidatesGoOnARealDaemon' \
//	  ./store/engine/ > /tmp/real-test.log 2>&1; echo "exit $?"
//	for t in $(grep -ho '^func TestAReal[A-Za-z0-9_]*' store/engine/realupdate_test.go |
//	  sed 's/^func //') TestOldCandidatesGoOnARealDaemon; do
//	  grep -q -- "^--- PASS: $t " /tmp/real-test.log || echo "$t didn't run and pass"; done
//
// It needs `exit 0` and the loop silent, as CI's job does: a test that skips
// prints no PASS line. The scratch daemon needs its bridge network so Docker
// can assign the registry its loopback port. DOCKER_CONFIG finds the CLI
// plugins, and the tests supply a private Buildx state directory and select the
// scratch daemon's builder explicitly. Without STORE_COMPOSE,
// TestARealComposeReadsNoEnvFileTheEngineMisses fails under STORE_REAL_ALL.
// Never run two suites on one daemon at once: they use the same container
// names and Store candidate tags. The check refuses to download with under
// 10 GiB free on the daemon's disk.
//
// The clean-up removes only what the tests made: the containers of their own
// compose projects (each stack in a folder named for this run, so its
// project's name is its own), and the images this run built, by the label
// each carries (testLabel), under whatever names they have then: the tests'
// tags, the Store's candidate and rollback tags, and a pull's digest
// references. Fixture image names are unique to the run. The real nightly check
// refuses to run if it finds another run's candidate tags or containers it
// would check outside its own stack.

// The fake app. Its version is the image's APPV, or, on VERSION latest, the
// one /config/newest names (Plex downloads the newest version at start). At
// start it migrates each file DBFILES lists ("|" between them) to its own
// version, writing a new file (root's 0644, as a migration's rename leaves
// it) with its -shm, and its -wal when the image sets WAL, and EXTRA when
// the image names one; a file already at its version (one starting "migrated by <it>") is left alone. It
// answers 500 while /config/fail-<version> exists, waits /config/delay-<version>
// (a duration) before it listens, answers Plex's /identity, ignores a TERM
// while /config/slowstop exists, and adds a line ("started by <version>") to
// the file MARK names at each start.
const fakeAppSource = `package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const cfg = "/config/"

func read(name string) string {
	f, err := os.Open(name)
	if err != nil {
		return ""
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, 256))
	return strings.TrimSpace(string(b))
}

func replace(name, body string) {
	os.MkdirAll(filepath.Dir(name), 0o755)
	tmp := name + ".fakeapp-tmp"
	if os.WriteFile(tmp, []byte(body), 0o644) == nil {
		os.Rename(tmp, name)
	}
}

func main() {
	// Caddy's validate as its shell runs it (step 1.3: the fake app is caddy
	// on the PATH too, in an image with a shell): an image whose REFUSE is
	// set refuses its config (exit 1, as caddy validate does); one whose
	// VALIDATE_SLEEP names a duration takes that long first, and one whose
	// VALIDATE_EXIT names a status exits with it.
	if filepath.Base(os.Args[0]) == "caddy" && len(os.Args) > 1 && os.Args[1] == "validate" {
		if d, err := time.ParseDuration(os.Getenv("VALIDATE_SLEEP")); err == nil {
			time.Sleep(d)
		}
		if os.Getenv("REFUSE") != "" {
			fmt.Fprintln(os.Stderr, "Error: adapting config using caddyfile: refused")
			os.Exit(1)
		}
		if x := os.Getenv("VALIDATE_EXIT"); x != "" {
			n := 0
			fmt.Sscan(x, &n)
			os.Exit(n)
		}
		fmt.Println("Valid configuration")
		os.Exit(0)
	}
	v := os.Getenv("APPV")
	if os.Getenv("VERSION") == "latest" {
		if n := read(cfg + "newest"); n != "" {
			v = n
		}
	}
	if d, err := time.ParseDuration(read(cfg + "delay-" + v)); err == nil {
		time.Sleep(d)
	}
	for _, db := range strings.Split(os.Getenv("DBFILES"), "|") {
		if db == "" {
			continue
		}
		db = cfg + db
		if !strings.HasPrefix(read(db), "migrated by "+v) {
			replace(db, "migrated by "+v)
			replace(db+"-shm", "shm of "+v)
			if os.Getenv("WAL") != "" {
				replace(db+"-wal", "wal of "+v)
			}
		}
	}
	if x := os.Getenv("EXTRA"); x != "" {
		replace(cfg+x, "made by "+v)
	}
	if m := os.Getenv("MARK"); m != "" {
		os.MkdirAll(filepath.Dir(m), 0o755)
		if f, err := os.OpenFile(m, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644); err == nil {
			fmt.Fprintln(f, "started by "+v)
			f.Close()
		}
	}
	// A TERM is ignored while /config/slowstop is there (a stop then waits
	// for its grace period): what an app slow to stop looks like.
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	go func() {
		for range term {
			if _, err := os.Stat(cfg + "slowstop"); err != nil {
				os.Exit(0)
			}
		}
	}()
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if _, err := os.Stat(cfg + "fail-" + v); err == nil {
			http.Error(w, "broken", 500)
			return
		}
		if r.URL.Path == "/identity" {
			fmt.Fprintf(w, "<?xml version=\"1.0\" encoding=\"UTF-8\"?><MediaContainer size=\"0\" version=\"%s\"></MediaContainer>", v)
			return
		}
		fmt.Fprint(w, v)
	})
	http.ListenAndServe(":"+os.Getenv("PORT"), nil)
}
`

var fakeApp struct {
	once sync.Once
	dir  string
	err  error
}

// fakeAppDir builds the fake app once, for amd64 and arm64 (buildx's index
// needs both), into a build context of its own.
func fakeAppDir(t *testing.T) string {
	t.Helper()
	fakeApp.once.Do(func() {
		dir, err := os.MkdirTemp("", "fakeapp")
		if err != nil {
			fakeApp.err = err
			return
		}
		src := filepath.Join(dir, "src")
		if err := os.MkdirAll(src, 0o755); err != nil {
			fakeApp.err = err
			return
		}
		os.WriteFile(filepath.Join(src, "main.go"), []byte(fakeAppSource), 0o644)
		os.WriteFile(filepath.Join(src, "go.mod"), []byte("module fakeapp\n\ngo 1.22\n"), 0o644)
		ctx := filepath.Join(dir, "ctx")
		os.MkdirAll(ctx, 0o755)
		for _, arch := range []string{"amd64", "arm64"} {
			b := exec.Command("go", "build", "-o", filepath.Join(ctx, "fakeapp-"+arch), ".")
			b.Dir, b.Env = src, append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)
			if out, err := b.CombinedOutput(); err != nil {
				fakeApp.err = fmt.Errorf("building the fake app for %s: %v\n%s", arch, err, out)
				return
			}
		}
		fakeApp.dir = ctx
	})
	if fakeApp.err != nil {
		t.Fatal(fakeApp.err)
	}
	return fakeApp.dir
}

// registryImage is registry:2 as CI's real-docker job runs it, pinned by its
// index digest (the scratch daemons' registry:2 is the same image).
const registryImage = "registry@sha256:a3d8aaa63ed8681a604f1dea0aa03f100d5895b6a58ace528858a7b332415373"

// shellDockerfile is dockerfile with a shell and the fake app as caddy on the
// PATH, for Caddy's validate (step 1.3: it runs in the image's /bin/sh): Alpine's
// /bin and /lib, taken from registryImage onto scratch, without the
// registry's own volume or entrypoint.
func shellDockerfile(env ...string) string {
	return "FROM " + registryImage + " AS shell\n" + dockerfile(env...) +
		"COPY --from=shell /bin/ /bin/\nCOPY --from=shell /lib/ /lib/\nCOPY fakeapp-${TARGETARCH} /usr/local/bin/caddy\n"
}

// dockerfile is the fake app's image with env (KEY=value pairs).
func dockerfile(env ...string) string { return dockerfileWith("", env...) }

// dockerfileWith is dockerfile with a VOLUME, when volume isn't "": its
// containers get an anonymous volume there.
func dockerfileWith(volume string, env ...string) string {
	var b strings.Builder
	b.WriteString("FROM scratch\nARG TARGETARCH\nCOPY fakeapp-${TARGETARCH} /fakeapp\n")
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		fmt.Fprintf(&b, "ENV %s=%q\n", k, v)
	}
	if volume != "" {
		fmt.Fprintf(&b, "VOLUME [%q]\n", volume)
	}
	b.WriteString("ENTRYPOINT [\"/fakeapp\"]\n")
	return b.String()
}

// testRun names this run of the tests: the label every image it builds
// carries (testLabel), and the folder each stack is in (newReal).
var testRun = func() string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}()

// testLabel is the label (key=value) on every image this run builds: the
// clean-up removes images carrying it, and no other.
func testLabel() string { return "aurora-store-test=" + testRun }

// removeOurImages removes, never forced, every image this run built (its
// label), by each name it has: its tags, a digest reference when it has no
// tag (a pull by digest), and its id when it has neither. Listed again after
// each round: an image several names hold is listed under its tags alone
// until they go. A container still using one keeps it.
func removeOurImages(ctx context.Context, d realDocker) {
	for range 4 {
		out, _ := d.Output(ctx, "docker", "image", "ls", "--filter", "label="+testLabel(), "--digests",
			"--format", "{{.ID}} {{.Repository}} {{.Tag}} {{.Digest}}")
		removed := false
		for _, l := range strings.Split(out, "\n") {
			f := strings.Fields(l)
			if len(f) != 4 {
				continue
			}
			ref := f[1] + ":" + f[2]
			switch {
			case f[1] == "<none>":
				ref = f[0]
			case f[2] == "<none>" && f[3] == "<none>":
				ref = f[0]
			case f[2] == "<none>":
				ref = f[1] + "@" + f[3]
			}
			removed = d.cmd(ctx, "docker", "image", "rm", ref).Run() == nil || removed
		}
		if !removed {
			return
		}
	}
}

// realProber is the prober the real-Docker tests give their engines: the
// engine's own, system.HTTP, set by realprober_test.go before any test runs
// (system imports this package, so only a test package of its own can).
var realProber Prober

// SetRealProber is how realprober_test.go sets it (exported for the test
// binary alone).
func SetRealProber(p Prober) { realProber = p }

// scratchRegistry asks the scratch daemon for a reference's digest, as
// system.Registry asks the server's.
type scratchRegistry struct{ sock string }

func (r scratchRegistry) LocalManifest(ctx context.Context, id string) string {
	return manifest.Local(ctx, r.sock, id)
}

func (r scratchRegistry) Digest(ctx context.Context, ref string) (string, error) {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", r.sock)
	}}
	defer tr.CloseIdleConnections()
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://docker/distribution/"+ref+"/json", nil)
	resp, err := (&http.Client{Transport: tr, Timeout: time.Minute}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("the Docker daemon answered %d", resp.StatusCode)
	}
	var body struct{ Descriptor struct{ Digest string } }
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", err
	}
	return body.Descriptor.Digest, nil
}

// hookRunner runs the engine's commands on the scratch daemon, records what
// compose's dry runs print (the engine never logs it: rule 9) and how many
// compose ups ran, and lets a test act just before a command (before
// returning an error runs nothing and answers it).
type hookRunner struct {
	realDocker
	mu     sync.Mutex
	dry    []string
	ups    int
	before func(args []string) error
}

func isUp(args []string) bool {
	return slices.Contains(args, "compose") && slices.Contains(args, "up") && !slices.Contains(args, "--dry-run")
}

func (h *hookRunner) hook(args []string) error {
	h.mu.Lock()
	f := h.before
	h.mu.Unlock()
	if f != nil {
		return f(args)
	}
	return nil
}

func (h *hookRunner) note(args []string, out string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if slices.Contains(args, "--dry-run") {
		h.dry = append(h.dry, out)
	}
	if isUp(args) {
		h.ups++
	}
}

func (h *hookRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	if err := h.hook(args); err != nil {
		return "", err
	}
	out, err := h.realDocker.Run(ctx, name, args...)
	h.note(args, out)
	return out, err
}

func (h *hookRunner) Output(ctx context.Context, name string, args ...string) (string, error) {
	if err := h.hook(args); err != nil {
		return "", err
	}
	out, err := h.realDocker.Output(ctx, name, args...)
	h.note(args, out)
	return out, err
}

func (h *hookRunner) setBefore(f func(args []string) error) {
	h.mu.Lock()
	h.before = f
	h.mu.Unlock()
}

func (h *hookRunner) upCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ups
}

// verbs is each container's dry-run verbs, in order.
func (h *hookRunner) verbs() map[string][]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	v := map[string][]string{}
	for _, out := range h.dry {
		for _, l := range strings.Split(out, "\n") {
			if m := dryLineRE.FindStringSubmatch(l); m != nil {
				v[m[1]] = append(v[m[1]], m[2])
			}
		}
	}
	return v
}

// The stack's services the tests make, each as the stack names it, on the
// container port its entry's probe asks.
type realSvc struct {
	port    int
	dbfiles []string
	env     map[string]string
}

var realSvcs = map[string]realSvc{
	"sonarr":   {port: 8989, dbfiles: []string{"sonarr.db"}},
	"sonarr4k": {port: 8989, dbfiles: []string{"sonarr.db"}},
	"homepage": {port: 3000},
	"plex":     {port: 32400, dbfiles: stackRows["plex"].Files, env: map[string]string{"VERSION": "latest"}},
}

// The owner, group and mode the apps' files have before an update (their
// PUID's, as LinuxServer's init leaves them): a restore puts them back.
const realUID, realGID, realMode = 1000, 1000, 0o640

type realStack struct {
	t        *testing.T
	ctx      context.Context
	d        realDocker
	run      *hookRunner
	e        *Engine
	stackDir string
	appdata  string
	ref      string
	services []string
	ports    map[string]int
	env      map[string]map[string]string // extra compose environment per service
	top      string                       // extra top-level compose text
	more     map[string]string            // extra compose lines per service ("    key: value\n")
	extra    string                       // extra services' text, after the stack's own
	names    []string                     // other container names the test may make (removed by cleanup when they're its own)
	grace    string                       // each service's stop_grace_period (default 120s)
	img      map[string]string            // "v1", "v2", ... → image id
	state    string                       // the engine's state folder
	host     string                       // the scratch daemon's socket
	mu       sync.Mutex
	lines    []string
}

// newEngine is an engine on the stack's folders, as the server's next start
// makes one: nothing of an earlier engine's but what's on disk.
func (r *realStack) newEngine() *Engine {
	if realProber == nil {
		r.t.Fatal("the real prober isn't set (realprober_test.go's init sets system.HTTP)")
	}
	e := New(r.stackDir, r.state, r.run, realProber)
	e.Poll, e.HealthTimeout = 200*time.Millisecond, 8*time.Second
	e.Reg = scratchRegistry{sock: strings.TrimPrefix(r.host, "unix://")}
	e.Log = func(_, line string) {
		r.mu.Lock()
		r.lines = append(r.lines, line)
		r.mu.Unlock()
	}
	return e
}

// killedAt runs the update on the engine until match first sees a command
// it runs: the engine stops there for good, as one killed mid-command
// would, and partial does part of what that command would do. r.e is then a
// new engine on the same folders (the next start's), with a runner of its
// own, whose Recover finds the op still running. The killed engine is let go
// only when the test ends, and every command it tries then fails. partial
// runs on the test's own goroutine, so a helper of its that fails the test
// says why in its own words (on the engine's goroutine, its t.Fatal ended
// that goroutine, and the test read it as the update ending early).
func (r *realStack) killedAt(entry string, match func(args []string) bool, partial func(args []string)) Op {
	r.t.Helper()
	s := stateOf(r.t, r.e, entry)
	return r.killedDuring(func(a *Engine, started func(string)) {
		a.Update(r.ctx, entry, s.Running, s.Candidate, Root, started)
	}, match, partial)
}

// killedApplyAt is killedAt for an apply-settings op (step 1.2b).
func (r *realStack) killedApplyAt(entry string, match func(args []string) bool, partial func(args []string)) Op {
	r.t.Helper()
	return r.killedDuring(func(a *Engine, started func(string)) {
		a.ApplySettings(r.ctx, entry, Root, started)
	}, match, partial)
}

// killedDuring is killedAt's engine and kill, around the op start runs.
func (r *realStack) killedDuring(start func(a *Engine, started func(string)), match func(args []string) bool, partial func(args []string)) Op {
	r.t.Helper()
	killed, hold, done := make(chan []string, 1), make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	fired, dead := false, false
	r.run.setBefore(func(args []string) error {
		mu.Lock()
		if dead {
			mu.Unlock()
			return errors.New("killed")
		}
		if fired || !match(args) {
			mu.Unlock()
			return nil
		}
		fired = true
		mu.Unlock()
		killed <- args
		<-hold
		return errors.New("killed")
	})
	opID := make(chan string, 1)
	a := r.e
	go func() {
		defer close(done)
		start(a, func(id string) { opID <- id })
	}()
	r.t.Cleanup(func() {
		mu.Lock()
		dead = true
		mu.Unlock()
		close(hold)
		select {
		case <-done:
		case <-time.After(time.Minute):
			r.t.Error("the killed engine didn't end")
		}
	})
	select {
	case args := <-killed:
		partial(args)
	case <-done:
		r.t.Fatal("the op ended before the command it's killed at")
	case <-time.After(2 * time.Minute):
		r.t.Fatal("the op never ran the command it's killed at")
	}
	r.run = &hookRunner{realDocker: r.d}
	r.e = r.newEngine()
	return r.op(<-opID)
}

type realOpts struct {
	services []string
	images   map[string][]string // "v1", "v2", ... → their env
	shell    map[string]bool     // images built with a shell and caddy (shellDockerfile)
	ref      string              // the reference compose names (default the stack's local latest tag)
	appdata  string              // where APPDATA is (default a temp dir)
	grace    string              // each service's stop_grace_period (default 120s)
	state    string              // the engine's StateDir (default a temp dir)
	fuse     string              // a service's settings folder, or a folder in it ("plex/Library"), made a bindfs mount
	volume   string              // a VOLUME each image declares ("" for none)
}

func scratchHost(t *testing.T) realDocker {
	t.Helper()
	host := scratchDaemon(t) // skips with no scratch daemon named
	if os.Getuid() != 0 {
		// Under STORE_REAL_ALL a run that isn't root fails rather than
		// passing with every scenario skipped (PR #47's review).
		needs(t, "rule 9 wants the project root's: run as root")
	}
	// Registered first, so it runs last, once every container is gone: the
	// images the test built or pulled, even one made before its stack.
	d := realDocker{host: host, buildxDir: t.TempDir()}
	t.Cleanup(func() { removeOurImages(context.Background(), d) })
	return d
}

// stackSeq numbers this run's stack folders.
var stackSeq atomic.Int64

// needs skips a scenario its environment can't give (a mount), unless
// STORE_REAL_ALL says every scenario must run.
func needs(t *testing.T, format string, args ...any) {
	t.Helper()
	if os.Getenv("STORE_REAL_ALL") != "" {
		t.Fatalf(format, args...)
	}
	t.Skipf(format, args...)
}

func newReal(t *testing.T, o realOpts) *realStack {
	t.Helper()
	d := scratchHost(t)
	if o.appdata == "" {
		o.appdata = filepath.Join(t.TempDir(), "appdata")
	}
	if o.state == "" {
		o.state = t.TempDir()
	}
	if o.grace == "" {
		o.grace = "120s"
	}
	// The stack's folder names its compose project: one of this run's own,
	// so compose down there takes nothing of another project's.
	stackDir := filepath.Join(t.TempDir(), fmt.Sprintf("aurora-store-test-%s-%d", testRun, stackSeq.Add(1)))
	must(t, os.Mkdir(stackDir, 0o700))
	r := &realStack{t: t, ctx: context.Background(), d: d, stackDir: stackDir,
		appdata: o.appdata, ref: o.ref, services: o.services, ports: map[string]int{},
		env: map[string]map[string]string{}, img: map[string]string{}, grace: o.grace}
	if r.ref == "" {
		r.ref = r.localRef("latest")
	}
	r.run = &hookRunner{realDocker: r.d}
	r.freeNames(r.services...)
	t.Cleanup(r.cleanup)
	ctxDir := fakeAppDir(t)
	for name, env := range o.images {
		df := filepath.Join(t.TempDir(), "Dockerfile")
		body := dockerfileWith(o.volume, env...)
		if o.shell[name] {
			body = shellDockerfile(env...)
		}
		must(t, os.WriteFile(df, []byte(body), 0o644))
		tag := r.localRef(name)
		d.build(t, "-q", "--label", testLabel(), "-f", df, "-t", tag, ctxDir)
		r.img[name] = r.sh("image", "inspect", "--format", "{{.Id}}", tag)
	}
	if id, ok := r.img["v1"]; ok {
		r.sh("tag", id, r.ref)
	}
	env := "APPDATA=" + r.appdata + "\nDATA_ROOT=/data\nDOMAIN=example.com\nPUID=1000\nPGID=1000\nSTACK_TZ=America/Indiana/Indianapolis\n"
	must(t, os.WriteFile(filepath.Join(r.stackDir, ".env"), []byte(env), 0o640))
	for _, svc := range r.services {
		dir := filepath.Join(r.appdata, svc)
		if o.fuse == svc || strings.HasPrefix(o.fuse, svc+"/") {
			at := filepath.Join(r.appdata, o.fuse)
			src := filepath.Join(t.TempDir(), "fuse-src")
			must(t, os.MkdirAll(src, 0o755))
			must(t, os.MkdirAll(at, 0o755))
			if _, err := exec.LookPath("bindfs"); err != nil {
				needs(t, "bindfs isn't installed")
			}
			if out, err := exec.Command("bindfs", "-o", "allow_other", src, at).CombinedOutput(); err != nil {
				needs(t, "bindfs couldn't mount: %v %s", err, out)
			}
			t.Cleanup(func() {
				// The containers first: one with the mount as its /config
				// keeps it busy (r.cleanup runs again later, finding none).
				r.cleanup()
				if out, err := exec.Command("fusermount", "-u", at).CombinedOutput(); err != nil {
					t.Errorf("unmounting %s: %v %s", at, err, out)
				}
			})
		}
		must(t, os.MkdirAll(dir, 0o755))
		if strings.HasPrefix(svc, "sonarr") {
			r.put(svc, "config.xml", "<Config/>")
		}
		r.ports[svc] = freePort(t)
	}
	if len(r.services) > 0 {
		r.writeCompose()
		r.compose("up", "-d")
	}
	r.state, r.host = o.state, d.host
	r.e = r.newEngine()
	for _, svc := range r.services {
		r.answers(svc)
		for _, f := range realSvcs[svc].dbfiles {
			r.own(svc, f)
			r.own(svc, f+"-shm")
		}
	}
	return r
}

func (r *realStack) localRef(tag string) string {
	return "localhost/" + filepath.Base(r.stackDir) + "/fakeapp:" + tag
}

// newPair is the Sonarr pair on v1, with a v2 that answers (or fails, its
// fail marker written in both folders) and writes a -wal file.
func newPair(t *testing.T, failNew bool) *realStack {
	r := newReal(t, realOpts{services: []string{"sonarr", "sonarr4k"},
		images: map[string][]string{"v1": {"APPV=1"}, "v2": {"APPV=2", "WAL=1"}}})
	if failNew {
		r.both("fail-2", "")
	}
	r.pend("sonarr", "v2")
	return r
}

func (r *realStack) sh(args ...string) string {
	r.t.Helper()
	out, err := r.d.Output(r.ctx, "docker", args...)
	if err != nil {
		r.t.Fatalf("docker %v: %v", args, err)
	}
	return strings.TrimSpace(out)
}

func (r *realStack) compose(args ...string) {
	r.t.Helper()
	full := append([]string{"compose", "--project-directory", r.stackDir, "-f", filepath.Join(r.stackDir, "docker-compose.yml")}, args...)
	if out, err := r.d.Run(r.ctx, "docker", full...); err != nil {
		r.t.Fatalf("docker %v: %v\n%s", full, err, out)
	}
}

func (r *realStack) writeCompose() {
	r.t.Helper()
	var b strings.Builder
	b.WriteString("services:\n")
	for _, svc := range r.services {
		s := realSvcs[svc]
		env := map[string]string{"PORT": fmt.Sprint(s.port), "DBFILES": strings.Join(s.dbfiles, "|")}
		for k, v := range s.env {
			env[k] = v
		}
		for k, v := range r.env[svc] {
			env[k] = v
		}
		keys := make([]string, 0, len(env))
		for k := range env {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		fmt.Fprintf(&b, "  %s:\n    image: %s\n    container_name: %s\n    environment:\n", svc, r.ref, svc)
		for _, k := range keys {
			fmt.Fprintf(&b, "      %s: %q\n", k, env[k])
		}
		fmt.Fprintf(&b, "    ports: [\"127.0.0.1:%d:%d\"]\n    volumes: [%q]\n", r.ports[svc], s.port, filepath.Join(r.appdata, svc)+":/config")
		fmt.Fprintf(&b, "    stop_grace_period: %s\n", r.grace) // the fake app stops at once, unless slowstop holds it
		b.WriteString(r.more[svc])
	}
	b.WriteString(r.extra)
	b.WriteString(r.top)
	must(r.t, os.WriteFile(filepath.Join(r.stackDir, "docker-compose.yml"), []byte(b.String()), 0o644))
}

// netChange is a project-level change no service's hash holds: the default
// network's labels. A compose run for some of the project's services warns
// about it, which the dry-run guard refuses.
const netChange = "networks:\n  default:\n    labels: {changed-by-hand: \"1\"}\n"

func (r *realStack) answers(svc string) {
	r.t.Helper()
	ent, ok, err := r.e.Entry(r.entryOf(svc))
	if err != nil || !ok {
		r.t.Fatalf("%s's entry: %v", svc, err)
	}
	if err := r.e.waitEntry(r.ctx, ent, svc); err != nil {
		r.t.Fatalf("%s didn't answer: %v", svc, err)
	}
}

func (r *realStack) entryOf(svc string) string {
	if svc == "sonarr4k" {
		return "sonarr"
	}
	return svc
}

func (r *realStack) path(svc, rel string) string { return filepath.Join(r.appdata, svc, rel) }

// put writes a file into a settings folder as its app's user would own it.
func (r *realStack) put(svc, rel, body string) {
	r.t.Helper()
	p := r.path(svc, rel)
	must(r.t, os.MkdirAll(filepath.Dir(p), 0o755))
	must(r.t, os.WriteFile(p, []byte(body), realMode))
	r.own(svc, rel)
}

func (r *realStack) own(svc, rel string) {
	r.t.Helper()
	p := r.path(svc, rel)
	if _, err := os.Lstat(p); err != nil {
		return
	}
	must(r.t, os.Chown(p, realUID, realGID))
	must(r.t, os.Chmod(p, realMode))
}

// both writes a marker into each of the pair's folders.
func (r *realStack) both(rel, body string) {
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		must(r.t, os.WriteFile(r.path(svc, rel), []byte(body), 0o644))
	}
}

func (r *realStack) unboth(rel string) {
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		must(r.t, os.Remove(r.path(svc, rel)))
	}
}

// pend records the update a check would have found: the entry running v1,
// its candidate the image named.
func (r *realStack) pend(entry, candidate string) {
	r.t.Helper()
	ent, ok, err := r.e.Entry(entry)
	if err != nil || !ok {
		r.t.Fatalf("%s: %v", entry, err)
	}
	ref := candidateTag(entry)
	must(r.t, checkScratchCandidates(r.ctx, r.d, ref))
	r.sh("tag", r.img[candidate], ref)
	must(r.t, r.e.writeUpdates(Updates{Checked: time.Now(), Asked: "person", Entries: []EntryState{{
		Name: entry, Group: ent.Group, Services: ent.Services, State: StateUpdate, Reason: ReasonNewImage,
		Ref: r.ref, Running: r.img["v1"], Candidate: r.img[candidate]}}}))
}

// checkScratchCandidates protects the Store's shared candidate tag names.
// The filter names either one tag the fixture will set or the whole repository
// that the real nightly clean-up sweeps. A failed lookup also stops mutation.
func checkScratchCandidates(ctx context.Context, d outputter, filter string) error {
	out, err := d.Output(ctx, "docker", "image", "ls", "--format", "{{.Tag}}", filter)
	if err != nil {
		return fmt.Errorf("list scratch candidates (%s): %w", filter, err)
	}
	for _, tag := range strings.Fields(out) {
		if !catalogTagRE.MatchString(tag) {
			continue
		}
		ref := candidateTag(tag)
		label, err := d.Output(ctx, "docker", "image", "inspect", "--format", `{{index .Config.Labels "aurora-store-test"}}`, ref)
		if err != nil {
			return fmt.Errorf("inspect scratch candidate %s: %w", ref, err)
		}
		if strings.TrimSpace(label) != testRun {
			return fmt.Errorf("scratch candidate %s belongs to another run or user", ref)
		}
	}
	return nil
}

func (r *realStack) nightlyCheck() error {
	// Check scans every known entry and sweeps candidates for missing entries.
	// The scratch fixture must own every candidate and every container scanned.
	if err := checkScratchCandidates(r.ctx, r.d, candidateRepo); err != nil {
		return err
	}
	entries, err := r.e.Entries()
	if err != nil {
		return err
	}
	containers := strings.Fields(r.sh("ps", "-a", "--format", "{{.Names}}"))
	for _, ent := range entries {
		for _, svc := range ent.Services {
			if slices.Contains(containers, svc) && !r.ours(r.ctx, svc) {
				return fmt.Errorf("scratch container %s belongs to another project", svc)
			}
		}
	}
	return r.e.NightlyCheck(r.ctx)
}

func (r *realStack) update(entry string) (Op, error) {
	s := stateOf(r.t, r.e, entry)
	return r.e.Update(r.ctx, entry, s.Running, s.Candidate, Root, nil)
}

func (r *realStack) recover() {
	r.t.Helper()
	if errs := r.e.Recover(r.ctx); len(errs) != 0 {
		r.t.Fatalf("recover: %v", errs)
	}
}

func (r *realStack) op(id string) Op {
	r.t.Helper()
	op, ok, err := r.e.OpByID(id)
	if err != nil || !ok {
		r.t.Fatalf("op %s: %v %v", id, ok, err)
	}
	return op
}

func (r *realStack) live(svc string) (liveContainer, bool) {
	r.t.Helper()
	c, ok, err := r.e.live(r.ctx, svc)
	if err != nil {
		r.t.Fatal(err)
	}
	return c, ok
}

// runs says svc runs the image named.
func (r *realStack) runs(svc, image string) {
	r.t.Helper()
	c, ok := r.live(svc)
	if !ok || c.Image != r.img[image] || !c.Running {
		r.t.Errorf("%s: there %v, runs %s (%v), want %s", svc, ok, c.Image, c.Running, image)
	}
}

// tagNames says ref names the image named.
func (r *realStack) tagNames(ref, image string) {
	r.t.Helper()
	id, ok, err := r.e.imageID(r.ctx, ref)
	if err != nil || !ok || id != r.img[image] {
		r.t.Errorf("%s names %s (%v %v), want %s", ref, id, ok, err, image)
	}
}

// waitMigrated waits for the app's start to write its database.
func (r *realStack) waitMigrated(svc, want string) {
	r.t.Helper()
	for range 100 {
		if b, err := os.ReadFile(r.path(svc, "sonarr.db")); err == nil && string(b) == want {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	r.t.Fatalf("%s's database never read %q", svc, want)
}

func (r *realStack) read(svc, rel string) string {
	b, err := os.ReadFile(r.path(svc, rel))
	if err != nil {
		return "(" + err.Error() + ")"
	}
	return string(b)
}

// restored says a file holds body with the owner, group and mode it had
// before the update.
func (r *realStack) restored(svc, rel, body string) {
	r.t.Helper()
	if got := r.read(svc, rel); got != body {
		r.t.Errorf("%s's %s holds %q, want %q", svc, rel, got, body)
		return
	}
	st, err := os.Stat(r.path(svc, rel))
	must(r.t, err)
	sys := st.Sys().(*syscall.Stat_t)
	if sys.Uid != realUID || sys.Gid != realGID || st.Mode().Perm() != realMode {
		r.t.Errorf("%s's %s: %d:%d %o, want %d:%d %o", svc, rel, sys.Uid, sys.Gid, st.Mode().Perm(), realUID, realGID, realMode)
	}
}

// putBackPair says the pair is back on v1 with its databases restored (the
// -shm v2 rewrote among them: a side file judged on its own, whatever its
// main file's comparison said) and what v2 wrote set aside (the -wal file it
// made among them).
func (r *realStack) putBackPair(op Op) {
	r.t.Helper()
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		r.runs(svc, "v1")
		r.restored(svc, "sonarr.db", "migrated by 1")
		r.restored(svc, "sonarr.db-shm", "shm of 1")
		if _, err := os.Lstat(r.path(svc, "sonarr.db-wal")); err == nil {
			r.t.Errorf("%s: the -wal file v2 made is still in place", svc)
		}
	}
	r.tagNames(r.ref, "v1")
}

// writeSince and sinceKept are update_test.go's, on the real stack: what the
// old version writes to a copied file (config.xml, which the fake app never
// touches) after the first restore stays, so recover restored nothing again.
func (r *realStack) writeSince() {
	r.t.Helper()
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		r.put(svc, "config.xml", writtenSince)
	}
}

func (r *realStack) sinceKept() {
	r.t.Helper()
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		if got := r.read(svc, "config.xml"); got != writtenSince {
			r.t.Errorf("%s's config.xml holds %q: it was restored again", svc, got)
		}
	}
}

func (r *realStack) logged(sub string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, l := range r.lines {
		if strings.Contains(l, sub) {
			return true
		}
	}
	return false
}

// freeNames fails the test when a container already has one of the names
// it makes containers under (compose's container_name): its cleanup removes
// only containers of its own projects, so a name taken by anything else
// would be left alone and the test would run against it.
func (r *realStack) freeNames(names ...string) {
	r.t.Helper()
	if len(names) == 0 {
		return
	}
	containers := strings.Fields(r.sh("ps", "-a", "--format", "{{.Names}}"))
	for _, n := range names {
		if slices.Contains(containers, n) {
			r.t.Fatalf("a container named %s is already on the scratch daemon; remove it (this test makes its own of that name)", n)
		}
	}
}

// ours says whether the container named n was made by one of this test's
// compose projects (its working directory in the test's stack folder: the
// stack's own, or a Store app's under apps/).
func (r *realStack) ours(ctx context.Context, n string) bool {
	out, err := r.d.Output(ctx, "docker", "inspect", "--type", "container", "--format",
		`{{index .Config.Labels "com.docker.compose.project.working_dir"}}`, n)
	wd := strings.TrimSpace(out)
	return err == nil && (wd == r.stackDir || strings.HasPrefix(wd, r.stackDir+string(filepath.Separator)))
}

// cleanup removes the stack's containers (its own project's, with their
// anonymous volumes: compose down -v takes no named volume of the stack's,
// which declares none), any other container of its own projects under a
// name it uses, the anonymous volumes those containers had, and then the
// images this run built.
func (r *realStack) cleanup() {
	ctx := context.Background()
	names := append(slices.Clone(r.services), r.names...)
	// Read before the containers go: an anonymous volume a recreate carried
	// over is mounted by its name in the container compose made in its
	// place, and neither docker rm -v nor compose down -v takes it then.
	var vols []string
	for _, n := range names {
		if !r.ours(ctx, n) {
			continue
		}
		out, _ := r.d.Output(ctx, "docker", "inspect", "--type", "container", "--format",
			`{{range .Mounts}}{{if eq .Type "volume"}}{{.Name}}{{"\n"}}{{end}}{{end}}`, n)
		for _, v := range strings.Fields(out) {
			if anonNameRE.MatchString(v) {
				vols = append(vols, v)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(r.stackDir, "docker-compose.yml")); err == nil {
		r.d.cmd(ctx, "docker", "compose", "--project-directory", r.stackDir, "-f", filepath.Join(r.stackDir, "docker-compose.yml"), "down", "-v").Run()
	}
	for _, n := range names {
		if r.ours(ctx, n) {
			r.d.cmd(ctx, "docker", "rm", "-f", "-v", n).Run()
		}
	}
	for _, v := range vols {
		r.d.cmd(ctx, "docker", "volume", "rm", v).Run() // never forced: one still in use stays
	}
	removeOurImages(ctx, r.d)
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// ---- an update that passes, and one put back ----

func TestARealUpdateThatAnswers(t *testing.T) {
	r := newPair(t, false)
	op, err := r.update("sonarr")
	if err != nil || op.State != "done" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		r.runs(svc, "v2")
		if got := r.read(svc, "sonarr.db"); got != "migrated by 2" {
			t.Errorf("%s's database: %q", svc, got)
		}
		if got := read(t, r.e.copyPath(&op, svc, "sonarr.db")); got != "migrated by 1" {
			t.Errorf("%s's copy: %q", svc, got)
		}
	}
	r.tagNames(r.ref, "v2")
	r.tagNames(op.Update.Rollback, "v1")
	r.tagNames(candidateTag("sonarr"), "v2") // the running image now: the next check takes it off
	if s := stateOf(t, r.e, "sonarr"); s.State != StateCurrent || s.Running != r.img["v2"] {
		t.Errorf("the list: %+v", s)
	}
	// Rule 7, a week on: the rollback tag goes, and with it the image it
	// alone held, and the database copies; the app's own files stay.
	r.sh("image", "rm", r.localRef("v1"))
	r.e.Now = func() time.Time { return op.Ended.Add(8 * 24 * time.Hour) }
	must(t, r.e.cleanOldUpdates(r.ctx))
	if out, err := r.d.Output(r.ctx, "docker", "image", "inspect", r.img["v1"]); err == nil {
		t.Errorf("the old image stays: %.200s", out)
	}
	if _, err := os.Stat(filepath.Join(r.e.opDir(op.ID), "copies")); err == nil {
		t.Error("the database copies stay")
	}
	r.runs("sonarr", "v2")
	if got := r.read("sonarr", "sonarr.db"); got != "migrated by 2" {
		t.Errorf("sonarr's database: %q", got)
	}
}

func TestARealUpdateThatDoesntAnswerIsPutBack(t *testing.T) {
	r := newPair(t, true)
	op, err := r.update("sonarr")
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	r.putBackPair(op)
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		if got := r.read(svc, "sonarr.db"+setAsideMark+op.ID); got != "migrated by 2" {
			t.Errorf("v2's database, set aside: %q", got)
		}
		if got := r.read(svc, "sonarr.db-wal"+setAsideMark+op.ID); got != "wal of 2" {
			t.Errorf("v2's -wal file, set aside: %q", got)
		}
	}
	if s := stateOf(t, r.e, "sonarr"); s.State != StateFailed || s.Failed == "" {
		t.Errorf("the list: %+v", s)
	}
	if err := r.e.ready(); err != nil {
		t.Errorf("the Store is locked: %v", err)
	}
}

// "Try again" on the candidate that failed, once it answers: the failed
// last time mark goes.
func TestARealTryAgainThatSucceeds(t *testing.T) {
	r := newPair(t, true)
	if op, _ := r.update("sonarr"); op.State != "rolled_back" {
		t.Fatalf("%s", op.State)
	}
	r.unboth("fail-2")
	op, err := r.update("sonarr")
	if err != nil || op.State != "done" {
		t.Fatalf("try again: %v (%s)", err, op.State)
	}
	r.runs("sonarr", "v2")
	r.runs("sonarr4k", "v2")
	r.tagNames(r.ref, "v2")
	if s := stateOf(t, r.e, "sonarr"); s.State != StateCurrent || s.Failed != "" {
		t.Errorf("the list: %+v", s)
	}
}

// The update check through a registry (registry:2, a multi-platform index
// pushed with buildx), then the update it found.
func TestARealCheckThroughARegistryThenAnUpdate(t *testing.T) {
	d := scratchHost(t)
	reg := d.testRegistry(t)
	repo := reg + "/aurora-store-test-" + testRun + "/fakeapp"
	ref := repo + ":latest"
	run := func(args ...string) {
		t.Helper()
		if out, err := d.cmd(context.Background(), "docker", args...).CombinedOutput(); err != nil {
			t.Fatalf("docker %v: %v\n%s", args, err, out)
		}
	}
	push := func(tag string, env ...string) {
		t.Helper()
		df := filepath.Join(t.TempDir(), "Dockerfile")
		must(t, os.WriteFile(df, []byte(dockerfile(env...)), 0o644))
		d.build(t, "-q", "--label", testLabel(), "--platform", "linux/amd64,linux/arm64", "--push", "-f", df, "-t", tag, fakeAppDir(t))
	}
	// The stack is made on what the registry names, pulled.
	push(ref, "APPV=1")
	run("pull", "-q", ref)
	r := newReal(t, realOpts{services: []string{"sonarr", "sonarr4k"}, ref: ref})
	r.img["v1"] = r.sh("image", "inspect", "--format", "{{.Id}}", ref)
	// Give the daemon an unrelated candidate. The check must leave it in place
	// and stop before the engine's sweep can remove it.
	foreignTag := candidateTag("foreign-" + testRun)
	df := filepath.Join(t.TempDir(), "Dockerfile")
	must(t, os.WriteFile(df, []byte(dockerfile("APPV=foreign-"+testRun)), 0o644))
	d.build(t, "-q", "-f", df, "-t", foreignTag, fakeAppDir(t))
	foreignID := r.sh("image", "inspect", "--format", "{{.Id}}", foreignTag)
	removeForeign := func() {
		ctx := context.Background()
		id, err := d.Output(ctx, "docker", "image", "inspect", "--format", "{{.Id}}", foreignTag)
		if err == nil && strings.TrimSpace(id) == foreignID {
			d.cmd(ctx, "docker", "image", "rm", foreignTag).Run()
		}
	}
	t.Cleanup(removeForeign)
	if err := r.nightlyCheck(); err == nil || !strings.Contains(err.Error(), foreignTag) {
		t.Fatalf("check with a foreign candidate: %v", err)
	}
	if id := r.sh("image", "inspect", "--format", "{{.Id}}", foreignTag); id != foreignID {
		t.Fatalf("foreign candidate %s changed from %s to %s", foreignTag, foreignID, id)
	}
	removeForeign()
	// Change only the registry index, retaining the runnable manifests.
	// The next real release below must still be offered and applied.
	run("buildx", "imagetools", "create", "--annotation", "index:org.opencontainers.image.description=metadata-only", "-t", ref, ref)
	index, err := r.e.Reg.Digest(r.ctx, ref)
	if err != nil || index == r.img["v1"] {
		t.Fatalf("expected a distinct index: %s %v", index, err)
	}
	if err := r.nightlyCheck(); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, r.e, "sonarr"); s.State != StateCurrent || s.EquivalentIndex != index || s.Candidate != "" {
		t.Fatalf("index-only change: %+v", s)
	}
	r.tagNames(ref, "v1")
	r.runs("sonarr", "v1")
	r.runs("sonarr4k", "v1")
	// A new version reaches the registry alone: buildx's push through the
	// daemon would also move the local tag (and on the containerd store the
	// image it named would go), so v2 is pushed under a tag of its own,
	// named latest in the registry only, and its local tag removed, so the
	// check pulls it.
	push(repo+":v2", "APPV=2")
	run("buildx", "imagetools", "create", "-t", ref, repo+":v2")
	run("image", "rm", repo+":v2")
	if err := r.nightlyCheck(); err != nil {
		t.Fatalf("check: %v", err)
	}
	s := stateOf(t, r.e, "sonarr")
	if s.State != StateUpdate || s.Running != r.img["v1"] || s.Candidate == "" || !strings.HasPrefix(s.Digest, "sha256:") {
		t.Fatalf("the check found %+v", s)
	}
	r.img["v2"] = s.Candidate
	op, err := r.update("sonarr")
	if err != nil || op.State != "done" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	r.runs("sonarr", "v2")
	r.runs("sonarr4k", "v2")
	r.tagNames(ref, "v2")
	if err := r.nightlyCheck(); err != nil {
		t.Fatalf("check again: %v", err)
	}
	if s := stateOf(t, r.e, "sonarr"); s.State != StateCurrent {
		t.Errorf("after the update the check finds %+v", s)
	}
}

// An entry that reads current only after a download (its compose files
// name another reference to the image it runs) isn't downloaded again by
// the next check: the reference the first pulled stays in the image store
// (PR #42's review 6 asked).
func TestARealCurrentEntryIsDownloadedOnce(t *testing.T) {
	d := scratchHost(t)
	reg := d.testRegistry(t)
	run := func(args ...string) {
		t.Helper()
		if out, err := d.cmd(context.Background(), "docker", args...).CombinedOutput(); err != nil {
			t.Fatalf("docker %v: %v\n%s", args, err, out)
		}
	}
	repo := reg + "/aurora-store-test-" + testRun + "/"
	a, b := repo+"current:latest", repo+"current-other:latest"
	df := filepath.Join(t.TempDir(), "Dockerfile")
	must(t, os.WriteFile(df, []byte(dockerfile("APPV=1")), 0o644))
	d.build(t, "-q", "--label", testLabel(), "--platform", "linux/amd64,linux/arm64", "--push", "-f", df, "-t", a, fakeAppDir(t))
	run("buildx", "imagetools", "create", "-t", b, a)
	run("pull", "-q", a)
	r := newReal(t, realOpts{services: []string{"sonarr", "sonarr4k"}, ref: a})
	r.img["v1"] = r.sh("image", "inspect", "--format", "{{.Id}}", a)
	r.ref = b
	r.writeCompose()
	pulls := 0
	r.run.setBefore(func(args []string) error {
		if len(args) > 0 && args[0] == "pull" {
			pulls++
		}
		return nil
	})
	for i := 1; i <= 2; i++ {
		if err := r.nightlyCheck(); err != nil {
			t.Fatalf("check %d: %v", i, err)
		}
		if s := stateOf(t, r.e, "sonarr"); s.State != StateCurrent {
			t.Fatalf("check %d: %+v", i, s)
		}
	}
	if pulls > 1 {
		t.Errorf("downloaded %d times", pulls)
	}
}

// ---- crashes and stops, put back by recover ----

func TestARealCrashAtEachPhaseIsPutBackByRecover(t *testing.T) {
	cases := []struct {
		entry  string
		phases []string
	}{
		{"sonarr", []string{phaseTagged, phaseStopping, phaseCopying, phaseRecreating, phaseProbing}},
		{"homepage", []string{phaseTagged, phaseRecreating, phaseProbing}}, // copies nothing
	}
	for _, c := range cases {
		for i, phase := range c.phases {
			// The crash comes as the phase is entered, before it's saved
			// (setPhase; TestAPhaseCrashComesBeforeItsPhaseIsSaved pins it):
			// "before stopping" leaves the record at tagged. The mid-command
			// kills are the TestARealEngineKilled* tests.
			saved := ""
			if i > 0 {
				saved = c.phases[i-1]
			}
			t.Run(c.entry+"/before "+phase, func(t *testing.T) {
				var r *realStack
				if c.entry == "sonarr" {
					r = newPair(t, false)
				} else {
					r = newReal(t, realOpts{services: []string{"homepage"},
						images: map[string][]string{"v1": {"APPV=1"}, "v2": {"APPV=2"}}})
					r.pend("homepage", "v2")
				}
				r.e.crash = func(step string) bool { return step == "phase "+phase }
				op, err := r.update(c.entry)
				if !errors.Is(err, errCrash) {
					t.Fatalf("update: %v", err)
				}
				r.e.crash = nil
				if got := r.op(op.ID); got.State != "running" || got.Update.Phase != saved {
					t.Fatalf("the crash leaves it %s at phase %q, want running at %q", got.State, got.Update.Phase, saved)
				}
				r.recover()
				if got := r.op(op.ID); got.State != "rolled_back" {
					t.Fatalf("recover ends it %s", got.State)
				}
				if c.entry == "sonarr" {
					r.putBackPair(op)
				} else {
					r.runs("homepage", "v1")
					r.tagNames(r.ref, "v1")
				}
				if s := stateOf(t, r.e, c.entry); s.State != StateUpdate {
					t.Errorf("a crash isn't a failure: %+v", s)
				}
			})
		}
	}
}

func TestARealStopDuringThePutBacksWaitIsFinishedByRecover(t *testing.T) {
	r := newPair(t, true)
	r.both("delay-1", "2s") // the old version takes 2 s to answer from now on
	first, _ := r.live("sonarr")
	stop := make(chan struct{})
	r.e.Stopping = stop
	watching, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	go func() {
		// Once the put-back has made the old containers again (another
		// container than the first, on v1), the engine stops: its probe
		// wait ends at once.
		for watching.Err() == nil {
			c, ok, _ := r.e.live(context.Background(), "sonarr")
			if ok && c.ID != first.ID && c.Image == r.img["v1"] && c.Running {
				close(stop)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	op, err := r.update("sonarr")
	cancel()
	if op.ID == "" {
		t.Fatalf("no op: %v", err)
	}
	if got := r.op(op.ID); got.State != "running" {
		t.Fatalf("the op is left for recover, not %s (%v)", got.State, err)
	}
	r.e.Stopping = nil
	r.recover()
	if got := r.op(op.ID); got.State != "rolled_back" {
		t.Fatalf("%s", got.State)
	}
	r.putBackPair(op)
}

// The old version doesn't answer either: rollback_failed, the Store locked;
// meanwhile the old version writes to its database. Once it's fixed, recover
// ends it without restoring again, so that write is kept.
func TestARealOldImageThatFailsIsFinishedByRecoverOnceFixed(t *testing.T) {
	r := newPair(t, true)
	r.e.crash = func(step string) bool {
		if step == "phase "+phaseTagged {
			r.both("fail-1", "")
		}
		return false
	}
	op, _ := r.update("sonarr")
	r.e.crash = nil
	if got := r.op(op.ID); got.State != "rollback_failed" {
		t.Fatalf("%s", got.State)
	}
	if err := r.e.ready(); err == nil {
		t.Error("no op starts while it's rollback_failed")
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		r.runs(svc, "v1")
		r.restored(svc, "sonarr.db", "migrated by 1")
		r.put(svc, "sonarr.db", "migrated by 1, then written since") // at its version: a restart keeps it
	}
	r.unboth("fail-1")
	r.recover()
	if got := r.op(op.ID); got.State != "rolled_back" {
		t.Fatalf("recover ends it %s", got.State)
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		r.runs(svc, "v1")
		r.restored(svc, "sonarr.db", "migrated by 1, then written since")
	}
	r.tagNames(r.ref, "v1")
}

// ---- refusals before anything changes ----

func (r *realStack) unchanged(op Op, err error, before map[string]liveContainer) {
	r.t.Helper()
	if err == nil || op.ID != "" {
		r.t.Fatalf("not refused: %v (op %q)", err, op.ID)
	}
	for svc, c := range before {
		now, ok := r.live(svc)
		if !ok || now.ID != c.ID || !now.Running {
			r.t.Errorf("%s changed: %+v", svc, now)
		}
	}
	r.tagNames(r.ref, "v1")
}

func (r *realStack) snapshot() map[string]liveContainer {
	m := map[string]liveContainer{}
	for _, svc := range r.services {
		m[svc], _ = r.live(svc)
	}
	return m
}

func TestARealAppNotAnsweringIsRefused(t *testing.T) {
	r := newPair(t, false)
	r.both("fail-1", "")
	before := r.snapshot()
	op, err := r.update("sonarr")
	r.unchanged(op, err, before)
	if err == nil || !strings.Contains(err.Error(), "isn't answering now") {
		t.Errorf("refused for %v", err)
	}
}

func TestARealLinkWhereADatabaseShouldBeIsRefused(t *testing.T) {
	r := newPair(t, false)
	secret := filepath.Join(t.TempDir(), "secret")
	must(t, os.WriteFile(secret, []byte("not the app's"), 0o600))
	must(t, os.Rename(r.path("sonarr4k", "sonarr.db"), r.path("sonarr4k", "sonarr.db.real")))
	must(t, os.Symlink(secret, r.path("sonarr4k", "sonarr.db")))
	before := r.snapshot()
	op, err := r.update("sonarr")
	r.unchanged(op, err, before)
	if !errors.Is(err, errNotPlain) {
		t.Errorf("refused for %v", err)
	}
	if got := read(t, secret); got != "not the app's" {
		t.Errorf("written through the link: %q", got)
	}
	if ents, _ := os.ReadDir(r.e.journalDir()); len(ents) != 0 {
		t.Errorf("the journal holds %d entries", len(ents))
	}
}

func TestARealPairSplitAcrossTwoImagesIsRefused(t *testing.T) {
	r := newPair(t, false)
	r.sh("tag", r.img["v2"], r.ref)
	r.compose("up", "-d", "--no-deps", "sonarr4k")
	r.sh("tag", r.img["v1"], r.ref)
	r.answers("sonarr4k")
	before := r.snapshot()
	// Asked with the list as it was: its ids are no longer both containers'.
	if op, err := r.update("sonarr"); err == nil || op.ID != "" || !strings.Contains(err.Error(), "changed since the list was shown") {
		t.Fatalf("not refused by its ids: %v", err)
	}
	// A check reads the pair split, and an update of it is refused.
	must(t, r.nightlyCheck())
	if s := stateOf(t, r.e, "sonarr"); s.State != StateSplit {
		t.Fatalf("the check read %+v", s)
	}
	if op, err := r.update("sonarr"); err == nil || op.ID != "" || !strings.Contains(err.Error(), "found no update") {
		t.Fatalf("a split pair wasn't refused: %v", err)
	}
	for svc, c := range before {
		if now, _ := r.live(svc); now.ID != c.ID {
			t.Errorf("%s changed", svc)
		}
	}
}

// A filesystem that refuses RENAME_NOREPLACE (a FUSE mount whose daemon
// has no rename flags, as bindfs on libfuse 2): refused before anything stops.
func TestARealFilesystemWithoutNoReplaceIsRefused(t *testing.T) {
	r := newReal(t, realOpts{services: []string{"sonarr", "sonarr4k"}, fuse: "sonarr4k",
		images: map[string][]string{"v1": {"APPV=1"}, "v2": {"APPV=2"}}})
	r.pend("sonarr", "v2")
	before := r.snapshot()
	op, err := r.update("sonarr")
	r.unchanged(op, err, before)
	if !errors.Is(err, errRename) {
		t.Errorf("refused for %v", err)
	}
}

// The same, with the filesystem mounted inside the settings folder, where
// Plex keeps its databases: every filesystem a listed file is on is checked.
func TestARealListedFileOnAMountWithoutNoReplaceIsRefused(t *testing.T) {
	r := newReal(t, realOpts{services: []string{"plex"}, fuse: "plex/Library",
		images: map[string][]string{"v1": {"APPV=1.40.0"}, "v2": {"APPV=1.41.0"}}})
	r.pend("plex", "v2")
	before := r.snapshot()
	op, err := r.update("plex")
	r.unchanged(op, err, before)
	if !errors.Is(err, errRename) {
		t.Errorf("refused for %v", err)
	}
}

// The journal and the settings folders on one filesystem with room for the
// copies but not for a restore too: refused before anything stops.
func TestARealFilesystemWithRoomForTheCopiesButNotARestoreIsRefused(t *testing.T) {
	scratchHost(t)
	mnt := t.TempDir()
	// Two 700 MiB databases (sparse): their copies need 1.4 GiB and 5 GiB
	// to spare, a restore too 2.8 GiB and 5 GiB, on 7 GiB.
	if out, err := exec.Command("mount", "-t", "tmpfs", "-o", "size=7g", "tmpfs", mnt).CombinedOutput(); err != nil {
		needs(t, "a tmpfs couldn't be mounted: %v %s", err, out)
	}
	t.Cleanup(func() { exec.Command("umount", "-l", mnt).Run() })
	r := newReal(t, realOpts{services: []string{"sonarr", "sonarr4k"}, appdata: filepath.Join(mnt, "appdata"),
		state: filepath.Join(mnt, "state"), images: map[string][]string{"v1": {"APPV=1"}, "v2": {"APPV=2"}}})
	r.pend("sonarr", "v2")
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		must(t, os.Truncate(r.path(svc, "sonarr.db"), 700<<20))
	}
	before := r.snapshot()
	op, err := r.update("sonarr")
	r.unchanged(op, err, before)
	if !errors.Is(err, errNoRoom) {
		t.Errorf("refused for %v", err)
	}
}

// A mount inside the settings folder (Plex's Library on another disk) that
// can't hold its listed files with 5 GiB left over: refused before anything
// stops, though the settings folder's and the journal's own filesystem has
// plenty (the plan's 1.2 lows, item 15: room was counted by the settings
// folder alone, and a full nested disk was found only mid-restore).
func TestARealListedFileOnAFullMountIsRefused(t *testing.T) {
	scratchHost(t)
	outer := t.TempDir()
	// The outer filesystem holds the journal and the settings folder, with
	// room to spare (a tmpfs's size is a limit, not memory taken), so only
	// the inner one can be short.
	if out, err := exec.Command("mount", "-t", "tmpfs", "-o", "size=64g", "tmpfs", outer).CombinedOutput(); err != nil {
		needs(t, "a tmpfs couldn't be mounted: %v %s", err, out)
	}
	t.Cleanup(func() { exec.Command("umount", "-l", outer).Run() })
	lib := filepath.Join(outer, "appdata", "plex", "Library")
	must(t, os.MkdirAll(lib, 0o755))
	if out, err := exec.Command("mount", "-t", "tmpfs", "-o", "size=5g", "tmpfs", lib).CombinedOutput(); err != nil {
		needs(t, "a tmpfs couldn't be mounted: %v %s", err, out)
	}
	t.Cleanup(func() { exec.Command("umount", "-l", lib).Run() })
	r := newReal(t, realOpts{services: []string{"plex"}, appdata: filepath.Join(outer, "appdata"),
		state: filepath.Join(outer, "state"), images: map[string][]string{"v1": {"APPV=1.40.0"}, "v2": {"APPV=1.41.0"}}})
	r.pend("plex", "v2")
	// Plex's library database, 100 MiB (sparse): with 5 GiB to spare it
	// doesn't fit on its 5 GiB disk.
	must(t, os.Truncate(r.path("plex", stackRows["plex"].Files[0]), 100<<20))
	before := r.snapshot()
	op, err := r.update("plex")
	r.unchanged(op, err, before)
	if !errors.Is(err, errNoRoom) {
		t.Errorf("refused for %v", err)
	}
}

// ---- a guard refusal ----

// A project-level change made after the check (the default network's
// labels): the dry-run guard refuses at rule 4.4, and the put-back's probe
// fails too, but the app ran its old image throughout, so it ends
// rolled_back with a warning and the Store isn't locked.
func TestARealGuardRefusalWhosePutBackProbeFails(t *testing.T) {
	r := newReal(t, realOpts{services: []string{"sonarr", "sonarr4k", "homepage"},
		images: map[string][]string{"v1": {"APPV=1"}, "v2": {"APPV=2"}}})
	r.pend("sonarr", "v2")
	before := r.snapshot()
	r.e.crash = func(step string) bool {
		if step == "phase "+phaseTagged {
			r.top = netChange
			r.writeCompose()
			r.both("fail-1", "")
		}
		return false
	}
	op, err := r.update("sonarr")
	r.e.crash = nil
	if err == nil || op.State != "rolled_back" || len(op.Warnings) == 0 {
		t.Fatalf("update: %v (%s, warnings %v)", err, op.State, op.Warnings)
	}
	if err := r.e.ready(); err != nil {
		t.Errorf("the Store is locked: %v", err)
	}
	if n := r.run.upCount(); n != 0 {
		t.Errorf("compose ran %d times", n)
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		if now, _ := r.live(svc); now.ID != before[svc].ID || now.Image != r.img["v1"] {
			t.Errorf("%s was touched", svc)
		}
	}
	r.tagNames(r.ref, "v1")
}

// An orphan container in the project (one of a service its compose files no
// longer name): compose's dry run warns, the guard refuses, and nothing is
// recreated.
func TestARealOrphanInTheProjectRefusesTheUpdate(t *testing.T) {
	r := newReal(t, realOpts{services: []string{"homepage"},
		images: map[string][]string{"v1": {"APPV=1"}, "v2": {"APPV=2"}}})
	r.pend("homepage", "v2")
	// Made by compose in the same project, from a file that names it alone
	// (one docker create labels by hand isn't one compose counts), and never
	// started: a stopped orphan warns as a running one does (5.8.1, Dec 7).
	project := r.sh("inspect", "--type", "container", "--format", `{{index .Config.Labels "com.docker.compose.project"}}`, "homepage")
	name := "zz-orphan-" + filepath.Base(r.stackDir)
	r.freeNames(name)
	extra := filepath.Join(t.TempDir(), "orphan.yml")
	must(t, os.WriteFile(extra, []byte(fmt.Sprintf("services:\n  zzorphan:\n    image: %s\n    container_name: %s\n", r.ref, name)), 0o644))
	r.sh("compose", "-p", project, "--project-directory", r.stackDir, "-f", extra, "up", "-d", "--no-start", "--pull=never", "zzorphan")
	t.Cleanup(func() { r.d.cmd(context.Background(), "docker", "rm", name).Run() })
	id := r.sh("inspect", "--type", "container", "--format", "{{.Id}}", "homepage")
	op, err := r.update("homepage")
	if err == nil || op.State != "rolled_back" || !strings.Contains(err.Error(), string(errGuard)) {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	if c, _ := r.live("homepage"); c.ID != id || !c.Running {
		t.Error("homepage was made again")
	}
	r.tagNames(r.ref, "v1")
}

// A project-level change made before recover: the put-back's guard refuses,
// nothing is made again, and the op ends rollback_failed; with the change
// undone, recover finishes it.
func TestARealProjectChangeBeforeRecoverIsRefusedByTheGuard(t *testing.T) {
	r := newReal(t, realOpts{services: []string{"sonarr", "sonarr4k", "homepage"},
		images: map[string][]string{"v1": {"APPV=1"}, "v2": {"APPV=2"}}})
	r.pend("sonarr", "v2")
	r.e.crash = func(step string) bool { return step == "phase "+phaseProbing }
	op, _ := r.update("sonarr")
	r.e.crash = nil
	r.top = netChange
	r.writeCompose()
	ups := r.run.upCount()
	r.e.Recover(r.ctx)
	if got := r.op(op.ID); got.State != "rollback_failed" {
		t.Fatalf("recover ends it %s", got.State)
	}
	if n := r.run.upCount(); n != ups {
		t.Errorf("compose ran %d more times", n-ups)
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		if c, _ := r.live(svc); c.Image != r.img["v2"] {
			t.Errorf("%s was made again: %s", svc, c.Image)
		}
	}
	r.top = ""
	r.writeCompose()
	r.recover()
	if got := r.op(op.ID); got.State != "rolled_back" {
		t.Fatalf("recover ends it %s", got.State)
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		r.runs(svc, "v1")
		r.restored(svc, "sonarr.db", "migrated by 1")
	}
}

// ---- the put-back's harder moments ----

// A container restarted while the copies are taken: put back, restoring
// nothing (the new version never ran).
func TestARealContainerStartedMidCopyIsPutBack(t *testing.T) {
	r := newPair(t, false)
	r.e.crash = func(step string) bool {
		if step == "phase "+phaseCopying {
			r.sh("start", "sonarr4k")
		}
		return false
	}
	op, err := r.update("sonarr")
	r.e.crash = nil
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		r.runs(svc, "v1")
		r.restored(svc, "sonarr.db", "migrated by 1")
	}
	if len(op.Update.SetAside) != 0 {
		t.Errorf("set aside %v", op.Update.SetAside)
	}
	if s := stateOf(t, r.e, "sonarr"); s.State != StateUpdate {
		t.Errorf("the list: %+v", s)
	}
}

// Someone's compose up during the copies makes sonarr4k from the moved tag,
// and v2 migrates its database before its copy is complete: the put-back
// starts nothing (Ronnie, Dec 7). Both containers are left stopped, nothing
// is restored, the reference still names v2 and the rollback tag v1, and a
// recover after does the same.
func TestARealNewVersionMadeMidCopyIsLeftStopped(t *testing.T) {
	r := newPair(t, false)
	r.e.crash = func(step string) bool {
		if step == "phase "+phaseCopying {
			r.compose("up", "-d", "--no-deps", "sonarr4k")
			r.waitMigrated("sonarr4k", "migrated by 2")
		}
		return false
	}
	op, err := r.update("sonarr")
	r.e.crash = nil
	if err == nil || op.State != "rollback_failed" || !op.Update.NewRan || op.Update.CopiesComplete {
		t.Fatalf("update: %v (%s, new_ran %v)", err, op.State, op.Update.NewRan)
	}
	check := func(when string) {
		t.Helper()
		for _, svc := range []string{"sonarr", "sonarr4k"} {
			if c, ok := r.live(svc); ok && c.Running {
				t.Errorf("%s: %s is running %s", when, svc, c.Image)
			}
		}
		if got := r.read("sonarr4k", "sonarr.db"); got != "migrated by 2" {
			t.Errorf("%s: sonarr4k's database holds %q", when, got)
		}
		got, _, _ := r.e.OpByID(op.ID)
		if got.State != "rollback_failed" || len(got.Update.SetAside) != 0 {
			t.Errorf("%s: %s, set aside %v", when, got.State, got.Update.SetAside)
		}
		r.tagNames(r.ref, "v2")
		r.tagNames(op.Update.Rollback, "v1")
	}
	check("the update")
	if !r.logged(newRanWords) || !r.logged("aurora-store abandon "+op.ID) {
		t.Error("the op's log doesn't say what happened and what to do")
	}
	r.e.RecoverNow(r.ctx)
	check("a recover")
}

// A restore that can't run (no room once v2 has run): rollback_failed with
// the containers left stopped; recover runs it again once there's room.
func TestARealRestoreThatFailsOnceIsRunAgainByRecover(t *testing.T) {
	r := newPair(t, true)
	var mu sync.Mutex
	noRoom := false
	r.run.setBefore(func(args []string) error {
		if isUp(args) {
			mu.Lock()
			noRoom = true
			mu.Unlock()
		}
		return nil
	})
	r.e.freeSpace = func(path string) (uint64, error) {
		mu.Lock()
		defer mu.Unlock()
		if noRoom && strings.HasPrefix(path, r.appdata) {
			return 0, nil
		}
		return 100 << 30, nil
	}
	op, _ := r.update("sonarr")
	r.run.setBefore(nil)
	if got := r.op(op.ID); got.State != "rollback_failed" {
		t.Fatalf("%s", got.State)
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		if c, _ := r.live(svc); c.Running {
			t.Errorf("%s runs on unrestored files", svc)
		}
	}
	mu.Lock()
	noRoom = false
	mu.Unlock()
	r.recover()
	if got := r.op(op.ID); got.State != "rolled_back" {
		t.Fatalf("recover ends it %s", got.State)
	}
	r.putBackPair(op)
}

// A container started between the restore and the recreate (here, just
// before the put-back tags the old image back): restored again.
func TestARealContainerStartedAfterTheRestoreIsRestoredAgain(t *testing.T) {
	r := newPair(t, true)
	var once sync.Once
	r.run.setBefore(func(args []string) error {
		if len(args) == 3 && args[0] == "tag" && strings.HasPrefix(args[1], "aurora-store/rollback:") && args[2] == r.ref {
			once.Do(func() { r.d.Run(r.ctx, "docker", "start", "sonarr") })
		}
		return nil
	})
	op, err := r.update("sonarr")
	r.run.setBefore(nil)
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	if !r.logged("restoring it again") {
		t.Error("the container started on the restored files wasn't restored again")
	}
	r.putBackPair(op)
}

// A container started after the put-back's last check of it, just before
// its removal: Docker refuses to remove it, and it's restored again.
func TestARealContainerStartedBeforeItsRemovalIsRestoredAgain(t *testing.T) {
	r := newPair(t, true)
	var once sync.Once
	r.run.setBefore(func(args []string) error {
		if slices.Equal(args, []string{"rm", "sonarr"}) {
			once.Do(func() { r.d.Run(r.ctx, "docker", "start", "sonarr") })
		}
		return nil
	})
	op, err := r.update("sonarr")
	r.run.setBefore(nil)
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	if !r.logged("restoring it again") {
		t.Error("not restored again")
	}
	r.putBackPair(op)
}

// Compose failing after the put-back removed the new containers: recover
// makes them, restoring nothing again.
func TestARealComposeFailingAfterARemovalIsFinishedByRecover(t *testing.T) {
	r := newPair(t, true)
	var mu sync.Mutex
	n := 0
	r.run.setBefore(func(args []string) error {
		if !isUp(args) {
			return nil
		}
		mu.Lock()
		defer mu.Unlock()
		if n++; n == 2 { // the put-back's
			return errors.New("compose failed")
		}
		return nil
	})
	op, _ := r.update("sonarr")
	r.run.setBefore(nil)
	got := r.op(op.ID)
	if got.State != "rollback_failed" {
		t.Fatalf("%s", got.State)
	}
	if _, ok := r.live("sonarr"); ok {
		t.Fatal("the stopped new container wasn't removed before compose")
	}
	aside := len(got.Update.SetAside)
	r.writeSince()
	r.recover()
	got = r.op(op.ID)
	if got.State != "rolled_back" || len(got.Update.SetAside) != aside {
		t.Fatalf("%s; set aside %d then %d", got.State, aside, len(got.Update.SetAside))
	}
	r.putBackPair(op)
	r.sinceKept()
}

// A crash between that removal and compose: the same.
func TestARealCrashBetweenARemovalAndComposeIsFinishedByRecover(t *testing.T) {
	r := newPair(t, true)
	r.e.crash = func(step string) bool { return step == "put back: compose" }
	op, err := r.update("sonarr")
	r.e.crash = nil
	if !errors.Is(err, errCrash) {
		t.Fatalf("update: %v", err)
	}
	got := r.op(op.ID)
	if got.State != "running" {
		t.Fatalf("%s", got.State)
	}
	if _, ok := r.live("sonarr"); ok {
		t.Fatal("the stopped new container wasn't removed before compose")
	}
	aside := len(got.Update.SetAside)
	r.writeSince()
	r.recover()
	got = r.op(op.ID)
	if got.State != "rolled_back" || len(got.Update.SetAside) != aside {
		t.Fatalf("%s; set aside %d then %d", got.State, aside, len(got.Update.SetAside))
	}
	r.putBackPair(op)
	r.sinceKept()
}

// A pull outside the Store moving the app's tag back to the new image
// between the put-back's retag and its compose: the containers made from it
// count as ones that ran, and are restored again.
func TestARealTagMovedBeforeThePutBacksComposeIsRestoredAgain(t *testing.T) {
	r := newPair(t, true)
	var mu sync.Mutex
	n := 0
	r.run.setBefore(func(args []string) error {
		if !isUp(args) {
			return nil
		}
		mu.Lock()
		defer mu.Unlock()
		if n++; n == 2 {
			r.d.Run(r.ctx, "docker", "tag", r.img["v2"], r.ref)
		}
		return nil
	})
	op, err := r.update("sonarr")
	r.run.setBefore(nil)
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	if !r.logged("restoring it again") {
		t.Error("the containers made from the moved tag don't count as ones that ran")
	}
	r.putBackPair(op)
}

// Run Caddy's put-back with a fixture service on the scratch daemon. Retag
// only when the actual Compose recreate runs, after its guard and image check.
func TestARealCaddyPutBackNeverStartsAnImageFromAMovedTag(t *testing.T) {
	const svc = "homepage"
	r := newReal(t, realOpts{services: []string{svc}, images: map[string][]string{
		"v1": {"APPV=1"}, "v2": {"APPV=2"}, "v3": {"APPV=3"},
	}})
	old, ok := r.live(svc)
	if !ok || !old.Running {
		t.Fatalf("original fixture container: %+v", old)
	}
	ent, ok, err := r.e.Entry(svc)
	if err != nil || !ok {
		t.Fatalf("entry: %v (%t)", err, ok)
	}
	ent.Probes[svc] = UpdateProbe{Kind: probeCaddy}
	r.e.Probe = &updProbe{} // the route probe passes without contacting live Caddy
	r.sh("tag", r.img["v2"], r.ref)
	r.compose("up", "-d", "--no-deps", svc, "--pull=never")
	r.runs(svc, "v2")
	op, err := r.e.newOp("update", svc, catalog.Settings{}, Root)
	must(t, err)
	op.Update = &UpdateRun{
		Entry: ent, Ref: r.ref, Made: old.Made, Running: old.Image, Candidate: r.img["v2"],
		Phase: phaseProbing, CaddyProject: old.Project, Rollback: rollbackTag(svc, op.ID),
	}
	op.Undo = []Undo{{Kind: "put_back", App: svc}}
	must(t, r.e.save(op))
	var moved bool
	r.run.setBefore(func(args []string) error {
		if !isUp(args) || moved {
			return nil
		}
		moved = true
		_, err := r.d.Run(r.ctx, "docker", "tag", r.img["v3"], r.ref)
		return err
	})
	errs := r.e.Recover(r.ctx)
	r.run.setBefore(nil)
	if got := r.op(op.ID); !moved || len(errs) != 1 || got.State != "rollback_failed" {
		t.Fatalf("put-back: %v (%s), retagged: %t", errs, got.State, moved)
	}
	if c, ok := r.live(svc); !ok || c.Image != r.img["v3"] || c.Running {
		t.Fatalf("the unexpected image wasn't left stopped: %+v", c)
	}
	if started := r.sh("inspect", "--type", "container", "--format", "{{.State.StartedAt}}", svc); !strings.HasPrefix(started, "0001-01-01") {
		t.Errorf("the unexpected image ran at %s", started)
	}
	r.recover()
	r.runs(svc, "v1")
	r.tagNames(old.Made, "v1")
	if got := r.op(op.ID); got.State != "rolled_back" {
		t.Fatalf("recovery: %s (%q)", got.State, got.Error)
	}
}

// A setting changed in the compose file before recover: the put-back makes
// the containers again with it.
func TestARealSettingChangedBeforeRecoverIsMadeWithIt(t *testing.T) {
	r := newPair(t, false)
	r.e.crash = func(step string) bool { return step == "phase "+phaseProbing }
	op, _ := r.update("sonarr")
	r.e.crash = nil
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		r.env[svc] = map[string]string{"CHANGED": "by hand"}
	}
	r.writeCompose()
	r.recover()
	if got := r.op(op.ID); got.State != "rolled_back" {
		t.Fatalf("%s", got.State)
	}
	r.putBackPair(op)
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		env := r.sh("inspect", "--type", "container", "--format", "{{range .Config.Env}}{{println .}}{{end}}", svc)
		if !strings.Contains(env, "CHANGED=by hand") {
			t.Errorf("%s wasn't made with the changed setting", svc)
		}
	}
}

// The same with the old containers still there (a crash before the
// recreate): the one whose settings changed is made again with them, the
// other started as it was.
func TestARealSettingChangedWhileTheOldContainerIsThere(t *testing.T) {
	r := newPair(t, false)
	r.e.crash = func(step string) bool { return step == "phase "+phaseRecreating }
	op, _ := r.update("sonarr")
	r.e.crash = nil
	ids := map[string]string{}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		c, ok := r.live(svc)
		if !ok || c.Image != r.img["v1"] || c.Running {
			t.Fatalf("%s before recover: there %v, %+v", svc, ok, c)
		}
		ids[svc] = c.ID
	}
	r.env["sonarr"] = map[string]string{"CHANGED": "by hand"}
	r.writeCompose()
	r.recover()
	if got := r.op(op.ID); got.State != "rolled_back" {
		t.Fatalf("%s", got.State)
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		r.runs(svc, "v1")
		r.restored(svc, "sonarr.db", "migrated by 1")
	}
	if c, _ := r.live("sonarr"); c.ID == ids["sonarr"] {
		t.Error("sonarr wasn't made again")
	}
	env := r.sh("inspect", "--type", "container", "--format", "{{range .Config.Env}}{{println .}}{{end}}", "sonarr")
	if !strings.Contains(env, "CHANGED=by hand") {
		t.Error("sonarr wasn't made with the changed setting")
	}
	if c, _ := r.live("sonarr4k"); c.ID != ids["sonarr4k"] {
		t.Error("sonarr4k was made again; it should be started as it was")
	}
	if !r.logged("sonarr's compose settings changed since its container was made") {
		t.Error("the op's log doesn't say so")
	}
	r.tagNames(r.ref, "v1")
}

// A shared pair with one container back on the old image and running and
// the other missing: compose runs for the missing one's service alone.
func TestARealPairWithOneOldUpAndOneMissing(t *testing.T) {
	r := newPair(t, false)
	r.e.crash = func(step string) bool { return step == "phase "+phaseProbing }
	op, _ := r.update("sonarr")
	r.e.crash = nil
	r.sh("tag", r.img["v1"], r.ref)
	r.compose("up", "-d", "--no-deps", "sonarr")
	r.sh("rm", "-f", "sonarr4k")
	r.run.mu.Lock()
	r.run.dry = nil
	r.run.mu.Unlock()
	r.recover()
	if got := r.op(op.ID); got.State != "rolled_back" {
		t.Fatalf("%s", got.State)
	}
	r.putBackPair(op)
	want := map[string][]string{"sonarr4k": {"Creating", "Created", "Starting", "Started"}}
	if got := r.run.verbs(); !reflect.DeepEqual(got, want) {
		t.Errorf("the put-back's dry runs: %v, want %v", got, want)
	}
}

// A container removed by hand before recover, its pair standing stopped on
// the new image: compose makes one and makes the other again. These are the
// lines the dry-run guard's pins rest on, from a real compose.
func TestARealPutBackMakesAMissingContainerAgain(t *testing.T) {
	r := newPair(t, false)
	r.e.crash = func(step string) bool { return step == "phase "+phaseProbing }
	op, _ := r.update("sonarr")
	r.e.crash = nil
	r.sh("rm", "-f", "sonarr4k")
	r.run.mu.Lock()
	r.run.dry = nil
	r.run.mu.Unlock()
	r.recover()
	if got := r.op(op.ID); got.State != "rolled_back" {
		t.Fatalf("%s", got.State)
	}
	r.putBackPair(op)
	want := map[string][]string{"sonarr": {"Recreate", "Recreated", "Starting", "Started"}, "sonarr4k": {"Creating", "Created", "Starting", "Started"}}
	if got := r.run.verbs(); !reflect.DeepEqual(got, want) {
		t.Errorf("the put-back's dry run: %v, want %v (raw %q)", got, want, r.run.dry)
	}
}

// An update to another reference (rule 2's reference change), put back:
// the old reference names the old image again, and the new one what it
// named before (nothing, or an image already here under it).
func TestARealReferenceChangeIsPutBackToTheOldReference(t *testing.T) {
	for _, named := range []bool{false, true} {
		t.Run(fmt.Sprintf("named %v", named), func(t *testing.T) {
			r := newReal(t, realOpts{services: []string{"sonarr", "sonarr4k"},
				images: map[string][]string{"v1": {"APPV=1"}, "v2": {"APPV=2", "WAL=1"}, "v3": {"APPV=3"}}})
			r.both("fail-2", "")
			r.pend("sonarr", "v2")
			next := r.localRef("next")
			if named {
				r.sh("tag", r.img["v3"], next)
			}
			old := r.ref
			r.ref = next
			r.writeCompose()
			r.ref = old
			s := stateOf(t, r.e, "sonarr")
			s.Ref, s.Reason = next, ReasonRefMoved
			must(t, r.e.writeUpdates(Updates{Checked: time.Now(), Asked: "person", Entries: []EntryState{s}}))
			op, err := r.update("sonarr")
			if err == nil || op.State != "rolled_back" {
				t.Fatalf("update: %v (%s)", err, op.State)
			}
			if op.Update.Ref != next || op.Update.Made != old || op.Update.RefNamed != named {
				t.Fatalf("ref %s, made %s, ref named %v", op.Update.Ref, op.Update.Made, op.Update.RefNamed)
			}
			r.putBackPair(op)
			if named {
				r.tagNames(next, "v3")
			} else if _, ok, _ := r.e.imageID(r.ctx, next); ok {
				t.Errorf("%s still names an image", next)
			}
		})
	}
}

// ---- the whole-folder fallback (a draft) ----

func TestARealDraftCopiesItsWholeFolder(t *testing.T) {
	r := newReal(t, realOpts{images: map[string][]string{"v1": {"APPV=1"}, "v2": {"APPV=2", "WAL=1", "EXTRA=made-by-2.txt"}}})
	sd, err := r.e.Propose(freshRSSDraft(), ProposerRoot)
	must(t, err)
	port := freePort(t)
	dir := filepath.Join(r.appdata, "freshrss")
	must(t, os.MkdirAll(filepath.Join(dir, "data", "users"), 0o755))
	r.put("freshrss", "config.php", "<?php // v1")
	must(t, os.Symlink("/etc/hostname", filepath.Join(dir, "link")))
	appDir := r.e.appDir("freshrss")
	must(t, os.MkdirAll(appDir, 0o755))
	rec, _ := json.Marshal(Record{App: "freshrss", Draft: sd.ID, HostPort: port, Installed: time.Now(), Op: "test"})
	must(t, os.WriteFile(filepath.Join(appDir, "store.json"), rec, 0o600))
	r.freeNames("freshrss")
	r.services = append(r.services, "freshrss")
	// Give the Store app fixture its own project and default network. The
	// successful create gives cleanup the ID of the network it owns.
	network := filepath.Base(r.stackDir) + "-freshrss"
	netID := r.sh("network", "create", network)
	t.Cleanup(func() {
		ctx := context.Background()
		if r.ours(ctx, "freshrss") {
			r.d.cmd(ctx, "docker", "rm", "-f", "-v", "freshrss").Run()
		}
		if out, err := r.d.Run(ctx, "docker", "network", "rm", netID); err != nil {
			t.Errorf("remove fixture network %s: %v %s", network, err, strings.TrimSpace(out))
		}
	})
	compose := fmt.Sprintf("name: %s\nservices:\n  freshrss:\n    image: %s\n    container_name: freshrss\n    environment: {PORT: \"80\", DBFILES: \"data/users/db.sqlite\"}\n    ports: [\"127.0.0.1:%d:80\"]\n    volumes: [%q]\nnetworks:\n  default:\n    external: true\n    name: %s\n",
		network, r.ref, port, dir+":/config", network)
	must(t, os.WriteFile(filepath.Join(appDir, "compose.yaml"), []byte(compose), 0o600))
	if out, err := r.d.Run(r.ctx, "docker", "compose", "-f", filepath.Join(appDir, "compose.yaml"), "up", "-d"); err != nil {
		t.Fatalf("compose up: %v %s", err, out)
	}
	ent, ok, err := r.e.Entry("freshrss")
	if err != nil || !ok || !ent.Copies.Whole {
		t.Fatalf("its entry: %+v %v %v", ent, ok, err)
	}
	must(t, r.e.waitEntry(r.ctx, ent, "freshrss"))
	r.own("freshrss", "data/users/db.sqlite")
	r.own("freshrss", "data/users/db.sqlite-shm")
	must(t, os.WriteFile(filepath.Join(dir, "fail-2"), nil, 0o644))
	r.pend("freshrss", "v2")
	op, err := r.update("freshrss")
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	r.mu.Lock()
	lines := slices.Clone(r.lines)
	r.mu.Unlock()
	if !hasLine(lines, "1 thing that isn't a plain file (a link, a socket, a FIFO) left out") || hasLine(lines, "freshrss: link") {
		t.Errorf("the op's log: %q", lines)
	}
	r.runs("freshrss", "v1")
	r.restored("freshrss", "data/users/db.sqlite", "migrated by 1")
	r.restored("freshrss", "config.php", "<?php // v1")
	for _, rel := range []string{"made-by-2.txt", "data/users/db.sqlite-wal"} {
		if _, err := os.Lstat(filepath.Join(dir, rel)); err == nil {
			t.Errorf("%s, which v2 made, is still in place", rel)
		}
		if _, err := os.Lstat(filepath.Join(dir, rel+setAsideMark+op.ID)); err != nil {
			t.Errorf("%s wasn't set aside: %v", rel, err)
		}
	}
	if !slices.Contains(op.Update.Skipped, "freshrss: link") {
		t.Errorf("the link isn't listed as skipped: %v", op.Update.Skipped)
	}
	if l, err := os.Readlink(filepath.Join(dir, "link")); err != nil || l != "/etc/hostname" {
		t.Errorf("the link: %q %v", l, err)
	}
	r.tagNames(r.ref, "v1")
}

// ---- Plex: an entry that updates itself ----

func newPlex(t *testing.T, extra ...string) *realStack {
	r := newReal(t, realOpts{services: append([]string{"plex"}, extra...),
		images: map[string][]string{"v1": {"APPV=1.40.0"}, "v2": {"APPV=1.41.0"}}})
	r.pend("plex", "v2")
	return r
}

func (r *realStack) plexDB() string { return stackRows["plex"].Files[0] }

// Plex on VERSION latest: the update fails; the put-back's start of the old
// image downloads the failing version onto the restored files, so it fails
// too. With VERSION pinned to the version it ran (the runbook's fix), recover
// restores again and makes it with the pinned value.
func TestARealPlexOnLatestIsRestoredAgainWithItsVersionPinned(t *testing.T) {
	r := newPlex(t)
	must(t, os.WriteFile(r.path("plex", "fail-1.41.0"), nil, 0o644))
	r.e.crash = func(step string) bool {
		if step == "phase "+phaseTagged {
			// From now on, the newest version is the one that fails.
			must(t, os.WriteFile(r.path("plex", "newest"), []byte("1.41.0"), 0o644))
		}
		return false
	}
	op, _ := r.update("plex")
	r.e.crash = nil
	got := r.op(op.ID)
	if got.State != "rollback_failed" || got.Update.SelfVersion != "1.40.0" {
		t.Fatalf("%s, recorded %q", got.State, got.Update.SelfVersion)
	}
	r.env["plex"] = map[string]string{"VERSION": "1.40.0"}
	r.writeCompose()
	r.recover()
	if got := r.op(op.ID); got.State != "rolled_back" {
		t.Fatalf("recover ends it %s", got.State)
	}
	r.runs("plex", "v1")
	r.tagNames(r.ref, "v1")
	if v, err := r.e.containerVersion(r.ctx, "plex"); err != nil || v != "1.40.0" {
		t.Errorf("plex runs on VERSION %q (%v)", v, err)
	}
	r.restored("plex", r.plexDB(), "migrated by 1.40.0")
}

// Plex: a guard refusal at rule 4.4 puts it back without compose, and the
// Store isn't locked.
func TestARealPlexGuardRefusalRunsNoCompose(t *testing.T) {
	r := newPlex(t, "homepage")
	before := r.snapshot()
	r.e.crash = func(step string) bool {
		if step == "phase "+phaseTagged {
			r.top = netChange
			r.writeCompose()
		}
		return false
	}
	op, err := r.update("plex")
	r.e.crash = nil
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	if n := r.run.upCount(); n != 0 {
		t.Errorf("compose ran %d times", n)
	}
	if err := r.e.ready(); err != nil {
		t.Errorf("the Store is locked: %v", err)
	}
	if c, _ := r.live("plex"); c.ID != before["plex"].ID || !c.Running {
		t.Errorf("plex: %+v", c)
	}
	r.tagNames(r.ref, "v1")
}

// Plex: the engine stops while the copies are taken: its old container is
// started again as it was (the new version never ran), with no compose run.
func TestARealPlexStopMidCopyStartsItsOldContainer(t *testing.T) {
	r := newPlex(t)
	before := r.snapshot()
	stop := make(chan struct{})
	r.e.Stopping = stop
	r.e.crash = func(step string) bool {
		if step == "phase "+phaseCopying {
			close(stop)
		}
		return false
	}
	op, _ := r.update("plex")
	r.e.crash = nil
	if op.ID == "" {
		t.Fatal("no op")
	}
	if c, _ := r.live("plex"); c.ID != before["plex"].ID || !c.Running {
		t.Errorf("plex's old container isn't running again: %+v", c)
	}
	if n := r.run.upCount(); n != 0 {
		t.Errorf("compose ran %d times", n)
	}
	r.e.Stopping = nil
	if got := r.op(op.ID); got.State == "running" {
		r.recover()
	}
	if got := r.op(op.ID); got.State != "rolled_back" {
		t.Fatalf("%s", got.State)
	}
	r.runs("plex", "v1")
	r.tagNames(r.ref, "v1")
	r.restored("plex", r.plexDB(), "migrated by 1.40.0")
	if n := r.run.upCount(); n != 0 {
		t.Errorf("compose ran %d times", n)
	}
}

// ---- the engine's reading of compose files, against compose's own ----

// The engine reads a project's compose files itself (rule 9) and must never
// miss an env file compose reads (PR #42's review 6: parser parity). Every
// form the env-file test has is given to the real compose (config needs no
// daemon: STORE_COMPOSE names the docker CLI with its compose plugin), with
// a marker env file for every name the forms use: each marker compose
// reads must come from a file the engine named, or the engine refuses the
// form. A form compose refuses too is skipped, but at least a dozen must be
// read.
func TestARealComposeReadsNoEnvFileTheEngineMisses(t *testing.T) {
	compose := os.Getenv("STORE_COMPOSE")
	if compose == "" {
		needs(t, "set STORE_COMPOSE to the docker CLI with its compose plugin to run this")
	}
	names := []string{"a.env", "x.env", "y.env", "w.env", "c.env", "i.env", "j.env", "k.env", "s.env", "evil.env", "e.env", ".env", "wg-easy-init.env"}
	marker := func(name string) string {
		return "MARK_" + strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' {
				return r - 'a' + 'A'
			}
			return '_'
		}, name)
	}
	forms := slices.Collect(maps.Keys(envFileForms))
	slices.Sort(forms)
	forms = append(forms, envFileOtherForms...)
	read := 0
	for _, text := range forms {
		dir := t.TempDir()
		for _, n := range names {
			must(t, os.WriteFile(filepath.Join(dir, n), []byte(marker(n)+"=1\n"), 0o644))
		}
		file := filepath.Join(dir, "compose.yaml")
		must(t, os.WriteFile(file, []byte(text), 0o644))
		// Compose wants an image for each service; a second file gives one,
		// which touches no env file.
		images := filepath.Join(dir, "images.yaml")
		must(t, os.WriteFile(images, []byte("services:\n  a: {image: x}\n  b: {image: x}\n  app: {image: x}\n  svc: {image: x}\n"), 0o644))
		c := exec.Command(compose, "compose", "--project-directory", dir, "-f", file, "-f", images, "config", "--format", "json")
		c.Env = append(os.Environ(), "HOME="+dir)
		out, err := c.Output()
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok && os.Getenv("STORE_PARITY_DEBUG") != "" {
				t.Logf("%q refused: %.160s", text, ee.Stderr)
			}
			continue // compose refuses it too
		}
		read++
		got, eerr := composeEnvFiles(text)
		if eerr != nil {
			continue // the engine refuses it
		}
		for _, n := range names {
			if strings.Contains(string(out), marker(n)) && !slices.Contains(got, n) {
				t.Errorf("%q: compose reads %s, which the engine's reading (%v) misses", text, n, got)
			}
		}
	}
	if read < 12 {
		t.Errorf("compose read only %d of the %d forms", read, len(forms))
	}
	t.Logf("compose read %d of the %d forms", read, len(forms))
}

// ---- an engine killed mid-command (the next start's recover) ----

// Killed while docker stop had stopped one container of the pair: the next
// start's recover starts it again, restores nothing (no copy was made) and
// leaves the other running.
func TestARealEngineKilledMidStop(t *testing.T) {
	r := newReal(t, realOpts{services: []string{"sonarr", "sonarr4k"}, grace: "8s",
		images: map[string][]string{"v1": {"APPV=1"}, "v2": {"APPV=2", "WAL=1"}}})
	r.pend("sonarr", "v2")
	r.put("sonarr4k", "slowstop", "") // its stop waits out the grace period
	killed := time.Now()
	op := r.killedAt("sonarr", func(args []string) bool {
		return args[0] == "stop" && slices.Contains(args, "sonarr4k")
	}, func(args []string) {
		// The engine's own docker stop, killed once sonarr has stopped and
		// the daemon has sent sonarr4k its TERM: the daemon carries that
		// stop on.
		since := time.Now()
		c := r.d.cmd(r.ctx, "docker", args...)
		must(t, c.Start())
		for range 100 {
			if l, ok := r.live("sonarr"); ok && !l.Running {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		r.waitTerm("sonarr4k", since)
		c.Process.Kill()
		c.Wait()
		killed = time.Now()
	})
	if op.State != "running" {
		t.Fatalf("%s", op.State)
	}
	r.recover()
	if got := r.op(op.ID); got.State != "rolled_back" || got.Update.Restored != nil {
		t.Fatalf("%s, restored %v", got.State, got.Update.Restored)
	}
	time.Sleep(time.Until(killed.Add(10 * time.Second))) // past sonarr4k's grace period
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		r.runs(svc, "v1")
		if got := r.read(svc, "sonarr.db"); got != "migrated by 1" {
			t.Errorf("%s's database: %q", svc, got)
		}
	}
	r.tagNames(r.ref, "v1")
}

// Killed mid-recreate, compose having made one of the pair from the new
// image (which ran, and migrated its database): recover restores both
// copies and makes it again from the old image.
func TestARealEngineKilledMidRecreate(t *testing.T) {
	r := newPair(t, false)
	op := r.killedAt("sonarr", func(args []string) bool {
		return isUp(args) && slices.Contains(args, "sonarr4k")
	}, func(args []string) {
		var one []string // the same compose up, for sonarr alone
		for _, a := range args {
			if a != "sonarr4k" {
				one = append(one, a)
			}
		}
		r.sh(one...)
		r.waitMigrated("sonarr", "migrated by 2")
	})
	r.recover()
	if got := r.op(op.ID); got.State != "rolled_back" {
		t.Fatalf("%s", got.State)
	}
	r.putBackPair(op)
}

// Killed while compose's recreate was under way, as compose 5.8.1 does it:
// the new container made under a temporary name (<old id's first 12>_<name>),
// then the old one stopped (homepage's old version slow to stop), removed,
// and the new one renamed. Left, compose's dry run names the temporary one
// and the guard refuses every put-back: recover's put-back removes it (it
// never started) and the old container runs on.
func TestARealEngineKilledMidComposesRecreate(t *testing.T) {
	r := newReal(t, realOpts{services: []string{"homepage"}, grace: "8s",
		images: map[string][]string{"v1": {"APPV=1"}, "v2": {"APPV=2"}}})
	r.pend("homepage", "v2")
	r.put("homepage", "slowstop", "")
	var temp string
	killed := time.Now()
	op := r.killedAt("homepage", isUp, func(args []string) {
		since := time.Now()
		c := r.d.cmd(r.ctx, "docker", args...)
		must(t, c.Start())
		temp = r.waitTemp("homepage")
		r.waitTerm("homepage", since) // compose's stop of the old one sent: the daemon carries it on
		c.Process.Kill()
		c.Wait()
		killed = time.Now()
	})
	if op.State != "running" || op.Update.Phase != phaseRecreating {
		t.Fatalf("%s at %s", op.State, op.Update.Phase)
	}
	r.recover()
	if got := r.op(op.ID); got.State != "rolled_back" {
		t.Fatalf("%s: %s", got.State, got.Error)
	}
	// Past the old container's grace period, when the stop compose had
	// under way would kill it: recover stopped it first and started it
	// again, so it still runs.
	time.Sleep(time.Until(killed.Add(10 * time.Second)))
	r.runs("homepage", "v1")
	if !r.logged("stopped homepage first") {
		t.Error("the op's log doesn't say recover stopped it first")
	}
	r.tagNames(r.ref, "v1")
	if _, err := r.d.Output(r.ctx, "docker", "inspect", "--type", "container", temp); err == nil {
		t.Errorf("%s is still there", temp)
	}
	if !r.logged("removed " + temp + ", which compose made for homepage and never started") {
		t.Error("the op's log doesn't say so")
	}
}

// waitTerm waits for the daemon to have sent the container named svc its
// TERM since since (a stop under way): a killed-engine test that killed its
// command before then would prove nothing about a stop the daemon carries on
// (PR #47's review).
func (r *realStack) waitTerm(svc string, since time.Time) {
	r.t.Helper()
	for range 200 {
		out, _ := r.d.Output(r.ctx, "docker", "events", "--since", since.Format(time.RFC3339Nano),
			"--until", time.Now().Format(time.RFC3339Nano), "--filter", "type=container",
			"--filter", "container="+svc, "--filter", "event=kill", "--format", "{{.Actor.Attributes.name}} {{.Actor.Attributes.signal}}")
		for _, l := range strings.Split(out, "\n") {
			if l == svc+" 15" {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	r.t.Fatalf("the daemon never sent %s its TERM", svc)
}

// waitTemp waits for compose's temporary container for svc to appear.
func (r *realStack) waitTemp(svc string) string {
	r.t.Helper()
	for range 400 {
		out, _ := r.d.Output(r.ctx, "docker", "ps", "-a", "--format", "{{.Names}}")
		for _, n := range strings.Fields(out) {
			if m := composeTemp.FindStringSubmatch(n); m != nil && m[1] == svc {
				return n
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	r.t.Fatalf("compose made no temporary container for %s", svc)
	return ""
}

// Killed between two files of the copy: recover restores nothing and starts
// the old containers.
func TestARealEngineKilledMidCopy(t *testing.T) {
	r := newPair(t, false)
	n := 0
	r.e.crash = func(step string) bool {
		if strings.HasPrefix(step, "copied sonarr4k/") {
			n++
		}
		return n == 1
	}
	op, err := r.update("sonarr")
	r.e.crash = nil
	if !errors.Is(err, errCrash) {
		t.Fatalf("update: %v", err)
	}
	r.e = r.newEngine()
	r.recover()
	if got := r.op(op.ID); got.State != "rolled_back" || got.Update.Restored != nil {
		t.Fatalf("%s, restored %v", got.State, got.Update.Restored)
	}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		r.runs(svc, "v1")
		if got := r.read(svc, "sonarr.db"); got != "migrated by 1" {
			t.Errorf("%s's database: %q", svc, got)
		}
	}
	r.tagNames(r.ref, "v1")
}

// A service whose compose file says pull_policy: always: compose's up would
// pull its reference over the candidate (and over the old image a put-back
// tags back), and its dry run's Pulling line would refuse every update. Run
// with --pull=never, the update and its put-back pull nothing.
func TestARealServiceThatAlwaysPullsIsUpdatedWithoutAPull(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("put back %v", fail), func(t *testing.T) {
			r := newReal(t, realOpts{services: []string{"homepage"},
				images: map[string][]string{"v1": {"APPV=1"}, "v2": {"APPV=2"}}})
			// The fixture's local reference has no registry: a pull fails.
			r.more = map[string]string{"homepage": "    pull_policy: always\n"}
			r.writeCompose()
			r.compose("up", "-d", "--pull=never")
			r.pend("homepage", "v2")
			if fail {
				must(t, os.WriteFile(r.path("homepage", "fail-2"), nil, 0o644))
			}
			op, err := r.update("homepage")
			want, runs := "done", "v2"
			if fail {
				want, runs = "rolled_back", "v1"
			}
			if op.State != want {
				t.Fatalf("update: %v (%s)", err, op.State)
			}
			r.runs("homepage", runs)
			r.tagNames(r.ref, runs)
		})
	}
}

// Compose 5.8.1's dry-run lines for an up-to-date container: Running while
// it runs, Starting and Started once stopped. A put-back's guard takes them;
// an update's refuses Running (an update must recreate its containers).
func TestARealGuardSeesComposesLinesForAnUpToDateContainer(t *testing.T) {
	r := newReal(t, realOpts{services: []string{"homepage"}, images: map[string][]string{"v1": {"APPV=1"}}})
	ent, ok, err := r.e.Entry("homepage")
	if err != nil || !ok {
		t.Fatalf("its entry: %v %v", ok, err)
	}
	last := func() string {
		r.run.mu.Lock()
		defer r.run.mu.Unlock()
		return r.run.dry[len(r.run.dry)-1]
	}
	must(t, r.e.dryRunGuard(r.ctx, ent, ent.Services, "", guardPutBack))
	if out := last(); out != " Container homepage Running \n" {
		t.Errorf("running: %q", out)
	}
	if err := r.e.dryRunGuard(r.ctx, ent, ent.Services, "", guardUpdate); err == nil {
		t.Error("an update's guard took an up-to-date container")
	}
	r.sh("stop", "homepage")
	must(t, r.e.dryRunGuard(r.ctx, ent, ent.Services, "", guardPutBack))
	if out := last(); out != " Container homepage Starting \n Container homepage Started \n" {
		t.Errorf("stopped: %q", out)
	}
}

// ---- apply-settings (step 1.2b) ----

// newHomepage is Homepage alone on v1 (an entry with nothing to copy), its
// compose settings then changed by hand, as rule 3's settings changed reads.
func newHomepage(t *testing.T) (*realStack, liveContainer) {
	t.Helper()
	r := newReal(t, realOpts{services: []string{"homepage"}, images: map[string][]string{"v1": {"APPV=1"}}})
	before, ok := r.live("homepage")
	if !ok || !before.Running {
		t.Fatalf("homepage: %+v", before)
	}
	r.env["homepage"] = map[string]string{"CHANGED": "by hand"}
	r.writeCompose()
	ent, _, err := r.e.Entry("homepage")
	must(t, err)
	if err := r.e.sameSettings(r.ctx, ent, r.ref); err == nil {
		t.Fatal("the change by hand doesn't read as settings changed")
	}
	return r, before
}

// applied says homepage runs v1 with what its compose files name now, in a
// container made since before.
func (r *realStack) applied(before liveContainer) {
	r.t.Helper()
	c, ok := r.live("homepage")
	if !ok || !c.Running || c.ID == before.ID || c.Image != before.Image {
		r.t.Fatalf("homepage: %+v (was %+v)", c, before)
	}
	ent, _, err := r.e.Entry("homepage")
	must(r.t, err)
	if err := r.e.sameSettings(r.ctx, ent, r.ref); err != nil {
		r.t.Errorf("its settings: %v", err)
	}
}

func TestARealApplySettingsAppliesSettingsChangedByHand(t *testing.T) {
	r, before := newHomepage(t)
	op, err := r.e.ApplySettings(r.ctx, "homepage", Root, nil)
	if err != nil || op.State != "done" || len(op.Warnings) != 0 {
		t.Fatalf("apply-settings: %v (%s %q)", err, op.State, op.Warnings)
	}
	r.applied(before)
	if v := r.run.verbs()["homepage"]; len(v) == 0 || v[0] != "Recreate" {
		t.Errorf("its dry run: %v", v)
	}
	if err := r.e.ready(); err != nil {
		t.Errorf("the Store after it: %v", err)
	}
}

func TestARealApplySettingsDoesNotStartAnImageFromAMovedTag(t *testing.T) {
	r := newReal(t, realOpts{services: []string{"homepage"}, images: map[string][]string{
		"v1": {"APPV=1"}, "v2": {"APPV=2"},
	}})
	r.env["homepage"] = map[string]string{"CHANGED": "by hand"}
	r.writeCompose()
	var moved bool
	r.run.setBefore(func(args []string) error {
		if isUp(args) && !moved {
			moved = true
			_, err := r.d.Run(r.ctx, "docker", "tag", r.img["v2"], r.ref)
			return err
		}
		return nil
	})
	op, err := r.e.ApplySettings(r.ctx, "homepage", Root, nil)
	if err != nil || !moved || op.State != "done" || !strings.Contains(strings.Join(op.Warnings, " "), "another image") {
		t.Fatalf("apply-settings: %v (tag moved: %t, state: %s, warnings: %q)", err, moved, op.State, op.Warnings)
	}
	if c, ok := r.live("homepage"); !ok || c.Image != r.img["v2"] || c.Running {
		t.Fatalf("the container made from the moved tag: %+v", c)
	}
	if at := r.sh("inspect", "--format", "{{.State.StartedAt}}", "homepage"); !strings.HasPrefix(at, "0001-01-01") {
		t.Fatalf("the unexpected image already ran: started at %s", at)
	}
}

func TestARealApplySettingsRefusesAComposePostStartHook(t *testing.T) {
	r, before := newHomepage(t)
	r.more = map[string]string{"homepage": "    post_start:\n      - command: 'true'\n"}
	r.writeCompose()
	op, err := r.e.ApplySettings(r.ctx, "homepage", Root, nil)
	if err == nil || !strings.Contains(err.Error(), "requires compose startup") || op.ID != "" {
		t.Fatalf("apply-settings: %v (op: %s)", err, op.ID)
	}
	if c, ok := r.live("homepage"); !ok || c.ID != before.ID || !c.Running {
		t.Fatalf("the precheck changed the original container: %+v", c)
	}
}

// A failed probe keeps the new settings and ends the op done with a warning,
// the Store not locked.
func TestARealApplySettingsWhoseAppFailsEndsDoneWithAWarning(t *testing.T) {
	r, before := newHomepage(t)
	must(t, os.WriteFile(r.path("homepage", "fail-1"), nil, 0o644))
	op, err := r.e.ApplySettings(r.ctx, "homepage", Root, nil)
	if err != nil || op.State != "done" || len(op.Warnings) != 1 || !strings.Contains(op.Warnings[0], "didn't answer") {
		t.Fatalf("apply-settings: %v (%s %q)", err, op.State, op.Warnings)
	}
	r.applied(before)
	if err := r.e.ready(); err != nil {
		t.Errorf("the Store is locked: %v", err)
	}
}

// A crash mid-recreate (the old container gone, the new one not yet made) is
// brought up by recover's settings_up, with the new settings, and the op
// ends done, never rolled_back.
func TestARealApplySettingsCrashMidRecreateIsBroughtUpByRecover(t *testing.T) {
	r, before := newHomepage(t)
	op := r.killedApplyAt("homepage", isUp, func([]string) { r.sh("rm", "-f", "homepage") })
	if _, ok := r.live("homepage"); ok {
		t.Fatal("the old container is still there")
	}
	r.recover()
	got := r.op(op.ID)
	if got.State != "done" || len(got.Warnings) == 0 {
		t.Fatalf("after recover: %s %q", got.State, got.Warnings)
	}
	r.applied(before)
	if v := r.run.verbs()["homepage"]; len(v) == 0 || v[0] != "Creating" {
		t.Errorf("settings_up's dry run: %v", v)
	}
}

// Killed mid-recreate as compose 5.8.1 does it (the new container made under
// its temporary name, then the old one stopped, slow to stop): recover's
// settings_up removes the temporary container (it never started), which the
// guard would otherwise refuse on every pass, and compose makes the
// container with the new settings; its own stop of the old one ends the stop
// the killed recreate left under way, so nothing goes down after the op
// reads done (PR #49's review).
func TestARealApplySettingsKilledMidComposesRecreate(t *testing.T) {
	r := newReal(t, realOpts{services: []string{"homepage"}, grace: "8s", images: map[string][]string{"v1": {"APPV=1"}}})
	before, ok := r.live("homepage")
	if !ok || !before.Running {
		t.Fatalf("homepage: %+v", before)
	}
	r.env["homepage"] = map[string]string{"CHANGED": "by hand"}
	r.writeCompose()
	r.put("homepage", "slowstop", "")
	var temp string
	killed := time.Now()
	op := r.killedApplyAt("homepage", isUp, func(args []string) {
		since := time.Now()
		c := r.d.cmd(r.ctx, "docker", args...)
		must(t, c.Start())
		temp = r.waitTemp("homepage")
		r.waitTerm("homepage", since) // compose's stop of the old one sent: the daemon carries it on
		c.Process.Kill()
		c.Wait()
		killed = time.Now()
	})
	if op.State != "running" {
		t.Fatalf("after the kill: %s", op.State)
	}
	r.recover()
	got := r.op(op.ID)
	if got.State != "done" || strings.Contains(strings.Join(got.Warnings, " "), "didn't answer") ||
		strings.Contains(strings.Join(got.Warnings, " "), "dry run") {
		t.Fatalf("after recover: %s %q", got.State, got.Warnings)
	}
	// Past the old container's grace period, when the stop the killed
	// recreate had under way would have landed.
	time.Sleep(time.Until(killed.Add(10 * time.Second)))
	r.applied(before)
	if _, err := r.d.Output(r.ctx, "docker", "inspect", "--type", "container", temp); err == nil {
		t.Errorf("%s is still there", temp)
	}
	if !r.logged("removed " + temp + ", which compose made for homepage and never started") {
		t.Error("the op's log doesn't say so")
	}
}

// settings_up in recover with the new container made but not started, and
// already running: the guard passes, compose starts it or leaves it, and the
// probe runs.
func TestARealSettingsUpInRecoverStartsOrLeavesTheNewContainer(t *testing.T) {
	for _, running := range []bool{false, true} {
		t.Run(map[bool]string{false: "made, not started", true: "running"}[running], func(t *testing.T) {
			r, before := newHomepage(t)
			op := r.killedApplyAt("homepage", isUp, func([]string) {
				if running {
					r.compose("up", "-d", "--no-deps", "homepage")
				} else {
					r.compose("up", "--no-start", "--no-deps", "homepage")
				}
			})
			made, ok := r.live("homepage")
			if !ok || made.ID == before.ID || made.Running != running {
				t.Fatalf("after the kill: %+v", made)
			}
			r.recover()
			got := r.op(op.ID)
			if got.State != "done" || len(got.Warnings) == 0 || strings.Contains(strings.Join(got.Warnings, " "), "didn't answer") {
				t.Fatalf("after recover: %s %q", got.State, got.Warnings)
			}
			r.applied(before)
			if c, _ := r.live("homepage"); c.ID != made.ID {
				t.Errorf("settings_up made it again: %s, was %s", c.ID, made.ID)
			}
			if !r.logged("homepage answers") {
				t.Error("the probe didn't run")
			}
		})
	}
}

// Caddy's validate (rule 4.5) through real compose 5.8.1: compose run takes
// --pull=never, the image's /bin/sh as its entrypoint and the engine's
// scratch override naming an immutable image ID. The script's own status
// (validateRefused, for caddy validate's 1) is a refusal; anything else can't
// tell: another status of caddy's, an image with no /bin/sh (compose exits 1),
// compose's own error (no such image, 1). The one-off container it makes is
// gone after (so the dry-run guard that follows passes), and the service's own
// container is never touched. A validate cut short by its bound can't tell,
// and the one-off it leaves running (its compose client killed) troubles
// nothing: the dry-run guard passes beside it, and Docker removes it once its
// command exits (compose sets AutoRemove).
func TestARealCaddyValidateRunsInAOneOffContainer(t *testing.T) {
	r := newReal(t, realOpts{services: []string{"homepage"},
		images: map[string][]string{"v1": {"APPV=1"}, "v2": {"APPV=2", "REFUSE=1"},
			"v3": {"APPV=3", "VALIDATE_EXIT=3"}, "v4": {"APPV=4", "VALIDATE_SLEEP=8s"},
			"v5": {"APPV=5", "REFUSE=1"}},
		shell: map[string]bool{"v1": true, "v2": true, "v3": true, "v4": true}})
	before, ok := r.live("homepage")
	if !ok || !before.Running {
		t.Fatalf("homepage: %+v", before)
	}
	ent, _, err := r.e.Entry("homepage")
	must(t, err)
	oneOffs := func() string {
		return r.sh("ps", "-a", "-q", "--filter", "label=com.docker.compose.oneoff=True",
			"--filter", "label=com.docker.compose.project.working_dir="+r.stackDir)
	}
	if v := r.e.caddyValidates(r.ctx, ent, r.img["v1"]); v != validatePasses {
		t.Errorf("v1 by image ID: %d", v)
	}
	r.sh("tag", r.img["v2"], r.ref) // the candidate on the reference, as rule 4.3 leaves it
	if v := r.e.caddyValidates(r.ctx, ent, r.img["v2"]); v != validateRefuses {
		t.Errorf("v2 by image ID, refusing: %d", v)
	}
	for _, c := range []struct {
		image string
		want  validated
		what  string
	}{
		{r.img["v1"], validatePasses, "v1, even with the service tag pointing to v2"},
		{r.img["v3"], validateCantTell, "v3, caddy exiting 3"},
		{r.img["v5"], validateCantTell, "v5, refusing, but with no /bin/sh"},
	} {
		if v := r.e.caddyValidates(r.ctx, ent, c.image); v != c.want {
			t.Errorf("%s: %d, want %d", c.what, v, c.want)
		}
	}
	if v := r.e.caddyValidates(r.ctx, ent, iid("0")); v != validateCantTell {
		t.Errorf("compose's own error (no such image): %d", v)
	}
	if o := oneOffs(); o != "" {
		t.Errorf("one-off containers left: %s", o)
	}
	r.e.ValidateTimeout = 2 * time.Second
	if v := r.e.caddyValidates(r.ctx, ent, r.img["v4"]); v != validateCantTell {
		t.Errorf("v4, cut short: %d", v)
	}
	if o := oneOffs(); o == "" {
		t.Error("the validate cut short left no one-off running (the test sees nothing)")
	}
	if err := r.e.dryRunGuard(r.ctx, ent, ent.Services, "", guardUpdate); err != nil {
		t.Errorf("the dry-run guard beside the one-off: %v", err)
	}
	for end := time.Now().Add(time.Minute); oneOffs() != ""; time.Sleep(time.Second) {
		if time.Now().After(end) {
			t.Fatalf("the one-off wasn't removed once it exited: %s", oneOffs())
		}
	}
	if after, ok := r.live("homepage"); !ok || after.ID != before.ID || !after.Running {
		t.Errorf("homepage was touched: %+v (was %+v)", after, before)
	}
	if err := r.e.dryRunGuard(r.ctx, ent, ent.Services, "", guardUpdate); err != nil {
		t.Errorf("the dry-run guard after the validates: %v", err)
	}
}

// ---- what the server's stack has that the tests' didn't (PR #47's lows) ----

// anonVolumeOf is the name of the anonymous volume the container named svc
// has at dest.
func (r *realStack) anonVolumeOf(svc, dest string) string {
	r.t.Helper()
	name := r.sh("inspect", "--type", "container", "--format",
		`{{range .Mounts}}{{if eq .Destination "`+dest+`"}}{{.Type}} {{.Name}}{{end}}{{end}}`, svc)
	typ, n, _ := strings.Cut(name, " ")
	if typ != "volume" || !anonNameRE.MatchString(n) {
		r.t.Fatalf("%s has no anonymous volume at %s: %q", svc, dest, name)
	}
	return n
}

// volumeFile reads a file in a volume, from the host.
func (r *realStack) volumeFile(volume, rel string) string {
	r.t.Helper()
	at := r.sh("volume", "inspect", "--format", "{{.Mountpoint}}", volume)
	b, err := os.ReadFile(filepath.Join(at, rel))
	if err != nil {
		return "(" + err.Error() + ")"
	}
	return string(b)
}

// envHas says whether the container named svc was made with kv in its
// environment.
func (r *realStack) envHas(svc, kv string) bool {
	r.t.Helper()
	return slices.Contains(strings.Split(r.sh("inspect", "--type", "container", "--format",
		`{{range .Config.Env}}{{.}}{{"\n"}}{{end}}`, svc), "\n"), kv)
}

// composeAsServer runs compose in the stack's folder as the server's stack
// command does: no -f, so compose reads docker-compose.yml with
// docker-compose.override.yml beside it, and COMPOSE_PROFILES from .env.
func (r *realStack) composeAsServer(args ...string) {
	r.t.Helper()
	c := r.d.cmd(r.ctx, "docker", append([]string{"compose"}, args...)...)
	c.Dir = r.stackDir
	if out, err := c.CombinedOutput(); err != nil {
		r.t.Fatalf("docker compose %v: %v\n%s", args, err, out)
	}
}

// logLen is how many lines the ops have logged so far; loggedSince reads
// those after it.
func (r *realStack) logLen() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.lines)
}

func (r *realStack) loggedSince(n int, sub string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return hasLine(r.lines[n:], sub)
}

// An image that declares a VOLUME (LinuxServer's may): its containers have
// an anonymous volume, which compose's recreate carries over. The put-back
// leaves a stopped new container holding one to compose's recreate, never
// removing it (which would orphan the volume, and the old version would
// start on a new, empty one), so the old version comes back on the same
// volume, with what each version wrote to it.
func TestARealAnonymousVolumeIsCarriedThroughThePutBack(t *testing.T) {
	r := newReal(t, realOpts{services: []string{"sonarr", "sonarr4k"}, volume: "/cache",
		images: map[string][]string{"v1": {"APPV=1", "MARK=/cache/starts"}, "v2": {"APPV=2", "WAL=1", "MARK=/cache/starts"}}})
	r.both("fail-2", "")
	r.pend("sonarr", "v2")
	vols := map[string]string{}
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		vols[svc] = r.anonVolumeOf(svc, "/cache")
	}
	op, err := r.update("sonarr")
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("update: %v (%s)", err, op.State)
	}
	r.putBackPair(op)
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		if got := r.anonVolumeOf(svc, "/cache"); got != vols[svc] {
			t.Errorf("%s's volume at /cache is %s, not the one it had (%s)", svc, got, vols[svc])
		}
		if got := r.volumeFile(vols[svc], "starts"); got != "started by 1\nstarted by 2\nstarted by 1\n" {
			t.Errorf("%s's volume holds %q", svc, got)
		}
		if r.logged("removed " + svc + "'s stopped container") {
			t.Errorf("%s's container, holding its volume, was removed", svc)
		}
	}
}

// The server's stack switches services on with compose profiles
// (COMPOSE_PROFILES in its .env: Plex's, Caddy's, the VPN's) and keeps a
// docker-compose.override.yml beside its compose file, which compose reads
// with it. The engine reads both files (its settings hash, its dry run, its
// recreate): here the Sonarr pair runs in a profile .env switches on, with a
// setting of the override's, and a VPN service sits in a profile left off.
// An update that answers, and one put back, keep the override's setting and
// the label compose's own hash gives it; the service left off is never made,
// and Homepage isn't touched.
func TestARealStackWithProfilesAndAnOverride(t *testing.T) {
	t.Setenv("COMPOSE_PROJECT_NAME", "other-project")
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("put back %v", fail), func(t *testing.T) {
			r := newReal(t, realOpts{services: []string{"sonarr", "sonarr4k", "homepage"},
				images: map[string][]string{"v1": {"APPV=1"}, "v2": {"APPV=2", "WAL=1"}}})
			vpn := "zz-vpn-" + filepath.Base(r.stackDir)
			r.freeNames(vpn)
			r.names = append(r.names, vpn)
			r.more = map[string]string{"sonarr": "    profiles: [\"arr\"]\n", "sonarr4k": "    profiles: [\"arr\"]\n"}
			r.extra = fmt.Sprintf("  vpn:\n    image: %s\n    container_name: %s\n    profiles: [\"vpn\"]\n", r.ref, vpn)
			r.writeCompose()
			must(t, os.WriteFile(filepath.Join(r.stackDir, "docker-compose.override.yml"),
				[]byte("services:\n  sonarr:\n    environment:\n      OVERRIDDEN: \"yes\"\n  sonarr4k:\n    environment:\n      OVERRIDDEN: \"yes\"\n"), 0o644))
			env, err := os.ReadFile(filepath.Join(r.stackDir, ".env"))
			must(t, err)
			must(t, os.WriteFile(filepath.Join(r.stackDir, ".env"), append(env, "COMPOSE_PROFILES=arr\n"...), 0o640))
			home, _ := r.live("homepage")
			r.composeAsServer("up", "-d", "--pull=never")
			if got := r.sh("inspect", "--type", "container", "--format", `{{index .Config.Labels "com.docker.compose.project"}}`, "sonarr"); got != filepath.Base(r.stackDir) {
				t.Fatalf("sonarr belongs to Compose project %s, want %s", got, filepath.Base(r.stackDir))
			}
			ent, ok, err := r.e.Entry("sonarr")
			if err != nil || !ok {
				t.Fatalf("sonarr's entry: %v %v", ok, err)
			}
			hashes := func(when string) {
				t.Helper()
				for _, svc := range []string{"sonarr", "sonarr4k"} {
					c, _ := r.live(svc)
					h, err := r.e.settingsHash(r.ctx, ent, svc, r.ref)
					if err != nil || h != c.Hash || !r.envHas(svc, "OVERRIDDEN=yes") {
						t.Errorf("%s: %s's hash %s (%v), its label %s, the override's setting %v", when, svc, h, err, c.Hash, r.envHas(svc, "OVERRIDDEN=yes"))
					}
				}
			}
			hashes("made from both files")
			r.answers("sonarr")
			r.answers("sonarr4k")
			if fail {
				r.both("fail-2", "")
			}
			r.pend("sonarr", "v2")
			op, err := r.update("sonarr")
			want, runs := "done", "v2"
			if fail {
				want, runs = "rolled_back", "v1"
			}
			if op.State != want {
				t.Fatalf("update: %v (%s)", err, op.State)
			}
			r.runs("sonarr", runs)
			r.runs("sonarr4k", runs)
			r.tagNames(r.ref, runs)
			hashes("after the update")
			if c, ok := r.live("homepage"); !ok || c.ID != home.ID || !c.Running {
				t.Errorf("homepage was touched: %+v", c)
			}
			if _, ok := r.live(vpn); ok {
				t.Error("the service in the profile left off was made")
			}
		})
	}
}

// ---- PR #49's review, round 3 ----

// The killed-recreate case above, but with the app's reference moved by a
// pull outside the Store before recover: recover's settings_up then runs no
// compose (it would bring the new image in with no copies), and compose's
// own stop never comes to end the stop the killed recreate left under way.
// It stops the old container first, waiting that stop out, and starts it
// again, so the app still runs past its grace period (PR #49's review: it
// went down seconds after the op read done).
func TestARealSettingsUpThatCantRunComposeStopsTheOldContainerFirst(t *testing.T) {
	r := newReal(t, realOpts{services: []string{"homepage"}, grace: "8s",
		images: map[string][]string{"v1": {"APPV=1"}, "v2": {"APPV=2"}}})
	before, ok := r.live("homepage")
	if !ok || !before.Running {
		t.Fatalf("homepage: %+v", before)
	}
	r.env["homepage"] = map[string]string{"CHANGED": "by hand"}
	r.writeCompose()
	r.put("homepage", "slowstop", "")
	killed := time.Now()
	op := r.killedApplyAt("homepage", isUp, func(args []string) {
		since := time.Now()
		c := r.d.cmd(r.ctx, "docker", args...)
		must(t, c.Start())
		r.waitTemp("homepage")
		r.waitTerm("homepage", since) // compose's stop of the old one sent: the daemon carries it on
		c.Process.Kill()
		c.Wait()
		killed = time.Now()
	})
	if op.State != "running" {
		t.Fatalf("after the kill: %s", op.State)
	}
	r.sh("tag", r.img["v2"], r.ref) // a pull outside the Store
	r.recover()
	got := r.op(op.ID)
	if got.State != "done" || !strings.Contains(strings.Join(got.Warnings, " "), "names another image") {
		t.Fatalf("after recover: %s %q", got.State, got.Warnings)
	}
	// Past the old container's grace period, when the stop the killed
	// recreate had under way would have landed.
	time.Sleep(time.Until(killed.Add(10 * time.Second)))
	r.runs("homepage", "v1")
	if c, _ := r.live("homepage"); c.ID != before.ID {
		t.Errorf("homepage is another container: %s, was %s", c.ID, before.ID)
	}
	if !r.logged("stopped homepage first") {
		t.Error("the op's log doesn't say it stopped it first")
	}
}

// A pair's live apply-settings whose compose up ends at its first failure
// (sonarr's recreate) while its stop of sonarr4k's old container is under
// way, and whose settings_up can't run compose (a project-level change
// since, which its guard refuses): the daemon carries that stop on after
// compose has gone, so settings_up stops sonarr4k first, then starts it,
// and it still runs past its grace period.
func TestARealLiveSettingsUpOfAPairStopsWhatRunsFirst(t *testing.T) {
	r := newReal(t, realOpts{services: []string{"sonarr", "sonarr4k"}, grace: "8s",
		images: map[string][]string{"v1": {"APPV=1"}}})
	before, ok := r.live("sonarr4k")
	if !ok || !before.Running {
		t.Fatalf("sonarr4k: %+v", before)
	}
	r.env["sonarr"] = map[string]string{"CHANGED": "by hand"}
	r.env["sonarr4k"] = map[string]string{"CHANGED": "by hand"}
	r.writeCompose()
	r.put("sonarr", "slowstop", "")
	r.put("sonarr4k", "slowstop", "")
	var once sync.Once
	var termed time.Time
	failed := make(chan struct{})
	r.run.setBefore(func(args []string) error {
		if !isUp(args) {
			return nil
		}
		once.Do(func() {
			since := time.Now()
			go func() {
				defer close(failed) // also when a helper below fails the test
				// Once compose has sent both old containers their TERM,
				// a project-level change (which settings_up's guard
				// refuses: compose read the project when it began), and
				// sonarr's recreate made to fail (its new container
				// removed, its old one killed so compose goes on to the
				// rename), while sonarr4k's stop is still under way.
				temp := r.waitTemp("sonarr")
				r.waitTerm("sonarr", since)
				r.waitTerm("sonarr4k", since)
				termed = time.Now()
				r.top = netChange
				r.writeCompose()
				r.sh("rm", "-f", temp)
				r.sh("kill", "sonarr")
			}()
		})
		return nil
	})
	op, err := r.e.ApplySettings(r.ctx, "sonarr", Root, nil)
	<-failed
	if termed.IsZero() {
		t.Fatal("sonarr's recreate wasn't made to fail")
	}
	if err != nil || op.State != "done" || !strings.Contains(strings.Join(op.Warnings, " "), "compose's dry run") {
		t.Fatalf("apply-settings: %v (%s %q)", err, op.State, op.Warnings)
	}
	time.Sleep(time.Until(termed.Add(10 * time.Second))) // past sonarr4k's grace period
	r.runs("sonarr4k", "v1")
	if c, _ := r.live("sonarr4k"); c.ID != before.ID {
		t.Errorf("sonarr4k is another container: %s, was %s", c.ID, before.ID)
	}
	if !r.logged("stopped sonarr4k first") {
		t.Error("the op's log doesn't say it stopped sonarr4k first")
	}
}

// What settings_up says to do with a container a cut-short recreate left
// holding its old container's anonymous volume, the old one gone, works:
// renamed and started, it runs with the new settings and that volume, and
// compose takes it as its own (PR #49's review: it said to run aurora-store
// recover, which does nothing for an op that has ended done).
func TestARealSettingsUpsWordsForAnAnonymousVolumeWork(t *testing.T) {
	r := newReal(t, realOpts{services: []string{"homepage"}, grace: "8s", volume: "/cache",
		images: map[string][]string{"v1": {"APPV=1"}}})
	before, ok := r.live("homepage")
	if !ok || !before.Running {
		t.Fatalf("homepage: %+v", before)
	}
	vol := r.anonVolumeOf("homepage", "/cache")
	r.env["homepage"] = map[string]string{"CHANGED": "by hand"}
	r.writeCompose()
	r.put("homepage", "slowstop", "")
	var temp string
	op := r.killedApplyAt("homepage", isUp, func(args []string) {
		since := time.Now()
		c := r.d.cmd(r.ctx, "docker", args...)
		must(t, c.Start())
		temp = r.waitTemp("homepage")
		r.waitTerm("homepage", since)
		c.Process.Kill()
		c.Wait()
		r.sh("rm", "-f", "homepage") // the old one gone; the new one never started
	})
	if got := r.anonVolumeOf(temp, "/cache"); got != vol {
		t.Fatalf("%s holds %q, its old container held %q", temp, got, vol)
	}
	r.recover()
	got := r.op(op.ID)
	ws := strings.Join(got.Warnings, " | ")
	if got.State != "done" || !strings.Contains(ws, "(rename it homepage, then docker start homepage)") ||
		strings.Contains(ws, "aurora-store recover") || strings.Contains(ws, "isn't there") {
		t.Fatalf("after recover: %s %q", got.State, got.Warnings)
	}
	r.sh("rename", temp, "homepage")
	r.sh("start", "homepage")
	r.answers("homepage")
	r.applied(before)
	if got := r.anonVolumeOf("homepage", "/cache"); got != vol {
		t.Errorf("homepage holds %q, want %q", got, vol)
	}
	ent, _, err := r.e.Entry("homepage")
	must(t, err)
	must(t, r.e.dryRunGuard(r.ctx, ent, ent.Services, "", guardPutBack))
	if v := r.run.verbs()["homepage"]; len(v) != 1 || v[0] != "Running" {
		t.Errorf("compose's dry run after it: %v", v)
	}
}

// Plex on VERSION latest, put back onto an old version that fails too, then
// fixed: recover restores it again and has compose make it afresh, never
// starting the old container (a start would download the failed version
// onto the restored files), though its image and settings are unchanged,
// so compose, left the container, would only start it.
func TestARealPlexRestoredAgainIsMadeAfreshWithItsSettingsUnchanged(t *testing.T) {
	r := newPlex(t)
	must(t, os.WriteFile(r.path("plex", "fail-1.41.0"), nil, 0o644))
	r.e.crash = func(step string) bool {
		if step == "phase "+phaseTagged {
			must(t, os.WriteFile(r.path("plex", "fail-1.40.0"), nil, 0o644))
		}
		return false
	}
	op, _ := r.update("plex")
	r.e.crash = nil
	if got := r.op(op.ID); got.State != "rollback_failed" {
		t.Fatalf("%s", got.State)
	}
	was, ok := r.live("plex")
	if !ok || was.Image != r.img["v1"] {
		t.Fatalf("plex after the put-back: %+v", was)
	}
	// Keep the migration prefix so a fresh v1 start leaves this write alone.
	// Recovery must restore the database a second time to remove it.
	r.restored("plex", r.plexDB(), "migrated by 1.40.0")
	r.put("plex", r.plexDB(), "migrated by 1.40.0\nwritten after the first restore")
	must(t, os.Remove(r.path("plex", "fail-1.40.0")))
	n := r.logLen()
	r.recover()
	if got := r.op(op.ID); got.State != "rolled_back" {
		t.Fatalf("recover ends it %s", got.State)
	}
	now, _ := r.live("plex")
	if now.ID == was.ID || now.Image != r.img["v1"] || !now.Running || now.Hash != was.Hash {
		t.Errorf("plex %+v, after %+v: want another container, from v1, running, with the same settings", now, was)
	}
	if !r.loggedSince(n, "removed plex's stopped container, so compose makes it afresh") || r.loggedSince(n, "started plex's old container") {
		r.mu.Lock()
		t.Errorf("recover's log: %q", r.lines[n:])
		r.mu.Unlock()
	}
	if v, err := r.e.containerVersion(r.ctx, "plex"); err != nil || v != "latest" {
		t.Errorf("plex runs on VERSION %q (%v)", v, err)
	}
	r.restored("plex", r.plexDB(), "migrated by 1.40.0")
}
