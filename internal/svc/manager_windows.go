//go:build windows

package svc

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	windowsCreateNoWindow = 0x08000000
	windowsRunRegKey      = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
)

func winTaskName(name string) string {
	return `remkit\` + name
}

func winRunValueName(name string) string {
	return "remkit." + name
}

func winStateDir(s Spec) string {
	return filepath.Join(s.WorkDir, ".remkit-svc")
}

func winPIDPath(s Spec) string {
	return filepath.Join(winStateDir(s), s.Name+".pid")
}

func winVBSPath(s Spec) string {
	return filepath.Join(winStateDir(s), s.Name+"-launch.vbs")
}

func winBackend(s Spec) string {
	if s.System {
		return "windows-task-system"
	}
	return "windows-run-user"
}

func winUnitDisplay(s Spec) string {
	if s.System {
		return winTaskName(s.Name)
	}
	return windowsRunRegKey + `\` + winRunValueName(s.Name)
}

func winIsTaskInstalled(taskName string) bool {
	cmd := exec.Command("schtasks.exe", "/Query", "/TN", taskName)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Run() == nil
}

func winIsRunKeyInstalled(valueName string) bool {
	cmd := exec.Command("reg.exe", "query", windowsRunRegKey, "/v", valueName)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Run() == nil
}

func winIsInstalled(s Spec) bool {
	if s.System {
		return winIsTaskInstalled(winTaskName(s.Name))
	}
	return winIsRunKeyInstalled(winRunValueName(s.Name))
}

func winProcessAlive(pid int, expectedExeName string) bool {
	if pid <= 0 {
		return false
	}
	cmd := exec.Command("tasklist.exe", "/FI", fmt.Sprintf("PID eq %d", pid), "/FO", "CSV", "/NH")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	text := strings.ToLower(string(out))
	if !strings.Contains(text, fmt.Sprintf(`"%d"`, pid)) {
		return false
	}
	if expectedExeName != "" && !strings.Contains(text, strings.ToLower(expectedExeName)) {
		return false
	}
	return true
}

func winReadPID(s Spec) int {
	data, err := os.ReadFile(winPIDPath(s))
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return 0
	}
	if !winProcessAlive(pid, filepath.Base(s.ExePath)) {
		return 0
	}
	return pid
}

func winKillTree(pid int) error {
	if pid <= 0 {
		return nil
	}
	cmd := exec.Command("taskkill.exe", "/PID", strconv.Itoa(pid), "/T", "/F")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.CombinedOutput()
	if err != nil {
		// If already gone, treat as success.
		if !winProcessAlive(pid, "") {
			return nil
		}
		return fmt.Errorf("taskkill PID %d: %v (%s)", pid, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Install registers an auto-start Windows Scheduled Task (ONLOGON for interactive desktop support,
// or ONSTART under SYSTEM with --system) and immediately starts the service hidden in the background.
func Install(s Spec) (Status, error) {
	if err := ValidateSpec(&s); err != nil {
		return Status{}, err
	}
	if err := os.MkdirAll(winStateDir(s), 0o755); err != nil {
		return Status{}, fmt.Errorf("create service state dir: %w", err)
	}
	if err := os.MkdirAll(s.LogDir, 0o755); err != nil {
		return Status{}, fmt.Errorf("create log dir: %w", err)
	}

	// Build silent VBScript launcher that invokes "<exe> service start --name <name> [--config <cfg>] [--system]".
	// Using wscript.exe //B //Nologo ensures zero console window flash at logon.
	launchArgs := []string{"service", "start", "--name", s.Name}
	if s.ConfigPath != "" {
		launchArgs = append(launchArgs, "--config", s.ConfigPath)
	}
	if s.System {
		launchArgs = append(launchArgs, "--system")
	}
	var cmdLine strings.Builder
	cmdLine.WriteString(`"` + s.ExePath + `"`)
	for _, a := range launchArgs {
		cmdLine.WriteString(` "` + strings.ReplaceAll(a, `"`, `""`) + `"`)
	}
	vbsEscape := strings.ReplaceAll(cmdLine.String(), `"`, `""`)
	vbsContent := fmt.Sprintf("Set sh = CreateObject(\"WScript.Shell\")\r\nsh.CurrentDirectory = \"%s\"\r\nsh.Run \"%s\", 0, False\r\n",
		strings.ReplaceAll(s.WorkDir, `"`, `""`), vbsEscape)

	vbsPath := winVBSPath(s)
	if err := os.WriteFile(vbsPath, []byte(vbsContent), 0o644); err != nil {
		return Status{}, fmt.Errorf("write launcher script: %w", err)
	}

	launchCmd := fmt.Sprintf(`wscript.exe //B //Nologo "%s"`, vbsPath)
	if s.System {
		taskName := winTaskName(s.Name)
		schArgs := []string{"/Create", "/TN", taskName, "/TR", launchCmd, "/SC", "ONSTART", "/RU", "SYSTEM", "/F"}
		cmd := exec.Command("schtasks.exe", schArgs...)
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		if out, err := cmd.CombinedOutput(); err != nil {
			return Status{}, fmt.Errorf("register system scheduled task %q (requires Administrator): %v (%s)", taskName, err, strings.TrimSpace(string(out)))
		}
	} else {
		valName := winRunValueName(s.Name)
		cmd := exec.Command("reg.exe", "add", windowsRunRegKey, "/v", valName, "/t", "REG_SZ", "/d", launchCmd, "/f")
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		if out, err := cmd.CombinedOutput(); err != nil {
			return Status{}, fmt.Errorf("register user logon entry %q: %v (%s)", valName, err, strings.TrimSpace(string(out)))
		}
	}

	return Start(s)
}

