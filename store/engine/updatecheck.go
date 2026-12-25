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

	"go.yaml.in/yaml/v3"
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

// CheckNow starts a check a person asked for (the page or the command line;
// Lumi's go through LumiCheck): ErrBusy while an op or another check holds the engine's lock, an
// *ErrCheckSoon within 15 minutes of the last one asked for that got past its
// first reads (updates.json and the list: a check that fails there asks
// nothing of a registry, so it spends no window), and ready()'s refusal while
// an op wasn't finished or put back (no check runs then). It returns the
// check to run, which holds the lock until it ends (rule 1: the API runs it
// in the background, tracked so a stop waits for it), and when it started.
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
	n := e.startCheck(now)
	e.checks.mu.Unlock()
	return func(ctx context.Context) {
		// The lock goes first: a Check now asked as it ends then gets the
		// 15 minutes' answer (or starts the next check), not busy.
		defer e.unlockThenEnd(n)
		read := func() {
			e.checks.mu.Lock()
			e.checks.asked = now
			e.checks.mu.Unlock()
		}
		if err := e.check(ctx, "person", read); err != nil {
			e.checkLog("update check: %v", err)
		}
	}, now, nil
}

// lockForNightly takes the engine's lock for the nightly check, waiting
// for another op's end, but never for an Update all run's (step 1.4): one
// under way, or one that takes the lock while the check waits, skips the
// check, and the run says so in the list's note when it ends.
func (e *Engine) lockForNightly(ctx context.Context) error {
	poll := e.nightlyPoll
	if poll <= 0 {
		poll = 2 * time.Second
	}
	for {
		if e.runActive.Load() {
			at := e.Now().UnixNano()
			e.nightlySkippedAt.Store(at)
			if e.nightlyMarked != nil {
				e.nightlyMarked()
			}
			if e.runActive.Load() {
				return errors.New("skipped: an Update all run is under way")
			}
			// The run ended meanwhile: checked after all, unless the run
			// already took the mark to note it.
			if !e.nightlySkippedAt.CompareAndSwap(at, 0) {
				return errors.New("skipped: an Update all run was under way")
			}
		}
		if e.mu.TryLock() {
			return nil
		}
		if e.stopping() {
			return errNotNow
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-e.Stopping:
			return errNotNow
		case <-time.After(poll):
		}
	}
}

// NightlyCheck is the scheduled check (rule 1): it waits for an op to end,
// then checks, then cleans up (rule 7). It's skipped, saying why, while an
// op wasn't finished or put back (ready()), or while an Update all run holds
// the lock (lockForNightly).
func (e *Engine) NightlyCheck(ctx context.Context) error {
	if err := e.lockForNightly(ctx); err != nil {
		return err
	}
	// The lock goes before the check's mark, as in CheckNow.
	var n uint64 // 0: no check started (they're numbered from 1)
	defer func() { e.unlockThenEnd(n) }()
	if e.stopping() {
		return errNotNow
	}
	if err := e.ready(); err != nil {
		e.noteSkipped()
		return fmt.Errorf("skipped: %v", err)
	}
	e.checks.mu.Lock()
	n = e.startCheck(e.Now())
	e.checks.mu.Unlock()
	if err := e.check(ctx, "schedule", nil); err != nil {
		return err // cut short or failed: no clean-up on a list that isn't whole
	}
	ctx, cancel := e.untilStopping(ctx)
	defer cancel()
	return e.cleanUpdates(ctx)
}

// noteSkipped says in updates.json that a nightly check was skipped (an op
// not finished or put back), in fixed words, keeping the last check's list:
// the log alone said so (PR #42's review 10). The next check writes its own
// note. A list that can't be read is left as it is.
func (e *Engine) noteSkipped() {
	u, err := e.readUpdates()
	if err != nil {
		return
	}
	u.Note = "The nightly check of " + e.Now().In(nightlyLoc()).Format("Jan 2") + " was skipped: an operation wasn't finished or put back (aurora-store activity)."
	if err := e.writeUpdates(u); err != nil {
		e.checkLog("update check: the skipped check couldn't be noted in the list")
	}
}

// startCheck marks a check as running from now and gives its number, with
// e.checks.mu held.
func (e *Engine) startCheck(now time.Time) uint64 {
	e.checks.n++
	e.checks.started = now
	return e.checks.n
}

// unlockThenEnd releases the engine's lock, then clears check n's mark (n 0:
// no check started), in that order (checkUnlocked, a test's hook, runs
// between).
func (e *Engine) unlockThenEnd(n uint64) {
	e.mu.Unlock()
	if n == 0 {
		return
	}
	if e.checkUnlocked != nil {
		e.checkUnlocked()
	}
	e.endCheck(n)
}

// endCheck clears check n's mark, unless a later check has marked its own:
// a check's lock goes before its mark, so the next can start in between.
func (e *Engine) endCheck(n uint64) {
	e.checks.mu.Lock()
	if e.checks.n == n {
		e.checks.started = time.Time{}
	}
	e.checks.mu.Unlock()
}

// nightlyLoc is the nightly check's zone.
func nightlyLoc() *time.Location {
	loc, err := time.LoadLocation(nightlyZone)
	if err != nil { // the zone is embedded (time/tzdata): never
		return time.UTC
	}
	return loc
}

// NextNightly is the next nightly check after now: 03:17 in Indianapolis.
func NextNightly(now time.Time) time.Time {
	loc := nightlyLoc()
	l := now.In(loc)
	t := time.Date(l.Year(), l.Month(), l.Day(), nightlyHour, nightlyMinute, 0, 0, loc)
	if !t.After(now) {
		t = time.Date(l.Year(), l.Month(), l.Day()+1, nightlyHour, nightlyMinute, 0, 0, loc)
	}
	return t
}

