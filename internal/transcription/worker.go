package transcription

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/google/uuid"
	"scriberr/internal/audio"
	"scriberr/internal/inference"
	"scriberr/internal/media"
)

type Worker struct {
	Service *Service
	Media   *media.Service
	Audio   *audio.Preparer
	Runtime *inference.Manager
}

func (w *Worker) Recover(ctx context.Context) error {
	if err := w.Runtime.Recover(ctx); err != nil {
		return err
	}
	_, err := w.Service.DB.ExecContext(ctx, "UPDATE transcription_runs SET status=CASE WHEN status='cancelling' THEN 'cancelled' ELSE 'failed' END,error_code='interrupted',finished_at=unixepoch(),phase='' WHERE status IN ('running','cancelling')")
	if err != nil {
		return err
	}
	return w.Audio.Recover()
}
func (w *Worker) Run(ctx context.Context) {
	delay := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		err := w.Step(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Warn("transcription worker waiting", "error_code", inference.Code(err))
			delay = min(delay*2, 60*time.Second)
		} else {
			delay = time.Second
		}
		timer := time.NewTimer(delay + time.Duration(rand.IntN(250))*time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
func (w *Worker) Step(ctx context.Context) error {
	release, ok := w.Runtime.Acquire()
	if !ok {
		return nil
	}
	defer release()
	s := w.Service
	if _, err := s.DB.ExecContext(ctx, "UPDATE transcription_runs SET status='failed',error_code='queue_expired',finished_at=unixepoch() WHERE status='queued' AND created_at<?", time.Now().Add(-s.Config.MaxQueueAge).Unix()); err != nil {
		return err
	}
	state, err := w.Runtime.State(ctx)
	if err != nil {
		return err
	}
	if state.Paused || state.Uncertain || state.InFlight {
		return nil
	}
	var count int
	if err = s.DB.QueryRowContext(ctx, "SELECT count(*) FROM transcription_runs WHERE status='queued'").Scan(&count); err != nil || count == 0 {
		return err
	}
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	health, err := w.Runtime.Backend.Health(probe)
	cancel()
	if err != nil {
		return err
	}
	if health.Status != "ok" {
		return inference.ErrUnavailable
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	r, err := scan(tx.QueryRowContext(ctx, "SELECT "+runCols+" FROM transcription_runs r JOIN media m ON m.id=r.media_id JOIN users u ON u.id=m.owner_id WHERE r.status='queued' AND m.state='ready' AND u.disabled_at IS NULL ORDER BY r.created_at,r.id LIMIT 1"))
	if errors.Is(err, inference.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var owner string
	if err = tx.QueryRowContext(ctx, "SELECT owner_id FROM media WHERE id=?", r.MediaID).Scan(&owner); err != nil {
		return err
	}
	r.Token = uuid.NewString()
	if _, err = tx.ExecContext(ctx, "UPDATE transcription_runs SET status='running',phase='preparing_audio',started_at=unixepoch(),execution_token=? WHERE id=? AND status='queued'", r.Token, r.ID); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	start := time.Now()
	err = w.execute(ctx, owner, r, health)
	slog.Info("transcription completed", "run_id", r.ID, "elapsed_ms", time.Since(start).Milliseconds(), "error_code", func() string {
		if err == nil {
			return ""
		}
		return inference.Code(err)
	}())
	return nil
}
func (w *Worker) phase(ctx context.Context, r Run, phase string) error {
	res, err := w.Service.DB.ExecContext(ctx, "UPDATE transcription_runs SET phase=? WHERE id=? AND execution_token=? AND status='running'", phase, r.ID, r.Token)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return context.Canceled
	}
	return nil
}
func (w *Worker) execute(parent context.Context, owner string, r Run, health inference.Health) (err error) {
	s := w.Service
	ctx, cancel := context.WithTimeout(parent, s.Config.Timeout)
	defer cancel()
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		tick := time.NewTicker(200 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				var state string
				e := s.DB.QueryRowContext(ctx, "SELECT status FROM transcription_runs WHERE id=?", r.ID).Scan(&state)
				if e != nil || state != "running" {
					cancel()
					return
				}
			}
		}
	}()
	defer func() {
		cancel()
		<-watcherDone
		if err != nil {
			code := inference.Code(err)
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				code = "execution_interrupted"
			}
			finish, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			_, e := s.DB.ExecContext(finish, "UPDATE transcription_runs SET status=CASE WHEN status='cancelling' THEN 'cancelled' ELSE 'failed' END,phase='',finished_at=unixepoch(),error_code=? WHERE id=? AND execution_token=? AND status IN ('running','cancelling')", code, r.ID, r.Token)
			if e != nil {
				slog.Error("run failure persistence failed", "run_id", r.ID)
			}
		}
	}()
	model, err := s.Catalog.ValidateOptions(r.Snapshot.ModelID, r.Snapshot.Options)
	if err != nil {
		return &inference.Failure{Code: "model_disallowed"}
	}
	if model.Family != r.Snapshot.Family || model.Mode != r.Snapshot.Mode {
		return &inference.Failure{Code: "model_configuration_changed"}
	}
	_, original, err := w.Media.Open(ctx, media.Actor{ID: owner}, r.MediaID)
	if err != nil {
		return &inference.Failure{Code: "media_unavailable"}
	}
	defer original.Close()
	prepared, cleanup, err := w.Audio.Prepare(ctx, r.ID, original)
	if err != nil {
		return err
	}
	defer cleanup()
	durationMS, err := audio.DurationMS(prepared)
	if err != nil {
		return err
	}
	if err = w.phase(ctx, r, "loading_model"); err != nil {
		return err
	}
	models, err := w.Runtime.Backend.Models(ctx)
	if err != nil {
		return err
	}
	found := false
	for _, observed := range models {
		if observed.ID == model.ID {
			found = true
			if observed.Family != model.Family || observed.Mode != model.Mode {
				return &inference.Failure{Code: "model_configuration_changed"}
			}
		}
	}
	if !found {
		return &inference.Failure{Code: "model_unavailable"}
	}
	// Configured models reload transparently on inference. Never re-register or evict a shared model here.
	if err = w.phase(ctx, r, "transcribing"); err != nil {
		return err
	}
	if err = w.Runtime.BeginInference(ctx); err != nil {
		return err
	}
	result, callErr := w.Runtime.Backend.Transcribe(ctx, model, r.Snapshot.Options, prepared)
	var failure *inference.Failure
	uncertain := errors.As(callErr, &failure) && failure.Uncertain
	if e := w.Runtime.EndInference(uncertain); e != nil {
		return e
	}
	if callErr != nil {
		return callErr
	}
	if err = w.phase(ctx, r, "saving_result"); err != nil {
		return err
	}
	upstreamDuration := result.DurationMS
	quality := assessTiming(result.Words, durationMS)
	result.DurationMS = &durationMS
	provenance, _ := json.Marshal(map[string]any{"timing_quality": quality, "input_duration_ms": durationMS, "upstream_duration_ms": upstreamDuration, "engine_version": health.Version, "engine_git": health.Git, "model_id": model.ID, "model_family": model.Family, "input_sample_rate": 16000, "input_channels": 1, "input_codec": "pcm_s16le", "model_digest": nil})
	return s.finish(ctx, r, result, provenance)
}
func (s *Service) finish(ctx context.Context, r Run, result inference.Result, provenance []byte) error {
	if len(result.Text) > 4<<20 || len(result.Words) > 100000 {
		return &inference.Failure{Code: "result_too_large"}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, "UPDATE transcription_runs SET status='succeeded',phase='',finished_at=unixepoch(),provenance=? WHERE id=? AND execution_token=? AND status='running' AND media_id IN(SELECT m.id FROM media m JOIN users u ON u.id=m.owner_id WHERE m.state='ready' AND u.disabled_at IS NULL)", string(provenance), r.ID, r.Token)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return context.Canceled
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO transcripts(run_id,text,language,duration_ms) VALUES(?,?,?,?)", r.ID, result.Text, result.Language, result.DurationMS); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, "INSERT INTO transcript_words(run_id,ordinal,word,start_ms,end_ms,confidence) VALUES(?,?,?,?,?,?)")
	if err != nil {
		return err
	}
	defer stmt.Close()
	for i, word := range result.Words {
		if _, err = stmt.ExecContext(ctx, r.ID, i, word.Word, word.StartMS, word.EndMS, word.Confidence); err != nil {
			return err
		}
	}
	return tx.Commit()
}
