//go:build sqlcipher

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEncryptedDatabase(t *testing.T) {
	ctx := context.Background()
	cfg := Config{DataDir: t.TempDir(), DBEncryption: "required", DBKey: testDatabaseKey}
	db, err := openDatabase(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := &Store{db: db}
	if err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}

	const marker = "matrixprivatefixturemarker"
	index := func(event, body string) {
		t.Helper()
		err := store.Index(ctx, &Message{EventID: event, RoomID: "!one:example.test",
			Sender: "@alex:example.test", SenderName: "Łukasz", TS: 42, Kind: "text", Body: body})
		if err != nil {
			t.Fatal(err)
		}
	}
	index("$first", "Zażółć "+marker)
	store.SaveActivity(ctx, "!one:example.test", &activity{TS: 42, Preview: marker})
	if _, err := db.Exec(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetKV(ctx, "test_device", "DEVICE-"+marker); err != nil {
		t.Fatal(err)
	}
	index("$second", marker+" napisany w WAL")

	// Force another connection while the first remains checked out.
	first, err := db.RawDB.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	var value string
	if err := db.RawDB.QueryRowContext(ctx, "SELECT value FROM mcp_kv WHERE key = 'test_device'").Scan(&value); err != nil || value != "DEVICE-"+marker {
		t.Fatalf("second connection returned %q, %v", value, err)
	}

	for _, suffix := range []string{"", "-wal"} {
		data, err := os.ReadFile(filepath.Join(cfg.DataDir, "matrix-mcp.db"+suffix))
		if err != nil {
			t.Fatal(err)
		}
		if len(data) == 0 || bytes.Contains(data, []byte(marker)) || bytes.HasPrefix(data, []byte("SQLite format 3\x00")) {
			t.Fatalf("invalid encrypted file matrix-mcp.db%s", suffix)
		}
	}
	_ = first.Close()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = openDatabase(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store = &Store{db: db}
	hits, err := store.Search(ctx, SearchQuery{Text: "zazolc lukasz", Limit: 5})
	if err != nil || len(hits) != 1 || hits[0].EventID != "$first" || !strings.Contains(hits[0].Body, marker) {
		t.Fatalf("encrypted FTS after reopening: hits=%+v err=%v", hits, err)
	}
	hits, err = store.Search(ctx, SearchQuery{Text: marker, Limit: 5})
	if err != nil || len(hits) != 2 {
		t.Fatalf("search for entries written before and after the checkpoint: hits=%+v err=%v", hits, err)
	}
	rooms, err := store.LoadActivity(ctx)
	if got := rooms["!one:example.test"]; err != nil || got == nil || got.Preview != marker {
		t.Fatalf("activity after reopening: %+v, %v", got, err)
	}
	_ = db.Close()

	cfg.DBKey = strings.Repeat("f", 64)
	assertDatabaseOpenFails(t, cfg, "check DATABASE_KEY")
	cfg.DBKey = ""
	assertDatabaseOpenFails(t, cfg, "DATABASE_KEY is required")
	cfg.DBEncryption = ""
	assertDatabaseOpenFails(t, cfg, "")
}

func TestEncryptedDatabaseRejectsPlaintext(t *testing.T) {
	ctx := context.Background()
	cfg := Config{DataDir: t.TempDir()}
	db, err := openDatabase(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	store := &Store{db: db}
	if err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	cfg.DBKey = testDatabaseKey
	assertDatabaseOpenFails(t, cfg, "migrate a plaintext database first")
	cfg.DBKey = ""
	db, err = openDatabase(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := (&Store{db: db}).GetKV(ctx, "schema_version"); err != nil {
		t.Fatal(err)
	}
}

func assertDatabaseOpenFails(t *testing.T, cfg Config, wantError string) {
	t.Helper()
	db, err := openDatabase(context.Background(), cfg)
	if db != nil {
		_ = db.Close()
	}
	if err == nil || !strings.Contains(err.Error(), wantError) {
		t.Fatalf("opening database = %v, want error containing %q", err, wantError)
	}
	if cfg.DBKey != "" && strings.Contains(err.Error(), cfg.DBKey) {
		t.Fatal("database error disclosed key")
	}
}
