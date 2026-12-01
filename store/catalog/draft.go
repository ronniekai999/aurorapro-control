package catalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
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
	Image    string   `json:"image"`    // LinuxServer's name for it: freshrss, for lscr.io/linuxserver/freshrss:latest
	Name     string   `json:"name"`     // shown in the Store and on the tile
	Summary  string   `json:"summary"`  // one sentence, from LinuxServer's description
	Category string   `json:"category"` // LinuxServer's category; picks the default group
	Version  string   `json:"version"`  // LinuxServer's version when it was proposed
	Built    string   `json:"built"`    // that version's build date, YYYY-MM-DD
	Port     int      `json:"port"`     // its web port inside the container
	Volumes  []string `json:"volumes"`  // the container paths LinuxServer lists as required
	LeftOut  []string `json:"left_out"` // what LinuxServer lists as optional that the draft leaves out, for the review
}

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
	maxDraftName    = 40
	maxDraftSummary = 200
	maxDraftLeftOut = 20
	maxLeftOutItem  = 120
)

var (
	draftImageRE    = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	draftCategoryRE = regexp.MustCompile(`^[A-Za-z0-9 &/-]{1,40}$`)
	draftVersionRE  = regexp.MustCompile(`^[A-Za-z0-9._+~-]{1,64}$`)
	draftBuiltRE    = regexp.MustCompile(`^20[0-9]{2}-[01][0-9]-[0-3][0-9]$`)
)

// draftVolumes maps the container paths a draft may mount to the volume
// kind that backs them: /config is the app's own folder; the rest are the
// downloads and the library, read-only unless Ronnie turns writes on.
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

// DraftID is the app ID a LinuxServer name becomes: dots and underscores
// turn into dashes (changedetection.io is changedetection-io).
func DraftID(image string) string {
	return strings.NewReplacer(".", "-", "_", "-").Replace(image)
}

// App builds the catalog entry a draft installs as, at hostPort (the
// engine's choice) and with Ronnie's choices. Everything not taken from the
// draft is fixed here: LinuxServer's image path and tag, the Store's own
// PUID, PGID, TZ and UMASK and no other setting, the read-only library, no
// stack network unless chosen, a health check of the app's front page, and
// no login assumed. It assumes a draft CheckDraft passed: the engine never
// builds one it hasn't checked.
func (d Draft) App(hostPort int, c Choices) App {
	a := App{
		ID:          DraftID(d.Image),
		Name:        d.Name,
		Summary:     d.Summary,
		Icon:        "mdi-package-variant",
		Image:       DraftImage(d.Image),
		Port:        d.Port,
		HostPort:    hostPort,
		Group:       "Run the server",
		LinuxServer: true,
		Health:      Health{Path: "/", AnyAnswer: true},
		Login:       "none",
		Notes: []string{
			fmt.Sprintf("Suggested by Lumi from LinuxServer's list: %s, version %s, built %s. Nobody has written a Store entry for it, so check its own setup steps once it's running.", DraftImage(d.Image), d.Version, d.Built),
		},
		Risks: []string{
			"Whether it has a login of its own is unknown: from outside the server, Tinyauth may be the only thing in front of it.",
		},
	}
	if g, ok := draftGroups[d.Category]; ok {
		a.Group = g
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
		a.StackNetworkFor = "you turned it on in the review, to reach the stack's apps by name"
	}
	for _, s := range d.LeftOut {
		a.Notes = append(a.Notes, "Left out: "+s)
	}
	return a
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
	if !draftImageRE.MatchString(d.Image) {
		bad = append(bad, "image must be one of LinuxServer's names (lowercase letters, digits, dots, dashes and underscores), with no registry or tag")
	}
	if !oneLine(d.Name, maxDraftName) {
		bad = append(bad, fmt.Sprintf("name must be set, on one line, at most %d characters, with no quotes, backslashes or $", maxDraftName))
	}
	if !oneLine(d.Summary, maxDraftSummary) {
		bad = append(bad, fmt.Sprintf("summary must be set, on one line, at most %d characters, with no quotes, backslashes or $", maxDraftSummary))
	}
	if !draftCategoryRE.MatchString(d.Category) {
		bad = append(bad, "category must be a plain name")
	}
	if !draftVersionRE.MatchString(d.Version) {
		bad = append(bad, "version must be a plain version")
	}
	if !draftBuiltRE.MatchString(d.Built) {
		bad = append(bad, "built must be a date, YYYY-MM-DD")
	}
	seen := map[string]bool{}
	config := false
	for _, p := range d.Volumes {
		if _, ok := draftVolumes[p]; !ok {
			bad = append(bad, fmt.Sprintf("volume %q isn't one a draft may mount", p))
		}
		if seen[p] {
			bad = append(bad, fmt.Sprintf("volume %q twice", p))
		}
		seen[p] = true
		config = config || p == "/config"
	}
	if !config {
		bad = append(bad, "a draft mounts /config, LinuxServer's settings folder")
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
	id := DraftID(d.Image)
	if _, ok := Get(id); ok {
		bad = append(bad, fmt.Sprintf("%s is in the Store already", id))
	}
	if len(bad) == 0 {
		if err := d.App(DraftPortExample, Choices{LibraryWrite: true, StackNetwork: true}).Check(); err != nil {
			bad = append(bad, err.Error())
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("draft %s: %s", d.Image, strings.Join(bad, "; "))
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
		return Draft{}, fmt.Errorf("a draft is one JSON object of a draft's fields: %w", err)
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

// oneLine: set, valid text, at most max characters, one line, none of the
// characters a compose label or the review would need to escape.
func oneLine(s string, max int) bool {
	return strings.TrimSpace(s) != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= max &&
		!strings.ContainsAny(s, "\n\r\"\\`$") && !hasControl(s)
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}
