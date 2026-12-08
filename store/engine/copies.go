package engine

// Container updates, step 1.2: rule 6, what an update copies of an entry's
// settings folder before its new version starts, the checks made before
// anything stops (the folder, links, room, and a filesystem that can rename
// without replacing), and the copies themselves. Every file is opened through
// folder descriptors without following a link (openat, O_NOFOLLOW), and read
// only when fstat says it's a regular file, so a link or a FIFO planted where
// a database should be is never followed, opened for writing or waited on.
// Nothing outside the entry's row is read.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"
	"unsafe"
)

const (
	// wholeLimit refuses a whole-folder copy above it (rule 6's last row).
	wholeLimit = 2 << 30
	// copyMargin is left over on each filesystem after an update's copies
	// (rule 4.1); restoreFloor after a put-back's restore (rule 5.1).
	copyMargin   = 5 << 30
	restoreFloor = 1 << 30
	// setAsideMark is in the name of every file a put-back set aside
	// (<name>.aurora-store-<op>): never copied, counted or set aside again.
	setAsideMark = ".aurora-store-"
	// checkPrefix names rule 4.1's two empty scratch files.
	checkPrefix   = ".aurora-store-check-"
	renameNoRepl  = 1 // RENAME_NOREPLACE
	atRemoveDir   = 0x200
	atSymlinkNoFo = 0x100 // AT_SYMLINK_NOFOLLOW
)

// CopyRow is what an entry's update copies (the plan's "What each entry
// copies"), relative to its settings folder. Each file listed or matched is
// copied with its -wal, -shm and -journal files when they're there.
type CopyRow struct {
	// Files are exact paths.
	Files []string `json:"files,omitempty"`
	// Globs are "<folder>/<pattern>" (path.Match on names in that one
	// folder, "" for the settings folder itself): "*.db", "data/*.db".
	Globs []string `json:"globs,omitempty"`
	// Whole copies every regular file under the folder (AutoKuma's row, and
	// a Store app or draft with no row of its own), refused above
	// wholeLimit; links, sockets and FIFOs are skipped and listed.
	Whole bool `json:"whole,omitempty"`
	// Skip are top-level folders a whole copy leaves out: a desktop draft's
	// .cache (Ronnie, Dec 6), which its apps rebuild on their own.
	Skip []string `json:"skip,omitempty"`
}

func (r CopyRow) empty() bool { return len(r.Files) == 0 && len(r.Globs) == 0 && !r.Whole }

var sideSuffixes = []string{"-wal", "-shm", "-journal"}

// CopiedFile is one file an update copied (UpdateRun.Copies), with what a
// restore sets back on it.
type CopiedFile struct {
	Service string `json:"service"`
	Rel     string `json:"rel"`
	UID     int    `json:"uid"`
	GID     int    `json:"gid"`
	Mode    uint32 `json:"mode"`
	Size    int64  `json:"size"`
	SHA256  string `json:"sha256"`
}

// CopiedDir is a folder a copied file is in (under the settings folder),
// with its owner, group and mode, so a restore can make it again when the
// new version removed it or put something else in its place (PR #47's
// review).
type CopiedDir struct {
	Service string `json:"service"`
	Rel     string `json:"rel"`
	UID     int    `json:"uid"`
	GID     int    `json:"gid"`
	Mode    uint32 `json:"mode"`
}

// dirsOf reads the folders the listed files are in, each once, outermost
// first.
func dirsOf(dirfd int, svc string, files []listed) ([]CopiedDir, error) {
	var out []CopiedDir
	seen := map[string]bool{}
	for _, f := range files {
		var chain []string
		for d := path.Dir(f.rel); d != "." && !seen[d]; d = path.Dir(d) {
			seen[d] = true
			chain = append([]string{d}, chain...)
		}
		for _, d := range chain {
			dfd, ok, err := openRelDir(dirfd, d)
			if err != nil || !ok {
				return nil, errNotPlain // listed a moment ago: replaced in between
			}
			var st syscall.Stat_t
			err = syscall.Fstat(dfd, &st)
			syscall.Close(dfd)
			if err != nil {
				return nil, err
			}
			out = append(out, CopiedDir{Service: svc, Rel: d, UID: int(st.Uid), GID: int(st.Gid), Mode: uint32(st.Mode) & 0o7777})
		}
	}
	return out, nil
}

// errNotPlain refuses an update that finds a link, or anything but a regular
// file or folder, where its row names one.
const errNotPlain = fixedErr("a link, or something besides a plain file or folder, is where its settings should be, so nothing was read")

// errTooBig refuses a whole-folder copy above wholeLimit.
const errTooBig = fixedErr("its settings folder holds more than 2 GiB to copy, so the Store doesn't update it")

// errBadName refuses a copy of a file or folder whose name the op's record
// can't hold as it is: JSON writes a name that isn't UTF-8 with U+FFFD in
// place of its odd bytes, so a restore read back from the journal (recover,
// --restore-again) would look for a copy under another name, set the real
// file aside and fail at every pass (PR #47's review). A control character
// would break the op's log lines. A restore sets such a file aside (it can't
// be in a copy), shown quoted.
const errBadName = fixedErr("a file or folder in its settings folder has a name the Store can't record (not UTF-8, or a control character), so nothing was read; rename it, then try again")

