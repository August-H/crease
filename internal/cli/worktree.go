package cli

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"crease/internal/model"
	"crease/internal/syncer"
	"crease/internal/workspace"
)

type worktreeResult struct {
	Path   string `json:"path"`
	Branch string `json:"branch"`
	Base   string `json:"base"`
	Head   string `json:"head"`
}

func validWorktreeBranch(name string) bool {
	return model.ValidRef(name) && name != "HEAD" && name != "FETCH_HEAD" && !model.ValidID(name) &&
		!strings.HasPrefix(name, "origin/") && !strings.HasPrefix(name, "remote/")
}

// Collect a pinned tip into a separate review branch. A second collection can
// only fast-forward that branch, and requires its previous ID as a lease.
func (a *app) worktreeCollect(w *workspace.Workspace, args []string) error {
	f := a.flags("worktree collect")
	asJSON := f.Bool("json", false, "print the imported branch and commit IDs")
	var head, previous string
	expectID(f, "expect-head", &head)
	expectID(f, "expect-previous", &previous)
	if err := parse(f, args); err != nil {
		return err
	}
	if f.NArg() != 1 || f.Arg(0) == "" {
		return errors.New("usage: crease " + usages["worktree"])
	}
	dir, err := filepath.Abs(f.Arg(0))
	if err != nil {
		return err
	}
	// Find normally walks up to an enclosing repository. Require this exact
	// root so an agent's typo cannot accidentally collect a parent workspace.
	if st, err := os.Lstat(filepath.Join(dir, ".crease", "state.db")); err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("not a worktree root: %q", dir)
	}
	src, err := workspace.Find(dir)
	if err != nil {
		return err
	}
	defer src.Close()
	if err := src.Ready(); err != nil {
		return err
	}
	if pending, err := src.MergeState(); err != nil {
		return err
	} else if pending != nil {
		return errors.New("finish the worktree merge before collecting")
	}
	result := worktreeResult{Path: dir, Branch: src.Config("worktree.branch"), Base: src.Config("worktree.base")}
	if !validWorktreeBranch(result.Branch) || !model.ValidID(result.Base) || result.Branch != src.Branch() {
		return errors.New("collect requires the original branch of a Crease worktree")
	}
	if result.Branch == w.Branch() {
		return errors.New("cannot collect into the checked-out branch")
	}
	if err := checkExpectedHead(src, head); err != nil {
		return err
	}
	result.Head, err = src.Head()
	if err != nil {
		return err
	}
	if result.Head == result.Base || result.Head == "" {
		return errors.New("no new commits to collect")
	}
	if _, err := w.Store.Commit(result.Base); err != nil {
		return fmt.Errorf("worktree base is not available in this repository: %w", err)
	}
	var old string
	err = w.DB.QueryRow("SELECT head FROM branches WHERE name=?", result.Branch).Scan(&old)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if previous != "" {
			return errors.New("expected an existing review branch")
		}
	case err != nil:
		return err
	case old == result.Head && previous == "":
		// Retrying after a lost success response is harmless.
		return a.collected(result, *asJSON)
	case previous == "" || old != previous:
		return fmt.Errorf("branch %q already exists at %s; use --expect-previous with its current full ID to fast-forward", result.Branch, old)
	}
	for _, ancestor := range []string{result.Base, previous} {
		if ancestor == "" {
			continue
		}
		if ok, err := src.Store.IsAncestor(ancestor, result.Head); err != nil {
			return err
		} else if !ok {
			return errors.New("worktree history does not fast-forward from the required commit")
		}
	}
	if err := syncer.CollectWorktree(w.Store, src.Store, result.Head, result.Base); err != nil {
		return err
	}
	tx, err := w.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if previous == "" {
		_, err = tx.Exec("INSERT INTO branches(name,head) VALUES (?,?)", result.Branch, result.Head)
	} else {
		var res sql.Result
		res, err = tx.Exec("UPDATE branches SET head=? WHERE name=? AND head=?", result.Head, result.Branch, previous)
		if err == nil {
			n, e := res.RowsAffected()
			if e != nil {
				return e
			}
			if n != 1 {
				return errors.New("review branch changed during collection")
			}
		}
	}
	if err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT INTO movements(branch,old,head,time) VALUES (?,?,?,?)", result.Branch, old, result.Head, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return a.collected(result, *asJSON)
}

func (a *app) collected(result worktreeResult, asJSON bool) error {
	if asJSON {
		return writeJSON(a.out, result)
	}
	fmt.Fprintf(a.out, "Collected %s at %s. Review with crease diff %s %s\n", result.Branch, short(result.Head), result.Base, result.Head)
	return nil
}