// check checks every entry and writes updates.json. Called with the lock.
// read, when set, is called once its first reads (updates.json and the list)
// are done, before anything is asked of Docker or a registry.
func (e *Engine) check(ctx context.Context, asked string, read func()) error {
	prev, err := e.readUpdates()
	if err != nil {
		// It holds the failed-last-time marks: a check that started from
		// nothing would offer an image that failed again. A person looks.
		return fmt.Errorf("%s couldn't be read, so no check runs until it's fixed or removed (its failed-last-time marks would be lost)", e.updatesPath())
	}
	ents, err := e.Entries()
	if err != nil {
		return err
	}
	if read != nil {
		read()
	}
	before := map[string]EntryState{}
	for _, s := range prev.Entries {
		before[s.Name] = s
	}
	ctx, cancel := e.untilStopping(ctx)
	defer cancel()
	room := &pullRoom{e: e}
	u := Updates{Checked: e.Now().UTC(), Asked: asked, Entries: []EntryState{}, Runs: keepRuns(prev.Runs, e.Now())}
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
	e.setImageMetadata(ctx, u.Entries)
	if e.stopping() { // a stop during the last entry or date lookup
		return cutShort()
	}
	if room.short {
		u.Note = room.why
	}
	return e.writeUpdates(u)
}

// Read only the version label, JSON-quoted to keep each image on its own
// line. Limit the output one character beyond the accepted size, so a
// truncated label can never pass validation.
const imageMetadataFormat = `{{.Id}} {{json .Created}} {{with index .Config "Labels"}}{{with index . "org.opencontainers.image.version"}}{{json (printf "%.65s" .)}}{{end}}{{end}}`

var imageVersionRE = regexp.MustCompile(`^v?[0-9]{1,10}(\.[0-9]{1,10}){1,3}(-(ls|r|rc|alpha|beta|build|p)[.-]?[0-9]{1,10}){0,2}$`)

// A version is untrusted display data. Accept only dotted numbers with
// common package suffixes. Reject free text, markup and mutable tag names.
func imageVersion(s string) string {
	if len(s) <= 64 && imageVersionRE.MatchString(s) {
		return s
	}
	return ""
}

// setImageMetadata reads optional display metadata in one bounded
// inspection at scan time. Nothing runs on preview or authorization.
func (e *Engine) setImageMetadata(ctx context.Context, entries []EntryState) {
	args := []string{"image", "inspect", "--format", imageMetadataFormat, "--"}
	type metadata struct {
		date    time.Time
		version string
	}
	images := map[string]metadata{}
	for _, entry := range entries {
		for _, id := range []string{entry.Running, entry.Candidate} {
			if _, seen := images[id]; !seen && digestRE.MatchString(id) {
				args = append(args, id)
				images[id] = metadata{}
			}
		}
	}
	if len(images) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	// Docker may return useful rows on stdout even when one ID was missing.
	out, _ := e.stdout(ctx, "docker", args...)
	for _, line := range strings.Split(out, "\n") {
		id, value, _ := strings.Cut(strings.TrimSpace(line), " ")
		if _, asked := images[id]; !asked {
			continue
		}
		date, label, _ := strings.Cut(value, " ")
		var row metadata
		var version string
		if json.Unmarshal([]byte(date), &row.date) != nil {
			row.date = time.Time{}
		}
		if json.Unmarshal([]byte(label), &version) == nil {
			row.version = imageVersion(version)
		}
		images[id] = row
	}
	for i := range entries {
		entry := &entries[i]
		old, next := images[entry.Running], images[entry.Candidate]
		entry.RunningCreated, entry.CandidateCreated = old.date, next.date
		entry.RunningImageVersion, entry.CandidateImageVersion = old.version, next.version
	}
}

// pullRoom checks Docker's disk before each pull, and once it's short
// skips the rest (rule 1).
type pullRoom struct {
	e          *Engine
	root       string
	containerd bool // the daemon keeps its images in containerd's store
	short      bool
	why        string // fixed words: why nothing more is downloaded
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
		out, err := p.e.stdout(ctx, "docker", "info", "--format", "{{.DockerRootDir}}\t{{json .DriverStatus}}")
		root, status, _ := strings.Cut(strings.TrimSpace(out), "\t")
		if err != nil || !filepath.IsAbs(root) {
			p.short, p.why = true, roomUnknown // can't tell: don't fill an unknown disk
			return false
		}
		p.root = root
		// The containerd image store says so in the driver's status; one
		// that can't be read counts as it (the safe side: one more disk
		// checked).
		p.containerd = !strings.HasPrefix(status, "[") || strings.Contains(status, "io.containerd.snapshotter.v1")
	}
	// Docker's own folder, and, on the containerd image store (Docker 29's
	// default for new installs), containerd's, which keeps the images there,
	// maybe on another disk: the least free of the two. Under the classic
	// store containerd's folder holds no images, so a small disk under it
	// mustn't refuse every download (PR #42's review 8).
	for _, dir := range []string{p.root, containerdRoot} {
		if dir == containerdRoot {
			if !p.containerd {
				continue
			}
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
	return freeBytes(st), nil
}

// freeBytes is a statfs answer's bytes free to an unprivileged user: POSIX
// counts Bavail in fragments (Frsize), as stat -f's %a and %S do; Bsize is
// the preferred I/O size, the same on ext4, xfs and btrfs but not
// everywhere. A filesystem that reports no fragment size is read by Bsize.
func freeBytes(st syscall.Statfs_t) uint64 {
	size := uint64(st.Frsize)
	if size == 0 {
		size = uint64(st.Bsize)
	}
	return st.Bavail * size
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
	// Combined output: a warning the CLI prints on stderr can come first;
	// the answer is the line that starts with the container's name.
	line := ""
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, `"/`) {
			line = l
			break
		}
	}
	var c container
	var got string
	dec := json.NewDecoder(strings.NewReader(line))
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
// are root's alone (not links, nobody else may write), and so is every
// folder above it (root's, not a link, and one others may write in only
// with its sticky bit), so nobody can swap the project folder between this
// check and compose's read.
func (e *Engine) rootOnly(ent UpdateEntry) error {
	abs, err := filepath.Abs(ent.Dir)
	if err != nil {
		return fmt.Errorf("%s can't be read", ent.Dir)
	}
	for p := filepath.Dir(abs); ; p = filepath.Dir(p) {
		fi, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			return projectGone{fmt.Errorf("%s isn't there", p)}
		}
		if err != nil {
			return fmt.Errorf("%s can't be read", p)
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			return fmt.Errorf("%s is a link", p)
		case !fi.IsDir():
			return fmt.Errorf("%s isn't a folder", p)
		case !ok || (st.Uid != 0 && int(st.Uid) != e.ownerUID):
			return fmt.Errorf("%s isn't root's", p)
		case fi.Mode().Perm()&0o022 != 0 && fi.Mode()&fs.ModeSticky == 0:
			return fmt.Errorf("%s can be written by others", p)
		}
		if p == filepath.Dir(p) {
			break
		}
	}
	check := func(p string, dir, need bool) error {
		fi, err := os.Lstat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist) && !need:
			return nil
		case errors.Is(err, fs.ErrNotExist):
			return projectGone{fmt.Errorf("%s isn't there", p)}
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
	// knows; one it can't read fails closed. These refusals are
	// composeRefused, so the entry says which half it failed.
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
			return composeRefused{fmt.Errorf("%s can't be read", p)}
		}
		names, err := composeEnvFiles(string(b))
		if err != nil {
			return composeRefused{fmt.Errorf("%s: %v", p, err)}
		}
		for _, n := range names {
			if !known[n] {
				return composeRefused{fmt.Errorf("%s names an env file the Store's list doesn't know", p)}
			}
		}
	}
	return nil
}

