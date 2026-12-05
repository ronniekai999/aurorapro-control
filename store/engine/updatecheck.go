package engine

// Container updates, step 1.1: the check (rule 1), the states (rule 2) and
// the settings hash (rule 3). A check changes no container: it reads them,
// asks the registry through the Docker daemon, and downloads a newer image
// under the engine's own tag (aurora-store/candidate:<entry>). It never
// moves an app's own tag, so nothing else that starts a container (stack, a
// deploy, a restart) picks a new image up unchecked.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // the nightly check's zone, whatever the host's zoneinfo
)

// fixedErr is a reason in fixed words, safe to show anywhere (rule 9).
type fixedErr string

func (f fixedErr) Error() string { return string(f) }

// ErrCheckSoon is Check now asked again within its 15 minutes.
type ErrCheckSoon struct{ Wait time.Duration }

func (e *ErrCheckSoon) Error() string {
	wait := "under a minute"
	if m := int(e.Wait.Round(time.Minute) / time.Minute); m >= 1 {
		wait = fmt.Sprintf("%d minute%s", m, map[bool]string{true: "", false: "s"}[m == 1])
	}
	return "a check was asked for less than 15 minutes ago (Docker Hub's limits); try again in " + wait
}

func (e *Engine) checkLog(format string, args ...any) {
	if e.CheckLog != nil {
		e.CheckLog(fmt.Sprintf(format, args...))
	}
}

// CheckNow starts a check a person asked for (the page, Lumi or the command
// line): ErrBusy while an op or another check holds the engine's lock, an
// *ErrCheckSoon within 15 minutes of the last one asked for, and ready()'s
// refusal while an op wasn't finished or put back (no check runs then). It
// returns the check to run, which holds the lock until it ends (rule 1: the
// API runs it in the background, tracked so a stop waits for it), and when
// it started.
func (e *Engine) CheckNow() (func(ctx context.Context), time.Time, error) {
	if e.stopping() {
		return nil, time.Time{}, errNotNow
	}
	if !e.mu.TryLock() {
		return nil, time.Time{}, ErrBusy
	}
	if err := e.ready(); err != nil {
		e.mu.Unlock()
		return nil, time.Time{}, err
	}
	now := e.Now()
	e.checks.mu.Lock()
	if !e.checks.asked.IsZero() && now.Sub(e.checks.asked) < checkNowEvery {
		wait := checkNowEvery - now.Sub(e.checks.asked)
		e.checks.mu.Unlock()
		e.mu.Unlock()
		return nil, time.Time{}, &ErrCheckSoon{Wait: wait}
	}
	e.checks.asked, e.checks.started = now, now
	e.checks.mu.Unlock()
	return func(ctx context.Context) {
		defer e.mu.Unlock()
		defer e.endCheck()
		if err := e.check(ctx, "person"); err != nil {
			e.checkLog("update check: %v", err)
		}
	}, now, nil
}

// NightlyCheck is the scheduled check (rule 1): it waits for an op to end,
// then checks, then cleans up (rule 7). It's skipped, saying why, while an
// op wasn't finished or put back (ready()).
func (e *Engine) NightlyCheck(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stopping() {
		return errNotNow
	}
	if err := e.ready(); err != nil {
		return fmt.Errorf("skipped: %v", err)
	}
	e.checks.mu.Lock()
	e.checks.started = e.Now()
	e.checks.mu.Unlock()
	defer e.endCheck()
	if err := e.check(ctx, "schedule"); err != nil {
		return err // cut short or failed: no clean-up on a list that isn't whole
	}
	ctx, cancel := e.untilStopping(ctx)
	defer cancel()
	return e.cleanUpdates(ctx)
}

func (e *Engine) endCheck() {
	e.checks.mu.Lock()
	e.checks.started = time.Time{}
	e.checks.mu.Unlock()
}

// NextNightly is the next nightly check after now: 03:17 in Indianapolis.
func NextNightly(now time.Time) time.Time {
	loc, err := time.LoadLocation(nightlyZone)
	if err != nil { // the zone is embedded (time/tzdata): never
		loc = time.UTC
	}
	l := now.In(loc)
	t := time.Date(l.Year(), l.Month(), l.Day(), nightlyHour, nightlyMinute, 0, 0, loc)
	if !t.After(now) {
		t = time.Date(l.Year(), l.Month(), l.Day()+1, nightlyHour, nightlyMinute, 0, 0, loc)
	}
	return t
}

