package cli

import (
	"errors"
	"fmt"

	"crease/internal/objectstore"
	"crease/internal/workspace"
)

func init() {
	registerLocal("hunks", "hunks [--json] -- FILE\n\nReview individual text edits. Repeat --hunk ID on commit -- FILE to combine edits. Mode changes stay in the checkout.", "List selectable edits for commit --hunk", (*app).hunks)
}

// Fetch only the requested base blob when missing in a partial clone.
func (a *app) prepareHunks(w *workspace.Workspace, paths []string) error {
	if len(paths) != 1 {
		return errors.New("hunks require exactly one file after --")
	}
	head, err := w.Head()
	if err != nil {
		return err
	}
	base, err := w.CommittedSnapshot(head)
	if err != nil {
		return err
	}
	p := paths[0]
	if file, ok := base[p]; ok && workspace.Selected(p, w.Sparse()) && !w.Store.Exists(file.ID) {
		_, err = a.diffReader(w, objectstore.Snapshot{p: file}, nil, false)
	}
	return err
}

func (a *app) hunks(w *workspace.Workspace, args []string) error {
	f := a.flags("hunks")
	asJSON := f.Bool("json", false, "print text edits and their IDs as JSON")
	if err := parsePaths(f, args, nil); err != nil {
		return err
	}
	paths, err := w.ProjectPaths(a.cwd, f.Args())
	if err != nil {
		return err
	}
	if err := a.prepareHunks(w, paths); err != nil {
		return err
	}
	review, _, _, err := w.InspectHunks(paths, nil)
	if err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(a.out, review)
	}
	fmt.Fprintf(a.out, "%s (HEAD %s)\n", quotePath(review.Path), review.Head)
	if review.Before.Mode != review.After.Mode {
		fmt.Fprintln(a.out, "Mode change will stay in the checkout.")
	}
	if len(review.Hunks) == 0 {
		fmt.Fprintln(a.out, "No text changes.")
	}
	for _, h := range review.Hunks {
		fmt.Fprintf(a.out, "\n--hunk %s\n%s", h.ID, h.Patch)
	}
	return nil
}
