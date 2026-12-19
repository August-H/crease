package diff

import (
	"crease/internal/model"
	"crease/internal/objectstore"
)

// PreviewWithBlobs keeps synthesized content available for patch rendering
// without publishing new objects. Existing blobs still come from the store.
func PreviewWithBlobs(store objectstore.Store, base, left, right objectstore.Snapshot) (objectstore.Snapshot, map[string][]byte, error) {
	blobs := make(map[string][]byte)
	merged, err := mergeSnapshots(store, base, left, right, func(o model.Object) (string, error) {
		if err := o.Validate(); err != nil {
			return "", err
		}
		id := o.ID()
		blobs[id] = o.Data
		return id, nil
	})
	return merged, blobs, err
}
