package cli_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"crease/internal/workspace"
)

func TestBranchJSONCachedReferences(t *testing.T) {
	root := t.TempDir()
	runLocalCLI(t, root, "init")
	var listing struct {
		Current  string
		Branches []struct {
			Name, Head string
			Upstream   *string
		}
		Remote []struct{ Name, Head string }
	}
	read := func() {
		t.Helper()
		must(t, json.Unmarshal([]byte(runLocalCLI(t, root, "branch", "--json")), &listing))
	}
	read()
	if listing.Current != "main" || len(listing.Branches) != 1 || listing.Branches[0].Head != "" || listing.Branches[0].Upstream != nil || listing.Remote == nil || len(listing.Remote) != 0 {
		t.Fatalf("unexpected unborn branch listing: %+v", listing)
	}
	runLocalCLI(t, root, "branch", "zzz")
	runLocalCLI(t, root, "branch", "aaa")
	w, err := workspace.Find(root)
	must(t, err)
	// Even a cached remote with unavailable objects can be listed offline.
	tip := strings.Repeat("f", 64)
	must(t, w.SetConfig("upstream:main", "origin/stable"))
	_, err = w.DB.Exec("INSERT INTO remote_refs VALUES ('stable',?),('dev',?)", tip, tip)
	must(t, err)
	w.Close()
	before := readRepoMeta(t, root)
	read()
	if len(listing.Branches) != 3 || listing.Branches[0].Name != "aaa" || listing.Branches[1].Name != "main" || listing.Branches[2].Name != "zzz" ||
		listing.Branches[1].Upstream == nil || *listing.Branches[1].Upstream != "origin/stable" || len(listing.Remote) != 2 ||
		listing.Remote[0].Name != "origin/dev" || listing.Remote[1].Name != "origin/stable" || listing.Remote[1].Head != tip {
		t.Fatalf("unexpected branch listing: %+v", listing)
	}
	for _, args := range [][]string{{"-D", "aaa"}, {"-d", "aaa"}, {"-m", "zzz", "rename"}, {"new"}, {"-v"}} {
		if _, err := tryLocalCLI(t, root, append([]string{"branch", "--json"}, args...)...); err == nil {
			t.Fatalf("accepted incompatible args %q", args)
		}
	}
	if !reflect.DeepEqual(before, readRepoMeta(t, root)) {
		t.Fatal("JSON listing mutated branch metadata")
	}
}

func TestReflogRecovery(t *testing.T) {
	root, base, tip := setupBranchCollisionFixture(t)
	runLocalCLI(t, root, "branch", "-D", "feature")
	before := readRepoMeta(t, root)
	type entry struct {
		ID                      int64
		Branch, Old, Head, Time string
	}
	read := func(args ...string) []entry {
		t.Helper()
		var r struct{ Entries []entry }
		out := runLocalCLI(t, root, append([]string{"reflog", "--json"}, args...)...)
		must(t, json.Unmarshal([]byte(out), &r))
		if r.Entries == nil {
			t.Fatalf("missing entries in %q", out)
		}
		return r.Entries
	}
	all := read()
	if len(all) != len(before.movements) {
		t.Fatalf("missing entries: %+v", all)
	}
	for i, m := range all {
		want := before.movements[len(all)-1-i]
		if m.ID != want.id || m.Branch != want.branch || m.Old != want.old || m.Head != want.head || m.Time == "" {
			t.Fatalf("entry %+v, want %+v", m, want)
		}
	}
	if got := read("missing"); len(got) != 0 {
		t.Fatalf("unexpected missing branch entries: %v", got)
	}
	got := read("feature", "-n1")
	if len(got) != 1 || got[0].Old != base || got[0].Head != tip {
		t.Fatalf("unexpected deleted branch entry: %+v", got)
	}
	if text := runLocalCLI(t, root, "reflog", "feature", "-n", "1"); !strings.Contains(text, base+" -> "+tip) {
		t.Fatalf("incomplete human output: %s", text)
	}
	for _, args := range [][]string{{"-n0"}, {"-n10001"}, {"main", "feature"}, {"bad..name"}} {
		if _, err := tryLocalCLI(t, root, append([]string{"reflog"}, args...)...); err == nil {
			t.Fatalf("accepted %q", args)
		}
	}
	if !reflect.DeepEqual(before, readRepoMeta(t, root)) {
		t.Fatal("reflog query mutated branch metadata")
	}
	runLocalCLI(t, root, "branch", "rescued", got[0].Head)
	if runLocalCLI(t, root, "rev-parse", "rescued") != tip {
		t.Fatal("did not recover exact commit")
	}
}

func TestBranchJSONDuringPendingMerge(t *testing.T) {
	root, _, _ := setupBlockedMergeRepo(t)
	refs := runLocalCLI(t, root, "branch", "--json")
	if _, err := tryLocalCLI(t, root, "merge", "feature"); err == nil {
		t.Fatal("expected merge conflict")
	}
	if got := runLocalCLI(t, root, "branch", "--json"); got != refs {
		t.Fatalf("unexpected pending merge refs: %s", got)
	}
	if _, err := tryLocalCLI(t, root, "branch", "-D", "feature"); err == nil {
		t.Fatal("deleted branch during merge")
	}
}
