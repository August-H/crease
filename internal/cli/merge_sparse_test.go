package cli_test

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"crease/internal/cli"
	"crease/internal/workspace"
)

func runLocalCLI(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := tryLocalCLI(t, dir, args...)
	if err != nil {
		t.Fatalf("crease %v failed: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(out)
}

func tryLocalCLI(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	t.Setenv("CREASE_AUTHOR", "Tester")
	var out, stderr bytes.Buffer
	fullArgs := append([]string{"-C", dir}, args...)
	err := cli.Run(fullArgs, strings.NewReader(""), &out, &stderr, "test")
	return out.String() + stderr.String(), err
}

func putMode(t *testing.T, dir, rel, content string, mode os.FileMode) {
	t.Helper()
	file := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, mode); err != nil {
		t.Fatal(err)
	}
}

func fileModeExec(t *testing.T, dir, rel string) bool {
	t.Helper()
	st, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode()&0111 != 0
}

type sparseMergeRepo struct {
	dir    string
	ours   string
	theirs string
}

// setupSparseMergeRepo builds a repo with:
//   - conflicting path (either "shown/a" or "hidden/conflict")
//   - clean visible edit ("shown/clean") and mode change ("shown/script")
//   - clean hidden addition ("hidden/added"), edit ("hidden/edit"), deletion ("hidden/gone"),
//     executable bit set ("hidden/exec_on"), executable bit cleared ("hidden/exec_off")
func setupSparseMergeRepo(t *testing.T, conflictPath string) sparseMergeRepo {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "repo")
	runLocalCLI(t, filepath.Dir(dir), "init", dir)

	putMode(t, dir, "shown/a", "base-a\n", 0644)
	putMode(t, dir, "shown/clean", "clean-base\n", 0644)
	putMode(t, dir, "shown/script", "#!/bin/sh\necho base\n", 0644)
	putMode(t, dir, "hidden/conflict", "base-hidden-conflict\n", 0644)
	putMode(t, dir, "hidden/edit", "old-hidden\n", 0644)
	putMode(t, dir, "hidden/gone", "will-be-deleted\n", 0644)
	putMode(t, dir, "hidden/exec_on", "#!/bin/sh\necho on\n", 0644)
	putMode(t, dir, "hidden/exec_off", "#!/bin/sh\necho off\n", 0755)
	runLocalCLI(t, dir, "add", ".")
	runLocalCLI(t, dir, "commit", "-m", "base")

	runLocalCLI(t, dir, "switch", "-c", "feature")
	putMode(t, dir, conflictPath, "theirs-conflict\n", 0644)
	putMode(t, dir, "shown/clean", "clean-feature\n", 0644)
	putMode(t, dir, "shown/script", "#!/bin/sh\necho feature\n", 0755)
	putMode(t, dir, "hidden/added", "incoming-added\n", 0755)
	putMode(t, dir, "hidden/edit", "new-hidden\n", 0644)
	if err := os.Remove(filepath.Join(dir, "hidden/gone")); err != nil {
		t.Fatal(err)
	}
	putMode(t, dir, "hidden/exec_on", "#!/bin/sh\necho on\n", 0755)
	putMode(t, dir, "hidden/exec_off", "#!/bin/sh\necho off\n", 0644)
	runLocalCLI(t, dir, "add", ".")
	runLocalCLI(t, dir, "commit", "-m", "feature")
	theirs := runLocalCLI(t, dir, "rev-parse", "HEAD")

	runLocalCLI(t, dir, "switch", "main")
	putMode(t, dir, conflictPath, "ours-conflict\n", 0644)
	runLocalCLI(t, dir, "commit", "-m", "ours")
	ours := runLocalCLI(t, dir, "rev-parse", "HEAD")

	return sparseMergeRepo{dir: dir, ours: ours, theirs: theirs}
}