// check checks every entry and writes updates.json. Called with the lock.
func (e *Engine) check(ctx context.Context, asked string) error {
	prev, err := e.readUpdates()
	if err != nil {
		e.checkLog("update check: %s couldn't be read (%v); checking from nothing", e.updatesPath(), err)
		prev = Updates{}
	}
	ents, err := e.Entries()
	if err != nil {
		return err
	}
	before := map[string]EntryState{}
	for _, s := range prev.Entries {
		before[s.Name] = s
	}
	ctx, cancel := e.untilStopping(ctx)
	defer cancel()
	room := &pullRoom{e: e}
	u := Updates{Checked: e.Now().UTC(), Asked: asked, Entries: []EntryState{}}
	cutShort := func() error {
		prev.Note = "the last check was cut short by the engine stopping"
		if err := e.writeUpdates(prev); err != nil {
			return err
		}
		return errNotNow
	}
	for _, ent := range ents {
		if e.stopping() {
			return cutShort()
		}
		s := e.checkEntry(ctx, ent, before[ent.Name], room)
		e.checkLog("update check: %s: %s", ent.Name, s.State)
		u.Entries = append(u.Entries, s)
	}
	if e.stopping() { // a stop during the last entry: its answer may be the stop's
		return cutShort()
	}
	if room.short {
		u.Note = room.why
	}
	return e.writeUpdates(u)
}

// pullRoom checks Docker's disk before each pull, and once it's short
// skips the rest (rule 1).
type pullRoom struct {
	e     *Engine
	root  string
	short bool
	why   string // fixed words: why nothing more is downloaded
}

const (
	roomShort   = "under 10 GiB free on Docker's disk, so nothing more was downloaded"
	roomUnknown = "Docker's disk couldn't be read, so nothing was downloaded"
)

func (p *pullRoom) ok(ctx context.Context) bool {
	if p.short {
		return false
	}
	if p.root == "" {
		out, err := p.e.stdout(ctx, "docker", "info", "--format", "{{.DockerRootDir}}")
		root := strings.TrimSpace(out)
		if err != nil || !filepath.IsAbs(root) {
			p.short, p.why = true, roomUnknown // can't tell: don't fill an unknown disk
			return false
		}
		p.root = root
	}
	// Docker's own folder, and containerd's (the containerd image store,
	// Docker 29's default for new installs, keeps images there, maybe on
	// another disk): the least free of the two.
	for _, dir := range []string{p.root, containerdRoot} {
		if dir == containerdRoot {
			if _, err := os.Stat(dir); err != nil {
				continue
			}
		}
		free, err := p.e.free(dir)
		switch {
		case err != nil:
			p.short, p.why = true, roomUnknown
		case free < pullFloor:
			p.short, p.why = true, roomShort
		}
		if p.short {
			break
		}
	}
	return !p.short
}

// containerdRoot is containerd's own folder (a variable for the tests).
var containerdRoot = "/var/lib/containerd"

