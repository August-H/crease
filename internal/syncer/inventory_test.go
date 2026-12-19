package syncer

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"crease/internal/model"
	"crease/internal/objectstore"
)

func putCommit(t *testing.T, s objectstore.Store, tree string, parents []string, msg string) string {
	t.Helper()
	id, err := s.PutJSON("commit", model.Commit{
		Tree:    tree,
		Parents: parents,
		Author:  "tester",
		Time:    time.Now().UTC().Format(time.RFC3339Nano),
		Message: msg,
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestInventoryMultiRootDeduplication(t *testing.T) {
	store := objectstore.New(filepath.Join(t.TempDir(), "objects"))
	b1, err := store.Put(model.Object{Type: "blob", Data: []byte("base\n")})
	if err != nil {
		t.Fatal(err)
	}
	t1, err := store.WriteTree(objectstore.Snapshot{"a": {ID: b1, Mode: "file"}})
	if err != nil {
		t.Fatal(err)
	}
	c1 := putCommit(t, store, t1, nil, "base")

	b2, err := store.Put(model.Object{Type: "blob", Data: []byte("side\n")})
	if err != nil {
		t.Fatal(err)
	}
	t2, err := store.WriteTree(objectstore.Snapshot{
		"a": {ID: b1, Mode: "file"},
		"b": {ID: b2, Mode: "file"},
	})
	if err != nil {
		t.Fatal(err)
	}
	c2 := putCommit(t, store, t2, []string{c1}, "side")
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}

	entries, err := InventoryRoots(store, []InventoryRoot{
		{Name: "main", Head: c1},
		{Name: "side", Head: c2},
		{Name: "unborn", Head: ""},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 6 {
		t.Fatalf("expected 6 unique objects, got %d: %+v", len(entries), entries)
	}
	byID := map[string]InventoryEntry{}
	for i, en := range entries {
		if i > 0 && entries[i-1].ID >= en.ID {
			t.Fatalf("entries not strictly sorted and unique: %+v", entries)
		}
		byID[en.ID] = en
	}
	wantKinds := map[string]string{
		c1: "commit", t1: "tree", b1: "blob",
		c2: "commit", t2: "tree", b2: "blob",
	}
	for id, want := range wantKinds {
		if got := byID[id].Kind; got != want {
			t.Fatalf("object %s kind = %q, want %q", id, got, want)
		}
	}
	if byID[c2].Root != "side" || byID[t2].Root != "side" || byID[b2].Root != "side" {
		t.Fatalf("side-only objects should attribute root side: %+v", byID)
	}

	ids, err := Inventory(store, c1, c2)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 6 {
		t.Fatalf("Inventory multi-head count = %d, want 6", len(ids))
	}

	many := make([]InventoryRoot, 100)
	for i := range many {
		many[i] = InventoryRoot{Name: "b", Head: c2}
	}
	dedup, err := InventoryRoots(store, many)
	if err != nil {
		t.Fatal(err)
	}
	if len(dedup) != len(entries) {
		t.Fatalf("100 duplicate roots produced %d entries, want %d", len(dedup), len(entries))
	}

	empty, err := InventoryRoots(store, []InventoryRoot{{Name: "main", Head: ""}})
	if err != nil {
		t.Fatal(err)
	}
	if len(empty) != 0 {
		t.Fatalf("empty root returned %d entries", len(empty))
	}
}

func TestInventoryRequiredMetadataVsLazyBlobs(t *testing.T) {
	store := objectstore.New(filepath.Join(t.TempDir(), "objects"))
	missingBlob := strings.Repeat("a", 64)
	t1, err := store.WriteTree(objectstore.Snapshot{"lazy": {ID: missingBlob, Mode: "file"}})
	if err != nil {
		t.Fatal(err)
	}
	c1 := putCommit(t, store, t1, nil, "lazy commit")
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}

	entries, err := InventoryRoots(store, []InventoryRoot{{Name: "main", Head: c1}})
	if err != nil {
		t.Fatalf("missing blob should be allowed during inventory: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("expected 3 entries (commit, tree, deferred blob), got %d", len(entries))
	}

	missingCommit := strings.Repeat("b", 64)
	if _, err := InventoryRoots(store, []InventoryRoot{
		{Name: "main", Head: c1},
		{Name: "side", Head: missingCommit},
	}); err == nil || !strings.Contains(err.Error(), "branch side") || !strings.Contains(err.Error(), missingCommit) {
		t.Fatalf("expected missing commit error with branch and object context, got: %v", err)
	}

	missingTree := strings.Repeat("c", 64)
	c2 := putCommit(t, store, missingTree, []string{c1}, "dangling tree")
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	if _, err := InventoryRoots(store, []InventoryRoot{
		{Name: "main", Head: c1},
		{Name: "side", Head: c2},
	}); err == nil || !strings.Contains(err.Error(), "branch side") || !strings.Contains(err.Error(), "tree") || !strings.Contains(err.Error(), missingTree) {
		t.Fatalf("expected missing tree error with branch and object context, got: %v", err)
	}
}

func TestInventoryGraphLimitsAndTypeValidation(t *testing.T) {
	t.Run("tree nesting limit", func(t *testing.T) {
		store := objectstore.New(filepath.Join(t.TempDir(), "objects"))
		blob, err := store.Put(model.Object{Type: "blob", Data: []byte("leaf\n")})
		if err != nil {
			t.Fatal(err)
		}
		tree, err := store.PutJSON("tree", model.Tree{Entries: []model.Entry{{Name: "leaf", Mode: "file", ID: blob}}})
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 101; i++ {
			tree, err = store.PutJSON("tree", model.Tree{Entries: []model.Entry{{Name: "d", Mode: "tree", ID: tree}}})
			if err != nil {
				t.Fatal(err)
			}
		}
		commit := putCommit(t, store, tree, nil, "too deep")
		if err := store.Flush(); err != nil {
			t.Fatal(err)
		}
		if _, err := InventoryRoots(store, []InventoryRoot{{Name: "deep", Head: commit}}); err == nil || !strings.Contains(err.Error(), "exceeds limits") || !strings.Contains(err.Error(), "branch deep") {
			t.Fatalf("expected graph limit error, got: %v", err)
		}
	})

	t.Run("incorrect stored object type", func(t *testing.T) {
		store := objectstore.New(filepath.Join(t.TempDir(), "objects"))
		blob, err := store.Put(model.Object{Type: "blob", Data: []byte("not a commit\n")})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Flush(); err != nil {
			t.Fatal(err)
		}
		if _, err := InventoryRoots(store, []InventoryRoot{{Name: "badhead", Head: blob}}); err == nil || !strings.Contains(err.Error(), "incorrect object type") || !strings.Contains(err.Error(), "branch badhead") {
			t.Fatalf("expected incorrect object type error, got: %v", err)
		}
	})

	t.Run("inconsistent object type across roots", func(t *testing.T) {
		store := objectstore.New(filepath.Join(t.TempDir(), "objects"))
		leafTree, err := store.PutJSON("tree", model.Tree{Entries: []model.Entry{}})
		if err != nil {
			t.Fatal(err)
		}
		// Root 1 references leafTree as a tree; root 2 references the same ID as a blob.
		c1 := putCommit(t, store, leafTree, nil, "as tree")
		t2, err := store.PutJSON("tree", model.Tree{Entries: []model.Entry{{Name: "misused", Mode: "file", ID: leafTree}}})
		if err != nil {
			t.Fatal(err)
		}
		c2 := putCommit(t, store, t2, nil, "as blob")
		if err := store.Flush(); err != nil {
			t.Fatal(err)
		}
		if _, err := InventoryRoots(store, []InventoryRoot{
			{Name: "main", Head: c1},
			{Name: "side", Head: c2},
		}); err == nil || !strings.Contains(err.Error(), "inconsistent object type") || !strings.Contains(err.Error(), "branch side") {
			t.Fatalf("expected inconsistent object type error, got: %v", err)
		}
	})
}

func TestInventorySincePushNegotiationUnchanged(t *testing.T) {
	store := objectstore.New(filepath.Join(t.TempDir(), "objects"))
	b1, err := store.Put(model.Object{Type: "blob", Data: []byte("v1\n")})
	if err != nil {
		t.Fatal(err)
	}
	t1, err := store.WriteTree(objectstore.Snapshot{"a": {ID: b1, Mode: "file"}})
	if err != nil {
		t.Fatal(err)
	}
	c1 := putCommit(t, store, t1, nil, "c1")

	b2, err := store.Put(model.Object{Type: "blob", Data: []byte("v2\n")})
	if err != nil {
		t.Fatal(err)
	}
	t2, err := store.WriteTree(objectstore.Snapshot{"a": {ID: b2, Mode: "file"}})
	if err != nil {
		t.Fatal(err)
	}
	c2 := putCommit(t, store, t2, []string{c1}, "c2")
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}

	ids, err := inventorySince(store, c2, map[string]bool{c1: true}, map[string]bool{t1: true})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, id := range ids {
		got[id] = true
	}
	if len(got) != 3 || !got[c2] || !got[t2] || !got[b2] {
		t.Fatalf("unexpected push frontier inventory: %v", ids)
	}
	if got[c1] || got[t1] || got[b1] {
		t.Fatalf("push frontier leaked stopped history: %v", ids)
	}
}
