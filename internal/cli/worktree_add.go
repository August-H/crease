package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"crease/internal/syncer"
	"crease/internal/workspace"
)

func (a *app) worktreeAdd(w *workspace.Workspace, args []string) error {
	f := a.flags("worktree add")
	branch := f.String("b", "", "new branch for the isolated checkout")
	asJSON := f.Bool("json", false, "print checkout details as JSON")
	if err := parse(f, args); err != nil {
		return err
	}
	if f.NArg() < 1 || f.NArg() > 2 || *branch == "" || f.Arg(0) == "" {
		return errors.New("usage: crease worktree add -b NAME DIRECTORY [REF] [--json]")
	}
	if !validWorktreeBranch(*branch) {
		return errors.New("invalid or reserved worktree branch name")
	}
	var exists bool
	if err := w.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM branches WHERE name=?)", *branch).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("branch %q already exists in this workspace", *branch)
	}
	ref := "HEAD"
	if f.NArg() == 2 {
		ref = f.Arg(1)
	}
	head, err := resolve(w, ref)
	if err != nil {
		return err
	}
	if head == "" {
		return errors.New("worktree add requires a committed start point")
	}
	// Lazy clones can have the commit and tree without the historical
	// contents. Fetch the selection before reserving the destination.
	if err := a.ensure(w, head, w.Sparse()); err != nil {
		return fmt.Errorf("prepare worktree contents: %w", err)
	}
	dir, err := newWorktreeDir(w.Root, f.Arg(0))
	if err != nil {
		return err
	}
	if err := seedWorktree(w, dir, *branch, head); err != nil {
		// Do not recursively remove the destination. Another process may have
		// added files, or the checkout may already have a recoverable journal.
		return fmt.Errorf("incomplete worktree at %q: %w", dir, err)
	}
	if *asJSON {
		return writeJSON(a.out, worktreeResult{Path: dir, Branch: *branch, Base: head, Head: head})
	}
	fmt.Fprintf(a.out, "Created worktree %s on %s at %s.\n", quotePath(dir), *branch, short(head))
	return nil
}

// Resolve the existing parent first. A symlink or a case-folded spelling
// must not allow a second checkout inside the source's tracked files.
func newWorktreeDir(source, dst string) (string, error) {
	dir, err := filepath.Abs(dst)
	if err != nil {
		return "", err
	}
	root, err := os.Stat(source)
	if err != nil {
		return "", err
	}
	parent := filepath.Dir(dir)
	for {
		if _, err := os.Lstat(parent); err == nil {
			break
		} else if !os.IsNotExist(err) || filepath.Dir(parent) == parent {
			return "", err
		}
		parent = filepath.Dir(parent)
	}
	real, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return "", err
	}
	for p := real; ; p = filepath.Dir(p) {
		info, err := os.Stat(p)
		if err != nil {
			return "", err
		}
		if os.SameFile(root, info) {
			return "", errors.New("worktree directory must be outside the source workspace")
		}
		if filepath.Dir(p) == p {
			break
		}
	}
	rel, err := filepath.Rel(parent, dir)
	if err != nil {
		return "", err
	}
	dir = filepath.Join(real, rel)
	if err := os.MkdirAll(filepath.Dir(dir), 0755); err != nil {
		return "", err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return "", err
	}
	return dir, nil
}

func seedWorktree(src *workspace.Workspace, dir, branch, head string) error {
	dst, err := workspace.Init(dir)
	if err != nil {
		return err
	}
	defer dst.Close()
	sparse := src.Sparse()
	if err := syncer.SeedWorktree(dst.Store, src.Store, head, sparse); err != nil {
		return err
	}

	// Rename the default unborn branch so it cannot survive as a second ref.
	// The checkout journal will advance this branch after files are durable.
	tx, err := dst.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("UPDATE branches SET name=? WHERE name='main'", branch); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE config SET value=? WHERE key='branch'", branch); err != nil {
		return err
	}
	settings := map[string]string{"worktree.branch": branch, "worktree.base": head}
	for _, key := range []string{"user.name", "user.email", "author"} {
		if value := src.Config(key); value != "" {
			settings[key] = value
		}
	}
	for key, value := range settings {
		if _, err := tx.Exec("INSERT INTO config(key,value) VALUES(?,?)", key, value); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	stage, err := dst.PrepareClone(branch, head, sparse)
	if err != nil {
		return err
	}
	defer stage.Close()
	for _, id := range stage.WantedIDs() {
		obj, err := dst.Store.Get(id)
		if err != nil {
			return err
		}
		if obj.Type != "blob" {
			return errors.New("expected worktree blob")
		}
		if err := stage.AddVerified(id, obj.Data); err != nil {
			return err
		}
	}
	return stage.Publish()
}