func (e *Engine) free(path string) (uint64, error) {
	if e.freeSpace != nil {
		return e.freeSpace(path)
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil
}

// container is what a check reads of one container, and nothing else: no
// environment, and of its labels only compose's config hash (others can
// hold a tile's key).
type container struct {
	Image   string // .Config.Image: the reference it was made from
	ID      string // .Image: the image it runs
	Running bool
	Hash    string // com.docker.compose.config-hash
}

func (e *Engine) inspectContainer(ctx context.Context, name string) (container, bool, error) {
	out, err := e.Run.Run(ctx, "docker", "inspect", "--type", "container", "--format",
		`{{json .Name}} {{json .Config.Image}} {{json .Image}} {{json .State.Running}} {{json (index .Config.Labels "com.docker.compose.config-hash")}}`, name)
	if err != nil {
		if strings.Contains(out, "No such") {
			return container{}, false, nil
		}
		return container{}, false, fixedErr("its container couldn't be read")
	}
	var c container
	var got string
	dec := json.NewDecoder(strings.NewReader(out))
	for _, v := range []any{&got, &c.Image, &c.ID, &c.Running, &c.Hash} {
		if err := dec.Decode(v); err != nil {
			return container{}, false, fixedErr("its container couldn't be read")
		}
	}
	// docker inspect falls back to the start of a container's id: a missing
	// container whose name is all hex (an app called "cafe") could read as
	// another one.
	if got != "/"+name {
		return container{}, false, nil
	}
	return c, true, nil
}

// rootOnly is rule 9: compose runs in a project the engine didn't write only
// when its folder, its compose files, its .env and every env file it names
// are root's alone (not links, nobody else may write).
func (e *Engine) rootOnly(ent UpdateEntry) error {
	check := func(p string, dir, need bool) error {
		fi, err := os.Lstat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist) && !need:
			return nil
		case err != nil:
			return fmt.Errorf("%s can't be read", p)
		case fi.Mode()&fs.ModeSymlink != 0:
			return fmt.Errorf("%s is a link", p)
		case dir && !fi.IsDir(), !dir && !fi.Mode().IsRegular():
			return fmt.Errorf("%s isn't a %s", p, map[bool]string{true: "folder", false: "regular file"}[dir])
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || int(st.Uid) != e.ownerUID {
			return fmt.Errorf("%s isn't root's", p)
		}
		if fi.Mode().Perm()&0o022 != 0 {
			return fmt.Errorf("%s can be written by others", p)
		}
		return nil
	}
	if err := check(ent.Dir, true, true); err != nil {
		return err
	}
	for _, f := range ent.Files {
		if err := check(filepath.Join(ent.Dir, f), false, !ent.optional(f)); err != nil {
			return err
		}
	}
	for _, f := range append([]string{".env"}, ent.EnvFiles...) {
		if err := check(filepath.Join(ent.Dir, f), false, false); err != nil {
			return err
		}
	}
	// Every env file the compose files name must be one checked above (.env
	// or the list's), and none may pull in a file this never sees (include:,
	// extends:). Read from every compose file present, whatever the entry
	// knows; one it can't read fails closed.
	known := map[string]bool{".env": true}
	for _, f := range ent.EnvFiles {
		known[filepath.Clean(f)] = true
	}
	for _, f := range ent.Files {
		p := filepath.Join(ent.Dir, f)
		b, err := readSmall(p)
		if err != nil {
			if ent.optional(f) && errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return fmt.Errorf("%s can't be read", p)
		}
		names, err := composeEnvFiles(string(b))
		if err != nil {
			return fmt.Errorf("%s: %v", p, err)
		}
		for _, n := range names {
			if !known[n] {
				return fmt.Errorf("%s names an env file the Store's list doesn't know", p)
			}
		}
	}
	return nil
}

var (
	yamlKeyRE = regexp.MustCompile(`^([A-Za-z0-9_.<-]+):(?:\s+(.*))?$`)
	// riskyKeyRE finds env_file, label_file, include or extends written as a
	// key in any form (quoted, in a {...} or [...], JSON): composeEnvFiles
	// reads only the plain env_file key, and refuses every other line this
	// finds.
	riskyKeyRE = regexp.MustCompile(`(^|[\s{\[,"'!])(env_file|label_file|include|extends)["']?\s*:`)
	aliasKeyRE = regexp.MustCompile(`^\*\S*\s*:`)
	mergeOKRE  = regexp.MustCompile(`^\*[A-Za-z0-9_.-]+$`)
)

// yamlLine is a compose file's line without its comment, its indent, and,
// when it's a key (after any "- "), the key and its value.
type yamlLine struct {
	indent     int
	text       string // trimmed, comment off
	item       bool   // began with "- "
	key, value string
}

