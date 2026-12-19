package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"crease/internal/model"
	"crease/internal/objectstore"
	"crease/internal/syncer"
	"crease/internal/workspace"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const taskUsage = `task start NAME [--dir PATH] [--owner NAME] [--title TEXT] [--after TASK] [--shared] [--require CHECK]... [--expect-head ID] [--expect-branch BRANCH] [--json] -- PATH...
       crease task list | show NAME [--patch] | events NAME
       crease task submit NAME [--expect-head ID] [--summary TEXT]
       crease task cancel NAME
       crease task plan NAME... [--patch]
       crease task check CANDIDATE --name CHECK [--timeout DURATION] -- PROGRAM [ARG...]
       crease task checks CANDIDATE | land CANDIDATE

All subcommands accept --json before the separator. Run in the coordinating workspace.
Use @NAME to inspect a submitted revision. A submission includes committed changes only.`

func init() {
	registerLocal("task", taskUsage, "Coordinate, test and land isolated tasks", (*app).task)
}

func (a *app) task(w *workspace.Workspace, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: crease " + taskUsage)
	}
	op, args := args[0], args[1:]
	if op == "check" {
		return a.taskCheck(w, args)
	}
	f := a.flags("task " + op)
	asJSON := f.Bool("json", false, "write structured results")
	var dir, title, owner, after, expected, summary string
	var shared, patch bool
	required := []string{}
	switch op {
	case "start":
		f.StringVar(&dir, "dir", "", "new worker directory")
		f.StringVar(&title, "title", "", "describe the assignment")
		f.StringVar(&owner, "owner", "", "worker label")
		f.StringVar(&after, "after", "", "base work on this submitted task")
		f.BoolVar(&shared, "shared", false, "explicitly allow overlapping claims")
		f.Func("require", "require a named check on the combined candidate", func(name string) error {
			if !model.ValidRef(name) {
				return errors.New("invalid check name")
			}
			if !slices.Contains(required, name) {
				required = append(required, name)
			}
			return nil
		})
		addRefGuards(f, w)
	case "submit":
		expectID(f, "expect-head", &expected)
		f.StringVar(&summary, "summary", "", "describe the handoff")
	case "plan", "show":
		f.BoolVar(&patch, "patch", false, "include the unified patch")
	case "list", "events", "checks", "land", "cancel":
	default:
		return errors.New("usage: crease " + taskUsage)
	}
	var paths []string
	if err := parsePaths(f, args, &paths); err != nil {
		return err
	}
	minArgs, maxArgs := 1, 1
	switch op {
	case "list":
		minArgs, maxArgs = 0, 0
	case "plan":
		maxArgs = 128
	}
	if (paths != nil) != (op == "start") || f.NArg() < minArgs || f.NArg() > maxArgs {
		return errors.New("usage: crease " + taskUsage)
	}
	name := f.Arg(0)
	switch op {
	case "list":
		tasks, err := w.Tasks()
		if err != nil {
			return err
		}
		return a.printTasks(tasks, "tasks", *asJSON)
	case "events":
		if _, err := w.Task(name); err != nil {
			return err
		}
		events, err := w.TaskEvents(name)
		if err != nil {
			return err
		}
		return a.printTasks(events, "events", *asJSON)
	case "show":
		t, err := w.Task(name)
		if err != nil {
			return err
		}
		return a.showTask(w, t, patch, *asJSON)
	case "checks":
		return a.taskChecks(w, name, *asJSON)
	}
	if err := noPendingMerge(w); err != nil {
		return err
	}
	switch op {
	case "plan":
		return a.taskPlan(w, f.Args(), patch, *asJSON)
	case "land":
		p, err := w.TaskPlan(name)
		if err != nil {
			return err
		}
		if err := w.LandTasks(p); err != nil {
			return err
		}
		if *asJSON {
			return writeJSON(a.out, p)
		}
		fmt.Fprintf(a.out, "Landed %d task(s) on %s at %s.\n", len(p.Submissions), p.Branch, p.Candidate)
		return nil
	}
	var t workspace.Task
	var err error
	if op == "start" {
		scope, e := w.ProjectPaths(a.cwd, paths)
		if e != nil {
			return e
		}
		t = workspace.Task{Name: name, Title: title, Owner: owner, Target: w.Branch(), Scope: scope, Required: required, Shared: shared, After: after, Branch: "task/" + name, Path: dir, State: "active"}
		err = a.startTask(w, &t)
	} else {
		t, err = w.Task(name)
		if err == nil && (t.State != "active" && t.State != "submitted") {
			return fmt.Errorf("task %q is %s", name, t.State)
		}
		if err == nil && op == "submit" {
			oldHead, oldSummary := t.Head, t.Summary
			err = submitTask(w, &t, expected, summary)
			if err == nil && t.Head == oldHead && t.Summary == oldSummary {
				if *asJSON {
					return writeJSON(a.out, t)
				}
				return a.printTasks([]workspace.Task{t}, "tasks", false)
			}
		}
		if err == nil && op == "cancel" {
			t.State = "cancelled"
		}
	}
	if err != nil {
		return err
	}
	if err := w.SaveTask(&t); err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(a.out, t)
	}
	return a.printTasks([]workspace.Task{t}, "tasks", false)
}