// nameOK says whether the op's record and log can hold name as it is.
func nameOK(name string) bool {
	if !utf8.ValidString(name) {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// shown is a name as the op's record and log write it: as it is when they
// can hold it, else Go-quoted (a restore setting aside a file the new
// version made under such a name).
func shown(name string) string {
	if nameOK(name) {
		return name
	}
	return strconv.Quote(name)
}

// errNoRoom refuses an update that couldn't keep its copies and a restore
// with copyMargin left over (rule 4.1).
const errNoRoom = fixedErr("there isn't room for its copies and a restore with 5 GiB left over")

// errRename refuses on a filesystem that can't rename without replacing.
const errRename = fixedErr("its settings folder's filesystem can't rename a file without replacing another, so the Store doesn't update it")

// ---- folders, opened without links ----

const dirFlags = syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC

// openDirNoLinks opens an absolute folder with no link anywhere in its path.
func openDirNoLinks(abs string) (int, error) {
	if !filepath.IsAbs(abs) || filepath.Clean(abs) != abs {
		return -1, errNotPlain
	}
	fd, err := syscall.Open("/", dirFlags, 0)
	if err != nil {
		return -1, err
	}
	for _, part := range strings.Split(strings.TrimPrefix(abs, "/"), "/") {
		if part == "" {
			continue
		}
		next, err := syscall.Openat(fd, part, dirFlags, 0)
		syscall.Close(fd)
		if err != nil {
			if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
				return -1, errNotPlain
			}
			return -1, err
		}
		fd = next
	}
	return fd, nil
}

// openRelDir opens a folder under dirfd, its parts each without a link; ok
// is false when a part isn't there.
func openRelDir(dirfd int, rel string) (int, bool, error) {
	fd, err := syscall.Dup(dirfd)
	if err != nil {
		return -1, false, err
	}
	if rel == "" || rel == "." {
		return fd, true, nil
	}
	for _, part := range strings.Split(rel, "/") {
		if part == "" || part == "." || part == ".." {
			syscall.Close(fd)
			return -1, false, errNotPlain
		}
		next, err := syscall.Openat(fd, part, dirFlags, 0)
		syscall.Close(fd)
		switch {
		case errors.Is(err, syscall.ENOENT):
			return -1, false, nil
		case errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR):
			return -1, false, errNotPlain
		case err != nil:
			return -1, false, err
		}
		fd = next
	}
	return fd, true, nil
}

// lstatAt is fstatat without following a link; ok false when it isn't there.
func lstatAt(dirfd int, name string) (syscall.Stat_t, bool, error) {
	var st syscall.Stat_t
	err := fstatat(dirfd, name, &st, atSymlinkNoFo)
	if errors.Is(err, syscall.ENOENT) {
		return st, false, nil
	}
	return st, err == nil, err
}

func fstatat(dirfd int, name string, st *syscall.Stat_t, flags int) error {
	p, err := syscall.BytePtrFromString(name)
	if err != nil {
		return err
	}
	if sysFstatat < 0 {
		return syscall.ENOSYS
	}
	_, _, e := syscall.Syscall6(uintptr(sysFstatat), uintptr(dirfd), uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(st)), uintptr(flags), 0, 0)
	if e != 0 {
		return e
	}
	return nil
}

func isReg(st syscall.Stat_t) bool { return st.Mode&syscall.S_IFMT == syscall.S_IFREG }
func isDir(st syscall.Stat_t) bool { return st.Mode&syscall.S_IFMT == syscall.S_IFDIR }

// renameNoReplace is renameat2 with RENAME_NOREPLACE.
func renameNoReplace(olddir int, oldname string, newdir int, newname string) error {
	if sysRenameat2 < 0 {
		return syscall.ENOSYS
	}
	o, err := syscall.BytePtrFromString(oldname)
	if err != nil {
		return err
	}
	n, err := syscall.BytePtrFromString(newname)
	if err != nil {
		return err
	}
	_, _, e := syscall.Syscall6(uintptr(sysRenameat2), uintptr(olddir), uintptr(unsafe.Pointer(o)), uintptr(newdir), uintptr(unsafe.Pointer(n)), renameNoRepl, 0)
	if e != 0 {
		return e
	}
	return nil
}

// ---- the settings folder ----

// settingsFolder is the host folder mounted at the entry's settings path in
// svc's container (rule 6): a real folder under APPDATA, with no link
// anywhere in its path.
func (e *Engine) settingsFolder(ctx context.Context, ent UpdateEntry, svc string) (string, error) {
	out, err := e.stdout(ctx, "docker", "inspect", "--type", "container", "--format", "{{json .Mounts}}", svc)
	if err != nil {
		return "", fixedErr("its container couldn't be read")
	}
	line := strings.TrimSpace(out)
	if i := strings.LastIndex(line, "\n"); i >= 0 {
		line = line[i+1:]
	}
	var mounts []struct{ Type, Source, Destination string }
	if err := json.Unmarshal([]byte(line), &mounts); err != nil {
		return "", fixedErr("its container couldn't be read")
	}
	st, err := e.stack()
	if err != nil {
		return "", err
	}
	appdata := filepath.Clean(st.AppData)
	for _, m := range mounts {
		if m.Destination != ent.Settings {
			continue
		}
		src := filepath.Clean(m.Source)
		if m.Type != "bind" || src != m.Source || !strings.HasPrefix(src, appdata+"/") {
			return "", fixedErr("its settings aren't a folder under APPDATA, so the Store doesn't update it")
		}
		fd, err := openDirNoLinks(src)
		if err != nil {
			if errors.Is(err, errNotPlain) {
				return "", errNotPlain
			}
			return "", fixedErr("its settings folder can't be opened")
		}
		syscall.Close(fd)
		return src, nil
	}
	return "", fixedErr("its settings folder isn't mounted where the Store expects it")
}

// ---- what a row lists ----

type listed struct {
	rel  string
	size int64
}

