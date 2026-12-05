package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- a fake Docker for the check ----

type updContainer struct {
	image, id, hash string
	running         bool
}

type updDocker struct {
	mu         sync.Mutex
	calls      []string
	containers map[string]updContainer // by name
	images     map[string]string       // a reference or tag -> image id
	digests    map[string][]string     // image id -> RepoDigests
	tags       map[string]int          // image id -> how many tags
	compose    map[string]string       // service -> the reference compose names
	hashes     map[string]string       // service -> the hash compose gives with the scratch override
	pulls      map[string]string       // repo@digest -> the id a pull brings
	scratch    map[string]string       // service -> the image the scratch override named
	failPull   bool
}

func (d *updDocker) Run(_ context.Context, name string, args ...string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	cmd := name + " " + strings.Join(args, " ")
	d.calls = append(d.calls, cmd)
	last := args[len(args)-1]
	switch {
	case len(args) > 2 && args[0] == "inspect" && args[1] == "--type":
		c, ok := d.containers[last]
		if !ok {
			return "Error: No such container: " + last, errors.New("exit 1")
		}
		j := func(v any) string { b, _ := json.Marshal(v); return string(b) }
		return fmt.Sprintf("%s %s %s %s\n", j(c.image), j(c.id), j(c.running), j(c.hash)), nil
	case args[0] == "image" && args[1] == "inspect" && args[3] == "{{.Id}}":
		id, ok := d.images[last]
		if !ok {
			return "Error: No such image: " + last, errors.New("exit 1")
		}
		return id + "\n", nil
	case args[0] == "image" && args[1] == "inspect" && args[3] == "{{json .RepoDigests}}":
		b, _ := json.Marshal(d.digests[last])
		return string(b) + "\n", nil
	case args[0] == "image" && args[1] == "inspect" && args[3] == "{{len .RepoTags}}":
		return fmt.Sprintf("%d\n", d.tags[last]), nil
	case args[0] == "image" && args[1] == "rm":
		delete(d.images, last)
		return "", nil
	case args[0] == "tag":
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
		return "", nil
	case args[0] == "info":
		return "/var/lib/docker\n", nil
	case args[0] == "images":
		var tags []string
		for ref := range d.images {
			if t, ok := strings.CutPrefix(ref, candidateRepo+":"); ok {
				tags = append(tags, t)
			}
		}
		sort.Strings(tags)
		return strings.Join(tags, "\n"), nil
	case args[0] == "compose" && hasArg(args, "--images"):
		ref, ok := d.compose[last]
		if !ok {
			return "no such service", errors.New("exit 1")
		}
		return "WARN[0000] a warning compose prints\n" + ref + "\n", nil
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

func hasArg(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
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

type updRegistry struct {
	mu      sync.Mutex
	digests map[string]string
	asked   []string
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
		tags: map[string]int{}, compose: map[string]string{}, hashes: map[string]string{}, pulls: map[string]string{}}
	reg := &updRegistry{digests: map[string]string{}}
	e := New(stackDir, stateDir, d, nil)
	e.Reg, e.ownerUID = reg, os.Getuid()
	e.freeSpace = func(string) (uint64, error) { return 100 << 30, nil }
	ents, err := e.Entries()
	if err != nil {
		t.Fatal(err)
	}
	for i, ent := range ents {
		ref := "example.com/" + ent.Name + ":latest"
		id := iid(fmt.Sprintf("%x", i+1))
		d.images[ref] = id
		d.digests[id] = []string{"example.com/" + ent.Name + "@" + dg("a")}
		reg.digests[ref] = dg("a")
		for _, svc := range ent.Services {
			d.containers[svc] = updContainer{image: ref, id: id, hash: hh("c"), running: true}
			d.compose[svc] = ref
			d.hashes[svc] = hh("c")
		}
	}
	return e, d, reg
}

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
		case f[1] == "image" && f[2] == "rm" && !strings.HasPrefix(f[3], candidateRepo+":") && !strings.HasPrefix(f[3], "sha256:"):
			t.Errorf("the check removed an image by a name not its own: %s", c)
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
		case "socket-proxy", "dozzle-socket-proxy", "mon-socket-proxy", "lumi", "ollama-lumi":
			t.Errorf("%s is never on the list", ent.Name)
		}
	}
}

