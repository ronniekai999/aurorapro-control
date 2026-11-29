// Command aurora-store-page is the Store page (store.<domain>): systemd runs
// it as its own user (aurora-store-page.service), sandboxed. Its socket is
// systemd's (aurora-store-page.socket: root's, 0600, so only root, which is
// Caddy, can connect), handed over already listening; it reads its settings
// from the copy systemd hands it (LoadCredential), and asks the engine
// through the engine's socket, which its group may open.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/page"
)

const defaultEngine = "/run/aurora-store/store.sock"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "aurora-store-page:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("aurora-store-page", flag.ExitOnError)
	listen := fs.String("listen", "", "a socket to make and listen on, instead of the one systemd hands over (for running it by hand)")
	engineSock := fs.String("engine", defaultEngine, "the engine's socket")
	settingsPath := fs.String("settings", "", "the settings file (default: the copy systemd hands over, $CREDENTIALS_DIRECTORY/settings)")
	_ = fs.Parse(args)

	if os.Geteuid() == 0 {
		return errors.New("the page runs as its own user, not root (systemctl start aurora-store-page)")
	}
	path := *settingsPath
	if path == "" {
		dir := os.Getenv("CREDENTIALS_DIRECTORY")
		if dir == "" {
			return errors.New("no settings: run it with systemd (LoadCredential=settings:...) or pass -settings")
		}
		path = filepath.Join(dir, "settings")
	}
	settings, err := page.LoadSettings(path)
	if err != nil {
		return err
	}

	logger := log.New(os.Stdout, "", 0) // journald adds the time
	p := &page.Page{
		Settings: settings,
		Engine:   page.Client{API: &api.Client{Socket: *engineSock}},
		Log:      logger.Printf,
	}
	handler, err := p.Handler()
	if err != nil {
		return err
	}

	ln, err := systemdListener(os.Getenv, os.Getpid(), os.NewFile)
	switch {
	case err != nil:
		return err
	case ln == nil && *listen == "":
		return errors.New("no socket: run it with systemd (aurora-store-page.socket hands it one) or pass -listen")
	case ln == nil:
		if ln, err = listenSocket(*listen); err != nil {
			return err
		}
	}
	for _, k := range []string{"LISTEN_PID", "LISTEN_FDS", "LISTEN_FDNAMES"} {
		os.Unsetenv(k)
	}
	hs := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      5 * time.Minute, // a review (2.2) waits on the engine's checks
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          logger,
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = hs.Shutdown(shut)
	}()
	logger.Printf("aurora-store-page serving store.%s on %s (%d allowed %s)", settings.Domain, ln.Addr(), len(settings.Allow), plural(len(settings.Allow), "name", "names"))
	if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// systemdListener is the socket systemd hands over (socket activation: one
// listening socket as fd 3, LISTEN_PID naming this process), or nil when it
// handed none.
func systemdListener(getenv func(string) string, pid int, file func(fd uintptr, name string) *os.File) (net.Listener, error) {
	if getenv("LISTEN_PID") != strconv.Itoa(pid) {
		return nil, nil
	}
	if n := getenv("LISTEN_FDS"); n != "1" {
		return nil, fmt.Errorf("systemd handed over %q sockets; the page takes exactly one", n)
	}
	f := file(3, "aurora-store-page.socket")
	if f == nil {
		return nil, errors.New("systemd's socket (fd 3) isn't there")
	}
	defer f.Close()
	ln, err := net.FileListener(f)
	if err != nil {
		return nil, fmt.Errorf("systemd's socket: %v", err)
	}
	if ln.Addr().Network() != "unix" {
		ln.Close()
		return nil, fmt.Errorf("systemd's socket is %s, not a Unix socket", ln.Addr().Network())
	}
	return ln, nil
}

// listenSocket makes a socket by hand (-listen), its user's alone (0600). A
// socket left from an earlier run is replaced, and anything else at that
// path is left alone (and refused).
func listenSocket(path string) (net.Listener, error) {
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%s is there and isn't a socket; not touching it", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	old := syscall.Umask(0o177)
	ln, err := net.Listen("unix", path)
	syscall.Umask(old)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