func commitTreeAndParents(t *testing.T, dir string) (string, []string) {
	t.Helper()
	w, err := workspace.Find(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	head, err := w.Head()
	if err != nil {
		t.Fatal(err)
	}
	c, err := w.Store.Commit(head)
	if err != nil {
		t.Fatal(err)
	}
	return c.Tree, c.Parents
}

func TestSparseMergeMatchesFullCheckoutOracle(t *testing.T) {
	cases := []struct {
		name         string
		conflictPath string
		finish       func(t *testing.T, dir string)
	}{
		{
			name:         "inside_selection_merge_continue",
			conflictPath: "shown/a",
			finish: func(t *testing.T, dir string) {
				runLocalCLI(t, dir, "merge", "--continue")
			},
		},
		{
			name:         "inside_selection_commit_m",
			conflictPath: "shown/a",
			finish: func(t *testing.T, dir string) {
				runLocalCLI(t, dir, "commit", "-m", "resolve inside conflict")
			},
		},
		{
			name:         "outside_selection_merge_continue",
			conflictPath: "hidden/conflict",
			finish: func(t *testing.T, dir string) {
				runLocalCLI(t, dir, "merge", "--continue")
			},
		},
		{
			name:         "outside_selection_commit_m",
			conflictPath: "hidden/conflict",
			finish: func(t *testing.T, dir string) {
				runLocalCLI(t, dir, "commit", "-m", "resolve outside conflict")
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Full-checkout oracle resolved identically.
			oracle := setupSparseMergeRepo(t, tc.conflictPath)
			if _, err := tryLocalCLI(t, oracle.dir, "merge", "feature"); err == nil {
				t.Fatal("oracle merge unexpectedly succeeded without conflict")
			}
			putMode(t, oracle.dir, tc.conflictPath, "resolved-value\n", 0755)
			tc.finish(t, oracle.dir)
			oracleTree, oracleParents := commitTreeAndParents(t, oracle.dir)
			if !slices.Equal(oracleParents, []string{oracle.ours, oracle.theirs}) {
				t.Fatalf("oracle parents = %v, want [%s %s]", oracleParents, oracle.ours, oracle.theirs)
			}

			// Sparse checkout resolved in separate CLI invocations.
			sparse := setupSparseMergeRepo(t, tc.conflictPath)
			runLocalCLI(t, sparse.dir, "sparse", "set", "shown")
			if _, err := os.Stat(filepath.Join(sparse.dir, "hidden")); !os.IsNotExist(err) {
				t.Fatalf("hidden directory still present after sparse set: %v", err)
			}
			if _, err := tryLocalCLI(t, sparse.dir, "merge", "feature"); err == nil {
				t.Fatal("sparse merge unexpectedly succeeded without conflict")
			}
			// Verify conflict path is materialized for manual resolution.
			if got := get(t, sparse.dir, tc.conflictPath); got != "ours-conflict\n" {
				t.Fatalf("conflict path content = %q, want ours-conflict", got)
			}
			// Resolve conflict (with executable bit change too) and finish in a fresh CLI invocation.
			putMode(t, sparse.dir, tc.conflictPath, "resolved-value\n", 0755)
			tc.finish(t, sparse.dir)

			gotTree, gotParents := commitTreeAndParents(t, sparse.dir)
			if gotTree != oracleTree {
				t.Fatalf("sparse merge tree %s != full-checkout oracle tree %s", gotTree, oracleTree)
			}
			if !slices.Equal(gotParents, []string{sparse.ours, sparse.theirs}) {
				t.Fatalf("sparse merge parents = %v, want [%s %s]", gotParents, sparse.ours, sparse.theirs)
			}
			// Original sparse selection restored; no pending merge or journal remains.
			if got := runLocalCLI(t, sparse.dir, "sparse"); got != "shown" {
				t.Fatalf("sparse selection = %q, want %q", got, "shown")
			}
			if _, err := os.Stat(filepath.Join(sparse.dir, ".crease", "merge.json")); !os.IsNotExist(err) {
				t.Fatalf("merge.json still exists: %v", err)
			}
			if _, err := os.Stat(filepath.Join(sparse.dir, ".crease", "journal.json")); !os.IsNotExist(err) {
				t.Fatalf("journal.json still exists: %v", err)
			}
			if tc.conflictPath == "hidden/conflict" {
				if _, err := os.Stat(filepath.Join(sparse.dir, "hidden/conflict")); !os.IsNotExist(err) {
					t.Fatalf("outside-selection conflict path remained materialized after completion: %v", err)
				}
			}
			if st := runLocalCLI(t, sparse.dir, "status", "--short"); st != "" {
				t.Fatalf("expected clean workspace after merge, got status:\n%s", st)
			}

			// Expand sparse selection and verify every single file and mode.
			runLocalCLI(t, sparse.dir, "sparse", "clear")
			if got := get(t, sparse.dir, tc.conflictPath); got != "resolved-value\n" {
				t.Fatalf("conflict content = %q", got)
			}
			if !fileModeExec(t, sparse.dir, tc.conflictPath) {
				t.Fatalf("conflict executable bit lost")
			}
			if got := get(t, sparse.dir, "hidden/added"); got != "incoming-added\n" {
				t.Fatalf("hidden/added = %q", got)
			}
			if !fileModeExec(t, sparse.dir, "hidden/added") {
				t.Fatalf("hidden/added executable bit lost")
			}
			if got := get(t, sparse.dir, "hidden/edit"); got != "new-hidden\n" {
				t.Fatalf("hidden/edit = %q", got)
			}
			if _, err := os.Stat(filepath.Join(sparse.dir, "hidden/gone")); !os.IsNotExist(err) {
				t.Fatalf("hidden/gone was not deleted: %v", err)
			}
			if !fileModeExec(t, sparse.dir, "hidden/exec_on") {
				t.Fatalf("hidden/exec_on executable bit change lost")
			}
			if fileModeExec(t, sparse.dir, "hidden/exec_off") {
				t.Fatalf("hidden/exec_off executable bit removal lost")
			}
			if got := get(t, sparse.dir, "shown/clean"); got != "clean-feature\n" {
				t.Fatalf("shown/clean = %q", got)
			}
			if !fileModeExec(t, sparse.dir, "shown/script") {
				t.Fatalf("shown/script executable bit lost")
			}
		})
	}
}

func TestSparseMergeAbortRestoresExactStartingState(t *testing.T) {
	for _, tc := range []struct {
		name         string
		conflictPath string
	}{
		{"inside_selection", "shown/a"},
		{"outside_selection", "hidden/conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := setupSparseMergeRepo(t, tc.conflictPath)
			runLocalCLI(t, repo.dir, "sparse", "set", "shown")

			if _, err := tryLocalCLI(t, repo.dir, "merge", "feature"); err == nil {
				t.Fatal("expected merge conflict")
			}
			// Mutate both content and executable mode before aborting.
			putMode(t, repo.dir, tc.conflictPath, "partial-edit\n", 0755)
			putMode(t, repo.dir, "shown/clean", "partial-clean-edit\n", 0755)

			runLocalCLI(t, repo.dir, "merge", "--abort")

			if head := runLocalCLI(t, repo.dir, "rev-parse", "HEAD"); head != repo.ours {
				t.Fatalf("HEAD after abort = %s, want %s", head, repo.ours)
			}
			if sel := runLocalCLI(t, repo.dir, "sparse"); sel != "shown" {
				t.Fatalf("sparse after abort = %q, want %q", sel, "shown")
			}
			if _, err := os.Stat(filepath.Join(repo.dir, ".crease", "merge.json")); !os.IsNotExist(err) {
				t.Fatalf("merge.json remained after abort: %v", err)
			}
			if _, err := os.Stat(filepath.Join(repo.dir, ".crease", "journal.json")); !os.IsNotExist(err) {
				t.Fatalf("journal.json remained after abort: %v", err)
			}
			if _, err := os.Stat(filepath.Join(repo.dir, "hidden")); !os.IsNotExist(err) {
				t.Fatalf("hidden directory remained after abort: %v", err)
			}
			if got := get(t, repo.dir, "shown/clean"); got != "clean-base\n" {
				t.Fatalf("shown/clean after abort = %q", got)
			}
			if fileModeExec(t, repo.dir, "shown/clean") {
				t.Fatal("shown/clean mode not restored")
			}
			if got := get(t, repo.dir, "shown/script"); got != "#!/bin/sh\necho base\n" {
				t.Fatalf("shown/script after abort = %q", got)
			}
			if fileModeExec(t, repo.dir, "shown/script") {
				t.Fatal("shown/script mode not restored")
			}
			if tc.conflictPath == "shown/a" {
				if got := get(t, repo.dir, "shown/a"); got != "ours-conflict\n" {
					t.Fatalf("shown/a after abort = %q", got)
				}
				if fileModeExec(t, repo.dir, "shown/a") {
					t.Fatal("shown/a mode not restored")
				}
			}
			if st := runLocalCLI(t, repo.dir, "status", "--short"); st != "" {
				t.Fatalf("expected clean workspace after abort, got:\n%s", st)
			}

			// Verify hidden files in HEAD are untouched when expanding sparse.
			runLocalCLI(t, repo.dir, "sparse", "clear")
			if got := get(t, repo.dir, "hidden/edit"); got != "old-hidden\n" {
				t.Fatalf("hidden/edit after abort = %q", got)
			}
			if got := get(t, repo.dir, "hidden/gone"); got != "will-be-deleted\n" {
				t.Fatalf("hidden/gone after abort = %q", got)
			}
			if _, err := os.Stat(filepath.Join(repo.dir, "hidden/added")); !os.IsNotExist(err) {
				t.Fatalf("hidden/added should not exist after abort: %v", err)
			}
			if fileModeExec(t, repo.dir, "hidden/exec_on") {
				t.Fatal("hidden/exec_on mode changed after abort")
			}
			if !fileModeExec(t, repo.dir, "hidden/exec_off") {
				t.Fatal("hidden/exec_off mode changed after abort")
			}
		})
	}
}
