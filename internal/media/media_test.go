package media

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"scriberr/internal/db"
)

var wav = append([]byte("RIFF\x24\x00\x00\x00WAVEfmt "), make([]byte, 64)...)

type fixture struct {
	db      *sql.DB
	files   *Files
	service *Service
	dir     string
	owner   Actor
}

func setup(t *testing.T) fixture {
	t.Helper()
	dir := t.TempDir()
	d, err := db.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	f, err := NewFiles(filepath.Join(dir, "objects"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close(); d.Close() })
	owner := Actor{uuid.NewString()}
	if _, err = d.Exec("INSERT INTO users(id,username,password_hash,role) VALUES(?,'owner','unused','user')", owner.ID); err != nil {
		t.Fatal(err)
	}
	return fixture{d, f, New(d, f, 1024, 0), dir, owner}
}
func TestLibraryIsolationPaginationAndFaults(t *testing.T) {
	f := setup(t)
	s := f.service
	ctx := context.Background()
	items := []Media{}
	for i := 0; i < 3; i++ {
		m, err := s.Upload(ctx, f.owner, "same.wav", bytes.NewReader(wav))
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, m)
	}
	if _, err := f.db.Exec("UPDATE media SET created_at=100"); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	cursor := ""
	for {
		p, err := s.List(ctx, f.owner, cursor, 1)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range p.Items {
			if seen[m.ID] {
				t.Fatal("duplicate cursor result")
			}
			seen[m.ID] = true
		}
		cursor = p.NextCursor
		if cursor == "" {
			break
		}
	}
	if len(seen) != 3 {
		t.Fatal(seen)
	}
	for _, role := range []string{"user", "admin"} {
		other := Actor{uuid.NewString()}
		if _, err := f.db.Exec("INSERT INTO users(id,username,password_hash,role) VALUES(?,?,?,?)", other.ID, role, "unused", role); err != nil {
			t.Fatal(err)
		}
		id := items[0].ID
		p, err := s.List(ctx, other, "", 50)
		if err != nil || len(p.Items) != 0 {
			t.Fatalf("foreign list %+v %v", p, err)
		}
		if _, err = s.Get(ctx, other, id); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		if _, err = s.Rename(ctx, other, id, "stolen"); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		if _, _, err = s.Open(ctx, other, id); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		if _, err = s.Delete(ctx, other, id); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
	}
	renamed, err := s.Rename(ctx, f.owner, items[0].ID, "Meeting")
	if err != nil || renamed.Name != "Meeting" {
		t.Fatal(renamed, err)
	}
	_, handle, err := s.Open(ctx, f.owner, items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(handle)
	handle.Close()
	if err != nil || !bytes.Equal(got, wav) {
		t.Fatal("bytes changed", err)
	}
	if err = f.files.Remove(items[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.Open(ctx, f.owner, items[0].ID); !errors.Is(err, ErrStorage) {
		t.Fatal(err)
	}
	if _, err = s.Get(ctx, f.owner, items[0].ID); err != nil {
		t.Fatal("missing file erased metadata", err)
	}
	// A nonempty directory at an object key injects a real unlink failure.
	id := items[1].ID
	k, _ := key(id)
	path := filepath.Join(f.dir, "objects", k)
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(path, "blocked"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	done, err := s.Delete(ctx, f.owner, id)
	if err != nil || done {
		t.Fatalf("expected pending cleanup: %v %v", done, err)
	}
	if _, err = s.Get(ctx, f.owner, id); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err = os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	if err = s.RetryDeletes(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = f.db.QueryRow("SELECT count(*) FROM media WHERE id=?", id).Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}

type callbackReader struct {
	r    io.Reader
	fn   func()
	once bool
}

func (r *callbackReader) Read(p []byte) (int, error) {
	if !r.once {
		r.once = true
		r.fn()
	}
	return r.r.Read(p)
}
func TestUploadFailures(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name, filename string
		data           []byte
		want           error
	}{{"empty", "x.wav", nil, ErrInvalid}, {"size", "x.wav", append(wav, make([]byte, 2000)...), ErrTooLarge}, {"mismatch", "x.mp3", wav, ErrUnsupported}, {"path", "../x.wav", wav, ErrInvalid}, {"control", "x\n.wav", wav, ErrInvalid}, {"utf8", "x\xff.wav", wav, ErrInvalid}} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := f.service.Upload(ctx, f.owner, tc.filename, bytes.NewReader(tc.data)); !errors.Is(err, tc.want) {
				t.Fatalf("%v want %v", err, tc.want)
			}
		})
	}
	reader := &callbackReader{r: bytes.NewReader(wav), fn: func() {
		if _, err := f.db.Exec("UPDATE users SET disabled_at=1 WHERE id=?", f.owner.ID); err != nil {
			t.Fatal(err)
		}
	}}
	if _, err := f.service.Upload(ctx, f.owner, "x.wav", reader); !errors.Is(err, ErrInactive) {
		t.Fatal(err)
	}
	var count int
	if err := f.db.QueryRow("SELECT count(*) FROM media").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
	if _, err := f.files.Open("../../etc/passwd"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	s := New(f.db, f.files, 1024, 1<<60)
	if _, err := s.Upload(ctx, f.owner, "x.wav", bytes.NewReader(wav)); !errors.Is(err, ErrCapacity) {
		t.Fatal(err)
	}
}
func TestContainerDetection(t *testing.T) {
	for _, tc := range []struct {
		name string
		b    []byte
		want string
	}{{"x.wav", wav, "audio/wav"}, {"x.flac", []byte("fLaC\x00"), "audio/flac"}, {"x.ogg", []byte("OggS\x00"), "audio/ogg"}, {"x.mp3", []byte("ID3\x04\x00\x00\x00\x00\x00\x00"), "audio/mpeg"}, {"x.mp3", []byte{0xff, 0xfb, 0x90, 0}, "audio/mpeg"}, {"x.m4a", []byte("\x00\x00\x00\x14ftypM4A \x00\x00\x00\x00isom"), "audio/mp4"}, {"x.webm", []byte{0x1a, 0x45, 0xdf, 0xa3, 0x42, 0x82, 0x84, 'w', 'e', 'b', 'm'}, "video/webm"}} {
		typ, err := detect(tc.name, tc.b)
		if err != nil || typ != tc.want {
			t.Fatalf("%s: %s %v", tc.name, typ, err)
		}
	}
}

// This subprocess exits without defers at the durable crash boundaries.
func TestCrashHelper(t *testing.T) {
	dir := os.Getenv("SCRIBERR_CRASH_DIR")
	if dir == "" {
		return
	}
	stage := os.Getenv("SCRIBERR_CRASH_STAGE")
	ctx := context.Background()
	d, err := db.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	f, err := NewFiles(filepath.Join(dir, "objects"))
	if err != nil {
		t.Fatal(err)
	}
	owner, id := uuid.NewString(), "8ab731dc-b038-4e17-91da-32afcb574910"
	if _, err = d.Exec("INSERT INTO users(id,username,password_hash,role) VALUES(?,'owner','unused','user')", owner); err != nil {
		t.Fatal(err)
	}
	if _, err = d.Exec("INSERT INTO media(id,owner_id,name,original_filename) VALUES(?,?,'x.wav','x.wav')", id, owner); err != nil {
		t.Fatal(err)
	}
	file, err := f.Create(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.Write(wav); err != nil {
		t.Fatal(err)
	}
	if err = file.Sync(); err != nil {
		t.Fatal(err)
	}
	if stage == "streaming" {
		os.Exit(23)
	}
	file.Close()
	if err = f.Commit(id); err != nil {
		t.Fatal(err)
	}
	if stage == "published" {
		os.Exit(23)
	}
	if _, err = d.Exec("UPDATE media SET state='ready',size_bytes=?,content_type='audio/wav'", len(wav)); err != nil {
		t.Fatal(err)
	}
	if stage == "ready" {
		os.Exit(23)
	}
	if _, err = d.Exec("UPDATE media SET state='deleting'"); err != nil {
		t.Fatal(err)
	}
	if stage == "deleting" {
		os.Exit(23)
	}
	if err = f.Remove(id); err != nil {
		t.Fatal(err)
	}
	os.Exit(23)
}
func TestCrashRecovery(t *testing.T) {
	for _, stage := range []string{"streaming", "published", "ready", "deleting", "unlinked"} {
		t.Run(stage, func(t *testing.T) {
			dir := t.TempDir()
			cmd := exec.Command(os.Args[0], "-test.run=^TestCrashHelper$")
			cmd.Env = append(os.Environ(), "SCRIBERR_CRASH_DIR="+dir, "SCRIBERR_CRASH_STAGE="+stage)
			output, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 23 {
				t.Fatalf("helper: %s %v", output, err)
			}
			for i := 0; i < 2; i++ {
				d, err := db.Open(context.Background(), dir)
				if err != nil {
					t.Fatal(err)
				}
				f, err := NewFiles(filepath.Join(dir, "objects"))
				if err != nil {
					t.Fatal(err)
				}
				s := New(d, f, 1024, 0)
				if err = s.Recover(context.Background()); err != nil {
					t.Fatal(err)
				}
				var count int
				if err = d.QueryRow("SELECT count(*) FROM media").Scan(&count); err != nil {
					t.Fatal(err)
				}
				want := 0
				if stage == "ready" {
					want = 1
				}
				if count != want {
					t.Fatalf("%d rows want %d", count, want)
				}
				blobs := 0
				err = filepath.WalkDir(filepath.Join(dir, "objects"), func(path string, e os.DirEntry, err error) error {
					if err != nil {
						return err
					}
					if !e.IsDir() {
						blobs++
						if strings.HasSuffix(path, ".part") {
							t.Error("part survived")
						}
					}
					return nil
				})
				if err != nil || blobs != want {
					t.Fatalf("files=%d want=%d err=%v", blobs, want, err)
				}
				f.Close()
				d.Close()
			}
		})
	}
}

func TestBackupRestore(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	m, err := f.service.Upload(ctx, f.owner, "original.wav", bytes.NewReader(wav))
	if err != nil {
		t.Fatal(err)
	}
	if err = f.files.Close(); err != nil {
		t.Fatal(err)
	}
	if err = f.db.Close(); err != nil {
		t.Fatal(err)
	}
	restored := t.TempDir()
	if err = os.CopyFS(restored, os.DirFS(f.dir)); err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(ctx, restored)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	files, err := NewFiles(filepath.Join(restored, "objects"))
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	s := New(d, files, 1024, 0)
	if err = s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	_, handle, err := s.Open(ctx, f.owner, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()
	got, err := io.ReadAll(handle)
	if err != nil || !bytes.Equal(got, wav) {
		t.Fatal("restored bytes differ", err)
	}
}
