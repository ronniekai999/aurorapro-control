package engine

// Container updates (plans/pending/container-updates.md), step 1.1: the list
// of what the Store can update, and each entry's state as the last check
// found it. The check itself is in updatecheck.go.

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Update groups, in Update all's order (the decision log: Store apps, media,
// monitoring, then plumbing, Caddy, Tinyauth and wg-easy last).
const (
	GroupStore      = "store"
	GroupMedia      = "media"
	GroupMonitoring = "monitoring"
	GroupPlumbing   = "plumbing"
)

// An entry's states (rule 2), in the order they're judged: the first that
// applies is the entry's state.
const (
	StateMissing      = "missing"          // no container
	StateStopped      = "stopped"          // its container isn't running: an update never starts one
	StateNotRoots     = "not root's"       // rule 9: its project isn't root's alone
	StatePinned       = "pinned"           // a digest in its compose file: never asked
	StateUnreadable   = "unreadable"       // the registry or a read failed
	StateSplit        = "split"            // a pair's two containers run different images
	StateSettings     = "settings changed" // rule 3
	StateFailed       = "failed last time" // this candidate was tried and put back
	StateUpdate       = "update"
	StateCurrent      = "current"
	candidateRepo     = "aurora-store/candidate"
	updatesFile       = "updates.json"
	checkNowEvery     = 15 * time.Minute // Docker Hub's anonymous limits
	pullFloor         = 10 << 30         // bytes free on Docker's disk before a pull
	nightlyZone       = "America/Indiana/Indianapolis"
	nightlyHour       = 3
	nightlyMinute     = 17
	updateScratchDirN = "updates"
)

// The reasons an `update` gives (rule 2), in fixed words.
const (
	ReasonNewImage = "a newer image for its tag"
	ReasonTagMoved = "its tag already moved to another image through a pull outside the Store"
	ReasonRefMoved = "its compose files now name another image reference"
)

// The reasons a `not root's` gives (rule 9), in fixed words: the cause is in
// the engine's log alone (it may name a file).
const (
	ReasonNotRoots       = "its project folder or files aren't root's alone"
	ReasonUncheckedFiles = "its compose files can't be read as the Store reads them, or name files it doesn't check"
)

// UpdateProbe is how an entry is asked whether it answers (rule 8). Step 1.2
// runs it; the list carries it.
type UpdateProbe struct {
	// Kind: "store" (the Store app's catalog check), "http" (GET of Path on
	// the host address and port docker inspect shows published for Port),
	// "running" (running and not restarted for 60 s), and from step 1.3
	// "front" (wg-easy's: its front page on the published address of Port
	// answers as a draft's front page may), "caddy" (the Store tile's route
	// through Caddy answers; an update then runs the guard checks) and
	// "tinyauth" (Path on 127.0.0.1:3010, the Caddyfile's forward_auth: it
	// publishes no port; an update then runs the guard checks and the Store
	// page's check). With no published port, "http" and "front" wait for
	// "running".
	Kind string `json:"kind"`
	Port int    `json:"port,omitempty"` // the container port whose published address is dialled
	Path string `json:"path,omitempty"`
}

// UpdateEntry is one thing the Store can update: one container, or a pair
// that runs one image (sonarr and sonarr4k), checked, updated and put back
// together. The list is the engine's own (Entries): a name from the page or
// Lumi is looked up in it, and nothing else names a project, path or image.
type UpdateEntry struct {
	Name     string   `json:"name"`
	Group    string   `json:"group"`
	Services []string `json:"services"` // compose services, each its container's name
	Dir      string   `json:"dir"`      // the compose project's folder
	// Files are its compose files, relative to Dir. Optional ones (the
	// stack's override) are used when they're there.
	Files    []string `json:"files"`
	Optional []string `json:"optional,omitempty"`
	// EnvFiles are env files besides .env (relative to Dir), checked by rule
	// 9 when they're there.
	EnvFiles []string `json:"env_files,omitempty"`
	// Settings is the path its settings are mounted at inside the container
	// (rule 6: the copies come from the host folder mounted there); "" for an
	// entry with nothing to copy, SettingsUnknown for one whose copies aren't
	// known yet (the plan's "read at pickup", or a catalog entry that couldn't
	// be read), which an update refuses.
	Settings string `json:"settings,omitempty"`
	// Copies is what an update copies of its settings folder (rule 6); empty
	// for an entry with nothing to copy (Settings "").
	Copies CopyRow `json:"copies,omitzero"`
	// Probes, by service.
	Probes map[string]UpdateProbe `json:"probes"`
	// SelfUpdating marks an entry whose container may update itself at start
	// (Plex: its VERSION is read from its container, alone, rule 9).
	SelfUpdating bool `json:"self_updating,omitempty"`
	// Own is a Store app: the engine's own project (apps/<id>).
	Own bool `json:"own,omitempty"`
	// PutBackNote is the warning shown if the update may have started the
	// new image. AutoKuma can lose the history of any monitors it deletes.
	PutBackNote string `json:"put_back_note,omitempty"`
	// composeProject pins commands to a verified project during apply-settings.
	// The project name itself is journaled on ApplyRun.
	composeProject string
}

