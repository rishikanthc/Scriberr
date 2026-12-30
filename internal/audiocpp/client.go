// Package audiocpp implements the verified audio.cpp v0.9.9 / v0.9.10-preview HTTP contract.
package audiocpp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"scriberr/internal/inference"
)

type Config struct {
	BaseURL        string `json:"base_url"`
	ControlURL     string `json:"control_url,omitempty"`
	ProxyPrefix    string `json:"proxy_prefix,omitempty"`
	APIKey         string `json:"-"`
	APIKeyFile     string `json:"api_key_file,omitempty"`
	TimeoutSeconds int    `json:"timeout_seconds"`
}
type Client struct {
	cfg    Config
	http   *http.Client
	anchor string
}

func New(c Config, anchor string) (*Client, error) {
	for _, raw := range []string{c.BaseURL, c.ControlURL} {
		if raw == "" {
			continue
		}
		u, e := url.Parse(raw)
		if e != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, inference.ErrInvalid
		}
	}
	if c.ProxyPrefix != "" && (!strings.HasPrefix(c.ProxyPrefix, "/") || strings.ContainsAny(c.ProxyPrefix, "?#") || strings.Contains(c.ProxyPrefix, "..")) {
		return nil, inference.ErrInvalid
	}
	if c.TimeoutSeconds <= 0 {
		c.TimeoutSeconds = 1800
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = time.Duration(c.TimeoutSeconds) * time.Second
	return &Client{c, &http.Client{Transport: tr, Timeout: time.Duration(c.TimeoutSeconds) * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, anchor}, nil
}
func (c *Client) endpoint(path, model string, control bool) string {
	base := c.cfg.BaseURL
	if control && c.cfg.ControlURL != "" {
		return strings.TrimRight(c.cfg.ControlURL, "/") + path
	}
	if c.cfg.ProxyPrefix != "" {
		if model == "" {
			model = c.anchor
		}
		base = strings.TrimRight(base, "/") + strings.TrimRight(c.cfg.ProxyPrefix, "/") + "/" + url.PathEscape(model)
	}
	return strings.TrimRight(base, "/") + path
}
func (c *Client) request(ctx context.Context, method, path, model string, control bool, body io.Reader, typ string, contentLength ...int64) (*http.Response, error) {
	if c.cfg.BaseURL == "" {
		return nil, inference.ErrUnavailable
	}
	r, err := http.NewRequestWithContext(ctx, method, c.endpoint(path, model, control), body)
	if err != nil {
		return nil, inference.ErrInvalid
	}
	if len(contentLength) != 0 {
		r.ContentLength = contentLength[0]
	}
	if c.cfg.APIKey != "" {
		r.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	}
	if typ != "" {
		r.Header.Set("Content-Type", typ)
	}
	resp, err := c.http.Do(r)
	if err != nil {
		return nil, &inference.Failure{Code: "upstream_transport", Uncertain: method == "POST"}
	}
	if resp.StatusCode != 200 {
		defer resp.Body.Close()
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		code := "upstream_rejected"
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			code = "upstream_unauthorized"
		}
		if resp.StatusCode == 503 {
			code = "upstream_busy"
		}
		if resp.StatusCode == 404 {
			code = "upstream_not_found"
		}
		return nil, &inference.Failure{Code: code, Uncertain: method == "POST" && resp.StatusCode >= 500}
	}
	return resp, nil
}
func readJSON(resp *http.Response, v any, limit int64) error {
	defer resp.Body.Close()
	typ, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if typ != "application/json" {
		return &inference.Failure{Code: "invalid_upstream_content_type", Uncertain: true}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return &inference.Failure{Code: "upstream_response_incomplete", Uncertain: true}
	}
	if int64(len(b)) > limit {
		return &inference.Failure{Code: "upstream_response_too_large", Uncertain: true}
	}
	if json.Unmarshal(b, v) != nil {
		return &inference.Failure{Code: "invalid_upstream_response", Uncertain: true}
	}
	return nil
}
func (c *Client) Health(ctx context.Context) (inference.Health, error) {
	var h inference.Health
	resp, err := c.request(ctx, "GET", "/health", "", true, nil, "")
	if err == nil {
		err = readJSON(resp, &h, 1<<20)
	}
	return h, err
}
func (c *Client) Models(ctx context.Context) ([]inference.Model, error) {
	var reply struct {
		Data []inference.Model `json:"data"`
	}
	resp, err := c.request(ctx, "GET", "/v1/models", "", true, nil, "")
	if err == nil {
		err = readJSON(resp, &reply, 4<<20)
	}
	if reply.Data == nil && err == nil {
		err = &inference.Failure{Code: "invalid_upstream_response", Uncertain: true}
	}
	return reply.Data, err
}
func (c *Client) Control(ctx context.Context, action string, m inference.Model) error {
	path := "/v1/tasks/unload_models"
	payload, _ := json.Marshal(map[string]any{"model_ids": []string{m.ID}})
	if action == "load" {
		h, err := c.Health(ctx)
		if err != nil {
			return err
		}
		if !h.Management || len(m.Registration) == 0 {
			return inference.ErrCapability
		}
		path = "/v1/models/load"
		payload = m.Registration
	} else if action != "unload" {
		return inference.ErrInvalid
	}
	resp, err := c.request(ctx, "POST", path, m.ID, true, bytes.NewReader(payload), "application/json")
	if err != nil {
		return err
	}
	var result struct {
		ID       string   `json:"id"`
		Loaded   bool     `json:"loaded"`
		NotFound []string `json:"not_found"`
		Unloaded []string `json:"unloaded"`
	}
	if err = readJSON(resp, &result, 1<<20); err != nil {
		return err
	}
	if action == "load" && (result.ID != m.ID || !result.Loaded) {
		return &inference.Failure{Code: "model_load_failed"}
	}
	if action == "unload" && !slices.Contains(result.Unloaded, m.ID) && !slices.Contains(result.NotFound, m.ID) {
		return &inference.Failure{Code: "invalid_upstream_response", Uncertain: true}
	}
	if len(result.NotFound) > 0 {
		return inference.ErrNotFound
	}
	return nil
}

