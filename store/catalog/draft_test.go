package catalog

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// freshRSS is a draft as a proposer would send it for LinuxServer's FreshRSS.
func freshRSS() Draft {
	return Draft{
		Image:    "freshrss",
		Summary:  "A free, self-hostable aggregator for RSS feeds.",
		Category: "RSS",
		Version:  "1.30.4-ls331",
		Built:    "2026-11-15",
		Port:     80,
		Volumes:  []string{"/config"},
	}
}

// firefox is a desktop's draft as Lumi proposes LinuxServer's Firefox: the
// HTTP port of its 3000/3001 pair, and the 1 GB of shared memory its list
// asks for.
func firefox() Draft {
	return Draft{
		Image:    "firefox",
		Summary:  "Firefox Browser is a free and open-source web browser.",
		Category: "Web Browser",
		Version:  "1460.0.0-ls12",
		Built:    "2026-11-15",
		Port:     3000,
		Volumes:  []string{"/config"},
		Desktop:  true,
		ShmMiB:   1024,
	}
}

func TestADraftPasses(t *testing.T) {
	if err := CheckDraft(freshRSS()); err != nil {
		t.Fatal(err)
	}
	d := freshRSS()
	d.Image, d.Category, d.Port = "sickgear", "Media Management", 8081
	d.Volumes = []string{"/config", "/tv", "/downloads", "/data/movies"}
	d.LeftOut = []string{"port 9898 (optional): metrics", "/music (optional)"}
	if err := CheckDraft(d); err != nil {
		t.Fatal(err)
	}
	d = freshRSS()
	d.Summary = "Kavita® – a reader for comics, manga and books, à la µ’s ™"
	if err := CheckDraft(d); err != nil {
		t.Fatal(err)
	}
	d = freshRSS()
	d.Category = " Storage, Media Management"
	if err := CheckDraft(d); err != nil {
		t.Fatal(err)
	}
	d = freshRSS()
	d.Image, d.Category, d.Volumes = "lazylibrarian", "Books", []string{"/config", "/downloads", "/books"}
	if err := CheckDraft(d); err != nil {
		t.Fatal(err)
	}
	d.Category, d.Volumes = "Storage,Media Management", []string{"/config", "/data"}
	if err := CheckDraft(d); err != nil {
		t.Fatal(err)
	}
}

// A desktop draft passes on either port of a desktop pair, with shared
// memory from 64 MiB to 2 GB, or none.
func TestADesktopDraftPasses(t *testing.T) {
	for _, edit := range []func(*Draft){
		func(d *Draft) {},
		func(d *Draft) { d.Image, d.Port = "boinc", 8080 },
		func(d *Draft) { d.ShmMiB = 0 },
		func(d *Draft) { d.ShmMiB = MinShmMiB },
		func(d *Draft) { d.ShmMiB = MaxShmMiB },
	} {
		d := firefox()
		edit(&d)
		if err := CheckDraft(d); err != nil {
			t.Errorf("%+v: %v", d, err)
		}
	}
}

