package workspace

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"crease/internal/objectstore"
)

func initWorkspace(t *testing.T) *Workspace {
	t.Helper()
	w, e := Init(filepath.Join(t.TempDir(), "work"))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(w.Close)
	return w
}
func write(t *testing.T, w *Workspace, p, s string) {
	t.Helper()
	file := filepath.Join(w.Root, p)
	if e := os.MkdirAll(filepath.Dir(file), 0755); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(file, []byte(s), 0644); e != nil {
		t.Fatal(e)
	}
}
func commit(t *testing.T, w *Workspace, msg string) string {
	t.Helper()
	id, e := w.Commit(msg, "tester", nil)
	if e != nil {
		t.Fatal(e)
	}
	return id
}
func check(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}

func TestCommitRestoreAndIgnore(t *testing.T) {
	w := initWorkspace(t)
	write(t, w, ".creaseignore", "build/\n*.tmp\n")
	write(t, w, ".env", "SECRET=private\n")
	write(t, w, "src/main.go", "first\n")
	write(t, w, "build/out", "ignored")
	write(t, w, "cache.tmp", "ignored")
	check(t, w.Add([]string{"."}, w.Root))
	head := commit(t, w, "first")
	snapshot, e := w.Store.Snapshot(head)
	check(t, e)
	if len(snapshot) != 3 {
		t.Fatalf("unexpected tracked files: %v", snapshot)
	}
	write(t, w, "src/main.go", "second\n")
	if e = w.Checkout("main", head, false, false, nil); e == nil {
		t.Fatal("dirty checkout accepted")
	}
	check(t, w.Checkout("main", head, false, true, nil))
	b, e := os.ReadFile(filepath.Join(w.Root, "src/main.go"))
	check(t, e)
	if string(b) != "first\n" {
		t.Fatal("restore lost snapshot")
	}
	if e = os.Remove(filepath.Join(w.Root, ".env")); e != nil {
		t.Fatal(e)
	}
	second := commit(t, w, "delete secret")
	s, e := w.Store.Snapshot(second)
	check(t, e)
	if _, ok := s[".env"]; ok {
		t.Fatal("deleted file still present")
	}
	o, e := w.Store.Get(snapshot[".env"].ID)
	check(t, e)
	if string(o.Data) != "SECRET=private\n" {
		t.Fatal("historical secret lost")
	}
}

func TestSparseCommitPreservesHiddenFiles(t *testing.T) {
	w := initWorkspace(t)
	write(t, w, "api/a", "api\n")
	write(t, w, "web/b", "web\n")
	check(t, w.Add([]string{"."}, w.Root))
	commit(t, w, "both")
	check(t, w.SetSparse([]string{"api"}))
	if _, e := os.Stat(filepath.Join(w.Root, "web/b")); !os.IsNotExist(e) {
		t.Fatal("hidden file still materialized")
	}
	write(t, w, "api/a", "edited\n")
	head := commit(t, w, "api only")
	snapshot, e := w.Store.Snapshot(head)
	check(t, e)
	if _, ok := snapshot["web/b"]; !ok {
		t.Fatal("sparse commit deleted hidden file")
	}
	check(t, w.SetSparse(nil))
	b, e := os.ReadFile(filepath.Join(w.Root, "web/b"))
	check(t, e)
	if string(b) != "web\n" {
		t.Fatal("hidden contents changed")
	}
}

func TestUntrackRecordsDeletionAndKeepsFile(t *testing.T) {
	w := initWorkspace(t)
	write(t, w, "a", "keep")
	check(t, w.Add([]string{"a"}, w.Root))
	commit(t, w, "first")
	check(t, w.Untrack("a"))
	head := commit(t, w, "untrack")
	s, e := w.Store.Snapshot(head)
	check(t, e)
	if len(s) != 0 {
		t.Fatal("untrack did not remove snapshot entry")
	}
	if _, e = os.Stat(filepath.Join(w.Root, "a")); e != nil {
		t.Fatal("untrack removed workspace file")
	}
}

