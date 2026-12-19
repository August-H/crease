package cli

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"crease/internal/model"
	"crease/internal/objectstore"
	"crease/internal/server"
	"crease/internal/workspace"
	"golang.org/x/crypto/ssh"
)

func runCLIIn(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	full := append([]string{"-C", dir}, args...)
	err := Run(full, strings.NewReader(""), &out, &errOut, "test")
	return out.String(), err
}

func mustCLIIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := runCLIIn(t, dir, args...)
	if err != nil {
		t.Fatalf("%v failed: %v\n%s", args, err, out)
	}
	return out
}

func writeTestFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func packSnapshot(t *testing.T, repo string) map[string]bool {
	t.Helper()
	dir := filepath.Join(repo, ".crease", "objects", "packs")
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return map[string]bool{}
	}
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, en := range entries {
		if strings.HasSuffix(en.Name(), ".pack") {
			out[strings.TrimSuffix(en.Name(), ".pack")] = true
		}
	}
	return out
}

func newPackName(t *testing.T, repo string, before map[string]bool) string {
	t.Helper()
	after := packSnapshot(t, repo)
	var added []string
	for name := range after {
		if !before[name] {
			added = append(added, name)
		}
	}
	if len(added) != 1 {
		t.Fatalf("expected 1 new pack, found %v", added)
	}
	return added[0]
}

func parseFsckCounts(t *testing.T, out string) (verified, deferred int) {
	t.Helper()
	var v, d string
	_, err := fmt.Sscanf(strings.TrimSpace(out), "Verified %s cached objects; %s historical blobs deferred", &v, &d)
	if err != nil {
		t.Fatalf("unexpected fsck output %q: %v", out, err)
	}
	verified, err = strconv.Atoi(v)
	if err != nil {
		t.Fatalf("bad verified count %q: %v", v, err)
	}
	deferred, err = strconv.Atoi(d)
	if err != nil {
		t.Fatalf("bad deferred count %q: %v", d, err)
	}
	return verified, deferred
}

