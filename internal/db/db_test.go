package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestMigrationsAndReconnection(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	for i := 0; i < 3; i++ {
		d, err := Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		// Force the configured connection out of the pool; every replacement needs the same PRAGMAs.
		d.SetMaxIdleConns(0)
		for pragma, want := range map[string]int{"foreign_keys": 1, "busy_timeout": 5000, "synchronous": 2, "user_version": 2} {
			var got int
			if err = d.QueryRow("PRAGMA " + pragma).Scan(&got); err != nil || got != want {
				t.Fatalf("%s=%d, err=%v", pragma, got, err)
			}
		}
		var mode string
		if err = d.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
			t.Fatalf("WAL %q %v", mode, err)
		}
		var check string
		if err = d.QueryRow("PRAGMA integrity_check").Scan(&check); err != nil || check != "ok" {
			t.Fatalf("integrity %q %v", check, err)
		}
		d.Close()
	}
}
func TestRefuseLegacyAndFuture(t *testing.T) {
	for _, stmt := range []string{"CREATE TABLE legacy(id INTEGER)", "PRAGMA user_version=99"} {
		t.Run(stmt, func(t *testing.T) {
			dir := t.TempDir()
			d, err := sql.Open("sqlite", filepath.Join(dir, "scriberr.db"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err = d.Exec(stmt); err != nil {
				t.Fatal(err)
			}
			d.Close()
			d, err = Open(context.Background(), dir)
			if err == nil {
				d.Close()
				t.Fatal("accepted incompatible database")
			}
		})
	}
}
