package cli_test

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"crease/internal/cli"
	"crease/internal/workspace"
)

func putMode(t *testing.T, root, rel, body string, mode os.FileMode) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	must(t, os.MkdirAll(filepath.Dir(full), 0755))
	must(t, os.WriteFile(full, []byte(body), mode))
	must(t, os.Chmod(full, mode))
}

func assertWorkingFile(t *testing.T, root, rel, wantBody string, wantMode os.FileMode) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	b, err := os.ReadFile(full)
	must(t, err)
	if string(b) != wantBody {
		t.Fatalf("%s content = %q, want %q", rel, string(b), wantBody)
	}
	st, err := os.Lstat(full)
	must(t, err)
	if got := st.Mode().Perm(); got != wantMode {
		t.Fatalf("%s mode = %04o, want %04o", rel, got, wantMode)
	}
}

func parsePorcelainZ(t *testing.T, out string) []string {
	t.Helper()
	if out == "" {
		return nil
	}
	if !strings.HasSuffix(out, "\x00") {
		t.Fatalf("porcelain -z output missing NUL terminator: %q", out)
	}
	if strings.Contains(out, "\n") {
		t.Fatalf("porcelain -z output contains newline: %q", out)
	}
	return strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
}

func runCLI(args ...string) (string, error) {
	var out, stderr bytes.Buffer
	err := cli.Run(args, strings.NewReader(""), &out, &stderr, "test")
	return out.String(), err
}

func okCLI(t *testing.T, args ...string) string {
	t.Helper()
	out, err := runCLI(args...)
	must(t, err)
	return out
}

