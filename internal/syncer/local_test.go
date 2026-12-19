package syncer

import (
	"path/filepath"
	"strings"
	"testing"

	"crease/internal/model"
	"crease/internal/objectstore"
)

func TestLocalCopyOnlyReachableAndCollectCompleteHistory(t *testing.T) {
	store := func() objectstore.Store { return objectstore.New(filepath.Join(t.TempDir(), "objects")) }
	main, worker := store(), store()
	blob := func(s objectstore.Store, data string) string {
		t.Helper()
		id, err := s.Put(model.Object{Type: "blob", Data: []byte(data)})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	commit := func(s objectstore.Store, files objectstore.Snapshot, parents ...string) string {
		t.Helper()
		root, err := s.WriteTree(files)
		if err != nil {
			t.Fatal(err)
		}
		return putCommit(t, s, root, parents, "local")
	}
	localOnly := blob(main, "checkpoint")
	files := objectstore.Snapshot{
		"public":   {ID: blob(main, "base"), Mode: "file"},
		"deferred": {ID: strings.Repeat("a", 64), Mode: "file"},
	}
	base := commit(main, files)
	if err := SeedWorktree(store(), main, base, nil); err == nil {
		t.Fatal("missing selected content accepted")
	}
	if err := SeedWorktree(worker, main, base, []string{"public"}); err != nil {
		t.Fatal(err)
	}
	if worker.Exists(localOnly) || !worker.Has(files["public"].ID) {
		t.Fatal("unexpected worktree contents")
	}
	files["public"] = objectstore.File{ID: blob(worker, "first edit"), Mode: "file"}
	edit := files["public"].ID
	first := commit(worker, files, base)
	delete(files, "public")
	head := commit(worker, files, first)
	if err := CollectWorktree(main, worker, head, base); err != nil {
		t.Fatal(err)
	}
	if !main.Has(head) || !main.Has(edit) || !main.Has(first) {
		t.Fatal("incomplete commit history")
	}
	files["bad"] = objectstore.File{ID: strings.Repeat("b", 64), Mode: "file"}
	bad := commit(worker, files, head)
	if err := CollectWorktree(main, worker, bad, base); err == nil {
		t.Fatal("new missing content accepted")
	}
}
