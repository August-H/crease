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

func taskRepo(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "coordinator")
	runLocalCLI(t, filepath.Dir(dir), "init", dir)
	put(t, dir, "base", "v1")
	runLocalCLI(t, dir, "add", ".")
	runLocalCLI(t, dir, "commit", "-m", "initial")
	return dir
}
func taskJSON[T any](t *testing.T, dir string, args ...string) T {
	t.Helper()
	var v T
	out := runLocalCLI(t, dir, append([]string{"task", args[0], "--json"}, args[1:]...)...)
	must(t, json.Unmarshal([]byte(out), &v))
	return v
}
func taskEdit(t *testing.T, worker, path, value string) string {
	t.Helper()
	put(t, worker, path, value)
	runLocalCLI(t, worker, "add", path)
	runLocalCLI(t, worker, "commit", "-m", "update "+path, "--", path)
	return runLocalCLI(t, worker, "rev-parse", "HEAD")
}
func taskReject(t *testing.T, dir, reason string, args ...string) {
	t.Helper()
	if out, err := tryLocalCLI(t, dir, append([]string{"task"}, args...)...); err == nil || !strings.Contains(err.Error(), reason) {
		t.Fatalf("%v, expected %q: %s %v", args, reason, out, err)
	}
}

func TestTaskCheckProcess(t *testing.T) {
	if os.Getenv("CREASE_TEST_TASK_CHECK") != "yes" {
		return
	}
	for _, name := range []string{"api/main", "tests/spec"} {
		if get(t, ".", name) != "ready" {
			t.Fatalf("incomplete candidate %s", name)
		}
	}
	if !model.ValidID(os.Getenv("CREASE_CANDIDATE")) {
		t.Fatal("missing candidate")
	}
	if _, err := os.Stat("private"); !os.IsNotExist(err) {
		t.Fatal("private file copied")
	}
	must(t, os.WriteFile("base", []byte("mutated by test"), 0644))
	if os.Getenv("CREASE_TEST_TASK_FAIL") == "yes" {
		t.Fatal("check failure")
	}
}

