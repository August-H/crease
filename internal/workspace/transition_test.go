package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func isExec(t *testing.T, root, rel string) bool {
	t.Helper()
	st, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode()&0111 != 0
}

func setupTransitionBranches(t *testing.T) (*Workspace, string, string, string) {
	t.Helper()
	w := initWorkspace(t)
	writeMode(t, w, ".creaseignore", "*.tmp\nignored/\n", 0644)
	writeMode(t, w, "keep/sib", "sibling\n", 0644)
	writeMode(t, w, "a", "as-file\n", 0755)
	check(t, w.Add([]string{"."}, w.Root))
	asFile := commit(t, w, "as file")
	check(t, w.CreateBranch("asfile"))

	// Single-commit file -> nested directory transition via explicit untrack + replace.
	check(t, w.Untrack("a"))
	check(t, os.Remove(filepath.Join(w.Root, "a")))
	writeMode(t, w, "a/sub/b", "nested-exec\n", 0755)
	writeMode(t, w, "a/c", "nested-plain\n", 0644)
	check(t, w.Add([]string{"a"}, w.Root))
	asDir := commit(t, w, "as directory")
	check(t, w.CreateBranch("asdir"))

	return w, asFile, asDir, w.Root
}

func TestTransitionSwitchProtectionsLeaveWorkspaceUnchanged(t *testing.T) {
	t.Run("untracked_child_protects_dir_to_file", func(t *testing.T) {
		w, _, asDir, root := setupTransitionBranches(t)
		writeMode(t, w, "a/private", "keep me\n", 0644)

		if err := w.Switch("asfile"); err == nil || !strings.Contains(err.Error(), "untracked") {
			t.Fatalf("expected untracked protection error, got %v", err)
		}
		head, err := w.Head()
		check(t, err)
		if head != asDir {
			t.Fatalf("HEAD moved to %s, want %s", head, asDir)
		}
		if got := readFileText(t, root, "a/private"); got != "keep me\n" {
			t.Fatalf("a/private changed: %q", got)
		}
		if got := readFileText(t, root, "a/sub/b"); got != "nested-exec\n" {
			t.Fatalf("a/sub/b changed: %q", got)
		}
		if _, err := os.Stat(filepath.Join(root, ".crease", "journal.json")); !os.IsNotExist(err) {
			t.Fatalf("journal.json remained after failed preflight: %v", err)
		}
	})

	t.Run("ignored_file_and_dir_protect_dir_to_file", func(t *testing.T) {
		w, _, asDir, root := setupTransitionBranches(t)
		writeMode(t, w, "a/cache.tmp", "ignored file\n", 0644)

		if err := w.Switch("asfile"); err == nil || !strings.Contains(err.Error(), "untracked") {
			t.Fatalf("expected ignored file protection error, got %v", err)
		}
		head, err := w.Head()
		check(t, err)
		if head != asDir {
			t.Fatalf("HEAD moved to %s", head)
		}
		if got := readFileText(t, root, "a/cache.tmp"); got != "ignored file\n" {
			t.Fatalf("a/cache.tmp lost: %q", got)
		}
		check(t, os.Remove(filepath.Join(root, "a/cache.tmp")))

		writeMode(t, w, "a/ignored/data", "ignored dir file\n", 0644)
		if err := w.Switch("asfile"); err == nil || !strings.Contains(err.Error(), "untracked") {
			t.Fatalf("expected ignored dir protection error, got %v", err)
		}
		if got := readFileText(t, root, "a/ignored/data"); got != "ignored dir file\n" {
			t.Fatalf("a/ignored/data lost: %q", got)
		}
		if _, err := os.Stat(filepath.Join(root, ".crease", "journal.json")); !os.IsNotExist(err) {
			t.Fatalf("journal.json remained: %v", err)
		}
	})

	t.Run("empty_untracked_subdir_protects_dir_to_file", func(t *testing.T) {
		w, _, asDir, root := setupTransitionBranches(t)
		check(t, os.MkdirAll(filepath.Join(root, "a/empty"), 0755))

		if err := w.Switch("asfile"); err == nil || !strings.Contains(err.Error(), "untracked") {
			t.Fatalf("expected untracked empty subdir protection error, got %v", err)
		}
		head, err := w.Head()
		check(t, err)
		if head != asDir {
			t.Fatalf("HEAD moved to %s", head)
		}
		if st, err := os.Stat(filepath.Join(root, "a/empty")); err != nil || !st.IsDir() {
			t.Fatalf("a/empty was removed: %v", err)
		}
	})

	t.Run("symlink_inside_dir_protects_dir_to_file", func(t *testing.T) {
		w, _, asDir, root := setupTransitionBranches(t)
		outside := filepath.Join(t.TempDir(), "target")
		check(t, os.WriteFile(outside, []byte("outside\n"), 0644))
		check(t, os.Symlink(outside, filepath.Join(root, "a/link")))

		if err := w.Switch("asfile"); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("expected symlink error, got %v", err)
		}
		head, err := w.Head()
		check(t, err)
		if head != asDir {
			t.Fatalf("HEAD moved to %s", head)
		}
		if _, err := os.Lstat(filepath.Join(root, "a/link")); err != nil {
			t.Fatalf("symlink removed on failed switch: %v", err)
		}
	})

	t.Run("untracked_and_ignored_file_and_symlink_block_file_to_dir", func(t *testing.T) {
		w, _, _, root := setupTransitionBranches(t)
		// Create a commit on a separate branch where "a" is absent altogether.
		check(t, w.Switch("asfile"))
		check(t, w.CreateBranch("empty-a"))
		check(t, w.Switch("empty-a"))
		check(t, os.Remove(filepath.Join(root, "a")))
		deleted := commit(t, w, "delete a")

		// Untracked file at "a" blocks switching to "asdir" (needs directory a/).
		writeMode(t, w, "a", "untracked blocker\n", 0644)
		if err := w.Switch("asdir"); err == nil || !strings.Contains(err.Error(), "untracked") {
			t.Fatalf("expected untracked ancestor error, got %v", err)
		}
		head, err := w.Head()
		check(t, err)
		if head != deleted {
			t.Fatalf("HEAD moved to %s", head)
		}
		if got := readFileText(t, root, "a"); got != "untracked blocker\n" {
			t.Fatalf("untracked a modified: %q", got)
		}
		check(t, os.Remove(filepath.Join(root, "a")))

		// Symlink at "a" blocks switching to "asdir" and "asfile".
		outside := filepath.Join(t.TempDir(), "target")
		check(t, os.WriteFile(outside, []byte("outside\n"), 0644))
		check(t, os.Symlink(outside, filepath.Join(root, "a")))
		if err := w.Switch("asdir"); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("expected symlink error for asdir, got %v", err)
		}
		if err := w.Switch("asfile"); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("expected symlink error for asfile, got %v", err)
		}
		check(t, os.Remove(filepath.Join(root, "a")))

		// Untracked directory at "a/" blocks switching to "asfile".
		check(t, os.MkdirAll(filepath.Join(root, "a"), 0755))
		if err := w.Switch("asfile"); err == nil || !strings.Contains(err.Error(), "untracked") {
			t.Fatalf("expected untracked dir error, got %v", err)
		}
		if _, err := os.Stat(filepath.Join(root, ".crease", "journal.json")); !os.IsNotExist(err) {
			t.Fatalf("journal.json remained: %v", err)
		}
	})
}

