package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"crease/internal/workspace"
)

func TestWorktreeAddIsolatedSparseRevision(t *testing.T) {
	root := t.TempDir()
	src, dst := filepath.Join(root, "repo"), filepath.Join(root, "agents", "one")
	runLocalCLI(t, root, "init", src)
	for _, key := range []string{"user.name", "user.email", "author"} {
		runLocalCLI(t, src, "config", key, "test-"+key)
	}
	runLocalCLI(t, src, "remote", "add", "origin", "ssh://localhost:2222/local")
	putMode(t, src, "selected/tool", "first\n", 0755)
	put(t, src, "hidden/file", "other\n")
	runLocalCLI(t, src, "add", ".")
	runLocalCLI(t, src, "commit", "-m", "base")
	base := runLocalCLI(t, src, "rev-parse", "HEAD")
	put(t, src, "selected/tool", "second\n")
	runLocalCLI(t, src, "commit", "-m", "later")
	runLocalCLI(t, src, "sparse", "set", "selected")
	put(t, src, "selected/tool", "dirty\n")
	put(t, src, "selected/added", "new\n")
	runLocalCLI(t, src, "add", "selected/added")
	put(t, src, "selected/private", "not tracked\n")
	before := readRepoMeta(t, src)
	status := runLocalCLI(t, src, "status", "--json")
	out := runLocalCLI(t, filepath.Join(src, "selected"), "worktree", "add", "-b", "agent/one", filepath.Join("..", "..", "agents", "one"), "HEAD~", "--json")
	var result struct{ Path, Branch, Base, Head string }
	must(t, json.Unmarshal([]byte(out), &result))
	real, err := filepath.EvalSymlinks(dst)
	must(t, err)
	if result.Path != real || result.Branch != "agent/one" || result.Base != base || result.Head != base {
		t.Fatalf("unexpected worktree result: %s", out)
	}
	if got := runLocalCLI(t, dst, "branch"); got != "* agent/one" {
		t.Fatalf("unexpected child branches: %s", got)
	}
	if got := runLocalCLI(t, dst, "remote"); got != "" {
		t.Fatalf("inherited source remote: %s", got)
	}
	if got := get(t, dst, "selected/tool"); got != "first\n" {
		t.Fatalf("got unexpected file: %q", got)
	}
	assertExecMode(t, dst, "selected/tool", true)
	for _, path := range []string{"hidden/file", "selected/added", "selected/private"} {
		if _, err := os.Lstat(filepath.Join(dst, path)); !os.IsNotExist(err) {
			t.Fatalf("copied %q: %v", path, err)
		}
	}
	if got := runLocalCLI(t, dst, "sparse"); got != "selected" {
		t.Fatalf("child sparse selection: %s", got)
	}
	w, err := workspace.Find(dst)
	must(t, err)
	for key, want := range map[string]string{"worktree.branch": "agent/one", "worktree.base": base, "user.name": "test-user.name", "user.email": "test-user.email", "author": "test-author"} {
		if got := w.Config(key); got != want {
			t.Errorf("child setting %q = %q, want %q", key, got, want)
		}
	}
	w.Close()
	runLocalCLI(t, dst, "fsck")
	put(t, dst, "selected/tool", "child edit\n")
	runLocalCLI(t, dst, "commit", "-m", "agent")
	if got := get(t, src, "selected/tool"); got != "dirty\n" {
		t.Fatalf("source changed: %q", got)
	}
	if !reflect.DeepEqual(before, readRepoMeta(t, src)) || runLocalCLI(t, src, "status", "--json") != status {
		t.Fatal("worktree operations changed source state")
	}
}

func TestWorktreeAddRefusesUnsafeDestinationsAndBranches(t *testing.T) {
	root := t.TempDir()
	src, dst := filepath.Join(root, "repo"), filepath.Join(root, "new")
	runLocalCLI(t, root, "init", src)
	reject := func(name, path string, extra ...string) {
		t.Helper()
		args := append([]string{"worktree", "add", "-b", name, path, "--json"}, extra...)
		if out, err := runCLI(t, src, args...); err == nil || out != "" {
			t.Fatalf("expected rejection for %v, got %q, %v", args, out, err)
		}
	}
	reject("task", dst)
	put(t, src, "a", "base")
	runLocalCLI(t, src, "add", ".")
	runLocalCLI(t, src, "commit", "-m", "base")
	runLocalCLI(t, src, "branch", "existing")
	for _, branch := range []string{"", "main", "existing", "HEAD", "FETCH_HEAD", "bad..name", "origin/feature", "remote/feature", runLocalCLI(t, src, "rev-parse", "HEAD")} {
		reject(branch, dst)
	}
	reject("task", dst, "not-a-revision")
	if _, err := os.Lstat(dst); !os.IsNotExist(err) {
		t.Fatalf("invalid request created directory: %v", err)
	}
	reject("task", filepath.Join(src, "nested", "one"))
	if _, err := os.Lstat(filepath.Join(src, "nested")); !os.IsNotExist(err) {
		t.Fatalf("nested destination left traces: %v", err)
	}
	must(t, os.Mkdir(dst, 0755))
	reject("task", dst)
	put(t, dst, "keep", "mine")
	reject("task", dst)
	if got := get(t, dst, "keep"); got != "mine" {
		t.Fatalf("overwrote file: %q", got)
	}
	if _, err := os.Lstat(filepath.Join(dst, ".crease")); !os.IsNotExist(err) {
		t.Fatalf("existing directory changed: %v", err)
	}
	link := filepath.Join(root, "alias")
	if err := os.Symlink(src, link); err != nil {
		t.Logf("cannot create symlink: %v", err)
		return
	}
	reject("task", filepath.Join(link, "nested", "one"))
	if _, err := os.Lstat(filepath.Join(src, "nested")); !os.IsNotExist(err) {
		t.Fatalf("symlinked destination left traces: %v", err)
	}
}

func TestWorktreeAddLazyHistoricalSelection(t *testing.T) {
	f := fixtureServer(t)
	src, clone := filepath.Join(f.root, "src"), filepath.Join(f.root, "clone")
	f.run(t, f.root, f.owner, "create", f.url, src)
	for _, v := range []string{"first", "second", "third"} {
		put(t, src, "item", v)
		f.run(t, src, f.owner, "add", "item")
		f.run(t, src, f.owner, "commit", "-m", v)
	}
	f.run(t, src, f.owner, "push")
	f.run(t, f.root, f.owner, "clone", f.url, clone)
	worker := filepath.Join(f.root, "worker")
	f.run(t, clone, f.owner, "worktree", "add", "-b", "review", worker, "HEAD~")
	if got := get(t, worker, "item"); got != "second" {
		t.Fatalf("wrong revision: %q", got)
	}
	f.stop()
	failed := filepath.Join(f.root, "offline")
	runLocalCLI(t, clone, "remote", "remove", "origin")
	if _, err := tryLocalCLI(t, clone, "worktree", "add", "-b", "offline", failed, "HEAD~2"); err == nil {
		t.Fatal("expected missing historical blob")
	}
	if _, err := os.Stat(failed); !os.IsNotExist(err) {
		t.Fatalf("reserved destination before fetching: %v", err)
	}
}
