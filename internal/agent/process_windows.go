//go:build windows

package agent

import (
	"os/exec"
	"strconv"
)

func configureProcAttr(cmd *exec.Cmd) {
	// Default process attributes on Windows.
}

func killProcessTree(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	pid := strconv.Itoa(cmd.Process.Pid)
	// Terminate process and all child processes cleanly on Windows.
	if err := exec.Command("taskkill", "/T", "/F", "/PID", pid).Run(); err != nil {
		return cmd.Process.Kill()
	}
	return nil
}
