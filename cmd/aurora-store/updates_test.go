package main

// The command line's update output, and recover's arguments (container
// updates 1.2's review lows): status's lines for an update op, the update
// list's VERSION note, updates apply following its op to its end, and what
// recover takes after --restore-again.

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

// TestMain runs main itself when AURORA_STORE_TEST_ARGS is set (its
// arguments one to a line), so a test can see what a command line main
// refuses does: usage exits the process.
func TestMain(m *testing.M) {
	if a, ok := os.LookupEnv("AURORA_STORE_TEST_ARGS"); ok {
		os.Args = append([]string{"aurora-store"}, strings.Split(a, "\n")...)
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// fakeEngine serves h on a socket of its own and points the command line at
// it (AURORA_STORE_SOCKET).
func fakeEngine(t *testing.T, h http.HandlerFunc) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: h}
	go hs.Serve(ln)
	t.Cleanup(func() { hs.Close() })
	t.Setenv("AURORA_STORE_SOCKET", sock)
}

// printed runs f with its stdout read back, failing the test if f hasn't
// returned within 10 seconds (a follow that never ends).
func printed(t *testing.T, f func() error) (string, error) {
	t.Helper()
	out, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = out
	done := make(chan error, 1)
	go func() { done <- f() }()
	var ferr error
	select {
	case ferr = <-done:
	case <-time.After(10 * time.Second):
		os.Stdout = stdout
		t.Fatal("it never returned")
	}
	os.Stdout = stdout
	out.Close()
	b, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(b), ferr
}

func answer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// status of an update op names the version a self-updating entry ran before
// it (what to pin VERSION to) and what a whole copy left out, after the
// lines every op has; an op with neither, or no update at all, prints none.
func TestStatusShowsAnUpdatesSelfVersionAndWhatItsCopyLeftOut(t *testing.T) {
	const id = "20261207T080000000000000-update-plex"
	base := engine.Op{ID: id, Kind: "update", App: "plex", State: "rollback_failed", By: engine.Who{Via: "root"},
		Error: "plex didn't answer after it was put back", Warnings: []string{"a warning"}, Left: []string{"put_back plex: no"}}
	log := []string{"→ update plex (command line)", "✓ kept the running image"}
	head := "update plex: rollback_failed\nstarted from the command line\n→ update plex (command line)\n✓ kept the running image\n" +
		"error: plex didn't answer after it was put back\n! a warning\nnot put back yet: put_back plex: no\n"
	cases := []struct {
		name   string
		update *engine.UpdateRun
		want   string
	}{
		{"its version and what was left out", &engine.UpdateRun{SelfVersion: "1.40.0", Skipped: []string{"plex: link", "plex: Library/plex.sock"}},
			head + "it updates itself; the version it ran before the update: 1.40.0\n" +
				"left out of its copy (not a plain file): plex: link\n" +
				"left out of its copy (not a plain file): plex: Library/plex.sock\n"},
		{"neither", &engine.UpdateRun{}, head},
		{"no update record", nil, head},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			op := base
			op.Update = c.update
			fakeEngine(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/v1/ops/"+id {
					answer(w, 404, map[string]string{"error": "no such route"})
					return
				}
				answer(w, 200, api.OpStatus{Op: op, Log: log})
			})
			out, err := printed(t, func() error { return status([]string{id}) })
			if err != nil || out != c.want {
				t.Errorf("%v\n got %q\nwant %q", err, out, c.want)
			}
		})
	}
}

