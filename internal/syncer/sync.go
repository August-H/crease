package syncer

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"

	"crease/internal/codec"
	"crease/internal/model"
	"crease/internal/objectstore"
	"crease/internal/protocol"
	"crease/internal/transport"
	"crease/internal/workspace"
)

func Download(c *transport.Client, store objectstore.Store, ids []string, hints ...map[string]string) error {
	var missing []string
	seen := map[string]bool{}
	for _, id := range ids {
		if !model.ValidID(id) {
			return errors.New("invalid object ID")
		}
		if !seen[id] && !store.Has(id) {
			missing = append(missing, id)
			seen[id] = true
		}
	}
	for len(missing) > 0 {
		n := min(protocol.MaxBatch, len(missing))
		batch := missing[:n]
		if c.Capabilities["binary-stream-v1"] {
			allowed := map[string]bool{}
			for _, id := range batch {
				allowed[id] = true
			}
			bases := map[string]string{}
			if len(hints) > 0 {
				for _, id := range batch {
					if base := hints[0][id]; base != "" && base != id && store.Exists(base) {
						bases[id] = base
					}
				}
			}
			_, e := c.Receive(protocol.Request{Op: "get_stream", IDs: batch, Bases: bases}, func(record []byte) error {
				id, _, _, e := codec.Inspect(record)
				if e != nil {
					return e
				}
				if !allowed[id] {
					return errors.New("server returned an unexpected object")
				}
				delete(allowed, id)
				_, e = store.Import(record)
				return e
			})
			if e != nil {
				return e
			}
			if len(allowed) != 0 {
				return errors.New("server omitted requested objects")
			}
			missing = missing[n:]
			continue
		}
		res, e := c.Call(protocol.Request{Op: "get", IDs: batch})
		if e != nil {
			return e
		}
		if len(res.Objects) == 0 {
			return errors.New("server made no transfer progress")
		}
		allowed := map[string]bool{}
		for _, id := range batch {
			allowed[id] = true
		}
		for id, o := range res.Objects {
			if !allowed[id] || id != o.ID() {
				return errors.New("server returned unexpected object")
			}
			if _, e = store.Put(o); e != nil {
				return e
			}
		}
		remaining := make([]string, 0, len(missing)-len(res.Objects))
		for _, id := range batch {
			if _, ok := res.Objects[id]; !ok {
				remaining = append(remaining, id)
			}
		}
		missing = append(remaining, missing[n:]...)
	}
	return store.Flush()
}

// InventoryRoot identifies a commit root for inventory traversal. Name is
// optional branch context included in error messages when present.
type InventoryRoot struct {
	Name string
	Head string
}

// InventoryEntry is a unique object discovered while traversing history.
type InventoryEntry struct {
	ID   string
	Kind string
	Root string
}

// Inventory traverses all history metadata from one or more heads without
// requiring historical blobs to be cached locally. Shared history is
// deduplicated across heads. This supports incremental pushes from partial
// clones as well as multi-root verification.
func Inventory(store objectstore.Store, heads ...string) ([]string, error) {
	roots := make([]InventoryRoot, len(heads))
	for i, head := range heads {
		roots[i] = InventoryRoot{Head: head}
	}
	entries, e := inventoryEntries(store, roots, nil, nil)
	if e != nil {
		return nil, e
	}
	return inventoryIDs(entries), nil
}

// InventoryRoots traverses the union of the given commit roots offline,
// deduplicating shared history and retaining each object's expected type and
// originating root name. Required metadata (commits and trees) is loaded and
// validated; blobs are listed without requiring local presence.
func InventoryRoots(store objectstore.Store, roots []InventoryRoot) ([]InventoryEntry, error) {
	return inventoryEntries(store, roots, nil, nil)
}

func inventorySince(store objectstore.Store, head string, stop, trees map[string]bool) ([]string, error) {
	entries, e := inventoryEntries(store, []InventoryRoot{{Head: head}}, stop, trees)
	if e != nil {
		return nil, e
	}
	return inventoryIDs(entries), nil
}

