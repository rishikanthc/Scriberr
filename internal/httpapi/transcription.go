package httpapi

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"scriberr/internal/inference"
	"scriberr/internal/library"
	"scriberr/internal/profiles"
	"scriberr/internal/transcription"
)

type Features struct {
	Library  *library.Service
	Profiles *profiles.Service
	Runs     *transcription.Service
	Runtime  *inference.Manager
	Ready    func(context.Context) error
}

func (s *Server) featureRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/openapi.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(openAPI)
	})
	mux.HandleFunc("GET /health/live", func(w http.ResponseWriter, r *http.Request) { jsonResponse(w, 200, map[string]string{"status": "ok"}) })
	mux.HandleFunc("GET /health/ready", func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.Features != nil && s.cfg.Features.Ready != nil {
			ctx, cancel := context.WithTimeout(r.Context(), time.Second)
			defer cancel()
			if s.cfg.Features.Ready(ctx) != nil {
				fail(w, 503, "not_ready", "core storage unavailable")
				return
			}
		}
		jsonResponse(w, 200, map[string]string{"status": "ready"})
	})
	if s.cfg.Features == nil {
		return
	}
	mux.Handle("GET /api/v1/transcription-models", s.auth(http.HandlerFunc(s.models)))
	mux.Handle("GET /api/v1/transcription-profiles", s.auth(http.HandlerFunc(s.profileList)))
	mux.Handle("POST /api/v1/transcription-profiles", s.auth(http.HandlerFunc(s.profileSave)))
	mux.Handle("GET /api/v1/transcription-profiles/{id}", s.auth(http.HandlerFunc(s.profileGet)))
	mux.Handle("PATCH /api/v1/transcription-profiles/{id}", s.auth(http.HandlerFunc(s.profileSave)))
	mux.Handle("DELETE /api/v1/transcription-profiles/{id}", s.auth(http.HandlerFunc(s.profileDelete)))
	mux.Handle("GET /api/v1/me/preferences", s.auth(http.HandlerFunc(s.preferencesGet)))
	mux.Handle("PUT /api/v1/me/preferences", s.auth(http.HandlerFunc(s.preferencesPut)))
	mux.Handle("POST /api/v1/media/{id}/transcriptions", s.auth(http.HandlerFunc(s.runCreate)))
	mux.Handle("GET /api/v1/media/{id}/transcriptions", s.auth(http.HandlerFunc(s.runList)))
	mux.Handle("GET /api/v1/transcriptions/{id}", s.auth(http.HandlerFunc(s.runGet)))
	mux.Handle("POST /api/v1/transcriptions/{id}/cancel", s.auth(http.HandlerFunc(s.runCancel)))
	mux.Handle("POST /api/v1/transcriptions/{id}/retry", s.auth(http.HandlerFunc(s.runRetry)))
	mux.Handle("GET /api/v1/transcriptions/{id}/transcript", s.auth(http.HandlerFunc(s.transcript)))
	mux.Handle("GET /api/v1/transcriptions/{id}/words", s.auth(http.HandlerFunc(s.words)))
	mux.Handle("GET /api/v1/admin/inference", s.admin(http.HandlerFunc(s.inferenceStatus)))
	mux.Handle("PUT /api/v1/admin/inference/dispatch", s.admin(http.HandlerFunc(s.dispatch)))
	mux.Handle("POST /api/v1/admin/inference/models/{id}/{action}", s.admin(http.HandlerFunc(s.control)))
	mux.Handle("GET /api/v1/admin/inference/operations/{id}", s.admin(http.HandlerFunc(s.operation)))
}
func (s *Server) models(w http.ResponseWriter, r *http.Request) {
	f := s.cfg.Features
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	observed, e := f.Runtime.Backend.Models(ctx)
	items := []map[string]any{}
	for _, m := range f.Runtime.Catalog.Models {
		var loaded *bool
		for _, o := range observed {
			if o.ID == m.ID {
				v := o.Loaded
				loaded = &v
			}
		}
		items = append(items, map[string]any{"id": m.ID, "family": m.Family, "mode": m.Mode, "loaded": loaded, "available": e == nil && loaded != nil, "input_sample_rate": 16000, "input_channels": 1, "word_timestamps": true, "language_selection": m.Family == "nemotron_asr", "chunking": m.Family == "parakeet_tdt" && m.Mode == "offline"})
	}
	jsonResponse(w, 200, map[string]any{"items": items})
}
func (s *Server) profileList(w http.ResponseWriter, r *http.Request) {
	n, ok := pageLimit(w, r)
	if !ok {
		return
	}
	items, next, err := s.cfg.Features.Profiles.List(r.Context(), current(r).ID, r.URL.Query().Get("cursor"), n)
	if err != nil {
		respondError(w, err)
		return
	}
	jsonResponse(w, 200, map[string]any{"items": items, "next_cursor": next})
}
func (s *Server) profileSave(w http.ResponseWriter, r *http.Request) {
	var b profiles.Input
	if !decode(w, r, &b) {
		return
	}
	p, err := s.cfg.Features.Profiles.Save(r.Context(), current(r).ID, r.PathValue("id"), b)
	if err != nil {
		respondError(w, err)
		return
	}
	code := 200
	if r.Method == "POST" {
		code = 201
		w.Header().Set("Location", "/api/v1/transcription-profiles/"+p.ID)
	}
	jsonResponse(w, code, p)
}
func (s *Server) profileGet(w http.ResponseWriter, r *http.Request) {
	p, err := s.cfg.Features.Profiles.Get(r.Context(), current(r).ID, r.PathValue("id"))
	if err != nil {
		respondError(w, err)
		return
	}
	jsonResponse(w, 200, p)
}
func (s *Server) profileDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.cfg.Features.Profiles.Delete(r.Context(), current(r).ID, r.PathValue("id")); err != nil {
		respondError(w, err)
		return
	}
	w.WriteHeader(204)
}
func (s *Server) preferencesGet(w http.ResponseWriter, r *http.Request) {
	p, err := s.cfg.Features.Profiles.Preferences(r.Context(), current(r).ID)
	if err != nil {
		respondError(w, err)
		return
	}
	jsonResponse(w, 200, p)
}
func (s *Server) preferencesPut(w http.ResponseWriter, r *http.Request) {
	var b profiles.Preferences
	if !decode(w, r, &b) {
		return
	}
	if err := s.cfg.Features.Profiles.SetPreferences(r.Context(), current(r).ID, b); err != nil {
		respondError(w, err)
		return
	}
	jsonResponse(w, 200, b)
}
func (s *Server) runCreate(w http.ResponseWriter, r *http.Request) {
	var b struct {
		ProfileID string `json:"profile_id"`
	}
	if !decode(w, r, &b) {
		return
	}
	run, err := s.cfg.Features.Runs.Create(r.Context(), current(r).ID, r.PathValue("id"), b.ProfileID, "", r.Header.Get("Idempotency-Key"))
	if err != nil {
		respondError(w, err)
		return
	}
	w.Header().Set("Location", "/api/v1/transcriptions/"+run.ID)
	jsonResponse(w, 202, run)
}
func (s *Server) runList(w http.ResponseWriter, r *http.Request) {
	n, ok := pageLimit(w, r)
	if !ok {
		return
	}
	items, next, err := s.cfg.Features.Runs.List(r.Context(), current(r).ID, r.PathValue("id"), r.URL.Query().Get("cursor"), n)
	if err != nil {
		respondError(w, err)
		return
	}
	jsonResponse(w, 200, map[string]any{"items": items, "next_cursor": next})
}
func (s *Server) runGet(w http.ResponseWriter, r *http.Request) {
	run, err := s.cfg.Features.Runs.Get(r.Context(), current(r).ID, r.PathValue("id"))
	if err != nil {
		respondError(w, err)
		return
	}
	jsonResponse(w, 200, run)
}
func (s *Server) runCancel(w http.ResponseWriter, r *http.Request) {
	run, err := s.cfg.Features.Runs.Cancel(r.Context(), current(r).ID, r.PathValue("id"))
	if err != nil {
		respondError(w, err)
		return
	}
	code := 202
	if run.Status == "cancelled" {
		code = 200
	}
	jsonResponse(w, code, run)
}
func (s *Server) runRetry(w http.ResponseWriter, r *http.Request) {
	run, err := s.cfg.Features.Runs.Create(r.Context(), current(r).ID, "", "", r.PathValue("id"), r.Header.Get("Idempotency-Key"))
	if err != nil {
		respondError(w, err)
		return
	}
	w.Header().Set("Location", "/api/v1/transcriptions/"+run.ID)
	jsonResponse(w, 202, run)
}
func (s *Server) transcript(w http.ResponseWriter, r *http.Request) {
	result, err := s.cfg.Features.Runs.Transcript(r.Context(), current(r).ID, r.PathValue("id"))
	if err != nil {
		respondError(w, err)
		return
	}
	jsonResponse(w, 200, result)
}
func (s *Server) words(w http.ResponseWriter, r *http.Request) {
	n, ok := pageLimit(w, r)
	if !ok {
		return
	}
	after := 0
	var err error
	if raw := r.URL.Query().Get("cursor"); raw != "" {
		after, err = strconv.Atoi(raw)
		if err != nil {
			respondError(w, inference.ErrInvalid)
			return
		}
	}
	items, next, err := s.cfg.Features.Runs.Words(r.Context(), current(r).ID, r.PathValue("id"), after, n)
	if err != nil {
		respondError(w, err)
		return
	}
	jsonResponse(w, 200, map[string]any{"items": items, "next_cursor": next})
}
func (s *Server) inferenceStatus(w http.ResponseWriter, r *http.Request) {
	state, err := s.cfg.Features.Runtime.Status(r.Context())
	if err != nil {
		respondError(w, err)
		return
	}
	jsonResponse(w, 200, state)
}
func (s *Server) dispatch(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Paused      bool `json:"paused"`
		Acknowledge bool `json:"acknowledge_uncertain"`
	}
	if !decode(w, r, &b) {
		return
	}
	if err := s.cfg.Features.Runtime.Dispatch(r.Context(), current(r).ID, b.Paused, b.Acknowledge); err != nil {
		respondError(w, err)
		return
	}
	w.WriteHeader(204)
}
func (s *Server) control(w http.ResponseWriter, r *http.Request) {
	op, err := s.cfg.Features.Runtime.Control(r.Context(), current(r).ID, r.PathValue("action"), r.PathValue("id"))
	if err != nil {
		respondError(w, err)
		return
	}
	w.Header().Set("Location", "/api/v1/admin/inference/operations/"+op.ID)
	jsonResponse(w, 202, op)
}
func (s *Server) operation(w http.ResponseWriter, r *http.Request) {
	op, err := s.cfg.Features.Runtime.Operation(r.Context(), r.PathValue("id"))
	if err != nil {
		respondError(w, err)
		return
	}
	jsonResponse(w, 200, op)
}
