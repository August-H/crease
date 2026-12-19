package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"crease/internal/model"
	"crease/internal/workspace"
)

type mergePlan struct {
	Strategy, Head, Other, Base string
	Conflicts                   []string
	Changes                     []struct {
		Path, Code    string
		Before, After *struct{ ID, Mode string }
	}
}

func readMergePlan(t *testing.T, dir, ref string) mergePlan {
	t.Helper()
	out := runLocalCLI(t, dir, "merge", "--dry-run", ref, "--json")
	var plan mergePlan
	must(t, json.Unmarshal([]byte(out), &plan))
	if plan.Conflicts == nil || plan.Changes == nil || !model.ValidID(plan.Other) {
		t.Fatalf("incomplete preview: %s", out)
	}
	for _, name := range []string{"merge.json", "journal.json"} {
		if _, err := os.Lstat(filepath.Join(dir, ".crease", name)); !os.IsNotExist(err) {
			t.Fatalf("unexpected %s after preview: %v", name, err)
		}
	}
	return plan
}

func TestMergePreviewConflictAndBlockers(t *testing.T) {
	dir, ours, theirs := setupBlockedMergeRepo(t)
	base := runLocalCLI(t, dir, "rev-parse", "HEAD~")
	put(t, dir, "hidden/added", "local")
	if _, err := tryLocalCLI(t, dir, "merge", "--dry-run", "--json", "feature"); err == nil || !strings.Contains(err.Error(), "untracked") {
		t.Fatalf("untracked blocker: %v", err)
	}
	if get(t, dir, "hidden/added") != "local" {
		t.Fatal("preview touched local work")
	}
	must(t, os.Remove(filepath.Join(dir, "hidden/added")))
	runLocalCLI(t, dir, "sparse", "set", "hidden")
	plan := readMergePlan(t, dir, "feature")
	if plan.Strategy != "conflict" || plan.Head != ours || plan.Other != theirs || plan.Base != base ||
		!slices.Equal(plan.Conflicts, []string{"shown/a"}) || len(plan.Changes) != 3 {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	for i, p := range []string{"hidden/added", "hidden/edit", "hidden/gone"} {
		if plan.Changes[i].Path != p || plan.Changes[i].Code != []string{"A", "M", "D"}[i] {
			t.Fatalf("change %d: %+v", i, plan.Changes[i])
		}
	}
	if s := readStatusJSON(t, dir); !s.Clean || s.Head != ours || !slices.Equal(s.Sparse, []string{"hidden"}) {
		t.Fatalf("preview changed workspace: %+v", s)
	}
	if text := runLocalCLI(t, dir, "merge", "--dry-run", "feature"); !strings.Contains(text, "CONFLICT\tshown/a") {
		t.Fatalf("missing conflict: %s", text)
	}
	if _, err := tryLocalCLI(t, dir, "merge", "--expect-head", plan.Head, plan.Other); err == nil {
		t.Fatal("expected conflict applying pinned plan")
	}
	if s := readStatusJSON(t, dir); s.Merge == nil || !slices.Equal(s.Merge.Conflicts, plan.Conflicts) {
		t.Fatalf("preview disagrees with merge: %+v", s)
	}
	runLocalCLI(t, dir, "merge", "--abort")
}

func TestMergePreviewFastForwardAndGuards(t *testing.T) {
	dir := t.TempDir()
	runLocalCLI(t, dir, "init")
	runLocalCLI(t, dir, "switch", "-c", "feature")
	put(t, dir, "file", "base")
	runLocalCLI(t, dir, "add", ".")
	runLocalCLI(t, dir, "commit", "-m", "initial")
	other := runLocalCLI(t, dir, "rev-parse", "HEAD")
	runLocalCLI(t, dir, "switch", "main")
	plan := readMergePlan(t, dir, "feature")
	if plan.Strategy != "fast-forward" || plan.Base != "" || plan.Head != "" || plan.Other != other || len(plan.Changes) != 1 || plan.Changes[0].Path != "file" {
		t.Fatalf("fast-forward preview: %+v", plan)
	}
	for _, args := range [][]string{{"--json", "feature"}, {"--dry-run", "--abort"}, {"--expect-head", other, "feature"}, {"--expect-head=", "feature"}, {"--expect-head", "HEAD", "feature"}} {
		if _, err := tryLocalCLI(t, dir, append([]string{"merge"}, args...)...); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	if s := readStatusJSON(t, dir); s.Head != "" || !s.Clean {
		t.Fatalf("failed guard moved branch: %+v", s)
	}
	runLocalCLI(t, dir, "merge", "--expect-head", "unborn", other)
	if p := readMergePlan(t, dir, "feature"); p.Strategy != "up-to-date" || p.Base != other || p.Head != other || len(p.Changes) != 0 {
		t.Fatalf("up-to-date preview: %+v", p)
	}
}

func TestMergePreviewSynthesizedBlob(t *testing.T) {
	dir := t.TempDir()
	runLocalCLI(t, dir, "init")
	put(t, dir, "file", "start\nmiddle\nend\n")
	runLocalCLI(t, dir, "add", ".")
	runLocalCLI(t, dir, "commit", "-m", "base")
	runLocalCLI(t, dir, "switch", "-c", "feature")
	put(t, dir, "file", "start\nmiddle\nEND\n")
	runLocalCLI(t, dir, "commit", "-m", "incoming")
	runLocalCLI(t, dir, "switch", "main")
	put(t, dir, "file", "START\nmiddle\nend\n")
	runLocalCLI(t, dir, "commit", "-m", "ours")
	p := readMergePlan(t, dir, "feature")
	want := "START\nmiddle\nEND\n"
	id := (model.Object{Type: "blob", Data: []byte(want)}).ID()
	if p.Strategy != "merge" || len(p.Conflicts) != 0 || len(p.Changes) != 1 || p.Changes[0].After == nil || p.Changes[0].After.ID != id {
		t.Fatalf("wrong automatic merge: %+v", p)
	}
	w, err := workspace.Find(dir)
	must(t, err)
	if w.Store.Exists(id) {
		t.Error("preview persisted merged blob")
	}
	w.Close()
	runLocalCLI(t, dir, "merge", "--expect-head", p.Head, p.Other)
	if got := get(t, dir, "file"); got != want {
		t.Fatalf("merge content %q", got)
	}
}
