package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"scriberr/internal/accounts"
	"scriberr/internal/db"
	"scriberr/internal/media"
)

func TestHTTPContract(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	d, err := db.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	a, err := accounts.New(d)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := a.Bootstrap(ctx, "admin", "long-test-password")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alice", "bob"} {
		if _, err = a.Create(ctx, admin.ID, name, "long-test-password", "user"); err != nil {
			t.Fatal(err)
		}
	}
	f, err := media.NewFiles(filepath.Join(dir, "objects"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	m := media.New(d, f, 1024, 0)
	h, err := New(a, m, Config{Origin: "https://scriberr.test", MaxUploadBytes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	request := func(method, path string, body io.Reader, contentType string, cookie *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, body)
		r.Header.Set("Origin", "https://scriberr.test")
		r.Header.Set("X-Scriberr-Request", "1")
		if contentType != "" {
			r.Header.Set("Content-Type", contentType)
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	login := func(name string) *http.Cookie {
		t.Helper()
		w := request("POST", "/api/v1/session", strings.NewReader(`{"username":"`+name+`","password":"long-test-password"}`), "application/json", nil)
		if w.Code != 200 {
			t.Fatalf("login %d %s", w.Code, w.Body)
		}
		cookies := w.Result().Cookies()
		if len(cookies) != 1 || !cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].SameSite != http.SameSiteLaxMode || cookies[0].Domain != "" {
			t.Fatalf("cookie %+v", cookies)
		}
		return cookies[0]
	}
	owner, other, administrator := login("alice"), login("bob"), login("admin")
	wav := append([]byte("RIFF\x24\x00\x00\x00WAVEfmt "), make([]byte, 64)...)
	uploadBody := func(filename string, payload []byte, extra bool) (*bytes.Buffer, string) {
		t.Helper()
		buf := new(bytes.Buffer)
		mw := multipart.NewWriter(buf)
		hdr := textproto.MIMEHeader{}
		hdr.Set("Content-Disposition", `form-data; name="file"; filename="`+filename+`"`)
		hdr.Set("Content-Type", "text/html")
		part, err := mw.CreatePart(hdr)
		if err != nil {
			t.Fatal(err)
		}
		part.Write(payload)
		if extra {
			part, _ = mw.CreateFormField("extra")
			part.Write([]byte("bad"))
		}
		mw.Close()
		return buf, mw.FormDataContentType()
	}
	buf, typ := uploadBody("meeting.wav", wav, false)
	w := request("POST", "/api/v1/media", buf, typ, owner)
	if w.Code != 201 {
		t.Fatalf("upload %d %s", w.Code, w.Body)
	}
	var item media.Media
	if err = json.Unmarshal(w.Body.Bytes(), &item); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/media/" + item.ID
	if w.Header().Get("Location") != path || item.ContentType != "audio/wav" {
		t.Fatal(w.Header(), item)
	}
	for _, cookie := range []*http.Cookie{other, administrator} {
		for _, method := range []string{"GET", "PATCH", "DELETE"} {
			w = request(method, path, strings.NewReader(`{"name":"stolen"}`), "application/json", cookie)
			if w.Code != 404 {
				t.Fatalf("foreign %s %d %s", method, w.Code, w.Body)
			}
		}
		w = request("GET", path+"/content", nil, "", cookie)
		if w.Code != 404 {
			t.Fatal(w.Code)
		}
	}
	w = request("PATCH", path, strings.NewReader(`{"name":"Planning"}`), "application/json", owner)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	r := httptest.NewRequest("GET", path+"/content", nil)
	r.AddCookie(owner)
	r.Header.Set("Range", "bytes=0-3")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 206 || w.Body.String() != "RIFF" || w.Header().Get("Content-Disposition") != "attachment; filename=Planning.wav" {
		t.Fatal(w.Code, w.Header(), w.Body)
	}
	w = request("HEAD", path+"/content", nil, "", owner)
	if w.Code != 200 || w.Body.Len() != 0 || w.Header().Get("Content-Length") == "" {
		t.Fatal(w.Code, w.Header(), w.Body)
	}
	for _, tc := range []struct {
		name    string
		payload []byte
		extra   bool
		status  int
	}{{"extra.wav", wav, true, 400}, {"empty.wav", nil, false, 400}, {"big.wav", append(wav, make([]byte, 2000)...), false, 413}, {"fake.mp3", wav, false, 415}, {"../bad.wav", wav, false, 400}} {
		buf, typ := uploadBody(tc.name, tc.payload, tc.extra)
		w = request("POST", "/api/v1/media", buf, typ, owner)
		if w.Code != tc.status {
			t.Fatalf("%s: %d want %d: %s", tc.name, w.Code, tc.status, w.Body)
		}
	}
	buf, typ = uploadBody("truncated.wav", wav, false)
	truncated := buf.Bytes()[:buf.Len()-12]
	w = request("POST", "/api/v1/media", bytes.NewReader(truncated), typ, owner)
	if w.Code != 400 {
		t.Fatal(w.Code, w.Body)
	}
	var count int
	if err = d.QueryRow("SELECT count(*) FROM media").Scan(&count); err != nil || count != 1 {
		t.Fatalf("failed upload leaked: %d %v", count, err)
	}
	w = request("PATCH", path, strings.NewReader(`{"name":"x","owner_id":"bad"}`), "application/json", owner)
	if w.Code != 400 {
		t.Fatal(w.Code, w.Body)
	}
	w = request("GET", "/api/v1/admin/users", nil, "", owner)
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
	w = request("GET", "/api/v1/admin/users?limit=1", nil, "", administrator)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"next_cursor":"admin"`) {
		t.Fatal(w.Code, w.Body)
	}
	// Neither login nor authenticated writes accept a hostile origin or a missing custom header.
	for _, path := range []string{"/api/v1/session", "/api/v1/media"} {
		for _, custom := range []bool{false, true} {
			r := httptest.NewRequest("POST", path, strings.NewReader(`{}`))
			r.Header.Set("Origin", "https://evil.test")
			if custom {
				r.Header.Set("X-Scriberr-Request", "1")
			}
			r.AddCookie(owner)
			w = httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 403 {
				t.Fatal(w.Code)
			}
		}
	}
	r = httptest.NewRequest("POST", "/api/v1/session", strings.NewReader(`{}`))
	r.Header.Set("Origin", "https://scriberr.test")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
	w = request("DELETE", path, nil, "", owner)
	if w.Code != 204 {
		t.Fatal(w.Code, w.Body)
	}
	w = request("DELETE", "/api/v1/session", nil, "", owner)
	if w.Code != 204 {
		t.Fatal(w.Code, w.Body)
	}
	w = request("GET", "/api/v1/session", nil, "", owner)
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
}
func TestOriginConfiguration(t *testing.T) {
	for _, tc := range []struct {
		origin  string
		dev, ok bool
	}{{"http://example.com", true, false}, {"http://localhost:8080", false, false}, {"http://127.0.0.1:8080", true, true}, {"https://example.com/path", false, false}, {"https://example.com", false, true}} {
		_, err := New(nil, nil, Config{Origin: tc.origin, Development: tc.dev, MaxUploadBytes: 1024})
		if (err == nil) != tc.ok {
			t.Fatalf("%+v: %v", tc, err)
		}
	}
}

type pausedReader struct {
	r       io.Reader
	started chan struct{}
	resume  chan struct{}
	once    bool
}

func (r *pausedReader) Read(b []byte) (int, error) {
	if !r.once {
		r.once = true
		close(r.started)
		<-r.resume
	}
	return r.r.Read(b)
}
func TestLoginDuringStreamingUpload(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	a, err := accounts.New(d)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := a.Bootstrap(ctx, "admin", "long-test-password")
	if err != nil {
		t.Fatal(err)
	}
	user, err := a.Create(ctx, admin.ID, "user", "long-test-password", "user")
	if err != nil {
		t.Fatal(err)
	}
	f, err := media.NewFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	m := media.New(d, f, 8<<20, 0)
	// The transfer is held open while a different user authenticates against the same one-connection pool.
	data := append([]byte("RIFF\x24\x00\x00\x00WAVE"), make([]byte, 4<<20)...)
	r := &pausedReader{r: bytes.NewReader(data), started: make(chan struct{}), resume: make(chan struct{})}
	done := make(chan error, 1)
	go func() { _, err := m.Upload(ctx, media.Actor{ID: user.ID}, "large.wav", r); done <- err }()
	<-r.started
	loginDone := make(chan error, 1)
	go func() { _, _, err := a.Login(ctx, "admin", "long-test-password"); loginDone <- err }()
	select {
	case err = <-loginDone:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Error("login blocked by file transfer")
	}
	close(r.resume)
	if err = <-done; err != nil {
		t.Fatal(err)
	}
}
