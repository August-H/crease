package cli

import (
	"errors"
	"fmt"

	"crease/internal/model"
	"crease/internal/workspace"
)

// Read only cached references, even when a branch's objects are deferred.
func (a *app) branchJSON(w *workspace.Workspace) error {
	type localRef struct {
		Name     string  `json:"name"`
		Head     string  `json:"head"`
		Upstream *string `json:"upstream"`
	}
	type remoteRef struct {
		Name string `json:"name"`
		Head string `json:"head"`
	}
	branches := []localRef{}
	remote := []remoteRef{}
	current := w.Branch()
	rows, err := w.DB.Query(`SELECT b.name,b.head,c.value FROM branches b
		LEFT JOIN config c ON c.key='upstream:' || b.name ORDER BY b.name`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var ref localRef
		if err := rows.Scan(&ref.Name, &ref.Head, &ref.Upstream); err != nil {
			rows.Close()
			return err
		}
		branches = append(branches, ref)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = w.DB.Query(`SELECT 'origin/' || name,head FROM remote_refs ORDER BY name`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var ref remoteRef
		if err := rows.Scan(&ref.Name, &ref.Head); err != nil {
			return err
		}
		remote = append(remote, ref)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return writeJSON(a.out, map[string]any{"current": current, "branches": branches, "remote": remote})
}

type movement struct {
	ID     int64  `json:"id"`
	Branch string `json:"branch"`
	Old    string `json:"old"`
	Head   string `json:"head"`
	Time   string `json:"time"`
}

func (a *app) reflog(w *workspace.Workspace, args []string) error {
	f := a.flags("reflog")
	asJSON := f.Bool("json", false, "show local reference movements as JSON")
	limit := f.Int("n", 20, "maximum entries")
	if err := parse(f, args); err != nil {
		return err
	}
	if *limit < 1 || *limit > 10000 || f.NArg() > 1 || (f.NArg() == 1 && !model.ValidRef(f.Arg(0))) {
		return errors.New("usage: crease reflog [--json] [-n COUNT] [BRANCH]")
	}
	// Query the recorded branch name directly. Deleted branches remain
	// recoverable by creating a new branch from one of their full IDs.
	query := `SELECT id,branch,COALESCE(old,''),COALESCE(head,''),time FROM movements`
	var params []any
	if f.NArg() == 1 {
		query += " WHERE branch=?"
		params = append(params, f.Arg(0))
	}
	rows, err := w.DB.Query(query+" ORDER BY id DESC LIMIT ?", append(params, *limit)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	entries := []movement{}
	for rows.Next() {
		var m movement
		if err := rows.Scan(&m.ID, &m.Branch, &m.Old, &m.Head, &m.Time); err != nil {
			return err
		}
		entries = append(entries, m)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(a.out, map[string]any{"entries": entries})
	}
	for _, m := range entries {
		if m.Old == "" {
			m.Old = "unborn"
		}
		if m.Head == "" {
			m.Head = "unborn"
		}
		fmt.Fprintf(a.out, "%d  %s  %s  %s -> %s\n", m.ID, m.Time, m.Branch, m.Old, m.Head)
	}
	return nil
}