// projectGone is a project folder, a folder above it or a required compose
// file that isn't there: compose can't read it, so the entry reads
// unreadable (rule 2).
type projectGone struct{ error }

// composeRefused is rule 9's second half failing: compose files the check
// can't read as it reads them, or that name files it doesn't check. Their
// folder and files may well be root's alone; the entry's reason says which.
type composeRefused struct{ error }

// composeEnvFiles is the env files a compose file names, cleaned, read by
// decoding it as YAML the way compose does (go.yaml.in/yaml/v3: tags,
// anchors, aliases, merge keys, escapes and line breaks resolved), then
// looking at every key in it, whatever its place: env_file in each of its
// shapes (a path, a list of paths, a list of path:/required:/format: items)
// is read; include, extends and label_file (files the check never sees),
// any other env_file shape, a path with ${...} in it, an absolute one, and a
// file of several documents are refused. What it refuses, the entry reads
// not root's: it fails closed.
func composeEnvFiles(text string) ([]string, error) {
	dec := yaml.NewDecoder(strings.NewReader(text))
	var docs []any
	for {
		var doc any
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, errors.New("it isn't YAML the Store's check can read")
		}
		docs = append(docs, doc)
	}
	if len(docs) > 1 {
		return nil, errors.New("it holds several YAML documents, which the Store's check doesn't read")
	}
	var out []string
	add := func(v any) error {
		p, ok := v.(string)
		if !ok || p == "" || strings.Contains(p, "$") || filepath.IsAbs(p) {
			return errors.New("it names an env file the Store can't check")
		}
		out = append(out, filepath.Clean(p))
		return nil
	}
	envFile := func(v any) error {
		switch v := v.(type) {
		case string:
			return add(v)
		case []any:
			for _, item := range v {
				switch item := item.(type) {
				case string:
					if err := add(item); err != nil {
						return err
					}
				case map[string]any:
					for k := range item {
						if k != "path" && k != "required" && k != "format" {
							return errors.New("its env_file can't be read")
						}
					}
					if err := add(item["path"]); err != nil {
						return err
					}
				default:
					return errors.New("its env_file can't be read")
				}
			}
			return nil
		}
		return errors.New("its env_file can't be read")
	}
	var walk func(v any) error
	walk = func(v any) error {
		switch v := v.(type) {
		case map[string]any:
			for k, val := range v {
				if err := walkKey(k, val, envFile, walk); err != nil {
					return err
				}
			}
		case map[any]any: // a key that isn't a string (a number, a mapping)
			for k, val := range v {
				if err := walkKey(fmt.Sprint(k), val, envFile, walk); err != nil {
					return err
				}
			}
		case []any:
			for _, item := range v {
				if err := walk(item); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, doc := range docs {
		if err := walk(doc); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func walkKey(k string, val any, envFile, walk func(any) error) error {
	switch k {
	case "include", "extends", "label_file":
		return fmt.Errorf("it uses %s, which pulls in files the Store doesn't check", k)
	case "env_file":
		return envFile(val)
	}
	return walk(val)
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
	if ent.composeProject != "" {
		args = append(args, "--project-name", ent.composeProject)
	}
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
	var cfg struct {
		Services map[string]struct {
			Image string `json:"image"`
		} `json:"services"`
	}
	if err := e.readComposeConfig(ctx, ent, &cfg, svc); err != nil {
		return "", err
	}
	ref := cfg.Services[svc].Image
	if !validRef(ref) {
		return "", fixedErr("its compose files don't name one image for it")
	}
	return ref, nil
}

// readComposeConfig decodes only the fields the caller needs. Its output can
// contain credentials, so the output and parser errors stay out of the log.
func (e *Engine) readComposeConfig(ctx context.Context, ent UpdateEntry, target any, svcs ...string) error {
	out, err := e.stdout(ctx, "docker", ent.composeArgs(append([]string{"config", "--format", "json"}, svcs...)...)...)
	if err != nil {
		return fixedErr("its compose files couldn't be read")
	}
	start := strings.Index(out, "{")
	if nl := strings.Index(out, "\n{"); nl >= 0 && !strings.HasPrefix(out, "{") {
		start = nl + 1 // past any warning on combined output
	}
	if start < 0 || json.NewDecoder(strings.NewReader(out[start:])).Decode(target) != nil {
		return fixedErr("its compose files couldn't be read")
	}
	return nil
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
	out, err := e.stdout(ctx, "docker", "image", "inspect", "--format", "{{json .RepoDigests}}", id)
	if err != nil {
		return nil, fixedErr("its image couldn't be read")
	}
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "[") || l == "null" {
			var ds []string
			if err := json.Unmarshal([]byte(l), &ds); err != nil {
				break
			}
			return ds, nil
		}
	}
	return nil, fixedErr("its image couldn't be read")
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
// before is removed (removeIfUnused) when nothing holds it any more: a pull by
// digest keeps an image after its last tag goes (its repo@digest stays), so
// untagging alone would leave it on Docker's disk.
// pulled says this check downloaded id: only then does a failed tag remove
// it (an image that was here already is someone else's to keep).
// keepOldOnError keeps a previously offered fix under its tag if Docker
// refuses the replacement. That fix was pulled by digest and can be removed
// by that digest after the tag moves.
func (e *Engine) tagCandidate(ctx context.Context, name, id string, pulled, keepOldOnError bool) error {
	old := e.candidateID(ctx, name)
	if !keepOldOnError && old != "" && old != id {
		// The old tag off by name first (never forced): an image it alone
		// named, with no digest reference to remove it by (one a pull by
		// tag outside the Store put on the app's tag, on the containerd
		// store; or a local build), goes with it when nothing uses it.
		// Moved by docker tag instead, it would be left with no name at all.
		if _, err := e.Run.Run(ctx, "docker", "image", "rm", candidateTag(name)); err != nil {
			e.checkLog("update check: %s's old candidate tag stays until it's moved (Docker refused to remove it)", name)
		}
	}
	if _, err := e.Run.Run(ctx, "docker", "tag", id, candidateTag(name)); err != nil {
		if pulled {
			e.removeIfUnused(ctx, id)
		}
		return fixedErr("its new image couldn't be tagged")
	}
	if old != "" && old != id {
		e.removeIfUnused(ctx, old)
	}
	return nil
}

// untagCandidate takes the entry's candidate tag off, by name, never forced,
// then removes the image it named (removeIfUnused) when nothing holds it.
func (e *Engine) untagCandidate(ctx context.Context, name string) {
	if id := e.dropCandidateTag(ctx, name); id != "" {
		e.removeIfUnused(ctx, id)
	}
}

// dropCandidateTag takes the entry's candidate tag off, by name, never
// forced, and says which image it named ("" when there was none, or the tag
// stays).
func (e *Engine) dropCandidateTag(ctx context.Context, name string) string {
	id := e.candidateID(ctx, name)
	if id == "" {
		return ""
	}
	if _, err := e.Run.Run(ctx, "docker", "image", "rm", candidateTag(name)); err != nil {
		e.checkLog("update check: %s's old candidate tag stays (Docker refused to remove it)", name)
		return ""
	}
	return id
}

// pinDigest is the digest a pinned reference names.
func pinDigest(ref string) string {
	if i := strings.LastIndex(ref, "@"); i >= 0 {
		return ref[i+1:]
	}
	return ""
}

// errImageGone is an image Docker doesn't have (or an id that isn't one).
var errImageGone = fixedErr("its image isn't there")

// hasDigest says whether image id is known by digest dg (one of its
// RepoDigests): errImageGone when Docker has no such image, another error
// when it can't be read. Only an answer read whole says yes.
func (e *Engine) hasDigest(ctx context.Context, id, dg string) (bool, error) {
	if !digestRE.MatchString(id) || !digestRE.MatchString(dg) {
		return false, errImageGone // not an image id (updates.json is root's, but checked all the same)
	}
	// Combined output: Docker says "No such image" on stderr.
	out, err := e.Run.Run(ctx, "docker", "image", "inspect", "--format", "{{json .RepoDigests}}", id)
	if err != nil {
		if strings.Contains(out, "No such") {
			return false, errImageGone
		}
		return false, fixedErr("its image couldn't be read")
	}
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "[") || l == "null" {
			var refs []string
			if err := json.Unmarshal([]byte(l), &refs); err != nil {
				break
			}
			for _, r := range refs {
				if strings.HasSuffix(r, "@"+dg) {
					return true, nil
				}
			}
			return false, nil
		}
	}
	return false, fixedErr("its image couldn't be read")
}

// removeIfUnused removes an image only when no tag names it and no container
// uses it (never forced): a candidate another replaced, or one untagged. It
// removes the image's digest references by name (repo@sha256:...), never the
// image by its id, and reads its tags again right before each: Docker
// refuses, without force, the last reference of an image a container uses,
// and on Docker's classic image store removing a reference never takes a
// tag. On the containerd image store (Docker 29's default for new installs),
// removing repo@sha256:D also removes every tag of that same repository that
// names the image (moby's getSameReferences): a tag another repository's,
// such as the Store's own candidate tag, stays, but one of the same
// repository added in the moment between that last read and the removal (a
// pull of the app's own tag landing on this very image) would go with it.
func (e *Engine) removeIfUnused(ctx context.Context, id string) {
	if !digestRE.MatchString(id) {
		return
	}
	// A stop mustn't leave a replaced image behind for good: the removal
	// runs on, briefly, past the check's cancelled context.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if n, err := e.tagCount(ctx, id); err != nil || n != 0 {
		return
	}
	// stdout alone: a CLI warning on stderr would read as a container.
	out, err := e.stdout(ctx, "docker", "ps", "-a", "-q", "--filter", "ancestor="+id)
	if err != nil || strings.TrimSpace(out) != "" {
		return
	}
	refs, err := e.repoDigests(ctx, id)
	if err != nil {
		return
	}
	// The Store pulls a candidate by digest in one repository, the entry's.
	// An image whose digest references span more than one was also pulled
	// under another name by someone else (LinuxServer's images carry the
	// same digests on docker.io, ghcr.io and lscr.io): that name isn't the
	// Store's to remove, so the image stays.
	repos := map[string]bool{}
	for _, ref := range refs {
		if strings.Contains(ref, "@sha256:") {
			repos[normRepo(repoOf(ref))] = true
		}
	}
	if len(repos) > 1 {
		e.checkLog("update check: an old candidate image stays (another name holds it too)")
		return
	}
	for _, ref := range refs {
		if !strings.Contains(ref, "@sha256:") {
			continue
		}
		if n, err := e.tagCount(ctx, id); err != nil || n != 0 {
			return // tagged since, or unreadable: it stays
		}
		if _, err := e.Run.Run(ctx, "docker", "image", "rm", ref); err != nil {
			e.checkLog("update check: an old candidate image stays (Docker refused to remove it)")
			return
		}
	}
}

