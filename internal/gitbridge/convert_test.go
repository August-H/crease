package gitbridge

import (
	"crypto/sha1"
	"crypto/sha256"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"crease/internal/model"
	"crease/internal/objectstore"
)

func TestInvalidGitObjects(t *testing.T) {
	g := repository{hash: sha1.New, size: 20}
	for _, entry := range []string{"100644 .crease", "100644 .GIT", "100644 ..", "100644 bad/name", "120000 symlink", "160000 submodule", "100644 CON.txt", "100644 evil\x01", "100644 \xff", "100644 .", "100644 ends."} {
		if _, err := g.parseTree([]byte(entry + "\x00" + strings.Repeat("a", 20))); err == nil {
			t.Errorf("accepted %q", entry)
		}
	}
	id := strings.Repeat("a", 40)
	headers := "tree " + id + "\nauthor Name <me@example.com> 1234 +0000\n"
	for _, data := range []string{headers + "\n", headers + "\ninvalid\x00", headers + "\n\xff", headers + strings.Repeat("parent "+id+"\n", 3) + "\nmerge", headers + "parent bad\n\nbad parent", "tree bad\n\nmessage"} {
		if _, err := g.parseCommit([]byte(data)); err == nil {
			t.Errorf("accepted %q", data)
		}
	}
}

func TestSHA256Bridge(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git unavailable")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "git")
	g := repository{dir: root}
	if _, err := g.run(nil, "init", "--bare", "--object-format=sha256", "--initial-branch=main", dir); err != nil {
		t.Skipf("Git SHA-256 unavailable: %v", err)
	}
	src := objectstore.New(filepath.Join(root, "source"))
	blob, err := src.Put(model.Object{Type: "blob", Data: []byte("file\x00\xfe")})
	if err != nil {
		t.Fatal(err)
	}
	tree, err := src.WriteTree(objectstore.Snapshot{"Ω/sub": {ID: blob, Mode: "exec"}})
	if err != nil {
		t.Fatal(err)
	}
	head, err := src.PutJSON("commit", model.Commit{Tree: tree, Parents: []string{}, Author: "Crease User", Message: "message", Time: "2025-01-01T12:30:02.123456789Z"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := Export(src, head, dir, ExportOptions{Branch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Git) != sha256.Size*2 {
		t.Fatal("wrong Git hash width")
	}
	other := objectstore.New(filepath.Join(root, "other"))
	got, err := Import(other, dir, "main", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if head != got.Crease || !other.Has(blob) {
		t.Fatalf("inconsistent conversion: %+v", got)
	}
}

func TestOversizedBlobAbortsReader(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git unavailable")
	}
	root := t.TempDir()
	g := repository{dir: root}
	if _, err := g.run(nil, "init", "--initial-branch=main"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "large"), make([]byte, model.MaxObject+1), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := g.run(nil, "add", "--", "large"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.run(nil, "-c", "user.email=test@example.org", "-c", "user.name=Test", "commit", "--no-gpg-sign", "-m", "too big"); err != nil {
		t.Fatal(err)
	}
	_, err := Import(objectstore.New(filepath.Join(root, "dst")), root, "HEAD", "", "")
	if err == nil || !strings.Contains(err.Error(), "8 MiB") {
		t.Fatalf("oversize result: %v", err)
	}
}