func noPendingMerge(w *workspace.Workspace) error {
	m, err := w.MergeState()
	if err != nil {
		return err
	}
	if m != nil {
		return errors.New("finish or abort the pending merge first")
	}
	return nil
}

func (a *app) printTasks(list []workspace.Task, key string, asJSON bool) error {
	if asJSON {
		return writeJSON(a.out, map[string]any{key: list})
	}
	for _, t := range list {
		head := t.Head
		if head == "" {
			head = t.Base
		}
		fmt.Fprintf(a.out, "%-10s %-16s %s  %s  %s  %q\n", t.State, t.Name, short(head), t.Updated, quotePath(t.Path), t.Title)
	}
	return nil
}

func overlaps(a, b string) bool {
	fold := func(p string) string { return cases.Fold().String(norm.NFC.String(p)) }
	a, b = fold(a), fold(b)
	return a == "." || b == "." || a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

func (a *app) startTask(w *workspace.Workspace, t *workspace.Task) error {
	if !model.ValidRef(t.Name) || !model.ValidPath(t.Name) || !validWorktreeBranch(t.Branch) || strings.Contains(t.Name, "/") {
		return errors.New("invalid task name; use one path component, e.g. fix-parser")
	}
	if len(t.Scope) > 128 || len(t.Title)+len(t.Owner) > 8192 {
		return errors.New("task description or scope too large")
	}
	head, err := w.Head()
	if err != nil {
		return err
	}
	if head == "" {
		return errors.New("task start requires a committed base")
	}
	t.Base = head
	if t.After != "" {
		prev, err := w.Task(t.After)
		if err != nil {
			return err
		}
		if prev.State != "submitted" || prev.Target != t.Target {
			return errors.New("--after requires a submitted task on this branch")
		}
		t.Base = prev.Head
	}
	slices.Sort(t.Scope)
	t.Scope = slices.Compact(t.Scope)
	for _, path := range t.Scope {
		if sparse := w.Sparse(); len(sparse) > 0 && (path == "." || !workspace.Selected(path, sparse)) {
			return fmt.Errorf("scope %q must be inside the sparse selection", path)
		}
	}
	tasks, err := w.Tasks()
	if err != nil {
		return err
	}
	for _, other := range tasks {
		if t.Name == other.Name {
			return fmt.Errorf("task name %q is already in use", t.Name)
		}
		if t.Shared || other.Target != t.Target || (other.State != "active" && other.State != "submitted") {
			continue
		}
		for _, a := range t.Scope {
			for _, b := range other.Scope {
				if overlaps(a, b) {
					return fmt.Errorf("scope %q overlaps task %q (%s); use --shared for intentional overlap", a, other.Name, b)
				}
			}
		}
	}
	if t.Path == "" {
		t.Path = filepath.Join(filepath.Dir(w.Root), filepath.Base(w.Root)+"-workers", t.Name)
	}
	if err := a.ensure(w, t.Base, w.Sparse()); err != nil {
		return err
	}
	t.Path, err = newWorktreeDir(w.Root, t.Path)
	if err != nil {
		return err
	}
	if err := seedWorktree(w, t.Path, t.Branch, t.Base); err != nil {
		return fmt.Errorf("incomplete worker at %q: %w", t.Path, err)
	}
	return nil
}

// Check every parent edge. A forbidden edit followed by a revert would be
// invisible in an endpoint diff but would still enter the published history.
func checkTaskHistory(s objectstore.Store, t workspace.Task, head string) error {
	seen := map[string]bool{t.Base: true}
	queue := []string{head}
	for len(queue) > 0 {
		id := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if seen[id] {
			continue
		}
		if len(seen) > 10000 {
			return errors.New("task history exceeds 10000 commits")
		}
		seen[id] = true
		c, err := s.Commit(id)
		if err != nil {
			return err
		}
		if len(c.Parents) == 0 {
			return errors.New("task history is not rooted at its assigned base")
		}
		for _, parent := range c.Parents {
			l, r, err := s.ChangedSnapshots(parent, id)
			if err != nil {
				return err
			}
			for _, change := range describeChanges(l, r) {
				if !slices.Contains(t.Scope, ".") && !workspace.Selected(change.Path, t.Scope) {
					return fmt.Errorf("task %q commit %s changes %q outside its assigned scope", t.Name, short(id), change.Path)
				}
			}
			queue = append(queue, parent)
		}
	}
	return nil
}

func submitTask(w *workspace.Workspace, t *workspace.Task, expected, summary string) error {
	if len(summary) > 65536 {
		return errors.New("task summary too large")
	}
	if st, err := os.Lstat(filepath.Join(t.Path, ".crease", "state.db")); err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("missing worker at %q", t.Path)
	}
	worker, err := workspace.Find(t.Path)
	if err != nil {
		return err
	}
	defer worker.Close()
	if err := worker.Ready(); err != nil {
		return err
	}
	if err := noPendingMerge(worker); err != nil {
		return err
	}
	if worker.Branch() != t.Branch || worker.Config("worktree.branch") != t.Branch || worker.Config("worktree.base") != t.Base {
		return errors.New("worker branch or base changed")
	}
	if err := checkExpectedHead(worker, expected); err != nil {
		return err
	}
	head, err := worker.Head()
	if err != nil {
		return err
	}
	if head == t.Base || head == "" {
		return errors.New("no commits to submit")
	}
	if t.Head != "" {
		ok, err := worker.Store.IsAncestor(t.Head, head)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("the new submission must extend the previous one")
		}
	}
	if err := checkTaskHistory(worker.Store, *t, head); err != nil {
		return err
	}
	if err := syncer.CollectWorktree(w.Store, worker.Store, head, t.Base); err != nil {
		return err
	}
	t.Head, t.Summary, t.State = head, summary, "submitted"
	return nil
}

func (a *app) showTask(w *workspace.Workspace, t workspace.Task, patch, asJSON bool) error {
	var left, right objectstore.Snapshot
	var err error
	if t.Head != "" {
		left, right, err = w.Store.ChangedSnapshots(t.Base, t.Head)
		if err != nil {
			return err
		}
	}
	report := struct {
		workspace.Task
		Changes []fileChange `json:"changes"`
		Patch   string       `json:"patch,omitempty"`
	}{Task: t, Changes: describeChanges(left, right)}
	if patch {
		report.Patch, err = taskPatch(w, left, right, asJSON)
		if err != nil {
			return err
		}
	}
	if asJSON {
		return writeJSON(a.out, report)
	}
	fmt.Fprintf(a.out, "%s (%s) on %s, owner %q\n%s\nWorker: %s\nBase: %s\nHead: %s\nScope: %q\n%s\n", t.Name, t.State, t.Target, t.Owner, t.Title, quotePath(t.Path), t.Base, t.Head, t.Scope, t.Summary)
	for _, c := range report.Changes {
		fmt.Fprintf(a.out, "%s\t%s\n", c.Code, quotePath(c.Path))
	}
	fmt.Fprint(a.out, report.Patch)
	return nil
}
