package engine

// Container updates (plans/pending/container-updates.md), step 1.2: an update
// of one entry (rule 4), its put-back (rule 5), the dry-run guard (rule 3) and
// the probes (rule 8).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/render"
)

const (
	rollbackRepo = "aurora-store/rollback"
	// updatePrecheck bounds rule 4.1's checks together, so a write on the
	// proposer's socket answers inside its 30 s.
	updatePrecheck = 20 * time.Second
	// probeOnceTimeout bounds rule 4.1's one try of the app as it runs now.
	probeOnceTimeout = 10 * time.Second
	// runningFor is how long an entry with no published port must run
	// without a restart to count as answering (rule 8).
	runningFor = 60 * time.Second

	// An update's phases (rule 4.3), saved before each step's command runs.
	phaseTagged     = "tagged"
	phaseStopping   = "stopping"
	phaseCopying    = "copying"
	phaseRecreating = "recreating"
	phaseProbing    = "probing"

	// The first-update check also reads these completed steps.
	stepNewContainers = "made the new containers"
	stepNewAnswers    = "the new version answers"
)

// UpdateRun is an update op's record (Op.Update): what it set out to do and
// how far it got. The put-back reads it, with the containers' live state, and
// never which steps the journal marked done (rule 5).
type UpdateRun struct {
	// Entry is the entry as the list had it when the update began, so a
	// put-back after the list changed (an app removed) still knows its
	// project, services and probes.
	Entry UpdateEntry `json:"entry"`
	// Ref is the reference its compose files name: the candidate is tagged
	// onto it. Made is the reference its containers were made from; the two
	// differ for an update to another reference (rule 2's reference change).
	Ref  string `json:"ref"`
	Made string `json:"made"`
	// Running is the image its containers ran, kept under Rollback;
	// Candidate the image brought in, with its registry digest.
	Running   string `json:"running"`
	Candidate string `json:"candidate"`
	Digest    string `json:"digest,omitempty"`
	Rollback  string `json:"rollback"`
	// RefTag keeps what Ref named before the update, for a reference change
	// (rule 4.2); RefNamed says Ref named an image then (else the put-back
	// untags it).
	RefTag   string `json:"ref_tag,omitempty"`
	RefNamed bool   `json:"ref_named,omitempty"`
	// Phase is how far it got (rule 4.3), saved before each step's command.
	Phase string `json:"phase,omitempty"`
	// CopiesComplete is rule 4.6's: every copy written and synced.
	CopiesComplete bool `json:"copies_complete,omitempty"`
	// NewRan is rule 5.1's: a container was found made from the new image
	// before the update's own recreate, so the new version ran without
	// copies (kept for every later pass).
	NewRan bool `json:"new_ran,omitempty"`
	// UncopiedLeftStopped records that the last put-back confirmed no service
	// was left running after an uncopied image ran.
	UncopiedLeftStopped bool `json:"uncopied_left_stopped,omitempty"`
	// Failed is set when the new image failed its start or its probe: the
	// entry then reads failed last time once it's put back.
	Failed bool `json:"failed,omitempty"`
	// Reason is, for a put-back the entry should read `update` after, the
	// words it reads with (the guard's refusal, say).
	Reason string `json:"reason,omitempty"`
	// SelfVersion is, for an entry that updates itself (Plex on VERSION
	// latest or public), the version it reported before the update (rule
	// 4.1): what to pin VERSION to if the put-back fails on the version it
	// downloads on its own.
	SelfVersion string `json:"self_version,omitempty"`
	// Folders are each service's settings folder (rule 6), read at rule
	// 4.1; Copies what was copied of them, and Skipped what a whole copy
	// left out (links, sockets, FIFOs), for the op's page.
	Folders map[string]string `json:"folders,omitempty"`
	Copies  []CopiedFile      `json:"copies,omitempty"`
	Skipped []string          `json:"skipped,omitempty"`
	// Stopped is each container's State.FinishedAt once rule 4.6 stopped it.
	Stopped map[string]string `json:"stopped,omitempty"`
	// Containers is each service's container as rule 4.1 saw it: one made
	// again since (a stack update, or compose up from the moved tag, during
	// the guard) may have run the new version on its files, which are then
	// never copied as the old version's (rule 4.6).
	Containers map[string]string `json:"containers,omitempty"`
	// CaddyProject pins both the update and its put-back to Caddy's original
	// Compose project, even if a recreate leaves no container to inspect.
	CaddyProject string `json:"caddy_project,omitempty"`
	// Dirs are the folders the copied files are in, as they were.
	Dirs []CopiedDir `json:"dirs,omitempty"`
	// Restored is rule 5.1's: each container a restore was made for, by
	// service, with its id and State.FinishedAt after the restore.
	Restored map[string]RestoredContainer `json:"restored,omitempty"`
	// SetAside are the files a put-back renamed aside in the app's folder
	// ("<service>: <path>"), kept until someone removes them.
	SetAside []string `json:"set_aside,omitempty"`
	// Cleaned is when rule 7 took off its rollback tags and removed its
	// database copies, a week after it ended.
	Cleaned time.Time `json:"cleaned,omitzero"`
	// PageBefore is, for Tinyauth (step 1.3), what the Store page's check
	// said before the update: on, off or cant_tell.
	PageBefore string `json:"page_before,omitempty"`
}

// RestoredContainer is a container rule 5.1 restored the copies under.
type RestoredContainer struct {
	ID       string `json:"id"`
	Finished string `json:"finished"`
}

func rollbackTag(entry, op string) string { return rollbackRepo + ":" + entry + "-" + op }

// notAnsweringNow is rule 4.1's refusal of an app that doesn't answer its
// one try (the probe's own words follow it, in the error alone).
const notAnsweringNow = "it isn't answering now, so it isn't updated"

