//go:build windows

package agent

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

type shellRuntime struct {
	bashPath     string
	bashBundled  bool
	defaultShell string
}

func detectShellRuntime(explicitBash, project string) shellRuntime {
	rt := shellRuntime{}

	// 1. Explicit flag or env var
	if cand := strings.TrimSpace(explicitBash); cand != "" {
		if isExecutableFile(cand) {
			rt.bashPath = absClean(cand)
			rt.bashBundled = true
		}
	}
	if rt.bashPath == "" {
		if cand := strings.TrimSpace(os.Getenv("REMKIT_BASH_EXE")); cand != "" && isExecutableFile(cand) {
			rt.bashPath = absClean(cand)
			rt.bashBundled = true
		}
	}

	// 2. Bundled next to the executable or in nearby bin/ folders
	if rt.bashPath == "" {
		if exe, err := os.Executable(); err == nil {
			exeDir := filepath.Dir(exe)
			candidates := []string{
				filepath.Join(exeDir, "bash.exe"),
				filepath.Join(exeDir, "bin", "bash.exe"),
				filepath.Join(exeDir, "..", "bin", "bash.exe"),
				filepath.Join(exeDir, "..", "..", "bin", "bash.exe"),
			}
			for _, c := range candidates {
				if isExecutableFile(c) {
					rt.bashPath = absClean(c)
					rt.bashBundled = true
					break
				}
			}
		}
	}

	// 3. Project directory bin/bash.exe or cwd bin/bash.exe
	if rt.bashPath == "" {
		var candidates []string
		if project != "" {
			candidates = append(candidates, filepath.Join(project, "bin", "bash.exe"))
		}
		if cwd, err := os.Getwd(); err == nil {
			candidates = append(candidates,
				filepath.Join(cwd, "bin", "bash.exe"),
				filepath.Join(cwd, "..", "bin", "bash.exe"),
				filepath.Join(cwd, "..", "..", "bin", "bash.exe"),
			)
		}
		for _, c := range candidates {
			if isExecutableFile(c) {
				rt.bashPath = absClean(c)
				rt.bashBundled = true
				break
			}
		}
	}

	// 4. PATH lookup, explicitly skipping Windows' WSL shim C:\Windows\System32\bash.exe
	if rt.bashPath == "" {
		if found, err := exec.LookPath("bash.exe"); err == nil && !isWindowsSystem32Shim(found) {
			rt.bashPath = absClean(found)
		}
	}

	// Pick default shell: prefer bash.exe (baocode-dev/bash-exe or Git Bash) for unified Linux+Windows UX!
	if rt.bashPath != "" {
		rt.defaultShell = "bash"
	} else if _, err := exec.LookPath("pwsh"); err == nil {
		rt.defaultShell = "pwsh"
	} else if _, err := exec.LookPath("powershell"); err == nil {
		rt.defaultShell = "powershell"
	} else {
		rt.defaultShell = "cmd"
	}
	return rt
}

func isExecutableFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func absClean(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return filepath.Clean(p)
}

func isWindowsSystem32Shim(p string) bool {
	low := strings.ToLower(filepath.Clean(p))
	return strings.Contains(low, `\windows\system32\bash.exe`) ||
		strings.Contains(low, `\windows\sysnative\bash.exe`)
}

const psUTF8Preamble = `try { chcp 65001 > $null 2>&1 } catch {}; try { [Console]::InputEncoding = [Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false) } catch {}; $OutputEncoding = [System.Text.UTF8Encoding]::new($false); $global:LASTEXITCODE = 0; `

func (rt shellRuntime) buildCommand(ctx context.Context, shellName, command string) (*exec.Cmd, string, error) {
	sh := strings.TrimSpace(shellName)
	if sh == "" {
		sh = rt.defaultShell
	}

	switch strings.ToLower(sh) {
	case "bash", "bash.exe", "sh":
		if rt.bashPath == "" {
			return nil, "", fmt.Errorf("bash.exe not found on Windows (place baocode-dev/bash-exe at bin/bash.exe or pass --bash-exe)")
		}
		return exec.CommandContext(ctx, rt.bashPath, "-c", command), "bash", nil
	case "pwsh", "pwsh.exe":
		return exec.CommandContext(ctx, "pwsh", "-NoProfile", "-NonInteractive", "-Command", psUTF8Preamble+command), "pwsh", nil
	case "powershell", "powershell.exe":
		return exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", psUTF8Preamble+command), "powershell", nil
	case "cmd", "cmd.exe":
		// Use SysProcAttr.CmdLine directly so Go's syscall.EscapeArg does not turn
		// double quotes into \" (which cmd.exe does not unescape). /D disables AutoRun
		// and /S strips only the outermost wrapper quotes around the command string.
		cmd := exec.CommandContext(ctx, "cmd.exe")
		cmd.SysProcAttr = &syscall.SysProcAttr{
			CmdLine: fmt.Sprintf(`cmd.exe /D /S /C "chcp 65001 >nul 2>&1 & %s"`, command),
		}
		return cmd, "cmd", nil
	default:
		return exec.CommandContext(ctx, sh, "-c", command), sh, nil
	}
}

// defaultUTF8Env ensures Windows console/Python/Node commands speak UTF-8 without GBK garbling.
func defaultUTF8Env() map[string]string {
	return map[string]string{
		"PYTHONUTF8":       "1",
		"PYTHONIOENCODING": "utf-8",
	}
}

// normalizeOSPath converts MSYS/Git-Bash (/c/work/app) or WSL (/mnt/c/work/app)
// paths into Windows drive paths (C:\work\app) so bash.exe output paths and Linux-style
// paths work seamlessly with fs.* and exec cwd.
func normalizeOSPath(p string) string {
	s := strings.TrimSpace(p)
	if len(s) >= 2 && s[0] == '/' {
		// Handle /mnt/<drive>/... or /mnt/<drive>
		if strings.HasPrefix(strings.ToLower(s), "/mnt/") && len(s) >= 6 {
			drive := s[5]
			if isASCIIAlpha(drive) && (len(s) == 6 || s[6] == '/') {
				rest := ""
				if len(s) > 6 {
					rest = s[6:]
				}
				return strings.ToUpper(string(drive)) + ":" + filepath.FromSlash(rest)
			}
		}
		// Handle /<drive>/... or /<drive>
		drive := s[1]
		if isASCIIAlpha(drive) && (len(s) == 2 || s[2] == '/') {
			rest := ""
			if len(s) > 2 {
				rest = s[2:]
			} else {
				rest = "/"
			}
			return strings.ToUpper(string(drive)) + ":" + filepath.FromSlash(rest)
		}
	}
	return s
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}
