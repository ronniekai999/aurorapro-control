package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// checkBackup compares both directions. A file missing from the journal
// would otherwise be treated as new and set aside without a replacement.
// Check only the private tree; the candidate can change the live folders.
func (e *Engine) checkBackup(op *Op) error {
	u := op.Update
	files := make(map[string]CopiedFile, len(u.Copies))
	for _, c := range u.Copies {
		key := c.Service + "/" + c.Rel
		if u.Folders[c.Service] == "" || !fs.ValidPath(c.Rel) || c.Rel == "." {
			return errors.New("invalid file in the backup record")
		}
		if _, exists := files[key]; exists {
			return fmt.Errorf("duplicate backup file %q", key)
		}
		files[key] = c
	}
	// Older backups may omit directory metadata. Any recorded directories
	// must still be real directories inside the backup.
	dirs := make(map[string]bool, len(u.Dirs))
	for _, d := range u.Dirs {
		key := d.Service + "/" + d.Rel
		if u.Folders[d.Service] == "" || !fs.ValidPath(d.Rel) || d.Rel == "." || dirs[key] {
			return errors.New("invalid folder in the backup record")
		}
		dirs[key] = true
	}
	root := filepath.Join(e.opDir(op.ID), "copies")
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			// No folder is made when none of the row's files existed.
			if p == root && errors.Is(err, fs.ErrNotExist) && len(files) == 0 && len(dirs) == 0 {
				return nil
			}
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		if d.IsDir() {
			delete(dirs, key)
			return nil
		}
		c, ok := files[key]
		if !ok || !d.Type().IsRegular() {
			return fmt.Errorf("unexpected entry %q in the backup", key)
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		h := sha256.New()
		n, err := io.Copy(h, f)
		if err != nil {
			return err
		}
		if n != c.Size || hex.EncodeToString(h.Sum(nil)) != c.SHA256 {
			return fmt.Errorf("backup file %q doesn't match its record", key)
		}
		delete(files, key)
		return nil
	})
	if err != nil {
		return err
	}
	if len(files) != 0 || len(dirs) != 0 {
		return errors.New("the backup is missing recorded files or folders")
	}
	return nil
}
