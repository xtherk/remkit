//go:build !windows

package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type shellRuntime struct {
	bashPath     string
	bashBundled  bool
	defaultShell string
}

func detectShellRuntime(explicitBash, _ string) shellRuntime {
	rt := shellRuntime{}

	if cand := strings.TrimSpace(explicitBash); cand != "" {
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			rt.bashPath = cand
		}
	}
	if rt.bashPath == "" {
		if cand := strings.TrimSpace(os.Getenv("REMKIT_BASH_EXE")); cand != "" {
			if info, err := os.Stat(cand); err == nil && !info.IsDir() {
				rt.bashPath = cand
			}
		}
	}
	if rt.bashPath == "" {
		if p, err := exec.LookPath("bash"); err == nil {
			if abs, err := filepath.Abs(p); err == nil {
				rt.bashPath = abs
			} else {
				rt.bashPath = p
			}
		}
	}

	if rt.bashPath != "" {
		rt.defaultShell = "bash"
	} else {
		rt.defaultShell = "sh"
	}
	return rt
}

func (rt shellRuntime) buildCommand(ctx context.Context, shellName, command string) (*exec.Cmd, string, error) {
	sh := strings.TrimSpace(shellName)
	if sh == "" {
		sh = rt.defaultShell
	}

	switch strings.ToLower(sh) {
	case "bash":
		bin := rt.bashPath
		if bin == "" {
			bin = "bash"
		}
		return exec.CommandContext(ctx, bin, "-c", command), "bash", nil
	case "sh":
		return exec.CommandContext(ctx, "sh", "-c", command), "sh", nil
	case "zsh":
		return exec.CommandContext(ctx, "zsh", "-c", command), "zsh", nil
	default:
		return exec.CommandContext(ctx, sh, "-c", command), sh, nil
	}
}

func defaultUTF8Env() map[string]string {
	m := map[string]string{
		"PYTHONUTF8":       "1",
		"PYTHONIOENCODING": "utf-8",
	}
	if os.Getenv("LANG") == "" && os.Getenv("LC_ALL") == "" {
		m["LANG"] = "C.UTF-8"
	}
	return m
}

func normalizeOSPath(p string) string {
	return strings.TrimSpace(p)
}
