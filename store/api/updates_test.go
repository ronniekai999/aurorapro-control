package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/engine"
)

func TestTheUpdateRoutesAreRootsAndCheckNowRunsInTheBackground(t *testing.T) {
	c, _, _, uid := setupAs(t, nil)
	ctx := context.Background()
	uid.Store(pageUID)
	var u engine.Updates
	var ae *Error
	if err := c.Do(ctx, "GET", "/v1/updates", nil, &u); !errors.As(err, &ae) || ae.Status != 403 {
		t.Fatalf("the page can't read the list before step 2.1: %v", err)
	}
	if err := c.Do(ctx, "POST", "/v1/updates/check", struct{}{}, nil); !errors.As(err, &ae) || ae.Status != 403 {
		t.Fatalf("nor check: %v", err)
	}
	uid.Store(0)
	if err := c.Do(ctx, "GET", "/v1/updates", nil, &u); err != nil || !u.Checked.IsZero() || u.Entries == nil {
		t.Fatalf("before any check: %+v %v", u, err)
	}
	var started CheckStarted
	if err := c.Do(ctx, "POST", "/v1/updates/check", struct{}{}, &started); err != nil || !started.Checking {
		t.Fatalf("Check now: %+v %v", started, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if err := c.Do(ctx, "GET", "/v1/updates", nil, &u); err != nil {
			t.Fatal(err)
		}
		if !u.Checking {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the check never ended")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if u.Checked.IsZero() || u.Asked != "person" || len(u.Entries) == 0 {
		t.Fatalf("after it: %+v", u)
	}
	if err := c.Do(ctx, "POST", "/v1/updates/check", struct{}{}, nil); !errors.As(err, &ae) || ae.Status != 429 {
		t.Fatalf("a second within 15 minutes: %v", err)
	}
}

func TestTheNightlyCheckRunsAtItsTimeAndStopsWithTheEngine(t *testing.T) {
	_, e, srv, _ := setupAs(t, nil)
	// A clock 50 ms short of the next 03:17 in Indianapolis.
	shift := engine.NextNightly(time.Now()).Sub(time.Now()) - 50*time.Millisecond
	now := func() time.Time { return time.Now().Add(shift) }
	stop, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); srv.Nightly(stop, context.Background(), now) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		u, err := e.UpdateList()
		if err != nil {
			t.Fatal(err)
		}
		if !u.Checked.IsZero() && !u.Checking {
			if u.Asked != "schedule" {
				t.Fatalf("the nightly's list: %+v", u)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the nightly check never ran")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Nightly doesn't return once stopped")
	}
}

// blockRun holds every command until release is closed.
type blockRun struct{ release chan struct{} }

func (b blockRun) Run(ctx context.Context, _ string, _ ...string) (string, error) {
	select {
	case <-b.release:
	case <-ctx.Done():
	}
	return "", nil
}

func TestCheckNowAnswersAtOnceAndAStopWaitsForIt(t *testing.T) {
	c, e, srv, _ := setupAs(t, nil)
	release := make(chan struct{})
	e.Run = blockRun{release}
	var started CheckStarted
	if err := c.Do(context.Background(), "POST", "/v1/updates/check", struct{}{}, &started); err != nil || !started.Checking || started.Started.IsZero() {
		t.Fatalf("Check now answered %+v %v while its check runs on", started, err)
	}
	waited := make(chan struct{})
	go func() { srv.Wait(); close(waited) }()
	select {
	case <-waited:
		t.Fatal("a stop didn't wait for the check under way")
	case <-time.After(100 * time.Millisecond):
	}
	var ae *Error
	if err := c.Do(context.Background(), "POST", "/v1/updates/check", struct{}{}, nil); !errors.As(err, &ae) || ae.Status != 409 {
		t.Errorf("Check now while a check holds the lock: %v", err)
	}
	close(release)
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("the check never ended")
	}
}

func TestCheckNowIsRefusedWhileAnOpWasntPutBack(t *testing.T) {
	c, e, _, _ := setupAs(t, nil)
	dir := filepath.Join(e.StateDir, "journal", "20261205-000000-abcd")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "op.json"), []byte(`{"id":"20261205-000000-abcd","kind":"install","app":"bazarr","state":"rollback_failed"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var ae *Error
	if err := c.Do(context.Background(), "POST", "/v1/updates/check", struct{}{}, nil); !errors.As(err, &ae) || ae.Status != 409 || !strings.Contains(ae.Message, "put back") {
		t.Fatalf("Check now with an op not put back: %v", err)
	}
}
