// Package media owns private libraries and immutable original files.
package media

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
)

var (
	ErrNotFound    = errors.New("media not found")
	ErrInvalid     = errors.New("invalid media input")
	ErrTooLarge    = errors.New("upload exceeds file size limit")
	ErrUnsupported = errors.New("unsupported container or filename extension")
	ErrStorage     = errors.New("media storage unavailable")
	ErrCapacity    = errors.New("insufficient storage capacity")
	ErrBusy        = errors.New("upload capacity reached; try again later")
	ErrActive      = errors.New("media has active transcription runs")
	ErrInactive    = errors.New("account is no longer active")
)

type Actor struct{ ID string }
type Media struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	OriginalFilename string `json:"original_filename"`
	ContentType      string `json:"content_type"`
	SizeBytes        int64  `json:"size_bytes"`
	CreatedAt        int64  `json:"created_at"`
}
type Cursor struct {
	CreatedAt int64  `json:"created_at"`
	ID        string `json:"id"`
}
type Page struct {
	Items      []Media `json:"items"`
	NextCursor string  `json:"next_cursor,omitempty"`
}
type Service struct {
	db         *sql.DB
	files      *Files
	maxBytes   int64
	reserve    uint64
	slots      chan struct{}
	capacity   sync.Mutex
	reserved   uint64
	retryMu    sync.Mutex
	retryAfter string
}

func New(d *sql.DB, f *Files, maxBytes int64, reserve uint64) *Service {
	return &Service{db: d, files: f, maxBytes: maxBytes, reserve: reserve, slots: make(chan struct{}, 2)}
}

const cols = "id,name,original_filename,content_type,size_bytes,created_at"

type scanner interface{ Scan(...any) error }

func scan(row scanner) (Media, error) {
	var m Media
	err := row.Scan(&m.ID, &m.Name, &m.OriginalFilename, &m.ContentType, &m.SizeBytes, &m.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return m, err
}
func (s *Service) Get(ctx context.Context, a Actor, id string) (Media, error) {
	return scan(s.db.QueryRowContext(ctx, "SELECT "+cols+" FROM media WHERE id=? AND owner_id=? AND state='ready'", id, a.ID))
}
func (s *Service) List(ctx context.Context, a Actor, cursor string, limit int) (Page, error) {
	if limit < 1 || limit > 100 {
		return Page{}, ErrInvalid
	}
	query := "SELECT " + cols + " FROM media WHERE owner_id=? AND state='ready'"
	args := []any{a.ID}
	if cursor != "" {
		var c Cursor
		b, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || json.Unmarshal(b, &c) != nil {
			return Page{}, ErrInvalid
		}
		if _, err = key(c.ID); err != nil {
			return Page{}, ErrInvalid
		}
		query += " AND (created_at,id)<(?,?)"
		args = append(args, c.CreatedAt, c.ID)
	}
	query += " ORDER BY created_at DESC,id DESC LIMIT ?"
	args = append(args, limit+1)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return Page{}, err
	}
	defer rows.Close()
	p := Page{Items: []Media{}}
	for rows.Next() {
		m, err := scan(rows)
		if err != nil {
			return Page{}, err
		}
		p.Items = append(p.Items, m)
	}
	if err = rows.Err(); err != nil {
		return Page{}, err
	}
	if len(p.Items) > limit {
		p.Items = p.Items[:limit]
		last := p.Items[limit-1]
		b, _ := json.Marshal(Cursor{last.CreatedAt, last.ID})
		p.NextCursor = base64.RawURLEncoding.EncodeToString(b)
	}
	return p, nil
}
func (s *Service) Rename(ctx context.Context, a Actor, id, name string) (Media, error) {
	name = strings.TrimSpace(name)
	if !validName(name) {
		return Media{}, ErrInvalid
	}
	return scan(s.db.QueryRowContext(ctx, "UPDATE media SET name=? WHERE id=? AND owner_id=? AND state='ready' RETURNING "+cols, name, id, a.ID))
}
func (s *Service) Open(ctx context.Context, a Actor, id string) (Media, *os.File, error) {
	m, err := s.Get(ctx, a, id)
	if err != nil {
		return Media{}, nil, err
	}
	f, err := s.files.Open(id)
	if err != nil {
		if _, e := s.Get(ctx, a, id); e != nil {
			return Media{}, nil, e
		}
		slog.Error("open media failed", "id", id, "error", err)
		return Media{}, nil, ErrStorage
	}
	info, statErr := f.Stat()
	if statErr != nil || !info.Mode().IsRegular() || info.Size() != m.SizeBytes {
		f.Close()
		slog.Error("media object failed integrity check", "id", id)
		return Media{}, nil, ErrStorage
	}
	return m, f, nil
}

