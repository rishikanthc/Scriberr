package accounts

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"sync"
	"testing"

	"scriberr/internal/db"
)

func TestAccountLifecycle(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	d, err := db.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s, err := New(d)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := s.Bootstrap(ctx, "Admin", "long-test-password")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Bootstrap(ctx, "second", "long-test-password"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err = s.Create(ctx, admin.ID, "ADMIN", "long-test-password", "user"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	u, err := s.Create(ctx, admin.ID, "alice", "long-test-password", "user")
	if err != nil {
		t.Fatal(err)
	}
	login := func(username, password string) string {
		t.Helper()
		token, _, err := s.Login(ctx, username, password)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	invalid := func(token string) {
		t.Helper()
		if _, err := s.Authenticate(ctx, token); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("session survived: %v", err)
		}
	}
	token := login("ALICE", "long-test-password")
	raw, _ := base64.RawURLEncoding.DecodeString(token)
	digest := sha256.Sum256(raw)
	var count int
	if err = d.QueryRow("SELECT count(*) FROM sessions WHERE token_hash=?", digest[:]).Scan(&count); err != nil || count != 1 {
		t.Fatalf("raw-token digest %d %v", count, err)
	}
	if err = s.Logout(ctx, token); err != nil {
		t.Fatal(err)
	}
	invalid(token)
	token = login("alice", "long-test-password")
	if _, err = d.Exec("UPDATE sessions SET expires_at=0"); err != nil {
		t.Fatal(err)
	}
	invalid(token)
	token = login("alice", "long-test-password")
	disabled := true
	if _, err = s.Update(ctx, admin.ID, u.ID, Patch{Disabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	invalid(token)
	if _, _, err = s.Login(ctx, "alice", "long-test-password"); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
	disabled = false
	if _, err = s.Update(ctx, admin.ID, u.ID, Patch{Disabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	token = login("alice", "long-test-password")
	if err = s.ChangePassword(ctx, u.ID, "wrong", "new-test-password"); !errors.Is(err, ErrUnauthorized) {
		t.Fatal(err)
	}
	if err = s.ChangePassword(ctx, u.ID, "long-test-password", "new-test-password"); err != nil {
		t.Fatal(err)
	}
	invalid(token)
	token = login("alice", "new-test-password")
	if err = s.ResetPassword(ctx, admin.ID, u.ID, "reset-test-password"); err != nil {
		t.Fatal(err)
	}
	invalid(token)
	token = login("alice", "reset-test-password")
	role := "admin"
	if _, err = s.Update(ctx, admin.ID, u.ID, Patch{Role: &role}); err != nil {
		t.Fatal(err)
	}
	invalid(token)
	// Separate connections exercise SQLite's IMMEDIATE transaction lock, not just Go's pool.
	d2, err := db.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	s2, err := New(d2)
	if err != nil {
		t.Fatal(err)
	}
	role = "user"
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for i, x := range []User{admin, u} {
		wg.Add(1)
		go func(i int, x User) {
			defer wg.Done()
			svc := s
			if i == 1 {
				svc = s2
			}
			_, err := svc.Update(ctx, x.ID, x.ID, Patch{Role: &role})
			results <- err
		}(i, x)
	}
	wg.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		} else if !errors.Is(err, ErrLastAdmin) {
			t.Fatal(err)
		}
	}
	if successes != 1 {
		t.Fatalf("demotions succeeded: %d", successes)
	}
}
