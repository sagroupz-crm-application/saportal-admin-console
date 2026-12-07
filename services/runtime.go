// Package services — runtime.go: live control of managed services.
// Talks to systemd for lifecycle, /proc for resource usage, HTTP for health,
// journalctl for logs, and git+shell for pull-and-rebuild deploys. Every
// probe degrades gracefully off-Linux so the console also runs on Windows
// for development (actions report "unsupported" instead of failing).
package services

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Runtime carries the OS helpers; methods are safe for concurrent use.
type Runtime struct {
	// Sudo optionally prefixes systemctl/journalctl (e.g. "sudo -n").
	Sudo string
}

// Linux reports whether OS-level control (systemd, journalctl, /proc) works.
func (rt Runtime) Linux() bool { return runtime.GOOS == "linux" }

func (rt Runtime) systemctl(args ...string) *exec.Cmd {
	full := append([]string{}, args...)
	if rt.Sudo != "" {
		full = append(strings.Fields(rt.Sudo), full...)
		return exec.Command(full[0], full[1:]...)
	}
	return exec.Command("systemctl", full...)
}

func (rt Runtime) journalctl(args ...string) *exec.Cmd {
	full := append([]string{}, args...)
	if rt.Sudo != "" {
		full = append(strings.Fields(rt.Sudo), full...)
		return exec.Command(full[0], full[1:]...)
	}
	return exec.Command("journalctl", full...)
}

// Status is the live snapshot of one service shown on the dashboard.
type Status struct {
	Name        string    `json:"name"`
	Active      bool      `json:"active"`
	Sub         string    `json:"sub"` // running | failed | inactive | ...
	PID         int       `json:"pid,omitempty"`
	UptimeSec   int64     `json:"uptime_sec,omitempty"`
	CPUShare    float64   `json:"cpu_percent,omitempty"` // 0-100, n/a off-Linux
	MemRSSBytes uint64    `json:"mem_rss_bytes,omitempty"`
	Health      string    `json:"health,omitempty"` // ok | fail | n/a
	HealthCode  int       `json:"health_code,omitempty"`
	CheckedAt   time.Time `json:"checked_at"`
	Unsupported bool      `json:"unsupported,omitempty"` // control unavailable (off-Linux)
}

// Probe reads systemd state, resources and health for one service.
func (rt Runtime) Probe(s Service) Status {
	st := Status{Name: s.Name, CheckedAt: time.Now()}
	if !rt.Linux() {
		st.Unsupported = true
		st.Sub = "unsupported-os"
		st.Health = "n/a"
		return st
	}
	out, err := rt.systemctl("show", s.Unit,
		"--property=ActiveState,SubState,MainPID,ActiveEnterTimestamp", "--no-page").Output()
	if err != nil {
		msg := err.Error()
		if ee, ok := err.(*exec.ExitError); ok {
			msg += " | stderr: " + string(ee.Stderr)
		}
		if len(msg) > 180 {
			msg = msg[:180]
		}
		st.Sub = "unit-missing: " + msg
		st.Health = "n/a"
		return st
	}
	for _, line := range strings.Split(string(out), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch k {
		case "ActiveState":
			st.Active = v == "active"
		case "SubState":
			st.Sub = v
		case "MainPID":
			st.PID, _ = strconv.Atoi(v)
		case "ActiveEnterTimestamp":
			if t, err := time.Parse("Mon 2006-01-02 15:04:05 MST", v); err == nil {
				st.UptimeSec = int64(time.Since(t).Seconds())
			}
		}
	}
	if st.PID > 0 {
		st.CPUShare, st.MemRSSBytes = processStats(st.PID)
	}
	if url := s.HealthURL(); url != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		res, err := http.DefaultClient.Do(req)
		cancel()
		if err != nil {
			st.Health = "fail"
		} else {
			st.HealthCode = res.StatusCode
			if res.StatusCode >= 200 && res.StatusCode < 300 {
				st.Health = "ok"
			} else {
				st.Health = "fail"
			}
			_ = res.Body.Close()
		}
	} else {
		st.Health = "n/a"
	}
	return st
}

// processStats reads CPU% (since-boot share is approximated by ps) and RSS
// from /proc/<pid>. Best-effort: zeros on any read failure.
func processStats(pid int) (cpu float64, rss uint64) {
	out, err := exec.Command("ps", "-o", "%cpu=,rss=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0, 0
	}
	fields := strings.Fields(string(out))
	if len(fields) >= 2 {
		cpu, _ = strconv.ParseFloat(fields[0], 64)
		kb, _ := strconv.ParseUint(fields[1], 10, 64)
		rss = kb * 1024
	}
	return cpu, rss
}

