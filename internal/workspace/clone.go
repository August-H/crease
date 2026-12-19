package workspace

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"time"

	"crease/internal/model"
	"crease/internal/objectstore"
	"golang.org/x/sys/unix"
)

const cloneMemoryLimit = 64 << 20

type cloneBlob struct {
	id   string
	data []byte
}

// CloneCheckout is only for a new, empty workspace. Verified blobs are written
// to private staging files while the network stream continues. No user path or
// branch moves until canonical objects are durable and the journal is synced.
type CloneCheckout struct {
	w        *Workspace
	root     *os.Root
	stage    string
	journal  Journal
	paths    []string
	dirs     []string
	byID     map[string][]string
	files    map[string]string
	received map[string]bool
	jobs     chan cloneBlob
	wg       sync.WaitGroup
	once     sync.Once
	syncOnce sync.Once
	mu       sync.Mutex
	cond     *sync.Cond
	bytes    int
	peak     int
	err      error
	Workers  int
	SyncMS   float64
	// Test seams for publication interruption, races, and rename fallback.
	afterPublish  func(string) error
	beforePublish func() error
	renameFn      func(int, string, int, string) error
}

func (w *Workspace) PrepareClone(branch, head string, sparse []string) (*CloneCheckout, error) {
	if e := w.Ready(); e != nil {
		return nil, e
	}
	old, e := w.Head()
	if e != nil {
		return nil, e
	}
	var tracked int
	if e = w.DB.QueryRow(`SELECT count(*) FROM tracked`).Scan(&tracked); e != nil {
		return nil, e
	}
	if old != "" || tracked != 0 || !model.ValidRef(branch) || (head != "" && !model.ValidID(head)) {
		return nil, errors.New("streaming checkout requires an empty workspace and valid reference")
	}
	for _, p := range sparse {
		if !model.ValidPath(p) {
			return nil, errors.New("invalid selected path")
		}
	}
	full, e := w.Store.Snapshot(head)
	if e != nil {
		return nil, e
	}
	root, e := os.OpenRoot(w.Root)
	if e != nil {
		return nil, e
	}
	stage, e := os.MkdirTemp(filepath.Join(w.Root, ".crease"), "clone-stage-")
	if e != nil {
		root.Close()
		return nil, e
	}
	c := &CloneCheckout{w: w, root: root, stage: path.Join(".crease", filepath.Base(stage)),
		journal: Journal{From: objectstore.Snapshot{}, To: visible(full, sparse), Full: full,
			Branch: branch, Head: head, Move: true, Sparse: sparse},
		byID: map[string][]string{}, files: map[string]string{}, received: map[string]bool{}}
	for p, f := range c.journal.To {
		if !model.ValidPath(p) || !model.ValidID(f.ID) || (f.Mode != "file" && f.Mode != "exec") {
			c.Close()
			return nil, errors.New("invalid checkout entry")
		}
		c.paths = append(c.paths, p)
		c.byID[f.ID] = append(c.byID[f.ID], p)
	}
	sort.Strings(c.paths)
	dirSet := map[string]bool{}
	for _, p := range c.paths {
		c.files[p] = path.Join(c.stage, p)
		for d := path.Dir(p); d != "."; d = path.Dir(d) {
			dirSet[d] = true
		}
	}
	c.dirs = make([]string, 0, len(dirSet))
	for d := range dirSet {
		c.dirs = append(c.dirs, d)
	}
	sort.Strings(c.dirs)
	for _, d := range c.dirs {
		if e = c.root.MkdirAll(path.Join(c.stage, d), 0700); e != nil {
			c.Close()
			return nil, e
		}
	}
	c.Workers = min(8, max(1, runtime.GOMAXPROCS(0)), max(1, len(c.paths)))
	c.jobs = make(chan cloneBlob, c.Workers)
	c.cond = sync.NewCond(&c.mu)
	for i := 0; i < c.Workers; i++ {
		c.wg.Add(1)
		go c.worker()
	}
	return c, nil
}

