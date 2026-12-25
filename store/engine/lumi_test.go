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
	"sync"
	"sync/atomic"
	"syscall"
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
	if got, err := e.LumiLookup(valid.ID, valid.App); err != nil || got != (LumiResult{Op: op.ID, State: "done"}) {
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
		{"different image label", func(_ *Updates, s *EntryState) { s.CandidateImageVersion = "4.5.6-ls1" }, true},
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
	op, err := e.LumiUpdate(t.Context(), req, 991, func(id string) {
		started = id
		if text, enabled := e.LumiPreview(req.App); enabled || text != "" {
			t.Error("offered another card while the signed update was running")
		}
	})
	if !errors.Is(err, errCrash) || started == "" || op.ID != started || d.container(req.App).id != iid("e") {
		t.Fatalf("crash after replacement: %s %s %v", started, op.ID, err)
	}
	if got, err := e.LumiLookup(req.ID, req.App); err != nil || got != (LumiResult{Op: started, State: "running"}) {
		t.Fatalf("lookup before recovery: %+v %v", got, err)
	}
	e = restartLumiEngine(e)
	if errs := e.RecoverAtStart(t.Context()); len(errs) != 0 {
		t.Fatal(errs)
	}
	if c := d.container(req.App); !c.running || c.id != old {
		t.Fatal("old image not restored")
	}
	if got, err := e.LumiLookup(req.ID, req.App); err != nil || got != (LumiResult{Op: started, State: "rolled_back", Phase: phaseRecreating}) {
		t.Fatalf("lookup after recovery: %+v %v", got, err)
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

// Junk from the proposer must never reach for the engine's one-op lock: held
// in a loop, it would answer root and the page "busy" (#67's review). With the
// lock held here, a request that wants it reads ErrBusy, so any other answer
// was given without it.
func TestLumiJunkNeverTakesTheLock(t *testing.T) {
	e, d, _, _ := updateFixture(t)
	sign := lumiSigner(t, e)
	card, _ := e.LumiPreview("homepage")
	at := e.Now()
	e.Now = func() time.Time { return at } // the window's edges are to the second
	now := at.Unix()
	valid := sign(card, lumiTestOwner, "aaaaaaaaaaaa", now)
	edit := func(f func(*LumiRequest)) LumiRequest {
		r := valid
		f(&r)
		return r
	}
	spent := sign(card, lumiTestOwner, "cccccccccccc", now)
	if err := os.WriteFile(filepath.Join(e.StateDir, "lumi-press-"+spent.ID), []byte("homepage"), 0600); err != nil {
		t.Fatal(err)
	}
	junk := map[string]LumiRequest{
		"no signature":     edit(func(r *LumiRequest) { r.Signature = "" }),
		"garbage":          edit(func(r *LumiRequest) { r.Signature = strings.Repeat("ab", ed25519.SignatureSize) }),
		"another approval": edit(func(r *LumiRequest) { r.ID = "bbbbbbbbbbbb" }),
		"another app":      edit(func(r *LumiRequest) { r.App = "sonarr" }),
		"another card":     sign(card+" ", lumiTestOwner, "bbbbbbbbbbbb", now),
		"expired":          sign(card, lumiTestOwner, "bbbbbbbbbbbb", now-61),
		"early":            sign(card, lumiTestOwner, "bbbbbbbbbbbb", now+6),
		"already used":     spent,
	}
	e.mu.Lock()
	for name, req := range junk {
		if _, err := e.LumiUpdate(t.Context(), req, 991, nil); !errors.Is(err, errLumiDenied) {
			t.Errorf("%s: reached for the lock (%v)", name, err)
		}
	}
	if _, err := e.LumiUpdate(t.Context(), valid, 991, nil); !errors.Is(err, ErrBusy) {
		t.Errorf("a genuine approval while an op runs: %v", err)
	}
	policy := filepath.Join(e.StateDir, "lumi-updates.json")
	if err := os.Rename(policy, policy+".off"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.LumiUpdate(t.Context(), valid, 991, nil); !errors.Is(err, errLumiDenied) {
		t.Errorf("approvals off: reached for the lock (%v)", err)
	}
	if err := os.Rename(policy+".off", policy); err != nil {
		t.Fatal(err)
	}
	e.mu.Unlock()
	neverChanged(t, d)
	// Refused as busy, it is unspent, and still good inside its minute.
	if op, err := e.LumiUpdate(t.Context(), valid, 991, nil); err != nil || op.State != "done" {
		t.Fatalf("the same approval once idle: %s %v", op.State, err)
	}
}

// The same for the proposer's checks: one inside the 15 minutes, or one the
// journal rules out, is refused without the lock.
func TestLumiCheckNeverTakesTheLockWhenRefused(t *testing.T) {
	e, _, _, _ := updateFixture(t)
	var soon *ErrCheckSoon

	// An op not finished: refused before the lock.
	op, err := e.newOp("remove", "bazarr", catalog.Settings{}, Root)
	if err != nil {
		t.Fatal(err)
	}
	op.State = "rollback_failed"
	if err := e.save(op); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	if _, _, err := e.LumiCheck(); err == nil || errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "wasn't finished") {
		t.Errorf("with an op unfinished: %v", err)
	}
	e.mu.Unlock()
	op.State = "abandoned"
	if err := e.save(op); err != nil {
		t.Fatal(err)
	}

	run, started, err := e.LumiCheck()
	if err != nil || started.IsZero() {
		t.Fatalf("the first check: %v", err)
	}
	if _, _, err := e.LumiCheck(); !errors.Is(err, ErrBusy) {
		t.Errorf("while it runs: %v", err)
	}
	run(t.Context())
	e.mu.Lock()
	if _, _, err := e.LumiCheck(); !errors.As(err, &soon) || soon.Wait <= 14*time.Minute || soon.Wait > 15*time.Minute {
		t.Errorf("inside the 15 minutes: %v", err)
	}
	e.mu.Unlock()

	// A check the page or root asked for holds Lumi's back too.
	later := e.Now().Add(checkNowEvery)
	e.Now = func() time.Time { return later }
	run, _, err = e.CheckNow()
	if err != nil {
		t.Fatal(err)
	}
	run(t.Context())
	e.mu.Lock()
	if _, _, err := e.LumiCheck(); !errors.As(err, &soon) {
		t.Errorf("after someone else's check: %v", err)
	}
	e.mu.Unlock()
}

// A check that fails at its first reads spends no window for a person, but
// Lumi's own does: otherwise the proposer could start one after another, each
// holding the lock.
func TestLumiCheckThatFailsEarlyStillWaits(t *testing.T) {
	e, _, _, _ := updateFixture(t)
	if err := os.WriteFile(e.updatesPath(), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	run, _, err := e.LumiCheck()
	if err != nil {
		t.Fatal(err)
	}
	run(t.Context())
	if _, _, err := e.LumiCheck(); !errors.As(err, new(*ErrCheckSoon)) {
		t.Errorf("Lumi again at once: %v", err)
	}
	run, _, err = e.CheckNow()
	if err != nil {
		t.Fatalf("a person's check after Lumi's failed one: %v", err)
	}
	run(t.Context())
}

// An approval the Store then refuses is in the engine's log with its reason,
// once, and never with who approved it or the approval's id. Requests without
// a genuine approval write nothing.
func TestLumiRefusalIsLogged(t *testing.T) {
	e, d, _, _ := updateFixture(t)
	sign := lumiSigner(t, e)
	card, _ := e.LumiPreview("homepage")
	var lines []string
	e.Log = func(op, line string) {
		if op != "" {
			t.Errorf("logged to op %s: %s", op, line)
		}
		lines = append(lines, line)
	}
	expect := func(what, id, reason string) {
		t.Helper()
		if len(lines) != 1 || !strings.Contains(lines[0], "homepage") || !strings.Contains(lines[0], "Lumi") || !strings.Contains(lines[0], reason) {
			t.Errorf("%s: %q", what, lines)
		}
		for _, l := range lines {
			if strings.Contains(l, id) || strings.Contains(l, lumiTestOwner) {
				t.Errorf("%s names the approval or its owner: %q", what, l)
			}
		}
		lines = nil
	}
	now := e.Now().Unix()

	junk := sign(card+" changed", lumiTestOwner, "999999999999", now)
	if _, err := e.LumiUpdate(t.Context(), junk, 991, nil); err == nil || len(lines) != 0 {
		t.Fatalf("junk: %v %q", err, lines)
	}

	// Refused by preflight: the candidate tag names another image.
	tag := candidateTag("homepage")
	d.images[tag] = iid("f")
	req := sign(card, lumiTestOwner, "aaaaaaaaaaaa", now)
	_, err := e.LumiUpdate(t.Context(), req, 991, nil)
	if err == nil {
		t.Fatal("preflight passed")
	}
	expect("preflight", req.ID, err.Error())
	if _, err := e.LumiUpdate(t.Context(), req, 991, nil); err == nil || len(lines) != 0 {
		t.Errorf("the spent approval sent again: %v %q", err, lines)
	}
	d.images[tag] = iid("e")

	// Refused because an earlier op wasn't finished; sent again, one line.
	op, err := e.newOp("remove", "bazarr", catalog.Settings{}, Root)
	if err != nil {
		t.Fatal(err)
	}
	op.State = "rollback_failed"
	if err := e.save(op); err != nil {
		t.Fatal(err)
	}
	req = sign(card, lumiTestOwner, "bbbbbbbbbbbb", now)
	for range 3 {
		if got, err := e.LumiUpdate(t.Context(), req, 991, nil); err == nil || got.ID != "" {
			t.Fatalf("updated beside an unfinished op: %+v", got)
		}
	}
	expect("unfinished op", req.ID, "wasn't finished")
	neverChanged(t, d)
}

// The policy decides whose approval counts, so it is read only as a small
// plain file of root's alone, and never through a link.
func TestLumiPolicyFileMustBeRootsAlone(t *testing.T) {
	e, _, _, _ := updateFixture(t)
	lumiSigner(t, e)
	path := filepath.Join(e.StateDir, "lumi-updates.json")
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	on := func() bool { _, ok := e.LumiPreview("homepage"); return ok }
	write := func(b []byte, mode os.FileMode) {
		t.Helper()
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	key := func(k string) []byte { return fmt.Appendf(nil, `{"owner":"%s","public_key":"%s"}`, lumiTestOwner, k) }
	for _, mode := range []os.FileMode{0600, 0400} {
		if write(good, mode); !on() {
			t.Fatalf("refused at %o", mode)
		}
	}
	for _, mode := range []os.FileMode{0640, 0604, 0620, 0602, 0610, 0601, 0666} {
		if write(good, mode); on() {
			t.Errorf("accepted at %o", mode)
		}
	}
	for name, b := range map[string][]byte{
		"empty": nil, "null": []byte("null"), "junk after it": append(append([]byte{}, good...), '{'),
		"no owner":        []byte(strings.Replace(string(good), lumiTestOwner, "", 1)),
		"owner not an id": []byte(strings.Replace(string(good), lumiTestOwner, "ronnie", 1)),
		"owner over long": []byte(strings.Replace(string(good), lumiTestOwner, strings.Repeat("1", 21), 1)),
		"no key":          key(""),
		"short key":       key(strings.Repeat("ab", ed25519.PublicKeySize-1)),
		"long key":        key(strings.Repeat("ab", ed25519.PublicKeySize+1)),
		"key not hex":     key(strings.Repeat("zz", ed25519.PublicKeySize)),
		"over 4 KiB":      append(append([]byte{}, good...), strings.Repeat(" ", 4<<10)...),
	} {
		if write(b, 0600); on() {
			t.Errorf("accepted: %s", name)
		}
	}
	write(good, 0600)
	e.ownerUID++
	if on() {
		t.Error("accepted another owner's file")
	}
	e.ownerUID--
	elsewhere := filepath.Join(t.TempDir(), "policy.json")
	if err := os.Rename(path, elsewhere); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, path); err != nil {
		t.Fatal(err)
	}
	if on() {
		t.Error("followed a link")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	if on() { // and doesn't wait for a writer
		t.Error("accepted an empty pipe")
	}
	// A reader left open keeps what's written waiting in the pipe.
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	if err := os.WriteFile(path, good, 0600); err != nil {
		t.Fatal(err)
	}
	if on() {
		t.Error("accepted a pipe")
	}
	if write(good, 0600); !on() {
		t.Fatal("the good policy again")
	}
}

// One approval sent by many callers at once starts one op.
func TestLumiConcurrentApprovalsStartOneOp(t *testing.T) {
	e, d, _, _ := updateFixture(t)
	sign := lumiSigner(t, e)
	card, _ := e.LumiPreview("homepage")
	req := sign(card, lumiTestOwner, "aaaaaaaaaaaa", e.Now().Unix())
	var wg sync.WaitGroup
	var done, begun atomic.Int32
	gate := make(chan struct{})
	for range 16 {
		wg.Go(func() {
			<-gate
			for range 20 {
				if op, err := e.LumiUpdate(t.Context(), req, 991, func(string) { begun.Add(1) }); err == nil && op.State == "done" {
					done.Add(1)
				}
			}
		})
	}
	close(gate)
	wg.Wait()
	if ops := updateOps(t, e); done.Load() != 1 || begun.Load() != 1 || len(ops) != 1 || ops[0].State != "done" {
		t.Fatalf("%d done, %d started, %d ops", done.Load(), begun.Load(), len(ops))
	}
	if d.container("homepage").id != iid("e") {
		t.Fatal("not updated")
	}
}

// An approval never starts an update beside an op that isn't finished or put
// back, and isn't spent by the refusal.
func TestLumiWaitsForAnUnfinishedOp(t *testing.T) {
	for _, state := range []string{"running", "rollback_failed"} {
		t.Run(state, func(t *testing.T) {
			e, d, _, _ := updateFixture(t)
			sign := lumiSigner(t, e)
			card, _ := e.LumiPreview("homepage")
			op, err := e.newOp("remove", "bazarr", catalog.Settings{}, Root)
			if err != nil {
				t.Fatal(err)
			}
			op.State = state
			if err := e.save(op); err != nil {
				t.Fatal(err)
			}
			if text, enabled := e.LumiPreview("homepage"); enabled || text != "" {
				t.Error("offered a card while another operation was unfinished")
			}
			req := sign(card, lumiTestOwner, "aaaaaaaaaaaa", e.Now().Unix())
			if got, err := e.LumiUpdate(t.Context(), req, 991, nil); err == nil || got.ID != "" {
				t.Fatalf("started: %+v", got)
			}
			neverChanged(t, d)
			if _, err := os.Stat(filepath.Join(e.StateDir, "lumi-press-"+req.ID)); !os.IsNotExist(err) {
				t.Fatalf("spent: %v", err)
			}
			op.State = "abandoned"
			if err := e.save(op); err != nil {
				t.Fatal(err)
			}
			if got, err := e.LumiUpdate(t.Context(), req, 991, nil); err != nil || got.State != "done" {
				t.Fatalf("once settled: %s %v", got.State, err)
			}
		})
	}
}

// The card is signed whole, so its first line binds the app's name. No card,
// and so no approval, while a check is under way.
func TestLumiCardNamesItsAppAndWaitsForChecks(t *testing.T) {
	e, d, _, _ := updateFixture(t)
	sign := lumiSigner(t, e)
	card, _ := e.LumiPreview("homepage")
	if !strings.HasPrefix(card, "**Update homepage**\nContainers: homepage\n") {
		t.Fatalf("card: %q", card)
	}
	req := sign(card, lumiTestOwner, "aaaaaaaaaaaa", e.Now().Unix())
	for _, app := range []string{"sonarr", "prowlarr", "caddy"} {
		other := req
		other.App = app
		if _, err := e.LumiUpdate(t.Context(), other, 991, nil); !errors.Is(err, errLumiDenied) {
			t.Errorf("homepage's approval for %s: %v", app, err)
		}
	}
	e.checks.mu.Lock()
	n := e.startCheck(e.Now())
	e.checks.mu.Unlock()
	if text, ok := e.LumiPreview("homepage"); ok || text != "" {
		t.Error("offered during a check")
	}
	if _, err := e.LumiUpdate(t.Context(), req, 991, nil); !errors.Is(err, errLumiDenied) {
		t.Errorf("approved during a check: %v", err)
	}
	e.endCheck(n)
	neverChanged(t, d)
	if op, err := e.LumiUpdate(t.Context(), req, 991, nil); err != nil || op.State != "done" {
		t.Fatalf("after it: %s %v", op.State, err)
	}
}

// Only Lumi's ops answer a lookup, no uid of root's or nobody's stands for the
// proposer, and an op's log never says who approved it.
func TestLumiOpsKeepWhoApprovedToTheirRecord(t *testing.T) {
	e, _, _, _ := updateFixture(t)
	sign := lumiSigner(t, e)
	card, _ := e.LumiPreview("homepage")
	req := sign(card, lumiTestOwner, "aaaaaaaaaaaa", e.Now().Unix())
	for _, uid := range []int{0, -1} {
		if _, err := e.LumiUpdate(t.Context(), req, uid, nil); !errors.Is(err, errLumiDenied) {
			t.Errorf("as uid %d: %v", uid, err)
		}
	}
	op, err := e.newOp("update", "homepage", catalog.Settings{}, Root)
	if err != nil {
		t.Fatal(err)
	}
	op.State, op.By = "done", Who{Via: "page", UID: 990, Name: "someone", Approval: "bbbbbbbbbbbb"}
	if err := e.save(op); err != nil {
		t.Fatal(err)
	}
	if id, err := e.LumiOperation("bbbbbbbbbbbb", "homepage"); err == nil && id != "" {
		t.Errorf("a lookup answered with an op that isn't Lumi's: %s", id)
	}
	var lines []string
	e.Log = func(_, line string) { lines = append(lines, line) }
	if op, err := e.LumiUpdate(t.Context(), req, 991, nil); err != nil || op.State != "done" {
		t.Fatalf("%s %v", op.State, err)
	}
	all := strings.Join(lines, "\n")
	if !strings.Contains(all, "from Lumi") || strings.Contains(all, lumiTestOwner) || strings.Contains(all, req.ID) {
		t.Errorf("the op's log: %q", all)
	}
}

// What an approval rests on may change between LumiUpdate's look at it before
// the lock and the one under it, which decides: refused, and still unspent.
func TestLumiApprovalIsCheckedAgainUnderTheLock(t *testing.T) {
	e, d, _, _ := updateFixture(t)
	sign := lumiSigner(t, e)
	card, _ := e.LumiPreview("homepage")
	policy := filepath.Join(e.StateDir, "lumi-updates.json")
	u, err := e.UpdateList()
	if err != nil {
		t.Fatal(err)
	}
	now := e.Now()
	for name, tc := range map[string]struct{ change, back func() error }{
		"approvals turned off": {
			func() error { return os.Rename(policy, policy+".off") },
			func() error { return os.Rename(policy+".off", policy) },
		},
		"another candidate": {
			func() error {
				changed := u
				changed.Entries = append([]EntryState(nil), u.Entries...)
				for i := range changed.Entries {
					changed.Entries[i].Candidate = iid("f")
				}
				return e.writeUpdates(changed)
			},
			func() error { return e.writeUpdates(u) },
		},
		"an op left unfinished": {
			func() error {
				op, err := e.newOp("remove", "bazarr", catalog.Settings{}, Root)
				if err != nil {
					return err
				}
				op.State = "rollback_failed"
				return e.save(op)
			},
			func() error { return os.RemoveAll(e.journalDir()) },
		},
		"its day's two started": {
			func() error {
				for i := range 2 {
					op, err := e.newOp("update", "homepage", catalog.Settings{}, Who{Via: "lumi", UID: 991, Name: lumiTestOwner, Approval: fmt.Sprintf("%012x", i)})
					if err != nil {
						return err
					}
					op.State = "done"
					if err := e.save(op); err != nil {
						return err
					}
				}
				return nil
			},
			func() error { return os.RemoveAll(e.journalDir()) },
		},
		"its minute over": {
			func() error { e.Now = func() time.Time { return now.Add(2 * time.Minute) }; return nil },
			func() error { e.Now = func() time.Time { return now }; return nil },
		},
	} {
		t.Run(name, func(t *testing.T) {
			e.Now = func() time.Time { return now }
			req := sign(card, lumiTestOwner, "aaaaaaaaaaaa", now.Unix())
			called := false
			e.lumiChecked = func() {
				called = true
				if err := tc.change(); err != nil {
					t.Fatal(err)
				}
			}
			op, err := e.LumiUpdate(t.Context(), req, 991, nil)
			e.lumiChecked = nil
			if !called || err == nil || errors.Is(err, ErrBusy) || op.ID != "" {
				t.Errorf("called %t: %q %v", called, op.ID, err)
			}
			if _, err := os.Stat(filepath.Join(e.StateDir, "lumi-press-"+req.ID)); !os.IsNotExist(err) {
				t.Errorf("spent: %v", err)
			}
			if err := tc.back(); err != nil {
				t.Fatal(err)
			}
		})
	}
	neverChanged(t, d)
}

// A genuine approval that can't start anything is refused before the lock too:
// unspent, it could be sent again and again for its minute, just when root
// needs recover.
func TestLumiRefusedApprovalNeverTakesTheLock(t *testing.T) {
	e, d, _, _ := updateFixture(t)
	sign := lumiSigner(t, e)
	card, _ := e.LumiPreview("homepage")
	req := sign(card, lumiTestOwner, "aaaaaaaaaaaa", e.Now().Unix())
	locked := func() error {
		e.mu.Lock()
		defer e.mu.Unlock()
		_, err := e.LumiUpdate(t.Context(), req, 991, nil)
		return err
	}
	op, err := e.newOp("remove", "bazarr", catalog.Settings{}, Root)
	if err != nil {
		t.Fatal(err)
	}
	op.State = "rollback_failed"
	if err := e.save(op); err != nil {
		t.Fatal(err)
	}
	if err := locked(); err == nil || errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "wasn't finished") {
		t.Errorf("beside an op not put back: %v", err)
	}
	op.State = "abandoned"
	if err := e.save(op); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		op, err := e.newOp("update", "homepage", catalog.Settings{}, Who{Via: "lumi", UID: 991, Name: lumiTestOwner, Approval: fmt.Sprintf("%012x", i)})
		if err != nil {
			t.Fatal(err)
		}
		op.State = "done"
		if err := e.save(op); err != nil {
			t.Fatal(err)
		}
	}
	if err := locked(); !errors.Is(err, errLumiLimit) {
		t.Errorf("past the day's two: %v", err)
	}
	neverChanged(t, d)
}

// Which refusals of a genuine approval are logged, and with which reason.
func TestLumiRefusalLogReasons(t *testing.T) {
	e, d, _, _ := updateFixture(t)
	sign := lumiSigner(t, e)
	card, _ := e.LumiPreview("homepage")
	var lines []string
	e.Log = func(op, line string) {
		if op == "" {
			lines = append(lines, line)
		}
	}
	send := func(req LumiRequest) error { _, err := e.LumiUpdate(t.Context(), req, 991, nil); return err }
	want := func(what string, reasons ...string) {
		t.Helper()
		ok := len(lines) == len(reasons)
		for i := range reasons {
			ok = ok && strings.Contains(lines[i], reasons[i])
		}
		if !ok {
			t.Errorf("%s: %q, want %q", what, lines, reasons)
		}
		lines = nil
	}
	now := e.Now().Unix()

	late := sign(card, lumiTestOwner, "aaaaaaaaaaa1", now-61)
	if err := send(late); !errors.Is(err, errLumiDenied) || !errors.Is(send(late), errLumiDenied) {
		t.Errorf("late: %v", err)
	}
	want("late, twice", "within the last minute")

	e.checks.mu.Lock()
	n := e.startCheck(e.Now())
	e.checks.mu.Unlock()
	if err := send(sign(card, lumiTestOwner, "aaaaaaaaaaa2", now)); !errors.Is(err, errLumiDenied) {
		t.Errorf("during a check: %v", err)
	}
	e.endCheck(n)
	want("during a check", "check was under way")

	// Busy first doesn't use up the line for a later reason.
	req := sign(card, lumiTestOwner, "aaaaaaaaaaa3", now)
	e.mu.Lock()
	for range 2 {
		if err := send(req); !errors.Is(err, ErrBusy) {
			t.Errorf("busy: %v", err)
		}
	}
	e.mu.Unlock()
	want("busy, twice", ErrBusy.Error())
	op, err := e.newOp("remove", "bazarr", catalog.Settings{}, Root)
	if err != nil {
		t.Fatal(err)
	}
	op.State = "running"
	if err := e.save(op); err != nil {
		t.Fatal(err)
	}
	if err := send(req); !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), op.ID) {
		t.Errorf("beside an op under way: %v", err)
	}
	if _, _, err := e.LumiCheck(); err != ErrBusy {
		t.Errorf("a check beside it, which the proposer reads whole: %v", err)
	}
	op.State = "rollback_failed"
	if err := e.save(op); err != nil {
		t.Fatal(err)
	}
	if err := send(req); err == nil {
		t.Error("started beside an op not put back")
	}
	want("busy before, then not", "wasn't finished")
	op.State = "abandoned"
	if err := e.save(op); err != nil {
		t.Fatal(err)
	}
	neverChanged(t, d)

	// Delivered twice at once: the one that ran isn't called refused.
	req = sign(card, lumiTestOwner, "aaaaaaaaaaa4", now)
	e.lumiChecked = func() {
		e.lumiChecked = nil
		if err := send(req); err != nil {
			t.Errorf("the other delivery: %v", err)
		}
	}
	if err := send(req); !errors.Is(err, errLumiDenied) {
		t.Errorf("the second delivery: %v", err)
	}
	want("delivered twice")
}

