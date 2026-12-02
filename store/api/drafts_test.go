package api

import (
	"context"
	"encoding/json"
	"errors"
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

// Propose and discard are root's on this socket: the page gets the drafts
// list only (Store drafts 1.6; discard is 1.7's), and nobody else any of
// them.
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
			{"POST", "/v1/discard", DiscardRequest{ID: "x"}},
		} {
			var e *Error
			err := c.Do(ctx, rq.method, rq.path, rq.body, nil)
			if caller == pageUID && rq.path == "/v1/drafts" {
				if err != nil {
					t.Errorf("the page %s %s: %v", rq.method, rq.path, err)
				}
				continue
			}
			if !errors.As(err, &e) || e.Status != 403 {
				t.Errorf("uid %d %s %s: %v", caller, rq.method, rq.path, err)
			}
		}
	}
	uid.Store(0)
	var ds []engine.DraftView
	if err := c.Do(ctx, "GET", "/v1/drafts", nil, &ds); err != nil || len(ds) != 0 {
		t.Fatalf("root: %v %+v", err, ds)
	}
}