func TestTransitionInterruptedRecoveryBothDirections(t *testing.T) {
	t.Run("file_to_dir_after_removal_conflict_and_recovery", func(t *testing.T) {
		w, asFile, asDir, root := setupTransitionBranches(t)
		check(t, w.Switch("asfile"))

		// Inject interruption after removing "a" and before creating "a/sub/b" and "a/c".
		w.afterRemove = func() error { return errors.New("interrupted after removing file a") }
		if err := w.Switch("asdir"); err == nil {
			t.Fatal("expected injected interruption")
		}

		// Verify post-removal, pre-replacement state on disk.
		if _, err := os.Lstat(filepath.Join(root, "a")); !os.IsNotExist(err) {
			t.Fatalf("expected file a removed before interruption, got %v", err)
		}
		w.Close()

		// Reopen workspace.
		w, err := Find(root)
		check(t, err)
		defer w.Close()

		if w.Ready() == nil {
			t.Fatal("interrupted transition not detected")
		}
		head, err := w.Head()
		check(t, err)
		if head != asFile {
			t.Fatalf("HEAD moved prematurely: %s", head)
		}

		// 1. User creates conflicting file at "a".
		writeMode(t, w, "a", "user-conflict-file\n", 0644)
		if err := w.Recover(); err == nil {
			t.Fatal("Recover overwrote user file at a")
		}
		if got := readFileText(t, root, "a"); got != "user-conflict-file\n" {
			t.Fatalf("user file at a modified: %q", got)
		}
		check(t, os.Remove(filepath.Join(root, "a")))

		// 2. User creates conflicting nested file at "a/sub/b".
		writeMode(t, w, "a/sub/b", "user-conflict-nested\n", 0644)
		if err := w.Recover(); err == nil {
			t.Fatal("Recover overwrote user file at a/sub/b")
		}
		if got := readFileText(t, root, "a/sub/b"); got != "user-conflict-nested\n" {
			t.Fatalf("user file at a/sub/b modified: %q", got)
		}
		check(t, os.RemoveAll(filepath.Join(root, "a")))

		// 3. User creates directory at "a/c" where target file belongs.
		check(t, os.MkdirAll(filepath.Join(root, "a/c"), 0755))
		if err := w.Recover(); err == nil {
			t.Fatal("Recover overwrote user directory at a/c")
		}
		check(t, os.RemoveAll(filepath.Join(root, "a")))

		// 4. User creates symlink at "a".
		outside := filepath.Join(t.TempDir(), "target")
		check(t, os.WriteFile(outside, []byte("outside\n"), 0644))
		check(t, os.Symlink(outside, filepath.Join(root, "a")))
		if err := w.Recover(); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("Recover did not reject symlink at a: %v", err)
		}
		check(t, os.Remove(filepath.Join(root, "a")))

		// Now recover cleanly.
		check(t, w.Recover())
		check(t, w.Ready())
		head, err = w.Head()
		check(t, err)
		if head != asDir {
			t.Fatalf("HEAD after recovery = %s, want %s", head, asDir)
		}
		if got := readFileText(t, root, "a/sub/b"); got != "nested-exec\n" {
			t.Fatalf("a/sub/b = %q", got)
		}
		if runtime.GOOS != "windows" && !isExec(t, root, "a/sub/b") {
			t.Fatal("a/sub/b executable bit lost after recovery")
		}
		if got := readFileText(t, root, "a/c"); got != "nested-plain\n" {
			t.Fatalf("a/c = %q", got)
		}
		if runtime.GOOS != "windows" && isExec(t, root, "a/c") {
			t.Fatal("a/c should not be executable")
		}
		check(t, w.Clean())
	})

	t.Run("dir_to_file_after_removal_conflict_and_recovery", func(t *testing.T) {
		w, asFile, asDir, root := setupTransitionBranches(t)

		// Inject interruption after removing "a/sub/b", "a/c", and "a/" and before writing file "a".
		w.afterRemove = func() error { return errors.New("interrupted after removing dir a") }
		if err := w.Switch("asfile"); err == nil {
			t.Fatal("expected injected interruption")
		}
		if _, err := os.Lstat(filepath.Join(root, "a")); !os.IsNotExist(err) {
			t.Fatalf("expected dir a removed before interruption, got %v", err)
		}
		w.Close()

		// Reopen workspace.
		w, err := Find(root)
		check(t, err)
		defer w.Close()

		if w.Ready() == nil {
			t.Fatal("interrupted transition not detected")
		}
		head, err := w.Head()
		check(t, err)
		if head != asDir {
			t.Fatalf("HEAD moved prematurely: %s", head)
		}

		// 1. User creates conflicting file at "a".
		writeMode(t, w, "a", "user-conflict-file\n", 0644)
		if err := w.Recover(); err == nil {
			t.Fatal("Recover overwrote user file at a")
		}
		if got := readFileText(t, root, "a"); got != "user-conflict-file\n" {
			t.Fatalf("user file at a modified: %q", got)
		}
		check(t, os.Remove(filepath.Join(root, "a")))

		// 2. User creates directory "a/" with untracked child "a/private".
		writeMode(t, w, "a/private", "user-private\n", 0644)
		if err := w.Recover(); err == nil {
			t.Fatal("Recover overwrote user untracked file a/private")
		}
		if got := readFileText(t, root, "a/private"); got != "user-private\n" {
			t.Fatalf("a/private modified: %q", got)
		}
		check(t, os.RemoveAll(filepath.Join(root, "a")))

		// 3. User recreates "a/c" with conflicting content.
		writeMode(t, w, "a/c", "user-edited-c\n", 0644)
		if err := w.Recover(); err == nil {
			t.Fatal("Recover overwrote conflicting a/c")
		}
		if got := readFileText(t, root, "a/c"); got != "user-edited-c\n" {
			t.Fatalf("a/c modified: %q", got)
		}
		check(t, os.RemoveAll(filepath.Join(root, "a")))

		// 4. User creates symlink at "a".
		outside := filepath.Join(t.TempDir(), "target")
		check(t, os.WriteFile(outside, []byte("outside\n"), 0644))
		check(t, os.Symlink(outside, filepath.Join(root, "a")))
		if err := w.Recover(); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("Recover did not reject symlink at a: %v", err)
		}
		check(t, os.Remove(filepath.Join(root, "a")))

		// Now recover cleanly.
		check(t, w.Recover())
		check(t, w.Ready())
		head, err = w.Head()
		check(t, err)
		if head != asFile {
			t.Fatalf("HEAD after recovery = %s, want %s", head, asFile)
		}
		if got := readFileText(t, root, "a"); got != "as-file\n" {
			t.Fatalf("a = %q", got)
		}
		if runtime.GOOS != "windows" && !isExec(t, root, "a") {
			t.Fatal("a executable bit lost after recovery")
		}
		check(t, w.Clean())
	})

	t.Run("interruption_after_replacement_write_recovers_idempotently", func(t *testing.T) {
		for _, dir := range []struct {
			name, start, target string
		}{
			{"file_to_dir", "asfile", "asdir"},
			{"dir_to_file", "asdir", "asfile"},
		} {
			t.Run(dir.name, func(t *testing.T) {
				w, asFile, asDir, root := setupTransitionBranches(t)
				check(t, w.Switch(dir.start))

				w.afterWrite = func(p string) error { return errors.New("interrupted after writing " + p) }
				if err := w.Switch(dir.target); err == nil {
					t.Fatal("expected injected interruption")
				}
				w.Close()

				w, err := Find(root)
				check(t, err)
				defer w.Close()

				check(t, w.Recover())
				check(t, w.Ready())
				wantHead := asDir
				if dir.target == "asfile" {
					wantHead = asFile
				}
				head, err := w.Head()
				check(t, err)
				if head != wantHead {
					t.Fatalf("HEAD = %s, want %s", head, wantHead)
				}
				check(t, w.Clean())
			})
		}
	})
}