// stripYAMLComment cuts a line's comment the YAML way: a # at the line's
// start or after a space, outside quotes. A quote opens only where a quoted
// scalar can start (the line's start, or after ':', '-', '[', '{', ','), so
// "Ronnie's" in a plain value is a letter. It refuses what the reader
// doesn't take: an escape inside double quotes other than \\, \" and \/ (one
// could spell a key) and a quote left open (a scalar over several lines).
func stripYAMLComment(l string) (string, error) {
	var q byte
	prev := byte(0) // the last non-space character outside quotes
	for i := 0; i < len(l); i++ {
		c := l[i]
		if q != 0 {
			switch {
			case q == '"' && c == '\\':
				// \\, \" and \/ stand for themselves (the socket proxies'
				// regexes use \\.); any other escape (\x5f, \u0065...) could
				// spell a key's letters, so it's refused.
				if i+1 < len(l) && strings.IndexByte(`\"/`, l[i+1]) >= 0 {
					i++
					continue
				}
				return "", errors.New("it has an escape the Store's check doesn't read")
			case c == q && q == '\'' && i+1 < len(l) && l[i+1] == '\'':
				i++ // '' inside single quotes
			case c == q:
				q, prev = 0, c
			}
			continue
		}
		switch {
		case c == '#' && (i == 0 || l[i-1] == ' '):
			return l[:i], nil
		case (c == '"' || c == '\'') && (prev == 0 || strings.IndexByte(":-[{,", prev) >= 0):
			q = c
		case c != ' ':
			prev = c
		}
	}
	if q != 0 {
		return "", errors.New("it has a quoted value over several lines, which the Store's check doesn't read")
	}
	return l, nil
}

func readYAMLLine(l string) (yamlLine, error) {
	l, err := stripYAMLComment(l)
	if err != nil {
		return yamlLine{}, err
	}
	y := yamlLine{indent: len(l) - len(strings.TrimLeft(l, " ")), text: strings.TrimSpace(l)}
	t := y.text
	if rest, ok := strings.CutPrefix(t, "- "); ok || t == "-" {
		y.item, t = true, strings.TrimSpace(rest)
	}
	switch {
	case t == "---" || t == "...":
		return y, errors.New("it holds several YAML documents, which the Store's check doesn't read")
	case strings.HasPrefix(t, "?"):
		return y, errors.New("it has an explicit key (?), which the Store's check doesn't read")
	case aliasKeyRE.MatchString(t):
		return y, errors.New("it has an alias as a key, which the Store's check doesn't read")
	}
	if m := yamlKeyRE.FindStringSubmatch(t); m != nil {
		y.key, y.value = m[1], strings.TrimSpace(m[2])
		if y.key == "<<" && !mergeOKRE.MatchString(y.value) {
			return y, errors.New("it merges something other than one alias, which the Store's check doesn't read")
		}
	} else if y.item {
		y.value = t
	}
	return y, nil
}

// composeEnvFiles is the env files a compose file names, cleaned, read from
// plain block YAML alone: the env_file key in each of its forms (a path, a
// [..] list, a block list, indented or not, of paths or path:/required:
// items). It refuses include:, extends: and label_file: (files the check
// never sees), any other line that names one of the four or env_file as a
// key (quoted, in {...} or [...], JSON), a path with ${...} in it, and
// whatever YAML it doesn't read: escapes, explicit (?) and alias keys, merges
// other than one alias, several documents, quoted values over several lines.
// What it can't read, it refuses: the entry then reads not root's.
func composeEnvFiles(text string) ([]string, error) {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\t", "    ")
	lines := strings.Split(text, "\n")
	var out []string
	add := func(v string) error {
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if v == "" || strings.ContainsAny(v, "${}[]") || filepath.IsAbs(v) {
			return errors.New("it names an env file the Store can't check")
		}
		out = append(out, filepath.Clean(v))
		return nil
	}
	for i := 0; i < len(lines); i++ {
		y, err := readYAMLLine(lines[i])
		if err != nil {
			return nil, err
		}
		switch {
		case y.key == "include" || y.key == "extends" || y.key == "label_file":
			return nil, fmt.Errorf("it uses %s:, which pulls in files the Store doesn't check", y.key)
		case y.key == "env_file":
		case riskyKeyRE.MatchString(y.text):
			return nil, errors.New("it names env_file, label_file, include or extends in a form the Store can't check")
		default:
			continue
		}
		switch {
		case strings.HasPrefix(y.value, "["):
			if !strings.HasSuffix(y.value, "]") || strings.ContainsAny(y.value, "{}") {
				return nil, errors.New("its env_file can't be read")
			}
			for _, v := range strings.Split(strings.Trim(y.value, "[]"), ",") {
				if err := add(v); err != nil {
					return nil, err
				}
			}
			continue
		case y.value != "":
			if strings.ContainsAny(y.value, "{}") {
				return nil, errors.New("its env_file can't be read")
			}
			if err := add(y.value); err != nil {
				return nil, err
			}
			continue
		}
		// A block: every line indented under it, and list items at its own
		// indent (YAML's indentless sequence).
		for i+1 < len(lines) {
			n, err := readYAMLLine(lines[i+1])
			if err != nil {
				return nil, err
			}
			if n.text == "" {
				i++
				continue
			}
			if n.indent < y.indent || (n.indent == y.indent && !n.item) {
				break
			}
			if riskyKeyRE.MatchString(n.text) {
				return nil, errors.New("it names env_file, label_file, include or extends in a form the Store can't check")
			}
			i++
			switch n.key {
			case "path":
				if err := add(n.value); err != nil {
					return nil, err
				}
			case "required", "format":
			case "":
				if !n.item {
					return nil, errors.New("its env_file can't be read")
				}
				if err := add(n.value); err != nil {
					return nil, err
				}
			default:
				return nil, errors.New("its env_file can't be read")
			}
		}
	}
	return out, nil
}