// The App a draft builds is pinned whole (a library app's, under both
// choices, below); a new field in App or Health fails the field counts, so
// it gets a look before it can reach a draft's App unseen.
func TestADraftsAppIsOnlyWhatTheEngineFixes(t *testing.T) {
	got := freshRSS().App(9105, Choices{}, ProposerLumi)
	want := App{
		ID:          "freshrss",
		Name:        "freshrss",
		Summary:     "A free, self-hostable aggregator for RSS feeds.",
		Icon:        "mdi-package-variant",
		Image:       "lscr.io/linuxserver/freshrss:latest",
		Port:        80,
		HostPort:    9105,
		Group:       "Run the server",
		LinuxServer: true,
		Volumes:     []Volume{{Kind: "appdata", Target: "/config"}},
		Health:      Health{Path: "/", FrontPage: true},
		Login:       "none",
		Proposed: &Proposed{By: "lumi", Label: "Suggested by Lumi", Summary: "A free, self-hostable aggregator for RSS feeds.",
			Category: "RSS", Version: "1.30.4-ls331", Built: "2026-11-15"},
		Notes: []string{
			"Suggested by Lumi from LinuxServer's list (lscr.io/linuxserver/freshrss:latest). Nobody has written a Store entry for it, so check its own setup steps once it's running.",
			"The install pulls whatever lscr.io/linuxserver/freshrss:latest is when you install it, which may be newer than the version proposed.",
		},
		Risks: []string{
			"Whether it has a login of its own is unknown: from outside the server, Tinyauth may be the only thing in front of it.",
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("draft app:\n got %+v\nwant %+v", got, want)
	}
	if err := got.Check(); err != nil {
		t.Fatal(err)
	}

	// A desktop's: the same, with its flag and its shared memory.
	got = firefox().App(9107, Choices{}, ProposerRoot)
	want = App{
		ID:          "firefox",
		Name:        "firefox",
		Summary:     "Firefox Browser is a free and open-source web browser.",
		Icon:        "mdi-package-variant",
		Image:       "lscr.io/linuxserver/firefox:latest",
		Port:        3000,
		HostPort:    9107,
		Group:       "Run the server",
		LinuxServer: true,
		Volumes:     []Volume{{Kind: "appdata", Target: "/config"}},
		Health:      Health{Path: "/", FrontPage: true},
		Login:       "none",
		Desktop:     true,
		ShmMiB:      1024,
		Proposed: &Proposed{By: "root", Label: "Proposed from the command line", Summary: "Firefox Browser is a free and open-source web browser.",
			Category: "Web Browser", Version: "1460.0.0-ls12", Built: "2026-11-15"},
		Notes: []string{
			"Proposed from the command line from LinuxServer's list (lscr.io/linuxserver/firefox:latest). Nobody has written a Store entry for it, so check its own setup steps once it's running.",
			"The install pulls whatever lscr.io/linuxserver/firefox:latest is when you install it, which may be newer than the version proposed.",
		},
		Risks: desktopRisks(),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("desktop draft app:\n got %+v\nwant %+v", got, want)
	}
	if err := got.Check(); err != nil {
		t.Fatal(err)
	}

	// A desktop's library line comes after its own.
	d := firefox()
	d.Volumes = []string{"/config", "/downloads"}
	got = d.App(9107, Choices{LibraryWrite: true}, ProposerRoot)
	wantRisks := append(desktopRisks(), "It can read and change everything under /downloads (the downloads and library folder).")
	if !reflect.DeepEqual(got.Risks, wantRisks) {
		t.Fatalf("desktop with a library:\n got %q\nwant %q", got.Risks, wantRisks)
	}
}

// desktopRisks is a desktop draft's risk lines (desktop drafts, step 1.2),
// written out so the test pins their words.
func desktopRisks() []string {
	return []string{
		"It runs a whole desktop on the server with no login of its own. Whoever gets past Tinyauth gets a root terminal in its container (passwordless sudo), file upload and download, the clipboard and sharing links. So does anything on the server itself, at 127.0.0.1 on its port, with no login at all.",
		"A page or file opened in it is one passwordless sudo away from root in its container.",
		"Its /config is the desktop's home: a browser keeps its saved logins and cookies there, and whoever gets past Tinyauth uses them.",
		"From it, the server's home network is reachable: other devices, the router's page, and the stack's ports on the server's own address.",
		"As root in it, whatever runs there can leave files owned by root in its settings folder on the server's own disk, and in any library folder it may write (writes turned on), programs that run as root among them. Anyone with a login on the server who can reach that folder could use them to become root on the server, and they stay after an undo (the Store never deletes app data).",
	}
}

// A library app's draft is pinned whole under both choices: the group (the
// first category the table knows), each volume's kind and read-only flag,
// the risk lines Ronnie reads before turning writes on, the stack network,
// and the left-out notes.
func TestALibraryDraftsAppUnderEachChoice(t *testing.T) {
	d := freshRSS()
	d.Image, d.Category, d.Port = "lidarr", "Storage,Downloaders,Media Servers", 8686
	d.Volumes = []string{"/config", "/music", "/downloads", "/data"}
	d.LeftOut = []string{"port 9898 (optional): metrics", "/books (optional)"}
	base := App{
		ID: "lidarr", Name: "lidarr", Summary: d.Summary, Icon: "mdi-package-variant",
		Image: "lscr.io/linuxserver/lidarr:latest", Port: 8686, HostPort: 9101,
		Group: "Download", LinuxServer: true,
		Health: Health{Path: "/", FrontPage: true}, Login: "none",
		Proposed: &Proposed{By: "lumi", Label: "Suggested by Lumi", Summary: d.Summary, Category: d.Category,
			Version: "1.30.4-ls331", Built: "2026-11-15", LeftOut: []string{"port 9898 (optional): metrics", "/books (optional)"}},
		Notes: []string{
			"Suggested by Lumi from LinuxServer's list (lscr.io/linuxserver/lidarr:latest). Nobody has written a Store entry for it, so check its own setup steps once it's running.",
			"The install pulls whatever lscr.io/linuxserver/lidarr:latest is when you install it, which may be newer than the version proposed.",
		},
	}
	login := "Whether it has a login of its own is unknown: from outside the server, Tinyauth may be the only thing in front of it."

	off := base
	off.Volumes = []Volume{{"appdata", "/config", false}, {"media", "/music", true}, {"data", "/downloads", true}, {"data", "/data", true}}
	off.Risks = []string{login,
		"It can read everything under /music (the library folder), but not change it.",
		"It can read everything under /downloads (the downloads and library folder), but not change it.",
		"It can read everything under /data (the downloads and library folder), but not change it.",
	}
	on := base
	on.Volumes = []Volume{{"appdata", "/config", false}, {"media", "/music", false}, {"data", "/downloads", false}, {"data", "/data", false}}
	on.Risks = []string{login,
		"It can read and change everything under /music (the library folder).",
		"It can read and change everything under /downloads (the downloads and library folder).",
		"It can read and change everything under /data (the downloads and library folder).",
	}
	on.StackNetwork = true
	on.StackNetworkFor = "as you chose in the review, to reach the stack's apps by name"

	for _, c := range []struct {
		choices Choices
		want    App
	}{{Choices{}, off}, {Choices{LibraryWrite: true, StackNetwork: true}, on}} {
		if err := CheckDraft(d); err != nil {
			t.Fatal(err)
		}
		got := d.App(9101, c.choices, ProposerLumi)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("choices %+v:\n got %+v\nwant %+v", c.choices, got, c.want)
		}
		if err := got.Check(); err != nil {
			t.Error(err)
		}
	}
}

func TestADraftsLibraryIsReadOnlyUnlessChosen(t *testing.T) {
	d := freshRSS()
	d.Category = "Downloaders"
	d.Volumes = []string{"/config", "/tv", "/downloads"}
	for _, c := range []Choices{{}, {LibraryWrite: true}} {
		a := d.App(9100, c, ProposerLumi)
		for _, v := range a.Volumes {
			want := v.Kind != "appdata" && !c.LibraryWrite
			if v.ReadOnly != want {
				t.Errorf("choices %+v: %s (%s) read-only %v, want %v", c, v.Target, v.Kind, v.ReadOnly, want)
			}
		}
		if len(a.Risks) != 3 {
			t.Errorf("choices %+v: risks %q, want the login and one per library folder", c, a.Risks)
		}
	}
	kinds := map[string]string{}
	for _, v := range d.App(9100, Choices{}, ProposerLumi).Volumes {
		kinds[v.Target] = v.Kind
	}
	if want := map[string]string{"/config": "appdata", "/tv": "media", "/downloads": "data"}; !reflect.DeepEqual(kinds, want) {
		t.Errorf("volume kinds %v, want %v", kinds, want)
	}
}

