package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/catalog"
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

// A review that vouches for a first admin the Store can't say it made (its
// database was there before the install that vouches) names no login as the
// admin's; one a Store install made does.
func TestTheReviewNamesTheAdminOnlyWhenTheStoreMadeIt(t *testing.T) {
	for madeBy, want := range map[string]string{
		engine.MadeByLast:    "  First admin: admin@example.com, there already (kept in its settings folder)\n",
		engine.MadeByStore:   "  First admin: admin@example.com, there already (kept in its settings folder)\n",
		engine.MadeByUnknown: "  First admin: there already, in its kept database: admin@example.com if the Store made it, or one the database held before\n",
	} {
		r, w, _ := os.Pipe()
		stdout := os.Stdout
		os.Stdout = w
		printReview(engine.Review{Name: "Speedtest Tracker", FirstAdmin: &engine.FirstAdmin{User: "admin@example.com", MadeBy: madeBy}})
		os.Stdout = stdout
		w.Close()
		out, _ := io.ReadAll(r)
		if !strings.Contains(string(out), want) {
			t.Errorf("%s:\n%s", madeBy, out)
		}
	}
}

// -no-kuma only ever turns Kuma off: an app whose default is off (a
// draft's) keeps it off without it, and one whose default is on turns it off
// with it.
func TestNoKumaOnlyTurnsItOff(t *testing.T) {
	bazarr, ok := catalog.Get("bazarr")
	if !ok || !bazarr.Defaults().Kuma {
		t.Fatal("bazarr's Kuma check is on by default")
	}
	draft := catalog.Draft{Image: "freshrss", Summary: "A free, self-hostable aggregator for RSS feeds.",
		Category: "RSS", Version: "1.30.4-ls331", Built: "2026-11-15", Port: 80, Volumes: []string{"/config"}}.App(9100, catalog.Choices{}, catalog.ProposerLumi)
	if err := draft.Check(); err != nil || draft.Defaults().Kuma {
		t.Fatalf("a draft's Kuma check is off by default: %v", err)
	}
	for _, c := range []struct {
		a    catalog.App
		args []string
		want bool
	}{
		{bazarr, nil, true}, {bazarr, []string{"-no-kuma"}, false},
		{draft, nil, false}, {draft, []string{"-no-kuma"}, false},
	} {
		_, f, err := parseSettings("review", append([]string{c.a.ID}, c.args...))
		if err != nil {
			t.Fatal(err)
		}
		if s := f.settingsFor(c.a); s.Kuma != c.want {
			t.Errorf("%s %v: Kuma %v", c.a.ID, c.args, s.Kuma)
		}
	}
}

// The command line's review and install of a draft go to the engine, whose
// answer is the one shown: drafts are reviewed and installed on the Store
// page. Nothing is installed. A name the engine doesn't know is said to be
// outside the catalog.
func TestTheCommandLineSendsADraftToTheStorePage(t *testing.T) {
	root := t.TempDir()
	e := engine.New(filepath.Join(root, "stack"), filepath.Join(root, "state"), nil, nil)
	if _, err := e.Propose(catalog.Draft{Image: "freshrss", Summary: "A free, self-hostable aggregator for RSS feeds.",
		Category: "RSS", Version: "1.30.4-ls331", Built: "2026-11-15", Port: 80, Volumes: []string{"/config"}}, engine.ProposerRoot); err != nil {
		t.Fatal(err)
	}
	srv := &api.Server{Engine: e, Ctx: context.Background(), Logs: &api.LogBook{Dir: filepath.Join(root, "state/journal")},
		Gate: &api.Gate{}, Peer: func(*http.Request) (int, error) { return 0, nil }}
	installs, reviews := 0, 0
	h := srv.Handler()
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/install":
			installs++
		case "/v1/review":
			reviews++
		}
		h.ServeHTTP(w, r)
	})
	sock := filepath.Join(root, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: mux}
	go hs.Serve(ln)
	defer hs.Close()
	t.Setenv("AURORA_STORE_SOCKET", sock)
	stdout := os.Stdout
	os.Stdout, _ = os.Open(os.DevNull)
	defer func() { os.Stdout = stdout }()
	for _, c := range []struct {
		run  func([]string) error
		args []string
		want string
	}{
		{review, []string{"freshrss"}, "drafts are reviewed and installed on the Store page"},
		{install, []string{"freshrss", "-y"}, "drafts are reviewed and installed on the Store page"},
		{review, []string{"nope"}, "isn't in the Store's catalog"},
		{install, []string{"nope", "-y"}, "isn't in the Store's catalog"},
	} {
		if err := c.run(c.args); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v", c.args, err)
		}
	}
	if reviews != 4 || installs != 0 {
		t.Errorf("%d reviews and %d installs sent", reviews, installs)
	}
}

