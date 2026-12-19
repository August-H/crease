package model

import (
	"strings"
	"testing"
)

func TestValidIDRefAndPathEdgeCases(t *testing.T) {
	validID := strings.Repeat("0123456789abcdef", 4)
	if !ValidID(validID) {
		t.Fatal("rejected valid 64-hex ID")
	}
	for _, bad := range []string{"", validID[:63], validID + "0", strings.ToUpper(validID), strings.Repeat("g", 64)} {
		if ValidID(bad) {
			t.Errorf("accepted invalid ID %q", bad)
		}
	}

	for _, ok := range []string{"main", "feature/foo-bar_1.2", "v1.0.0"} {
		if !ValidRef(ok) {
			t.Errorf("rejected valid ref %q", ok)
		}
	}
	for _, bad := range []string{"", "/leading", "trailing/", "a..b", "a//b", ".hidden", "-dash", "has space", strings.Repeat("a", 201)} {
		if ValidRef(bad) {
			t.Errorf("accepted invalid ref %q", bad)
		}
	}

	for _, ok := range []string{"東京/ファイル.txt", "🚀/run.sh", "dir%100_x/file"} {
		if !ValidPath(ok) {
			t.Errorf("rejected valid Unicode/special path %q", ok)
		}
	}
	for _, bad := range []string{"", ".", "a\x00b", "a:b", "a\nb", "dir/LPT1.txt", "dir/COM9", "dir/NUL", "dir/PRN.log", "dir/AUX", string([]byte{0xff, 0xfe})} {
		if ValidPath(bad) {
			t.Errorf("accepted invalid path %q", bad)
		}
	}
}

func TestCommitTreeValidateAndLinks(t *testing.T) {
	blobA := Object{Type: "blob", Data: []byte("a")}
	blobB := Object{Type: "blob", Data: []byte("b")}
	treeObj, err := JSON("tree", Tree{Entries: []Entry{
		{Name: "a", Mode: "file", ID: blobA.ID()},
		{Name: "b", Mode: "exec", ID: blobB.ID()},
	}})
	if err != nil {
		t.Fatalf("valid tree rejected: %v", err)
	}
	links, err := treeObj.Links()
	if err != nil || len(links) != 2 || links[0] != blobA.ID() || links[1] != blobB.ID() {
		t.Fatalf("tree links = %v, err = %v", links, err)
	}

	commitObj, err := JSON("commit", Commit{
		Tree:    treeObj.ID(),
		Parents: []string{blobA.ID(), blobB.ID()},
		Author:  "Tester",
		Time:    "2026-01-01T00:00:00Z",
		Message: "merge",
	})
	if err != nil {
		t.Fatalf("valid commit rejected: %v", err)
	}
	cLinks, err := commitObj.Links()
	if err != nil || len(cLinks) != 3 || cLinks[0] != treeObj.ID() || cLinks[1] != blobA.ID() || cLinks[2] != blobB.ID() {
		t.Fatalf("commit links = %v, err = %v", cLinks, err)
	}

	// Reject oversized blob.
	if err := (Object{Type: "blob", Data: make([]byte, MaxObject+1)}).Validate(); err == nil {
		t.Fatal("accepted oversized blob")
	}

	// Reject invalid tree entries (unsorted, bad mode, slash in name, bad ID).
	for _, entries := range [][]Entry{
		{{Name: "b", Mode: "file", ID: blobA.ID()}, {Name: "a", Mode: "file", ID: blobB.ID()}},
		{{Name: "a", Mode: "symlink", ID: blobA.ID()}},
		{{Name: "a/b", Mode: "file", ID: blobA.ID()}},
		{{Name: "a", Mode: "file", ID: "short"}},
	} {
		if _, err := JSON("tree", Tree{Entries: entries}); err == nil {
			t.Fatalf("accepted invalid tree entries: %+v", entries)
		}
	}

	// Reject invalid commits (3 parents, missing author/message/time, bad parent ID).
	for _, c := range []Commit{
		{Tree: treeObj.ID(), Parents: []string{blobA.ID(), blobB.ID(), treeObj.ID()}, Author: "A", Time: "T", Message: "M"},
		{Tree: treeObj.ID(), Parents: []string{"bad"}, Author: "A", Time: "T", Message: "M"},
		{Tree: treeObj.ID(), Author: "", Time: "T", Message: "M"},
		{Tree: treeObj.ID(), Author: "A", Time: "", Message: "M"},
		{Tree: treeObj.ID(), Author: "A", Time: "T", Message: ""},
		{Tree: "bad", Author: "A", Time: "T", Message: "M"},
	} {
		if _, err := JSON("commit", c); err == nil {
			t.Fatalf("accepted invalid commit: %+v", c)
		}
	}
}
