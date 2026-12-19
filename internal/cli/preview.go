package cli

import (
	"errors"
	"fmt"
	"unicode/utf8"

	"crease/internal/diff"
	"crease/internal/objectstore"
	"crease/internal/workspace"
)

// fileChange describes content and mode without fetching deferred blob data.
type fileChange struct {
	Path   string            `json:"path"`
	Code   string            `json:"code"`
	Before *objectstore.File `json:"before"`
	After  *objectstore.File `json:"after"`
}

func describeChanges(left, right objectstore.Snapshot) []fileChange {
	paths := sortedPaths(objectstore.FileChanges(left, right))
	changes := make([]fileChange, 0, len(paths))
	for _, p := range paths {
		c := fileChange{Path: p, Code: "M"}
		if f, ok := left[p]; ok {
			c.Before = &f
		} else {
			c.Code = "A"
		}
		if f, ok := right[p]; ok {
			c.After = &f
		} else {
			c.Code = "D"
		}
		changes = append(changes, c)
	}
	return changes
}

type commitPreview struct {
	Patch       *string      `json:"patch,omitempty"`
	Plan        string       `json:"plan"`
	Branch      string       `json:"branch"`
	Head        string       `json:"head"`
	Parents     []string     `json:"parents"`
	Tree        string       `json:"tree"`
	Changes     []fileChange `json:"changes"`
	Committable bool         `json:"committable"`
}

func (a *app) previewCommit(w *workspace.Workspace, paths []string, guard workspace.CommitGuard, asJSON, patch bool) error {
	head, err := w.Head()
	if err != nil {
		return err
	}
	left, err := w.CommittedSnapshot(head)
	if err != nil {
		return err
	}
	var right objectstore.Snapshot
	var selected []byte
	if len(guard.Hunks) != 0 {
		_, right, selected, err = w.InspectHunks(paths, guard.Hunks)
	} else {
		right, err = w.InspectPaths(paths)
	}
	if err != nil {
		return err
	}
	plan := commitPreview{Branch: w.Branch(), Head: head, Parents: []string{}}
	root := ""
	if head != "" {
		c, err := w.Store.Commit(head)
		if err != nil {
			return err
		}
		root = c.Tree
		plan.Parents = append(plan.Parents, head)
	}
	pending, err := w.MergeState()
	if err != nil {
		return err
	}
	if pending != nil && pending.Head == head {
		plan.Parents = append(plan.Parents, pending.Other)
	}
	plan.Tree, err = w.Store.PreviewTree(root, objectstore.FileChanges(left, right))
	if err != nil {
		return err
	}
	if err := guard.Check(plan.Branch, plan.Parents, plan.Tree); err != nil {
		return err
	}
	plan.Plan = workspace.CommitPlanID(plan.Branch, plan.Parents, plan.Tree)
	plan.Changes = describeChanges(left, right)
	plan.Committable = len(plan.Changes) > 0 || len(plan.Parents) == 2 || (head == "" && paths == nil)
	if patch {
		// Read against the inspected IDs. WorkingBytes rejects a concurrent
		// edit instead of showing a patch for a different proposal.
		read, err := a.diffReader(w, left, right, true)
		if err != nil {
			return err
		}
		if len(guard.Hunks) != 0 {
			workingRead := read
			read = func(p string, file objectstore.File, isRight bool) ([]byte, error) {
				if isRight && p == paths[0] {
					return selected, nil
				}
				return workingRead(p, file, isRight)
			}
		}
		text, err := diff.UnifiedWith(left, right, read)
		if err != nil {
			return err
		}
		if asJSON && !utf8.ValidString(text) {
			return errors.New("patch is not valid UTF-8; omit --json to inspect raw bytes")
		}
		plan.Patch = &text
	}
	if asJSON {
		return writeJSON(a.out, plan)
	}
	if head == "" {
		head = "unborn"
	}
	fmt.Fprintf(a.out, "Branch: %s\nHEAD: %s\nTree: %s\nPlan: %s\n", plan.Branch, head, plan.Tree, plan.Plan)
	for _, c := range plan.Changes {
		fmt.Fprintf(a.out, "%s\t%s\n", c.Code, quotePath(c.Path))
	}
	if plan.Patch != nil {
		fmt.Fprint(a.out, *plan.Patch)
	}
	if !plan.Committable {
		fmt.Fprintln(a.out, "nothing to commit")
	}
	return nil
}
