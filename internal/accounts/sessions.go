package accounts

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"time"
)

const SessionTTL = 7 * 24 * time.Hour

func (s *Service) Login(ctx context.Context, username, password string) (string, User, error) {
	var id, hash string
	err := s.db.QueryRowContext(ctx, "SELECT id,password_hash FROM users WHERE username=? AND disabled_at IS NULL", username).Scan(&id, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		verifyPassword(s.dummyHash, password)
		return "", User{}, ErrUnauthorized
	}
	if err != nil {
		return "", User{}, err
	}
	if !verifyPassword(hash, password) {
		return "", User{}, ErrUnauthorized
	}
	bytes := make([]byte, 32)
	if _, err = rand.Read(bytes); err != nil {
		return "", User{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(bytes)
	digest := sha256.Sum256(bytes)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", User{}, err
	}
	defer tx.Rollback()
	// Recheck the password and status after the expensive hash so reset/disable cannot race login.
	u, err := scanUser(tx.QueryRowContext(ctx, "SELECT "+userCols+" FROM users WHERE id=? AND password_hash=? AND disabled_at IS NULL", id, hash))
	if errors.Is(err, sql.ErrNoRows) {
		return "", User{}, ErrUnauthorized
	}
	if err != nil {
		return "", User{}, err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at<=?", time.Now().Unix()); err != nil {
		return "", User{}, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO sessions(token_hash,user_id,expires_at) VALUES(?,?,?)", digest[:], id, time.Now().Add(SessionTTL).Unix()); err != nil {
		return "", User{}, err
	}
	return token, u, tx.Commit()
}
func (s *Service) Authenticate(ctx context.Context, token string) (User, error) {
	bytes, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(bytes) != 32 {
		return User{}, ErrUnauthorized
	}
	digest := sha256.Sum256(bytes)
	u, err := scanUser(s.db.QueryRowContext(ctx, "SELECT u.id,u.username,u.role,u.disabled_at,u.created_at FROM users u JOIN sessions s ON s.user_id=u.id WHERE s.token_hash=? AND s.expires_at>? AND u.disabled_at IS NULL", digest[:], time.Now().Unix()))
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrUnauthorized
	}
	return u, err
}
func (s *Service) Logout(ctx context.Context, token string) error {
	bytes, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(bytes) != 32 {
		return nil
	}
	digest := sha256.Sum256(bytes)
	_, err = s.db.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash=?", digest[:])
	return err
}

func (s *Service) Prune(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at<=?", time.Now().Unix())
	return err
}
