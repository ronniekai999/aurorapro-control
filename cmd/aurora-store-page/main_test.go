package main

import (
	"os"
	"path/filepath"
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
