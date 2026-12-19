package cli_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"crease/internal/workspace"
)

func setupBlockedMergeRepo(t *testing.T) (string, string, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "repo")
	runLocalCLI(t, filepath.Dir(dir), "init", dir)
	putMode(t, dir, "shown/a", "base\n", 0644)
	putMode(t, dir, "hidden/edit", "old\n", 0644)
	putMode(t, dir, "hidden/gone", "old\n", 0644)
	runLocalCLI(t, dir, "add", ".")
	runLocalCLI(t, dir, "commit", "-m", "base")

	runLocalCLI(t, dir, "switch", "-c", "feature")
	putMode(t, dir, "shown/a", "theirs\n", 0644)
	putMode(t, dir, "hidden/edit", "new\n", 0644)
	putMode(t, dir, "hidden/added", "incoming\n", 0644)
	if err := os.Remove(filepath.Join(dir, "hidden/gone")); err != nil {
		t.Fatal(err)
	}
	runLocalCLI(t, dir, "add", ".")
	runLocalCLI(t, dir, "commit", "-m", "feature")
	theirs := runLocalCLI(t, dir, "rev-parse", "HEAD")

	runLocalCLI(t, dir, "switch", "main")
	putMode(t, dir, "shown/a", "ours\n", 0644)
	runLocalCLI(t, dir, "commit", "-m", "ours")
	ours := runLocalCLI(t, dir, "rev-parse", "HEAD")
	return dir, ours, theirs
}

