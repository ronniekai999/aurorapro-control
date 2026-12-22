package api

// Container updates (plans/pending/container-updates.md): the main socket's
// list and update actions, for root and the gated Store page.

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/engine"
)

// forCaller trims an op for the caller: the page isn't handed an update's
// copies' record (each copied file's name, size, owner, mode and hash) or
// its folders' (their names, owners and modes), which it shows nowhere;
// root's answer, for the command line, keeps them. The op's update record is
// copied first, never changed in place: the engine may hand out its own
// (OpByID's ending the journal couldn't save).
func forCaller(r *http.Request, op *engine.Op) {
	if uid, ok := r.Context().Value(callerKey{}).(int); (ok && uid == 0) || op.Update == nil {
		return
	}
	u := *op.Update
	u.Copies, u.Dirs = nil, nil
	op.Update = &u
}

// CheckStarted answers Check now: the check runs on in the background.
type CheckStarted struct {
	Checking bool      `json:"checking"`
	Started  time.Time `json:"started"`
}

// updates is GET /v1/updates: the last check's outcome, with a check under
// way marked. It takes no lock, so it answers while an op or a check runs.
func (s *Server) updates(w http.ResponseWriter, _ *http.Request) {
	u, err := s.Engine.UpdateList()
	if err != nil {
		fail(w, 500, errors.New("the update list couldn't be read"))
		return
	}
	reply(w, 200, u)
}

// CheckRequest names the page's signed-in caller. Check history stores only
// whether a person or the schedule asked for it.
type CheckRequest struct {
	User string `json:"user,omitempty"`
}

// checkUpdates is Check now: 202 at once, the check running in the
// background on the engine's lifetime (tracked, so a stop waits for it as
// for an op); 409 while an op or another check holds the engine's lock; 429
// within 15 minutes of the last one asked for that got past its first reads
// (engine.CheckNow).
func (s *Server) checkUpdates(w http.ResponseWriter, r *http.Request) {
	// Root's command line sends no name; anyone else, or a request with no
	// caller at all, goes through who() and the page's gate (fail closed).
	uid, ok := r.Context().Value(callerKey{}).(int)
	if !ok || uid != 0 {
		var req CheckRequest
		if err := decode(r, &req); err != nil {
			fail(w, 400, errors.New("bad request: a check names who asked"))
			return
		}
		if _, ok := s.updateCaller(w, r, req.User); !ok {
			return
		}
	}
	s.beginCheck(w, !ok || uid != 0, s.Engine.CheckNow)
}

// beginCheck runs the check that start begins (CheckNow, or the proposer's
// LumiCheck). hideDetails answers a refusal in fixed words, for any caller
// but root.
func (s *Server) beginCheck(w http.ResponseWriter, hideDetails bool, start func() (func(context.Context), time.Time, error)) {
	run, started, err := start()
	if hideDetails && err != nil && !errors.Is(err, engine.ErrBusy) {
		var cooldown *engine.ErrCheckSoon
		if !errors.As(err, &cooldown) {
			fail(w, 409, errors.New("check unavailable"))
			return
		}
	}
	var soon *engine.ErrCheckSoon
	switch {
	case errors.Is(err, engine.ErrBusy):
		fail(w, 409, err)
		return
	case errors.As(err, &soon):
		w.Header().Set("Retry-After", strconv.FormatInt(int64((soon.Wait+time.Second-1)/time.Second), 10))
		fail(w, 429, err)
		return
	case err != nil:
		fail(w, 409, err) // the engine stopping, or an op not finished or put back (ready())
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		run(s.Ctx)
	}()
	reply(w, 202, CheckStarted{Checking: true, Started: started})
}

// Nightly runs the scheduled check at 03:17 in Indianapolis until stop is
// done, each check on ops (the engine's lifetime). It returns once stop is
// done and no check runs.
func (s *Server) Nightly(stop, ops context.Context, now func() time.Time) {
	for {
		next := engine.NextNightly(now())
		t := time.NewTimer(next.Sub(now()))
		select {
		case <-stop.Done():
			t.Stop()
			return
		case <-t.C:
		}
		if err := s.Engine.NightlyCheck(ops); err != nil && s.Engine.CheckLog != nil {
			s.Engine.CheckLog("nightly update check: " + err.Error())
		}
	}
}

// updateCaller gets the signed-in name for the journal and rechecks the
// page's Tinyauth gate before the engine accepts a write.
func (s *Server) updateCaller(w http.ResponseWriter, r *http.Request, user string) (engine.Who, bool) {
	by, err := who(r, user, true)
	if err != nil {
		fail(w, 400, err)
		return engine.Who{}, false
	}
	return by, s.pageMayChange(w, r, by)
}

// ApplyRequest names one entry and the image IDs shown to the caller. The
// engine refuses if either has changed since (rule 4).
type ApplyRequest struct {
	Name      string `json:"name"`
	Running   string `json:"running"`
	Candidate string `json:"candidate"`
	User      string `json:"user,omitempty"`
}

