//go:build !windows

package workspace

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"

	"crease/internal/objectstore"
	"golang.org/x/sys/unix"
)

func isRenameUnsupported(err error) bool {
	return errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL)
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
	// Check destination collisions and symlinks top-down before writing the
	// recovery journal. If a parent directory does not exist in the workspace,
	// none of its descendants exist or are symlinks.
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
	// Sync staged directories bottom-up so every moved subtree is durable
	// before becoming visible in the workspace root.
	for i := len(c.dirs) - 1; i >= 0; i-- {
		f, e := c.root.Open(path.Join(c.stage, c.dirs[i]))
		if e != nil {
			return e
		}
		if e = errors.Join(f.Sync(), f.Close()); e != nil {
			return e
		}
	}
	if c.beforePublish != nil {
		if e = c.beforePublish(); e != nil {
			return e
		}
	}
	// Reuse anchored, no-follow directory descriptors instead of resolving all
	// parent components for each move/link and directory flush. Revalidate
	// identities before metadata publication, as in the workspace scanner.
	scan, e := c.w.newScan()
	if e != nil {
		return e
	}
	defer scan.close()

	rename := c.renameFn
	if rename == nil {
		rename = renameNoReplace
	}

	movedDir := map[string]bool{}
	dirtyDirs := map[string]bool{"": true}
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
				srcParentPath := c.stage
				if parentDir != "" {
					srcParentPath = path.Join(c.stage, parentDir)
				}
				srcParent, e := c.root.Open(srcParentPath)
				if e != nil {
					return e
				}
				dstParent, e := scan.directory(parentDir)
				if e == nil {
					e = rename(int(srcParent.Fd()), path.Base(d), dstParent, path.Base(d))
				}
				closeErr := srcParent.Close()
				if e == nil {
					e = closeErr
				}
				if e == nil {
					movedDir[d] = true
					dirtyDirs[parentDir] = true
					continue
				}
				if !isRenameUnsupported(e) {
					return e
				}
				if e = c.root.MkdirAll(d, 0700); e != nil {
					return e
				}
				dirtyDirs[parentDir] = true
				dirtyDirs[d] = true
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
			dirtyDirs[d] = true
		}
	}

	var srcDirFile *os.File
	srcDirKey := ""
	closeSrcDir := func() {
		if srcDirFile != nil {
			_ = srcDirFile.Close()
			srcDirFile = nil
			srcDirKey = ""
		}
	}
	defer closeSrcDir()

	for _, p := range c.paths {
		d := path.Dir(p)
		dir := ""
		if d != "." {
			dir = d
		}
		if dir != "" && movedDir[dir] {
			continue
		}
		parent, name, e := scan.parent(p)
		if e != nil {
			return e
		}
		if srcDirFile == nil || srcDirKey != dir {
			closeSrcDir()
			srcPath := c.stage
			if dir != "" {
				srcPath = path.Join(c.stage, dir)
			}
			srcDirFile, e = c.root.Open(srcPath)
			if e != nil {
				return e
			}
			srcDirKey = dir
		}
		// Atomic no-replace rename avoids hard-link creation and staging
		// unlink churn while still refusing to overwrite any existing path.
		// Fall back to Linkat if the filesystem does not support no-replace.
		e = rename(int(srcDirFile.Fd()), name, parent, name)
		if isRenameUnsupported(e) {
			e = unix.Linkat(int(srcDirFile.Fd()), name, parent, name, 0)
		}
		if e != nil {
			return e
		}
		dirtyDirs[dir] = true
		if c.afterPublish != nil {
			if e = c.afterPublish(p); e != nil {
				return e
			}
		}
	}
	closeSrcDir()
	if e = scan.check(); e != nil {
		return e
	}
	// Child directories and their contents become durable before their parents.
	ordered := make([]string, 0, len(dirtyDirs))
	for d := range dirtyDirs {
		ordered = append(ordered, d)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(ordered)))
	for _, d := range ordered {
		fd, e := scan.directory(d)
		if e != nil {
			return e
		}
		if e = unix.Fsync(fd); e != nil {
			return e
		}
	}
	if e = scan.check(); e != nil {
		return e
	}
	return c.w.finishCheckout(c.journal)
}
