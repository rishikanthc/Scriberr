package main

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestExclusiveDataDirectory(t *testing.T) {
	dir := t.TempDir()
	f, err := os.OpenFile(filepath.Join(dir, ".scriberr.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	defer unix.Flock(int(f.Fd()), unix.LOCK_UN)
	if err = run([]string{"create-admin", "--data-dir", dir, "--password-stdin"}); err == nil {
		t.Fatal("second process accepted locked directory")
	}
	if _, err = os.Stat(filepath.Join(dir, "scriberr.db")); !os.IsNotExist(err) {
		t.Fatal("database touched before acquiring lock", err)
	}
}