// errIDLike refuses an entry whose container name or image reference Docker
// could read as the start of an id (lowercase hex alone): for a name it
// doesn't find, docker stop, start, rm, image inspect and image rm (and
// compose's look for an image) fall back to an id that starts so, so a
// container or image missing at that moment would have another one stopped,
// removed or read in its place.
const errIDLike = fixedErr("its container's name or its image reference could be read by Docker as the start of another container's or image's id, so the Store doesn't update it")

// idLike says whether Docker could read s as an id or the start of one:
// lowercase hex alone, or after "sha256:" (ids are lowercase; a name or a
// reference with anything else, a "-", "." or "/", never reads as one).
func idLike(s string) bool { return idLikeRE.MatchString(s) }

var idLikeRE = regexp.MustCompile(`^(sha256:)?[0-9a-f]+$`)

// errSlowFolder refuses an update whose settings folders took past rule
// 4.1's bound to read.
const errSlowFolder = fixedErr("its settings folder took too long to read before anything was stopped (the checks have 20 seconds), so it isn't updated")

// errSettingsUnknown refuses an entry whose copies aren't known.
const errSettingsUnknown = fixedErr("what to copy before updating it isn't known, so the Store doesn't update it")

const errFirstUpdate = fixedErr("the first successful update must run on its own from the command line as root")

// Match newOp's folder names (including collisions) to avoid opening
// unrelated records and their potentially large copy lists on every poll.
var manualFirstEntries = []string{"caddy", "tinyauth", "wg-easy"}
var manualUpdateIDRE = regexp.MustCompile(`^[0-9]{8}T[0-9]{15}-update-(` + strings.Join(manualFirstEntries, "|") + `)(-[0-9]{1,4})?$`)

// pendingFirstUpdates removes entries only on proof of a successful
// individual root update in the journal.
// An unsaved ending counts once recover records it. A later failure doesn't
// undo a success, and missing or unreadable records prove nothing.
func (e *Engine) pendingFirstUpdates() map[string]bool {
	pending := make(map[string]bool)
	for _, name := range manualFirstEntries {
		pending[name] = true
	}
	dirs, err := os.ReadDir(e.journalDir())
	if err != nil {
		return pending
	}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		m := manualUpdateIDRE.FindStringSubmatch(d.Name())
		if m == nil || !pending[m[1]] {
			continue
		}
		name := m[1]
		op, ok, err := e.readOp(d.Name())
		if err != nil || !ok || op.ID != d.Name() || op.App != name || op.Kind != "update" ||
			op.State != "done" || op.By != Root || op.Run != "" || op.Error != "" || op.Apply != nil {
			continue
		}
		u := op.Update
		if u != nil && u.Entry.Name == name && op.completedFirstUpdate() &&
			!op.Started.IsZero() && !op.Ended.IsZero() && !op.Ended.Before(op.Started) &&
			slices.Equal(u.Entry.Services, []string{name}) && len(u.Containers) == 1 && u.Containers[name] != "" &&
			op.checkRecovery() == nil &&
			imageDigestRE.MatchString(u.Running) && imageDigestRE.MatchString(u.Candidate) && u.Running != u.Candidate {
			delete(pending, name)
		}
	}
	return pending
}

// phaseProbing is saved before the probes run. Only the successful steps
// at the end of an update prove that the new version passed its checks.
// A put-back, even one that succeeded, cannot supply that proof.
func (op *Op) completedFirstUpdate() bool {
	u := op.Update
	if u.Phase != phaseProbing || u.Failed || u.Reason != "" || u.NewRan || u.UncopiedLeftStopped ||
		u.Restored != nil || len(u.SetAside) != 0 || len(op.Left) != 0 || op.PuttingBack ||
		len(op.Undo) != 1 || op.Undo[0].Done {
		return false
	}
	want := []string{stepNewContainers, stepNewAnswers}
	if op.App == probeCaddy || op.App == probeTinyauth {
		want = append(want, stepGuardPassed)
	}
	if len(op.Steps) < len(want) {
		return false
	}
	previous := op.Started
	for i, step := range op.Steps[len(op.Steps)-len(want):] {
		if step.Name != want[i] || step.At.Before(previous) || step.At.After(op.Ended) {
			return false
		}
		previous = step.At
	}
	return true
}

// Use the name, never the group or flags in the saved scan.
func (e *Engine) firstUpdateRequired(name string) bool {
	return slices.Contains(manualFirstEntries, name) && e.pendingFirstUpdates()[name]
}

// Update applies the candidate the last check downloaded for entry name
// (rule 4). running and candidate are the image ids the caller showed: the
// update is refused when either has changed since, so a pull or a reinstall
// in between never has an older image applied over it.
func (e *Engine) Update(ctx context.Context, name, running, candidate string, by Who, started func(opID string)) (Op, error) {
	if err := by.Check(); err != nil {
		return Op{}, err
	}
	if !e.mu.TryLock() {
		return Op{}, ErrBusy
	}
	defer e.mu.Unlock()
	if err := e.ready(); err != nil {
		e.logRefusal("update "+clipID(name), err)
		return Op{}, err
	}
	op, err := e.updateLocked(ctx, name, running, candidate, by, "", started)
	if err != nil && op.ID == "" {
		e.logRefusal("update "+clipID(name), err)
	}
	return op, err
}

// logRefusal writes a refusal before anything changed to the engine's log,
// whole: the page shows only its fixed words (RefusalWords). Never who
// asked: by's name stays in the op's record alone.
func (e *Engine) logRefusal(what string, err error) {
	e.logf("", "%s: refused before anything changed: %v", what, err)
}

