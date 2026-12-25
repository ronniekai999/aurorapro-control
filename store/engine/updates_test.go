package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"go.yaml.in/yaml/v3"
)

// ---- a fake Docker for the check ----

type updContainer struct {
	image, id, hash string
	running         bool
	restarts        int    // Docker's RestartCount (update_test.go's probes read it)
	cid, finished   string // its own id and State.FinishedAt (update_test.go)
	started         string // its State.StartedAt (update_test.go: set by a start or a compose up)
	version         string // the VERSION it was made with ("" for none)
	project         string // overrides the project's name for this container
	projectDir      string // overrides the project's working directory
	service         string // overrides the Compose service name
	created         time.Time
}

type updDocker struct {
	liveDigest   map[string]string
	mu           sync.Mutex
	calls        []string
	containers   map[string]updContainer   // by name
	images       map[string]string         // a reference or tag -> image id
	digests      map[string][]string       // image id -> RepoDigests
	tags         map[string]int            // image id -> how many tags
	compose      map[string]string         // service -> the reference compose names
	projectDirs  map[string]string         // service -> its Compose project's folder
	projectNames map[string]string         // working directory -> configured project name
	startOptions map[string]map[string]any // service -> resolved Compose startup options
	hashes       map[string]string         // service -> the hash compose gives with the scratch override
	pulls        map[string]string         // repo@digest -> the id a pull brings
	scratch      map[string]string         // service -> the image the scratch override named
	deps         map[string][]string       // service -> the services it depends_on (their images print too)
	removed      map[string]bool           // image ids removed
	failPull     bool
	failTag      bool
	failInspect  map[string]bool // containers whose inspect fails other than "No such"
	failStop     map[string]bool // containers Docker cannot stop
	failImage    map[string]bool // image ids whose digests can't be read (not "No such")
	hangPull     chan struct{}   // closed when a pull starts; the pull then waits for its ctx
	onInspect    func(name string)
	onTag        func()
	onPull       func() // after a pull succeeds
	onPs         func()
	warn         bool // the CLI prints a warning on stderr before every answer
	strict       bool // refuse a command whose context is done, as a cut-short exec would
	// containerd models Docker's containerd image store: RepoTags lists an
	// image's digest references beside its tags, RepoDigests lists
	// <repo>@<target> for each tag, and removing repo@sha256:D also removes
	// every tag of that repository naming the same image (moby's
	// getSameReferences). Off, the fake is the classic store, where
	// RepoTags holds tags alone and removing a reference never takes a tag.
	containerd bool
	// afterTagsRead runs after each read of an image's tag count, with the
	// fake's lock held (it may change the maps, not call the fake).
	afterTagsRead func(id string)
	// For an update (update_test.go): each service's published ports
	// (inspect's JSON), extra lines a dry run prints, a compose up that
	// fails, and a hook after each compose up (with the lock held).
	ports    map[string]string
	mounts   map[string]string // service -> inspect's {{json .Mounts}}
	dryExtra string
	failUp   bool
	onUp     func(svcs []string)
	onStop   func(svcs []string)
	seq      int
	versions map[string]string   // service -> the VERSION compose gives it
	preUp    func(svcs []string) // before a compose up makes containers (lock held)
	preStart func(id string)     // before Docker resolves start's argument (lock held)
	// pending: image ids whose app, asked by docker exec (an app's
	// FirstLogin.Made), says a migration is still to run (exit 1).
	pending map[string]bool
	// temps: containers compose's recreate left under a temporary name
	// (<12 hex>_<service>), by name.
	temps map[string]tempContainer
	// onLive and onMounts run (lock held) before the answer to the put-back's
	// read of a container (live) and of its mounts (anonVolume).
	onLive, onMounts func(name string)
	dryOmit          map[string]bool // services a dry run prints nothing for
	// composeVersion is what compose version --short prints ("" is 5.8.1,
	// the version the guard pins).
	composeVersion string
	failHash       bool // compose config --hash fails
	// refuses: image ids whose Caddy refuses its config (compose run's
	// caddy validate exits 1; step 1.3).
	refuses map[string]bool
	// validate, when set, answers compose run (Caddy's validate) in place of
	// refuses, without the lock. ok false leaves the answer to refuses.
	validate func(ctx context.Context, image string) (out string, err error, ok bool)
	// answerAs: a name docker inspect (runOf's read) answers for with
	// another container, as Docker's fallback to an id's start does for a
	// name it doesn't find.
	answerAs map[string]string
	// created: image id -> its Created date (RFC 3339), for the dates the
	// check reads with one image inspect (step 2.1). An id not listed
	// answers as Docker does for a missing image: no row, and an error.
	created     map[string]string
	imageLabels map[string]string // immutable image ID -> OCI version label
}

type tempContainer struct {
	service, dir     string // its compose labels: service, and project working dir
	project          string // overrides the default project name
	image, made      string // overrides the image ID and original reference
	started, running bool
}

// Output is stdout alone, as system.Exec's: a failed command prints nothing
// there, and compose's warnings go to stderr.
func (d *updDocker) Output(ctx context.Context, name string, args ...string) (string, error) {
	out, err := d.Run(ctx, name, args...)
	if len(args) > 3 && args[3] == imageMetadataFormat {
		return out, err // partial stdout if an image was missing
	}
	if err != nil {
		return "", err
	}
	var keep []string
	for _, l := range strings.Split(out, "\n") {
		if !strings.HasPrefix(l, "WARN") {
			keep = append(keep, l)
		}
	}
	return strings.Join(keep, "\n"), nil
}

func (d *updDocker) Run(ctx context.Context, name string, args ...string) (string, error) {
	if d.strict && ctx.Err() != nil {
		return "", ctx.Err()
	}
	if args[0] == "tag" && d.onTag != nil {
		d.onTag()
	}
	if args[0] == "ps" && d.onPs != nil {
		d.onPs()
	}
	out, err := d.run(ctx, name, args...)
	if args[0] == "pull" && err == nil && d.onPull != nil {
		d.onPull()
	}
	if d.warn {
		return "WARNING: Error loading config file: /root/.docker/config.json\n" + out, err
	}
	return out, err
}

func (d *updDocker) run(ctx context.Context, name string, args ...string) (string, error) {
	d.mu.Lock()
	cmd := name + " " + strings.Join(args, " ")
	d.calls = append(d.calls, cmd)
	last := args[len(args)-1]
	if args[0] == "pull" && d.hangPull != nil {
		d.mu.Unlock()
		close(d.hangPull)
		<-ctx.Done()
		return "", ctx.Err()
	}
	if args[0] == "compose" && hasArg(args, "run") && d.validate != nil {
		f := d.validate
		d.mu.Unlock()
		image, err := validateImage(args[:slices.Index(args, "run")])
		if err != nil {
			return "", err
		}
		if out, err, ok := f(ctx, image); ok {
			return out, err
		}
		d.mu.Lock()
	}
	if len(args) > 2 && args[0] == "inspect" && d.onInspect != nil {
		f := d.onInspect
		d.mu.Unlock()
		f(last)
		d.mu.Lock()
	}
	defer d.mu.Unlock()
	if out, err, ok := d.updateCmd(args); ok {
		return out, err
	}
	switch {
	case len(args) > 2 && args[0] == "inspect" && args[1] == "--type":
		if args[4] == runningManifestFormat {
			return "/" + last + " " + d.containers[last].id + " " + d.liveDigest[last] + "\n", nil
		}
		if d.failInspect[last] {
			return "permission denied while trying to connect to the Docker daemon", errors.New("exit 1")
		}
		c, ok := d.containers[last]
		if !ok {
			return "Error: No such container: " + last, errors.New("exit 1")
		}
		j := func(v any) string { b, _ := json.Marshal(v); return string(b) }
		return fmt.Sprintf("%s %s %s %s %s\n", j("/"+last), j(c.image), j(c.id), j(c.running), j(c.hash)), nil
	case args[0] == "image" && args[1] == "inspect" && args[3] == imageMetadataFormat:
		var rows []string
		var err error
		for _, id := range args[slices.Index(args, "--")+1:] {
			if c, ok := d.created[id]; ok {
				label, _ := json.Marshal(d.imageLabels[id])
				rows = append(rows, id+" "+strconv.Quote(c)+" "+string(label))
			} else {
				err = errors.New("exit 1")
			}
		}
		return strings.Join(rows, "\n") + "\n", err
	case args[0] == "image" && args[1] == "inspect" && args[3] == "{{.Id}}":
		id, ok := d.images[last]
		if !ok {
			return "Error: No such image: " + last, errors.New("exit 1")
		}
		return id + "\n", nil
	case args[0] == "image" && args[1] == "inspect" && args[3] == "{{json .RepoDigests}}":
		if !d.known(last) {
			return "Error response from daemon: No such image: " + last, errors.New("exit 1")
		}
		if d.failImage[last] {
			return "permission denied while trying to connect to the Docker daemon", errors.New("exit 1")
		}
		ds := append([]string(nil), d.digests[last]...)
		for ref, id := range d.images {
			if id == last && strings.Contains(ref, "@") {
				ds = append(ds, ref)
			}
		}
		if d.containerd {
			// The containerd store lists <repo>@<its target> for each tag
			// too: the target is the digest the image is known by.
			var targets []string
			for _, r := range ds {
				if i := strings.LastIndex(r, "@"); i >= 0 {
					targets = append(targets, r[i+1:])
				}
			}
			for ref, id := range d.images {
				if id == last && !strings.Contains(ref, "@") {
					for _, t := range targets {
						ds = append(ds, repoOf(ref)+"@"+t)
					}
				}
			}
		}
		sort.Strings(ds)
		ds = slices.Compact(ds)
		b, _ := json.Marshal(ds)
		return string(b) + "\n", nil
	case args[0] == "image" && args[1] == "inspect" && args[3] == "{{json .RepoTags}}":
		if !d.known(last) {
			return "Error response from daemon: No such image: " + last, errors.New("exit 1")
		}
		// Tags, then (on the containerd store alone) the image's digest
		// references, which that store lists here too.
		names := []string{}
		for i := 0; i < d.tags[last]; i++ {
			names = append(names, fmt.Sprintf("other.example/tag:%d", i))
		}
		for ref, id := range d.images {
			if id == last && (!strings.Contains(ref, "@") || d.containerd) {
				names = append(names, ref)
			}
		}
		if d.afterTagsRead != nil {
			d.afterTagsRead(last)
		}
		sort.Strings(names)
		b, _ := json.Marshal(names)
		return string(b) + "\n", nil
	case args[0] == "image" && args[1] == "rm" && strings.HasPrefix(last, "sha256:"):
		if d.removed == nil {
			d.removed = map[string]bool{}
		}
		d.removed[last] = true
		for ref, id := range d.images {
			if id == last {
				delete(d.images, ref) // its digest references go with it
			}
		}
		return "", nil
	case args[0] == "image" && args[1] == "rm":
		// A tag or a digest reference: the image goes only with its last name.
		id, ok := d.images[last]
		delete(d.images, last)
		if ok && d.containerd && strings.Contains(last, "@sha256:") {
			for ref, other := range d.images {
				if other == id && !strings.Contains(ref, "@") && repoOf(ref) == repoOf(last) {
					delete(d.images, ref)
				}
			}
		}
		if ok {
			named := false
			for _, other := range d.images {
				named = named || other == id
			}
			if !named {
				if d.removed == nil {
					d.removed = map[string]bool{}
				}
				d.removed[id] = true
			}
		}
		return "", nil
	case args[0] == "tag":
		if d.failTag {
			return "Error response from daemon: no", errors.New("exit 1")
		}
		d.images[args[2]] = args[1]
		return "", nil
	case args[0] == "pull":
		id, ok := d.pulls[last]
		if d.failPull || !ok {
			return "error pulling", errors.New("exit 1")
		}
		d.images[last] = id
		return id, nil
	case args[0] == "ps":
		id := strings.TrimPrefix(last, "ancestor=")
		var users []string
		for n, c := range d.containers {
			if c.id == id {
				users = append(users, n)
			}
		}
		return strings.Join(users, "\n"), nil
	case args[0] == "info":
		if d.containerd {
			return "/var/lib/docker\t[[\"driver-type\",\"io.containerd.snapshotter.v1\"]]\n", nil
		}
		return "/var/lib/docker\t[[\"Backing Filesystem\",\"extfs\"],[\"Supports d_type\",\"true\"]]\n", nil
	case args[0] == "images":
		var tags []string
		for ref := range d.images {
			if t, ok := strings.CutPrefix(ref, candidateRepo+":"); ok {
				tags = append(tags, t)
			}
		}
		sort.Strings(tags)
		return strings.Join(tags, "\n"), nil
	case args[0] == "compose" && hasArg(args, "--format"):
		svcs := map[string]any{}
		for _, svc := range args[slices.Index(args, "--format")+2:] {
			ref, ok := d.compose[svc]
			if !ok {
				return "no such service", errors.New("exit 1")
			}
			for _, dep := range d.deps[svc] {
				if _, ok := svcs[dep]; !ok {
					svcs[dep] = map[string]any{"image": "example.com/socket-proxy:1@" + dg("5")}
				}
			}
			config := map[string]any{"image": ref, "environment": map[string]string{"SECRET": "hunter2"}}
			for option, value := range d.startOptions[svc] {
				config[option] = value
			}
			svcs[svc] = config
		}
		b, _ := json.Marshal(map[string]any{"name": d.composeProjectName(args), "services": svcs})
		return "WARN[0000] a warning compose prints on stderr {with braces}\n" + string(b) + "\n", nil
	case args[0] == "compose" && hasArg(args, "--hash") && d.failHash:
		return "service \"x\" refers to undefined volume", errors.New("exit 1")
	case args[0] == "compose" && hasArg(args, "--hash"):
		for i, a := range args {
			if a == "-f" && strings.Contains(args[i+1], "override-") {
				b, err := os.ReadFile(args[i+1])
				if err != nil {
					return "", err
				}
				if d.scratch == nil {
					d.scratch = map[string]string{}
				}
				d.scratch[last] = string(b)
			}
		}
		return last + " " + d.hashes[last] + "\n", nil
	}
	return "", fmt.Errorf("the fake doesn't know %q", cmd)
}

func (d *updDocker) composeProjectName(args []string) string {
	if i := slices.Index(args, "--project-name"); i >= 0 {
		return args[i+1]
	}
	if i := slices.Index(args, "--project-directory"); i >= 0 {
		dir := args[i+1]
		if name := d.projectNames[dir]; name != "" {
			return name
		}
		return filepath.Base(dir)
	}
	return "project"
}