// list shows the catalog and, after it, the drafts installed from the Store
// page, so "stack list" shows them and "stack undo" reaches them.
func TestListShowsInstalledDrafts(t *testing.T) {
	root := t.TempDir()
	stackDir := filepath.Join(root, "stack")
	if err := os.MkdirAll(filepath.Join(stackDir, "apps", "freshrss"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stackDir, ".env"), []byte("PUID=1\nPGID=1\nSTACK_TZ=UTC\nDOMAIN=example.org\nAPPDATA="+filepath.Join(root, "appdata")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := `{"app":"freshrss","settings":{"subdomain":"freshrss","group":"Run the server","kuma":false},"image":"lscr.io/linuxserver/freshrss:latest","op":"x","draft":"20261128T090000000000000-freshrss","host_port":9100}`
	if err := os.WriteFile(filepath.Join(stackDir, "apps", "freshrss", "store.json"), []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
	// A catalog app's record naming a draft (edited by hand) is listed once,
	// as the catalog's.
	if err := os.MkdirAll(filepath.Join(stackDir, "apps", "bazarr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stackDir, "apps", "bazarr", "store.json"), []byte(`{"app":"bazarr","settings":{"subdomain":"bazarr","group":"Download","kuma":true},"image":"x","op":"x","draft":"20261128T090000000000000-bazarr"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	e := engine.New(stackDir, filepath.Join(root, "state"), nil, nil)
	srv := &api.Server{Engine: e, Ctx: context.Background(), Logs: &api.LogBook{Dir: filepath.Join(root, "state/journal")},
		Gate: &api.Gate{}, Peer: func(*http.Request) (int, error) { return 0, nil }}
	sock := filepath.Join(root, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: srv.Handler()}
	go hs.Serve(ln)
	defer hs.Close()
	t.Setenv("AURORA_STORE_SOCKET", sock)
	r, w, _ := os.Pipe()
	stdout := os.Stdout
	os.Stdout = w
	err = list(nil)
	os.Stdout = stdout
	w.Close()
	out, _ := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	last := lines[len(lines)-1]
	if !strings.HasPrefix(last, "freshrss on    Installed from a draft") || !strings.HasPrefix(lines[0], "bazarr ") || strings.Count(string(out), "bazarr ") != 1 {
		t.Errorf("list:\n%s", out)
	}
}

// The proposer's socket is opened only in the folder systemd-tmpfiles
// makes: root's and the proposer group's, 0750, not a link; and only for a
// proposer user and group that are there.
func TestTheProposersSocketNeedsItsFolderAndUser(t *testing.T) {
	dir := t.TempDir()
	d := filepath.Join(dir, "p")
	if err := os.Mkdir(d, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(d, 0o750); err != nil {
		t.Fatal(err)
	}
	gid := os.Getgid()
	if os.Geteuid() == 0 {
		if err := os.Chown(d, 0, gid); err != nil {
			t.Fatal(err)
		}
		if err := checkProposeDir(d, gid); err != nil {
			t.Errorf("tmpfiles' folder: %v", err)
		}
	}
	if err := checkProposeDir(d, gid+1); err == nil {
		t.Error("another group's folder")
	}
	// A link to a good folder isn't the folder.
	if err := os.Symlink(d, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		if err := checkProposeDir(filepath.Join(dir, "link"), gid); err == nil {
			t.Error("a link to tmpfiles' folder passed")
		}
	}
	if err := os.Chmod(d, 0o770); err != nil {
		t.Fatal(err)
	}
	if err := checkProposeDir(d, gid); err == nil {
		t.Error("a folder the group may write in")
	}
	for _, p := range []string{filepath.Join(dir, "link"), filepath.Join(dir, "missing")} {
		if err := checkProposeDir(p, gid); err == nil {
			t.Errorf("%s passed", p)
		}
	}
	if _, _, _, err := listenPropose(filepath.Join(d, "propose.sock"), "no-such-proposer-user", lookupUser, lookupGroup, -1); err == nil || !strings.Contains(err.Error(), "isn't opened") {
		t.Errorf("no proposer user: %v", err)
	}
	if _, err := os.Stat(filepath.Join(d, "propose.sock")); err == nil {
		t.Error("a socket was made without its user")
	}
	// A regular file where the folder should be, even with its mode and
	// owners right, isn't the folder.
	f := filepath.Join(dir, "file")
	if err := os.WriteFile(f, nil, 0o750); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(f, 0o750)
	if err := checkProposeDir(f, gid); err == nil {
		t.Error("a file passed")
	}
}

// listenPropose opens the socket only for a proposer the engine may answer
// (not root, nobody or the page's user), with its group, in tmpfiles'
// folder; then it's 0660, root's and the proposer group's.
func TestListenProposeRefusesWhatItCantAnswer(t *testing.T) {
	dir := t.TempDir()
	d := filepath.Join(dir, "p")
	if err := os.Mkdir(d, 0o750); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(d, 0o750)
	gid := os.Getgid()
	sock := filepath.Join(d, "propose.sock")
	users := func(uid int) func(string) (int, error) { return func(string) (int, error) { return uid, nil } }
	groups := func(string) (int, error) { return gid, nil }
	for name, c := range map[string]struct {
		user  func(string) (int, error)
		group func(string) (int, error)
		page  int
	}{
		"root":           {users(0), groups, 990},
		"nobody":         {users(65532), groups, 990},
		"the page's uid": {users(990), groups, 990},
		"no group":       {users(991), func(string) (int, error) { return 0, errors.New("no such group") }, 990},
	} {
		if ln, _, _, err := listenPropose(sock, "p", c.user, c.group, c.page); err == nil {
			ln.Close()
			t.Errorf("%s: opened", name)
		}
	}
	if os.Geteuid() != 0 {
		// Not root: the folder isn't root's, so it's refused too.
		if ln, _, _, err := listenPropose(sock, "p", users(991), groups, 990); err == nil {
			ln.Close()
			t.Error("opened in a folder that isn't root's")
		}
		return
	}
	// A folder that isn't tmpfiles' (another owner, another mode) is refused.
	if err := os.Chown(d, 1234, gid); err != nil {
		t.Fatal(err)
	}
	if ln, _, _, err := listenPropose(sock, "p", users(991), groups, 990); err == nil {
		ln.Close()
		t.Error("opened in a folder of another owner's")
	}
	if err := os.Chown(d, 0, gid); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(d, 0o770)
	if ln, _, _, err := listenPropose(sock, "p", users(991), groups, 990); err == nil {
		ln.Close()
		t.Error("opened in a folder the group may write in")
	}
	_ = os.Chmod(d, 0o750)
	ln, uid, _, err := listenPropose(sock, "p", users(991), groups, 990)
	if err != nil || uid != 991 {
		t.Fatalf("opened: %v %d", err, uid)
	}
	defer ln.Close()
	fi, err := os.Stat(sock)
	if err != nil {
		t.Fatal(err)
	}
	st := fi.Sys().(*syscall.Stat_t)
	if fi.Mode().Perm() != 0o660 || st.Uid != 0 || int(st.Gid) != gid {
		t.Errorf("socket %v %d:%d", fi.Mode().Perm(), st.Uid, st.Gid)
	}
}

// Through the connection cap, as the engine serves the proposer's socket
// (the main socket has no cap; it's put through one here too, to show any
// socket read through it still names its caller), the caller is read from
// the socket: root is answered by the main socket, and the proposer's socket
// answers its own uid (run as anyone but root) and refuses root. The
// proposer's server has its timeouts, and leaves OPTIONS * to its routes,
// which refuse it.
func TestTheSocketsReadTheirCallerThroughTheCap(t *testing.T) {
	root := t.TempDir()
	stackDir := filepath.Join(root, "stack")
	if err := os.MkdirAll(stackDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stackDir, ".env"), []byte("PUID=1\nPGID=1\nSTACK_TZ=UTC\nDOMAIN=example.org\nAPPDATA="+filepath.Join(root, "appdata")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := engine.New(stackDir, filepath.Join(root, "state"), nil, nil)
	gate := &api.Gate{}
	gate.Set(nil)
	me := os.Getuid()
	srv := &api.Server{Engine: e, Ctx: context.Background(), Logs: &api.LogBook{Dir: filepath.Join(root, "state/journal")}, Gate: gate, PageUID: me}
	ps := proposeHTTP(srv, me)
	if ps.ReadHeaderTimeout == 0 || ps.ReadTimeout == 0 || ps.WriteTimeout == 0 || ps.IdleTimeout == 0 || ps.ConnContext == nil || ps.MaxHeaderBytes == 0 || !ps.DisableGeneralOptionsHandler {
		t.Errorf("the proposer's server: %+v", ps)
	}
	serve := func(h *http.Server, name string) string {
		sock := filepath.Join(root, name)
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		go h.Serve(api.LimitListener(ln, proposeConns))
		t.Cleanup(func() { h.Close() })
		return sock
	}
	get := func(sock string) int {
		c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		}}}
		resp, err := c.Get("http://x/v1/catalog")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	mainSock := serve(&http.Server{Handler: srv.Handler(), ConnContext: api.ConnContext}, "main.sock")
	if code := get(mainSock); code != 200 {
		t.Errorf("the main socket through the cap: %d", code)
	}
	proposeSock := serve(ps, "propose.sock")
	want := 200
	if me == 0 {
		want = 403 // root is never the proposer
	}
	if code := get(proposeSock); code != want {
		t.Errorf("the proposer's socket through the cap, as uid %d: %d", me, code)
	}
	// OPTIONS * isn't answered for it: Go's own handler would say 200.
	c, err := net.Dial("unix", proposeSock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Write([]byte("OPTIONS * HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	line, _ := bufio.NewReader(c).ReadString('\n')
	if !strings.HasPrefix(line, "HTTP/1.1 4") {
		t.Errorf("OPTIONS * on the proposer's socket: %q", line)
	}
}

// TestProposerDialHelper is the child half of
// TestTheProposerIsAnsweredOverARealSocket: with AURORA_TEST_DIAL set, it
// asks that socket for each of proposerAsks and prints the answers' statuses.
func TestProposerDialHelper(t *testing.T) {
	sock := os.Getenv("AURORA_TEST_DIAL")
	if sock == "" {
		t.Skip("the child half of TestTheProposerIsAnsweredOverARealSocket")
	}
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
	fmt.Println("CODE=" + askAsProposer(c))
}

// proposerAsks are requests of the proposer's socket, and what an engine with
// nothing saved answers its own caller: the routes for updates (#67) too. The
// check is last, since it runs on after its answer.
var proposerAsks = []struct {
	method, path, body string
	code               int
}{
	{"GET", "/v1/catalog", "", 200},
	{"GET", "/v1/updates", "", 200},
	{"POST", "/v1/updates/preview", `{"app":"sonarr"}`, 200},
	{"POST", "/v1/updates/lookup", `{"app":"sonarr","id":"aaaaaaaaaaaa"}`, 200},
	{"POST", "/v1/updates/apply", `{"app":"sonarr","id":"aaaaaaaaaaaa","pressed":1,"signature":"00"}`, 400},
	{"POST", "/v1/updates/check", `{}`, 202},
}

// askAsProposer sends each of proposerAsks and returns the statuses, in order.
func askAsProposer(c *http.Client) string {
	var codes []string
	for _, a := range proposerAsks {
		req, err := http.NewRequest(a.method, "http://x"+a.path, strings.NewReader(a.body))
		if err != nil {
			return "error " + err.Error()
		}
		req.Close = true // a kept connection would hold one of the socket's four
		resp, err := c.Do(req)
		if err != nil {
			return "error " + err.Error()
		}
		resp.Body.Close()
		codes = append(codes, strconv.Itoa(resp.StatusCode))
	}
	return strings.Join(codes, " ")
}

// noDocker is a runner whose every command fails.
type noDocker struct{}

func (noDocker) Run(context.Context, string, ...string) (string, error) {
	return "", errors.New("no docker here")
}

// The proposer's socket as the engine starts it (startPropose: its folder
// check, the cap, the real caller check), called by a process running as
// the proposer's uid: answered. As another uid with the proposer's group,
// and as root: refused. Four idle connections hold a fifth back. Stopping it
// removes the socket. Needs root, to run a caller as another uid; CI runs
// as root.
func TestTheProposerIsAnsweredOverARealSocket(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root, to run a caller as another uid (CI runs as root)")
	}
	const puid, pgid = 4242, 4242
	base, err := os.MkdirTemp("", "propose-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Chmod(base, 0o755))
	d := filepath.Join(base, "p")
	must(os.Mkdir(d, 0o750))
	must(os.Chmod(d, 0o750))
	must(os.Chown(d, 0, pgid))
	stackDir := filepath.Join(base, "stack")
	must(os.MkdirAll(stackDir, 0o700))
	must(os.WriteFile(filepath.Join(stackDir, ".env"), []byte("PUID=1\nPGID=1\nSTACK_TZ=UTC\nDOMAIN=example.org\nAPPDATA="+filepath.Join(base, "appdata")+"\n"), 0o600))
	e := engine.New(stackDir, filepath.Join(base, "state"), noDocker{}, nil)
	srv := &api.Server{Engine: e, Ctx: context.Background(), Logs: &api.LogBook{Dir: filepath.Join(base, "state/journal")}, Gate: &api.Gate{}, PageUID: 990}
	defer srv.Wait() // the check it starts
	sock := filepath.Join(d, "propose.sock")
	uids := func(u int) func(string) (int, error) { return func(string) (int, error) { return u, nil } }
	gids := func(string) (int, error) { return pgid, nil }
	stop, _, err := startPropose(sock, "p", uids(puid), gids, srv)
	must(err)
	stopped := false
	defer func() {
		if !stopped {
			_ = stop(context.Background())
		}
	}()

	// The test binary, where the proposer's uid can run it.
	bin := filepath.Join(base, "test.bin")
	b, err := os.ReadFile(os.Args[0])
	must(err)
	must(os.WriteFile(bin, b, 0o755))
	as := func(uid, gid int) string {
		t.Helper()
		cmd := exec.Command(bin, "-test.run=^TestProposerDialHelper$", "-test.v")
		cmd.Dir = base
		cmd.Env = []string{"AURORA_TEST_DIAL=" + sock, "PATH=/usr/bin:/bin"}
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: []uint32{}}}
		out, _ := cmd.CombinedOutput()
		for _, l := range strings.Split(string(out), "\n") {
			if c, ok := strings.CutPrefix(l, "CODE="); ok {
				return c
			}
		}
		t.Fatalf("no answer from the child as %d:%d:\n%s", uid, gid, out)
		return ""
	}
	var answered, refused []string
	for _, a := range proposerAsks {
		answered, refused = append(answered, strconv.Itoa(a.code)), append(refused, "403")
	}
	// Another uid first, so a check it could start would show.
	if c := as(4243, pgid); c != strings.Join(refused, " ") {
		t.Errorf("as another uid in the proposer's group: %s", c)
	}
	if c := as(puid, pgid); c != strings.Join(answered, " ") {
		t.Errorf("as the proposer: %s", c)
	}
	client := func(timeout time.Duration) *http.Client {
		return &http.Client{Timeout: timeout, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		}}}
	}
	if c := askAsProposer(client(5 * time.Second)); c != strings.Join(refused, " ") {
		t.Errorf("as root: %s", c)
	}

	// The cap: four idle connections hold a fifth back until one closes.
	var idle []net.Conn
	for i := 0; i < proposeConns; i++ {
		c, err := net.Dial("unix", sock)
		must(err)
		idle = append(idle, c)
	}
	if _, err := client(time.Second).Get("http://x/v1/catalog"); err == nil {
		t.Error("a fifth connection was answered past the cap")
	}
	idle[0].Close()
	if resp, err := client(5 * time.Second).Get("http://x/v1/catalog"); err != nil {
		t.Errorf("once one closed: %v", err)
	} else {
		resp.Body.Close()
	}
	for _, c := range idle[1:] {
		c.Close()
	}

	// Stopped, the socket is gone; the page's uid is never the proposer.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	must(stop(ctx))
	stopped = true
	if _, err := os.Stat(sock); err == nil {
		t.Error("the socket is still there after the stop")
	}
	if _, _, err := startPropose(sock, "p", uids(990), gids, srv); err == nil {
		t.Error("started for the page's uid (the main socket's srv.PageUID)")
	}
}

// shutdownBoth shuts the two servers down at once: each side here waits for
// the other's shutdown to have begun (the main socket's request until the
// proposer's stop starts, the stop until the main socket's shutdown starts),
// so only a shutdown of both, together, ends before shut's deadline. A
// shutdown that skipped the proposer's stop, or ran the two in turn, waits
// it out.
func TestShutdownStopsBothSocketsAtOnce(t *testing.T) {
	stopping := make(chan struct{}) // the proposer's stop has started
	mainShutting := make(chan struct{})
	served := make(chan struct{})
	main := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(served)
		<-stopping
	})}
	main.RegisterOnShutdown(func() { close(mainShutting) })
	ln, err := net.Listen("unix", filepath.Join(t.TempDir(), "s.sock"))
	if err != nil {
		t.Fatal(err)
	}
	go main.Serve(ln)
	c := http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", ln.Addr().String())
	}}}
	go func() {
		if r, err := c.Get("http://engine/v1/catalog"); err == nil {
			r.Body.Close()
		}
	}()
	<-served
	called := false
	stop := func(ctx context.Context) error {
		called = true
		close(stopping)
		select {
		case <-mainShutting:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	shut, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	shutdownBoth(shut, main, stop)
	if !called {
		t.Fatal("the proposer's socket wasn't stopped")
	}
	if took := time.Since(start); took > 5*time.Second || shut.Err() != nil {
		t.Errorf("the two weren't shut down together: %v", took)
	}
	// No proposer's socket (it wasn't opened): the main one alone.
	shutdownBoth(context.Background(), &http.Server{}, nil)
}

// The engine's Stopping closes with the stop signal's context, and not
// before: a stop ends the waits of an op under way (step 1.8a).
func TestStoppingClosesWithTheSignal(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ch := closedWhenDone(ctx)
	select {
	case <-ch:
		t.Fatal("closed before the signal")
	case <-time.After(20 * time.Millisecond):
	}
	cancel()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("not closed after the signal")
	}
}