// updateLocked is Update with the lock held and ready() checked: an Update
// all run's (runID, its id) or one of its own ("").
func (e *Engine) updateLocked(ctx context.Context, name, running, candidate string, by Who, runID string, started func(opID string)) (Op, error) {
	if by.Via == "lumi" && slices.Contains(manualFirstEntries, name) {
		return Op{}, errLumiDenied // even after the first command-line update
	}
	if (runID != "" || by != Root) && e.firstUpdateRequired(name) {
		return Op{}, errFirstUpdate
	}
	run, err := e.updatePrecheck(ctx, name, running, candidate)
	if err != nil {
		return Op{}, err
	}
	if e.stopping() {
		return Op{}, errNotNow
	}
	op, err := e.newOp("update", name, catalog.Settings{}, by, func(op *Op) { op.Run = runID })
	if err != nil {
		return Op{}, fmt.Errorf("couldn't start the journal: %v", err)
	}
	op.Update, op.Run = run, runID
	run.Rollback = rollbackTag(name, op.ID)
	if err := e.save(op); err != nil {
		return *op, e.rollback(ctx, op, err)
	}
	if started != nil {
		started(op.ID)
	}
	e.logf(op.ID, "→ update %s (%s)", name, by.from())
	if err := e.update(ctx, op); err != nil {
		if errors.Is(err, errCrash) {
			return *op, err
		}
		return *op, e.rollback(ctx, op, err)
	}
	if gate := e.tinyauthGate(run.Entry); gate != nil {
		gate.Resume()
	}
	if err := e.setEntryAfter(op, StateCurrent); err != nil {
		e.logf(op.ID, "! the update list couldn't be written (%v); the next check reads it again", err)
	}
	e.logf(op.ID, "done: %s runs its new image", name)
	return *op, e.finish(op)
}

// updatePrecheck is rule 4.1, before anything changes and within
// updatePrecheck: a refusal journals nothing.
func (e *Engine) updatePrecheck(ctx context.Context, name, running, candidate string) (*UpdateRun, error) {
	bound := updatePrecheck
	if e.precheckFor > 0 {
		bound = e.precheckFor
	}
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	ent, ok, err := e.Entry(name)
	switch {
	case err != nil:
		return nil, err
	case !ok:
		return nil, fmt.Errorf("%s isn't on the Store's update list", clipID(name))
	case slices.ContainsFunc(ent.Services, idLike):
		// Before any docker command names one.
		return nil, errIDLike
	case ent.Settings == SettingsUnknown:
		return nil, errSettingsUnknown
	case plumbingKind(ent) == probeTinyauth && e.Gate == nil:
		return nil, errNoGate
	}
	u, err := e.readUpdates()
	if err != nil {
		return nil, fmt.Errorf("the update list can't be read: %v", err)
	}
	var st EntryState
	for _, s := range u.Entries {
		if s.Name == name {
			st = s
		}
	}
	switch {
	case st.State != StateUpdate && st.State != StateFailed:
		return nil, fixedErr("the last check found no update for it; check again")
	case st.Running != running || st.Candidate != candidate || running == "" || candidate == "":
		return nil, fixedErr("its images changed since the list was shown; check again")
	}
	var made, caddyProject string
	containers := map[string]string{}
	for i, svc := range ent.Services {
		c, ok, err := e.inspectContainer(ctx, svc)
		switch {
		case err != nil:
			return nil, err
		case !ok:
			return nil, fixedErr("its container isn't there")
		case !c.Running:
			return nil, fixedErr("its container isn't running (an update never starts one)")
		case c.ID != running:
			return nil, fixedErr("its images changed since the list was shown; check again")
		case i > 0 && c.Image != made:
			return nil, fixedErr("its containers were made from different image references")
		}
		made = c.Image
		// The container itself, so rule 4.6 can tell one made again since.
		lc, ok, err := e.live(ctx, svc)
		if err != nil {
			return nil, err
		}
		if !ok || lc.Image != running {
			return nil, fixedErr("its images changed since the list was shown; check again")
		}
		if plumbingKind(ent) == probeCaddy {
			if !lc.inProject(ent, svc, "") {
				return nil, fixedErr("Caddy's original container isn't from the entry's Compose project")
			}
			caddyProject = lc.Project
		}
		containers[svc] = lc.ID
	}
	if e.candidateID(ctx, name) != candidate {
		return nil, fixedErr("its images changed since the list was shown; check again")
	}
	if !ent.Own {
		if err := e.rootOnly(ent); err != nil {
			e.logf("", "update %s: %v", name, err)
			return nil, fixedErr(ReasonNotRoots)
		}
	}
	var ref string
	for i, svc := range ent.Services {
		r, err := e.composeRef(ctx, ent, svc)
		if err != nil {
			return nil, err
		}
		if i > 0 && r != ref {
			return nil, fixedErr("its services name different images")
		}
		ref = r
	}
	if pinned(ref) {
		return nil, fixedErr("its compose files pin it to a digest")
	}
	if pinned(made) {
		// A put-back tags the old image back onto the reference its
		// containers were made from, and Docker refuses a digest there.
		return nil, fixedErr("its containers were made from a digest-pinned reference; make them again from its compose files first")
	}
	if idLike(ref) || idLike(made) {
		return nil, errIDLike
	}
	if err := e.sameSettings(ctx, ent, made); err != nil {
		return nil, err
	}
	for _, svc := range ent.Services {
		if err := e.probeOnce(ctx, ent, svc); err != nil {
			return nil, fmt.Errorf("%s (%v)", notAnsweringNow, err)
		}
	}
	run := &UpdateRun{Entry: ent, Ref: ref, Made: made, Running: running, Candidate: candidate, Digest: st.Digest, Containers: containers, CaddyProject: caddyProject}
	if plumbingKind(ent) == probeTinyauth {
		// What the Store page's check says before the update (step 1.3): a
		// page on now and off after counts as a failure.
		run.PageBefore = e.Gate.CheckNow(ctx).word()
		if ctx.Err() != nil {
			return nil, fixedErr("the Store page's check didn't finish within the update's preflight time limit")
		}
	}
	for _, svc := range ent.Services {
		self, err := e.selfUpdating(ctx, ent, svc)
		if err != nil {
			return nil, err
		}
		if !self {
			continue
		}
		// Rule 4.1 for an entry that updates itself: the version it runs
		// now, recorded; refused when it reports none.
		v, err := e.selfVersion(ctx, ent, svc)
		if err != nil || v == "" {
			return nil, fixedErr("it reports no version while it updates itself, so it isn't updated")
		}
		run.SelfVersion = v
	}
	if !ent.Copies.empty() {
		// Rule 6's checks, once before anything stops: each settings folder,
		// what its row names (no link, nothing but plain files), a
		// filesystem that renames without replacing, and room, all within
		// the bound (a large whole folder's walk included).
		var k disks
		var total int64
		run.Folders = map[string]string{}
		seen := map[string]bool{}
		for _, svc := range ent.Services {
			folder, err := e.settingsFolder(ctx, ent, svc)
			if err != nil {
				return nil, err
			}
			if seen[folder] {
				return nil, fixedErr("its containers share one settings folder")
			}
			fk, n, err := checkFolder(ctx, folder, ent.Copies)
			if err != nil {
				return nil, err
			}
			k.merge(fk)
			total += n
			seen[folder], run.Folders[svc] = true, folder
		}
		if ctx.Err() != nil {
			return nil, errSlowFolder
		}
		if err := e.room(total, k); err != nil {
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, errSlowFolder
		}
	}
	return run, nil
}