func TestBlockedMergeUntrackedCollisionAndRetry(t *testing.T) {
	// Part 1: verify blocked merge leaves no pending merge/journal and allows single-parent ordinary commit.
	t.Run("ordinary_commit_after_blocked_merge_has_one_parent", func(t *testing.T) {
		dir, ours, _ := setupBlockedMergeRepo(t)
		putMode(t, dir, "hidden/added", "local-untracked\n", 0644)

		if _, err := tryLocalCLI(t, dir, "merge", "feature"); err == nil {
			t.Fatal("merge unexpectedly succeeded despite untracked collision")
		}
		if _, err := tryLocalCLI(t, dir, "merge", "--continue"); err == nil {
			t.Fatal("merge --continue accepted nonexistent merge")
		}
		if _, err := tryLocalCLI(t, dir, "merge", "--abort"); err == nil {
			t.Fatal("merge --abort accepted nonexistent merge")
		}
		if head := runLocalCLI(t, dir, "rev-parse", "HEAD"); head != ours {
			t.Fatalf("HEAD changed after blocked merge: got %s, want %s", head, ours)
		}
		if got := get(t, dir, "shown/a"); got != "ours\n" {
			t.Fatalf("shown/a = %q", got)
		}
		if got := get(t, dir, "hidden/added"); got != "local-untracked\n" {
			t.Fatalf("hidden/added = %q", got)
		}
		if got := get(t, dir, "hidden/edit"); got != "old\n" {
			t.Fatalf("hidden/edit = %q", got)
		}
		if got := get(t, dir, "hidden/gone"); got != "old\n" {
			t.Fatalf("hidden/gone = %q", got)
		}
		if _, err := os.Stat(filepath.Join(dir, ".crease", "merge.json")); !os.IsNotExist(err) {
			t.Fatalf("merge.json exists after blocked merge: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, ".crease", "journal.json")); !os.IsNotExist(err) {
			t.Fatalf("journal.json exists after blocked merge: %v", err)
		}

		// Subsequent ordinary edit and commit must have exactly one parent.
		putMode(t, dir, "shown/a", "ordinary-edit\n", 0644)
		runLocalCLI(t, dir, "commit", "-m", "ordinary")
		_, parents := commitTreeAndParents(t, dir)
		if !slices.Equal(parents, []string{ours}) {
			t.Fatalf("ordinary commit parents = %v, want single parent [%s]", parents, ours)
		}
	})

	// Part 2: remove obstacle, retry merge, resolve, and verify exactly one two-parent commit with every expected path.
	t.Run("remove_obstacle_retry_and_resolve", func(t *testing.T) {
		dir, ours, theirs := setupBlockedMergeRepo(t)
		putMode(t, dir, "hidden/added", "local-untracked\n", 0644)

		if _, err := tryLocalCLI(t, dir, "merge", "feature"); err == nil {
			t.Fatal("merge unexpectedly succeeded despite untracked collision")
		}
		if _, err := tryLocalCLI(t, dir, "merge", "--continue"); err == nil {
			t.Fatal("merge --continue accepted nonexistent merge")
		}
		if _, err := tryLocalCLI(t, dir, "merge", "--abort"); err == nil {
			t.Fatal("merge --abort accepted nonexistent merge")
		}

		// Remove the colliding untracked file and retry.
		if err := os.Remove(filepath.Join(dir, "hidden/added")); err != nil {
			t.Fatal(err)
		}
		if _, err := tryLocalCLI(t, dir, "merge", "feature"); err == nil {
			t.Fatal("expected conflict on shown/a after removing obstacle")
		}
		if got := get(t, dir, "hidden/added"); got != "incoming\n" {
			t.Fatalf("hidden/added = %q, want incoming", got)
		}
		if got := get(t, dir, "hidden/edit"); got != "new\n" {
			t.Fatalf("hidden/edit = %q, want new", got)
		}
		if _, err := os.Stat(filepath.Join(dir, "hidden/gone")); !os.IsNotExist(err) {
			t.Fatalf("hidden/gone should be deleted: %v", err)
		}

		putMode(t, dir, "shown/a", "resolved\n", 0644)
		runLocalCLI(t, dir, "merge", "--continue")

		w, err := workspace.Find(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer w.Close()
		head, err := w.Head()
		if err != nil {
			t.Fatal(err)
		}
		c, err := w.Store.Commit(head)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(c.Parents, []string{ours, theirs}) {
			t.Fatalf("merge commit parents = %v, want [%s %s]", c.Parents, ours, theirs)
		}
		// Verify first-parent chain has only this single new commit above ours.
		if c.Parents[0] != ours {
			t.Fatalf("expected exactly one commit above ours, got parent %s", c.Parents[0])
		}
		snap, err := w.Store.Snapshot(head)
		if err != nil {
			t.Fatal(err)
		}
		if len(snap) != 3 {
			t.Fatalf("unexpected snapshot paths: %v", snap)
		}
		if _, ok := snap["hidden/gone"]; ok {
			t.Fatal("hidden/gone should not be in merged snapshot")
		}
		for path, want := range map[string]string{
			"shown/a":      "resolved\n",
			"hidden/edit":  "new\n",
			"hidden/added": "incoming\n",
		} {
			f, ok := snap[path]
			if !ok {
				t.Fatalf("missing expected path %s", path)
			}
			o, err := w.Store.Get(f.ID)
			if err != nil {
				t.Fatal(err)
			}
			if string(o.Data) != want {
				t.Fatalf("%s = %q, want %q", path, string(o.Data), want)
			}
		}
		if _, err := os.Stat(filepath.Join(dir, ".crease", "merge.json")); !os.IsNotExist(err) {
			t.Fatalf("merge.json remained: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, ".crease", "journal.json")); !os.IsNotExist(err) {
			t.Fatalf("journal.json remained: %v", err)
		}
	})
}

func TestBlockedMergeMissingRequiredBlob(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "repo")
	runLocalCLI(t, filepath.Dir(dir), "init", dir)
	putMode(t, dir, "shown/a", "base\n", 0644)
	putMode(t, dir, "hidden/edit", "old\n", 0644)
	runLocalCLI(t, dir, "add", ".")
	runLocalCLI(t, dir, "commit", "-m", "base")

	runLocalCLI(t, dir, "switch", "-c", "feature")
	packsDir := filepath.Join(dir, ".crease", "objects", "packs")
	beforePacks := map[string]bool{}
	if entries, err := os.ReadDir(packsDir); err == nil {
		for _, e := range entries {
			beforePacks[e.Name()] = true
		}
	}
	putMode(t, dir, "shown/a", "theirs\n", 0644)
	putMode(t, dir, "hidden/edit", "new\n", 0644)
	putMode(t, dir, "hidden/added", "incoming\n", 0644)
	runLocalCLI(t, dir, "add", ".")
	runLocalCLI(t, dir, "commit", "-m", "feature")

	// Identify the pack files created by feature's commit before switching back.
	featurePacks := []string{}
	entries, err := os.ReadDir(packsDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !beforePacks[e.Name()] {
			featurePacks = append(featurePacks, e.Name())
		}
	}
	if len(featurePacks) == 0 {
		t.Fatal("expected pack files for feature commit")
	}

	runLocalCLI(t, dir, "switch", "main")
	putMode(t, dir, "shown/a", "ours\n", 0644)
	runLocalCLI(t, dir, "commit", "-m", "ours")
	ours := runLocalCLI(t, dir, "rev-parse", "HEAD")

	// Move feature's pack files aside to simulate a missing required object before publication.
	backupDir := t.TempDir()
	for _, name := range featurePacks {
		if err := os.Rename(filepath.Join(packsDir, name), filepath.Join(backupDir, name)); err != nil {
			t.Fatal(err)
		}
	}
	// Remove pack catalog if present so the store re-reads pack indexes cleanly.
	_ = os.Remove(filepath.Join(packsDir, "catalog"))

	if _, err := tryLocalCLI(t, dir, "merge", "feature"); err == nil {
		t.Fatal("merge succeeded despite missing required objects")
	}
	if _, err := tryLocalCLI(t, dir, "merge", "--continue"); err == nil {
		t.Fatal("merge --continue accepted nonexistent merge")
	}
	if _, err := tryLocalCLI(t, dir, "merge", "--abort"); err == nil {
		t.Fatal("merge --abort accepted nonexistent merge")
	}
	if head := runLocalCLI(t, dir, "rev-parse", "HEAD"); head != ours {
		t.Fatalf("HEAD changed: got %s, want %s", head, ours)
	}
	if got := get(t, dir, "shown/a"); got != "ours\n" {
		t.Fatalf("shown/a = %q", got)
	}
	if got := get(t, dir, "hidden/edit"); got != "old\n" {
		t.Fatalf("hidden/edit = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "hidden/added")); !os.IsNotExist(err) {
		t.Fatalf("hidden/added should not exist: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".crease", "merge.json")); !os.IsNotExist(err) {
		t.Fatalf("merge.json exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".crease", "journal.json")); !os.IsNotExist(err) {
		t.Fatalf("journal.json exists: %v", err)
	}

	// Ordinary edit and commit after failed merge must have exactly one parent.
	putMode(t, dir, "shown/a", "ordinary-after-missing-blob\n", 0644)
	runLocalCLI(t, dir, "commit", "-m", "ordinary")
	_, parents := commitTreeAndParents(t, dir)
	if !slices.Equal(parents, []string{ours}) {
		t.Fatalf("ordinary commit parents = %v, want [%s]", parents, ours)
	}
}
