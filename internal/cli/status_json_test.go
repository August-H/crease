package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"crease/internal/workspace"
)

type statusEntry struct{ Code, Path string }

type statusResult struct {
	Branch, Head string
	Clean        bool
	Sparse       []string
	Changes      []statusEntry
	Totals       map[string]int
	Upstream     *struct {
		Ref, Head     string
		Ahead, Behind *int
	}
	Merge *struct {
		Ref, Other string
		Conflicts  []string
	}
}

func readStatusJSON(t *testing.T, dir string) statusResult {
	t.Helper()
	var report statusResult
	out := runLocalCLI(t, dir, "status", "--json")
	must(t, json.Unmarshal([]byte(out), &report))
	if report.Changes == nil || report.Sparse == nil || len(report.Totals) != 4 {
		t.Fatalf("missing status fields: %s", out)
	}
	return report
}

func TestStatusJSONChanges(t *testing.T) {
	root := t.TempDir()
	runLocalCLI(t, root, "init")
	if s := readStatusJSON(t, root); s.Head != "" || s.Branch != "main" || !s.Clean || s.Upstream != nil || s.Merge != nil || len(s.Changes) != 0 {
		t.Fatalf("unborn status: %+v", s)
	}
	for _, flag := range []string{"-sb", "-b", "-z", "--porcelain", "--porcelain=v1"} {
		if out, err := tryLocalCLI(t, root, "status", "--json", flag); err == nil || out != "" {
			t.Fatalf("incompatible %q: %q, %v", flag, out, err)
		}
	}
	put(t, root, "gone", "delete")
	put(t, root, "dir/file name", "base")
	put(t, root, "keep", "local")
	runLocalCLI(t, root, "add", ".")
	runLocalCLI(t, root, "commit", "-m", "base")
	head := runLocalCLI(t, root, "rev-parse", "HEAD")
	must(t, os.Remove(filepath.Join(root, "gone")))
	put(t, root, "dir/file name", "edit")
	put(t, root, "新", "new")
	runLocalCLI(t, root, "add", "新")
	runLocalCLI(t, root, "untrack", "keep")
	s := readStatusJSON(t, filepath.Join(root, "dir"))
	want := []statusEntry{{"M", "dir/file name"}, {"D", "gone"}, {"D", "keep"}, {"?", "keep"}, {"A", "新"}}
	if s.Clean || s.Head != head || !slices.Equal(s.Changes, want) ||
		s.Totals["modified"] != 1 || s.Totals["deleted"] != 2 || s.Totals["untracked"] != 1 || s.Totals["added"] != 1 {
		t.Fatalf("changed status: %+v", s)
	}
}

func TestStatusJSONCachedDivergenceAndMerge(t *testing.T) {
	dir, ours, theirs := setupBlockedMergeRepo(t)
	w, err := workspace.Find(dir)
	must(t, err)
	must(t, w.SetConfig("upstream:main", "origin/main"))
	w.Close()
	if up := readStatusJSON(t, dir).Upstream; up == nil || up.Ref != "origin/main" || up.Head != "" || up.Ahead != nil || up.Behind != nil {
		t.Fatalf("uncached upstream: %+v", up)
	}
	w, err = workspace.Find(dir)
	must(t, err)
	deferred := strings.Repeat("a", 64)
	_, err = w.DB.Exec("INSERT INTO remote_refs(name,head) VALUES('main',?)", deferred)
	w.Close()
	must(t, err)
	if up := readStatusJSON(t, dir).Upstream; up == nil || up.Head != deferred || up.Ahead != nil || up.Behind != nil {
		t.Fatalf("advertised but unfetched upstream: %+v", up)
	}
	w, err = workspace.Find(dir)
	must(t, err)
	_, err = w.DB.Exec("UPDATE remote_refs SET head=? WHERE name='main'", theirs)
	w.Close()
	must(t, err)
	if up := readStatusJSON(t, dir).Upstream; up == nil || up.Head != theirs || up.Ahead == nil || up.Behind == nil || *up.Ahead != 1 || *up.Behind != 1 {
		t.Fatalf("diverged upstream: %+v", up)
	}
	runLocalCLI(t, dir, "sparse", "set", "shown")
	if _, err := tryLocalCLI(t, dir, "merge", "feature"); err == nil {
		t.Fatal("expected merge conflict")
	}
	s := readStatusJSON(t, dir)
	if s.Head != ours || s.Clean || s.Merge == nil || s.Merge.Ref != "feature" || s.Merge.Other != theirs ||
		!slices.Equal(s.Merge.Conflicts, []string{"shown/a"}) || !slices.Equal(s.Sparse, []string{"shown"}) {
		t.Fatalf("pending merge: %+v, %+v", s, s.Merge)
	}
	put(t, dir, "shown/a", "edited")
	if m := readStatusJSON(t, dir).Merge; m == nil || !slices.Equal(m.Conflicts, []string{"shown/a"}) {
		t.Fatalf("lost original conflict after edit: %+v", m)
	}
	runLocalCLI(t, dir, "merge", "--continue")
	s = readStatusJSON(t, dir)
	// The upstream is now a second parent. Only our edit and the merge are ahead.
	if !s.Clean || s.Merge != nil || s.Upstream == nil || *s.Upstream.Ahead != 2 || *s.Upstream.Behind != 0 {
		t.Fatalf("after merge: %+v, %+v", s, s.Upstream)
	}
}