func TestADraftJoinsTheStackNetworkOnlyWhenChosen(t *testing.T) {
	if a := freshRSS().App(9100, Choices{}, ProposerLumi); a.StackNetwork || a.StackNetworkFor != "" {
		t.Errorf("stack network without the choice: %v %q", a.StackNetwork, a.StackNetworkFor)
	}
	a := freshRSS().App(9100, Choices{StackNetwork: true}, ProposerLumi)
	if !a.StackNetwork || a.StackNetworkFor == "" {
		t.Errorf("chosen stack network: %v %q", a.StackNetwork, a.StackNetworkFor)
	}
	if err := a.Check(); err != nil {
		t.Fatal(err)
	}
}

func TestADraftsGroupFollowsItsCategory(t *testing.T) {
	for cat, want := range map[string]string{
		"Media Servers": "Watch", "Media Management": "Find and add", "Downloaders": "Download",
		"RSS": "Run the server", "Games": "Run the server",
		"Storage,Downloaders": "Download", "Media Servers,Music": "Watch", "Cloud,Documents": "Run the server",
		"Storage, Downloaders": "Download",
	} {
		d := freshRSS()
		d.Category = cat
		if got := d.App(9100, Choices{}, ProposerLumi).Group; got != want {
			t.Errorf("%s: group %q, want %q", cat, got, want)
		}
	}
}

// The volume table is pinned whole: a new path a draft may mount gets a
// look here first. It never hands a draft the Docker socket, LinuxServer's
// start-up hooks or a system folder.
func TestTheVolumeTableHoldsOnlyLibraryAndSettingsFolders(t *testing.T) {
	want := map[string]string{
		"/config": "appdata",
		"/data":   "data", "/downloads": "data",
		"/tv": "media", "/movies": "media", "/music": "media", "/books": "media", "/comics": "media",
		"/audiobooks": "media", "/podcasts": "media", "/photos": "media", "/pictures": "media",
		"/data/tvshows": "media", "/data/movies": "media",
	}
	if !reflect.DeepEqual(draftVolumes, want) {
		t.Errorf("volume table %v, want %v", draftVolumes, want)
	}
	for _, p := range []string{"/var/run/docker.sock", "/run/docker.sock", "/custom-cont-init.d", "/custom-services.d", "/etc", "/run/store-secrets", "/"} {
		if _, ok := draftVolumes[p]; ok {
			t.Errorf("the table maps %s", p)
		}
	}
}

// sharedDraftsSHA256 is the fixture's sha256, and Lumi's internal/store
// test pins the same sum for its copy. Each test reads only its own repo,
// so the pin doesn't compare the copies: it makes whoever changes one
// change the sum, and the failure says to copy both from the other repo.
// Lumi's test compares the two files when AURORAPRO_CONTROL names a
// checkout of this repo.
const sharedDraftsSHA256 = "6a322404776e3ef710a19cfc7f24de9d10c48833af049adac3cebd9587f26e7f"

// LinuxServer's Nov 17 list gives 119 drafts, with the optional folders
// the engine accepts: each decodes, passes and builds an App that passes,
// with neither review choice and with both. 83 are desktops (desktop
// drafts 2.1, Lumi #78; 36 before), Firefox's and Chrome's among them.
// Lumi's builder made the file (internal/store, Store drafts 2.1): its test
// checks its copy against what the builder makes, and both tests pin the
// same sha256. A change is made there with that test's -update flag, then
// the file and the new sum are copied here.
func TestLinuxServersDraftsPass(t *testing.T) {
	b, err := os.ReadFile("testdata/linuxserver-drafts.json")
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != sharedDraftsSHA256 {
		t.Errorf("testdata/linuxserver-drafts.json's sha256 is %x, not the one Lumi's copy pins: copy the file from Lumi's internal/store/testdata, and its sum", sum)
	}
	var drafts []json.RawMessage
	if err := json.Unmarshal(b, &drafts); err != nil {
		t.Fatal(err)
	}
	if len(drafts) != 119 {
		t.Fatalf("%d drafts, want LinuxServer's 119", len(drafts))
	}
	desktops := 0
	browsers := map[string]bool{}
	for _, raw := range drafts {
		d, err := DecodeDraft(bytes.NewReader(raw))
		if err != nil {
			t.Error(err)
			continue
		}
		for _, c := range []Choices{{}, {LibraryWrite: true, StackNetwork: true}} {
			if err := d.App(DraftPortMin, c, ProposerLumi).Check(); err != nil {
				t.Errorf("%s, choices %+v: %v", d.Image, c, err)
			}
		}
		if d.Desktop {
			desktops++
		}
		if (d.Image == "firefox" || d.Image == "chrome") && d.Desktop && d.ShmMiB == 1024 && d.Port == 3000 {
			browsers[d.Image] = true
		}
	}
	if desktops != 83 || len(browsers) != 2 {
		t.Errorf("%d desktops, want 83; Firefox's and Chrome's desktop drafts (1024 MiB, port 3000): %v", desktops, browsers)
	}
}

