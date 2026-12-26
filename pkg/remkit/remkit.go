// Package remkit provides a reusable Go SDK for controlling a remote remkit-agent
// from local clients (CLI tools, custom automation, MCP servers, IDE plugins, etc.).
package remkit

import (
	"remkit/internal/client"
	"remkit/internal/config"
	"remkit/internal/protocol"
)

type (
	Client              = client.Client
	ClientOptions       = client.Options
	Target              = config.Target
	Store               = config.Store
	ScopeParams         = protocol.ScopeParams
	ProjectConfig       = protocol.ProjectConfig
	ProjectListResult   = protocol.ProjectListResult
	ProjectAddParams    = protocol.ProjectAddParams
	ProjectUpdateParams = protocol.ProjectUpdateParams
	SessionInfo         = protocol.SessionInfo
	SessionCreateParams = protocol.SessionCreateParams
	SessionListResult   = protocol.SessionListResult
	FileEntry           = protocol.FileEntry
	LsParams        = protocol.LsParams
	LsResult        = protocol.LsResult
	ReadParams      = protocol.ReadParams
	ReadResult      = protocol.ReadResult
	WriteParams     = protocol.WriteParams
	WriteResult     = protocol.WriteResult
	EditItem        = protocol.EditItem
	EditParams      = protocol.EditParams
	EditResult      = protocol.EditResult
	GlobParams      = protocol.GlobParams
	GlobResult      = protocol.GlobResult
	GrepParams      = protocol.GrepParams
	GrepResult      = protocol.GrepResult
	ExecParams      = protocol.ExecParams
	ExecResult      = protocol.ExecResult
	ProcStartParams = protocol.ProcStartParams
	ProcInfo        = protocol.ProcInfo
	SysInfoResult        = protocol.SysInfoResult
	TransferResult       = protocol.TransferResult
	Rect                 = protocol.Rect
	ScreenCapability     = protocol.ScreenCapability
	DisplayInfo          = protocol.DisplayInfo
	WindowInfo           = protocol.WindowInfo
	ScreenDisplaysResult = protocol.ScreenDisplaysResult
	ScreenWindowsParams  = protocol.ScreenWindowsParams
	ScreenWindowsResult  = protocol.ScreenWindowsResult
	ScreenCaptureParams  = protocol.ScreenCaptureParams
	ScreenCaptureMeta    = protocol.ScreenCaptureMeta
	ScreenCaptureResult  = protocol.ScreenCaptureResult
	CUACapability        = protocol.CUACapability
	CUAStatusParams      = protocol.CUAStatusParams
	CUATool              = protocol.CUATool
	CUAToolsResult       = protocol.CUAToolsResult
	CUACallParams        = protocol.CUACallParams
	CUAContent           = protocol.CUAContent
	CUACallResult        = protocol.CUACallResult
	CUADoctorResult      = protocol.CUADoctorResult
	ToolPermissions      = protocol.ToolPermissions
	MCPServerConfig      = protocol.MCPServerConfig
	MCPServerStatus      = protocol.MCPServerStatus
	MCPTool              = protocol.MCPTool
	MCPListResult        = protocol.MCPListResult
	MCPToolsResult       = protocol.MCPToolsResult
	MCPCallParams        = protocol.MCPCallParams
	MCPCallResult        = protocol.MCPCallResult
)

// NewClient connects to a remote remkit-agent.
func NewClient(opts ClientOptions) (*Client, error) {
	return client.New(opts)
}

// ResolveTarget resolves connection settings from config file, env vars, and flags.
func ResolveTarget(configPath, targetName, host, token string, insecure bool, tlsFingerprint string) (Target, error) {
	return config.Resolve(configPath, targetName, host, token, insecure, tlsFingerprint)
}