func probeHTTP(port int, path string) UpdateProbe {
	return UpdateProbe{Kind: "http", Port: port, Path: path}
}

var probeRunning = UpdateProbe{Kind: "running"}

// stackEntries are the entries that aren't Store apps, in Update all's
// order within their groups. From the server, Dec 5 (the plan's table); the
// stack's ports and URL bases are its compose file's.
func (e *Engine) stackEntries() []UpdateEntry {
	ms := e.StackDir
	media := func(name string, services []string, settings string, probes map[string]UpdateProbe) UpdateEntry {
		// Compose reads the whole project, wg-easy's env file included, for
		// any of its services: every entry here checks it (rule 9).
		return UpdateEntry{Name: name, Group: GroupMedia, Services: services, Dir: ms,
			Files: []string{"docker-compose.yml", "docker-compose.override.yml"}, Optional: []string{"docker-compose.override.yml"},
			EnvFiles: []string{"wg-easy-init.env"}, Settings: settings, Copies: stackRows[name], Probes: probes}
	}
	one := func(svc string, p UpdateProbe) map[string]UpdateProbe { return map[string]UpdateProbe{svc: p} }
	plex := media("plex", []string{"plex"}, "/config", one("plex", probeHTTP(32400, "/identity")))
	plex.SelfUpdating = true
	monitoring := func(name, settings string) UpdateEntry {
		return UpdateEntry{Name: name, Group: GroupMonitoring, Services: []string{name},
			Dir: filepath.Join(ms, "monitoring"), Files: []string{"compose.yaml"},
			Settings: settings, Copies: stackRows[name], Probes: one(name, probeRunning)}
	}
	autokuma := monitoring("autokuma", "/data")
	autokuma.PutBackNote = "If the new AutoKuma deleted Uptime Kuma monitors (ON_DELETE: delete), the old version can recreate them from its monitor files. Their previous history is lost if they were deleted."
	caddy := media("caddy", []string{"caddy"}, "", one("caddy", UpdateProbe{Kind: probeCaddy}))
	caddy.Group = GroupPlumbing
	wg := media("wg-easy", []string{"wg-easy"}, "/etc/wireguard", one("wg-easy", UpdateProbe{Kind: probeFront, Port: 51821}))
	wg.Group = GroupPlumbing
	return []UpdateEntry{
		media("sabnzbd", []string{"sabnzbd"}, "/config", one("sabnzbd", probeHTTP(8080, "/sabnzbd/api?mode=version"))),
		media("prowlarr", []string{"prowlarr"}, "/config", one("prowlarr", probeHTTP(9696, "/prowlarr/ping"))),
		media("sonarr", []string{"sonarr", "sonarr4k"}, "/config", map[string]UpdateProbe{
			"sonarr": probeHTTP(8989, "/sonarr/ping"), "sonarr4k": probeHTTP(8989, "/sonarr4k/ping")}),
		media("radarr", []string{"radarr", "radarr4k"}, "/config", map[string]UpdateProbe{
			"radarr": probeHTTP(7878, "/radarr/ping"), "radarr4k": probeHTTP(7878, "/radarr4k/ping")}),
		media("emby", []string{"emby"}, "/config", one("emby", probeHTTP(8096, "/System/Info/Public"))),
		plex,
		media("homepage", []string{"homepage"}, "", one("homepage", probeHTTP(3000, "/api/healthcheck"))),
		{Name: "seerr", Group: GroupMedia, Services: []string{"seerr"}, Dir: filepath.Join(ms, "seerr"),
			Files: []string{"compose.yaml"}, Settings: "/app/config", Copies: stackRows["seerr"], Probes: one("seerr", probeHTTP(5055, "/api/v1/status"))},
		autokuma,
		monitoring("beszel-agent", ""),
		monitoring("diun", "/data"),
		caddy,
		{Name: "tinyauth", Group: GroupPlumbing, Services: []string{"tinyauth"}, Dir: filepath.Join(ms, "tinyauth"),
			Files: []string{"compose.yaml"}, Settings: "/data", Copies: stackRows["tinyauth"], Probes: one("tinyauth", UpdateProbe{Kind: probeTinyauth, Path: tinyauthHealth})},
		wg,
	}
}

