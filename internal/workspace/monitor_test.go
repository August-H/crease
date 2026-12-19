package workspace

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"crease/internal/monitor"
)

func startMonitor(t *testing.T, root string) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- monitor.Run(ctx, root) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		select {
		case e := <-done:
			cancel()
			t.Fatalf("monitor startup: %v", e)
		default:
		}
		if _, e := monitor.Query(root, "status", "", 0); e == nil {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("monitor startup timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		if e := <-done; e != nil {
			t.Error(e)
		}
	}
	t.Cleanup(stop)
	return stop
}
func TestMonitorTracksEditsRenamesUntrackedFilesAndRestarts(t *testing.T) {
	root := filepath.Join(t.TempDir(), "work")
	w, e := Init(root)
	check(t, e)
	write(t, w, "src/a", "one\n")
	write(t, w, "deleted/b", "old\n")
	check(t, w.Add([]string{"."}, root))
	commit(t, w, "initial")
	w.Close()
	status := func() map[string]string {
		w, e := Find(root)
		check(t, e)
		defer w.Close()
		changes, e := w.Status()
		check(t, e)
		out := map[string]string{}
		for _, c := range changes {
			out[c.Path] = c.Code
		}
		return out
	}
	stop := startMonitor(t, root)
	if got := status(); len(got) != 0 {
		t.Fatalf("initial status: %v", got)
	}
	// Query immediately after each write. The helper must drain pending events
	// even if its periodic polling tick has not run yet.
	check(t, os.WriteFile(filepath.Join(root, "src/a"), []byte("two\n"), 0644))
	if got := status(); got["src/a"] != "M" {
		t.Fatalf("in-place edit lost: %v", got)
	}
	check(t, os.WriteFile(filepath.Join(root, "replacement"), []byte("new\n"), 0644))
	check(t, os.Rename(filepath.Join(root, "replacement"), filepath.Join(root, "src/a")))
	check(t, os.RemoveAll(filepath.Join(root, "deleted")))
	check(t, os.MkdirAll(filepath.Join(root, "new/nested"), 0755))
	check(t, os.WriteFile(filepath.Join(root, "new/nested/file"), []byte("new"), 0644))
	if got := status(); got["src/a"] != "M" || got["deleted/b"] != "D" || got["new/nested/file"] != "?" {
		t.Fatalf("rename, deletion, or untracked creation lost: %v", got)
	}
	check(t, os.WriteFile(filepath.Join(root, ".creaseignore"), []byte("new/\n"), 0644))
	if got := status(); got["new/nested/file"] != "" {
		t.Fatalf("ignore change did not invalidate discovery: %v", got)
	}
	check(t, os.Chmod(filepath.Join(root, "src/a"), 0755))
	_ = status()
	w, e = Find(root)
	check(t, e)
	head, e := w.Commit("monitored edits", "test", nil)
	check(t, e)
	snapshot, e := w.Store.Snapshot(head)
	check(t, e)
	if runtime.GOOS != "windows" && snapshot["src/a"].Mode != "exec" {
		t.Fatal("monitor hid executable mode change")
	}
	if _, ok := snapshot["deleted/b"]; ok {
		t.Fatal("deleted parent directory remained committed")
	}
	w.Close()
	stop()
	check(t, os.WriteFile(filepath.Join(root, "src/a"), []byte("off\n"), 0755))
	if got := status(); got["src/a"] != "M" {
		t.Fatalf("unavailable monitor hid changes: %v", got)
	}
	stop = startMonitor(t, root)
	if got := status(); got["src/a"] != "M" {
		t.Fatalf("restart reused stale cursor: %v", got)
	}
	check(t, os.WriteFile(filepath.Join(root, ".crease/workspace-index"), []byte("truncated"), 0600))
	if got := status(); got["src/a"] != "M" {
		t.Fatalf("corrupt disposable index hid changes: %v", got)
	}
	stop()
}
func TestInspectionDoesNotPersistEdits(t *testing.T) {
	root := filepath.Join(t.TempDir(), "work")
	w, e := Init(root)
	check(t, e)
	write(t, w, "file", "initial")
	check(t, w.Add([]string{"."}, root))
	commit(t, w, "initial")
	w.Close()
	before, e := filepath.Glob(filepath.Join(root, ".crease/objects/packs/*.idx"))
	check(t, e)
	w, e = Find(root)
	check(t, e)
	write(t, w, "file", "uncommitted")
	_, e = w.Status()
	check(t, e)
	snapshot, e := w.InspectSnapshot()
	check(t, e)
	id := snapshot["file"].ID
	w.Close()
	after, e := filepath.Glob(filepath.Join(root, ".crease/objects/packs/*.idx"))
	check(t, e)
	if len(before) != len(after) {
		t.Fatal("inspection persisted a new pack")
	}
	w, e = Find(root)
	check(t, e)
	defer w.Close()
	if w.Store.Exists(id) {
		t.Fatal("inspection wrote the edited blob")
	}
	head := commit(t, w, "persist inspected edit")
	snapshot, e = w.Store.Snapshot(head)
	check(t, e)
	object, e := w.Store.Verify(snapshot["file"].ID)
	check(t, e)
	if string(object.Data) != "uncommitted" {
		t.Fatal("commit did not persist inspected bytes")
	}
}
func TestAnchoredScanRejectsSymlinkParents(t *testing.T) {
	w := initWorkspace(t)
	write(t, w, "dir/file", "inside")
	check(t, w.Add([]string{"."}, w.Root))
	commit(t, w, "initial")
	s, e := w.newScan()
	check(t, e)
	defer s.close()
	_, e = s.read("dir/file", false)
	check(t, e)
	outside := t.TempDir()
	check(t, os.WriteFile(filepath.Join(outside, "other"), []byte("outside"), 0644))
	check(t, os.Rename(filepath.Join(w.Root, "dir"), filepath.Join(w.Root, "old")))
	check(t, os.Symlink(outside, filepath.Join(w.Root, "dir")))
	if _, e = s.read("dir/other", false); e == nil {
		t.Fatal("cached parent traversal followed a replacement symlink")
	}
	if _, e = w.InspectSnapshot(); e == nil {
		t.Fatal("new scan accepted symlink parent")
	}
}