// An update that was journaled and put back has its op's own log, and isn't
// also called refused before anything changed.
func TestLumiPutBackIsNotLoggedAsRefused(t *testing.T) {
	e, d, p, old := updateFixture(t)
	sign := lumiSigner(t, e)
	card, _ := e.LumiPreview("homepage")
	var lines []string
	e.Log = func(op, line string) {
		if op == "" {
			lines = append(lines, line)
		}
	}
	p.answer = func(_, _ string) error {
		if d.container("homepage").id != old {
			return errors.New("new version didn't answer")
		}
		return nil
	}
	op, err := e.LumiUpdate(t.Context(), sign(card, lumiTestOwner, "aaaaaaaaaaaa", e.Now().Unix()), 991, nil)
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("%s %v", op.State, err)
	}
	if strings.Contains(strings.Join(lines, "\n"), "refused") {
		t.Errorf("%q", lines)
	}
}

// Lumi's 15 minutes start when its check ends: one slower than that can't be
// followed by another at once. A person's still count from the start.
func TestLumiCheckWaitsFromTheEndOfItsLast(t *testing.T) {
	e, _, _, _ := updateFixture(t)
	at := e.Now()
	e.Now = func() time.Time { return at }
	run, _, err := e.LumiCheck()
	if err != nil {
		t.Fatal(err)
	}
	e.checkUnlocked = func() {
		// As the check ends: its lock and its mark are gone, and only
		// Lumi's own is left.
		e.endCheck(e.checks.n)
		at = at.Add(checkNowEvery + time.Minute)
		if _, _, err := e.LumiCheck(); !errors.Is(err, ErrBusy) {
			t.Errorf("as it ends: %v", err)
		}
	}
	run(t.Context())
	e.checkUnlocked = nil
	var soon *ErrCheckSoon
	if _, _, err := e.LumiCheck(); !errors.As(err, &soon) || soon.Wait != checkNowEvery {
		t.Errorf("right after a slow one: %v", err)
	}
	run, _, err = e.CheckNow()
	if err != nil {
		t.Fatalf("a person's: %v", err)
	}
	run(t.Context())
}