// SettingsUnknown is an entry whose copies aren't known: an update refuses
// it rather than copy nothing (an installed draft whose draft is gone).
const SettingsUnknown = "?"

// plexDB is where Plex keeps its databases and settings under /config.
const plexDB = "Library/Application Support/Plex Media Server"

// stackRows are what each stack entry's update copies (the plan's "What
// each entry copies", with Tinyauth's and wg-easy's read on the server at
// 1.2's pickup, Dec 6). Homepage, Caddy and the Beszel agent copy nothing.
var stackRows = map[string]CopyRow{
	"sabnzbd":  {Files: []string{"sabnzbd.ini"}, Globs: []string{"admin/*.db"}},
	"prowlarr": {Files: []string{"config.xml"}, Globs: []string{"*.db"}},
	"sonarr":   {Files: []string{"config.xml"}, Globs: []string{"*.db"}},
	"radarr":   {Files: []string{"config.xml"}, Globs: []string{"*.db"}},
	"emby":     {Files: []string{"config/system.xml"}, Globs: []string{"data/*.db"}},
	"plex": {Files: []string{
		plexDB + "/Plug-in Support/Databases/com.plexapp.plugins.library.db",
		plexDB + "/Plug-in Support/Databases/com.plexapp.plugins.library.blobs.db",
		plexDB + "/Preferences.xml"}},
	"seerr":    {Files: []string{"db/db.sqlite3", "settings.json"}},
	"diun":     {Files: []string{"diun.db"}},
	"autokuma": {Whole: true},
	"tinyauth": {Files: []string{"tinyauth.db"}},
	"wg-easy":  {Files: []string{"wg-easy.db"}},
}

// storeRows are what a catalog app's update copies; every catalog app has
// one (a test holds it to that). An empty row copies nothing (Dozzle's: no
// database an update migrates). A draft, or an app with no row, copies its
// whole settings folder (a desktop's without .cache).
var storeRows = map[string]CopyRow{
	"bazarr":            {Files: []string{"db/bazarr.db", "config/config.yaml"}},
	"speedtest-tracker": {Files: []string{"database.sqlite"}},
	"dozzle":            {},
}

// Entries is the list of what the Store can update, in Update all's order:
// the Store's own apps (from its records, by App ID), then the stack's.
// Lumi's project and every image pinned to a digest are never on it.
func (e *Engine) Entries() ([]UpdateEntry, error) {
	recs, err := e.records()
	if err != nil {
		return nil, err
	}
	var out []UpdateEntry
	for _, r := range recs {
		ent := UpdateEntry{Name: r.App, Group: GroupStore, Services: []string{r.App}, Dir: e.appDir(r.App),
			Files: []string{"compose.yaml"}, Probes: map[string]UpdateProbe{r.App: {Kind: "store"}}, Own: true}
		row, known := storeRows[r.App]
		switch f, ok, err := e.Lookup(r.App); {
		case known && row.empty():
		case err != nil || !ok || f.App.ID == "": // an installed draft whose draft file is gone, say
			ent.Settings = SettingsUnknown
		default:
			for _, v := range f.App.Volumes {
				if v.Kind == "appdata" {
					ent.Settings = v.Target
					break
				}
			}
			if !known {
				row = CopyRow{Whole: true}
				if f.App.Desktop {
					row.Skip = []string{".cache"}
				}
			}
			ent.Copies = row
		}
		out = append(out, ent)
	}
	return append(out, e.stackEntries()...), nil
}

// Entry looks a name up in the list.
func (e *Engine) Entry(name string) (UpdateEntry, bool, error) {
	ents, err := e.Entries()
	if err != nil {
		return UpdateEntry{}, false, err
	}
	for _, ent := range ents {
		if ent.Name == name {
			return ent, true, nil
		}
	}
	return UpdateEntry{}, false, nil
}

