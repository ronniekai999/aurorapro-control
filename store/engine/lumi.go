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
	errLumiLimit  = fmt.Errorf("Lumi already started two updates of it in the last 24 hours: %w", errLumiDenied)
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

// Render the exact content the verifier must have received from Discord.
// No registry, compose or diagnostic text enters the approval.
func (e *Engine) lumiCard(name string) (string, EntryState, error) {
	var st EntryState
	u, err := e.UpdateList()
	if err != nil || u.Checking || u.Checked.IsZero() || u.Note != "" {
		return "", st, errLumiDenied
	}
	for _, entry := range u.Entries {
		if entry.Name == name {
			st = entry
			break
		}
	}
	if !catalog.ValidID(name) || st.State != StateUpdate || st.TooBig || !lumiImage.MatchString(st.Running) || !lumiImage.MatchString(st.Candidate) || st.Running == st.Candidate {
		return "", st, errLumiDenied
	}
	ent, ok, err := e.Entry(name)
	if err != nil || !ok || ent.Group == GroupPlumbing || ent.Settings == SettingsUnknown || len(ent.Services) == 0 {
		return "", st, errLumiDenied
	}
	for _, svc := range ent.Services {
		if !catalog.ValidID(svc) {
			return "", st, errLumiDenied
		}
	}
	note := "Service will pause during replacement. The Store checks health and attempts rollback if startup fails."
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
		note += " Check active downloads before approving."
	}
	card := fmt.Sprintf("**Update %s**\nContainers: %s\nChecked %s\nRunning (%s)\n%s\nCandidate (%s)\n%s\n%s\nApproval expires in 10 minutes.", name, strings.Join(ent.Services, ", "), imageDate(u.Checked), imageDate(st.RunningCreated), st.Running, imageDate(st.CandidateCreated), st.Candidate, note)
	return card, st, nil
}

func (e *Engine) LumiPreview(name string) (string, bool) {
	card, _, err := e.lumiCard(name)
	if err != nil {
		return "", false
	}
	_, _, err = e.lumiPolicy()
	return card, err == nil
}

func (e *Engine) LumiOperation(id, app string) (string, error) {
	if !lumiID.MatchString(id) || !catalog.ValidID(app) {
		return "", errLumiDenied
	}
	ops, err := e.ops()
	if err != nil {
		return "", err
	}
	for _, op := range ops {
		if op.By.Via == "lumi" && op.By.Approval == id {
			if op.Kind != "update" || op.App != app {
				return "", errLumiDenied
			}
			return op.ID, nil
		}
	}
	return "", nil
}

func (e *Engine) lumiMarker(id string) string {
	return filepath.Join(e.StateDir, "lumi-press-"+id)
}

// lumiApproval checks that req is the owner's own fresh, unused approval of
// exactly the update the saved list offers, and returns who approved it and
// that entry. It changes nothing and takes no engine lock.
func (e *Engine) lumiApproval(req LumiRequest) (string, EntryState, error) {
	var st EntryState
	sig, err := hex.DecodeString(req.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return "", st, errLumiDenied
	}
	if now := e.Now().Unix(); req.Pressed > now+5 || req.Pressed < now-60 {
		return "", st, errLumiDenied
	}
	if _, err := os.Lstat(e.lumiMarker(req.ID)); !errors.Is(err, fs.ErrNotExist) {
		return "", st, errLumiDenied // used already, or can't tell
	}
	policy, key, err := e.lumiPolicy()
	if err != nil {
		return "", st, err
	}
	card, st, err := e.lumiCard(req.App)
	if err != nil {
		return "", st, err
	}
	msg := fmt.Sprintf("lumi-update-v1\n%s\n%s\n%d\n%x", policy.Owner, req.ID, req.Pressed, sha256.Sum256([]byte(card)))
	if !ed25519.Verify(key, []byte(msg), sig) {
		return "", st, errLumiDenied
	}
	return policy.Owner, st, nil
}

// LumiUpdate runs an approved update with the same lock and preflight as the
// CLI. An interrupted delivery can be reconciled by approval ID without
// issuing another write.
//
// The approval is checked before the lock and again under it. The first
// check keeps the lock from requests without one: every root and page
// operation answers "busy" while it's held, so junk sent in a loop would keep
// them out. The second is the one that counts, since the list, the policy or
// the approval may have changed in between.
func (e *Engine) LumiUpdate(ctx context.Context, req LumiRequest, uid int, started func(string)) (Op, error) {
	if !lumiID.MatchString(req.ID) || !catalog.ValidID(req.App) || uid <= 0 {
		return Op{}, errLumiDenied
	}
	if _, _, err := e.lumiApproval(req); err != nil {
		return Op{}, err // not logged: anyone on the socket can send these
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
// logRefusal does for root's and the page's: once per approval, so one sent
// again doesn't fill the log, and only for an approval that passed
// lumiApproval. Never who approved it, nor the approval's id.
func (e *Engine) logLumiRefusal(req LumiRequest, err error) {
	if _, dup := e.lumiLogged.LoadOrStore(req.ID, true); !dup {
		e.logRefusal("update "+clipID(req.App)+", approved through Lumi", err)
	}
}

func (e *Engine) lumiUpdateLocked(ctx context.Context, req LumiRequest, uid int, started func(string)) (Op, error) {
	if err := e.ready(); err != nil {
		return Op{}, err
	}
	owner, st, err := e.lumiApproval(req)
	if err != nil {
		return Op{}, err
	}
	ops, err := e.ops()
	if err != nil {
		return Op{}, err
	}
	count := 0
	now := e.Now()
	for _, op := range ops {
		if op.By.Via != "lumi" {
			continue
		}
		if op.By.Approval == req.ID {
			return Op{}, errLumiDenied
		}
		if op.App == req.App && op.Started.After(now.Add(-24*time.Hour)) {
			count++
		}
	}
	if count >= 2 {
		return Op{}, errLumiLimit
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
// 15 minutes after a check of its own that failed at its first reads, which a
// person's needn't: started one after another, those would hold the lock too.
func (e *Engine) LumiCheck() (func(ctx context.Context), time.Time, error) {
	now := e.Now()
	e.checks.mu.Lock()
	checking, last := !e.checks.started.IsZero(), e.checks.asked
	if e.checks.lumi.After(last) {
		last = e.checks.lumi
	}
	e.checks.mu.Unlock()
	if checking {
		return nil, time.Time{}, ErrBusy
	}
	if !last.IsZero() && now.Sub(last) < checkNowEvery {
		return nil, time.Time{}, &ErrCheckSoon{Wait: checkNowEvery - now.Sub(last)}
	}
	if err := e.unfinished(); err != nil {
		return nil, time.Time{}, err
	}
	run, started, err := e.CheckNow()
	if err != nil {
		return nil, time.Time{}, err
	}
	// The lock is held until run ends, so no other check starts first.
	e.checks.mu.Lock()
	e.checks.lumi = started
	e.checks.mu.Unlock()
	return run, started, nil
}
