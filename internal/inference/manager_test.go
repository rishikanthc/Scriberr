package inference_test

import (
	"context"
	"errors"
	"testing"

	"scriberr/internal/inference"
	"scriberr/internal/testkit"
)

func TestControlSerializationAndRecovery(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	fake := &testkit.Fake{Manage: func(context.Context, string, inference.Model) error { close(entered); <-release; return nil }}
	e := testkit.New(t, fake)
	op, err := e.Runtime.Control(e.Ctx, e.Admin, "unload", "parakeet-tdt")
	if err != nil || op.Status != "running" {
		t.Fatal(op, err)
	}
	<-entered
	if _, err = e.Runtime.Control(e.Ctx, e.Admin, "unload", "parakeet-tdt"); !errors.Is(err, inference.ErrConflict) {
		t.Fatal(err)
	}
	if _, ok := e.Runtime.Acquire(); ok {
		t.Fatal("execution entered during unload")
	}
	close(release)
	e.Runtime.Wait()
	op, err = e.Runtime.Operation(e.Ctx, op.ID)
	if err != nil || op.Status != "succeeded" {
		t.Fatal(op, err)
	}
	if _, err = e.Runtime.Control(e.Ctx, e.Owner, "unload", "parakeet-tdt"); !errors.Is(err, inference.ErrNotFound) {
		t.Fatal(err)
	}
	if err = e.Runtime.BeginInference(e.Ctx); err != nil {
		t.Fatal(err)
	}
	if err = e.Runtime.Recover(e.Ctx); err != nil {
		t.Fatal(err)
	}
	state, _ := e.Runtime.State(e.Ctx)
	if !state.Uncertain {
		t.Fatal(state)
	}
	if _, err = e.Runtime.Control(e.Ctx, e.Admin, "unload", "parakeet-tdt"); !errors.Is(err, inference.ErrConflict) {
		t.Fatal(err)
	}
}

func TestStaleInFlightRequiresExplicitAcknowledgment(t *testing.T) {
	e := testkit.New(t, &testkit.Fake{})
	if err := e.Runtime.BeginInference(e.Ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.Runtime.Dispatch(e.Ctx, e.Admin, false, false); !errors.Is(err, inference.ErrConflict) {
		t.Fatal(err)
	}
	if err := e.Runtime.Dispatch(e.Ctx, e.Admin, false, true); err != nil {
		t.Fatal(err)
	}
	state, err := e.Runtime.State(e.Ctx)
	if err != nil || state.InFlight || state.Uncertain || state.Paused {
		t.Fatal(state, err)
	}
}

func TestControlPersistenceFailureKeepsDurableBlock(t *testing.T) {
	e := testkit.New(t, &testkit.Fake{})
	_, err := e.DB.ExecContext(e.Ctx, `CREATE TRIGGER fail_runtime_finish BEFORE UPDATE ON runtime_operations BEGIN SELECT RAISE(ABORT,'injected'); END`)
	if err != nil {
		t.Fatal(err)
	}
	op, err := e.Runtime.Control(e.Ctx, e.Admin, "unload", "parakeet-tdt")
	if err != nil {
		t.Fatal(err)
	}
	e.Runtime.Wait()
	state, err := e.Runtime.State(e.Ctx)
	if err != nil || !state.InFlight {
		t.Fatal(state, err)
	}
	if err = e.Runtime.Dispatch(e.Ctx, e.Admin, false, false); !errors.Is(err, inference.ErrConflict) {
		t.Fatal(err)
	}
	if _, err = e.DB.ExecContext(e.Ctx, "DROP TRIGGER fail_runtime_finish"); err != nil {
		t.Fatal(err)
	}
	if err = e.Runtime.Recover(e.Ctx); err != nil {
		t.Fatal(err)
	}
	state, _ = e.Runtime.State(e.Ctx)
	recovered, err := e.Runtime.Operation(e.Ctx, op.ID)
	if err != nil || !state.Uncertain || state.InFlight || recovered.Status != "failed" {
		t.Fatal(state, recovered, err)
	}
}
