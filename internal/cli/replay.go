package cli

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"crease/internal/diff"
	"crease/internal/model"
	"crease/internal/objectstore"
	"crease/internal/syncer"
	"crease/internal/workspace"
)

func init() {
	for op, summary := range map[string]string{"cherry-pick": "Apply one commit to the current branch", "revert": "Undo one commit with a new commit"} {
		registerLocal(op, op+" [--dry-run] [--json] [--patch] [-m PARENT] [--expect-plan ID] [--expect-head ID|unborn] [--expect-branch NAME] REF", summary, func(a *app, w *workspace.Workspace, args []string) error {
			return a.replay(w, op, args)
		})
	}
}

type replayPlan struct {
	Operation string       `json:"operation"`
	Branch    string       `json:"branch"`
	Head      string       `json:"head"`
	Source    string       `json:"source"`
	Parent    string       `json:"parent"`
	Tree      string       `json:"tree"`
	Plan      string       `json:"plan"`
	Changes   []fileChange `json:"changes"`
	Conflicts []string     `json:"conflicts"`
	Patch     *string      `json:"patch,omitempty"`
	Commit    string       `json:"commit,omitempty"`
}

func (a *app) replay(w *workspace.Workspace, op string, args []string) error {
	f := a.flags(op)
	dry := f.Bool("dry-run", false, "preview without changing files or history")
	asJSON := f.Bool("json", false, "emit one machine-readable result")
	patch := f.Bool("patch", false, "include the unified patch")
	var expected string
	expectID(f, "expect-plan", &expected)
	addRefGuards(f, w)
	mainline := 0
	selectParent := func(value string) error {
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 || mainline != 0 {
			return errors.New("specify one positive parent number")
		}
		mainline = n
		return nil
	}
	f.Func("m", "mainline parent number for a merge", selectParent)
	f.Func("mainline", "mainline parent number for a merge", selectParent)
	if err := parse(f, args); err != nil {
		return err
	}
	if f.NArg() != 1 {
		return errors.New("usage: crease " + usages[op])
	}
	if pending, err := w.MergeState(); err != nil {
		return err
	} else if pending != nil {
		return errors.New("a merge is pending; use merge --continue or merge --abort")
	}
	if err := w.Clean(); err != nil {
		return err
	}
	plan := replayPlan{Operation: op, Branch: w.Branch(), Conflicts: []string{}}
	var err error
	plan.Head, err = w.Head()
	if err != nil {
		return err
	}
	plan.Source, err = resolve(w, f.Arg(0))
	if err != nil {
		return err
	}
	if plan.Source == "" {
		return errors.New("source revision has no commits")
	}
	source, err := w.Store.Commit(plan.Source)
	if err != nil {
		return err
	}
	switch {
	case len(source.Parents) > 1 && mainline == 0:
		return errors.New("merge commit requires -m PARENT")
	case mainline != 0 && len(source.Parents) < 2:
		return errors.New("-m requires a merge commit")
	case mainline > len(source.Parents):
		return errors.New("mainline parent does not exist")
	case mainline != 0:
		plan.Parent = source.Parents[mainline-1]
	case len(source.Parents) == 1:
		plan.Parent = source.Parents[0]
	}
	base, err := w.Store.Snapshot(plan.Parent)
	if err != nil {
		return err
	}
	right, err := w.Store.Snapshot(plan.Source)
	if err != nil {
		return err
	}
	if op == "revert" {
		base, right = right, base
	}
	left, err := w.Store.Snapshot(plan.Head)
	if err != nil {
		return err
	}
	sparse := w.Sparse()
	if err = a.ensureReplay(w, base, left, right, sparse, *patch); err != nil {
		return err
	}

	var merged objectstore.Snapshot
	var blobs map[string][]byte
	if *patch {
		merged, blobs, err = diff.PreviewWithBlobs(w.Store, base, left, right)
	} else {
		merged, err = diff.PreviewSnapshots(w.Store, base, left, right)
	}
	var conflict *diff.ConflictError
	if err != nil {
		if !errors.As(err, &conflict) {
			return err
		}
		plan.Conflicts = conflict.Paths
		// mergeSnapshots omits conflicted paths. They aren't proposed deletions.
		for _, p := range conflict.Paths {
			if file, ok := left[p]; ok {
				merged[p] = file
			}
		}
	} else {
		plan.Tree, err = w.Store.PreviewTree("", merged)
		if err != nil {
			return err
		}
		if err = w.PreviewCheckout(left, merged, sparse); err != nil {
			return err
		}
		// Branch names and IDs cannot contain NUL. Bind the source even when
		// two different commits produce an identical tree.
		inputs := strings.Join([]string{"replay-v1", op, plan.Branch, plan.Head, plan.Source, plan.Parent, plan.Tree}, "\x00")
		plan.Plan = fmt.Sprintf("%x", sha256.Sum256([]byte(inputs)))
	}
	if expected != "" && expected != plan.Plan {
		return errors.New("replay plan changed; preview again")
	}
	plan.Changes = describeChanges(left, merged)
	if *patch {
		patchText, err := diff.UnifiedWith(left, merged, func(_ string, file objectstore.File, _ bool) ([]byte, error) {
			if data, ok := blobs[file.ID]; ok {
				return data, nil
			}
			obj, err := w.Store.Get(file.ID)
			return obj.Data, err
		})
		if err != nil {
			return err
		}
		if *asJSON && !utf8.ValidString(patchText) {
			return errors.New("patch is not valid UTF-8; omit --json to inspect raw bytes")
		}
		plan.Patch = &patchText
	}
	if !*dry && conflict == nil && len(plan.Changes) > 0 {
		// Only materialize synthesized bytes once all guards have passed.
		if blobs == nil {
			merged, err = diff.Snapshots(w.Store, base, left, right)
			if err != nil {
				return err
			}
		} else {
			for _, data := range blobs {
				if _, err = w.Store.Put(model.Object{Type: "blob", Data: data}); err != nil {
					return err
				}
			}
		}
		plan.Commit, err = a.applyReplay(w, plan, source, merged, sparse)
		if err != nil {
			return err
		}
	}
	if err := a.printReplay(plan, *asJSON); err != nil {
		return err
	}
	if conflict != nil && !*dry {
		return fmt.Errorf("%w; no changes applied", conflict)
	}
	return nil
}

