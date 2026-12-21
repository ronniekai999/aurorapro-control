package page

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

const updatesPath = "/updates"

type updatesView struct {
	Groups     []updateGroup
	Ready      []engine.RunEntry
	Manual     []string
	RunLimit   int
	LastRun    engine.Run
	Checked    time.Time
	Asked      string
	Note       string
	Checking   bool
	Busy       bool
	CheckAgain time.Time
	WaitMS     int64
}

type updateGroup struct {
	ID, Label string
	Entries   []updateEntry
}

type updateEntry struct {
	engine.EntryState
	Tone, Action string
}

var updateImageID = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

func validUpdateEntry(entry engine.RunEntry) bool {
	return catalog.ValidID(entry.Name) && updateImageID.MatchString(entry.Running) &&
		updateImageID.MatchString(entry.Candidate) && entry.Running != entry.Candidate
}

func updatesViewFor(list engine.Updates, now time.Time) *updatesView {
	v := &updatesView{
		Checked: list.Checked, Asked: list.Asked, Note: list.Note, Checking: list.Checking, Busy: list.Checking,
		RunLimit: engine.MaxRunEntries,
		Groups: []updateGroup{
			{ID: engine.GroupStore, Label: "Store apps"},
			{ID: engine.GroupMedia, Label: "Media apps"},
			{ID: engine.GroupMonitoring, Label: "Monitoring"},
			{ID: engine.GroupPlumbing, Label: "Plumbing"},
		},
	}
	if wait := list.CheckAgain.Sub(now); !list.CheckAgain.IsZero() && wait > 0 {
		v.CheckAgain = list.CheckAgain
		v.WaitMS = wait.Milliseconds() + 1
	}
	for _, run := range list.Runs {
		if engine.IsRunID(run.ID) && (v.LastRun.ID == "" || run.Started.After(v.LastRun.Started)) {
			v.LastRun = run
		}
		v.Busy = v.Busy || run.State == engine.RunRunning
	}
	for _, entry := range list.Entries {
		item := updateEntry{EntryState: entry, Tone: "amber"}
		form := engine.RunEntry{Name: entry.Name, Running: entry.Running, Candidate: entry.Candidate}
		switch entry.State {
		case engine.StateCurrent, engine.StatePinned:
			item.Tone = "green"
		case engine.StateUpdate, engine.StateFailed:
			if entry.State == engine.StateUpdate {
				item.Tone = "teal"
			}
			if entry.FirstUpdateRequired {
				v.Manual = append(v.Manual, entry.Name)
			} else if validUpdateEntry(form) && !entry.TooBig {
				if entry.State == engine.StateFailed {
					item.Action = "Try again"
				} else {
					item.Action = "Update"
					v.Ready = append(v.Ready, form)
				}
			}
		}
		for i := range v.Groups {
			if v.Groups[i].ID == entry.Group {
				v.Groups[i].Entries = append(v.Groups[i].Entries, item)
			}
		}
	}
	return v
}

func (p *Page) updatesPage(w http.ResponseWriter, r *http.Request) {
	p.renderUpdates(w, r, http.StatusOK, 0)
}

func (p *Page) renderUpdates(w http.ResponseWriter, r *http.Request, code int, retry time.Duration) {
	list, err := p.Engine.Updates(r.Context())
	if err != nil {
		p.updateUnavailable(w, r, err)
		return
	}
	now := p.now()
	if list.CheckAgain.IsZero() && retry > 0 {
		list.CheckAgain = now.Add(retry)
	}
	v := p.base(r, "Updates")
	v.Current, v.Updates = "updates", updatesViewFor(list, now)
	p.render(w, r, code, "updates", v)
}

