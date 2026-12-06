// Package services — registry.go: dynamic, persisted service definitions.
// Everything the console manages is data, not code: adding a service means
// adding a JSON entry (via UI or API), never a redeploy of the console.
package services

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// Service is one manageable unit: a systemd service with optional source
// control and a build/deploy pipeline.
type Service struct {
	Name        string `json:"name"`                  // unique id, lowercase kebab
	Description string `json:"description,omitempty"` // what it does
	Dir         string `json:"dir"`                   // working dir (checkout location)
	Unit        string `json:"unit"`                  // systemd unit, e.g. saportal-gateway
	Port        int    `json:"port,omitempty"`        // tcp port for health probing
	HealthPath  string `json:"health_path,omitempty"` // default /healthz
	Group       string `json:"group,omitempty"`       // ui grouping: core | logic | edge

	// Optional git source — when set, "Pull & restart" is available.
	GitRepo   string `json:"git_repo,omitempty"`
	GitBranch string `json:"git_branch,omitempty"`

	// Optional build step run in Dir after a successful pull (shell form).
	// Empty means pull → restart only (e.g. interpreted/config-only services).
	BuildCommand string `json:"build_command,omitempty"`

	Disabled bool `json:"disabled,omitempty"` // excluded from actions/probes
}

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,48}$`)

// Validate enforces the shape a service definition must have.
func (s Service) Validate() error {
	s.Name = strings.TrimSpace(s.Name)
	if !namePattern.MatchString(s.Name) {
		return fmt.Errorf("name must be 2-49 chars of lowercase letters, digits and dashes")
	}
	if strings.TrimSpace(s.Dir) == "" {
		return fmt.Errorf("dir is required")
	}
	if strings.TrimSpace(s.Unit) == "" {
		return fmt.Errorf("unit is required")
	}
	if s.Port < 0 || s.Port > 65535 {
		return fmt.Errorf("port must be 0-65535")
	}
	return nil
}

// HealthURL composes the probe URL from host/port/path.
func (s Service) HealthURL() string {
	if s.Port == 0 {
		return ""
	}
	path := s.HealthPath
	if path == "" {
		path = "/healthz"
	}
	return fmt.Sprintf("http://127.0.0.1:%d%s", s.Port, path)
}

// Registry persists the service catalog as indented JSON on disk so edits
// through the API survive restarts and can be reviewed in git.
type Registry struct {
	mu   sync.RWMutex
	path string
	list []Service
}

// LoadRegistry reads the catalog file, or starts empty when missing.
func LoadRegistry(path string) (*Registry, error) {
	r := &Registry{path: path}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return nil, err
	}
	var list []Service
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	r.list = list
	return r, nil
}

func (r *Registry) persistLocked() error {
	if err := os.MkdirAll(filepath.Dir(r.path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(r.list, "", "  ")
	if err != nil {
		return err
	}
	tmp := r.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, r.path)
}

// List returns the catalog sorted by name.
func (r *Registry) List() []Service {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Service, len(r.list))
	copy(out, r.list)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Get returns one service by name.
func (r *Registry) Get(name string) (Service, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, s := range r.list {
		if s.Name == name {
			return s, true
		}
	}
	return Service{}, false
}

// Upsert inserts or replaces a service (validated; name is the key).
func (r *Registry) Upsert(s Service) error {
	if err := s.Validate(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.list {
		if r.list[i].Name == s.Name {
			r.list[i] = s
			return r.persistLocked()
		}
	}
	r.list = append(r.list, s)
	sort.Slice(r.list, func(i, j int) bool { return r.list[i].Name < r.list[j].Name })
	return r.persistLocked()
}

// Remove deletes a service from the catalog. It does NOT stop the unit.
func (r *Registry) Remove(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.list {
		if r.list[i].Name == name {
			r.list = append(r.list[:i], r.list[i+1:]...)
			_ = r.persistLocked()
			return true
		}
	}
	return false
}