// tagCount is how many tags name an image: its RepoTags but for digest
// references (repo@sha256:...), which the containerd image store lists
// there too (the classic store doesn't). Counted as RepoTags' length, an
// image the containerd store knows only by its digest would never read 0,
// and no old candidate would ever be removed there.
func (e *Engine) tagCount(ctx context.Context, id string) (int, error) {
	out, err := e.stdout(ctx, "docker", "image", "inspect", "--format", "{{json .RepoTags}}", id)
	if err != nil {
		return 0, err
	}
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "[") || l == "null" {
			var names []string
			if err := json.Unmarshal([]byte(l), &names); err != nil {
				break
			}
			n := 0
			for _, name := range names {
				if !strings.Contains(name, "@") {
					n++
				}
			}
			return n, nil
		}
	}
	return 0, fixedErr("its image couldn't be read")
}

func finalLine(s string) string {
	s = strings.TrimRight(s, "\n")
	if i := strings.LastIndex(s, "\n"); i >= 0 {
		return s[i+1:]
	}
	return s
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
			return e.idle(ctx, ent, s, prev, StateMissing)
		}
		cs = append(cs, c)
	}
	for _, c := range cs {
		if !c.Running {
			return e.idle(ctx, ent, s, prev, StateStopped)
		}
	}
	if ent.SelfUpdating {
		// Its VERSION alone (rule 9), for the list's note; unread, no note.
		if v, err := e.containerVersion(ctx, ent.Services[0]); err == nil && v != "docker" {
			s.Version = v
		}
	}
	if !ent.Own {
		if err := e.rootOnly(ent); err != nil {
			e.checkLog("update check: %s: %v", ent.Name, err)
			if errors.As(err, new(projectGone)) {
				return unreadable(fixedErr("its project folder or a compose file isn't there"))
			}
			s.State, s.Reason = StateNotRoots, ReasonNotRoots
			if errors.As(err, new(composeRefused)) {
				s.Reason = ReasonUncheckedFiles
			}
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
		// Never asked about: a candidate from before it was pinned goes
		// (rule 1, as for a current entry), its tag and then its image once
		// nothing holds it, but for an image the pin names (pinned to the
		// candidate's own digest, its containers not yet made again): that
		// image keeps its candidate tag and stays recorded, so the check that
		// replaces it, or rule 7's clean-up, removes it later. One that can't
		// be read keeps its tag, and the record when no other keeps it: the
		// tagged one's record wins, so an older recorded one that can't be
		// read is left in the image store, named by nothing of the Store's
		// (a known leak, rare: a read that fails then). Its failed-last-time mark
		// stays: the mark is the image's digest, so it still holds if the
		// entry is unpinned and the same image comes back (as its candidate,
		// or on its tag by a pull outside the Store).
		s.State, s.Candidate, s.Digest = StatePinned, "", ""
		tagged := e.candidateID(ctx, ent.Name)
		for i, old := range []string{tagged, prev.Candidate} {
			if old == "" || (i == 1 && old == tagged) {
				continue
			}
			isTag := old == tagged
			if old == cs[0].ID {
				if isTag {
					e.dropCandidateTag(ctx, ent.Name) // it runs: no candidate
				}
				continue
			}
			has, err := e.hasDigest(ctx, old, pinDigest(ref))
			if has && !isTag {
				// A recorded candidate the tag no longer names (a stop
				// between a tag's move and the list's write): kept only
				// under the candidate tag, so rule 7 still finds it; with
				// the tag on another image, it goes.
				if tagged != "" {
					has = false
				} else if _, terr := e.Run.Run(ctx, "docker", "tag", old, candidateTag(ent.Name)); terr != nil {
					has = false
				}
			}
			switch {
			case err == errImageGone:
			case err != nil:
				if s.Candidate == "" { // the tagged one's record wins
					s.Candidate, s.Digest = old, ""
					if old == prev.Candidate {
						s.Digest = prev.Digest
					}
				}
			case has:
				// Its registry digest stays the one it was recorded by (the
				// failed mark's), if any: the pin may name another digest of
				// the same image (a platform manifest's, on the classic store).
				s.Candidate, s.Digest = old, pinDigest(ref)
				if old == prev.Candidate && prev.Digest != "" {
					s.Digest = prev.Digest
				}
			case isTag:
				e.untagCandidate(ctx, ent.Name)
			default:
				e.removeIfUnused(ctx, old)
			}
		}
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
	// A reference change is any container made from another reference than
	// compose now names (a pair's second may differ from its first).
	refMoved := false
	for _, c := range cs {
		refMoved = refMoved || c.Image != ref
	}
	cand, digest, reason, keepMark, err := e.findCandidate(ctx, ent, ref, refMoved, cs[0], prev, room, &s)
	if err != nil {
		return unreadable(err)
	}
	// The candidate recorded last time, if it's neither this one nor the
	// running image, goes (rule 1, removeIfUnused) if nothing holds it now:
	// the tag may have moved on without its removal (a stop in between).
	// One that something holds now (a container, another tag or name, or
	// Docker's refusal), or that can't be read, stays in the image store, and
	// the record moves on without it (a known leak, rare).
	if prev.Candidate != "" && prev.Candidate != cand && prev.Candidate != cs[0].ID {
		defer e.removeIfUnused(ctx, prev.Candidate)
	}
	// A different multi-platform index may change only another OS. Keep
	// reference migrations and failed-image recovery on their existing paths.
	if !refMoved && !keepMark && cand != "" && cand != s.Running && s.Failed == "" {
		if m := e.sharedManifest(ctx, ent, s.Running, cand); m != "" {
			if cand == digest {
				s.EquivalentIndex, s.EquivalentManifest = digest, m
			}
			cand = ""
		}
	}
	if cand == "" || cand == cs[0].ID {
		e.untagCandidate(ctx, ent.Name)
		s.State, s.Failed, s.Candidate, s.Digest = StateCurrent, "", "", ""
		return s
	}
	s.Candidate, s.Digest = cand, digest
	s.State, s.Reason = StateUpdate, reason
	// The mark holds while the candidate is the image that failed, however
	// it was named: by its digest, or by its id when it had none (a tag a
	// pull outside the Store moved, then put back). Named by its id, it's
	// renamed by its digest once one is known. It also stays, with another
	// candidate, while the app's own tag names the image that failed (rule
	// 2's offer of a fix): the next check then offers the fix again, never
	// that image (PR #49's review).
	switch {
	case s.Failed == "" || s.Failed == s.candidateKey():
	case s.Failed == "id:"+s.Candidate:
		s.Failed = s.candidateKey()
	case keepMark:
	default:
		s.Failed = "" // another candidate since the one that failed
	}
	if s.Failed != "" && s.Failed == s.candidateKey() {
		s.State = StateFailed
	}
	s.TooBig = e.tooBig(ctx, ent)
	return s
}

// tooBig says whether a whole-folder entry's settings folder holds more than
// wholeLimit to copy, as its update's rule 4.1 would find (the same walk, its
// skips included), within rule 4.1's bound. Anything it can't tell (no
// folder, a link, too slow) is false: the update itself decides.
func (e *Engine) tooBig(ctx context.Context, ent UpdateEntry) bool {
	if !ent.Copies.Whole {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, updatePrecheck)
	defer cancel()
	for _, svc := range ent.Services {
		folder, err := e.settingsFolder(ctx, ent, svc)
		if err != nil {
			return false
		}
		fd, err := openDirNoLinks(folder)
		if err != nil {
			return false
		}
		_, _, err = listFiles(ctx, fd, ent.Copies, wholeLimit, false)
		syscall.Close(fd)
		if errors.Is(err, errTooBig) {
			return true
		}
	}
	return false
}

// idle is an entry that reads missing or stopped: Since says when a check
// first found it either way, and once that's over a week (updateKeep) its
// candidate goes, as rule 1 removes one (rule 7, step 1.2b; Ronnie, Dec 7:
// Plex's after stack remove plex). Its failed-last-time mark stays: it names
// the image, so it still holds if that image comes back.
func (e *Engine) idle(ctx context.Context, ent UpdateEntry, s, prev EntryState, state string) EntryState {
	s.State, s.Since = state, e.Now().UTC()
	if (prev.State == StateMissing || prev.State == StateStopped) && !prev.Since.IsZero() {
		s.Since = prev.Since
	}
	if e.Now().Sub(s.Since) <= updateKeep {
		return s
	}
	tagged := e.dropCandidateTag(ctx, ent.Name)
	if tagged != "" {
		e.removeIfUnused(ctx, tagged)
	}
	if s.Candidate != "" && s.Candidate != tagged {
		e.removeIfUnused(ctx, s.Candidate)
	}
	if tagged != "" || s.Candidate != "" {
		e.checkLog("update check: %s has read %s for over a week, so its candidate goes", ent.Name, state)
	}
	s.Candidate, s.Digest = "", ""
	return s
}

// runningManifest checks the manifest Docker actually used for every service.
// A pair can share an index ID but run different builds. Keep this optional
// inspect separate so a daemon without descriptors retains the ID comparison.
func (e *Engine) runningManifest(ctx context.Context, ent UpdateEntry, id string) string {
	var manifest string
	for _, svc := range ent.Services {
		out, err := e.stdout(ctx, "docker", "inspect", "--type", "container", "--format", runningManifestFormat, svc)
		fields := strings.Fields(out)
		if err != nil || len(fields) != 3 || fields[0] != "/"+svc || fields[1] != id || !digestRE.MatchString(fields[2]) || (manifest != "" && manifest != fields[2]) {
			return ""
		}
		manifest = fields[2]
	}
	return manifest
}

const runningManifestFormat = `{{.Name}} {{.Image}} {{with .ImageManifestDescriptor}}{{.Digest}}{{end}}`

// sharedManifest proves equality of runnable content, not of index IDs.
// Unknown metadata never suppresses an update.
func (e *Engine) sharedManifest(ctx context.Context, ent UpdateEntry, running, candidate string) string {
	if e.Reg != nil {
		if m := e.Reg.LocalManifest(ctx, candidate); digestRE.MatchString(m) && m == e.runningManifest(ctx, ent, running) {
			return m
		}
	}
	return ""
}

// findCandidate is the image an update would bring in ("" when the entry is
// current), tagged aurora-store/candidate:<name>, with its registry digest
// and why. The app's own tag never moves. keepMark says the app's own tag
// names the image that failed while the candidate is another (rule 2's offer
// of a fix): the entry's mark stays.
func (e *Engine) findCandidate(ctx context.Context, ent UpdateEntry, ref string, refMoved bool, c container, prev EntryState, room *pullRoom, next *EntryState) (id, digest, reason string, keepMark bool, err error) {
	var equivalentTag string
	if !refMoved {
		tagID, ok, err := e.imageID(ctx, ref)
		if err != nil {
			return "", "", "", false, err
		}
		// A pull outside the Store can advance the tag to an equivalent
		// index. Keep checking upstream, or this would hide future releases.
		if ok && tagID != c.ID && prev.Failed == "" && e.sharedManifest(ctx, ent, c.ID, tagID) != "" {
			equivalentTag = tagID
		} else if ok && tagID != c.ID {
			// Whether the tag names the image that failed is read before the
			// candidate tag moves: moved first, it would take the fix offered
			// last time off and remove it (PR #49's review).
			digest := ""
			if tagID == prev.Candidate {
				digest = prev.Digest // the same candidate, pulled onto the tag: its mark holds
			}
			if digestRE.MatchString(prev.Failed) && digest != prev.Failed {
				// The image that failed, put on the tag by a pull outside the
				// Store (after its candidate went, or recorded by another of
				// its digests): known by that digest, read whole, so its mark
				// holds. One whose digests can't be read leaves the entry
				// unreadable this time, mark and all, rather than guess.
				has, err := e.hasDigest(ctx, tagID, prev.Failed)
				if err != nil && err != errImageGone {
					return "", "", "", false, err
				}
				if has {
					digest = prev.Failed
				}
			}
			failedTag := prev.Failed == "id:"+tagID || (digest != "" && digest == prev.Failed)
			if failedTag {
				// The image that failed is back on the tag: the registry is
				// asked anyway (rule 2; Ronnie, Dec 7), so a fix upstream
				// is offered without anyone pulling again.
				id, dg, ok, doubt := e.fixedSinceFailed(ctx, ent, ref, c, tagID, digest, prev, room)
				if ok {
					return id, dg, ReasonNewImage, true, nil
				}
				if doubt != nil && prev.Candidate != "" && prev.Candidate != tagID && prev.Failed != prev.candidateKey() {
					// A check in doubt about a fix offered before (the
					// registry silent, a read or download that failed)
					// reads unreadable, as any entry's does, keeping the
					// offer, its tag and its mark as they were: never the
					// failed image offered again (PR #49's review).
					return "", "", "", false, doubt
				}
			}
			if err := e.tagCandidate(ctx, ent.Name, tagID, false, failedTag); err != nil {
				return "", "", "", false, err
			}
			return tagID, digest, ReasonTagMoved, false, nil
		}
	}
	if e.Reg == nil {
		return "", "", "", false, fixedErr("the engine has no way to ask the registry")
	}
	dg, err := e.Reg.Digest(ctx, ref)
	if err != nil || !digestRE.MatchString(dg) {
		return "", "", "", false, fixedErr("the registry didn't answer for its image")
	}
	if !refMoved {
		ds, err := e.repoDigests(ctx, c.ID)
		if err != nil {
			return "", "", "", false, err
		}
		found, match := digestMatch(ds, ref, dg)
		// A pull can leave the running index dangling. Only a proven same-build
		// tag can supply the missing repository identity in its place.
		if !found && equivalentTag != "" {
			ds, err = e.repoDigests(ctx, equivalentTag)
			if err != nil {
				return "", "", "", false, err
			}
			found, match = digestMatch(ds, ref, dg)
		}
		if !found {
			return "", "", "", false, fixedErr("its image has no registry digest for its repository, so it can't be compared")
		}
		if match {
			return "", "", "", false, nil
		}
	}
	// Reuse only a proven index for this exact reference and running
	// image. An immutable digest change always goes through normal selection.
	if !refMoved && prev.State == StateCurrent && prev.Failed == "" && prev.Ref == ref &&
		prev.Running == c.ID && prev.EquivalentIndex == dg && digestRE.MatchString(prev.EquivalentManifest) &&
		e.runningManifest(ctx, ent, c.ID) == prev.EquivalentManifest {
		next.EquivalentIndex, next.EquivalentManifest = dg, prev.EquivalentManifest
		return "", "", "", false, nil
	}
	reason = ReasonNewImage
	if refMoved {
		reason = ReasonRefMoved
	}
	// The candidate the last check downloaded, still under its tag, is this
	// digest's: no second download.
	if prev.Digest == dg && prev.Candidate != "" && prev.Candidate != c.ID && e.candidateID(ctx, ent.Name) == prev.Candidate {
		return prev.Candidate, dg, reason, false, nil
	}
	// An image already here under that digest (a reference change to the
	// image it runs, say) is read, not downloaded again.
	pull := repoOf(ref) + "@" + dg
	id, here, err := e.imageID(ctx, pull)
	if err != nil {
		return "", "", "", false, err
	}
	if !here {
		if !room.ok(ctx) {
			return "", "", "", false, fixedErr("not downloaded: " + room.why)
		}
		if _, err := e.Run.Run(ctx, "docker", "pull", "--quiet", pull); err != nil {
			return "", "", "", false, fixedErr("its new image couldn't be downloaded")
		}
	}
	// Once downloaded, it's read and tagged even if a stop comes now (30 s
	// at most): an untagged pull nothing records would stay on disk.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if !here {
		var ok bool
		id, ok, err = e.imageID(ctx, pull)
		if err != nil || !ok {
			return "", "", "", false, fixedErr("its new image couldn't be read after the download")
		}
	}
	if id == c.ID {
		return id, dg, "", false, nil // the same image after all: current
	}
	if err := e.tagCandidate(ctx, ent.Name, id, !here, false); err != nil {
		return "", "", "", false, err
	}
	return id, dg, reason, false, nil
}

