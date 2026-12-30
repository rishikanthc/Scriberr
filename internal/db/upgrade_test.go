package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestUpgradePreservesCore(t *testing.T) {
	dir := t.TempDir()
	d, err := sql.Open("sqlite", filepath.Join(dir, "scriberr.db"))
	if err != nil {
		t.Fatal(err)
	}
	migration, err := migrations.ReadFile("migrations/001_core.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.Exec(string(migration)); err != nil {
		t.Fatal(err)
	}
	if _, err = d.Exec("PRAGMA user_version=1; INSERT INTO users(id,username,password_hash,role) VALUES('old','old','unused','admin')"); err != nil {
		t.Fatal(err)
	}
	d.Close()
	d, err = Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var name string
	if err = d.QueryRow("SELECT username FROM users WHERE id='old'").Scan(&name); err != nil || name != "old" {
		t.Fatal(name, err)
	}
	var v int
	d.QueryRow("PRAGMA user_version").Scan(&v)
	if v != 2 {
		t.Fatal(v)
	}
}