func hasArg(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// known says whether Docker has image id (called with the lock held): one
// a name knows, or a container or the fixture's digests or tag counts and
// not removed since. Docker answers any other with "No such image".
func (d *updDocker) known(id string) bool {
	for _, other := range d.images {
		if other == id {
			return true // named, if only again (a pull after a removal)
		}
	}
	if d.removed[id] {
		return false
	}
	if _, ok := d.digests[id]; ok {
		return true
	}
	if _, ok := d.tags[id]; ok {
		return true
	}
	for _, c := range d.containers {
		if c.id == id {
			return true
		}
	}
	return false
}

func (d *updDocker) saw(sub string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, c := range d.calls {
		if strings.Contains(c, sub) {
			return true
		}
	}
	return false
}

func (r *updRegistry) LocalManifest(_ context.Context, id string) string { return r.manifests[id] }

type updRegistry struct {
	manifests map[string]string
	mu        sync.Mutex
	digests   map[string]string
	asked     []string
}

func (r *updRegistry) Digest(_ context.Context, ref string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked = append(r.asked, ref)
	d, ok := r.digests[ref]
	if !ok {
		return "", errors.New("no answer")
	}
	return d, nil
}

func dg(s string) string  { return "sha256:" + strings.Repeat(s, 64)[:64] }
func iid(s string) string { return "sha256:" + strings.Repeat(s, 64)[:64] }
func hh(s string) string  { return strings.Repeat(s, 64)[:64] }

// updFixture is a stack folder (root's alone, as the test's own uid) and a
// Docker where every entry is current.
func updFixture(t *testing.T) (*Engine, *updDocker, *updRegistry) {
	t.Helper()
	stackDir, stateDir := t.TempDir(), t.TempDir()
	for _, f := range []string{"docker-compose.yml", "docker-compose.override.yml", ".env",
		"seerr/compose.yaml", "monitoring/compose.yaml", "tinyauth/compose.yaml"} {
		p := filepath.Join(stackDir, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("services: {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(stackDir, 0o755); err != nil {
		t.Fatal(err)
	}
	d := &updDocker{containers: map[string]updContainer{}, images: map[string]string{}, digests: map[string][]string{},
		tags: map[string]int{}, compose: map[string]string{}, projectDirs: map[string]string{}, hashes: map[string]string{}, pulls: map[string]string{}}
	reg := &updRegistry{digests: map[string]string{}}
	e := New(stackDir, stateDir, d, nil)
	e.Reg, e.ownerUID = reg, os.Getuid()
	e.freeSpace = func(string) (uint64, error) { return 100 << 30, nil }
	var logMu sync.Mutex
	e.CheckLog = func(l string) { logMu.Lock(); checkLines = append(checkLines, l); logMu.Unlock() }
	checkLines = nil
	ents, err := e.Entries()
	if err != nil {
		t.Fatal(err)
	}
	for i, ent := range ents {
		ref := "example.com/" + ent.Name + ":latest"
		id := fmt.Sprintf("sha256:%064x", 0x1000+i) // never a test's one-letter candidate id
		d.images[ref] = id
		d.digests[id] = []string{"example.com/" + ent.Name + "@" + dg("a")}
		reg.digests[ref] = dg("a")
		for _, svc := range ent.Services {
			d.containers[svc] = updContainer{image: ref, id: id, hash: hh("c"), running: true}
			d.compose[svc] = ref
			d.projectDirs[svc] = ent.Dir
			d.hashes[svc] = hh("c")
		}
	}
	d.deps = map[string][]string{"homepage": {"socket-proxy"}, "autokuma": {"mon-socket-proxy"},
		"beszel-agent": {"mon-socket-proxy"}, "diun": {"mon-socket-proxy"}}
	return e, d, reg
}

// checkLines are the check's log lines in the running test.
var checkLines []string

func stateOf(t *testing.T, e *Engine, name string) EntryState {
	t.Helper()
	u, err := e.UpdateList()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range u.Entries {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("%s isn't in the list", name)
	return EntryState{}
}

// neverChanged fails when the check moved an app's tag or touched a
// container: the only tag it writes is its own candidate's.
func neverChanged(t *testing.T, d *updDocker) {
	t.Helper()
	for _, c := range d.calls {
		f := strings.Fields(c)
		switch {
		case f[1] == "tag" && !strings.HasPrefix(f[3], candidateRepo+":"):
			t.Errorf("the check moved a tag: %s", c)
		case f[1] == "compose" && (hasArg(f, "up") || hasArg(f, "stop") || hasArg(f, "rm") || hasArg(f, "restart") || hasArg(f, "down")):
			t.Errorf("the check ran compose on a container: %s", c)
		case f[1] == "stop" || f[1] == "start" || f[1] == "restart" || f[1] == "rm" || f[1] == "kill":
			t.Errorf("the check touched a container: %s", c)
		case f[1] == "image" && f[2] == "rm" && !strings.HasPrefix(f[3], candidateRepo+":") && !strings.HasPrefix(f[3], rollbackRepo+":") && !strings.Contains(f[3], "@sha256:"):
			t.Errorf("the check removed an image by a name not its own: %s", c)
		case f[1] == "image" && f[2] == "rm" && hasArg(f, "-f"), f[1] == "rmi":
			t.Errorf("the check forced a removal: %s", c)
		case f[1] == "image" && f[2] == "rm" && strings.HasPrefix(f[3], "sha256:"):
			t.Errorf("the check removed an image by its id, which takes a tag added since: %s", c)
		case f[1] == "pull" && !strings.Contains(f[len(f)-1], "@sha256:"):
			t.Errorf("the check pulled by a tag, not a digest: %s", c)
		}
	}
}

// ---- the list ----

func TestTheUpdateListIsStoreAppsThenTheStacksInUpdateAllsOrder(t *testing.T) {
	e, _, _ := updFixture(t)
	if err := os.MkdirAll(e.appDir("bazarr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.recordPath("bazarr"), []byte(`{"app":"bazarr"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ents, err := e.Entries()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, ent := range ents {
		names = append(names, ent.Name)
		for _, svc := range ent.Services {
			if _, ok := ent.Probes[svc]; !ok {
				t.Errorf("%s has no probe for %s", ent.Name, svc)
			}
		}
	}
	want := "bazarr sabnzbd prowlarr sonarr radarr emby plex homepage seerr autokuma beszel-agent diun caddy tinyauth wg-easy"
	if got := strings.Join(names, " "); got != want {
		t.Fatalf("the list is\n  %s\nwant\n  %s", got, want)
	}
	if !ents[0].Own || ents[0].Settings != "/config" || ents[0].Group != GroupStore {
		t.Errorf("a Store app is its own project, with its catalog's settings path: %+v", ents[0])
	}
	for _, ent := range ents {
		switch ent.Name {
		case "sonarr":
			if strings.Join(ent.Services, ",") != "sonarr,sonarr4k" {
				t.Errorf("sonarr is a pair with sonarr4k: %v", ent.Services)
			}
		case "plex":
			if !ent.SelfUpdating {
				t.Error("plex updates itself inside its container")
			}
		case "sabnzbd":
			if p := ent.Probes["sabnzbd"]; p.Path != "/sabnzbd/api?mode=version" {
				t.Errorf("SABnzbd answers under the url_base setup.sh gives it (/sabnzbd): %+v", p)
			}
		case "socket-proxy", "dozzle-socket-proxy", "mon-socket-proxy", "lumi", "ollama-lumi":
			t.Errorf("%s is never on the list", ent.Name)
		}
	}
}

func TestReferencesAreNormalisedAsDockerDoes(t *testing.T) {
	for in, want := range map[string]string{
		"caddy":                              "docker.io/library/caddy",
		"henrygd/beszel-agent":               "docker.io/henrygd/beszel-agent",
		"docker.io/library/caddy":            "docker.io/library/caddy",
		"index.docker.io/library/caddy":      "docker.io/library/caddy",
		"lscr.io/linuxserver/sonarr":         "lscr.io/linuxserver/sonarr",
		"localhost:5000/app":                 "localhost:5000/app",
		"ghcr.io/wg-easy/wg-easy":            "ghcr.io/wg-easy/wg-easy",
		"registry.example.com:5000/x/y":      "registry.example.com:5000/x/y",
		"registry-1.docker.io/library/caddy": "docker.io/library/caddy",
	} {
		if got := normRepo(in); got != want {
			t.Errorf("normRepo(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"caddy:2": "caddy", "lscr.io/linuxserver/emby:beta": "lscr.io/linuxserver/emby",
		"localhost:5000/app:1": "localhost:5000/app", "x/y@" + dg("a"): "x/y", "x/y:1@" + dg("a"): "x/y",
	} {
		if got := repoOf(in); got != want {
			t.Errorf("repoOf(%q) = %q, want %q", in, got, want)
		}
	}
	found, match := digestMatch([]string{"caddy@" + dg("a")}, "docker.io/library/caddy:2", dg("a"))
	if !found || !match {
		t.Error("Docker Hub's short caddy@sha256 matches docker.io/library/caddy")
	}
	for _, c := range []struct{ digests, ref string }{
		{"caddy@" + dg("a"), "caddy:2"},
		{"docker.io/library/caddy@" + dg("a"), "caddy:2"},
		{"henrygd/beszel-agent@" + dg("a"), "henrygd/beszel-agent:latest"},
		{"docker.io/henrygd/beszel-agent@" + dg("a"), "henrygd/beszel-agent:latest"},
	} {
		if found, match := digestMatch([]string{c.digests}, c.ref, dg("a")); !found || !match {
			t.Errorf("%s and %s are one repository", c.digests, c.ref)
		}
	}
	if found, _ := digestMatch([]string{"other/caddy@" + dg("a")}, "caddy:2", dg("a")); found {
		t.Error("another repository's digest isn't this one's")
	}
}

// ---- the check ----

func TestACheckWithNothingNewReadsEveryEntryCurrentAndChangesNothing(t *testing.T) {
	e, d, _ := updFixture(t)
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	u, _ := e.UpdateList()
	if u.Asked != "schedule" || u.Checked.IsZero() || len(u.Entries) != 14 {
		t.Fatalf("the list: %+v", u)
	}
	for _, s := range u.Entries {
		if s.State != StateCurrent {
			t.Errorf("%s reads %s (%s)", s.Name, s.State, s.Reason)
		}
	}
	if d.saw(" pull ") || d.saw(" tag ") {
		t.Error("a check with nothing new pulled or tagged")
	}
	neverChanged(t, d)
	fi, err := os.Stat(e.updatesPath())
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("updates.json is root's 0600: %v %v", fi.Mode(), err)
	}
	if u.UpdateCount() != 0 {
		t.Error("nothing to update")
	}
}

func TestANewerImageIsDownloadedUnderTheStoresOwnNameAndTheAppsTagStays(t *testing.T) {
	e, d, reg := updFixture(t)
	ref := "example.com/sonarr:latest"
	oldID := d.images[ref]
	reg.digests[ref] = dg("b")
	d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := stateOf(t, e, "sonarr")
	if s.State != StateUpdate || s.Reason != ReasonNewImage || s.Candidate != iid("e") || s.Digest != dg("b") {
		t.Fatalf("sonarr: %+v", s)
	}
	if d.images[candidateTag("sonarr")] != iid("e") {
		t.Error("the new image is tagged aurora-store/candidate:sonarr")
	}
	if d.images[ref] != oldID {
		t.Error("the app's own tag moved")
	}
	if !d.saw("pull --quiet example.com/sonarr@" + dg("b")) {
		t.Error("the new image is pulled by its digest")
	}
	neverChanged(t, d)
	u, _ := e.UpdateList()
	if u.UpdateCount() != 1 {
		t.Errorf("one to update, got %d", u.UpdateCount())
	}
}

func TestATagMovedByAPullOutsideTheStoreMakesThatImageTheCandidate(t *testing.T) {
	e, d, reg := updFixture(t)
	ref := "example.com/emby:latest"
	d.images[ref] = iid("f") // a stack update pulled it; the container still runs the old one
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := stateOf(t, e, "emby")
	if s.State != StateUpdate || s.Reason != ReasonTagMoved || s.Candidate != iid("f") || s.Digest != "" {
		t.Fatalf("emby: %+v", s)
	}
	for _, r := range reg.asked {
		if r == ref {
			t.Error("a moved tag needs no registry question")
		}
	}
	neverChanged(t, d)
}

func TestACompositionNamingAnotherReferenceIsJudgedByThatReferenceAlone(t *testing.T) {
	e, d, reg := updFixture(t)
	beta := "example.com/emby:beta"
	d.compose["emby"] = beta // Emby's override moved it to :beta before its container was made again
	reg.digests[beta] = dg("d")
	d.pulls["example.com/emby@"+dg("d")] = iid("d")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := stateOf(t, e, "emby")
	if s.State != StateUpdate || s.Reason != ReasonRefMoved || s.Ref != beta || s.Candidate != iid("d") {
		t.Fatalf("emby: %+v", s)
	}
	if !strings.Contains(d.scratch["emby"], `image: "example.com/emby:latest"`) {
		t.Errorf("the settings hash names the reference its container was made from: %q", d.scratch["emby"])
	}
}

func TestEachStateIsTheFirstThatApplies(t *testing.T) {
	e, d, reg := updFixture(t)
	delete(d.containers, "prowlarr") // missing
	c := d.containers["homepage"]
	c.running = false
	d.containers["homepage"] = c                                     // stopped
	d.compose["autokuma"] = "example.com/autokuma:latest@" + dg("9") // pinned
	delete(reg.digests, "example.com/diun:latest")                   // unreadable
	r4k := d.containers["radarr4k"]
	r4k.id = iid("9")
	d.containers["radarr4k"] = r4k // split
	d.hashes["seerr"] = hh("d")    // settings changed
	// Two at once, the first wins (PR #42's review 10: pinned moved after
	// split passed every test): sonarr pinned and split, radarr split and
	// with its settings changed too.
	d.compose["sonarr"] = "example.com/sonarr:latest@" + dg("9")
	d.compose["sonarr4k"] = d.compose["sonarr"]
	s4k := d.containers["sonarr4k"]
	s4k.id = iid("9")
	d.containers["sonarr4k"] = s4k
	d.hashes["radarr"] = hh("d")
	if err := os.Chmod(filepath.Join(e.StackDir, "tinyauth", "compose.yaml"), 0o666); err != nil { // not root's
		t.Fatal(err)
	}
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"prowlarr": StateMissing, "homepage": StateStopped, "autokuma": StatePinned, "diun": StateUnreadable,
		"radarr": StateSplit, "seerr": StateSettings, "tinyauth": StateNotRoots, "sonarr": StatePinned, "emby": StateCurrent,
	} {
		if s := stateOf(t, e, name); s.State != want {
			t.Errorf("%s reads %q (%s), want %q", name, s.State, s.Reason, want)
		}
	}
	neverChanged(t, d)
}

func TestNotRootsIsJudgedBeforeCompose(t *testing.T) {
	e, d, _ := updFixture(t)
	if err := os.Chmod(filepath.Join(e.StackDir, ".env"), 0o664); err != nil {
		t.Fatal(err)
	}
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateNotRoots {
		t.Fatalf("a group-writable .env: %+v", s)
	}
	for _, c := range d.calls {
		if strings.Contains(c, "compose --project-directory "+e.StackDir+" ") {
			t.Fatalf("compose ran in a project that isn't root's alone: %s", c)
		}
	}
	link := filepath.Join(e.StackDir, "monitoring", "compose.yaml")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(e.StackDir, "docker-compose.yml"), link); err != nil {
		t.Fatal(err)
	}
	if err := e.rootOnly(UpdateEntry{Dir: filepath.Join(e.StackDir, "monitoring"), Files: []string{"compose.yaml"}}); err == nil || !strings.Contains(err.Error(), "is a link") {
		t.Errorf("a linked compose file: %v", err)
	}
}

func TestTheFailedLastTimeMarkLastsWhileItsCandidateDoes(t *testing.T) {
	e, d, reg := updFixture(t)
	ref := "example.com/sonarr:latest"
	reg.digests[ref] = dg("b")
	d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.writeUpdates(Updates{Entries: []EntryState{{Name: "sonarr", Failed: dg("b"), Candidate: iid("e")}}}); err != nil {
		t.Fatal(err)
	}
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateFailed || s.Failed != dg("b") {
		t.Fatalf("the candidate that failed is still the one: %+v", s)
	}
	reg.digests[ref] = dg("7")
	d.pulls["example.com/sonarr@"+dg("7")] = iid("7")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateUpdate || s.Failed != "" {
		t.Fatalf("another candidate drops the mark: %+v", s)
	}
}

func TestAReplacedCandidateIsRemovedOnlyWhenNothingHoldsIt(t *testing.T) {
	e, d, reg := updFixture(t)
	ref := "example.com/sonarr:latest"
	reg.digests[ref] = dg("b")
	d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	reg.digests[ref] = dg("7")
	d.pulls["example.com/sonarr@"+dg("7")] = iid("7")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !d.removed[iid("e")] {
		t.Error("the replaced candidate, untagged and unused, is removed")
	}
	d.tags[iid("7")] = 1 // another tag names it too
	reg.digests[ref] = dg("8")
	d.pulls["example.com/sonarr@"+dg("8")] = iid("8")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if d.removed[iid("7")] {
		t.Error("a replaced candidate another tag still names stays")
	}
}

func TestShortOfSpaceTheCheckDownloadsNothingAndSaysSo(t *testing.T) {
	e, d, reg := updFixture(t)
	e.freeSpace = func(string) (uint64, error) { return 9 << 30, nil }
	reg.digests["example.com/sonarr:latest"] = dg("b")
	d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if d.saw(" pull ") {
		t.Error("it pulled with under 10 GiB free")
	}
	u, _ := e.UpdateList()
	if !strings.Contains(u.Note, "10 GiB") {
		t.Errorf("the list says so: %q", u.Note)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateUnreadable || !strings.Contains(s.Reason, "10 GiB") {
		t.Errorf("sonarr: %+v", s)
	}
}

func TestComposeOutputNeverReachesTheList(t *testing.T) {
	e, d, _ := updFixture(t)
	d.compose["emby"] = "SECRET=hunter2 not a reference" // and the JSON's environment holds SECRET=hunter2 for every service
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(e.updatesPath())
	if strings.Contains(string(b), "hunter2") || strings.Contains(string(b), "WARN") {
		t.Fatalf("compose's output reached updates.json: %s", b)
	}
	if len(checkLines) == 0 {
		t.Fatal("the check logs its lines")
	}
	for _, l := range checkLines {
		if strings.Contains(l, "hunter2") || strings.Contains(l, "WARN") || strings.Contains(l, "SECRET") {
			t.Errorf("compose's output reached the log: %q", l)
		}
	}
	if s := stateOf(t, e, "emby"); s.State != StateUnreadable || s.Ref != "" {
		t.Errorf("emby: %+v", s)
	}
}

// ---- Check now and the schedule ----

func TestCheckNowIsBusyWhileTheLockIsHeldAndWaitsFifteenMinutes(t *testing.T) {
	e, _, _ := updFixture(t)
	now := time.Date(2026, 12, 5, 20, 0, 0, 0, time.UTC)
	e.Now = func() time.Time { return now }
	e.mu.Lock()
	if _, _, err := e.CheckNow(); !errors.Is(err, ErrBusy) {
		t.Fatalf("an op holds the lock: %v", err)
	}
	e.mu.Unlock()
	run, started, err := e.CheckNow()
	if err != nil || !started.Equal(now) {
		t.Fatal(err, started)
	}
	u, _ := e.UpdateList()
	if !u.Checking || !u.Started.Equal(now) {
		t.Errorf("a check under way shows: %+v", u)
	}
	run(context.Background())
	if u, _ := e.UpdateList(); u.Checking || u.Asked != "person" {
		t.Errorf("after it: %+v", u)
	}
	now = now.Add(14 * time.Minute)
	var soon *ErrCheckSoon
	if _, _, err := e.CheckNow(); !errors.As(err, &soon) {
		t.Fatalf("within 15 minutes: %v", err)
	}
	now = now.Add(2 * time.Minute)
	run, _, err = e.CheckNow()
	if err != nil {
		t.Fatalf("after 15 minutes: %v", err)
	}
	run(context.Background())
	if !e.mu.TryLock() {
		t.Fatal("a check lets go of the lock when it ends")
	}
	e.mu.Unlock()
}

func TestAStopCutsTheCheckShortAndKeepsTheLastList(t *testing.T) {
	e, _, _ := updFixture(t)
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	before, _ := e.UpdateList()
	stop := make(chan struct{})
	close(stop)
	e.Stopping = stop
	if err := e.NightlyCheck(context.Background()); err == nil {
		t.Fatal("a stopping engine checks nothing")
	}
	after, _ := e.UpdateList()
	if !after.Checked.Equal(before.Checked) {
		t.Error("the last list stays")
	}
}

func TestTheNightlyCheckIsAt0317InIndianapolis(t *testing.T) {
	// Fixed instants, not the zone the code names: 03:17 Eastern is 08:17
	// UTC in standard time and 07:17 UTC in daylight time.
	utc := func(mo time.Month, d, h, mi int) time.Time { return time.Date(2026, mo, d, h, mi, 0, 0, time.UTC) }
	for _, c := range []struct{ now, want time.Time }{
		{utc(12, 5, 20, 0), utc(12, 6, 8, 17)},
		{utc(12, 6, 8, 16), utc(12, 6, 8, 17)},
		{utc(12, 6, 8, 17), utc(12, 7, 8, 17)},
		{utc(7, 1, 12, 0), utc(7, 2, 7, 17)},
		{utc(3, 8, 6, 0), utc(3, 8, 7, 17)},   // 01:00 EST: clocks go forward at 2:00
		{utc(11, 1, 3, 0), utc(11, 1, 8, 17)}, // 23:00 EDT the night before: and back at 2:00
	} {
		if got := NextNightly(c.now); !got.Equal(c.want) {
			t.Errorf("after %v: %v, want %v", c.now, got.UTC(), c.want)
		}
	}
	// The zone is embedded, so a server without zoneinfo keeps the time.
	f, err := parser.ParseFile(token.NewFileSet(), "updatecheck.go", nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	embedded := false
	for _, im := range f.Imports {
		embedded = embedded || (im.Path.Value == `"time/tzdata"` && im.Name != nil && im.Name.Name == "_")
	}
	if !embedded {
		t.Error(`updatecheck.go imports _ "time/tzdata"`)
	}
}

func TestTheNightlyCleanUpTakesOnlyTheCandidatesOfEntriesGoneFromTheList(t *testing.T) {
	e, d, reg := updFixture(t)
	d.images[candidateTag("gone-app")] = iid("9")
	d.images["example.com/gone-app@"+dg("9")] = iid("9") // pulled by its digest, as the check pulls
	reg.digests["example.com/sonarr:latest"] = dg("b")   // sonarr has a candidate of its own, which stays
	d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !d.saw("image rm " + candidateTag("gone-app")) {
		t.Error("a removed app's candidate goes")
	}
	if _, ok := d.images["example.com/gone-app@"+dg("9")]; ok || !d.removed[iid("9")] {
		t.Error("a removed app's candidate image goes, not just its tag: its digest reference too")
	}
	for _, c := range d.calls {
		if c == "docker image rm "+candidateTag("sonarr") {
			t.Error("a listed entry's candidate stays")
		}
	}
	if d.images[candidateTag("sonarr")] != iid("e") {
		t.Error("sonarr's candidate is still tagged")
	}
	neverChanged(t, d)
}

// ---- the review's cases (PR #42) ----

func TestEntriesWithDependenciesAreReadByTheirOwnImage(t *testing.T) {
	e, d, _ := updFixture(t)
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"homepage", "autokuma", "beszel-agent", "diun"} {
		if s := stateOf(t, e, name); s.State != StateCurrent || s.Ref != "example.com/"+name+":latest" {
			t.Errorf("%s, which depends on a socket proxy: %+v", name, s)
		}
	}
	b, _ := os.ReadFile(e.updatesPath())
	if strings.Contains(string(b), "hunter2") || strings.Contains(string(b), "socket-proxy") {
		t.Fatalf("compose's JSON reached updates.json: %s", b)
	}
	_ = d
}

func TestAnUntaggedCandidateIsRemovedNotLeftUnderItsDigest(t *testing.T) {
	e, d, reg := updFixture(t)
	ref := "example.com/sonarr:latest"
	reg.digests[ref] = dg("b")
	d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	reg.digests[ref] = dg("a") // the registry is back on the running image's digest
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateCurrent {
		t.Fatalf("sonarr: %+v", s)
	}
	if !d.removed[iid("e")] {
		t.Error("untagging alone leaves a pulled-by-digest image on disk: its digest references are removed too")
	}
	neverChanged(t, d)
}

func TestACandidateReplacedAfterAnEarlyStateIsStillRemoved(t *testing.T) {
	e, d, reg := updFixture(t)
	ref := "example.com/sonarr:latest"
	reg.digests[ref] = dg("b")
	d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	c := d.containers["sonarr"]
	c.running = false
	d.containers["sonarr"] = c
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateStopped || s.Candidate != iid("e") {
		t.Fatalf("stopped, keeping its last candidate: %+v", s)
	}
	c.running = true
	d.containers["sonarr"] = c
	reg.digests[ref] = dg("7")
	d.pulls["example.com/sonarr@"+dg("7")] = iid("7")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !d.removed[iid("e")] {
		t.Error("the candidate the tag named, replaced after a stopped check, is removed")
	}
}

func TestAnImageAContainerUsesIsNeverRemoved(t *testing.T) {
	e, d, reg := updFixture(t)
	ref := "example.com/sonarr:latest"
	reg.digests[ref] = dg("b")
	d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	d.containers["someone-else"] = updContainer{image: "x", id: iid("e"), running: false}
	reg.digests[ref] = dg("7")
	d.pulls["example.com/sonarr@"+dg("7")] = iid("7")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if d.removed[iid("e")] {
		t.Error("a container still uses the old candidate: it stays")
	}
}

func TestACandidateStillUnderItsTagIsntDownloadedAgain(t *testing.T) {
	e, d, reg := updFixture(t)
	ref := "example.com/sonarr:latest"
	reg.digests[ref] = dg("b")
	d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
	for i := 0; i < 2; i++ {
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	for _, c := range d.calls {
		if strings.Contains(c, " pull ") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("pulled %d times, want once", n)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateUpdate || s.Candidate != iid("e") {
		t.Errorf("sonarr: %+v", s)
	}
}

func TestNoCheckRunsWhileAnOpWasntPutBack(t *testing.T) {
	e, d, _ := updFixture(t)
	dir := filepath.Join(e.journalDir(), "20261205-000000-abcd")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "op.json"), []byte(`{"id":"20261205-000000-abcd","kind":"install","app":"bazarr","state":"rollback_failed"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.CheckNow(); err == nil || !strings.Contains(err.Error(), "wasn't finished or put back") {
		t.Fatalf("Check now: %v", err)
	}
	if err := e.NightlyCheck(context.Background()); err == nil || !strings.Contains(err.Error(), "skipped") {
		t.Fatalf("the nightly: %v", err)
	}
	if len(d.calls) != 0 {
		t.Errorf("a refused check ran %v", d.calls)
	}
	if !e.mu.TryLock() {
		t.Fatal("a refused check lets go of the lock")
	}
	e.mu.Unlock()
}

func TestAStopBetweenEntriesOrDuringAPullKeepsTheLastList(t *testing.T) {
	for _, at := range []string{"emby", "wg-easy", "pull"} {
		t.Run(at, func(t *testing.T) {
			e, d, reg := updFixture(t)
			if err := e.NightlyCheck(context.Background()); err != nil {
				t.Fatal(err)
			}
			before, _ := e.UpdateList()
			d.mu.Lock()
			d.calls = nil
			d.mu.Unlock()
			stop := make(chan struct{})
			e.Stopping = stop
			var once sync.Once
			switch at {
			case "pull":
				reg.digests["example.com/sonarr:latest"] = dg("b")
				d.hangPull = make(chan struct{})
				go func() { <-d.hangPull; once.Do(func() { close(stop) }) }()
			default:
				d.onInspect = func(name string) {
					if name == at {
						once.Do(func() { close(stop) })
					}
				}
			}
			done := make(chan error, 1)
			go func() { done <- e.NightlyCheck(context.Background()) }()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("a stopped check says so")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("a stop didn't cut the check short")
			}
			after, _ := e.UpdateList()
			if !after.Checked.Equal(before.Checked) || !strings.Contains(after.Note, "cut short") {
				t.Errorf("the last list stays, marked: %+v", after)
			}
			if d.saw("images --format") {
				t.Error("no clean-up after a check cut short")
			}
		})
	}
}

func TestAProjectNamingAnEnvFileTheListDoesntKnowIsntRoots(t *testing.T) {
	e, _, _ := updFixture(t)
	p := filepath.Join(e.StackDir, "seerr", "compose.yaml")
	if err := os.WriteFile(p, []byte("services:\n  seerr:\n    env_file: ./seerr.env\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "seerr"); s.State != StateNotRoots || s.Reason != ReasonUncheckedFiles {
		t.Fatalf("seerr: %+v", s)
	}
	envFile := filepath.Join(e.StackDir, "wg-easy-init.env")
	if err := os.WriteFile(envFile, []byte("X=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(envFile, 0o666); err != nil {
		t.Fatal(err)
	}
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateNotRoots || s.Reason != ReasonNotRoots {
		t.Fatalf("wg-easy's env file, writable by others, is read for every service of the stack: %+v", s)
	}
}

func TestDozzleCopiesNothingAndReferencesHaveNoDotParts(t *testing.T) {
	e, _, _ := updFixture(t)
	for _, id := range []string{"dozzle", "bazarr"} {
		if err := os.MkdirAll(e.appDir(id), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(e.recordPath(id), []byte(`{"app":"`+id+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"dozzle", "bazarr"} {
		ent, ok, err := e.Entry(name)
		if err != nil || !ok {
			t.Fatal(name, err)
		}
		want := map[string]string{"dozzle": "", "bazarr": "/config"}[name]
		if ent.Settings != want {
			t.Errorf("%s's settings path is %q, want %q", name, ent.Settings, want)
		}
	}
	for ref, want := range map[string]bool{
		"lscr.io/linuxserver/sonarr:latest": true, "caddy:2": true, "localhost:5000/a/b:1": true,
		"example.com/../etc:1": false, "example.com//x:1": false, "a/./b": false, "-x": false, "x y": false,
	} {
		if got := validRef(ref); got != want {
			t.Errorf("validRef(%q) = %v", ref, got)
		}
	}
}

// ---- the second review's cases ----

// envFileForms are compose texts and the env files the engine reads them as
// naming; envFileOtherForms are every other form compose takes, which the
// engine refuses or reads as an env file the list doesn't know.
var envFileForms = map[string]string{
	"services:\n  a:\n    env_file: ./a.env\n":                                                                "a.env",
	"services:\n  a:\n    env_file: [\"x.env\", 'y.env']\n":                                                   "x.env y.env",
	"services:\n  a:\n    env_file:\n      - x.env\n      - ./y.env\n    image: z\n":                          "x.env y.env",
	"services:\n  a:\n    env_file:\n      # note\n      - path: ./w.env\n        required: false\n":          "w.env",
	"services:\n  a:\n    image: z # env_file in a comment\n":                                                 "",
	"services:\n  a:\n    env_file: .env\n":                                                                   ".env",
	"services:\n  a:\n    env_file:\n    - ./i.env\n    - path: j.env\n      required: false\n    image: z\n": "i.env j.env",
	"services:\r\n  a:\r\n    env_file: ./c.env\r\n":                                                          "c.env",
	"x-app: &app\n  restart: always\nservices:\n  a:\n    <<: *app\n    command: [\"a\\\\.b\", \"it's\"]\n":   "",
	"services:\n  a:\n    command: \"over\n      two lines\"\n":                                               "",
}

var envFileOtherForms = []string{
	"include:\n  - other.yaml\n",
	"services:\n  a:\n    extends:\n      file: base.yaml\n      service: b\n",
	"services:\n  a:\n    env_file: ${HOME}/x.env\n",
	"services:\n  a:\n    env_file: /etc/x.env\n",
	"services:\n  a:\n    env_file: {path: x.env}\n",
	"services:\n  a:\n    env_file:\n      - path: x.env\n        other: y\n",
	"services:\n  a:\n    \"env_file\": ./s.env\n",
	"services:\n  a:\n    'env_file': ./s.env\n",
	"services:\n  a: {image: x, env_file: ./s.env}\n",
	"x-e: &e {env_file: ./s.env}\nservices:\n  a:\n    <<: *e\n",
	"{\"services\": {\"a\": {\"env_file\": \"./s.env\"}}}\n",
	"{include: [other.yaml]}\n",
	"\"include\":\n  - other.yaml\n",
	"services:\n  a:\n    env_file:\n    - ./i.env\n    - {path: k.env}\n",
	"services:\n  a:\n    \"env\\x5ffile\": ./evil.env\n",
	"\"incl\\x75de\": [./o.yml]\n",
	"services:\n  a:\n    \"ext\\x65nds\": {file: ./o.yml, service: o}\n",
	"services:\n  a:\n    ? env_file\n    : ./evil.env\n",
	"services:\n  a:\n    ? |-\n      env_file\n    : ./evil.env\n",
	"x-k: &k env_file\nservices:\n  a:\n    *k : ./evil.env\n",
	"services:\n  a:\n    <<: [env_file: ./evil.env]\n",
	"x-l: &l [env_file: ./e.env]\nservices:\n  a:\n    <<: *l\n",
	"services:\n  svc: {labels: {a: \"b #\"}, image: x, env_file: ./evil.env}\n",
	"services:\n  a:\n    label_file: ./labels\n",
	"services:\n  a:\n    image: x\n---\nservices:\n  b:\n    env_file: ./evil.env\n",
	"services:\n  a:\n    env_file: \".env #x\"\n",
	// From the fifth review: tags, anchors before quoted keys, aliases in
	// flow mappings, false comments, lone line breaks, a quoted comma.
	"services:\n  a:\n    !!binary ZW52X2ZpbGU=: x.env\n",
	"services:\n  a:\n    !!str \"env\\x5ffile\": evil.env\n",
	"services:\n  a:\n    &k \"env_file\": evil.env\n",
	"!!str \"incl\\x75de\": [o.yaml]\n",
	"services:\n  app: {image: alpine, x-n: &n \" # \", env_file: evil.env}\n",
	"x-k: &a env_file\nservices:\n  app: {image: alpine, *a : evil.env}\n",
	"services:\n  a:\n    image: alpine #\r    env_file: evil.env\n",
	"services:\n  a:\n    image: alpine #\u0085    env_file: evil.env\n",
	"services:\n  a:\n    env_file: [\"wg-easy-init.env,.env\"]\n",
}

func TestEnvFilesAreReadOrRefusedInEveryForm(t *testing.T) {
	for text, want := range envFileForms {
		got, err := composeEnvFiles(text)
		if err != nil || strings.Join(got, " ") != want {
			t.Errorf("%q: %v %v, want %q", text, got, err, want)
		}
	}
	// Every other form compose takes is either refused, or read as the env
	// file it names, which the list then doesn't know: caught either way.
	known := map[string]bool{".env": true, "wg-easy-init.env": true}
	caught := func(text string) bool {
		got, err := composeEnvFiles(text)
		if err != nil {
			return true
		}
		for _, n := range got {
			if !known[n] {
				return true
			}
		}
		return false
	}
	for _, text := range envFileOtherForms {
		if !caught(text) {
			got, err := composeEnvFiles(text)
			t.Errorf("%q slipped past: %v %v", text, got, err)
		}
	}
	// Several documents are refused whatever they name.
	if _, err := composeEnvFiles("services: {}\n---\nservices: {}\n"); err == nil {
		t.Error("a file of several documents is refused")
	}
	// The repo's own copies of the server's files name wg-easy's alone.
	for f, want := range map[string]string{"../../server/docker-compose.yml": "wg-easy-init.env", "../../server/monitoring/compose.yaml": ""} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		got, err := composeEnvFiles(string(b))
		if err != nil || strings.Join(got, " ") != want {
			t.Errorf("%s: %v %v, want %q", f, got, err, want)
		}
	}
}

func TestAnEnvFileTheStackDoesntKnowIsCaughtThoughItKnowsAnother(t *testing.T) {
	e, _, _ := updFixture(t)
	override := filepath.Join(e.StackDir, "docker-compose.override.yml")
	// An indentless list, as a hand-written override may have it.
	if err := os.WriteFile(override, []byte("services:\n  sonarr:\n    env_file:\n    - ./sonarr-extra.env\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tiny := filepath.Join(e.StackDir, "tinyauth", "compose.yaml")
	if err := os.WriteFile(tiny, []byte("services:\n  tinyauth:\n    env_file: .env\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateNotRoots {
		t.Errorf("an env file the list doesn't know, in the stack's override: %+v", s)
	}
	if s := stateOf(t, e, "tinyauth"); s.State != StateCurrent {
		t.Errorf("env_file: .env is the .env already checked: %+v", s)
	}
}

func TestTheFirstStateThatAppliesWinsWhenTwoDo(t *testing.T) {
	e, d, reg := updFixture(t)
	// stopped and not root's (the stack's .env writable by others): stopped.
	c := d.containers["homepage"]
	c.running = false
	d.containers["homepage"] = c
	if err := os.Chmod(filepath.Join(e.StackDir, ".env"), 0o666); err != nil {
		t.Fatal(err)
	}
	// missing and stopped: missing.
	delete(d.containers, "radarr4k")
	r := d.containers["radarr"]
	r.running = false
	d.containers["radarr"] = r
	// not root's and pinned (seerr): not root's, and compose never runs there.
	d.compose["seerr"] = "example.com/seerr:latest@" + dg("9")
	if err := os.Chmod(filepath.Join(e.StackDir, "seerr", "compose.yaml"), 0o666); err != nil {
		t.Fatal(err)
	}
	// pinned and no registry answer (autokuma): pinned, never asked.
	d.compose["autokuma"] = "example.com/autokuma:latest@" + dg("9")
	delete(reg.digests, "example.com/autokuma:latest@"+dg("9"))
	// settings changed and no registry answer (diun): settings changed, never asked.
	d.hashes["diun"] = hh("d")
	delete(reg.digests, "example.com/diun:latest")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"homepage": StateStopped, "radarr": StateMissing, "seerr": StateNotRoots,
		"autokuma": StatePinned, "diun": StateSettings, "sonarr": StateNotRoots,
	} {
		if s := stateOf(t, e, name); s.State != want {
			t.Errorf("%s reads %q (%s), want %q", name, s.State, s.Reason, want)
		}
	}
	for _, c := range d.calls {
		if strings.Contains(c, filepath.Join(e.StackDir, "seerr")) {
			t.Errorf("compose ran in a project that isn't root's alone: %s", c)
		}
	}
	for _, ref := range reg.asked {
		if strings.Contains(ref, "autokuma") || strings.Contains(ref, "diun") {
			t.Errorf("the registry was asked for %s, already pinned or settings changed", ref)
		}
	}
	// split and settings changed on one entry: split.
	if err := os.Chmod(filepath.Join(e.StackDir, ".env"), 0o644); err != nil {
		t.Fatal(err)
	}
	s4k := d.containers["sonarr4k"]
	s4k.id = iid("9")
	d.containers["sonarr4k"] = s4k
	d.hashes["sonarr"] = hh("d")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateSplit {
		t.Errorf("split and settings changed: %+v", s)
	}
}

func TestAContainerIsReadOnlyByItsOwnName(t *testing.T) {
	e, d, _ := updFixture(t)
	d.mu.Lock()
	inner := d.containers["emby"]
	d.mu.Unlock()
	e.Run = nameSwap{d, "emby", inner}
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "emby"); s.State != StateMissing {
		t.Errorf("docker inspect answered for another container's id: %+v", s)
	}
}

// nameSwap answers an inspect of name with another container's name, as
// docker inspect does when it falls back to an id's start.
type nameSwap struct {
	d    *updDocker
	name string
	c    updContainer
}

func (n nameSwap) Run(ctx context.Context, name string, args ...string) (string, error) {
	if len(args) > 2 && args[0] == "inspect" && args[len(args)-1] == n.name {
		return `"/someone-else" "x" "` + n.c.id + `" true ""` + "\n", nil
	}
	return n.d.Run(ctx, name, args...)
}

func TestTheFailedMarkHoldsWhenThatImageIsPulledOntoTheTag(t *testing.T) {
	e, d, reg := updFixture(t)
	ref := "example.com/sonarr:latest"
	reg.digests[ref] = dg("b")
	d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.writeUpdates(Updates{Entries: []EntryState{{Name: "sonarr", Failed: dg("b"), Candidate: iid("e"), Digest: dg("b")}}}); err != nil {
		t.Fatal(err)
	}
	d.images[ref] = iid("e") // a pull outside the Store put the failed image on the tag
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateFailed {
		t.Errorf("the image that failed, now under the tag, still reads failed last time: %+v", s)
	}
}

// containerd's own folder counts for the 10 GiB on the containerd image
// store, where it keeps the images, and not under the classic store, where
// it holds none (PR #42's review 8).
func TestContainerdsOwnStoreCountsForTheTenGiB(t *testing.T) {
	for _, store := range []bool{true, false} {
		t.Run(fmt.Sprintf("containerd %v", store), func(t *testing.T) {
			e, d, reg := updFixture(t)
			d.containerd = store
			old := containerdRoot
			containerdRoot = t.TempDir()
			defer func() { containerdRoot = old }()
			e.freeSpace = func(p string) (uint64, error) {
				if p == containerdRoot {
					return 1 << 30, nil
				}
				return 100 << 30, nil
			}
			reg.digests["example.com/sonarr:latest"] = dg("b")
			d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
			if err := e.NightlyCheck(context.Background()); err != nil {
				t.Fatal(err)
			}
			if d.saw(" pull ") == store {
				t.Errorf("pulled %v with containerd's disk short", d.saw(" pull "))
			}
		})
	}
}

func TestTheNightlyCheckWaitsForAnOp(t *testing.T) {
	e, _, _ := updFixture(t)
	e.mu.Lock()
	done := make(chan error, 1)
	go func() { done <- e.NightlyCheck(context.Background()) }()
	select {
	case <-done:
		t.Fatal("the nightly ran while an op held the lock")
	case <-time.After(100 * time.Millisecond):
	}
	e.mu.Unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the nightly never ran once the op ended")
	}
	if u, _ := e.UpdateList(); u.Asked != "schedule" {
		t.Errorf("after it: %+v", u)
	}
}

func TestTheSoonAnswerSaysUnderAMinute(t *testing.T) {
	if got := (&ErrCheckSoon{Wait: 20 * time.Second}).Error(); !strings.HasSuffix(got, "under a minute") {
		t.Error(got)
	}
	if got := (&ErrCheckSoon{Wait: 61 * time.Second}).Error(); !strings.HasSuffix(got, "1 minute") {
		t.Error(got)
	}
}

func TestTheFailedMarkSurvivesAnEarlyStateInBetween(t *testing.T) {
	e, d, reg := updFixture(t)
	ref := "example.com/sonarr:latest"
	reg.digests[ref] = dg("b")
	d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.writeUpdates(Updates{Entries: []EntryState{{Name: "sonarr", Failed: dg("b"), Candidate: iid("e"), Digest: dg("b")}}}); err != nil {
		t.Fatal(err)
	}
	c := d.containers["sonarr"]
	c.running = false
	d.containers["sonarr"] = c
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.running = true
	d.containers["sonarr"] = c
	d.images[ref] = iid("e") // then the failed image is pulled onto the tag
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateFailed {
		t.Errorf("a stopped check in between forgot which image failed: %+v", s)
	}
}

func TestADraftWhoseFileIsGoneHasUnknownCopies(t *testing.T) {
	e, _, _ := updFixture(t)
	if err := os.MkdirAll(e.appDir("someapp"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.recordPath("someapp"), []byte(`{"app":"someapp","draft":"20261201T120000000000000-someapp"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if f, ok, err := e.Lookup("someapp"); err != nil || !ok || f.App.ID != "" {
		t.Fatalf("the draft's record alone, its file gone: %+v %v %v", f, ok, err)
	}
	ent, ok, err := e.Entry("someapp")
	if err != nil || !ok || ent.Settings != SettingsUnknown {
		t.Fatalf("%+v %v %v", ent, ok, err)
	}
}

func TestARecordedCandidateTheTagLeftIsStillRemoved(t *testing.T) {
	e, d, reg := updFixture(t)
	ref := "example.com/sonarr:latest"
	reg.digests[ref] = dg("7")
	d.pulls["example.com/sonarr@"+dg("7")] = iid("7")
	// The last check recorded candidate e, but a stop cut its removal short
	// after the tag had moved on to 8.
	d.images[candidateTag("sonarr")] = iid("8")
	d.images["example.com/sonarr@"+dg("8")] = iid("8") // both pulled by digest, so held by it
	d.images["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.writeUpdates(Updates{Entries: []EntryState{{Name: "sonarr", Candidate: iid("e"), Digest: dg("b")}}}); err != nil {
		t.Fatal(err)
	}
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !d.removed[iid("e")] || !d.removed[iid("8")] {
		t.Errorf("both the recorded and the tagged old candidates go: %v", d.removed)
	}
}

func TestAComposeFileOverOneMiBIsntRoots(t *testing.T) {
	e, _, _ := updFixture(t)
	big := "services: {}\n" + strings.Repeat("# padding\n", 120000)
	if err := os.WriteFile(filepath.Join(e.StackDir, "seerr", "compose.yaml"), []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "seerr"); s.State != StateNotRoots {
		t.Errorf("a compose file over 1 MiB, which the check would read only in part: %+v", s)
	}
}

func TestARemovalRunsOnPastAStop(t *testing.T) {
	// The stop comes right after the download, before its image is read
	// (PR #42's review 9: firing it at the tag left the read unpinned), or
	// while the tag is being moved.
	for _, at := range []string{"pull", "tag"} {
		t.Run(at, func(t *testing.T) {
			e, d, reg := updFixture(t)
			ref := "example.com/sonarr:latest"
			reg.digests[ref] = dg("7")
			d.pulls["example.com/sonarr@"+dg("7")] = iid("7")
			d.images[candidateTag("sonarr")] = iid("8")
			d.images["example.com/sonarr@"+dg("8")] = iid("8") // both pulled by digest, so held by it
			d.images["example.com/sonarr@"+dg("b")] = iid("e")
			if err := e.writeUpdates(Updates{Entries: []EntryState{{Name: "sonarr", Candidate: iid("e"), Digest: dg("b")}}}); err != nil {
				t.Fatal(err)
			}
			stop := make(chan struct{})
			e.Stopping = stop
			d.strict = true
			var once sync.Once
			hook := func() {
				once.Do(func() {
					close(stop)
					time.Sleep(50 * time.Millisecond) // the check's context is cancelled by now
				})
			}
			if at == "pull" {
				d.onPull = hook
			} else {
				d.onTag = hook
			}
			_ = e.NightlyCheck(context.Background())
			if !d.removed[iid("e")] {
				t.Error("the recorded old candidate is removed though a stop came while it was being replaced")
			}
			if d.images[candidateTag("sonarr")] != iid("7") {
				t.Error("a pulled image is tagged though a stop came after its download")
			}
		})
	}
}

// The candidate the last check downloaded, still under the Store's tag but
// no longer under its digest reference, isn't downloaded again: only the
// reuse path can tell (PR #42's review 9: "already here under its digest"
// covered it).
func TestTheLastCandidateIsReusedByItsTag(t *testing.T) {
	e, d, reg := updFixture(t)
	ref := "example.com/sonarr:latest"
	reg.digests[ref] = dg("7")
	d.images[candidateTag("sonarr")] = iid("7")
	if err := e.writeUpdates(Updates{Entries: []EntryState{{Name: "sonarr", State: StateUpdate, Candidate: iid("7"), Digest: dg("7")}}}); err != nil {
		t.Fatal(err)
	}
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if i := d.callIndex([]string{"pull"}, ""); i >= 0 {
		t.Errorf("downloaded again: %s", d.calls[i])
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateUpdate || s.Candidate != iid("7") || s.Digest != dg("7") {
		t.Errorf("sonarr: %+v", s)
	}
}

func TestATagAddedSinceTheReadIsNeverTakenWithTheImage(t *testing.T) {
	e, d, reg := updFixture(t)
	ref := "example.com/sonarr:latest"
	reg.digests[ref] = dg("b")
	d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	d.onPs = func() { once.Do(func() { d.mu.Lock(); d.images["someone/else:1"] = iid("e"); d.mu.Unlock() }) }
	reg.digests[ref] = dg("7")
	d.pulls["example.com/sonarr@"+dg("7")] = iid("7")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if d.images["someone/else:1"] != iid("e") || d.removed[iid("e")] {
		t.Error("a tag added after the check read none is kept, with its image")
	}
	neverChanged(t, d)
}

func TestAWarningOnStderrDoesntSpoilTheReads(t *testing.T) {
	e, d, _ := updFixture(t)
	d.warn = true
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"sonarr", "emby", "homepage"} {
		if s := stateOf(t, e, name); s.State != StateCurrent {
			t.Errorf("%s with a warning before every answer: %+v", name, s)
		}
	}
}

func TestAnUnreadableListIsntOverwritten(t *testing.T) {
	e, _, _ := updFixture(t)
	if err := os.WriteFile(e.updatesPath(), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.NightlyCheck(context.Background()); err == nil || !strings.Contains(err.Error(), "failed-last-time") {
		t.Fatalf("a check on an unreadable list: %v", err)
	}
	if b, _ := os.ReadFile(e.updatesPath()); string(b) != "{not json" {
		t.Error("the unreadable list, which holds the failed marks, was overwritten")
	}
}

func TestAProjectAnotherUserOwnsIsntRoots(t *testing.T) {
	e, d, _ := updFixture(t)
	e.ownerUID = os.Getuid() + 1 // the fixture's files are the test's own; root here is someone else
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"sonarr", "seerr", "autokuma", "tinyauth"} {
		if s := stateOf(t, e, name); s.State != StateNotRoots || s.Reason != ReasonNotRoots {
			t.Errorf("%s in a project another user owns: %+v", name, s)
		}
	}
	for _, c := range d.calls {
		if strings.Contains(c, " compose ") {
			t.Fatalf("compose ran in a project another user owns: %s", c)
		}
	}
}

func TestAWarningOnStderrDoesntKeepAReplacedCandidate(t *testing.T) {
	e, d, reg := updFixture(t)
	d.warn = true
	ref := "example.com/sonarr:latest"
	reg.digests[ref] = dg("b")
	d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	reg.digests[ref] = dg("7")
	d.pulls["example.com/sonarr@"+dg("7")] = iid("7")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !d.removed[iid("e")] {
		t.Error("a warning on stderr read as a container using the replaced candidate, which stays on disk for good")
	}
	neverChanged(t, d)
}

func TestARunningImageWithNoDigestForItsRepositoryIsUnreadable(t *testing.T) {
	e, d, reg := updFixture(t)
	ref := "example.com/sonarr:latest"
	d.digests[d.containers["sonarr"].id] = []string{"other.example/sonarr@" + dg("a")}
	reg.digests[ref] = dg("b")
	d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateUnreadable {
		t.Fatalf("a running image with no digest for its repository can't be compared: %+v", s)
	}
	if d.saw("pull") {
		t.Error("nothing is downloaded for an entry that can't be compared")
	}
}

func TestACandidateNoLongerUnderItsTagIsDownloadedAgain(t *testing.T) {
	e, d, reg := updFixture(t)
	ref := "example.com/sonarr:latest"
	reg.digests[ref] = dg("b")
	d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	delete(d.images, candidateTag("sonarr")) // someone removed the Store's tag
	delete(d.images, "example.com/sonarr@"+dg("b"))
	d.mu.Unlock()
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range d.calls {
		if strings.Contains(c, " pull ") {
			n++
		}
	}
	if n != 2 {
		t.Errorf("pulled %d times, want twice: a candidate its tag no longer names isn't the candidate", n)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateUpdate || s.Candidate != iid("e") || d.images[candidateTag("sonarr")] != iid("e") {
		t.Errorf("sonarr: %+v", s)
	}
}

func TestAPairsSecondContainerFromAnotherReferenceIsAReferenceChange(t *testing.T) {
	e, d, reg := updFixture(t)
	c := d.containers["sonarr4k"]
	c.image = "example.com/sonarr:beta" // the same image, made from another reference
	d.containers["sonarr4k"] = c
	reg.digests["example.com/sonarr:latest"] = dg("b")
	d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateUpdate || s.Reason != ReasonRefMoved || s.Candidate != iid("e") {
		t.Fatalf("sonarr: %+v", s)
	}
}

func TestEntryNamesAreUniqueAndNoStoreAppCanTakeOne(t *testing.T) {
	e, _, _ := updFixture(t)
	ents, err := e.Entries()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, ent := range ents {
		if seen[ent.Name] {
			t.Errorf("%s is on the list twice: its candidate tag and its mark would be shared", ent.Name)
		}
		seen[ent.Name] = true
	}
	taken := map[string]bool{}
	for _, n := range catalog.Taken {
		taken[n] = true
	}
	for _, ent := range e.stackEntries() {
		if !taken[ent.Name] {
			t.Errorf("%s isn't in catalog.Taken: a catalog app or a draft could take its name", ent.Name)
		}
	}
	for _, id := range catalog.IDs() {
		if seen[id] {
			t.Errorf("the catalog app %s has a stack entry's name", id)
		}
	}
}

func TestTheProjectFolderItselfMustBeRoots(t *testing.T) {
	noCompose := func(t *testing.T, d *updDocker, dir string) {
		t.Helper()
		for _, c := range d.calls {
			if strings.Contains(c, "compose --project-directory "+dir+" ") {
				t.Fatalf("compose ran in a project that isn't root's alone: %s", c)
			}
		}
	}
	for name, change := range map[string]func(t *testing.T, dir string){
		"writable by its group": func(t *testing.T, dir string) {
			if err := os.Chmod(dir, 0o775); err != nil {
				t.Fatal(err)
			}
		},
		"a link to a folder": func(t *testing.T, dir string) {
			real := dir + ".real"
			if err := os.Rename(dir, real); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(real, dir); err != nil {
				t.Fatal(err)
			}
		},
		"another user's": func(t *testing.T, dir string) {
			if os.Getuid() != 0 {
				t.Skip("only root can give a folder away")
			}
			if err := os.Chown(dir, 65534, 65534); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, d, _ := updFixture(t)
			dir := filepath.Join(e.StackDir, "seerr")
			change(t, dir)
			if err := e.NightlyCheck(context.Background()); err != nil {
				t.Fatal(err)
			}
			if s := stateOf(t, e, "seerr"); s.State != StateNotRoots || s.Reason != ReasonNotRoots {
				t.Fatalf("seerr's folder %s: %+v", name, s)
			}
			noCompose(t, d, dir)
		})
	}
	t.Run("a .env that isn't a regular file", func(t *testing.T) {
		e, d, _ := updFixture(t)
		env := filepath.Join(e.StackDir, ".env")
		if err := os.Remove(env); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(env, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
		if s := stateOf(t, e, "sonarr"); s.State != StateNotRoots || s.Reason != ReasonNotRoots {
			t.Fatalf("a FIFO .env: %+v", s)
		}
		noCompose(t, d, e.StackDir)
	})
}

func TestAProjectThatIsntThereIsUnreadable(t *testing.T) {
	e, d, _ := updFixture(t)
	if err := os.Remove(filepath.Join(e.StackDir, "seerr", "compose.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(e.StackDir, "monitoring")); err != nil {
		t.Fatal(err)
	}
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"seerr", "autokuma"} {
		if s := stateOf(t, e, name); s.State != StateUnreadable || s.Reason != "its project folder or a compose file isn't there" {
			t.Errorf("%s with no project: %+v", name, s)
		}
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateCurrent {
		t.Errorf("another project is read as before: %+v", s)
	}
	if d.saw("compose --project-directory " + filepath.Join(e.StackDir, "seerr")) {
		t.Error("compose ran in a project with no compose file")
	}
}

func TestAnImageAlreadyHereUnderTheDigestIsntDownloaded(t *testing.T) {
	e, d, reg := updFixture(t)
	e.freeSpace = func(string) (uint64, error) { return 1 << 30, nil } // short of the 10 GiB
	beta := "example.com/emby:beta"
	d.compose["emby"] = beta
	reg.digests[beta] = dg("b")
	d.images["example.com/emby@"+dg("b")] = d.containers["emby"].id // :beta is the image Emby runs
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "emby"); s.State != StateCurrent {
		t.Fatalf("emby: %+v", s)
	}
	if d.saw("pull") {
		t.Error("an image already here under its digest is downloaded again")
	}
}

func TestTheFoldersAboveAProjectMustBeRoots(t *testing.T) {
	seerrRefused := func(t *testing.T, e *Engine, d *updDocker) {
		t.Helper()
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
		if s := stateOf(t, e, "seerr"); s.State != StateNotRoots || s.Reason != ReasonNotRoots {
			t.Fatalf("seerr under a folder that isn't root's alone: %+v", s)
		}
		if d.saw("compose --project-directory " + filepath.Join(e.StackDir, "seerr")) {
			t.Fatal("compose ran in a project whose folder could be swapped")
		}
	}
	t.Run("writable by its group", func(t *testing.T) {
		e, d, _ := updFixture(t)
		if err := os.Chmod(e.StackDir, 0o775); err != nil {
			t.Fatal(err)
		}
		seerrRefused(t, e, d)
	})
	t.Run("a link", func(t *testing.T) {
		e, d, _ := updFixture(t)
		real := e.StackDir + ".real"
		if err := os.Rename(e.StackDir, real); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(real, e.StackDir); err != nil {
			t.Fatal(err)
		}
		seerrRefused(t, e, d)
	})
	t.Run("another user's", func(t *testing.T) {
		if os.Getuid() != 0 {
			t.Skip("only root can give a folder away")
		}
		e, d, _ := updFixture(t)
		if err := os.Chown(e.StackDir, 65534, 65534); err != nil {
			t.Fatal(err)
		}
		seerrRefused(t, e, d)
	})
	t.Run("writable by others with its sticky bit", func(t *testing.T) {
		e, _, _ := updFixture(t)
		if err := os.Chmod(e.StackDir, os.ModeSticky|0o777); err != nil {
			t.Fatal(err)
		}
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
		if s := stateOf(t, e, "seerr"); s.State != StateCurrent {
			t.Errorf("nobody can rename root's folder out of a sticky one: %+v", s)
		}
	})
}

func TestAStoreAppIsCheckedInItsOwnProject(t *testing.T) {
	e, d, reg := updFixture(t)
	if err := os.MkdirAll(e.appDir("bazarr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.recordPath("bazarr"), []byte(`{"app":"bazarr"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// No compose.yaml on disk: the engine's own project isn't judged by rule
	// 9 (which would read it unreadable); compose is only asked about it.
	ref := "example.com/bazarr:latest"
	id := fmt.Sprintf("sha256:%064x", 0x2000)
	d.images[ref] = id
	d.digests[id] = []string{"example.com/bazarr@" + dg("a")}
	reg.digests[ref] = dg("a")
	d.containers["bazarr"] = updContainer{image: ref, id: id, hash: hh("c"), running: true}
	d.compose["bazarr"], d.hashes["bazarr"] = ref, hh("c")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "bazarr"); s.State != StateCurrent || s.Ref != ref {
		t.Fatalf("bazarr: %+v", s)
	}
	dir := e.appDir("bazarr")
	if !d.saw("compose --project-directory " + dir + " -f " + filepath.Join(dir, "compose.yaml") + " config --format json bazarr") {
		t.Errorf("compose ran in bazarr's own project: %v", d.calls)
	}
}

func TestAFailedTagRemovesOnlyAnImageTheCheckDownloaded(t *testing.T) {
	t.Run("already here", func(t *testing.T) {
		e, d, reg := updFixture(t)
		beta := "example.com/emby:beta"
		d.compose["emby"] = beta
		reg.digests[beta] = dg("b")
		d.images["example.com/emby@"+dg("b")] = iid("d") // someone else's pull by digest
		d.failTag = true
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
		if s := stateOf(t, e, "emby"); s.State != StateUnreadable {
			t.Fatalf("emby: %+v", s)
		}
		if d.removed[iid("d")] || d.images["example.com/emby@"+dg("b")] != iid("d") {
			t.Error("an image the check didn't download was removed")
		}
	})
	t.Run("downloaded", func(t *testing.T) {
		e, d, reg := updFixture(t)
		ref := "example.com/sonarr:latest"
		reg.digests[ref] = dg("b")
		d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
		d.failTag = true
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
		if s := stateOf(t, e, "sonarr"); s.State != StateUnreadable {
			t.Fatalf("sonarr: %+v", s)
		}
		if !d.removed[iid("e")] {
			t.Error("a download the check couldn't tag stays on disk with nothing recording it")
		}
	})
}

func TestAPairsSecondServiceIsJudgedToo(t *testing.T) {
	e, d, _ := updFixture(t)
	d.hashes["sonarr4k"] = hh("d")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateSettings {
		t.Errorf("sonarr4k's settings changed: %+v", s)
	}
	d.hashes["sonarr4k"] = hh("c")
	d.compose["sonarr4k"] = "example.com/sonarr:beta"
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateUnreadable || s.Reason != "its services name different images" {
		t.Errorf("a pair whose services name different images: %+v", s)
	}
}

func TestADownloadIsTaggedThoughAStopComesRightAfterIt(t *testing.T) {
	e, d, reg := updFixture(t)
	ref := "example.com/sonarr:latest"
	reg.digests[ref] = dg("7")
	d.pulls["example.com/sonarr@"+dg("7")] = iid("7")
	stop := make(chan struct{})
	e.Stopping = stop
	d.strict = true
	d.onPull = func() {
		close(stop)
		time.Sleep(50 * time.Millisecond) // the check's context is cancelled by now
	}
	_ = e.NightlyCheck(context.Background())
	if d.images[candidateTag("sonarr")] != iid("7") {
		t.Error("a download a stop came right after is left untagged, recorded nowhere")
	}
}

func TestACandidateUnderItsTagIsReusedThoughItsDigestReferenceWent(t *testing.T) {
	e, d, reg := updFixture(t)
	ref := "example.com/sonarr:latest"
	reg.digests[ref] = dg("b")
	d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	delete(d.images, "example.com/sonarr@"+dg("b")) // the Store's tag still names it
	d.mu.Unlock()
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range d.calls {
		if strings.Contains(c, " pull ") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("pulled %d times, want once: the recorded candidate is still under its tag", n)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateUpdate || s.Candidate != iid("e") {
		t.Errorf("sonarr: %+v", s)
	}
}

func TestAMissingOptionalFileIsLeftOutAndTheScratchGoes(t *testing.T) {
	e, d, _ := updFixture(t)
	if err := os.Remove(filepath.Join(e.StackDir, "docker-compose.override.yml")); err != nil {
		t.Fatal(err)
	}
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateCurrent {
		t.Fatalf("sonarr without the stack's override: %+v", s)
	}
	for _, c := range d.calls {
		if strings.Contains(c, "docker-compose.override.yml") {
			t.Fatalf("compose was handed an override that isn't there: %s", c)
		}
	}
	left, err := os.ReadDir(filepath.Join(e.StateDir, updateScratchDirN))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	for _, f := range left {
		t.Errorf("a scratch override stayed: %s", f.Name())
	}
}

func TestAProjectWhoseParentIsntThereIsUnreadable(t *testing.T) {
	e, _, _ := updFixture(t)
	ent := UpdateEntry{Dir: filepath.Join(e.StackDir, "gone", "project"), Files: []string{"compose.yaml"}}
	if err := e.rootOnly(ent); !errors.As(err, new(projectGone)) {
		t.Errorf("a project under a folder that isn't there: %v", err)
	}
}

func TestAFailedCandidateFoundByItsTagKeepsItsMarkOnceItsDigestIsKnown(t *testing.T) {
	e, d, reg := updFixture(t)
	ref := "example.com/sonarr:latest"
	running := d.images[ref]
	d.images[ref] = iid("f") // a stack update pulled it onto the tag
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.Candidate != iid("f") || s.Digest != "" {
		t.Fatalf("sonarr: %+v", s)
	}
	// It was tried and failed: the put-back puts the old image on the tag,
	// and the mark names the candidate by its id (it had no digest).
	d.images[ref] = running
	if err := e.writeUpdates(Updates{Entries: []EntryState{{Name: "sonarr", Candidate: iid("f"), Failed: "id:" + iid("f")}}}); err != nil {
		t.Fatal(err)
	}
	reg.digests[ref] = dg("d")
	d.images["example.com/sonarr@"+dg("d")] = iid("f") // the registry's digest is that same image
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := stateOf(t, e, "sonarr")
	if s.State != StateFailed || s.Candidate != iid("f") || s.Failed != dg("d") {
		t.Fatalf("the image that failed, now known by its digest, keeps its mark: %+v", s)
	}
	if u, _ := e.UpdateList(); u.UpdateCount() != 0 {
		t.Errorf("a failed candidate isn't counted as an update: %d", u.UpdateCount())
	}
}

func TestACurrentEntryDropsItsFailedMark(t *testing.T) {
	e, d, reg := updFixture(t)
	ref := "example.com/sonarr:latest"
	reg.digests[ref] = dg("b")
	d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.writeUpdates(Updates{Entries: []EntryState{{Name: "sonarr", Failed: dg("b"), Candidate: iid("e")}}}); err != nil {
		t.Fatal(err)
	}
	reg.digests[ref] = dg("a") // the registry is back to what runs
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateCurrent || s.Failed != "" || s.Candidate != "" {
		t.Errorf("sonarr: %+v", s)
	}
}

func TestAContainerThatCantBeReadIsUnreadableNotMissing(t *testing.T) {
	e, d, _ := updFixture(t)
	d.failInspect = map[string]bool{"emby": true}
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "emby"); s.State != StateUnreadable {
		t.Errorf("emby: %+v", s)
	}
}

func TestADiskThatCantBeReadDownloadsNothing(t *testing.T) {
	e, d, reg := updFixture(t)
	e.freeSpace = func(string) (uint64, error) { return 0, errors.New("statfs failed") }
	ref := "example.com/sonarr:latest"
	reg.digests[ref] = dg("b")
	d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateUnreadable || s.Reason != "not downloaded: "+roomUnknown {
		t.Errorf("sonarr: %+v", s)
	}
	if d.saw("pull") {
		t.Error("a download with the free space unknown")
	}
}

func TestAFolderTwoAboveAProjectMustBeRootsToo(t *testing.T) {
	e, d, _ := updFixture(t)
	if err := os.Chmod(filepath.Dir(e.StackDir), 0o775); err != nil {
		t.Fatal(err)
	}
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "seerr"); s.State != StateNotRoots {
		t.Fatalf("seerr under a grandparent writable by its group: %+v", s)
	}
	if d.saw("compose --project-directory " + filepath.Join(e.StackDir, "seerr")) {
		t.Fatal("compose ran under a grandparent that isn't root's alone")
	}
}

func TestUpdateCountCountsUpdatesAlone(t *testing.T) {
	u := Updates{Entries: []EntryState{{State: StateUpdate}, {State: StateFailed}, {State: StateCurrent}, {State: StateSettings}, {State: StateUpdate}}}
	if n := u.UpdateCount(); n != 2 {
		t.Errorf("UpdateCount = %d, want 2", n)
	}
}

// ---- PR #42's last review's lows (desktop drafts 1.1) ----

// A check that fails at its first reads (updates.json unreadable) asks
// nothing of a registry, so it spends no Check now window: the next asks at
// once. One that gets past them spends it.
func TestCheckNowsWindowIsSpentOnlyPastTheFirstReads(t *testing.T) {
	e, _, _ := updFixture(t)
	now := time.Date(2026, 12, 5, 20, 0, 0, 0, time.UTC)
	e.Now = func() time.Time { return now }
	if err := os.WriteFile(e.updatesPath(), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	run, _, err := e.CheckNow()
	if err != nil {
		t.Fatal(err)
	}
	run(context.Background())
	if b, _ := os.ReadFile(e.updatesPath()); string(b) != "{not json" {
		t.Fatal("the unreadable list was overwritten")
	}
	must(t, os.Remove(e.updatesPath())) // a person fixes it
	// One that fails at the list (an installed app's record unreadable)
	// spends none either.
	bad := filepath.Join(e.StackDir, "apps", "broken", "store.json")
	must(t, os.MkdirAll(filepath.Dir(bad), 0o755))
	must(t, os.WriteFile(bad, []byte("{not json"), 0o600))
	now = now.Add(time.Minute)
	run, _, err = e.CheckNow()
	if err != nil {
		t.Fatalf("after a check that read nothing: %v", err)
	}
	run(context.Background())
	if u, _ := e.UpdateList(); !u.Checked.IsZero() {
		t.Fatalf("a check whose list is unreadable wrote one: %+v", u)
	}
	must(t, os.RemoveAll(filepath.Dir(bad)))
	now = now.Add(time.Minute)
	run, _, err = e.CheckNow()
	if err != nil {
		t.Fatalf("after a check that read nothing: %v", err)
	}
	run(context.Background())
	if u, _ := e.UpdateList(); u.Asked != "person" || u.Checked.IsZero() {
		t.Fatalf("the check ran: %+v", u)
	}
	now = now.Add(time.Minute)
	var soon *ErrCheckSoon
	if _, _, err := e.CheckNow(); !errors.As(err, &soon) {
		t.Fatalf("after a check that got past its reads: %v", err)
	}
}

// An entry pinned since its candidate was downloaded loses the candidate:
// its tag and, once nothing holds it, its image. Its failed-last-time mark
// stays, so the same image is still marked if the entry is unpinned.
func TestAPinnedEntrysOldCandidateGoesAndItsMarkStays(t *testing.T) {
	e, d, reg := updFixture(t)
	ref := "example.com/sonarr:latest"
	reg.digests[ref] = dg("b")
	d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	u, err := e.UpdateList()
	must(t, err)
	for i := range u.Entries {
		if u.Entries[i].Name == "sonarr" {
			u.Entries[i].Failed = u.Entries[i].Digest
		}
	}
	must(t, e.writeUpdates(u))
	if s := stateOf(t, e, "sonarr"); s.Candidate != iid("e") || s.Failed != dg("b") {
		t.Fatalf("before: %+v", s)
	}
	d.compose["sonarr"] = "example.com/sonarr:latest@" + dg("a") // and its pair's
	d.compose["sonarr4k"] = d.compose["sonarr"]
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := stateOf(t, e, "sonarr")
	if s.State != StatePinned || s.Candidate != "" || s.Digest != "" || s.Failed != dg("b") {
		t.Errorf("pinned: %+v", s)
	}
	if _, ok := d.images[candidateTag("sonarr")]; ok || !d.removed[iid("e")] {
		t.Error("its candidate's tag and image go")
	}
	// Unpinned, the same image comes back as the candidate: still marked.
	d.compose["sonarr"], d.compose["sonarr4k"] = ref, ref
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateFailed || s.Candidate != iid("e") {
		t.Errorf("unpinned: %+v", s)
	}
	neverChanged(t, d)
}

// pinnedFixture is sonarr with a candidate (iid e, digest b) downloaded by
// a first check, then its pair pinned to ref; want is the candidate the
// pinned entry still records ("" for none).
func pinnedFixture(t *testing.T, pin, want string, between func(d *updDocker)) (*Engine, *updDocker, *updRegistry) {
	t.Helper()
	e, d, reg := updFixture(t)
	reg.digests["example.com/sonarr:latest"] = dg("b")
	d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.Candidate != iid("e") || s.Digest != dg("b") {
		t.Fatalf("before: %+v", s)
	}
	between(d)
	d.compose["sonarr"], d.compose["sonarr4k"] = pin, pin
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StatePinned || s.Candidate != want || (want == "") != (s.Digest == "") {
		t.Errorf("pinned: %+v", s)
	}
	neverChanged(t, d)
	return e, d, reg
}

// Pinned to its candidate's own digest, before its containers are made
// again: the image the pin names stays for them, not downloaded again, with
// its candidate tag and its record, so the check that replaces it once it's
// unpinned removes it (and rule 7's clean-up, were the app removed).
func TestAnEntryPinnedToItsCandidateKeepsThatImage(t *testing.T) {
	e, d, reg := pinnedFixture(t, "example.com/sonarr:latest@"+dg("b"), iid("e"), func(*updDocker) {})
	if d.images[candidateTag("sonarr")] != iid("e") {
		t.Error("the kept image lost its candidate tag")
	}
	if d.removed[iid("e")] || d.images["example.com/sonarr@"+dg("b")] != iid("e") {
		t.Error("the image the pin names was removed")
	}
	// Checked again while pinned: still kept, still recorded.
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StatePinned || s.Candidate != iid("e") || d.removed[iid("e")] {
		t.Errorf("pinned again: %+v", s)
	}
	// Unpinned after the registry moved on: the new candidate replaces it.
	ref := "example.com/sonarr:latest"
	d.compose["sonarr"], d.compose["sonarr4k"] = ref, ref
	reg.digests[ref] = dg("7")
	d.pulls["example.com/sonarr@"+dg("7")] = iid("7")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateUpdate || s.Candidate != iid("7") || !d.removed[iid("e")] {
		t.Errorf("unpinned: %+v, the kept image removed %v", s, d.removed[iid("e")])
	}
	neverChanged(t, d)
}

// A pinned entry's failed-last-time mark holds when, unpinned, the image
// that failed comes back on the app's own tag by a pull outside the Store:
// it's known by the marked digest.
func TestAPinnedEntrysMarkHoldsWhenTheImageComesBackOnItsTag(t *testing.T) {
	e, d, _ := updFixture(t)
	ref := "example.com/sonarr:latest"
	must(t, e.writeUpdates(Updates{Entries: []EntryState{{Name: "sonarr", Failed: dg("b"), Candidate: iid("e"), Digest: dg("b")}}}))
	d.images["example.com/sonarr@"+dg("b")] = iid("e")
	d.compose["sonarr"], d.compose["sonarr4k"] = ref+"@"+dg("a"), ref+"@"+dg("a")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StatePinned || s.Candidate != "" || s.Failed != dg("b") {
		t.Fatalf("pinned: %+v", s)
	}
	// A pull outside the Store puts the failed image on the tag; unpinned.
	d.images[ref] = iid("e")
	d.images["example.com/sonarr@"+dg("b")] = iid("e")
	d.compose["sonarr"], d.compose["sonarr4k"] = ref, ref
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateFailed || s.Candidate != iid("e") || s.Failed != dg("b") {
		t.Errorf("unpinned, the image that failed on its tag: %+v", s)
	}
	neverChanged(t, d)
}

// On either image store, a replaced candidate goes, and an entry gone from
// the list loses its candidate: on the containerd store RepoTags lists the
// image's digest references too, which aren't tags.
func TestOldCandidatesGoOnEitherImageStore(t *testing.T) {
	for _, containerd := range []bool{false, true} {
		e, d, reg := updFixture(t)
		d.containerd = containerd
		ref := "example.com/sonarr:latest"
		reg.digests[ref] = dg("b")
		d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
		d.images[candidateTag("gone-app")] = iid("9")
		d.images["example.com/gone-app@"+dg("9")] = iid("9")
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
		reg.digests[ref] = dg("7")
		d.pulls["example.com/sonarr@"+dg("7")] = iid("7")
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
		if !d.removed[iid("e")] || !d.removed[iid("9")] {
			t.Errorf("containerd %v: replaced %v, gone entry's %v", containerd, d.removed[iid("e")], d.removed[iid("9")])
		}
		if s := stateOf(t, e, "sonarr"); s.State != StateUpdate || s.Candidate != iid("7") {
			t.Errorf("containerd %v: %+v", containerd, s)
		}
		for _, name := range []string{"emby", "homepage"} {
			if s := stateOf(t, e, name); s.State != StateCurrent {
				t.Errorf("containerd %v: %s %+v", containerd, name, s)
			}
		}
		neverChanged(t, d)
	}
}

// A candidate whose tag went already (a stop between the tag moving and the
// list being written) still goes once pinned: the recorded one, by its
// digest reference.
func TestAPinnedEntrysRecordedCandidateGoesWithoutItsTag(t *testing.T) {
	_, d, _ := pinnedFixture(t, "example.com/sonarr:latest@"+dg("a"), "", func(d *updDocker) {
		delete(d.images, candidateTag("sonarr"))
	})
	if _, ok := d.images["example.com/sonarr@"+dg("b")]; ok || !d.removed[iid("e")] {
		t.Error("the recorded candidate stays")
	}
}

// A replaced candidate's image is removed by its digest reference. Its tags
// are read again right before that, so a tag of the very repository the
// reference names, added since the first read (a pull of the app's own tag
// landing on it), keeps it, with the tag, on either image store. On the
// containerd store a tag of that repository added after that last read
// would go with the reference (the gap the engine's comment names); on the
// classic store a removal never takes a tag.
func TestATagOfTheSameRepositoryAddedBeforeTheRemovalStays(t *testing.T) {
	replace := func(t *testing.T, containerd bool, add func(d *updDocker, id string, reads int)) *updDocker {
		e, d, reg := updFixture(t)
		d.containerd = containerd
		ref := "example.com/sonarr:latest"
		reg.digests[ref] = dg("b")
		d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
		reads := 0
		d.afterTagsRead = func(id string) {
			if id == iid("e") {
				reads++
				add(d, id, reads)
			}
		}
		reg.digests[ref] = dg("7")
		d.pulls["example.com/sonarr@"+dg("7")] = iid("7")
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
		neverChanged(t, d)
		return d
	}
	const pulled = "example.com/sonarr:pulled"
	for _, containerd := range []bool{false, true} {
		// Added between the first read and the last: the image stays.
		d := replace(t, containerd, func(d *updDocker, id string, reads int) {
			if reads == 1 {
				d.images[pulled] = id
			}
		})
		if d.images[pulled] != iid("e") || d.removed[iid("e")] {
			t.Errorf("containerd %v: a same-repository tag added before the last read was taken", containerd)
		}
		// Nothing added: it goes.
		d = replace(t, containerd, func(*updDocker, string, int) {})
		if !d.removed[iid("e")] {
			t.Errorf("containerd %v: the replaced candidate stays", containerd)
		}
		// Added after the last read: the gap, on the containerd store only.
		d = replace(t, containerd, func(d *updDocker, id string, reads int) {
			if reads == 2 {
				d.images[pulled] = id
			}
		})
		if _, kept := d.images[pulled]; kept == containerd {
			t.Errorf("containerd %v: a same-repository tag added after the last read kept %v", containerd, kept)
		}
	}
}

// PR #44's third review: an image whose digests can't be read is never
// taken for one the pin names. One that's gone is dropped from the record,
// so its failed mark still holds when it comes back on the app's tag; one
// that can't be read stays as it was, tag and record.
func TestAPinnedEntryRecordsOnlyAnImageReadAsThePinsOwn(t *testing.T) {
	ref := "example.com/sonarr:latest"
	pin := func(d *updDocker, to string) { d.compose["sonarr"], d.compose["sonarr4k"] = to, to }

	// Gone (pruned by hand), then pinned to another digest.
	e, d, _ := updFixture(t)
	must(t, e.writeUpdates(Updates{Entries: []EntryState{{Name: "sonarr", Failed: dg("b"), Candidate: iid("e"), Digest: dg("b")}}}))
	pin(d, ref+"@"+dg("a"))
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StatePinned || s.Candidate != "" || s.Digest != "" || s.Failed != dg("b") {
		t.Fatalf("pinned, its candidate gone: %+v", s)
	}
	// Unpinned; a pull outside the Store puts that image back on the tag.
	pin(d, ref)
	d.images[ref] = iid("e")
	d.images["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateFailed || s.Digest != dg("b") {
		t.Errorf("unpinned, the image that failed back on its tag: %+v", s)
	}
	neverChanged(t, d)

	// There, but its digests can't be read: kept as it was.
	e, d, _ = updFixture(t)
	d.images["example.com/sonarr@"+dg("b")] = iid("e")
	d.images[candidateTag("sonarr")] = iid("e")
	d.failImage = map[string]bool{iid("e"): true}
	must(t, e.writeUpdates(Updates{Entries: []EntryState{{Name: "sonarr", Candidate: iid("e"), Digest: dg("b")}}}))
	pin(d, ref+"@"+dg("a"))
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StatePinned || s.Candidate != iid("e") || s.Digest != dg("b") {
		t.Errorf("pinned, its candidate unreadable: %+v", s)
	}
	if d.removed[iid("e")] || d.images[candidateTag("sonarr")] != iid("e") {
		t.Error("an image whose digests couldn't be read was untagged or removed")
	}
	neverChanged(t, d)
}

// A candidate its tag alone named (a pull by tag outside the Store, with no
// digest reference, as the containerd store leaves one; or a local build)
// goes when a newer one replaces it: its tag is taken off by name, which
// removes such an image, before the tag names the new one.
func TestACandidateItsTagAloneNamedGoesWhenReplaced(t *testing.T) {
	for _, containerd := range []bool{false, true} {
		e, d, _ := updFixture(t)
		d.containerd = containerd
		ref := "example.com/sonarr:latest"
		d.images[ref] = iid("f") // a pull outside the Store, no digest reference
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
		if s := stateOf(t, e, "sonarr"); s.Candidate != iid("f") {
			t.Fatalf("containerd %v: %+v", containerd, s)
		}
		d.images[ref] = iid("d") // and again
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
		if s := stateOf(t, e, "sonarr"); s.Candidate != iid("d") || !d.removed[iid("f")] {
			t.Errorf("containerd %v: %+v, the old one removed %v", containerd, s, d.removed[iid("f")])
		}
		neverChanged(t, d)
	}
}

// The failed mark's digest is looked for on an image a pull outside the
// Store put on the tag only by reading its digests whole: one that can't be
// read leaves the entry unreadable, its mark kept, and the next check reads
// it again.
func TestAMarkOnATagMovedImageIsNeverGuessed(t *testing.T) {
	e, d, _ := updFixture(t)
	ref := "example.com/sonarr:latest"
	must(t, e.writeUpdates(Updates{Entries: []EntryState{{Name: "sonarr", Failed: dg("b")}}}))
	d.images[ref] = iid("e")
	d.images["example.com/sonarr@"+dg("b")] = iid("e")
	d.failImage = map[string]bool{iid("e"): true}
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateUnreadable || s.Failed != dg("b") {
		t.Fatalf("its digests unreadable: %+v", s)
	}
	d.failImage = nil
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateFailed || s.Candidate != iid("e") || s.Digest != dg("b") {
		t.Errorf("read again: %+v", s)
	}
	// Another image on the tag, read whole: the mark goes.
	d.images[ref] = iid("d")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateUpdate || s.Failed != "" {
		t.Errorf("another image: %+v", s)
	}
	neverChanged(t, d)
}

// PR #44's fourth review: a candidate that failed, then pinned by a platform
// manifest's digest of the same image (on the classic store, once that pin
// is pulled, the image carries both digests), keeps the digest its mark was
// recorded by; and wherever the tag-moved path finds the image that failed,
// by any of its digests, the mark holds.
func TestTheMarkHoldsThroughAPinByAnotherDigestOfTheSameImage(t *testing.T) {
	ref := "example.com/sonarr:latest"
	for _, recorded := range []string{dg("b"), dg("c")} { // as this engine records it; as an older record could
		e, d, _ := updFixture(t)
		d.images["example.com/sonarr@"+dg("b")] = iid("e") // its index digest, which failed
		d.images["example.com/sonarr@"+dg("c")] = iid("e") // a platform manifest's, pulled for the pin
		d.images[candidateTag("sonarr")] = iid("e")
		must(t, e.writeUpdates(Updates{Entries: []EntryState{{Name: "sonarr", Candidate: iid("e"), Digest: recorded, Failed: dg("b")}}}))
		d.compose["sonarr"], d.compose["sonarr4k"] = ref+"@"+dg("c"), ref+"@"+dg("c")
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
		if s := stateOf(t, e, "sonarr"); s.State != StatePinned || s.Candidate != iid("e") || s.Digest != recorded || s.Failed != dg("b") {
			t.Errorf("recorded %s, pinned: %+v", recorded[:12], s)
		}
		// Unpinned; a pull outside the Store has put that image on the tag.
		d.compose["sonarr"], d.compose["sonarr4k"] = ref, ref
		d.images[ref] = iid("e")
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
		if s := stateOf(t, e, "sonarr"); s.State != StateFailed || s.Failed != dg("b") {
			t.Errorf("recorded %s, unpinned with the failed image on its tag: %+v", recorded[:12], s)
		}
		neverChanged(t, d)
	}
}

// A pinned entry whose containers already run its candidate (the pin
// applied) records no candidate and keeps no candidate tag; the image stays,
// in use.
func TestAPinnedEntryRunningItsCandidateRecordsNone(t *testing.T) {
	e, d, _ := updFixture(t)
	ref := "example.com/sonarr:latest@" + dg("b")
	d.images["example.com/sonarr@"+dg("b")] = iid("e")
	d.images[candidateTag("sonarr")] = iid("e")
	must(t, e.writeUpdates(Updates{Entries: []EntryState{{Name: "sonarr", Candidate: iid("e"), Digest: dg("b")}}}))
	for _, svc := range []string{"sonarr", "sonarr4k"} {
		c := d.containers[svc]
		c.image, c.id = ref, iid("e")
		d.containers[svc] = c
		d.compose[svc] = ref
	}
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StatePinned || s.Candidate != "" || s.Digest != "" {
		t.Errorf("pinned, running its candidate: %+v", s)
	}
	if _, ok := d.images[candidateTag("sonarr")]; ok || d.removed[iid("e")] {
		t.Error("the candidate tag stays, or the image it runs went")
	}
	neverChanged(t, d)
}

// An old candidate someone also pulled under another repository's name (the
// same digest on another registry, say) is left with every name it has: that
// name isn't the Store's. Its candidate tag still goes.
func TestAnOldCandidateAnotherRepositoryHoldsStays(t *testing.T) {
	for _, containerd := range []bool{false, true} {
		e, d, reg := updFixture(t)
		d.containerd = containerd
		ref := "example.com/sonarr:latest"
		reg.digests[ref] = dg("b")
		d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
		d.images["other.example/sonarr@"+dg("b")] = iid("e") // someone's own pull
		reg.digests[ref] = dg("7")
		d.pulls["example.com/sonarr@"+dg("7")] = iid("7")
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
		if d.removed[iid("e")] || d.images["other.example/sonarr@"+dg("b")] != iid("e") || d.images["example.com/sonarr@"+dg("b")] != iid("e") {
			t.Errorf("containerd %v: an image another repository holds lost a name", containerd)
		}
		if s := stateOf(t, e, "sonarr"); s.Candidate != iid("7") || d.images[candidateTag("sonarr")] != iid("7") {
			t.Errorf("containerd %v: %+v", containerd, s)
		}
		neverChanged(t, d)
	}
}

// A recorded candidate with the pin's digest that the candidate tag no
// longer names (a stop between the tag's move and the list's write) is kept
// under the candidate tag again, so rule 7 still finds it; with the tag on
// another image, it goes.
func TestAPinnedEntrysUntaggedCandidateIsKeptOnlyUnderTheTag(t *testing.T) {
	ref := "example.com/sonarr:latest"
	pin := ref + "@" + dg("b")
	setup := func(t *testing.T) (*Engine, *updDocker) {
		e, d, _ := updFixture(t)
		d.images["example.com/sonarr@"+dg("b")] = iid("e")
		must(t, e.writeUpdates(Updates{Entries: []EntryState{{Name: "sonarr", Candidate: iid("e"), Digest: dg("b")}}}))
		d.compose["sonarr"], d.compose["sonarr4k"] = pin, pin
		return e, d
	}
	// No candidate tag at all: it's tagged again and recorded.
	e, d := setup(t)
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.Candidate != iid("e") || d.images[candidateTag("sonarr")] != iid("e") || d.removed[iid("e")] {
		t.Errorf("no tag: %+v", s)
	}
	neverChanged(t, d)
	// The tag on another image (one the pin doesn't name): both go.
	e, d = setup(t)
	d.images[candidateTag("sonarr")] = iid("d")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.Candidate != "" || !d.removed[iid("e")] || !d.removed[iid("d")] {
		t.Errorf("the tag elsewhere: %+v, removed e %v d %v", s, d.removed[iid("e")], d.removed[iid("d")])
	}
	neverChanged(t, d)
}

// Pinned with the candidate tag on the image the pin names and an older
// recorded candidate that can't be read: the tagged one keeps the record,
// and the unreadable one is left as it is.
func TestAPinnedEntrysTaggedCandidateKeepsTheRecord(t *testing.T) {
	e, d, _ := updFixture(t)
	ref := "example.com/sonarr:latest@" + dg("b")
	d.images["example.com/sonarr@"+dg("b")] = iid("e")
	d.images[candidateTag("sonarr")] = iid("e")
	d.images["example.com/sonarr@"+dg("c")] = iid("f")
	d.failImage = map[string]bool{iid("f"): true}
	must(t, e.writeUpdates(Updates{Entries: []EntryState{{Name: "sonarr", Candidate: iid("f"), Digest: dg("c")}}}))
	d.compose["sonarr"], d.compose["sonarr4k"] = ref, ref
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.Candidate != iid("e") || s.Digest != dg("b") || d.removed[iid("f")] {
		t.Errorf("%+v, the unreadable one removed %v", s, d.removed[iid("f")])
	}
	neverChanged(t, d)
}

// A check's mark is its own: a check releases the engine's lock before its
// mark, so the next can start in between, and the first one's end then
// leaves the next one's mark.
func TestACheckClearsOnlyItsOwnMark(t *testing.T) {
	var e Engine
	t1, t2 := time.Date(2026, 12, 6, 3, 17, 0, 0, time.UTC), time.Date(2026, 12, 6, 3, 18, 0, 0, time.UTC)
	e.checks.mu.Lock()
	a := e.startCheck(t1)
	b := e.startCheck(t2)
	e.checks.mu.Unlock()
	e.endCheck(a)
	if e.checks.started != t2 {
		t.Fatalf("the first check's end cleared the next one's mark: %v", e.checks.started)
	}
	e.endCheck(b)
	if !e.checks.started.IsZero() {
		t.Fatalf("the next check's end left its mark: %v", e.checks.started)
	}
}

// Free space is counted in fragments (Frsize), as POSIX and stat -f count
// Bavail, not in Bsize, the preferred I/O size; Bsize only when a
// filesystem reports no fragment size (PR #46's review).
func TestFreeSpaceIsCountedInFragments(t *testing.T) {
	if got := freeBytes(syscall.Statfs_t{Bavail: 10, Bsize: 4096, Frsize: 1024}); got != 10240 {
		t.Errorf("Frsize 1024: %d", got)
	}
	if got := freeBytes(syscall.Statfs_t{Bavail: 10, Bsize: 4096}); got != 40960 {
		t.Errorf("no Frsize: %d", got)
	}
}

// A check releases the engine's lock before it clears its mark, so a Check
// now asked as one ends gets the 15 minutes' answer, not busy (PR #45's
// review: the order was unpinned).
func TestACheckReleasesTheLockBeforeItsMark(t *testing.T) {
	e, _, _ := updFixture(t)
	type seen struct{ lockFree, markSet bool }
	var got []seen
	e.checkUnlocked = func() {
		free := e.mu.TryLock()
		if free {
			e.mu.Unlock()
		}
		e.checks.mu.Lock()
		got = append(got, seen{free, !e.checks.started.IsZero()})
		e.checks.mu.Unlock()
	}
	run, _, err := e.CheckNow()
	if err != nil {
		t.Fatal(err)
	}
	run(context.Background())
	if _, _, err := e.CheckNow(); !errors.As(err, new(*ErrCheckSoon)) {
		t.Errorf("a Check now just after one: %v", err)
	}
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != (seen{true, true}) || got[1] != (seen{true, true}) {
		t.Errorf("between the unlock and the mark's end: %+v", got)
	}
}

// Each stack entry matches the live stack's compose files (server/, the
// server's copies): its services are there, its settings path is a volume
// mounted from APPDATA, and an HTTP probe's port is one its service
// publishes (PR #42's review 10: only SABnzbd's path was pinned). Seerr's
// and Tinyauth's projects aren't in this repo.
func TestTheStackEntriesMatchTheStacksComposeFiles(t *testing.T) {
	type service struct {
		Ports   []string `yaml:"ports"`
		Volumes []string `yaml:"volumes"`
	}
	read := func(file string) map[string]service {
		b, err := os.ReadFile(filepath.Join("..", "..", "server", file))
		if err != nil {
			t.Fatal(err)
		}
		var f struct {
			Services map[string]service `yaml:"services"`
		}
		if err := yaml.Unmarshal(b, &f); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		return f.Services
	}
	files := map[string]map[string]service{"": read("docker-compose.yml"), "monitoring": read("monitoring/compose.yaml")}
	e := New("/opt/mediastack", t.TempDir(), nil, nil)
	checked := 0
	for _, ent := range e.stackEntries() {
		rel, err := filepath.Rel(e.StackDir, ent.Dir)
		if err != nil {
			t.Fatal(err)
		}
		if rel == "." {
			rel = ""
		}
		svcs, ok := files[rel]
		if !ok {
			continue // seerr/, tinyauth/
		}
		for _, name := range ent.Services {
			svc, ok := svcs[name]
			if !ok {
				t.Errorf("%s: no service %s in its compose file", ent.Name, name)
				continue
			}
			checked++
			if ent.Settings != "" {
				mounted := false
				for _, v := range svc.Volumes {
					parts := strings.Split(v, ":")
					// The monitoring project has no .env: it names the
					// server's APPDATA, /srv/appdata, outright.
					fromAppdata := strings.HasPrefix(parts[0], "${APPDATA}/") || strings.HasPrefix(parts[0], "/srv/appdata/")
					mounted = mounted || (len(parts) >= 2 && fromAppdata && parts[1] == ent.Settings)
				}
				if !mounted {
					t.Errorf("%s: its settings path %s isn't mounted from APPDATA (%v)", name, ent.Settings, svc.Volumes)
				}
			}
			if p := ent.Probes[name]; p.Kind == "http" {
				published := false
				for _, port := range svc.Ports {
					port, _, _ = strings.Cut(port, "/")
					parts := strings.Split(port, ":")
					published = published || parts[len(parts)-1] == strconv.Itoa(p.Port)
				}
				if !published {
					t.Errorf("%s: its probe's port %d isn't one it publishes (%v)", name, p.Port, svc.Ports)
				}
			}
		}
	}
	if checked < 12 {
		t.Errorf("only %d services checked", checked)
	}
}

// A nightly check skipped while an op wasn't finished or put back says so in
// the list, keeping the last check's entries (PR #42's review 10).
func TestASkippedNightlyCheckIsNotedInTheList(t *testing.T) {
	e, _, _ := updFixture(t)
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	before, err := e.UpdateList()
	must(t, err)
	op, err := e.newOp("install", "bazarr", catalog.Settings{}, Root)
	must(t, err)
	op.State = "rollback_failed"
	must(t, e.save(op))
	if err := e.NightlyCheck(context.Background()); err == nil || !strings.Contains(err.Error(), "skipped") {
		t.Fatalf("not skipped: %v", err)
	}
	u, err := e.UpdateList()
	must(t, err)
	if !strings.Contains(u.Note, "was skipped") || len(u.Entries) != len(before.Entries) || !u.Checked.Equal(before.Checked) {
		t.Errorf("the list after a skipped check: note %q, %d entries (was %d), checked %v (was %v)", u.Note, len(u.Entries), len(before.Entries), u.Checked, before.Checked)
	}
}

type imageDateRunner struct {
	t       *testing.T
	image   string
	missing string
}

func (r imageDateRunner) Run(_ context.Context, name string, args ...string) (string, error) {
	r.t.Helper()
	want := []string{"image", "inspect", "--format", imageMetadataFormat, "--", r.image, r.missing}
	if name != "docker" || strings.Join(args, " ") != strings.Join(want, " ") {
		r.t.Fatalf("date lookup: %s %q", name, args)
	}
	return r.image + " \"2026-12-06T00:00:00.123Z\"\nNo such image", errors.New("one missing image")
}

func TestImageDatesUseOnlyImmutableIDsAndAllowMissingImages(t *testing.T) {
	image := "sha256:" + strings.Repeat("a", 64)
	missing := "sha256:" + strings.Repeat("b", 64)
	e := Engine{Run: imageDateRunner{t: t, image: image, missing: missing}}
	entries := []EntryState{
		{Running: image, Candidate: missing},
		{Running: "latest", Candidate: image},
	}
	e.setImageMetadata(context.Background(), entries)
	want, err := time.Parse(time.RFC3339Nano, "2026-12-06T00:00:00.123Z")
	if err != nil {
		t.Fatal(err)
	}
	if !entries[0].RunningCreated.Equal(want) || !entries[1].CandidateCreated.Equal(want) ||
		!entries[0].CandidateCreated.IsZero() || !entries[1].RunningCreated.IsZero() {
		t.Fatalf("dates don't match the images: %+v", entries)
	}
}

// Same Linux manifest, two different Caddy indexes (Windows-only change).
func TestPlatformOnlyChangeWithdrawsOldOfferAndStillFindsNextRelease(t *testing.T) {
	const ref = "example.com/caddy:latest"
	const index = "sha256:ba5419d52b77fc3e52d78418342ed27f009d9d36dbae790d12a5dfbbde1b4ab7"
	const manifest = "sha256:fc9cbc100585871d18d4e451cca7021785c90a7006087427ae5ceb3e4efe6424"
	e, d, reg := updFixture(t)
	running := d.images[ref]
	reg.digests[ref] = index
	d.pulls["example.com/caddy@"+index] = index
	check := func() EntryState {
		t.Helper()
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
		neverChanged(t, d)
		return stateOf(t, e, "caddy")
	}
	if s := check(); s.State != StateUpdate || s.Candidate != index {
		t.Fatalf("no metadata: %+v", s)
	}
	d.liveDigest = map[string]string{"caddy": manifest}
	reg.manifests = map[string]string{index: manifest}
	d.calls = nil
	for i := 0; i < 3; i++ {
		s := check()
		if s.State != StateCurrent || s.Candidate != "" || s.Digest != "" || s.EquivalentIndex != index || s.EquivalentManifest != manifest || d.images[ref] != running || d.images[candidateTag("caddy")] != "" || d.saw("pull --quiet") {
			t.Fatalf("repeat %d: %+v", i, s)
		}
	}
	reg.digests[ref] = dg("d")
	d.pulls["example.com/caddy@"+dg("d")] = iid("d")
	reg.manifests[iid("d")] = dg("e")
	if s := check(); s.State != StateUpdate || s.Candidate != iid("d") || s.EquivalentIndex != "" {
		t.Fatalf("new release: %+v", s)
	}
}

func TestEquivalentLocalTagDoesNotHideUpstreamRelease(t *testing.T) {
	e, d, reg := updFixture(t)
	ref := "example.com/sonarr:latest"
	d.liveDigest = map[string]string{"sonarr": dg("c"), "sonarr4k": dg("c")}
	reg.manifests = map[string]string{iid("f"): dg("c"), iid("e"): dg("d")}
	delete(d.digests, d.images[ref]) // the external pull left the old image dangling
	d.images[ref] = iid("f")
	d.digests[iid("f")] = []string{"example.com/sonarr@" + dg("a")}
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateCurrent {
		t.Fatalf("equivalent tag: %+v", s)
	}
	reg.digests[ref] = dg("b")
	d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateUpdate || s.Candidate != iid("e") || s.Reason != ReasonNewImage || d.images[ref] != iid("f") {
		t.Fatalf("moved tag: %+v", s)
	}
	neverChanged(t, d)
}

func TestEquivalentIndexRequiresEveryRunningManifest(t *testing.T) {
	e, d, reg := updFixture(t)
	ref := "example.com/sonarr:latest"
	reg.digests[ref] = dg("b")
	d.pulls["example.com/sonarr@"+dg("b")] = dg("b")
	reg.manifests = map[string]string{dg("b"): dg("c")}
	d.liveDigest = map[string]string{"sonarr": dg("c"), "sonarr4k": dg("c")}
	for _, tc := range []struct{ other, state string }{{dg("c"), StateCurrent}, {dg("f"), StateUpdate}, {"", StateUpdate}, {dg("c"), StateCurrent}} {
		d.liveDigest["sonarr4k"] = tc.other
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
		if s := stateOf(t, e, "sonarr"); s.State != tc.state {
			t.Fatalf("second service %q: %+v", tc.other, s)
		}
	}
	neverChanged(t, d)
}
