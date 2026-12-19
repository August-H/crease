package cli_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"crease/internal/cli"
	"crease/internal/model"
	"crease/internal/objectstore"
	"crease/internal/workspace"
)

type diffReport struct {
	Base    string
	Head    *string
	Changes []struct {
		Path, Code    string
		Before, After *objectstore.File
	}
}

func TestScopedDiff(t *testing.T) {
	root := t.TempDir()
	runLocalCLI(t, root, "init")
	put(t, root, "dir/a", "old\n")
	put(t, root, "dir/gone", "gone\n")
	put(t, root, "dir2/b", "unrelated\n")
	runLocalCLI(t, root, "add", ".")
	runLocalCLI(t, root, "commit", "-m", "base")
	base := runLocalCLI(t, root, "rev-parse", "HEAD")
	put(t, root, "dir/a", "new\n")
	put(t, root, "dir/-new", "hello\n")
	must(t, os.Remove(filepath.Join(root, "dir/gone")))
	put(t, root, "dir2/b", "other\n")
	runLocalCLI(t, root, "add", "dir")
	dir := filepath.Join(root, "dir")
	if got := runLocalCLI(t, dir, "diff", "--name-status", "--", "."); got != "A\tdir/-new\nM\tdir/a\nD\tdir/gone" {
		t.Fatalf("status: %s", got)
	}
	if got := runLocalCLI(t, dir, "diff", "--name-only", "--", "-new", "gone", "gone"); got != "dir/-new\ndir/gone" {
		t.Fatalf("names: %s", got)
	}
	if got := runLocalCLI(t, root, "diff", "--stat", "--", "dir"); !strings.Contains(got, "3 files changed") || strings.Contains(got, "dir2") {
		t.Fatalf("stat: %s", got)
	}
	out, err := tryLocalCLI(t, root, "diff", "--json", "--exit-code", "--", "dir")
	var exit *cli.ExitError
	if !errors.As(err, &exit) || cli.FormatError(err) != "" {
		t.Fatalf("exit status: %v", err)
	}
	var report diffReport
	must(t, json.Unmarshal([]byte(out), &report))
	if report.Base != base || report.Head != nil || !strings.Contains(out, `"head":null`) || len(report.Changes) != 3 {
		t.Fatalf("working report: %s", out)
	}
	add, edit, del := report.Changes[0], report.Changes[1], report.Changes[2]
	if add.Path != "dir/-new" || add.Code != "A" || add.Before != nil || add.After == nil ||
		edit.Path != "dir/a" || edit.Code != "M" || edit.Before == nil || edit.After == nil ||
		edit.Before.ID == edit.After.ID || !model.ValidID(edit.After.ID) || edit.After.Mode != "file" ||
		del.Code != "D" || del.Before == nil || del.After != nil {
		t.Fatalf("change details: %s", out)
	}
	if got := runLocalCLI(t, root, "diff", "--json", "--exit-code", "--", "none"); !strings.Contains(got, `"changes":[]`) {
		t.Fatalf("empty result: %s", got)
	}
	for _, args := range [][]string{{"--"}, {"--", "../outside"}, {"--json", "--name-only"}, {"--json", "--stat"}, {"--json", "--name-status"}} {
		if _, err := tryLocalCLI(t, root, append([]string{"diff"}, args...)...); err == nil {
			t.Fatalf("accepted invalid arguments %q", args)
		}
	}
	runLocalCLI(t, root, "commit", "-m", "second")
	head := runLocalCLI(t, root, "rev-parse", "HEAD")
	out = runLocalCLI(t, dir, "diff", "HEAD~", "HEAD", "--json", "--", "a")
	must(t, json.Unmarshal([]byte(out), &report))
	if report.Base != base || report.Head == nil || *report.Head != head || len(report.Changes) != 1 || report.Changes[0].Path != "dir/a" {
		t.Fatalf("revision report: %s", out)
	}
	if got := runLocalCLI(t, root, "diff", "HEAD~", "--name-only", "--", "dir/gone"); got != "dir/gone" {
		t.Fatalf("historical deletion: %s", got)
	}
	// A special file elsewhere must not prevent reading this path.
	must(t, os.Remove(filepath.Join(root, "dir2/b")))
	must(t, os.Mkdir(filepath.Join(root, "dir2/b"), 0755))
	put(t, root, "dir/a", "working\n")
	if got := runLocalCLI(t, dir, "diff", "--", "a"); !strings.Contains(got, "-new\n+working") || strings.Contains(got, "dir2") {
		t.Fatalf("scoped patch: %s", got)
	}
}

func TestScopedDiffDuringSparseMerge(t *testing.T) {
	dir, _, _ := setupBlockedMergeRepo(t)
	runLocalCLI(t, dir, "sparse", "set", "shown")
	if _, err := tryLocalCLI(t, dir, "merge", "feature"); err == nil {
		t.Fatal("expected merge conflict")
	}
	if got := runLocalCLI(t, dir, "diff", "--", "hidden/edit"); !strings.Contains(got, "-old\n+new") {
		t.Fatalf("hidden incoming patch: %s", got)
	}
	put(t, dir, "shown/a", "resolved\n")
	if got := runLocalCLI(t, dir, "diff", "--name-only", "--", "shown"); got != "shown/a" {
		t.Fatalf("pending resolution: %s", got)
	}
}

func TestDiffJSONDeferredBlob(t *testing.T) {
	dir := t.TempDir()
	w, err := workspace.Init(dir)
	must(t, err)
	// Simulate a lazy historical commit without either a blob or a remote.
	id := (model.Object{Type: "blob", Data: []byte("unavailable")}).ID()
	tree, err := w.Store.WriteTree(objectstore.Snapshot{"old": {ID: id, Mode: "file"}})
	must(t, err)
	head, err := w.Store.PutJSON("commit", model.Commit{Tree: tree, Parents: []string{}, Author: "Test", Message: "deferred", Time: "2026-01-01T00:00:00Z"})
	must(t, err)
	must(t, w.Store.Flush())
	_, err = w.DB.Exec("INSERT INTO branches VALUES ('history', ?)", head)
	must(t, err)
	w.Close()
	out := runLocalCLI(t, dir, "diff", "--json", "history", "HEAD", "--", "old")
	var report diffReport
	must(t, json.Unmarshal([]byte(out), &report))
	if report.Base != head || report.Head == nil || *report.Head != "" || len(report.Changes) != 1 || report.Changes[0].Before.ID != id {
		t.Fatalf("deferred report: %s", out)
	}
}