func (p *Page) checkUpdates(w http.ResponseWriter, r *http.Request) {
	if err := p.Engine.CheckUpdates(r.Context(), signedIn(r)); err != nil {
		var ae *api.Error
		if errors.As(err, &ae) && ae.Status == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", strconv.FormatInt(int64(ae.RetryAfter/time.Second), 10))
			p.renderUpdates(w, r, http.StatusTooManyRequests, ae.RetryAfter)
			return
		}
		p.updateFailure(w, r, err)
		return
	}
	http.Redirect(w, r, updatesPath, http.StatusSeeOther)
}

func (p *Page) applyUpdate(w http.ResponseWriter, r *http.Request) {
	entries := updateEntries(r)
	if len(entries) != 1 {
		p.badUpdateForm(w, r)
		return
	}
	entry := entries[0]
	req := api.ApplyRequest{Name: entry.Name, Running: entry.Running, Candidate: entry.Candidate, User: signedIn(r)}
	op, err := p.Engine.ApplyUpdate(r.Context(), req)
	if err != nil {
		p.updateFailure(w, r, err)
		return
	}
	if link := updateOpLink(entry.Name, op); link != "" {
		http.Redirect(w, r, link, http.StatusSeeOther)
		return
	}
	p.updateFailure(w, r, errors.New("the engine returned no valid update ID"))
}

func (p *Page) applyAll(w http.ResponseWriter, r *http.Request) {
	entries := updateEntries(r)
	if len(entries) == 0 {
		p.badUpdateForm(w, r)
		return
	}
	run, err := p.Engine.ApplyAll(r.Context(), api.UpdateAllRequest{Entries: entries, User: signedIn(r)})
	if err != nil {
		p.updateFailure(w, r, err)
		return
	}
	if engine.IsRunID(run) {
		http.Redirect(w, r, updatesPath+"/runs/"+run, http.StatusSeeOther)
		return
	}
	p.updateFailure(w, r, errors.New("the engine returned no valid run ID"))
}

// updateEntries takes the image IDs on the submitted form verbatim. A newer
// check may have changed them in the meantime. The engine decides whether
// those exact IDs still match an update it can run.
func updateEntries(r *http.Request) []engine.RunEntry {
	if err := r.ParseForm(); err != nil {
		return nil
	}
	names, running, candidates := r.PostForm["entry"], r.PostForm["running"], r.PostForm["candidate"]
	if len(names) > engine.MaxRunEntries || len(names) != len(running) || len(names) != len(candidates) {
		return nil
	}
	entries := make([]engine.RunEntry, 0, len(names))
	seen := make(map[string]bool, len(names))
	for i, name := range names {
		entry := engine.RunEntry{Name: name, Running: running[i], Candidate: candidates[i]}
		if seen[name] || !validUpdateEntry(entry) {
			return nil
		}
		seen[name] = true
		entries = append(entries, entry)
	}
	return entries
}

// newOp appends a number when an operation folder already exists.
var updateSuffix = regexp.MustCompile(`^-[0-9]{1,4}$`)

func updateOpLink(entry, id string) string {
	if !catalog.ValidID(entry) || !opIDRE.MatchString(id) {
		return ""
	}
	_, tail, _ := strings.Cut(id, "-")
	suffix, ok := strings.CutPrefix(tail, "update-"+entry)
	if !ok || (suffix != "" && !updateSuffix.MatchString(suffix)) {
		return ""
	}
	return "/apps/" + entry + "/ops/" + id
}

func (p *Page) badUpdateForm(w http.ResponseWriter, r *http.Request) {
	p.updateProblem(w, r, http.StatusBadRequest, "Invalid update request", "Reload the Updates tab and choose the apps again.")
}

