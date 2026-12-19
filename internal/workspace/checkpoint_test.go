package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCheckpointTracksDeletedFilesThroughRecovery(t *testing.T) {
	w := initWorkspace(t)
	write(t, w, "gone", "base")
	write(t, w, "changed", "before")
	write(t, w, "untracked", "mine")
	check(t, w.Add([]string{"gone", "changed"}, w.Root))
	head := commit(t, w, "base")
	write(t, w, "changed", "at checkpoint")
	write(t, w, "new", "added")
	check(t, w.Add([]string{"new"}, w.Root))
	check(t, os.Remove(filepath.Join(w.Root, "gone")))
	cp, err := w.SaveCheckpoint("before agent")
	check(t, err)
	if cp.ID <= 0 || cp.Head != head || cp.Branch != "main" {
		t.Fatalf("invalid checkpoint: %+v", cp)
	}
	check(t, w.Checkout("main", head, false, true, nil))
	write(t, w, "changed", "later")
	if _, err := w.RestoreCheckpoint(cp.ID, false); err == nil {
		t.Fatal("overwrote tracked changes without --force")
	}
	assertFileBytesAndMode(t, w.Root, "changed", "later", 0644)
	stop := errors.New("interrupted")
	w.afterRemove = func() error { return stop }
	if _, err := w.RestoreCheckpoint(cp.ID, true); !errors.Is(err, stop) {
		t.Fatalf("expected interruption, got %v", err)
	}
	w.afterRemove = nil
	check(t, w.Recover())
	check(t, w.Ready())
	got, err := w.Head()
	check(t, err)
	if got != head {
		t.Fatalf("changed HEAD to %q", got)
	}
	assertFileBytesAndMode(t, w.Root, "changed", "at checkpoint", 0644)
	assertFileBytesAndMode(t, w.Root, "new", "added", 0644)
	assertFileBytesAndMode(t, w.Root, "untracked", "mine", 0644)
	if _, err := os.Stat(filepath.Join(w.Root, "gone")); !os.IsNotExist(err) {
		t.Fatalf("deletion lost: %v", err)
	}
	tracked, err := w.Tracked()
	check(t, err)
	if !slices.Equal(tracked, []string{"changed", "gone", "new"}) {
		t.Fatalf("tracked paths: %q", tracked)
	}
}

func TestCheckpointGuardsUntrackedAndSparse(t *testing.T) {
	w := initWorkspace(t)
	write(t, w, "a/file", "orig")
	write(t, w, "b/file", "invisible")
	check(t, w.Add([]string{"."}, w.Root))
	head := commit(t, w, "base")
	check(t, w.SetSparse([]string{"a"}))
	write(t, w, "a/file", "checkpoint")
	cp, err := w.SaveCheckpoint("scoped")
	check(t, err)
	check(t, w.Untrack("a/file"))
	write(t, w, "a/file", "mine")
	if _, err := w.RestoreCheckpoint(cp.ID, true); err == nil || !strings.Contains(err.Error(), "untracked") {
		t.Fatalf("untracked collision: %v", err)
	}
	check(t, w.Ready())
	assertFileBytesAndMode(t, w.Root, "a/file", "mine", 0644)
	check(t, w.Add([]string{"a/file"}, w.Root))
	check(t, w.Checkout("main", head, false, true, nil))
	if _, err := w.RestoreCheckpoint(cp.ID, true); err == nil || !strings.Contains(err.Error(), "sparse") {
		t.Fatalf("sparse selection changed: %v", err)
	}
	check(t, w.SetSparse([]string{"a"}))
	_, err = w.RestoreCheckpoint(cp.ID, false)
	check(t, err)
	assertFileBytesAndMode(t, w.Root, "a/file", "checkpoint", 0644)
	if _, err := os.Stat(filepath.Join(w.Root, "b/file")); !os.IsNotExist(err) {
		t.Fatalf("unexpected hidden path: %v", err)
	}
	snap, err := w.Snapshot()
	check(t, err)
	if snap["b/file"].ID == "" {
		t.Fatal("hidden file dropped from tree")
	}
}