// applyUpdate starts an update and answers once it is journaled (202, with
// the op's id), or refused before that (409 while another op holds the
// engine's lock).
func (s *Server) applyUpdate(w http.ResponseWriter, r *http.Request) {
	var req ApplyRequest
	if err := decode(r, &req); err != nil || req.Name == "" {
		fail(w, 400, errors.New("bad request: an update names an entry and the image ids it showed"))
		return
	}
	by, ok := s.updateCaller(w, r, req.User)
	if !ok {
		return
	}
	s.start(w, func(started func(string)) error {
		told := false
		op, err := s.Engine.Update(s.Ctx, req.Name, req.Running, req.Candidate, by, func(id string) {
			told = true
			started(id)
		})
		return journaled(by, op, err, told, started)
	})
}

// journaled is an update's answer: one journaled whose start was never told
// (a save failed in between, so it was put back at once) is told now, so the
// caller gets its id, as Update all records it, never "refused before
// anything changed"; one refused before the journal is pageRefusal's.
func journaled(by engine.Who, op engine.Op, err error, told bool, started func(string)) error {
	if err != nil && op.ID != "" {
		if !told {
			started(op.ID)
		}
		return err
	}
	return pageRefusal(by, err)
}

// refusal is an update refused before anything changed, answered to the page
// in fixed words (ReasonRefused).
type refusal struct{ words string }

func (r refusal) Error() string { return r.words }

// pageRefusal turns a refusal of the page's update into its fixed words:
// the page shows them, and the engine's log keeps the whole error. Root's
// command line gets the error as it was; busy stays busy (409).
func pageRefusal(by engine.Who, err error) error {
	if err == nil || by.Via != "page" || errors.Is(err, engine.ErrBusy) {
		return err
	}
	return refusal{engine.RefusalWords(err)}
}

// failRefusal answers a refusal; it says whether err was one.
func failRefusal(w http.ResponseWriter, err error) bool {
	var rf refusal
	if !errors.As(err, &rf) {
		return false
	}
	reply(w, 400, apiError{Error: rf.words, Reason: ReasonRefused})
	return true
}

// ApplySettingsRequest names the entry whose compose settings, changed by
// hand, apply-settings makes its containers again with (step 1.2b, rule 3).
type ApplySettingsRequest struct {
	Name string `json:"name"`
}

// applySettings starts an apply-settings op and answers once it is journaled
// (202, with the op's id), or refused before that (409 while another op
// holds the engine's lock). Root's alone: the page and Lumi never offer it.
func (s *Server) applySettings(w http.ResponseWriter, r *http.Request) {
	var req ApplySettingsRequest
	if err := decode(r, &req); err != nil || req.Name == "" {
		fail(w, 400, errors.New("bad request: apply-settings names an entry"))
		return
	}
	by, err := who(r, "", false)
	if err != nil {
		fail(w, 400, err)
		return
	}
	s.start(w, func(started func(string)) error {
		_, err := s.Engine.ApplySettings(s.Ctx, req.Name, by, started)
		return err
	})
}

// UpdateAllRequest is an Update all run: the entries and image IDs shown
// to the caller. The engine skips entries whose images changed.
type UpdateAllRequest struct {
	Entries []engine.RunEntry `json:"entries"`
	User    string            `json:"user,omitempty"`
}

// RunStarted answers a run once it's recorded.
type RunStarted struct {
	Run string `json:"run"`
}

// updateAll starts a run on the engine's lifetime and answers once it's
// recorded (202, with its id), or refused before that (409 while another op
// or a check holds the engine's lock). Each of its ops reads as running
// while it runs, as start's do.
func (s *Server) updateAll(w http.ResponseWriter, r *http.Request) {
	var req UpdateAllRequest
	if err := decode(r, &req); err != nil || len(req.Entries) == 0 {
		fail(w, 400, errors.New("bad request: Update all names the entries and the image ids it showed"))
		return
	}
	by, ok := s.updateCaller(w, r, req.User)
	if !ok {
		return
	}
	runAll := s.runAll
	if runAll == nil {
		runAll = s.Engine.UpdateAll
	}
	// One channel, in order: a run's start always comes before its end, so a
	// run that ended at once is still answered with its id.
	type event struct {
		id  string
		err error
	}
	events := make(chan event, 2)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		_, err := runAll(s.Ctx, req.Entries, by, s.runHooks(func(id string) { events <- event{id: id} }))
		events <- event{err: err}
	}()
	ev := <-events
	if ev.id != "" {
		reply(w, 202, RunStarted{Run: ev.id})
		return
	}
	code := 400
	if errors.Is(ev.err, engine.ErrBusy) {
		code = 409
	}
	err := ev.err
	if err == nil {
		err = errors.New("the run ended before it was recorded")
	}
	if code == 400 && failRefusal(w, pageRefusal(by, err)) {
		return
	}
	fail(w, code, err)
}

// runHooks are a run's: started gets its id, and each op is held (read as
// running) from its start to its end.
func (s *Server) runHooks(started func(string)) engine.RunHooks {
	return engine.RunHooks{
		Started: started,
		OpStarted: func(id string) {
			s.mu.Lock()
			if s.running == nil {
				s.running = map[string]bool{}
			}
			s.running[id] = true
			s.mu.Unlock()
		},
		OpEnded: func(id string) {
			s.mu.Lock()
			delete(s.running, id)
			s.mu.Unlock()
		},
	}
}
