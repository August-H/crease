package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"crease/internal/model"
	"crease/internal/workspace"
)

func TestHunksReviewedCommit(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) string { t.Helper(); return runLocalCLI(t, dir, args...) }
	run("init")
	put(t, dir, "d/-f", "start\r\nold\r\nmiddle\r\nremove\r\nend")
	put(t, dir, "other", "old")
	run("add", ".")
	run("commit", "-m", "base")
	work := "added\r\nstart\r\nhuman\r\nmiddle\r\nend"
	put(t, dir, "d/-f", work)
	if runtime.GOOS != "windows" {
		must(t, os.Chmod(filepath.Join(dir, "d/-f"), 0755))
	}
	list := runLocalCLI(t, filepath.Join(dir, "d"), "hunks", "--json", "--", "-f")
	var review workspace.HunkReview
	must(t, json.Unmarshal([]byte(list), &review))
	if len(review.Hunks) != 3 || review.Path != "d/-f" || review.Branch != "main" || review.Head != run("rev-parse", "HEAD") || list != run("hunks", "--json", "--", "d/-f") {
		t.Fatalf("unexpected hunks: %s", list)
	}
	first, last := review.Hunks[0], review.Hunks[2]
	if !model.ValidID(first.ID) || !strings.Contains(first.Patch, "+added\r\n") || !strings.Contains(last.Patch, "-remove\r\n") || !strings.Contains(run("hunks", "d/-f"), first.ID) {
		t.Fatal(list)
	}
	scope := []string{"--hunk", last.ID, "--hunk", first.ID, "--", "d/-f"}
	out := run(append([]string{"commit", "--dry-run", "--patch", "--json"}, scope...)...)
	var plan struct{ Patch, Plan, Tree string }
	must(t, json.Unmarshal([]byte(out), &plan))
	if !strings.Contains(plan.Patch, "+added") || !strings.Contains(plan.Patch, "-remove") || strings.Contains(plan.Patch, "human") || strings.Contains(plan.Patch, "new mode") {
		t.Fatal(plan.Patch)
	}
	selected := "added\r\nstart\r\nold\r\nmiddle\r\nend"
	w, err := workspace.Find(dir)
	must(t, err)
	if w.Store.Exists(plan.Tree) || w.Store.Exists((model.Object{Type: "blob", Data: []byte(selected)}).ID()) {
		t.Error("preview stored selected content")
	}
	w.Close()
	put(t, dir, "other", "new work")
	run(append([]string{"commit", "-m", "two edits", "--expect-plan", plan.Plan}, scope...)...)
	tree, _ := commitTreeAndParents(t, dir)
	if tree != plan.Tree || run("show", "HEAD:d/-f") != selected || get(t, dir, "d/-f") != work || run("show", "HEAD:other") != "old" {
		t.Fatal("commit or checkout differs from reviewed selection")
	}
	remaining := run("diff")
	if !strings.Contains(remaining, "+human") || !strings.Contains(remaining, "+new work") || runtime.GOOS != "windows" && !strings.Contains(remaining, "new mode 100755") {
		t.Fatal(remaining)
	}
	w, err = workspace.Find(dir)
	must(t, err)
	if w.Store.Exists(review.After.ID) {
		t.Error("stored unselected working content")
	}
	w.Close()
	run("fsck")
}

func TestHunksRejectStaleAndInvalidSelections(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) string { t.Helper(); return runLocalCLI(t, dir, args...) }
	run("init")
	for _, p := range []string{"a", "b"} {
		put(t, dir, p, "before\nkeep\nold")
	}
	run("add", ".")
	run("commit", "-m", "base")
	head := run("rev-parse", "HEAD")
	for _, p := range []string{"a", "b"} {
		put(t, dir, p, "after\nkeep\nnew")
	}
	var review workspace.HunkReview
	must(t, json.Unmarshal([]byte(run("hunks", "--json", "a")), &review))
	id := review.Hunks[0].ID
	reject := func(args ...string) {
		t.Helper()
		if _, err := tryLocalCLI(t, dir, args...); err == nil {
			t.Fatalf("accepted %q", args)
		}
		if run("rev-parse", "HEAD") != head {
			t.Fatal("advanced HEAD")
		}
	}
	for _, args := range [][]string{
		{}, {"--", "."}, {"--", "a", "b"}, {"--", "b"}, {"--hunk", id, "--", "a"}, {"--expect-plan", head, "--", "a"},
	} {
		reject(append([]string{"commit", "-m", "bad", "--hunk", id}, args...)...)
	}
	reject("commit", "-m", "bad", "--hunk", id[:8], "--", "a")
	run("restore", "--force")
	run("switch", "-c", "other")
	put(t, dir, "a", "after\nkeep\nnew")
	reject("commit", "-m", "bad", "--hunk", id, "--", "a")
	run("restore", "--force")
	run("switch", "main")
	put(t, dir, "a", "after\nkeep\nnewer")
	reject("commit", "-m", "bad", "--hunk", id, "--", "a")
	reject("commit", "--dry-run", "--hunk", id, "--", "a")
	for _, s := range []string{"x\x00y", "\xff"} {
		put(t, dir, "a", s)
		reject("hunks", "--json", "a")
	}
	must(t, os.Remove(filepath.Join(dir, "a")))
	reject("hunks", "a")
	reject("commit", "-m", "bad", "--hunk", id, "--", "a")
}

func TestHunksRejectPendingMerge(t *testing.T) {
	dir, _, _ := setupBlockedMergeRepo(t)
	if _, err := tryLocalCLI(t, dir, "merge", "feature"); err == nil {
		t.Fatal("expected conflict")
	}
	if _, err := tryLocalCLI(t, dir, "hunks", "shown/a"); err == nil || !strings.Contains(err.Error(), "pending merge") {
		t.Fatal(err)
	}
}
