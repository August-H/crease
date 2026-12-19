package cli

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"crease/internal/model"
	"crease/internal/workspace"
)

func init() {
	registerStandalone("mcp", "mcp [--write [--worktrees DIRECTORY] [--land]]", "Serve agent tools over stdio", (*app).mcp)
}

// The advertised input schema doubles as the validation rules. Only tools
// included in the current session's registry can reach the dispatcher.
type mcpTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema mcpSchema       `json:"inputSchema"`
	Annotations map[string]bool `json:"annotations"`
}

type mcpSchema struct {
	Type                 string              `json:"type"`
	Properties           map[string]mcpField `json:"properties"`
	Required             []string            `json:"required,omitempty"`
	AdditionalProperties bool                `json:"additionalProperties"`
}
type mcpField struct {
	Type        string    `json:"type"`
	Description string    `json:"description"`
	Minimum     *int      `json:"minimum,omitempty"`
	Maximum     int       `json:"maximum,omitempty"`
	MinLength   int       `json:"minLength,omitempty"`
	MaxLength   int       `json:"maxLength,omitempty"`
	MinItems    int       `json:"minItems,omitempty"`
	MaxItems    int       `json:"maxItems,omitempty"`
	Items       *mcpField `json:"items,omitempty"`
}

func mcpTools(write, worktrees, land bool) []mcpTool {
	str := func(desc string, max int) mcpField {
		return mcpField{Type: "string", Description: desc, MinLength: 1, MaxLength: max}
	}
	count := func(desc string, min, max int) mcpField {
		return mcpField{Type: "integer", Description: desc, Minimum: &min, Maximum: max}
	}
	ref := str("Revision such as HEAD, HEAD~1, branch or commit ID. Defaults to HEAD.", 1024)
	branch := str("Local branch name.", 200)
	path := str("Repository-relative file path with forward slashes.", 4096)
	paths := mcpField{Type: "array", Description: "Literal repository-relative paths. Omit for all tracked changes.", Items: &path, MinItems: 1, MaxItems: 128}
	limit := count("Maximum entries, default 20.", 1, 100)
	message := str("Descriptive message.", 8192)
	id := str("Full lowercase object ID.", 64)
	id.MinLength = 64
	var tools []mcpTool
	type fields = map[string]mcpField
	add := func(name, desc string, mutating bool, props fields, required ...string) {
		tools = append(tools, mcpTool{
			Name: "crease_" + name, Description: desc,
			InputSchema: mcpSchema{Type: "object", Properties: props, Required: required},
			Annotations: map[string]bool{"readOnlyHint": !mutating, "destructiveHint": false, "openWorldHint": false},
		})
	}
	contextPaths := paths
	contextPaths.Description = "Limit the handoff to files and directories under these paths."
	contextPaths.MaxItems = 32
	add("context", "Start here for a compact handoff with nearby commits, overlapping tasks, current edits, blockers and suggestions.", false, fields{"paths": contextPaths, "since": str("Exclusive first-parent boundary.", 1024), "limit": count("Rows per section, default 8.", 1, 50)})
	add("blame", "Trace a line range through merge parents. Set history to inspect earlier first-parent versions.", false, fields{"path": path, "ref": ref, "start": count("First line, one-based.", 1, model.MaxObject), "end": count("Last line, inclusive. Defaults to start.", 1, model.MaxObject), "history": {Type: "boolean", Description: "Return region history."}, "limit": limit}, "path", "start")
	add("hunks", "Review individual text edits to one tracked file. Supply chosen hunk IDs and that path when previewing and committing.", false, fields{"path": path}, "path")
	hunks := mcpField{Type: "array", Description: "Reviewed hunk IDs from crease_hunks. Requires exactly one file in paths.", Items: &id, MinItems: 1, MaxItems: 128}
	add("replay_preview", "Preview one cherry-pick or revert. This never changes history or the working tree.", false, fields{"operation": str("cherry-pick or revert", 11), "ref": ref, "mainline": count("Parent number for a merge.", 1, 2), "patch": {Type: "boolean", Description: "Include the proposed patch."}}, "operation", "ref")
	add("status", "Inspect workspace changes, HEAD, sparse paths, merge conflicts and cached upstream divergence.", false, fields{})
	add("branches", "List local branches and cached remote references.", false, fields{})
	add("log", "Read commit history. Pass next as ref with the same full_history setting to continue.", false, fields{"ref": ref, "limit": limit, "full_history": {Type: "boolean", Description: "Include merged commits. Defaults to first-parent history."}})
	add("reflog", "Inspect recent local branch movements, including deleted branches.", false, fields{"branch": branch, "limit": limit})
	add("show", "Inspect a commit and its changes against its first parent.", false, fields{"ref": ref})
	add("read_file", "Read one cached file at a revision. Returns a byte range as UTF-8 or base64. Use the returned commit ID for subsequent ranges.", false, fields{
		"ref": ref, "path": path, "offset": count("Starting byte offset, default zero.", 0, model.MaxObject), "length": count("Maximum bytes, default 65536.", 1, 131072),
	}, "path")
	add("diff", "Compare cached file IDs and modes. Defaults to HEAD versus tracked working files.", false, fields{
		"base": ref, "head": str("Second revision. Omit to compare with working files.", 1024), "paths": paths,
	})
	add("commit_preview", "Review a proposed tracked snapshot. Include patch for a unified diff. Pass the returned plan and identical paths to crease_commit.", false, fields{
		"paths": paths, "hunks": hunks, "patch": {Type: "boolean", Description: "Include the patch using cached contents only."},
	})
	add("merge_preview", "Predict merge strategy, checkout blockers, paths and conflicts without changing HEAD or files.", false, fields{"ref": ref}, "ref")
	add("checkpoints", "List saved local checkpoints, newest first.", false, fields{})
	task := str("Task name, a single directory component.", 195)
	patch := mcpField{Type: "boolean", Description: "Include the unified patch."}
	add("task_list", "List assignments, paths, owners and submission IDs.", false, fields{})
	add("task_show", "Inspect a task and the changes in its latest submission.", false, fields{"name": task, "patch": patch}, "name")
	add("task_events", "Read the handoff history for one task.", false, fields{"name": task}, "name")
	add("task_checks", "List required checks and recorded results on an exact candidate.", false, fields{"candidate": id}, "candidate")
	if write {
		add("task_plan", "Compose ordered submissions. Review the patch and conflicts. An empty candidate cannot be landed.", true, fields{"tasks": {Type: "array", Description: "Task names in merge order, prerequisites first.", Items: &task, MinItems: 1, MaxItems: 128}, "patch": patch}, "tasks")
		if land {
			add("task_land", "Check out the exact reviewed candidate after checking target, submissions and check results.", true, fields{"candidate": id}, "candidate")
			tools[len(tools)-1].Annotations["destructiveHint"] = true
		}
		add("checkpoint_save", "Save the tracked workspace as a local checkpoint without moving HEAD.", true, fields{"message": message})
		add("track", "Track named regular files on the expected branch and HEAD. Returns separate tracked and skipped lists. Does not commit.", true, fields{
			"branch": branch, "head": str("Full current HEAD ID or unborn.", 64), "paths": paths,
		}, "branch", "head", "paths")
		add("commit", "Publish only the reviewed plan. If it is stale, preview again and review the new content.", true, fields{
			"message": message, "plan": str("Exact plan ID from crease_commit_preview.", 64), "paths": paths, "hunks": hunks,
		}, "message", "plan")
		if worktrees {
			scope := paths
			scope.Description = "Explicit file and directory claims relative to the repository root."
			check := str("Required local check name.", 200)
			add("task_start", "Assign a task at the pinned branch tip. Its name becomes the new worker directory.", true, fields{"name": task, "owner": str("Owner label.", 256), "title": message, "branch": branch, "head": id, "paths": scope, "require": {Type: "array", Description: "Checks required before landing.", Items: &check, MinItems: 1, MaxItems: 128}}, "name", "branch", "head", "paths")
			add("task_submit", "Collect the committed worker tip for review. Requires an exact worker head.", true, fields{"name": task, "head": id, "summary": message}, "name", "head")
			dir := str("Single directory name under the configured worktree parent.", 180)
			add("worktree_add", "Create an isolated local worktree from a pinned commit in a new directory.", true, fields{
				"directory": dir, "branch": branch, "base": id,
			}, "directory", "branch", "base")
			add("worktree_collect", "Import a worker's pinned tip into a review branch. Supply previous only for a guarded fast-forward.", true, fields{
				"directory": dir, "head": id, "previous": id,
			}, "directory", "head")
		}
	}
	return tools
}