// checkFolder is rule 4.1's look at one settings folder: what its row lists
// (refused at a link or anything but a plain file), its total, each listed
// file on the filesystem of the folder it's in (for room), and that each
// such filesystem renames without replacing: the folder itself, and any
// other a listed file's folder is on (a mount inside it), checked in that
// folder, where a restore renames. Once ctx is done (rule 4.1's bound), it
// stops (errSlowFolder).
func checkFolder(ctx context.Context, folder string, row CopyRow) (disks, int64, error) {
	fd, err := openDirNoLinks(folder)
	if err != nil {
		if errors.Is(err, errNotPlain) {
			return disks{}, 0, errNotPlain
		}
		return disks{}, 0, fixedErr("its settings folder can't be opened")
	}
	defer syscall.Close(fd)
	files, _, err := listCopies(ctx, fd, row)
	if err != nil {
		return disks{}, 0, err
	}
	checked := map[uint64]bool{}
	devs, err := folderDevs(ctx, fd, files, func(dfd int, dev uint64) error {
		if checked[dev] {
			return nil
		}
		checked[dev] = true
		return renameCheck(dfd)
	})
	if err != nil {
		return disks{}, 0, err
	}
	var k disks
	filesOnDisks(folder, files, devs, &k)
	return k, totalOf(files), nil
}

// sameSettings is rule 3: each service's settings hash, with its image set to
// made, equals its container's label.
func (e *Engine) sameSettings(ctx context.Context, ent UpdateEntry, made string) error {
	for _, svc := range ent.Services {
		c, ok, err := e.inspectContainer(ctx, svc)
		if err != nil {
			return err
		}
		if !ok {
			return fixedErr("its container isn't there")
		}
		h, err := e.settingsHash(ctx, ent, svc, made)
		if err != nil {
			return err
		}
		if h != c.Hash {
			return fixedErr("its settings changed since its container was made; apply them on the server first (aurora-store updates apply-settings " + ent.Name + ")")
		}
	}
	return nil
}

// update is rule 4.2 on, with the lock held and the op journaled.
func (e *Engine) update(ctx context.Context, op *Op) error {
	run := op.Update
	ent := run.Entry
	// 4.2: the running image kept under the op's own tag, and, for a
	// reference change, what that reference names now.
	if _, err := e.Run.Run(ctx, "docker", "tag", run.Running, run.Rollback); err != nil {
		return fixedErr("its running image couldn't be tagged to keep it")
	}
	if run.Ref != run.Made {
		id, ok, err := e.imageID(ctx, run.Ref)
		if err != nil {
			return err
		}
		if ok {
			run.RefTag, run.RefNamed = run.Rollback+"-ref", true
			if _, err := e.Run.Run(ctx, "docker", "tag", id, run.RefTag); err != nil {
				return fixedErr("its new reference's image couldn't be tagged to keep it")
			}
		}
	}
	if err := e.step(op, "kept the running image"); err != nil {
		return err
	}
	if run.SelfVersion != "" {
		// The plan's Plex paragraph: what to pin VERSION to if the version it
		// downloads on its own is what fails, shown on the op's page and by
		// aurora-store status <op>.
		if err := e.step(op, "it updates itself at every start; before the update it ran version "+run.SelfVersion); err != nil {
			return err
		}
	}
	// 4.3: the one undo, then the candidate onto the app's own reference.
	if err := e.push(op, Undo{Kind: "put_back", App: op.App}); err != nil {
		return err
	}
	if err := e.setPhase(op, phaseTagged); err != nil {
		return err
	}
	if gate := e.tinyauthGate(ent); gate != nil {
		gate.Suspend()
	}
	if _, err := e.Run.Run(ctx, "docker", "tag", run.Candidate, run.Ref); err != nil {
		return fixedErr("its new image couldn't be tagged onto its reference")
	}
	if err := e.step(op, "tagged the new image"); err != nil {
		return err
	}
	// 4.4: the dry-run guard.
	if err := e.dryRunGuard(ctx, ent, ent.Services, "", guardUpdate); err != nil {
		run.Reason = err.Error()
		return err
	}
	if err := e.step(op, "compose's dry run shows only this entry's containers recreated"); err != nil {
		return err
	}
	// 4.5: Caddy's config, validated with the new image while the old Caddy
	// runs.
	var caddy *ApplyRun
	if plumbingKind(ent) == probeCaddy {
		plan, err := e.caddyRecreatePlan(ctx, run)
		if err != nil {
			run.Reason = err.Error()
			return err
		}
		caddy = plan
		if err := e.validateCaddy(ctx, op); err != nil {
			return err
		}
	}
	// 4.6: stop, copy, and check nothing started it meanwhile.
	if !ent.Copies.empty() {
		if err := e.copyDatabases(ctx, op); err != nil {
			return err
		}
	}
	// 4.7: recreate, never once the engine is stopping (a stop during the
	// last copy or the checks after it).
	if e.stopping() {
		return errStopping
	}
	if err := e.setPhase(op, phaseRecreating); err != nil {
		return err
	}
	if caddy != nil {
		if err := e.makeAndStartApplied(ctx, caddy); err != nil {
			run.Failed = errors.Is(err, errStartApplied)
			if run.Failed {
				return fixedErr("the validated Caddy container couldn't be started")
			}
			run.Reason = err.Error()
			return err
		}
	} else if err := e.composeUp(ctx, ent, ent.Services, ""); err != nil {
		run.Failed = true
		return fixedErr("its new containers couldn't be made")
	}
	// Each made from the candidate: a pull or tag outside the Store between
	// 4.3 and the recreate could have moved the reference compose read.
	for _, svc := range ent.Services {
		c, ok, err := e.live(ctx, svc)
		if err != nil {
			return err
		}
		if !ok || c.Image != run.Candidate {
			return fixedErr(svc + "'s new container wasn't made from the update's image (its reference moved meanwhile)")
		}
	}
	if err := e.step(op, stepNewContainers); err != nil {
		return err
	}
	// 4.8: wait for the probe.
	if err := e.setPhase(op, phaseProbing); err != nil {
		return err
	}
	for _, svc := range ent.Services {
		e.logf(op.ID, "→ waiting for %s to answer (the Store waits up to %s)", svc, waitWords(e.HealthTimeout))
		if err := e.waitEntry(ctx, ent, svc); err != nil {
			if !errors.Is(err, errStopping) {
				run.Failed = true
			}
			return fmt.Errorf("%s: %v", svc, err)
		}
	}
	if err := e.step(op, stepNewAnswers); err != nil {
		return err
	}
	// Caddy and Tinyauth: the guard checks, and Tinyauth's page check.
	return e.plumbingAfter(ctx, op)
}

