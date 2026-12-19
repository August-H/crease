package cli

import (
	"errors"
	"fmt"
	"time"

	"crease/internal/diff"
	"crease/internal/model"
	"crease/internal/workspace"
)

type mergePreview struct {
	Branch    string       `json:"branch"`
	Strategy  string       `json:"strategy"`
	Head      string       `json:"head"`
	Other     string       `json:"other"`
	Base      string       `json:"base"`
	Conflicts []string     `json:"conflicts"`
	Changes   []fileChange `json:"changes"`
}

func (a *app) printMergePreview(plan mergePreview, asJSON bool) error {
	if asJSON {
		return writeJSON(a.out, plan)
	}
	fmt.Fprintf(a.out, "Merge: %s\nBranch: %s\nHEAD: %s\nOther: %s\nBase: %s\n", plan.Strategy, plan.Branch, plan.Head, plan.Other, plan.Base)
	for _, change := range plan.Changes {
		fmt.Fprintf(a.out, "%s\t%s\n", change.Code, quotePath(change.Path))
	}
	for _, p := range plan.Conflicts {
		fmt.Fprintf(a.out, "CONFLICT\t%s\n", quotePath(p))
	}
	return nil
}

func (a *app) merge(w *workspace.Workspace, args []string) error {
	if len(args) == 1 && (args[0] == "--continue" || args[0] == "--abort") {
		m, err := w.MergeState()
		if err != nil {
			return err
		}
		if m == nil {
			return errors.New("no merge is pending")
		}
		if args[0] == "--abort" {
			return w.AbortMerge()
		}
		_, err = w.Commit("Merge "+m.Ref, a.author(w), nil)
		return err
	}
	f := a.flags("merge")
	dryRun := f.Bool("dry-run", false, "preview the merge without changing the workspace")
	asJSON := f.Bool("json", false, "describe a merge preview as JSON")
	addRefGuards(f, w)
	if err := parse(f, args); err != nil {
		return err
	}
	if f.NArg() != 1 || (*asJSON && !*dryRun) {
		return errors.New("usage: crease " + usages["merge"])
	}
	ref := f.Arg(0)
	if pending, err := w.MergeState(); err != nil {
		return err
	} else if pending != nil {
		return errors.New("a merge is pending; use merge --continue or merge --abort")
	}
	if err := w.Clean(); err != nil {
		return err
	}
	head, err := w.Head()
	if err != nil {
		return err
	}
	other, err := resolve(w, ref)
	if err != nil {
		return err
	}
	if other == "" {
		return errors.New("cannot merge an empty branch")
	}
	plan := mergePreview{Branch: w.Branch(), Head: head, Other: other, Changes: []fileChange{}, Conflicts: []string{}}
	if ok, err := w.Store.IsAncestor(other, head); err != nil {
		return err
	} else if ok {
		if *dryRun {
			plan.Strategy, plan.Base = "up-to-date", other
			return a.printMergePreview(plan, *asJSON)
		}
		fmt.Fprintln(a.out, "Already up to date.")
		return nil
	}
	fastForward, err := w.Store.IsAncestor(head, other)
	if err != nil {
		return err
	}
	originalSparse := w.Sparse()
	if fastForward {
		if !*dryRun {
			if err := a.ensure(w, other, originalSparse); err != nil {
				return err
			}
			return w.Checkout(w.Branch(), other, true, false, originalSparse)
		}
		plan.Strategy, plan.Base = "fast-forward", head
	}
	left, err := w.Store.Snapshot(head)
	if err != nil {
		return err
	}
	right, err := w.Store.Snapshot(other)
	if err != nil {
		return err
	}
	merged, selected := right, originalSparse
	var conflicts *diff.ConflictError
	if !fastForward {
		plan.Strategy = "merge"
		plan.Base, err = w.Store.MergeBase(head, other)
		if err != nil {
			return err
		}
		for _, id := range []string{other, plan.Base, head} {
			if err = a.ensure(w, id, nil); err != nil {
				return err
			}
		}
		base, err := w.Store.Snapshot(plan.Base)
		if err != nil {
			return err
		}
		combine := diff.Snapshots
		if *dryRun {
			combine = diff.PreviewSnapshots
		}
		merged, err = combine(w.Store, base, left, right)
		if err != nil && !errors.As(err, &conflicts) {
			return err
		}
		if conflicts != nil {
			plan.Strategy, plan.Conflicts = "conflict", conflicts.Paths
			selected = append([]string{}, originalSparse...)
			for _, p := range conflicts.Paths {
				if f, ok := left[p]; ok {
					merged[p] = f
				} else {
					delete(merged, p)
				}
				if len(originalSparse) > 0 && !workspace.Selected(p, selected) {
					selected = append(selected, p)
				}
			}
		}
	}
	if *dryRun {
		if !fastForward {
			// Catch invalid paths and case collisions before predicting success.
			if _, err := w.Store.PreviewTree("", merged); err != nil {
				return err
			}
		}
		if err := w.PreviewCheckout(left, merged, selected); err != nil {
			return err
		}
		plan.Changes = describeChanges(left, merged)
		return a.printMergePreview(plan, *asJSON)
	}
	tree, err := w.Store.WriteTree(merged)
	if err != nil {
		return err
	}
	message := "Merge " + ref
	if conflicts != nil {
		message = "Pending merge of " + ref
	}
	id, err := w.Store.PutJSON("commit", model.Commit{Tree: tree, Parents: []string{head, other}, Author: a.author(w), Time: time.Now().UTC().Format(time.RFC3339Nano), Message: message})
	if err != nil {
		return err
	}
	if conflicts == nil {
		return w.Checkout(w.Branch(), id, true, false, selected)
	}
	if err := w.StartMerge(workspace.MergeState{
		Branch: w.Branch(), Head: head, Other: other, Ref: ref,
		Pending: id, Sparse: originalSparse, Conflicts: conflicts.Paths,
	}, selected); err != nil {
		return err
	}
	return fmt.Errorf("%w; nonconflicting changes applied, conflicting paths retain this branch's contents. Resolve them, then run crease merge --continue or crease merge --abort", conflicts)
}