// Taken holds every container and compose project the stack, the
// monitoring project and the stack command run. Every container_name line
// must parse, so one with a comment can't slip by.
func TestTakenHoldsTheStacksContainers(t *testing.T) {
	line := regexp.MustCompile(`(?m)^.*container_name:.*$`)
	name := regexp.MustCompile(`^\s+container_name:\s*([a-z0-9][a-z0-9_.-]*)\s*(#.*)?$`)
	projectLine := regexp.MustCompile(`(?m)^name:.*$`)
	project := regexp.MustCompile(`^name:\s*([a-z0-9][a-z0-9_-]*)\s*(#.*)?$`)
	for _, f := range []string{"../../server/docker-compose.yml", "../../server/monitoring/compose.yaml", "../../server/stack"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var found []string
		for _, l := range line.FindAllString(string(b), -1) {
			m := name.FindStringSubmatch(l)
			if m == nil {
				t.Errorf("%s: can't read %q", f, l)
				continue
			}
			found = append(found, m[1])
		}
		for _, l := range projectLine.FindAllString(string(b), -1) {
			m := project.FindStringSubmatch(l)
			if m == nil {
				t.Errorf("%s: can't read %q", f, l)
				continue
			}
			found = append(found, m[1])
		}
		if len(found) == 0 {
			t.Fatalf("%s: no names found", f)
		}
		for _, n := range found {
			if !contains(Taken, n) {
				t.Errorf("%s has %s, which Taken lacks", f, n)
			}
		}
	}
}

// The names Taken holds with no file here to hold them to: Lumi's
// containers, the stack command's own apps and the server's other services.
func TestTakenHoldsTheNamesNoFileHereLists(t *testing.T) {
	for _, n := range []string{
		"lumi", "mcp-seerr", "mcp-accounts", "mcp-github", "mcp-merge", "mcp-review", "mcp-arr",
		"mcp-ops", "mcp-sab", "mcp-store", "ollama-lumi",
		"aurora", "dockge", "vpn", "seerr", "tinyauth", "uptime-kuma", "beszel", "ntfy", "aurora-store",
	} {
		d := freshRSS()
		d.Image = n
		if err := CheckDraft(d); err == nil || !strings.Contains(err.Error(), "already runs") {
			t.Errorf("%s: got %v", n, err)
		}
	}
}

// Downloaders and Indexers, like Media Management, may mount /data.
func TestLibraryCategoriesMayMountData(t *testing.T) {
	for _, cat := range []string{"Media Management", "Downloaders", "Indexers", "Media Requesters"} {
		d := freshRSS()
		d.Category, d.Volumes = cat, []string{"/config", "/data"}
		if err := CheckDraft(d); err != nil {
			t.Errorf("%s: %v", cat, err)
		}
	}
}

// Every group a category maps to is a dashboard group.
func TestDraftGroupsAreDashboardGroups(t *testing.T) {
	for cat, g := range draftGroups {
		if !contains(Groups, g) {
			t.Errorf("%s maps to %q, not a dashboard group", cat, g)
		}
	}
}

// A new field in App or Health is a new thing a draft's App might carry:
// look at Draft.App and TestADraftsAppIsOnlyWhatTheEngineFixes, then change
// the count.
func TestAppsFieldsAreTheOnesDraftsWereCheckedAgainst(t *testing.T) {
	if n := reflect.TypeOf(App{}).NumField(); n != 26 {
		t.Errorf("App has %d fields; drafts were checked against 26", n)
	}
	if n := reflect.TypeOf(Draft{}).NumField(); n != 10 {
		t.Errorf("Draft has %d fields; Draft.App and CheckDraft were checked against 10", n)
	}
	if n := reflect.TypeOf(Health{}).NumField(); n != 3 {
		t.Errorf("Health has %d fields; drafts were checked against 3", n)
	}
	if n := reflect.TypeOf(Volume{}).NumField(); n != 3 {
		t.Errorf("Volume has %d fields; drafts were checked against 3", n)
	}
	if n := reflect.TypeOf(Proposed{}).NumField(); n != 7 {
		t.Errorf("Proposed has %d fields; drafts were checked against 7", n)
	}
}

// The proposer's words are labelled with who proposed it, as the engine
// recorded it, and the Store's own notes say the same; none of the
// proposer's words reach Notes or Risks, and a hand-made entry has none.
func TestADraftsWordsAreSetApartAndLabelled(t *testing.T) {
	d := freshRSS()
	d.LeftOut = []string{"port 9898 (optional): metrics"}
	for by, label := range map[string]string{
		ProposerLumi: "Suggested by Lumi",
		ProposerRoot: "Proposed from the command line",
		"":           "Proposed by an unrecorded proposer",
	} {
		a := d.App(9100, Choices{}, by)
		if a.Proposed == nil || a.Proposed.By != by || a.Proposed.Label != label {
			t.Errorf("%q: %+v", by, a.Proposed)
		}
		if !strings.HasPrefix(a.Notes[0], label+" from LinuxServer's list") {
			t.Errorf("%q: note %q", by, a.Notes[0])
		}
		all := strings.Join(append(append([]string{}, a.Notes...), a.Risks...), "\n")
		for _, w := range []string{d.Summary, d.Version, d.Built, d.LeftOut[0], d.Category} {
			if strings.Contains(all, w) {
				t.Errorf("%q: the proposer's %q is in the Store's notes or risks", by, w)
			}
		}
	}
	for _, a := range Apps {
		if a.Proposed != nil {
			t.Errorf("%s has proposer's words", a.ID)
		}
	}
}

// A draft's default settings add no Uptime Kuma check; a hand-made app's do.
func TestADraftGetsNoKumaCheckByDefault(t *testing.T) {
	if freshRSS().App(9100, Choices{}, ProposerLumi).Defaults().Kuma {
		t.Error("a draft's defaults add a Kuma check")
	}
	for _, a := range Apps {
		if !a.Defaults().Kuma {
			t.Errorf("%s's defaults add no Kuma check", a.ID)
		}
	}
}

