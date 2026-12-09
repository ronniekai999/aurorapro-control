package api

// Container updates (plans/pending/container-updates.md), step 1.1: the
// list and Check now, root's routes for now (the page's come with step 2.1,
// Lumi's with step 3.1).

import (
	"context"
	"errors"
	"net/http"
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

// checkUpdates is Check now: 202 at once, the check running in the
// background on the engine's lifetime (tracked, so a stop waits for it as
// for an op); 409 while an op or another check holds the engine's lock; 429
// within 15 minutes of the last one asked for that got past its first reads
// (engine.CheckNow).
func (s *Server) checkUpdates(w http.ResponseWriter, _ *http.Request) {
	run, started, err := s.Engine.CheckNow()
	var soon *engine.ErrCheckSoon
	switch {
	case errors.Is(err, engine.ErrBusy):
		fail(w, 409, err)
		return
	case errors.As(err, &soon):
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

// ApplyRequest is an update of one entry (root's, aurora-store updates
// apply): the image ids the caller showed, so the engine refuses when either
// has changed since (rule 4).
type ApplyRequest struct {
	Name      string `json:"name"`
	Running   string `json:"running"`
	Candidate string `json:"candidate"`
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
	by, err := who(r, "", false)
	if err != nil {
		fail(w, 400, err)
		return
	}
	s.start(w, func(started func(string)) error {
		_, err := s.Engine.Update(s.Ctx, req.Name, req.Running, req.Candidate, by, started)
		return err
	})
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

// UpdateAllRequest is an Update all run (step 1.4, root's: aurora-store
// updates apply --all): each entry with the image ids the caller read from
// the list, so an entry whose images changed since is skipped.
type UpdateAllRequest struct {
	Entries []engine.RunEntry `json:"entries"`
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
	by, err := who(r, "", false)
	if err != nil {
		fail(w, 400, err)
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
	err = ev.err
	if err == nil {
		err = errors.New("the run ended before it was recorded")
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