type mcpArguments map[string]any

func (t mcpTool) arguments(raw json.RawMessage) (mcpArguments, error) {
	args := mcpArguments{}
	if len(raw) > 0 && (json.Unmarshal(raw, &args) != nil || args == nil) {
		return nil, errors.New("arguments must be an object")
	}
	for _, name := range t.InputSchema.Required {
		if _, ok := args[name]; !ok {
			return nil, fmt.Errorf("missing argument %q", name)
		}
	}
	for name, value := range args {
		field, ok := t.InputSchema.Properties[name]
		if !ok {
			return nil, errors.New("unexpected argument; check tools/list")
		}
		valid := false
		switch v := value.(type) {
		case string:
			n := utf8.RuneCountInString(v)
			valid = field.Type == "string" && n >= field.MinLength && n <= field.MaxLength
		case bool:
			valid = field.Type == "boolean"
		case float64:
			if field.Type == "integer" && v >= float64(*field.Minimum) && v <= float64(field.Maximum) && v == float64(int(v)) {
				args[name] = int(v)
				valid = true
			}
		case []any:
			if field.Type == "array" && len(v) >= field.MinItems && len(v) <= field.MaxItems {
				paths := make([]string, len(v))
				for i, p := range v {
					path, ok := p.(string)
					if !ok || !model.ValidPath(path) || utf8.RuneCountInString(path) > field.Items.MaxLength || name == "hunks" && !model.ValidID(path) {
						return nil, fmt.Errorf("invalid item in %s", name)
					}
					paths[i] = path
				}
				args[name] = paths
				valid = true
			}
		}
		if !valid {
			return nil, fmt.Errorf("invalid %s; check the %s input schema", name, t.Name)
		}
	}
	return args, nil
}

