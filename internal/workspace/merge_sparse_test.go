package workspace

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"crease/internal/model"
	"crease/internal/objectstore"
)

func setupDivergentSparseWorkspace(t *testing.T) (*Workspace, string, string, string, string) {
	t.Helper()
	w := initWorkspace(t)
	write(t, w, "shown/a", "base\n")
	write(t, w, "hidden/edit", "old\n")
	write(t, w, "hidden/gone", "old\n")
	write(t, w, "hidden/conflict", "base-hidden\n")
	check(t, w.Add([]string{"."}, w.Root))
	commit(t, w, "base")

	check(t, w.CreateBranch("feature"))
	check(t, w.Switch("feature"))
	write(t, w, "shown/a", "theirs\n")
	write(t, w, "hidden/edit", "new\n")
	write(t, w, "hidden/added", "incoming\n")
	write(t, w, "hidden/conflict", "theirs-hidden\n")
	check(t, os.Remove(filepath.Join(w.Root, "hidden/gone")))
	check(t, w.Add([]string{"."}, w.Root))
	theirs := commit(t, w, "feature")

	check(t, w.Switch("main"))
	write(t, w, "shown/a", "ours\n")
	write(t, w, "hidden/conflict", "ours-hidden\n")
	ours := commit(t, w, "ours")

	// Build pending merge commit representing clean incoming changes + left's conflicts.
	left, err := w.Store.Snapshot(ours)
	check(t, err)
	right, err := w.Store.Snapshot(theirs)
	check(t, err)
	merged := objectstore.Snapshot{
		"shown/a":         left["shown/a"],
		"hidden/conflict": left["hidden/conflict"],
		"hidden/edit":     right["hidden/edit"],
		"hidden/added":    right["hidden/added"],
	}
	tree, err := w.Store.WriteTree(merged)
	check(t, err)
	pendingID, err := w.Store.PutJSON("commit", model.Commit{
		Tree:    tree,
		Parents: []string{ours, theirs},
		Author:  "tester",
		Time:    time.Now().UTC().Format(time.RFC3339Nano),
		Message: "Pending merge of feature",
	})
	check(t, err)
	check(t, w.Store.Flush())
	return w, ours, theirs, pendingID, w.Root
}

func TestSparseMergeReopenAndJournalRecovery(t *testing.T) {
	w, ours, theirs, pendingID, root := setupDivergentSparseWorkspace(t)
	check(t, w.SetSparse([]string{"shown"}))

	// Begin pending merge with conflict outside original selection ("hidden/conflict").
	selected := []string{"shown", "hidden/conflict"}
	check(t, w.BeginMerge(MergeState{
		Branch:  "main",
		Head:    ours,
		Other:   theirs,
		Ref:     "feature",
		Pending: pendingID,
		Sparse:  []string{"shown"},
	}))

	// Simulate an interrupted checkout right after journal publication.
	fromSnap, err := w.Store.Snapshot(ours)
	check(t, err)
	fullSnap, err := w.Store.Snapshot(pendingID)
	check(t, err)
	j := Journal{
		From:   visible(fromSnap, []string{"shown"}),
		To:     visible(fullSnap, selected),
		Full:   fullSnap,
		Branch: "main",
		Head:   pendingID,
		Move:   false,
		Sparse: selected,
	}
	jb, err := json.Marshal(j)
	check(t, err)
	check(t, objectstore.Atomic(filepath.Join(root, ".crease", "journal.json"), jb, 0600))

	// Close and reopen workspace before recovery/resolution.
	w.Close()
	w, err = Find(root)
	check(t, err)
	defer w.Close()

	if w.Ready() == nil {
		t.Fatal("interrupted merge checkout journal not detected after reopen")
	}
	check(t, w.Recover())
	check(t, w.Ready())

	// Close and reopen again before resolving.
	w.Close()
	w, err = Find(root)
	check(t, err)
	defer w.Close()

	write(t, w, "shown/a", "resolved-shown\n")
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
		t.Fatal("hidden/gone deletion lost")
	}
	for _, want := range []struct{ path, body string }{
		{"shown/a", "resolved-shown\n"},
		{"hidden/conflict", "resolved-hidden\n"},
		{"hidden/edit", "new\n"},
		{"hidden/added", "incoming\n"},
	} {
		f, ok := snap[want.path]
		if !ok {
			t.Fatalf("missing path %s in merge commit", want.path)
		}
		o, err := w.Store.Get(f.ID)
		check(t, err)
		if string(o.Data) != want.body {
			t.Fatalf("%s = %q, want %q", want.path, string(o.Data), want.body)
		}
	}
	if !slices.Equal(w.Sparse(), []string{"shown"}) {
		t.Fatalf("sparse = %v, want [shown]", w.Sparse())
	}
	if _, err := os.Stat(filepath.Join(root, "hidden/conflict")); !os.IsNotExist(err) {
		t.Fatalf("hidden/conflict remained materialized after sparse restoration: %v", err)
	}
	if pending, err := w.MergeState(); err != nil || pending != nil {
		t.Fatalf("pending merge remained: state=%v err=%v", pending, err)
	}
}

