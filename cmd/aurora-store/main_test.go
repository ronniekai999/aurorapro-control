package main

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

// -y and -yes (with one dash or two) both mean "don't ask first", under
// install and remove alike, and the help says so for both.
func TestYesFlags(t *testing.T) {
	for _, cmd := range []string{"install", "remove"} {
		for _, args := range [][]string{
			{"bazarr", "-y"}, {"bazarr", "--y"}, {"bazarr", "-yes"}, {"bazarr", "--yes"},
			{"-y", "bazarr"}, {"--yes", "bazarr"},
		} {
			app, f, err := parseSettings(cmd, args)
			if err != nil || app != "bazarr" || !*f.yes {
				t.Errorf("%s %v: app %q yes %v err %v", cmd, args, app, f != nil && *f.yes, err)
			}
		}
		_, f, err := parseSettings(cmd, []string{"bazarr"})
		if err != nil || *f.yes {
			t.Errorf("%s without -y: yes %v err %v", cmd, *f.yes, err)
		}
		for _, name := range []string{"yes", "y"} {
			fl := f.fs.Lookup(name)
			if fl == nil {
				t.Fatalf("%s has no -%s", cmd, name)
			}
			if fl.Usage != "don't ask first" && fl.Usage != "don't ask first (the same as -yes)" {
				t.Errorf("%s -%s help: %q", cmd, name, fl.Usage)
			}
		}
	}
	for _, a := range []string{"-y", "--y", "-yes", "--yes"} {
		if !isYes(a) {
			t.Errorf("abandon doesn't take %s", a)
		}
	}
	for _, a := range []string{"y", "yes", "-n", "--no", "-Y"} {
		if isYes(a) {
			t.Errorf("abandon takes %q as yes", a)
		}
	}
}

// The socket is root:<group> 0660 when the group is there, root's alone
// (0600) when it isn't.
func TestListen(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("handing the socket to root needs root")
	}
	dir := t.TempDir()
	gid := 4242 // any group: root can hand a file to it
	sock := filepath.Join(dir, "store.sock")
	ln, _, err := listen(sock, "aurora-store", func(name string) (int, error) {
		if name != "aurora-store" {
			t.Errorf("looked up %q", name)
		}
		return gid, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close() // Close removes the socket file: look at it first
	fi, err := os.Lstat(sock)
	if err != nil {
		t.Fatal(err)
	}
	st := fi.Sys().(*syscall.Stat_t)
	if fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o660 || st.Uid != 0 || int(st.Gid) != gid {
		t.Fatalf("socket %v uid %d gid %d", fi.Mode(), st.Uid, st.Gid)
	}

	sock2 := filepath.Join(dir, "alone.sock")
	ln, note, err := listen(sock2, "aurora-store", func(string) (int, error) { return 0, errors.New("unknown group") })
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	fi, err = os.Lstat(sock2)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 || note == "" {
		t.Fatalf("without the group: %v %q", fi.Mode(), note)
	}
}

func TestLookupPageUser(t *testing.T) {
	if uid, _ := lookupPageUser("nobody"); uid <= 0 {
		t.Errorf("nobody: %d", uid)
	}
	for _, name := range []string{"root", "no-such-user-here"} {
		if uid, note := lookupPageUser(name); uid != -1 || note == "" {
			t.Errorf("%s: %d %q", name, uid, note)
		}
	}
}

// The command line installs an app whose first admin's password must be
// typed (Speedtest Tracker on a new settings folder) from the Store page
// only: it reviews, then refuses, and sends no install. On a kept folder it
// installs as for any app.
func TestTheCommandLineLeavesATypedPasswordToThePage(t *testing.T) {
	for name, ask := range map[string]bool{"a new folder": true, "a kept folder": false} {
		t.Run(name, func(t *testing.T) {
			installs := 0
			mux := http.NewServeMux()
			mux.HandleFunc("POST /v1/review", func(w http.ResponseWriter, r *http.Request) {
				json.NewEncoder(w).Encode(engine.Review{App: "speedtest-tracker", Name: "Speedtest Tracker", Address: "https://speedtest-tracker.example.org",
					OK: true, Hash: "h", FirstAdmin: &engine.FirstAdmin{Ask: ask, User: "admin@example.com"}})
			})
			mux.HandleFunc("POST /v1/install", func(w http.ResponseWriter, r *http.Request) {
				installs++
				var req api.Request
				json.NewDecoder(r.Body).Decode(&req)
				if req.Password != "" {
					t.Error("the command line sent a password")
				}
				json.NewEncoder(w).Encode(api.Started{Op: "20261129T000000000000000-install-speedtest-tracker"})
			})
			mux.HandleFunc("GET /v1/ops/{id}", func(w http.ResponseWriter, r *http.Request) {
				json.NewEncoder(w).Encode(api.OpStatus{Op: engine.Op{State: "done"}})
			})
			sock := filepath.Join(t.TempDir(), "s.sock")
			ln, err := net.Listen("unix", sock)
			if err != nil {
				t.Fatal(err)
			}
			srv := &http.Server{Handler: mux}
			go srv.Serve(ln)
			defer srv.Close()
			t.Setenv("AURORA_STORE_SOCKET", sock)
			stdout := os.Stdout
			os.Stdout, _ = os.Open(os.DevNull)
			err = install([]string{"speedtest-tracker", "-y"})
			os.Stdout = stdout
			if ask && (err == nil || !strings.Contains(err.Error(), "on the Store page: install it from there (https://store.example.org/apps/speedtest-tracker)") || installs != 0) {
				t.Fatalf("%v, %d installs sent", err, installs)
			}
			if !ask && (err != nil || installs != 1) {
				t.Fatalf("%v, %d installs sent", err, installs)
			}
		})
	}
}

// -no-kuma only ever turns Kuma off: without it, an app keeps its default.
func TestNoKumaOnlyTurnsItOff(t *testing.T) {
	for _, c := range []struct {
		args []string
		want bool
	}{{[]string{"bazarr"}, true}, {[]string{"bazarr", "-no-kuma"}, false}} {
		app, f, err := parseSettings("review", c.args)
		if err != nil {
			t.Fatal(err)
		}
		s := f.settings(app)
		if s == nil || s.Kuma != c.want {
			t.Errorf("%v: %+v", c.args, s)
		}
	}
	if _, f, _ := parseSettings("review", []string{"freshrss"}); f.settings("freshrss") != nil {
		t.Error("the command line has settings for a draft")
	}
}
