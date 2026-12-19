package workspace

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"time"

	"crease/internal/model"
	"crease/internal/objectstore"
)

// Checkpoint is local to a workspace. Its snapshot is an ordinary object-store
// commit with no branch pointing to it, so saving never moves or publishes HEAD.
type Checkpoint struct {
	ID      int64    `json:"id"`
	Branch  string   `json:"branch"`
	Head    string   `json:"head"`
	Sparse  []string `json:"sparse"`
	Time    string   `json:"time"`
	Message string   `json:"message"`
}

// Most tracked paths are exactly the paths in the saved tree. Only store
// exceptions: missing tracked files and explicitly untracked sparse paths.
type checkpointTracking struct {
	Missing  []string
	Excluded []string
}

func (w *Workspace) checkpointHead() (string, error) {
	if m, err := w.MergeState(); err != nil {
		return "", err
	} else if m != nil {
		return "", errors.New("cannot save or restore a checkpoint during a pending merge")
	}
	return w.Head()
}

func (w *Workspace) SaveCheckpoint(message string) (Checkpoint, error) {
	var cp Checkpoint
	if err := w.Ready(); err != nil {
		return cp, err
	}
	head, err := w.checkpointHead()
	if err != nil {
		return cp, err
	}
	cp = Checkpoint{
		Branch: w.Branch(), Head: head, Sparse: append([]string{}, w.Sparse()...),
		Time: time.Now().UTC().Format(time.RFC3339Nano), Message: message,
	}
	files, err := w.Snapshot()
	if err != nil {
		return cp, err
	}
	tracked, err := w.Tracked()
	if err != nil {
		return cp, err
	}
	var delta checkpointTracking
	for _, p := range tracked {
		if _, ok := files[p]; !ok {
			delta.Missing = append(delta.Missing, p)
		}
	}
	for p, f := range files {
		if Selected(p, cp.Sparse) {
			if !w.Store.Exists(f.ID) {
				return cp, fmt.Errorf("missing checkpoint content for %q", p)
			}
		} else if _, ok := slices.BinarySearch(tracked, p); !ok {
			delta.Excluded = append(delta.Excluded, p)
		}
	}
	base, err := w.baseSnapshot(head)
	if err != nil {
		return cp, err
	}
	parents := []string{}
	root := ""
	if head != "" {
		parent, err := w.Store.Commit(head)
		if err != nil {
			return cp, err
		}
		parents, root = []string{head}, parent.Tree
	}
	tree, err := w.Store.UpdateTree(root, objectstore.FileChanges(base, files))
	if err != nil {
		return cp, err
	}
	snapshot, err := w.Store.PutJSON("commit", model.Commit{Tree: tree, Parents: parents, Time: cp.Time, Author: "Crease", Message: "Local checkpoint"})
	if err != nil {
		return cp, err
	}
	// Publish the row only after all objects it references are durable.
	if err := w.Store.Flush(); err != nil {
		return cp, err
	}
	info, err := json.Marshal(cp)
	if err != nil {
		return cp, err
	}
	tracking, err := json.Marshal(delta)
	if err != nil {
		return cp, err
	}
	res, err := w.DB.Exec("INSERT INTO checkpoints(info,snapshot,tracking) VALUES (?,?,?)", info, snapshot, tracking)
	if err != nil {
		return cp, err
	}
	cp.ID, err = res.LastInsertId()
	return cp, err
}

func (w *Workspace) Checkpoints() ([]Checkpoint, error) {
	rows, err := w.DB.Query("SELECT id,info FROM checkpoints ORDER BY id DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Checkpoint{}
	for rows.Next() {
		var id int64
		var info []byte
		if err := rows.Scan(&id, &info); err != nil {
			return nil, err
		}
		var cp Checkpoint
		if err := json.Unmarshal(info, &cp); err != nil {
			return nil, err
		}
		cp.ID = id
		out = append(out, cp)
	}
	return out, rows.Err()
}

func (w *Workspace) checkpoint(id int64) (Checkpoint, string, checkpointTracking, error) {
	var cp Checkpoint
	var snapshot string
	var delta checkpointTracking
	var info, tracking []byte
	err := w.DB.QueryRow("SELECT info,snapshot,tracking FROM checkpoints WHERE id=?", id).Scan(&info, &snapshot, &tracking)
	if errors.Is(err, sql.ErrNoRows) {
		err = fmt.Errorf("unknown checkpoint %d", id)
	}
	if err == nil {
		err = json.Unmarshal(info, &cp)
	}
	if err == nil {
		err = json.Unmarshal(tracking, &delta)
	}
	if err != nil {
		return cp, "", delta, err
	}
	cp.ID = id
	head, err := w.checkpointHead()
	if err != nil {
		return cp, "", delta, err
	}
	if cp.Branch != w.Branch() || cp.Head != head {
		return cp, "", delta, errors.New("checkpoint requires its original branch and HEAD")
	}
	if !slices.Equal(w.Sparse(), cp.Sparse) {
		return cp, "", delta, errors.New("checkpoint requires its original sparse selection")
	}
	if !model.ValidID(snapshot) {
		return cp, "", delta, errors.New("invalid checkpoint snapshot")
	}
	return cp, snapshot, delta, nil
}

func (w *Workspace) RestoreCheckpoint(id int64, force bool) (Checkpoint, error) {
	cp, snapshot, _, err := w.checkpoint(id)
	if err != nil {
		return cp, err
	}
	return cp, w.checkout(cp.Branch, snapshot, false, force, cp.Sparse, checkoutOptions{checkpoint: id})
}

// Validate before publishing a journal and again on replay. A file removed
// from disk is still tracked, unlike an explicit "rm --cached".
func (w *Workspace) checkpointPaths(j Journal) (objectstore.Snapshot, error) {
	cp, snapshot, delta, err := w.checkpoint(j.Checkpoint)
	if err != nil {
		return nil, err
	}
	if j.Move || j.Merge != nil || j.Head != snapshot || j.Branch != cp.Branch || !slices.Equal(j.Sparse, cp.Sparse) {
		return nil, errors.New("invalid checkpoint journal")
	}
	if len(delta.Missing) == 0 && len(delta.Excluded) == 0 {
		return j.Full, nil
	}
	tracked := maps.Clone(j.Full)
	for _, p := range delta.Missing {
		if !model.ValidPath(p) || tracked[p].ID != "" {
			return nil, errors.New("invalid checkpoint tracking")
		}
		if _, ok := j.From[p]; !ok && Selected(p, cp.Sparse) {
			if _, _, err := w.inspectPath(p); err == nil {
				return nil, fmt.Errorf("untracked path would become tracked: %s", p)
			} else if !os.IsNotExist(err) {
				return nil, err
			}
		}
		tracked[p] = objectstore.File{}
	}
	for _, p := range delta.Excluded {
		if Selected(p, cp.Sparse) || tracked[p].ID == "" {
			return nil, errors.New("invalid checkpoint sparse tracking")
		}
		delete(tracked, p)
	}
	return tracked, nil
}
