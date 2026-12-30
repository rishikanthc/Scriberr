package audiocpp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"scriberr/internal/inference"
)

type transport func(*http.Request) (*http.Response, error)

func (t transport) RoundTrip(r *http.Request) (*http.Response, error) { return t(r) }
func response(typ, body string) *http.Response {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{typ}}, Body: io.NopCloser(strings.NewReader(body))}
}
func client(t *testing.T, fn transport) *Client {
	t.Helper()
	c, err := New(Config{BaseURL: "https://example.test", ProxyPrefix: "/upstream/asr", APIKey: "secret"}, "parakeet-tdt")
	if err != nil {
		t.Fatal(err)
	}
	c.http.Transport = fn
	return c
}
func input(t *testing.T) *os.File {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "input")
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("test input")
	f.Seek(0, 0)
	t.Cleanup(func() { f.Close() })
	return f
}
func TestMultipartAndTimestampNormalization(t *testing.T) {
	c := client(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/upstream/asr/parakeet-tdt/v1/audio/transcriptions/details" || r.Header.Get("Authorization") != "Bearer secret" {
			t.Error("incorrect route or auth")
		}
		mr, err := r.MultipartReader()
		if err != nil {
			t.Fatal(err)
		}
		fields := map[string]string{}
		for {
			part, e := mr.NextPart()
			if e == io.EOF {
				break
			}
			if e != nil {
				t.Fatal(e)
			}
			b, _ := io.ReadAll(part)
			fields[part.FormName()] = string(b)
		}
		if fields["model"] != "parakeet-tdt" || fields["file"] != "test input" || fields["stream"] != "false" {
			t.Error(fields)
		}
		return response("application/json", `{"text":"hello","sample_rate":16000,"words":[{"word":"hello","start_sample":3200,"end_sample":6400,"confidence":0.9}],"timing":{"audio_duration_ms":500}}`), nil
	})
	result, err := c.Transcribe(context.Background(), inference.Model{ID: "parakeet-tdt", Mode: "offline"}, inference.Options{WordTimestamps: true}, input(t))
	if err != nil || len(result.Words) != 1 || result.Words[0].StartMS != 200 || result.Words[0].EndMS != 400 {
		t.Fatal(result, err)
	}
}
func TestStreamingFinalAndInvalidResponses(t *testing.T) {
	for _, tc := range []struct {
		name, typ, body, mode string
		wantError             bool
	}{{"stream", "text/event-stream", "data: {\"type\":\"transcript.text.delta\",\"delta\":\"hi\"}\n\ndata: {\"type\":\"transcript.text.done\",\"text\":\"hi\",\"timing\":{}}\n\ndata: [DONE]\n\n", "streaming", false}, {"incomplete", "text/event-stream", "data: {\"type\":\"transcript.text.delta\"}\n\n", "streaming", true}, {"bad-time", "application/json", `{"text":"x","sample_rate":0,"words":[{"word":"x","start_sample":0,"end_sample":1}]}`, "offline", true}, {"html", "text/html", "<html>", "offline", true}, {"missing-text", "application/json", `{"timing":{}}`, "offline", true}, {"silence", "application/json", `{"text":"","timing":{}}`, "offline", false}} {
		t.Run(tc.name, func(t *testing.T) {
			c := client(t, func(r *http.Request) (*http.Response, error) {
				io.Copy(io.Discard, r.Body)
				return response(tc.typ, tc.body), nil
			})
			_, err := c.Transcribe(context.Background(), inference.Model{ID: "parakeet-tdt", Mode: tc.mode}, inference.Options{}, input(t))
			if (err != nil) != tc.wantError {
				t.Fatal(err)
			}
		})
	}
}
func TestControlCapabilitiesAndNoGlobalUnload(t *testing.T) {
	calls := []string{}
	c := client(t, func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.URL.Path)
		if r.Method == "GET" {
			return response("application/json", `{"status":"ok","ui_management":false}`), nil
		}
		b, _ := io.ReadAll(r.Body)
		if string(b) != `{"model_ids":["parakeet-tdt"]}` {
			t.Error(string(b))
		}
		return response("application/json", `{"unloaded":["parakeet-tdt"],"not_found":[]}`), nil
	})
	m := inference.Model{ID: "parakeet-tdt"}
	if err := c.Control(context.Background(), "load", m); !errors.Is(err, inference.ErrCapability) {
		t.Fatal(err)
	}
	if err := c.Control(context.Background(), "unload", m); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[1] != "/upstream/asr/parakeet-tdt/v1/tasks/unload_models" {
		t.Fatal(calls)
	}
}
func TestTransportUncertaintyAndRedirects(t *testing.T) {
	c := client(t, func(*http.Request) (*http.Response, error) { return nil, io.ErrUnexpectedEOF })
	_, err := c.Transcribe(context.Background(), inference.Model{ID: "parakeet-tdt"}, inference.Options{}, input(t))
	var f *inference.Failure
	if !errors.As(err, &f) || !f.Uncertain {
		t.Fatal(err)
	}
	calls := 0
	c = client(t, func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": []string{"https://other.test"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	if _, err = c.Health(context.Background()); err == nil || calls != 1 {
		t.Fatal("redirect followed", calls, err)
	}
}