// setPhase saves how far the update got, before the step's command runs.
func (e *Engine) setPhase(op *Op, phase string) error {
	if e.crash != nil && e.crash("phase "+phase) {
		return errCrash
	}
	op.Update.Phase = phase
	return e.save(op)
}

// ---- the dry-run guard (rule 3) ----

// The lines compose prints for a dry run, pinned for the compose version CI
// and the server run (5.8.1, Dec 6: no TTY, a space first and last, and no
// "DRY-RUN MODE" prefix). Any other line refuses.
var dryLineRE = regexp.MustCompile(`^ Container ([A-Za-z0-9][A-Za-z0-9_.-]*) (Running|Recreate|Recreated|Creating|Created|Starting|Started) $`)

// What a dry run may show for each container: an update's recreates it; a
// put-back's may also make a missing one, start a stopped one, or leave an
// up-to-date one running.
type guardKind int

// apply-settings' (step 1.2b) recreates a container whose settings changed
// and, for a pair, leaves the other running; its settings_up is a put-back's.
const (
	guardUpdate guardKind = iota
	guardPutBack
	guardApply
)

var guardVerbs = map[guardKind]map[string]bool{
	guardUpdate:  {"Recreate": true, "Recreated": true, "Starting": true, "Started": true},
	guardPutBack: {"Recreate": true, "Recreated": true, "Creating": true, "Created": true, "Starting": true, "Started": true, "Running": true},
	guardApply:   {"Recreate": true, "Recreated": true, "Starting": true, "Started": true, "Running": true},
}

// errGuard is the dry-run guard's refusal, in fixed words.
const errGuard = fixedErr("compose's dry run showed something besides this entry's own containers, so nothing was run")

// pinnedCompose is the compose version dryLineRE's lines were pinned for (and
// halfMade's temporary names measured on). The guard asks compose's version
// before its dry run and refuses any other, so after an upgrade on the server
// every update, and every compose a put-back runs, is refused until a reviewed
// change pins that version's lines (rule 3).
const pinnedCompose = "5.8.1"

const errComposeVersion = fixedErr("this server's docker compose isn't 5.8.1, the version the Store's dry-run guard was checked with, so nothing was run; a reviewed change must pin the new version's lines first")

func (e *Engine) verifyComposeVersion(ctx context.Context) error {
	if v, err := e.stdout(ctx, "docker", "compose", "version", "--short"); err != nil || strings.TrimSpace(v) != pinnedCompose {
		return errComposeVersion
	}
	return nil
}

// dryRunGuard runs compose's dry run of up -d --no-deps for svcs (with the
// scratch override naming image, when image isn't "") and refuses unless
// every line is one pinned for kind, naming only svcs' containers, and every
// one of them is named. Compose's output is never logged (rule 9).
func (e *Engine) dryRunGuard(ctx context.Context, ent UpdateEntry, svcs []string, image string, kind guardKind) error {
	if err := e.verifyComposeVersion(ctx); err != nil {
		return err
	}
	args := ent.composeArgs()
	if image != "" {
		scratch, err := e.scratchOverride(ent, svcs, image)
		if err != nil {
			return err
		}
		defer os.Remove(scratch)
		args = append(args, "-f", scratch)
	}
	args = append(append(append(args, "up", "-d", "--no-deps", "--dry-run"), svcs...), pullNever)
	out, err := e.Run.Run(ctx, "docker", args...)
	if err != nil {
		return errGuard
	}
	want := map[string]bool{}
	for _, s := range svcs {
		want[s] = true
	}
	seen := map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		m := dryLineRE.FindStringSubmatch(l)
		if m == nil || !want[m[1]] || !guardVerbs[kind][m[2]] {
			return errGuard
		}
		seen[m[1]] = true
	}
	for _, s := range svcs {
		if !seen[s] {
			return errGuard
		}
	}
	return nil
}