func (arg mcpArguments) str(key string) string { v, _ := arg[key].(string); return v }
func (arg mcpArguments) count(key string, def int) int {
	if v, ok := arg[key].(int); ok {
		return v
	}
	return def
}
func (arg mcpArguments) scoped(args []string) []string {
	if hunks, ok := arg["hunks"].([]string); ok {
		for _, id := range hunks {
			args = append(args, "--hunk="+id)
		}
	}
	if paths, ok := arg["paths"].([]string); ok {
		return append(append(args, "--"), paths...)
	}
	return args
}

// Build fixed argument vectors only. Revisions cannot be parsed as options
// or file selectors, and literal path arrays always follow a separator.
func (a *app) callMCPTool(w *workspace.Workspace, name string, arg mcpArguments, workers string) error {
	for _, key := range []string{"ref", "base", "head", "branch"} {
		if v := arg.str(key); strings.HasPrefix(v, "-") || strings.ContainsAny(v, ":\x00") {
			return fmt.Errorf("invalid %s", key)
		}
	}
	ref := arg.str("ref")
	if ref == "" {
		ref = "HEAD"
	}
	if op, ok := strings.CutPrefix(name, "crease_task_"); ok {
		return a.mcpTask(w, op, arg, workers)
	}
	switch name {
	case "crease_context":
		args := []string{"--json", "--limit=" + strconv.Itoa(arg.count("limit", 8))}
		if since := arg.str("since"); since != "" {
			args = append(args, "--since="+since)
		}
		return a.workspaceContext(w, arg.scoped(args))
	case "crease_blame":
		start := arg.count("start", 1)
		args := []string{"--json", fmt.Sprintf("-L=%d,%d", start, arg.count("end", start))}
		if arg["history"] == true {
			args = append(args, "--history", "-n="+strconv.Itoa(arg.count("limit", 20)))
		} else if _, ok := arg["limit"]; ok {
			return errors.New("limit requires history")
		}
		return a.blame(w, append(args, ref, "--", arg.str("path")))
	case "crease_hunks":
		if !model.ValidPath(arg.str("path")) {
			return errors.New("expected a repository-relative path")
		}
		return a.hunks(w, []string{"--json", "--", arg.str("path")})
	case "crease_replay_preview":
		op := arg.str("operation")
		if op != "cherry-pick" && op != "revert" {
			return errors.New("expected cherry-pick or revert")
		}
		args := []string{"--dry-run", "--json", ref}
		if arg["patch"] == true {
			args = append(args, "--patch")
		}
		if n := arg.count("mainline", 0); n > 0 {
			args = append(args, "-m="+strconv.Itoa(n))
		}
		return a.replay(w, op, args)
	case "crease_status":
		return a.status(w, []string{"--json"})
	case "crease_branches":
		return a.branchJSON(w)
	case "crease_log":
		walk, err := startHistory(w, ref, arg["full_history"] == true)
		if err != nil {
			return err
		}
		return a.logJSON(w, walk, arg.count("limit", 20))
	case "crease_reflog":
		args := []string{"--json", "-n", strconv.Itoa(arg.count("limit", 20))}
		if b := arg.str("branch"); b != "" {
			args = append(args, b)
		}
		return a.reflog(w, args)
	case "crease_show":
		return a.show(w, []string{"--json", ref})
	case "crease_read_file":
		return a.mcpReadFile(w, ref, arg)
	case "crease_diff":
		base := arg.str("base")
		if base == "" {
			base = "HEAD"
		}
		args := []string{"--json", base}
		if head := arg.str("head"); head != "" {
			args = append(args, head)
		}
		return a.diff(w, arg.scoped(args))
	case "crease_commit_preview":
		args := []string{"--dry-run", "--json"}
		if arg["patch"] == true {
			args = append(args, "--patch")
		}
		return a.commit(w, arg.scoped(args))
	case "crease_merge_preview":
		return a.merge(w, []string{"--dry-run", "--json", ref})
	case "crease_checkpoints":
		return a.checkpoint(w, []string{"list", "--json"})
	case "crease_checkpoint_save":
		return a.checkpoint(w, []string{"save", "--json", "-m=" + arg.str("message")})
	case "crease_track":
		return a.mcpTrack(w, arg)
	case "crease_commit":
		return a.commit(w, arg.scoped([]string{"--json", "--expect-plan=" + arg.str("plan"), "-m=" + arg.str("message")}))
	case "crease_worktree_add", "crease_worktree_collect":
		dir := arg.str("directory")
		if workers == "" || !model.ValidPath(dir) || strings.Contains(dir, "/") {
			return errors.New("expected one worktree directory name")
		}
		dir = filepath.Join(workers, dir)
		if name == "crease_worktree_add" {
			if !model.ValidID(arg.str("base")) {
				return errors.New("base must be a full commit ID")
			}
			return a.worktreeAdd(w, []string{"--json", "-b=" + arg.str("branch"), dir, arg.str("base")})
		}
		st, err := os.Lstat(dir)
		if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return errors.New("expected a real worktree directory")
		}
		args := []string{"--json", "--expect-head=" + arg.str("head"), dir}
		if previous := arg.str("previous"); previous != "" {
			args = append(args, "--expect-previous="+previous)
		}
		return a.worktreeCollect(w, args)
	}
	return errors.New("unknown tool")
}