// serve hands the engine the signal's channel (a source check: serve runs
// the whole engine and isn't called from a test).
func TestServeHandsTheEngineItsStop(t *testing.T) {
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(b), "eng.Stopping = closedWhenDone(ctx)") != 1 {
		t.Error("serve doesn't set eng.Stopping from the signal's context")
	}
}

// recover follows the engine's recover to its end, and stops (never loops)
// when the engine no longer has it; an engine from before container updates
// answers with the outcome at once.
func TestRecoverFollowsTheEnginesRecoverToItsEnd(t *testing.T) {
	recoverPoll = time.Millisecond
	defer func() { recoverPoll = 2 * time.Second }()
	cases := []struct {
		name, post, get string
		want            string // "" for a clean end
	}{
		{"ends", `{"started":"2026-12-07T08:00:00Z","running":true,"problems":[]}`,
			`{"started":"2026-12-07T08:00:00Z","ended":"2026-12-07T08:01:00Z","running":false,"problems":[]}`, ""},
		{"problems", `{"started":"2026-12-07T08:00:00Z","running":true,"problems":[]}`,
			`{"started":"2026-12-07T08:00:00Z","running":false,"problems":["put_back sonarr: no"]}`, "couldn't be put back"},
		{"lost", `{"started":"2026-12-07T08:00:00Z","running":true,"problems":[]}`,
			`{"running":false,"problems":[]}`, "no longer has this recover"},
		{"an older engine", `{"problems":["put_back x: no"]}`, "", "couldn't be put back"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gets := 0
			mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == "POST" && r.URL.Path == "/v1/recover":
					w.WriteHeader(202)
					w.Write([]byte(c.post))
				case r.Method == "GET" && r.URL.Path == "/v1/recover" && c.get != "":
					if gets++; gets == 1 {
						w.Write([]byte(`{"started":"2026-12-07T08:00:00Z","running":true,"problems":[]}`))
						return
					}
					w.Write([]byte(c.get))
				default:
					w.WriteHeader(405)
				}
			})
			sock := filepath.Join(t.TempDir(), "s.sock")
			ln, err := net.Listen("unix", sock)
			if err != nil {
				t.Fatal(err)
			}
			hs := &http.Server{Handler: mux}
			go hs.Serve(ln)
			defer hs.Close()
			t.Setenv("AURORA_STORE_SOCKET", sock)
			stdout := os.Stdout
			os.Stdout, _ = os.Open(os.DevNull)
			defer func() { os.Stdout = stdout }()
			done := make(chan error, 1)
			go func() { done <- recoverCmd(nil) }()
			select {
			case err := <-done:
				if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
					t.Errorf("%v, want %q", err, c.want)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("recover never ended")
			}
		})
	}
}

