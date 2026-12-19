package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"crease/internal/model"
	"crease/internal/workspace"
)

func (a *app) taskChecks(w *workspace.Workspace, id string, asJSON bool) error {
	p, err := w.TaskPlan(id)
	if err != nil {
		return err
	}
	checks, err := w.TaskChecks(id)
	if err != nil {
		return err
	}
	if asJSON {
		return writeJSON(a.out, map[string]any{"candidate": id, "required": p.Required, "checks": checks})
	}
	fmt.Fprintf(a.out, "Required: %q\n", p.Required)
	for _, c := range checks {
		fmt.Fprintf(a.out, "%s\t%s\t%s\t%q\n", c.Status, c.Name, c.Time, c.Command)
	}
	return nil
}

type limitedLog struct {
	buf       bytes.Buffer
	truncated bool
}

func (b *limitedLog) Write(p []byte) (int, error) {
	n := len(p)
	if remain := (64 << 10) - b.buf.Len(); n > remain {
		p = p[:remain]
		b.truncated = true
	}
	_, err := b.buf.Write(p)
	return n, err
}

// Materialize tracked files only. Checks run directly under the user's
// account, outside both the coordinator and the original worker directories.
func (a *app) taskCheck(args []string) error {
	f := a.flags("task check")
	asJSON := f.Bool("json", false, "report the result and bounded output")
	name := f.String("name", "", "check name")
	timeout := f.Duration("timeout", 10*time.Minute, "command timeout")
	var argv []string
	if err := parsePaths(f, args, &argv); err != nil {
		return err
	}
	if f.NArg() != 1 || !model.ValidRef(*name) || len(argv) == 0 || argv[0] == "" || *timeout <= 0 || *timeout > 24*time.Hour {
		return errors.New("usage: crease task check CANDIDATE --name CHECK [--timeout DURATION] [--json] -- PROGRAM [ARG...]")
	}
	dir, err := os.MkdirTemp("", "crease-candidate-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	check := workspace.TaskCheck{Candidate: f.Arg(0), Name: *name, Command: argv}
	var coordinator checkCoordinator
	if err := coordinator.prepare(a, dir, &check); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "CREASE_CANDIDATE="+check.Candidate)
	cmd.WaitDelay = 2 * time.Second
	var log limitedLog
	var output io.Writer = &log
	if !*asJSON {
		output = io.MultiWriter(a.err, &log)
	}
	cmd.Stdout, cmd.Stderr = output, output
	failure := cmd.Run()
	if failure != nil {
		if ctx.Err() != nil {
			failure = ctx.Err()
		}
		fmt.Fprintln(&log, failure)
	}
	if err := coordinator.finish(&check, failure == nil); err != nil {
		return err
	}
	if *asJSON {
		if err := writeJSON(a.out, struct {
			workspace.TaskCheck
			Output    string `json:"output"`
			Truncated bool   `json:"truncated"`
		}{check, log.buf.String(), log.truncated}); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(a.out, "%s: %s (%s)\n", check.Name, check.Status, check.Candidate)
	}
	if failure != nil {
		return fmt.Errorf("candidate check %q failed: %w", check.Name, failure)
	}
	return nil
}

type checkCoordinator struct {
	root  string
	state os.FileInfo
}

// Simultaneous checks may contend briefly while preparing or publishing.
func openCheckWorkspace(dir string) (*workspace.Workspace, error) {
	deadline := time.Now().Add(10 * time.Second)
	for delay := 10 * time.Millisecond; ; delay = min(2*delay, 200*time.Millisecond) {
		w, err := workspace.Find(dir)
		if !errors.Is(err, workspace.ErrBusy) || time.Now().After(deadline) {
			return w, err
		}
		time.Sleep(delay)
	}
}

func checkState(root string) (os.FileInfo, error) {
	return openedFileInfo(filepath.Join(root, ".crease", "state.db"))
}

// Stat the open handle so the identity is captured immediately, including on
// Windows where a path-based Stat may defer fetching the file ID.
func openedFileInfo(path string) (os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Stat()
}

func (c *checkCoordinator) prepare(a *app, dir string, check *workspace.TaskCheck) error {
	w, err := openCheckWorkspace(a.cwd)
	if err != nil {
		return err
	}
	defer w.Close()
	if err := w.Ready(); err != nil {
		return err
	}
	c.root = w.Root
	c.state, err = checkState(c.root)
	if err != nil {
		return err
	}
	p, err := w.TaskPlan(check.Candidate)
	if err != nil {
		return err
	}
	if _, err := w.CheckTaskPlan(p, false); err != nil {
		return err
	}
	head, err := w.Head()
	if err != nil {
		return err
	}
	if head == p.Candidate {
		return errors.New("candidate already landed")
	}
	if err := a.ensure(w, p.Candidate, nil); err != nil {
		return err
	}
	files, err := w.Store.Snapshot(p.Candidate)
	if err != nil {
		return err
	}
	for path, file := range files {
		obj, err := w.Store.Get(file.ID)
		if err != nil {
			return err
		}
		if obj.Type != "blob" {
			return errors.New("expected a candidate blob")
		}
		target := filepath.Join(dir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return err
		}
		mode := os.FileMode(0644)
		if file.Mode == "exec" {
			mode = 0755
		}
		if err := os.WriteFile(target, obj.Data, mode); err != nil {
			return err
		}
	}
	return w.StartTaskCheck(check)
}

func (c *checkCoordinator) finish(check *workspace.TaskCheck, passed bool) error {
	w, err := openCheckWorkspace(c.root)
	if err != nil {
		return err
	}
	defer w.Close()
	state, err := checkState(w.Root)
	if err != nil {
		return err
	}
	if w.Root != c.root || !os.SameFile(c.state, state) {
		return errors.New("task coordinator replaced; result discarded")
	}
	if err := w.Ready(); err != nil {
		return err
	}
	return w.FinishTaskCheck(check, passed)
}
