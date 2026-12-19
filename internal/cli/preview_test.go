package cli_test

import (
	"encoding/json"
	"strings"
	"testing"

	"crease/internal/model"
	"crease/internal/workspace"
)

type previewResult struct {
	Branch, Head, Tree, Plan string
	Parents                  []string
	Changes                  []struct {
		Path, Code    string
		Before, After *struct{ ID, Mode string }
	}
	Committable bool
}

func preview(t *testing.T, dir string, args ...string) previewResult {
	t.Helper()
	var result previewResult
	out := runLocalCLI(t, dir, append([]string{"commit", "--dry-run", "--json"}, args...)...)
	must(t, json.Unmarshal([]byte(out), &result))
	if !model.ValidID(result.Plan) || !model.ValidID(result.Tree) || result.Changes == nil || result.Parents == nil {
		t.Fatalf("bad preview: %s", out)
	}
	return result
}

func TestPreviewScopedCommitAndPublish(t *testing.T) {
	dir := t.TempDir()
	runLocalCLI(t, dir, "init")
	put(t, dir, "part/a", "review me")
	put(t, dir, "other", "human work")
	runLocalCLI(t, dir, "add", ".")
	p := preview(t, dir, "--", "part")
	if !p.Committable || p.Head != "" || p.Branch != "main" || len(p.Parents) != 0 || len(p.Changes) != 1 ||
		p.Changes[0].Path != "part/a" || p.Changes[0].Code != "A" || p.Changes[0].Before != nil || p.Changes[0].After == nil {
		t.Fatalf("bad scoped preview: %+v", p)
	}
	w, err := workspace.Find(dir)
	must(t, err)
	if w.Store.Exists(p.Tree) || w.Store.Exists(p.Changes[0].After.ID) {
		t.Error("dry run stored unpublished objects")
	}
	w.Close()
	args := []string{"commit", "--json", "--expect-head", "unborn", "--expect-branch", p.Branch, "--expect-tree", p.Tree, "-m", "--", "--", "part"}
	put(t, dir, "part/a", "changed after review")
	if out, err := tryLocalCLI(t, dir, args...); err == nil || out != "" || !strings.Contains(err.Error(), "tree changed") {
		t.Fatalf("stale preview %q %v", out, err)
	}
	if readStatusJSON(t, dir).Head != "" {
		t.Fatal("stale preview advanced HEAD")
	}
	put(t, dir, "part/a", "review me")
	put(t, dir, "other", "newer human work")
	var result struct{ ID, Tree string }
	must(t, json.Unmarshal([]byte(runLocalCLI(t, dir, args...)), &result))
	if result.Tree != p.Tree || result.ID != runLocalCLI(t, dir, "rev-parse", "HEAD") || runLocalCLI(t, dir, "status", "--short") != "A  other" {
		t.Fatalf("unexpected publication: %+v", result)
	}
	if _, err := tryLocalCLI(t, dir, args...); err == nil || !strings.Contains(err.Error(), "HEAD changed") {
		t.Fatalf("expired precondition: %v", err)
	}
	if p := preview(t, dir, "--", "part"); p.Committable || len(p.Changes) != 0 || p.Head != result.ID || p.Tree != result.Tree {
		t.Fatalf("expected unchanged scope: %+v", p)
	}
	if _, err := tryLocalCLI(t, dir, "commit", "--expect-branch", "elsewhere", "-m", "wrong branch"); err == nil || !strings.Contains(err.Error(), "branch changed") {
		t.Fatalf("unexpected branch guard: %v", err)
	}
}

func TestPreviewMergeResolution(t *testing.T) {
	dir, ours, theirs := setupBlockedMergeRepo(t)
	if _, err := tryLocalCLI(t, dir, "merge", "feature"); err == nil {
		t.Fatal("expected conflicts")
	}
	put(t, dir, "shown/a", "resolved")
	p := preview(t, dir)
	if !p.Committable || len(p.Parents) != 2 || p.Parents[0] != ours || p.Parents[1] != theirs {
		t.Fatalf("bad merge preview: %+v", p)
	}
	runLocalCLI(t, dir, "commit", "--expect-head", ours, "--expect-tree", p.Tree, "-m", "resolved")
	if s := readStatusJSON(t, dir); s.Merge != nil || !s.Clean {
		t.Fatalf("after merge: %+v", s)
	}
}