func TestPostCommitSparseRestoreJournalRecoveryClearsMerge(t *testing.T) {
	w, ours, theirs, pendingID, root := setupDivergentSparseWorkspace(t)
	check(t, w.SetSparse([]string{"shown"}))
	selected := []string{"shown", "hidden/conflict"}
	check(t, w.BeginMerge(MergeState{
		Branch:  "main",
		Head:    ours,
		Other:   theirs,
		Ref:     "feature",
		Pending: pendingID,
		Sparse:  []string{"shown"},
	}))
	check(t, w.Checkout("main", pendingID, false, false, selected))

	// Commit normally, then simulate a crash after tx.Commit() during sparse restore
	// by recreating merge.json + sparse-restore journal.json + expanded sparse state.
	write(t, w, "shown/a", "resolved\n")
	write(t, w, "hidden/conflict", "resolved-hidden\n")
	mergeHead, err := w.Commit("Merge feature", "tester", nil)
	check(t, err)

	// Re-establish the exact pre-recovery post-commit state.
	check(t, w.SetSparse(selected))
	mergeBytes, err := json.Marshal(MergeState{
		Branch:  "main",
		Head:    ours,
		Other:   theirs,
		Ref:     "feature",
		Pending: pendingID,
		Sparse:  []string{"shown"},
	})
	check(t, err)
	check(t, objectstore.Atomic(filepath.Join(root, ".crease", "merge.json"), mergeBytes, 0600))
	fullSnap, err := w.Store.Snapshot(mergeHead)
	check(t, err)
	j := Journal{
		From:   visible(fullSnap, selected),
		To:     visible(fullSnap, []string{"shown"}),
		Full:   fullSnap,
		Branch: "main",
		Head:   mergeHead,
		Move:   false,
		Sparse: []string{"shown"},
	}
	jb, err := json.Marshal(j)
	check(t, err)
	check(t, objectstore.Atomic(filepath.Join(root, ".crease", "journal.json"), jb, 0600))

	w.Close()
	w, err = Find(root)
	check(t, err)
	defer w.Close()

	if w.Ready() == nil {
		t.Fatal("expected pending journal")
	}
	check(t, w.Recover())
	check(t, w.Ready())

	if !slices.Equal(w.Sparse(), []string{"shown"}) {
		t.Fatalf("sparse after recovery = %v, want [shown]", w.Sparse())
	}
	if _, err := os.Stat(filepath.Join(root, "hidden/conflict")); !os.IsNotExist(err) {
		t.Fatalf("hidden/conflict not removed during recovery: %v", err)
	}
	if pending, err := w.MergeState(); err != nil || pending != nil {
		t.Fatalf("merge state not cleared after recovery: state=%v err=%v", pending, err)
	}
}