func TestUpdateDiscoveryMatchesFullDiscovery(t *testing.T) {
	w := initWorkspace(t)
	rng := rand.New(rand.NewPCG(0x5eed08, 0xca5e200))

	// Pool of directory and file names intentionally exercises lexical edge
	// cases around '-' (45), '.' (46), '/' (47), '0' (48), and ignore rules.
	dirs := []string{
		"",
		"a",
		"a-b",
		"a.d",
		"a0",
		"a/sub",
		"a/sub-2",
		"a/sub/deep",
		"dir",
		"dir/nested",
		"dir/nested-2",
		"build",
		"build/out",
		"cache.tmp",
		"cache.tmp/deep",
		"skip.ign",
		"skip.ign/sub",
	}
	names := []string{
		"f1", "f2", "f3", "a", "a-b", "a.txt", "a0", "item.tmp", "keep.go", "notes.log",
	}
	ignoreConfigs := []string{
		"",
		"build/\n*.tmp\n",
		"*.ign/\n*.log\n# comment\n\na/sub-2/\n",
		"build/\n*.ign/\n*.tmp\ndir/nested/f1\n",
		"*.tmp\n",
	}

	makePath := func() string {
		d := dirs[rng.IntN(len(dirs))]
		n := names[rng.IntN(len(names))]
		if d == "" {
			return n
		}
		return d + "/" + n
	}

	// Ensure path p can be written as a regular file, clearing any conflicting
	// directory at p or file at an ancestor of p, returning all touched paths.
	ensureFile := func(p, content string) []string {
		var dirty []string
		cur := ""
		parts := strings.Split(p, "/")
		for _, part := range parts[:len(parts)-1] {
			if cur == "" {
				cur = part
			} else {
				cur += "/" + part
			}
			full := filepath.Join(w.Root, filepath.FromSlash(cur))
			if st, err := os.Lstat(full); err == nil && !st.IsDir() {
				check(t, os.Remove(full))
				dirty = append(dirty, cur)
			}
		}
		full := filepath.Join(w.Root, filepath.FromSlash(p))
		if st, err := os.Lstat(full); err == nil && st.IsDir() {
			check(t, os.RemoveAll(full))
			dirty = append(dirty, p)
		}
		check(t, os.MkdirAll(filepath.Dir(full), 0755))
		check(t, os.WriteFile(full, []byte(content), 0644))
		dirty = append(dirty, p)
		return dirty
	}

	listDiskFiles := func() []string {
		var out []string
		err := filepath.WalkDir(w.Root, func(file string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, e := filepath.Rel(w.Root, file)
			if e != nil {
				return e
			}
			p := filepath.ToSlash(rel)
			if p == "." {
				return nil
			}
			if p == ".crease" {
				return filepath.SkipDir
			}
			if !d.IsDir() && p != ".creaseignore" {
				out = append(out, p)
			}
			return nil
		})
		check(t, err)
		return out
	}

	listDiskDirs := func() []string {
		var out []string
		err := filepath.WalkDir(w.Root, func(file string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, e := filepath.Rel(w.Root, file)
			if e != nil {
				return e
			}
			p := filepath.ToSlash(rel)
			if p == "." {
				return nil
			}
			if p == ".crease" {
				return filepath.SkipDir
			}
			if d.IsDir() {
				out = append(out, p)
			}
			return nil
		})
		check(t, err)
		return out
	}

	// Seed initial tree and perform initial full discovery.
	for i := range 30 {
		ensureFile(makePath(), fmt.Sprintf("init-%d\n", i))
	}
	epoch := "epoch-0"
	var seq uint64 = 1
	check(t, w.updateDiscovery(&monitor.Response{Epoch: epoch, Seq: seq, Full: true}))

	for batch := range 200 {
		seq++
		resp := monitor.Response{Epoch: epoch, Seq: seq}

		ops := 1 + rng.IntN(8)
		for op := range ops {
			action := rng.IntN(10)
			switch action {
			case 0, 1: // Create or edit file.
				p := makePath()
				for _, d := range ensureFile(p, fmt.Sprintf("b%d-o%d\n", batch, op)) {
					resp.Events = append(resp.Events, monitor.Event{Path: d})
				}
			case 2: // Delete single file.
				files := listDiskFiles()
				if len(files) == 0 {
					continue
				}
				p := files[rng.IntN(len(files))]
				check(t, os.Remove(filepath.Join(w.Root, filepath.FromSlash(p))))
				resp.Events = append(resp.Events, monitor.Event{Path: p})
				if rng.IntN(2) == 0 {
					// Also emit parent or duplicate event.
					if parent := path.Dir(p); parent != "." {
						resp.Events = append(resp.Events, monitor.Event{Path: parent})
					}
				}
			case 3: // Delete whole directory subtree.
				existingDirs := listDiskDirs()
				if len(existingDirs) == 0 {
					continue
				}
				d := existingDirs[rng.IntN(len(existingDirs))]
				check(t, os.RemoveAll(filepath.Join(w.Root, filepath.FromSlash(d))))
				resp.Events = append(resp.Events, monitor.Event{Path: d})
				// Emit nested child event alongside parent event.
				resp.Events = append(resp.Events, monitor.Event{Path: d + "/nested/ghost"})
			case 4: // Rename file to new or existing location.
				files := listDiskFiles()
				if len(files) == 0 {
					continue
				}
				src := files[rng.IntN(len(files))]
				dst := makePath()
				if src == dst {
					continue
				}
				// Ensure destination parent is a dir and destination is not a dir.
				for _, d := range ensureFile(dst, "placeholder\n") {
					resp.Events = append(resp.Events, monitor.Event{Path: d})
				}
				if _, err := os.Lstat(filepath.Join(w.Root, filepath.FromSlash(src))); os.IsNotExist(err) {
					continue
				}
				check(t, os.Rename(
					filepath.Join(w.Root, filepath.FromSlash(src)),
					filepath.Join(w.Root, filepath.FromSlash(dst)),
				))
				resp.Events = append(resp.Events, monitor.Event{Path: src}, monitor.Event{Path: dst})
			case 5: // Rename directory subtree.
				existingDirs := listDiskDirs()
				if len(existingDirs) == 0 {
					continue
				}
				src := existingDirs[rng.IntN(len(existingDirs))]
				dst := fmt.Sprintf("moved-%d-%d", batch, op)
				dstFull := filepath.Join(w.Root, dst)
				check(t, os.RemoveAll(dstFull))
				check(t, os.Rename(filepath.Join(w.Root, filepath.FromSlash(src)), dstFull))
				resp.Events = append(resp.Events, monitor.Event{Path: src}, monitor.Event{Path: dst})
			case 6: // Nested and repeated events (including nonexistent paths).
				p := makePath()
				for _, d := range ensureFile(p, fmt.Sprintf("nested-%d-%d\n", batch, op)) {
					resp.Events = append(resp.Events, monitor.Event{Path: d}, monitor.Event{Path: d})
				}
				if parent := path.Dir(p); parent != "." {
					resp.Events = append(resp.Events, monitor.Event{Path: parent})
				}
				resp.Events = append(resp.Events, monitor.Event{Path: "nonexistent/path/file"})
			case 7: // Ignore file change (create, edit, or remove .creaseignore).
				cfg := ignoreConfigs[rng.IntN(len(ignoreConfigs))]
				ig := filepath.Join(w.Root, ".creaseignore")
				if cfg == "" {
					_ = os.Remove(ig)
				} else {
					check(t, os.WriteFile(ig, []byte(cfg), 0644))
				}
				resp.Events = append(resp.Events, monitor.Event{Path: ".creaseignore"})
			case 8: // File <-> directory replacement.
				p := makePath()
				full := filepath.Join(w.Root, filepath.FromSlash(p))
				if st, err := os.Lstat(full); err == nil && !st.IsDir() {
					check(t, os.Remove(full))
					check(t, os.MkdirAll(full, 0755))
					check(t, os.WriteFile(filepath.Join(full, "inside"), []byte("dir\n"), 0644))
					resp.Events = append(resp.Events, monitor.Event{Path: p})
				} else {
					for _, d := range ensureFile(p, "file\n") {
						resp.Events = append(resp.Events, monitor.Event{Path: d})
					}
				}
			case 9: // Full reset or root event.
				if rng.IntN(2) == 0 {
					epoch = fmt.Sprintf("epoch-%d", batch+1)
					resp.Epoch = epoch
					resp.Full = true
				} else {
					resp.Events = append(resp.Events, monitor.Event{Path: ""})
				}
			}
		}

		// Shuffle events within the batch to exercise arbitrary ordering.
		rng.Shuffle(len(resp.Events), func(i, j int) {
			resp.Events[i], resp.Events[j] = resp.Events[j], resp.Events[i]
		})

		check(t, w.updateDiscovery(&resp))

		if !slices.IsSorted(w.discovered) {
			t.Fatalf("batch %d: w.discovered is not sorted: %v", batch, w.discovered)
		}
		for i := 1; i < len(w.discovered); i++ {
			if w.discovered[i] == w.discovered[i-1] {
				t.Fatalf("batch %d: duplicate entry %q in w.discovered", batch, w.discovered[i])
			}
		}

		want, err := w.discover(w.Root)
		check(t, err)
		sort.Strings(want)
		if !slices.Equal(w.discovered, want) {
			t.Fatalf("batch %d mismatch:\nevents=%+v (full=%v)\ngot:  %v\nwant: %v", batch, resp.Events, resp.Full, w.discovered, want)
		}
	}
}