func TestWorkspaceProtections(t *testing.T) {
	w := initWorkspace(t)
	write(t, w, "a", "one")
	check(t, w.Add([]string{"a"}, w.Root))
	first := commit(t, w, "first")
	check(t, w.CreateBranch("next"))
	check(t, w.Switch("next"))
	write(t, w, "new", "tracked on next")
	check(t, w.Add([]string{"new"}, w.Root))
	commit(t, w, "next")
	check(t, w.Switch("main"))
	write(t, w, "new", "untracked")
	if e := w.Switch("next"); e == nil || !strings.Contains(e.Error(), "untracked") {
		t.Fatalf("untracked collision accepted: %v", e)
	}
	head, e := w.Head()
	check(t, e)
	if head != first {
		t.Fatal("failed switch moved branch")
	}
	if other, e := Find(w.Root); e == nil {
		other.Close()
		t.Fatal("concurrent workspace access allowed")
	}
	outside := filepath.Join(t.TempDir(), "outside")
	check(t, os.WriteFile(outside, []byte("external"), 0644))
	check(t, os.Symlink(outside, filepath.Join(w.Root, "link")))
	if e = w.Add([]string{"link"}, w.Root); e == nil {
		t.Fatal("symlink accepted")
	}
	if e = w.Add([]string{"../"}, w.Root); e == nil {
		t.Fatal("outside path accepted")
	}
}

func TestInterruptedCheckoutRecovery(t *testing.T) {
	w := initWorkspace(t)
	write(t, w, "a", "before")
	check(t, w.Add([]string{"a"}, w.Root))
	old := commit(t, w, "old")
	write(t, w, "a", "after")
	newHead := commit(t, w, "new")
	from, e := w.Store.Snapshot(old)
	check(t, e)
	to, e := w.Store.Snapshot(newHead)
	check(t, e)
	check(t, w.Checkout("main", old, true, false, nil))
	j := Journal{From: from, To: to, Full: to, Branch: "main", Head: newHead, Move: true}
	b, e := json.Marshal(j)
	check(t, e)
	check(t, objectstore.Atomic(filepath.Join(w.Root, ".crease/journal.json"), b, 0600))
	if w.Ready() == nil {
		t.Fatal("interrupted update not detected")
	}
	write(t, w, "a", "intervening user edit")
	if w.Recover() == nil {
		t.Fatal("recovery overwrote intervening edits")
	}
	write(t, w, "a", "before")
	check(t, w.Recover())
	head, e := w.Head()
	check(t, e)
	if head != newHead {
		t.Fatal("recovery did not finish ref update")
	}
	check(t, w.Ready())
}
func TestFileCacheDoesNotHideSameSizeEdits(t *testing.T) {
	w := initWorkspace(t)
	write(t, w, "a", "one")
	check(t, w.Add([]string{"a"}, w.Root))
	commit(t, w, "initial")
	old := time.Now().Add(-10 * time.Second)
	check(t, os.Chtimes(filepath.Join(w.Root, "a"), old, old))
	time.Sleep(1100 * time.Millisecond)
	first, e := w.ReadFile("a")
	check(t, e)
	cached, e := w.ReadFile("a")
	check(t, e)
	if first != cached {
		t.Fatal("stable cache entry changed")
	}
	write(t, w, "a", "two")
	check(t, os.Chtimes(filepath.Join(w.Root, "a"), old, old))
	changed, e := w.ReadFile("a")
	check(t, e)
	if first.ID == changed.ID {
		t.Fatal("cache hid a same-size edit with restored mtime")
	}
	if runtime.GOOS != "windows" {
		check(t, os.Chmod(filepath.Join(w.Root, "a"), 0755))
		exec, e := w.ReadFile("a")
		check(t, e)
		if exec.Mode != "exec" {
			t.Fatal("cache hid executable-bit change")
		}
	}
}
func TestCommitDoesNotPublishWhenPackFlushFails(t *testing.T) {
	w := initWorkspace(t)
	write(t, w, "a", "pending")
	check(t, w.Add([]string{"a"}, w.Root))
	check(t, os.MkdirAll(w.Store.Dir, 0700))
	check(t, os.WriteFile(filepath.Join(w.Store.Dir, "packs"), []byte("not a directory"), 0600))
	if _, e := w.Commit("must fail", "test", nil); e == nil {
		t.Fatal("commit acknowledged an undurable object batch")
	}
	head, e := w.Head()
	check(t, e)
	if head != "" {
		t.Fatal("failed batch changed branch")
	}
	check(t, os.Remove(filepath.Join(w.Store.Dir, "packs")))
	commit(t, w, "retry")
}

