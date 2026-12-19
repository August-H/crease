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

type replayResult struct {
	Operation, Branch, Head, Source, Parent, Tree, Plan, Patch, Commit string
	Changes                                                            []struct{ Path, Code string }
	Conflicts                                                          []string
}

func replayJSON(t *testing.T, dir string, args ...string) replayResult {
	t.Helper()
	out := runLocalCLI(t, dir, append(args, "--json")...)
	var result replayResult
	must(t, json.Unmarshal([]byte(out), &result))
	if result.Conflicts == nil || result.Changes == nil || result.Operation != args[0] || !model.ValidID(result.Source) {
		t.Fatalf("incomplete result %s", out)
	}
	return result
}

func TestReplayPinnedPatchAndRevert(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) string { return runLocalCLI(t, dir, args...) }
	run("init")
	put(t, dir, "file", "start\nmiddle\nend\n")
	run("add", ".")
	run("commit", "-m", "base")
	base := run("rev-parse", "HEAD")
	run("switch", "-c", "topic")
	put(t, dir, "file", "start\nmiddle\nEND\n")
	run("commit", "-m", "new ending")
	topic := run("rev-parse", "HEAD")
	run("switch", "main")
	original := "START\nmiddle\nend\n"
	put(t, dir, "file", original)
	run("commit", "-m", "new start")
	head := run("rev-parse", "HEAD")
	p := replayJSON(t, dir, "cherry-pick", "topic", "--dry-run", "--patch")
	if !model.ValidID(p.Plan) || p.Head != head || p.Parent != base || p.Source != topic || p.Branch != "main" || p.Commit != "" || !strings.Contains(p.Patch, "+END") || strings.Contains(p.Patch, "+START") {
		t.Fatalf("wrong preview %+v", p)
	}
	want := "START\nmiddle\nEND\n"
	w, err := workspace.Find(dir)
	must(t, err)
	if w.Store.Exists((model.Object{Type: "blob", Data: []byte(want)}).ID()) || w.Store.Exists(p.Tree) {
		t.Error("preview wrote proposed objects")
	}
	w.Close()
	run("switch", "-c", "other")
	if _, err := tryLocalCLI(t, dir, "cherry-pick", "topic", "--expect-plan", p.Plan); err == nil {
		t.Fatal("accepted plan for another branch")
	}
	run("switch", "main")
	for _, args := range [][]string{
		{"--expect-head", base}, {"--expect-branch", "other"}, {"--expect-plan", ""}, {"--expect-plan", topic}, {"-m1"},
	} {
		if _, err := tryLocalCLI(t, dir, append([]string{"cherry-pick", "topic"}, args...)...); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	if run("rev-parse", "HEAD") != head || get(t, dir, "file") != original {
		t.Fatal("preview or rejected guard applied changes")
	}
	applied := replayJSON(t, dir, "cherry-pick", topic, "--expect-plan", p.Plan)
	if applied.Tree != p.Tree || applied.Commit != run("rev-parse", "HEAD") || get(t, dir, "file") != want {
		t.Fatalf("result %+v", applied)
	}
	w, err = workspace.Find(dir)
	must(t, err)
	commit, err := w.Store.Commit(applied.Commit)
	must(t, err)
	w.Close()
	if !slices.Equal(commit.Parents, []string{head}) || commit.Tree != p.Tree || !strings.Contains(commit.Message, topic) {
		t.Fatalf("commit %+v", commit)
	}
	if noop := replayJSON(t, dir, "cherry-pick", "topic"); noop.Commit != "" || len(noop.Changes) != 0 || run("rev-parse", "HEAD") != applied.Commit {
		t.Fatalf("repeat %+v", noop)
	}
	undo := replayJSON(t, dir, "revert", "topic", "--dry-run", "--patch")
	reverted := replayJSON(t, dir, "revert", "topic", "--expect-plan", undo.Plan, "--patch")
	if reverted.Patch != undo.Patch || !strings.Contains(undo.Patch, "-END") || get(t, dir, "file") != original || run("rev-parse", "HEAD^") != applied.Commit {
		t.Fatalf("undo %+v", reverted)
	}
}