// The update list's WHY column says what a self-updating entry's VERSION
// means: latest or public, that it updates itself at every start, which the
// Store doesn't put back; anything else, that it's pinned; after the check's
// reason when there is one.
func TestTheUpdateListSaysWhatAVersionMeans(t *testing.T) {
	u := engine.Updates{Checked: time.Date(2026, 12, 7, 8, 17, 0, 0, time.UTC), Asked: "schedule", Entries: []engine.EntryState{
		{Name: "plex", Group: "media", Services: []string{"plex"}, State: engine.StateUpdate, Reason: "a newer image on its tag", Version: "latest"},
		{Name: "plex-public", Group: "media", Services: []string{"plex"}, State: engine.StateCurrent, Version: "public"},
		{Name: "plex-pinned", Group: "media", Services: []string{"plex"}, State: engine.StateCurrent, Version: "1.40.0"},
		{Name: "plex-bundled", Group: "media", Services: []string{"plex"}, State: engine.StateUpdate, Reason: "a newer image on its tag"},
		{Name: "sonarr", Group: "media", Services: []string{"sonarr", "sonarr4k"}, State: engine.StateCurrent},
	}}
	fakeEngine(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v1/updates" {
			answer(w, 404, map[string]string{"error": "no such route"})
			return
		}
		answer(w, 200, u)
	})
	out, err := printed(t, func() error { return updatesCmd(nil) })
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(out, "\n")
	why := func(name string) string {
		t.Helper()
		for _, l := range lines {
			if f := strings.Fields(l); len(f) > 3 && f[0] == name {
				// The fourth column on: what's after the state.
				_, rest, _ := strings.Cut(l, " "+f[2]+" ")
				return strings.TrimSpace(rest)
			}
		}
		t.Fatalf("no line for %s:\n%s", name, out)
		return ""
	}
	self := "it updates itself at every start (VERSION %s), which the Store doesn't put back"
	for name, want := range map[string]string{
		"plex":         "a newer image on its tag; " + strings.Replace(self, "%s", "latest", 1),
		"plex-public":  strings.Replace(self, "%s", "public", 1),
		"plex-pinned":  "its VERSION is pinned to 1.40.0",
		"plex-bundled": "a newer image on its tag",
	} {
		if got := why(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	if !strings.Contains(out, "\nsonarr (sonarr + sonarr4k) ") || !strings.HasSuffix(out, "\n2 to update\n") {
		t.Errorf("the list:\n%s", out)
	}
}

// updates apply answers with its op once it's journaled (202), then follows
// it, printing each line of its log once, to its end: a done one with its
// warnings, one put back as the command's error naming its journal.
func TestApplyFollowsItsOpToItsEnd(t *testing.T) {
	const id = "20261207T080000000000000-update-sonarr"
	a, b := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	cases := []struct {
		name string
		end  engine.Op
		want string // the command's error ("" for none)
		out  string // what it printed, after the plan and the question
	}{
		{"done", engine.Op{ID: id, State: "done", Warnings: []string{"homepage's tile couldn't be read"}}, "",
			"journal: " + id + "\n→ update sonarr (command line)\n✓ made the new containers\n! homepage's tile couldn't be read\n"},
		{"put back", engine.Op{ID: id, State: "rolled_back", Error: "sonarr: answered 500 (everything was put back)"},
			"sonarr: answered 500 (everything was put back) (journal: " + id + ")",
			"journal: " + id + "\n→ update sonarr (command line)\n✓ made the new containers\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var mu sync.Mutex
			gets, applied := 0, 0
			fakeEngine(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case r.Method == "GET" && r.URL.Path == "/v1/updates":
					answer(w, 200, engine.Updates{Entries: []engine.EntryState{{Name: "sonarr", State: engine.StateUpdate,
						Reason: "a newer image on its tag", Running: a, Candidate: b}}})
				case r.Method == "POST" && r.URL.Path == "/v1/updates/apply":
					applied++
					answer(w, 202, api.Started{Op: id})
				case r.Method == "GET" && r.URL.Path == "/v1/ops/"+id:
					if gets++; gets == 1 {
						answer(w, 200, api.OpStatus{Op: engine.Op{ID: id, State: "running"}, Log: []string{"→ update sonarr (command line)"}})
						return
					}
					answer(w, 200, api.OpStatus{Op: c.end, Log: []string{"→ update sonarr (command line)", "✓ made the new containers"}})
				default:
					answer(w, 404, map[string]string{"error": "no such route"})
				}
			})
			out, err := printed(t, func() error { return applyCmd("sonarr", true) })
			if c.want == "" && err != nil || c.want != "" && (err == nil || err.Error() != c.want) {
				t.Errorf("the command's error: %v, want %q", err, c.want)
			}
			_, after, ok := strings.Cut(out, "journal: ")
			if !ok || "journal: "+after != c.out {
				t.Errorf("printed %q, want it to end %q", out, c.out)
			}
			mu.Lock()
			defer mu.Unlock()
			if applied != 1 || gets != 2 {
				t.Errorf("applied %d times, read the op %d times", applied, gets)
			}
		})
	}
}

// recover takes nothing, or --restore-again and one op, which it sends; any
// other command line is refused with the usage (exit 2) before anything is
// sent.
func TestRecoverTakesRestoreAgainWithOneOp(t *testing.T) {
	var mu sync.Mutex
	var posts []string
	fakeEngine(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/recover" {
			answer(w, 404, map[string]string{"error": "no such route"})
			return
		}
		var req map[string]any
		json.NewDecoder(r.Body).Decode(&req)
		b, _ := json.Marshal(req)
		mu.Lock()
		posts = append(posts, string(b))
		mu.Unlock()
		// An engine from before container updates: the outcome at once.
		answer(w, 200, api.RecoverStatus{Problems: []string{}})
	})
	sent := func() []string {
		mu.Lock()
		defer mu.Unlock()
		p := posts
		posts = nil
		return p
	}
	const id = "20261207T080000000000000-update-sonarr"
	for _, c := range []struct {
		args []string
		want string
	}{
		{nil, `{}`},
		{[]string{"--restore-again", id}, `{"restore_again":"` + id + `"}`},
	} {
		if _, err := printed(t, func() error { return recoverCmd(c.args) }); err != nil {
			t.Errorf("%q: %v", c.args, err)
		}
		if got := sent(); len(got) != 1 || got[0] != c.want {
			t.Errorf("%q sent %q, want %s", c.args, got, c.want)
		}
	}
	for _, args := range [][]string{
		{"--restore-again"},
		{"--restore-again", id, "x"},
		{id},
		{"--restore-again=" + id},
		{id, "--restore-again"},
		{"--restore", id},
	} {
		cmd := exec.Command(os.Args[0], "-test.run=^$")
		cmd.Env = append(os.Environ(), "AURORA_STORE_TEST_ARGS="+strings.Join(append([]string{"recover"}, args...), "\n"))
		var stderr strings.Builder
		cmd.Stderr = &stderr
		err := cmd.Run()
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 2 || !strings.Contains(stderr.String(), "aurora-store recover [--restore-again <op>]") {
			t.Errorf("recover %q: %v, %q", args, err, stderr.String())
		}
		if got := sent(); len(got) != 0 {
			t.Errorf("recover %q sent %q", args, got)
		}
	}
}
