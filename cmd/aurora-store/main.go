// Command aurora-store is the Store's engine (serve, as root under systemd)
// and its command line (list, review, install, remove, activity, and the
// drafts: propose, drafts, discard), which the stack command calls for
// catalog apps.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/engine"
	"github.com/ronniekai999/aurorapro-control/store/system"
)

const (
	defaultSocket = "/run/aurora-store/store.sock"
	defaultStack  = "/opt/mediastack"
	defaultState  = "/var/lib/aurora-store"
	// defaultGroup may open the socket: the Store page's user is in it.
	defaultGroup = "aurora-store"
	// defaultPageUser is the Store page's user: the only caller but root
	// the engine answers, on the page's routes only.
	defaultPageUser = "aurora-store-page"
	// defaultTinyauth is Tinyauth's container, whose settings the engine
	// checks before it answers the page.
	defaultTinyauth = "tinyauth"
)

func main() {
	if len(os.Args) < 2 {
		usage(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	var err error
	switch cmd {
	case "serve":
		err = serve(args)
	case "list":
		err = list(args)
	case "review":
		err = review(args)
	case "install":
		err = install(args)
	case "remove", "undo":
		err = remove(args)
	case "activity":
		err = activity(args)
	case "status":
		err = status(args)
	case "recover":
		err = recoverCmd(args)
	case "abandon":
		err = abandonCmd(args)
	case "propose":
		err = proposeCmd(args)
	case "drafts":
		err = draftsCmd(args)
	case "discard":
		err = discardCmd(args)
	case "updates":
		err = updatesCmd(args)
	case "-h", "--help", "help":
		usage(0)
	default:
		usage(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "xx", err)
		os.Exit(1)
	}
}

func usage(code int) {
	fmt.Fprint(os.Stderr, `aurora-store: the AuroraPro Store

  aurora-store list                     the catalog, and what's installed
  aurora-store review <app> [settings]  what an install would do (changes nothing)
  aurora-store install <app> [settings] [-y]
  aurora-store remove <app> [-y]        takes it out; its settings are kept
  aurora-store activity                 recent installs and removes
  aurora-store status <op>              one operation's steps and log (or an Update all run's outcomes)
  aurora-store recover [--restore-again <op>]
                                        put back an operation that didn't end cleanly
                                        (--restore-again: an update's copies, restored regardless)
  aurora-store abandon <op> [note] [-y]
                                        set one aside after you've looked at it
  aurora-store propose <file>           keep a draft (one LinuxServer image, as JSON)
  aurora-store drafts                   the drafts, and their states
  aurora-store discard <draft id> [-y]  set a waiting draft aside
                                        (drafts are reviewed and installed on the Store page)
  aurora-store updates [list]           what can be updated, as the last check found it
  aurora-store updates check            check now (downloads new images; changes no container)
  aurora-store updates apply <name> [-y]
                                        update one entry: copies its databases, puts it back if it fails
  aurora-store updates apply --all [-y]
                                        update every entry that reads update, one at a time;
                                        the first that fails is put back and the run stops there
  aurora-store updates apply-settings <name> [-y]
                                        make one entry's containers again with its compose settings
                                        changed by hand (it reads "settings changed"), from the image
                                        they run; nothing is copied or put back
  aurora-store serve                    the engine (systemd runs this)

Settings: --subdomain <name>  --group <dashboard group>  --no-kuma
-y (or --yes): don't ask first.
`)
	os.Exit(code)
}

func client() *api.Client {
	sock := os.Getenv("AURORA_STORE_SOCKET")
	if sock == "" {
		sock = defaultSocket
	}
	return &api.Client{Socket: sock}
}

// ---- serve -------------------------------------------------------------------

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	sock := fs.String("socket", defaultSocket, "socket path")
	group := fs.String("group", defaultGroup, "the group that may open the socket (the Store page's)")
	pageUser := fs.String("page-user", defaultPageUser, "the Store page's user: the only caller but root it answers")
	tinyauth := fs.String("tinyauth", defaultTinyauth, "Tinyauth's container, checked for OAuth and LDAP settings before the page is answered")
	stackDir := fs.String("stack", defaultStack, "the stack folder")
	stateDir := fs.String("state", defaultState, "the engine's state folder")
	proposeSock := fs.String("propose-socket", api.ProposeSocket, "the proposer's socket (Store drafts), in the folder systemd-tmpfiles makes for it")
	proposer := fs.String("proposer", api.ProposerUser, "the proposer's user and group (Lumi's mcp-store): the only caller its socket answers")
	_ = fs.Parse(args)
	if os.Geteuid() != 0 {
		return errors.New("the engine runs as root (systemctl start aurora-store)")
	}
	if err := os.MkdirAll(*stateDir, 0o700); err != nil {
		return err
	}
	// One engine at a time: a second one (started by hand) would delete the
	// live socket and recover an op the live engine is still running.
	lock, err := os.OpenFile(filepath.Join(*stateDir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("another aurora-store engine is running (systemctl status aurora-store)")
	}
	logs := &api.LogBook{Dir: *stateDir + "/journal"}
	eng := engine.New(*stackDir, *stateDir, system.Exec{}, system.HTTP{})
	eng.Log = func(op, line string) {
		logs.Append(op, line)
		fmt.Printf("%s %s\n", op, line)
	}
	// Container updates: the registry through the daemon's own socket, and
	// the check's lines (fixed words) in the engine's log.
	eng.Reg = system.Registry{}
	eng.CheckLog = func(line string) { fmt.Println(line) }
	for _, a := range catalog.Apps {
		if err := a.Check(); err != nil {
			return err
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	// Ops run on their own context, not the signal's: a stop waits for the
	// one running to finish (or put itself back) before the engine exits.
	// One waiting on its app (up to 10 minutes) stops waiting and puts
	// itself back (step 1.8a), so the stop fits the unit's TimeoutStopSec.
	opCtx, cancelOps := context.WithCancel(context.Background())
	defer cancelOps()
	eng.Stopping = closedWhenDone(ctx)
	// The page is answered only while Tinyauth has local users only: checked
	// before the engine serves anyone (below), then every hour (within a
	// minute after any check that couldn't tell), and again right before a
	// page install or remove. The engine gets the gate before start-up
	// recovery so it can keep the page closed during Tinyauth changes and
	// inspect the restored container before serving requests.
	gate := &api.Gate{
		Probe: api.Tinyauth{Run: system.Exec{}, Container: *tinyauth}.Check,
		Log:   func(l string) { fmt.Println(l) },
	}
	eng.Gate = gate

	for _, err := range eng.RecoverAtStart(opCtx) {
		fmt.Fprintln(os.Stderr, "recover:", err)
	}

	if err := os.MkdirAll(dirOf(*sock), 0o755); err != nil {
		return err
	}
	ln, note, err := listen(*sock, *group, lookupGroup)
	if err != nil {
		return err
	}
	fmt.Println(note)
	pageUID, note := lookupPageUser(*pageUser)
	fmt.Println(note)
	gate.Check(ctx)
	go gate.Watch(ctx, time.Hour, time.Minute)
	srv := &api.Server{Engine: eng, Ctx: opCtx, Logs: logs, PageUID: pageUID, Gate: gate}
	// Each connection's caller is read from the socket (SO_PEERCRED): root
	// may call every route, the page's group only the page's.
	hs := &http.Server{Handler: srv.Handler(), ConnContext: api.ConnContext, ReadHeaderTimeout: 10 * time.Second}
	// The proposer's socket, when its user, group and folder are there.
	stopPropose, note, err := startPropose(*proposeSock, *proposer, lookupUser, lookupGroup, srv)
	if err != nil {
		fmt.Println(err)
	} else {
		fmt.Println(note)
	}
	// The nightly update check (03:17 in Indianapolis); a stop waits for a
	// check under way, which a stop cuts short between entries.
	nightlyDone := make(chan struct{})
	go func() {
		defer close(nightlyDone)
		srv.Nightly(ctx, opCtx, time.Now)
	}()
	shutDone := make(chan struct{})
	go func() {
		defer close(shutDone)
		<-ctx.Done()
		fmt.Println("stopping: finishing any running operation first (one waiting on its app puts itself back)")
		shut, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		shutdownBoth(shut, hs, stopPropose)
	}()
	fmt.Printf("aurora-store serving on %s (%d catalog apps)\n", *sock, len(catalog.Apps))
	if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	// Serve returns as soon as Shutdown starts; the handlers (which start
	// ops) are done only once Shutdown returns. Then wait for the ops.
	<-shutDone
	<-nightlyDone
	srv.Wait()
	return nil
}

// closedWhenDone is a channel closed once ctx is done: the engine's
// Stopping, closed by the stop signal.
func closedWhenDone(ctx context.Context) <-chan struct{} {
	ch := make(chan struct{})
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch
}

// listen makes the engine's socket: root:<group> 0660, so the Store page
// (in that group) can open it, or root's alone (0600) when the group isn't
// there, so nothing but root ever can by mistake. It's made 0600 and
// changes hands before it's opened up.
func listen(sock, group string, lookup func(string) (int, error)) (net.Listener, string, error) {
	_ = os.Remove(sock)
	old := syscall.Umask(0o177)
	ln, err := net.Listen("unix", sock)
	syscall.Umask(old)
	if err != nil {
		return nil, "", err
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		ln.Close()
		return nil, "", err
	}
	gid, err := lookup(group)
	if err != nil {
		return ln, fmt.Sprintf("no %s group (%v): the socket stays root's alone, so the Store page can't reach it", group, err), nil
	}
	if err := os.Chown(sock, 0, gid); err != nil {
		ln.Close()
		return nil, "", err
	}
	if err := os.Chmod(sock, 0o660); err != nil {
		ln.Close()
		return nil, "", err
	}
	return ln, fmt.Sprintf("socket %s: root and the %s group (the Store page's routes only)", sock, group), nil
}

// shutdownBoth shuts down the main socket's server and the proposer's
// (stop; nil when it isn't open) at once, within shut, so a proposer's
// request can't spend the main socket's time to finish what it's starting,
// nor the other way round.
func shutdownBoth(shut context.Context, main *http.Server, stop func(context.Context) error) {
	var wg sync.WaitGroup
	if stop != nil {
		wg.Add(1)
		go func() { defer wg.Done(); _ = stop(shut) }()
	}
	_ = main.Shutdown(shut)
	wg.Wait()
}

// startPropose opens the proposer's socket (listenPropose), refusing the
// main socket's page user (srv.PageUID) as its proposer, and serves it
// through the connection cap; stop shuts it down, which removes the socket.
func startPropose(sock, proposer string, lookupUser, lookupGroup func(string) (int, error), srv *api.Server) (stop func(context.Context) error, note string, err error) {
	ln, uid, note, err := listenPropose(sock, proposer, lookupUser, lookupGroup, srv.PageUID)
	if err != nil {
		return nil, "", err
	}
	ps := proposeHTTP(srv, uid)
	go func() {
		if err := ps.Serve(api.LimitListener(ln, proposeConns)); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(os.Stderr, "the proposer's socket:", err)
		}
	}()
	return ps.Shutdown, note, nil
}

// proposeConns is how many connections the proposer's socket takes at once.
const proposeConns = 4

// proposeHTTP is the proposer's socket's server: its allowlisted routes for uid,
// each connection's caller read from the socket (SO_PEERCRED), with read,
// write and idle timeouts and a small header limit, so a slow or stuck
// caller can't hold it.
func proposeHTTP(srv *api.Server, uid int) *http.Server {
	return &http.Server{Handler: (&api.ProposeServer{Main: srv, ProposerUID: uid}).Handler(), ConnContext: api.ConnContext,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: time.Minute,
		MaxHeaderBytes: 16 << 10, DisableGeneralOptionsHandler: true}
}

// listenPropose opens the proposer's socket, root:<proposer> 0660, in its
// folder, when the proposer's user and group are there (install.sh makes
// them), the user is neither root, nobody (65532) nor the page's user, and
// the folder is the one systemd-tmpfiles makes: root's and the proposer
// group's, 0750, not a link. The engine never makes the folder; it only
// makes the socket again inside it. Otherwise it says why it doesn't open it.
func listenPropose(sock, proposer string, lookupUser, lookupGroup func(string) (int, error), pageUID int) (net.Listener, int, string, error) {
	uid, err := lookupUser(proposer)
	if err != nil {
		return nil, 0, "", fmt.Errorf("no %s user (%v): the proposer's socket isn't opened", proposer, err)
	}
	if uid <= 0 || uid == 65532 || uid == pageUID {
		return nil, 0, "", fmt.Errorf("%s isn't a user the engine can answer there (uid %d): the proposer's socket isn't opened", proposer, uid)
	}
	gid, err := lookupGroup(proposer)
	if err != nil {
		return nil, 0, "", fmt.Errorf("no %s group (%v): the proposer's socket isn't opened", proposer, err)
	}
	if err := checkProposeDir(dirOf(sock), gid); err != nil {
		return nil, 0, "", fmt.Errorf("%v: the proposer's socket isn't opened (systemd-tmpfiles --create /etc/tmpfiles.d/aurora-store-propose.conf)", err)
	}
	ln, note, err := listen(sock, proposer, func(string) (int, error) { return gid, nil })
	if err != nil {
		return nil, 0, "", err
	}
	_ = note
	return ln, uid, fmt.Sprintf("proposer's socket %s: %s (uid %d) only, %d routes", sock, proposer, uid, len(api.ProposeRoutes)), nil
}

// checkProposeDir: the proposer's folder is a folder (not a link), root's
// and group gid's, mode 0750.
func checkProposeDir(dir string, gid int) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.IsDir() || !ok || st.Uid != 0 || int(st.Gid) != gid || fi.Mode().Perm() != 0o750 {
		return fmt.Errorf("%s isn't a folder of root's and the proposer's group, mode 0750", dir)
	}
	return nil
}

// lookupPageUser is the page user's uid, or -1 (nobody but root is
// answered) when there's no such user, or it's root.
func lookupPageUser(name string) (int, string) {
	u, err := user.Lookup(name)
	if err != nil {
		return -1, fmt.Sprintf("no %s user (%v): nobody but root is answered", name, err)
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil || uid <= 0 {
		return -1, fmt.Sprintf("%s isn't a user the engine can answer (uid %s): nobody but root is answered", name, u.Uid)
	}
	return uid, fmt.Sprintf("the Store page is %s (uid %d)", name, uid)
}

func lookupUser(name string) (int, error) {
	u, err := user.Lookup(name)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(u.Uid)
}

func lookupGroup(name string) (int, error) {
	g, err := user.LookupGroup(name)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(g.Gid)
}

func dirOf(p string) string {
	if i := strings.LastIndex(p, "/"); i > 0 {
		return p[:i]
	}
	return "."
}

// ---- command line ------------------------------------------------------------

type settingsFlags struct {
	fs                 *flag.FlagSet
	subdomain, group   *string
	noKuma, yes, plain *bool
}

func parseSettings(name string, args []string) (string, *settingsFlags, error) {
	f := &settingsFlags{fs: flag.NewFlagSet(name, flag.ContinueOnError)}
	f.subdomain = f.fs.String("subdomain", "", "the app's address: <subdomain>.<domain>")
	f.group = f.fs.String("group", "", "the dashboard group")
	f.noKuma = f.fs.Bool("no-kuma", false, "no Uptime Kuma check")
	f.yes = new(bool)
	f.fs.BoolVar(f.yes, "yes", false, "don't ask first")
	f.fs.BoolVar(f.yes, "y", false, "don't ask first (the same as -yes)")
	f.plain = f.fs.Bool("plain", false, "plain output")
	// The app name may come first or after the flags.
	var app string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		app, args = args[0], args[1:]
	}
	if err := f.fs.Parse(args); err != nil {
		return "", nil, err
	}
	if app == "" && f.fs.NArg() > 0 {
		app = f.fs.Arg(0)
	}
	return app, f, nil
}

// settings is the settings the command line sends for app: nil for an app
// outside its catalog (a draft, or a name it doesn't know), so the engine
// answers for it, its defaults or its refusal.
func (f *settingsFlags) settings(app string) *catalog.Settings {
	a, ok := catalog.Get(app)
	if !ok {
		return nil
	}
	return f.settingsFor(a)
}

// settingsFor is app a's defaults with the flags laid over them.
func (f *settingsFlags) settingsFor(a catalog.App) *catalog.Settings {
	s := a.Defaults()
	if *f.subdomain != "" {
		s.Subdomain = *f.subdomain
	}
	if *f.group != "" {
		s.Group = *f.group
	}
	// -no-kuma only ever turns Kuma off: it never turns it on over an
	// app's default (a draft's, say, which has none).
	s.Kuma = s.Kuma && !*f.noKuma
	return &s
}

func list(args []string) error {
	_, f, err := parseSettings("list", args)
	if err != nil {
		return err
	}
	var apps []api.CatalogApp
	if err := client().Do(context.Background(), "GET", "/v1/catalog", nil, &apps); err != nil {
		if *f.plain {
			// The stack command lists the catalog even when the engine is down.
			for _, a := range catalog.Apps {
				fmt.Printf("%-8s %-5s %s\n", a.ID, "?", a.Summary)
			}
			return nil
		}
		return err
	}
	for _, a := range apps {
		state := "off"
		if a.Installed {
			state = "on"
		}
		fmt.Printf("%-8s %-5s %s\n", a.ID, state, a.Summary)
	}
	// Installed drafts too, so "stack list" shows them and "stack undo"
	// reaches them (a draft is installed on the Store page only).
	var recs []api.InstalledApp
	if err := client().Do(context.Background(), "GET", "/v1/installed", nil, &recs); err != nil {
		return err
	}
	for _, r := range recs {
		if _, isCatalog := catalog.Get(r.App); r.Draft != "" && !isCatalog { // the catalog wins
			fmt.Printf("%-8s %-5s %s\n", r.App, "on", "Installed from a draft on the Store page ("+r.Image+")")
		}
	}
	return nil
}

func getReview(app string, f *settingsFlags) (engine.Review, error) {
	var rv engine.Review
	// An app outside the command line's catalog still goes to the engine,
	// with no settings, so its answer is the one shown: a draft is reviewed
	// and installed on the Store page, any other name isn't in the catalog.
	err := client().Do(context.Background(), "POST", "/v1/review", api.Request{App: app, Settings: f.settings(app)}, &rv)
	return rv, err
}

func printReview(rv engine.Review) {
	fmt.Printf("\n%s at %s\n", rv.Name, rv.Address)
	fmt.Printf("  Dashboard group: %s   Uptime Kuma check: %v\n", rv.Settings.Group, rv.Settings.Kuma)
	if rv.AppDataKept {
		fmt.Printf("  Settings folder: %s (kept from before; the app starts with those settings)\n", rv.AppData)
	} else {
		fmt.Printf("  Settings folder: %s (new)\n", rv.AppData)
	}
	if fa := rv.FirstAdmin; fa != nil {
		switch {
		case fa.Ask:
			fmt.Printf("  First admin: %s, its password typed at install (on the Store page)\n", fa.User)
		case fa.MadeBy == engine.MadeByUnknown:
			// The Store can't say who made its database: the admin there may
			// be one of its own.
			fmt.Printf("  First admin: there already, in its kept database: %s if the Store made it, or one the database held before\n", fa.User)
		default:
			fmt.Printf("  First admin: %s, there already (kept in its settings folder)\n", fa.User)
		}
	}
	for _, r := range rv.Risks {
		fmt.Printf("  ! %s\n", r)
	}
	for _, n := range rv.Notes {
		fmt.Printf("  - %s\n", n)
	}
	fmt.Println("\nFiles:")
	for _, fc := range rv.Files {
		switch {
		case fc.Action == "keep":
			fmt.Printf("  %s (kept as it is)\n", fc.Path)
		case len(fc.Lines) == 0:
			fmt.Printf("  %s (new; its secrets aren't shown)\n", fc.Path)
		default:
			fmt.Printf("  %s (new, %d lines)\n", fc.Path, len(fc.Lines))
			for _, l := range fc.Lines {
				fmt.Printf("    + %s\n", l)
			}
		}
	}
	fmt.Println("\nChecks:")
	for _, c := range rv.Checks {
		mark := "ok  "
		if !c.OK {
			mark = "FAIL"
		}
		fmt.Printf("  %s %s", mark, c.Name)
		if c.Detail != "" {
			fmt.Printf(": %s", c.Detail)
		}
		fmt.Println()
	}
}

func review(args []string) error {
	app, f, err := parseSettings("review", args)
	if err != nil {
		return err
	}
	if app == "" {
		usage(2)
	}
	rv, err := getReview(app, f)
	if err != nil {
		return err
	}
	printReview(rv)
	if !rv.OK {
		return errors.New("a check failed, so it can't be installed as it is")
	}
	fmt.Println("\nNothing has changed. Install with: stack install", app)
	return nil
}

func confirm(question string) bool {
	if fi, err := os.Stdin.Stat(); err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return false // not a terminal: pass --yes
	}
	fmt.Printf("%s [y/N] ", question)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	line = strings.ToLower(strings.TrimSpace(line))
	return line == "y" || line == "yes"
}

func install(args []string) error {
	app, f, err := parseSettings("install", args)
	if err != nil {
		return err
	}
	if app == "" {
		usage(2)
	}
	rv, err := getReview(app, f)
	if err != nil {
		return err
	}
	printReview(rv)
	if !rv.OK {
		return errors.New("a check failed, so nothing was installed")
	}
	if rv.FirstAdmin != nil && rv.FirstAdmin.Ask {
		// The password is typed on the Store page (Ronnie, Nov 29), never
		// on a command line or in a chat.
		return fmt.Errorf("%s's first admin password is typed at install, on the Store page: install it from there (https://store.%s/apps/%s). Nothing was installed", rv.Name, storeDomain(rv.Address), app)
	}
	if !*f.yes && !confirm("\nInstall "+rv.Name+"?") {
		fmt.Println("Nothing was installed.")
		return nil
	}
	var st api.Started
	if err := client().Do(context.Background(), "POST", "/v1/install", api.Request{App: app, Settings: &rv.Settings, Hash: rv.Hash}, &st); err != nil {
		return err
	}
	return follow(st.Op)
}

func remove(args []string) error {
	app, f, err := parseSettings("remove", args)
	if err != nil {
		return err
	}
	if app == "" {
		usage(2)
	}
	if !*f.yes && !confirm("Remove "+app+"? Its container and address go; its settings folder and .env (its keys) are kept.") {
		fmt.Println("Nothing was removed.")
		return nil
	}
	var st api.Started
	if err := client().Do(context.Background(), "POST", "/v1/remove", api.Request{App: app}, &st); err != nil {
		return err
	}
	return follow(st.Op)
}

// storeDomain is the stack's domain, from an app's address
// (https://<subdomain>.<domain>).
func storeDomain(address string) string {
	host := strings.TrimPrefix(address, "https://")
	if _, d, ok := strings.Cut(host, "."); ok {
		return d
	}
	return host
}

// follow prints an op's log as it runs, until it ends.
func follow(op string) error {
	seen := 0
	c := client() // one connection for the whole follow, not one a second
	for {
		var s api.OpStatus
		if err := c.Do(context.Background(), "GET", "/v1/ops/"+op, nil, &s); err != nil {
			return err
		}
		for ; seen < len(s.Log); seen++ {
			fmt.Println(s.Log[seen])
		}
		switch s.State {
		case "done":
			for _, w := range s.Warnings {
				fmt.Println("!", w)
			}
			return nil
		case "rolled_back", "rollback_failed":
			return fmt.Errorf("%s (journal: %s)", s.Error, op)
		case "interrupted":
			return fmt.Errorf("it stopped before it ended; see aurora-store status %s, then run aurora-store recover", op)
		case "abandoned":
			return fmt.Errorf("it was set aside (journal: %s)", op)
		}
		time.Sleep(time.Second)
	}
}

func activity([]string) error {
	var ops []engine.Op
	if err := client().Do(context.Background(), "GET", "/v1/activity", nil, &ops); err != nil {
		return err
	}
	for _, o := range ops {
		fmt.Printf("%s  %-7s %-10s %-15s %s\n", o.Started.Local().Format("2006-01-02 15:04"), o.Kind, o.App, o.State, via(o.By))
	}
	return nil
}

// via is where an op came from, for the activity list: the page's name is
// shown by status only.
func via(w engine.Who) string {
	switch w.Via {
	case "lumi":
		return "Lumi"
	case "root":
		return "command line"
	case "page":
		return "Store page"
	}
	return ""
}

// recoverCmd starts a recover and follows it to its end, reading its state
// again every few seconds: an update's put-back (a restore, then up to 10
// minutes' probe) can outlast one request.
func recoverCmd(args []string) error {
	var req api.RecoverRequest
	switch {
	case len(args) == 0:
	case len(args) == 2 && args[0] == "--restore-again":
		req.RestoreAgain = args[1]
	default:
		usage(2)
	}
	ctx := context.Background()
	c := client()
	var started api.RecoverStatus
	if err := c.Do(ctx, "POST", "/v1/recover", req, &started); err != nil {
		return err
	}
	r := started
	if started.Started.IsZero() {
		// An engine from before container updates (the one running until a
		// deploy restarts it) answers once it has put everything back, with
		// its problems and no start: that answer is the outcome.
		return recovered(r)
	}
	fmt.Println("putting back what didn't end cleanly (aurora-store activity shows each one)...")
	for {
		time.Sleep(recoverPoll)
		r = api.RecoverStatus{} // each answer read whole: a field it leaves out is zero
		if err := c.Do(ctx, "GET", "/v1/recover", nil, &r); err != nil {
			return err
		}
		if !r.Started.Equal(started.Started) {
			// The engine keeps the last recover in memory: it restarted
			// meanwhile (or another recover began after this one ended).
			return errors.New("the Store's engine no longer has this recover (it restarted meanwhile?); aurora-store activity shows what's left, and aurora-store recover runs it again")
		}
		if !r.Running {
			break
		}
	}
	return recovered(r)
}

// recoverPoll is how often recoverCmd reads the recover's state again.
var recoverPoll = 2 * time.Second

// recovered says how a recover ended.
func recovered(r api.RecoverStatus) error {
	if len(r.Problems) == 0 {
		fmt.Println("Nothing left to put back.")
		return nil
	}
	for _, p := range r.Problems {
		fmt.Println("!", p)
	}
	return errors.New("some operations still couldn't be put back")
}

func abandonCmd(args []string) error {
	yes := false
	var rest []string
	for _, a := range args {
		if isYes(a) {
			yes = true
			continue
		}
		rest = append(rest, a)
	}
	if len(rest) < 1 {
		usage(2)
	}
	args = rest
	note := strings.Join(args[1:], " ")
	if note == "" {
		note = "no note"
	}
	if !yes && !confirm("Set aside "+args[0]+"? Nothing on the server changes; new installs and removes start again.") {
		fmt.Println("Nothing changed.")
		return nil
	}
	if err := client().Do(context.Background(), "POST", "/v1/abandon", api.AbandonRequest{Op: args[0], Note: note}, nil); err != nil {
		return err
	}
	fmt.Println("Set aside.")
	return nil
}

func proposeCmd(args []string) error {
	if len(args) != 1 {
		usage(2)
	}
	f, err := os.Open(args[0])
	if err != nil {
		return err
	}
	defer f.Close()
	d, err := catalog.DecodeDraft(f)
	if err != nil {
		return err
	}
	var p api.Proposed
	if err := client().Do(context.Background(), "POST", "/v1/propose", d, &p); err != nil {
		return err
	}
	fmt.Printf("Kept as draft %s. Review and install it on the Store page.\n", p.ID)
	return nil
}

func draftsCmd(args []string) error {
	if len(args) != 0 {
		usage(2)
	}
	var ds []engine.DraftView
	if err := client().Do(context.Background(), "GET", "/v1/drafts", nil, &ds); err != nil {
		return err
	}
	if len(ds) == 0 {
		fmt.Println("No drafts.")
		return nil
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	for _, d := range ds {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s (%s)\n", d.ID, d.App, d.State, d.Proposed.Local().Format("2006-01-02 15:04"), d.By)
	}
	return w.Flush()
}

func discardCmd(args []string) error {
	yes := false
	var rest []string
	for _, a := range args {
		if isYes(a) {
			yes = true
			continue
		}
		rest = append(rest, a)
	}
	if len(rest) != 1 {
		usage(2)
	}
	if !yes && !confirm("Discard draft "+rest[0]+"? Nothing on the server changes.") {
		fmt.Println("Nothing changed.")
		return nil
	}
	if err := client().Do(context.Background(), "POST", "/v1/discard", api.DiscardRequest{ID: rest[0]}, nil); err != nil {
		return err
	}
	fmt.Println("Discarded.")
	return nil
}

// isYes says whether a word on abandon's command line is its "don't ask
// first" flag, as install and remove take it.
func isYes(a string) bool {
	switch a {
	case "-y", "--y", "-yes", "--yes":
		return true
	}
	return false
}

func status(args []string) error {
	if len(args) != 1 {
		usage(2)
	}
	if engine.IsRunID(args[0]) {
		return runStatus(args[0])
	}
	var s api.OpStatus
	if err := client().Do(context.Background(), "GET", "/v1/ops/"+args[0], nil, &s); err != nil {
		return err
	}
	fmt.Printf("%s %s: %s\n", s.Kind, s.App, s.State)
	switch s.By.Via {
	case "lumi":
		fmt.Println("started from Lumi")
	case "root":
		fmt.Println("started from the command line")
	case "page":
		fmt.Printf("started from the Store page by %s (uid %d)\n", s.By.Name, s.By.UID)
	}
	for _, l := range s.Log {
		fmt.Println(l)
	}
	if s.Error != "" {
		fmt.Println("error:", s.Error)
	}
	for _, w := range s.Warnings {
		fmt.Println("!", w)
	}
	for _, l := range s.Left {
		fmt.Println("not put back yet:", l)
	}
	if u := s.Update; u != nil {
		if u.SelfVersion != "" {
			// The plan's Plex paragraph: the version to set VERSION to in its
			// compose override before aurora-store recover, when the put-back
			// failed on the version it downloads on its own.
			fmt.Println("it updates itself; the version it ran before the update:", u.SelfVersion)
		}
		for _, k := range u.Skipped {
			fmt.Println("left out of its copy (not a plain file):", k)
		}
	}
	return nil
}

// ---- updates -----------------------------------------------------------------

func updatesCmd(args []string) error {
	switch {
	case len(args) == 0 || (len(args) == 1 && args[0] == "list"):
		return printUpdates(context.Background())
	case len(args) == 1 && args[0] == "check":
		return checkUpdatesCmd()
	case len(args) >= 2 && len(args) <= 3 && args[0] == "apply" && args[1] == "--all":
		yes := len(args) == 3 && isYes(args[2])
		if len(args) == 3 && !yes {
			usage(2)
		}
		return applyAllCmd(yes)
	case len(args) >= 2 && len(args) <= 3 && args[0] == "apply":
		yes := len(args) == 3 && isYes(args[2])
		if len(args) == 3 && !yes {
			usage(2)
		}
		return applyCmd(args[1], yes)
	case len(args) >= 2 && len(args) <= 3 && args[0] == "apply-settings":
		yes := len(args) == 3 && isYes(args[2])
		if len(args) == 3 && !yes {
			usage(2)
		}
		return applySettingsCmd(args[1], yes)
	}
	usage(2)
	return nil
}

// applyCmd updates one entry: the image ids it passes are the ones it reads
// from the list at that moment (the engine refuses when either has changed
// since), and it follows the op to its end.
func applyCmd(name string, yes bool) error {
	ctx := context.Background()
	var u engine.Updates
	if err := client().Do(ctx, "GET", "/v1/updates", nil, &u); err != nil {
		return err
	}
	var st *engine.EntryState
	for i := range u.Entries {
		if u.Entries[i].Name == name {
			st = &u.Entries[i]
		}
	}
	switch {
	case st == nil:
		return fmt.Errorf("%s isn't on the update list (aurora-store updates)", name)
	case st.State != engine.StateUpdate && st.State != engine.StateFailed:
		return fmt.Errorf("%s reads %s, so there's nothing to apply", name, st.State)
	}
	what := "update " + name
	if st.State == engine.StateFailed {
		what = "try " + name + "'s update again (it failed last time)"
	}
	fmt.Printf("%s: %s, from %s to %s.\n", what, st.Reason, short(st.Running), short(st.Candidate))
	fmt.Println("Its databases, if it has any, are copied first with its containers stopped; then it's made again from the new image, and if it doesn't answer, its old image (and those copies) are put back.")
	if !yes && !confirm("Go ahead?") {
		return errors.New("nothing was changed")
	}
	var started api.Started
	if err := client().Do(ctx, "POST", "/v1/updates/apply", api.ApplyRequest{Name: name, Running: st.Running, Candidate: st.Candidate}, &started); err != nil {
		return err
	}
	fmt.Println("journal:", started.Op)
	return follow(started.Op)
}

// runPoll is how often apply --all reads its run again.
var runPoll = time.Second

// describeUpdateAll keeps protected entries in the request so the engine
// can recheck them under lock and record each skip in the run.
func describeUpdateAll(out io.Writer, entries []engine.EntryState) (api.UpdateAllRequest, string) {
	var req api.UpdateAllRequest
	var failed []string
	skips := 0
	for _, st := range entries {
		switch st.State {
		case engine.StateUpdate:
			req.Entries = append(req.Entries, engine.RunEntry{Name: st.Name, Running: st.Running, Candidate: st.Candidate})
			reason := st.Reason
			if st.FirstUpdateRequired {
				skips++
				reason = "expected skip (first update must succeed separately as root)"
			}
			fmt.Fprintf(out, "  %s: %s, from %s to %s\n", st.Name, reason, short(st.Running), short(st.Candidate))
		case engine.StateFailed:
			failed = append(failed, st.Name)
		}
	}
	if len(failed) > 0 {
		fmt.Fprintf(out, "Left out of Update all after a failed attempt (%s). Retry individually with aurora-store updates apply <name> as root.\n", strings.Join(failed, ", "))
	}
	n := len(req.Entries)
	if n == 0 {
		fmt.Fprintln(out, "Nothing on the list reads update. Nothing was changed.")
		return req, ""
	}
	fmt.Fprintln(out, "Eligible apps update in turn (Caddy, Tinyauth and wg-easy last). The Store copies databases first and tries to restore them if the app doesn't answer. A failed update stops the run. Earlier updates stay in place.")
	if skips > 0 {
		return req, fmt.Sprintf("Start Update all (%d eligible, %d expected to be skipped)?", n-skips, skips)
	}
	return req, fmt.Sprintf("Update these %d?", n)
}

// applyAllCmd is Update all (step 1.4): it sends every entry that reads
// update, with the image ids it read from the list at that moment (the
// engine skips one whose ids changed since), and follows the run to its end,
// each op's log as it runs and each entry's outcome as it settles.
func applyAllCmd(yes bool) error {
	ctx := context.Background()
	var u engine.Updates
	if err := client().Do(ctx, "GET", "/v1/updates", nil, &u); err != nil {
		return err
	}
	req, question := describeUpdateAll(os.Stdout, u.Entries)
	if len(req.Entries) == 0 {
		return nil
	}
	if !yes && !confirm(question) {
		return errors.New("nothing was changed")
	}
	var started api.RunStarted
	if err := client().Do(ctx, "POST", "/v1/update-all", req, &started); err != nil {
		return err
	}
	fmt.Println("run:", started.Run)
	return followRun(started.Run)
}

// followRun prints a run's ops' logs and its entries' outcomes until it
// ends; an error when it stopped.
func followRun(id string) error {
	c := client()
	said := map[string]bool{} // entries whose outcome was printed
	logs := map[string]int{}  // lines printed of each op's log
	for {
		var run engine.Run
		if err := c.Do(context.Background(), "GET", "/v1/ops/"+id, nil, &run); err != nil {
			return fmt.Errorf("%v; once the engine answers, aurora-store status %s shows how the run went", err, id)
		}
		for _, o := range run.Entries {
			if o.Op != "" && !said[o.Entry] {
				if _, ok := logs[o.Op]; !ok {
					logs[o.Op] = 0
					fmt.Printf("%s (journal: %s)\n", o.Entry, o.Op)
				}
				var s api.OpStatus
				if err := c.Do(context.Background(), "GET", "/v1/ops/"+o.Op, nil, &s); err == nil {
					for ; logs[o.Op] < len(s.Log); logs[o.Op]++ {
						fmt.Println("  " + s.Log[logs[o.Op]])
					}
				}
			}
			if o.Outcome != engine.OutcomeNotReached && !said[o.Entry] {
				said[o.Entry] = true
				fmt.Println(outcomeLine(o))
			}
		}
		if run.State == engine.RunRunning {
			time.Sleep(runPoll)
			continue
		}
		for _, o := range run.Entries {
			if !said[o.Entry] {
				fmt.Println(outcomeLine(o))
			}
		}
		if run.State == engine.RunDone {
			return nil
		}
		for _, o := range run.Entries {
			switch o.Outcome {
			case engine.OutcomeDone, engine.OutcomeSkipped, engine.OutcomeNotReached:
				continue
			}
			return fmt.Errorf("the run stopped at %s: see aurora-store status %s (run %s)", outcomeLine(o), o.Op, id)
		}
		return fmt.Errorf("the run stopped; the lines above say why (aurora-store status %s shows the run)", id)
	}
}

// runStatus prints an Update all run's record: its state and each entry's
// outcome (aurora-store status <op> on one of its ops has the op's log).
func runStatus(id string) error {
	var run engine.Run
	if err := client().Do(context.Background(), "GET", "/v1/ops/"+id, nil, &run); err != nil {
		return err
	}
	fmt.Printf("update_all: %s (started %s", run.State, run.Started.Local().Format("2006-01-02 15:04"))
	if !run.Ended.IsZero() {
		fmt.Printf(", ended %s", run.Ended.Local().Format("15:04"))
	}
	fmt.Println(")")
	for _, o := range run.Entries {
		line := "  " + o.Entry + ": " + o.Outcome
		if o.Op != "" {
			line += " (journal: " + o.Op + ")"
		}
		if o.Reason != "" {
			line += " (" + o.Reason + ")"
		}
		fmt.Println(line)
	}
	return nil
}

func outcomeLine(o engine.RunOutcome) string {
	if o.Reason != "" {
		return o.Entry + ": " + o.Outcome + " (" + o.Reason + ")"
	}
	return o.Entry + ": " + o.Outcome
}

// applySettingsCmd is apply-settings (step 1.2b, rule 3): the engine
// checks everything again (the entry's settings changed, its reference
// still naming the image it runs, compose's dry run) before it journals
// anything, and it follows the op to its end.
func applySettingsCmd(name string, yes bool) error {
	fmt.Printf("apply %s's compose settings: its containers are made again, from the image they run now, with the settings its compose files name.\n", name)
	fmt.Println("Nothing is copied or put back: if it doesn't answer afterwards, the new settings stay and the op says why.")
	if !yes && !confirm("Go ahead?") {
		return errors.New("nothing was changed")
	}
	var started api.Started
	if err := client().Do(context.Background(), "POST", "/v1/updates/apply-settings", api.ApplySettingsRequest{Name: name}, &started); err != nil {
		return err
	}
	fmt.Println("journal:", started.Op)
	return follow(started.Op)
}

// short is an image id's first 12 hex digits.
func short(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	if len(id) > 12 {
		id = id[:12]
	}
	return id
}

func checkUpdatesCmd() error {
	ctx := context.Background()
	var started api.CheckStarted
	if err := client().Do(ctx, "POST", "/v1/updates/check", struct{}{}, &started); err != nil {
		return err
	}
	fmt.Println("checking (new images are downloaded under the Store's own name; no container changes)...")
	for {
		time.Sleep(2 * time.Second)
		var u engine.Updates
		if err := client().Do(ctx, "GET", "/v1/updates", nil, &u); err != nil {
			return err
		}
		if u.Checking {
			continue
		}
		if u.Checked.Before(started.Started.Truncate(time.Second)) {
			return errors.New("the check ended without a new list (journalctl -u aurora-store says why)")
		}
		break
	}
	return printUpdates(ctx)
}

func printUpdates(ctx context.Context) error {
	var u engine.Updates
	if err := client().Do(ctx, "GET", "/v1/updates", nil, &u); err != nil {
		return err
	}
	if u.Checking {
		fmt.Printf("a check is running (since %s)\n", u.Started.Local().Format("15:04"))
	}
	for _, r := range u.Runs {
		if r.State == engine.RunRunning {
			// It holds the engine's lock: every other operation answers busy.
			fmt.Printf("An Update all run is under way: aurora-store status %s\n", r.ID)
		}
	}
	if u.Checked.IsZero() {
		fmt.Println("no check has run yet: aurora-store updates check")
		return nil
	}
	fmt.Printf("checked %s (asked by %s)\n", u.Checked.Local().Format("Jan 2 15:04"), map[string]string{"person": "a person", "schedule": "the schedule"}[u.Asked])
	if u.Note != "" {
		fmt.Println("note:", u.Note)
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ENTRY\tGROUP\tSTATE\tWHY")
	for _, s := range u.Entries {
		name := s.Name
		if len(s.Services) > 1 {
			name += " (" + strings.Join(s.Services, " + ") + ")"
		}
		why := s.Reason
		switch s.Version {
		case "":
		case "latest", "public":
			why = strings.TrimPrefix(why+"; ", "; ") + "it updates itself at every start (VERSION " + s.Version + "), which the Store doesn't put back"
		default:
			why = strings.TrimPrefix(why+"; ", "; ") + "its VERSION is pinned to " + s.Version
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", name, s.Group, s.State, why)
	}
	tw.Flush()
	fmt.Printf("%d to update\n", u.UpdateCount())
	return nil
}