func TestCheckpointGuardsBranchHeadMerge(t *testing.T) {
	w, ours, theirs, pendingID, _ := setupDivergentSparseWorkspace(t)
	cp, err := w.SaveCheckpoint("")
	check(t, err)
	check(t, w.CreateBranch("other"))
	check(t, w.Switch("other"))
	if _, err := w.RestoreCheckpoint(cp.ID, true); err == nil {
		t.Fatal("checkpoint restored on other branch with same commit")
	}
	check(t, w.Switch("main"))
	check(t, w.BeginMerge(MergeState{Branch: "main", Head: ours, Other: theirs, Pending: pendingID, Ref: "feature"}))
	if _, err := w.SaveCheckpoint(""); err == nil {
		t.Fatal("saved checkpoint during merge")
	}
	if _, err := w.RestoreCheckpoint(cp.ID, true); err == nil {
		t.Fatal("restored checkpoint during merge")
	}
	check(t, w.ClearMerge())
	write(t, w, "shown/a", "changed")
	commit(t, w, "moved")
	if _, err := w.RestoreCheckpoint(cp.ID, true); err == nil {
		t.Fatal("checkpoint restored after HEAD moved")
	}
	assertFileBytesAndMode(t, w.Root, "shown/a", "changed", 0644)
}

func TestCheckpointUntrackAndMissingCollision(t *testing.T) {
	w := initWorkspace(t)
	write(t, w, "keep", "local")
	write(t, w, "gone", "tracked")
	check(t, w.Add([]string{"."}, w.Root))
	commit(t, w, "base")
	check(t, w.Untrack("keep"))
	check(t, os.Remove(filepath.Join(w.Root, "gone")))
	cp, err := w.SaveCheckpoint("removed")
	check(t, err)
	check(t, w.Untrack("gone"))
	write(t, w, "gone", "new untracked")
	if _, err := w.RestoreCheckpoint(cp.ID, true); err == nil || !strings.Contains(err.Error(), "untracked") {
		t.Fatalf("expected missing path collision, got %v", err)
	}
	check(t, w.Ready())
	assertFileBytesAndMode(t, w.Root, "gone", "new untracked", 0644)
	check(t, os.Remove(filepath.Join(w.Root, "gone")))
	_, err = w.RestoreCheckpoint(cp.ID, true)
	check(t, err)
	assertFileBytesAndMode(t, w.Root, "keep", "local", 0644)
	tracked, err := w.Tracked()
	check(t, err)
	if !slices.Equal(tracked, []string{"gone"}) {
		t.Fatalf("tracked paths: %q", tracked)
	}
}

func TestCheckpointSaveFlushFailure(t *testing.T) {
	w := initWorkspace(t)
	write(t, w, "a", "pending")
	check(t, w.Add([]string{"a"}, w.Root))
	check(t, os.MkdirAll(w.Store.Dir, 0700))
	packs := filepath.Join(w.Store.Dir, "packs")
	check(t, os.WriteFile(packs, []byte("not a directory"), 0600))
	if _, err := w.SaveCheckpoint("must fail"); err == nil {
		t.Fatal("published an undurable checkpoint")
	}
	list, err := w.Checkpoints()
	check(t, err)
	if len(list) != 0 {
		t.Fatalf("failed checkpoint published: %+v", list)
	}
	check(t, os.Remove(packs))
	_, err = w.SaveCheckpoint("retry")
	check(t, err)
}

func TestCheckpointPreservesPathsAddedAfterSave(t *testing.T) {
	w := initWorkspace(t)
	write(t, w, "existing", "original")
	check(t, w.Add([]string{"existing"}, w.Root))
	commit(t, w, "base")
	check(t, w.Untrack("existing"))
	write(t, w, "draft", "untracked before checkpoint")
	cp, err := w.SaveCheckpoint("before add")
	check(t, err)
	check(t, w.Add([]string{"existing"}, w.Root))
	// Re-adding existing makes the workspace clean. Even a non-forced
	// restore must leave the originally untracked file on disk.
	_, err = w.RestoreCheckpoint(cp.ID, false)
	check(t, err)
	assertFileBytesAndMode(t, w.Root, "existing", "original", 0644)
	write(t, w, "later", "new")
	check(t, w.Add([]string{"."}, w.Root))
	stop := errors.New("interrupted")
	w.afterJournal = func() error { return stop }
	if _, err := w.RestoreCheckpoint(cp.ID, true); !errors.Is(err, stop) {
		t.Fatalf("expected interruption: %v", err)
	}
	w.afterJournal = nil
	check(t, w.Recover())
	tracked, err := w.Tracked()
	check(t, err)
	if len(tracked) != 0 {
		t.Fatalf("unexpected tracked paths: %v", tracked)
	}
	assertFileBytesAndMode(t, w.Root, "draft", "untracked before checkpoint", 0644)
	assertFileBytesAndMode(t, w.Root, "later", "new", 0644)
	assertFileBytesAndMode(t, w.Root, "existing", "original", 0644)
}
