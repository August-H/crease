package cli_test

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
)

func TestCollectPinsBothTipsAndNeverMovesCheckout(t *testing.T) {
	root := t.TempDir()
	main, worker := filepath.Join(root, "project"), filepath.Join(root, "agent")
	run := func(args ...string) string { t.Helper(); return runLocalCLI(t, main, args...) }
	runLocalCLI(t, root, "init", main)
	put(t, main, "src/a", "base")
	run("add", ".")
	run("commit", "-m", "initial")
	base := run("rev-parse", "HEAD")
	run("worktree", "add", "-b", "worker", worker)
	put(t, main, "src/a", "private")
	put(t, main, "personal", "untracked")
	before := run("status", "--json")
	collect := func(args ...string) string {
		t.Helper()
		out := run(append([]string{"worktree", "collect", worker, "--json"}, args...)...)
		var result struct{ Path, Branch, Base, Head string }
		must(t, json.Unmarshal([]byte(out), &result))
		if result.Base != base || result.Branch != "worker" || result.Head != run("rev-parse", "worker") || result.Path == "" {
			t.Fatalf("bad collect: %s", out)
		}
		return result.Head
	}
	reject := func(dir string, args ...string) {
		t.Helper()
		meta := readRepoMeta(t, main)
		if out, err := tryLocalCLI(t, main, append([]string{"worktree", "collect", dir, "--json"}, args...)...); err == nil {
			t.Fatalf("accepted invalid collect %v: %s", args, out)
		}
		if got := readRepoMeta(t, main); !reflect.DeepEqual(meta, got) {
			t.Fatalf("rejected collection changed refs: %+v", got)
		}
	}
	reject(worker)
	edit := func(content string) string {
		t.Helper()
		put(t, worker, "src/a", content)
		runLocalCLI(t, worker, "commit", "-m", content)
		return runLocalCLI(t, worker, "rev-parse", "HEAD")
	}
	first := edit("first")
	reject(filepath.Join(worker, "src"))
	reject(worker, "--expect-head", base)
	reject(worker, "--expect-previous", base)
	reject(worker, "--expect-head", first[:7])
	put(t, worker, "src/a", "unfinished")
	if collect("--expect-head", first) != first || run("show", "worker:src/a") != "first" {
		t.Fatal("collected working edits")
	}
	m := readRepoMeta(t, main)
	if collect() != first || !reflect.DeepEqual(m, readRepoMeta(t, main)) {
		t.Fatal("retry was not idempotent")
	}
	second := edit("second")
	reject(worker)
	reject(worker, "--expect-previous", base)
	reject(worker, "--expect-previous", first, "--expect-head", first)
	if collect("--expect-previous", first, "--expect-head", second) != second {
		t.Fatal("did not fast-forward")
	}
	if run("status", "--json") != before || get(t, main, "src/a") != "private" || get(t, main, "personal") != "untracked" {
		t.Fatal("parent checkout changed")
	}
	run("fsck")
	runLocalCLI(t, worker, "switch", "-c", "unexpected")
	reject(worker)
	runLocalCLI(t, worker, "switch", "worker")
	run("commit", "-m", "original work")
	run("switch", "worker")
	edit("third")
	reject(worker, "--expect-previous", second)
}

func TestCollectRejectsDivergentBranch(t *testing.T) {
	root := t.TempDir()
	main, worker := filepath.Join(root, "project"), filepath.Join(root, "worker")
	runLocalCLI(t, root, "init", main)
	put(t, main, "a", "base")
	runLocalCLI(t, main, "add", ".")
	runLocalCLI(t, main, "commit", "-m", "base")
	runLocalCLI(t, main, "worktree", "add", "-b", "work", worker)
	for _, dir := range []string{main, worker} {
		put(t, dir, "a", dir)
		runLocalCLI(t, dir, "commit", "-m", dir)
	}
	runLocalCLI(t, main, "branch", "work")
	old := runLocalCLI(t, main, "rev-parse", "work")
	if _, err := tryLocalCLI(t, main, "worktree", "collect", worker, "--expect-previous", old); err == nil {
		t.Fatal("collected divergent branch")
	}
	if got := runLocalCLI(t, main, "rev-parse", "work"); got != old {
		t.Fatal("rewrote review branch")
	}
}
