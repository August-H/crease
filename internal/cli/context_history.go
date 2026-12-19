package cli

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"crease/internal/model"
	"crease/internal/workspace"
)

const contextScanLimit = 100

type contextHistory struct {
	Since   string          `json:"since"`
	Reached bool            `json:"reached"`
	Scanned int             `json:"scanned"`
	Commits []contextCommit `json:"commits"`
}

type contextCommit struct {
	ID      string `json:"id"`
	Subject string `json:"subject"`
}

// resolve normally searches all reachable metadata for abbreviated IDs.
// Avoid that fallback and bound explicit ancestry walks as well.
func contextBoundary(w *workspace.Workspace, ref string) (string, error) {
	base, n, ancestry := strings.Cut(ref, "~")
	if ancestry {
		hops, err := strconv.Atoi(n)
		if err != nil || hops < 0 || hops > contextScanLimit {
			return "", fmt.Errorf("use REF~N with N between 0 and %d", contextScanLimit)
		}
	}
	if strings.Contains(ref, "^") {
		return "", errors.New("use REF~N for first-parent history")
	}
	if len(base) >= 4 && len(base) < 64 && strings.Trim(base, "0123456789abcdef") == "" {
		var exists bool
		if err := w.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM branches WHERE name=?)", base).Scan(&exists); err != nil {
			return "", err
		}
		if !exists {
			return "", errors.New("--since needs a named revision or full commit ID")
		}
	}
	id, err := resolve(w, ref)
	if err == nil && id == "" {
		return "", fmt.Errorf("%q has no commit", ref)
	}
	return id, err
}

func (r *contextReport) history(w *workspace.Workspace, since string, limit int) error {
	h := &r.History
	h.Commits = []contextCommit{}
	if since != "" {
		id, err := contextBoundary(w, since)
		if err != nil {
			return err
		}
		h.Since = id
	}
	id := r.Head
	if id == h.Since {
		h.Reached = true
		return nil
	}
	if id == "" {
		return errors.New("HEAD has no commits yet")
	}
	c, err := w.Store.Commit(id)
	if err != nil {
		return err
	}
	current, err := contextEntries(w, c.Tree, r.Scope)
	if err != nil {
		return err
	}
	for id != "" && id != h.Since {
		if h.Scanned == contextScanLimit || len(h.Commits) == limit {
			r.Truncated = append(r.Truncated, "history")
			return nil
		}
		var parent model.Commit
		var parentID string
		if len(c.Parents) > 0 {
			parentID = c.Parents[0]
			parent, err = w.Store.Commit(parentID)
			if err != nil {
				return err
			}
		}
		before, err := contextEntries(w, parent.Tree, r.Scope)
		if err != nil {
			return err
		}
		if !slices.Equal(current, before) {
			h.Commits = append(h.Commits, contextCommit{id, contextSubject(c.Message)})
		}
		h.Scanned++
		id, c, current = parentID, parent, before
	}
	h.Reached = id == h.Since
	if !h.Reached {
		return errors.New("--since revision is outside HEAD's first-parent history")
	}
	return nil
}

// A directory's ID covers all descendants. Compare mode as well as ID to
// catch executable-bit edits, and use zero entries for absent paths.
func contextEntries(w *workspace.Workspace, tree string, scope []string) ([]model.Entry, error) {
	out := make([]model.Entry, len(scope))
	if tree == "" {
		return out, nil
	}
	if scope[0] == "." {
		out[0].ID = tree
		return out, nil
	}
	root, err := w.Store.Tree(tree)
	if err != nil {
		return nil, err
	}
	for i, p := range scope {
		dir := root
		for {
			part, rest, more := strings.Cut(p, "/")
			at, ok := slices.BinarySearchFunc(dir.Entries, part, func(e model.Entry, s string) int { return strings.Compare(e.Name, s) })
			if !ok {
				break
			}
			e := dir.Entries[at]
			if !more {
				out[i] = e
				break
			}
			if e.Mode != "tree" {
				break
			}
			dir, err = w.Store.Tree(e.ID)
			if err != nil {
				return nil, err
			}
			p = rest
		}
	}
	return out, nil
}