// readSmall reads a compose file the engine checked is root's alone, at most
// 1 MiB, without following a link.
func readSmall(p string) ([]byte, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err == nil && len(b) > 1<<20 {
		return nil, errors.New("over 1 MiB")
	}
	return b, err
}

func (ent UpdateEntry) optional(f string) bool {
	for _, o := range ent.Optional {
		if o == f {
			return true
		}
	}
	return false
}

// composeArgs are docker's arguments for compose in the entry's project, its
// optional files only when they're there, then extra.
func (ent UpdateEntry) composeArgs(extra ...string) []string {
	args := []string{"compose", "--project-directory", ent.Dir}
	for _, f := range ent.Files {
		p := filepath.Join(ent.Dir, f)
		if ent.optional(f) {
			if _, err := os.Stat(p); err != nil {
				continue
			}
		}
		args = append(args, "-f", p)
	}
	return append(args, extra...)
}

// outputter runs a command and returns its stdout alone (system.Exec does):
// compose's warnings go to stderr, its JSON to stdout.
type outputter interface {
	Output(ctx context.Context, name string, args ...string) (string, error)
}

func (e *Engine) stdout(ctx context.Context, name string, args ...string) (string, error) {
	if o, ok := e.Run.(outputter); ok {
		return o.Output(ctx, name, args...)
	}
	return e.Run.Run(ctx, name, args...)
}

// composeRef is the image reference compose gives a service: services[svc].image
// of compose's resolved config as JSON (config --images would also print the
// images of the services it depends on). The JSON holds .env values: it's read
// in memory and never logged, kept or shown (rule 9); only the reference, once
// it's a valid one, is kept.
func (e *Engine) composeRef(ctx context.Context, ent UpdateEntry, svc string) (string, error) {
	out, err := e.stdout(ctx, "docker", ent.composeArgs("config", "--format", "json", svc)...)
	if err != nil {
		return "", fixedErr("its compose files couldn't be read")
	}
	start := strings.Index(out, "{")
	if nl := strings.Index(out, "\n{"); nl >= 0 && !strings.HasPrefix(out, "{") {
		start = nl + 1 // past any warning on combined output
	}
	if start < 0 {
		return "", fixedErr("its compose files couldn't be read")
	}
	var cfg struct {
		Services map[string]struct {
			Image string `json:"image"`
		} `json:"services"`
	}
	if err := json.NewDecoder(strings.NewReader(out[start:])).Decode(&cfg); err != nil {
		return "", fixedErr("its compose files couldn't be read")
	}
	ref := cfg.Services[svc].Image
	if !validRef(ref) {
		return "", fixedErr("its compose files don't name one image for it")
	}
	return ref, nil
}

var hashLineRE = regexp.MustCompile(`^(\S+) ([a-f0-9]{64})$`)