// updates apply sends the running image and candidate ids it read from the
// list, each in its place, and a refusal comes back as the command's error.
func TestApplySendsTheListsIdsInTheirPlaces(t *testing.T) {
	a, b := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	var sent api.ApplyRequest
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/updates":
			w.Write([]byte(`{"entries":[{"name":"sonarr","state":"update","reason":"a newer image on its tag","running":"` + a + `","candidate":"` + b + `"}]}`))
		case r.Method == "POST" && r.URL.Path == "/v1/updates/apply":
			json.NewDecoder(r.Body).Decode(&sent)
			w.WriteHeader(409)
			w.Write([]byte(`{"error":"another Store operation is running"}`))
		default:
			w.WriteHeader(404)
		}
	})
	sock := filepath.Join(t.TempDir(), "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: mux}
	go hs.Serve(ln)
	defer hs.Close()
	t.Setenv("AURORA_STORE_SOCKET", sock)
	stdout := os.Stdout
	os.Stdout, _ = os.Open(os.DevNull)
	defer func() { os.Stdout = stdout }()
	err = applyCmd("sonarr", true)
	if err == nil || !strings.Contains(err.Error(), "another Store operation") {
		t.Errorf("the refusal: %v", err)
	}
	if sent.Name != "sonarr" || sent.Running != a || sent.Candidate != b {
		t.Errorf("sent %+v", sent)
	}
}

