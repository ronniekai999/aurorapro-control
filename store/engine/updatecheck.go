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
	return fmt.Sprintf("a check was asked for less than 15 minutes ago (Docker Hub's limits); try again in %s", e.Wait.Round(time.Minute))
}

func (e *Engine) checkLog(format string, args ...any) {
	if e.CheckLog != nil {
		e.CheckLog(fmt.Sprintf(format, args...))
	}
}

// CheckNow starts a check a person asked for (the page, Lumi or the command
// line): ErrBusy while an op or another check holds the engine's lock, an
// *ErrCheckSoon within 15 minutes of the last one asked for. It returns the
// check to run, which holds the lock until it ends (rule 1: the API runs it
// in the background, tracked so a stop waits for it).
func (e *Engine) CheckNow() (func(ctx context.Context), error) {
	if e.stopping() {
		return nil, errNotNow
	}
	if !e.mu.TryLock() {
		return nil, ErrBusy
	}
	now := e.Now()
	e.checks.mu.Lock()
	if !e.checks.asked.IsZero() && now.Sub(e.checks.asked) < checkNowEvery {
		wait := checkNowEvery - now.Sub(e.checks.asked)
		e.checks.mu.Unlock()
		e.mu.Unlock()
		return nil, &ErrCheckSoon{Wait: wait}
	}
	e.checks.asked, e.checks.started = now, now
	e.checks.mu.Unlock()
	return func(ctx context.Context) {
		defer e.mu.Unlock()
		defer e.endCheck()
		if err := e.check(ctx, "person"); err != nil {
			e.checkLog("update check: %v", err)
		}
	}, nil
}

// NightlyCheck is the scheduled check (rule 1): it waits for an op to end,
// then checks, then cleans up (rule 7).
func (e *Engine) NightlyCheck(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stopping() {
		return errNotNow
	}
	e.checks.mu.Lock()
	e.checks.started = e.Now()
	e.checks.mu.Unlock()
	defer e.endCheck()
	err := e.check(ctx, "schedule")
	if cerr := e.cleanUpdates(ctx); cerr != nil && err == nil {
		err = cerr
	}
	return err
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
	for _, ent := range ents {
		if e.stopping() {
			prev.Note = "the last check was cut short by the engine stopping"
			if err := e.writeUpdates(prev); err != nil {
				return err
			}
			return errNotNow
		}
		s := e.checkEntry(ctx, ent, before[ent.Name], room)
		e.checkLog("update check: %s: %s", ent.Name, s.State)
		u.Entries = append(u.Entries, s)
	}
	if room.short {
		u.Note = "under 10 GiB free on Docker's disk, so later entries weren't downloaded"
	}
	return e.writeUpdates(u)
}

// pullRoom checks Docker's disk before each pull, and once it's short
// skips the rest (rule 1).
type pullRoom struct {
	e     *Engine
	root  string
	short bool
}

func (p *pullRoom) ok(ctx context.Context) bool {
	if p.short {
		return false
	}
	if p.root == "" {
		out, err := p.e.Run.Run(ctx, "docker", "info", "--format", "{{.DockerRootDir}}")
		root := strings.TrimSpace(out)
		if err != nil || !filepath.IsAbs(root) {
			p.short = true // can't tell: don't fill an unknown disk
			return false
		}
		p.root = root
	}
	free, err := p.e.free(p.root)
	if err != nil || free < pullFloor {
		p.short = true
		return false
	}
	return true
}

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
		`{{json .Config.Image}} {{json .Image}} {{json .State.Running}} {{json (index .Config.Labels "com.docker.compose.config-hash")}}`, name)
	if err != nil {
		if strings.Contains(out, "No such") {
			return container{}, false, nil
		}
		return container{}, false, fixedErr("its container couldn't be read")
	}
	var c container
	dec := json.NewDecoder(strings.NewReader(out))
	for _, v := range []any{&c.Image, &c.ID, &c.Running, &c.Hash} {
		if err := dec.Decode(v); err != nil {
			return container{}, false, fixedErr("its container couldn't be read")
		}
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
		case fi.IsDir() != dir:
			return fmt.Errorf("%s isn't a %s", p, map[bool]string{true: "folder", false: "file"}[dir])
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
	return nil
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

// composeRef is the image reference compose gives a service. Compose's
// output is never logged or shown (rule 9: it can quote .env values); only
// a line that is a valid reference is read.
func (e *Engine) composeRef(ctx context.Context, ent UpdateEntry, svc string) (string, error) {
	out, err := e.Run.Run(ctx, "docker", ent.composeArgs("config", "--images", svc)...)
	if err != nil {
		return "", fixedErr("its compose files couldn't be read")
	}
	var refs []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); validRef(l) {
			refs = append(refs, l)
		}
	}
	if len(refs) != 1 {
		return "", fixedErr("its compose files don't name one image for it")
	}
	return refs[0], nil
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
	out, err := e.Run.Run(ctx, "docker", "image", "inspect", "--format", "{{.Id}}", ref)
	if err != nil {
		if strings.Contains(out, "No such") {
			return "", false, nil
		}
		return "", false, fixedErr("its image couldn't be read")
	}
	id := strings.TrimSpace(out)
	if !strings.HasPrefix(id, "sha256:") {
		return "", false, fixedErr("its image couldn't be read")
	}
	return id, true, nil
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