// fixedSinceFailed is rule 2 for an entry whose tag names the image that
// failed (tagID, with digest failed when known): the image the registry names for ref
// when that's neither the failed image nor the one running (c), downloaded
// if it isn't here and tagged as the candidate. A no (ok false) is either
// the registry's answer (it names the failed image or the running one), or,
// with doubt set, a check that couldn't tell (the registry silent, the
// running image's digests, no room, a download or read that fails).
func (e *Engine) fixedSinceFailed(ctx context.Context, ent UpdateEntry, ref string, c container, tagID, failed string, prev EntryState, room *pullRoom) (id, digest string, ok bool, doubt error) {
	if e.Reg == nil {
		return "", "", false, fixedErr("the engine has no way to ask the registry")
	}
	dg, err := e.Reg.Digest(ctx, ref)
	if err != nil || !digestRE.MatchString(dg) {
		return "", "", false, fixedErr("the registry didn't answer for its image")
	}
	if dg == failed {
		return "", "", false, nil
	}
	ds, err := e.repoDigests(ctx, c.ID)
	if err != nil {
		return "", "", false, fixedErr("its running image couldn't be read")
	}
	if _, match := digestMatch(ds, ref, dg); match {
		return "", "", false, nil // the registry names what runs: nothing newer
	}
	if prev.Digest == dg && prev.Candidate != "" && prev.Candidate != c.ID && prev.Candidate != tagID && e.candidateID(ctx, ent.Name) == prev.Candidate {
		return prev.Candidate, dg, true, nil
	}
	pull := repoOf(ref) + "@" + dg
	id, here, err := e.imageID(ctx, pull)
	if err != nil {
		return "", "", false, fixedErr("its new image couldn't be read")
	}
	if !here {
		if !room.ok(ctx) {
			return "", "", false, fixedErr("not downloaded: " + room.why)
		}
		if _, err := e.Run.Run(ctx, "docker", "pull", "--quiet", pull); err != nil {
			return "", "", false, fixedErr("its new image couldn't be downloaded")
		}
	}
	// Once downloaded, it's read and tagged even if a stop comes now, as
	// findCandidate's is.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if !here {
		var found bool
		if id, found, err = e.imageID(ctx, pull); err != nil || !found {
			return "", "", false, fixedErr("its new image couldn't be read after the download")
		}
	}
	if id == c.ID || id == tagID {
		return "", "", false, nil // the running or the failed image, by another digest
	}
	if err := e.tagCandidate(ctx, ent.Name, id, !here, true); err != nil {
		return "", "", false, err
	}
	e.checkLog("update check: %s: the image that failed is on its tag again, and the registry names another", ent.Name)
	return id, dg, true, nil
}

