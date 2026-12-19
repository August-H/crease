package cli

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"crease/internal/diff"
	"crease/internal/model"
	"crease/internal/objectstore"
	"crease/internal/workspace"
)

func taskPatch(w *workspace.Workspace, left, right objectstore.Snapshot, asJSON bool) (string, error) {
	text, err := diff.Unified(w.Store, left, right)
	if err != nil {
		return "", err
	}
	if asJSON && !utf8.ValidString(text) {
		return "", errors.New("patch is not valid UTF-8; use text output")
	}
	return text, nil
}

type taskPreview struct {
	workspace.TaskPlan
	Tree      string       `json:"tree"`
	Changes   []fileChange `json:"changes"`
	Conflicts []string     `json:"conflicts"`
	BlockedBy string       `json:"blocked_by,omitempty"`
	Patch     string       `json:"patch,omitempty"`
}

// Each input contributes a real two-parent merge. Only the final commit is
// checked out, after all conflicts, checks and publication guards are resolved.
func (a *app) taskPlan(w *workspace.Workspace, names []string, patch, asJSON bool) error {
	head, err := w.Head()
	if err != nil {
		return err
	}
	if head == "" {
		return errors.New("task planning requires a target commit")
	}
	plan := taskPreview{TaskPlan: workspace.TaskPlan{Branch: w.Branch(), Head: head, Required: []string{}, Submissions: []workspace.Submission{}}, Changes: []fileChange{}, Conflicts: []string{}}
	tasks := make([]workspace.Task, 0, len(names))
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] {
			return fmt.Errorf("duplicate task %q", name)
		}
		seen[name] = true
		t, err := w.Task(name)
		if err != nil {
			return err
		}
		if t.State != "submitted" || t.Target != plan.Branch {
			return fmt.Errorf("task %q must be submitted for %s", name, plan.Branch)
		}
		tasks = append(tasks, t)
		plan.Submissions = append(plan.Submissions, workspace.Submission{Name: name, Head: t.Head, Updated: t.Updated})
		plan.Required = append(plan.Required, t.Required...)
	}
	slices.Sort(plan.Required)
	plan.Required = slices.Compact(plan.Required)
	tip := head
	// Track just the new side of each worker history. Most parallel branches
	// share the coordinator's starting point and no other new commits.
	batch := make(map[string]bool)
	for _, t := range tasks {
		if t.After != "" {
			dep, err := w.Task(t.After)
			if err != nil {
				return err
			}
			if dep.State == "cancelled" || dep.Head != t.Base {
				return fmt.Errorf("task %q was based on a superseded submission of %q", t.Name, t.After)
			}
		}
		if t.Base != head {
			// A different starting point may share history on either side
			// of the cutoff. Use normal merge-base selection from here on.
			batch = nil
		}
		base, err := taskMergeBase(w.Store, batch, tip, t)
		if err != nil {
			return err
		}
		before, current, after, err := taskMergeInputs(w.Store, base, tip, t.Head)
		if err != nil {
			return err
		}
		merged, err := diff.Snapshots(w.Store, before, current, after)
		if err != nil {
			var conflict *diff.ConflictError
			if !errors.As(err, &conflict) {
				return err
			}
			plan.BlockedBy, plan.Conflicts, plan.Tree = t.Name, conflict.Paths, ""
			if asJSON {
				return writeJSON(a.out, plan)
			}
			fmt.Fprintf(a.out, "Task %s conflicts on %s\n", t.Name, strings.Join(conflict.Paths, ", "))
			return nil
		}
		parent, err := w.Store.Commit(tip)
		if err != nil {
			return err
		}
		tree, err := w.Store.UpdateTree(parent.Tree, objectstore.FileChanges(current, merged))
		if err != nil {
			return fmt.Errorf("compose task %q: %w", t.Name, err)
		}
		// Stable metadata makes repeated reviews of the same inputs reuse the
		// same candidate and check results. The actual landing time is logged.
		message := "Integrate task " + t.Name
		if t.Title != "" {
			message += ": " + t.Title
		}
		if t.Summary != "" {
			message += "\n\n" + t.Summary
		}
		tip, err = w.Store.PutJSON("commit", model.Commit{Tree: tree, Parents: []string{tip, t.Head}, Author: a.author(w), Message: message, Time: t.Updated})
		if err != nil {
			return err
		}
		plan.Tree = tree
	}
	plan.Candidate = tip
	start, current, err := w.Store.ChangedSnapshots(head, tip)
	if err != nil {
		return err
	}
	plan.Changes = describeChanges(start, current)
	if patch {
		plan.Patch, err = taskPatch(w, start, current, asJSON)
		if err != nil {
			return err
		}
	}
	if err := w.SaveTaskPlan(plan.TaskPlan); err != nil {
		return err
	}
	if asJSON {
		return writeJSON(a.out, plan)
	}
	fmt.Fprintf(a.out, "Candidate: %s\nTarget: %s at %s\n", tip, plan.Branch, head)
	for _, s := range plan.Submissions {
		fmt.Fprintf(a.out, "  %s  %s\n", s.Name, s.Head)
	}
	if len(plan.Required) > 0 {
		fmt.Fprintln(a.out, "Required checks:", strings.Join(plan.Required, ", "))
	}
	for _, c := range plan.Changes {
		fmt.Fprintf(a.out, "%s\t%s\n", c.Code, quotePath(c.Path))
	}
	fmt.Fprint(a.out, plan.Patch)
	return nil
}