func TestUntrackAndRmCachedUnicodeDirectories(t *testing.T) {
	commands := []struct {
		name string
		args func(target string) []string
	}{
		{"untrack", func(target string) []string { return []string{"untrack", target} }},
		{"rm_cached", func(target string) []string { return []string{"rm", "--cached", target} }},
	}
	dirs := []struct {
		name    string
		target  string
		sibling string
	}{
		{"ascii", "ascii", "ascii2"},
		{"tokyo", "東京", "東京2"},
		{"emoji", "🚀", "🚀2"},
		{"wildcards", "dir%100_x", "dir%100_x2"},
		{"nested_multilingual", "docs/東京/café/🚀", "docs/東京/café/🚀2"},
	}

	for _, cmd := range commands {
		for _, tc := range dirs {
			t.Run(cmd.name+"/"+tc.name, func(t *testing.T) {
				root := t.TempDir()
				t.Chdir(root)
				okCLI(t, "init")

				targetFile := tc.target + "/nested/item"
				siblingFile := tc.sibling + "/nested/item"
				const targetMode = os.FileMode(0755)
				const siblingMode = os.FileMode(0644)

				putMode(t, root, targetFile, "target-old\n", targetMode)
				putMode(t, root, siblingFile, "sibling-old\n", siblingMode)
				okCLI(t, "add", ".")
				okCLI(t, "commit", "-m", "base")

				// Untrack target directory using either untrack or rm --cached.
				okCLI(t, cmd.args(tc.target)...)
				assertWorkingFile(t, root, targetFile, "target-old\n", targetMode)
				assertWorkingFile(t, root, siblingFile, "sibling-old\n", siblingMode)

				okCLI(t, "commit", "-m", "untrack target")
				assertWorkingFile(t, root, targetFile, "target-old\n", targetMode)
				assertWorkingFile(t, root, siblingFile, "sibling-old\n", siblingMode)

				head := strings.TrimSpace(okCLI(t, "rev-parse", "HEAD"))
				w, err := workspace.Find(root)
				must(t, err)
				snap, err := w.CommittedSnapshot(head)
				w.Close()
				must(t, err)
				if _, ok := snap[targetFile]; ok {
					t.Fatalf("removed target %s still in committed snapshot", targetFile)
				}
				if got, ok := snap[siblingFile]; !ok || got.Mode != "file" {
					t.Fatalf("sibling %s missing or wrong mode in snapshot: %+v", siblingFile, snap)
				}
				if len(snap) != 1 {
					t.Fatalf("expected exactly 1 file in committed snapshot, got %d: %+v", len(snap), snap)
				}

				// Edit both files in place (preserving modes) and verify status --porcelain -z.
				putMode(t, root, targetFile, "target-edited\n", targetMode)
				putMode(t, root, siblingFile, "sibling-edited\n", siblingMode)
				gotRecords := parsePorcelainZ(t, okCLI(t, "status", "--porcelain", "-z"))
				wantRecords := []string{"?? " + targetFile, "M  " + siblingFile}
				sort.Slice(wantRecords, func(i, j int) bool {
					return wantRecords[i][3:] < wantRecords[j][3:]
				})
				if !reflect.DeepEqual(gotRecords, wantRecords) {
					t.Fatalf("status --porcelain -z = %q, want %q", gotRecords, wantRecords)
				}

				// Commit a later unrelated file and verify the removed target does not reappear.
				putMode(t, root, "unrelated.txt", "unrelated\n", 0644)
				okCLI(t, "add", "unrelated.txt")
				okCLI(t, "commit", "-m", "unrelated")

				head2 := strings.TrimSpace(okCLI(t, "rev-parse", "HEAD"))
				w, err = workspace.Find(root)
				must(t, err)
				snap2, err := w.CommittedSnapshot(head2)
				w.Close()
				must(t, err)
				if _, ok := snap2[targetFile]; ok {
					t.Fatalf("removed target %s reappeared after later unrelated commit", targetFile)
				}
				if _, ok := snap2[siblingFile]; !ok {
					t.Fatalf("sibling %s missing after later unrelated commit", siblingFile)
				}
				if _, ok := snap2["unrelated.txt"]; !ok {
					t.Fatalf("unrelated.txt missing after later unrelated commit")
				}
				if len(snap2) != 2 {
					t.Fatalf("expected 2 files in later snapshot, got %d: %+v", len(snap2), snap2)
				}

				afterRecords := parsePorcelainZ(t, okCLI(t, "status", "--porcelain", "-z"))
				if !reflect.DeepEqual(afterRecords, []string{"?? " + targetFile}) {
					t.Fatalf("post-commit status --porcelain -z = %q, want %q", afterRecords, []string{"?? " + targetFile})
				}
				assertWorkingFile(t, root, targetFile, "target-edited\n", targetMode)
				assertWorkingFile(t, root, siblingFile, "sibling-edited\n", siblingMode)
			})
		}
	}
}

