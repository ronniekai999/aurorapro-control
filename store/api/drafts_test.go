package api

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

func freshRSS() catalog.Draft {
	return catalog.Draft{Image: "freshrss", Summary: "A free, self-hostable aggregator for RSS feeds.",
		Category: "RSS", Version: "1.30.4-ls331", Built: "2026-11-15", Port: 80, Volumes: []string{"/config"}}
}

func apiReason(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Reason
	}
	return ""
}

func TestRootProposesListsAndDiscardsDrafts(t *testing.T) {
	c, _ := setup(t, slowProbe{})
	ctx := context.Background()
	var p Proposed
	if err := c.Do(ctx, "POST", "/v1/propose", freshRSS(), &p); err != nil || p.ID == "" {
		t.Fatalf("propose: %v %+v", err, p)
	}
	if err := c.Do(ctx, "POST", "/v1/propose", freshRSS(), nil); apiReason(err) != engine.ReasonDraftLive {
		t.Errorf("a second for the app: %v", err)
	}
	bad := freshRSS()
	bad.Image = "sonarr"
	if err := c.Do(ctx, "POST", "/v1/propose", bad, nil); apiReason(err) != engine.ReasonDraftInvalid {
		t.Errorf("a taken name: %v", err)
	}
	// A field a draft lacks is refused whole: no setting rides along.
	raw := json.RawMessage(`{"image":"grocy","summary":"x.","category":"RSS","version":"1","built":"2026-11-15","port":80,"volumes":["/config"],"env":[{"name":"DOCKER_MODS","value":"x"}]}`)
	if err := c.Do(ctx, "POST", "/v1/propose", raw, nil); apiReason(err) != engine.ReasonDraftInvalid {
		t.Errorf("a setting: %v", err)
	}
	var ds []engine.DraftView
	if err := c.Do(ctx, "GET", "/v1/drafts", nil, &ds); err != nil || len(ds) != 1 || ds[0].ID != p.ID || ds[0].By != engine.ProposerRoot {
		t.Fatalf("drafts: %v %+v", err, ds)
	}
	// A review of a draft from root (the command line) is refused: drafts
	// are reviewed on the Store page. cmd/aurora-store's
	// TestTheCommandLineSendsADraftToTheStorePage runs the command line.
	var rv engine.Review
	if err := c.Do(ctx, "POST", "/v1/review", Request{App: "freshrss"}, &rv); err == nil || !strings.Contains(err.Error(), "Store page") {
		t.Errorf("review of a draft: %v", err)
	}
	if err := c.Do(ctx, "POST", "/v1/discard", DiscardRequest{ID: "nope"}, nil); apiReason(err) != engine.ReasonDraftUnknown {
		t.Errorf("an unknown draft: %v", err)
	}
	if err := c.Do(ctx, "POST", "/v1/discard", DiscardRequest{ID: p.ID}, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Do(ctx, "POST", "/v1/discard", DiscardRequest{ID: p.ID}, nil); apiReason(err) != engine.ReasonDraftDiscarded {
		t.Errorf("twice: %v", err)
	}
	if err := c.Do(ctx, "GET", "/v1/drafts", nil, &ds); err != nil || ds[0].State != engine.DraftDiscarded {
		t.Fatalf("after the discard: %v %+v", err, ds)
	}
	// The catalog stays hand-made only.
	var apps []CatalogApp
	if err := c.Do(ctx, "GET", "/v1/catalog", nil, &apps); err != nil {
		t.Fatal(err)
	}
	for _, a := range apps {
		if a.ID == "freshrss" {
			t.Error("a draft in /v1/catalog")
		}
	}
}

// Propose is root's on this socket; the page gets the drafts list (Store
// drafts 1.6) and discard (1.7), naming who's signed in; nobody else gets
// any of them.
func TestTheDraftRoutesAreRootsOnly(t *testing.T) {
	c, _, _, uid := setupAs(t, slowProbe{})
	ctx := context.Background()
	for _, caller := range []int64{pageUID, 1234, 65532} {
		uid.Store(caller)
		for _, rq := range []struct {
			method, path string
			body         any
		}{
			{"POST", "/v1/propose", freshRSS()},
			{"GET", "/v1/drafts", nil},
			{"POST", "/v1/discard", DiscardRequest{ID: "20261128T090000000000000-nope", User: "tester"}},
		} {
			var e *Error
			err := c.Do(ctx, rq.method, rq.path, rq.body, nil)
			switch {
			case caller == pageUID && rq.path == "/v1/drafts":
				if err != nil {
					t.Errorf("the page %s %s: %v", rq.method, rq.path, err)
				}
			case caller == pageUID && rq.path == "/v1/discard":
				if apiStatus(err) != 404 || apiReason(err) != engine.ReasonDraftUnknown {
					t.Errorf("the page's discard of no draft: %v", err)
				}
			case !errors.As(err, &e) || e.Status != 403:
				t.Errorf("uid %d %s %s: %v", caller, rq.method, rq.path, err)
			}
		}
	}
	// The page's discard must say who is signed in.
	uid.Store(pageUID)
	if err := c.Do(ctx, "POST", "/v1/discard", DiscardRequest{ID: "20261128T090000000000000-nope"}, nil); apiStatus(err) != 400 {
		t.Errorf("a nameless discard from the page: %v", err)
	}
	uid.Store(0)
	var ds []engine.DraftView
	if err := c.Do(ctx, "GET", "/v1/drafts", nil, &ds); err != nil || len(ds) != 0 {
		t.Fatalf("root: %v %+v", err, ds)
	}
}

// The page installs a draft by its draft id, with its choices, as reviewed;
// the op records who, the draft id and the choices; a second install of it
// is refused with its reason; and the page discards another draft, which
// keeps the discarder's name in its file only.
func TestThePageInstallsAndDiscardsADraft(t *testing.T) {
	c, e, _, uid := setupAs(t, slowProbe{})
	ctx := context.Background()
	sd, err := e.Propose(freshRSS(), engine.ProposerLumi)
	if err != nil {
		t.Fatal(err)
	}
	uid.Store(pageUID)
	ch := catalog.Choices{StackNetwork: true}
	set := catalog.Settings{Subdomain: "rss", Group: "Run the server"}
	var rv engine.Review
	if err := c.Do(ctx, "POST", "/v1/review", Request{Draft: sd.ID, Choices: &ch, Settings: &set, User: "tester"}, &rv); err != nil {
		t.Fatal(err)
	}
	for name, req := range map[string]Request{
		"an app as well":    {Draft: sd.ID, App: "freshrss", Choices: &ch, Settings: &set, Hash: rv.Hash, User: "tester"},
		"a password":        {Draft: sd.ID, Choices: &ch, Settings: &set, Hash: rv.Hash, User: "tester", Password: "fake-password-123"},
		"no hash":           {Draft: sd.ID, Choices: &ch, Settings: &set, User: "tester"},
		"no name":           {Draft: sd.ID, Choices: &ch, Settings: &set, Hash: rv.Hash},
		"bad settings":      {Draft: sd.ID, Choices: &ch, Settings: &catalog.Settings{Subdomain: "Not Valid", Group: "Run the server"}, Hash: rv.Hash, User: "tester"},
		"other choices":     {Draft: sd.ID, Settings: &set, Hash: rv.Hash, User: "tester"},
		"choices, no draft": {App: "bazarr", Choices: &ch, Settings: &set, Hash: rv.Hash, User: "tester"},
	} {
		if err := c.Do(ctx, "POST", "/v1/install", req, nil); apiStatus(err) != 400 {
			t.Errorf("%s: %v", name, err)
		}
	}
	var st Started
	if err := c.Do(ctx, "POST", "/v1/install", Request{Draft: sd.ID, Choices: &ch, Settings: &set, Hash: rv.Hash, User: "tester"}, &st); err != nil {
		t.Fatal(err)
	}
	op := waitOp(t, c, st.Op)
	if op.State != "done" || op.App != "freshrss" || op.Draft != sd.ID || op.Choices != ch || op.By.Via != "page" || op.By.Name != "tester" {
		t.Fatalf("the op: %+v", op.Op)
	}
	err = c.Do(ctx, "POST", "/v1/install", Request{Draft: sd.ID, Choices: &ch, Settings: &set, Hash: rv.Hash, User: "tester"}, nil)
	if apiStatus(err) != 409 || apiReason(err) != engine.ReasonDraftInstalled {
		t.Errorf("installed again: %v", err)
	}
	// Discard another draft from the page.
	uid.Store(0)
	other := freshRSS()
	other.Image = "grocy"
	od, err := e.Propose(other, engine.ProposerLumi)
	if err != nil {
		t.Fatal(err)
	}
	uid.Store(pageUID)
	if err := c.Do(ctx, "POST", "/v1/discard", DiscardRequest{ID: od.ID, User: "tester"}, nil); err != nil {
		t.Fatal(err)
	}
	var ds []engine.DraftView
	if err := c.Do(ctx, "GET", "/v1/drafts", nil, &ds); err != nil {
		t.Fatal(err)
	}
	listed := map[string]string{}
	for _, d := range ds {
		listed[d.ID] = d.State
	}
	if listed[od.ID] != engine.DraftDiscarded || listed[sd.ID] != engine.DraftInstalled {
		t.Errorf("listed: %v", listed)
	}
	b, _ := json.Marshal(ds)
	if strings.Contains(string(b), "tester") {
		t.Error("the drafts list names who discarded one")
	}
	raw, err := os.ReadFile(filepath.Join(e.StateDir, "drafts", od.ID+".json"))
	if err != nil || !strings.Contains(string(raw), `"tester"`) {
		t.Errorf("the draft's file doesn't keep who discarded it: %v", err)
	}
}
