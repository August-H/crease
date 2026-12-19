package cli_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"crease/internal/cli"
	"crease/internal/objectstore"
	"crease/internal/workspace"
)

type movementRow struct {
	id     int64
	branch string
	old    string
	head   string
}

type repoMeta struct {
	branch    string
	branches  map[string]string
	upstreams map[string]string
	movements []movementRow
}

func readRepoMeta(t *testing.T, root string) repoMeta {
	t.Helper()
	w, err := workspace.Find(root)
	must(t, err)
	defer w.Close()

	meta := repoMeta{
		branch:    w.Branch(),
		branches:  map[string]string{},
		upstreams: map[string]string{},
	}

	rows, err := w.DB.Query(`SELECT name, head FROM branches ORDER BY name`)
	must(t, err)
	for rows.Next() {
		var name, head string
		must(t, rows.Scan(&name, &head))
		meta.branches[name] = head
	}
	must(t, rows.Err())
	rows.Close()

	rows, err = w.DB.Query(`SELECT key, value FROM config WHERE key LIKE 'upstream:%' ORDER BY key`)
	must(t, err)
	for rows.Next() {
		var k, v string
		must(t, rows.Scan(&k, &v))
		meta.upstreams[k] = v
	}
	must(t, rows.Err())
	rows.Close()

	rows, err = w.DB.Query(`SELECT id, branch, old, head FROM movements ORDER BY id`)
	must(t, err)
	for rows.Next() {
		var m movementRow
		must(t, rows.Scan(&m.id, &m.branch, &m.old, &m.head))
		meta.movements = append(meta.movements, m)
	}
	must(t, rows.Err())
	rows.Close()

	return meta
}

func runCLI(t *testing.T, root string, args ...string) (string, error) {
	t.Helper()
	var out, stderr bytes.Buffer
	full := append([]string{"-C", root}, args...)
	err := cli.Run(full, strings.NewReader(""), &out, &stderr, "test")
	return out.String(), err
}

func mustCLI(t *testing.T, root string, args ...string) string {
	t.Helper()
	out, err := runCLI(t, root, args...)
	if err != nil {
		t.Fatalf("crease %v failed: %v\nout=%q", args, err, out)
	}
	return out
}

func setupBranchCollisionFixture(t *testing.T) (root, base, tip string) {
	t.Helper()
	root = t.TempDir()
	mustCLI(t, root, "init")
	put(t, root, "base", "start\n")
	mustCLI(t, root, "add", ".")
	mustCLI(t, root, "commit", "-m", "base")
	base = strings.TrimSpace(mustCLI(t, root, "rev-parse", "HEAD"))

	mustCLI(t, root, "branch", "other")
	mustCLI(t, root, "switch", "-c", "feature")
	put(t, root, "new", "incoming\n")
	mustCLI(t, root, "add", ".")
	mustCLI(t, root, "commit", "-m", "feature")
	tip = strings.TrimSpace(mustCLI(t, root, "rev-parse", "HEAD"))

	mustCLI(t, root, "switch", "main")

	w, err := workspace.Find(root)
	must(t, err)
	must(t, w.SetConfig("upstream:main", "origin/main"))
	must(t, w.SetConfig("upstream:feature", "origin/feature"))
	must(t, w.SetConfig("upstream:other", "origin/other"))
	w.Close()

	return root, base, tip
}

