package workspace

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"strings"

	"crease/internal/model"
	"crease/internal/objectstore"
)

// ProjectPaths translates literal file and directory arguments to repository
// paths. Missing paths are valid selectors for a deletion. No symlinks are
// followed during normalization or during the later descriptor-based scan.
func (w *Workspace) ProjectPaths(cwd string, paths []string) ([]string, error) {
	if paths == nil {
		return nil, nil
	}
	out := make([]string, len(paths))
	for i, p := range paths {
		if p == "" {
			return nil, errors.New("empty path")
		}
		file := p
		if !filepath.IsAbs(file) {
			file = filepath.Join(cwd, file)
		}
		rel, err := filepath.Rel(w.Root, file)
		if err != nil {
			return nil, err
		}
		out[i] = filepath.ToSlash(rel)
		if out[i] != "." && !model.ValidPath(out[i]) {
			return nil, fmt.Errorf("invalid workspace path %q", p)
		}
	}
	return out, nil
}

// InspectPaths previews a commit without storing file contents. A nil scope
// means all tracked changes, while an explicitly empty scope is an error.
func (w *Workspace) InspectPaths(paths []string) (objectstore.Snapshot, error) {
	if paths == nil {
		return w.InspectSnapshot()
	}
	pending, err := w.MergeState()
	if err != nil {
		return nil, err
	}
	if pending != nil {
		return nil, errors.New("cannot commit selected paths during a pending merge")
	}
	head, err := w.Head()
	if err != nil {
		return nil, err
	}
	snapshot, _, err := w.scopedSnapshot(head, paths, false)
	return snapshot, err
}

// InspectDiff reads only the requested working paths. Unlike a commit, a
// comparison can reference paths found only on its historical left side, and
// it must include incoming sparse changes during conflict resolution.
func (w *Workspace) InspectDiff(paths []string) (objectstore.Snapshot, error) {
	if paths == nil {
		return w.InspectSnapshot()
	}
	head, err := w.Head()
	if err != nil {
		return nil, err
	}
	base, err := w.workingBase(head)
	if err != nil {
		return nil, err
	}
	snapshot, _, err := w.scanScope(base, paths, scopeOptions{})
	return snapshot, err
}

func (w *Workspace) scopedSnapshot(head string, paths []string, persist bool) (objectstore.Snapshot, []string, error) {
	base, err := w.baseSnapshot(head)
	if err != nil {
		return nil, nil, err
	}
	return w.scanScope(base, paths, scopeOptions{persist: persist, forCommit: true})
}

type scopeOptions struct {
	persist, forCommit bool
}

// Replace only selected visible entries. Do not consume monitor events here:
// other paths still need inspection on the next status.
func (w *Workspace) scanScope(base objectstore.Snapshot, paths []string, opts scopeOptions) (objectstore.Snapshot, []string, error) {
	if len(paths) == 0 {
		return nil, nil, errors.New("expected at least one path")
	}
	matched := make(map[string]bool, len(paths))
	for _, p := range paths {
		if p != "." && !model.ValidPath(p) {
			return nil, nil, fmt.Errorf("invalid workspace path %q", p)
		}
		matched[p] = false
	}
	sparse := w.Sparse()
	selected := func(p string) bool {
		if !Selected(p, sparse) {
			return false
		}
		found := false
		for ; ; p = path.Dir(p) {
			if _, ok := matched[p]; ok {
				matched[p] = true
				found = true
			}
			if p == "." {
				return found
			}
		}
	}

	tracked, err := w.Tracked()
	if err != nil {
		return nil, nil, err
	}
	out := maps.Clone(base)
	for p := range base {
		if selected(p) {
			delete(out, p) // untracking is a deletion even if the file remains
		}
	}
	var files, removed []string
	for _, p := range tracked {
		if selected(p) {
			files = append(files, p)
		}
	}
	for _, p := range paths {
		if opts.forCommit && !matched[p] {
			return nil, nil, fmt.Errorf("path %q did not match any tracked path in this checkout", p)
		}
	}

	scan, err := w.newScan()
	if err != nil {
		return nil, nil, err
	}
	defer scan.close()
	for _, p := range files {
		f, err := scan.read(p, opts.persist)
		if os.IsNotExist(err) {
			removed = append(removed, p)
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		out[p] = f
	}
	if err := scan.check(); err != nil {
		return nil, nil, err
	}
	if opts.forCommit {
		if err := checkSnapshotCollisions(out); err != nil {
			return nil, nil, err
		}
	}
	return out, removed, nil
}

// CommitGuard binds publication to the exact snapshot computed by the commit
// scan. A plan also binds the branch and ordered parents, including a merge's
// second parent. The author and message can be supplied after review.
type CommitGuard struct {
	Tree, Plan string
	Hunks      []string
}

func CommitPlanID(branch string, parents []string, tree string) string {
	// Branch names and object IDs cannot contain NUL.
	input := "crease commit plan v1\x00" + branch + "\x00" + tree + "\x00" + strings.Join(parents, "\x00")
	return fmt.Sprintf("%x", sha256.Sum256([]byte(input)))
}

func (g CommitGuard) Check(branch string, parents []string, tree string) error {
	if g.Tree != "" && tree != g.Tree {
		return fmt.Errorf("commit tree changed: expected %s, got %s", g.Tree, tree)
	}
	if g.Plan != "" && g.Plan != CommitPlanID(branch, parents, tree) {
		return errors.New("commit plan changed: review the branch, parents and tree with commit --dry-run")
	}
	return nil
}
