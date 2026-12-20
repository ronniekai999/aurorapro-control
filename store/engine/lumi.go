package engine

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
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
)

// Removing this root-managed file disables approval immediately. It lives
// inside the engine's private state directory, outside the proposer mount.
func (e *Engine) lumiPolicy() (lumiPolicy, ed25519.PublicKey, error) {
	var p lumiPolicy
	b, err := os.ReadFile(filepath.Join(e.StateDir, "lumi-updates.json"))
	if err != nil || json.Unmarshal(b, &p) != nil || !lumiOwner.MatchString(p.Owner) {
		return p, nil, errLumiDenied
	}
	key, err := hex.DecodeString(p.Key)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return p, nil, errLumiDenied
	}
	return p, key, nil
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

// Run with the same lock and preflight as the CLI. An interrupted delivery
// can be reconciled by approval ID without issuing another write.
func (e *Engine) LumiUpdate(ctx context.Context, req LumiRequest, uid int, started func(string)) (Op, error) {
	if !lumiID.MatchString(req.ID) || !catalog.ValidID(req.App) || uid <= 0 {
		return Op{}, errLumiDenied
	}
	if !e.mu.TryLock() {
		return Op{}, ErrBusy
	}
	defer e.mu.Unlock()
	if err := e.ready(); err != nil {
		return Op{}, err
	}
	policy, key, err := e.lumiPolicy()
	if err != nil {
		return Op{}, err
	}
	card, st, err := e.lumiCard(req.App)
	if err != nil {
		return Op{}, err
	}
	sig, err := hex.DecodeString(req.Signature)
	msg := fmt.Sprintf("lumi-update-v1\n%s\n%s\n%d\n%x", policy.Owner, req.ID, req.Pressed, sha256.Sum256([]byte(card)))
	if err != nil || !ed25519.Verify(key, []byte(msg), sig) {
		return Op{}, errLumiDenied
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
	if count >= 2 || req.Pressed > now.Unix()+5 || req.Pressed < now.Unix()-60 {
		return Op{}, errLumiDenied
	}
	// A refusal during preflight must consume the receipt too, even across
	// restarts. Only an authenticated click can allocate a marker.
	if err := writeNew(filepath.Join(e.StateDir, "lumi-press-"+req.ID), []byte(req.App), 0600); err != nil {
		return Op{}, errLumiDenied
	}
	if err := syncDir(e.StateDir); err != nil {
		return Op{}, err
	}
	by := Who{Via: "lumi", UID: uid, Name: policy.Owner, Approval: req.ID}
	return e.updateLocked(ctx, req.App, st.Running, st.Candidate, by, "", started)
}