// EntryState is one entry as the last check found it. Its words are fixed
// (rule 9): no compose output, nothing from an app's settings.
type EntryState struct {
	Name     string   `json:"name"`
	Group    string   `json:"group"`
	Services []string `json:"services"`
	State    string   `json:"state"`
	Reason   string   `json:"reason,omitempty"`
	Ref      string   `json:"ref,omitempty"`     // the image reference its compose files name
	Running  string   `json:"running,omitempty"` // the image id its container runs
	// Avoid downloading an unchanged index every night after its candidate
	// tag is removed. Recheck the running manifest before reusing this proof.
	EquivalentIndex    string `json:"equivalent_index,omitempty"`
	EquivalentManifest string `json:"equivalent_manifest,omitempty"`
	// Candidate is the image an update would bring in (tagged
	// aurora-store/candidate:<name>), and Digest its registry digest ("" for
	// one a pull outside the Store put on its tag).
	Candidate        string    `json:"candidate,omitempty"`
	Digest           string    `json:"digest,omitempty"`
	RunningCreated   time.Time `json:"running_created,omitzero"`
	CandidateCreated time.Time `json:"candidate_created,omitzero"`
	// Display-only OCI image versions, never the result of querying an app.
	RunningImageVersion   string `json:"running_image_version,omitempty"`
	CandidateImageVersion string `json:"candidate_image_version,omitempty"`
	// FirstUpdateRequired is derived from the journal in UpdateList only.
	// The entry still shows the scan's state and candidate for root.
	FirstUpdateRequired bool `json:"first_update_required,omitempty"`
	// TooBig marks an entry reading update or failed last time whose whole
	// settings folder held more than 2 GiB to copy at the check (step 2.1;
	// Ronnie, Dec 6), so the Updates tab says so and offers no button. The
	// update's own rule 4.1 still decides; a check that can't tell leaves it
	// unmarked.
	TooBig bool `json:"too_big,omitempty"`
	// Failed marks the candidate that was tried and put back (step 1.2 sets
	// it): kept while that candidate is still the one, and while the entry is
	// pinned (whatever it runs then, rule 1). A check that ends at a state
	// before the registry is asked (missing, stopped, not root's,
	// unreadable, split, settings changed), or in doubt, keeps it as it was,
	// and so does one that offers a fix while the app's own tag names the
	// image that failed (rule 2's offer, step 1.2b: the mark stays beside the
	// fix). Otherwise a check of the unpinned entry that finds another
	// candidate, or none (it runs that one, or what the registry names),
	// drops it, and so does an update that ends done.
	Failed string `json:"failed,omitempty"`
	// Version is, for an entry that updates itself inside its container
	// (Plex), the VERSION its container was made with when it isn't
	// "docker": "latest" or "public" (it downloads a version at every
	// start, which the Store neither updates nor puts back), or a version
	// pinned to recover it (the plan's Plex paragraph). Read alone, by
	// Docker's own template.
	Version string `json:"version,omitempty"`
	// Since is, for an entry that reads missing or stopped, when a check
	// first found it so (either one): over a week on, its candidate goes
	// (rule 7, step 1.2b).
	Since time.Time `json:"since,omitzero"`
}

// candidateKey is how a candidate is named in the failed-last-time mark: its
// registry digest, or its image id when it has none.
func (s EntryState) candidateKey() string {
	if s.Digest != "" {
		return s.Digest
	}
	if s.Candidate != "" {
		return "id:" + s.Candidate
	}
	return ""
}

// Updates is updates.json: the last check's outcome, with its time and
// whether a person or the schedule asked (never who, rule 10).
type Updates struct {
	Checked time.Time    `json:"checked,omitzero"`
	Asked   string       `json:"asked,omitempty"` // "person" or "schedule"
	Note    string       `json:"note,omitempty"`  // a check cut short, or short of space
	Entries []EntryState `json:"entries"`
	// Runs are the Update all runs of the last week (step 1.4).
	Runs []Run `json:"runs,omitempty"`
	// Checking is set while a check runs (from Started), in the answer only.
	Checking bool      `json:"checking"`
	Started  time.Time `json:"started,omitzero"`
	// CheckAgain is the end of the current manual-check cooldown, in the answer only.
	CheckAgain time.Time `json:"check_again,omitzero"`
}

