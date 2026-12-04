package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path/filepath"

	"github.com/mattn/go-sqlite3"
	"go.mau.fi/util/dbutil"
	_ "go.mau.fi/util/dbutil/litestream"
)

func validateDatabaseKey(mode, key, pickleKey string) error {
	switch mode {
	case "":
	case "required":
		if key == "" {
			return errors.New("DATABASE_KEY is required when DATABASE_ENCRYPTION=required")
		}
	default:
		return errors.New("DATABASE_ENCRYPTION must be empty or required")
	}
	if key == "" {
		return nil
	}
	if len(key) != 64 {
		return errors.New("DATABASE_KEY must contain exactly 64 hexadecimal characters")
	}
	if _, err := hex.DecodeString(key); err != nil {
		return errors.New("DATABASE_KEY must contain exactly 64 hexadecimal characters")
	}
	if key == pickleKey {
		return errors.New("DATABASE_KEY and PICKLE_KEY must be different")
	}
	return nil
}

func openDatabase(ctx context.Context, cfg Config) (*dbutil.Database, error) {
	if err := validateDatabaseKey(cfg.DBEncryption, cfg.DBKey, cfg.PickleKey); err != nil {
		return nil, err
	}
	path, err := filepath.Abs(filepath.Join(cfg.DataDir, "matrix-mcp.db"))
	if err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: "_txlock=immediate"}
	var db *dbutil.Database
	if cfg.DBKey == "" {
		db, err = dbutil.NewWithDialect(dsn.String(), "sqlite3-fk-wal")
	} else {
		if err := checkSQLCipherSupport(ctx); err != nil {
			return nil, err
		}
		// SQLCipher applies the URI key in sqlite3_open_v2, before go-sqlite3
		// issues its first schema-reading pragma. ConnectHook alone is too late.
		query := dsn.Query()
		query.Set("key", "x'"+cfg.DBKey+"'")
		dsn.RawQuery = query.Encode()
		raw := sql.OpenDB(&cipherConnector{
			dsn:    dsn.String(),
			driver: &sqlite3.SQLiteDriver{ConnectHook: checkCipherConnection},
		})
		db, err = dbutil.NewWithDB(raw, "sqlite3")
		if err != nil {
			_ = raw.Close()
		}
	}
	if err != nil {
		return nil, err
	}
	// Force opening and key validation before crypto upgrades or login.
	var count int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM sqlite_schema").Scan(&count); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

var errNoSQLCipher = errors.New("database encryption requires a SQLCipher-backed build with an active key")

func checkSQLCipherSupport(ctx context.Context) error {
	// Probe the build before passing the real file to the driver. Plain SQLite
	// accepts unknown URI parameters and could otherwise open an unkeyed file.
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		return err
	}
	defer db.Close()
	var version string
	err = db.QueryRowContext(ctx, "PRAGMA cipher_version").Scan(&version)
	if errors.Is(err, sql.ErrNoRows) || err == nil && version == "" {
		return errNoSQLCipher
	}
	if err != nil {
		return err
	}
	var fts5 bool
	if err := db.QueryRowContext(ctx, "SELECT sqlite_compileoption_used('ENABLE_FTS5')").Scan(&fts5); err != nil {
		return err
	}
	if !fts5 {
		return errors.New("SQLCipher was built without SQLite FTS5 support")
	}
	return nil
}

type cipherConnector struct {
	dsn    string
	driver *sqlite3.SQLiteDriver
}

func (c *cipherConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.driver.Open(c.dsn)
	if err == nil || errors.Is(err, errNoSQLCipher) {
		return conn, err
	}
	// The driver receives a secret-bearing URI. Report a safe error even
	// if the driver or library were to include the URI in its error text.
	var sqliteErr sqlite3.Error
	if errors.As(err, &sqliteErr) {
		if sqliteErr.Code == sqlite3.ErrNotADB || sqliteErr.Code == sqlite3.ErrCorrupt {
			return nil, errors.New("cannot read encrypted database: check DATABASE_KEY or migrate a plaintext database first")
		}
		return nil, fmt.Errorf("cannot open encrypted database (SQLite error %d)", sqliteErr.ExtendedCode)
	}
	return nil, errors.New("cannot open encrypted database")
}

func (c *cipherConnector) Driver() driver.Driver {
	return c.driver
}

func checkCipherConnection(conn *sqlite3.SQLiteConn) error {
	// cipher_provider yields a row only when this connection is keyed.
	provider, err := conn.Query("PRAGMA cipher_provider", nil)
	if err != nil {
		return err
	}
	var row [1]driver.Value
	err = provider.Next(row[:])
	_ = provider.Close()
	if errors.Is(err, io.EOF) || err == nil && (row[0] == nil || row[0] == "") {
		return errNoSQLCipher
	}
	if err != nil {
		return err
	}
	for _, pragma := range []string{
		"PRAGMA foreign_keys = ON",
		"PRAGMA journal_mode = WAL",
		"PRAGMA temp_store = MEMORY",
	} {
		if _, err := conn.Exec(pragma, nil); err != nil {
			return err
		}
	}
	return nil
}
