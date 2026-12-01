package api

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

func apiStatus(err error) int {
	var e *Error
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// A draft's review is a page route: root and the page review a waiting
// draft by its draft id with its two choices, and get its draft part back.
func TestADraftIsReviewedByItsDraftID(t *testing.T) {
	c, _, _, uid := setupAs(t, slowProbe{})
	ctx := context.Background()
	var p Proposed
	if err := c.Do(ctx, "POST", "/v1/propose", freshRSS(), &p); err != nil {
		t.Fatal(err)
	}
	for _, caller := range []int64{0, pageUID} {
		uid.Store(caller)
		var rv engine.Review
		req := Request{Draft: p.ID, Choices: &catalog.Choices{LibraryWrite: true}, User: "ronnie"}
		if err := c.Do(ctx, "POST", "/v1/review", req, &rv); err != nil {
			t.Fatalf("uid %d: %v", caller, err)
		}
		if rv.App != "freshrss" || rv.Draft == nil || rv.Draft.ID != p.ID || !rv.Draft.Choices.LibraryWrite || rv.Draft.HostPort != catalog.DraftPortMin || rv.Draft.Proposed.Label != "Proposed from the command line" {
			t.Errorf("uid %d: %+v %+v", caller, rv, rv.Draft)
		}
	}
	uid.Store(0)
	for _, rq := range []struct {
		name   string
		req    Request
		status int
		reason string
	}{
		{"an app and a draft", Request{App: "freshrss", Draft: p.ID}, 400, ""},
		{"choices without a draft", Request{App: "bazarr", Choices: &catalog.Choices{}}, 400, ""},
		{"an unknown draft", Request{Draft: "20261128T090000000000000-nope"}, 404, engine.ReasonDraftUnknown},
		{"a Kuma check", Request{Draft: p.ID, Settings: &catalog.Settings{Subdomain: "freshrss", Group: "Run the server", Kuma: true}}, 400, ""},
	} {
		err := c.Do(ctx, "POST", "/v1/review", rq.req, nil)
		if apiStatus(err) != rq.status || apiReason(err) != rq.reason {
			t.Errorf("%s: %v (status %d)", rq.name, err, apiStatus(err))
		}
	}
	if err := c.Do(ctx, "POST", "/v1/discard", DiscardRequest{ID: p.ID}, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Do(ctx, "POST", "/v1/review", Request{Draft: p.ID}, nil); apiStatus(err) != 409 || apiReason(err) != engine.ReasonDraftDiscarded {
		t.Errorf("a discarded draft: %v", err)
	}
	// Installing a draft is step 1.4's: refused for now, whatever else the
	// request says.
	if err := c.Do(ctx, "POST", "/v1/install", Request{Draft: p.ID, Hash: "x"}, nil); apiStatus(err) != 400 || !strings.Contains(err.Error(), "can't be installed yet") {
		t.Errorf("a draft's install: %v", err)
	}
}

// A draft's refusals carry their reason and their status: 400 for a draft
// that breaks a rule, 404 for one that isn't there, 409 for the rest.
func TestDraftRefusalsCarryTheirStatus(t *testing.T) {
	c, e := setup(t, slowProbe{})
	ctx := context.Background()
	var p Proposed
	if err := c.Do(ctx, "POST", "/v1/propose", freshRSS(), &p); err != nil {
		t.Fatal(err)
	}
	taken := freshRSS()
	taken.Image = "sonarr"
	for _, rq := range []struct {
		name, path string
		body       any
		status     int
		reason     string
	}{
		{"a second live draft", "/v1/propose", freshRSS(), 409, engine.ReasonDraftLive},
		{"a taken name", "/v1/propose", taken, 400, engine.ReasonDraftInvalid},
		{"bad JSON", "/v1/propose", json.RawMessage(`{"image":1}`), 400, engine.ReasonDraftInvalid},
		{"an unknown draft", "/v1/discard", DiscardRequest{ID: "nope"}, 404, engine.ReasonDraftUnknown},
	} {
		err := c.Do(ctx, "POST", rq.path, rq.body, nil)
		if apiStatus(err) != rq.status || apiReason(err) != rq.reason {
			t.Errorf("%s: %v (status %d)", rq.name, err, apiStatus(err))
		}
	}
	if err := c.Do(ctx, "POST", "/v1/discard", DiscardRequest{ID: p.ID}, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Do(ctx, "POST", "/v1/discard", DiscardRequest{ID: p.ID}, nil); apiStatus(err) != 409 || apiReason(err) != engine.ReasonDraftDiscarded {
		t.Errorf("twice: %v", err)
	}
	// A kept draft whose name was taken since (written by hand: proposing
	// it is refused) is refused at its review: 400.
	sd := engine.StoredDraft{ID: "20261128T090000000000000-sonarr", Draft: taken, Proposed: time.Now().UTC(), By: engine.ProposerRoot}
	b, _ := json.Marshal(sd)
	if err := os.WriteFile(filepath.Join(e.StateDir, "drafts", sd.ID+".json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Do(ctx, "POST", "/v1/review", Request{Draft: sd.ID}, nil); apiStatus(err) != 400 || apiReason(err) != engine.ReasonDraftInvalid {
		t.Errorf("a draft whose name was taken since: %v", err)
	}
}

// An installed draft is listed with its address and folder, and its undo
// passes remove's first check from its record alone (its draft's file
// gone); a draft never installed doesn't, and a draft's tile takes no key.
func TestAnInstalledDraftsRecordIsEnoughForItsUndo(t *testing.T) {
	c, e := setup(t, slowProbe{})
	ctx := context.Background()
	id := "20261128T090000000000000-freshrss"
	rec := engine.Record{App: "freshrss", Settings: catalog.Settings{Subdomain: "rss", Group: "Run the server"},
		Image: catalog.DraftImage("freshrss"), Op: "x", Draft: id, HostPort: 9100}
	b, _ := json.Marshal(rec)
	dir := filepath.Join(e.StackDir, "apps", "freshrss")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "store.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	var apps []InstalledApp
	if err := c.Do(ctx, "GET", "/v1/installed", nil, &apps); err != nil || len(apps) != 1 {
		t.Fatalf("%v %+v", err, apps)
	}
	if a := apps[0]; a.Draft != id || a.Address != "https://rss.example.org" || !strings.HasSuffix(a.AppData, "/appdata/freshrss") {
		t.Errorf("listed as %+v", a)
	}
	if _, err := e.Removable("freshrss"); err != nil {
		t.Errorf("removable: %v", err)
	}
	// The page's undo gets past the first check (to who asked, here).
	if err := c.Do(ctx, "POST", "/v1/remove", Request{App: "grocy"}, nil); err == nil || !strings.Contains(err.Error(), "isn't installed by the Store") {
		t.Errorf("an app never installed: %v", err)
	}
	// A draft proposed and never installed: the same, never "use the Store page".
	g := freshRSS()
	g.Image = "grocy"
	if err := c.Do(ctx, "POST", "/v1/propose", g, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Do(ctx, "POST", "/v1/remove", Request{App: "grocy"}, nil); err == nil || !strings.Contains(err.Error(), "isn't installed by the Store") {
		t.Errorf("a waiting draft's undo: %v", err)
	}
	if err := c.Do(ctx, "POST", "/v1/remove", Request{App: "freshrss", Draft: id}, nil); apiStatus(err) != 400 || !strings.Contains(err.Error(), "names the app only") {
		t.Errorf("an undo naming a draft: %v", err)
	}
	if err := c.Do(ctx, "POST", "/v1/tilekey", TileKeyRequest{App: "freshrss", Key: fakeTileKey}, nil); err == nil || !strings.Contains(err.Error(), "whose tile takes no key") {
		t.Errorf("a draft's tile key: %v", err)
	}
}
