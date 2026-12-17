package engine

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLumiSignedUpdate(t *testing.T) {
	e, d, _, old := updateFixture(t)
	const owner = "123456789012345678"
	key, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	card, enabled := e.LumiPreview("homepage")
	if enabled || !strings.Contains(card, old) || !strings.Contains(card, iid("e")) {
		t.Fatal(card, enabled)
	}
	config := fmt.Sprintf(`{"owner":"%s","public_key":"%x"}`, owner, key)
	if err := os.WriteFile(filepath.Join(e.StateDir, "lumi-updates.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.LumiPreview("homepage"); !ok {
		t.Fatal("no approval available")
	}
	sign := func(text, who string, when int64) LumiRequest {
		req := LumiRequest{App: "homepage", ID: strings.Repeat("a", 32), Pressed: when}
		msg := fmt.Sprintf("lumi-update-v1\n%s\n%s\n%d\n%x", who, req.ID, when, sha256.Sum256([]byte(text)))
		req.Signature = hex.EncodeToString(ed25519.Sign(priv, []byte(msg)))
		return req
	}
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
	u, err := e.UpdateList()
	if err != nil {
		t.Fatal(err)
	}
	st := stateOf(t, e, "homepage")
	for _, name := range []string{"caddy", "wg-easy", "tinyauth", "lumi", "all", "unknown", "sonarr"} {
		st.Name = name
		u.Entries = []EntryState{st}
		if err := e.writeUpdates(u); err != nil {
			t.Fatal(err)
		}
		text, _ := e.LumiPreview(name)
		if name == "sonarr" {
			if !strings.Contains(text, "sonarr, sonarr4k") {
				t.Fatalf("missing pair: %q", text)
			}
		} else if text != "" {
			t.Fatalf("offered %s", name)
		}
	}
}