func TestTaskBatchAndCandidateChecks(t *testing.T) {
	dir := taskRepo(t)
	base := runLocalCLI(t, dir, "rev-parse", "HEAD")
	put(t, dir, "private", "keep")
	for _, name := range []string{"api", "tests"} {
		item := taskJSON[workspace.Task](t, dir, "start", name, "--owner", "author", "--require", "unit", "--", name)
		if item.State != "active" || item.Base != base || item.Owner != "author" {
			t.Fatal(item)
		}
		file := map[string]string{"api": "api/main", "tests": "tests/spec"}[name]
		tip := taskEdit(t, item.Path, file, "ready")
		put(t, item.Path, "base", "private worker edit")
		taskReject(t, dir, "HEAD changed", "submit", name, "--expect-head", base)
		s := taskJSON[workspace.Task](t, dir, "submit", name, "--expect-head", tip)
		if s.State != "submitted" || s.Head != tip || runLocalCLI(t, dir, "rev-parse", "@"+name) != tip {
			t.Fatal(s)
		}
		again := taskJSON[workspace.Task](t, dir, "submit", name, "--expect-head", tip)
		if again.Updated != s.Updated {
			t.Fatal("retry changed submission")
		}
		must(t, os.Rename(item.Path, item.Path+".offline"))
	}
	type plan struct {
		workspace.TaskPlan
		Changes []json.RawMessage
		Patch   string
	}
	p := taskJSON[plan](t, dir, "plan", "api", "tests", "--patch")
	if !model.ValidID(p.Candidate) || len(p.Changes) != 2 || !strings.Contains(p.Patch, "+ready") || !slices.Equal(p.Required, []string{"unit"}) {
		t.Fatal(p)
	}
	if again := taskJSON[plan](t, dir, "plan", "api", "tests"); again.Candidate != p.Candidate {
		t.Fatal("unstable candidate")
	}
	taskReject(t, dir, "missing required", "land", p.Candidate)
	exe, err := os.Executable()
	must(t, err)
	t.Setenv("CREASE_TEST_TASK_CHECK", "yes")
	cmd := []string{"check", p.Candidate, "--name", "unit", "--", exe, "-test.run=^TestTaskCheckProcess$"}
	t.Setenv("CREASE_TEST_TASK_FAIL", "yes")
	taskReject(t, dir, "failed", cmd...)
	taskReject(t, dir, "has not passed", "land", p.Candidate)
	t.Setenv("CREASE_TEST_TASK_FAIL", "no")
	result := taskJSON[workspace.TaskCheck](t, dir, cmd...)
	if result.Status != "passed" || result.Candidate != p.Candidate {
		t.Fatal(result)
	}
	if get(t, dir, "base") != "v1" || runLocalCLI(t, dir, "rev-parse", "HEAD") != base {
		t.Fatal("check touched parent")
	}
	put(t, dir, "api/main", "collision")
	taskReject(t, dir, "untracked", "land", p.Candidate)
	must(t, os.Remove(filepath.Join(dir, "api/main")))
	before := readRepoMeta(t, dir)
	runLocalCLI(t, dir, "task", "land", p.Candidate)
	runLocalCLI(t, dir, "task", "land", p.Candidate)
	if got := readRepoMeta(t, dir); len(got.movements) != len(before.movements)+1 || got.branches["main"] != p.Candidate {
		t.Fatalf("bad transaction: %+v", got)
	}
	for i, s := range p.Submissions {
		rev := []string{"HEAD~^2", "HEAD^2"}[i]
		if got := runLocalCLI(t, dir, "rev-parse", rev); got != s.Head {
			t.Fatalf("wrong history: %s", got)
		}
		events := taskJSON[struct{ Events []workspace.Task }](t, dir, "events", s.Name).Events
		if len(events) != 3 || events[2].Landed != p.Candidate || events[2].State != "landed" {
			t.Fatal(events)
		}
	}
	if get(t, dir, "private") != "keep" || get(t, dir, "base") != "v1" {
		t.Fatal("private edits lost")
	}
	runLocalCLI(t, dir, "fsck")
}

func TestTaskScopeAndResubmission(t *testing.T) {
	dir := taskRepo(t)
	a := taskJSON[workspace.Task](t, dir, "start", "a", "--", "src")
	taskReject(t, dir, "overlaps", "start", "b", "--", "SRC/new")
	taskReject(t, dir, "overlaps", "start", "b", "--", ".")
	taskEdit(t, a.Path, "base", "forbidden")
	taskEdit(t, a.Path, "base", "v1")
	taskEdit(t, a.Path, "src/ok", "yes")
	taskReject(t, dir, "outside", "submit", "a")
	runLocalCLI(t, dir, "task", "cancel", "a")
	if get(t, a.Path, "src/ok") != "yes" {
		t.Fatal("cancel deleted work")
	}
	b := taskJSON[workspace.Task](t, dir, "start", "b", "--", "src")
	taskEdit(t, b.Path, "src/ok", "first")
	runLocalCLI(t, dir, "task", "submit", "b")
	plan := taskJSON[workspace.TaskPlan](t, dir, "plan", "b")
	taskEdit(t, b.Path, "src/ok", "second")
	runLocalCLI(t, dir, "task", "submit", "b")
	taskReject(t, dir, "submission changed", "land", plan.Candidate)
	plan = taskJSON[workspace.TaskPlan](t, dir, "plan", "b")
	taskEdit(t, dir, "base", "v2")
	taskReject(t, dir, "target changed", "land", plan.Candidate)
	if get(t, dir, "base") != "v2" {
		t.Fatal("stale candidate touched parent")
	}
}

