// Package profiles owns private transcription settings and immutable execution plans.
package profiles

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"modernc.org/sqlite"
	"scriberr/internal/inference"
)

type Profile struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Revision  int               `json:"revision"`
	ModelID   string            `json:"model_id"`
	Options   inference.Options `json:"options"`
	CreatedAt int64             `json:"created_at"`
	UpdatedAt int64             `json:"updated_at"`
}
type Input struct {
	Name     string            `json:"name"`
	ModelID  string            `json:"model_id"`
	Options  inference.Options `json:"options"`
	Revision int               `json:"revision,omitempty"`
}
type Preferences struct {
	Auto           bool    `json:"auto_transcribe"`
	DefaultProfile *string `json:"default_profile_id"`
}
type Plan struct {
	ProfileID     string            `json:"profile_id"`
	ProfileName   string            `json:"profile_name"`
	Revision      int               `json:"profile_revision"`
	ModelID       string            `json:"model_id"`
	Family        string            `json:"family"`
	Mode          string            `json:"mode"`
	Options       inference.Options `json:"options"`
	SchemaVersion int               `json:"schema_version"`
}
type Service struct {
	db      *sql.DB
	catalog inference.Catalog
}

func New(d *sql.DB, c inference.Catalog) *Service { return &Service{d, c} }

const cols = "id,name,revision,model_id,options,created_at,updated_at"

type scanner interface{ Scan(...any) error }

func scan(row scanner) (Profile, error) {
	var p Profile
	var raw string
	err := row.Scan(&p.ID, &p.Name, &p.Revision, &p.ModelID, &raw, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return p, inference.ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal([]byte(raw), &p.Options)
	}
	return p, err
}
func conflict(err error) error {
	var se *sqlite.Error
	if errors.As(err, &se) && se.Code()&255 == 19 {
		return inference.ErrConflict
	}
	return err
}
func (s *Service) Get(ctx context.Context, owner, id string) (Profile, error) {
	return scan(s.db.QueryRowContext(ctx, "SELECT "+cols+" FROM transcription_profiles WHERE id=? AND owner_id=?", id, owner))
}
func (s *Service) Save(ctx context.Context, owner, id string, in Input) (Profile, error) {
	in.Name = strings.TrimSpace(in.Name)
	if !utf8.ValidString(in.Name) || utf8.RuneCountInString(in.Name) < 1 || utf8.RuneCountInString(in.Name) > 100 || strings.IndexFunc(in.Name, unicode.IsControl) >= 0 {
		return Profile{}, inference.ErrInvalid
	}
	if _, err := s.catalog.ValidateOptions(in.ModelID, in.Options); err != nil {
		return Profile{}, inference.ErrInvalid
	}
	raw, _ := json.Marshal(in.Options)
	if id == "" {
		p, err := scan(s.db.QueryRowContext(ctx, "INSERT INTO transcription_profiles(id,owner_id,name,model_id,options) VALUES(?,?,?,?,?) RETURNING "+cols, uuid.NewString(), owner, in.Name, in.ModelID, string(raw)))
		return p, conflict(err)
	}
	p, err := scan(s.db.QueryRowContext(ctx, "UPDATE transcription_profiles SET name=?,model_id=?,options=?,revision=revision+1,updated_at=unixepoch() WHERE id=? AND owner_id=? AND revision=? RETURNING "+cols, in.Name, in.ModelID, string(raw), id, owner, in.Revision))
	if errors.Is(err, inference.ErrNotFound) {
		if _, e := s.Get(ctx, owner, id); e != nil {
			return p, e
		}
		return p, inference.ErrConflict
	}
	return p, conflict(err)
}
func (s *Service) Delete(ctx context.Context, owner, id string) error {
	res, err := s.db.ExecContext(ctx, "DELETE FROM transcription_profiles WHERE id=? AND owner_id=?", id, owner)
	if err != nil {
		return conflict(err)
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return inference.ErrNotFound
	}
	return err
}
func (s *Service) List(ctx context.Context, owner, after string, limit int) ([]Profile, string, error) {
	if limit < 1 || limit > 100 {
		return nil, "", inference.ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+cols+" FROM transcription_profiles WHERE owner_id=? AND id>? ORDER BY id LIMIT ?", owner, after, limit+1)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	items := []Profile{}
	for rows.Next() {
		p, e := scan(rows)
		if e != nil {
			return nil, "", e
		}
		items = append(items, p)
	}
	if err = rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(items) > limit {
		items = items[:limit]
		next = items[limit-1].ID
	}
	return items, next, nil
}
func (s *Service) Preferences(ctx context.Context, owner string) (Preferences, error) {
	var p Preferences
	err := s.db.QueryRowContext(ctx, "SELECT auto_transcribe,default_profile_id FROM user_preferences WHERE user_id=?", owner).Scan(&p.Auto, &p.DefaultProfile)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return p, err
}
func (s *Service) SetPreferences(ctx context.Context, owner string, p Preferences) error {
	if p.Auto && p.DefaultProfile == nil {
		return inference.ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if p.DefaultProfile != nil {
		var id string
		if err = tx.QueryRowContext(ctx, "SELECT id FROM transcription_profiles WHERE id=? AND owner_id=?", *p.DefaultProfile, owner).Scan(&id); errors.Is(err, sql.ErrNoRows) {
			return inference.ErrNotFound
		} else if err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO user_preferences(user_id,auto_transcribe,default_profile_id) VALUES(?,?,?) ON CONFLICT(user_id) DO UPDATE SET auto_transcribe=excluded.auto_transcribe,default_profile_id=excluded.default_profile_id", owner, p.Auto, p.DefaultProfile)
	if err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Service) Resolve(ctx context.Context, owner, mode, id string) (*Plan, error) {
	if mode == "" {
		mode = "default"
	}
	if mode != "default" && mode != "skip" && mode != "profile" {
		return nil, inference.ErrInvalid
	}
	if (mode != "profile" && id != "") || (mode == "profile" && id == "") {
		return nil, inference.ErrInvalid
	}
	if mode == "skip" {
		return nil, nil
	}
	if mode == "default" {
		p, err := s.Preferences(ctx, owner)
		if err != nil {
			return nil, err
		}
		if !p.Auto {
			return nil, nil
		}
		id = *p.DefaultProfile
	}
	p, err := s.Get(ctx, owner, id)
	if err != nil {
		return nil, err
	}
	m, err := s.catalog.ValidateOptions(p.ModelID, p.Options)
	if err != nil {
		return nil, err
	}
	return &Plan{p.ID, p.Name, p.Revision, m.ID, m.Family, m.Mode, p.Options, 1}, nil
}