func inventoryIDs(entries []InventoryEntry) []string {
	out := make([]string, len(entries))
	for i, en := range entries {
		out[i] = en.ID
	}
	return out
}

func inventoryError(root, kind, id string, err error) error {
	if root != "" {
		return fmt.Errorf("branch %s: %s %s: %w", root, kind, id, err)
	}
	return fmt.Errorf("%s %s: %w", kind, id, err)
}

func inventoryEntries(store objectstore.Store, roots []InventoryRoot, stop, trees map[string]bool) ([]InventoryEntry, error) {
	type item struct {
		id, kind, root string
		depth          int
	}
	queue := make([]item, 0, len(roots))
	for i := len(roots) - 1; i >= 0; i-- {
		if roots[i].Head != "" {
			queue = append(queue, item{id: roots[i].Head, kind: "commit", root: roots[i].Name})
		}
	}
	seen := map[string]string{}
	var out []InventoryEntry
	for len(queue) > 0 {
		w := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if w.id == "" || (w.kind == "commit" && stop[w.id]) || (w.kind == "tree" && trees[w.id]) {
			continue
		}
		if w.depth > 100 {
			return nil, inventoryError(w.root, w.kind, w.id, errors.New("repository graph exceeds limits"))
		}
		if kind, ok := seen[w.id]; ok {
			if kind != w.kind {
				return nil, inventoryError(w.root, w.kind, w.id, errors.New("inconsistent object type"))
			}
			continue
		}
		if len(seen) > 2_000_000 {
			return nil, inventoryError(w.root, w.kind, w.id, errors.New("repository graph exceeds limits"))
		}
		seen[w.id] = w.kind
		out = append(out, InventoryEntry{ID: w.id, Kind: w.kind, Root: w.root})
		if w.kind == "blob" {
			continue
		}
		o, e := store.Get(w.id)
		if e != nil {
			return nil, inventoryError(w.root, w.kind, w.id, e)
		}
		if o.Type != w.kind {
			return nil, inventoryError(w.root, w.kind, w.id, errors.New("incorrect object type"))
		}
		switch o.Type {
		case "commit":
			cm, e := o.Commit()
			if e != nil {
				return nil, inventoryError(w.root, w.kind, w.id, e)
			}
			queue = append(queue, item{id: cm.Tree, kind: "tree", root: w.root})
			for _, p := range cm.Parents {
				queue = append(queue, item{id: p, kind: "commit", root: w.root})
			}
		case "tree":
			t, e := o.Tree()
			if e != nil {
				return nil, inventoryError(w.root, w.kind, w.id, e)
			}
			for _, en := range t.Entries {
				kind := "blob"
				depth := 0
				if en.Mode == "tree" {
					kind = "tree"
					depth = w.depth + 1
				}
				queue = append(queue, item{id: en.ID, kind: kind, root: w.root, depth: depth})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func Fetch(c *transport.Client, w *workspace.Workspace, branch string, full bool) (string, error) {
	res, e := c.Call(protocol.Request{Op: "refs"})
	if e != nil {
		return "", e
	}
	head, ok := res.Refs[branch]
	if !ok {
		return "", errors.New("remote branch not found")
	}
	if e = fetchHistory(c, w, head, full); e != nil {
		return "", e
	}

	tx, e := w.DB.Begin()
	if e != nil {
		return "", e
	}
	defer tx.Rollback()
	if _, e = tx.Exec(`DELETE FROM remote_refs`); e != nil {
		return "", e
	}
	for name, id := range res.Refs {
		if !model.ValidRef(name) || (id != "" && !model.ValidID(id)) {
			return "", errors.New("server returned invalid reference")
		}
		if _, e = tx.Exec(`INSERT INTO remote_refs VALUES (?,?)`, name, id); e != nil {
			return "", e
		}
	}
	return head, tx.Commit()
}
func EnsureSnapshot(c *transport.Client, store objectstore.Store, head string, paths []string, baseHeads ...string) error {
	snapshot, e := store.Snapshot(head)
	if e != nil {
		return e
	}
	var ids []string
	for p, f := range snapshot {
		if workspace.Selected(p, paths) {
			ids = append(ids, f.ID)
		}
	}
	hints := map[string]string{}
	if len(baseHeads) > 0 && baseHeads[0] != "" {
		if old, e := store.Snapshot(baseHeads[0]); e == nil {
			for p, f := range snapshot {
				if base, ok := old[p]; ok && base.ID != f.ID && store.Exists(base.ID) {
					hints[f.ID] = base.ID
				}
			}
		}
	}
	return Download(c, store, ids, hints)
}
func legacyPush(c *transport.Client, w *workspace.Workspace) error {
	if e := w.Ready(); e != nil {
		return e
	}
	head, e := w.Head()
	if e != nil {
		return e
	}
	if head == "" {
		return errors.New("nothing to push")
	}
	ids, e := Inventory(w.Store, head)
	if e != nil {
		return e
	}
	var missing []string
	for len(ids) > 0 {
		n := min(protocol.MaxBatch, len(ids))
		res, e := c.Call(protocol.Request{Op: "have", IDs: ids[:n]})
		if e != nil {
			return e
		}
		allowed := map[string]bool{}
		for _, id := range ids[:n] {
			allowed[id] = true
		}
		for _, id := range res.IDs {
			if !allowed[id] {
				return errors.New("server requested an unexpected object")
			}
			missing = append(missing, id)
		}
		ids = ids[n:]
	}
	var batch []model.Object
	size := 0
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		_, e := c.Call(protocol.Request{Op: "put", Objects: batch})
		batch = nil
		size = 0
		return e
	}
	for _, id := range missing {
		o, e := w.Store.Get(id)
		if e != nil {
			return fmt.Errorf("cannot publish missing local object %s: %w", id, e)
		}
		if len(batch) == protocol.MaxBatch || size+len(o.Data) > model.MaxObject {
			if e = flush(); e != nil {
				return e
			}
		}
		batch = append(batch, o)
		size += len(o.Data)
	}
	if e = flush(); e != nil {
		return e
	}
	var expected string
	e = w.DB.QueryRow(`SELECT head FROM remote_refs WHERE name=?`, w.Branch()).Scan(&expected)
	if e != nil && e != sql.ErrNoRows {
		return e
	}
	if _, e = c.Call(protocol.Request{Op: "push", Branch: w.Branch(), Head: head, Expected: expected}); e != nil {
		return e
	}
	_, e = w.DB.Exec(`INSERT INTO remote_refs VALUES (?,?) ON CONFLICT(name) DO UPDATE SET head=excluded.head`, w.Branch(), head)
	return e
}

func legacyFetchHistory(c *transport.Client, w *workspace.Workspace, head string, full bool) error {
	var e error
	queue := []string{}
	if head != "" {
		queue = append(queue, head)
	}
	seen := map[string]bool{}
	for len(queue) > 0 {
		var batch []string
		for len(queue) > 0 && len(batch) < protocol.MaxBatch {
			id := queue[0]
			queue = queue[1:]
			if seen[id] {
				continue
			}
			seen[id] = true
			batch = append(batch, id)
		}
		if len(seen) > 2_000_000 {
			return errors.New("history exceeds object limit")
		}
		if e = Download(c, w.Store, batch); e != nil {
			return e
		}
		for _, id := range batch {
			o, e := w.Store.Get(id)
			if e != nil {
				return e
			}
			switch o.Type {
			case "commit":
				cm, _ := o.Commit()
				queue = append(queue, cm.Tree)
				queue = append(queue, cm.Parents...)
			case "tree":
				t, _ := o.Tree()
				for _, en := range t.Entries {
					if en.Mode == "tree" || full {
						queue = append(queue, en.ID)
					}
				}
			}
		}
	}
	if e = EnsureSnapshot(c, w.Store, head, w.Sparse()); e != nil {
		return e
	}
	return nil
}

func FetchCommit(c *transport.Client, w *workspace.Workspace, head string, full bool) error {
	if !model.ValidID(head) {
		return errors.New("invalid commit ID")
	}
	if e := fetchHistory(c, w, head, full); e != nil {
		return e
	}
	_, e := w.Store.Commit(head)
	return e
}
