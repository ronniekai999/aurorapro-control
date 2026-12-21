package engine

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

const lumiTestOwner = "123456789012345678"

// Use a fresh signer for each engine, outside the Store's state.
func lumiSigner(t *testing.T, e *Engine) func(card, owner, id string, pressed int64) LumiRequest {
	t.Helper()
	key, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf(`{"owner":"%s","public_key":"%x"}`, lumiTestOwner, key)
	if err := os.WriteFile(filepath.Join(e.StateDir, "lumi-updates.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	return func(card, owner, id string, pressed int64) LumiRequest {
		msg := fmt.Sprintf("lumi-update-v1\n%s\n%s\n%d\n%x", owner, id, pressed, sha256.Sum256([]byte(card)))
		return LumiRequest{App: "homepage", ID: id, Pressed: pressed, Signature: hex.EncodeToString(ed25519.Sign(priv, []byte(msg)))}
	}
}

func TestLumiSignedUpdate(t *testing.T) {
	e, d, _, old := updateFixture(t)
	card, enabled := e.LumiPreview("homepage")
	if enabled || !strings.Contains(card, old) || !strings.Contains(card, iid("e")) {
		t.Fatal(card, enabled)
	}
	issue := lumiSigner(t, e)
	if _, ok := e.LumiPreview("homepage"); !ok {
		t.Fatal("no approval available")
	}
	sign := func(text, who string, when int64) LumiRequest {
		return issue(text, who, strings.Repeat("a", 32), when)
	}
	const owner = lumiTestOwner
	now := e.Now().Unix()
	valid := sign(card, owner, now)
	tampered := valid
	tampered.ID = strings.Repeat("b", 32)
	for _, bad := range []LumiRequest{{}, tampered, sign(card+" changed", owner, now), sign(card, owner, now-61), sign(card, owner, now+10), sign(card, "223456789012345678", now)} {
		if _, err := e.LumiUpdate(context.Background(), bad, 991, nil); err == nil {
			t.Fatal("invalid press accepted")
		}
	}
	if d.container("homepage").id != old {
		t.Fatal("changed before valid approval")
	}
	op, err := e.LumiUpdate(context.Background(), valid, 991, nil)
	if err != nil || op.State != "done" || op.By.Via != "lumi" || op.By.Name != owner || d.container("homepage").id != iid("e") {
		t.Fatalf("approved update: %v %+v", err, op)
	}
	if _, err := e.LumiUpdate(context.Background(), valid, 991, nil); err == nil {
		t.Fatal("repeat accepted")
	}
	if got, err := e.LumiOperation(valid.ID, valid.App); err != nil || got != op.ID {
		t.Fatal("lost operation", got, err)
	}
	if _, err := e.LumiOperation(valid.ID, "sonarr"); err == nil {
		t.Fatal("wrong app")
	}
}

func TestLumiPreviewEligibility(t *testing.T) {
	e, _, _, _ := updateFixture(t)
	lumiSigner(t, e)
	u, err := e.UpdateList()
	if err != nil {
		t.Fatal(err)
	}
	st := stateOf(t, e, "homepage")
	for _, name := range []string{"caddy", "wg-easy", "tinyauth", "lumi", "all", "unknown", "autokuma", "sonarr"} {
		st.Name = name
		u.Entries = []EntryState{st}
		if err := e.writeUpdates(u); err != nil {
			t.Fatal(err)
		}
		text, enabled := e.LumiPreview(name)
		if name == "sonarr" {
			if !enabled || !strings.Contains(text, "sonarr, sonarr4k") {
				t.Fatalf("missing pair: %q", text)
			}
		} else if name == "autokuma" {
			if !enabled || !strings.Contains(text, "monitor history") || !strings.Contains(text, "rollback") {
				t.Fatalf("missing AutoKuma rollback warning: %q", text)
			}
		} else if enabled || text != "" {
			t.Fatalf("offered %s", name)
		}
	}
}

// A change after preview must be caught before even consuming the press.
// Restoring the original check and policy gives a positive control.
func TestLumiRechecksPolicyAndCard(t *testing.T) {
	e, d, _, _ := updateFixture(t)
	sign := lumiSigner(t, e)
	card, enabled := e.LumiPreview("homepage")
	if card == "" || !enabled {
		t.Fatal("no card")
	}
	req := sign(card, lumiTestOwner, "aaaaaaaaaaaa", e.Now().Unix())
	reject := func(t *testing.T) {
		t.Helper()
		if op, err := e.LumiUpdate(t.Context(), req, 991, nil); !errors.Is(err, errLumiDenied) || op.ID != "" {
			t.Fatalf("expected refusal, got %q, %v", op.ID, err)
		}
		if _, err := os.Stat(filepath.Join(e.StateDir, "lumi-press-"+req.ID)); !os.IsNotExist(err) {
			t.Fatalf("press should be unspent: %v", err)
		}
	}
	path := filepath.Join(e.StateDir, "lumi-updates.json")
	policy, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got, on := e.LumiPreview(req.App); got != card || on {
		t.Fatal("removing policy should leave preview only")
	}
	reject(t)
	lumiSigner(t, e) // a different verifier key
	reject(t)
	if err := os.WriteFile(path, policy, 0600); err != nil {
		t.Fatal(err)
	}
	u, err := e.UpdateList()
	if err != nil {
		t.Fatal(err)
	}
	entry := stateOf(t, e, req.App)
	for _, tc := range []struct {
		name     string
		edit     func(*Updates, *EntryState)
		eligible bool
	}{
		{"different candidate", func(_ *Updates, s *EntryState) { s.Candidate = iid("f") }, true},
		{"different running", func(_ *Updates, s *EntryState) { s.Running = iid("f") }, true},
		{"new scan", func(u *Updates, _ *EntryState) { u.Checked = u.Checked.Add(time.Minute) }, true},
		{"partial scan", func(u *Updates, _ *EntryState) { u.Note = "incomplete" }, false},
		{"too big", func(_ *Updates, s *EntryState) { s.TooBig = true }, false},
		{"failed", func(_ *Updates, s *EntryState) { s.State = StateFailed }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := u
			changed.Entries = []EntryState{entry}
			tc.edit(&changed, &changed.Entries[0])
			if err := e.writeUpdates(changed); err != nil {
				t.Fatal(err)
			}
			if got, on := e.LumiPreview(req.App); got == card || on != tc.eligible || (got != "") != tc.eligible {
				t.Fatalf("unexpected eligibility or card: %t %q", on, got)
			}
			reject(t)
		})
	}
	neverChanged(t, d)
	if err := e.writeUpdates(u); err != nil {
		t.Fatal(err)
	}
	if op, err := e.LumiUpdate(t.Context(), req, 991, nil); err != nil || op.State != "done" {
		t.Fatalf("original card refused: %s %v", op.State, err)
	}
}

