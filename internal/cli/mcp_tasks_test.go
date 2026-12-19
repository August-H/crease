package cli_test

import (
	"path/filepath"
	"strings"
	"testing"

	"crease/internal/model"
)

func TestMCPTaskHandoffs(t *testing.T) {
	dir, workers := taskRepo(t), t.TempDir()
	read := openMCP(t, dir, false, "")
	inspection := read.start()
	if !inspection["crease_task_list"] || !inspection["crease_task_show"] {
		t.Fatal("missing inspection tools")
	}
	client := openMCP(t, dir, true, workers)
	tools := client.start()
	for _, name := range []string{"task_start", "task_submit", "task_plan", "task_land", "task_check", "task_cancel"} {
		key := "crease_" + name
		if _, ok := inspection[key]; ok {
			t.Fatal("read-only worker exposes", name)
		}
		if _, ok := tools[key]; ok != (name == "task_start" || name == "task_submit" || name == "task_plan") {
			t.Fatalf("unexpected access for %s", name)
		}
	}
	base := read.ok("status", nil)["head"]
	args := map[string]any{"name": "ui", "paths": []string{"ui"}, "branch": "main", "head": base, "owner": "one"}
	client.ok("task_start", args)
	tip := taskEdit(t, filepath.Join(workers, "ui"), "ui/page", "home")
	if r := client.call("task_submit", map[string]any{"name": "ui", "head": base}); !r.Result.IsError {
		t.Fatal("stale worker accepted")
	}
	client.ok("task_submit", map[string]any{"name": "ui", "head": tip, "summary": "Home page"})
	if got := read.ok("task_show", map[string]any{"name": "ui", "patch": true}); got["head"] != tip || !strings.Contains(got["patch"].(string), "+home") {
		t.Fatal(got)
	}
	if len(read.ok("task_events", map[string]any{"name": "ui"})["events"].([]any)) != 2 {
		t.Fatal("missing handoff")
	}
	if r := client.call("task_plan", map[string]any{"tasks": []string{"--patch"}}); !r.Result.IsError {
		t.Fatal("accepted an option as task name")
	}
	plan := client.ok("task_plan", map[string]any{"tasks": []string{"ui"}, "patch": true})
	id := plan["candidate"].(string)
	if !model.ValidID(id) || base != read.ok("status", nil)["head"] {
		t.Fatal(plan)
	}
	landArgs := map[string]any{"candidate": id}
	read.ok("task_checks", landArgs)
	if r := client.call("task_land", landArgs); r.Error == nil {
		t.Fatal("land enabled without opt-in")
	}
	t.Setenv("CREASE_TEST_MCP_LAND", "1")
	admin := openMCP(t, dir, true, "")
	n := admin.start()
	if _, ok := n["crease_task_start"]; ok {
		t.Fatal("worktrees enabled without parent")
	}
	admin.ok("task_land", landArgs)
	if get(t, dir, "ui/page") != "home" || id != read.ok("status", nil)["head"] {
		t.Fatal("wrong landing")
	}
}
