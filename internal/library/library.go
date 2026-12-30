// Package library coordinates atomic publication of originals and automatic runs.
package library

import (
	"context"
	"database/sql"
	"io"

	"scriberr/internal/media"
	"scriberr/internal/profiles"
	"scriberr/internal/transcription"
)

type Service struct {
	Media    *media.Service
	Profiles *profiles.Service
	Runs     *transcription.Service
}
type Upload struct {
	media.Media
	RunID string `json:"transcription_run_id,omitempty"`
}

func (s *Service) Upload(ctx context.Context, a media.Actor, filename string, src io.Reader, mode, profile string) (Upload, error) {
	plan, err := s.Profiles.Resolve(ctx, a.ID, mode, profile)
	if err != nil {
		return Upload{}, err
	}
	result := Upload{}
	m, err := s.Media.UploadWith(ctx, a, filename, src, func(ctx context.Context, tx *sql.Tx, m media.Media) error {
		if plan == nil {
			return nil
		}
		id, err := s.Runs.EnqueueTx(ctx, tx, a.ID, m.ID, *plan, "upload", nil, true)
		result.RunID = id
		return err
	})
	result.Media = m
	return result, err
}
