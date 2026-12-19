package backup

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"crease/internal/model"
	"crease/internal/server"
	"golang.org/x/crypto/ssh"
)

func initTestServer(t *testing.T) (string, string) {
	t.Helper()
	dataDir := filepath.Join(t.TempDir(), "server-data")
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	ownerFile := filepath.Join(t.TempDir(), "owner.pub")
	if err := os.WriteFile(ownerFile, ssh.MarshalAuthorizedKey(sshPub), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := server.Open(dataDir, ownerFile)
	if err != nil {
		t.Fatal(err)
	}
	// Persist a repository object pack and a stray temporary file (which backup must skip).
	store := s.Store("demo")
	id, err := store.Put(model.Object{Type: "blob", Data: []byte("backup payload\n")})
	if err != nil {
		s.Close()
		t.Fatal(err)
	}
	if err := store.Flush(); err != nil {
		s.Close()
		t.Fatal(err)
	}
	stray := filepath.Join(dataDir, "repositories", "demo", "objects", ".write-temp")
	if err := os.WriteFile(stray, []byte("ignore me"), 0600); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()
	return dataDir, id
}

func TestCreateAndRestoreBackupRoundTrip(t *testing.T) {
	dataDir, blobID := initTestServer(t)
	backupDir := filepath.Join(t.TempDir(), "backup-out")

	if err := Create(dataDir, backupDir); err != nil {
		t.Fatalf("Create: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(backupDir, "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if m.Version != 1 || m.Files["server.db"] == "" || m.Files["host_key"] == "" {
		t.Fatalf("incomplete manifest: %+v", m)
	}
	for rel := range m.Files {
		if strings.Contains(rel, ".write-") {
			t.Fatalf("stray temp file included in manifest: %s", rel)
		}
	}

	restoredDir := filepath.Join(t.TempDir(), "restored")
	if err := Restore(backupDir, restoredDir); err != nil {
		t.Fatalf("Restore: %v", err)
	}

	s, err := server.Open(restoredDir, "")
	if err != nil {
		t.Fatalf("open restored server: %v", err)
	}
	defer s.Close()
	obj, err := s.Store("demo").Get(blobID)
	if err != nil {
		t.Fatalf("get restored blob: %v", err)
	}
	if string(obj.Data) != "backup payload\n" {
		t.Fatalf("restored blob = %q", obj.Data)
	}
}

func TestBackupRejectsActiveServerNestedDestinationsAndCorruption(t *testing.T) {
	dataDir, _ := initTestServer(t)

	// Reject output inside the server data directory.
	if err := Create(dataDir, filepath.Join(dataDir, "nested-backup")); err == nil {
		t.Fatal("accepted backup output inside server data directory")
	}

	// Reject output via symlink aliasing inside the server data directory.
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dataDir, alias); err == nil {
		if err := Create(dataDir, filepath.Join(alias, "nested")); err == nil {
			t.Fatal("accepted symlink-aliased backup inside server data directory")
		}
	} else if runtime.GOOS != "windows" {
		t.Fatal(err)
	}

	// Reject backup while server holds its lock.
	s, err := server.Open(dataDir, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := Create(dataDir, filepath.Join(t.TempDir(), "while-running")); err == nil {
		s.Close()
		t.Fatal("allowed backup while server was open")
	}
	s.Close()

	// Reject existing destination directory.
	existing := filepath.Join(t.TempDir(), "exists")
	if err := os.MkdirAll(existing, 0700); err != nil {
		t.Fatal(err)
	}
	if err := Create(dataDir, existing); err == nil {
		t.Fatal("overwrote existing backup destination")
	}

	// Create valid backup, then verify restore rejections.
	backupDir := filepath.Join(t.TempDir(), "backup")
	if err := Create(dataDir, backupDir); err != nil {
		t.Fatal(err)
	}

	// Reject restore destination inside the backup directory.
	if err := Restore(backupDir, filepath.Join(backupDir, "inside")); err == nil {
		t.Fatal("accepted restore destination inside backup directory")
	}

	// Reject corrupted file hash.
	hostKey := filepath.Join(backupDir, "host_key")
	origKey, err := os.ReadFile(hostKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hostKey, append(origKey, 'X'), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Restore(backupDir, filepath.Join(t.TempDir(), "bad-hash")); err == nil || !strings.Contains(err.Error(), "integrity") {
		t.Fatalf("expected integrity error, got %v", err)
	}
	if err := os.WriteFile(hostKey, origKey, 0600); err != nil {
		t.Fatal(err)
	}

	// Reject malformed manifests (bad version, path traversal, bad hash length).
	for name, content := range map[string]string{
		"bad_version": `{"version":2,"files":{"server.db":"` + strings.Repeat("a", 64) + `","host_key":"` + strings.Repeat("b", 64) + `"}}`,
		"traversal":   `{"version":1,"files":{"server.db":"` + strings.Repeat("a", 64) + `","host_key":"` + strings.Repeat("b", 64) + `","../escape":"` + strings.Repeat("c", 64) + `"}}`,
		"short_hash":  `{"version":1,"files":{"server.db":"abc","host_key":"` + strings.Repeat("b", 64) + `"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			badDir := filepath.Join(t.TempDir(), name)
			if err := os.MkdirAll(badDir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(badDir, "manifest.json"), []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			if err := Restore(badDir, filepath.Join(t.TempDir(), "out")); err == nil {
				t.Fatalf("accepted invalid manifest %s", name)
			}
		})
	}
}
