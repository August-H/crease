package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"crease/internal/model"
)

func TestScopedCommitPreservesUnrelatedTracking(t *testing.T) {
	dir := t.TempDir()
	runLocalCLI(t, dir, "init")
	for _, p := range []string{"work/a", "work/-b", "work/gone", "work/untrack", "work2/a", "other/gone", "other/untrack"} {
		put(t, dir, p, "base\n")
	}
	runLocalCLI(t, dir, "add", ".")
	runLocalCLI(t, dir, "commit", "-m", "base")
	base := runLocalCLI(t, dir, "rev-parse", "HEAD")

	for _, p := range []string{"work/a", "work/-b", "work/new", "work2/a", "other/new"} {
		put(t, dir, p, "next\n")
	}
	runLocalCLI(t, dir, "add", ".")
	for _, d := range []string{"work", "other"} {
		must(t, os.Remove(filepath.Join(dir, d, "gone")))
		runLocalCLI(t, dir, "untrack", d+"/untrack")
	}
	put(t, dir, "work/private", "local\n")
	out := runLocalCLI(t, filepath.Join(dir, "work"), "commit", "-m", "scoped", "--json", "--expect-head", base, "--", ".", "-b")
	var published struct {
		ID, Branch, Tree string
		Parents          []string
	}
	must(t, json.Unmarshal([]byte(out), &published))
	tree, _ := commitTreeAndParents(t, dir)
	if published.ID != runLocalCLI(t, dir, "rev-parse", "HEAD") || published.Branch != "main" || published.Tree != tree || !slices.Equal(published.Parents, []string{base}) {
		t.Fatalf("wrong commit result %s", out)
	}
	if got := runLocalCLI(t, dir, "diff", "--name-status", base, "HEAD"); got != "M\twork/-b\nM\twork/a\nD\twork/gone\nA\twork/new\nD\twork/untrack" {
		t.Fatalf("unexpected committed changes:\n%s", got)
	}
	if got := runLocalCLI(t, dir, "diff", "--name-status"); got != "D\tother/gone\nA\tother/new\nD\tother/untrack\nM\twork2/a" {
		t.Fatalf("lost unrelated changes:\n%s", got)
	}
	put(t, dir, "work/gone", "new untracked content\n")
	status := runLocalCLI(t, dir, "status", "--porcelain")
	for _, p := range []string{"work/gone", "work/untrack", "work/private", "other/untrack"} {
		if !strings.Contains(status, "?? "+p) {
			t.Fatalf("%s should be untracked:\n%s", p, status)
		}
	}
	runLocalCLI(t, dir, "commit", "-m", "remaining")
	runLocalCLI(t, dir, "fsck")
}

func TestScopedCommitGuardsAndRoot(t *testing.T) {
	dir := t.TempDir()
	runLocalCLI(t, dir, "init")
	put(t, dir, "selected", "initial\n")
	put(t, dir, "other", "held back\n")
	runLocalCLI(t, dir, "add", ".")
	out := runLocalCLI(t, dir, "commit", "--expect-head", "unborn", "--json", "-m", "one", "--", "selected")
	var result struct {
		ID, Tree string
		Parents  []string
	}
	must(t, json.Unmarshal([]byte(out), &result))
	if !model.ValidID(result.ID) || !model.ValidID(result.Tree) || result.Parents == nil || len(result.Parents) != 0 {
		t.Fatalf("root commit: %s", out)
	}
	if got := runLocalCLI(t, dir, "status", "-s"); got != "A  other" {
		t.Fatalf("lost unrelated addition: %s", got)
	}
	put(t, dir, "selected", "changed\n")
	put(t, dir, "untracked", "mine\n")
	before := runLocalCLI(t, dir, "status", "-s")
	for _, args := range [][]string{
		{"--"}, {"--", ""}, {"--", ".."}, {"--", ".crease"}, {"--", "selected", "missing"},
		{"--", "untracked"}, {"-a", "--", "selected"}, {"--expect-head", "unborn"},
		{"--expect-head="}, {"--expect-head", result.ID[:7]}, {"--expect-head", strings.Repeat("0", 64)},
		{"--expect-tree="}, {"--expect-tree", result.Tree[:7]}, {"--expect-tree", result.Tree, "--", "selected"},
	} {
		_, err := tryLocalCLI(t, dir, append([]string{"commit", "-m", "bad"}, args...)...)
		if err == nil {
			t.Fatalf("accepted %q", args)
		}
		if got := runLocalCLI(t, dir, "rev-parse", "HEAD"); got != result.ID {
			t.Fatalf("%q changed HEAD to %s", args, got)
		}
		if got := runLocalCLI(t, dir, "status", "-s"); got != before {
			t.Fatalf("%q changed status to %s", args, got)
		}
	}
	runLocalCLI(t, dir, "commit", "-m", "two", "--", "selected")
	put(t, dir, "selected", "initial\n")
	runLocalCLI(t, dir, "commit", "-m", "back", "--expect-tree", result.Tree, "--", "selected")
	if got, _ := commitTreeAndParents(t, dir); got != result.Tree {
		t.Fatalf("unexpected committed tree: %s", got)
	}
	if _, err := tryLocalCLI(t, dir, "commit", "-m", "empty", "--", "selected"); err == nil {
		t.Fatal("empty scope committed unrelated changes")
	}
}

func TestScopedCommitSkipsUnrelatedReads(t *testing.T) {
	dir := t.TempDir()
	runLocalCLI(t, dir, "init")
	put(t, dir, "a", "initial")
	put(t, dir, "oversized", "small")
	runLocalCLI(t, dir, "add", ".")
	runLocalCLI(t, dir, "commit", "-m", "base")
	must(t, os.Truncate(filepath.Join(dir, "oversized"), model.MaxObject+1))
	put(t, dir, "a", "new")
	runLocalCLI(t, dir, "commit", "-m", "only a", "--", "a")
	if got := runLocalCLI(t, dir, "diff", "--name-only", "HEAD~", "HEAD"); got != "a" {
		t.Fatalf("changed %s", got)
	}
}

func TestScopedCommitSparseAndMerge(t *testing.T) {
	repo := setupSparseMergeRepo(t, "shown/a")
	dir := repo.dir
	runLocalCLI(t, dir, "sparse", "set", "shown")
	put(t, dir, "shown/clean", "ours\n")
	if _, err := tryLocalCLI(t, dir, "commit", "-m", "bad", "--", "shown", "hidden"); err == nil {
		t.Fatal("accepted hidden selector")
	}
	runLocalCLI(t, dir, "commit", "-m", "visible", "--", ".")
	if got := runLocalCLI(t, dir, "diff", "--name-only", "HEAD~", "HEAD"); got != "shown/clean" {
		t.Fatalf("changed sparse paths: %s", got)
	}
	head := runLocalCLI(t, dir, "rev-parse", "HEAD")
	if _, err := tryLocalCLI(t, dir, "merge", "feature"); err == nil {
		t.Fatal("expected merge conflict")
	}
	put(t, dir, "shown/a", "resolved\n")
	if _, err := tryLocalCLI(t, dir, "commit", "-m", "partial", "--", "shown/a"); err == nil || !strings.Contains(err.Error(), "pending merge") {
		t.Fatalf("expected pending merge rejection: %v", err)
	}
	if got := runLocalCLI(t, dir, "rev-parse", "HEAD"); got != head {
		t.Fatalf("moved HEAD during merge: %s", got)
	}
	runLocalCLI(t, dir, "merge", "--abort")
}