// listCopies is what the row names in the folder dirfd: every regular file,
// with its side files, and what a whole copy skipped (links, sockets, FIFOs).
// A link or anything but a regular file where the row names a file (or a
// folder it goes through) refuses (errNotPlain). Once ctx is done (rule
// 4.1's bound) it stops reading (errSlowFolder).
func listCopies(ctx context.Context, dirfd int, row CopyRow) (files []listed, skipped []string, err error) {
	return listFiles(ctx, dirfd, row, wholeLimit, true)
}

// listFiles is listCopies with a whole row's size limit (0: none). A restore
// lists with none: a folder that grew past the limit since its copy is still
// restored (PR #47's review). strict refuses a name the record can't hold
// (errBadName), as a copy must; a restore lists it, to set it aside.
func listFiles(ctx context.Context, dirfd int, row CopyRow, limit int64, strict bool) (files []listed, skipped []string, err error) {
	seen := map[string]bool{}
	add := func(dfd int, dir, name string, side bool) error {
		if ctx.Err() != nil {
			return errSlowFolder
		}
		rel := path.Join(dir, name)
		if seen[rel] {
			return nil
		}
		st, ok, err := lstatAt(dfd, name)
		if err != nil {
			return err
		}
		if ok && !isReg(st) {
			return errNotPlain
		}
		if ok {
			seen[rel] = true
			files = append(files, listed{rel, st.Size})
		}
		if side {
			return nil
		}
		// Its side files whether or not it's there: a -wal or -journal left
		// beside a main file the new version removed must be set aside too,
		// or SQLite replays it onto the restored file (PR #47's review).
		for _, sfx := range sideSuffixes {
			if err := addSide(dfd, dir, name+sfx, &files, seen); err != nil {
				return err
			}
		}
		return nil
	}
	inDir := func(dir string, f func(dfd int) error) error {
		dfd, ok, err := openRelDir(dirfd, dir)
		if err != nil || !ok {
			return err
		}
		defer syscall.Close(dfd)
		return f(dfd)
	}
	for _, f := range row.Files {
		dir, name := path.Split(f)
		if err := inDir(strings.TrimSuffix(dir, "/"), func(dfd int) error { return add(dfd, strings.TrimSuffix(dir, "/"), name, false) }); err != nil {
			return nil, nil, err
		}
	}
	for _, g := range row.Globs {
		dir, pat := path.Split(g)
		dir = strings.TrimSuffix(dir, "/")
		err := inDir(dir, func(dfd int) error {
			names, err := readNames(dfd)
			if err != nil {
				return err
			}
			for _, n := range names {
				if ctx.Err() != nil {
					return errSlowFolder
				}
				if strings.Contains(n, setAsideMark) {
					continue
				}
				// A side file names its main file, which may be gone.
				base := n
				for _, sfx := range sideSuffixes {
					if b, cut := strings.CutSuffix(n, sfx); cut {
						base = b
					}
				}
				if ok, _ := path.Match(pat, base); ok {
					if strict && !nameOK(n) {
						return errBadName
					}
					if err := add(dfd, dir, base, false); err != nil {
						return err
					}
				}
			}
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}
	if row.Whole {
		var total int64
		var walk func(dfd int, dir string) error
		walk = func(dfd int, dir string) error {
			names, err := readNames(dfd)
			if err != nil {
				return err
			}
			for _, n := range names {
				if ctx.Err() != nil {
					return errSlowFolder
				}
				rel := path.Join(dir, n)
				if strings.Contains(n, setAsideMark) || strings.HasPrefix(n, checkPrefix) || (dir == "" && slices.Contains(row.Skip, n)) {
					continue
				}
				if strict && !nameOK(n) {
					return errBadName
				}
				st, ok, err := lstatAt(dfd, n)
				if err != nil {
					return err
				}
				switch {
				case !ok:
				case isReg(st):
					files = append(files, listed{rel, st.Size})
					if total += st.Size; limit > 0 && total > limit {
						return errTooBig
					}
				case isDir(st):
					sub, err := syscall.Openat(dfd, n, dirFlags, 0)
					if err != nil {
						if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
							skipped = append(skipped, rel) // swapped for a link since the read
							continue
						}
						if errors.Is(err, syscall.ENOENT) {
							continue // removed since the read (a running app, at rule 4.1): nothing there to copy
						}
						return err
					}
					err = walk(sub, rel)
					syscall.Close(sub)
					if err != nil {
						return err
					}
				default:
					skipped = append(skipped, rel) // a link, socket, FIFO or device: never followed or opened
				}
			}
			return nil
		}
		if err := walk(dirfd, ""); err != nil {
			return nil, nil, err
		}
	}
	return files, skipped, nil
}

func addSide(dfd int, dir, name string, files *[]listed, seen map[string]bool) error {
	rel := path.Join(dir, name)
	if seen[rel] {
		return nil
	}
	st, ok, err := lstatAt(dfd, name)
	if err != nil || !ok {
		return err
	}
	if !isReg(st) {
		return errNotPlain
	}
	seen[rel] = true
	*files = append(*files, listed{rel, st.Size})
	return nil
}

// readNames lists a folder's names, sorted, through its descriptor.
func readNames(dirfd int) ([]string, error) {
	fd, err := syscall.Dup(dirfd)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "")
	defer f.Close()
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	names, err := f.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	return names, nil
}

func totalOf(files []listed) int64 {
	var n int64
	for _, f := range files {
		n += f.size
	}
	return n
}

// ---- rule 4.1's checks of a settings folder ----

