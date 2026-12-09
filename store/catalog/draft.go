package catalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Draft is an app Lumi proposes: the little a proposer may say about one of
// LinuxServer's images, all of it read from LinuxServer's own list. The
// engine's code makes the App from it (Draft.App); a draft can't name an
// image outside lscr.io/linuxserver, a setting, a secret, a host path, a
// network, a health path or anything else a hand-made entry carries. Whether
// an image suits a draft at all (one web port, no special container rights,
// no settings it needs) is the proposer's reading of LinuxServer's list;
// what keeps the server safe is only what the engine builds from a draft.
type Draft struct {
	Image    string   `json:"image"`    // LinuxServer's name for it: freshrss, for lscr.io/linuxserver/freshrss:latest; also its ID and name
	Summary  string   `json:"summary"`  // one sentence, from LinuxServer's description
	Category string   `json:"category"` // LinuxServer's categories, comma-separated; the first the group table knows picks the default group
	Version  string   `json:"version"`  // LinuxServer's version when it was proposed
	Built    string   `json:"built"`    // that version's build date, YYYY-MM-DD
	Port     int      `json:"port"`     // its web port inside the container
	Volumes  []string `json:"volumes"`  // the container paths it mounts: LinuxServer's required ones, plus its optional ones the engine accepts
	LeftOut  []string `json:"left_out"` // what LinuxServer lists as optional that the draft leaves out, for the review
	// Desktop says it's one of LinuxServer's desktop apps (Selkies): a whole
	// desktop shown in a web page, on the HTTP port of LinuxServer's pair
	// (3000, or BOINC's 8080), which Caddy's HTTPS fronts. The proposer's
	// word, as every field here is: it decides the port rule, whether
	// ShmMiB may be set (bounded at 2 GB either way) and the review's
	// wording, and nothing the server's safety rests on.
	Desktop bool `json:"desktop,omitempty"`
	// ShmMiB is the container's shared memory in MiB (0: Docker's default),
	// for a desktop only: a browser needs more than Docker's 64 MiB.
	ShmMiB int `json:"shm_mib,omitempty"`
}

// desktopPairs are LinuxServer's desktop port pairs, each HTTP port (the one
// a desktop draft may have) to the HTTPS one beside it: 3000 and 3001, and
// BOINC's 8080 and 8181. The HTTPS port, with its own self-signed
// certificate, is never published: Caddy gives every Store app HTTPS.
var desktopPairs = map[int]int{3000: 3001, 8080: 8181}

// DesktopHTTPSPort is the HTTPS port LinuxServer lists beside a desktop's
// HTTP port, and whether port is one a desktop draft may have.
func DesktopHTTPSPort(port int) (int, bool) {
	https, ok := desktopPairs[port]
	return https, ok
}

// Who proposed a draft, as the engine records it in the draft's file.
const (
	ProposerLumi = "lumi" // Lumi, through its socket (Store drafts 1.5)
	ProposerRoot = "root" // root, on the command line
)

// ProposerLabel is what the review calls a draft's proposer's words.
func ProposerLabel(by string) string {
	switch by {
	case ProposerLumi:
		return "Suggested by Lumi"
	case ProposerRoot:
		return "Proposed from the command line"
	}
	return "Proposed by an unrecorded proposer"
}

// ValidDraftVersion says whether v is a version as a draft may give one
// (and an image's version label is recorded): 1 to 64 letters, digits and
// ._+~-.
func ValidDraftVersion(v string) bool { return draftVersionRE.MatchString(v) }

// ValidID says whether id is an App ID as the catalog takes one: lowercase
// letters, digits and dashes, 2 to 31, starting with a letter. Nothing that
// fails it is ever made into a path.
func ValidID(id string) bool { return idRE.MatchString(id) }

// HexAlone says whether id is made only of lowercase hex digits: for a name
// it doesn't find, Docker falls back to a container or image whose id
// starts so, so no new draft (and no catalog app) is named that way
// (Ronnie, Dec 8). An installed app's record is read as it is.
func HexAlone(id string) bool { return hexAloneRE.MatchString(id) }

var hexAloneRE = regexp.MustCompile(`^[0-9a-f]+$`)

// Choices are what Ronnie may turn on for a draft in its review; both start
// off.
type Choices struct {
	LibraryWrite bool `json:"library_write"` // library and download folders read-write, not read-only
	StackNetwork bool `json:"stack_network"` // join the stack's network, to reach the arrs by name
}