func TestFsckTwoBranchMissingAndCorruptObjects(t *testing.T) {
	repo := t.TempDir()
	t.Setenv("CREASE_AUTHOR", "Tester")
	mustCLIIn(t, repo, "init")
	writeTestFile(t, repo, "base.txt", "base\n")
	mustCLIIn(t, repo, "add", ".")
	mustCLIIn(t, repo, "commit", "-m", "base")
	mainHead := strings.TrimSpace(mustCLIIn(t, repo, "rev-parse", "HEAD"))

	// Create side-only blob, tree, and commit in separate packs so each object
	// class can be independently removed or corrupted.
	w, err := workspace.Find(repo)
	if err != nil {
		t.Fatal(err)
	}
	mainSnap, err := w.Store.Snapshot(mainHead)
	if err != nil {
		t.Fatal(err)
	}

	beforeBlob := packSnapshot(t, repo)
	sideBlobID, err := w.Store.Put(model.Object{Type: "blob", Data: []byte("side-only content\n")})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Store.Flush(); err != nil {
		t.Fatal(err)
	}
	blobPack := newPackName(t, repo, beforeBlob)

	beforeTree := packSnapshot(t, repo)
	sideSnap := objectstore.Snapshot{
		"base.txt": mainSnap["base.txt"],
		"side.txt": {ID: sideBlobID, Mode: "file"},
	}
	sideTreeID, err := w.Store.WriteTree(sideSnap)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Store.Flush(); err != nil {
		t.Fatal(err)
	}
	treePack := newPackName(t, repo, beforeTree)

	beforeCommit := packSnapshot(t, repo)
	sideCommitID, err := w.Store.PutJSON("commit", model.Commit{
		Tree:    sideTreeID,
		Parents: []string{mainHead},
		Author:  "Tester",
		Time:    time.Now().UTC().Format(time.RFC3339Nano),
		Message: "side commit",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Store.Flush(); err != nil {
		t.Fatal(err)
	}
	commitPack := newPackName(t, repo, beforeCommit)

	if _, err := w.DB.Exec(`INSERT INTO branches VALUES ('side', ?)`, sideCommitID); err != nil {
		t.Fatal(err)
	}
	w.Close()

	// Baseline fsck passes with all 6 objects verified across main and side.
	baseline := mustCLIIn(t, repo, "fsck")
	verified, deferred := parseFsckCounts(t, baseline)
	if verified != 6 || deferred != 0 {
		t.Fatalf("baseline fsck = (%d, %d), want (6, 0): %q", verified, deferred, baseline)
	}

	packsDir := filepath.Join(repo, ".crease", "objects", "packs")
	backupDir := t.TempDir()

	movePair := func(pack string) func() {
		t.Helper()
		for _, ext := range []string{".pack", ".idx"} {
			src := filepath.Join(packsDir, pack+ext)
			dst := filepath.Join(backupDir, pack+ext)
			if err := os.Rename(src, dst); err != nil {
				t.Fatal(err)
			}
		}
		return func() {
			t.Helper()
			for _, ext := range []string{".pack", ".idx"} {
				src := filepath.Join(backupDir, pack+ext)
				dst := filepath.Join(packsDir, pack+ext)
				if err := os.Rename(src, dst); err != nil {
					t.Fatal(err)
				}
			}
		}
	}

	corruptPack := func(pack string) func() {
		t.Helper()
		p := filepath.Join(packsDir, pack+".pack")
		orig, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		damaged := append([]byte(nil), orig...)
		damaged[len(damaged)-1] ^= 0xff
		if err := os.WriteFile(p, damaged, 0600); err != nil {
			t.Fatal(err)
		}
		return func() {
			t.Helper()
			if err := os.WriteFile(p, orig, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}

	// 1. Missing side-only commit pack + idx fails with branch & object context; restore passes.
	t.Run("missing side commit", func(t *testing.T) {
		restore := movePair(commitPack)
		defer func() {
			restore()
			mustCLIIn(t, repo, "fsck")
		}()
		_, err := runCLIIn(t, repo, "fsck")
		if err == nil {
			t.Fatal("fsck passed with missing side commit")
		}
		if !strings.Contains(err.Error(), "branch side") || !strings.Contains(err.Error(), sideCommitID) {
			t.Fatalf("missing branch or commit context in error: %v", err)
		}
	})

	// 2. Corrupt side-only commit fails with branch & object context; restore passes.
	t.Run("corrupt side commit", func(t *testing.T) {
		restore := corruptPack(commitPack)
		defer func() {
			restore()
			mustCLIIn(t, repo, "fsck")
		}()
		_, err := runCLIIn(t, repo, "fsck")
		if err == nil {
			t.Fatal("fsck passed with corrupt side commit")
		}
		if !strings.Contains(err.Error(), "branch side") || !strings.Contains(err.Error(), sideCommitID) {
			t.Fatalf("missing branch or commit context in error: %v", err)
		}
	})

	// 3. Missing side-only tree fails with branch & object context (never deferred); restore passes.
	t.Run("missing side tree", func(t *testing.T) {
		restore := movePair(treePack)
		defer func() {
			restore()
			mustCLIIn(t, repo, "fsck")
		}()
		_, err := runCLIIn(t, repo, "fsck")
		if err == nil {
			t.Fatal("fsck passed with missing side tree")
		}
		if !strings.Contains(err.Error(), "branch side") || !strings.Contains(err.Error(), "tree") || !strings.Contains(err.Error(), sideTreeID) {
			t.Fatalf("missing branch or tree context in error: %v", err)
		}
	})

	// 4. Corrupt side-only tree fails with branch & object context; restore passes.
	t.Run("corrupt side tree", func(t *testing.T) {
		restore := corruptPack(treePack)
		defer func() {
			restore()
			mustCLIIn(t, repo, "fsck")
		}()
		_, err := runCLIIn(t, repo, "fsck")
		if err == nil {
			t.Fatal("fsck passed with corrupt side tree")
		}
		if !strings.Contains(err.Error(), "branch side") || !strings.Contains(err.Error(), "tree") || !strings.Contains(err.Error(), sideTreeID) {
			t.Fatalf("missing branch or tree context in error: %v", err)
		}
	})

	// 5. Damaged cached blob fails with branch & blob context; restore passes.
	t.Run("damaged cached blob", func(t *testing.T) {
		restore := corruptPack(blobPack)
		defer func() {
			restore()
			mustCLIIn(t, repo, "fsck")
		}()
		_, err := runCLIIn(t, repo, "fsck")
		if err == nil {
			t.Fatal("fsck passed with damaged cached blob")
		}
		if !strings.Contains(err.Error(), "branch side") || !strings.Contains(err.Error(), "blob") || !strings.Contains(err.Error(), sideBlobID) {
			t.Fatalf("missing branch or blob context in error: %v", err)
		}
	})

	// 6. Missing pack data file for an indexed blob must fail, not be counted as deferred.
	t.Run("missing data file for indexed blob", func(t *testing.T) {
		src := filepath.Join(packsDir, blobPack+".pack")
		dst := filepath.Join(backupDir, blobPack+".pack.only")
		if err := os.Rename(src, dst); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := os.Rename(dst, src); err != nil {
				t.Fatal(err)
			}
			mustCLIIn(t, repo, "fsck")
		}()
		if _, err := runCLIIn(t, repo, "fsck"); err == nil {
			t.Fatal("fsck counted indexed blob with missing pack data as deferred")
		}
	})
}

func TestFsckEmptyRepositoryOffline(t *testing.T) {
	repo := t.TempDir()
	mustCLIIn(t, repo, "init")
	out := mustCLIIn(t, repo, "fsck")
	verified, deferred := parseFsckCounts(t, out)
	if verified != 0 || deferred != 0 {
		t.Fatalf("empty repo fsck = (%d, %d), want (0, 0)", verified, deferred)
	}
}

func TestFsckOrdinaryAndSparseClonesOffline(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CREASE_AUTHOR", "Tester")

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	privFile := filepath.Join(root, "key")
	pubFile := filepath.Join(root, "key.pub")
	knownFile := filepath.Join(root, "known_hosts")
	if err := os.WriteFile(privFile, pem.EncodeToMemory(block), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pubFile, ssh.MarshalAuthorizedKey(sshPub), 0600); err != nil {
		t.Fatal(err)
	}

	s, err := server.Open(filepath.Join(root, "server"), pubFile)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, ln) }()
	stopServer := func() {
		if cancel == nil {
			return
		}
		cancel()
		cancel = nil
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		s.Close()
	}
	defer stopServer()

	url := "ssh://" + ln.Addr().String() + "/demo"
	runNet := func(dir string, args ...string) {
		t.Helper()
		full := append([]string{"-C", dir, "--key", privFile, "--known-hosts", knownFile, "--trust-host"}, args...)
		var out, errOut bytes.Buffer
		if err := Run(full, strings.NewReader(""), &out, &errOut, "test"); err != nil {
			t.Fatalf("%v failed: %v\n%s\n%s", args, err, out.String(), errOut.String())
		}
	}

	source := filepath.Join(root, "source")
	runNet(root, "create", url, source)
	writeTestFile(t, source, "shown/a.txt", "shown v1\n")
	writeTestFile(t, source, "hidden/b.txt", "hidden v1\n")
	mustCLIIn(t, source, "add", ".")
	mustCLIIn(t, source, "commit", "-m", "first")
	writeTestFile(t, source, "shown/a.txt", "shown v2\n")
	writeTestFile(t, source, "hidden/b.txt", "hidden v2\n")
	mustCLIIn(t, source, "commit", "-m", "second")
	runNet(source, "push")
	mustCLIIn(t, source, "switch", "-c", "remote-only")
	writeTestFile(t, source, "shown/remote.txt", "remote branch only\n")
	mustCLIIn(t, source, "add", ".")
	mustCLIIn(t, source, "commit", "-m", "remote branch commit")
	runNet(source, "push")
	mustCLIIn(t, source, "switch", "main")

	ordinary := filepath.Join(root, "ordinary")
	runNet(root, "clone", url, ordinary)

	sparse := filepath.Join(root, "sparse")
	runNet(root, "clone", url, sparse, "--paths", "shown")
	// Add a second local branch on the sparse clone to verify multi-branch sparse fsck.
	mustCLIIn(t, sparse, "switch", "-c", "local-side")
	writeTestFile(t, sparse, "shown/a.txt", "shown side\n")
	mustCLIIn(t, sparse, "commit", "-m", "sparse side")
	mustCLIIn(t, sparse, "switch", "main")

	// Shut down the server completely to guarantee fsck makes zero network calls.
	stopServer()

	ordOut := mustCLIIn(t, ordinary, "fsck")
	ordVerified, ordDeferred := parseFsckCounts(t, ordOut)
	if ordVerified == 0 || ordDeferred != 2 {
		t.Fatalf("ordinary lazy clone fsck = (%d, %d), want (>0, 2): %q", ordVerified, ordDeferred, ordOut)
	}

	sparseOut := mustCLIIn(t, sparse, "fsck")
	sparseVerified, sparseDeferred := parseFsckCounts(t, sparseOut)
	if sparseVerified == 0 || sparseDeferred != 3 {
		t.Fatalf("sparse clone fsck = (%d, %d), want (>0, 3): %q", sparseVerified, sparseDeferred, sparseOut)
	}
}

func TestFsckNeverCountsMissingCommitOrTreeAsDeferred(t *testing.T) {
	repo := t.TempDir()
	t.Setenv("CREASE_AUTHOR", "Tester")
	mustCLIIn(t, repo, "init")
	writeTestFile(t, repo, "a.txt", "hello\n")
	mustCLIIn(t, repo, "add", ".")
	mustCLIIn(t, repo, "commit", "-m", "initial")

	w, err := workspace.Find(repo)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	head, err := w.Head()
	if err != nil {
		t.Fatal(err)
	}
	commit, err := w.Store.Commit(head)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := w.Store.Snapshot(head)
	if err != nil {
		t.Fatal(err)
	}
	blobID := snap["a.txt"].ID

	// Returning os.ErrNotExist for a commit during Verify must fail, never defer.
	_, err = fsckWorkspace(w, func(id string) (model.Object, error) {
		if id == head {
			return model.Object{}, os.ErrNotExist
		}
		return w.Store.Verify(id)
	})
	if err == nil || !strings.Contains(err.Error(), "commit") || !strings.Contains(err.Error(), head) {
		t.Fatalf("missing commit during Verify should fail with commit context, got: %v", err)
	}

	// Returning os.ErrNotExist for a tree during Verify must fail, never defer.
	_, err = fsckWorkspace(w, func(id string) (model.Object, error) {
		if id == commit.Tree {
			return model.Object{}, os.ErrNotExist
		}
		return w.Store.Verify(id)
	})
	if err == nil || !strings.Contains(err.Error(), "tree") || !strings.Contains(err.Error(), commit.Tree) {
		t.Fatalf("missing tree during Verify should fail with tree context, got: %v", err)
	}

	// Returning wrong object type for a blob during Verify must fail.
	_, err = fsckWorkspace(w, func(id string) (model.Object, error) {
		if id == blobID {
			return model.Object{Type: "tree"}, nil
		}
		return w.Store.Verify(id)
	})
	if err == nil || !strings.Contains(err.Error(), "incorrect object type") || !strings.Contains(err.Error(), blobID) {
		t.Fatalf("wrong blob type during Verify should fail, got: %v", err)
	}
}

func TestFsck100BranchesDeduplicatesVerify(t *testing.T) {
	repo := t.TempDir()
	t.Setenv("CREASE_AUTHOR", "Tester")
	mustCLIIn(t, repo, "init")
	writeTestFile(t, repo, "dir/a.txt", "one\n")
	writeTestFile(t, repo, "b.txt", "two\n")
	mustCLIIn(t, repo, "add", ".")
	mustCLIIn(t, repo, "commit", "-m", "first")
	writeTestFile(t, repo, "dir/a.txt", "one edited\n")
	mustCLIIn(t, repo, "commit", "-m", "second")

	singleOut := mustCLIIn(t, repo, "fsck")
	singleVerified, singleDeferred := parseFsckCounts(t, singleOut)
	if singleVerified == 0 || singleDeferred != 0 {
		t.Fatalf("unexpected single-branch fsck counts: %q", singleOut)
	}

	for i := 1; i < 100; i++ {
		mustCLIIn(t, repo, "branch", fmt.Sprintf("b%03d", i))
	}

	manyOut := mustCLIIn(t, repo, "fsck")
	if manyOut != singleOut {
		t.Fatalf("100-branch fsck output %q != single-branch output %q", manyOut, singleOut)
	}

	w, err := workspace.Find(repo)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	calls := map[string]int{}
	res, err := fsckWorkspace(w, func(id string) (model.Object, error) {
		calls[id]++
		return w.Store.Verify(id)
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Verified != singleVerified || res.Deferred != 0 {
		t.Fatalf("100-branch fsckWorkspace = %+v, want verified=%d deferred=0", res, singleVerified)
	}
	if len(calls) != singleVerified {
		t.Fatalf("unique Verify calls = %d, want %d", len(calls), singleVerified)
	}
	for id, count := range calls {
		if count != 1 {
			t.Fatalf("object %s submitted to Verify %d times, want 1", id, count)
		}
	}
}

func TestFsckHelpExplainsScope(t *testing.T) {
	for _, args := range [][]string{{"help", "fsck"}, {"fsck", "--help"}} {
		var out, errOut bytes.Buffer
		if err := Run(args, strings.NewReader(""), &out, &errOut, "test"); err != nil {
			t.Fatalf("%v failed: %v", args, err)
		}
		text := out.String()
		for _, want := range []string{"all local branches", "offline", "deferred"} {
			if !strings.Contains(strings.ToLower(text), want) {
				t.Fatalf("%v output missing %q:\n%s", args, want, text)
			}
		}
	}

	var topOut, topErr bytes.Buffer
	if err := Run([]string{"--help"}, strings.NewReader(""), &topOut, &topErr, "test"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(topOut.String(), "all local branches offline") {
		t.Fatalf("top-level help does not explain fsck scope:\n%s", topOut.String())
	}

	repo := t.TempDir()
	mustCLIIn(t, repo, "init")
	if _, err := runCLIIn(t, repo, "fsck", "extra"); err == nil {
		t.Fatal("fsck accepted unexpected positional argument")
	}
}