func TestTaskStackAndConflict(t *testing.T) {
	dir := taskRepo(t)
	for _, n := range []string{"a", "b"} {
		w := taskJSON[workspace.Task](t, dir, "start", n, "--shared", "--", "base")
		taskEdit(t, w.Path, "base", n)
		runLocalCLI(t, dir, "task", "submit", n)
	}
	r := taskJSON[struct {
		Candidate string
		Conflicts []string
	}](t, dir, "plan", "a", "b")
	if r.Candidate != "" || !slices.Equal(r.Conflicts, []string{"base"}) || get(t, dir, "base") != "v1" {
		t.Fatal(r)
	}
	c := taskJSON[workspace.Task](t, dir, "start", "c", "--after", "a", "--", "new")
	if get(t, c.Path, "base") != "a" {
		t.Fatal("did not start on prerequisite")
	}
	taskEdit(t, c.Path, "new", "c")
	runLocalCLI(t, dir, "task", "submit", "c")
	taskReject(t, dir, "prerequisite", "plan", "c")
	p := taskJSON[workspace.TaskPlan](t, dir, "plan", "a", "c")
	runLocalCLI(t, dir, "task", "land", p.Candidate)
	if get(t, dir, "new") != "c" || get(t, dir, "base") != "a" {
		t.Fatal("stack not landed")
	}
}

func TestTaskOfflineInventory(t *testing.T) {
	dir := taskRepo(t)
	type counts struct{ Verified, Deferred int }
	verify := func() int {
		var stats counts
		must(t, json.Unmarshal([]byte(runLocalCLI(t, dir, "fsck", "--json")), &stats))
		if stats.Deferred != 0 || stats.Verified == 0 {
			t.Fatal(stats)
		}
		return stats.Verified
	}
	start := verify()
	put(t, dir, "base", "save locally")
	runLocalCLI(t, dir, "checkpoint", "save")
	if verify() != start+3 {
		t.Fatal("checkpoint closure omitted")
	}
	put(t, dir, "base", "v1")
	w := taskJSON[workspace.Task](t, dir, "start", "one", "--", "base")
	tip := taskEdit(t, w.Path, "base", "modified")
	runLocalCLI(t, dir, "task", "submit", "one")
	if got := verify(); got != start+6 || runLocalCLI(t, dir, "rev-parse", tip[:12]) != tip {
		t.Fatalf("missing submission (%d)", got)
	}
	p := taskJSON[workspace.TaskPlan](t, dir, "plan", "one")
	if got := verify(); got != start+7 || runLocalCLI(t, dir, "rev-parse", p.Candidate[:12]) != p.Candidate {
		t.Fatalf("missing candidate (%d)", got)
	}
}

func TestTaskBatchWithIndependentEditsAndMovedTarget(t *testing.T) {
	dir := taskRepo(t)
	taskEdit(t, dir, "base", "start\nkeep\nend\n")
	taskEdit(t, dir, "untouched", "preserved")
	taskEdit(t, dir, "removed", "old")
	a := taskJSON[workspace.Task](t, dir, "start", "first", "--", "base", "removed")
	b := taskJSON[workspace.Task](t, dir, "start", "last", "--shared", "--", "base")
	taskEdit(t, a.Path, "base", "first\nkeep\nend\n")
	must(t, os.Remove(filepath.Join(a.Path, "removed")))
	runLocalCLI(t, a.Path, "commit", "-m", "delete")
	taskEdit(t, b.Path, "base", "start\nkeep\nlast\n")
	for _, name := range []string{"first", "last"} {
		runLocalCLI(t, dir, "task", "submit", name)
	}
	for _, moved := range []bool{false, true} {
		if moved {
			taskEdit(t, dir, "new", "other")
		}
		p := taskJSON[workspace.TaskPlan](t, dir, "plan", "first", "last")
		if !model.ValidID(p.Candidate) || runLocalCLI(t, dir, "show", p.Candidate+":base") != "first\nkeep\nlast" {
			t.Fatal("incorrect combined result")
		}
		if moved {
			runLocalCLI(t, dir, "task", "land", p.Candidate)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "removed")); !os.IsNotExist(err) {
		t.Fatal("deletion missing")
	}
	if get(t, dir, "untouched") != "preserved" || get(t, dir, "new") != "other" {
		t.Fatal("unrelated paths changed")
	}
}