func TestReplayConflictDoesNotStartMerge(t *testing.T) {
	dir, head, _ := setupBlockedMergeRepo(t)
	p := replayJSON(t, dir, "cherry-pick", "feature", "--dry-run", "--patch")
	if !slices.Equal(p.Conflicts, []string{"shown/a"}) || len(p.Changes) != 3 || p.Plan != "" || p.Tree != "" || strings.Contains(p.Patch, "shown/a") {
		t.Fatalf("conflict preview %+v", p)
	}
	out, err := tryLocalCLI(t, dir, "cherry-pick", "feature", "--json")
	if err == nil {
		t.Fatal("applied conflict")
	}
	var result replayResult
	must(t, json.Unmarshal([]byte(out), &result))
	if !slices.Equal(result.Conflicts, p.Conflicts) || result.Commit != "" {
		t.Fatalf("conflict result %+v", result)
	}
	if status := readStatusJSON(t, dir); status.Head != head || !status.Clean || status.Merge != nil || get(t, dir, "hidden/edit") != "old\n" {
		t.Fatalf("partial changes %+v", status)
	}
	if _, err := tryLocalCLI(t, dir, "merge", "feature"); err == nil {
		t.Fatal("expected pending merge")
	}
	if _, err := tryLocalCLI(t, dir, "revert", "HEAD"); err == nil || !strings.Contains(err.Error(), "pending") {
		t.Fatalf("pending merge: %v", err)
	}
}

func TestReplayRootSparseAndBlockers(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) string { return runLocalCLI(t, dir, args...) }
	run("init")
	run("switch", "-c", "feature")
	put(t, dir, "visible", "content")
	put(t, dir, "hidden/file", "secret")
	run("add", ".")
	run("commit", "-m", "root")
	run("switch", "main")
	p := replayJSON(t, dir, "cherry-pick", "feature", "--dry-run", "--expect-head", "unborn")
	put(t, dir, "visible", "private")
	if _, err := tryLocalCLI(t, dir, "cherry-pick", "feature", "--expect-plan", p.Plan); err == nil || !strings.Contains(err.Error(), "untracked") || get(t, dir, "visible") != "private" {
		t.Fatalf("collision: %v", err)
	}
	must(t, os.Remove(filepath.Join(dir, "visible")))
	run("sparse", "set", "visible")
	applied := replayJSON(t, dir, "cherry-pick", "feature", "--expect-plan", p.Plan)
	if len(applied.Changes) != 2 || get(t, dir, "visible") != "content" {
		t.Fatalf("root result %+v", applied)
	}
	if _, err := os.Stat(filepath.Join(dir, "hidden/file")); !os.IsNotExist(err) {
		t.Fatalf("materialized sparse path: %v", err)
	}
	put(t, dir, "visible", "dirty")
	if _, err := tryLocalCLI(t, dir, "revert", "HEAD"); err == nil || get(t, dir, "visible") != "dirty" {
		t.Fatalf("dirty: %v", err)
	}
	put(t, dir, "visible", "content")
	undo := replayJSON(t, dir, "revert", "HEAD")
	if len(undo.Changes) != 2 || undo.Parent != "" || undo.Commit == "" {
		t.Fatalf("root revert %+v", undo)
	}
	if s := readStatusJSON(t, dir); !s.Clean || !slices.Equal(s.Sparse, []string{"visible"}) {
		t.Fatalf("after revert %+v", s)
	}
}

func TestReplayMergeParent(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) string { return runLocalCLI(t, dir, args...) }
	run("init")
	for _, path := range []string{"root", "incoming", "ours"} {
		if path == "incoming" {
			run("switch", "-c", "feature")
		} else if path == "ours" {
			run("switch", "main")
		}
		put(t, dir, path, path)
		run("add", path)
		run("commit", "-m", path)
	}
	run("merge", "feature")
	for _, args := range [][]string{{}, {"-m0"}, {"-m3"}, {"-m1", "--mainline", "2"}} {
		if _, err := tryLocalCLI(t, dir, append([]string{"revert", "HEAD"}, args...)...); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	one := replayJSON(t, dir, "revert", "-m1", "HEAD", "--dry-run")
	two := replayJSON(t, dir, "revert", "--mainline", "2", "HEAD", "--dry-run")
	if one.Plan == two.Plan || one.Parent != run("rev-parse", "HEAD^1") || two.Parent != run("rev-parse", "HEAD^2") || len(one.Changes) != 1 || one.Changes[0].Path != "incoming" || len(two.Changes) != 1 || two.Changes[0].Path != "ours" {
		t.Fatalf("plans %+v %+v", one, two)
	}
	run("revert", "-m1", "HEAD", "--expect-plan", one.Plan)
	run("cherry-pick", "-m1", "HEAD^")
	if get(t, dir, "incoming") != "incoming" || get(t, dir, "ours") != "ours" {
		t.Fatal("failed merge round trip")
	}
}
