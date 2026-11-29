package main

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestListenSocket(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "page.sock")
	ln, err := listenSocket(sock)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(sock)
	if err != nil || fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket: %v %v", fi.Mode(), err)
	}
	// A socket left behind (a crash keeps the file) is replaced.
	ln.(interface{ SetUnlinkOnClose(bool) }).SetUnlinkOnClose(false)
	ln.Close()
	ln, err = listenSocket(sock)
	if err != nil {
		t.Fatalf("a leftover socket: %v", err)
	}
	ln.Close()
	// Anything else at the path is left alone.
	file := filepath.Join(dir, "not-a-socket")
	if err := os.WriteFile(file, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := listenSocket(file); err == nil {
		t.Fatal("a file was replaced by the socket")
	}
	if b, _ := os.ReadFile(file); string(b) != "keep me" {
		t.Fatal("the file changed")
	}
}

func TestItRefusesToRunWithoutSettings(t *testing.T) {
	if os.Geteuid() == 0 {
		if err := run(nil); err == nil || err.Error() == "" {
			t.Fatal("ran as root")
		}
		return
	}
	t.Setenv("CREDENTIALS_DIRECTORY", "")
	if err := run(nil); err == nil {
		t.Fatal("ran without settings")
	}
}

// The socket systemd hands over (fd 3, LISTEN_PID this process) is the one
// the page serves; with none handed over, there's no listener.
func TestSystemdListener(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "page.sock")
	orig, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer orig.Close()
	f, err := orig.(*net.UnixListener).File()
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"LISTEN_PID": strconv.Itoa(os.Getpid()), "LISTEN_FDS": "1"}
	var asked uintptr
	file := func(fd uintptr, _ string) *os.File { asked = fd; return f }
	ln, err := systemdListener(func(k string) string { return env[k] }, os.Getpid(), file)
	if err != nil || ln == nil || asked != 3 {
		t.Fatalf("listener %v, err %v, fd %d", ln, err, asked)
	}
	defer ln.Close()
	go func() {
		if c, err := net.Dial("unix", sock); err == nil {
			c.Close()
		}
	}()
	c, err := ln.Accept()
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	c.Close()

	// Another process's sockets, or none, aren't this one's.
	for name, e := range map[string]map[string]string{
		"another pid": {"LISTEN_PID": "1", "LISTEN_FDS": "1"},
		"none":        {},
	} {
		if ln, err := systemdListener(func(k string) string { return e[k] }, os.Getpid(), file); ln != nil || err != nil {
			t.Errorf("%s: %v %v", name, ln, err)
		}
	}
	// Two sockets is a mistake in the unit.
	two := map[string]string{"LISTEN_PID": strconv.Itoa(os.Getpid()), "LISTEN_FDS": "2"}
	if _, err := systemdListener(func(k string) string { return two[k] }, os.Getpid(), file); err == nil {
		t.Error("two sockets were taken")
	}
}