func TestCreateAndSwitchAtomicOnUntrackedCollision(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{name: "switch -c", args: []string{"switch", "-c", "retry", "feature"}},
		{name: "checkout -b", args: []string{"checkout", "-b", "retry", "feature"}},
		{name: "branch create", args: []string{"branch", "create", "retry", "feature"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, base, tip := setupBranchCollisionFixture(t)
			put(t, root, "new", "local\n")

			beforeList := mustCLI(t, root, "branch")
			beforeMeta := readRepoMeta(t, root)

			if _, err := runCLI(t, root, tc.args...); err == nil {
				t.Fatalf("%v succeeded despite untracked collision", tc.args)
			}

			if _, err := os.Stat(filepath.Join(root, ".crease", "journal.json")); !os.IsNotExist(err) {
				t.Fatalf("stale journal left after failed %v: %v", tc.args, err)
			}
			if got := mustCLI(t, root, "branch"); got != beforeList {
				t.Fatalf("branch list changed after failed %v:\ngot:\n%s\nwant:\n%s", tc.args, got, beforeList)
			}
			if got := strings.TrimSpace(mustCLI(t, root, "rev-parse", "HEAD")); got != base {
				t.Fatalf("HEAD changed after failed %v: got %s, want %s", tc.args, got, base)
			}
			if got := get(t, root, "new"); got != "local\n" {
				t.Fatalf("untracked file modified: %q", got)
			}
			if got := get(t, root, "base"); got != "start\n" {
				t.Fatalf("tracked file modified: %q", got)
			}

			afterFail := readRepoMeta(t, root)
			if afterFail.branch != beforeMeta.branch {
				t.Fatalf("current branch changed: got %q, want %q", afterFail.branch, beforeMeta.branch)
			}
			if !maps.Equal(afterFail.branches, beforeMeta.branches) {
				t.Fatalf("branches changed: got %v, want %v", afterFail.branches, beforeMeta.branches)
			}
			if !maps.Equal(afterFail.upstreams, beforeMeta.upstreams) {
				t.Fatalf("upstreams changed: got %v, want %v", afterFail.upstreams, beforeMeta.upstreams)
			}
			if !reflect.DeepEqual(afterFail.movements, beforeMeta.movements) {
				t.Fatalf("movements changed: got %v, want %v", afterFail.movements, beforeMeta.movements)
			}

			// Removing the obstacle must allow retrying with the identical name.
			must(t, os.Remove(filepath.Join(root, "new")))
			out := mustCLI(t, root, tc.args...)
			if out != "Switched to a new branch 'retry'\n" {
				t.Fatalf("unexpected retry output: %q", out)
			}
			if got := strings.TrimSpace(mustCLI(t, root, "rev-parse", "HEAD")); got != tip {
				t.Fatalf("HEAD after retry: got %s, want %s", got, tip)
			}
			if got := get(t, root, "new"); got != "incoming\n" {
				t.Fatalf("checked out bytes after retry: %q", got)
			}
			if got := get(t, root, "base"); got != "start\n" {
				t.Fatalf("base bytes after retry: %q", got)
			}
			if got := mustCLI(t, root, "status", "--short"); got != "" {
				t.Fatalf("workspace not clean after retry: %q", got)
			}

			afterRetry := readRepoMeta(t, root)
			if afterRetry.branch != "retry" {
				t.Fatalf("current branch after retry: got %q, want retry", afterRetry.branch)
			}
			wantBranches := maps.Clone(beforeMeta.branches)
			wantBranches["retry"] = tip
			if !maps.Equal(afterRetry.branches, wantBranches) {
				t.Fatalf("branches after retry: got %v, want %v", afterRetry.branches, wantBranches)
			}
			if !maps.Equal(afterRetry.upstreams, beforeMeta.upstreams) {
				t.Fatalf("upstreams changed after retry: got %v, want %v", afterRetry.upstreams, beforeMeta.upstreams)
			}
			if len(afterRetry.movements) != len(beforeMeta.movements)+1 {
				t.Fatalf("unexpected movement count after retry: got %d, want %d", len(afterRetry.movements), len(beforeMeta.movements)+1)
			}
			last := afterRetry.movements[len(afterRetry.movements)-1]
			if last.branch != "retry" || last.old != "" || last.head != tip {
				t.Fatalf("unexpected movement entry after retry: %+v", last)
			}
		})
	}
}