func (a *app) mcpTrack(w *workspace.Workspace, arg mcpArguments) error {
	if arg.str("branch") != w.Branch() {
		return errors.New("branch changed; refresh status")
	}
	if err := checkExpectedHead(w, arg.str("head")); err != nil {
		return err
	}
	paths := arg["paths"].([]string)
	for _, p := range paths {
		path, err := w.SafePath(p)
		if err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("track requires explicit regular files: %s", p)
		}
	}
	if err := w.Add(paths, w.Root); err != nil {
		return err
	}
	tracked, err := w.Tracked()
	if err != nil {
		return err
	}
	added, skipped := []string{}, []string{}
	for _, p := range paths {
		if _, ok := slices.BinarySearch(tracked, p); ok {
			added = append(added, p)
		} else {
			skipped = append(skipped, p)
		}
	}
	return writeJSON(a.out, map[string]any{"tracked": added, "skipped": skipped})
}

func (a *app) mcpReadFile(w *workspace.Workspace, ref string, arg mcpArguments) error {
	path := arg.str("path")
	if !model.ValidPath(path) {
		return errors.New("invalid repository-relative path")
	}
	head, err := resolve(w, ref)
	if err != nil {
		return err
	}
	if head == "" {
		return errors.New("no commits yet")
	}
	c, err := w.Store.Commit(head)
	if err != nil {
		return err
	}
	var raw bytes.Buffer
	reader := *a
	reader.out = &raw
	if err := reader.showFile(w, c.Tree, path); err != nil {
		return err
	}
	offset := arg.count("offset", 0)
	if offset > raw.Len() {
		return errors.New("offset exceeds file size")
	}
	end := min(raw.Len(), offset+arg.count("length", 65536))
	data := raw.Bytes()[offset:end]
	var next *int
	if end < raw.Len() {
		next = &end
	}
	encoding, content := "utf-8", string(data)
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		encoding, content = "base64", base64.StdEncoding.EncodeToString(data)
	}
	return writeJSON(a.out, map[string]any{"commit": head, "path": path, "offset": offset, "bytes": raw.Len(), "nextOffset": next, "encoding": encoding, "content": content})
}