// DraftImagePrefix is where every draft's image comes from: LinuxServer's
// own registry path. A draft names only what follows it.
const DraftImagePrefix = "lscr.io/linuxserver/"

// DraftImage is the image a draft runs: its tag moves with LinuxServer's
// builds, as the stack's own LinuxServer apps' do.
func DraftImage(name string) string { return DraftImagePrefix + name + ":latest" }

// Draft limits.
const (
	maxDraftSummary  = 200
	maxDraftCategory = 80
	maxDraftLeftOut  = 20
	maxLeftOutItem   = 120
)

var (
	// A LinuxServer name that works as an app ID: changedetection.io,
	// doplarr_rs and your_spotify don't, and get no draft.
	draftImageRE    = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	draftCategoryRE = regexp.MustCompile(`^ *[A-Za-z0-9][A-Za-z0-9 ]*(, *[A-Za-z0-9][A-Za-z0-9 ]*)*$`)
	draftVersionRE  = regexp.MustCompile(`^[A-Za-z0-9._+~-]{1,64}$`)
	draftBuiltRE    = regexp.MustCompile(`^20[0-9]{2}-`) // a year this century; time.Parse checks the date
)

// draftVolumes maps the container paths a draft may mount to the volume
// kind that backs them: /config is the app's own folder; the rest are the
// library (the "media" kind, DATA_ROOT/media) and, for the apps that fetch
// and sort it, downloads and library together (the "data" kind, DATA_ROOT,
// as the stack's arrs see it). All but /config are read-only unless Ronnie
// turns writes on. No other path, whatever an image's settings ask for.
var draftVolumes = map[string]string{
	"/config":       "appdata",
	"/data":         "data",
	"/downloads":    "data",
	"/tv":           "media",
	"/movies":       "media",
	"/music":        "media",
	"/books":        "media",
	"/comics":       "media",
	"/audiobooks":   "media",
	"/podcasts":     "media",
	"/photos":       "media",
	"/pictures":     "media",
	"/data/tvshows": "media",
	"/data/movies":  "media",
}

// libraryCategories are the LinuxServer categories whose /data is the
// downloads and library, as the stack's arrs see it. Elsewhere /data is an
// app's own storage (Nextcloud's, Wiki.js's), which a draft can't give it
// yet. This is a fit rule, kept here because the engine can apply it: the
// category is the proposer's word, so it keeps an honest proposer's draft
// from being a broken app, not a hostile one from the library. What keeps
// the library safe is that it's read-only until Ronnie turns writes on.
// /downloads is allowed wherever it's asked for: it mounts DATA_ROOT, the
// downloads and the library together, as its risk line says.
var libraryCategories = map[string]bool{
	"Media Management": true,
	"Downloaders":      true,
	"Indexers":         true,
	"Media Requesters": true,
}

// Taken are names a draft's ID, or a catalog app's, may not have (a catalog
// app's would also share a stack entry's place on the update list): the
// stack's, the monitoring project's and Lumi's containers, the apps the
// stack command installs itself, and the server's other services. Each has
// its container, its settings folder (APPDATA/<name>) or its stack command
// already; a draft or an app with the name would collide with them. The
// engine's review (step 1.3) also refuses a draft whose settings folder it
// didn't make, which covers the server's services no list here knows.
var Taken = []string{
	// server/docker-compose.yml (a test holds this to it)
	"sabnzbd", "prowlarr", "sonarr", "sonarr4k", "radarr", "radarr4k", "emby", "plex",
	"homepage", "socket-proxy", "dozzle-socket-proxy", "wg-easy", "caddy",
	// server/monitoring/compose.yaml (a test holds this to it)
	"mon-socket-proxy", "autokuma", "beszel-agent", "diun",
	// Lumi's deploy/compose.yaml, and the tool server Store drafts add
	"lumi", "mcp-seerr", "mcp-accounts", "mcp-github", "mcp-merge", "mcp-review", "mcp-arr",
	"mcp-ops", "mcp-sab", "mcp-store", "ollama-lumi",
	// stack install's own apps, and the server's other services
	"aurora", "dockge", "vpn", "seerr", "tinyauth", "uptime-kuma", "beszel", "ntfy", "aurora-store",
	// the stack's and the monitoring project's compose project names: a
	// draft's compose file names its project after its ID
	"mediastack", "monitoring",
}

