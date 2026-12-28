package accounts

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"time"

	"github.com/google/uuid"
	"modernc.org/sqlite"
)

var (
	ErrInvalid      = errors.New("invalid account input (username: 1–64 letters, digits, dots, underscores or hyphens; password: 12–1024 bytes; role: admin or user)")
	ErrUnauthorized = errors.New("invalid credentials or session")
	ErrForbidden    = errors.New("administrator access required")
	ErrNotFound     = errors.New("user not found")
	ErrConflict     = errors.New("username already exists or bootstrap already completed")
	ErrLastAdmin    = errors.New("cannot disable or demote the last active administrator")
)
var usernamePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

type User struct {
	ID         string `json:"id"`
	Username   string `json:"username"`
	Role       string `json:"role"`
	DisabledAt *int64 `json:"disabled_at"`
	CreatedAt  int64  `json:"created_at"`
}
type Patch struct {
	Username *string `json:"username"`
	Role     *string `json:"role"`
	Disabled *bool   `json:"disabled"`
}
type Service struct {
	db        *sql.DB
	dummyHash string
}

func New(d *sql.DB) (*Service, error) {
	hash, err := hashPassword("dummy-password-for-timing")
	if err != nil {
		return nil, err
	}
	return &Service{db: d, dummyHash: hash}, nil
}

const userCols = "id, username, role, disabled_at, created_at"

type scanner interface{ Scan(...any) error }

func scanUser(row scanner) (User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Username, &u.Role, &u.DisabledAt, &u.CreatedAt)
	return u, err
}
func validRole(role string) bool { return role == "admin" || role == "user" }
func constraint(err error) error {
	var se *sqlite.Error
	if errors.As(err, &se) && se.Code()&255 == 19 {
		return ErrConflict
	}
	return err
}
func requireAdmin(ctx context.Context, tx *sql.Tx, actor string) error {
	var ok int
	err := tx.QueryRowContext(ctx, "SELECT 1 FROM users WHERE id=? AND role='admin' AND disabled_at IS NULL", actor).Scan(&ok)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrForbidden
	}
	return err
}

func (s *Service) Create(ctx context.Context, actor, username, password, role string) (User, error) {
	return s.create(ctx, actor, username, password, role, false)
}
func (s *Service) Bootstrap(ctx context.Context, username, password string) (User, error) {
	return s.create(ctx, "", username, password, "admin", true)
}
func (s *Service) create(ctx context.Context, actor, username, password, role string, bootstrap bool) (User, error) {
	if !usernamePattern.MatchString(username) || !validRole(role) {
		return User{}, ErrInvalid
	}
	hash, err := hashPassword(password)
	if err != nil {
		return User{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback()
	if bootstrap {
		var count int
		if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM users").Scan(&count); err != nil {
			return User{}, err
		}
		if count != 0 {
			return User{}, ErrConflict
		}
	} else if err = requireAdmin(ctx, tx, actor); err != nil {
		return User{}, err
	}
	u, err := scanUser(tx.QueryRowContext(ctx, "INSERT INTO users(id,username,password_hash,role) VALUES(?,?,?,?) RETURNING "+userCols, uuid.NewString(), username, hash, role))
	if err != nil {
		return User{}, constraint(err)
	}
	return u, tx.Commit()
}
func (s *Service) List(ctx context.Context, actor, after string, limit int) ([]User, string, error) {
	if limit < 1 || limit > 100 {
		return nil, "", ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	if err = requireAdmin(ctx, tx, actor); err != nil {
		return nil, "", err
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+userCols+" FROM users WHERE username>? COLLATE NOCASE ORDER BY username LIMIT ?", after, limit+1)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, "", err
		}
		out = append(out, u)
	}
	if err = rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		next = out[limit-1].Username
	}
	return out, next, nil
}
func (s *Service) Update(ctx context.Context, actor, id string, p Patch) (User, error) {
	if (p.Username != nil && !usernamePattern.MatchString(*p.Username)) || (p.Role != nil && !validRole(*p.Role)) {
		return User{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback()
	if err = requireAdmin(ctx, tx, actor); err != nil {
		return User{}, err
	}
	u, err := scanUser(tx.QueryRowContext(ctx, "SELECT "+userCols+" FROM users WHERE id=?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, err
	}
	wasAdmin := u.Role == "admin" && u.DisabledAt == nil
	oldRole := u.Role
	if p.Username != nil {
		u.Username = *p.Username
	}
	if p.Role != nil {
		u.Role = *p.Role
	}
	if p.Disabled != nil {
		if *p.Disabled {
			now := time.Now().Unix()
			u.DisabledAt = &now
		} else {
			u.DisabledAt = nil
		}
	}
	if wasAdmin && (u.Role != "admin" || u.DisabledAt != nil) {
		var count int
		if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM users WHERE role='admin' AND disabled_at IS NULL").Scan(&count); err != nil {
			return User{}, err
		}
		if count <= 1 {
			return User{}, ErrLastAdmin
		}
	}
	if _, err = tx.ExecContext(ctx, "UPDATE users SET username=?,role=?,disabled_at=? WHERE id=?", u.Username, u.Role, u.DisabledAt, id); err != nil {
		return User{}, constraint(err)
	}
	if u.DisabledAt != nil || oldRole != u.Role {
		if _, err = tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id=?", id); err != nil {
			return User{}, err
		}
	}
	return u, tx.Commit()
}
func (s *Service) ChangePassword(ctx context.Context, actor, current, password string) error {
	return s.setPassword(ctx, actor, actor, current, password, false)
}
func (s *Service) ResetPassword(ctx context.Context, actor, id, password string) error {
	return s.setPassword(ctx, actor, id, "", password, true)
}
func (s *Service) setPassword(ctx context.Context, actor, id, current, password string, admin bool) error {
	hash, err := hashPassword(password)
	if err != nil {
		return err
	}
	var old string
	err = s.db.QueryRowContext(ctx, "SELECT password_hash FROM users WHERE id=?", id).Scan(&old)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if !admin && !verifyPassword(old, current) {
		return ErrUnauthorized
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if admin {
		if err = requireAdmin(ctx, tx, actor); err != nil {
			return err
		}
	}
	result, err := tx.ExecContext(ctx, "UPDATE users SET password_hash=? WHERE id=? AND password_hash=?", hash, id, old)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrUnauthorized
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id=?", id); err != nil {
		return err
	}
	return tx.Commit()
}
