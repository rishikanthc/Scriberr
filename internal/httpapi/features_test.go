package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"scriberr/internal/accounts"
	"scriberr/internal/testkit"
)

func TestFeatureHTTPWorkflow(t *testing.T) {
	e := testkit.New(t, &testkit.Fake{})
	a, err := accounts.New(e.DB)
	if err != nil {
		t.Fatal(err)
	}
	h, err := New(a, e.Media, Config{Origin: "https://test.local", MaxUploadBytes: 1 << 20, Features: &Features{Library: e.Library, Profiles: e.Profiles, Runs: e.Runs, Runtime: e.Runtime, Ready: e.DB.PingContext}})
	if err != nil {
		t.Fatal(err)
	}
	owner, other, admin := e.Cookie(t, e.Owner), e.Cookie(t, e.Other), e.Cookie(t, e.Admin)
	req := func(method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Scriberr-Request", "1")
		r.Header.Set("Origin", "https://test.local")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		assertDocumentedResponse(t, method, path, w)
		return w
	}
	w := req("POST", "/api/v1/transcription-profiles", `{"name":"Meeting","model_id":"parakeet-tdt","options":{"word_timestamps":true}}`, owner)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body)
	}
	var p struct {
		ID string `json:"id"`
	}
	json.Unmarshal(w.Body.Bytes(), &p)
	w = req("PUT", "/api/v1/me/preferences", `{"auto_transcribe":true,"default_profile_id":"`+p.ID+`"}`, owner)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	buf := new(bytes.Buffer)
	mw := multipart.NewWriter(buf)
	part, _ := mw.CreateFormFile("file", "meeting.wav")
	part.Write(testkit.WAV())
	mw.Close()
	r := httptest.NewRequest("POST", "/api/v1/media", buf)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r.Header.Set("X-Scriberr-Request", "1")
	r.AddCookie(owner)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body)
	}
	var upload struct {
		ID  string `json:"id"`
		Run string `json:"transcription_run_id"`
	}
	json.Unmarshal(w.Body.Bytes(), &upload)
	if upload.Run == "" {
		t.Fatal("no auto run")
	}
	for _, cookie := range []*http.Cookie{other, admin} {
		for _, path := range []string{"/api/v1/transcription-profiles/" + p.ID, "/api/v1/transcriptions/" + upload.Run, "/api/v1/transcriptions/" + upload.Run + "/transcript", "/api/v1/transcriptions/" + upload.Run + "/words", "/api/v1/media/" + upload.ID + "/transcriptions"} {
			if w = req("GET", path, "", cookie); w.Code != 404 {
				t.Fatal(path, w.Code, w.Body)
			}
		}
	}
	if w = req("DELETE", "/api/v1/media/"+upload.ID, "", owner); w.Code != 409 {
		t.Fatal(w.Code, w.Body)
	}
	if err = e.Worker.Step(e.Ctx); err != nil {
		t.Fatal(err)
	}
	w = req("GET", "/api/v1/transcriptions/"+upload.Run+"/transcript", "", owner)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Test transcript") {
		t.Fatal(w.Code, w.Body)
	}
	for _, path := range []string{"/health/live", "/health/ready"} {
		if w = req("GET", path, "", nil); w.Code != 200 {
			t.Fatal(path, w.Code)
		}
	}
	w = req("GET", "/api/v1/admin/inference", "", owner)
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
	w = req("GET", "/api/v1/admin/inference", "", admin)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	w = req("GET", "/api/v1/transcription-models", "", owner)
	if w.Code != 200 || strings.Contains(w.Body.String(), "registration") {
		t.Fatal(w.Code, w.Body)
	}
}
func TestPanicAndLogRedaction(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(old)
	h := diagnostics(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("secret-value") }))
	r := httptest.NewRequest("GET", "/private?token=secret-value", nil)
	r.Header.Set("Authorization", "Bearer secret-value")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 500 || w.Header().Get("X-Request-ID") == "" {
		t.Fatal(w.Code, w.Header())
	}
	b, _ := io.ReadAll(w.Result().Body)
	if strings.Contains(logs.String(), "secret-value") || strings.Contains(string(b), "secret-value") {
		t.Fatal("secret leaked")
	}
}