// draftGroups picks a draft's default dashboard group from LinuxServer's
// category; anything else goes to "Run the server". Ronnie can choose
// another at install, as for any app.
var draftGroups = map[string]string{
	"Media Servers":    "Watch",
	"Music":            "Watch",
	"Books":            "Watch",
	"Audiobooks":       "Watch",
	"Photos":           "Watch",
	"Media Management": "Find and add",
	"Indexers":         "Find and add",
	"Media Requesters": "Find and add",
	"Downloaders":      "Download",
	"File Sharing":     "Download",
}

// App builds the catalog entry a draft installs as, at hostPort (the
// engine's choice), with Ronnie's choices, proposed by by (ProposerLumi or
// ProposerRoot, as the engine recorded it). Everything not taken from the
// draft is fixed here: LinuxServer's image path and tag, the Store's own
// PUID, PGID, TZ and UMASK and no other setting, the read-only library, no
// stack network unless chosen, a health check of the app's front page, and
// no login assumed. Its ID and name are LinuxServer's name for the image
// (LinuxServer has no display name). The proposer's own words (summary,
// categories, version, build date, what was left out) are in Proposed, and
// none of them in Notes or Risks, which are the Store's; the summary is also
// the tile's text. It assumes a draft CheckDraft passed: the engine never
// builds one it hasn't checked.
func (d Draft) App(hostPort int, c Choices, by string) App {
	a := App{
		ID:          d.Image,
		Name:        d.Image,
		Summary:     d.Summary,
		Icon:        "mdi-package-variant",
		Image:       DraftImage(d.Image),
		Port:        d.Port,
		HostPort:    hostPort,
		Group:       "Run the server",
		LinuxServer: true,
		Health:      Health{Path: "/", FrontPage: true},
		Login:       "none",
		Proposed: &Proposed{By: by, Label: ProposerLabel(by), Summary: d.Summary, Category: d.Category,
			Version: d.Version, Built: d.Built, LeftOut: append([]string(nil), d.LeftOut...)},
		Desktop: d.Desktop,
		ShmMiB:  d.ShmMiB,
		Notes: []string{
			ProposerLabel(by) + " from LinuxServer's list (" + DraftImage(d.Image) + "). Nobody has written a Store entry for it, so check its own setup steps once it's running.",
			"The install pulls whatever " + DraftImage(d.Image) + " is when you install it, which may be newer than the version proposed.",
		},
		Risks: []string{
			"Whether it has a login of its own is unknown: from outside the server, Tinyauth may be the only thing in front of it.",
		},
	}
	if d.Desktop {
		// What a LinuxServer desktop app is, in place of the unknown login.
		a.Risks = DesktopRisks()
	}
	for _, cat := range categories(d.Category) {
		if g, ok := draftGroups[cat]; ok {
			a.Group = g
			break
		}
	}
	for _, p := range d.Volumes {
		kind := draftVolumes[p]
		v := Volume{Kind: kind, Target: p}
		if kind == "data" || kind == "media" {
			v.ReadOnly = !c.LibraryWrite
			if v.ReadOnly {
				a.Risks = append(a.Risks, fmt.Sprintf("It can read everything under %s (the %s folder), but not change it.", p, kindWords(kind)))
			} else {
				a.Risks = append(a.Risks, fmt.Sprintf("It can read and change everything under %s (the %s folder).", p, kindWords(kind)))
			}
		}
		a.Volumes = append(a.Volumes, v)
	}
	if c.StackNetwork {
		a.StackNetwork = true
		a.StackNetworkFor = "as you chose in the review, to reach the stack's apps by name"
	}
	return a
}

// DesktopRisks are a desktop draft's risks, in place of a draft's unknown
// login (desktop drafts, step 1.2). LinuxServer's desktop apps (Selkies) have
// no login of their own, and keep its defaults (Ronnie, Dec 5): a terminal
// with passwordless sudo, file transfers, the clipboard and sharing links,
// and a home folder (/config) where a browser keeps its logins. Each call
// gives a list of its own.
func DesktopRisks() []string {
	return []string{
		"It runs a whole desktop on the server with no login of its own. Whoever gets past Tinyauth gets a root terminal in its container (passwordless sudo), file upload and download, the clipboard and sharing links. So does anything on the server itself, at 127.0.0.1 on its port, with no login at all.",
		"A page or file opened in it is one passwordless sudo away from root in its container.",
		"Its /config is the desktop's home: a browser keeps its saved logins and cookies there, and whoever gets past Tinyauth uses them.",
		"From it, the server's home network is reachable: other devices, the router's page, and the stack's ports on the server's own address.",
		"As root in it, whatever runs there can leave files owned by root in its settings folder on the server's own disk, and in any library folder it may write (writes turned on), programs that run as root among them. Anyone with a login on the server who can reach that folder could use them to become root on the server, and they stay after an undo (the Store never deletes app data).",
	}
}

