package engine

import (
	"context"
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
