package cli_test

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"path/filepath"
	"strings"
	"testing"

	"crease/internal/cli"
)

func TestGuardedSyncOverSSH(t *testing.T) {
	f := fixtureServer(t)
	source, other := filepath.Join(f.root, "source"), filepath.Join(f.root, "other")
	run := func(dir string, args ...string) string {
		t.Helper()
		return strings.TrimSpace(f.run(t, dir, f.owner, args...))
	}
	check := func(dir string, want map[string]string, args ...string) {
		t.Helper()
		out := run(dir, append(args, "--json")...)
		var got map[string]string
		must(t, json.Unmarshal([]byte(out), &got))
		want["command"], want["remote"] = args[0], "origin"
		if !maps.Equal(got, want) {
			t.Fatalf("%v gave %v, want %v", args, got, want)
		}
	}
	reject := func(dir, reason string, args ...string) {
		t.Helper()
		t.Chdir(dir)
		var out bytes.Buffer
		opts := []string{"--key", f.owner.priv, "--known-hosts", f.known, "--trust-host"}
		err := cli.Run(append(append(opts, args...), "--json"), strings.NewReader(""), &out, io.Discard, "test")
		if err == nil || !strings.Contains(err.Error(), reason) || out.Len() != 0 {
			t.Fatalf("%v: expected %q and no output, got %v, %q", args, reason, err, out.String())
		}
	}

	run(f.root, "create", f.url, source)
	put(t, source, "note", "one")
	run(source, "add", "note")
	run(source, "commit", "-m", "first")
	first := run(source, "rev-parse", "HEAD")
	check(source, map[string]string{"branch": "main", "head": first, "previous_remote": "", "upstream": "origin/main"},
		"push", "-u", "--expect-head", first, "--expect-branch", "main", "--expect-remote", "unborn")
	run(f.root, "clone", f.url, other)
	put(t, source, "note", "two")
	run(source, "commit", "-m", "second")
	second := run(source, "rev-parse", "HEAD")
	for _, cmd := range []string{"push", "pull"} {
		reject(source, "HEAD changed", cmd, "--expect-head", first)
		reject(source, "branch changed", cmd, "--expect-branch", "other")
		reject(source, "full commit ID", cmd, "--expect-remote", first[:10])
		reject(source, "full commit ID", cmd, "--expect-remote=")
	}
	reject(source, "cached origin/main changed", "push", "--expect-remote", "unborn")
	reject(source, "cached origin/main changed", "push", "--expect-remote", second)
	reject(other, "full commit ID", "pull", "--expect-remote", "unborn")
	reject(other, "unknown flag", "fetch", "--expect-head", first)
	reject(other, "--quiet", "fetch", "-q")
	check(other, map[string]string{"branch": "main", "head": first, "previous_remote": first}, "fetch", "origin", "main")
	check(source, map[string]string{"branch": "main", "head": second, "previous_remote": first},
		"push", "origin", "main", "--expect-head", second, "--expect-remote", first)

	// This client's cache still matches the guard. Only the server can detect the race.
	reject(other, "remote branch changed", "push", "--expect-remote", first, "--expect-head", first)
	reject(other, "fetched origin/main changed", "pull", "--expect-remote", first, "--expect-head", first)
	if run(other, "rev-parse", "HEAD") != first || get(t, other, "note") != "one" ||
		run(other, "rev-parse", "FETCH_HEAD") != second || run(other, "rev-parse", "origin/main") != second {
		t.Fatal("rejected pull should refresh fetch metadata and preserve the checkout")
	}
	check(other, map[string]string{"head": first}, "fetch", "--commit", first)
	if run(other, "rev-parse", "FETCH_HEAD") != first || run(other, "rev-parse", "origin/main") != second {
		t.Fatal("fetch --commit should only update FETCH_HEAD")
	}
	check(other, map[string]string{"branch": "main", "head": second, "previous_remote": second, "previous_head": first},
		"pull", "--expect-head", first, "--expect-branch", "main", "--expect-remote", second)
	if get(t, other, "note") != "two" {
		t.Fatal("fast-forward did not update the checkout")
	}
	check(other, map[string]string{"branch": "main", "head": second, "previous_remote": second, "previous_head": second},
		"pull", "--expect-remote", second)
}