// settingsHash is rule 3's hash: the one compose gives the service with its
// image set to the reference its container was made from (a scratch override
// in the engine's own folder), so an image reference change alone never
// reads as settings changed.
func (e *Engine) settingsHash(ctx context.Context, ent UpdateEntry, svc, image string) (string, error) {
	if !validRef(image) {
		return "", fixedErr("its container's image reference can't be read")
	}
	dir := filepath.Join(e.StateDir, updateScratchDirN)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	scratch := filepath.Join(dir, "override-"+ent.Name+".yaml")
	body := fmt.Sprintf("services:\n  %s:\n    image: %s\n", svc, strconv.Quote(image))
	if err := writeAtomic(scratch, []byte(body), 0o600); err != nil {
		return "", err
	}
	defer os.Remove(scratch)
	out, err := e.Run.Run(ctx, "docker", append(ent.composeArgs(), "-f", scratch, "config", "--hash", svc)...)
	if err != nil {
		return "", fixedErr("its settings' hash couldn't be worked out")
	}
	for _, l := range strings.Split(out, "\n") {
		if m := hashLineRE.FindStringSubmatch(strings.TrimSpace(l)); m != nil && m[1] == svc {
			return m[2], nil
		}
	}
	return "", fixedErr("its settings' hash couldn't be worked out")
}

// imageID is the image a reference names here (ok false when there's none).
func (e *Engine) imageID(ctx context.Context, ref string) (string, bool, error) {
	// Combined output: Docker says "No such image" on stderr. The id is the
	// one line that is one, whatever else was printed.
	out, err := e.Run.Run(ctx, "docker", "image", "inspect", "--format", "{{.Id}}", ref)
	if err != nil {
		if strings.Contains(out, "No such") {
			return "", false, nil
		}
		return "", false, fixedErr("its image couldn't be read")
	}
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); digestRE.MatchString(l) {
			return l, true, nil
		}
	}
	return "", false, fixedErr("its image couldn't be read")
}

func (e *Engine) repoDigests(ctx context.Context, id string) ([]string, error) {
	out, err := e.Run.Run(ctx, "docker", "image", "inspect", "--format", "{{json .RepoDigests}}", id)
	if err != nil {
		return nil, fixedErr("its image couldn't be read")
	}
	var ds []string
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &ds); err != nil {
		return nil, fixedErr("its image couldn't be read")
	}
	return ds, nil
}

// digestMatch reads a running image's RepoDigests for the reference's
// repository (names normalised): found says there's one, match that one is
// the registry's digest.
func digestMatch(digests []string, ref, digest string) (found, match bool) {
	want := normRepo(repoOf(ref))
	for _, d := range digests {
		repo, dg, ok := strings.Cut(d, "@")
		if !ok || normRepo(repo) != want {
			continue
		}
		found = true
		if dg == digest {
			match = true
		}
	}
	return found, match
}

func candidateTag(name string) string { return candidateRepo + ":" + name }

// candidateID is the image the entry's candidate tag names now ("" for none).
func (e *Engine) candidateID(ctx context.Context, name string) string {
	id, ok, err := e.imageID(ctx, candidateTag(name))
	if err != nil || !ok {
		return ""
	}
	return id
}

// tagCandidate puts the entry's candidate tag on id. The image the tag named
// before is removed by its id when nothing holds it any more: a pull by
// digest keeps an image after its last tag goes (its repo@digest stays), so
// untagging alone would leave it on Docker's disk.
func (e *Engine) tagCandidate(ctx context.Context, name, id string) error {
	old := e.candidateID(ctx, name)
	if _, err := e.Run.Run(ctx, "docker", "tag", id, candidateTag(name)); err != nil {
		e.removeIfUnused(ctx, id)
		return fixedErr("its new image couldn't be tagged")
	}
	if old != "" && old != id {
		e.removeIfUnused(ctx, old)
	}
	return nil
}

// untagCandidate takes the entry's candidate tag off, by name, never forced,
// then removes the image it named by its id when nothing holds it.
func (e *Engine) untagCandidate(ctx context.Context, name string) {
	id := e.candidateID(ctx, name)
	if id == "" {
		return
	}
	if _, err := e.Run.Run(ctx, "docker", "image", "rm", candidateTag(name)); err != nil {
		e.checkLog("update check: %s's old candidate tag stays (Docker refused to remove it)", name)
		return
	}
	e.removeIfUnused(ctx, id)
}