func TestCheckDraftRefuses(t *testing.T) {
	cases := []struct {
		name string
		edit func(*Draft)
		want string
	}{
		{"a full image path", func(d *Draft) { d.Image = "lscr.io/linuxserver/freshrss" }, "LinuxServer's names"},
		{"a look-alike publisher", func(d *Draft) { d.Image = "lscr.io/linuxserv3r/freshrss" }, "LinuxServer's names"},
		{"another registry", func(d *Draft) { d.Image = "ghcr.io/someone/freshrss" }, "LinuxServer's names"},
		{"a tag", func(d *Draft) { d.Image = "freshrss:1.0" }, "LinuxServer's names"},
		{"a digest", func(d *Draft) { d.Image = "freshrss@sha256:abc" }, "LinuxServer's names"},
		{"a dot", func(d *Draft) { d.Image = "changedetection.io" }, "LinuxServer's names"},
		{"an underscore", func(d *Draft) { d.Image = "your_spotify" }, "LinuxServer's names"},
		{"a climb", func(d *Draft) { d.Image = ".." }, "LinuxServer's names"},
		{"a double dash", func(d *Draft) { d.Image = "fresh--rss" }, "LinuxServer's names"},
		{"a leading digit", func(d *Draft) { d.Image = "2fa" }, "LinuxServer's names"},
		{"capitals", func(d *Draft) { d.Image = "FreshRSS" }, "LinuxServer's names"},
		// Hex alone: Docker reads a name it doesn't find as the start of a
		// container's or image's id (Ronnie, Dec 8).
		{"hex alone", func(d *Draft) { d.Image = "cafe" }, "start of a container's id"},
		{"hex alone, longer", func(d *Draft) { d.Image = "decade0" }, "start of a container's id"},
		{"hex alone, short", func(d *Draft) { d.Image = "ab" }, "start of a container's id"}, // a container's id has no shortest prefix
		{"no image", func(d *Draft) { d.Image = "" }, "LinuxServer's names"},
		{"a summary with $", func(d *Draft) { d.Summary = "costs $0" }, "at most 200 characters"},
		{"a summary with a no-break space", func(d *Draft) { d.Summary = "an RSS\u00a0reader" }, "at most 200 characters"},
		{"a summary with an ideographic space", func(d *Draft) { d.Summary = "an RSS\u3000reader" }, "at most 200 characters"},
		{"a summary with a variation selector", func(d *Draft) { d.Summary = "an RSS reader\ufe0f" }, "at most 200 characters"},
		{"a summary with a supplementary variation selector", func(d *Draft) { d.Summary = "an RSS reader\U000e0100" }, "at most 200 characters"},
		{"a summary with a Hangul filler", func(d *Draft) { d.Summary = "an RSS\u3164reader" }, "at most 200 characters"},
		{"a summary with a combining grapheme joiner", func(d *Draft) { d.Summary = "an RSS\u034freader" }, "at most 200 characters"},
		{"a summary with a braille blank", func(d *Draft) { d.Summary = "an RSS\u2800reader" }, "at most 200 characters"},
		{"a summary with an enclosing mark", func(d *Draft) { d.Summary = "an RSS reader\u20dd" }, "at most 200 characters"},
		{"a summary with three marks in a row", func(d *Draft) { d.Summary = "an RSS re\u0301\u0301\u0301ader" }, "at most 200 characters"},
		{"a summary of punctuation only", func(d *Draft) { d.Summary = "... !" }, "at most 200 characters"},
		{"a summary with a control character", func(d *Draft) { d.Summary = "a\x1b[31m" }, "summary must be"},
		{"a summary naming Homepage's settings", func(d *Draft) { d.Summary = "An RSS reader {{HOMEPAGE_VAR_SONARR_KEY}}{{HOMEPAGE_VAR_EMBY_KEY}}" }, "summary must be"},
		{"a summary naming Homepage's files", func(d *Draft) { d.Summary = "{{HOMEPAGE_FILE_KEY}}" }, "summary must be"},
		{"a summary with one brace", func(d *Draft) { d.Summary = "a } b" }, "summary must be"},
		{"a summary with DEL", func(d *Draft) { d.Summary = "a\x7fb" }, "summary must be"},
		{"a summary with a C1 control", func(d *Draft) { d.Summary = "a\u009b31m" }, "summary must be"},
		{"a summary with NEL", func(d *Draft) { d.Summary = "a\u0085b" }, "summary must be"},
		{"a summary with a line separator", func(d *Draft) { d.Summary = "a\u2028b" }, "summary must be"},
		{"a summary with a paragraph separator", func(d *Draft) { d.Summary = "a\u2029b" }, "summary must be"},
		{"a summary with a bidi override", func(d *Draft) { d.Summary = "a\u202eb" }, "summary must be"},
		{"a summary of a zero-width space", func(d *Draft) { d.Summary = "\u200b" }, "summary must be"},
		{"a summary with a noncharacter", func(d *Draft) { d.Summary = "a\uffffb" }, "summary must be"},
		{"a summary with a private-use character", func(d *Draft) { d.Summary = "a\ue000b" }, "summary must be"},
		{"a summary of bad UTF-8", func(d *Draft) { d.Summary = "a\xffb" }, "summary must be"},
		{"no summary", func(d *Draft) { d.Summary = " " }, "summary must be"},
		{"a long summary", func(d *Draft) { d.Summary = strings.Repeat("a", 201) }, "summary must be"},
		{"a category with a quote", func(d *Draft) { d.Category = `RSS"` }, "category"},
		{"a version with a space", func(d *Draft) { d.Version = "1 2" }, "version"},
		{"a build time", func(d *Draft) { d.Built = "2026-11-15 19:19:43" }, "built"},
		{"a date that isn't one", func(d *Draft) { d.Built = "2026-19-39" }, "built"},
		{"a date last century", func(d *Draft) { d.Built = "1999-12-31" }, "built"},
		{"the Docker socket", func(d *Draft) { d.Volumes = []string{"/config", "/var/run/docker.sock"} }, `"/var/run/docker.sock" isn't one`},
		{"a system folder", func(d *Draft) { d.Volumes = []string{"/config", "/etc"} }, `"/etc" isn't one`},
		{"a path climbing out", func(d *Draft) { d.Volumes = []string{"/config", "/tv/../etc"} }, `isn't one`},
		{"a read-only marker", func(d *Draft) { d.Volumes = []string{"/config", "/tv:ro"} }, `isn't one`},
		{"a secrets folder", func(d *Draft) { d.Volumes = []string{"/config", "/run/store-secrets"} }, `isn't one`},
		{"a volume twice", func(d *Draft) { d.Volumes = []string{"/config", "/tv", "/tv"} }, `volume "/tv" twice`},
		{"a volume inside another", func(d *Draft) {
			d.Category = "Downloaders"
			d.Volumes = []string{"/config", "/data", "/data/movies"}
		}, `"/data/movies" is inside "/data"`},
		{"too many volumes", func(d *Draft) {
			d.Volumes = append([]string{"/config"}, strings.Split(strings.Repeat("/tv,", len(draftVolumes)), ",")[:len(draftVolumes)]...)
		}, " volumes; "},
		{"no settings folder", func(d *Draft) { d.Volumes = []string{"/tv"} }, "mounts /config"},
		{"too many left-out items", func(d *Draft) { d.LeftOut = strings.Split(strings.Repeat("port 1 (optional),", 21), ",")[:21] }, "at most 20 left-out"},
		{"a long left-out item", func(d *Draft) { d.LeftOut = []string{strings.Repeat("a", 121)} }, "each left-out item"},
		{"a left-out item on two lines", func(d *Draft) { d.LeftOut = []string{"a\nb"} }, "each left-out item"},
		{"a left-out item with a quote", func(d *Draft) { d.LeftOut = []string{`a"b`} }, "each left-out item"},
		{"a left-out item with a backslash", func(d *Draft) { d.LeftOut = []string{`a\b`} }, "each left-out item"},
		{"a left-out item with a backtick", func(d *Draft) { d.LeftOut = []string{"a`b"} }, "each left-out item"},
		{"a left-out item with braces", func(d *Draft) { d.LeftOut = []string{"{{HOMEPAGE_VAR_SONARR_KEY}}"} }, "each left-out item"},
		{"a left-out item with an opening brace", func(d *Draft) { d.LeftOut = []string{"a {{ b"} }, "each left-out item"},
		{"a left-out item with $", func(d *Draft) { d.LeftOut = []string{"costs $0"} }, "each left-out item"},
		{"a built-in app's name", func(d *Draft) { d.Image = "bazarr" }, "in the Store already"},
		{"a stack app's name", func(d *Draft) { d.Image = "sonarr" }, "already runs"},
		{"a stack command's app", func(d *Draft) { d.Image = "dockge" }, "already runs"},
		{"the stack's compose project", func(d *Draft) { d.Image = "mediastack" }, "already runs"},
		{"monitoring's compose project", func(d *Draft) { d.Image = "monitoring" }, "already runs"},
		{"the library as an app's own /data", func(d *Draft) { d.Volumes = []string{"/config", "/data"} }, "own storage"},
		{"the library as /data beside a non-library category", func(d *Draft) { d.Category = "Cloud,Documents"; d.Volumes = []string{"/config", "/data"} }, "own storage"},
		{"an empty category in a list", func(d *Draft) { d.Category = "RSS,,Books" }, "category"},
		{"a blank category in a list", func(d *Draft) { d.Category = "RSS, ,Books" }, "category"},
		{"a blank category", func(d *Draft) { d.Category = " " }, "category"},
		{"a long category", func(d *Draft) { d.Category = strings.Repeat("a", 81) }, "category"},
		{"a reserved address", func(d *Draft) { d.Image = "mail" }, "default subdomain"},
		{"an ID too long for an address", func(d *Draft) { d.Image = "z" + strings.Repeat("a", 31) }, "id must be"},
		{"no port", func(d *Draft) { d.Port = 0 }, "port out of range"},
		{"a port past the end", func(d *Draft) { d.Port = 70000 }, "port out of range"},
		{"shared memory without a desktop", func(d *Draft) { d.ShmMiB = 1024 }, "desktop apps only"},
		{"a desktop on another port", func(d *Draft) { d.Desktop = true }, "a desktop's port"},
	}
	for _, c := range cases {
		d := freshRSS()
		c.edit(&d)
		err := CheckDraft(d)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error with %q", c.name, err, c.want)
		}
	}
	for _, c := range []struct {
		name string
		edit func(*Draft)
		want string
	}{
		{"a desktop on its HTTPS port", func(d *Draft) { d.Port = 3001 }, "a desktop's port"},
		{"BOINC's HTTPS port", func(d *Draft) { d.Port = 8181 }, "a desktop's port"},
		{"a desktop on a web port", func(d *Draft) { d.Port = 80 }, "a desktop's port"},
		{"shared memory under Docker's default", func(d *Draft) { d.ShmMiB = MinShmMiB - 1 }, "64 to 2048 MiB"},
		{"shared memory over 2 GB", func(d *Draft) { d.ShmMiB = MaxShmMiB + 1 }, "64 to 2048 MiB"},
		{"negative shared memory", func(d *Draft) { d.ShmMiB = -1 }, "64 to 2048 MiB"},
		{"shared memory on a desktop no longer one", func(d *Draft) { d.Desktop = false }, "desktop apps only"},
	} {
		d := firefox()
		c.edit(&d)
		err := CheckDraft(d)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error with %q", c.name, err, c.want)
		}
	}
}

