package agent

import (
	"os"
	"os/exec"
	"runtime"
	"time"

	"remkit/internal/protocol"
)

var probedToolchains = []string{
	"git", "go", "python", "python3", "node", "npm", "pnpm",
	"cargo", "rustc", "gcc", "g++", "clang", "cmake", "make",
	"docker", "java", "dotnet", "pwsh", "bash",
}

func (a *Agent) Ping() *protocol.PingResult {
	return &protocol.PingResult{
		OK:      true,
		Version: protocol.Version,
		Time:    time.Now(),
	}
}

func (a *Agent) SysInfo() *protocol.SysInfoResult {
	hostname, _ := os.Hostname()
	toolchains := make(map[string]string)
	for _, tool := range probedToolchains {
		if path, err := exec.LookPath(tool); err == nil {
			toolchains[tool] = path
		}
	}
	vsInstances := detectExtraToolchains(toolchains)
	if a.shell.bashPath != "" {
		toolchains["bash"] = a.shell.bashPath
	}

	a.mu.RLock()
	defName, projList := a.snapshotProjectsLocked(false)
	defProj := a.projects[defName]
	activeSessions := 0
	for _, se := range a.sessions {
		if a.isProjectEnabledLocked(se.info.Project) {
			activeSessions++
		}
	}
	a.mu.RUnlock()

	projPath := ""
	sandbox := false
	if defProj != nil && !defProj.cfg.Disabled {
		projPath = defProj.cfg.Path
		sandbox = defProj.cfg.Sandbox
	}

	perms := a.Permissions()
	var permsPtr *protocol.ToolPermissions
	if perms.IsRestricted() {
		permsPtr = &perms
	}

	return &protocol.SysInfoResult{
		Name:           a.name,
		Description:    a.description,
		Hostname:       hostname,
		OS:             runtime.GOOS,
		Arch:           runtime.GOARCH,
		NumCPU:         runtime.NumCPU(),
		Project:        projPath,
		DefaultProject: defName,
		Projects:       projList,
		ActiveSessions: activeSessions,
		Sandbox:        sandbox,
		DefaultShell:   a.shell.defaultShell,
		BashPath:       a.shell.bashPath,
		BashBundled:    a.shell.bashBundled,
		Version:        protocol.Version,
		Toolchains:     toolchains,
		VSInstances:    vsInstances,
		Screen:         a.ScreenCapability(),
		CUA:            a.CUACapability(false),
		Browser:        a.BrowserCapability(),
		Permissions:    permsPtr,
		MCPServers:     a.mcpProxy.count(),
	}
}
