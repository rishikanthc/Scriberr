// Package transcription owns durable runs, normalized results and their lifecycle.
package transcription

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"scriberr/internal/inference"
	"scriberr/internal/profiles"
)

type Config struct {
	PerUser     int
	Global      int
	MaxQueueAge time.Duration
	Timeout     time.Duration
}
type Service struct {
	DB       *sql.DB
	Profiles *profiles.Service
	Catalog  inference.Catalog
	Config   Config
}
type Run struct {
	ID         string          `json:"id"`
	MediaID    string          `json:"media_id"`
	ProfileID  *string         `json:"profile_id"`
	Snapshot   profiles.Plan   `json:"snapshot"`
	Trigger    string          `json:"trigger"`
	RetryOf    *string         `json:"retry_of"`
	Status     string          `json:"status"`
	Phase      string          `json:"phase"`
	CreatedAt  int64           `json:"created_at"`
	StartedAt  *int64          `json:"started_at,omitempty"`
	FinishedAt *int64          `json:"finished_at,omitempty"`
	ErrorCode  string          `json:"error_code,omitempty"`
	Provenance json.RawMessage `json:"provenance"`
	Token      string          `json:"-"`
}

func New(d *sql.DB, p *profiles.Service, c inference.Catalog, cfg Config) *Service {
	return &Service{d, p, c, cfg}
}

const runCols = "r.id,r.media_id,r.profile_id,r.snapshot,r.trigger,r.retry_of,r.status,r.phase,r.created_at,r.started_at,r.finished_at,r.error_code,r.provenance,r.execution_token"

type scanner interface{ Scan(...any) error }

func scan(row scanner) (Run, error) {
	var r Run
	var snapshot, provenance string
	err := row.Scan(&r.ID, &r.MediaID, &r.ProfileID, &snapshot, &r.Trigger, &r.RetryOf, &r.Status, &r.Phase, &r.CreatedAt, &r.StartedAt, &r.FinishedAt, &r.ErrorCode, &provenance, &r.Token)
	if errors.Is(err, sql.ErrNoRows) {
		return r, inference.ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal([]byte(snapshot), &r.Snapshot)
		r.Provenance = json.RawMessage(provenance)
	}
	return r, err
}
func (s *Service) Get(ctx context.Context, owner, id string) (Run, error) {
	return scan(s.DB.QueryRowContext(ctx, "SELECT "+runCols+" FROM transcription_runs r JOIN media m ON m.id=r.media_id WHERE r.id=? AND m.owner_id=? AND m.state='ready'", id, owner))
}
func (s *Service) owned(ctx context.Context, tx *sql.Tx, owner, id string) error {
	var n int
	err := tx.QueryRowContext(ctx, "SELECT 1 FROM media m JOIN users u ON u.id=m.owner_id WHERE m.id=? AND m.owner_id=? AND m.state='ready' AND u.disabled_at IS NULL", id, owner).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return inference.ErrNotFound
	}
	return err
}