// Wants reports whether a blob belongs to the selected current snapshot.
func (c *CloneCheckout) Wants(id string) bool { return len(c.byID[id]) != 0 }

// WantedIDs returns the unique blob IDs required by the selected snapshot.
func (c *CloneCheckout) WantedIDs() []string {
	ids := make([]string, 0, len(c.byID))
	for id := range c.byID {
		ids = append(ids, id)
	}
	return ids
}

// AddVerified accepts an immutable payload checked by Store.ImportObject or Get.
// The caller must not modify data until Wait completes. Queued and active blob
// payloads share a 64 MiB budget, independent of repository size.
func (c *CloneCheckout) AddVerified(id string, data []byte) error {
	if !c.Wants(id) || c.received[id] {
		return errors.New("unexpected or duplicate checkout blob")
	}
	if len(data) > model.MaxObject {
		return errors.New("checkout blob exceeds limit")
	}
	c.mu.Lock()
	for c.err == nil && c.bytes+len(data) > cloneMemoryLimit {
		c.cond.Wait()
	}
	if c.err != nil {
		e := c.err
		c.mu.Unlock()
		return e
	}
	c.bytes += len(data)
	c.peak = max(c.peak, c.bytes)
	c.mu.Unlock()
	c.received[id] = true
	c.jobs <- cloneBlob{id, data}
	return nil
}

func (c *CloneCheckout) worker() {
	defer c.wg.Done()
	for job := range c.jobs {
		c.mu.Lock()
		failed := c.err != nil
		c.mu.Unlock()
		var err error
		if !failed {
			for _, p := range c.byID[job.id] {
				mode := os.FileMode(0644)
				if c.journal.To[p].Mode == "exec" {
					mode = 0755
				}
				f, e := c.root.OpenFile(c.files[p], os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
				if e != nil {
					err = e
					break
				}
				// Chmod ignores the caller's umask, just like ordinary checkout.
				e = f.Chmod(mode)
				if e == nil {
					_, e = f.Write(job.data)
				}
				err = errors.Join(e, f.Close())
				if err != nil {
					break
				}
			}
		}
		c.mu.Lock()
		if err != nil && c.err == nil {
			c.err = err
		}
		c.bytes -= len(job.data)
		c.cond.Broadcast()
		c.mu.Unlock()
	}
}

func (c *CloneCheckout) Wait() error {
	if c.jobs == nil {
		return nil
	}
	c.once.Do(func() { close(c.jobs) })
	c.wg.Wait()
	c.mu.Lock()
	if c.err != nil {
		err := c.err
		c.mu.Unlock()
		return err
	}
	if len(c.received) != len(c.byID) {
		c.mu.Unlock()
		return errors.New("clone omitted current file contents")
	}
	c.mu.Unlock()
	// Prepare the whole batch before flushing it. Interleaving each tiny write
	// with a filesystem barrier prevents the OS from coalescing dirty writes.
	c.syncOnce.Do(func() {
		started := time.Now()
		jobs := make(chan string)
		var workers sync.WaitGroup
		for i := 0; i < c.Workers; i++ {
			workers.Add(1)
			go func() {
				defer workers.Done()
				for p := range jobs {
					f, e := c.root.Open(c.files[p])
					if e == nil {
						e = errors.Join(f.Sync(), f.Close())
					}
					if e != nil {
						c.mu.Lock()
						if c.err == nil {
							c.err = e
						}
						c.mu.Unlock()
					}
				}
			}()
		}
		for _, p := range c.paths {
			jobs <- p
		}
		close(jobs)
		workers.Wait()
		c.SyncMS = float64(time.Since(started)) / float64(time.Millisecond)
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *CloneCheckout) PeakBytes() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.peak
}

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

// Close drains workers before removing private staging data. Published files
// and any recovery journal are left in place on errors.
func (c *CloneCheckout) Close() {
	_ = c.Wait()
	if c.root != nil {
		_ = c.root.RemoveAll(c.stage)
		_ = c.root.Close()
		c.root = nil
	}
}