type details struct {
	Text       *string `json:"text"`
	Language   *string `json:"language"`
	SampleRate int64   `json:"sample_rate"`
	Words      []struct {
		Word       string   `json:"word"`
		Start      int64    `json:"start_sample"`
		End        int64    `json:"end_sample"`
		Confidence *float64 `json:"confidence"`
	} `json:"words"`
	Timing struct {
		Duration *float64 `json:"audio_duration_ms"`
	} `json:"timing"`
	Type string `json:"type"`
}

func (c *Client) Transcribe(ctx context.Context, m inference.Model, o inference.Options, file *os.File) (inference.Result, error) {
	// Give proxies a known length without buffering the audio. Large chunked
	// uploads can be rejected/reset along the audio.cpp gateway path.
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return inference.Result{}, &inference.Failure{Code: "prepared_audio_unavailable"}
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return inference.Result{}, &inference.Failure{Code: "prepared_audio_unavailable"}
	}
	var envelope bytes.Buffer
	writer := multipart.NewWriter(&envelope)
	opts := map[string]any{"return_timestamps": o.WordTimestamps}
	if o.Language != "" {
		opts["language"] = o.Language
	}
	if o.MaxTokens != 0 {
		opts["max_tokens"] = o.MaxTokens
	}
	if o.ChunkMode != "" {
		opts["audio_chunk_mode"] = o.ChunkMode
	}
	if o.ChunkSeconds != 0 {
		opts["audio_chunk_duration_sec"] = o.ChunkSeconds
	}
	raw, err := json.Marshal(opts)
	if err != nil {
		return inference.Result{}, inference.ErrInvalid
	}
	for _, field := range [][2]string{{"model", m.ID}, {"options", string(raw)}, {"stream", map[bool]string{true: "true", false: "false"}[m.Mode == "streaming"]}} {
		if err = writer.WriteField(field[0], field[1]); err != nil {
			return inference.Result{}, err
		}
	}
	if _, err = writer.CreateFormFile("file", "input.wav"); err != nil {
		return inference.Result{}, err
	}
	header := bytes.Clone(envelope.Bytes())
	envelope.Reset()
	if err = writer.Close(); err != nil {
		return inference.Result{}, err
	}
	footer := envelope.Bytes()
	body := io.MultiReader(bytes.NewReader(header), io.LimitReader(file, info.Size()), bytes.NewReader(footer))
	resp, err := c.request(ctx, "POST", "/v1/audio/transcriptions/details", m.ID, false, body, writer.FormDataContentType(), int64(len(header))+info.Size()+int64(len(footer)))
	if err != nil {
		return inference.Result{}, err
	}
	var d details
	if m.Mode == "streaming" {
		defer resp.Body.Close()
		typ, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		if typ != "text/event-stream" {
			return inference.Result{}, &inference.Failure{Code: "invalid_upstream_content_type", Uncertain: true}
		}
		limited := io.LimitReader(resp.Body, (16<<20)+1)
		scan := bufio.NewScanner(limited)
		scan.Buffer(make([]byte, 4096), 8<<20)
		found := false
		var size int
		for scan.Scan() {
			line := scan.Text()
			size += len(line) + 1
			if size > 16<<20 {
				return inference.Result{}, &inference.Failure{Code: "upstream_response_too_large", Uncertain: true}
			}
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if payload == "[DONE]" {
				break
			}
			var event details
			if json.Unmarshal([]byte(payload), &event) != nil {
				return inference.Result{}, &inference.Failure{Code: "invalid_upstream_response", Uncertain: true}
			}
			if event.Type == "error" {
				return inference.Result{}, &inference.Failure{Code: "upstream_inference_failed"}
			}
			if event.Type == "transcript.text.done" {
				d = event
				found = true
			}
		}
		if scan.Err() != nil || !found {
			return inference.Result{}, &inference.Failure{Code: "upstream_response_incomplete", Uncertain: true}
		}
	} else if err = readJSON(resp, &d, 16<<20); err != nil {
		return inference.Result{}, err
	}
	if d.Text == nil || len(*d.Text) > 4<<20 || len(d.Words) > 100000 {
		return inference.Result{}, &inference.Failure{Code: "invalid_upstream_response", Uncertain: true}
	}
	result := inference.Result{Text: *d.Text, Language: d.Language, Words: []inference.Word{}}
	if d.Timing.Duration != nil {
		duration := *d.Timing.Duration
		if math.IsNaN(duration) || math.IsInf(duration, 0) || duration < 0 || duration > 86400000 {
			return result, &inference.Failure{Code: "invalid_upstream_timing"}
		}
		v := int64(math.Round(duration))
		result.DurationMS = &v
	}
	for _, w := range d.Words {
		if d.SampleRate <= 0 || d.SampleRate > 384000 || w.Start < 0 || w.End < w.Start || w.End > 86400*d.SampleRate {
			return result, &inference.Failure{Code: "invalid_upstream_timing"}
		}
		if w.Confidence != nil && (math.IsNaN(*w.Confidence) || math.IsInf(*w.Confidence, 0)) {
			return result, &inference.Failure{Code: "invalid_upstream_response", Uncertain: true}
		}
		if o.WordTimestamps {
			result.Words = append(result.Words, inference.Word{Word: w.Word, StartMS: w.Start * 1000 / d.SampleRate, EndMS: w.End * 1000 / d.SampleRate, Confidence: w.Confidence})
		}
	}
	return result, nil
}