func TestLumiImageVersions(t *testing.T) {
	e, d, _, old := datedUpdateFixture(t)
	sign := lumiSigner(t, e)
	card, enabled := e.LumiPreview("homepage")
	if !enabled || !strings.HasPrefix(card, "**Update homepage**\nContainers: homepage\n") ||
		!strings.Contains(card, "**Running** · image version `v1.2.3` · build 2026-11-20 08:00 UTC\n`"+old+"`") ||
		!strings.Contains(card, "**Candidate** · image version `1.2.4-ls331` · build 2026-12-06 02:00 UTC\n`"+iid("e")+"`") {
		t.Fatal(card)
	}
	// Approval uses the same saved scan even if Docker is missing labels now.
	d.imageLabels = nil
	req := sign(card, lumiTestOwner, "aaaaaaaaaaaa", e.Now().Unix())
	if op, err := e.LumiUpdate(t.Context(), req, 991, nil); err != nil || op.State != "done" {
		t.Fatalf("signed version card: %s %v", op.State, err)
	}
}

func TestLumiUntrustedImageVersions(t *testing.T) {
	e, d, _, old := datedUpdateFixture(t)
	lumiSigner(t, e)
	bad := "1.2.3\n**Approve** @everyone"
	d.imageLabels = map[string]string{old: bad, iid("e"): "latest"}
	must(t, e.NightlyCheck(t.Context()))
	st := stateOf(t, e, "homepage")
	if st.RunningImageVersion != "" || st.CandidateImageVersion != "" {
		t.Fatal("stored invalid versions")
	}
	// Even a manually edited cache cannot inject text into a card.
	u, err := e.UpdateList()
	must(t, err)
	st.CandidateImageVersion = bad
	u.Entries = []EntryState{st}
	must(t, e.writeUpdates(u))
	card, enabled := e.LumiPreview("homepage")
	if !enabled || strings.Contains(card, "image version") || strings.Contains(card, "everyone") ||
		!strings.Contains(card, old) || !strings.Contains(card, iid("e")) || !strings.Contains(card, "2026-12-06 02:00 UTC") {
		t.Fatal(card)
	}
}