func (p *Page) updateFailure(w http.ResponseWriter, r *http.Request, err error) {
	action := "The update"
	switch r.URL.Path {
	case "/updates/check":
		action = "The update check"
	case "/updates/apply-all":
		action = "Update all"
	}
	var ae *api.Error
	if errors.As(err, &ae) {
		switch {
		case ae.Reason == api.ReasonPageOff:
			p.updateUnavailable(w, r, err)
			return
		case ae.Status == http.StatusConflict:
			p.updateProblem(w, r, ae.Status, action+" couldn't start", "Check Updates and Activity for a check or operation in progress. If nothing is running, check the server for an unfinished operation before trying again.")
			return
		case ae.Status == http.StatusBadRequest && ae.Reason == api.ReasonRefused:
			// The engine's fixed words alone (store/api's pageRefusal).
			p.updateProblem(w, r, ae.Status, action+" didn't start", sentence(ae.Message)+". Reload the Updates tab for the latest state.")
			return
		case ae.Status == http.StatusBadRequest:
			p.updateProblem(w, r, ae.Status, action+" didn't start", "Reload the Updates tab for the latest state. If the operation is still refused, check the engine log on the server.")
			return
		}
	}
	p.logf("updates: the engine didn't confirm the request")
	p.updateProblem(w, r, http.StatusServiceUnavailable, action+" may have started", "Check the Updates tab and Activity before trying again.")
}

// Keep socket errors and gate diagnostics out of the Updates tab.
// ReasonRefused on an update POST is the only displayable engine error.
func (p *Page) updateUnavailable(w http.ResponseWriter, r *http.Request, err error) {
	var ae *api.Error
	if errors.As(err, &ae) && ae.Reason == api.ReasonPageOff {
		p.engineDown(w, r, &api.Error{Status: http.StatusServiceUnavailable, Reason: api.ReasonPageOff})
		return
	}
	p.logf("updates: the engine didn't return the requested data")
	p.updateProblem(w, r, http.StatusServiceUnavailable, "Updates are unavailable", "Try again later. If this continues, check the engine log on the server.")
}

func (p *Page) updateProblem(w http.ResponseWriter, r *http.Request, code int, title, message string) {
	v := p.base(r, title)
	v.Current = "updates"
	v.Problem = &problem{Code: code, Kind: "Updates", Title: title, Message: message,
		Back: updatesPath, BackText: "Back to Updates"}
	p.render(w, r, code, "problem", v)
}

func (p *Page) updateRunPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("run")
	if !engine.IsRunID(id) {
		p.notFound(w, r)
		return
	}
	run, err := p.Engine.UpdateRun(r.Context(), id)
	if err != nil {
		var ae *api.Error
		if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
			p.updateProblem(w, r, http.StatusNotFound, "Update run unavailable", "The Store keeps each Update all run for seven days.")
			return
		}
		p.updateUnavailable(w, r, err)
		return
	}
	if run.ID != id {
		p.updateUnavailable(w, r, errors.New("the engine returned a different run"))
		return
	}
	v := p.base(r, "Update all")
	v.Current, v.UpdateRun = "updates", &run
	p.render(w, r, http.StatusOK, "update-run", v)
}

func (p *Page) updateStatus(w http.ResponseWriter, r *http.Request) {
	list, err := p.Engine.Updates(r.Context())
	writeUpdateStatus(w, list.Checking, 0, err)
}

func (p *Page) updateRunStatus(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("run")
	if !engine.IsRunID(id) {
		http.NotFound(w, r)
		return
	}
	run, err := p.Engine.UpdateRun(r.Context(), id)
	if err == nil && run.ID != id {
		err = errors.New("the engine returned a different run")
	}
	writeUpdateStatus(w, run.State == engine.RunRunning, runProgress(&run), err)
}

// Every run entry can advance twice: first when it starts an operation, then
// when it records an outcome. Skips advance once.
func runProgress(run *engine.Run) int {
	progress := 0
	for _, entry := range run.Entries {
		if entry.Op != "" {
			progress++
		}
		if entry.Outcome != "" && entry.Outcome != engine.OutcomeNotReached {
			progress++
		}
	}
	return progress
}

func writeUpdateStatus(w http.ResponseWriter, running bool, progress int, err error) {
	if err != nil {
		http.Error(w, "The Store's status is unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Running  bool `json:"running"`
		Progress int  `json:"progress"`
	}{running, progress})
}