func TestUpdateDiscoveryEdgeCases(t *testing.T) {
	t.Run("sibling prefix boundaries and coalescing", func(t *testing.T) {
		w := initWorkspace(t)
		for _, p := range []string{"a/1", "a/2", "a-b/x", "a-file", "a.txt", "a0", "b"} {
			write(t, w, p, p)
		}
		check(t, w.updateDiscovery(&monitor.Response{Epoch: "e1", Seq: 1, Full: true}))

		// Delete directory "a" while sending sibling and nested events together.
		check(t, os.RemoveAll(filepath.Join(w.Root, "a")))
		write(t, w, "a-b/y", "new")
		resp := monitor.Response{
			Epoch: "e1",
			Seq:   2,
			Events: []monitor.Event{
				{Path: "a/2"},
				{Path: "a-b/y"},
				{Path: "a"},
				{Path: "a/1"},
				{Path: "a-b"},
			},
		}
		check(t, w.updateDiscovery(&resp))

		want, err := w.discover(w.Root)
		check(t, err)
		if !slices.Equal(w.discovered, want) {
			t.Fatalf("got %v, want %v", w.discovered, want)
		}
		for _, kept := range []string{"a-b/x", "a-b/y", "a-file", "a.txt", "a0", "b"} {
			if !slices.Contains(w.discovered, kept) {
				t.Fatalf("missing expected sibling %q in %v", kept, w.discovered)
			}
		}
		for _, gone := range []string{"a/1", "a/2"} {
			if slices.Contains(w.discovered, gone) {
				t.Fatalf("deleted entry %q remained in %v", gone, w.discovered)
			}
		}
	})

	t.Run("symlink error preserves state and ignored symlink is skipped", func(t *testing.T) {
		w := initWorkspace(t)
		write(t, w, ".creaseignore", "ignored/\n")
		write(t, w, "keep", "ok")
		write(t, w, "gone", "bye")
		check(t, w.updateDiscovery(&monitor.Response{Epoch: "e1", Seq: 1, Full: true}))
		before := slices.Clone(w.discovered)

		outside := filepath.Join(t.TempDir(), "ext")
		check(t, os.WriteFile(outside, []byte("ext"), 0644))
		check(t, os.MkdirAll(filepath.Join(w.Root, "ignored"), 0755))
		check(t, os.Symlink(outside, filepath.Join(w.Root, "ignored", "link")))
		check(t, w.updateDiscovery(&monitor.Response{
			Epoch:  "e1",
			Seq:    2,
			Events: []monitor.Event{{Path: "ignored/link"}},
		}))
		if !slices.Equal(w.discovered, before) {
			t.Fatalf("ignored symlink modified discovery: got %v, want %v", w.discovered, before)
		}

		// Non-ignored symlink in a multi-root batch must fail without partially
		// mutating cached discovery or advancing monitor sequence.
		check(t, os.Remove(filepath.Join(w.Root, "gone")))
		check(t, os.Symlink(outside, filepath.Join(w.Root, "badlink")))
		err := w.updateDiscovery(&monitor.Response{
			Epoch: "e1",
			Seq:   3,
			Events: []monitor.Event{
				{Path: "gone"},
				{Path: "badlink"},
			},
		})
		if err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("expected symlink error, got %v", err)
		}
		if w.monitorSeq != 2 {
			t.Fatalf("monitorSeq advanced on error: got %d, want 2", w.monitorSeq)
		}
		if !slices.Equal(w.discovered, before) {
			t.Fatalf("w.discovered mutated on error: got %v, want %v", w.discovered, before)
		}
	})

	t.Run("unsorted cached slice and sparse selection", func(t *testing.T) {
		w := initWorkspace(t)
		write(t, w, "shown/a", "a")
		write(t, w, "shown/b", "b")
		write(t, w, "hidden/c", "c")
		check(t, w.Add([]string{"."}, w.Root))
		commit(t, w, "init")
		check(t, w.SetSparse([]string{"shown"}))
		check(t, w.updateDiscovery(&monitor.Response{Epoch: "e1", Seq: 1, Full: true}))

		// Force unsorted cached slice defensively.
		w.discovered = []string{"shown/b", "shown/a"}
		check(t, os.Remove(filepath.Join(w.Root, "shown/b")))
		write(t, w, "shown/d", "d")
		write(t, w, "hidden/new", "hidden")
		check(t, w.updateDiscovery(&monitor.Response{
			Epoch: "e1",
			Seq:   2,
			Events: []monitor.Event{
				{Path: "shown/b"},
				{Path: "shown/d"},
				{Path: "hidden/new"},
			},
		}))
		want, err := w.discover(w.Root)
		check(t, err)
		if !slices.Equal(w.discovered, want) {
			t.Fatalf("sparse incremental mismatch: got %v, want %v", w.discovered, want)
		}
	})
}
