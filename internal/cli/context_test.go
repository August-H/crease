package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"crease/internal/workspace"
)

type handoff struct {
	Branch, Head                          string
	Scope, Truncated, Blockers, Next      []string
	Changes                               []statusEntry
	ChangeCount, Untracked, ConflictCount int
	Merge                                 *struct{ Conflicts []string }
	Tasks                                 []struct{ Name, Claim, Owner, State string }
	Checkpoints                           []struct {
		ID      int64
		Subject string
	}
	History struct {
		Since   string
		Reached bool
		Scanned int
		Commits []struct{ ID, Subject string }
	}
}

func readContext(t *testing.T, dir string, args ...string) handoff {
	t.Helper()
	cmd := append([]string{"context", "--json"}, args...)
	raw := runLocalCLI(t, dir, cmd...)
	if again := runLocalCLI(t, dir, cmd...); raw != again {
		t.Fatalf("unstable handoff: %s vs %s", raw, again)
	}
	var r handoff
	must(t, json.Unmarshal([]byte(raw), &r))
	if r.Changes == nil || r.Tasks == nil || r.Checkpoints == nil || r.History.Commits == nil || r.Truncated == nil || len(r.Next) == 0 {
		t.Fatal(raw)
	}
	return r
}

func TestContextUnbornAndValidation(t *testing.T) {
	dir := t.TempDir()
	runLocalCLI(t, dir, "init")
	put(t, dir, "-notes", "private body")
	if r := readContext(t, dir, "--", "-notes"); r.Branch != "main" || r.Head != "" || r.Untracked != 1 || r.History.Scanned != 0 {
		t.Fatal(r)
	}
	if out := runLocalCLI(t, dir, "context"); !strings.Contains(out, "unborn") || strings.Contains(out, "private body") {
		t.Fatal(out)
	}
	for _, args := range [][]string{{"--limit", "0"}, {"--limit", "51"}, {"--since", ""}, {"--since", "HEAD"}, {"--since", "deadbeef"}, {"--since", "HEAD~101"}, {"--"}, {"notes"}, {"--", "../escape"}} {
		if out, err := tryLocalCLI(t, dir, append([]string{"context", "--json"}, args...)...); err == nil || json.Valid([]byte(out)) {
			t.Fatalf("%v: %s %v", args, out, err)
		}
	}
}

func TestContextScopedHandoff(t *testing.T) {
	dir := taskRepo(t)
	base := runLocalCLI(t, dir, "rev-parse", "HEAD")
	edit := taskEdit(t, dir, "api/file", "body")
	taskEdit(t, dir, "api2/other", "unrelated")
	runLocalCLI(t, dir, "task", "start", "worker", "--owner", "Ada", "--", "api/file")
	runLocalCLI(t, dir, "task", "start", "elsewhere", "--", "api2")
	runLocalCLI(t, dir, "checkpoint", "save", "-m", "first")
	runLocalCLI(t, dir, "checkpoint", "save", "-m", strings.Repeat("界", 60)+"\nprivate body")
	put(t, dir, "api/file", "local")
	put(t, dir, "api/new", "notes")
	put(t, dir, "api2/new", "elsewhere")
	sub := filepath.Join(dir, "api")
	r := readContext(t, sub, "--limit", "1", "--since", base, "--", ".")
	if !slices.Equal(r.Scope, []string{"api"}) || r.ChangeCount != 2 || r.Untracked != 1 || !slices.Equal(r.Changes, []statusEntry{{"M", "api/file"}}) || !slices.Equal(r.Truncated, []string{"changes", "checkpoints"}) {
		t.Fatal(r)
	}
	if len(r.Tasks) != 1 || r.Tasks[0].Owner != "Ada" || r.Tasks[0].Claim != "api/file" || len(r.Blockers) != 1 {
		t.Fatal(r)
	}
	if len(r.Checkpoints) != 1 || r.Checkpoints[0].ID != 2 || r.Checkpoints[0].Subject != strings.Repeat("界", 53)+"…" {
		t.Fatal(r)
	}
	h := r.History
	if h.Since != base || !h.Reached || h.Scanned != 2 || len(h.Commits) != 1 || h.Commits[0].ID != edit {
		t.Fatal(h)
	}
	if out := runLocalCLI(t, sub, "context", "--limit", "1", "--", "."); strings.Contains(out, "private body") || strings.Contains(out, "api2") || !strings.Contains(out, "Truncated:") || !strings.Contains(out, "crease task list") {
		t.Fatal(out)
	}
	runLocalCLI(t, dir, "task", "cancel", "worker")
	must(t, os.Remove(filepath.Join(sub, "file")))
	runLocalCLI(t, dir, "commit", "-m", "remove file", "--", "api/file")
	r = readContext(t, dir, "--since", "HEAD~1", "--", "api/file")
	if len(r.Tasks) != 0 || len(r.History.Commits) != 1 || r.History.Commits[0].Subject != "remove file" {
		t.Fatal(r)
	}
}

func TestContextMergeOutsideScope(t *testing.T) {
	dir, ours, _ := setupBlockedMergeRepo(t)
	if _, err := tryLocalCLI(t, dir, "merge", "feature"); err == nil {
		t.Fatal("expected conflict")
	}
	r := readContext(t, dir, "--since", "HEAD", "--", "hidden")
	if r.Head != ours || r.Merge == nil || !slices.Equal(r.Merge.Conflicts, []string{"shown/a"}) || r.ConflictCount != 1 || len(r.Blockers) == 0 || r.History.Scanned != 0 {
		t.Fatal(r)
	}
	if _, err := tryLocalCLI(t, dir, "context", "--since", "feature"); err == nil {
		t.Fatal("accepted non-ancestor")
	}
}

func TestContextBoundsUnmatchedHistory(t *testing.T) {
	dir := taskRepo(t)
	w, err := workspace.Find(dir)
	must(t, err)
	head, err := w.Head()
	must(t, err)
	c, err := w.Store.Commit(head)
	must(t, err)
	for range 101 {
		c.Parents = []string{head}
		head, err = w.Store.PutJSON("commit", c)
		must(t, err)
	}
	must(t, w.Store.Flush())
	_, err = w.DB.Exec("UPDATE branches SET head=? WHERE name='main'", head)
	must(t, err)
	w.Close()
	r := readContext(t, dir, "--", "missing")
	if r.History.Scanned != 100 || r.History.Reached || len(r.History.Commits) != 0 || !slices.Equal(r.Truncated, []string{"history"}) {
		t.Fatal(r)
	}
}
