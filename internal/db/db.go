// Package db owns SQLite configuration and embedded schema migrations.
package db

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrations embed.FS

func Open(ctx context.Context, dir string) (*sql.DB, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "scriberr.db")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: abs}
	q := u.Query()
	q.Set("_txlock", "immediate")
	for _, v := range []string{"foreign_keys(1)", "busy_timeout(5000)", "synchronous(FULL)"} {
		q.Add("_pragma", v)
	}
	u.RawQuery = q.Encode()
	d, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	// One persistent connection serializes short writes and makes connection PRAGMAs reliable.
	d.SetMaxOpenConns(1)
	d.SetMaxIdleConns(1)
	var mode string
	if err = d.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&mode); err != nil || mode != "wal" {
		d.Close()
		return nil, fmt.Errorf("enable WAL: mode=%s, error=%v", mode, err)
	}
	if err = migrate(ctx, d); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

func migrate(ctx context.Context, d *sql.DB) error {
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		return err
	}
	type migration struct {
		version int
		name    string
	}
	ordered := make([]migration, 0, len(entries))
	for _, entry := range entries {
		n, err := strconv.Atoi(strings.SplitN(entry.Name(), "_", 2)[0])
		if err != nil {
			return err
		}
		ordered = append(ordered, migration{n, entry.Name()})
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].version < ordered[j].version })
	for i, m := range ordered {
		if m.version != i+1 {
			return fmt.Errorf("migration sequence has a gap or duplicate at %d", m.version)
		}
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err = tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version > len(ordered) {
		return fmt.Errorf("database schema %d is newer than this binary", version)
	}
	if version == 0 {
		var count int
		if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE name NOT LIKE 'sqlite_%'").Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			return fmt.Errorf("refusing nonempty unversioned database; use a fresh data directory")
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	for _, m := range ordered {
		if m.version > version {
			if err = applyMigration(ctx, d, m.name, m.version); err != nil {
				return err
			}
		}
	}
	return nil
}
func applyMigration(ctx context.Context, d *sql.DB, name string, version int) error {
	body, err := migrations.ReadFile("migrations/" + name)
	if err != nil {
		return err
	}
	// _txlock=immediate gives each migration its own BEGIN IMMEDIATE transaction.
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, string(body)); err != nil {
		return fmt.Errorf("migration %s: %w", name, err)
	}
	if _, err = tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version=%d", version)); err != nil {
		return err
	}
	return tx.Commit()
}