// A catalog app may carry shared memory under the same bounds as a draft.
func TestCheckRefusesSharedMemoryOutOfBounds(t *testing.T) {
	a, _ := Get("bazarr")
	for _, n := range []int{MinShmMiB, 1024, MaxShmMiB} {
		a.ShmMiB = n
		if err := a.Check(); err != nil {
			t.Errorf("%d MiB: %v", n, err)
		}
	}
	for _, n := range []int{-1, 1, MinShmMiB - 1, MaxShmMiB + 1, 1 << 30} {
		a.ShmMiB = n
		if err := a.Check(); err == nil || !strings.Contains(err.Error(), "64 to 2048 MiB") {
			t.Errorf("%d MiB: %v", n, err)
		}
	}
	for _, a := range Apps {
		if a.Desktop || a.ShmMiB != 0 {
			t.Errorf("%s: a catalog app is a desktop or has shared memory", a.ID)
		}
	}
}

// A draft carries no settings: DOCKER_MODS (which has LinuxServer's start-up
// fetch and run code from another image), FILE__ and S6_ variables, a
// secret, a health path or anything else a Draft lacks is refused whole, as
// is anything after the draft or a draft past the size limit.
func TestDecodeDraft(t *testing.T) {
	good := `{"image":"freshrss","summary":"An RSS reader.","category":"RSS","version":"1.30.4-ls331","built":"2026-11-15","port":80,"volumes":["/config"]}`
	if d, err := DecodeDraft(strings.NewReader(good)); err != nil || d.Image != "freshrss" || d.Desktop || d.ShmMiB != 0 {
		t.Fatalf("good draft: %+v, %v", d, err)
	}
	desktop := `{"image":"firefox","summary":"A web browser.","category":"Web Browser","version":"1460.0.0-ls12","built":"2026-11-15","port":3000,"volumes":["/config"],"desktop":true,"shm_mib":1024}`
	if d, err := DecodeDraft(strings.NewReader(desktop)); err != nil || !d.Desktop || d.ShmMiB != 1024 {
		t.Fatalf("desktop draft: %+v, %v", d, err)
	}
	for name, body := range map[string]string{
		"shared memory as text":  strings.Replace(desktop, `1024}`, `"1g"}`, 1),
		"shared memory in bytes": strings.Replace(desktop, `"shm_mib":1024`, `"shm_size":"1gb"`, 1),
		"a desktop as text":      strings.Replace(desktop, `"desktop":true`, `"desktop":"yes"`, 1),
		"shared memory too big":  strings.Replace(desktop, `1024}`, `4096}`, 1),
		"DOCKER_MODS":            strings.TrimSuffix(good, "}") + `,"env":[{"name":"DOCKER_MODS","value":"linuxserver/mods:universal-package-install"}]}`,
		"a FILE__ variable":      strings.TrimSuffix(good, "}") + `,"env":[{"name":"FILE__PASSWORD","value":"/run/secrets/x"}]}`,
		"an S6_ variable":        strings.TrimSuffix(good, "}") + `,"env":[{"name":"S6_BEHAVIOUR_IF_STAGE2_FAILS","value":"0"}]}`,
		"a setting by name":      strings.TrimSuffix(good, "}") + `,"DOCKER_MODS":"x"}`,
		"a health path":          strings.TrimSuffix(good, "}") + `,"health":{"path":"/x","public":true}}`,
		"a host port":            strings.TrimSuffix(good, "}") + `,"host_port":8080}`,
		"a name":                 strings.TrimSuffix(good, "}") + `,"name":"FreshRSS"}`,
		"a full image":           strings.Replace(good, `"freshrss"`, `"ghcr.io/x/freshrss:latest"`, 1),
		"two drafts":             good + good,
		"a draft and garbage":    good + ` x`,
		"not an object":          `["freshrss"]`,
		"too big":                strings.TrimSuffix(good, "}") + strings.Repeat(" ", MaxDraftBytes) + "}",
	} {
		if d, err := DecodeDraft(strings.NewReader(body)); err == nil || !reflect.DeepEqual(d, Draft{}) {
			t.Errorf("%s: got %+v, %v; want an error and no draft", name, d, err)
		}
	}
}

