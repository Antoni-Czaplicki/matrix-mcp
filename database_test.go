package main

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testDatabaseKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestDatabaseEncryptionConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, mode, key, pickleKey string
		wantError                  bool
	}{
		{name: "plain"},
		{name: "key opts in", key: testDatabaseKey},
		{name: "required with key", mode: "required", key: testDatabaseKey},
		{name: "missing", mode: "required", wantError: true},
		{name: "invalid mode", mode: "maybe", wantError: true},
		{name: "invalid length", key: "short", wantError: true},
		{name: "invalid hexadecimal", key: strings.Repeat("x", 64), wantError: true},
		{name: "shared pickle key", key: testDatabaseKey, pickleKey: testDatabaseKey, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateDatabaseKey(tc.mode, tc.key, tc.pickleKey)
			if (err != nil) != tc.wantError {
				t.Fatalf("configuration error = %v, want error %v", err, tc.wantError)
			}
			if err != nil && tc.key != "" && strings.Contains(err.Error(), tc.key) {
				t.Fatal("configuration error disclosed key")
			}
		})
	}
}

func TestDatabaseEncryptionRejectsSQLiteWithoutCipher(t *testing.T) {
	ctx := context.Background()
	sqlite, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer sqlite.Close()
	var version string
	err = sqlite.QueryRowContext(ctx, "PRAGMA cipher_version").Scan(&version)
	if err == nil {
		t.Skip("SQLCipher is available in this build")
	}
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	dir := t.TempDir()
	db, err := openDatabase(ctx, Config{DataDir: dir, DBKey: testDatabaseKey})
	if !errors.Is(err, errNoSQLCipher) {
		if db != nil {
			_ = db.Close()
		}
		t.Fatalf("opening without SQLCipher = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "matrix-mcp.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("database should not have been created by plain SQLite: %v", err)
	}
}