// ActionResult reports the outcome of a lifecycle action.
type ActionResult struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
	At      time.Time `json:"at"`
}

// Start / Stop / Restart ask systemd to change the unit state.
func (rt Runtime) Start(s Service) ActionResult    { return rt.action("start", s) }
func (rt Runtime) Stop(s Service) ActionResult     { return rt.action("stop", s) }
func (rt Runtime) Restart(s Service) ActionResult  { return rt.action("restart", s) }

func (rt Runtime) action(verb string, s Service) ActionResult {
	res := ActionResult{At: time.Now()}
	if !rt.Linux() {
		res.Message = "service control requires Linux (systemd)"
		return res
	}
	out, err := rt.systemctl(verb, s.Unit).CombinedOutput()
	if err != nil {
		res.Message = strings.TrimSpace(string(out))
		if res.Message == "" {
			res.Message = err.Error()
		}
		return res
	}
	res.OK = true
	res.Message = fmt.Sprintf("%s %s: done", verb, s.Unit)
	return res
}

// LogsSnapshot returns the most recent journal lines for a service.
func (rt Runtime) LogsSnapshot(s Service, lines int) (string, error) {
	if !rt.Linux() {
		return "", fmt.Errorf("journal logs require Linux (systemd)")
	}
	if lines <= 0 || lines > 5000 {
		lines = 300
	}
	out, err := rt.journalctl("-u", s.Unit, "-n", strconv.Itoa(lines), "--no-pager", "--output=short-iso").Output()
	return string(out), err
}

// StreamLogs writes journal lines as they appear until ctx is cancelled or
// the client disconnects.
func (rt Runtime) StreamLogs(ctx context.Context, s Service, w io.Writer) error {
	if !rt.Linux() {
		return fmt.Errorf("journal logs require Linux (systemd)")
	}
	cmd := rt.journalctl("-u", s.Unit, "-f", "-n", "0", "--output=short-iso")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	done := make(chan struct{})
	go func() { select { case <-ctx.Done(): _ = cmd.Process.Kill(); case <-done: } }()
	sc := bufio.NewScanner(stdout)
	buf := make([]byte, 0, 64*1024)
	sc.Buffer(buf, 1024*1024)
	for sc.Scan() {
		if _, err := fmt.Fprintln(w, sc.Text()); err != nil {
			close(done)
			return err
		}
		if f, ok := w.(interface{ Flush() }); ok {
			f.Flush()
		}
	}
	close(done)
	return sc.Err()
}

// DeployEvent is one step in a pull-and-restart pipeline.
type DeployEvent struct {
	Step      string    `json:"step"` // pull | build | restart | health
	OK        bool      `json:"ok"`
	Message   string    `json:"message"`
	At        time.Time `json:"at"`
}

// DeployRecord is the full outcome of one deploy attempt, kept in memory.
type DeployRecord struct {
	Service string        `json:"service"`
	Started time.Time     `json:"started"`
	Ended   *time.Time    `json:"ended,omitempty"`
	Success bool          `json:"success"`
	Events  []DeployEvent `json:"events"`
}

// Deployer runs git pull → build → restart → health check, recording history.
type Deployer struct {
	mu      sync.Mutex
	history map[string][]*DeployRecord // service → newest first
	running map[string]bool
}

func NewDeployer() *Deployer {
	return &Deployer{history: map[string][]*DeployRecord{}, running: map[string]bool{}}
}

// Running reports whether a deploy is in progress for the service.
func (d *Deployer) Running(name string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.running[name]
}

// History returns the newest records for a service (all when n <= 0).
func (d *Deployer) History(name string, n int) []*DeployRecord {
	d.mu.Lock()
	defer d.mu.Unlock()
	records := d.history[name]
	if n > 0 && len(records) > n {
		records = records[:n]
	}
	out := make([]*DeployRecord, len(records))
	copy(out, records)
	return out
}

