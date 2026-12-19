package metadata

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestOpenPragmasAdditiveSchemaAndReopen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested dir", "東京")
	dbPath := filepath.Join(dir, "state.db")

	const schemaV1 = `CREATE TABLE IF NOT EXISTS items (id TEXT PRIMARY KEY, value TEXT NOT NULL);`
	db, err := Open(dbPath, schemaV1)
	if err != nil {
		t.Fatalf("Open(v1): %v", err)
	}

	var mode string
	if err := db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if strings.ToLower(mode) != "wal" {
		t.Fatalf("journal_mode = %q, want wal", mode)
	}
	var syncMode int
	if err := db.QueryRow(`PRAGMA synchronous`).Scan(&syncMode); err != nil {
		t.Fatal(err)
	}
	if syncMode != 2 {
		t.Fatalf("synchronous = %d, want 2 (FULL)", syncMode)
	}
	var fk int
	if err := db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil {
		t.Fatal(err)
	}
	if fk != 1 {
		t.Fatalf("foreign_keys = %d, want 1", fk)
	}

	if _, err := db.Exec(`INSERT INTO items VALUES ('k1', 'v1')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	if runtime.GOOS != "windows" {
		st, err := os.Stat(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0600 {
			t.Fatalf("db mode = %04o, want 0600", st.Mode().Perm())
		}
	}

	// Reopening with the same schema must reuse recorded schema_definitions and preserve data.
	db, err = Open(dbPath, schemaV1)
	if err != nil {
		t.Fatalf("reopen same schema: %v", err)
	}
	var got string
	if err := db.QueryRow(`SELECT value FROM items WHERE id='k1'`).Scan(&got); err != nil || got != "v1" {
		t.Fatalf("value = %q, err = %v", got, err)
	}
	var defCount int
	if err := db.QueryRow(`SELECT count(*) FROM schema_definitions`).Scan(&defCount); err != nil || defCount != 1 {
		t.Fatalf("schema_definitions count = %d, err = %v", defCount, err)
	}
	db.Close()

	// Additive schema change installs cleanly and records the new schema hash.
	const schemaV2 = schemaV1 + "\nCREATE TABLE IF NOT EXISTS extra (k TEXT PRIMARY KEY);"
	db, err = Open(dbPath, schemaV2)
	if err != nil {
		t.Fatalf("reopen additive schema: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO extra VALUES ('e1')`); err != nil {
		t.Fatalf("extra table missing: %v", err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM schema_definitions`).Scan(&defCount); err != nil || defCount != 2 {
		t.Fatalf("schema_definitions count = %d, want 2 (err=%v)", defCount, err)
	}
}

func TestOpenRejectsUnsupportedSchemaVersionAndBadSQL(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "state.db")
	db, err := Open(dbPath, `CREATE TABLE IF NOT EXISTS t (id INTEGER PRIMARY KEY);`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE schema_version SET version = 99`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	if _, err := Open(dbPath, `CREATE TABLE IF NOT EXISTS t (id INTEGER PRIMARY KEY);`); err == nil || !strings.Contains(err.Error(), "unsupported database version 99") {
		t.Fatalf("expected unsupported database version error, got %v", err)
	}

	badPath := filepath.Join(t.TempDir(), "bad.db")
	if _, err := Open(badPath, `NOT VALID SQL STATEMENT`); err == nil {
		t.Fatal("expected SQL error for invalid schema")
	}
}
