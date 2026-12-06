// Package routes wires the admin-console HTTP endpoints.
package routes

import (
	"log/slog"
	"net/http"
	"time"

	"admin-console/handler"
	"admin-console/web"
)

// statusRecorder captures the response code for request logging.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) { r.status = code; r.ResponseWriter.WriteHeader(code) }

// Logger logs one line per request.
func Logger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: 200}
		next.ServeHTTP(rec, r)
		slog.Info("http", "method", r.Method, "path", r.URL.Path, "status", rec.status, "dur", time.Since(start).Round(time.Millisecond))
	})
}

// New builds the mux: static UI at /, token-protected API under /api/.
func New(h *handler.Handler) http.Handler {
	mux := http.NewServeMux()

	// API (token enforced).
	api := http.NewServeMux()
	mux.Handle("/api/", http.StripPrefix("/api", h.Auth(api)))

	api.HandleFunc("GET /v1/overview", h.Overview)
	api.HandleFunc("GET /v1/services", h.ListServices)
	api.HandleFunc("POST /v1/services", h.SaveService)
	api.HandleFunc("GET /v1/services/{name}", h.GetService)
	api.HandleFunc("PUT /v1/services/{name}", h.SaveService)
	api.HandleFunc("PATCH /v1/services/{name}", h.SaveService)
	api.HandleFunc("DELETE /v1/services/{name}", h.DeleteService)
	api.HandleFunc("POST /v1/services/{name}/start", h.Start)
	api.HandleFunc("POST /v1/services/{name}/stop", h.Stop)
	api.HandleFunc("POST /v1/services/{name}/restart", h.Restart)
	api.HandleFunc("GET /v1/services/{name}/logs", h.Logs)
	api.HandleFunc("GET /v1/services/{name}/logs/stream", h.LogStream)
	api.HandleFunc("POST /v1/services/{name}/deploy", h.Deploy)
	api.HandleFunc("GET /v1/services/{name}/deploy", h.DeployStatus)

	// Embedded web UI (single page).
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(web.IndexHTML)
	})

	return Logger(mux)
}
