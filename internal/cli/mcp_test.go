package cli_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"crease/internal/cli"
	"crease/internal/model"
	"crease/internal/objectstore"
	"crease/internal/workspace"
)

// Use real process pipes. This catches accidental logging to stdout, buffering
// until EOF, and workspace locks held between tool calls.
func TestMCPServerProcess(t *testing.T) {
	if os.Getenv("CREASE_TEST_MCP_PROCESS") != "1" {
		return
	}
	args := []string{"-C", os.Getenv("CREASE_TEST_MCP_ROOT"), "mcp"}
	if os.Getenv("CREASE_TEST_MCP_WRITE") == "1" {
		args = append(args, "--write")
	}
	if os.Getenv("CREASE_TEST_MCP_LAND") == "1" {
		args = append(args, "--land")
	}
	if workers := os.Getenv("CREASE_TEST_MCP_WORKERS"); workers != "" {
		args = append(args, "--worktrees", workers)
	}
	if err := cli.Run(args, os.Stdin, os.Stdout, os.Stderr, "test"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

type rpcReply struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Error   *struct {
		Code    int
		Message string
	} `json:"error"`
	Result struct {
		ProtocolVersion string
		Tools           []struct {
			Name        string
			InputSchema struct {
				Type                 string
				AdditionalProperties bool
				Properties           map[string]any
			}
			Annotations map[string]bool
		}
		StructuredContent json.RawMessage
		Content           []struct{ Text string }
		IsError           bool
	}
}

type mcpClient struct {
	t   *testing.T
	in  io.WriteCloser
	out *json.Decoder
}

func openMCP(t *testing.T, dir string, write bool, workers string) *mcpClient {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestMCPServerProcess$")
	mode := "0"
	if write {
		mode = "1"
	}
	cmd.Env = append(os.Environ(), "CREASE_TEST_MCP_ROOT="+dir, "CREASE_TEST_MCP_PROCESS=1", "CREASE_TEST_MCP_WRITE="+mode, "CREASE_TEST_MCP_WORKERS="+workers)
	stdin, err := cmd.StdinPipe()
	must(t, err)
	stdout, err := cmd.StdoutPipe()
	must(t, err)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	must(t, cmd.Start())
	t.Cleanup(func() {
		stdin.Close()
		if err := cmd.Wait(); err != nil || stderr.Len() > 0 {
			t.Errorf("stdio server: %v, stderr %s", err, stderr.String())
		}
	})
	return &mcpClient{t, stdin, json.NewDecoder(stdout)}
}
func (c *mcpClient) send(line string) {
	c.t.Helper()
	_, err := fmt.Fprintln(c.in, line)
	must(c.t, err)
}
func (c *mcpClient) request(line string) rpcReply {
	c.t.Helper()
	c.send(line)
	var r rpcReply
	must(c.t, c.out.Decode(&r))
	if r.Version != "2.0" {
		c.t.Fatalf("unexpected response %+v", r)
	}
	return r
}
func (c *mcpClient) start() map[string]bool {
	c.t.Helper()
	init := c.request(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`)
	if init.Result.ProtocolVersion != "2025-11-25" {
		c.t.Fatalf("initialize: %+v", init)
	}
	c.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	list := c.request(`{"jsonrpc":"2.0","id":"list","method":"tools/list"}`)
	if string(list.ID) != `"list"` || len(list.Result.Tools) == 0 {
		c.t.Fatalf("tools/list: %+v", list)
	}
	names := map[string]bool{}
	for _, tool := range list.Result.Tools {
		if tool.InputSchema.Type != "object" || tool.InputSchema.AdditionalProperties || tool.InputSchema.Properties == nil || tool.Annotations["openWorldHint"] {
			c.t.Fatalf("invalid tool schema: %+v", tool)
		}
		if _, dup := names[tool.Name]; dup {
			c.t.Fatalf("duplicate tool %s", tool.Name)
		}
		names[tool.Name] = tool.Annotations["readOnlyHint"]
	}
	return names
}
func (c *mcpClient) call(name string, args map[string]any) rpcReply {
	c.t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	msg, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": "call", "method": "tools/call", "params": map[string]any{"name": "crease_" + name, "arguments": args}})
	must(c.t, err)
	res := c.request(string(msg))
	if string(res.ID) != `"call"` {
		c.t.Fatalf("wrong ID %s", res.ID)
	}
	return res
}
func (c *mcpClient) ok(name string, args map[string]any) map[string]any {
	c.t.Helper()
	r := c.call(name, args)
	if r.Error != nil || r.Result.IsError || len(r.Result.Content) != 1 {
		c.t.Fatalf("tool %s: %+v, %+v", name, r.Error, r.Result.Content)
	}
	var result map[string]any
	must(c.t, json.Unmarshal(r.Result.StructuredContent, &result))
	b, err := json.Marshal(result)
	must(c.t, err)
	var text map[string]any
	must(c.t, json.Unmarshal([]byte(r.Result.Content[0].Text), &text))
	compared, err := json.Marshal(text)
	must(c.t, err)
	if !bytes.Equal(b, compared) {
		c.t.Fatalf("fallback text differs from structured content for %s", name)
	}
	return result
}

func TestMCPReadOnlyAndProtocol(t *testing.T) {
	dir := t.TempDir()
	runLocalCLI(t, dir, "init")
	put(t, dir, "src/a", "hello\n")
	put(t, dir, "binary", "\x00\xff")
	runLocalCLI(t, dir, "add", ".")
	runLocalCLI(t, dir, "commit", "-m", "initial")
	client := openMCP(t, filepath.Join(dir, "src"), false, "")
	for _, tc := range []struct {
		line string
		code int
	}{
		{"{", -32700},
		{`{"jsonrpc":"2.0","id":null,"method":"ping"}`, -32600},
		{`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, -32002},
		{strings.Repeat("a", 1<<20+10), -32600},
	} {
		if got := client.request(tc.line); got.Error == nil || got.Error.Code != tc.code {
			t.Fatalf("RPC error %+v, want %d", got.Error, tc.code)
		}
	}
	for name, readOnly := range client.start() {
		if !readOnly {
			t.Fatalf("write tool %q in read-only mode", name)
		}
	}
	client.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`)
	if p := client.request(`{"jsonrpc":"2.0","id":9007199254740993,"method":"ping"}`); string(p.ID) != "9007199254740993" {
		t.Fatalf("lost ID: %+v", p)
	}
	head := runLocalCLI(t, dir, "rev-parse", "HEAD")
	if got := client.ok("status", nil); got["head"] != head || got["clean"] != true {
		t.Fatalf("status: %+v", got)
	}
	for _, name := range []string{"show", "log", "reflog", "branches", "diff", "checkpoints", "commit_preview"} {
		client.ok(name, nil)
	}
	if p := client.ok("merge_preview", map[string]any{"ref": "main"}); p["strategy"] != "up-to-date" {
		t.Fatalf("merge preview: %+v", p)
	}
	if file := client.ok("read_file", map[string]any{"path": "src/a", "offset": 1, "length": 3}); file["content"] != "ell" || file["nextOffset"] != float64(4) || file["commit"] != head {
		t.Fatalf("range: %+v", file)
	}
	if file := client.ok("read_file", map[string]any{"path": "binary"}); file["content"] != "AP8=" || file["encoding"] != "base64" {
		t.Fatalf("binary: %+v", file)
	}
	for name, args := range map[string]map[string]any{
		"commit": nil, "track": nil, "checkpoint_save": nil, "worktree_add": nil, "status": {"cwd": ".."}, "run": {"argv": []string{"restore", "--force"}}, "log": {"limit": 0}, "diff": {"paths": []string{"../out"}}, "show": {"ref": false}, "commit_preview": {"paths": []any{}}, "read_file": nil,
	} {
		if r := client.call(name, args); r.Error == nil || r.Error.Code != -32602 {
			t.Fatalf("accepted invalid %s request: %+v", name, r)
		}
	}
	for _, ref := range []string{"--abort", "--continue", "--json", "-h"} {
		if r := client.call("merge_preview", map[string]any{"ref": ref}); !r.Result.IsError {
			t.Fatalf("accepted flag %s", ref)
		}
	}
}

func TestMCPGuardedWritesAndWorker(t *testing.T) {
	dir, workers := t.TempDir(), t.TempDir()
	runLocalCLI(t, dir, "init")
	client := openMCP(t, dir, true, workers)
	tools := client.start()
	for _, name := range []string{"track", "commit", "checkpoint_save", "worktree_add", "worktree_collect"} {
		if read, ok := tools["crease_"+name]; !ok || read {
			t.Fatalf("expected write tool %s", name)
		}
	}
	put(t, dir, "-a", "first\n")
	put(t, dir, "other", "private")
	client.ok("track", map[string]any{"branch": "main", "head": "unborn", "paths": []string{"-a", "other"}})
	client.send(`{"jsonrpc":"2.0","method":"tools/call","params":{"name":"crease_checkpoint_save","arguments":{}}}`)
	if got := client.ok("checkpoints", nil); len(got["checkpoints"].([]any)) != 0 {
		t.Fatal("notification changed state")
	}
	client.ok("checkpoint_save", map[string]any{"message": "before review"})
	paths := []string{"-a"}
	p := client.ok("commit_preview", map[string]any{"paths": paths, "patch": true})
	if !strings.Contains(p["patch"].(string), "+first") || strings.Contains(p["patch"].(string), "private") {
		t.Fatalf("patch: %+v", p)
	}
	if r := client.call("commit", map[string]any{"message": "missing plan"}); r.Error == nil {
		t.Fatal("missing plan accepted")
	}
	args := map[string]any{"message": "--dry-run", "plan": p["plan"], "paths": paths}
	put(t, dir, "-a", "second\n")
	if r := client.call("commit", args); !r.Result.IsError || !strings.Contains(r.Result.Content[0].Text, "plan changed") {
		t.Fatalf("stale commit: %+v", r)
	}
	put(t, dir, "-a", "first\n")
	head := client.ok("commit", args)["id"].(string)
	if !model.ValidID(head) || client.ok("show", nil)["message"] != "--dry-run" {
		t.Fatal("literal message lost")
	}
	for _, name := range []string{".", "../other", "a/b", ".crease"} {
		if r := client.call("worktree_add", map[string]any{"directory": name, "branch": "test", "base": head}); !r.Result.IsError {
			t.Fatalf("accepted worker path %q", name)
		}
	}
	client.ok("worktree_add", map[string]any{"directory": "one", "branch": "agent/one", "base": head})
	wd := filepath.Join(workers, "one")
	put(t, wd, "-a", "edited")
	runLocalCLI(t, wd, "commit", "-m", "worker")
	workerHead := runLocalCLI(t, wd, "rev-parse", "HEAD")
	client.ok("worktree_collect", map[string]any{"directory": "one", "head": workerHead})
	if runLocalCLI(t, dir, "rev-parse", "agent/one") != workerHead || runLocalCLI(t, dir, "rev-parse", "HEAD") != head || get(t, dir, "other") != "private" {
		t.Fatal("collection changed parent")
	}
}

func TestMCPRefusesUncachedContentsAndOversizeResults(t *testing.T) {
	dir := t.TempDir()
	w, err := workspace.Init(dir)
	must(t, err)
	deferred := (model.Object{Type: "blob", Data: []byte("missing")}).ID()
	tree, err := w.Store.WriteTree(map[string]objectstore.File{"old": {Mode: "file", ID: deferred}})
	must(t, err)
	tip, err := w.Store.PutJSON("commit", model.Commit{Tree: tree, Parents: []string{}, Author: "A", Message: strings.Repeat("x", 1<<20), Time: "2026-01-01T00:00:00Z"})
	must(t, err)
	must(t, w.Store.Flush())
	_, err = w.DB.Exec("INSERT INTO branches VALUES ('historical', ?)", tip)
	must(t, err)
	w.Close()
	client := openMCP(t, dir, false, "")
	client.start()
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"read_file", map[string]any{"ref": tip, "path": "old"}, "fetch --full"},
		{"log", map[string]any{"ref": tip}, "1 MiB"},
	} {
		r := client.call(tc.name, tc.args)
		if !r.Result.IsError || len(r.Result.Content) != 1 || !strings.Contains(r.Result.Content[0].Text, tc.want) {
			t.Fatalf("expected %q: %+v", tc.want, r.Result.Content)
		}
	}
	client.ok("status", nil)
}

func TestMCPRefusesReplacementWorkspace(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "repo")
	must(t, os.Mkdir(dir, 0755))
	runLocalCLI(t, dir, "init")
	client := openMCP(t, dir, true, "")
	client.start()
	client.ok("status", nil)
	must(t, os.Rename(dir, filepath.Join(parent, "moved")))
	must(t, os.Mkdir(dir, 0755))
	runLocalCLI(t, dir, "init")
	if r := client.call("status", nil); !r.Result.IsError || !strings.Contains(r.Result.Content[0].Text, "restart crease mcp") {
		t.Fatalf("replacement workspace accepted: %+v", r)
	}
}

func TestMCPRelativeWorkerParentIsPinnedAtStartup(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "repo")
	workers := filepath.Join(parent, "workers")
	must(t, os.Mkdir(dir, 0755))
	must(t, os.Mkdir(workers, 0755))
	runLocalCLI(t, dir, "init")
	put(t, dir, "base", "initial")
	runLocalCLI(t, dir, "add", "base")
	runLocalCLI(t, dir, "commit", "-m", "initial")
	head := runLocalCLI(t, dir, "rev-parse", "HEAD")
	client := openMCP(t, dir, true, filepath.Join("..", "workers"))
	client.start()

	// Replace the parent before the first worker call. A lazy identity lookup
	// would compare the new directory to itself and create a worker there.
	must(t, os.Rename(workers, filepath.Join(parent, "old-workers")))
	must(t, os.Mkdir(workers, 0755))
	r := client.call("worktree_add", map[string]any{"directory": "one", "branch": "agent/one", "base": head})
	if !r.Result.IsError || !strings.Contains(r.Result.Content[0].Text, "worktree parent changed") {
		t.Fatalf("replacement worker parent accepted: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(workers, "one")); !os.IsNotExist(err) {
		t.Fatalf("unexpected worker in replacement directory: %v", err)
	}
}