// Uninstall stops the running service, removes auto-start registration, and cleans up
// launcher and PID files cleanly (preserving user config.json / agent.json).
func Uninstall(s Spec) error {
	if err := ValidateSpec(&s); err != nil {
		return err
	}
	_ = Stop(s)

	if s.System {
		taskName := winTaskName(s.Name)
		if winIsTaskInstalled(taskName) {
			cmd := exec.Command("schtasks.exe", "/Delete", "/TN", taskName, "/F")
			cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
			if out, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("delete scheduled task %q: %v (%s)", taskName, err, strings.TrimSpace(string(out)))
			}
		}
	} else {
		valName := winRunValueName(s.Name)
		if winIsRunKeyInstalled(valName) {
			cmd := exec.Command("reg.exe", "delete", windowsRunRegKey, "/v", valName, "/f")
			cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
			if out, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("delete user logon entry %q: %v (%s)", valName, err, strings.TrimSpace(string(out)))
			}
		}
	}

	_ = os.Remove(winVBSPath(s))
	_ = os.Remove(winPIDPath(s))
	// Remove .remkit-svc folder if empty.
	_ = os.Remove(winStateDir(s))
	return nil
}

// Start starts the service hidden in the background with stdout/stderr redirected to logs.
func Start(s Spec) (Status, error) {
	if err := ValidateSpec(&s); err != nil {
		return Status{}, err
	}
	if pid := winReadPID(s); pid > 0 {
		return GetStatus(s)
	}
	if err := os.MkdirAll(winStateDir(s), 0o755); err != nil {
		return Status{}, err
	}
	if err := os.MkdirAll(s.LogDir, 0o755); err != nil {
		return Status{}, err
	}

	outPath, errPath := LogPaths(s)
	outFile, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return Status{}, fmt.Errorf("open stdout log: %w", err)
	}
	errFile, err := os.OpenFile(errPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		_ = outFile.Close()
		return Status{}, fmt.Errorf("open stderr log: %w", err)
	}

	cmd := exec.Command(s.ExePath, s.Args...)
	cmd.Dir = s.WorkDir
	cmd.Stdout = outFile
	cmd.Stderr = errFile
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windowsCreateNoWindow | syscall.CREATE_NEW_PROCESS_GROUP,
	}

	if err := cmd.Start(); err != nil {
		_ = outFile.Close()
		_ = errFile.Close()
		return Status{}, fmt.Errorf("start %s: %w", s.Name, err)
	}
	pid := cmd.Process.Pid
	_ = outFile.Close()
	_ = errFile.Close()
	_ = cmd.Process.Release()

	if err := os.WriteFile(winPIDPath(s), []byte(strconv.Itoa(pid)+"\n"), 0o644); err != nil {
		_ = winKillTree(pid)
		return Status{}, fmt.Errorf("write pid file: %w", err)
	}

	if s.HealthCheck != nil {
		ok, _ := WaitReady(6*time.Second, func() (bool, string) {
			if !winProcessAlive(pid, filepath.Base(s.ExePath)) {
				return false, ""
			}
			return s.HealthCheck()
		})
		if !ok {
			if winProcessAlive(pid, filepath.Base(s.ExePath)) {
				_ = winKillTree(pid)
			}
			_ = os.Remove(winPIDPath(s))
			errTail := TailFile(errPath, 15)
			outTail := TailFile(outPath, 15)
			msg := fmt.Sprintf("service %q failed health check after start", s.Name)
			if errTail != "" {
				msg += "\n--- stderr ---\n" + errTail
			}
			if outTail != "" {
				msg += "\n--- stdout ---\n" + outTail
			}
			return Status{}, fmt.Errorf("%s", msg)
		}
	}

	return GetStatus(s)
}

// Stop terminates the service process and its child tree cleanly.
func Stop(s Spec) error {
	if err := ValidateSpec(&s); err != nil {
		return err
	}
	pid := winReadPID(s)
	if pid > 0 {
		if err := winKillTree(pid); err != nil {
			return err
		}
	}
	_ = os.Remove(winPIDPath(s))
	return nil
}

// Restart stops and restarts the service.
func Restart(s Spec) (Status, error) {
	if err := Stop(s); err != nil {
		return Status{}, err
	}
	time.Sleep(250 * time.Millisecond)
	return Start(s)
}

// GetStatus inspects task registration, process state, and optional health endpoint.
func GetStatus(s Spec) (Status, error) {
	if err := ValidateSpec(&s); err != nil {
		return Status{}, err
	}
	outPath, errPath := LogPaths(s)
	st := Status{
		Name:       s.Name,
		Backend:    winBackend(s),
		Installed:  winIsInstalled(s),
		UnitPath:   winUnitDisplay(s),
		LogOutPath: outPath,
		LogErrPath: errPath,
	}
	if pid := winReadPID(s); pid > 0 {
		st.Running = true
		st.PID = pid
	}
	if st.Running && s.HealthCheck != nil {
		st.Healthy, st.Detail = s.HealthCheck()
	}
	return st, nil
}
