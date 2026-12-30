package httpapi

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
)

type response struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (w *response) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
		w.ResponseWriter.WriteHeader(status)
	}
}
func (w *response) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(200)
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += n
	return n, err
}
func (w *response) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func diagnostics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := uuid.NewString()
		w.Header().Set("X-Request-ID", id)
		rw := &response{ResponseWriter: w}
		start := time.Now()
		defer func() {
			if recovered := recover(); recovered != nil {
				slog.Error("request panic", "request_id", id)
				if rw.status == 0 {
					fail(rw, 500, "internal_error", "internal server error")
				}
			}
			status := rw.status
			if status == 0 {
				status = 200
			}
			slog.Info("http request", "request_id", id, "method", r.Method, "route", r.Pattern, "status", status, "bytes", rw.bytes, "elapsed_ms", time.Since(start).Milliseconds())
		}()
		next.ServeHTTP(rw, r)
	})
}
