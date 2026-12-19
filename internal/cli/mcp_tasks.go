package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"crease/internal/model"
	"crease/internal/workspace"
)

// The registry controls which operations are enabled. Keep the dispatcher
// explicit as well. In particular, no tool can execute a check command.
func (a *app) mcpTask(w *workspace.Workspace, op string, arg mcpArguments, workers string) error {
	name := arg.str("name")
	validName := func(s string) bool { return model.ValidRef(s) && model.ValidPath(s) && !strings.Contains(s, "/") }
	if name != "" && !validName(name) {
		return errors.New("invalid task name")
	}
	args := []string{op, "--json"}
	if arg["patch"] == true {
		args = append(args, "--patch")
	}
	switch op {
	case "list":
	case "events", "show":
		args = append(args, name)
	case "checks", "land":
		if !model.ValidID(arg.str("candidate")) {
			return errors.New("expected a full task candidate ID")
		}
		args = append(args, arg.str("candidate"))
	case "plan":
		for _, task := range arg["tasks"].([]string) {
			if !validName(task) {
				return errors.New("invalid task name")
			}
			args = append(args, task)
		}
	case "start", "submit":
		if workers == "" || !validName(name) || !model.ValidID(arg.str("head")) {
			return errors.New("expected a configured worker directory, task name and full commit ID")
		}
		dir := filepath.Join(workers, name)
		args = append(args, name, "--expect-head="+arg.str("head"))
		if op == "start" {
			args = append(args, "--dir="+dir, "--expect-branch="+arg.str("branch"), "--owner="+arg.str("owner"), "--title="+arg.str("title"))
			if checks, ok := arg["require"].([]string); ok {
				for _, check := range checks {
					args = append(args, "--require="+check)
				}
			}
			args = arg.scoped(args)
		} else {
			t, err := w.Task(name)
			if err != nil {
				return err
			}
			st, err := os.Lstat(dir)
			if t.Path != dir || err != nil || !st.IsDir() {
				return errors.New("task must use its named directory under the configured worktree parent")
			}
			args = append(args, "--summary="+arg.str("summary"))
		}
	default:
		return errors.New("unknown task tool")
	}
	return a.task(w, args)
}