// scratchOverride writes a compose override in the engine's own folder naming
// image for svcs (never a project's own files: the Always/Never list).
func (e *Engine) scratchOverride(ent UpdateEntry, svcs []string, image string) (string, error) {
	if !validRef(image) {
		return "", fixedErr("its image reference can't be read")
	}
	dir := filepath.Join(e.StateDir, updateScratchDirN)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("services:\n")
	for _, s := range svcs {
		fmt.Fprintf(&b, "  %s:\n    image: %s\n", s, strconv.Quote(image))
	}
	p := filepath.Join(dir, "compose-"+ent.Name+".yaml")
	return p, writeAtomic(p, []byte(b.String()), 0o600)
}

// ---- probes (rule 8) ----

// AddrProber asks an app on the address Docker publishes its port at: the
// arrs and SABnzbd publish on ADMIN_BIND, not 127.0.0.1 (rule 8).
type AddrProber interface {
	HealthAt(ctx context.Context, addr, path string) error
}

// probeOnce is rule 4.1's one try, of at most probeOnceTimeout and without
// FirstLogin.Made.
func (e *Engine) probeOnce(ctx context.Context, ent UpdateEntry, svc string) error {
	ctx, cancel := context.WithTimeout(ctx, probeOnceTimeout)
	defer cancel()
	p := ent.Probes[svc]
	switch p.Kind {
	case "store":
		a, err := e.entryApp(ent)
		if err != nil {
			return err
		}
		return e.healthCheck(a)(ctx)
	case "http":
		addr, ok, err := e.published(ctx, svc, p.Port)
		if err != nil {
			return err
		}
		if !ok {
			return e.runningNow(ctx, svc)
		}
		return e.healthAt(ctx, addr, p.Path)
	case "running":
		return e.runningNow(ctx, svc)
	case probeFront:
		addr, ok, err := e.published(ctx, svc, p.Port)
		if err != nil {
			return err
		}
		if !ok {
			return e.runningNow(ctx, svc)
		}
		return e.frontAt(ctx, addr)
	case probeCaddy:
		// Rule 4.1 for Caddy: Tinyauth answering, the tile's route, and the
		// guarded paths, as its update will be judged.
		return e.guardChecks(ctx, probeCaddy)
	case probeTinyauth:
		return e.healthAt(ctx, render.TinyauthAddr, p.Path)
	}
	return errNoProbe
}

func (e *Engine) frontAt(ctx context.Context, addr string) error {
	fp, ok := e.Probe.(FrontProber)
	if !ok {
		return fixedErr("its front page can't be asked on its published address")
	}
	return fp.FrontPageAt(ctx, addr)
}

// summaryAnswers is Caddy's probe: the Store tile's route answers through it.
func (e *Engine) summaryAnswers(ctx context.Context) error {
	rp, ok := e.Probe.(RouteProber)
	if !ok {
		return fixedErr("Caddy's routes can't be asked")
	}
	st, err := e.stack()
	if err != nil {
		return fixedErr("the stack's domain couldn't be read")
	}
	return rp.Answers(ctx, storeHost(st.Domain), summaryPath)
}

// entryApp is a Store app's catalog entry (or its draft's), for its probe.
func (e *Engine) entryApp(ent UpdateEntry) (catalog.App, error) {
	f, ok, err := e.Lookup(ent.Name)
	if err != nil || !ok || f.App.ID == "" {
		return catalog.App{}, fixedErr("its catalog entry can't be read, so it can't be asked")
	}
	return f.App, nil
}

func (e *Engine) healthAt(ctx context.Context, addr, path string) error {
	ap, ok := e.Probe.(AddrProber)
	if !ok {
		return fixedErr("it can't be asked on its published address")
	}
	return ap.HealthAt(ctx, addr, path)
}

// runningNow says the container runs (a probe for one with no published port,
// tried once).
func (e *Engine) runningNow(ctx context.Context, svc string) error {
	_, status, _, ok := e.containerState(ctx, svc)
	if !ok || status != "running" {
		return fixedErr("its container isn't running")
	}
	return nil
}

// published is the host address Docker publishes the container's port at
// (0.0.0.0 read as 127.0.0.1); ok is false when it publishes none.
func (e *Engine) published(ctx context.Context, svc string, port int) (string, bool, error) {
	out, err := e.stdout(ctx, "docker", "inspect", "--type", "container", "--format", "{{json .NetworkSettings.Ports}}", svc)
	if err != nil {
		return "", false, fixedErr("its container couldn't be read")
	}
	var ports map[string][]struct {
		HostIP   string `json:"HostIp"`
		HostPort string `json:"HostPort"`
	}
	line := strings.TrimSpace(out)
	if i := strings.LastIndex(line, "\n"); i >= 0 {
		line = line[i+1:]
	}
	if err := json.Unmarshal([]byte(line), &ports); err != nil {
		return "", false, fixedErr("its container couldn't be read")
	}
	for _, b := range ports[strconv.Itoa(port)+"/tcp"] {
		hp, err := strconv.Atoi(b.HostPort)
		if err != nil || hp <= 0 || hp > 65535 {
			continue
		}
		host := b.HostIP
		switch host {
		case "", "0.0.0.0":
			host = "127.0.0.1"
		case "::":
			host = "::1"
		}
		if net.ParseIP(host) == nil {
			continue
		}
		return net.JoinHostPort(host, b.HostPort), true, nil
	}
	return "", false, nil
}