// The engine's start recovers with RecoverAtStart, which leaves an update
// that already ended rollback_failed for a person (PR #47's review): Recover
// would stop the app and restore its copies again at every reboot.
func TestTheEnginesStartRecoversWithRecoverAtStart(t *testing.T) {
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	if strings.Count(src, "eng.RecoverAtStart(opCtx)") != 1 || strings.Contains(src, "eng.Recover(") {
		t.Error("main.go's start doesn't recover with RecoverAtStart alone")
	}
}

// The engine gets the Store page's check before its start-up recover
// (container updates 1.3): a Tinyauth update put back at start hands its
// result to the gate, which must exist by then.
func TestTheEngineGetsThePagesCheckBeforeItRecovers(t *testing.T) {
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	made, handed, recovers := strings.Index(src, "gate := &api.Gate{"), strings.Index(src, "eng.Gate = gate"), strings.Index(src, "eng.RecoverAtStart(opCtx)")
	if made < 0 || handed < made || recovers < handed {
		t.Errorf("the gate is made at %d, handed to the engine at %d, and the engine recovers at %d", made, handed, recovers)
	}
}

func TestFirstUpdateConfirmationCountsExpectedSkips(t *testing.T) {
	entries := []engine.EntryState{
		{Name: "caddy", State: engine.StateUpdate, FirstUpdateRequired: true},
		{Name: "wg-easy", State: engine.StateFailed, FirstUpdateRequired: true},
		{Name: "sonarr", State: engine.StateUpdate},
	}
	for _, tc := range []struct {
		count int
		want  string
	}{
		{2, "Start Update all (0 eligible, 1 expected to be skipped)?"},
		{3, "Start Update all (1 eligible, 1 expected to be skipped)?"},
	} {
		var out strings.Builder
		req, question := describeUpdateAll(&out, entries[:tc.count])
		if question != tc.want || len(req.Entries) != tc.count-1 || req.Entries[0].Name != "caddy" ||
			!strings.Contains(out.String(), "caddy: expected skip") || !strings.Contains(out.String(), "separately as root") ||
			!strings.Contains(out.String(), "wg-easy") {
			t.Fatalf("confirmation %q, request %+v, output %q", question, req, out.String())
		}
	}
}

