package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPortableDataMigrationPreservesJournalAndBackup(t *testing.T) {
	root := t.TempDir()
	portable, home := filepath.Join(root, "portable"), filepath.Join(root, "local", "NextAcc")
	backup := filepath.Join(portable, "data", "backups", "session", "original.dll")
	if err := os.MkdirAll(filepath.Dir(backup), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backup, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := migratePortableData(portable, home); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(home, "data", "backups", "session", "original.dll"))
	if err != nil || string(b) != "original" {
		t.Fatalf("Backup lost: %s %v", b, err)
	}
	if err := migratePortableData(portable, home); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(portable, "data"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := migratePortableData(portable, home); err == nil {
		t.Fatal("Competing data must not merge")
	}
}
