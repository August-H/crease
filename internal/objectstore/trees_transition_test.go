package objectstore

import (
	"fmt"
	"math/rand"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"crease/internal/model"
)

func TestUpdateTreeFileDirectoryTransitionsSeeded(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "objects"))

	blobCache := map[string]string{}
	blob := func(content string) string {
		if id, ok := blobCache[content]; ok {
			return id
		}
		id, err := s.Put(model.Object{Type: "blob", Data: []byte(content)})
		if err != nil {
			t.Fatal(err)
		}
		blobCache[content] = id
		return id
	}

	makeFile := func(rng *rand.Rand, tag string) File {
		mode := "file"
		if rng.Intn(2) == 1 {
			mode = "exec"
		}
		return File{
			ID:   blob(fmt.Sprintf("%s-%d-%d\n", tag, rng.Intn(8), rng.Intn(100))),
			Mode: mode,
		}
	}

	// Build a collision-free snapshot over a small fixed vocabulary of names so
	// every seed produces rich combinations of file->dir, dir->file, nested
	// transitions, untouched siblings, modified siblings, and mode changes.
	names := []string{"a", "b", "c", "d", "sib"}
	buildSnapshot := func(rng *rand.Rand) Snapshot {
		snap := Snapshot{}
		var fill func(prefix string, depth int)
		fill = func(prefix string, depth int) {
			for _, name := range names {
				p := name
				if prefix != "" {
					p = prefix + "/" + name
				}
				roll := rng.Intn(10)
				if depth >= 3 {
					// Leaf level only.
					if roll < 5 {
						snap[p] = makeFile(rng, p)
					}
					continue
				}
				switch {
				case roll < 3:
					// Absent.
				case roll < 6:
					// Regular or executable file.
					snap[p] = makeFile(rng, p)
				default:
					// Directory with nested children.
					fill(p, depth+1)
				}
			}
		}
		fill("", 0)
		return snap
	}

	const cases = 150
	for seed := int64(1); seed <= cases; seed++ {
		rng := rand.New(rand.NewSource(seed))
		base := buildSnapshot(rng)
		next := buildSnapshot(rng)

		// Guarantee at least one explicit file<->dir transition on every seed.
		switch seed % 3 {
		case 0:
			// File -> nested directory transition at "trans" while keeping sibling "keep/file".
			clearPrefix(base, "trans")
			clearPrefix(next, "trans")
			base["trans"] = makeFile(rng, "trans-file")
			next["trans/nested/leaf"] = makeFile(rng, "trans-leaf")
			next["trans/sibling"] = makeFile(rng, "trans-sib")
		case 1:
			// Nested directory -> file transition at "trans".
			clearPrefix(base, "trans")
			clearPrefix(next, "trans")
			base["trans/nested/deep/a"] = makeFile(rng, "trans-a")
			base["trans/b"] = makeFile(rng, "trans-b")
			next["trans"] = makeFile(rng, "trans-replacement")
		case 2:
			// Simultaneous opposite transitions at "dir/x" (file->dir) and "dir/y" (dir->file).
			clearPrefix(base, "dir")
			clearPrefix(next, "dir")
			base["dir/x"] = makeFile(rng, "dir-x-file")
			base["dir/y/sub/leaf"] = makeFile(rng, "dir-y-leaf")
			base["dir/stay"] = File{ID: blob("unchanged-sibling\n"), Mode: "exec"}
			next["dir/x/child/leaf"] = makeFile(rng, "dir-x-child")
			next["dir/y"] = makeFile(rng, "dir-y-file")
			next["dir/stay"] = base["dir/stay"]
		}

		root, err := s.WriteTree(base)
		if err != nil {
			t.Fatalf("seed %d: WriteTree(base): %v", seed, err)
		}
		preview, err := s.PreviewTree(root, FileChanges(base, next))
		if err != nil {
			t.Fatalf("seed %d: PreviewTree failed: %v", seed, err)
		}
		got, err := s.UpdateTree(root, FileChanges(base, next))
		if err != nil {
			t.Fatalf("seed %d: UpdateTree failed: %v", seed, err)
		}
		if preview != got {
			t.Fatalf("seed %d: preview %s != published tree %s", seed, preview, got)
		}
		want, err := s.WriteTree(next)
		if err != nil {
			t.Fatalf("seed %d: WriteTree(next): %v", seed, err)
		}
		if got != want {
			t.Fatalf("seed %d: incremental tree %s != full WriteTree %s\nbase=%v\nnext=%v",
				seed, got, want, sortedKeys(base), sortedKeys(next))
		}
	}
}

func clearPrefix(s Snapshot, prefix string) {
	delete(s, prefix)
	p := prefix + "/"
	for k := range s {
		if strings.HasPrefix(k, p) {
			delete(s, k)
		}
	}
}

func sortedKeys(s Snapshot) []string {
	keys := make([]string, 0, len(s))
	for k := range s {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func TestUpdateTreeRejectsTrueSimultaneousCollisions(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "objects"))
	f1 := File{ID: mustPutBlob(t, s, "one\n"), Mode: "file"}
	f2 := File{ID: mustPutBlob(t, s, "two\n"), Mode: "exec"}

	t.Run("add_child_without_deleting_existing_file", func(t *testing.T) {
		root, err := s.WriteTree(Snapshot{"a": f1})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.UpdateTree(root, Snapshot{"a/b": f2}); err == nil {
			t.Fatal("accepted child addition while file a still exists")
		}
	})

	t.Run("add_file_without_deleting_existing_dir", func(t *testing.T) {
		root, err := s.WriteTree(Snapshot{"a/b": f1})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.UpdateTree(root, Snapshot{"a": f2}); err == nil {
			t.Fatal("accepted file a while child a/b still exists")
		}
	})

	t.Run("add_file_while_sibling_child_survives", func(t *testing.T) {
		root, err := s.WriteTree(Snapshot{"a/b": f1, "a/c": f2})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.UpdateTree(root, Snapshot{"a/b": File{}, "a": f1}); err == nil {
			t.Fatal("accepted file a while sibling a/c still exists")
		}
	})

	t.Run("add_file_and_child_simultaneously", func(t *testing.T) {
		root, err := s.WriteTree(Snapshot{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.UpdateTree(root, Snapshot{"a": f1, "a/b": f2}); err == nil {
			t.Fatal("accepted simultaneous file a and child a/b")
		}
	})

	t.Run("nested_simultaneous_file_and_child", func(t *testing.T) {
		root, err := s.WriteTree(Snapshot{"x/y/z": f1})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.UpdateTree(root, Snapshot{"x/y/z": File{}, "x/y": f1, "x/y/w": f2}); err == nil {
			t.Fatal("accepted simultaneous nested file x/y and child x/y/w")
		}
	})
}

func mustPutBlob(t *testing.T, s Store, text string) string {
	t.Helper()
	id, err := s.Put(model.Object{Type: "blob", Data: []byte(text)})
	if err != nil {
		t.Fatal(err)
	}
	return id
}