func TestRejectOverflowingSampleRate(t *testing.T) {
	c := client(t, func(r *http.Request) (*http.Response, error) {
		_, _ = io.Copy(io.Discard, r.Body)
		return response("application/json", `{"text":"hello","sample_rate":9223372036854775807,"words":[{"word":"hello","start_sample":0,"end_sample":1}]}`), nil
	})
	_, err := c.Transcribe(context.Background(), inference.Model{ID: "parakeet-tdt", Mode: "offline"}, inference.Options{WordTimestamps: true}, input(t))
	if inference.Code(err) != "invalid_upstream_timing" {
		t.Fatal(err)
	}
}

func TestGatewayTimeoutQuarantinesRemoteWork(t *testing.T) {
	c := client(t, func(r *http.Request) (*http.Response, error) {
		_, _ = io.Copy(io.Discard, r.Body)
		resp := response("text/html", "gateway timeout")
		resp.StatusCode = 504
		return resp, nil
	})
	_, err := c.Transcribe(context.Background(), inference.Model{ID: "parakeet-tdt", Mode: "offline"}, inference.Options{}, input(t))
	var failure *inference.Failure
	if !errors.As(err, &failure) || !failure.Uncertain {
		t.Fatal(err)
	}
}

// Reproduce the proxy contract that failed with large chunked uploads: a known
// exact length, preserved multipart fields, and streaming file contents.
func TestLargeMultipartHasExactContentLength(t *testing.T) {
	file := input(t)
	const size = 75 << 20
	if err := file.Truncate(size); err != nil {
		t.Fatal(err)
	}
	c := client(t, func(r *http.Request) (*http.Response, error) {
		if r.ContentLength <= size || len(r.TransferEncoding) != 0 {
			t.Fatalf("unknown/chunked length: %d, %v", r.ContentLength, r.TransferEncoding)
		}
		count := &countingReader{Reader: r.Body}
		r.Body = io.NopCloser(count)
		parts, err := r.MultipartReader()
		if err != nil {
			t.Fatal(err)
		}
		var audioBytes int64
		for {
			part, err := parts.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			n, err := io.Copy(io.Discard, part)
			if err != nil {
				t.Fatal(err)
			}
			if part.FormName() == "file" {
				audioBytes = n
			}
		}
		_, _ = io.Copy(io.Discard, r.Body)
		if audioBytes != size || count.n != r.ContentLength {
			t.Fatalf("audio=%d body=%d declared=%d", audioBytes, count.n, r.ContentLength)
		}
		return response("application/json", `{"text":"ok"}`), nil
	})
	if _, err := c.Transcribe(context.Background(), inference.Model{ID: "parakeet-tdt", Mode: "offline"}, inference.Options{}, file); err != nil {
		t.Fatal(err)
	}
}

type countingReader struct {
	io.Reader
	n int64
}

func (r *countingReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.n += int64(n)
	return n, err
}
