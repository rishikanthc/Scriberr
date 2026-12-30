// Package inference owns the application-facing inference contract and shared runtime coordination.
package inference

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"regexp"
)

var (
	ErrInvalid     = errors.New("invalid transcription input")
	ErrNotFound    = errors.New("resource not found")
	ErrConflict    = errors.New("conflicting operation")
	ErrUnavailable = errors.New("inference unavailable")
	ErrCapability  = errors.New("capability unavailable")
	ErrQuota       = errors.New("queue limit exceeded")
)

type Failure struct {
	Code      string
	Uncertain bool
}

func (e *Failure) Error() string { return e.Code }
func Code(err error) string {
	var f *Failure
	if errors.As(err, &f) {
		return f.Code
	}
	return "internal_error"
}

type Options struct {
	Language       string  `json:"language,omitempty"`
	WordTimestamps bool    `json:"word_timestamps"`
	MaxTokens      int     `json:"max_tokens,omitempty"`
	ChunkMode      string  `json:"chunk_mode,omitempty"`
	ChunkSeconds   float64 `json:"chunk_seconds,omitempty"`
}
type Model struct {
	ID     string `json:"id"`
	Family string `json:"family"`
	Mode   string `json:"mode"`
	Loaded bool   `json:"loaded"`
	// Explicit operator-owned registration for the management load API. Never exposed publicly.
	Registration json.RawMessage `json:"registration,omitempty"`
}
type Catalog struct{ Models []Model }

var modelID = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

func (c Catalog) Validate() error {
	seen := map[string]bool{}
	for _, m := range c.Models {
		if !modelID.MatchString(m.ID) || seen[m.ID] || (m.Family != "parakeet_tdt" && m.Family != "nemotron_asr") || (m.Mode != "offline" && m.Mode != "streaming") {
			return ErrInvalid
		}
		seen[m.ID] = true
		if len(m.Registration) > 0 {
			var v map[string]any
			if json.Unmarshal(m.Registration, &v) != nil || v["id"] != m.ID || v["family"] != m.Family || v["mode"] != m.Mode || v["task"] != "asr" {
				return ErrInvalid
			}
		}
	}
	return nil
}
func (c Catalog) Find(id string) (Model, error) {
	for _, m := range c.Models {
		if m.ID == id {
			return m, nil
		}
	}
	return Model{}, ErrNotFound
}
func (c Catalog) ValidateOptions(id string, o Options) (Model, error) {
	m, err := c.Find(id)
	if err != nil {
		return m, err
	}
	if len(o.Language) > 32 || o.MaxTokens < 0 || o.MaxTokens > 100000 || math.IsNaN(o.ChunkSeconds) || math.IsInf(o.ChunkSeconds, 0) || o.ChunkSeconds < 0 || o.ChunkSeconds > 120 {
		return m, ErrInvalid
	}
	if m.Family == "parakeet_tdt" && o.Language != "" {
		return m, ErrInvalid
	}
	if o.ChunkMode != "" && o.ChunkMode != "auto" && o.ChunkMode != "fixed" && o.ChunkMode != "vad" && o.ChunkMode != "none" {
		return m, ErrInvalid
	}
	if (o.ChunkMode != "" || o.ChunkSeconds != 0) && (m.Family != "parakeet_tdt" || m.Mode != "offline") {
		return m, ErrInvalid
	}
	return m, nil
}

type Word struct {
	Word       string   `json:"word"`
	StartMS    int64    `json:"start_ms"`
	EndMS      int64    `json:"end_ms"`
	Confidence *float64 `json:"confidence,omitempty"`
}
type Result struct {
	Text       string  `json:"text"`
	Language   *string `json:"language,omitempty"`
	DurationMS *int64  `json:"duration_ms,omitempty"`
	Words      []Word  `json:"words,omitempty"`
}
type Health struct {
	Status     string `json:"status"`
	Version    string `json:"version"`
	Git        string `json:"git"`
	Management bool   `json:"ui_management"`
}
type Backend interface {
	Health(context.Context) (Health, error)
	Models(context.Context) ([]Model, error)
	Transcribe(context.Context, Model, Options, *os.File) (Result, error)
	Control(context.Context, string, Model) error
}
