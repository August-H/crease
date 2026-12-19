package syncer

import (
	"errors"
	"fmt"
	"os"

	"crease/internal/objectstore"
	"crease/internal/workspace"
)

// SeedWorktree copies reachable objects only. In particular, a local workspace's
// uncommitted blobs, private checkpoints, refs, and configuration never travel
// just because they share a pack or database with the requested revision.
func SeedWorktree(dst, src objectstore.Store, head string, sparse []string) error {
	files, err := src.Snapshot(head)
	if err != nil {
		return err
	}
	required := make(map[string]bool)
	for p, f := range files {
		if workspace.Selected(p, sparse) {
			required[f.ID] = true
		}
	}
	return copyHistory(dst, src, head, "", func(id string) bool { return !required[id] })
}

// CollectWorktree only imports objects past the shared base. A missing blob is
// acceptable if it was already deferred at the base (e.g. a sparse checkout).
// New content must be present even if later commits deleted it.
func CollectWorktree(dst, src objectstore.Store, head, base string) error {
	files, err := dst.Snapshot(base)
	if err != nil {
		return err
	}
	inherited := make(map[string]bool)
	for _, f := range files {
		inherited[f.ID] = true
	}
	return copyHistory(dst, src, head, base, func(id string) bool { return inherited[id] })
}

func copyHistory(dst, src objectstore.Store, head, base string, deferred func(string) bool) error {
	entries, err := inventoryEntries(src, []InventoryRoot{{Head: head}}, map[string]bool{base: true}, nil)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		kind, err := dst.Kind(entry.ID)
		if err == nil {
			if kind != entry.Kind {
				return fmt.Errorf("incorrect destination object type for %s", entry.ID)
			}
			continue
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		obj, err := src.Get(entry.ID)
		if err != nil {
			if entry.Kind == "blob" && deferred(entry.ID) && errors.Is(err, os.ErrNotExist) && !src.Exists(entry.ID) {
				continue
			}
			return fmt.Errorf("cannot copy %s %s: %w", entry.Kind, entry.ID, err)
		}
		if obj.Type != entry.Kind {
			return fmt.Errorf("incorrect source object type for %s", entry.ID)
		}
		if _, err := dst.Put(obj); err != nil {
			return err
		}
	}
	return dst.Flush()
}