// renameCheck makes an empty scratch file in the folder and renames it to a
// name not there with RENAME_NOREPLACE, as a restore's set-asides do, which
// must succeed; the file is removed. A rename onto a name that is there
// can't tell: the kernel answers EEXIST for it before the filesystem is
// asked, so a filesystem with no rename flags (a FUSE daemon on libfuse 2,
// NFS) would pass and then refuse the restore's renames (EINVAL). Empty
// scratch files an engine that died left are removed first.
func renameCheck(dirfd int) error {
	names, err := readNames(dirfd)
	if err != nil {
		return err
	}
	for _, n := range names {
		if strings.HasPrefix(n, checkPrefix) {
			if st, ok, _ := lstatAt(dirfd, n); ok && isReg(st) && st.Size == 0 {
				unlinkat(dirfd, n, 0)
			}
		}
	}
	var r [8]byte
	if _, err := rand.Read(r[:]); err != nil {
		return err
	}
	base := checkPrefix + hex.EncodeToString(r[:])
	a, b := base+"-a", base+"-b"
	fd, err := syscall.Openat(dirfd, a, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return fmt.Errorf("a scratch file couldn't be made in its settings folder: %w", err)
	}
	syscall.Close(fd)
	err = renameNoReplace(dirfd, a, dirfd, b)
	unlinkat(dirfd, a, 0)
	unlinkat(dirfd, b, 0)
	if err != nil {
		return errRename
	}
	return nil
}

func unlinkat(dirfd int, name string, flags int) error {
	p, err := syscall.BytePtrFromString(name)
	if err != nil {
		return err
	}
	_, _, e := syscall.Syscall(syscall.SYS_UNLINKAT, uintptr(dirfd), uintptr(unsafe.Pointer(p)), uintptr(flags))
	if e != 0 {
		return e
	}
	return nil
}

// devOf is the filesystem a path is on.
func devOf(p string) (uint64, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(p, &st); err != nil {
		return 0, err
	}
	return uint64(st.Dev), nil
}

// fsOf is the filesystem (st_dev) a folder open at fd is on (a variable for
// the tests: a mount inside a settings folder, Plex's Library on another
// disk, has its own). On the server, ext4 on one disk: the journal
// (/var/lib) and APPDATA (/srv/appdata, a bind mount of itself) read as one,
// as a bind mount shares its filesystem's st_dev. A btrfs subvolume or a ZFS
// dataset has its own while sharing its pool's free space, so room there
// would count each on its own: the plan's rule 4.1 says so.
var fsOf = func(fd int) (uint64, error) {
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return 0, err
	}
	return uint64(st.Dev), nil
}

// disks adds bytes up by filesystem (st_dev), with a path on each for its
// free space (the first one added: a settings folder, when it's on it).
type disks struct {
	need map[uint64]int64
	at   map[uint64]string
}

func (k *disks) add(dev uint64, at string, n int64) {
	if k.need == nil {
		k.need, k.at = map[uint64]int64{}, map[uint64]string{}
	}
	if _, ok := k.at[dev]; !ok {
		k.at[dev] = at
	}
	k.need[dev] += n
}

func (k *disks) merge(o disks) {
	for dev, n := range o.need {
		k.add(dev, o.at[dev], n)
	}
}

// fits says whether each filesystem has what it needs free, with margin
// left over (errNoRoom when one hasn't).
func (e *Engine) fits(k disks, margin uint64) error {
	for dev, n := range k.need {
		free, err := e.free(k.at[dev])
		if err != nil {
			return err
		}
		if uint64(n)+margin > free {
			return errNoRoom
		}
	}
	return nil
}

// folderDevs opens each folder the listed files are in once, "." (the
// settings folder) first, without following a link, and reads the
// filesystem it's on (fsOf), by its path under the settings folder; visit,
// when given, runs on each one opened (rule 4.1's rename check). The folders
// are gathered with a map, so a whole folder of many thousand files and
// folders goes through each once, and both passes stop at the first look
// after ctx is done (rule 4.1's bound: errSlowFolder).
func folderDevs(ctx context.Context, dirfd int, files []listed, visit func(dfd int, dev uint64) error) (map[string]uint64, error) {
	dirs := []string{"."}
	seen := map[string]bool{".": true}
	for _, f := range files {
		if ctx.Err() != nil {
			return nil, errSlowFolder
		}
		if d := path.Dir(f.rel); !seen[d] {
			seen[d] = true
			dirs = append(dirs, d)
		}
	}
	devs := make(map[string]uint64, len(dirs))
	for _, d := range dirs {
		if ctx.Err() != nil {
			return nil, errSlowFolder
		}
		dfd, ok, err := openRelDir(dirfd, d)
		if errors.Is(err, errNotPlain) {
			return nil, errNotPlain // listed a moment ago: replaced in between
		}
		if err != nil || !ok {
			// Listed a moment ago and gone now: the app (running at rule
			// 4.1) moved it. A retry reads it as it is then.
			return nil, fixedErr("its settings folder changed while it was read; try again")
		}
		dev, err := fsOf(dfd)
		if err == nil && visit != nil {
			err = visit(dfd, dev)
		}
		syscall.Close(dfd)
		if err != nil {
			return nil, err
		}
		devs[d] = dev
	}
	return devs, nil
}

// filesOnDisks adds each listed file's size to the filesystem of the folder
// it's in (devs, from folderDevs: where a restore writes it back, a mount
// inside the settings folder being its own filesystem), the settings
// folder's own filesystem first.
func filesOnDisks(folder string, files []listed, devs map[string]uint64, k *disks) {
	k.add(devs["."], folder, 0)
	for _, f := range files {
		d := path.Dir(f.rel)
		k.add(devs[d], filepath.Join(folder, filepath.FromSlash(d)), f.size)
	}
}