func writeMode(t *testing.T, w *Workspace, p, s string, mode os.FileMode) {
	t.Helper()
	file := filepath.Join(w.Root, filepath.FromSlash(p))
	if e := os.MkdirAll(filepath.Dir(file), 0755); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(file, []byte(s), mode); e != nil {
		t.Fatal(e)
	}
	if e := os.Chmod(file, mode); e != nil {
		t.Fatal(e)
	}
}

func assertFileBytesAndMode(t *testing.T, root, rel, wantBytes string, wantMode os.FileMode) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	b, e := os.ReadFile(full)
	if e != nil {
		t.Fatalf("read %s: %v", rel, e)
	}
	if string(b) != wantBytes {
		t.Fatalf("%s bytes = %q, want %q", rel, string(b), wantBytes)
	}
	st, e := os.Lstat(full)
	if e != nil {
		t.Fatalf("stat %s: %v", rel, e)
	}
	if runtime.GOOS != "windows" {
		if got := st.Mode().Perm(); got != wantMode {
			t.Fatalf("%s mode = %04o, want %04o", rel, got, wantMode)
		}
	}
}

func TestUntrackUnicodeAndSpecialDirectories(t *testing.T) {
	cases := []struct {
		name     string
		target   string
		siblings []string
	}{
		{"ascii", "ascii", []string{"ascii2", "ascii0", "ascii-extra"}},
		{"cjk", "東京", []string{"東京2", "東京0"}},
		{"emoji", "🚀", []string{"🚀2", "🚀0"}},
		{"wildcards", "dir%100_a", []string{"dir%100_a2", "dir%100_a0", "dirX100Ya"}},
		{"nested_multilingual", "docs/東京/café/🚀", []string{"docs/東京/café/🚀2", "docs/東京/café/🚀0", "docs/東京/café2"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "work")
			w, e := Init(root)
			check(t, e)

			targetFiles := []struct {
				path string
				body string
				mode os.FileMode
			}{
				{tc.target + "/nested/item", "target-regular\n", 0644},
				{tc.target + "/nested/deep/run.sh", "#!/bin/sh\necho hi\n", 0755},
			}
			for _, f := range targetFiles {
				writeMode(t, w, f.path, f.body, f.mode)
			}
			var siblingFiles []string
			for _, sib := range tc.siblings {
				p := sib + "/nested/item"
				writeMode(t, w, p, "sibling-"+sib+"\n", 0644)
				siblingFiles = append(siblingFiles, p)
			}

			check(t, w.Add([]string{"."}, w.Root))
			commit(t, w, "base")

			check(t, w.Untrack(tc.target))
			for _, f := range targetFiles {
				assertFileBytesAndMode(t, w.Root, f.path, f.body, f.mode)
			}
			for i, p := range siblingFiles {
				assertFileBytesAndMode(t, w.Root, p, "sibling-"+tc.siblings[i]+"\n", 0644)
			}

			head := commit(t, w, "untrack "+tc.target)
			w.Close()

			// Reopen workspace and verify committed snapshot excludes every target descendant.
			w, e = Find(root)
			check(t, e)
			snap, e := w.CommittedSnapshot(head)
			check(t, e)
			for _, f := range targetFiles {
				if _, ok := snap[f.path]; ok {
					t.Fatalf("removed target %s still in committed snapshot", f.path)
				}
				assertFileBytesAndMode(t, w.Root, f.path, f.body, f.mode)
			}
			for _, p := range siblingFiles {
				if _, ok := snap[p]; !ok {
					t.Fatalf("sibling %s missing from committed snapshot", p)
				}
			}

			// Edit targets and add an unrelated file; no removed target may reappear.
			for _, f := range targetFiles {
				writeMode(t, w, f.path, "edited-"+f.body, f.mode)
			}
			writeMode(t, w, "unrelated.txt", "later\n", 0644)
			check(t, w.Add([]string{"unrelated.txt"}, w.Root))
			laterHead := commit(t, w, "unrelated")
			w.Close()

			w, e = Find(root)
			check(t, e)
			defer w.Close()
			laterSnap, e := w.CommittedSnapshot(laterHead)
			check(t, e)
			if _, ok := laterSnap["unrelated.txt"]; !ok {
				t.Fatal("unrelated.txt missing from later commit")
			}
			for _, f := range targetFiles {
				if _, ok := laterSnap[f.path]; ok {
					t.Fatalf("removed target %s reappeared after later commit", f.path)
				}
				assertFileBytesAndMode(t, w.Root, f.path, "edited-"+f.body, f.mode)
			}
			for _, p := range siblingFiles {
				if _, ok := laterSnap[p]; !ok {
					t.Fatalf("sibling %s missing after later commit", p)
				}
			}
		})
	}
}

