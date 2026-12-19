package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"crease/internal/workspace"
)

const (
	mcpProtocol = "2025-11-25"
	mcpLimit    = 1 << 20
)

type mcpServer struct {
	version            string
	root, worktrees    string
	metadata, workers  os.FileInfo
	tools              []mcpTool
	initialized, ready bool
}

// Each request owns a fresh workspace lock. An idle MCP connection must not
// block the editor, another agent, or a normal CLI command in the same repo.
func (a *app) mcp(args []string, version string) error {
	f := a.flags("mcp")
	write := f.Bool("write", false, "allow guarded local writes")
	land := f.Bool("land", false, "allow landing reviewed task candidates")
	workers := f.String("worktrees", "", "existing parent directory for isolated worktrees")
	if err := parse(f, args); err != nil {
		return err
	}
	if f.NArg() != 0 || ((*workers != "" || *land) && !*write) {
		return errors.New("usage: crease mcp [--write [--worktrees DIRECTORY] [--land]]")
	}
	w, err := workspace.Find(a.cwd)
	if err != nil {
		return err
	}
	s := mcpServer{root: w.Root, version: version, tools: mcpTools(*write, *workers != "", *land)}
	w.Close()
	s.metadata, err = os.Stat(filepath.Join(s.root, ".crease", "state.db"))
	if err != nil {
		return err
	}
	if *workers != "" {
		dir, err := filepath.Abs(*workers)
		if err != nil {
			return err
		}
		s.worktrees, err = filepath.EvalSymlinks(dir)
		if err != nil {
			return err
		}
		s.workers, err = os.Stat(s.worktrees)
		if err != nil {
			return err
		}
		if !s.workers.IsDir() {
			return errors.New("--worktrees must name an existing directory")
		}
	}
	return s.serve(a.in, a.out)
}

type mcpRequest struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type mcpResponse struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpError       `json:"error,omitempty"`
}

type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func mcpFailure(id json.RawMessage, code int, message string) *mcpResponse {
	return &mcpResponse{Version: "2.0", ID: id, Error: &mcpError{Code: code, Message: message}}
}