// EnqueueTx is used by library publication in the same transaction as media readiness.
func (s *Service) EnqueueTx(ctx context.Context, tx *sql.Tx, owner, mediaID string, plan profiles.Plan, trigger string, retry *string, allowFailed bool) (string, error) {
	if err := s.owned(ctx, tx, owner, mediaID); err != nil {
		return "", err
	}
	var total, personal int
	if err := tx.QueryRowContext(ctx, "SELECT count(*),COALESCE(sum(m.owner_id=?),0) FROM transcription_runs r JOIN media m ON m.id=r.media_id WHERE r.status IN ('queued','running','cancelling')", owner).Scan(&total, &personal); err != nil {
		return "", err
	}
	status, code := "queued", ""
	if total >= s.Config.Global || personal >= s.Config.PerUser {
		if !allowFailed {
			return "", inference.ErrQuota
		}
		status, code = "failed", "queue_limit_exceeded"
	}
	if _, err := s.Catalog.ValidateOptions(plan.ModelID, plan.Options); err != nil {
		if !allowFailed {
			return "", inference.ErrInvalid
		}
		status, code = "failed", "model_disallowed"
	}
	var profileID *string
	var existing string
	err := tx.QueryRowContext(ctx, "SELECT id FROM transcription_profiles WHERE id=? AND owner_id=?", plan.ProfileID, owner).Scan(&existing)
	if err == nil {
		profileID = &existing
	} else if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	id := uuid.NewString()
	snapshot, _ := json.Marshal(plan)
	var finished *int64
	if status == "failed" {
		now := time.Now().Unix()
		finished = &now
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO transcription_runs(id,media_id,profile_id,snapshot,trigger,retry_of,status,error_code,finished_at) VALUES(?,?,?,?,?,?,?,?,?)", id, mediaID, profileID, string(snapshot), trigger, retry, status, code, finished)
	return id, err
}
func (s *Service) Create(ctx context.Context, owner, mediaID, profileID, retryID, key string) (Run, error) {
	if len(key) > 128 {
		return Run{}, inference.ErrInvalid
	}
	operation := "create:" + mediaID
	payload := profileID
	if retryID != "" {
		operation = "retry:" + retryID
		payload = retryID
	}
	digest := sha256.Sum256([]byte(payload))
	fingerprint := hex.EncodeToString(digest[:])
	// Check replay before resolving a mutable/deleted profile, then recheck under the insertion lock.
	if key != "" {
		var runID, fp string
		err := s.DB.QueryRowContext(ctx, "SELECT run_id,fingerprint FROM idempotency_keys WHERE actor_id=? AND operation=? AND key=? AND expires_at>?", owner, operation, key, time.Now().Unix()).Scan(&runID, &fp)
		if err == nil {
			if fp != fingerprint {
				return Run{}, inference.ErrConflict
			}
			return s.Get(ctx, owner, runID)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return Run{}, err
		}
	}
	var plan *profiles.Plan
	var err error
	trigger := "manual"
	var retry *string
	if retryID != "" {
		old, e := s.Get(ctx, owner, retryID)
		if e != nil {
			return Run{}, e
		}
		if old.Status != "failed" && old.Status != "cancelled" {
			return Run{}, inference.ErrConflict
		}
		mediaID = old.MediaID
		plan = &old.Snapshot
		trigger = "retry"
		retry = &retryID
	} else {
		plan, err = s.Profiles.Resolve(ctx, owner, "profile", profileID)
		if err != nil {
			return Run{}, err
		}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Run{}, err
	}
	defer tx.Rollback()
	if key != "" {
		if _, err = tx.ExecContext(ctx, "DELETE FROM idempotency_keys WHERE expires_at<=?", time.Now().Unix()); err != nil {
			return Run{}, err
		}
		var id, fp string
		e := tx.QueryRowContext(ctx, "SELECT run_id,fingerprint FROM idempotency_keys WHERE actor_id=? AND operation=? AND key=?", owner, operation, key).Scan(&id, &fp)
		if e == nil {
			if fp != fingerprint {
				return Run{}, inference.ErrConflict
			}
			tx.Rollback()
			return s.Get(ctx, owner, id)
		}
		if !errors.Is(e, sql.ErrNoRows) {
			return Run{}, e
		}
	}
	id, err := s.EnqueueTx(ctx, tx, owner, mediaID, *plan, trigger, retry, false)
	if err != nil {
		return Run{}, err
	}
	if key != "" {
		if _, err = tx.ExecContext(ctx, "INSERT INTO idempotency_keys(actor_id,operation,key,fingerprint,run_id,expires_at) VALUES(?,?,?,?,?,?)", owner, operation, key, fingerprint, id, time.Now().Add(24*time.Hour).Unix()); err != nil {
			return Run{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return Run{}, err
	}
	return s.Get(ctx, owner, id)
}
func (s *Service) Cancel(ctx context.Context, owner, id string) (Run, error) {
	res, err := s.DB.ExecContext(ctx, "UPDATE transcription_runs SET status=CASE WHEN status='queued' THEN 'cancelled' ELSE 'cancelling' END,cancel_requested_at=unixepoch(),finished_at=CASE WHEN status='queued' THEN unixepoch() ELSE NULL END WHERE id=? AND status IN ('queued','running') AND media_id IN(SELECT id FROM media WHERE owner_id=? AND state='ready')", id, owner)
	if err != nil {
		return Run{}, err
	}
	n, _ := res.RowsAffected()
	r, err := s.Get(ctx, owner, id)
	if err != nil {
		return r, err
	}
	if n == 0 && r.Status != "cancelled" && r.Status != "cancelling" {
		return r, inference.ErrConflict
	}
	return r, nil
}
func (s *Service) List(ctx context.Context, owner, mediaID, cursor string, limit int) ([]Run, string, error) {
	if limit < 1 || limit > 100 {
		return nil, "", inference.ErrInvalid
	}
	var count int
	if err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM media WHERE id=? AND owner_id=? AND state='ready'", mediaID, owner).Scan(&count); err != nil {
		return nil, "", err
	}
	if count == 0 {
		return nil, "", inference.ErrNotFound
	}
	q := "SELECT " + runCols + " FROM transcription_runs r WHERE media_id=?"
	args := []any{mediaID}
	if cursor != "" {
		var c struct {
			Time int64
			ID   string
		}
		b, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || json.Unmarshal(b, &c) != nil {
			return nil, "", inference.ErrInvalid
		}
		q += " AND (created_at,id)<(?,?)"
		args = append(args, c.Time, c.ID)
	}
	q += " ORDER BY created_at DESC,id DESC LIMIT ?"
	args = append(args, limit+1)
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	items := []Run{}
	for rows.Next() {
		r, e := scan(rows)
		if e != nil {
			return nil, "", e
		}
		items = append(items, r)
	}
	if err = rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(items) > limit {
		items = items[:limit]
		last := items[limit-1]
		b, _ := json.Marshal(struct {
			Time int64
			ID   string
		}{last.CreatedAt, last.ID})
		next = base64.RawURLEncoding.EncodeToString(b)
	}
	return items, next, nil
}
func (s *Service) Transcript(ctx context.Context, owner, id string) (inference.Result, error) {
	r, err := s.Get(ctx, owner, id)
	if err != nil {
		return inference.Result{}, err
	}
	if r.Status != "succeeded" {
		return inference.Result{}, inference.ErrConflict
	}
	var result inference.Result
	err = s.DB.QueryRowContext(ctx, "SELECT text,language,duration_ms FROM transcripts WHERE run_id=?", id).Scan(&result.Text, &result.Language, &result.DurationMS)
	return result, err
}
func (s *Service) Words(ctx context.Context, owner, id string, after, limit int) ([]inference.Word, *int, error) {
	r, err := s.Get(ctx, owner, id)
	if err != nil {
		return nil, nil, err
	}
	if r.Status != "succeeded" {
		return nil, nil, inference.ErrConflict
	}
	if after < 0 || limit < 1 || limit > 100 {
		return nil, nil, inference.ErrInvalid
	}
	rows, err := s.DB.QueryContext(ctx, "SELECT word,start_ms,end_ms,confidence FROM transcript_words WHERE run_id=? AND ordinal>=? ORDER BY ordinal LIMIT ?", id, after, limit+1)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	words := []inference.Word{}
	for rows.Next() {
		var w inference.Word
		if err = rows.Scan(&w.Word, &w.StartMS, &w.EndMS, &w.Confidence); err != nil {
			return nil, nil, err
		}
		words = append(words, w)
	}
	if err = rows.Err(); err != nil {
		return nil, nil, err
	}
	var next *int
	if len(words) > limit {
		words = words[:limit]
		n := after + limit
		next = &n
	}
	return words, next, nil
}