var digestRE = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

// cleanUpdates is rule 7 after the nightly check: the candidates of entries
// gone from the list (an app removed), by tag name, never forced, and then
// what old update ops kept (cleanOldUpdates).
func (e *Engine) cleanUpdates(ctx context.Context) error {
	ents, err := e.Entries()
	if err != nil {
		return err
	}
	listed := map[string]bool{}
	for _, ent := range ents {
		listed[ent.Name] = true
	}
	out, err := e.stdout(ctx, "docker", "images", "--format", "{{.Tag}}", candidateRepo)
	if err != nil {
		return fixedErr("the engine's candidate images couldn't be listed")
	}
	for _, tag := range strings.Fields(out) {
		if !listed[tag] && catalogTagRE.MatchString(tag) {
			e.checkLog("update clean-up: %s is gone from the list, so its candidate goes", tag)
			e.untagCandidate(ctx, tag)
		}
	}
	return e.cleanOldUpdates(ctx)
}

// updateKeep is how long an update op's rollback image and database copies
// are kept (rule 7): a week for a manual rollback.
const updateKeep = 7 * 24 * time.Hour

// cleanOldUpdates is rule 7 for update ops that ended more than updateKeep
// ago, done or put back (never one running, rollback_failed or abandoned:
// its copies may be the only database from before the update): their
// rollback tags are taken off by name, never forced, each image a tag held
// goes as removeIfUnused says (no tags left, no container using it, its
// digest references in one repository, removed by name), and their database
// copies are removed from the journal. The op records when (Cleaned), so it
// runs once. Files a put-back set aside in an app's folder stay.
func (e *Engine) cleanOldUpdates(ctx context.Context) error {
	ops, err := e.ops()
	if err != nil {
		return err
	}
	for _, op := range ops {
		run := op.Update
		if op.Kind != "update" || run == nil || !run.Cleaned.IsZero() {
			continue
		}
		if op.State != "done" && op.State != "rolled_back" {
			continue
		}
		if op.Ended.IsZero() || e.Now().Sub(op.Ended) < updateKeep {
			continue
		}
		if ctx.Err() != nil {
			return nil // a stop: the next night goes on
		}
		kept := false
		for _, tag := range []string{run.Rollback, run.RefTag} {
			if !strings.HasPrefix(tag, rollbackRepo+":") {
				continue
			}
			id, ok, err := e.imageID(ctx, tag)
			if err != nil {
				kept = true
				continue
			}
			if !ok {
				continue
			}
			if _, err := e.Run.Run(ctx, "docker", "image", "rm", tag); err != nil {
				e.checkLog("update clean-up: %s's rollback tag stays (Docker refused to remove it)", op.App)
				kept = true
				continue
			}
			e.removeIfUnused(ctx, id)
		}
		if err := os.RemoveAll(filepath.Join(e.opDir(op.ID), "copies")); err != nil {
			e.checkLog("update clean-up: %s's database copies couldn't be removed", op.App)
			kept = true
		}
		if kept {
			continue // tried again the next night
		}
		run.Cleaned = e.Now().UTC()
		if err := e.save(op); err != nil {
			return err
		}
		e.checkLog("update clean-up: %s's rollback image and database copies from %s went, a week on", op.App, op.Ended.Format("Jan 2"))
	}
	return nil
}

var catalogTagRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