// UpdateCount is how many entries read `update` (what the tile, Update all
// and Lumi's list count).
func (u Updates) UpdateCount() int {
	n := 0
	for _, s := range u.Entries {
		if s.State == StateUpdate {
			n++
		}
	}
	return n
}

// checkState is the check under way, read without the engine's lock.
type checkState struct {
	mu       sync.Mutex
	started  time.Time // zero: no check running
	asked    time.Time // the last check a person asked for, for Check now's limit
	lumi     time.Time // when Lumi's last check ended, whatever became of it (LumiCheck)
	lumiRuns bool      // one of Lumi's is under way
	n        uint64    // the number of the latest check started (endCheck's)
}

func (e *Engine) updatesPath() string { return filepath.Join(e.StateDir, updatesFile) }

// readUpdates reads updates.json (empty when there's none yet).
func (e *Engine) readUpdates() (Updates, error) {
	var u Updates
	b, err := os.ReadFile(e.updatesPath())
	if errors.Is(err, fs.ErrNotExist) {
		return Updates{Entries: []EntryState{}}, nil
	}
	if err != nil {
		return u, err
	}
	if err := json.Unmarshal(b, &u); err != nil {
		return u, err
	}
	if u.Entries == nil {
		u.Entries = []EntryState{}
	}
	return u, nil
}

func (e *Engine) writeUpdates(u Updates) error {
	u.Checking, u.Started, u.CheckAgain = false, time.Time{}, time.Time{}
	u.Entries = slices.Clone(u.Entries)
	for i := range u.Entries {
		u.Entries[i].FirstUpdateRequired = false
	}
	b, err := json.MarshalIndent(u, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(e.StateDir, 0o700); err != nil {
		return err
	}
	return writeAtomic(e.updatesPath(), append(b, '\n'), 0o600)
}

// UpdateList is the last check's outcome, with a check under way marked.
// It takes no lock, so it answers while a check or an op runs.
func (e *Engine) UpdateList() (Updates, error) {
	u, err := e.readUpdates()
	if err != nil {
		return u, err
	}
	// Only the journal can lift a first-update restriction. If it can't
	// be read, still show the scan with all three entries protected.
	pending := e.pendingFirstUpdates()
	for i := range u.Entries {
		s := &u.Entries[i]
		s.FirstUpdateRequired = pending[s.Name]
	}
	for i, r := range u.Runs {
		if ended, ok := e.endedRun(r.ID); ok && r.State == RunRunning {
			u.Runs[i] = ended // it ended; the list couldn't record that
		}
	}
	e.checks.mu.Lock()
	if !e.checks.started.IsZero() {
		u.Checking, u.Started = true, e.checks.started
	}
	if !e.checks.asked.IsZero() {
		if next := e.checks.asked.Add(checkNowEvery); e.Now().Before(next) {
			u.CheckAgain = next
		}
	}
	e.checks.mu.Unlock()
	return u, nil
}

// ---- image references ----

var refRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]*(:[0-9]+)?[a-z0-9._/-]*(:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(@sha256:[a-f0-9]{64})?$`)

// validRef says whether s is an image reference the engine passes to Docker
// (no spaces, no options, no empty or dot path parts).
func validRef(s string) bool {
	if len(s) > 255 || !refRE.MatchString(s) {
		return false
	}
	for _, part := range strings.Split(repoOf(s), "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// pinned says whether a reference names a digest.
func pinned(ref string) bool { return strings.Contains(ref, "@sha256:") }

// repoOf is a reference without its tag or digest.
func repoOf(ref string) string {
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	slash := strings.LastIndex(ref, "/")
	if i := strings.LastIndex(ref, ":"); i > slash {
		ref = ref[:i]
	}
	return ref
}

// normRepo is a repository's full name, as Docker normalises it: Docker
// Hub's short names (caddy, henrygd/beszel-agent) get docker.io and, alone,
// library/.
func normRepo(repo string) string {
	first, rest, ok := strings.Cut(repo, "/")
	if !ok || (!strings.ContainsAny(first, ".:") && first != "localhost") {
		repo = "docker.io/" + repo
		first, rest, _ = strings.Cut(repo, "/")
	}
	if first == "index.docker.io" || first == "registry-1.docker.io" {
		first = "docker.io"
	}
	if first == "docker.io" && !strings.Contains(rest, "/") {
		rest = "library/" + rest
	}
	return first + "/" + rest
}
