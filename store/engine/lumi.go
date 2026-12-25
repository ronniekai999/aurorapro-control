package engine

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// Only the independent Discord interaction verifier holds the signing seed.
// The proposer can transport a receipt but cannot authorize an operation.
type LumiRequest struct {
	App       string `json:"app"`
	ID        string `json:"id"`
	Pressed   int64  `json:"pressed"`
	Signature string `json:"signature"`
}

type lumiPolicy struct {
	Owner string `json:"owner"`
	Key   string `json:"public_key"`
}

var (
	lumiID        = regexp.MustCompile("^[a-f0-9]{12,64}$")
	lumiOwner     = regexp.MustCompile("^[1-9][0-9]{16,19}$")
	lumiImage     = regexp.MustCompile("^sha256:[0-9a-f]{64}$")
	errLumiDenied = errors.New("update approval unavailable or expired")
	// Each of these is errLumiDenied to the caller; its words are the log's.
	errLumiUsed  = fmt.Errorf("the approval was used already: %w", errLumiDenied)
	errLumiTime  = fmt.Errorf("the press wasn't within the last minute: %w", errLumiDenied)
	errLumiCheck = fmt.Errorf("an update check was under way: %w", errLumiDenied)
	errLumiLimit = fmt.Errorf("Lumi already started two updates of it in the last 24 hours: %w", errLumiDenied)
)

// Removing this root-managed file disables approval immediately. It lives
// inside the engine's private state directory, outside the proposer mount.
func (e *Engine) lumiPolicy() (lumiPolicy, ed25519.PublicKey, error) {
	var p lumiPolicy
	b, err := e.readLumiPolicy()
	if err != nil || json.Unmarshal(b, &p) != nil || !lumiOwner.MatchString(p.Owner) {
		return p, nil, errLumiDenied
	}
	key, err := hex.DecodeString(p.Key)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return p, nil, errLumiDenied
	}
	return p, key, nil
}