// Submission checked that every new parent chain ends at t.Base. When the
// batch has a common cut point, two disjoint sets of new commits can only
// meet at that base. For shared history use the general DAG algorithm.
func taskMergeBase(store objectstore.Store, batch map[string]bool, tip string, t workspace.Task) (string, error) {
	if batch != nil {
		if batch[t.Head] {
			return "", fmt.Errorf("task %q is already included", t.Name)
		}
		visited := map[string]bool{}
		shared := false
		queue := []string{t.Head}
		for len(queue) > 0 {
			id := queue[len(queue)-1]
			queue = queue[:len(queue)-1]
			if id == t.Base || visited[id] {
				continue
			}
			if batch[id] {
				shared = true
				continue
			}
			if len(visited) >= 10000 {
				return "", errors.New("task history exceeds 10000 commits")
			}
			visited[id] = true
			c, err := store.Commit(id)
			if err != nil {
				return "", err
			}
			if len(c.Parents) == 0 {
				return "", errors.New("task base missing from submission")
			}
			queue = append(queue, c.Parents...)
		}
		maps.Copy(batch, visited)
		if !shared {
			return t.Base, nil
		}
	} else {
		ok, err := store.IsAncestor(t.Base, tip)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", fmt.Errorf("base of %q is missing from target; include its prerequisite %q first", t.Name, t.After)
		}
		if included, err := store.IsAncestor(t.Head, tip); err != nil {
			return "", err
		} else if included {
			return "", fmt.Errorf("task %q is already included", t.Name)
		}
	}
	return store.MergeBase(tip, t.Head)
}

// Reconstruct three complete views of only the affected paths. A path
// changed on one side must carry its base value on the unchanged side.
// Directory IDs let ChangedSnapshots skip all untouched subtrees.
func taskMergeInputs(store objectstore.Store, base, left, right string) (objectstore.Snapshot, objectstore.Snapshot, objectstore.Snapshot, error) {
	before, ours, err := store.ChangedSnapshots(base, left)
	if err != nil {
		return nil, nil, nil, err
	}
	old, theirs, err := store.ChangedSnapshots(base, right)
	if err != nil {
		return nil, nil, nil, err
	}
	for path, file := range before {
		if _, changed := old[path]; !changed {
			theirs[path] = file
		}
	}
	for path, file := range old {
		if _, changed := before[path]; !changed {
			ours[path] = file
			before[path] = file
		}
	}
	return before, ours, theirs, nil
}