func TestCreateBranchRejectsExistingAndPlainBranchDoesNotSwitch(t *testing.T) {
	root, base, tip := setupBranchCollisionFixture(t)

	for _, target := range []string{"other", "main"} {
		spellings := [][]string{
			{"switch", "-c", target, "feature"},
			{"checkout", "-b", target, "feature"},
			{"branch", "create", target, "feature"},
			{"branch", target, "feature"},
		}
		for _, args := range spellings {
			beforeList := mustCLI(t, root, "branch")
			beforeMeta := readRepoMeta(t, root)

			if _, err := runCLI(t, root, args...); err == nil {
				t.Fatalf("%v replaced existing branch %q", args, target)
			}
			if got := mustCLI(t, root, "branch"); got != beforeList {
				t.Fatalf("branch list changed after rejected %v:\ngot:\n%s\nwant:\n%s", args, got, beforeList)
			}
			if got := strings.TrimSpace(mustCLI(t, root, "rev-parse", "HEAD")); got != base {
				t.Fatalf("HEAD changed after rejected %v: got %s, want %s", args, got, base)
			}
			after := readRepoMeta(t, root)
			if after.branch != beforeMeta.branch ||
				!maps.Equal(after.branches, beforeMeta.branches) ||
				!maps.Equal(after.upstreams, beforeMeta.upstreams) ||
				!reflect.DeepEqual(after.movements, beforeMeta.movements) {
				t.Fatalf("metadata changed after rejected %v:\ngot:  %+v\nwant: %+v", args, after, beforeMeta)
			}
			if after.branches[target] != base {
				t.Fatalf("existing branch %q moved: got %s, want %s", target, after.branches[target], base)
			}
		}
	}

	// Plain `crease branch NAME [START]` creates without switching.
	put(t, root, "new", "untracked\n")
	beforeMeta := readRepoMeta(t, root)

	mustCLI(t, root, "branch", "plain-head")
	mustCLI(t, root, "branch", "plain-feature", "feature")

	if got := strings.TrimSpace(mustCLI(t, root, "rev-parse", "HEAD")); got != base {
		t.Fatalf("plain branch switched HEAD: got %s, want %s", got, base)
	}
	if got := get(t, root, "new"); got != "untracked\n" {
		t.Fatalf("plain branch touched untracked file: %q", got)
	}
	afterPlain := readRepoMeta(t, root)
	if afterPlain.branch != "main" {
		t.Fatalf("plain branch switched current branch to %q", afterPlain.branch)
	}
	wantBranches := maps.Clone(beforeMeta.branches)
	wantBranches["plain-head"] = base
	wantBranches["plain-feature"] = tip
	if !maps.Equal(afterPlain.branches, wantBranches) {
		t.Fatalf("branches after plain create: got %v, want %v", afterPlain.branches, wantBranches)
	}
	if !maps.Equal(afterPlain.upstreams, beforeMeta.upstreams) {
		t.Fatalf("upstreams changed after plain create: got %v, want %v", afterPlain.upstreams, beforeMeta.upstreams)
	}
	if !reflect.DeepEqual(afterPlain.movements, beforeMeta.movements) {
		t.Fatalf("movements changed after plain create: got %v, want %v", afterPlain.movements, beforeMeta.movements)
	}
}

