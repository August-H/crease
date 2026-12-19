package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"crease/internal/model"
	"crease/internal/workspace"
)

func TestHistoryJSONFirstParentAndShow(t *testing.T) {
	dir := t.TempDir()
	runLocalCLI(t, dir, "init")
	if got := runLocalCLI(t, dir, "log", "--json"); got != `{"commits":[],"next":null}` {
		t.Fatalf("unborn history: %s", got)
	}
	dir, ours, theirs := setupBlockedMergeRepo(t)
	if _, err := tryLocalCLI(t, dir, "merge", "feature"); err == nil {
		t.Fatal("expected conflict")
	}
	put(t, dir, "shown/a", "resolved")
	message := "merge\n\nfull text <&>"
	runLocalCLI(t, dir, "commit", "-m", message)
	head := runLocalCLI(t, dir, "rev-parse", "HEAD")
	type entry struct {
		ID string
		model.Commit
	}
	type page struct {
		Commits []entry
		Next    *string
	}
	var first, second page
	must(t, json.Unmarshal([]byte(runLocalCLI(t, dir, "log", "--json", "-n1")), &first))
	if len(first.Commits) != 1 || first.Next == nil || *first.Next != ours {
		t.Fatalf("first page: %+v", first)
	}
	c := first.Commits[0]
	if c.ID != head || c.Message != message || !slices.Equal(c.Parents, []string{ours, theirs}) || !model.ValidID(c.Tree) || c.Time == "" || c.Author != "Tester" {
		t.Fatalf("bad metadata: %+v", c)
	}
	must(t, json.Unmarshal([]byte(runLocalCLI(t, dir, "log", *first.Next, "--json")), &second))
	if len(second.Commits) != 2 || second.Next != nil || second.Commits[0].ID != ours || second.Commits[1].ID != runLocalCLI(t, dir, "rev-parse", "HEAD~2") {
		t.Fatalf("second page: %+v", second)
	}
	var show struct {
		entry
		Changes []struct{ Code, Path string }
	}
	must(t, json.Unmarshal([]byte(runLocalCLI(t, dir, "show", "--json")), &show))
	if show.ID != head || show.Message != message || len(show.Changes) != 4 || show.Changes[0].Path != "hidden/added" || show.Changes[0].Code != "A" || show.Changes[3].Path != "shown/a" {
		t.Fatalf("bad merge show: %+v", show)
	}
	for _, arg := range []string{"--oneline", "--decorate", "--no-decorate"} {
		if out, err := tryLocalCLI(t, dir, "log", "--json", arg); err == nil || out != "" {
			t.Fatalf("accepted %s: %q, %v", arg, out, err)
		}
	}
}

func TestShowFileRaw(t *testing.T) {
	dir := t.TempDir()
	runLocalCLI(t, dir, "init")
	data := "\xff\x00\n\nlog\r\n\x00"
	put(t, dir, "dir/file name", data)
	runLocalCLI(t, dir, "add", ".")
	runLocalCLI(t, dir, "commit", "-m", "root")
	put(t, dir, "dir/file name", "workspace")
	if out, err := tryLocalCLI(t, filepath.Join(dir, "dir"), "show", "HEAD:dir/file name"); err != nil || out != data {
		t.Fatalf("raw file: %q %v", out, err)
	}
	for _, arg := range []string{"HEAD:", ":dir/file name", "HEAD:dir", "HEAD:dir/file name/sub", "HEAD:missing", "HEAD:../file", "HEAD:./dir/file name", "HEAD:/root", "HEAD:.crease/lock"} {
		if out, err := tryLocalCLI(t, dir, "show", arg); err == nil || out != "" {
			t.Fatalf("accepted %s: %q %v", arg, out, err)
		}
	}
	if _, err := tryLocalCLI(t, dir, "show", "HEAD:dir/file name", "--json"); err == nil {
		t.Fatal("mixed raw and JSON output")
	}
	if get(t, dir, "dir/file name") != "workspace" {
		t.Fatal("overwrote workspace")
	}
}

func TestShowFileDeferred(t *testing.T) {
	f := fixtureServer(t)
	src, dst := filepath.Join(f.root, "src"), filepath.Join(f.root, "dst")
	f.run(t, f.root, f.owner, "create", f.url, src)
	put(t, src, "visible/item", "visible")
	put(t, src, "hidden/a", "old\n")
	put(t, src, "hidden/b", "stay deferred")
	f.run(t, src, f.owner, "add", ".")
	f.run(t, src, f.owner, "commit", "-m", "root")
	put(t, src, "hidden/a", "new")
	f.run(t, src, f.owner, "commit", "-m", "change")
	f.run(t, src, f.owner, "push")
	f.run(t, f.root, f.owner, "clone", f.url, dst, "--paths", "visible")
	checkCached := func(want bool) {
		t.Helper()
		w, err := workspace.Find(dst)
		must(t, err)
		defer w.Close()
		head, err := w.Head()
		must(t, err)
		c, err := w.Store.Commit(head)
		must(t, err)
		files, err := w.Store.Snapshot(c.Parents[0])
		must(t, err)
		if w.Store.Exists(files["hidden/a"].ID) != want || w.Store.Exists(files["hidden/b"].ID) {
			t.Fatal("unexpected lazy download")
		}
	}
	f.run(t, dst, f.owner, "show", "HEAD~", "--json")
	f.run(t, dst, f.owner, "log", "--json")
	checkCached(false)
	if got := f.run(t, dst, f.owner, "show", "HEAD~:hidden/a"); got != "old\n" {
		t.Fatalf("deferred file: %q", got)
	}
	checkCached(true)
	f.stop()
	f.run(t, dst, f.owner, "show", "--json")
	if got := f.run(t, dst, f.owner, "show", "HEAD~:hidden/a"); got != "old\n" {
		t.Fatalf("cached file: %q", got)
	}
	if _, err := os.Stat(filepath.Join(dst, "hidden")); !os.IsNotExist(err) {
		t.Fatalf("materialized hidden file: %v", err)
	}
}