func TestUntrackValidationAndExactFile(t *testing.T) {
	w := initWorkspace(t)

	invalid := []string{
		"",
		".",
		"..",
		"../outside",
		"/abs",
		"a//b",
		"a/",
		`a\b`,
		".crease",
		".crease/state.db",
		".git/config",
		"\xff",
		"a\nb",
		"a:b",
		"CON",
	}
	for _, p := range invalid {
		if e := w.Untrack(p); e == nil {
			t.Fatalf("Untrack accepted invalid path %q", p)
		}
	}

	files := []struct {
		path string
		body string
		mode os.FileMode
	}{
		{"a", "exact-ascii\n", 0755},
		{"ab", "sibling-ab\n", 0644},
		{"a0", "sibling-a0\n", 0644},
		{"東京/a", "exact-cjk\n", 0755},
		{"東京/ab", "sibling-cjk-ab\n", 0644},
		{"東京/a0", "sibling-cjk-a0\n", 0644},
		{"東京/a-2", "sibling-cjk-dash\n", 0644},
		{"🚀/item", "exact-emoji\n", 0755},
		{"🚀/item2", "sibling-emoji\n", 0644},
		{"dir%100_a/f", "exact-wildcard\n", 0755},
		{"dir%100_a/f2", "sibling-wildcard-f2\n", 0644},
		{"dirX100Ya/f", "sibling-wildcard-other\n", 0644},
	}
	for _, f := range files {
		writeMode(t, w, f.path, f.body, f.mode)
	}
	check(t, w.Add([]string{"."}, w.Root))
	commit(t, w, "base")

	removed := map[string]bool{
		"a":           true,
		"東京/a":        true,
		"🚀/item":      true,
		"dir%100_a/f": true,
	}
	for p := range removed {
		check(t, w.Untrack(p))
	}
	head := commit(t, w, "untrack exact files")
	snap, e := w.CommittedSnapshot(head)
	check(t, e)

	for _, f := range files {
		assertFileBytesAndMode(t, w.Root, f.path, f.body, f.mode)
		_, inSnap := snap[f.path]
		if removed[f.path] && inSnap {
			t.Fatalf("exact file %s still in snapshot", f.path)
		}
		if !removed[f.path] && !inSnap {
			t.Fatalf("sibling file %s unexpectedly removed from snapshot", f.path)
		}
	}
}