func runStep(ctx context.Context, dir string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// Deploy runs the pipeline asynchronously; status is visible via History.
func (d *Deployer) Deploy(ctx context.Context, rt Runtime, s Service) (*DeployRecord, error) {
	if s.GitRepo == "" {
		return nil, fmt.Errorf("service %s has no git_repo configured", s.Name)
	}
	d.mu.Lock()
	if d.running[s.Name] {
		d.mu.Unlock()
		return nil, fmt.Errorf("a deploy is already running for %s", s.Name)
	}
	d.running[s.Name] = true
	rec := &DeployRecord{Service: s.Name, Started: time.Now(), Events: []DeployEvent{}}
	d.history[s.Name] = append([]*DeployRecord{rec}, d.history[s.Name]...)
	if len(d.history[s.Name]) > 20 {
		d.history[s.Name] = d.history[s.Name][:20]
	}
	d.mu.Unlock()

	go d.run(ctx, rt, s, rec)
	return rec, nil
}

func (d *Deployer) run(ctx context.Context, rt Runtime, s Service, rec *DeployRecord) {
	defer func() {
		d.mu.Lock()
		d.running[s.Name] = false
		now := time.Now()
		rec.Ended = &now
		d.mu.Unlock()
	}()
	push := func(step string, ok bool, msg string) {
		d.mu.Lock()
		rec.Events = append(rec.Events, DeployEvent{Step: step, OK: ok, Message: msg, At: time.Now()})
		d.mu.Unlock()
		if !ok {
			rec.Success = false
		}
	}
	rec.Success = true

	// 1. Pull (clone first when the directory has no checkout yet).
	stepCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	if _, err := os.Stat(s.Dir); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(s.Dir, 0o755); err != nil {
			push("pull", false, err.Error())
			return
		}
		out, err := runStep(stepCtx, "", "git", "clone", "--branch", defaultBranch(s.GitBranch), s.GitRepo, s.Dir)
		if err != nil {
			push("pull", false, out)
			return
		}
		push("pull", true, "cloned "+s.GitRepo)
	} else {
		branch := defaultBranch(s.GitBranch)
		if _, err := runStep(stepCtx, s.Dir, "git", "fetch", "origin", branch); err != nil {
			push("pull", false, "git fetch failed")
			return
		}
		out, err := runStep(stepCtx, s.Dir, "git", "reset", "--hard", "origin/"+branch)
		if err != nil {
			push("pull", false, out)
			return
		}
		head, _ := runStep(stepCtx, s.Dir, "git", "log", "-1", "--oneline")
		push("pull", true, "at "+head)
	}

	// 2. Build (optional).
	if strings.TrimSpace(s.BuildCommand) != "" {
		buildCtx, cancelBuild := context.WithTimeout(ctx, 15*time.Minute)
		out, err := runStep(buildCtx, s.Dir, shellFor(), shellFlag(), s.BuildCommand)
		cancelBuild()
		if err != nil {
			push("build", false, lastLines(out, 6))
			return
		}
		push("build", true, lastLines(out, 2))
	}

	// 3. Restart.
	if !rt.Linux() {
		push("restart", false, "restart requires Linux (systemd)")
		return
	}
	res := rt.Restart(s)
	push("restart", res.OK, res.Message)
	if !res.OK {
		return
	}

	// 4. Health check with timeout.
	if url := s.HealthURL(); url != "" {
		deadline := time.Now().Add(60 * time.Second)
		for {
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			if res, err := http.DefaultClient.Do(req); err == nil {
				_ = res.Body.Close()
				if res.StatusCode >= 200 && res.StatusCode < 300 {
					push("health", true, fmt.Sprintf("%s → %d", url, res.StatusCode))
					return
				}
			}
			if time.Now().After(deadline) {
				push("health", false, "no healthy response within 60s")
				return
			}
			select {
			case <-ctx.Done():
				push("health", false, "cancelled")
				return
			case <-time.After(2 * time.Second):
			}
		}
	}
	push("health", true, "no health endpoint configured; restart accepted")
}

func defaultBranch(b string) string {
	if strings.TrimSpace(b) == "" {
		return "main"
	}
	return b
}

func shellFor() string {
	if runtime.GOOS == "windows" {
		return "cmd"
	}
	return "sh"
}

func shellFlag() string {
	if runtime.GOOS == "windows" {
		return "/c"
	}
	return "-c"
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) == 0 || strings.TrimSpace(s) == "" {
		return "(no output)"
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	out := strings.Join(lines, " ⏎ ")
	if len(out) > 600 {
		out = "…" + out[len(out)-600:]
	}
	return out
}
