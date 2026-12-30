package inference

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
)

type Manager struct {
	db      *sql.DB
	Backend Backend
	Catalog Catalog
	gate    chan struct{}
	ctx     context.Context
	wg      sync.WaitGroup
}
type Operation struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	ModelID    string `json:"model_id"`
	Status     string `json:"status"`
	ErrorCode  string `json:"error_code,omitempty"`
	CreatedAt  int64  `json:"created_at"`
	FinishedAt *int64 `json:"finished_at,omitempty"`
}
type State struct {
	Paused          bool    `json:"paused"`
	Uncertain       bool    `json:"uncertain"`
	InFlight        bool    `json:"in_flight"`
	Available       bool    `json:"available"`
	Health          *Health `json:"upstream,omitempty"`
	AutomaticUnload bool    `json:"automatic_unload"`
}

func NewManager(ctx context.Context, d *sql.DB, b Backend, c Catalog) *Manager {
	return &Manager{db: d, Backend: b, Catalog: c, gate: make(chan struct{}, 1), ctx: ctx}
}
func (m *Manager) Recover(ctx context.Context) error {
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "UPDATE inference_state SET uncertain=CASE WHEN in_flight=1 OR EXISTS(SELECT 1 FROM runtime_operations WHERE status='running') THEN 1 ELSE uncertain END,in_flight=0"); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE runtime_operations SET status='failed',error_code='interrupted',finished_at=unixepoch() WHERE status='running'"); err != nil {
		return err
	}
	return tx.Commit()
}
func (m *Manager) State(ctx context.Context) (State, error) {
	var s State
	err := m.db.QueryRowContext(ctx, "SELECT paused,uncertain,in_flight FROM inference_state WHERE id=1").Scan(&s.Paused, &s.Uncertain, &s.InFlight)
	return s, err
}
func (m *Manager) Status(ctx context.Context) (State, error) {
	s, err := m.State(ctx)
	if err != nil {
		return s, err
	}
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	h, e := m.Backend.Health(probe)
	if e == nil {
		s.Available = h.Status == "ok"
		s.Health = &h
	}
	return s, nil
}
func (m *Manager) Acquire() (func(), bool) {
	select {
	case m.gate <- struct{}{}:
		return func() { <-m.gate }, true
	default:
		return nil, false
	}
}
func (m *Manager) BeginInference(ctx context.Context) error {
	_, err := m.db.ExecContext(ctx, "UPDATE inference_state SET in_flight=1 WHERE id=1")
	return err
}
func (m *Manager) EndInference(uncertain bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := m.db.ExecContext(ctx, "UPDATE inference_state SET in_flight=0,uncertain=CASE WHEN ? THEN 1 ELSE uncertain END WHERE id=1", uncertain)
	return err
}
func requireAdmin(ctx context.Context, tx *sql.Tx, actor string) error {
	var n int
	err := tx.QueryRowContext(ctx, "SELECT 1 FROM users WHERE id=? AND role='admin' AND disabled_at IS NULL", actor).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}
func (m *Manager) Dispatch(ctx context.Context, actor string, paused, ack bool) error {
	release, ok := m.Acquire()
	if !ok && !paused {
		return ErrConflict
	}
	if ok {
		defer release()
	}
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = requireAdmin(ctx, tx, actor); err != nil {
		return err
	}
	var uncertain bool
	if err = tx.QueryRowContext(ctx, "SELECT uncertain OR in_flight FROM inference_state").Scan(&uncertain); err != nil {
		return err
	}
	if !paused && uncertain && !ack {
		return ErrConflict
	}
	if _, err = tx.ExecContext(ctx, "UPDATE inference_state SET paused=?,uncertain=CASE WHEN ? THEN 0 ELSE uncertain END,in_flight=CASE WHEN ? THEN 0 ELSE in_flight END WHERE id=1", paused, ack && ok, ack && ok); err != nil {
		return err
	}
	err = tx.Commit()
	if err == nil {
		slog.Info("inference dispatch changed", "actor_id", actor, "paused", paused, "acknowledged_uncertainty", ack)
	}
	return err
}
func (m *Manager) Operation(ctx context.Context, id string) (Operation, error) {
	var o Operation
	err := m.db.QueryRowContext(ctx, "SELECT id,kind,model_id,status,error_code,created_at,finished_at FROM runtime_operations WHERE id=?", id).Scan(&o.ID, &o.Kind, &o.ModelID, &o.Status, &o.ErrorCode, &o.CreatedAt, &o.FinishedAt)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return o, err
}
func (m *Manager) Control(ctx context.Context, actor, kind, id string) (Operation, error) {
	if kind != "load" && kind != "unload" {
		return Operation{}, ErrInvalid
	}
	model, err := m.Catalog.Find(id)
	if err != nil {
		return Operation{}, err
	}
	release, ok := m.Acquire()
	if !ok {
		return Operation{}, ErrConflict
	}
	handedOff := false
	defer func() {
		if !handedOff {
			release()
		}
	}()
	state, err := m.State(ctx)
	if err != nil {
		return Operation{}, err
	}
	if state.Uncertain || state.InFlight {
		return Operation{}, ErrConflict
	}
	if kind == "load" {
		h, err := m.Backend.Health(ctx)
		if err != nil {
			return Operation{}, err
		}
		if !h.Management || len(model.Registration) == 0 {
			return Operation{}, ErrCapability
		}
	}
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return Operation{}, err
	}
	defer tx.Rollback()
	if err = requireAdmin(ctx, tx, actor); err != nil {
		return Operation{}, err
	}
	op := Operation{ID: uuid.NewString(), Kind: kind, ModelID: id, Status: "running", CreatedAt: time.Now().Unix()}
	if _, err = tx.ExecContext(ctx, "INSERT INTO runtime_operations(id,actor_id,kind,model_id,status) VALUES(?,?,?,?,?)", op.ID, actor, kind, id, op.Status); err != nil {
		return Operation{}, err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE inference_state SET in_flight=1 WHERE id=1"); err != nil {
		return Operation{}, err
	}
	if err = tx.Commit(); err != nil {
		return Operation{}, err
	}
	m.wg.Add(1)
	handedOff = true
	go func() {
		defer m.wg.Done()
		defer release()
		task, cancel := context.WithTimeout(m.ctx, 5*time.Minute)
		defer cancel()
		err := m.Backend.Control(task, kind, model)
		status, code := "succeeded", ""
		if err != nil {
			status, code = "failed", Code(err)
		}
		var f *Failure
		uncertain := errors.As(err, &f) && f.Uncertain
		finish, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if e := m.finishOperation(finish, op.ID, status, code, uncertain); e != nil {
			slog.Error("runtime operation persistence failed", "operation_id", op.ID)
		}
		slog.Info("runtime operation completed", "actor_id", actor, "operation_id", op.ID, "kind", kind, "model_id", id, "status", status, "error_code", code)
	}()
	return op, nil
}
func (m *Manager) Wait() { m.wg.Wait() }

// Complete the operation and release its durable runtime marker atomically.
// A persistence failure leaves dispatch blocked until recovery or explicit reconciliation.
func (m *Manager) finishOperation(ctx context.Context, id, status, code string, uncertain bool) error {
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "UPDATE runtime_operations SET status=?,error_code=?,finished_at=unixepoch() WHERE id=?", status, code, id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE inference_state SET in_flight=0,uncertain=CASE WHEN ? THEN 1 ELSE uncertain END WHERE id=1", uncertain); err != nil {
		return err
	}
	return tx.Commit()
}