func TestInterruptedCreateAndSwitchRecovery(t *testing.T) {
	root, base, tip := setupBranchCollisionFixture(t)
	beforeMeta := readRepoMeta(t, root)

	// Simulate an interrupted create-and-switch checkout for a brand-new branch
	// where the journal was written durably before finishCheckout committed.
	w, err := workspace.Find(root)
	must(t, err)
	from, err := w.Store.Snapshot(base)
	must(t, err)
	to, err := w.Store.Snapshot(tip)
	must(t, err)
	j := workspace.Journal{
		From:   from,
		To:     to,
		Full:   to,
		Branch: "recovered",
		Head:   tip,
		Move:   true,
	}
	data, err := json.Marshal(j)
	must(t, err)
	must(t, objectstore.Atomic(filepath.Join(root, ".crease", "journal.json"), data, 0600))
	w.Close()

	// Normal commands must block until recovery runs, and the new branch must
	// not be published before recovery.
	if _, err := runCLI(t, root, "branch"); err == nil || !strings.Contains(err.Error(), "recover") {
		t.Fatalf("interrupted checkout did not require recovery: %v", err)
	}
	preRecover := readRepoMeta(t, root)
	if _, exists := preRecover.branches["recovered"]; exists {
		t.Fatal("new branch was published before recovery")
	}
	if preRecover.branch != "main" {
		t.Fatalf("current branch changed before recovery: %q", preRecover.branch)
	}
	if !reflect.DeepEqual(preRecover.movements, beforeMeta.movements) {
		t.Fatalf("movements changed before recovery: got %v, want %v", preRecover.movements, beforeMeta.movements)
	}

	// An intervening user edit must block recovery without publishing the branch.
	put(t, root, "new", "intervening\n")
	if _, err := runCLI(t, root, "recover"); err == nil {
		t.Fatal("recover overwrote intervening edit")
	}
	if _, exists := readRepoMeta(t, root).branches["recovered"]; exists {
		t.Fatal("failed recovery published branch")
	}

	// Simulate partially materialized target state, then recover via CLI and
	// verify atomic single publication.
	put(t, root, "new", "incoming\n")
	mustCLI(t, root, "recover")

	if _, err := os.Stat(filepath.Join(root, ".crease", "journal.json")); !os.IsNotExist(err) {
		t.Fatalf("journal remained after recovery: %v", err)
	}
	if got := strings.TrimSpace(mustCLI(t, root, "rev-parse", "HEAD")); got != tip {
		t.Fatalf("HEAD after recovery: got %s, want %s", got, tip)
	}
	if got := get(t, root, "new"); got != "incoming\n" {
		t.Fatalf("recovered file bytes: %q", got)
	}
	if got := get(t, root, "base"); got != "start\n" {
		t.Fatalf("base file bytes after recovery: %q", got)
	}
	if got := mustCLI(t, root, "status", "--short"); got != "" {
		t.Fatalf("status after recovery not clean: %q", got)
	}

	afterRecover := readRepoMeta(t, root)
	if afterRecover.branch != "recovered" {
		t.Fatalf("current branch after recovery: got %q, want recovered", afterRecover.branch)
	}
	wantBranches := maps.Clone(beforeMeta.branches)
	wantBranches["recovered"] = tip
	if !maps.Equal(afterRecover.branches, wantBranches) {
		t.Fatalf("branches after recovery: got %v, want %v", afterRecover.branches, wantBranches)
	}
	if !maps.Equal(afterRecover.upstreams, beforeMeta.upstreams) {
		t.Fatalf("unrelated upstreams changed after recovery: got %v, want %v", afterRecover.upstreams, beforeMeta.upstreams)
	}

	recoveredMovements := 0
	for _, m := range afterRecover.movements {
		if m.branch == "recovered" {
			recoveredMovements++
			if m.old != "" || m.head != tip {
				t.Fatalf("unexpected recovered movement entry: %+v", m)
			}
		}
	}
	if recoveredMovements != 1 {
		t.Fatalf("expected exactly 1 movement for recovered branch, got %d", recoveredMovements)
	}
	if len(afterRecover.movements) != len(beforeMeta.movements)+1 {
		t.Fatalf("unexpected total movement count after recovery: got %d, want %d", len(afterRecover.movements), len(beforeMeta.movements)+1)
	}

	// Re-running recover must fail and must not publish again.
	if _, err := runCLI(t, root, "recover"); err == nil {
		t.Fatal("second recover unexpectedly succeeded")
	}
	afterSecond := readRepoMeta(t, root)
	if !reflect.DeepEqual(afterSecond, afterRecover) {
		t.Fatalf("second recover altered metadata:\ngot:  %+v\nwant: %+v", afterSecond, afterRecover)
	}
}