func TestUntrackAndRmCachedMultiDescendantWildcardsAndExactFile(t *testing.T) {
	commands := []struct {
		name string
		args func(target string) []string
	}{
		{"untrack", func(target string) []string { return []string{"untrack", target} }},
		{"rm_cached", func(target string) []string { return []string{"rm", "--cached", target} }},
	}
	dirs := []struct {
		name     string
		target   string
		siblings []string
	}{
		{"ascii", "ascii", []string{"ascii0", "ascii2"}},
		{"tokyo", "東京", []string{"東京0", "東京2"}},
		{"emoji", "🚀", []string{"🚀0", "🚀2"}},
		{"wildcards", "dir%100_x", []string{"dir%100_x0", "dir%100_x2", "dirX100Yx"}},
		{"nested_multilingual", "docs/東京/café/🚀", []string{"docs/東京/café/🚀0", "docs/東京/café/🚀2", "docs/東京/café2"}},
	}

	for _, cmd := range commands {
		for _, tc := range dirs {
			t.Run("multi/"+cmd.name+"/"+tc.name, func(t *testing.T) {
				root := t.TempDir()
				t.Chdir(root)
				okCLI(t, "init")

				targetFiles := []struct {
					path string
					body string
					mode os.FileMode
				}{
					{tc.target + "/top.txt", "top\n", 0644},
					{tc.target + "/nested/item", "nested\n", 0644},
					{tc.target + "/nested/deep/tool.sh", "#!/bin/sh\nexit 0\n", 0755},
				}
				for _, f := range targetFiles {
					putMode(t, root, f.path, f.body, f.mode)
				}
				var siblingFiles []string
				for _, sib := range tc.siblings {
					p := sib + "/nested/item"
					putMode(t, root, p, "sib-"+sib+"\n", 0644)
					siblingFiles = append(siblingFiles, p)
				}

				okCLI(t, "add", ".")
				okCLI(t, "commit", "-m", "base")
				okCLI(t, cmd.args(tc.target)...)
				okCLI(t, "commit", "-m", "untrack all descendants")

				head := strings.TrimSpace(okCLI(t, "rev-parse", "HEAD"))
				w, err := workspace.Find(root)
				must(t, err)
				snap, err := w.CommittedSnapshot(head)
				w.Close()
				must(t, err)

				for _, f := range targetFiles {
					if _, ok := snap[f.path]; ok {
						t.Fatalf("descendant %s remained in snapshot", f.path)
					}
					assertWorkingFile(t, root, f.path, f.body, f.mode)
				}
				for i, p := range siblingFiles {
					if _, ok := snap[p]; !ok {
						t.Fatalf("sibling %s was unexpectedly removed", p)
					}
					assertWorkingFile(t, root, p, "sib-"+tc.siblings[i]+"\n", 0644)
				}
			})
		}

		t.Run("exact_and_validation/"+cmd.name, func(t *testing.T) {
			root := t.TempDir()
			t.Chdir(root)
			okCLI(t, "init")

			putMode(t, root, "東京/file", "exact\n", 0755)
			putMode(t, root, "東京/file2", "sibling-file2\n", 0644)
			putMode(t, root, "東京/file0", "sibling-file0\n", 0644)
			putMode(t, root, "dir%100_x/a", "exact-wild\n", 0755)
			putMode(t, root, "dirX100Yx/a", "sibling-wild\n", 0644)
			okCLI(t, "add", ".")
			okCLI(t, "commit", "-m", "base")

			// Exact-file untracking must leave similarly prefixed sibling files tracked.
			okCLI(t, cmd.args("東京/file")...)
			okCLI(t, cmd.args("dir%100_x/a")...)
			okCLI(t, "commit", "-m", "untrack exact")

			head := strings.TrimSpace(okCLI(t, "rev-parse", "HEAD"))
			w, err := workspace.Find(root)
			must(t, err)
			snap, err := w.CommittedSnapshot(head)
			w.Close()
			must(t, err)

			for _, gone := range []string{"東京/file", "dir%100_x/a"} {
				if _, ok := snap[gone]; ok {
					t.Fatalf("exact file %s still tracked in snapshot", gone)
				}
			}
			for _, kept := range []string{"東京/file2", "東京/file0", "dirX100Yx/a"} {
				if _, ok := snap[kept]; !ok {
					t.Fatalf("sibling file %s unexpectedly removed", kept)
				}
			}
			assertWorkingFile(t, root, "東京/file", "exact\n", 0755)
			assertWorkingFile(t, root, "dir%100_x/a", "exact-wild\n", 0755)

			// Path validation must reject unsafe paths, metadata paths, and symlinks.
			outside := filepath.Join(t.TempDir(), "outside")
			must(t, os.WriteFile(outside, []byte("x"), 0644))
			must(t, os.Symlink(outside, filepath.Join(root, "link")))
			for _, bad := range []string{"../outside", ".crease", "link", "."} {
				if _, err := runCLI(cmd.args(bad)...); err == nil {
					t.Fatalf("%s accepted invalid path %q", cmd.name, bad)
				}
			}
		})
	}
}