// DesktopStackNetwork is what the stack's network means for a desktop draft,
// after the sentence that says it joins it: the engine's review and an
// installed draft's panel both say it.
const DesktopStackNetwork = "Every app there (the arrs, Seerr, Lumi and its tools, other Store apps) can open its desktop directly, without Tinyauth: it has no login of its own, so they get a root terminal in it. As root there, with Docker's default network rights, it could also watch or imitate traffic between the stack's apps. It can reach their ports too, Homepage's (no login) among them."

// categories splits LinuxServer's comma-separated categories.
func categories(s string) []string {
	var out []string
	for _, c := range strings.Split(s, ",") {
		if c = strings.TrimSpace(c); c != "" {
			out = append(out, c)
		}
	}
	return out
}

func isLibraryApp(category string) bool {
	for _, c := range categories(category) {
		if libraryCategories[c] {
			return true
		}
	}
	return false
}

func kindWords(kind string) string {
	if kind == "media" {
		return "library"
	}
	return "downloads and library"
}

// CheckDraft reports what is wrong with a draft: the draft rules, then the
// usual catalog check of the App it builds (at an example host port with
// every choice on, the widest it can be). A draft may not take a built-in
// app's ID: the hand-made entry wins.
func CheckDraft(d Draft) error {
	var bad []string
	switch {
	case !draftImageRE.MatchString(d.Image):
		bad = append(bad, "image must be one of LinuxServer's names that works as an app ID (lowercase letters, digits and single dashes, starting with a letter), with no registry or tag")
	case HexAlone(d.Image):
		bad = append(bad, "image's name is hex letters and digits alone, which Docker can read as the start of a container's id, so it can't be an app's name")
	}
	if !oneLine(d.Summary, maxDraftSummary) {
		bad = append(bad, fmt.Sprintf("summary must be set, on one line, at most %d characters, with no quotes, backslashes or $", maxDraftSummary))
	}
	if !draftCategoryRE.MatchString(d.Category) || len(d.Category) > maxDraftCategory {
		bad = append(bad, fmt.Sprintf("category must be plain names, comma-separated, at most %d characters", maxDraftCategory))
	}
	if !draftVersionRE.MatchString(d.Version) {
		bad = append(bad, "version must be a plain version")
	}
	if _, err := time.Parse("2006-01-02", d.Built); err != nil || !draftBuiltRE.MatchString(d.Built) {
		bad = append(bad, "built must be a date, YYYY-MM-DD")
	}
	if len(d.Volumes) > len(draftVolumes) {
		bad = append(bad, fmt.Sprintf("at most %d volumes", len(draftVolumes)))
		d.Volumes = nil // and no line per entry, which would make the error as big as the draft
	}
	seen := map[string]bool{}
	config := false
	for _, p := range d.Volumes {
		if _, ok := draftVolumes[p]; !ok {
			bad = append(bad, fmt.Sprintf("volume %s isn't one a draft may mount", clip(p)))
		} else if p == "/data" && !isLibraryApp(d.Category) {
			bad = append(bad, fmt.Sprintf("volume %s is the app's own storage outside the library apps, which a draft can't give it", clip(p)))
		}
		if seen[p] {
			bad = append(bad, fmt.Sprintf("volume %s twice", clip(p)))
		}
		seen[p] = true
		config = config || p == "/config"
	}
	for _, p := range d.Volumes {
		for _, q := range d.Volumes {
			_, pok := draftVolumes[p]
			_, qok := draftVolumes[q]
			if pok && qok && p != q && strings.HasPrefix(p, q+"/") { // table paths only: the error stays small
				bad = append(bad, fmt.Sprintf("volume %s is inside %s", clip(p), clip(q)))
			}
		}
	}
	if !config {
		bad = append(bad, "a draft mounts /config, LinuxServer's settings folder")
	}
	if _, ok := DesktopHTTPSPort(d.Port); d.Desktop && !ok {
		bad = append(bad, "a desktop's port is the HTTP one of LinuxServer's pair: 3000, or 8080 (BOINC's)")
	}
	if d.ShmMiB != 0 && !d.Desktop {
		bad = append(bad, "shared memory is for LinuxServer's desktop apps only")
	}
	if d.ShmMiB != 0 && (d.ShmMiB < MinShmMiB || d.ShmMiB > MaxShmMiB) {
		bad = append(bad, fmt.Sprintf("shared memory is 0 (Docker's default), or %d to %d MiB", MinShmMiB, MaxShmMiB))
	}
	if len(d.LeftOut) > maxDraftLeftOut {
		bad = append(bad, fmt.Sprintf("at most %d left-out items", maxDraftLeftOut))
	}
	for _, s := range d.LeftOut {
		if !oneLine(s, maxLeftOutItem) {
			bad = append(bad, fmt.Sprintf("each left-out item is set, on one line, at most %d characters, with no quotes, backslashes or $", maxLeftOutItem))
			break
		}
	}
	if _, ok := Get(d.Image); ok {
		bad = append(bad, fmt.Sprintf("%s is in the Store already", d.Image))
	}
	if contains(Taken, d.Image) {
		bad = append(bad, fmt.Sprintf("%s is the name of something the server already runs", d.Image))
	}
	if len(bad) == 0 {
		// Checked with every choice on: no choice makes an App Check refuses
		// today, and this keeps it so if one ever could.
		if err := d.App(DraftPortExample, Choices{LibraryWrite: true, StackNetwork: true}, ProposerLumi).Check(); err != nil {
			bad = append(bad, err.Error())
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("draft %s: %s", clip(d.Image), strings.Join(bad, "; "))
	}
	return nil
}

// MaxDraftBytes is the most a proposal's JSON may be.
const MaxDraftBytes = 64 << 10

// DecodeDraft reads one draft as a proposer sends it: one JSON object of at
// most MaxDraftBytes, no field a Draft lacks (a setting, a secret, a health
// path: a draft can't carry one), nothing after it, and passing CheckDraft.
func DecodeDraft(r io.Reader) (Draft, error) {
	b, err := io.ReadAll(io.LimitReader(r, MaxDraftBytes+1))
	if err != nil {
		return Draft{}, err
	}
	if len(b) > MaxDraftBytes {
		return Draft{}, fmt.Errorf("a draft is at most %d bytes", MaxDraftBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var d Draft
	if err := dec.Decode(&d); err != nil {
		// JSON's own errors quote what was sent (a field's name, a number):
		// cut, so an error never carries the proposer's input back whole.
		return Draft{}, fmt.Errorf("a draft is one JSON object of a draft's fields: %s", cut(err.Error(), 160))
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Draft{}, errors.New("a draft is one JSON object, with nothing after it")
	}
	if err := CheckDraft(d); err != nil {
		return Draft{}, err
	}
	return d, nil
}

// Draft host ports: the engine gives each draft a free one in this range.
const (
	DraftPortMin     = 9100
	DraftPortMax     = 9199
	DraftPortExample = DraftPortMin
)

// cut is s at most n runes long, with "…" where it was cut.
func cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// clip quotes a value the proposer sent, for an error: at most 64 runes,
// then "…", so an error stays small however big the draft, and quoted, so it
// can't add a line or a terminal escape to a log.
func clip(s string) string {
	if r := []rune(s); len(r) > 64 {
		return fmt.Sprintf("%q…", string(r[:64]))
	}
	return fmt.Sprintf("%q", s)
}

// oneLine: set, valid text, at most max characters, every one printable
// (unicode.IsPrint: no control, format, line or paragraph separator,
// private-use or unassigned character; space is the one space allowed), and
// none that a compose label, Homepage or the review would read as more than
// text: quotes, backslashes, $ and backticks, and braces, since Homepage
// replaces {{HOMEPAGE_VAR_...}} and {{HOMEPAGE_FILE_...}} in every label
// with its own settings, the stack's API keys among them.
//
// It also refuses what prints as nothing or paints over other text: variation
// selectors and the other default-ignorable characters (Hangul fillers and
// the like), the braille blank, enclosing marks, and more than two marks in
// a row; and it wants at least one letter or digit.
func oneLine(s string, max int) bool {
	if strings.TrimSpace(s) == "" || !utf8.ValidString(s) || utf8.RuneCountInString(s) > max ||
		strings.ContainsAny(s, "\"\\`${}") {
		return false
	}
	marks, seen := 0, false
	for _, r := range s {
		switch {
		case !unicode.IsPrint(r),
			unicode.Is(unicode.Variation_Selector, r),
			unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r),
			unicode.Is(unicode.Me, r),
			r == '\u2800':
			return false
		case unicode.IsMark(r):
			if marks++; marks > 2 {
				return false
			}
		default:
			marks = 0
		}
		seen = seen || unicode.IsLetter(r) || unicode.IsDigit(r)
	}
	return seen
}
