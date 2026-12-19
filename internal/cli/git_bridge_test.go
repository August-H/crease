package cli_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"crease/internal/gitbridge"
)

func bridgeGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git CLI unavailable")
	}
	cmd := exec.Command("git", append([]string{"-c", "core.autocrlf=false", "-c", "user.name=Test User", "-c", "user.email=person@example.com", "-c", "core.hooksPath=/dev/null", "-c", "commit.gpgSign=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_DATE=1672531200 +0530", "GIT_COMMITTER_DATE=1672531250 +0000")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}
func bridgeRun(t *testing.T, dir string, args ...string) gitbridge.Result {
	t.Helper()
	out := runLocalCLI(t, dir, append(append([]string{"git"}, args...), "--json")...)
	var result gitbridge.Result
	must(t, json.Unmarshal([]byte(out), &result))
	return result
}

func TestGitBridgeRoundTrip(t *testing.T) {
	root := t.TempDir()
	src, dst, repo := filepath.Join(root, "Git source"), filepath.Join(root, "export.git"), filepath.Join(root, "crease")
	bridgeGit(t, root, "init", "-q", "-b", "main", src)
	git := func(args ...string) string { t.Helper(); return bridgeGit(t, src, args...) }
	put(t, src, "file.txt", "root\n")
	put(t, src, "file/bin raw", "\x00\xff\r\nbytes")
	git("add", ".")
	git("update-index", "--chmod=+x", "file/bin raw")
	git("commit", "-m", "root")
	git("switch", "-c", "side")
	put(t, src, "-dash", "side\n")
	git("add", ".")
	git("commit", "-m", "side")
	git("switch", "main")
	git("rm", "file.txt")
	put(t, src, "other", "more")
	git("add", ".")
	git("commit", "-m", "main")
	git("merge", "--no-ff", "side", "-m", "merge subject", "-m", "body")
	gitHead := git("rev-parse", "HEAD")
	put(t, src, "other", "dirty source")
	runLocalCLI(t, root, "init", repo)
	put(t, repo, "other", "preserve me")
	runLocalCLI(t, repo, "add", ".")
	before := runLocalCLI(t, repo, "status", "--json")
	im := bridgeRun(t, repo, "import", src)
	if im.Git != gitHead || im.Branch != "git/import" || im.Commits != 4 || im.Blobs != 4 || im.Crease != runLocalCLI(t, repo, "rev-parse", "git/import") {
		t.Fatalf("import %+v", im)
	}
	if runLocalCLI(t, repo, "status", "--json") != before || get(t, repo, "other") != "preserve me" {
		t.Fatal("changed importing workspace")
	}
	var show struct {
		Author, Message, Time string
		Parents               []string
	}
	must(t, json.Unmarshal([]byte(runLocalCLI(t, repo, "show", "--json", "git/import")), &show))
	if len(show.Parents) != 2 || show.Author != "Test User <person@example.com>" || show.Time != "2023-01-01T00:00:00Z" || show.Message != "merge subject\n\nbody\n" {
		t.Fatalf("missing metadata: %+v", show)
	}
	out := bridgeRun(t, repo, "export", dst, "--ref", "git/import")
	if out.Crease != im.Crease || out.Branch != "crease/export" || out.Commits != 4 || bridgeGit(t, dst, "rev-parse", "HEAD") != out.Git {
		t.Fatalf("export %+v", out)
	}
	bridgeGit(t, dst, "fsck", "--strict")
	// Root tree identity checks binary data, deletion, file modes and Git
	// ordering (directory 'file' after 'file.txt') at each revision.
	for _, ref := range []string{"HEAD", "HEAD^1", "HEAD^2", "HEAD~2"} {
		if bridgeGit(t, dst, "rev-parse", ref+"^{tree}") != git("rev-parse", ref+"^{tree}") {
			t.Fatalf("tree changed at %s", ref)
		}
	}
	if got := bridgeRun(t, repo, "import", dst, "-b", "roundtrip"); got.Crease != im.Crease {
		t.Fatalf("roundtrip IDs differ: %+v", got)
	}
	runLocalCLI(t, repo, "fsck")
}

func TestGitBridgeGuardedUpdates(t *testing.T) {
	root := t.TempDir()
	src, repo := filepath.Join(root, "src"), filepath.Join(root, "crease")
	bridgeGit(t, root, "init", "-q", "-b", "main", src)
	runLocalCLI(t, root, "init", repo)
	add := func(s string) {
		t.Helper()
		put(t, src, "file", s)
		bridgeGit(t, src, "add", ".")
		bridgeGit(t, src, "commit", "-m", s)
	}
	add("first")
	first := bridgeRun(t, repo, "import", src)
	add("second")
	reject := func(args ...string) {
		t.Helper()
		if out, err := tryLocalCLI(t, repo, append([]string{"git"}, args...)...); err == nil {
			t.Fatalf("accepted %v: %s", args, out)
		}
	}
	reject("import", src)
	reject("import", src, "-b", "main")
	reject("import", src, "--expect-previous", first.Crease[:7])
	reject("import", src, "--expect-previous", strings.Repeat("0", 64))
	imported := bridgeRun(t, repo, "import", src, "--expect-previous", first.Crease)
	if imported.Commits != 1 || imported.Crease == first.Crease {
		t.Fatalf("expected one new commit: %+v", imported)
	}
	reject("import", src, "--ref", "HEAD^", "--expect-previous", imported.Crease)
	runLocalCLI(t, repo, "switch", "git/import")
	put(t, repo, "file", "Crease edit")
	runLocalCLI(t, repo, "commit", "-m", "message without trailing newline")
	tip := runLocalCLI(t, repo, "rev-parse", "HEAD")
	reject("export", src, "-b", "main", "--expect-previous", imported.Git)
	fresh := bridgeRun(t, repo, "export", src, "-b", "new-review")
	if fresh.Commits != 1 || bridgeGit(t, src, "rev-parse", "new-review^") != imported.Git {
		t.Fatalf("fresh review branch lost Git ancestry: %+v", fresh)
	}
	bridgeGit(t, src, "branch", "review")
	reject("export", src, "-b", "review")
	reject("export", src, "-b", "review", "--expect-previous", first.Git)
	reject("export", src, "-b", "review", "--ref", "HEAD^", "--expect-previous", first.Git)
	exported := bridgeRun(t, repo, "export", src, "-b", "review", "--expect-previous", imported.Git)
	if exported.Commits != 1 || exported.Crease != tip || bridgeGit(t, src, "rev-parse", "review^") != imported.Git {
		t.Fatalf("lost Git ancestry: %+v", exported)
	}
	if bridgeGit(t, src, "rev-parse", "main") != imported.Git || get(t, src, "file") != "second" {
		t.Fatal("changed Git checkout")
	}
	reject("export", src, "-b", "review", "--ref", "HEAD^", "--expect-previous", exported.Git)
	if bridgeGit(t, src, "rev-parse", "review") != exported.Git {
		t.Fatal("non-fast-forward changed Git branch")
	}
	back := bridgeRun(t, repo, "import", src, "--ref", "review", "-b", "back")
	if back.Crease != tip {
		t.Fatalf("lost native metadata: %+v", back)
	}
	bridgeGit(t, src, "fsck", "--strict")
}

func TestGitBridgeRejectsUnsupportedHistory(t *testing.T) {
	root := t.TempDir()
	src, repo := filepath.Join(root, "src"), filepath.Join(root, "crease")
	bridgeGit(t, root, "init", "-q", "-b", "main", src)
	runLocalCLI(t, root, "init", repo)
	put(t, src, "target", "contents")
	bridgeGit(t, src, "add", "target")
	blob := bridgeGit(t, src, "rev-parse", ":target")
	bridgeGit(t, src, "update-index", "--add", "--cacheinfo", "120000,"+blob+",link")
	bridgeGit(t, src, "commit", "-m", "unsupported")
	bridgeGit(t, src, "rm", "--cached", "link")
	bridgeGit(t, src, "commit", "-m", "valid tip")
	before := runLocalCLI(t, repo, "branch", "--json")
	if _, err := tryLocalCLI(t, repo, "git", "import", src); err == nil || !strings.Contains(err.Error(), "120000") {
		t.Fatalf("symlink history: %v", err)
	}
	if runLocalCLI(t, repo, "branch", "--json") != before || runLocalCLI(t, repo, "reflog", "--json") != `{"entries":[]}` {
		t.Fatal("published invalid history")
	}
	must(t, os.Mkdir(filepath.Join(src, "child"), 0755))
	if _, err := tryLocalCLI(t, repo, "git", "import", filepath.Join(src, "child")); err == nil || !strings.Contains(err.Error(), "root") {
		t.Fatalf("discovered wrong repo: %v", err)
	}
}
