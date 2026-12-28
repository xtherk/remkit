//go:build linux

package svc

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func linuxUnitPath(s Spec) (string, error) {
	if s.System {
		return filepath.Join("/etc/systemd/system", s.Name+".service"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "systemd", "user", s.Name+".service"), nil
}

func linuxSystemctl(system bool, args ...string) ([]byte, error) {
	full := args
	if !system {
		full = append([]string{"--user"}, args...)
	}
	return exec.Command("systemctl", full...).CombinedOutput()
}

func systemdEscapeArg(arg string) string {
	if arg == "" {
		return `""`
	}
	if !strings.ContainsAny(arg, " \t\n\"'\\$") {
		return arg
	}
	escaped := strings.ReplaceAll(arg, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return `"` + escaped + `"`
}

func linuxBackend(s Spec) string {
	if s.System {
		return "systemd-system"
	}
	return "systemd-user"
}

func Install(s Spec) (Status, error) {
	if err := ValidateSpec(&s); err != nil {
		return Status{}, err
	}
	if err := os.MkdirAll(s.LogDir, 0o755); err != nil {
		return Status{}, fmt.Errorf("create log dir: %w", err)
	}
	unitPath, err := linuxUnitPath(s)
	if err != nil {
		return Status{}, err
	}
	if err := os.MkdirAll(filepath.Dir(unitPath), 0o755); err != nil {
		return Status{}, fmt.Errorf("create systemd unit dir: %w", err)
	}

	outPath, errPath := LogPaths(s)
	var execParts []string
	execParts = append(execParts, systemdEscapeArg(s.ExePath))
	for _, a := range s.Args {
		execParts = append(execParts, systemdEscapeArg(a))
	}

	wantedBy := "default.target"
	if s.System {
		wantedBy = "multi-user.target"
	}
	desc := s.Description
	if desc == "" {
		desc = s.Name
	}

	unit := fmt.Sprintf(`[Unit]
Description=%s
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
WorkingDirectory=%s
ExecStart=%s
Restart=on-failure
RestartSec=3
StandardOutput=append:%s
StandardError=append:%s

[Install]
WantedBy=%s
`, desc, s.WorkDir, strings.Join(execParts, " "), outPath, errPath, wantedBy)

	if err := os.WriteFile(unitPath, []byte(unit), 0o644); err != nil {
		return Status{}, fmt.Errorf("write systemd unit %s: %w", unitPath, err)
	}
	if out, err := linuxSystemctl(s.System, "daemon-reload"); err != nil {
		return Status{}, fmt.Errorf("systemctl daemon-reload: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	if out, err := linuxSystemctl(s.System, "enable", "--now", s.Name+".service"); err != nil {
		return Status{}, fmt.Errorf("systemctl enable --now: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	if s.HealthCheck != nil {
		WaitReady(6*time.Second, s.HealthCheck)
	}
	return GetStatus(s)
}

func Uninstall(s Spec) error {
	if err := ValidateSpec(&s); err != nil {
		return err
	}
	_, _ = linuxSystemctl(s.System, "disable", "--now", s.Name+".service")
	unitPath, err := linuxUnitPath(s)
	if err != nil {
		return err
	}
	if err := os.Remove(unitPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove unit %s: %w", unitPath, err)
	}
	_, _ = linuxSystemctl(s.System, "daemon-reload")
	return nil
}

func Start(s Spec) (Status, error) {
	if err := ValidateSpec(&s); err != nil {
		return Status{}, err
	}
	if out, err := linuxSystemctl(s.System, "start", s.Name+".service"); err != nil {
		return Status{}, fmt.Errorf("systemctl start: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	if s.HealthCheck != nil {
		WaitReady(6*time.Second, s.HealthCheck)
	}
	return GetStatus(s)
}

func Stop(s Spec) error {
	if err := ValidateSpec(&s); err != nil {
		return err
	}
	if out, err := linuxSystemctl(s.System, "stop", s.Name+".service"); err != nil {
		return fmt.Errorf("systemctl stop: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func Restart(s Spec) (Status, error) {
	if err := ValidateSpec(&s); err != nil {
		return Status{}, err
	}
	if out, err := linuxSystemctl(s.System, "restart", s.Name+".service"); err != nil {
		return Status{}, fmt.Errorf("systemctl restart: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	if s.HealthCheck != nil {
		WaitReady(6*time.Second, s.HealthCheck)
	}
	return GetStatus(s)
}

func GetStatus(s Spec) (Status, error) {
	if err := ValidateSpec(&s); err != nil {
		return Status{}, err
	}
	unitPath, err := linuxUnitPath(s)
	if err != nil {
		return Status{}, err
	}
	outPath, errPath := LogPaths(s)
	_, statErr := os.Stat(unitPath)
	st := Status{
		Name:       s.Name,
		Backend:    linuxBackend(s),
		Installed:  statErr == nil,
		UnitPath:   unitPath,
		LogOutPath: outPath,
		LogErrPath: errPath,
	}
	if out, err := linuxSystemctl(s.System, "show", "-p", "ActiveState,MainPID", s.Name+".service"); err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(line, "ActiveState=") {
				st.Running = strings.TrimSpace(strings.TrimPrefix(line, "ActiveState=")) == "active"
			} else if strings.HasPrefix(line, "MainPID=") {
				if pid, perr := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "MainPID="))); perr == nil && pid > 0 {
					st.PID = pid
				}
			}
		}
	}
	if st.Running && s.HealthCheck != nil {
		st.Healthy, st.Detail = s.HealthCheck()
	}
	return st, nil
}