func TestRejectInvalidPendingMergeStateSafely(t *testing.T) {
	w, ours, theirs, pendingID, root := setupDivergentSparseWorkspace(t)
	check(t, w.SetSparse([]string{"shown"}))

	blobID, err := w.Store.Put(model.Object{Type: "blob", Data: []byte("not-a-commit")})
	check(t, err)
	wrongParentCommit, err := w.Store.PutJSON("commit", model.Commit{
		Tree:    func() string { c, _ := w.Store.Commit(ours); return c.Tree }(),
		Parents: []string{ours},
		Author:  "tester",
		Time:    time.Now().UTC().Format(time.RFC3339Nano),
		Message: "single parent",
	})
	check(t, err)
	check(t, w.Store.Flush())

	mergeFile := filepath.Join(root, ".crease", "merge.json")

	mustJSON := func(m MergeState) []byte {
		b, err := json.Marshal(m)
		check(t, err)
		return b
	}

	invalidPayloads := []struct {
		name string
		data []byte
	}{
		{"malformed_json", []byte("{not-json")},
		{"missing_pending", mustJSON(MergeState{Branch: "main", Head: ours, Other: theirs, Ref: "feature", Sparse: []string{"shown"}})},
		{"invalid_pending_id", mustJSON(MergeState{Branch: "main", Head: ours, Other: theirs, Ref: "feature", Pending: "not-a-sha", Sparse: []string{"shown"}})},
		{"missing_pending_object", mustJSON(MergeState{Branch: "main", Head: ours, Other: theirs, Ref: "feature", Pending: "0000000000000000000000000000000000000000000000000000000000000000", Sparse: []string{"shown"}})},
		{"pending_not_commit", mustJSON(MergeState{Branch: "main", Head: ours, Other: theirs, Ref: "feature", Pending: blobID, Sparse: []string{"shown"}})},
		{"pending_wrong_parents", mustJSON(MergeState{Branch: "main", Head: ours, Other: theirs, Ref: "feature", Pending: wrongParentCommit, Sparse: []string{"shown"}})},
		{"invalid_sparse_path", mustJSON(MergeState{Branch: "main", Head: ours, Other: theirs, Ref: "feature", Pending: pendingID, Sparse: []string{"../escape"}})},
		{"invalid_branch", mustJSON(MergeState{Branch: "../bad", Head: ours, Other: theirs, Ref: "feature", Pending: pendingID, Sparse: []string{"shown"}})},
	}

	for _, tc := range invalidPayloads {
		t.Run(tc.name, func(t *testing.T) {
			check(t, os.WriteFile(mergeFile, tc.data, 0600))
			if _, err := w.MergeState(); err == nil {
				t.Fatalf("%s: MergeState accepted invalid pending merge", tc.name)
			}
			if _, err := w.Commit("should fail", "tester", nil); err == nil {
				t.Fatalf("%s: Commit accepted invalid pending merge", tc.name)
			}
			if err := w.AbortMerge(); err == nil {
				t.Fatalf("%s: AbortMerge accepted invalid pending merge", tc.name)
			}
			if _, err := w.Status(); err == nil {
				t.Fatalf("%s: Status accepted invalid pending merge", tc.name)
			}
			head, err := w.Head()
			check(t, err)
			if head != ours {
				t.Fatalf("%s: HEAD mutated to %s, want %s", tc.name, head, ours)
			}
		})
	}

	// Symlink merge.json must also be rejected safely.
	t.Run("symlink_merge_json", func(t *testing.T) {
		check(t, os.Remove(mergeFile))
		target := filepath.Join(t.TempDir(), "real.json")
		check(t, os.WriteFile(target, mustJSON(MergeState{Branch: "main", Head: ours, Other: theirs, Ref: "feature", Pending: pendingID, Sparse: []string{"shown"}}), 0600))
		check(t, os.Symlink(target, mergeFile))
		if _, err := w.MergeState(); err == nil {
			t.Fatal("MergeState followed symlink")
		}
		check(t, os.Remove(mergeFile))
	})

	// Valid merge.json with mismatched branch or moved HEAD must be rejected by Commit, AbortMerge, Snapshot, Status.
	t.Run("mismatched_branch_and_head", func(t *testing.T) {
		check(t, os.WriteFile(mergeFile, mustJSON(MergeState{Branch: "feature", Head: ours, Other: theirs, Ref: "feature", Pending: pendingID, Sparse: []string{"shown"}}), 0600))
		if _, err := w.Commit("should fail", "tester", nil); err == nil {
			t.Fatal("Commit accepted merge for different branch")
		}
		if err := w.AbortMerge(); err == nil {
			t.Fatal("AbortMerge accepted merge for different branch")
		}
		if _, err := w.Snapshot(); err == nil {
			t.Fatal("Snapshot accepted merge for different branch")
		}

		// Valid pending commit whose Head != current HEAD (ours != theirs on main).
		check(t, os.WriteFile(mergeFile, mustJSON(MergeState{Branch: "main", Head: theirs, Other: ours, Ref: "feature", Pending: func() string {
			c, err := w.Store.Commit(pendingID)
			check(t, err)
			id, err := w.Store.PutJSON("commit", model.Commit{
				Tree:    c.Tree,
				Parents: []string{theirs, ours},
				Author:  "tester",
				Time:    time.Now().UTC().Format(time.RFC3339Nano),
				Message: "swapped",
			})
			check(t, err)
			check(t, w.Store.Flush())
			return id
		}(), Sparse: []string{"shown"}}), 0600))
		if _, err := w.Commit("should fail", "tester", nil); err == nil {
			t.Fatal("Commit accepted moved branch during merge")
		}
		if err := w.AbortMerge(); err == nil {
			t.Fatal("AbortMerge accepted moved branch during merge")
		}
		check(t, os.Remove(mergeFile))
	})
}