// removeIfUnused removes an image by its id only when no tag names it and no
// container uses it (never forced): a candidate another replaced, or one
// untagged.
func (e *Engine) removeIfUnused(ctx context.Context, id string) {
	if !digestRE.MatchString(id) {
		return
	}
	// A stop mustn't leave a replaced image behind for good: the removal
	// runs on, briefly, past the check's cancelled context.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	out, err := e.Run.Run(ctx, "docker", "image", "inspect", "--format", "{{len .RepoTags}}", id)
	if err != nil || strings.TrimSpace(out) != "0" {
		return
	}
	out, err = e.Run.Run(ctx, "docker", "ps", "-a", "-q", "--filter", "ancestor="+id)
	if err != nil || strings.TrimSpace(out) != "" {
		return
	}
	if _, err := e.Run.Run(ctx, "docker", "image", "rm", id); err != nil {
		e.checkLog("update check: an old candidate image stays (Docker refused to remove it)")
	}
}

// checkEntry is one entry's state (rule 2: the first that applies).
func (e *Engine) checkEntry(ctx context.Context, ent UpdateEntry, prev EntryState, room *pullRoom) EntryState {
	// An early state keeps the last candidate and its mark: a check that
	// reads stopped or unreadable in between mustn't forget which image
	// failed.
	s := EntryState{Name: ent.Name, Group: ent.Group, Services: ent.Services,
		Failed: prev.Failed, Candidate: prev.Candidate, Digest: prev.Digest}
	unreadable := func(err error) EntryState {
		var f fixedErr
		if !errors.As(err, &f) {
			e.checkLog("update check: %s: %v", ent.Name, err)
			err = fixedErr("it couldn't be read")
		}
		s.State, s.Reason = StateUnreadable, err.Error()
		return s
	}
	var cs []container
	for _, svc := range ent.Services {
		c, ok, err := e.inspectContainer(ctx, svc)
		if err != nil {
			return unreadable(err)
		}
		if !ok {
			s.State = StateMissing
			return s
		}
		cs = append(cs, c)
	}
	for _, c := range cs {
		if !c.Running {
			s.State = StateStopped
			return s
		}
	}
	if !ent.Own {
		if err := e.rootOnly(ent); err != nil {
			e.checkLog("update check: %s: %v", ent.Name, err)
			s.State, s.Reason = StateNotRoots, "its project folder or files aren't root's alone"
			return s
		}
	}
	var ref string
	for i, svc := range ent.Services {
		r, err := e.composeRef(ctx, ent, svc)
		if err != nil {
			return unreadable(err)
		}
		if i > 0 && r != ref {
			return unreadable(fixedErr("its services name different images"))
		}
		ref = r
	}
	s.Ref = ref
	if pinned(ref) {
		s.State = StatePinned
		return s
	}
	s.Running = cs[0].ID
	for _, c := range cs[1:] {
		if c.ID != cs[0].ID {
			s.State, s.Reason = StateSplit, "its two containers run different images"
			return s
		}
	}
	for i, svc := range ent.Services {
		h, err := e.settingsHash(ctx, ent, svc, cs[i].Image)
		if err != nil {
			return unreadable(err)
		}
		if h != cs[i].Hash {
			s.State, s.Reason = StateSettings, "its compose settings changed since its container was made; apply them on the server first"
			return s
		}
	}
	cand, digest, reason, err := e.findCandidate(ctx, ent, ref, cs[0], prev, room)
	if err != nil {
		return unreadable(err)
	}
	// The candidate recorded last time, if it's neither this one nor the
	// running image, goes by its recorded id (rule 1) once nothing holds it:
	// the tag may have moved on without its removal (a stop in between).
	if prev.Candidate != "" && prev.Candidate != cand && prev.Candidate != cs[0].ID {
		defer e.removeIfUnused(ctx, prev.Candidate)
	}
	if cand == "" || cand == cs[0].ID {
		e.untagCandidate(ctx, ent.Name)
		s.State, s.Failed, s.Candidate, s.Digest = StateCurrent, "", "", ""
		return s
	}
	s.Candidate, s.Digest = cand, digest
	s.State, s.Reason = StateUpdate, reason
	if s.Failed != "" && s.Failed != s.candidateKey() {
		s.Failed = "" // another candidate since the one that failed
	}
	if s.Failed != "" {
		s.State = StateFailed
	}
	return s
}

