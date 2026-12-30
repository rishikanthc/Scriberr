package httpapi

import (
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"

	"scriberr/internal/media"
)

// singlePart validates the closing multipart boundary before the service can publish.
type singlePart struct {
	part   *multipart.Part
	reader *multipart.Reader
	done   bool
}

func (p *singlePart) Read(b []byte) (int, error) {
	if p.done {
		return 0, io.EOF
	}
	n, err := p.part.Read(b)
	if err == io.EOF {
		p.done = true
		next, e := p.reader.NextPart()
		if next != nil {
			next.Close()
			return n, media.ErrInvalid
		}
		if e != io.EOF {
			return n, media.ErrInvalid
		}
	} else if err != nil {
		var max *http.MaxBytesError
		if !errors.As(err, &max) {
			err = media.ErrInvalid
		}
	}
	return n, err
}
func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	select {
	case s.uploadSlots <- struct{}{}:
		defer func() { <-s.uploadSlots }()
	default:
		respondError(w, media.ErrBusy)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, s.cfg.MaxUploadBytes+64*1024)
	reader, err := r.MultipartReader()
	if err != nil {
		respondError(w, media.ErrInvalid)
		return
	}
	part, err := reader.NextPart()
	if err != nil {
		respondError(w, media.ErrInvalid)
		return
	}
	defer part.Close()
	disposition, params, err := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
	// Inspect the raw filename parameter: Part.FileName would silently strip path separators.
	if err != nil || disposition != "form-data" || params["name"] != "file" || params["filename"] == "" {
		respondError(w, media.ErrInvalid)
		return
	}
	if s.cfg.Features != nil {
		result, err := s.cfg.Features.Library.Upload(r.Context(), actor(r), params["filename"], &singlePart{part: part, reader: reader}, r.URL.Query().Get("transcription"), r.URL.Query().Get("profile_id"))
		if err != nil {
			respondError(w, err)
			return
		}
		w.Header().Set("Location", "/api/v1/media/"+result.ID)
		jsonResponse(w, 201, result)
		return
	}
	m, err := s.media.Upload(r.Context(), actor(r), params["filename"], &singlePart{part: part, reader: reader})
	if err != nil {
		respondError(w, err)
		return
	}
	w.Header().Set("Location", "/api/v1/media/"+m.ID)
	jsonResponse(w, 201, m)
}