func restartLumiEngine(e *Engine) *Engine {
	next := New(e.StackDir, e.StateDir, e.Run, e.Probe)
	next.ownerUID, next.Reg, next.freeSpace = e.ownerUID, e.Reg, e.freeSpace
	next.Poll, next.HealthTimeout, next.RunningFor = e.Poll, e.HealthTimeout, e.RunningFor
	return next
}

func TestLumiPreflightRefusalConsumesReceiptAcrossRestart(t *testing.T) {
	e, d, _, _ := updateFixture(t)
	sign := lumiSigner(t, e)
	card, _ := e.LumiPreview("homepage")
	req := sign(card, lumiTestOwner, "aaaaaaaaaaaa", e.Now().Unix())
	// The saved card is unchanged but the tag now points to another image.
	tag := candidateTag(req.App)
	d.images[tag] = iid("f")
	if op, err := e.LumiUpdate(t.Context(), req, 991, nil); err == nil || errors.Is(err, errLumiDenied) || op.ID != "" {
		t.Fatalf("expected preflight refusal, got %q, %v", op.ID, err)
	}
	d.images[tag] = iid("e")
	e = restartLumiEngine(e)
	if op, err := e.LumiUpdate(t.Context(), req, 991, nil); !errors.Is(err, errLumiDenied) || op.ID != "" {
		t.Fatalf("replay: %q %v", op.ID, err)
	}
	if id, err := e.LumiOperation(req.ID, req.App); err != nil || id != "" {
		t.Fatalf("preflight refusal returned an operation: %q %v", id, err)
	}
	neverChanged(t, d)
	fresh := sign(card, lumiTestOwner, "bbbbbbbbbbbb", e.Now().Unix())
	if op, err := e.LumiUpdate(t.Context(), fresh, 991, nil); err != nil || op.State != "done" {
		t.Fatalf("fresh approval: %s %v", op.State, err)
	}
}