// room is rule 4.1's (and 4.6's) check: the copies' total on the journal's
// filesystem, and each listed file again on the filesystem of the folder
// it's in (all a restore could write beside the files it sets aside, a
// mount inside the settings folder included), added up where they share
// one, each with copyMargin left over.
func (e *Engine) room(copies int64, folders disks) error {
	if err := os.MkdirAll(e.journalDir(), 0o700); err != nil {
		return err
	}
	jdev, err := devOf(e.journalDir())
	if err != nil {
		return err
	}
	var k disks
	k.merge(folders)
	k.add(jdev, e.journalDir(), copies)
	return e.fits(k, copyMargin)
}

// ---- the copies ----

// copyOut streams one listed file into the op's journal folder and syncs it,
// opened through dirfd without links and read only when fstat says it's a
// regular file.
func (e *Engine) copyOut(op *Op, svc string, dirfd int, rel string) (CopiedFile, error) {
	dir, name := path.Split(rel)
	dfd, ok, err := openRelDir(dirfd, strings.TrimSuffix(dir, "/"))
	if err != nil {
		return CopiedFile{}, err
	}
	if !ok {
		return CopiedFile{}, fmt.Errorf("%s went away while it was copied", rel)
	}
	defer syscall.Close(dfd)
	fd, err := syscall.Openat(dfd, name, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return CopiedFile{}, errNotPlain
		}
		return CopiedFile{}, err
	}
	src := os.NewFile(uintptr(fd), rel)
	defer src.Close()
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return CopiedFile{}, err
	}
	if !isReg(st) {
		return CopiedFile{}, errNotPlain
	}
	dst := e.copyPath(op, svc, rel)
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return CopiedFile{}, err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return CopiedFile{}, err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), src)
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return CopiedFile{}, err
	}
	return CopiedFile{Service: svc, Rel: rel, UID: int(st.Uid), GID: int(st.Gid), Mode: uint32(st.Mode) & 0o7777,
		Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

// copyPath is where a copy is kept: <op>/copies/<service>/<rel>.
func (e *Engine) copyPath(op *Op, svc, rel string) string {
	return filepath.Join(e.opDir(op.ID), "copies", svc, filepath.FromSlash(rel))
}

// syncDirs syncs the folders holding an op's copies, so a copy recorded as
// complete survives a crash.
func syncDirs(root string) error {
	return filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		return f.Sync()
	})
}

// ---- the restore (rules 5.1 and 6) ----

// errNoRestoreRoom refuses a restore before any folder is written (rule 5.1).
const errNoRestoreRoom = fixedErr("there isn't room in its settings folders to restore its copies")

// restoreDirs is rule 5.1's restore of svcs' settings folders. Each folder
// is read and compared with its copies first (restorePlan); then room is
// checked on every filesystem the copies that differ are written to (each
// on the filesystem of the folder it's in, a mount inside the settings
// folder included), added up across the folders where they share one (a
// pair's two folders on one disk count its free space once), with
// restoreFloor left over, before any folder is written; then each folder is
// restored in turn (applyRestore). It returns which service a failure was
// in.
func (e *Engine) restoreDirs(op *Op, svcs []string) (string, error) {
	var plans []*restorePlan
	defer func() {
		for _, p := range plans {
			syscall.Close(p.fd)
		}
	}()
	var k disks
	for _, svc := range svcs {
		p, err := e.planRestore(op, svc, &k)
		if err != nil {
			return svc, err
		}
		plans = append(plans, p)
	}
	if err := e.fits(k, restoreFloor); err != nil {
		if errors.Is(err, errNoRoom) {
			err = errNoRestoreRoom
		}
		return strings.Join(svcs, " and "), err
	}
	for _, p := range plans {
		if err := e.applyRestore(op, p); err != nil {
			return p.svc, err
		}
	}
	return "", nil
}

// restorePlan is what a restore of one settings folder sets aside and
// writes back, read before anything is written.
type restorePlan struct {
	svc   string
	fd    int // the settings folder, opened without links
	aside []string
	write []CopiedFile
}

// planRestore reads svc's settings folder against the op's copies: an
// identical file is left alone; each that differs is to be written back;
// every file there now that the row names but the copy lacks (a whole row:
// every file), with its side files, is to be set aside. What it writes is
// added to k, by the filesystem of the folder each file goes in (the nearest
// that's there: a folder the new version removed is made again in its
// parent).
func (e *Engine) planRestore(op *Op, svc string, k *disks) (*restorePlan, error) {
	run := op.Update
	folder := run.Folders[svc]
	fd, err := openDirNoLinks(folder)
	if err != nil {
		return nil, err
	}
	p := &restorePlan{svc: svc, fd: fd}
	fail := func(err error) (*restorePlan, error) {
		syscall.Close(fd)
		return nil, err
	}
	copied := map[string]CopiedFile{}
	for _, c := range run.Copies {
		if c.Service == svc {
			copied[c.Rel] = c
		}
	}
	// What's there now that the copy lacks: set aside.
	var odd []string
	now, _, err := listCopiesTo(fd, run.Entry.Copies, &odd)
	if err != nil {
		return fail(err)
	}
	for _, f := range now {
		if _, ok := copied[f.rel]; !ok {
			p.aside = append(p.aside, f.rel)
		}
	}
	p.aside = append(p.aside, odd...)
	// What differs: written back.
	for _, c := range copied {
		same, err := sameAs(fd, c)
		if err != nil {
			return fail(err)
		}
		if !same {
			p.write = append(p.write, c)
		}
	}
	dev, err := fsOf(fd)
	if err != nil {
		return fail(err)
	}
	k.add(dev, folder, 0)
	for _, c := range p.write {
		dev, at, err := nearestDev(fd, folder, path.Dir(c.Rel))
		if err != nil {
			return fail(err)
		}
		k.add(dev, at, c.Size)
	}
	return p, nil
}