// waitEntry waits for one service's probe (rule 8) through waitFor: up to
// HealthTimeout, ending early when its container exits, dies or restarts
// crashLoop times. A Store app with FirstLogin.Made also runs that once its
// health check passes, as an install does.
func (e *Engine) waitEntry(ctx context.Context, ent UpdateEntry, svc string) error {
	p := ent.Probes[svc]
	var probe func(context.Context) error
	var app catalog.App
	switch p.Kind {
	case "store":
		a, err := e.entryApp(ent)
		if err != nil {
			return err
		}
		app, probe = a, e.healthCheck(a)
	case "http":
		probe = func(c context.Context) error {
			addr, ok, err := e.published(c, svc, p.Port)
			if err != nil {
				return err
			}
			if !ok {
				return e.ranFor(c, svc)
			}
			return e.healthAt(c, addr, p.Path)
		}
	case "running":
		probe = func(c context.Context) error { return e.ranFor(c, svc) }
	case probeFront:
		probe = func(c context.Context) error {
			addr, ok, err := e.published(c, svc, p.Port)
			if err != nil {
				return err
			}
			if !ok {
				return e.ranFor(c, svc)
			}
			return e.frontAt(c, addr)
		}
	case probeCaddy:
		// The summary route alone: an update's guard checks come after
		// (plumbingAfter), and a put-back's probe is this alone, so a
		// Tinyauth outage never turns it rollback_failed.
		probe = e.summaryAnswers
	case probeTinyauth:
		// Its health path alone, for the same reason.
		probe = func(c context.Context) error { return e.healthAt(c, render.TinyauthAddr, p.Path) }
	default:
		return errNoProbe
	}
	e.ranSince = map[string]time.Time{}
	if err := e.waitFor(ctx, svc, probe); err != nil {
		return err
	}
	if app.FirstLogin != nil && app.FirstLogin.Made != nil {
		// Rule 8: LinuxServer's start answers its health path even after a
		// failed migration, so its database must be there and the app's own
		// check must pass, as an install's first start must.
		st, err := e.stack()
		if err != nil {
			return err
		}
		if !e.hasDatabase(app, st) {
			return e.noDatabase(app, st)
		}
		return e.adminMade(ctx, app)
	}
	return nil
}

// ranFor answers once the container has run, without a restart, for
// RunningFor since the wait first saw it running.
func (e *Engine) ranFor(ctx context.Context, svc string) error {
	run, ok := e.runOf(ctx, svc)
	if !ok {
		// Every run it was seen in: a container started again runs from now.
		for k := range e.ranSince {
			if strings.HasPrefix(k, svc+"#") {
				delete(e.ranSince, k)
			}
		}
		return fixedErr("its container isn't running")
	}
	key := svc + "#" + run
	first, seen := e.ranSince[key]
	if !seen {
		e.ranSince[key] = e.Now()
		return fixedErr("it hasn't run long enough yet")
	}
	need := e.RunningFor
	if need == 0 {
		need = runningFor
	}
	if e.Now().Sub(first) < need {
		return fixedErr("it hasn't run long enough yet")
	}
	return nil
}

// runFormat reads which run of a container is under way, with its name.
const runFormat = `{{json .Name}} {{.RestartCount}} {{json .State.Status}} {{json .State.StartedAt}}`

// runOf is which run of svc's container is under way: its restart count and
// when it last started, since a docker restart or docker start by hand resets
// the count (Docker counts only its restart policy's restarts) and so can't
// tell a restart between two looks on its own. ok is false when it isn't
// running, can't be read, or the answer is another container's (docker
// inspect falls back to the start of an id for a name that isn't there).
func (e *Engine) runOf(ctx context.Context, svc string) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, stateTimeout)
	defer cancel()
	out, err := e.Run.Run(ctx, "docker", "inspect", "--type", "container", "--format", runFormat, svc)
	if err != nil {
		return "", false
	}
	line := ""
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, `"/`) {
			line = l
		}
	}
	var name, status, started string
	var restarts int
	dec := json.NewDecoder(strings.NewReader(line))
	for _, v := range []any{&name, &restarts, &status, &started} {
		if err := dec.Decode(v); err != nil {
			return "", false
		}
	}
	if name != "/"+svc || status != "running" || started == "" || restarts < 0 {
		return "", false
	}
	return strconv.Itoa(restarts) + "@" + started, true
}

// VersionProber asks Plex's /identity which version it runs (rule 4.1).
type VersionProber interface {
	PlexVersion(ctx context.Context, addr string) (string, error)
}

// selfVersion is the version an entry that updates itself reports now.
func (e *Engine) selfVersion(ctx context.Context, ent UpdateEntry, svc string) (string, error) {
	vp, ok := e.Probe.(VersionProber)
	if !ok {
		return "", fixedErr("its version can't be asked")
	}
	addr, ok, err := e.published(ctx, svc, ent.Probes[svc].Port)
	if err != nil || !ok {
		return "", fixedErr("its version can't be asked")
	}
	v, err := vp.PlexVersion(ctx, addr)
	if err != nil || !versionRE.MatchString(v) {
		return "", fixedErr("its version can't be read")
	}
	return v, nil
}

// ---- the list after an op ----

