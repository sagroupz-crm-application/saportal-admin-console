// Package handler — REST API for the admin console: dynamic service catalog,
// lifecycle control, log streaming (SSE), and pull-and-restart deploys.
package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"admin-console/config"
	"admin-console/services"
)

// Handler holds the console's dependencies.
type Handler struct {
	Cfg      config.Config
	Registry *services.Registry
	Runtime  services.Runtime
	Deployer *services.Deployer
}

// JSON writes a JSON response.
func JSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// Error writes an error envelope matching the other SA services.
func Error(w http.ResponseWriter, status int, code, message string) {
	JSON(w, status, map[string]any{"error": map[string]any{"code": code, "message": message}})
}

// Auth enforces the bearer token on every /api request. The log stream uses
// server-sent events, which cannot set headers, so ?token= is also accepted
// there (the console binds to localhost; use a long random token in prod).
func (h *Handler) Auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if token == "" {
			token = r.URL.Query().Get("token")
		}
		if token == "" || token != h.Cfg.AdminToken {
			Error(w, http.StatusUnauthorized, "unauthorized", "missing or invalid admin token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func serviceFromPath(r *http.Request) string {
	return r.PathValue("name")
}

// Overview returns every service with its live status.
func (h *Handler) Overview(w http.ResponseWriter, r *http.Request) {
	type row struct {
		services.Service
		Status services.Status `json:"status"`
	}
	out := []row{}
	for _, s := range h.Registry.List() {
		if s.Disabled {
			continue
		}
		out = append(out, row{Service: s, Status: h.Runtime.Probe(s)})
	}
	JSON(w, http.StatusOK, map[string]any{"data": out, "at": time.Now()})
}

// ListServices returns the catalog (definitions only, no probing).
func (h *Handler) ListServices(w http.ResponseWriter, r *http.Request) {
	JSON(w, http.StatusOK, map[string]any{"data": h.Registry.List()})
}

// GetService returns one definition.
func (h *Handler) GetService(w http.ResponseWriter, r *http.Request) {
	s, ok := h.Registry.Get(serviceFromPath(r))
	if !ok {
		Error(w, http.StatusNotFound, "not_found", "service not found")
		return
	}
	JSON(w, http.StatusOK, map[string]any{"data": s})
}

// SaveService creates or updates a definition (JSON body = Service).
func (h *Handler) SaveService(w http.ResponseWriter, r *http.Request) {
	var s services.Service
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		Error(w, http.StatusBadRequest, "bad_request", "invalid JSON body: "+err.Error())
		return
	}
	if r.Method == http.MethodPost {
		if existing, exists := h.Registry.Get(s.Name); exists && existing.Name != "" {
			Error(w, http.StatusConflict, "conflict", "service already exists — use PUT to replace")
			return
		}
	}
	if err := h.Registry.Upsert(s); err != nil {
		Error(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	JSON(w, http.StatusOK, map[string]any{"data": s, "status": "saved"})
}

// DeleteService removes a definition from the catalog (unit is untouched).
func (h *Handler) DeleteService(w http.ResponseWriter, r *http.Request) {
	if !h.Registry.Remove(serviceFromPath(r)) {
		Error(w, http.StatusNotFound, "not_found", "service not found")
		return
	}
	JSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (h *Handler) mustService(w http.ResponseWriter, r *http.Request) (services.Service, bool) {
	s, ok := h.Registry.Get(serviceFromPath(r))
	if !ok {
		Error(w, http.StatusNotFound, "not_found", "service not found")
	}
	return s, ok
}

// Start / Stop / Restart forward lifecycle verbs to systemd.
func (h *Handler) Start(w http.ResponseWriter, r *http.Request)   { h.action(w, r, h.Runtime.Start) }
func (h *Handler) Stop(w http.ResponseWriter, r *http.Request)    { h.action(w, r, h.Runtime.Stop) }
func (h *Handler) Restart(w http.ResponseWriter, r *http.Request) { h.action(w, r, h.Runtime.Restart) }

func (h *Handler) action(w http.ResponseWriter, r *http.Request, fn func(services.Service) services.ActionResult) {
	s, ok := h.mustService(w, r)
	if !ok {
		return
	}
	JSON(w, http.StatusOK, map[string]any{"data": fn(s)})
}

// Logs returns a recent journal snapshot.
func (h *Handler) Logs(w http.ResponseWriter, r *http.Request) {
	s, ok := h.mustService(w, r)
	if !ok {
		return
	}
	lines, _ := strconv.Atoi(r.URL.Query().Get("lines"))
	raw, err := h.Runtime.LogsSnapshot(s, lines)
	if err != nil {
		Error(w, http.StatusServiceUnavailable, "logs_unavailable", err.Error())
		return
	}
	JSON(w, http.StatusOK, map[string]any{"data": raw})
}

// LogStream is a server-sent-event feed of live journal lines.
func (h *Handler) LogStream(w http.ResponseWriter, r *http.Request) {
	s, ok := h.mustService(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	flusher, ok := w.(http.Flusher)
	if !ok {
		Error(w, http.StatusInternalServerError, "streaming_unsupported", "response writer cannot stream")
		return
	}
	write := func(line string) {
		_, _ = fmt.Fprintf(w, "data: %s\n\n", strconv.Quote(line))
		flusher.Flush()
	}
	write("— streaming logs for " + s.Unit + " —")
	err := h.Runtime.StreamLogs(r.Context(), s, sseWriter{write: write})
	if err != nil && !errors.Is(err, context.Canceled) {
		write("— stream ended: " + err.Error() + " —")
	}
}

// Deploy triggers the pull → build → restart → health pipeline.
func (h *Handler) Deploy(w http.ResponseWriter, r *http.Request) {
	s, ok := h.mustService(w, r)
	if !ok {
		return
	}
	rec, err := h.Deployer.Deploy(r.Context(), h.Runtime, s)
	if err != nil {
		Error(w, http.StatusConflict, "deploy_failed", err.Error())
		return
	}
	JSON(w, http.StatusAccepted, map[string]any{"data": rec})
}

// DeployStatus returns running state and recent history for a service.
func (h *Handler) DeployStatus(w http.ResponseWriter, r *http.Request) {
	name := serviceFromPath(r)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	JSON(w, http.StatusOK, map[string]any{
		"running":  h.Deployer.Running(name),
		"history":  h.Deployer.History(name, limit),
	})
}

// sseWriter adapts the journal stream to the SSE line writer.
type sseWriter struct {
	write func(string)
}

func (s sseWriter) Write(p []byte) (int, error) {
	s.write(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}