// nearestDev is the filesystem of the folder rel under dirfd, or of the
// nearest one above it that's there, with that folder's path.
func nearestDev(dirfd int, folder, rel string) (uint64, string, error) {
	for {
		dfd, ok, err := openRelDir(dirfd, rel)
		if err != nil && !errors.Is(err, errNotPlain) {
			return 0, "", err
		}
		if err == nil && ok {
			dev, err := fsOf(dfd)
			syscall.Close(dfd)
			return dev, filepath.Join(folder, filepath.FromSlash(rel)), err
		}
		if rel == "." || rel == "" {
			return 0, "", fixedErr("its settings folder can't be opened")
		}
		rel = path.Dir(rel)
	}
}

// applyRestore carries out a plan. For each copy that differs, the copy is
// streamed into a new file in the same folder, given its recorded owner,
// group and mode and synced; the file there now (the version the new image
// migrated) is renamed aside (<name>.aurora-store-<op>, never replacing
// another: a clash is numbered), then the new file is renamed into place.
// What the plan sets aside goes first; side files go before their main
// file. Nothing is deleted.
func (e *Engine) applyRestore(op *Op, p *restorePlan) error {
	sort.SliceStable(p.aside, func(i, j int) bool { return isSide(p.aside[i]) && !isSide(p.aside[j]) })
	for _, rel := range p.aside {
		if err := e.setAside(op, p.svc, p.fd, rel); err != nil {
			return err
		}
	}
	// Every folder a copied file was in, as recorded (outermost first): one
	// whose files are all as copied gets its owner, group and mode back too.
	recs := map[string]CopiedDir{}
	var order []string
	for _, d := range op.Update.Dirs {
		if d.Service == p.svc {
			recs[d.Rel] = d
			order = append(order, d.Rel)
		}
	}
	for _, rel := range order {
		if err := e.ensureDir(op, p.svc, p.fd, rel, recs); err != nil {
			return err
		}
	}
	sort.Slice(p.write, func(i, j int) bool {
		if isSide(p.write[i].Rel) != isSide(p.write[j].Rel) {
			return isSide(p.write[i].Rel)
		}
		return p.write[i].Rel < p.write[j].Rel
	})
	for _, c := range p.write {
		if err := e.ensureDir(op, p.svc, p.fd, path.Dir(c.Rel), recs); err != nil {
			return err
		}
		if err := e.writeBack(op, p.fd, c); err != nil {
			return err
		}
	}
	return e.save(op) // what this folder set aside, for the op's page
}

func isSide(rel string) bool {
	for _, s := range sideSuffixes {
		if strings.HasSuffix(rel, s) {
			return true
		}
	}
	return false
}

