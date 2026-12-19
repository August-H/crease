//go:build windows

package workspace

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"

	"crease/internal/objectstore"
	"golang.org/x/sys/windows"
)

func moveNoReplace(src, dst string) error {
	from, err := windows.UTF16PtrFromString(src)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(from, to, 0)
}

// Publish never trusts staging files during recovery. Once the journal exists,
// the ordinary recovery path can recreate every file from canonical objects.
func (c *CloneCheckout) Publish() error {
	if e := c.Wait(); e != nil {
		return e
	}
	if e := c.w.Store.Flush(); e != nil {
		return e
	}
	if e := checkSnapshotCollisions(c.journal.To); e != nil {
		return e
	}
	absent := map[string]bool{}
	for _, d := range c.dirs {
		if parent := path.Dir(d); parent != "." && absent[parent] {
			absent[d] = true
			continue
		}
		st, e := c.root.Lstat(d)
		if os.IsNotExist(e) {
			absent[d] = true
			continue
		}
		if e != nil {
			return e
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlinks are unsupported: %s", d)
		}
		if !st.IsDir() {
			return fmt.Errorf("untracked path would be overwritten: %s", d)
		}
	}
	for _, p := range c.paths {
		if d := path.Dir(p); d != "." && absent[d] {
			continue
		}
		st, e := c.root.Lstat(p)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return e
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlinks are unsupported: %s", p)
		}
		return fmt.Errorf("untracked path would be overwritten: %s", p)
	}
	b, e := json.Marshal(c.journal)
	if e != nil {
		return e
	}
	if e = objectstore.Atomic(filepath.Join(c.w.Root, ".crease", "journal.json"), b, 0600); e != nil {
		return e
	}
	if c.beforePublish != nil {
		if e = c.beforePublish(); e != nil {
			return e
		}
	}
	scan, e := c.w.newScan()
	if e != nil {
		return e
	}
	defer scan.close()

	movedDir := map[string]bool{}
	if c.afterPublish == nil {
		for _, d := range c.dirs {
			parent := path.Dir(d)
			parentDir := ""
			if parent != "." {
				parentDir = parent
			}
			if parentDir != "" && movedDir[parentDir] {
				movedDir[d] = true
				continue
			}
			if absent[d] {
				if _, e = scan.directory(parentDir); e != nil {
					return e
				}
				src := filepath.Join(c.w.Root, filepath.FromSlash(path.Join(c.stage, d)))
				dst := filepath.Join(c.w.Root, filepath.FromSlash(d))
				if e = moveNoReplace(src, dst); e != nil {
					return e
				}
				movedDir[d] = true
				continue
			}
			if _, e = scan.directory(d); e != nil {
				return e
			}
		}
	} else {
		for _, d := range c.dirs {
			if e = c.root.MkdirAll(d, 0700); e != nil {
				return e
			}
		}
	}

	for _, p := range c.paths {
		d := path.Dir(p)
		dir := ""
		if d != "." {
			dir = d
		}
		if dir != "" && movedDir[dir] {
			continue
		}
		if _, e = scan.directory(dir); e != nil {
			return e
		}
		src := filepath.Join(c.w.Root, filepath.FromSlash(path.Join(c.stage, p)))
		dst := filepath.Join(c.w.Root, filepath.FromSlash(p))
		if e = moveNoReplace(src, dst); e != nil {
			return e
		}
		if c.afterPublish != nil {
			if e = c.afterPublish(p); e != nil {
				return e
			}
		}
	}
	if e = scan.check(); e != nil {
		return e
	}
	return c.w.finishCheckout(c.journal)
}