// updates apply --all (container updates 1.4) sends the entries that read
// update, each with the ids it read from the list, follows the run to its
// end, and comes back with an error when the run stopped.
func TestApplyAllSendsWhatReadsUpdateAndFollowsTheRun(t *testing.T) {
	runPoll = time.Millisecond
	defer func() { runPoll = time.Second }()
	a, b := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	c, d := "sha256:"+strings.Repeat("c", 64), "sha256:"+strings.Repeat("d", 64)
	const run = "20261208T031700123456789-update_all"
	list := `{"entries":[
		{"name":"sonarr","state":"update","reason":"a newer image on its tag","running":"` + a + `","candidate":"` + b + `"},
		{"name":"radarr","state":"failed last time","reason":"x","running":"` + a + `","candidate":"` + c + `"},
		{"name":"bazarr","state":"current","running":"` + a + `"},
		{"name":"caddy","state":"update","reason":"a newer image on its tag","running":"` + c + `","candidate":"` + d + `"}]}`
	cases := []struct {
		name  string
		polls []string // the run's record, poll by poll (the last repeats)
		want  string   // "" for a clean end
	}{
		{"done", []string{
			`{"id":"` + run + `","kind":"update_all","state":"running","entries":[{"entry":"sonarr","op":"op1","outcome":"not reached"},{"entry":"caddy","outcome":"not reached"}]}`,
			`{"id":"` + run + `","kind":"update_all","state":"done","entries":[{"entry":"sonarr","op":"op1","outcome":"done"},{"entry":"caddy","op":"op2","outcome":"done"}]}`,
		}, ""},
		{"a skip still ends done", []string{
			`{"id":"` + run + `","kind":"update_all","state":"done","entries":[{"entry":"sonarr","op":"op1","outcome":"done"},{"entry":"caddy","outcome":"skipped","reason":"its images changed since the list was shown"}]}`,
		}, ""},
		{"put back", []string{
			`{"id":"` + run + `","kind":"update_all","state":"running","entries":[{"entry":"sonarr","op":"op1","outcome":"done"},{"entry":"caddy","op":"op2","outcome":"not reached"}]}`,
			`{"id":"` + run + `","kind":"update_all","state":"stopped","entries":[{"entry":"sonarr","op":"op1","outcome":"done"},{"entry":"caddy","op":"op2","outcome":"put back"}]}`,
		}, "caddy: put back"},
		{"stopped", []string{
			`{"id":"` + run + `","kind":"update_all","state":"stopped","entries":[{"entry":"sonarr","op":"op1","outcome":"left for recover"},{"entry":"caddy","outcome":"not reached"}]}`,
		}, "sonarr: left for recover"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var sent api.UpdateAllRequest
			polls, logs := 0, 0
			mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == "GET" && r.URL.Path == "/v1/updates":
					w.Write([]byte(list))
				case r.Method == "POST" && r.URL.Path == "/v1/update-all":
					json.NewDecoder(r.Body).Decode(&sent)
					w.WriteHeader(202)
					w.Write([]byte(`{"run":"` + run + `"}`))
				case r.Method == "GET" && r.URL.Path == "/v1/ops/"+run:
					w.Write([]byte(tc.polls[min(polls, len(tc.polls)-1)]))
					polls++
				case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/v1/ops/op"):
					logs++
					w.Write([]byte(`{"op":"` + strings.TrimPrefix(r.URL.Path, "/v1/ops/") + `","state":"running","log":["a line"]}`))
				default:
					w.WriteHeader(404)
				}
			})
			sock := filepath.Join(t.TempDir(), "s.sock")
			ln, err := net.Listen("unix", sock)
			if err != nil {
				t.Fatal(err)
			}
			hs := &http.Server{Handler: mux}
			go hs.Serve(ln)
			defer hs.Close()
			t.Setenv("AURORA_STORE_SOCKET", sock)
			stdout := os.Stdout
			os.Stdout, _ = os.Open(os.DevNull)
			defer func() { os.Stdout = stdout }()
			done := make(chan error, 1)
			go func() { done <- applyAllCmd(true) }()
			select {
			case err = <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("the follow never ended")
			}
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("%v, want %q", err, tc.want)
			}
			want := []engine.RunEntry{{Name: "sonarr", Running: a, Candidate: b}, {Name: "caddy", Running: c, Candidate: d}}
			if !slices.Equal(sent.Entries, want) {
				t.Errorf("sent %+v", sent.Entries)
			}
			if tc.name == "done" && logs == 0 {
				t.Error("the running op's log wasn't followed")
			}
		})
	}
}