// Upload requires the reader to report all framing errors before EOF; HTTP supplies a validating multipart reader.
func (s *Service) Upload(ctx context.Context, a Actor, filename string, src io.Reader) (Media, error) {
	return s.UploadWith(ctx, a, filename, src, nil)
}

// UploadWith calls publish inside the short readiness transaction, after bytes are durable.
// The callback must use tx only and perform no network or file I/O.
func (s *Service) UploadWith(ctx context.Context, a Actor, filename string, src io.Reader, publish func(context.Context, *sql.Tx, Media) error) (result Media, err error) {
	if !validName(filename) || filename != strings.TrimSpace(filename) {
		return Media{}, ErrInvalid
	}
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		return Media{}, ErrBusy
	}
	s.capacity.Lock()
	available, e := s.files.Available()
	needed := uint64(s.maxBytes) + s.reserve
	if e != nil || available < needed+s.reserved {
		s.capacity.Unlock()
		if e != nil {
			return Media{}, ErrStorage
		}
		return Media{}, ErrCapacity
	}
	s.reserved += uint64(s.maxBytes)
	s.capacity.Unlock()
	defer func() { s.capacity.Lock(); s.reserved -= uint64(s.maxBytes); s.capacity.Unlock() }()
	id := uuid.NewString()
	res, err := s.db.ExecContext(ctx, "INSERT INTO media(id,owner_id,name,original_filename) SELECT ?,id,?,? FROM users WHERE id=? AND disabled_at IS NULL", id, filename, filename, a.ID)
	if err != nil {
		return Media{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Media{}, err
	}
	if n != 1 {
		return Media{}, ErrInactive
	}
	defer func() {
		if err != nil {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			s.cleanup(cleanupCtx, id, "uploading")
			if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
				err = ErrCapacity
			}
		}
	}()
	file, err := s.files.Create(id)
	if err != nil {
		return Media{}, err
	}
	defer file.Close()
	reader := &contextReader{ctx: ctx, r: io.LimitReader(src, s.maxBytes+1)}
	head := make([]byte, 4096)
	nhead, readErr := io.ReadFull(reader, head)
	if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
		return Media{}, readErr
	}
	head = head[:nhead]
	if nhead == 0 {
		return Media{}, ErrInvalid
	}
	if int64(nhead) > s.maxBytes {
		return Media{}, ErrTooLarge
	}
	typ, err := detect(filename, head)
	if err != nil {
		return Media{}, err
	}
	if _, err = file.Write(head); err != nil {
		return Media{}, err
	}
	rest, err := io.CopyBuffer(file, reader, make([]byte, 64*1024))
	if err != nil {
		return Media{}, err
	}
	size := int64(nhead) + rest
	if size > s.maxBytes {
		return Media{}, ErrTooLarge
	}
	if err = file.Sync(); err != nil {
		return Media{}, err
	}
	if err = file.Close(); err != nil {
		return Media{}, err
	}
	if err = s.files.Commit(id); err != nil {
		return Media{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Media{}, err
	}
	defer tx.Rollback()
	res, err = tx.ExecContext(ctx, "UPDATE media SET state='ready',content_type=?,size_bytes=? WHERE id=? AND owner_id=? AND state='uploading' AND EXISTS(SELECT 1 FROM users WHERE id=? AND disabled_at IS NULL)", typ, size, id, a.ID, a.ID)
	if err != nil {
		return Media{}, err
	}
	n, err = res.RowsAffected()
	if err != nil {
		return Media{}, err
	}
	if n != 1 {
		return Media{}, ErrInactive
	}
	if publish != nil {
		m := Media{ID: id, Name: filename, OriginalFilename: filename, ContentType: typ, SizeBytes: size}
		if err = publish(ctx, tx, m); err != nil {
			return Media{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return Media{}, err
	}
	return s.Get(ctx, a, id)
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

// Delete returns false when hidden cleanup is pending and true once fully removed.
func (s *Service) Delete(ctx context.Context, a Actor, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, "UPDATE media SET state='deleting' WHERE id=? AND owner_id=? AND state='ready'", id, a.ID)
	if err != nil {
		if strings.Contains(err.Error(), "media_has_active_runs") {
			return false, ErrActive
		}
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 0 {
		return false, ErrNotFound
	}
	return s.cleanup(ctx, id, "deleting") == nil, nil
}

// cleanup rechecks state first: an uncertain publication must never remove a ready object.
func (s *Service) cleanup(ctx context.Context, id, state string) error {
	var actual string
	err := s.db.QueryRowContext(ctx, "SELECT state FROM media WHERE id=?", id).Scan(&actual)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if actual != state {
		return nil
	}
	if err = s.files.Remove(id); err != nil {
		slog.Error("media cleanup pending", "id", id, "error", err)
		return err
	}
	_, err = s.db.ExecContext(ctx, "DELETE FROM media WHERE id=? AND state=?", id, state)
	return err
}