func TestLumiRecoveryKeepsTheApproval(t *testing.T) {
	e, d, _, old := updateFixture(t)
	sign := lumiSigner(t, e)
	card, _ := e.LumiPreview("homepage")
	req := sign(card, lumiTestOwner, "aaaaaaaaaaaa", e.Now().Unix())
	e.crash = func(step string) bool { return step == "phase "+phaseProbing }
	var started string
	op, err := e.LumiUpdate(t.Context(), req, 991, func(id string) { started = id })
	if !errors.Is(err, errCrash) || started == "" || op.ID != started || d.container(req.App).id != iid("e") {
		t.Fatalf("crash after replacement: %s %s %v", started, op.ID, err)
	}
	e = restartLumiEngine(e)
	if errs := e.RecoverAtStart(t.Context()); len(errs) != 0 {
		t.Fatal(errs)
	}
	if c := d.container(req.App); !c.running || c.id != old {
		t.Fatal("old image not restored")
	}
	if id, err := e.LumiOperation(req.ID, req.App); err != nil || id != started {
		t.Fatalf("lookup after recovery: %q %v", id, err)
	}
	if got, ok := e.LumiPreview(req.App); !ok || got != card {
		t.Fatal("expected original card to be eligible again")
	}
	if _, err := e.LumiUpdate(t.Context(), req, 991, nil); !errors.Is(err, errLumiDenied) {
		t.Fatalf("replay after recovery: %v", err)
	}
	ops, err := e.ops()
	want := Who{Via: "lumi", Name: lumiTestOwner, UID: 991, Approval: req.ID}
	if err != nil || len(ops) != 1 || ops[0].State != "rolled_back" || ops[0].By != want {
		t.Fatalf("journal after recovery: %v %v", ops, err)
	}
}

func TestLumiRollingLimitCountsOnlySameAppLumiStarts(t *testing.T) {
	e, d, _, _ := updateFixture(t)
	sign := lumiSigner(t, e)
	card, _ := e.LumiPreview("homepage")
	now := time.Now()
	for i, prior := range []struct {
		app   string
		age   time.Duration
		via   string
		state string
	}{
		{"homepage", 23 * time.Hour, "lumi", "rolled_back"},
		{"homepage", 2 * time.Hour, "lumi", "done"},
		{"homepage", time.Hour, "root", "done"},
		{"sonarr", time.Hour, "lumi", "done"},
	} {
		by := Root
		if prior.via == "lumi" {
			by = Who{Via: "lumi", UID: 991, Name: lumiTestOwner, Approval: fmt.Sprintf("%012x", i)}
		}
		e.Now = func() time.Time { return now.Add(-prior.age) }
		op, err := e.newOp("update", prior.app, catalog.Settings{}, by)
		if err != nil {
			t.Fatal(err)
		}
		op.State = prior.state
		if err := e.save(op); err != nil {
			t.Fatal(err)
		}
	}
	e.Now = func() time.Time { return now }
	req := sign(card, lumiTestOwner, "aaaaaaaaaaaa", now.Unix())
	if _, err := e.LumiUpdate(t.Context(), req, 991, nil); !errors.Is(err, errLumiDenied) {
		t.Fatalf("third start in a day: %v", err)
	}
	neverChanged(t, d)
	// One hour later, the rolled-back start has left the rolling window.
	e.Now = func() time.Time { return time.Now().Add(time.Hour) }
	fresh := sign(card, lumiTestOwner, "bbbbbbbbbbbb", e.Now().Unix())
	if op, err := e.LumiUpdate(t.Context(), fresh, 991, nil); err != nil || op.State != "done" {
		t.Fatalf("first start aged out: %s %v", op.State, err)
	}
}
