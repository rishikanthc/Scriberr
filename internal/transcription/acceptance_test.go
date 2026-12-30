package transcription_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	"scriberr/internal/inference"
	"scriberr/internal/media"
	"scriberr/internal/profiles"
	"scriberr/internal/testkit"
)

func TestAutomaticPublicationSnapshotAndOwnership(t *testing.T) {
	e := testkit.New(t, &testkit.Fake{})
	p := e.Profile(t)
	if err := e.Profiles.SetPreferences(e.Ctx, e.Owner, profiles.Preferences{Auto: true, DefaultProfile: &p.ID}); err != nil {
		t.Fatal(err)
	}
	if err := e.Profiles.Delete(e.Ctx, e.Owner, p.ID); !errors.Is(err, inference.ErrConflict) {
		t.Fatalf("default deletion: %v", err)
	}
	if err := e.Profiles.SetPreferences(e.Ctx, e.Other, profiles.Preferences{Auto: true, DefaultProfile: &p.ID}); !errors.Is(err, inference.ErrNotFound) {
		t.Fatal(err)
	}
	result, err := e.Library.Upload(e.Ctx, media.Actor{ID: e.Owner}, "auto.wav", bytes.NewReader(testkit.WAV()), "default", "")
	if err != nil || result.RunID == "" {
		t.Fatalf("upload %+v %v", result, err)
	}
	for _, owner := range []string{e.Other, e.Admin} {
		if _, err = e.Runs.Get(e.Ctx, owner, result.RunID); !errors.Is(err, inference.ErrNotFound) {
			t.Fatal(err)
		}
		if _, err = e.Runs.Cancel(e.Ctx, owner, result.RunID); !errors.Is(err, inference.ErrNotFound) {
			t.Fatal(err)
		}
		if _, err = e.Runs.Transcript(e.Ctx, owner, result.RunID); !errors.Is(err, inference.ErrNotFound) {
			t.Fatal(err)
		}
	}
	_, err = e.Profiles.Save(e.Ctx, e.Owner, p.ID, profiles.Input{Name: "Changed", ModelID: p.ModelID, Revision: p.Revision, Options: inference.Options{MaxTokens: 10}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Profiles.Save(e.Ctx, e.Owner, p.ID, profiles.Input{Name: "Stale", ModelID: p.ModelID, Revision: p.Revision}); !errors.Is(err, inference.ErrConflict) {
		t.Fatal(err)
	}
	r, err := e.Runs.Get(e.Ctx, e.Owner, result.RunID)
	if err != nil || r.Snapshot.Revision != 1 || r.Snapshot.Options.MaxTokens != 0 {
		t.Fatal(r, err)
	}
	if _, err = e.Media.Delete(e.Ctx, media.Actor{ID: e.Owner}, result.ID); !errors.Is(err, media.ErrActive) {
		t.Fatal("active deletion", err)
	}
	if err = e.Worker.Step(e.Ctx); err != nil {
		t.Fatal(err)
	}
	r, err = e.Runs.Get(e.Ctx, e.Owner, result.RunID)
	if err != nil || r.Status != "succeeded" {
		t.Fatal(r, err)
	}
	transcript, err := e.Runs.Transcript(e.Ctx, e.Owner, r.ID)
	if err != nil || transcript.Text != "Test transcript" {
		t.Fatal(transcript, err)
	}
	words, _, err := e.Runs.Words(e.Ctx, e.Owner, r.ID, 0, 1)
	if err != nil || len(words) != 1 {
		t.Fatal(words, err)
	}
	if _, err = e.Runs.Cancel(e.Ctx, e.Owner, r.ID); !errors.Is(err, inference.ErrConflict) {
		t.Fatal(err)
	}
	if done, err := e.Media.Delete(e.Ctx, media.Actor{ID: e.Owner}, result.ID); err != nil || !done {
		t.Fatal(done, err)
	}
	var count int
	e.DB.QueryRow("SELECT count(*) FROM transcripts").Scan(&count)
	if count != 0 {
		t.Fatal("results survived media deletion")
	}
}
func TestIdempotencyAndRetry(t *testing.T) {
	e := testkit.New(t, &testkit.Fake{})
	p := e.Profile(t)
	m := e.Upload(t)
	ids := make(chan string, 8)
	errs := make(chan error, 8)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := e.Runs.Create(e.Ctx, e.Owner, m.ID, p.ID, "", "same-key")
			ids <- r.ID
			errs <- err
		}()
	}
	wg.Wait()
	close(ids)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	id := ""
	for got := range ids {
		if id == "" {
			id = got
		}
		if got != id {
			t.Fatal("duplicate runs")
		}
	}
	if _, err := e.Runs.Create(e.Ctx, e.Owner, m.ID, "changed", "", "same-key"); !errors.Is(err, inference.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := e.Runs.Cancel(e.Ctx, e.Owner, id); err != nil {
		t.Fatal(err)
	}
	if err := e.Profiles.Delete(e.Ctx, e.Owner, p.ID); err != nil {
		t.Fatal(err)
	}
	retry, err := e.Runs.Create(e.Ctx, e.Owner, "", "", id, "retry-key")
	if err != nil || retry.RetryOf == nil || retry.ID == id {
		t.Fatal(retry, err)
	}
	if retry.Snapshot.ProfileName != p.Name {
		t.Fatal("snapshot changed")
	}
}
func TestCancellationQuarantinesUncertainExecution(t *testing.T) {
	started := make(chan struct{})
	fake := &testkit.Fake{Call: func(ctx context.Context, _ inference.Model, _ inference.Options, _ *os.File) (inference.Result, error) {
		close(started)
		<-ctx.Done()
		return inference.Result{}, &inference.Failure{Code: "upstream_transport", Uncertain: true}
	}}
	e := testkit.New(t, fake)
	run := e.Queue(t)
	done := make(chan error, 1)
	go func() { done <- e.Worker.Step(e.Ctx) }()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("worker did not start")
	}
	if _, err := e.Runs.Cancel(e.Ctx, e.Owner, run.ID); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	r, err := e.Runs.Get(e.Ctx, e.Owner, run.ID)
	if err != nil || r.Status != "cancelled" {
		t.Fatal(r, err)
	}
	state, err := e.Runtime.State(e.Ctx)
	if err != nil || !state.Uncertain {
		t.Fatal(state, err)
	}
	if err = e.Runtime.Dispatch(e.Ctx, e.Admin, false, false); !errors.Is(err, inference.ErrConflict) {
		t.Fatal(err)
	}
	if err = e.Runtime.Dispatch(e.Ctx, e.Admin, false, true); err != nil {
		t.Fatal(err)
	}
}
func TestLateSuccessCannotOverwriteCancellation(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	e := testkit.New(t, &testkit.Fake{Call: func(context.Context, inference.Model, inference.Options, *os.File) (inference.Result, error) {
		close(started)
		<-release
		return inference.Result{Text: "late"}, nil
	}})
	run := e.Queue(t)
	done := make(chan error, 1)
	go func() { done <- e.Worker.Step(e.Ctx) }()
	<-started
	if _, err := e.Runs.Cancel(e.Ctx, e.Owner, run.ID); err != nil {
		t.Fatal(err)
	}
	close(release)
	<-done
	r, err := e.Runs.Get(e.Ctx, e.Owner, run.ID)
	if err != nil || r.Status != "cancelled" {
		t.Fatal(r, err)
	}
	var n int
	e.DB.QueryRow("SELECT count(*) FROM transcripts").Scan(&n)
	if n != 0 {
		t.Fatal("late result was published")
	}
}
func TestRestartAndQuota(t *testing.T) {
	e := testkit.New(t, &testkit.Fake{})
	run := e.Queue(t)
	if _, err := e.DB.Exec("UPDATE transcription_runs SET status='running',phase='transcribing' WHERE id=?", run.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.Runtime.BeginInference(e.Ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.Worker.Recover(e.Ctx); err != nil {
		t.Fatal(err)
	}
	r, _ := e.Runs.Get(e.Ctx, e.Owner, run.ID)
	state, _ := e.Runtime.State(e.Ctx)
	if r.Status != "failed" || r.ErrorCode != "interrupted" || !state.Uncertain {
		t.Fatal(r, state)
	}
	e.Runs.Config.PerUser = 1
	e.Queue(t)
	p := e.Profile(t)
	m := e.Upload(t)
	if _, err := e.Runs.Create(e.Ctx, e.Owner, m.ID, p.ID, "", ""); !errors.Is(err, inference.ErrQuota) {
		t.Fatal(err)
	}
	result, err := e.Library.Upload(e.Ctx, media.Actor{ID: e.Owner}, "quota.wav", bytes.NewReader(testkit.WAV()), "profile", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	r, err = e.Runs.Get(e.Ctx, e.Owner, result.RunID)
	if err != nil || r.Status != "failed" || r.ErrorCode != "queue_limit_exceeded" {
		t.Fatal(r, err)
	}
	if _, err = e.Media.Get(e.Ctx, media.Actor{ID: e.Owner}, result.ID); err != nil {
		t.Fatal("original lost", err)
	}
}
func TestPublicationRollbackAndUnavailableRuntime(t *testing.T) {
	e := testkit.New(t, &testkit.Fake{Offline: true})
	p := e.Profile(t)
	if _, err := e.DB.Exec("CREATE TRIGGER reject_run BEFORE INSERT ON transcription_runs BEGIN SELECT RAISE(ABORT,'injected'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Library.Upload(e.Ctx, media.Actor{ID: e.Owner}, "fail.wav", bytes.NewReader(testkit.WAV()), "profile", p.ID); err == nil {
		t.Fatal("expected injected failure")
	}
	var n int
	e.DB.QueryRow("SELECT count(*) FROM media").Scan(&n)
	if n != 0 {
		t.Fatal("unpaired ready media")
	}
	e.DB.Exec("DROP TRIGGER reject_run")
	r := e.Queue(t)
	if err := e.Worker.Step(e.Ctx); err == nil {
		t.Fatal("expected offline")
	}
	got, _ := e.Runs.Get(e.Ctx, e.Owner, r.ID)
	if got.Status != "queued" {
		t.Fatal(got)
	}
	if _, err := e.Media.Get(e.Ctx, media.Actor{ID: e.Owner}, r.MediaID); err != nil {
		t.Fatal(err)
	}
}

func TestAccountDisableCancelsQueuedAndRejectsLateResult(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	e := testkit.New(t, &testkit.Fake{Call: func(context.Context, inference.Model, inference.Options, *os.File) (inference.Result, error) {
		close(started)
		<-release
		return inference.Result{Text: "late"}, nil
	}})
	active := e.Queue(t)
	pending := e.Queue(t)
	done := make(chan error, 1)
	go func() { done <- e.Worker.Step(e.Ctx) }()
	<-started
	// FIFO tie ordering is by UUID, so inspect which of the two was claimed.
	var running string
	if err := e.DB.QueryRow("SELECT id FROM transcription_runs WHERE status='running'").Scan(&running); err != nil {
		t.Fatal(err)
	}
	if _, err := e.DB.Exec("UPDATE users SET disabled_at=unixepoch() WHERE id=?", e.Owner); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{active.ID, pending.ID} {
		var status string
		if err := e.DB.QueryRow("SELECT status FROM transcription_runs WHERE id=?", id).Scan(&status); err != nil || status != "cancelled" {
			t.Fatal(id, running, status, err)
		}
	}
	var count int
	if err := e.DB.QueryRow("SELECT count(*) FROM transcripts").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}

func TestTimingDiagnosticsPreserveUpstreamWords(t *testing.T) {
	upstreamDuration := int64(1400)
	upstreamWords := []inference.Word{
		{Word: "first", StartMS: 100, EndMS: 300},
		{Word: "tail", StartMS: 900, EndMS: 1400},
		{Word: "overlap", StartMS: 800, EndMS: 1100},
	}
	e := testkit.New(t, &testkit.Fake{Call: func(context.Context, inference.Model, inference.Options, *os.File) (inference.Result, error) {
		return inference.Result{Text: "first tail overlap", DurationMS: &upstreamDuration, Words: upstreamWords}, nil
	}})
	run := e.Queue(t)
	if err := e.Worker.Step(e.Ctx); err != nil {
		t.Fatal(err)
	}
	result, err := e.Runs.Transcript(e.Ctx, e.Owner, run.ID)
	if err != nil || result.DurationMS == nil || *result.DurationMS != 1000 || result.Text != "first tail overlap" {
		t.Fatal(result, err)
	}
	words, _, err := e.Runs.Words(e.Ctx, e.Owner, run.ID, 0, 100)
	if err != nil || !reflect.DeepEqual(words, upstreamWords) {
		t.Fatal(words, err)
	}
	saved, err := e.Runs.Get(e.Ctx, e.Owner, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var provenance struct {
		Input    int64 `json:"input_duration_ms"`
		Upstream int64 `json:"upstream_duration_ms"`
		Quality  struct {
			Entries     int   `json:"entries_beyond_audio"`
			Overrun     int64 `json:"max_overrun_ms"`
			Regressions int   `json:"start_regressions"`
		} `json:"timing_quality"`
	}
	if err = json.Unmarshal(saved.Provenance, &provenance); err != nil {
		t.Fatal(err)
	}
	if provenance.Input != 1000 || provenance.Upstream != 1400 || provenance.Quality.Entries != 2 || provenance.Quality.Overrun != 400 || provenance.Quality.Regressions != 1 {
		t.Fatalf("unexpected provenance: %+v", provenance)
	}
	state, err := e.Runtime.State(e.Ctx)
	if err != nil || state.Uncertain || state.InFlight {
		t.Fatal(state, err)
	}
}
