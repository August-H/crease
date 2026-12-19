package workspace

import (
	"crypto/sha256"
	"errors"
	"fmt"

	"crease/internal/diff"
	"crease/internal/model"
	"crease/internal/objectstore"
)

type Hunk struct {
	ID    string `json:"id"`
	Patch string `json:"patch"`
}

type HunkReview struct {
	Branch string           `json:"branch"`
	Head   string           `json:"head"`
	Path   string           `json:"path"`
	Before objectstore.File `json:"before"`
	After  objectstore.File `json:"after"`
	Hunks  []Hunk           `json:"hunks"`
}

// A hunk selection is ephemeral. Only the synthesized blob can enter the
// object store. In particular, the scan never stores unselected working bytes.
func (w *Workspace) InspectHunks(paths, ids []string) (HunkReview, objectstore.Snapshot, []byte, error) {
	head, err := w.Head()
	if err != nil {
		return HunkReview{}, nil, nil, err
	}
	return w.hunkSnapshot(head, paths, ids, false)
}

func (w *Workspace) hunkSnapshot(head string, paths, ids []string, persist bool) (HunkReview, objectstore.Snapshot, []byte, error) {
	var review HunkReview
	if len(paths) != 1 || (persist && len(ids) == 0) {
		return review, nil, nil, errors.New("select hunks from exactly one file")
	}
	p := paths[0]
	base, err := w.baseSnapshot(head)
	if err != nil {
		return review, nil, nil, err
	}
	before, ok := base[p]
	if !ok {
		return review, nil, nil, errors.New("hunks require a file present in HEAD")
	}
	current, err := w.InspectPaths(paths)
	if err != nil {
		return review, nil, nil, err
	}
	after, ok := current[p]
	if !ok {
		return review, nil, nil, errors.New("hunks require a tracked file present in the checkout")
	}
	old, err := w.Store.Get(before.ID)
	if err != nil {
		return review, nil, nil, err
	}
	data, err := w.WorkingBytes(p, after)
	if err != nil {
		return review, nil, nil, err
	}
	edits, err := diff.SplitHunks(old.Data, data)
	if err != nil {
		return review, nil, nil, err
	}
	patches, err := edits.Patches()
	if err != nil {
		return review, nil, nil, err
	}
	review = HunkReview{w.Branch(), head, p, before, after, make([]Hunk, len(patches))}
	// Include the entire working file and the actual edit, so even a
	// different diff algorithm cannot reinterpret a previously reviewed ID.
	prefix := fmt.Sprintf("crease hunk v1\x00%s\x00%s\x00%s\x00%s\x00%s\x00", review.Branch, head, p, after.ID, after.Mode)
	index := make(map[string]int, len(patches))
	for i, patch := range patches {
		id := fmt.Sprintf("%x", sha256.Sum256([]byte(prefix+patch)))
		review.Hunks[i] = Hunk{id, patch}
		index[id] = i
	}
	if len(ids) == 0 {
		return review, nil, nil, nil
	}
	selected := make(map[int]bool, len(ids))
	for _, id := range ids {
		i, ok := index[id]
		if !ok {
			return review, nil, nil, errors.New("unknown or stale hunk ID; review again with crease hunks")
		}
		if selected[i] {
			return review, nil, nil, errors.New("duplicate hunk ID")
		}
		selected[i] = true
	}
	blob := model.Object{Type: "blob", Data: edits.Select(selected)}
	if err := blob.Validate(); err != nil {
		return review, nil, nil, err
	}
	if persist {
		if _, err := w.Store.Put(blob); err != nil {
			return review, nil, nil, err
		}
	}
	// Preserve the committed mode even if the user also ran chmod.
	current[p] = objectstore.File{ID: blob.ID(), Mode: before.Mode}
	return review, current, blob.Data, nil
}