func (e *Engine) tagCandidate(ctx context.Context, name, id string) error {
	if _, err := e.Run.Run(ctx, "docker", "tag", id, candidateTag(name)); err != nil {
		return fixedErr("its new image couldn't be tagged")
	}
	return nil
}

// untagCandidate takes the entry's candidate tag off, by name, never forced:
// an image it was the last name of, and that no container uses, goes with it.
func (e *Engine) untagCandidate(ctx context.Context, name string) {
	if _, ok, err := e.imageID(ctx, candidateTag(name)); err != nil || !ok {
		return
	}
	if _, err := e.Run.Run(ctx, "docker", "image", "rm", candidateTag(name)); err != nil {
		e.checkLog("update check: %s's old candidate tag stays (Docker refused to remove it)", name)
	}
}

// removeIfUnused removes an image by its id only when no tag names it and no
// container uses it (never forced): a candidate another replaced.
func (e *Engine) removeIfUnused(ctx context.Context, id string) {
	if !strings.HasPrefix(id, "sha256:") {
		return
	}
	out, err := e.Run.Run(ctx, "docker", "image", "inspect", "--format", "{{len .RepoTags}}", id)
	if err != nil || strings.TrimSpace(out) != "0" {
		return
	}
	out, err = e.Run.Run(ctx, "docker", "ps", "-a", "-q", "--filter", "ancestor="+id)
	if err != nil || strings.TrimSpace(out) != "" {
		return
	}
	_, _ = e.Run.Run(ctx, "docker", "image", "rm", id)
}

// checkEntry is one entry's state (rule 2: the first that applies).
func (e *Engine) checkEntry(ctx context.Context, ent UpdateEntry, prev EntryState, room *pullRoom) EntryState {
	s := EntryState{Name: ent.Name, Group: ent.Group, Services: ent.Services, Failed: prev.Failed}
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
	cand, digest, reason, err := e.findCandidate(ctx, ent, ref, cs[0], room)
	if err != nil {
		return unreadable(err)
	}
	if cand == "" || cand == cs[0].ID {
		e.untagCandidate(ctx, ent.Name)
		if prev.Candidate != "" && prev.Candidate != cs[0].ID {
			e.removeIfUnused(ctx, prev.Candidate)
		}
		s.State, s.Failed = StateCurrent, ""
		return s
	}
	if prev.Candidate != "" && prev.Candidate != cand {
		e.removeIfUnused(ctx, prev.Candidate)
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
func (e *Engine) findCandidate(ctx context.Context, ent UpdateEntry, ref string, c container, room *pullRoom) (id, digest, reason string, err error) {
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
			return tagID, "", ReasonTagMoved, nil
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
	if !room.ok(ctx) {
		return "", "", "", fixedErr("not downloaded: under 10 GiB free on Docker's disk")
	}
	pull := repoOf(ref) + "@" + dg
	if _, err := e.Run.Run(ctx, "docker", "pull", "--quiet", pull); err != nil {
		return "", "", "", fixedErr("its new image couldn't be downloaded")
	}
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
	reason = ReasonNewImage
	if refMoved {
		reason = ReasonRefMoved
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