func TestLumiLookupRejectsAmbiguousApproval(t *testing.T) {
	e, _, _, _ := updateFixture(t)
	const app = "homepage"
	by := Who{Via: "lumi", UID: 991, Name: lumiTestOwner, Approval: "aaaaaaaaaaaa"}
	for i := 0; i < 2; i++ {
		op, err := e.newOp("update", app, catalog.Settings{}, by)
		must(t, err)
		op.State = "done"
		must(t, e.save(op))
	}
	if got, err := e.LumiLookup(by.Approval, app); err == nil || got != (LumiResult{}) {
		t.Fatalf("ambiguous approval: %+v %v", got, err)
	}
}

func TestLumiLookupAfterRollbackFailure(t *testing.T) {
	e, d, p, _ := updateFixture(t)
	sign := lumiSigner(t, e)
	card, _ := e.LumiPreview("homepage")
	req := sign(card, lumiTestOwner, "aaaaaaaaaaaa", e.Now().Unix())
	failNew(p, d, "homepage")
	d.onUp = func([]string) { d.composeVersion = "5.9.0" } // blocks rollback
	op, err := e.LumiUpdate(t.Context(), req, 991, nil)
	if err == nil || op.State != "rollback_failed" {
		t.Fatalf("operation: %s %v", op.State, err)
	}
	must(t, os.Remove(filepath.Join(e.StateDir, "lumi-updates.json")))
	check := func(state string) {
		t.Helper()
		if got, err := e.LumiLookup(req.ID, req.App); err != nil || got != (LumiResult{Op: op.ID, State: state, Phase: phaseProbing}) {
			t.Fatalf("lookup after %s: %+v %v", state, got, err)
		}
	}
	check("rollback_failed")
	must(t, e.Abandon(op.ID, "private note"))
	check("abandoned")
}