// The size limit is what refuses a big draft: the same draft padded to
// just under the limit decodes.
func TestDecodeDraftsSizeLimitIsTheOneThatRefuses(t *testing.T) {
	good := `{"image":"freshrss","summary":"An RSS reader.","category":"RSS","version":"1.30.4-ls331","built":"2026-11-15","port":80,"volumes":["/config"]}`
	pad := MaxDraftBytes - len(good)
	if _, err := DecodeDraft(strings.NewReader(strings.TrimSuffix(good, "}") + strings.Repeat(" ", pad) + "}")); err != nil {
		t.Fatalf("a draft of exactly the limit: %v", err)
	}
	if _, err := DecodeDraft(strings.NewReader(strings.TrimSuffix(good, "}") + strings.Repeat(" ", pad+1) + "}")); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Fatalf("a draft one byte over: %v", err)
	}
}

// DecodeDraft reads no more than one byte past the limit, however much a
// proposer sends.
func TestDecodeDraftReadsNoMoreThanTheLimit(t *testing.T) {
	r := &endless{}
	if _, err := DecodeDraft(r); err == nil {
		t.Fatal("an endless draft decoded")
	}
	if r.n > MaxDraftBytes+1 {
		t.Fatalf("read %d bytes; the limit is %d", r.n, MaxDraftBytes)
	}
}

