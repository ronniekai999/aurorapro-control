package engine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/crypto/bcrypt"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/render"
	"github.com/ronniekai999/aurorapro-control/store/stack"
)

// A users-file login (catalog FirstLogin.Users: Dozzle's): the engine
// writes the app's login file itself, in its settings folder, before its
// first start, with the password typed at install as its bcrypt hash. The
// app runs as root in its container, so the folder is root's (0700, made
// so by the engine) and the file root's 0600; nothing else of the password
// is kept anywhere. A kept file (an earlier install's) is used as it is, and
// no password is asked.

// loginCost is the bcrypt cost of the hash, as Dozzle's own "dozzle
// generate" writes it.
const loginCost = 11

// usersFile is the login file's path on the host.
func usersFile(a catalog.App, st stack.Stack) string {
	return filepath.Join(render.AppDataDir(a, st), a.FirstLogin.Database)
}

// openRootsFolder opens dir for writing in it, refusing a link (anywhere in
// its last part) and a folder that isn't root's alone to change: root's, and
// no write for group or others. The file is then made through the folder
// opened, so nothing swapped in after the check is written through. (Root
// is the engine's own uid: root on the server.)
func openRootsFolder(dir string) (*os.File, error) {
	fd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), dir)
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		f.Close()
		return nil, err
	}
	if int(st.Uid) != os.Geteuid() || st.Mode&0o022 != 0 {
		f.Close()
		return nil, fmt.Errorf("%s isn't root's alone to change (it's uid %d's, mode %o)", dir, st.Uid, st.Mode&0o777)
	}
	return f, nil
}

// writeLogin writes the app's login file with password's hash, as a new
// file only (an earlier one is never overwritten: its presence means no
// password is asked), journaled first so a failure removes it again, even
// one in the middle of writing it. When the file can't be made (one is there
// already, say, put there after the review), the undo is taken off the
// journal again: a put-back must never remove a file this op didn't write.
// The step names the file, never the hash or the password.
func (e *Engine) writeLogin(op *Op, a catalog.App, st stack.Stack, password string) error {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), loginCost)
	if err != nil {
		return errors.New("couldn't make the password's hash") // never its words: they could quote it
	}
	body, err := render.UsersFile(a, string(hash))
	if err != nil {
		return err
	}
	file := usersFile(a, st)
	dir, err := openRootsFolder(filepath.Dir(file))
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := e.push(op, Undo{Kind: "remove_login", Path: file}); err != nil {
		return err
	}
	fd, err := syscall.Openat(int(dir.Fd()), filepath.Base(file), syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		// O_EXCL: nothing was made, so nothing is this op's to remove.
		op.Undo = op.Undo[:len(op.Undo)-1]
		if serr := e.save(op); serr != nil {
			return fmt.Errorf("writing %s: %v (and the journal couldn't drop its undo: %v; check the file before a put-back)", file, err, serr)
		}
		return fmt.Errorf("writing %s: %v", file, err)
	}
	f := os.NewFile(uintptr(fd), file)
	if _, err := f.Write([]byte(body)); err != nil {
		f.Close()
		return fmt.Errorf("writing %s: %v", file, err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("writing %s: %v", file, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("writing %s: %v", file, err)
	}
	return e.step(op, "Wrote "+file+": "+a.Name+"'s login, "+a.FirstLogin.User+", the password's bcrypt hash (not shown)")
}

// removeLogin undoes writeLogin: the file goes, through its folder opened
// as writeLogin opened it (a link swapped in for the folder is refused).
func removeLogin(file string) error {
	dir, err := openRootsFolder(filepath.Dir(file))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := syscall.Unlinkat(int(dir.Fd()), filepath.Base(file)); err != nil && !errors.Is(err, syscall.ENOENT) {
		return err
	}
	return nil
}

// checkLoginFolder: for a users-file login with its settings folder kept,
// the folder is a folder, root's alone to change, and the login file, when
// it's there, a plain file of root's that no one else may read.
func checkLoginFolder(a catalog.App, st stack.Stack) error {
	dir := render.AppDataDir(a, st)
	fi, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return nil // made at install, root's 0700
	}
	if err != nil {
		return err
	}
	sys, _ := fi.Sys().(*syscall.Stat_t)
	if !fi.IsDir() || sys == nil || int(sys.Uid) != os.Geteuid() || fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s must be a folder root's alone to change (its login file is there): chown root:root and chmod 700 it, or move it away for a new one", dir)
	}
	file := usersFile(a, st)
	fi, err = os.Lstat(file)
	if os.IsNotExist(err) {
		return nil // written at install, with the password typed then
	}
	if err != nil {
		return err
	}
	sys, _ = fi.Sys().(*syscall.Stat_t)
	if !fi.Mode().IsRegular() || sys == nil || int(sys.Uid) != os.Geteuid() || fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s must be a plain file of root's that no one else may read (it holds the login's hash): chown root:root and chmod 600 it", file)
	}
	return nil
}
