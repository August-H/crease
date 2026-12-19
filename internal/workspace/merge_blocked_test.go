package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"crease/internal/model"
	"crease/internal/objectstore"
)

func readFileText(t *testing.T, root, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestStartMergePreflightRejectsUntrackedCollisionAndMissingBlob(t *testing.T) {
	t.Run("untracked_collision", func(t *testing.T) {
		w, ours, theirs, pendingID, root := setupDivergentSparseWorkspace(t)
		write(t, w, "hidden/added", "local-untracked\n")

		err := w.StartMerge(MergeState{
			Branch:  "main",
			Head:    ours,
			Other:   theirs,
			Ref:     "feature",
			Pending: pendingID,
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "untracked") {
			t.Fatalf("expected untracked collision error, got %v", err)
		}

		// Verify HEAD, working tree, merge.json, journal.json are untouched.
		head, err := w.Head()
		check(t, err)
		if head != ours {
			t.Fatalf("HEAD = %s, want %s", head, ours)
		}
		if got := readFileText(t, root, "hidden/added"); got != "local-untracked\n" {
			t.Fatalf("hidden/added = %q", got)
		}
		if got := readFileText(t, root, "hidden/edit"); got != "old\n" {
			t.Fatalf("hidden/edit = %q", got)
		}
		if got := readFileText(t, root, "hidden/gone"); got != "old\n" {
			t.Fatalf("hidden/gone = %q", got)
		}
		if got := readFileText(t, root, "shown/a"); got != "ours\n" {
			t.Fatalf("shown/a = %q", got)
		}
		if _, err := os.Stat(filepath.Join(root, ".crease", "merge.json")); !os.IsNotExist(err) {
			t.Fatalf("merge.json should not exist: %v", err)
		}
		if _, err := os.Stat(filepath.Join(root, ".crease", "journal.json")); !os.IsNotExist(err) {
			t.Fatalf("journal.json should not exist: %v", err)
		}
		if err := w.AbortMerge(); err == nil {
			t.Fatal("AbortMerge accepted nonexistent merge")
		}
		if pending, err := w.MergeState(); err != nil || pending != nil {
			t.Fatalf("unexpected pending merge: %v %v", pending, err)
		}

		// Remove obstacle, retry StartMerge, resolve, and commit.
		check(t, os.Remove(filepath.Join(root, "hidden/added")))
		check(t, w.StartMerge(MergeState{
			Branch:  "main",
			Head:    ours,
			Other:   theirs,
			Ref:     "feature",
			Pending: pendingID,
		}, nil))
		write(t, w, "shown/a", "resolved\n")
		write(t, w, "hidden/conflict", "resolved-hidden\n")
		id, err := w.Commit("Merge feature", "tester", nil)
		check(t, err)
		c, err := w.Store.Commit(id)
		check(t, err)
		if !slices.Equal(c.Parents, []string{ours, theirs}) {
			t.Fatalf("parents = %v, want [%s %s]", c.Parents, ours, theirs)
		}
		snap, err := w.Store.Snapshot(id)
		check(t, err)
		if _, ok := snap["hidden/gone"]; ok {
			t.Fatal("hidden/gone should be deleted")
		}
		for _, want := range []struct{ p, body string }{
			{"shown/a", "resolved\n"},
			{"hidden/conflict", "resolved-hidden\n"},
			{"hidden/edit", "new\n"},
			{"hidden/added", "incoming\n"},
		} {
			f, ok := snap[want.p]
			if !ok {
				t.Fatalf("missing %s", want.p)
			}
			o, err := w.Store.Get(f.ID)
			check(t, err)
			if string(o.Data) != want.body {
				t.Fatalf("%s = %q, want %q", want.p, string(o.Data), want.body)
			}
		}
	})

	t.Run("missing_required_blob_before_publication", func(t *testing.T) {
		w, ours, theirs, _, root := setupDivergentSparseWorkspace(t)
		left, err := w.Store.Snapshot(ours)
		check(t, err)
		right, err := w.Store.Snapshot(theirs)
		check(t, err)

		// Build a pending commit whose tree references a nonexistent blob ID.
		missingBlob := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		merged := objectstore.Snapshot{
			"shown/a":         left["shown/a"],
			"hidden/conflict": left["hidden/conflict"],
			"hidden/edit":     right["hidden/edit"],
			"hidden/added":    {ID: missingBlob, Mode: "file"},
		}
		tree, err := w.Store.WriteTree(merged)
		check(t, err)
		pendingWithMissingBlob, err := w.Store.PutJSON("commit", model.Commit{
			Tree:    tree,
			Parents: []string{ours, theirs},
			Author:  "tester",
			Time:    time.Now().UTC().Format(time.RFC3339Nano),
			Message: "Pending merge with missing blob",
		})
		check(t, err)
		check(t, w.Store.Flush())

		err = w.StartMerge(MergeState{
			Branch:  "main",
			Head:    ours,
			Other:   theirs,
			Ref:     "feature",
			Pending: pendingWithMissingBlob,
		}, nil)
		if err == nil {
			t.Fatal("StartMerge succeeded despite missing required blob")
		}
		head, err := w.Head()
		check(t, err)
		if head != ours {
			t.Fatalf("HEAD = %s, want %s", head, ours)
		}
		if got := readFileText(t, root, "hidden/edit"); got != "old\n" {
			t.Fatalf("hidden/edit = %q", got)
		}
		if got := readFileText(t, root, "hidden/gone"); got != "old\n" {
			t.Fatalf("hidden/gone = %q", got)
		}
		if _, err := os.Stat(filepath.Join(root, "hidden/added")); !os.IsNotExist(err) {
			t.Fatalf("hidden/added should not exist: %v", err)
		}
		if _, err := os.Stat(filepath.Join(root, ".crease", "merge.json")); !os.IsNotExist(err) {
			t.Fatalf("merge.json should not exist: %v", err)
		}
		if _, err := os.Stat(filepath.Join(root, ".crease", "journal.json")); !os.IsNotExist(err) {
			t.Fatalf("journal.json should not exist: %v", err)
		}
		if err := w.AbortMerge(); err == nil {
			t.Fatal("AbortMerge accepted nonexistent merge")
		}

		// Subsequent ordinary edit and commit must have exactly one parent.
		write(t, w, "shown/a", "ordinary\n")
		ordID, err := w.Commit("ordinary commit", "tester", nil)
		check(t, err)
		ordCommit, err := w.Store.Commit(ordID)
		check(t, err)
		if !slices.Equal(ordCommit.Parents, []string{ours}) {
			t.Fatalf("ordinary commit parents = %v, want [%s]", ordCommit.Parents, ours)
		}
	})
}

func TestStartMergeInterruptedRecoveryResolveAndAbort(t *testing.T) {
	injectors := []struct {
		name  string
		setup func(w *Workspace)
	}{
		{
			name: "after_journal_publication",
			setup: func(w *Workspace) {
				w.afterJournal = func() error { return errors.New("injected crash after journal") }
			},
		},
		{
			name: "mid_apply_after_first_write",
			setup: func(w *Workspace) {
				w.afterWrite = func(p string) error { return errors.New("injected crash after writing " + p) }
			},
		},
		{
			name: "after_merge_json_before_remove_journal",
			setup: func(w *Workspace) {
				w.beforeRemoveJournal = func() error { return errors.New("injected crash before journal removal") }
			},
		},
	}

	modes := []struct {
		name   string
		sparse []string
		sel    []string
	}{
		{name: "full", sparse: nil, sel: nil},
		{name: "sparse", sparse: []string{"shown"}, sel: []string{"shown", "hidden/conflict"}},
	}

	for _, mode := range modes {
		for _, inj := range injectors {
			for _, outcome := range []string{"resolve", "abort"} {
				name := mode.name + "/" + inj.name + "/" + outcome
				t.Run(name, func(t *testing.T) {
					w, ours, theirs, pendingID, root := setupDivergentSparseWorkspace(t)
					if len(mode.sparse) > 0 {
						check(t, w.SetSparse(mode.sparse))
					}

					inj.setup(w)
					err := w.StartMerge(MergeState{
						Branch:  "main",
						Head:    ours,
						Other:   theirs,
						Ref:     "feature",
						Pending: pendingID,
						Sparse:  mode.sparse,
					}, mode.sel)
					if err == nil {
						t.Fatal("expected injected interruption error")
					}

					// Reopen workspace after crash.
					w.Close()
					w, err = Find(root)
					check(t, err)
					defer w.Close()

					if w.Ready() == nil {
						t.Fatal("interrupted merge journal not detected on reopen")
					}
					if _, err := w.Commit("blocked", "tester", nil); err == nil {
						t.Fatal("Commit succeeded before recovery")
					}
					if err := w.AbortMerge(); err == nil {
						t.Fatal("AbortMerge succeeded before recovery")
					}

					// Protect intervening user edits during recovery.
					guardPath := "shown/a"
					origGuard := readFileText(t, root, guardPath)
					write(t, w, guardPath, "intervening-user-edit\n")
					if err := w.Recover(); err == nil || !strings.Contains(err.Error(), "changed after interruption") {
						t.Fatalf("Recover did not protect intervening edit: %v", err)
					}
					if got := readFileText(t, root, guardPath); got != "intervening-user-edit\n" {
						t.Fatalf("intervening edit was overwritten: got %q", got)
					}
					// Restore the pre-interruption content and recover.
					write(t, w, guardPath, origGuard)
					check(t, w.Recover())
					check(t, w.Ready())

					// Merge context must survive recovery with zero gap.
					m, err := w.MergeState()
					check(t, err)
					if m == nil {
						t.Fatal("merge context lost after journal recovery")
					}
					if m.Head != ours || m.Other != theirs || m.Pending != pendingID {
						t.Fatalf("unexpected recovered merge state: %+v", m)
					}

					if outcome == "resolve" {
						write(t, w, "shown/a", "resolved\n")
						write(t, w, "hidden/conflict", "resolved-hidden\n")
						id, err := w.Commit("Merge feature", "tester", nil)
						check(t, err)

						c, err := w.Store.Commit(id)
						check(t, err)
						if !slices.Equal(c.Parents, []string{ours, theirs}) {
							t.Fatalf("parents = %v, want [%s %s]", c.Parents, ours, theirs)
						}
						snap, err := w.Store.Snapshot(id)
						check(t, err)
						if _, ok := snap["hidden/gone"]; ok {
							t.Fatal("hidden/gone deletion lost after recovery")
						}
						for _, want := range []struct{ p, body string }{
							{"shown/a", "resolved\n"},
							{"hidden/conflict", "resolved-hidden\n"},
							{"hidden/edit", "new\n"},
							{"hidden/added", "incoming\n"},
						} {
							f, ok := snap[want.p]
							if !ok {
								t.Fatalf("missing %s after recovery", want.p)
							}
							o, err := w.Store.Get(f.ID)
							check(t, err)
							if string(o.Data) != want.body {
								t.Fatalf("%s = %q, want %q", want.p, string(o.Data), want.body)
							}
						}
						if !slices.Equal(w.Sparse(), mode.sparse) {
							t.Fatalf("sparse = %v, want %v", w.Sparse(), mode.sparse)
						}
						if pending, err := w.MergeState(); err != nil || pending != nil {
							t.Fatalf("merge state remained after resolution: %v %v", pending, err)
						}
					} else {
						check(t, w.AbortMerge())
						head, err := w.Head()
						check(t, err)
						if head != ours {
							t.Fatalf("HEAD after abort = %s, want %s", head, ours)
						}
						if got := readFileText(t, root, "shown/a"); got != "ours\n" {
							t.Fatalf("shown/a after abort = %q", got)
						}
						if len(mode.sparse) == 0 {
							if got := readFileText(t, root, "hidden/edit"); got != "old\n" {
								t.Fatalf("hidden/edit after abort = %q", got)
							}
							if got := readFileText(t, root, "hidden/gone"); got != "old\n" {
								t.Fatalf("hidden/gone after abort = %q", got)
							}
							if _, err := os.Stat(filepath.Join(root, "hidden/added")); !os.IsNotExist(err) {
								t.Fatalf("hidden/added remained after abort: %v", err)
							}
						} else {
							if _, err := os.Stat(filepath.Join(root, "hidden")); !os.IsNotExist(err) {
								t.Fatalf("hidden dir remained after sparse abort: %v", err)
							}
						}
						if !slices.Equal(w.Sparse(), mode.sparse) {
							t.Fatalf("sparse after abort = %v, want %v", w.Sparse(), mode.sparse)
						}
						if pending, err := w.MergeState(); err != nil || pending != nil {
							t.Fatalf("merge state remained after abort: %v %v", pending, err)
						}
						if _, err := os.Stat(filepath.Join(root, ".crease", "journal.json")); !os.IsNotExist(err) {
							t.Fatalf("journal.json remained after abort: %v", err)
						}
					}
				})
			}
		}
	}
}
