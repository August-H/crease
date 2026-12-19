package cli_test

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFileDirectoryTransitionCommitAndSwitch(t *testing.T) {
	t.Run("single_commit_transitions_and_direct_switches", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "repo")
		runLocalCLI(t, filepath.Dir(dir), "init", dir)
		putMode(t, dir, ".creaseignore", "*.tmp\nignored/\n", 0644)
		putMode(t, dir, "sibling/keep", "keep\n", 0644)
		putMode(t, dir, "a", "file-v1\n", 0755)
		runLocalCLI(t, dir, "add", ".")
		runLocalCLI(t, dir, "commit", "-m", "initial file")
		runLocalCLI(t, dir, "branch", "asfile")

		// Single-commit file -> nested directory transition.
		runLocalCLI(t, dir, "untrack", "a")
		if err := os.Remove(filepath.Join(dir, "a")); err != nil {
			t.Fatal(err)
		}
		putMode(t, dir, "a/sub/b", "nested-exec\n", 0755)
		putMode(t, dir, "a/plain", "nested-plain\n", 0644)
		runLocalCLI(t, dir, "add", ".")
		runLocalCLI(t, dir, "commit", "-m", "directory")
		if st := runLocalCLI(t, dir, "status", "--short"); st != "" {
			t.Fatalf("dirty status after file->dir commit:\n%s", st)
		}
		runLocalCLI(t, dir, "branch", "asdir")

		// Single-commit nested directory -> file transition.
		runLocalCLI(t, dir, "untrack", "a")
		if err := os.RemoveAll(filepath.Join(dir, "a")); err != nil {
			t.Fatal(err)
		}
		putMode(t, dir, "a", "file-v2\n", 0644)
		runLocalCLI(t, dir, "add", ".")
		runLocalCLI(t, dir, "commit", "-m", "file again")
		if st := runLocalCLI(t, dir, "status", "--short"); st != "" {
			t.Fatalf("dirty status after dir->file commit:\n%s", st)
		}
		runLocalCLI(t, dir, "fsck")

		// Switch between all tips in both directions and verify contents, modes, clean status.
		runLocalCLI(t, dir, "switch", "asdir")
		if got := get(t, dir, "a/sub/b"); got != "nested-exec\n" {
			t.Fatalf("a/sub/b = %q", got)
		}
		if !fileModeExec(t, dir, "a/sub/b") {
			t.Fatal("a/sub/b lost executable mode")
		}
		if got := get(t, dir, "a/plain"); got != "nested-plain\n" {
			t.Fatalf("a/plain = %q", got)
		}
		if fileModeExec(t, dir, "a/plain") {
			t.Fatal("a/plain should not be executable")
		}
		if st := runLocalCLI(t, dir, "status", "--short"); st != "" {
			t.Fatalf("dirty status on asdir:\n%s", st)
		}

		runLocalCLI(t, dir, "switch", "asfile")
		if got := get(t, dir, "a"); got != "file-v1\n" {
			t.Fatalf("a = %q", got)
		}
		if !fileModeExec(t, dir, "a") {
			t.Fatal("a lost executable mode on asfile")
		}
		if st := runLocalCLI(t, dir, "status", "--short"); st != "" {
			t.Fatalf("dirty status on asfile:\n%s", st)
		}

		runLocalCLI(t, dir, "switch", "asdir")
		if got := get(t, dir, "a/sub/b"); got != "nested-exec\n" {
			t.Fatalf("a/sub/b = %q", got)
		}
		if st := runLocalCLI(t, dir, "status", "--short"); st != "" {
			t.Fatalf("dirty status switching back to asdir:\n%s", st)
		}

		// Protect untracked child, ignored file, and symlink on switch to asfile.
		asDirHead := runLocalCLI(t, dir, "rev-parse", "HEAD")

		putMode(t, dir, "a/private", "untracked\n", 0644)
		if _, err := tryLocalCLI(t, dir, "switch", "asfile"); err == nil {
			t.Fatal("switch overwrote untracked child")
		}
		if head := runLocalCLI(t, dir, "rev-parse", "HEAD"); head != asDirHead {
			t.Fatalf("HEAD changed: %s != %s", head, asDirHead)
		}
		if got := get(t, dir, "a/private"); got != "untracked\n" {
			t.Fatalf("a/private changed: %q", got)
		}
		if err := os.Remove(filepath.Join(dir, "a/private")); err != nil {
			t.Fatal(err)
		}

		putMode(t, dir, "a/cache.tmp", "ignored\n", 0644)
		if _, err := tryLocalCLI(t, dir, "switch", "asfile"); err == nil {
			t.Fatal("switch overwrote ignored file")
		}
		if head := runLocalCLI(t, dir, "rev-parse", "HEAD"); head != asDirHead {
			t.Fatalf("HEAD changed: %s != %s", head, asDirHead)
		}
		if got := get(t, dir, "a/cache.tmp"); got != "ignored\n" {
			t.Fatalf("a/cache.tmp changed: %q", got)
		}
		if err := os.Remove(filepath.Join(dir, "a/cache.tmp")); err != nil {
			t.Fatal(err)
		}

		outside := filepath.Join(t.TempDir(), "outside")
		if err := os.WriteFile(outside, []byte("outside\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir, "a/link")); err != nil {
			t.Fatal(err)
		}
		if _, err := tryLocalCLI(t, dir, "switch", "asfile"); err == nil {
			t.Fatal("switch overwrote symlink inside directory")
		}
		if head := runLocalCLI(t, dir, "rev-parse", "HEAD"); head != asDirHead {
			t.Fatalf("HEAD changed: %s != %s", head, asDirHead)
		}
		if err := os.Remove(filepath.Join(dir, "a/link")); err != nil {
			t.Fatal(err)
		}

		// Once obstacles are gone, switch succeeds cleanly.
		runLocalCLI(t, dir, "switch", "main")
		if got := get(t, dir, "a"); got != "file-v2\n" {
			t.Fatalf("a = %q", got)
		}
		if fileModeExec(t, dir, "a") {
			t.Fatal("a should not be executable on main")
		}
		if got := get(t, dir, "sibling/keep"); got != "keep\n" {
			t.Fatalf("sibling/keep = %q", got)
		}
		if st := runLocalCLI(t, dir, "status", "--short"); st != "" {
			t.Fatalf("dirty status on main:\n%s", st)
		}
	})

	t.Run("switches_with_intervening_deletion_commit", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "repo")
		runLocalCLI(t, filepath.Dir(dir), "init", dir)
		putMode(t, dir, "a", "file-content\n", 0755)
		runLocalCLI(t, dir, "add", ".")
		runLocalCLI(t, dir, "commit", "-m", "file")
		runLocalCLI(t, dir, "branch", "asfile")

		if err := os.Remove(filepath.Join(dir, "a")); err != nil {
			t.Fatal(err)
		}
		runLocalCLI(t, dir, "commit", "-m", "delete")
		runLocalCLI(t, dir, "branch", "deleted")

		putMode(t, dir, "a/nested/b", "dir-content\n", 0755)
		runLocalCLI(t, dir, "add", ".")
		runLocalCLI(t, dir, "commit", "-m", "directory")

		// Direct switch between directory tip and file tip (bypassing deletion commit) and back.
		runLocalCLI(t, dir, "switch", "asfile")
		if got := get(t, dir, "a"); got != "file-content\n" {
			t.Fatalf("a = %q", got)
		}
		if !fileModeExec(t, dir, "a") {
			t.Fatal("a lost executable mode")
		}
		if st := runLocalCLI(t, dir, "status", "--short"); st != "" {
			t.Fatalf("dirty status:\n%s", st)
		}

		runLocalCLI(t, dir, "switch", "main")
		if got := get(t, dir, "a/nested/b"); got != "dir-content\n" {
			t.Fatalf("a/nested/b = %q", got)
		}
		if !fileModeExec(t, dir, "a/nested/b") {
			t.Fatal("a/nested/b lost executable mode")
		}
		if st := runLocalCLI(t, dir, "status", "--short"); st != "" {
			t.Fatalf("dirty status:\n%s", st)
		}

		runLocalCLI(t, dir, "switch", "deleted")
		if _, err := os.Lstat(filepath.Join(dir, "a")); !os.IsNotExist(err) {
			t.Fatalf("a should not exist on deleted branch: %v", err)
		}
		if st := runLocalCLI(t, dir, "status", "--short"); st != "" {
			t.Fatalf("dirty status on deleted:\n%s", st)
		}
		runLocalCLI(t, dir, "fsck")
	})
}
