//go:build !windows

package workspace

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestCloneBatchFallsBackToLinkatWhenNoReplaceUnsupported(t *testing.T) {
	w, head, snapshot, blobs := cloneFixture(t)
	stage, e := w.PrepareClone("main", head, nil)
	check(t, e)
	stage.renameFn = func(int, string, int, string) error { return unix.ENOTSUP }
	for id, data := range blobs {
		check(t, stage.AddVerified(id, data))
	}
	check(t, stage.Publish())
	stage.Close()
	check(t, w.Ready())
	if got, e := w.Head(); e != nil || got != head {
		t.Fatal("fallback publish did not move branch head")
	}
	for p, file := range snapshot {
		if got := cloneRead(t, w, p); got != string(blobs[file.ID]) {
			t.Fatalf("fallback publish lost %s", p)
		}
		st, e := os.Stat(filepath.Join(w.Root, p))
		check(t, e)
		if (st.Mode()&0111 != 0) != (file.Mode == "exec") {
			t.Fatalf("fallback publish lost mode for %s", p)
		}
	}
	// Verify independent working inodes after fallback publication.
	check(t, os.WriteFile(filepath.Join(w.Root, "dir-0/nested/file-000"), []byte("edit"), 0644))
	if got := cloneRead(t, w, "dir-2/nested/file-010"); got != "shared payload 0\n" {
		t.Fatal("fallback publish linked working files with the same blob")
	}
	staging, e := filepath.Glob(filepath.Join(w.Root, ".crease", "clone-stage-*"))
	check(t, e)
	if len(staging) != 0 {
		t.Fatal("fallback publish leaked staging directory")
	}
}