// readLumiPolicy reads the policy file only as root's alone: it decides whose
// approval counts. A plain file of root's (never a link), with no permission
// for group or others, and at most 4 KiB; anything else leaves approvals off.
func (e *Engine) readLumiPolicy() ([]byte, error) {
	const limit = 4 << 10
	f, err := os.OpenFile(filepath.Join(e.StateDir, "lumi-updates.json"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || !fi.Mode().IsRegular() || int(st.Uid) != e.ownerUID || fi.Mode().Perm()&0o077 != 0 {
		return nil, errLumiDenied
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && len(b) > limit {
		return nil, errLumiDenied
	}
	return b, err
}

func imageDate(t time.Time) string {
	if t.IsZero() {
		return "date unknown"
	}
	return t.UTC().Format("2006-01-02 15:04 UTC")
}

func lumiImageLine(title, id, label string, built time.Time) string {
	version := ""
	if v := imageVersion(label); v != "" {
		version = " · image version `" + v + "`"
	}
	return fmt.Sprintf("**%s**%s · build %s\n`%s`", title, version, imageDate(built), id)
}

// Render the exact content the verifier must have received from Discord.
// Validate display versions again when reading a saved scan. No free-form
// labels, compose or diagnostic text may reach an approval. The checking
// flag blocks both previews and approvals during a scan.
func (e *Engine) lumiCard(name string) (card string, st EntryState, checking bool, err error) {
	u, err := e.UpdateList()
	if err != nil || u.Checked.IsZero() || u.Note != "" {
		return "", st, false, errLumiDenied
	}
	for _, entry := range u.Entries {
		if entry.Name == name {
			st = entry
			break
		}
	}
	if !catalog.ValidID(name) || st.State != StateUpdate || st.TooBig || !lumiImage.MatchString(st.Running) || !lumiImage.MatchString(st.Candidate) || st.Running == st.Candidate {
		return "", st, false, errLumiDenied
	}
	ent, ok, err := e.Entry(name)
	if err != nil || !ok || ent.Group == GroupPlumbing || ent.Settings == SettingsUnknown || len(ent.Services) == 0 {
		return "", st, false, errLumiDenied
	}
	for _, svc := range ent.Services {
		if !catalog.ValidID(svc) {
			return "", st, false, errLumiDenied
		}
	}
	note := "The service will pause during replacement. The Store checks health and attempts rollback if startup fails."
	if name == "autokuma" {
		note += " If AutoKuma deletes monitors, rollback cannot restore their monitor history."
	}
	if name == "plex" {
		note += " Plex may self-update on startup. Rollback cannot undo that."
	}
	if name == "plex" || name == "emby" {
		note += " Check for active streams before approving."
	}
	if name == "sabnzbd" {
		note += " Wait for downloads, repairs, unpacking and imports to finish before approving."
	}
	card = fmt.Sprintf("**Update %s**\nContainers: %s\nChecked %s\n\n%s\n\n%s\n\n**Before approving**\n%s\n\nApproval expires in 10 minutes.",
		name, strings.Join(ent.Services, ", "), imageDate(u.Checked),
		lumiImageLine("Running", st.Running, st.RunningImageVersion, st.RunningCreated),
		lumiImageLine("Candidate", st.Candidate, st.CandidateImageVersion, st.CandidateCreated), note)
	if len(card) > 2000 {
		return "", st, false, errLumiDenied
	}
	return card, st, u.Checking, nil
}

func (e *Engine) LumiPreview(name string) (string, bool) {
	// A running update can still have its old candidate in the saved scan.
	// Hide it until the journal settles. A press rechecks under the lock.
	if e.lumiUnfinished() != nil {
		return "", false
	}
	card, _, checking, err := e.lumiCard(name)
	if err != nil || checking {
		return "", false
	}
	_, _, err = e.lumiPolicy()
	return card, err == nil
}

// LumiResult is the entire journal projection allowed on the proposer
// socket. Phase is the last recorded update stage, never a diagnosis.
type LumiResult struct {
	Op    string `json:"op"`
	State string `json:"state,omitempty"`
	Phase string `json:"phase,omitempty"`
}

func (e *Engine) LumiOperation(id, app string) (string, error) {
	r, err := e.LumiLookup(id, app)
	return r.Op, err
}

var (
	lumiOpTime   = regexp.MustCompile(`^[0-9]{8}T[0-9]{15}$`)
	lumiOpSuffix = regexp.MustCompile(`^-(?:[2-9]|[1-9][0-9]{1,2}|1000)$`)
)

// newOp can append a collision counter after the exact app ID.
func lumiOperationID(id, app string) bool {
	stamp, target, found := strings.Cut(id, "-update-")
	suffix, match := strings.CutPrefix(target, app)
	return found && match && lumiOpTime.MatchString(stamp) && (suffix == "" || lumiOpSuffix.MatchString(suffix))
}

// LumiLookup reads one saved operation by approval and app, even if the
// policy was subsequently disabled. Never send an error, owner or log.
func (e *Engine) LumiLookup(id, app string) (LumiResult, error) {
	if !lumiID.MatchString(id) || !catalog.ValidID(app) {
		return LumiResult{}, errLumiDenied
	}
	ops, err := e.ops()
	if err != nil {
		return LumiResult{}, err
	}
	var result LumiResult
	for _, op := range ops {
		if op.By.Via != "lumi" || op.By.Approval != id {
			continue
		}
		if result.Op != "" || op.Kind != "update" || op.App != app || op.By.Check() != nil || !lumiOperationID(op.ID, app) {
			return LumiResult{}, errLumiDenied
		}
		result.Op = op.ID
		switch op.State {
		case "done", "running":
			result.State = op.State
		case "rolled_back", "rollback_failed", "abandoned":
			result.State = op.State
			if op.Update != nil {
				switch op.Update.Phase {
				case phaseTagged, phaseStopping, phaseCopying, phaseRecreating, phaseProbing:
					result.Phase = op.Update.Phase
				}
			}
		}
	}
	return result, nil
}

func (e *Engine) lumiMarker(id string) string {
	return filepath.Join(e.StateDir, "lumi-press-"+id)
}

// lumiApproval checks that req is the owner's own fresh, unused approval of
// exactly the update the saved list offers, and returns who approved it and
// that entry. genuine says the owner did sign it for that update, whether or
// not it still counts. It changes nothing and takes no engine lock.
func (e *Engine) lumiApproval(req LumiRequest) (owner string, st EntryState, genuine bool, err error) {
	sig, err := hex.DecodeString(req.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return "", st, false, errLumiDenied
	}
	if _, err := os.Lstat(e.lumiMarker(req.ID)); !errors.Is(err, fs.ErrNotExist) {
		return "", st, false, errLumiUsed // or can't tell
	}
	policy, key, err := e.lumiPolicy()
	if err != nil {
		return "", st, false, err
	}
	card, st, checking, err := e.lumiCard(req.App)
	if err != nil {
		return "", st, false, err
	}
	msg := fmt.Sprintf("lumi-update-v1\n%s\n%s\n%d\n%x", policy.Owner, req.ID, req.Pressed, sha256.Sum256([]byte(card)))
	if !ed25519.Verify(key, []byte(msg), sig) {
		return "", st, false, errLumiDenied
	}
	if now := e.Now().Unix(); req.Pressed > now+5 || req.Pressed < now-60 {
		return "", st, true, errLumiTime
	}
	if checking {
		return "", st, true, errLumiCheck
	}
	return policy.Owner, st, true, nil
}

// lumiStarts refuses an approval the journal has already, or an app Lumi has
// started two updates of in the last day.
func (e *Engine) lumiStarts(req LumiRequest) error {
	ops, err := e.ops()
	if err != nil {
		return err
	}
	count := 0
	now := e.Now()
	for _, op := range ops {
		if op.By.Via != "lumi" {
			continue
		}
		if op.By.Approval == req.ID {
			return errLumiUsed
		}
		if op.App == req.App && op.Started.After(now.Add(-24*time.Hour)) {
			count++
		}
	}
	if count >= 2 {
		return errLumiLimit
	}
	return nil
}

// lumiUnfinished is ready()'s answer before the lock is taken. An op the
// journal has as running reads as busy, naming it for the log: it is most
// likely under way.
func (e *Engine) lumiUnfinished() error {
	err := e.unfinished()
	var op *unfinishedOp
	if errors.As(err, &op) && op.State == "running" {
		return fmt.Errorf("%w (operation %s hasn't ended)", ErrBusy, op.ID)
	}
	return err
}

// LumiUpdate runs an approved update with the same lock and preflight as the
// CLI. An interrupted delivery can be reconciled by approval ID without
// issuing another write.
//
// What refuses it is looked at before the lock and again under it. The first
// look keeps the lock from requests that won't start anything: every root and
// page operation answers "busy" while it's held, so those sent in a loop would
// keep them out. The second is the one that counts, since anything may have changed
// in between.
func (e *Engine) LumiUpdate(ctx context.Context, req LumiRequest, uid int, started func(string)) (Op, error) {
	if !lumiID.MatchString(req.ID) || !catalog.ValidID(req.App) || uid <= 0 {
		return Op{}, errLumiDenied
	}
	_, _, genuine, err := e.lumiApproval(req)
	if err == nil {
		err = e.lumiUnfinished()
	}
	if err == nil {
		err = e.lumiStarts(req)
	}
	if err != nil {
		if genuine { // anyone on the socket can send the others
			e.logLumiRefusal(req, err)
		}
		return Op{}, err
	}
	if e.lumiChecked != nil {
		e.lumiChecked()
	}
	if !e.mu.TryLock() {
		e.logLumiRefusal(req, ErrBusy)
		return Op{}, ErrBusy
	}
	defer e.mu.Unlock()
	op, err := e.lumiUpdateLocked(ctx, req, uid, started)
	if err != nil && op.ID == "" {
		e.logLumiRefusal(req, err)
	}
	return op, err
}

// logLumiRefusal writes why an update the owner approved was refused, as
// logRefusal does for root's and the page's: once per approval (and once more
// if it was busy first), so one sent again doesn't fill the log. Not one used
// already, whose update ran or was refused before; but one delivered twice at
// the same moment can have a busy line beside the update that ran. Never who
// approved it, nor the approval's id.
func (e *Engine) logLumiRefusal(req LumiRequest, err error) {
	if errors.Is(err, errLumiUsed) {
		return
	}
	key := req.ID
	if errors.Is(err, ErrBusy) {
		key += " busy"
	}
	if _, dup := e.lumiLogged.LoadOrStore(key, true); !dup {
		e.logRefusal("update "+clipID(req.App)+", approved through Lumi", err)
	}
}

func (e *Engine) lumiUpdateLocked(ctx context.Context, req LumiRequest, uid int, started func(string)) (Op, error) {
	if err := e.ready(); err != nil {
		return Op{}, err
	}
	owner, st, _, err := e.lumiApproval(req)
	if err != nil {
		return Op{}, err
	}
	if err := e.lumiStarts(req); err != nil {
		return Op{}, err
	}
	// A refusal during preflight must consume the receipt too, even across
	// restarts. Only an authenticated click can allocate a marker.
	if err := writeNew(e.lumiMarker(req.ID), []byte(req.App), 0600); err != nil {
		return Op{}, errLumiDenied
	}
	if err := syncDir(e.StateDir); err != nil {
		return Op{}, err
	}
	by := Who{Via: "lumi", UID: uid, Name: owner, Approval: req.ID}
	return e.updateLocked(ctx, req.App, st.Running, st.Candidate, by, "", started)
}

// LumiCheck is CheckNow for the proposer. What refuses it (a check under way,
// the 15 minutes, an op not finished) is looked at before the engine's lock,
// for LumiUpdate's reason, and CheckNow decides again under it. It also waits
// 15 minutes after a check of its own ends, however long it took and even if
// it failed at its first reads, which a person's needn't: started one after
// another, those would hold the lock too.
func (e *Engine) LumiCheck() (func(ctx context.Context), time.Time, error) {
	now := e.Now()
	c := &e.checks
	c.mu.Lock()
	checking, last := !c.started.IsZero() || c.lumiRuns, c.asked
	if c.lumi.After(last) {
		last = c.lumi
	}
	c.mu.Unlock()
	if checking {
		return nil, time.Time{}, ErrBusy
	}
	if !last.IsZero() && now.Sub(last) < checkNowEvery {
		return nil, time.Time{}, &ErrCheckSoon{Wait: checkNowEvery - now.Sub(last)}
	}
	if err := e.lumiUnfinished(); errors.Is(err, ErrBusy) {
		return nil, time.Time{}, ErrBusy // the API passes this one on whole
	} else if err != nil {
		return nil, time.Time{}, err
	}
	run, started, err := e.CheckNow()
	if err != nil {
		return nil, time.Time{}, err
	}
	// The lock is held until run ends, so no other check starts before this.
	c.mu.Lock()
	c.lumiRuns = true
	c.mu.Unlock()
	return func(ctx context.Context) {
		defer func() {
			c.mu.Lock()
			c.lumi, c.lumiRuns = e.Now(), false
			c.mu.Unlock()
		}()
		run(ctx)
	}, started, nil
}