// With nothing reading update, apply --all sends nothing.
func TestApplyAllWithNothingToUpdateSendsNothing(t *testing.T) {
	posted := false
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/updates":
			w.Write([]byte(`{"entries":[{"name":"bazarr","state":"current"},{"name":"radarr","state":"failed last time"}]}`))
		default:
			posted = true
			w.WriteHeader(404)
		}
	})
	sock := filepath.Join(t.TempDir(), "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: mux}
	go hs.Serve(ln)
	defer hs.Close()
	t.Setenv("AURORA_STORE_SOCKET", sock)
	stdout := os.Stdout
	os.Stdout, _ = os.Open(os.DevNull)
	defer func() { os.Stdout = stdout }()
	if err := applyAllCmd(true); err != nil || posted {
		t.Errorf("%v, posted %v", err, posted)
	}
}

// aurora-store status <run id> prints an Update all run's record: its state
// and each entry's outcome, op and reason (PR #55's review).
func TestStatusOfARunPrintsItsEntries(t *testing.T) {
	const run = "20261208T031700123456789-update_all"
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "GET" && r.URL.Path == "/v1/ops/"+run {
			w.Write([]byte(`{"id":"` + run + `","kind":"update_all","state":"stopped","started":"2026-12-08T03:17:00Z","ended":"2026-12-08T03:30:00Z","entries":[` +
				`{"entry":"sonarr","op":"op1","outcome":"done"},{"entry":"caddy","op":"op2","outcome":"put back"},{"entry":"plex","outcome":"not reached"},` +
				`{"entry":"radarr","outcome":"skipped","reason":"its images changed since the list was shown"}]}`))
			return
		}
		w.WriteHeader(404)
	})
	sock := filepath.Join(t.TempDir(), "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: mux}
	go hs.Serve(ln)
	defer hs.Close()
	t.Setenv("AURORA_STORE_SOCKET", sock)
	out := filepath.Join(t.TempDir(), "out")
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = f
	err = status([]string{run})
	os.Stdout = stdout
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(out)
	for _, want := range []string{"update_all: stopped", "sonarr: done (journal: op1)", "caddy: put back (journal: op2)", "plex: not reached",
		"radarr: skipped (its images changed since the list was shown)"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("no %q in:\n%s", want, b)
		}
	}
}

// aurora-store updates names an Update all run under way, with the command
// that shows it (PR #55's review, round 2: nothing else did).
func TestUpdatesNamesARunUnderWay(t *testing.T) {
	const run = "20261208T031700123456789-update_all"
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "GET" && r.URL.Path == "/v1/updates" {
			w.Write([]byte(`{"checked":"2026-12-08T03:17:00Z","asked":"schedule","entries":[],"runs":[` +
				`{"id":"20261201T031700123456789-update_all","kind":"update_all","state":"done"},` +
				`{"id":"` + run + `","kind":"update_all","state":"running"}]}`))
			return
		}
		w.WriteHeader(404)
	})
	sock := filepath.Join(t.TempDir(), "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: mux}
	go hs.Serve(ln)
	defer hs.Close()
	t.Setenv("AURORA_STORE_SOCKET", sock)
	out := filepath.Join(t.TempDir(), "out")
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = f
	err = printUpdates(context.Background())
	os.Stdout = stdout
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(out)
	if !strings.Contains(string(b), "An Update all run is under way: aurora-store status "+run) || strings.Contains(string(b), "20261201") {
		t.Errorf("printed:\n%s", b)
	}
}
