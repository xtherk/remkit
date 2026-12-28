//go:build darwin

package svc

import (
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func darwinLabel(name string) string {
	return "com.remkit." + name
}

func darwinDomain(system bool) string {
	if system {
		return "system"
	}
	return fmt.Sprintf("gui/%d", os.Getuid())
}

func darwinPlistPath(s Spec) (string, error) {
	fileName := darwinLabel(s.Name) + ".plist"
	if s.System {
		return filepath.Join("/Library/LaunchDaemons", fileName), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", fileName), nil
}

func darwinBackend(s Spec) string {
	if s.System {
		return "launchd-system"
	}
	return "launchd-user"
}

func xmlEscape(v string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(v))
	return b.String()
}

func Install(s Spec) (Status, error) {
	if err := ValidateSpec(&s); err != nil {
		return Status{}, err
	}
	if err := os.MkdirAll(s.LogDir, 0o755); err != nil {
		return Status{}, fmt.Errorf("create log dir: %w", err)
	}
	plistPath, err := darwinPlistPath(s)
	if err != nil {
		return Status{}, err
	}
	if err := os.MkdirAll(filepath.Dir(plistPath), 0o755); err != nil {
		return Status{}, fmt.Errorf("create launchd dir: %w", err)
	}

	outPath, errPath := LogPaths(s)
	var progArgs strings.Builder
	progArgs.WriteString(fmt.Sprintf("    <string>%s</string>\n", xmlEscape(s.ExePath)))
	for _, a := range s.Args {
		progArgs.WriteString(fmt.Sprintf("    <string>%s</string>\n", xmlEscape(a)))
	}

	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>ProgramArguments</key>
  <array>
%s  </array>
  <key>WorkingDirectory</key>
  <string>%s</string>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>StandardOutPath</key>
  <string>%s</string>
  <key>StandardErrorPath</key>
  <string>%s</string>
</dict>
</plist>
`, xmlEscape(darwinLabel(s.Name)), progArgs.String(), xmlEscape(s.WorkDir), xmlEscape(outPath), xmlEscape(errPath))

	if err := os.WriteFile(plistPath, []byte(plist), 0o644); err != nil {
		return Status{}, fmt.Errorf("write plist %s: %w", plistPath, err)
	}

	dom := darwinDomain(s.System)
	_ = exec.Command("launchctl", "bootout", dom, plistPath).Run()
	if out, err := exec.Command("launchctl", "bootstrap", dom, plistPath).CombinedOutput(); err != nil {
		// Fallback for older macOS launchctl
		if out2, err2 := exec.Command("launchctl", "load", "-w", plistPath).CombinedOutput(); err2 != nil {
			return Status{}, fmt.Errorf("launchctl bootstrap: %v (%s); load: %v (%s)", err, strings.TrimSpace(string(out)), err2, strings.TrimSpace(string(out2)))
		}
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
	plistPath, err := darwinPlistPath(s)
	if err != nil {
		return err
	}
	dom := darwinDomain(s.System)
	_ = exec.Command("launchctl", "bootout", dom, plistPath).Run()
	_ = exec.Command("launchctl", "unload", "-w", plistPath).Run()
	if err := os.Remove(plistPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove plist %s: %w", plistPath, err)
	}
	return nil
}

func Start(s Spec) (Status, error) {
	if err := ValidateSpec(&s); err != nil {
		return Status{}, err
	}
	plistPath, err := darwinPlistPath(s)
	if err != nil {
		return Status{}, err
	}
	dom := darwinDomain(s.System)
	target := dom + "/" + darwinLabel(s.Name)
	if err := exec.Command("launchctl", "kickstart", "-k", target).Run(); err != nil {
		if out, berr := exec.Command("launchctl", "bootstrap", dom, plistPath).CombinedOutput(); berr != nil {
			return Status{}, fmt.Errorf("launchctl start %s: %v (%s)", target, berr, strings.TrimSpace(string(out)))
		}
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
	plistPath, err := darwinPlistPath(s)
	if err != nil {
		return err
	}
	dom := darwinDomain(s.System)
	_ = exec.Command("launchctl", "bootout", dom, plistPath).Run()
	return nil
}

func Restart(s Spec) (Status, error) {
	if err := Stop(s); err != nil {
		return Status{}, err
	}
	time.Sleep(250 * time.Millisecond)
	return Start(s)
}

func GetStatus(s Spec) (Status, error) {
	if err := ValidateSpec(&s); err != nil {
		return Status{}, err
	}
	plistPath, err := darwinPlistPath(s)
	if err != nil {
		return Status{}, err
	}
	outPath, errPath := LogPaths(s)
	_, statErr := os.Stat(plistPath)
	st := Status{
		Name:       s.Name,
		Backend:    darwinBackend(s),
		Installed:  statErr == nil,
		UnitPath:   plistPath,
		LogOutPath: outPath,
		LogErrPath: errPath,
	}
	label := darwinLabel(s.Name)
	if out, err := exec.Command("launchctl", "list").Output(); err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 3 && fields[2] == label {
				if pid, perr := strconv.Atoi(fields[0]); perr == nil && pid > 0 {
					st.Running = true
					st.PID = pid
				}
				break
			}
		}
	}
	if st.Running && s.HealthCheck != nil {
		st.Healthy, st.Detail = s.HealthCheck()
	}
	return st, nil
}
