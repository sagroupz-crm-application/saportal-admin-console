// Package config loads the admin-console configuration from the environment.
package config

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// loadDotEnv populates environment variables from a .env file in the working
// directory when present. Real environment variables always win.
func loadDotEnv() {
	f, err := os.Open(".env")
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if k == "" {
			continue
		}
		if _, exists := os.LookupEnv(k); !exists {
			_ = os.Setenv(k, v)
		}
	}
}

// Config is the configuration for the admin console.
type Config struct {
	Env          string
	ServiceName  string
	HTTPPort     int
	BindHost     string
	AdminToken   string
	ServicesFile string
	ProbeInterval time.Duration
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func getint(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func getdur(key string, def time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}

// Load reads configuration for the admin console.
func Load() Config {
	loadDotEnv()
	return Config{
		Env:           getenv("APP_ENV", "dev"),
		ServiceName:   "admin-console",
		HTTPPort:      getint("HTTP_PORT", 8020),
		BindHost:      getenv("BIND_HOST", "127.0.0.1"),
		AdminToken:    getenv("ADMIN_TOKEN", "dev-admin-token"),
		ServicesFile:  getenv("SERVICES_FILE", "services.json"),
		ProbeInterval: getdur("PROBE_INTERVAL", 5*time.Second),
	}
}

// Addr returns the listen address for the HTTP server.
func (c Config) Addr() string { return fmt.Sprintf("%s:%d", c.BindHost, c.HTTPPort) }
