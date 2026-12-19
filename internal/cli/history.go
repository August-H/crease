package cli

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"crease/internal/model"
	"crease/internal/syncer"
	"crease/internal/workspace"
)

type historyEntry struct {
	ID string `json:"id"`
	model.Commit
}

// A merged page cannot resume from its next commit alone: other parents
// may still be pending. Pin the original tip and replay to the same offset.
type historyWalk struct {
	head   string
	full   bool
	root   string
	offset int
	order  []string
}

func startHistory(w *workspace.Workspace, ref string, full bool) (*historyWalk, error) {
	if tip, raw, found := strings.Cut(ref, "+"); full && found {
		n, err := strconv.Atoi(raw)
		if !model.ValidID(tip) || err != nil || n <= 0 || n > 1_000_000 || strconv.Itoa(n) != raw {
			return nil, errors.New("invalid full-history cursor")
		}
		ids, err := historyOrder(w, tip)
		if err != nil {
			return nil, err
		}
		if n >= len(ids) {
			return nil, errors.New("invalid full-history offset")
		}
		return &historyWalk{head: ids[n], full: true, root: tip, offset: n, order: ids}, nil
	}
	head, err := resolve(w, ref)
	if err != nil {
		return nil, err
	}
	return &historyWalk{head: head, full: full}, nil
}

// Reverse postorder places children before parents, even with skewed clocks.
// Visit first parents first so merged work appears just after its merge.
// Retain IDs only, never whole messages, trees, or file contents.
func historyOrder(w *workspace.Workspace, tip string) ([]string, error) {
	type frame struct {
		id   string
		exit bool
	}
	stack := []frame{{id: tip}}
	seen := make(map[string]bool)
	var order []string
	for len(stack) > 0 {
		item := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if item.exit {
			order = append(order, item.id)
			continue
		}
		if seen[item.id] {
			continue
		}
		if len(seen) >= 1_000_000 {
			return nil, errors.New("history exceeds limit")
		}
		seen[item.id] = true
		c, err := w.Store.Commit(item.id)
		if err != nil {
			return nil, err
		}
		stack = append(stack, frame{id: item.id, exit: true})
		for i := len(c.Parents) - 1; i >= 0; i-- {
			stack = append(stack, frame{id: c.Parents[i]})
		}
	}
	slices.Reverse(order)
	return order, nil
}

func (h *historyWalk) next(w *workspace.Workspace) (historyEntry, error) {
	c, err := w.Store.Commit(h.head)
	if err != nil {
		return historyEntry{}, err
	}
	entry := historyEntry{ID: h.head, Commit: c}
	// Linear prefixes and ordinary first-parent pages need no graph scan.
	if h.full && h.order == nil && len(c.Parents) > 1 {
		h.root = h.head
		h.order, err = historyOrder(w, h.head)
		if err != nil {
			return historyEntry{}, err
		}
	}
	h.head = ""
	if h.order != nil {
		h.offset++
		if h.offset < len(h.order) {
			h.head = h.order[h.offset]
		}
	} else if len(c.Parents) > 0 {
		h.head = c.Parents[0]
	}
	return entry, nil
}

func (a *app) logJSON(w *workspace.Workspace, walk *historyWalk, limit int) error {
	entries := []historyEntry{}
	// Bound the buffered response even for histories with large messages.
	remaining := model.MaxObject
	for walk.head != "" && len(entries) < limit && remaining > 0 {
		entry, err := walk.next(w)
		if err != nil {
			return err
		}
		entries = append(entries, entry)
		remaining -= len(entry.Author) + len(entry.Time) + len(entry.Message)
	}
	var next *string
	if walk.head != "" {
		cursor := walk.head
		if walk.order != nil {
			cursor = walk.root + "+" + strconv.Itoa(walk.offset)
		}
		next = &cursor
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