func (a *app) printReplay(plan replayPlan, asJSON bool) error {
	if asJSON {
		return writeJSON(a.out, plan)
	}
	fmt.Fprintf(a.out, "%s %s on %s\n", plan.Operation, plan.Source, plan.Branch)
	if plan.Plan != "" {
		fmt.Fprintf(a.out, "Tree: %s\nPlan: %s\n", plan.Tree, plan.Plan)
	}
	for _, c := range plan.Changes {
		fmt.Fprintf(a.out, "%s\t%s\n", c.Code, quotePath(c.Path))
	}
	for _, p := range plan.Conflicts {
		fmt.Fprintf(a.out, "CONFLICT\t%s\n", quotePath(p))
	}
	if plan.Patch != nil {
		fmt.Fprint(a.out, *plan.Patch)
	}
	if plan.Commit != "" {
		fmt.Fprintf(a.out, "Committed %s\n", plan.Commit)
	} else if len(plan.Conflicts) == 0 && len(plan.Changes) == 0 {
		fmt.Fprintln(a.out, "Nothing to apply.")
	}
	return nil
}

// Deferred clones need only three-way inputs, visible incoming files, and
// (when requested) both sides of the patch. Leave unrelated paths deferred.
func (a *app) ensureReplay(w *workspace.Workspace, base, left, right objectstore.Snapshot, sparse []string, patch bool) error {
	var missing []string
	need := func(file objectstore.File) {
		if file.ID != "" && !w.Store.Exists(file.ID) {
			missing = append(missing, file.ID)
		}
	}
	for p := range objectstore.FileChanges(base, right) {
		b, l, r := base[p], left[p], right[p]
		switch {
		case l == r:
			continue
		case l == b:
			if patch || workspace.Selected(p, sparse) {
				need(r)
			}
			if patch {
				need(l)
			}
		case b.ID != "" && l.ID != "" && r.ID != "":
			need(b)
			need(l)
			need(r)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	c, err := a.connect(w)
	if err != nil {
		return err
	}
	defer c.Close()
	return syncer.Download(c, w.Store, missing)
}

func (a *app) applyReplay(w *workspace.Workspace, plan replayPlan, source model.Commit, merged objectstore.Snapshot, sparse []string) (string, error) {
	tree, err := w.Store.WriteTree(merged)
	if err != nil {
		return "", err
	}
	if tree != plan.Tree {
		return "", errors.New("replay tree changed during apply")
	}
	author, message := source.Author, source.Message+"\n\n(cherry picked from commit "+plan.Source+")"
	if plan.Operation == "revert" {
		subject, _, _ := strings.Cut(source.Message, "\n")
		author, message = a.author(w), fmt.Sprintf("Revert %q\n\nThis reverts commit %s.", subject, plan.Source)
	}
	if len(source.Parents) > 1 {
		message += "\nMainline: " + plan.Parent
	}
	parents := []string{}
	if plan.Head != "" {
		parents = append(parents, plan.Head)
	}
	id, err := w.Store.PutJSON("commit", model.Commit{Tree: tree, Parents: parents, Author: author, Message: message, Time: time.Now().UTC().Format(time.RFC3339Nano)})
	if err != nil {
		return "", err
	}
	if err = w.Checkout(plan.Branch, id, true, false, sparse); err != nil {
		return "", err
	}
	return id, nil
}
