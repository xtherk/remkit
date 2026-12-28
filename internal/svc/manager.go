package svc

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var validServiceNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,47}$`)

// Spec describes a managed background service (remkit-agent or remkit HTTP MCP).
type Spec struct {
	Name        string                // Service identifier, e.g. "remkit-agent" or "remkit-mcp"
	Description string                // Human-readable description
	ExePath     string                // Absolute path to executable
	Args        []string              // Arguments to run the actual server (e.g. ["--config", "..."])
	ConfigPath  string                // Absolute path to config file (used for process matching & startup args)
	WorkDir     string                // Working directory
	LogDir      string                // Directory for stdout/stderr log files
	System      bool                  // System-level service (requires admin/root) vs user-level (default)
	HealthCheck func() (bool, string) // Optional post-start health check returning (healthy, version/detail)
}

// Status reports the current installation and runtime status of a service.
type Status struct {
	Name       string `json:"name"`
	Backend    string `json:"backend"`
	Installed  bool   `json:"installed"`
	Running    bool   `json:"running"`
	PID        int    `json:"pid,omitempty"`
	Healthy    bool   `json:"healthy,omitempty"`
	Detail     string `json:"detail,omitempty"`
	UnitPath   string `json:"unit_path,omitempty"`
	LogOutPath string `json:"log_out_path,omitempty"`
	LogErrPath string `json:"log_err_path,omitempty"`
}

// ValidateSpec validates and normalizes paths in Spec.
func ValidateSpec(s *Spec) error {
	s.Name = strings.TrimSpace(s.Name)
	if !validServiceNameRe.MatchString(s.Name) {
		return fmt.Errorf("invalid service name %q (must match ^[a-zA-Z0-9][a-zA-Z0-9._-]{0,47}$)", s.Name)
	}
	if strings.TrimSpace(s.ExePath) == "" {
		exe, err := os.Executable()
		if err != nil {
			return fmt.Errorf("resolve executable: %w", err)
		}
		s.ExePath = exe
	}
	if abs, err := filepath.Abs(s.ExePath); err == nil {
		s.ExePath = abs
	}
	if strings.TrimSpace(s.WorkDir) == "" {
		s.WorkDir = filepath.Dir(s.ExePath)
	}
	if abs, err := filepath.Abs(s.WorkDir); err == nil {
		s.WorkDir = abs
	}
	if strings.TrimSpace(s.LogDir) == "" {
		s.LogDir = filepath.Join(s.WorkDir, "logs")
	}
	if abs, err := filepath.Abs(s.LogDir); err == nil {
		s.LogDir = abs
	}
	if strings.TrimSpace(s.ConfigPath) != "" {
		if abs, err := filepath.Abs(s.ConfigPath); err == nil {
			s.ConfigPath = abs
		}
	}
	return nil
}

// LogPaths returns the standard stdout and stderr log paths for a service.
func LogPaths(s Spec) (outLog, errLog string) {
	return filepath.Join(s.LogDir, s.Name+".out.log"), filepath.Join(s.LogDir, s.Name+".err.log")
}

// TailFile returns the last maxLines non-empty lines of a file, or empty string if missing.
func TailFile(path string, maxLines int) string {
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return ""
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if maxLines > 0 && len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n")
}
