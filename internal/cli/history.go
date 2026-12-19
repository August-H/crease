package cli

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"crease/internal/model"
	"crease/internal/syncer"
	"crease/internal/workspace"
)

type historyEntry struct {
	ID string `json:"id"`
	model.Commit
}

func (a *app) logJSON(w *workspace.Workspace, head string, limit int) error {
	entries := []historyEntry{}
	// Bound the buffered response even for histories full of unusually large
	// messages. The cursor always points at the first omitted commit.
	remaining := model.MaxObject
	for head != "" && len(entries) < limit && remaining > 0 {
		c, err := w.Store.Commit(head)
		if err != nil {
			return err
		}
		entries = append(entries, historyEntry{ID: head, Commit: c})
		remaining -= len(c.Author) + len(c.Time) + len(c.Message)
		head = ""
		if len(c.Parents) > 0 {
			head = c.Parents[0]
		}
	}
	var next *string
	if head != "" {
		next = &head
	}
	return writeJSON(a.out, map[string]any{"commits": entries, "next": next})
}

// Read only the directory chain leading to the requested file. Raw bytes
// never pass through the working tree or the patch renderer.
func (a *app) showFile(w *workspace.Workspace, id, path string) error {
	parts := strings.Split(path, "/")
	if len(parts) > 101 {
		return errors.New("tree nesting exceeds limit")
	}
	for i, part := range parts {
		t, err := w.Store.Tree(id)
		if err != nil {
			return err
		}
		at, ok := slices.BinarySearchFunc(t.Entries, part, func(e model.Entry, name string) int {
			return strings.Compare(e.Name, name)
		})
		if !ok || (t.Entries[at].Mode == "tree") != (i < len(parts)-1) {
			return fmt.Errorf("no file %q in this revision", path)
		}
		id = t.Entries[at].ID
	}
	blob, err := w.Store.Get(id)
	if errors.Is(err, os.ErrNotExist) && !w.Store.Exists(id) {
		c, connectErr := a.connect(w)
		if connectErr != nil {
			return connectErr
		}
		defer c.Close()
		if err := syncer.Download(c, w.Store, []string{id}); err != nil {
			return err
		}
		blob, err = w.Store.Get(id)
	}
	if err != nil {
		return err
	}
	if blob.Type != "blob" {
		return errors.New("expected file contents")
	}
	_, err = a.out.Write(blob.Data)
	return err
}