// setEntryAfter rewrites the entry in updates.json once an op on it ends
// (rule 2): done, it reads current and runs its candidate; put back, it reads
// as rule 5 says, still running its old image.
func (e *Engine) setEntryAfter(op *Op, state string) error {
	run := op.Update
	u, err := e.readUpdates()
	if err != nil {
		return err
	}
	for i := range u.Entries {
		s := &u.Entries[i]
		if s.Name != op.App {
			continue
		}
		dates := map[string]time.Time{s.Running: s.RunningCreated, s.Candidate: s.CandidateCreated}
		versions := map[string]string{s.Running: s.RunningImageVersion, s.Candidate: s.CandidateImageVersion}
		delete(versions, "")
		switch state {
		case StateCurrent:
			s.State, s.Reason, s.Running = StateCurrent, "", run.Candidate
			s.Candidate, s.Digest, s.Failed = "", "", ""
		case StateFailed:
			// The check's reason stays (what the candidate is), as the check
			// leaves it on an entry that failed last time.
			s.State, s.Running = StateFailed, run.Running
			s.Candidate, s.Digest = run.Candidate, run.Digest
			s.Failed = s.candidateKey()
		default:
			// Put back for something other than the image (the guard, a
			// crash, a stop): the check's reason stays unless the put-back
			// has its own, and a candidate that failed before still reads
			// failed last time (a Try again refused by the guard, say), as
			// the next check would read it.
			// The candidate as the op had it: an engine killed after the
			// list read current, before the op was saved done, is put back
			// at the next start (PR #47's review).
			s.State, s.Running = StateUpdate, run.Running
			s.Candidate, s.Digest = run.Candidate, run.Digest
			if run.Reason != "" {
				s.Reason = run.Reason
			}
			if s.Failed != "" && s.Failed == s.candidateKey() {
				s.State = StateFailed
			}
		}
		s.RunningCreated, s.CandidateCreated = dates[s.Running], dates[s.Candidate]
		s.RunningImageVersion, s.CandidateImageVersion = versions[s.Running], versions[s.Candidate]
		return e.writeUpdates(u)
	}
	return nil
}

// copyDatabases is rule 4.6: stop the containers, check the folders and
// room again, stream and sync every copy, check each container is still
// stopped with the FinishedAt it stopped with (nothing started it mid-copy),
// check a restore would fit, and only then record copies_complete. A
// refusal here is put back, which restores nothing, and the entry reads
// update (nothing was wrong with the image).
func (e *Engine) copyDatabases(ctx context.Context, op *Op) error {
	run := op.Update
	ent := run.Entry
	if err := e.setPhase(op, phaseStopping); err != nil {
		return err
	}
	if _, err := e.Run.Run(ctx, "docker", append([]string{"stop"}, ent.Services...)...); err != nil {
		return fixedErr("its containers couldn't be stopped")
	}
	run.Stopped = map[string]string{}
	for _, svc := range ent.Services {
		c, ok, err := e.live(ctx, svc)
		if err != nil {
			return err
		}
		switch {
		case !ok || c.ID != run.Containers[svc] || c.Image != run.Running:
			// Made again since rule 4.1: its files may be the new version's
			// by now, so nothing is copied, and the put-back sees new_ran.
			return fixedErr("its container was made again since the update began, so nothing was copied")
		case c.Running:
			return fixedErr("its container was started again as it was stopped")
		}
		run.Stopped[svc] = c.Finished
	}
	if err := e.setPhase(op, phaseCopying); err != nil {
		return err
	}
	// Each listed file on the filesystem of the folder it's in, for room now
	// and for a restore once the copies are written.
	var k disks
	var total int64
	lists := map[string][]listed{}
	for _, svc := range ent.Services {
		folder, err := e.settingsFolder(ctx, ent, svc)
		if err != nil {
			return err
		}
		if folder != run.Folders[svc] {
			return fixedErr("its settings folder isn't the one it had when the update began")
		}
		fd, err := openDirNoLinks(folder)
		if err != nil {
			return err
		}
		// No bound here: rule 4.1's is for a refusal before anything stops.
		files, skipped, err := listCopies(context.Background(), fd, ent.Copies)
		if err != nil {
			syscall.Close(fd)
			return err
		}
		dirs, err := dirsOf(fd, svc, files)
		var devs map[string]uint64
		if err == nil {
			devs, err = folderDevs(context.Background(), fd, files, nil)
		}
		syscall.Close(fd)
		if err != nil {
			return err
		}
		filesOnDisks(folder, files, devs, &k)
		run.Dirs = append(run.Dirs, dirs...)
		lists[svc] = files
		total += totalOf(files)
		for _, s := range skipped {
			run.Skipped = append(run.Skipped, svc+": "+s)
		}
	}
	if err := e.room(total, k); err != nil {
		return err
	}
	run.Copies = nil
	for _, svc := range ent.Services {
		fd, err := openDirNoLinks(run.Folders[svc])
		if err != nil {
			return err
		}
		for _, f := range lists[svc] {
			if e.stopping() {
				syscall.Close(fd)
				return errStopping
			}
			c, err := e.copyOut(op, svc, fd, f.rel)
			if err != nil {
				syscall.Close(fd)
				if errors.Is(err, errNotPlain) {
					return errNotPlain
				}
				return fmt.Errorf("%s couldn't be copied: %v", f.rel, err)
			}
			run.Copies = append(run.Copies, c)
			if e.crash != nil && e.crash("copied "+svc+"/"+f.rel) {
				syscall.Close(fd)
				return errCrash
			}
		}
		syscall.Close(fd)
		e.logf(op.ID, "✓ copied %d of %s's files", len(lists[svc]), svc)
	}
	if err := syncDirs(filepath.Join(e.opDir(op.ID), "copies")); err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, svc := range ent.Services {
		c, ok, err := e.live(ctx, svc)
		if err != nil {
			return err
		}
		if !ok || c.ID != run.Containers[svc] || c.Running || c.Finished != run.Stopped[svc] {
			return fixedErr("its container was started while its databases were copied")
		}
	}
	// A restore would fit, now that the copies are written: each file again
	// on the filesystem of the folder it's in.
	if err := e.fits(k, copyMargin); err != nil {
		return err
	}
	run.CopiesComplete = true
	msg := fmt.Sprintf("copied its databases (%d %s)", len(run.Copies), plural(len(run.Copies), "file", "files"))
	if n := len(run.Skipped); n > 0 {
		// Their names are in the op's record (aurora-store status <op>), not
		// in its log.
		msg += fmt.Sprintf("; %d %s that isn't a plain file (a link, a socket, a FIFO) left out", n, plural(n, "thing", "things"))
	}
	return e.step(op, msg)
}

// plural is one or many, by n.
func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
