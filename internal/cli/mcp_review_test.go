package cli_test

import (
	"strings"
	"testing"
)

func TestMCPScopedReview(t *testing.T) {
	dir := taskRepo(t)
	taskEdit(t, dir, "mixed", "old\nseparator\noriginal\n")
	put(t, dir, "mixed", "new\nseparator\nprivate\n")
	read := openMCP(t, dir, false, "")
	tools := read.start()
	for _, name := range []string{"context", "hunks", "blame", "replay_preview"} {
		if !tools["crease_"+name] {
			t.Fatalf("expected read-only %s", name)
		}
	}
	paths := []string{"mixed"}
	handoff := read.ok("context", map[string]any{"paths": paths, "limit": 1})
	if handoff["changeCount"] != float64(1) {
		t.Fatal(handoff)
	}
	hunks := read.ok("hunks", map[string]any{"path": "mixed"})["hunks"].([]any)
	id := hunks[0].(map[string]any)["id"]
	scope := map[string]any{"paths": paths, "hunks": []any{id}, "patch": true}
	plan := read.ok("commit_preview", scope)
	if strings.Contains(plan["patch"].(string), "private") {
		t.Fatal(plan)
	}
	write := openMCP(t, dir, true, "")
	write.start()
	args := map[string]any{"message": "first edit", "plan": plan["plan"], "paths": paths, "hunks": []any{id}}
	tip := write.ok("commit", args)["id"]
	for _, history := range []bool{true, false} {
		out := read.ok("blame", map[string]any{"path": "mixed", "history": history, "start": 1})
		if !history && out["lines"].([]any)[0].(map[string]any)["commit"] != tip {
			t.Fatal(out)
		}
	}
	if get(t, dir, "mixed") != "new\nseparator\nprivate\n" {
		t.Fatal("working file changed")
	}
	if r := read.call("commit_preview", map[string]any{"paths": paths, "hunks": []string{"--all"}}); r.Error == nil {
		t.Fatal("invalid hunk accepted")
	}
	put(t, dir, "mixed", "new\nseparator\noriginal\n")
	p := read.ok("replay_preview", map[string]any{"operation": "revert", "ref": "HEAD", "patch": true})
	if !strings.Contains(p["patch"].(string), "+old") || read.ok("status", nil)["head"] != tip {
		t.Fatal(p)
	}
}
