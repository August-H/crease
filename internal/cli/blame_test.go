package cli_test

import (
	"crease/internal/cli"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"crease/internal/workspace"
)

type attribution struct {
	Revision, Path string
	Total          int
	Lines          []struct {
		Line, Original int
		Commit, Text   string
	}
	Commits map[string]struct{ Author, Subject, Time string }
}

func TestBlameCommittedLinesAndHistory(t *testing.T) {
	dir := t.TempDir()
	runLocalCLI(t, dir, "init")
	const path = "a/file name"
	commit := func(text, subject string) string {
		put(t, dir, path, text)
		runLocalCLI(t, dir, "add", ".")
		runLocalCLI(t, dir, "commit", "-m", subject)
		return runLocalCLI(t, dir, "rev-parse", "HEAD")
	}
	root := commit("one\ntwo\nthree", "root")
	edit := commit("one\nTWO\nthree", "edit\n\nexplanation")
	head := commit("new\none\nTWO\nthree", "prepend")
	put(t, dir, path, "dirty")
	var result attribution
	must(t, json.Unmarshal([]byte(runLocalCLI(t, dir, "blame", "--json", "-L2,4", "--", path)), &result))
	if result.Revision != head || result.Path != path || result.Total != 4 || len(result.Lines) != 3 || len(result.Commits) != 2 {
		t.Fatalf("%+v", result)
	}
	for i, want := range []string{root, edit, root} {
		line := result.Lines[i]
		if line.Line != i+2 || line.Original != i+1 || line.Commit != want || line.Text != []string{"one", "TWO", "three"}[i] {
			t.Fatalf("%+v", line)
		}
	}
	if m := result.Commits[edit]; m.Author != "Tester" || m.Subject != "edit" || m.Time == "" {
		t.Fatalf("%+v", m)
	}
	if out := runLocalCLI(t, dir, "blame", "HEAD~2", "-L", "2", path); !strings.HasPrefix(out, root[:7]) || !strings.HasSuffix(out, " 2) two") {
		t.Fatal(out)
	}
	type region struct {
		Revision   string
		Start, End int
	}
	type page struct {
		History []struct {
			region
			Before *region
		}
		Next *region
	}
	var first, second page
	must(t, json.Unmarshal([]byte(runLocalCLI(t, dir, "blame", "--history", "--json", "-n1", "-L3", path)), &first))
	if len(first.History) != 1 || first.History[0].region != (region{edit, 2, 2}) || first.Next == nil || *first.Next != (region{root, 2, 2}) || first.History[0].Before == nil || *first.History[0].Before != *first.Next {
		t.Fatalf("%+v", first)
	}
	must(t, json.Unmarshal([]byte(runLocalCLI(t, dir, "blame", "--history", "--json", first.Next.Revision, "-L2", path)), &second))
	if len(second.History) != 1 || second.History[0].Revision != root || second.History[0].Before != nil || second.Next != nil {
		t.Fatalf("%+v", second)
	}
	if out := runLocalCLI(t, dir, "blame", "--history", "-L1", path); !strings.HasSuffix(out, " 1-1 prepend") || strings.Contains(out, "\n") {
		t.Fatal(out)
	}
	if get(t, dir, path) != "dirty" {
		t.Fatal("changed workspace")
	}
}

func TestBlameMerge(t *testing.T) {
	dir, ours, theirs := setupBlockedMergeRepo(t)
	if _, err := tryLocalCLI(t, dir, "merge", "feature"); err == nil {
		t.Fatal("expected conflict")
	}
	put(t, dir, "shown/a", "ours\nresolved\ntheirs\n")
	runLocalCLI(t, dir, "commit", "-m", "merge")
	var result attribution
	must(t, json.Unmarshal([]byte(runLocalCLI(t, dir, "blame", "--json", "shown/a")), &result))
	if len(result.Lines) != 3 {
		t.Fatalf("%+v", result)
	}
	for i, want := range []string{ours, result.Revision, theirs} {
		if line := result.Lines[i]; line.Commit != want || line.Original != []int{1, 2, 1}[i] {
			t.Fatalf("%+v", line)
		}
	}
	if got := runLocalCLI(t, dir, "blame", "--history", "-L3", "shown/a"); !strings.HasPrefix(got, result.Revision[:7]) || strings.Contains(got, "\n") {
		t.Fatal(got)
	}
}

func TestBlameBounds(t *testing.T) {
	dir := t.TempDir()
	runLocalCLI(t, dir, "init")
	put(t, dir, "-empty", "")
	put(t, dir, "text", "ok\n")
	put(t, dir, "large", strings.Repeat("x\n", 10001))
	put(t, dir, "binary", "a\x00b")
	put(t, dir, "invalid", "\xff")
	runLocalCLI(t, dir, "add", ".")
	runLocalCLI(t, dir, "commit", "-m", "root")
	for _, args := range [][]string{{}, {"../text"}, {"missing"}, {"binary"}, {"invalid"}, {"large"}, {"-L0", "text"}, {"-L1,2", "text"}, {"-L1", "-L1", "text"}, {"-L2,1", "text"}, {"-L1", "--", "-empty"}, {"--", "text", "large"}, {"-n1", "text"}, {"--history", "-n0", "text"}, {"--history", "-n1001", "text"}} {
		var out strings.Builder
		if err := cli.Run(append([]string{"-C", dir, "blame", "--json"}, args...), strings.NewReader(""), &out, io.Discard, "test"); err == nil || out.Len() != 0 {
			t.Fatalf("%v: %q %v", args, out.String(), err)
		}
	}
	if got := runLocalCLI(t, dir, "blame", "--json", "--", "-empty"); !strings.Contains(got, `"lines":[]`) {
		t.Fatal(got)
	}
	if got := runLocalCLI(t, dir, "blame", "-L10001", "large"); !strings.HasSuffix(got, " 10001) x") {
		t.Fatal(got)
	}
}

func TestBlameSparse(t *testing.T) {
	f := fixtureServer(t)
	src, dst := filepath.Join(f.root, "src"), filepath.Join(f.root, "dst")
	f.run(t, f.root, f.owner, "create", f.url, src)
	put(t, src, "visible/item", "visible")
	put(t, src, "hidden/a", "old\n")
	put(t, src, "hidden/b", "unrelated")
	f.run(t, src, f.owner, "add", ".")
	f.run(t, src, f.owner, "commit", "-m", "root")
	put(t, src, "hidden/a", "new\nold\n")
	f.run(t, src, f.owner, "commit", "-m", "edit")
	f.run(t, src, f.owner, "push")
	f.run(t, f.root, f.owner, "clone", f.url, dst, "--paths", "visible")
	got := f.run(t, dst, f.owner, "blame", "--json", "hidden/a")
	f.stop()
	if cached := f.run(t, dst, f.owner, "blame", "--json", "hidden/a"); got != cached {
		t.Fatal(cached)
	}
	if _, err := os.Stat(filepath.Join(dst, "hidden")); !os.IsNotExist(err) {
		t.Fatal("materialized sparse file")
	}
	w, err := workspace.Find(dst)
	must(t, err)
	defer w.Close()
	head, err := w.Head()
	must(t, err)
	files, err := w.Store.Snapshot(head)
	must(t, err)
	if w.Store.Exists(files["hidden/b"].ID) {
		t.Fatal("downloaded unrelated file")
	}
}
