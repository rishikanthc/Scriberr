// Package httpapi adapts HTTP requests to the account and media services.
package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"scriberr/internal/accounts"
	"scriberr/internal/inference"
	"scriberr/internal/media"
)

const cookieName = "scriberr_session"

type Config struct {
	Features       *Features
	Origin         string
	MaxUploadBytes int64
	Development    bool
}
type Server struct {
	uploadSlots chan struct{}
	accounts    *accounts.Service
	media       *media.Service
	cfg         Config
	secure      bool
	authSlots   chan struct{}
	attemptsMu  sync.Mutex
	attempts    map[string]attempt
}
type attempt struct {
	count int
	since time.Time
}
type actorKey struct{}

func New(a *accounts.Service, m *media.Service, c Config) (http.Handler, error) {
	u, err := url.Parse(c.Origin)
	if err != nil || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("origin must be an exact scheme://host[:port]")
	}
	loopback := u.Hostname() == "localhost"
	if ip := net.ParseIP(u.Hostname()); ip != nil {
		loopback = ip.IsLoopback()
	}
	if u.Scheme != "https" && !(c.Development && loopback && u.Scheme == "http") {
		return nil, errors.New("HTTPS required except explicit loopback development")
	}
	if c.MaxUploadBytes <= 0 || c.MaxUploadBytes > 1<<40 {
		return nil, errors.New("upload limit must be between 1 byte and 1 TiB")
	}
	s := &Server{accounts: a, media: m, cfg: c, secure: u.Scheme == "https", authSlots: make(chan struct{}, 4), uploadSlots: make(chan struct{}, 2), attempts: map[string]attempt{}}
	mux := http.NewServeMux()
	s.featureRoutes(mux)
	mux.HandleFunc("POST /api/v1/session", s.login)
	mux.Handle("GET /api/v1/session", s.auth(http.HandlerFunc(s.session)))
	mux.Handle("DELETE /api/v1/session", s.auth(http.HandlerFunc(s.logout)))
	mux.Handle("PUT /api/v1/me/password", s.auth(http.HandlerFunc(s.changePassword)))
	mux.Handle("GET /api/v1/admin/users", s.admin(http.HandlerFunc(s.users)))
	mux.Handle("POST /api/v1/admin/users", s.admin(http.HandlerFunc(s.createUser)))
	mux.Handle("PATCH /api/v1/admin/users/{id}", s.admin(http.HandlerFunc(s.updateUser)))
	mux.Handle("PUT /api/v1/admin/users/{id}/password", s.admin(http.HandlerFunc(s.resetPassword)))
	mux.Handle("POST /api/v1/media", s.auth(http.HandlerFunc(s.upload)))
	mux.Handle("GET /api/v1/media", s.auth(http.HandlerFunc(s.list)))
	mux.Handle("GET /api/v1/media/{id}", s.auth(http.HandlerFunc(s.get)))
	mux.Handle("PATCH /api/v1/media/{id}", s.auth(http.HandlerFunc(s.rename)))
	mux.Handle("DELETE /api/v1/media/{id}", s.auth(http.HandlerFunc(s.delete)))
	mux.Handle("GET /api/v1/media/{id}/content", s.auth(http.HandlerFunc(s.content)))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { fail(w, 404, "not_found", "endpoint not found") })
	return diagnostics(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "private, no-store")
		if r.Method != "GET" && r.Method != "HEAD" && r.Method != "OPTIONS" {
			if r.Header.Get("X-Scriberr-Request") != "1" || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != c.Origin) || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
				fail(w, 403, "origin_rejected", "same-origin request with X-Scriberr-Request: 1 required")
				return
			}
		}
		mux.ServeHTTP(w, r)
	})), nil
}
func current(r *http.Request) accounts.User { return r.Context().Value(actorKey{}).(accounts.User) }
func actor(r *http.Request) media.Actor     { return media.Actor{ID: current(r).ID} }
func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(cookieName)
		if err != nil {
			respondError(w, accounts.ErrUnauthorized)
			return
		}
		u, err := s.accounts.Authenticate(r.Context(), c.Value)
		if err != nil {
			respondError(w, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), actorKey{}, u)))
	})
}
func (s *Server) admin(next http.Handler) http.Handler {
	return s.auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if current(r).Role != "admin" {
			respondError(w, accounts.ErrForbidden)
			return
		}
		next.ServeHTTP(w, r)
	}))
}
func jsonResponse(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func fail(w http.ResponseWriter, status int, code, message string) {
	jsonResponse(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}
func respondError(w http.ResponseWriter, err error) {
	status, code := 500, "internal_error"
	message := "internal server error"
	var maxErr *http.MaxBytesError
	switch {
	case errors.Is(err, accounts.ErrUnauthorized), errors.Is(err, media.ErrInactive):
		status, code = 401, "unauthorized"
	case errors.Is(err, accounts.ErrForbidden):
		status, code = 403, "forbidden"
	case errors.Is(err, inference.ErrNotFound), errors.Is(err, accounts.ErrNotFound), errors.Is(err, media.ErrNotFound):
		status, code = 404, "not_found"
	case errors.Is(err, inference.ErrInvalid), errors.Is(err, accounts.ErrInvalid), errors.Is(err, media.ErrInvalid):
		status, code = 400, "invalid_input"
	case errors.Is(err, inference.ErrConflict), errors.Is(err, media.ErrActive), errors.Is(err, accounts.ErrConflict), errors.Is(err, accounts.ErrLastAdmin):
		status, code = 409, "conflict"
	case errors.Is(err, media.ErrTooLarge), errors.As(err, &maxErr):
		status, code = 413, "too_large"
	case errors.Is(err, media.ErrUnsupported):
		status, code = 415, "unsupported_media"
	case errors.Is(err, media.ErrCapacity):
		status, code = 507, "insufficient_storage"
	case errors.Is(err, media.ErrStorage):
		status, code = 503, "storage_unavailable"
	case errors.Is(err, inference.ErrCapability):
		status, code = 501, "capability_unavailable"
	case errors.Is(err, inference.ErrQuota):
		status, code = 429, "queue_limit_exceeded"
	case errors.Is(err, inference.ErrUnavailable):
		status, code = 503, "inference_unavailable"
	case errors.Is(err, media.ErrBusy):
		status, code = 503, "busy"
	}
	var upstream *inference.Failure
	if errors.As(err, &upstream) {
		status, code = 502, upstream.Code
	}
	if status != 500 {
		message = http.StatusText(status)
	} else {
		slog.Error("request failed", "error", err)
	}
	fail(w, status, code, message)
}
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	typ, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || typ != "application/json" {
		fail(w, 415, "unsupported_media", "application/json required")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	var raw json.RawMessage
	if err = d.Decode(&raw); err != nil {
		fail(w, 400, "invalid_json", "invalid JSON body or unexpected field")
		return false
	}
	if err = d.Decode(new(any)); err != io.EOF {
		fail(w, 400, "invalid_json", "one JSON object required")
		return false
	}
	if len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '{' {
		fail(w, 400, "invalid_json", "JSON object required")
		return false
	}
	object := json.NewDecoder(bytes.NewReader(raw))
	object.DisallowUnknownFields()
	if err = object.Decode(v); err != nil {
		fail(w, 400, "invalid_json", "invalid JSON body or unexpected field")
		return false
	}
	return true
}
func (s *Server) setCookie(w http.ResponseWriter, value string, clear bool) {
	c := &http.Cookie{Name: cookieName, Value: value, Path: "/", HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteLaxMode, MaxAge: int(accounts.SessionTTL.Seconds()), Expires: time.Now().Add(accounts.SessionTTL)}
	if clear {
		c.MaxAge = -1
		c.Expires = time.Unix(1, 0)
	}
	http.SetCookie(w, c)
}
func (s *Server) hashSlot(w http.ResponseWriter) bool {
	select {
	case s.authSlots <- struct{}{}:
		return true
	default:
		fail(w, 429, "rate_limited", "too many account operations")
		return false
	}
}
func (s *Server) allowLogin(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	s.attemptsMu.Lock()
	defer s.attemptsMu.Unlock()
	now := time.Now()
	for k, a := range s.attempts {
		if now.Sub(a.since) >= time.Minute {
			delete(s.attempts, k)
		}
	}
	a, exists := s.attempts[host]
	if !exists {
		if len(s.attempts) >= 4096 {
			return false
		}
		a.since = now
	}
	a.count++
	s.attempts[host] = a
	return a.count <= 10
}
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if !s.allowLogin(r) {
		w.Header().Set("Retry-After", "60")
		fail(w, 429, "rate_limited", "try again later")
		return
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decode(w, r, &body) {
		return
	}
	if !s.hashSlot(w) {
		return
	}
	defer func() { <-s.authSlots }()
	token, u, err := s.accounts.Login(r.Context(), body.Username, body.Password)
	if err != nil {
		respondError(w, err)
		return
	}
	s.setCookie(w, token, false)
	jsonResponse(w, 200, u)
}
func (s *Server) session(w http.ResponseWriter, r *http.Request) { jsonResponse(w, 200, current(r)) }
func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	c, _ := r.Cookie(cookieName)
	if err := s.accounts.Logout(r.Context(), c.Value); err != nil {
		respondError(w, err)
		return
	}
	s.setCookie(w, "", true)
	w.WriteHeader(204)
}
func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Current string `json:"current_password"`
		New     string `json:"new_password"`
	}
	if !decode(w, r, &b) {
		return
	}
	if !s.hashSlot(w) {
		return
	}
	defer func() { <-s.authSlots }()
	if err := s.accounts.ChangePassword(r.Context(), current(r).ID, b.Current, b.New); err != nil {
		respondError(w, err)
		return
	}
	s.setCookie(w, "", true)
	w.WriteHeader(204)
}
func (s *Server) users(w http.ResponseWriter, r *http.Request) {
	limit, ok := pageLimit(w, r)
	if !ok {
		return
	}
	users, next, err := s.accounts.List(r.Context(), current(r).ID, r.URL.Query().Get("cursor"), limit)
	if err != nil {
		respondError(w, err)
		return
	}
	jsonResponse(w, 200, map[string]any{"items": users, "next_cursor": next})
}
func (s *Server) createUser(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Role     string `json:"role"`
	}
	if !decode(w, r, &b) {
		return
	}
	if b.Role == "" {
		b.Role = "user"
	}
	if !s.hashSlot(w) {
		return
	}
	defer func() { <-s.authSlots }()
	u, err := s.accounts.Create(r.Context(), current(r).ID, b.Username, b.Password, b.Role)
	if err != nil {
		respondError(w, err)
		return
	}
	jsonResponse(w, 201, u)
}
func (s *Server) updateUser(w http.ResponseWriter, r *http.Request) {
	var b accounts.Patch
	if !decode(w, r, &b) {
		return
	}
	u, err := s.accounts.Update(r.Context(), current(r).ID, r.PathValue("id"), b)
	if err != nil {
		respondError(w, err)
		return
	}
	jsonResponse(w, 200, u)
}
func (s *Server) resetPassword(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Password string `json:"password"`
	}
	if !decode(w, r, &b) {
		return
	}
	if !s.hashSlot(w) {
		return
	}
	defer func() { <-s.authSlots }()
	if err := s.accounts.ResetPassword(r.Context(), current(r).ID, r.PathValue("id"), b.Password); err != nil {
		respondError(w, err)
		return
	}
	w.WriteHeader(204)
}
func pageLimit(w http.ResponseWriter, r *http.Request) (int, bool) {
	n := 50
	var err error
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err = strconv.Atoi(raw)
	}
	if err != nil || n < 1 || n > 100 {
		fail(w, 400, "invalid_input", "limit must be 1–100")
		return 0, false
	}
	return n, true
}
func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	n, ok := pageLimit(w, r)
	if !ok {
		return
	}
	p, err := s.media.List(r.Context(), actor(r), r.URL.Query().Get("cursor"), n)
	if err != nil {
		respondError(w, err)
		return
	}
	jsonResponse(w, 200, p)
}
func (s *Server) get(w http.ResponseWriter, r *http.Request) {
	m, err := s.media.Get(r.Context(), actor(r), r.PathValue("id"))
	if err != nil {
		respondError(w, err)
		return
	}
	jsonResponse(w, 200, m)
}
func (s *Server) rename(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Name string `json:"name"`
	}
	if !decode(w, r, &b) {
		return
	}
	m, err := s.media.Rename(r.Context(), actor(r), r.PathValue("id"), b.Name)
	if err != nil {
		respondError(w, err)
		return
	}
	jsonResponse(w, 200, m)
}
func (s *Server) delete(w http.ResponseWriter, r *http.Request) {
	done, err := s.media.Delete(r.Context(), actor(r), r.PathValue("id"))
	if err != nil {
		respondError(w, err)
		return
	}
	if done {
		w.WriteHeader(204)
	} else {
		jsonResponse(w, 202, map[string]string{"status": "cleanup_pending"})
	}
}
func (s *Server) content(w http.ResponseWriter, r *http.Request) {
	m, f, err := s.media.Open(r.Context(), actor(r), r.PathValue("id"))
	if err != nil {
		respondError(w, err)
		return
	}
	defer f.Close()
	name := m.Name
	ext := filepath.Ext(m.OriginalFilename)
	if !strings.EqualFold(filepath.Ext(name), ext) {
		name += ext
	}
	w.Header().Set("Content-Type", m.ContentType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	http.ServeContent(w, r, name, time.Unix(m.CreatedAt, 0), f)
}
