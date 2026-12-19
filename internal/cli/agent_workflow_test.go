package cli_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestAgentWorktreeReviewAndIntegration(t *testing.T) {
	root := t.TempDir()
	main := filepath.Join(root, "project")
	runLocalCLI(t, root, "init", main)
	put(t, main, "src/api", "original\n")
	put(t, main, "config", "shared\n")
	runLocalCLI(t, main, "add", ".")
	runLocalCLI(t, main, "commit", "-m", "base")
	base := readStatusJSON(t, main).Head

	// Both workers start from the same revision. Their edits to the same
	// tracked config are local to each worker and outside the reviewed scope.
	type worker struct{ branch, path, dir, tip string }
	workers := []worker{
		{branch: "agent/api", path: "src/api", dir: filepath.Join(root, "api")},
		{branch: "agent/docs", path: "docs/usage", dir: filepath.Join(root, "docs")},
	}
	for _, w := range workers {
		runLocalCLI(t, main, "worktree", "add", "-b", w.branch, w.dir, base)
		put(t, w.dir, "config", w.branch+" private\n")
		put(t, w.dir, w.path, w.branch+" published\n")
		runLocalCLI(t, w.dir, "add", w.path)
	}

	// An untracked parent file collides with the second worker's addition.
	// Review must still work before the user moves that file out of the way.
	put(t, main, "docs/usage", "local draft\n")
	for i := range workers {
		w := &workers[i]
		p := preview(t, w.dir, "--", w.path)
		if !p.Committable || p.Head != base || p.Branch != w.branch || len(p.Changes) != 1 || p.Changes[0].After == nil {
			t.Fatalf("unexpected commit plan: %+v", p)
		}
		out := runLocalCLI(t, w.dir, "commit", "--json", "-m", w.branch,
			"--expect-plan", p.Plan, "--", w.path)
		var commit struct{ ID, Tree string }
		must(t, json.Unmarshal([]byte(out), &commit))
		if commit.Tree != p.Tree || commit.ID == "" {
			t.Fatalf("unexpected commit: %s", out)
		}
		w.tip = commit.ID
		runLocalCLI(t, main, "worktree", "collect", w.dir, "--expect-head", w.tip)
		if get(t, w.dir, "config") != w.branch+" private\n" || runLocalCLI(t, w.dir, "diff", "--name-only") != "config" {
			t.Fatalf("worker %s lost private changes", w.branch)
		}
		// A collected branch must remain usable without its source directory.
		must(t, os.Rename(w.dir, w.dir+"-offline"))
		var review diffReport
		out = runLocalCLI(t, main, "diff", "--json", base, w.branch)
		must(t, json.Unmarshal([]byte(out), &review))
		if review.Base != base || review.Head == nil || *review.Head != w.tip || len(review.Changes) != 1 ||
			review.Changes[0].Path != w.path || review.Changes[0].After == nil || review.Changes[0].After.ID != p.Changes[0].After.ID {
			t.Fatalf("review differs from worker preview: %s", out)
		}
	}
	if s := readStatusJSON(t, main); s.Branch != "main" || s.Head != base || len(s.Changes) != 1 || s.Changes[0] != (statusEntry{"?", "docs/usage"}) {
		t.Fatalf("collection altered parent: %+v", s)
	}

	first := readMergePlan(t, main, workers[0].branch)
	if first.Strategy != "fast-forward" || first.Head != base || first.Other != workers[0].tip {
		t.Fatalf("expected fast-forward: %+v", first)
	}
	runLocalCLI(t, main, "merge", "--expect-head", first.Head, first.Other)
	if _, err := tryLocalCLI(t, main, "merge", "--dry-run", "--json", workers[1].branch); err == nil {
		t.Fatal("merge preview missed the untracked collision")
	}
	if get(t, main, "docs/usage") != "local draft\n" {
		t.Fatal("local draft overwritten")
	}
	must(t, os.Rename(filepath.Join(main, "docs/usage"), filepath.Join(root, "draft")))
	second := readMergePlan(t, main, workers[1].branch)
	if second.Strategy != "merge" || second.Head != first.Other || second.Base != base || second.Other != workers[1].tip || len(second.Conflicts) != 0 {
		t.Fatalf("expected clean three-way merge: %+v", second)
	}
	runLocalCLI(t, main, "merge", "--expect-head", second.Head, second.Other)
	for i, w := range workers {
		if get(t, main, w.path) != w.branch+" published\n" || runLocalCLI(t, main, "rev-parse", fmt.Sprintf("HEAD^%d", i+1)) != w.tip {
			t.Fatalf("missing contents or parent for %s", w.branch)
		}
	}
	if s := readStatusJSON(t, main); !s.Clean || s.Branch != "main" || get(t, main, "config") != "shared\n" {
		t.Fatalf("unexpected integrated workspace: %+v", s)
	}
	runLocalCLI(t, main, "fsck")
}