// endless is a reader of spaces with no end, counting what it hands out.
type endless struct{ n int }

func (e *endless) Read(p []byte) (int, error) {
	if e.n > 4*MaxDraftBytes {
		return 0, io.ErrUnexpectedEOF // stop a reader with no limit, failing the count above
	}
	for i := range p {
		p[i] = ' '
	}
	e.n += len(p)
	return len(p), nil
}

// However a draft is built, its error stays far smaller than the draft:
// at most one line per volume the table knows, not one per entry or pair.
func TestADraftsErrorStaysSmall(t *testing.T) {
	// The worst a 64 KiB draft can do: an image of invalid UTF-8 (each byte
	// a three-byte U+FFFD once quoted), the most volumes the count allows,
	// each long, repeated and climbing.
	long := "/" + strings.Repeat("\xff", 4000)
	d := freshRSS()
	d.Image = strings.Repeat("\xff", 8000)
	for i := 0; i < len(draftVolumes)-1; i++ {
		d.Volumes = append(d.Volumes, long+strings.Repeat("/b", i%2))
	}
	err := CheckDraft(d)
	if err == nil {
		t.Fatal("a bad draft passed")
	}
	if len(err.Error()) > 8<<10 {
		t.Errorf("error of %d bytes", len(err.Error()))
	}
	d = freshRSS()
	d.Volumes = append([]string{"/config"}, strings.Split(strings.Repeat(long+",", 15), ",")[:15]...)
	err = CheckDraft(d)
	if err == nil {
		t.Fatal("too many volumes passed")
	}
	if len(err.Error()) > 1<<10 {
		t.Errorf("error of %d bytes for too many volumes", len(err.Error()))
	}
}

// JSON's own errors (an unknown field's name, a number too big for its
// field) are cut too: what was sent never comes back whole.
func TestADecodingErrorStaysSmall(t *testing.T) {
	for name, body := range map[string]string{
		"an unknown field": `{"` + strings.Repeat("x", 60000) + `":1}`,
		"a long number":    `{"port":` + strings.Repeat("9", 60000) + `}`,
		"bad JSON":         `{"image":"freshrss",` + strings.Repeat(" ", 60000) + `x}`,
	} {
		_, err := DecodeDraft(strings.NewReader(body))
		if err == nil {
			t.Fatalf("%s passed", name)
		}
		if len(err.Error()) > 1<<10 {
			t.Errorf("%s: error of %d bytes", name, len(err.Error()))
		}
	}
}

// An image name that isn't one is quoted in the error, so it can't add a
// line or a terminal escape to a log.
func TestCheckDraftQuotesABadName(t *testing.T) {
	d := freshRSS()
	d.Image = "x\n2026-11-30 engine: install of sonarr done\x1b[2K"
	err := CheckDraft(d)
	if err == nil || strings.ContainsAny(err.Error(), "\n\x1b") {
		t.Fatalf("got %q", err)
	}
}

// No catalog entry, hand-made or a draft's, may put {{ in a text Homepage
// reads from a label.
func TestCheckRefusesHomepageVariablesInLabels(t *testing.T) {
	for _, edit := range []func(*App){
		func(a *App) { a.Summary = "Subtitles {{HOMEPAGE_VAR_SONARR_KEY}}" },
		func(a *App) { a.Name = "Bazarr {{HOMEPAGE_FILE_X}}" },
	} {
		a := bazarr
		edit(&a)
		if err := a.Check(); err == nil || !strings.Contains(err.Error(), "{{") {
			t.Errorf("%q / %q: got %v", a.Name, a.Summary, err)
		}
	}
}

func TestCheckRefusesAFrontPageCheckOfAPathOrInPublic(t *testing.T) {
	for _, h := range []Health{{Path: "/api", FrontPage: true}, {Path: "/", Public: true, FrontPage: true}} {
		a := freshRSS().App(9100, Choices{}, ProposerLumi)
		a.Health = h
		if err := a.Check(); err == nil || !strings.Contains(err.Error(), "front-page check") {
			t.Errorf("health %+v: got %v", h, err)
		}
	}
}

func TestNoBuiltInAppTakesTheDraftPorts(t *testing.T) {
	for _, a := range Apps {
		if a.HostPort >= DraftPortMin && a.HostPort <= DraftPortMax {
			t.Errorf("%s uses port %d, which drafts take", a.ID, a.HostPort)
		}
	}
}

// A name with a letter past f, or a dash, is never read as an id: a draft
// may have it.
func TestADraftNamedLikeHexButNotPasses(t *testing.T) {
	for _, name := range []string{"cafes", "dead-beef", "facet", "bee2go"} {
		d := freshRSS()
		d.Image = name
		if err := CheckDraft(d); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// No catalog app's ID is hex alone (Ronnie, Dec 8): Docker could read it as
// the start of another container's id, and the install undo removes the
// app's container by name.
func TestNoCatalogIDIsHexAlone(t *testing.T) {
	for _, a := range Apps {
		if HexAlone(a.ID) {
			t.Errorf("%s is hex alone", a.ID)
		}
	}
	for _, id := range []string{"cafe", "abc123", "decade"} {
		if !HexAlone(id) {
			t.Errorf("%s isn't read as hex alone", id)
		}
	}
	for _, id := range []string{"cafes", "dead-beef", "bazarr", ""} {
		if HexAlone(id) {
			t.Errorf("%s is read as hex alone", id)
		}
	}
	// The rule is for names newly chosen: an App ID read back (an installed
	// app's record, the update list) is still valid, so an app installed
	// under such a name can still be found and undone.
	if !ValidID("cafe") {
		t.Error("ValidID refuses a hex name, so an installed one couldn't be read back")
	}
}
