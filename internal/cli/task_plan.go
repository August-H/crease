package cli

import (
	"errors"
	"fmt"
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
	start, err := w.Store.Snapshot(head)
	if err != nil {
		return err
	}
	current, tip := start, head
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
		ok, err := w.Store.IsAncestor(t.Base, tip)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("base of %q is missing from target; include its prerequisite %q first", t.Name, t.After)
		}
		if included, err := w.Store.IsAncestor(t.Head, tip); err != nil {
			return err
		} else if included {
			return fmt.Errorf("task %q is already included", t.Name)
		}
		base, err := w.Store.MergeBase(tip, t.Head)
		if err != nil {
			return err
		}
		before, err := w.Store.Snapshot(base)
		if err != nil {
			return err
		}
		after, err := w.Store.Snapshot(t.Head)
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
		current = merged
		plan.Tree = tree
	}
	plan.Candidate = tip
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