func TestCommitPlanBindsBranchAndMergeParents(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) string { t.Helper(); return runLocalCLI(t, dir, args...) }
	run("init")
	put(t, dir, "f", "base")
	run("add", "f")
	run("commit", "-m", "base")
	for _, name := range []string{"one", "two"} {
		run("switch", "-c", name)
		put(t, dir, "f", name)
		run("commit", "-m", name)
		run("switch", "main")
	}
	put(t, dir, "f", "ours")
	run("commit", "-m", "main")
	first := preview(t, dir)
	run("switch", "-c", "sibling")
	if p := preview(t, dir); p.Head != first.Head || p.Tree != first.Tree || p.Plan == first.Plan {
		t.Fatalf("branch not bound: %+v", p)
	}
	if _, err := tryLocalCLI(t, dir, "merge", "--expect-branch", "main", "--expect-head", first.Head, "one"); err == nil || !strings.Contains(err.Error(), "branch changed") {
		t.Fatalf("wrong branch accepted: %v", err)
	}
	run("switch", "main")
	conflict := func(other string) previewResult {
		t.Helper()
		if _, err := tryLocalCLI(t, dir, "merge", other); err == nil {
			t.Fatal("expected conflict")
		}
		return preview(t, dir)
	}
	a := conflict("one")
	run("merge", "--abort")
	b := conflict("two")
	if a.Head != b.Head || a.Tree != b.Tree || a.Plan == b.Plan {
		t.Fatalf("same resolution with distinct parents: %+v %+v", a, b)
	}
	if _, err := tryLocalCLI(t, dir, "commit", "--expect-plan", a.Plan, "-m", "stale"); err == nil || !strings.Contains(err.Error(), "plan changed") {
		t.Fatalf("unexpected stale plan result: %v", err)
	}
	if s := readStatusJSON(t, dir); s.Head != first.Head || s.Merge == nil || s.Merge.Other != b.Parents[1] {
		t.Fatalf("merge changed: %+v", s)
	}
	run("commit", "--expect-plan", b.Plan, "-m", "choose ours")
	if got := run("rev-parse", "HEAD^2"); got != b.Parents[1] {
		t.Fatalf("wrong second parent: %s", got)
	}
}

func TestCommitReviewPatch(t *testing.T) {
	dir := t.TempDir()
	runLocalCLI(t, dir, "init")
	put(t, dir, "selected", "old\n")
	put(t, dir, "other", "untouched")
	runLocalCLI(t, dir, "add", ".")
	runLocalCLI(t, dir, "commit", "-m", "start")
	put(t, dir, "selected", "new\n")
	put(t, dir, "other", "private")
	var proposed struct{ Plan, Patch string }
	out := runLocalCLI(t, dir, "commit", "--dry-run", "--patch", "--json", "--", "selected")
	must(t, json.Unmarshal([]byte(out), &proposed))
	want := runLocalCLI(t, dir, "diff", "--", "selected")
	if proposed.Patch != want+"\n" || proposed.Plan != preview(t, dir, "--", "selected").Plan {
		t.Fatalf("inconsistent proposal: %s", out)
	}
	if _, err := tryLocalCLI(t, dir, "commit", "--patch", "-m", "oops"); err == nil {
		t.Fatal("patch accepted without dry run")
	}
	put(t, dir, "selected", "\xff\n")
	if _, err := tryLocalCLI(t, dir, "commit", "--dry-run", "--patch", "--json", "--", "selected"); err == nil {
		t.Fatal("lossy JSON patch accepted")
	}
	if _, err := tryLocalCLI(t, dir, "commit", "--expect-plan", proposed.Plan, "-m", "stale", "--", "selected"); err == nil {
		t.Fatal("stale proposal committed")
	}
	put(t, dir, "selected", "new\n")
	runLocalCLI(t, dir, "commit", "--expect-plan", proposed.Plan, "-m", "reviewed", "--", "selected")
	if got := runLocalCLI(t, dir, "diff", "HEAD~", "HEAD"); got != want {
		t.Fatalf("published diff %q, reviewed %q", got, want)
	}
}
