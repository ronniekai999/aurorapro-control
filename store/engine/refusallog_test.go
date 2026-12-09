package engine

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

// An update or Update all refused before anything changed writes its whole
// refusal to the engine's log: the page shows only fixed words
// (RefusalWords, "the engine's log says why"), so the log is where the rest
// is. A busy engine isn't a refusal and writes nothing.
func TestARefusalBeforeAnythingChangedIsInTheEnginesLog(t *testing.T) {
	e, _, _, _ := updateFixture(t)
	var mu sync.Mutex
	var lines []string
	e.Log = func(_, l string) { mu.Lock(); lines = append(lines, l); mu.Unlock() }
	logged := func(want string) bool {
		mu.Lock()
		defer mu.Unlock()
		for _, l := range lines {
			if strings.Contains(l, want) {
				return true
			}
		}
		return false
	}
	page := Who{Via: "page", UID: 990, Name: "page-tester"}
	if _, err := e.Update(context.Background(), "nosuchapp", iid("1"), iid("2"), page, nil); err == nil {
		t.Fatal("an entry not on the list was updated")
	}
	if !logged(`update "nosuchapp": refused before anything changed: "nosuchapp" isn't on the Store's update list`) {
		t.Errorf("the update's refusal isn't logged: %q", lines)
	}
	if _, err := e.UpdateAll(context.Background(), []RunEntry{{Name: "Not An ID"}}, page, RunHooks{}); err == nil {
		t.Fatal("a run with a bad name started")
	}
	if !logged(`update all: refused before anything changed: "Not An ID" isn't an entry's name`) {
		t.Errorf("the run's refusal isn't logged: %q", lines)
	}
	for _, l := range lines {
		if strings.Contains(l, "page-tester") {
			t.Errorf("a log line names who asked: %q", l)
		}
	}
	// Busy: nothing to log.
	mu.Lock()
	lines = nil
	mu.Unlock()
	e.mu.Lock()
	_, err := e.Update(context.Background(), "homepage", iid("1"), iid("2"), page, nil)
	e.mu.Unlock()
	if err != ErrBusy || logged("refused") {
		t.Errorf("busy: %v, %q", err, lines)
	}
}

// refusalLog captures the engine's log.
func refusalLog(e *Engine) (has func(string) bool, reset func()) {
	var mu sync.Mutex
	var lines []string
	e.Log = func(_, l string) { mu.Lock(); lines = append(lines, l); mu.Unlock() }
	has = func(want string) bool {
		mu.Lock()
		defer mu.Unlock()
		for _, l := range lines {
			if strings.Contains(l, want) {
				return true
			}
		}
		return false
	}
	reset = func() { mu.Lock(); lines = nil; mu.Unlock() }
	return has, reset
}

// A journaled update that then failed or was put back is an op, with its own
// log: never logged as refused before anything changed. Nor is Update all
// asked while busy. An update refused by ready() (an op left unfinished)
// is logged as refused.
func TestOnlyARefusalBeforeTheJournalIsLoggedAsOne(t *testing.T) {
	e, _, _, _ := updateFixture(t)
	has, reset := refusalLog(e)
	page := Who{Via: "page", UID: 990, Name: "page-tester"}
	s := stateOf(t, e, "homepage")
	saves := 0
	e.failSave = func(*Op) error {
		if saves++; saves >= 2 {
			return errors.New("disk full")
		}
		return nil
	}
	op, err := e.Update(context.Background(), "homepage", s.Running, s.Candidate, page, nil)
	if err == nil || op.ID == "" {
		t.Fatalf("an update whose second save failed: %v (%q)", err, op.ID)
	}
	if has("refused before anything changed") {
		t.Error("a journaled update was logged as refused")
	}
	e.failSave = nil
	// That op wasn't recorded as ended (or the journal says it was put back
	// but the engine can't tell): either way the next update meets ready().
	reset()
	if _, err := e.Update(context.Background(), "homepage", s.Running, s.Candidate, page, nil); err == nil {
		t.Fatal("an update ran past ready()")
	} else if !has("update \"homepage\": refused before anything changed: " + err.Error()) {
		t.Errorf("ready()'s refusal isn't logged as one")
	}
	reset()
	e.mu.Lock()
	_, err = e.UpdateAll(context.Background(), []RunEntry{{Name: "homepage"}}, page, RunHooks{})
	e.mu.Unlock()
	if err != ErrBusy || has("refused") {
		t.Errorf("Update all while busy: %v", err)
	}
}
