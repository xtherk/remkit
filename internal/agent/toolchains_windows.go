//go:build windows

package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"remkit/internal/protocol"
)

// detectExtraToolchains probes Windows-specific dev toolchains that are typically
// not on PATH (Visual Studio Installer vswhere, MSBuild.exe, C++ MSBuild props,
// MSVC cl.exe, and vcvars64.bat) across all installed Visual Studio instances.
func detectExtraToolchains(toolchains map[string]string) []protocol.VSInstance {
	pathMSBuild := ""
	if p, err := exec.LookPath("msbuild"); err == nil {
		pathMSBuild = p
		toolchains["msbuild"] = p
	}

	vswhere := findVSWhere()
	if vswhere == "" {
		return nil
	}
	toolchains["vswhere"] = vswhere

	// Single vswhere call enumerating all VS / Build Tools instances (including prereleases).
	raw := runVSWhereAllJSON(vswhere)
	instances := parseAndInspectVSWhere(raw)
	applyVSToolchains(toolchains, instances, pathMSBuild)
	return instances
}

func findVSWhere() string {
	if p, err := exec.LookPath("vswhere"); err == nil {
		return p
	}
	candidates := []string{
		filepath.Join(os.Getenv("ProgramFiles(x86)"), "Microsoft Visual Studio", "Installer", "vswhere.exe"),
		filepath.Join(os.Getenv("ProgramFiles"), "Microsoft Visual Studio", "Installer", "vswhere.exe"),
	}
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if isRegularFile(c) {
			return c
		}
	}
	return ""
}

func runVSWhereAllJSON(vswhere string) []byte {
	if out := runQuickProbeBytes(vswhere, "-all", "-products", "*", "-prerelease", "-format", "json", "-utf8"); len(out) > 0 {
		return out
	}
	// Fallback for very old vswhere builds without -utf8.
	return runQuickProbeBytes(vswhere, "-all", "-products", "*", "-prerelease", "-format", "json")
}

func runQuickProbeBytes(bin string, args ...string) []byte {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, args...).Output()
	if err != nil {
		return nil
	}
	return out
}