func TestReferencesAreNormalisedAsDockerDoes(t *testing.T) {
	for in, want := range map[string]string{
		"caddy":                         "docker.io/library/caddy",
		"henrygd/beszel-agent":          "docker.io/henrygd/beszel-agent",
		"docker.io/library/caddy":       "docker.io/library/caddy",
		"index.docker.io/library/caddy": "docker.io/library/caddy",
		"lscr.io/linuxserver/sonarr":    "lscr.io/linuxserver/sonarr",
		"localhost:5000/app":            "localhost:5000/app",
		"ghcr.io/wg-easy/wg-easy":       "ghcr.io/wg-easy/wg-easy",
		"registry.example.com:5000/x/y": "registry.example.com:5000/x/y",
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
	d.containers["radarr4k"] = r4k                                                                 // split
	d.hashes["seerr"] = hh("d")                                                                    // settings changed
	if err := os.Chmod(filepath.Join(e.StackDir, "tinyauth", "compose.yaml"), 0o666); err != nil { // not root's
		t.Fatal(err)
	}
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"prowlarr": StateMissing, "homepage": StateStopped, "autokuma": StatePinned, "diun": StateUnreadable,
		"radarr": StateSplit, "seerr": StateSettings, "tinyauth": StateNotRoots, "sonarr": StateCurrent,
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
	d.tags[iid("e")] = 0
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !d.saw("image rm " + iid("e")) {
		t.Error("the replaced candidate, untagged and unused, is removed by its id")
	}
	d.tags[iid("7")] = 1
	reg.digests[ref] = dg("8")
	d.pulls["example.com/sonarr@"+dg("8")] = iid("8")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if d.saw("image rm " + iid("7")) {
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
	d.compose["sonarr"] = "SECRET=hunter2 not a reference"
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(e.updatesPath())
	if strings.Contains(string(b), "hunter2") || strings.Contains(string(b), "WARN") {
		t.Fatalf("compose's output reached updates.json: %s", b)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateUnreadable {
		t.Errorf("sonarr: %+v", s)
	}
}

// ---- Check now and the schedule ----

func TestCheckNowIsBusyWhileTheLockIsHeldAndWaitsFifteenMinutes(t *testing.T) {
	e, _, _ := updFixture(t)
	now := time.Date(2026, 12, 5, 20, 0, 0, 0, time.UTC)
	e.Now = func() time.Time { return now }
	e.mu.Lock()
	if _, err := e.CheckNow(); !errors.Is(err, ErrBusy) {
		t.Fatalf("an op holds the lock: %v", err)
	}
	e.mu.Unlock()
	run, err := e.CheckNow()
	if err != nil {
		t.Fatal(err)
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
	if _, err := e.CheckNow(); !errors.As(err, &soon) {
		t.Fatalf("within 15 minutes: %v", err)
	}
	now = now.Add(2 * time.Minute)
	run, err = e.CheckNow()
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
	loc, err := time.LoadLocation(nightlyZone)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ now, want time.Time }{
		{time.Date(2026, 12, 5, 20, 0, 0, 0, time.UTC), time.Date(2026, 12, 6, 3, 17, 0, 0, loc)},
		{time.Date(2026, 12, 6, 3, 16, 0, 0, loc), time.Date(2026, 12, 6, 3, 17, 0, 0, loc)},
		{time.Date(2026, 12, 6, 3, 17, 0, 0, loc), time.Date(2026, 12, 7, 3, 17, 0, 0, loc)},
		{time.Date(2026, 3, 8, 1, 0, 0, 0, loc), time.Date(2026, 3, 8, 3, 17, 0, 0, loc)},     // clocks go forward at 2:00
		{time.Date(2026, 10, 31, 23, 0, 0, 0, loc), time.Date(2026, 11, 1, 3, 17, 0, 0, loc)}, // and back at 2:00
	} {
		got := NextNightly(c.now)
		if !got.Equal(c.want) || got.In(loc).Hour() != 3 || got.In(loc).Minute() != 17 {
			t.Errorf("after %v: %v, want %v", c.now, got, c.want)
		}
	}
}

func TestTheNightlyCleanUpTakesOnlyTheCandidatesOfEntriesGoneFromTheList(t *testing.T) {
	e, d, reg := updFixture(t)
	d.images[candidateTag("gone-app")] = iid("9")
	reg.digests["example.com/sonarr:latest"] = dg("b") // sonarr has a candidate of its own, which stays
	d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !d.saw("image rm " + candidateTag("gone-app")) {
		t.Error("a removed app's candidate goes")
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
