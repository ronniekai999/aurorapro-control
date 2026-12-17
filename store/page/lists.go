package page

// The Installed and Activity tabs: what the engine has installed (its
// records), and its recent operations, newest first. Both only read. Neither
// shows the Tinyauth name an op was started with: the engine keeps it for
// the record, and only `aurora-store status` on the server shows it. An
// installed draft is listed as an app of its own (its page and its undo),
// found by its record's draft id; its ops link to their pages too.

import (
	"fmt"
	"net/http"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

// installedView is one installed app on the Installed tab.
type installedView struct {
	ID, Name, Summary string
	Badge, Tone       string
	Known             bool // in the catalog, or an installed draft: it has a page and an undo here
	Draft             bool // installed from a draft
	Address, Host     string
	Group             string
	Kuma              bool
	InstalledAt       time.Time
	AppData           string
	InstallOp         string // the install's op page, when the page can show it
	// TileKey: its tile's key is typed on its page; Tile: it's saved.
	TileKey, Tile bool
}

// activityView is one op on the Activity tab.
type activityView struct {
	ID, App, AppName string
	Badge, BadgeTone string
	Kind             string // "Install", "Undo", "Tile key", "Update", "Apply settings", or "Operation" for a kind the page doesn't know
	Draft            bool   // a draft's op
	Title            string // "Install Bazarr", "Undo Bazarr", "Tile key for Speedtest Tracker"
	State, Tone      string // the state in words, and its colour: run, ok, bad, warn
	From             string // "Store page", "Command line" or "Not recorded"
	Started          time.Time
	Took             string // how long it ran, once it has ended
	Link             string // its op page ("": the page can't show it)
}

// installedList is the Installed tab: the engine's installed records, each
// with what the catalog says of it.
func (p *Page) installedList(w http.ResponseWriter, r *http.Request) {
	v := p.base(r, "Installed")
	v.Current = "installed"
	apps, recs, nav, err := p.apps(r.Context())
	if err != nil {
		p.engineDown(w, r, err)
		return
	}
	v.Nav = nav
	byID := map[string]appView{}
	for _, a := range apps {
		byID[a.ID] = a
	}
	var drafts []engine.DraftView // read once, when a draft is installed
	for i, rec := range recs {
		iv := installedView{ID: rec.App, Name: rec.App, Group: rec.Settings.Group, Kuma: rec.Settings.Kuma,
			InstalledAt: rec.Installed, AppData: rec.AppData, Address: rec.Address}
		a, ok := byID[rec.App]
		if !ok && isDraftRecord(rec) {
			if drafts == nil {
				drafts = p.draftList(r.Context())
				if drafts == nil {
					drafts = []engine.DraftView{} // none listed: each from its record alone
				}
			}
			a, ok = p.installedDraftView(r.Context(), rec, drafts), true
			iv.Draft = true
		}
		if ok {
			iv.Known, iv.Name, iv.Summary, iv.Badge, iv.Tone = true, a.Name, a.Summary, a.Badge, a.Tone
			iv.TileKey, iv.Tile = a.TileKey != "", rec.Tile
			if opIDRE.MatchString(rec.Op) {
				iv.InstallOp = "/apps/" + rec.App + "/ops/" + rec.Op
			}
		} else {
			iv.Badge, iv.Tone = initials(rec.App), tones[i%len(tones)]
		}
		if iv.Address == "" && rec.Settings.Subdomain != "" {
			iv.Address = "https://" + rec.Settings.Subdomain + "." + p.Settings.Domain
		}
		if len(iv.Address) > len("https://") {
			iv.Host = iv.Address[len("https://"):]
		}
		v.Installed = append(v.Installed, iv)
	}
	p.render(w, r, http.StatusOK, "installed", v)
}

// activityList is the Activity tab: the engine's recent ops, newest first,
// as it lists them.
func (p *Page) activityList(w http.ResponseWriter, r *http.Request) {
	v := p.base(r, "Activity")
	v.Current = "activity"
	apps, _, nav, err := p.apps(r.Context())
	if err != nil {
		p.engineDown(w, r, err)
		return
	}
	ops, err := p.activity(r.Context())
	if err != nil {
		p.engineDown(w, r, err)
		return
	}
	nav.Activity = len(ops)
	v.Nav = nav
	byID := map[string]appView{}
	for _, a := range apps {
		byID[a.ID] = a
	}
	for i := range ops {
		v.Activity = append(v.Activity, newActivityView(ops[i], byID, i))
	}
	p.render(w, r, http.StatusOK, "activity", v)
}

func newActivityView(op engine.Op, apps map[string]appView, i int) activityView {
	av := activityView{ID: op.ID, App: op.App, AppName: op.App, Kind: "Operation", Started: op.Started}
	switch op.Kind {
	case "install":
		av.Kind = "Install"
	case "remove":
		av.Kind = "Undo"
	case "tilekey":
		av.Kind = "Tile key"
	case "update":
		av.Kind = "Update"
	case "apply_settings":
		av.Kind = "Apply settings"
	}
	a, known := apps[op.App]
	switch {
	case known && entryKind(op.Kind):
		av.AppName, av.Badge, av.BadgeTone = a.Name, a.Badge, a.Tone
		if opIDRE.MatchString(op.ID) {
			av.Link = "/apps/" + op.App + "/ops/" + op.ID
		}
	case entryKind(op.Kind) && catalog.ValidID(op.App):
		// An entry on the update list the catalog doesn't have: its op's
		// page finds it by the op (entryOpApp).
		av.Badge, av.BadgeTone = initials(op.App), draftTone(op.App)
		if opIDRE.MatchString(op.ID) {
			av.Link = "/apps/" + op.App + "/ops/" + op.ID
		}
	case known:
		av.AppName, av.Badge, av.BadgeTone = a.Name, a.Badge, a.Tone
		if opIDRE.MatchString(op.ID) {
			av.Link = "/apps/" + op.App + "/ops/" + op.ID
		}
	case engine.ValidDraftID(op.Draft) && catalog.ValidID(op.App):
		// A draft's op: its page finds the draft by the op (draftOpApp),
		// installed or not.
		av.Draft, av.Badge, av.BadgeTone = true, initials(op.App), draftTone(op.App)
		if opIDRE.MatchString(op.ID) {
			av.Link = "/apps/" + op.App + "/ops/" + op.ID
		}
	default:
		av.Badge, av.BadgeTone = initials(op.App), tones[i%len(tones)]
	}
	av.Title = av.Kind + " " + av.AppName
	switch op.Kind {
	case "tilekey":
		av.Title = "Tile key for " + av.AppName
	case "apply_settings":
		av.Title = "Apply settings for " + av.AppName
	}
	if op.Run != "" {
		// One of an Update all run's ops (step 1.4): a run has no line of
		// its own.
		av.Title += ", part of Update all"
	}
	if av.Draft {
		av.Title += ", from a draft"
	}
	// Where it came from, never who: the name stays in the engine's record.
	switch op.By.Via {
	case "lumi":
		av.From = "Lumi"
	case "page":
		av.From = "Store page"
	case "root":
		av.From = "Command line"
	default:
		av.From = "Not recorded" // journaled before the engine recorded it (2.1)
	}
	switch op.State {
	case "running":
		av.State, av.Tone = "Running", "run"
		if op.PuttingBack {
			av.State = "Putting back"
		}
	case "done":
		av.State, av.Tone = "Done", "ok"
		if entryKind(op.Kind) && len(op.Warnings) > 0 {
			// It may not have applied anything (PR #51's review).
			av.State, av.Tone = "Done, with warnings", "warn"
		}
	case "rolled_back":
		av.State, av.Tone = "Failed, put back", "bad"
		if op.Kind == "update" && !updatePutBackDone(op) {
			av.State = "Failed"
		}
	case "rollback_failed":
		av.State, av.Tone = "Put-back failed: needs the server", "bad"
	case "interrupted":
		av.State, av.Tone = "Stopped before it ended: needs the server", "warn"
	case "abandoned":
		av.State, av.Tone = "Set aside", "warn"
	default:
		av.State, av.Tone = op.State, "warn"
	}
	if !op.Ended.IsZero() && !op.Started.IsZero() && !op.Ended.Before(op.Started) {
		av.Took = took(op.Ended.Sub(op.Started))
	}
	return av
}

// took is a duration as the Activity tab says it: "8 s", "2 min 5 s".
func took(d time.Duration) string {
	s := int(d.Round(time.Second) / time.Second)
	switch {
	case s < 60:
		return fmt.Sprintf("%d s", s)
	case s < 3600:
		return fmt.Sprintf("%d min %d s", s/60, s%60)
	}
	return fmt.Sprintf("%d h %d min", s/3600, (s%3600)/60)
}

// initials is a badge for an app the catalog doesn't have (any more): its
// ID's first two letters.
func initials(id string) string {
	out := ""
	for _, r := range id {
		if r >= 'a' && r <= 'z' {
			r -= 'a' - 'A'
		}
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			out += string(r)
		}
		if len(out) == 2 {
			break
		}
	}
	if out == "" {
		return "?"
	}
	return out
}