// listCopiesTo is listCopies for a restore: a link or other odd entry where
// the row names a file is put in odd (to be set aside) rather than refused.
// A restore, once begun, finishes: no bound.
func listCopiesTo(dirfd int, row CopyRow, odd *[]string) ([]listed, []string, error) {
	files, skipped, err := listFiles(context.Background(), dirfd, row, 0, false)
	if !errors.Is(err, errNotPlain) {
		return files, skipped, err
	}
	// Slower: name by name, so each odd one is found.
	*odd = nil
	var out []listed
	check := func(dfd int, dir, name string) error {
		st, ok, err := lstatAt(dfd, name)
		if err != nil || !ok {
			return err
		}
		rel := path.Join(dir, name)
		if isReg(st) {
			out = append(out, listed{rel, st.Size})
		} else {
			*odd = append(*odd, rel)
		}
		return nil
	}
	names := func(dir string, match func(string) bool) error {
		dfd, ok, err := openRelDir(dirfd, dir)
		if errors.Is(err, errNotPlain) {
			// Something else where a folder should be: the first such
			// part is set aside (and the folder made again if a copy
			// needs it).
			cur := ""
			for _, part := range strings.Split(dir, "/") {
				parent := cur
				cur = path.Join(cur, part)
				pfd, pok, perr := openRelDir(dirfd, parent)
				if perr != nil || !pok {
					return perr
				}
				st, there, serr := lstatAt(pfd, part)
				syscall.Close(pfd)
				if serr != nil || !there {
					return serr
				}
				if !isDir(st) {
					*odd = append(*odd, cur)
					return nil
				}
			}
			return err
		}
		if err != nil || !ok {
			return err
		}
		defer syscall.Close(dfd)
		ns, err := readNames(dfd)
		if err != nil {
			return err
		}
		for _, n := range ns {
			if !strings.Contains(n, setAsideMark) && match(n) {
				if err := check(dfd, dir, n); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, f := range row.Files {
		dir, name := path.Split(f)
		base := name
		if err := names(strings.TrimSuffix(dir, "/"), func(n string) bool {
			return n == base || n == base+"-wal" || n == base+"-shm" || n == base+"-journal"
		}); err != nil {
			return nil, nil, err
		}
	}
	for _, g := range row.Globs {
		dir, pat := path.Split(g)
		if err := names(strings.TrimSuffix(dir, "/"), func(n string) bool {
			for _, s := range append([]string{""}, sideSuffixes...) {
				if ok, _ := path.Match(pat, strings.TrimSuffix(n, s)); ok && (s == "" || strings.HasSuffix(n, s)) {
					return true
				}
			}
			return false
		}); err != nil {
			return nil, nil, err
		}
	}
	return out, nil, nil
}

// sameAs says whether the file in place is the copy: a regular file of its
// size, owner, group and mode whose streamed hash matches.
func sameAs(dirfd int, c CopiedFile) (bool, error) {
	dir, name := path.Split(c.Rel)
	dfd, ok, err := openRelDir(dirfd, strings.TrimSuffix(dir, "/"))
	if errors.Is(err, errNotPlain) {
		return false, nil // something else where its folder was: it differs
	}
	if err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	defer syscall.Close(dfd)
	st, ok, err := lstatAt(dfd, name)
	if err != nil || !ok || !isReg(st) || st.Size != c.Size {
		return false, err
	}
	fd, err := syscall.Openat(dfd, name, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return false, nil
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	var fst syscall.Stat_t
	if err := syscall.Fstat(fd, &fst); err != nil || !isReg(fst) {
		return false, err
	}
	// The same bytes with another owner, group or mode differ too: the old
	// version may not be able to open a database the new one handed to
	// another user, so it's written back with the recorded ones.
	if int(fst.Uid) != c.UID || int(fst.Gid) != c.GID || uint32(fst.Mode)&0o7777 != c.Mode {
		return false, nil
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, err
	}
	return hex.EncodeToString(h.Sum(nil)) == c.SHA256, nil
}

// setAside renames rel (whatever it is: a rename moves a link itself, never
// what it points at) to <name>.aurora-store-<op> in its own folder (asideName:
// a long name cut to fit), numbered on a clash, and records it.
func (e *Engine) setAside(op *Op, svc string, dirfd int, rel string) error {
	dir, name := path.Split(rel)
	dfd, ok, err := openRelDir(dirfd, strings.TrimSuffix(dir, "/"))
	if err != nil || !ok {
		return err
	}
	defer syscall.Close(dfd)
	if _, ok, err := lstatAt(dfd, name); err != nil || !ok {
		return err
	}
	base := asideName(name, op.ID)
	short := false
	for i := 1; ; i++ {
		to := base
		if i > 1 {
			to = fmt.Sprintf("%s-%d", base, i)
		}
		err := renameAside(dfd, name, dfd, to)
		if errors.Is(err, syscall.EEXIST) && i < 1000 {
			continue
		}
		if errors.Is(err, syscall.ENAMETOOLONG) && !short {
			// A filesystem whose names are shorter than NAME_MAX: the
			// shortest form, and its numbering, from the start.
			base, short, i = asideShort(name, op.ID), true, 0
			continue
		}
		if err != nil {
			return fmt.Errorf("%s couldn't be set aside: %w", rel, err)
		}
		op.Update.SetAside = append(op.Update.SetAside, svc+": "+shown(path.Join(strings.TrimSuffix(dir, "/"), to)))
		e.logf(op.ID, "✓ set aside %s's %s as %s", svc, shown(rel), shown(to))
		// The list is saved once per folder (restoreDir), not per file: the
		// op's record carries every copied file, and a whole folder's
		// put-back rewrote it once per file (PR #47's review). A crash in
		// between loses only the list's line: the file itself, under its
		// set-aside name, is never read again as the app's.
		return syscall.Fsync(dfd)
	}
}

// nameMax is the longest file name Linux's own filesystems take (NAME_MAX).
const nameMax = 255

// renameAside is setAside's rename (a variable for the tests: a filesystem
// whose names are shorter than nameMax, eCryptfs's 143, say).
var renameAside = renameNoReplace

// asideName is the name a put-back sets name aside under in its own folder:
// <name>.aurora-store-<op>. A name too long for that, with room for the
// numbering on a clash (a desktop draft's whole folder holds whatever names
// its app chose), keeps as much of its start as fits, cut on a whole
// character, then ~ and 8 hex of its hash, so two such names never meet
// (PR #47's review: ENAMETOOLONG left a put-back that could never finish).
func asideName(name, opID string) string {
	mark := setAsideMark + opID
	room := nameMax - len("-1000")
	if len(name)+len(mark) <= room {
		return name + mark
	}
	tail := "~" + hash8(name)
	n := room - len(mark) - len(tail)
	if n < 0 {
		n = 0
	}
	for n > 0 && !utf8.RuneStart(name[n]) {
		n--
	}
	return name[:n] + tail + mark
}

// asideShort is the shortest set-aside name, for a filesystem whose names are
// shorter than nameMax: 8 hex of the name's hash, the mark, 8 hex of the
// op's id (the op's record and log name the file it was).
func asideShort(name, opID string) string {
	return hash8(name) + setAsideMark + hash8(opID)
}

func hash8(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:4])
}

// ensureDir makes rel (a folder under dirfd) and each folder above it that
// isn't there, with the owner, group and mode the copy recorded (recs, by
// path; the folder above's when it recorded none), through folder
// descriptors; something else standing where a folder should be is set
// aside first. A recorded folder that's there with another owner, group or
// mode (the new version changed them) is set back to the recorded ones.
func (e *Engine) ensureDir(op *Op, svc string, dirfd int, rel string, recs map[string]CopiedDir) error {
	if rel == "." || rel == "" {
		return nil
	}
	cur := ""
	for _, part := range strings.Split(rel, "/") {
		parent := cur
		cur = path.Join(cur, part)
		pfd, ok, err := openRelDir(dirfd, parent)
		if err != nil || !ok {
			return fmt.Errorf("%s's folder couldn't be opened to make %s", svc, cur)
		}
		st, there, err := lstatAt(pfd, part)
		if err == nil && there && !isDir(st) {
			syscall.Close(pfd)
			if err := e.setAside(op, svc, dirfd, cur); err != nil {
				return err
			}
			if pfd, ok, err = openRelDir(dirfd, parent); err != nil || !ok {
				return fmt.Errorf("%s's folder couldn't be opened to make %s", svc, cur)
			}
			there = false
		}
		if err != nil {
			syscall.Close(pfd)
			return err
		}
		if there {
			if err := e.setDirBack(op, svc, pfd, part, cur, recs); err != nil {
				syscall.Close(pfd)
				return err
			}
		} else {
			var pst syscall.Stat_t
			if err := syscall.Fstat(pfd, &pst); err != nil {
				syscall.Close(pfd)
				return err
			}
			rec, ok := recs[cur]
			if !ok {
				rec = CopiedDir{UID: int(pst.Uid), GID: int(pst.Gid), Mode: uint32(pst.Mode) & 0o7777}
			}
			err := syscall.Mkdirat(pfd, part, 0o700)
			if err == nil {
				var nfd int
				nfd, err = syscall.Openat(pfd, part, dirFlags, 0)
				if err == nil {
					err = syscall.Fchown(nfd, rec.UID, rec.GID)
					if err == nil {
						err = syscall.Fchmod(nfd, rec.Mode)
					}
					syscall.Close(nfd)
				}
			}
			if err == nil {
				err = syscall.Fsync(pfd)
			}
			if err != nil {
				syscall.Close(pfd)
				return fmt.Errorf("%s's folder %s couldn't be made again: %w", svc, cur, err)
			}
			e.logf(op.ID, "✓ made %s's folder %s again", svc, cur)
		}
		syscall.Close(pfd)
	}
	return nil
}

// setDirBack sets the folder name under pfd (rel under the settings folder)
// back to the owner, group and mode the copy recorded for it (recs), when
// they differ; a folder with no record is left as it is. It's opened
// without following a link, and changed through its descriptor.
func (e *Engine) setDirBack(op *Op, svc string, pfd int, name, rel string, recs map[string]CopiedDir) error {
	rec, ok := recs[rel]
	if !ok {
		return nil
	}
	fd, err := syscall.Openat(pfd, name, dirFlags, 0)
	if err != nil {
		return fmt.Errorf("%s's folder %s couldn't be opened: %w", svc, rel, err)
	}
	defer syscall.Close(fd)
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return err
	}
	if int(st.Uid) == rec.UID && int(st.Gid) == rec.GID && uint32(st.Mode)&0o7777 == rec.Mode {
		return nil
	}
	err = syscall.Fchown(fd, rec.UID, rec.GID)
	if err == nil {
		err = syscall.Fchmod(fd, rec.Mode)
	}
	if err == nil {
		err = syscall.Fsync(fd)
	}
	if err != nil {
		return fmt.Errorf("%s's folder %s couldn't be set back to its owner, group and mode: %w", svc, rel, err)
	}
	// What the new version had left goes in the op's log: once set back,
	// it's nowhere else (owners and modes, never a secret).
	e.logf(op.ID, "✓ set %s's folder %s back to %d:%d %04o (the new version had left it %d:%d %04o)",
		svc, rel, rec.UID, rec.GID, rec.Mode, st.Uid, st.Gid, uint32(st.Mode)&0o7777)
	return nil
}

// writeBack streams the copy into a new file beside its place, with the
// owner, group and mode it was copied with, syncs it, sets aside the file in
// place, and renames the new one into place.
func (e *Engine) writeBack(op *Op, dirfd int, c CopiedFile) error {
	dir, name := path.Split(c.Rel)
	dfd, ok, err := openRelDir(dirfd, strings.TrimSuffix(dir, "/"))
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%s's folder isn't there now, so it couldn't be restored", c.Rel)
	}
	defer syscall.Close(dfd)
	src, err := os.Open(e.copyPath(op, c.Service, c.Rel))
	if err != nil {
		return err
	}
	defer src.Close()
	var r [8]byte
	if _, err := rand.Read(r[:]); err != nil {
		return err
	}
	tmp := setAsideMark + "restore-" + hex.EncodeToString(r[:])
	fd, err := syscall.Openat(dfd, tmp, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	out := os.NewFile(uintptr(fd), tmp)
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(out, h), src)
	if err == nil && hex.EncodeToString(h.Sum(nil)) != c.SHA256 {
		err = fmt.Errorf("the copy of %s doesn't read back as it was written", c.Rel)
	}
	if err == nil {
		err = out.Chown(c.UID, c.GID)
	}
	if err == nil {
		err = out.Chmod(os.FileMode(c.Mode&0o777) | modeBits(c.Mode))
	}
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		unlinkat(dfd, tmp, 0)
		return err
	}
	if err := e.setAside(op, c.Service, dirfd, c.Rel); err != nil {
		unlinkat(dfd, tmp, 0)
		return err
	}
	if err := syscall.Renameat(dfd, tmp, dfd, name); err != nil {
		unlinkat(dfd, tmp, 0)
		return err
	}
	e.logf(op.ID, "✓ restored %s's %s", c.Service, c.Rel)
	return syscall.Fsync(dfd)
}

// modeBits are a mode's setuid, setgid and sticky bits as Go's FileMode.
func modeBits(m uint32) os.FileMode {
	var fm os.FileMode
	if m&syscall.S_ISUID != 0 {
		fm |= os.ModeSetuid
	}
	if m&syscall.S_ISGID != 0 {
		fm |= os.ModeSetgid
	}
	if m&syscall.S_ISVTX != 0 {
		fm |= os.ModeSticky
	}
	return fm
}