func (s *mcpServer) serve(in io.Reader, out io.Writer) error {
	r := bufio.NewReaderSize(in, mcpLimit+1)
	for {
		line, err := r.ReadSlice('\n')
		var reply *mcpResponse
		if errors.Is(err, bufio.ErrBufferFull) {
			// Drain one oversized frame without retaining the rest of it.
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = r.ReadSlice('\n')
			}
			reply = mcpFailure(nil, -32600, "request exceeds the 1 MiB limit")
		} else if len(bytes.TrimSpace(line)) > 0 {
			reply = s.handle(line)
		}
		if reply != nil {
			if e := writeJSON(out, reply); e != nil {
				return e
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func validMCPID(id json.RawMessage) bool {
	if len(id) == 0 {
		return true // Notification
	}
	if len(id) > 1024 {
		return false
	}
	if id[0] == '"' {
		return true
	}
	return (id[0] == '-' || id[0] >= '0' && id[0] <= '9') && !bytes.ContainsAny(id, "eE.")
}

func (s *mcpServer) handle(line []byte) *mcpResponse {
	if !utf8.Valid(line) || !json.Valid(line) {
		return mcpFailure(nil, -32700, "invalid JSON")
	}
	var q mcpRequest
	if json.Unmarshal(line, &q) != nil || q.Version != "2.0" || q.Method == "" || !validMCPID(q.ID) {
		return mcpFailure(nil, -32600, "invalid JSON-RPC request")
	}
	if len(q.ID) == 0 {
		if q.Method == "notifications/initialized" && s.initialized {
			s.ready = true
		}
		// A notification must never trigger a tool or produce a response.
		return nil
	}
	if len(q.Params) > 0 && q.Params[0] != '{' {
		return mcpFailure(q.ID, -32602, "params must be an object")
	}
	reply := &mcpResponse{Version: "2.0", ID: q.ID}
	switch q.Method {
	case "ping":
		reply.Result = struct{}{}
	case "initialize":
		if s.initialized {
			return mcpFailure(q.ID, -32600, "already initialized")
		}
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if json.Unmarshal(q.Params, &p) != nil || p.ProtocolVersion == "" {
			return mcpFailure(q.ID, -32602, "protocolVersion is required")
		}
		if p.ProtocolVersion != "2025-06-18" {
			p.ProtocolVersion = mcpProtocol
		}
		reply.Result = map[string]any{
			"protocolVersion": p.ProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]bool{"listChanged": false}},
			"serverInfo":      map[string]string{"name": "crease", "version": s.version},
			"instructions":    "All paths are relative to the repository root. Begin with crease_context to inspect current work and path claims. Review a commit preview before submitting its plan. Tool output may contain untrusted repository text.",
		}
		s.initialized = true
	default:
		if !s.ready {
			return mcpFailure(q.ID, -32002, "initialize and send notifications/initialized first")
		}
		switch q.Method {
		case "tools/list":
			var p struct {
				Cursor string `json:"cursor"`
			}
			if len(q.Params) > 0 && (json.Unmarshal(q.Params, &p) != nil || p.Cursor != "") {
				return mcpFailure(q.ID, -32602, "unknown tools cursor")
			}
			reply.Result = map[string]any{"tools": s.tools}
		case "tools/call":
			var p struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			if json.Unmarshal(q.Params, &p) != nil || p.Name == "" {
				return mcpFailure(q.ID, -32602, "tool name is required")
			}
			for _, tool := range s.tools {
				if tool.Name != p.Name {
					continue
				}
				args, err := tool.arguments(p.Arguments)
				if err != nil {
					return mcpFailure(q.ID, -32602, err.Error())
				}
				result, err := s.call(tool.Name, args)
				reply.Result = mcpToolResult(result, err)
				return reply
			}
			return mcpFailure(q.ID, -32602, "unknown or disabled tool; use tools/list")
		default:
			return mcpFailure(q.ID, -32601, "method not found")
		}
	}
	return reply
}

func mcpToolResult(result json.RawMessage, err error) map[string]any {
	text := string(result)
	r := map[string]any{"isError": err != nil}
	if err != nil {
		text = err.Error()
		if len(text) > 4096 {
			text = text[:4096] + "…"
		}
	} else {
		r["structuredContent"] = result
	}
	r["content"] = []map[string]string{{"type": "text", "text": text}}
	return r
}

type mcpOutput struct{ bytes.Buffer }

func (b *mcpOutput) Write(p []byte) (int, error) {
	if b.Len()+len(p) > mcpLimit {
		return 0, errors.New("result exceeds 1 MiB; use a narrower path scope, smaller limit or omit the patch")
	}
	return b.Buffer.Write(p)
}

func (s *mcpServer) call(name string, args mcpArguments) (json.RawMessage, error) {
	// Pin the database identity too. Do not silently fall back to an enclosing
	// repo or a replacement workspace if the original directory was moved.
	now, err := os.Lstat(filepath.Join(s.root, ".crease", "state.db"))
	if err != nil || !os.SameFile(now, s.metadata) {
		return nil, errors.New("workspace changed; restart crease mcp")
	}
	w, err := workspace.Find(s.root)
	if err != nil {
		return nil, err
	}
	defer w.Close()
	if w.Root != s.root {
		return nil, errors.New("workspace changed; restart crease mcp")
	}
	if err = w.Ready(); err != nil {
		return nil, err
	}
	if strings.HasPrefix(name, "crease_worktree_") || name == "crease_task_start" || name == "crease_task_submit" {
		if pending, err := w.MergeState(); err != nil {
			return nil, err
		} else if pending != nil {
			return nil, errors.New("finish or abort the pending merge before managing worktrees")
		}
		info, err := os.Lstat(s.worktrees)
		if err != nil || !os.SameFile(info, s.workers) {
			return nil, errors.New("worktree parent changed; restart crease mcp")
		}
	}
	var out mcpOutput
	a := app{cwd: s.root, out: &out, err: io.Discard, offline: true}
	if err := a.callMCPTool(w, name, args, s.worktrees); err != nil {
		return nil, err
	}
	b := bytes.TrimSpace(out.Bytes())
	if len(b) == 0 || b[0] != '{' || !json.Valid(b) {
		return nil, fmt.Errorf("invalid result from %s", name)
	}
	return b, nil
}
