package protocol

import (
	"sort"
	"strings"
)

// Canonical permission group IDs.
const (
	PermGroupFSRead       = "fs_read"
	PermGroupFSWrite      = "fs_write"
	PermGroupExec         = "exec"
	PermGroupProc         = "proc"
	PermGroupTransfer     = "transfer"
	PermGroupScreen       = "screen"
	PermGroupCUA          = "cua"
	PermGroupBrowser      = "browser"
	PermGroupMCPProxy     = "mcp_proxy"
	PermGroupRelay        = "relay"
	PermGroupSession      = "session"
	PermGroupProjectAdmin = "project_admin"
)

// ToolGroupForID maps a canonical tool/method ID (e.g. "fs.read", "transfer.upload", "cua.click")
// to its owning permission group ID. Returns "" for always-allowed diagnostic/discovery methods
// (such as sys.ping, sys.info, sys.permissions, project.list).
func ToolGroupForID(toolID string) string {
	id := strings.TrimSpace(strings.ToLower(toolID))
	switch id {
	case "fs.ls", "fs.read", "fs.glob", "fs.grep", "fs.stat":
		return PermGroupFSRead
	case "fs.write", "fs.edit", "fs.mkdir", "fs.mv", "fs.rm":
		return PermGroupFSWrite
	case "exec.run", "exec.bash":
		return PermGroupExec
	case "proc.start", "proc.list", "proc.status", "proc.kill":
		return PermGroupProc
	case "transfer.upload", "transfer.download":
		return PermGroupTransfer
	case "screen.displays", "screen.windows", "screen.capture":
		return PermGroupScreen
	case "session.create", "session.list", "session.get", "session.chdir", "session.close":
		return PermGroupSession
	case "project.add", "project.update", "project.remove", "project.set_default":
		return PermGroupProjectAdmin
	}
	if strings.HasPrefix(id, "cua.") {
		return PermGroupCUA
	}
	if strings.HasPrefix(id, "browser.") {
		return PermGroupBrowser
	}
	if strings.HasPrefix(id, "mcp.") {
		return PermGroupMCPProxy
	}
	if strings.HasPrefix(id, "relay.") {
		return PermGroupRelay
	}
	return ""
}

// CanonicalToolID normalizes aliases (for example exec.bash -> exec.run) so
// both agent enforcement and MCP filtering check the exact same tool ID.
func CanonicalToolID(toolID string) string {
	id := strings.TrimSpace(strings.ToLower(toolID))
	if id == "exec.bash" {
		return "exec.run"
	}
	return id
}

// Normalize returns a deduplicated, sorted copy of ToolPermissions.
func (p ToolPermissions) Normalize() ToolPermissions {
	normList := func(in []string, canonicalizeTool bool) []string {
		if len(in) == 0 {
			return nil
		}
		seen := make(map[string]struct{}, len(in))
		out := make([]string, 0, len(in))
		for _, raw := range in {
			s := strings.TrimSpace(strings.ToLower(raw))
			if canonicalizeTool {
				s = CanonicalToolID(s)
			}
			if s == "" {
				continue
			}
			if _, ok := seen[s]; ok {
				continue
			}
			seen[s] = struct{}{}
			out = append(out, s)
		}
		if len(out) == 0 {
			return nil
		}
		sort.Strings(out)
		return out
	}

	return ToolPermissions{
		DisabledGroups: normList(p.DisabledGroups, false),
		DisabledTools:  normList(p.DisabledTools, true),
	}
}

// IsRestricted reports whether any group or individual tool is currently disabled.
func (p ToolPermissions) IsRestricted() bool {
	return len(p.DisabledGroups) > 0 || len(p.DisabledTools) > 0
}

// GroupAllowed reports whether the given permission group is enabled.
func (p ToolPermissions) GroupAllowed(groupID string) bool {
	g := strings.TrimSpace(strings.ToLower(groupID))
	if g == "" {
		return true
	}
	for _, disabled := range p.DisabledGroups {
		if strings.EqualFold(disabled, g) {
			return false
		}
	}
	return true
}

// Allows reports whether the given canonical tool/method ID is permitted.
func (p ToolPermissions) Allows(toolID string) bool {
	id := CanonicalToolID(toolID)
	if id == "" {
		return true
	}
	if grp := ToolGroupForID(id); grp != "" && !p.GroupAllowed(grp) {
		return false
	}
	for _, disabled := range p.DisabledTools {
		if strings.EqualFold(CanonicalToolID(disabled), id) {
			return false
		}
	}
	return true
}
