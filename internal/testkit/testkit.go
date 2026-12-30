// Package testkit provides real-database fixtures for cross-feature acceptance tests.
package testkit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"scriberr/internal/audio"
	"scriberr/internal/db"
	"scriberr/internal/inference"
	"scriberr/internal/library"
	"scriberr/internal/media"
	"scriberr/internal/profiles"
	"scriberr/internal/transcription"
)

type Fake struct {
	Call    func(context.Context, inference.Model, inference.Options, *os.File) (inference.Result, error)
	Manage  func(context.Context, string, inference.Model) error
	Offline bool
}

func (f *Fake) Health(context.Context) (inference.Health, error) {
	if f.Offline {
		return inference.Health{}, inference.ErrUnavailable
	}
	return inference.Health{Status: "ok", Version: "test", Management: true}, nil
}
func (f *Fake) Models(context.Context) ([]inference.Model, error) { return Catalog().Models, nil }
func (f *Fake) Transcribe(ctx context.Context, m inference.Model, o inference.Options, file *os.File) (inference.Result, error) {
	if f.Call != nil {
		return f.Call(ctx, m, o, file)
	}
	return inference.Result{Text: "Test transcript", Words: []inference.Word{{Word: "Test", StartMS: 0, EndMS: 100}}}, nil
}
func (f *Fake) Control(ctx context.Context, kind string, m inference.Model) error {
	if f.Manage != nil {
		return f.Manage(ctx, kind, m)
	}
	return nil
}
func Catalog() inference.Catalog {
	return inference.Catalog{Models: []inference.Model{{ID: "parakeet-tdt", Family: "parakeet_tdt", Mode: "offline", Loaded: true}}}
}

type Env struct {
	DB       *sql.DB
	Media    *media.Service
	Profiles *profiles.Service
	Runs     *transcription.Service
	Library  *library.Service
	Runtime  *inference.Manager
	Worker   *transcription.Worker
	Owner    string
	Other    string
	Admin    string
	Ctx      context.Context
	Dir      string
}

func New(t *testing.T, b inference.Backend) *Env {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	dir := t.TempDir()
	d, err := db.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	files, err := media.NewFiles(filepath.Join(dir, "objects"))
	if err != nil {
		t.Fatal(err)
	}
	m := media.New(d, files, 1<<20, 0)
	p := profiles.New(d, Catalog())
	runs := transcription.New(d, p, Catalog(), transcription.Config{PerUser: 20, Global: 100, MaxQueueAge: 24 * time.Hour, Timeout: time.Minute})
	runtime := inference.NewManager(ctx, d, b, Catalog())
	prep := &audio.Preparer{Root: filepath.Join(dir, "work"), FFmpeg: "ffmpeg", MaxBytes: 1 << 20, Timeout: 10 * time.Second}
	worker := &transcription.Worker{Service: runs, Media: m, Audio: prep, Runtime: runtime}
	if err = worker.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	e := &Env{DB: d, Media: m, Profiles: p, Runs: runs, Library: &library.Service{Media: m, Profiles: p, Runs: runs}, Runtime: runtime, Worker: worker, Ctx: ctx, Dir: dir}
	for i, role := range []string{"user", "user", "admin"} {
		id := uuid.NewString()
		if _, err = d.Exec("INSERT INTO users(id,username,password_hash,role) VALUES(?,?,?,?)", id, id, "unused", role); err != nil {
			t.Fatal(err)
		}
		switch i {
		case 0:
			e.Owner = id
		case 1:
			e.Other = id
		case 2:
			e.Admin = id
		}
	}
	t.Cleanup(func() { cancel(); runtime.Wait(); files.Close(); d.Close() })
	return e
}
func (e *Env) Profile(t *testing.T) profiles.Profile {
	t.Helper()
	p, err := e.Profiles.Save(e.Ctx, e.Owner, "", profiles.Input{Name: uuid.NewString(), ModelID: "parakeet-tdt", Options: inference.Options{WordTimestamps: true}})
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func (e *Env) Upload(t *testing.T) media.Media {
	t.Helper()
	m, err := e.Media.Upload(e.Ctx, media.Actor{ID: e.Owner}, "test.wav", bytes.NewReader(WAV()))
	if err != nil {
		t.Fatal(err)
	}
	return m
}
func (e *Env) Queue(t *testing.T) transcription.Run {
	t.Helper()
	p := e.Profile(t)
	m := e.Upload(t)
	r, err := e.Runs.Create(e.Ctx, e.Owner, m.ID, p.ID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func (e *Env) Cookie(t *testing.T, id string) *http.Cookie {
	t.Helper()
	raw := make([]byte, 32)
	copy(raw, uuid.NewString())
	token := base64.RawURLEncoding.EncodeToString(raw)
	hash := sha256.Sum256(raw)
	if _, err := e.DB.Exec("INSERT INTO sessions(token_hash,user_id,expires_at) VALUES(?,?,?)", hash[:], id, time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: "scriberr_session", Value: token}
}

// WAV is one second of silence, a non-musical decoder fixture.
func WAV() []byte {
	b := make([]byte, 44+32000)
	copy(b, "RIFF")
	binary.LittleEndian.PutUint32(b[4:], uint32(len(b)-8))
	copy(b[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(b[16:], 16)
	binary.LittleEndian.PutUint16(b[20:], 1)
	binary.LittleEndian.PutUint16(b[22:], 1)
	binary.LittleEndian.PutUint32(b[24:], 16000)
	binary.LittleEndian.PutUint32(b[28:], 32000)
	binary.LittleEndian.PutUint16(b[32:], 2)
	binary.LittleEndian.PutUint16(b[34:], 16)
	copy(b[36:], "data")
	binary.LittleEndian.PutUint32(b[40:], 32000)
	return b
}