// findCandidate is the image an update would bring in ("" when the entry is
// current), tagged aurora-store/candidate:<name>, with its registry digest
// and why. The app's own tag never moves.
func (e *Engine) findCandidate(ctx context.Context, ent UpdateEntry, ref string, c container, prev EntryState, room *pullRoom) (id, digest, reason string, err error) {
	refMoved := ref != c.Image
	if !refMoved {
		tagID, ok, err := e.imageID(ctx, ref)
		if err != nil {
			return "", "", "", err
		}
		if ok && tagID != c.ID {
			if err := e.tagCandidate(ctx, ent.Name, tagID); err != nil {
				return "", "", "", err
			}
			digest := ""
			if tagID == prev.Candidate {
				digest = prev.Digest // the same candidate, pulled onto the tag: its mark holds
			}
			return tagID, digest, ReasonTagMoved, nil
		}
	}
	if e.Reg == nil {
		return "", "", "", fixedErr("the engine has no way to ask the registry")
	}
	dg, err := e.Reg.Digest(ctx, ref)
	if err != nil || !digestRE.MatchString(dg) {
		return "", "", "", fixedErr("the registry didn't answer for its image")
	}
	if !refMoved {
		ds, err := e.repoDigests(ctx, c.ID)
		if err != nil {
			return "", "", "", err
		}
		found, match := digestMatch(ds, ref, dg)
		if !found {
			return "", "", "", fixedErr("its image has no registry digest for its repository, so it can't be compared")
		}
		if match {
			return "", "", "", nil
		}
	}
	reason = ReasonNewImage
	if refMoved {
		reason = ReasonRefMoved
	}
	// The candidate the last check downloaded, still under its tag, is this
	// digest's: no second download.
	if prev.Digest == dg && prev.Candidate != "" && prev.Candidate != c.ID && e.candidateID(ctx, ent.Name) == prev.Candidate {
		return prev.Candidate, dg, reason, nil
	}
	if !room.ok(ctx) {
		return "", "", "", fixedErr("not downloaded: " + room.why)
	}
	pull := repoOf(ref) + "@" + dg
	if _, err := e.Run.Run(ctx, "docker", "pull", "--quiet", pull); err != nil {
		return "", "", "", fixedErr("its new image couldn't be downloaded")
	}
	// Once downloaded, it's read and tagged even if a stop comes now (30 s
	// at most): an untagged pull nothing records would stay on disk.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	id, ok, err := e.imageID(ctx, pull)
	if err != nil || !ok {
		return "", "", "", fixedErr("its new image couldn't be read after the download")
	}
	if id == c.ID {
		return id, dg, "", nil // the same image after all: current
	}
	if err := e.tagCandidate(ctx, ent.Name, id); err != nil {
		return "", "", "", err
	}
	return id, dg, reason, nil
}

var digestRE = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

// cleanUpdates is rule 7 after the nightly check. For now: the candidates of
// entries gone from the list (an app removed), by tag name, never forced.
// Update ops' rollback images and database copies come with step 1.2, which
// adds them here.
func (e *Engine) cleanUpdates(ctx context.Context) error {
	ents, err := e.Entries()
	if err != nil {
		return err
	}
	listed := map[string]bool{}
	for _, ent := range ents {
		listed[ent.Name] = true
	}
	out, err := e.Run.Run(ctx, "docker", "images", "--format", "{{.Tag}}", candidateRepo)
	if err != nil {
		return fixedErr("the engine's candidate images couldn't be listed")
	}
	for _, tag := range strings.Fields(out) {
		if !listed[tag] && catalogTagRE.MatchString(tag) {
			e.checkLog("update clean-up: %s is gone from the list, so its candidate goes", tag)
			e.untagCandidate(ctx, tag)
		}
	}
	return nil
}

var catalogTagRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
