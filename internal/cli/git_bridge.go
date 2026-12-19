package cli

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"crease/internal/gitbridge"
	"crease/internal/model"
	"crease/internal/workspace"
)

func init() {
	registerLocal("git", "git import PATH [--ref REF] [-b NAME] [--expect-previous ID] [--json]\n       crease git export PATH [--ref REF] [-b NAME] [--expect-previous ID] [--json]\n\nImport defaults to git/import and export to crease/export. Both read HEAD and leave checked-out branches alone. Supply the full previous destination ID for a fast-forward.", "Transfer committed history to or from local Git", (*app).gitBridge)
}

func (a *app) gitBridge(w *workspace.Workspace, args []string) error {
	usage := errors.New("usage: crease " + usages["git"])
	if len(args) == 0 || (args[0] != "import" && args[0] != "export") {
		return usage
	}
	f := a.flags("git " + args[0])
	branchName := "git/import"
	if args[0] == "export" {
		branchName = "crease/export"
	}
	branch := f.String("b", branchName, "new destination branch")
	ref := f.String("ref", "HEAD", "source revision")
	asJSON := f.Bool("json", false, "print object IDs and transfer counts")
	var previous string
	f.Func("expect-previous", "require this destination tip and a fast-forward", func(s string) error {
		if s == "" {
			return errors.New("expected a full destination ID")
		}
		previous = s
		return nil
	})
	if err := parse(f, args[1:]); err != nil {
		return err
	}
	if f.NArg() != 1 || f.Arg(0) == "" || *ref == "" || strings.HasPrefix(*ref, "-") {
		return usage
	}
	var result gitbridge.Result
	var err error
	if args[0] == "import" {
		result, err = importGit(w, f.Arg(0), *ref, *branch, previous)
	} else {
		head, e := resolve(w, *ref)
		if e != nil {
			return e
		}
		if head == "" {
			return errors.New("export requires a committed revision")
		}
		opts := gitbridge.ExportOptions{Branch: *branch, Previous: previous}
		if previous != "" {
			opts.SourceBase = w.Config("git.commit:" + previous)
		} else {
			opts.Imported, err = importedGitTips(w)
			if err != nil {
				return err
			}
		}
		result, err = gitbridge.Export(w.Store, head, f.Arg(0), opts)
		if err == nil {
			// Export committed in an independent repository. Cache writes
			// here are optional and must not disguise successful publication.
			_ = w.SetConfig("git.commit:"+result.Git, result.Crease)
		}
	}
	if err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(a.out, result)
	}
	fmt.Fprintf(a.out, "Git %s to %s: %d commits, %d trees, %d blobs\nGit:    %s\nCrease: %s\n", args[0], result.Branch, result.Commits, result.Trees, result.Blobs, result.Git, result.Crease)
	return nil
}

func importGit(w *workspace.Workspace, path, ref, branch, previous string) (gitbridge.Result, error) {
	var empty gitbridge.Result
	if !validWorktreeBranch(branch) || branch == w.Branch() {
		return empty, errors.New("choose a valid non-current Crease branch for import")
	}
	if previous != "" && !model.ValidID(previous) {
		return empty, errors.New("--expect-previous requires a full Crease commit ID")
	}
	var old string
	err := w.DB.QueryRow("SELECT head FROM branches WHERE name=?", branch).Scan(&old)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if previous != "" {
			return empty, errors.New("expected an existing Crease branch")
		}
	case err != nil:
		return empty, err
	case previous == "" || previous != old:
		return empty, errors.New("Crease destination has changed or already exists; use --expect-previous with its current full ID")
	}
	result, err := gitbridge.Import(w.Store, path, ref, previous, w.Config("git.source:"+previous))
	if err != nil {
		return empty, err
	}
	result.Branch = branch
	if previous != "" {
		if previous == result.Crease {
			return result, nil
		}
		ok, err := w.Store.IsAncestor(previous, result.Crease)
		if err != nil {
			return empty, err
		}
		if !ok {
			return empty, errors.New("Git import is not a fast-forward")
		}
	}
	tx, err := w.DB.Begin()
	if err != nil {
		return empty, err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("INSERT OR REPLACE INTO config(key,value) VALUES(?,?),(?,?)", "git.commit:"+result.Git, result.Crease, "git.source:"+result.Crease, result.Git); err != nil {
		return empty, err
	}
	if previous == "" {
		if _, err = tx.Exec("INSERT INTO branches(name,head) VALUES(?,?)", branch, result.Crease); err != nil {
			return empty, err
		}
	} else {
		update, e := tx.Exec("UPDATE branches SET head=? WHERE name=? AND head=?", result.Crease, branch, previous)
		if e != nil {
			return empty, e
		}
		n, e := update.RowsAffected()
		if e != nil {
			return empty, e
		}
		if n != 1 {
			return empty, errors.New("Crease branch changed during import")
		}
	}
	if _, err = tx.Exec("INSERT INTO movements(branch,old,head,time) VALUES(?,?,?,?)", branch, previous, result.Crease, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return empty, err
	}
	return result, tx.Commit()
}

func importedGitTips(w *workspace.Workspace) (map[string]string, error) {
	rows, err := w.DB.Query("SELECT key,value FROM config WHERE key GLOB 'git.source:*'")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tips := map[string]string{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		tips[strings.TrimPrefix(key, "git.source:")] = value
	}
	return tips, rows.Err()
}
