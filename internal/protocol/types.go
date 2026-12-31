package protocol

import (
	"encoding/json"
	"time"
)

const (
	Version           = "1.7.0"
	RPCEndpoint       = "/api/v1/rpc"
	TransferPath      = "/api/v1/transfer"
	ScreenCapturePath = "/api/v1/screen/capture"
	MCPProxyPath      = "/mcp"
	RelayPrefix       = "/api/v1/relay"
	HealthEndpoint    = "/healthz"
	AdminPrefix       = "/api/v1/admin"
)

// RPCRequest represents a JSON-RPC 2.0 request between client and remote agent.
type RPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// RPCResponse represents a JSON-RPC 2.0 response.
type RPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError represents a structured JSON-RPC error.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	return e.Message
}

// Standard and application JSON-RPC error codes.
const (
	ErrCodeParse          = -32700
	ErrCodeInvalidRequest = -32600
	ErrCodeMethodNotFound = -32601
	ErrCodeInvalidParams  = -32602
	ErrCodeInternal       = -32603
	ErrCodeForbidden      = -32001
	ErrCodeNotFound       = -32002
	ErrCodeConflict       = -32003
)

// ---- peer.* / relay ----

// PeerConfig configures a downstream remkit-agent reachable from this agent
// so upstream clients can chain-control it via /api/v1/relay/<name>/...
// without modifying the upstream client's config.json.
type PeerConfig struct {
	Name           string   `json:"name"`
	Host           string   `json:"host,omitempty"`
	Hosts          []string `json:"hosts,omitempty"`
	Token          string   `json:"token,omitempty"`
	Description    string   `json:"description,omitempty"`
	Insecure       bool     `json:"insecure,omitempty"`
	TLSFingerprint string   `json:"tls_fingerprint,omitempty"`
	Disabled       bool     `json:"disabled,omitempty"`
}

// PeerInfo is the safe public/admin view of a configured downstream peer (never exposes Token).
type PeerInfo struct {
	Name           string   `json:"name"`
	Hosts          []string `json:"hosts,omitempty"`
	Description    string   `json:"description,omitempty"`
	Insecure       bool     `json:"insecure,omitempty"`
	TLSFingerprint string   `json:"tls_fingerprint,omitempty"`
	Disabled       bool     `json:"disabled,omitempty"`
	HasToken       bool     `json:"has_token,omitempty"`
}

// PeerListResult is returned by peer.list (enabled peers) and GET /api/v1/admin/peers (all peers).
type PeerListResult struct {
	Peers []PeerInfo `json:"peers"`
}

// PeerTestResult is returned by POST /api/v1/admin/peers/test.
type PeerTestResult struct {
	OK          bool   `json:"ok"`
	Name        string `json:"name,omitempty"`
	ActiveHost  string `json:"active_host,omitempty"`
	AgentName   string `json:"agent_name,omitempty"`
	Version     string `json:"version,omitempty"`
	OS          string `json:"os,omitempty"`
	Arch        string `json:"arch,omitempty"`
	LatencyMS   int64  `json:"latency_ms"`
	Error       string `json:"error,omitempty"`
}

// ---- project.* & session.* ----

type ProjectConfig struct {
	Name        string `json:"name"`
	Path        string `json:"path"`
	Sandbox     bool   `json:"sandbox,omitempty"`
	Description string `json:"description,omitempty"`
	Disabled    bool   `json:"disabled,omitempty"`
	IsDefault   bool   `json:"is_default,omitempty"`
}

// IsEnabled reports whether this project is open and visible to remkit clients.
func (p ProjectConfig) IsEnabled() bool {
	return !p.Disabled
}

type ProjectListResult struct {
	Default  string          `json:"default"`
	Projects []ProjectConfig `json:"projects"`
}

type ProjectAddParams struct {
	Name        string `json:"name"`
	Path        string `json:"path"`
	Sandbox     bool   `json:"sandbox,omitempty"`
	Description string `json:"description,omitempty"`
	Disabled    bool   `json:"disabled,omitempty"`
	SetDefault  bool   `json:"set_default,omitempty"`
}

type ProjectUpdateParams struct {
	Name        string  `json:"name"`
	Path        *string `json:"path,omitempty"`
	Sandbox     *bool   `json:"sandbox,omitempty"`
	Description *string `json:"description,omitempty"`
	Disabled    *bool   `json:"disabled,omitempty"`
	SetDefault  bool    `json:"set_default,omitempty"`
}

type ProjectNameParams struct {
	Name string `json:"name"`
}

type SessionInfo struct {
	ID        string    `json:"id"`
	Project   string    `json:"project"`
	Path      string    `json:"path"`
	Cwd       string    `json:"cwd"`
	Sandbox   bool      `json:"sandbox"`
	Label     string    `json:"label,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	LastUsed  time.Time `json:"last_used"`
	ProcCount int       `json:"proc_count"`
}

type SessionCreateParams struct {
	Project string `json:"project,omitempty"`
	Label   string `json:"label,omitempty"`
}

type SessionListResult struct {
	Sessions []SessionInfo `json:"sessions"`
}

type SessionIDParams struct {
	ID string `json:"id"`
}

type SessionChdirParams struct {
	ID   string `json:"id"`
	Path string `json:"path"`
}

type SessionCloseResult struct {
	ID          string `json:"id"`
	Closed      bool   `json:"closed"`
	KilledProcs int    `json:"killed_procs"`
}

// ScopeParams lets any fs/exec/proc operation target a specific session or named project.
// If SessionID is set it takes precedence; otherwise Project selects a registered project;
// if both are empty the agent's default project is used.
type ScopeParams struct {
	SessionID string `json:"session_id,omitempty"`
	Project   string `json:"project,omitempty"`
}

// ---- sys.* ----

type PingResult struct {
	OK      bool      `json:"ok"`
	Version string    `json:"version"`
	Time    time.Time `json:"time"`
}

// VSInstance describes a discovered Visual Studio or Build Tools installation on Windows.
type VSInstance struct {
	Name         string   `json:"name"`
	Version      string   `json:"version,omitempty"`
	InstallPath  string   `json:"install_path"`
	IsPrerelease bool     `json:"is_prerelease,omitempty"`
	MSBuild      string   `json:"msbuild,omitempty"`
	MSVCCL       string   `json:"msvc_cl,omitempty"`
	VCVars64     string   `json:"vcvars64,omitempty"`
	VCToolsets   []string `json:"vc_toolsets,omitempty"`
	Capabilities []string `json:"capabilities,omitempty"`
}

type SysInfoResult struct {
	Name           string            `json:"name,omitempty"`
	Description    string            `json:"description,omitempty"`
	Hostname       string            `json:"hostname"`
	OS             string            `json:"os"`
	Arch           string            `json:"arch"`
	NumCPU         int               `json:"num_cpu"`
	Project        string            `json:"project"`
	DefaultProject string            `json:"default_project,omitempty"`
	Projects       []ProjectConfig   `json:"projects,omitempty"`
	ActiveSessions int               `json:"active_sessions,omitempty"`
	Sandbox        bool              `json:"sandbox"`
	DefaultShell   string            `json:"default_shell"`
	BashPath       string            `json:"bash_path,omitempty"`
	BashBundled    bool              `json:"bash_bundled,omitempty"`
	Version        string            `json:"version"`
	Toolchains     map[string]string `json:"toolchains"`
	VSInstances    []VSInstance      `json:"vs_instances,omitempty"`
	Screen         *ScreenCapability  `json:"screen,omitempty"`
	CUA            *CUACapability     `json:"cua,omitempty"`
	Browser        *BrowserCapability `json:"browser,omitempty"`
	Permissions    *ToolPermissions   `json:"permissions,omitempty"`
	MCPServers     int                `json:"mcp_servers,omitempty"`
}

// ToolPermissions controls which tool groups or individual tools are disabled on remkit-agent.
// Empty lists mean full access (default). Permissions can only be modified via agent.json or
// the agent Web console / Admin API.
type ToolPermissions struct {
	DisabledGroups []string `json:"disabled_groups,omitempty"`
	DisabledTools  []string `json:"disabled_tools,omitempty"`
}

// ---- fs.* ----

type FileEntry struct {
	Name    string    `json:"name"`
	Path    string    `json:"path"`
	RelPath string    `json:"rel_path,omitempty"`
	IsDir   bool      `json:"is_dir"`
	Size    int64     `json:"size"`
	Mode    string    `json:"mode"`
	ModTime time.Time `json:"mod_time"`
}

type LsParams struct {
	ScopeParams
	Path       string `json:"path,omitempty"`
	Recursive  bool   `json:"recursive,omitempty"`
	MaxDepth   int    `json:"max_depth,omitempty"`
	ShowHidden bool   `json:"show_hidden,omitempty"`
	MaxEntries int    `json:"max_entries,omitempty"`
}

type LsResult struct {
	Path      string      `json:"path"`
	Entries   []FileEntry `json:"entries"`
	Truncated bool        `json:"truncated"`
}

type ReadParams struct {
	ScopeParams
	Path      string `json:"path"`
	StartLine int    `json:"start_line,omitempty"` // 1-indexed inclusive
	EndLine   int    `json:"end_line,omitempty"`   // 1-indexed inclusive; 0 means up to default limit
	MaxBytes  int    `json:"max_bytes,omitempty"`
}

type ReadResult struct {
	Path       string `json:"path"`
	Content    string `json:"content"`
	StartLine  int    `json:"start_line"`
	EndLine    int    `json:"end_line"`
	TotalLines int    `json:"total_lines"`
	Truncated  bool   `json:"truncated"`
	IsBinary   bool   `json:"is_binary"`
	Encoding   string `json:"encoding,omitempty"`
	LineEnding string `json:"line_ending,omitempty"` // "lf" | "crlf" | "mixed" | "none"
	HasBOM     bool   `json:"has_bom,omitempty"`
	SHA256     string `json:"sha256,omitempty"`
	Size       int64  `json:"size"`
}

type WriteParams struct {
	ScopeParams
	Path           string `json:"path"`
	Content        string `json:"content"`
	Append         bool   `json:"append,omitempty"`
	CreateDirs     *bool  `json:"create_dirs,omitempty"` // defaults to true
	CreateOnly     bool   `json:"create_only,omitempty"` // fail if file already exists
	ExpectedSHA256 string `json:"expected_sha256,omitempty"`
}

type WriteResult struct {
	Path         string `json:"path"`
	BytesWritten int    `json:"bytes_written"`
	SHA256       string `json:"sha256,omitempty"`
	Created      bool   `json:"created,omitempty"`
}

type EditItem struct {
	OldText string `json:"old_text"`
	NewText string `json:"new_text"`
}

type EditParams struct {
	ScopeParams
	Path           string     `json:"path"`
	OldText        string     `json:"old_text,omitempty"`
	NewText        string     `json:"new_text,omitempty"`
	Edits          []EditItem `json:"edits,omitempty"`
	ReplaceAll     bool       `json:"replace_all,omitempty"`
	DryRun         bool       `json:"dry_run,omitempty"`
	ExpectedSHA256 string     `json:"expected_sha256,omitempty"`
}

type EditResult struct {
	Path         string `json:"path"`
	Replacements int    `json:"replacements"`
	LinesBefore  int    `json:"lines_before"`
	LinesAfter   int    `json:"lines_after"`
	DryRun       bool   `json:"dry_run,omitempty"`
	SHA256Before string `json:"sha256_before,omitempty"`
	SHA256After  string `json:"sha256_after,omitempty"`
	Diff         string `json:"diff,omitempty"`
}

type GlobParams struct {
	ScopeParams
	Pattern    string `json:"pattern"`
	Path       string `json:"path,omitempty"`
	ShowHidden bool   `json:"show_hidden,omitempty"`
	MaxResults int    `json:"max_results,omitempty"`
}

type GlobResult struct {
	Base      string   `json:"base"`
	Matches   []string `json:"matches"`
	Truncated bool     `json:"truncated"`
}

type GrepParams struct {
	ScopeParams
	Pattern      string `json:"pattern"`
	Path         string `json:"path,omitempty"`
	Include      string `json:"include,omitempty"`
	FixedString  bool   `json:"fixed_string,omitempty"`
	IgnoreCase   bool   `json:"ignore_case,omitempty"`
	ContextLines int    `json:"context_lines,omitempty"`
	MaxMatches   int    `json:"max_matches,omitempty"`
	ShowHidden   bool   `json:"show_hidden,omitempty"`
}

type GrepMatch struct {
	File   string   `json:"file"`
	Line   int      `json:"line"`
	Text   string   `json:"text"`
	Before []string `json:"before,omitempty"`
	After  []string `json:"after,omitempty"`
}

type GrepResult struct {
	Base          string      `json:"base"`
	Matches       []GrepMatch `json:"matches"`
	FilesSearched int         `json:"files_searched"`
	Truncated     bool        `json:"truncated"`
}

type StatParams struct {
	ScopeParams
	Path string `json:"path"`
}

type StatResult struct {
	Exists bool       `json:"exists"`
	Entry  *FileEntry `json:"entry,omitempty"`
}

type MkdirParams struct {
	ScopeParams
	Path string `json:"path"`
	All  *bool  `json:"all,omitempty"` // defaults to true
}

type MkdirResult struct {
	Path string `json:"path"`
}

type RmParams struct {
	ScopeParams
	Path      string `json:"path"`
	Recursive bool   `json:"recursive,omitempty"`
}

type RmResult struct {
	Path string `json:"path"`
}

type MvParams struct {
	ScopeParams
	Src string `json:"src"`
	Dst string `json:"dst"`
}

type MvResult struct {
	Src string `json:"src"`
	Dst string `json:"dst"`
}

// ---- exec.* ----

type ExecParams struct {
	ScopeParams
	Command        string            `json:"command"`
	Cwd            string            `json:"cwd,omitempty"`
	Shell          string            `json:"shell,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	TimeoutSec     int               `json:"timeout_sec,omitempty"`
	MaxOutputBytes int               `json:"max_output_bytes,omitempty"`
}

type ExecResult struct {
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
	TimedOut   bool   `json:"timed_out"`
	Truncated  bool   `json:"truncated"`
	Shell      string `json:"shell"`
	Cwd        string `json:"cwd"`
}

// ---- proc.* (managed background processes) ----

type ProcStartParams struct {
	ScopeParams
	Command string            `json:"command"`
	Cwd     string            `json:"cwd,omitempty"`
	Shell   string            `json:"shell,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
}

type ProcInfo struct {
	ID        string    `json:"id"`
	Scope     string    `json:"scope,omitempty"` // session ID or project name
	Command   string    `json:"command"`
	Cwd       string    `json:"cwd"`
	PID       int       `json:"pid"`
	Status    string    `json:"status"` // "running" | "exited" | "killed"
	ExitCode  int       `json:"exit_code"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at,omitempty"`
}

type ProcListParams struct {
	ScopeParams
}

type ProcListResult struct {
	Processes []ProcInfo `json:"processes"`
}

type ProcStatusParams struct {
	ScopeParams
	ID        string `json:"id"`
	TailLines int    `json:"tail_lines,omitempty"`
}

type ProcStatusResult struct {
	Info          ProcInfo `json:"info"`
	Logs          string   `json:"logs"`
	TotalLogBytes int      `json:"total_log_bytes"`
}

type ProcKillParams struct {
	ScopeParams
	ID string `json:"id"`
}

type ProcKillResult struct {
	ID     string `json:"id"`
	Killed bool   `json:"killed"`
}

// ---- transfer ----

type TransferResult struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// ---- screen.* (screenshot & desktop inspection; Computer-Use ready) ----

// Rect represents a rectangle in desktop coordinates (origin top-left).
type Rect struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

// ScreenCapability describes screen capture availability on the remote host.
type ScreenCapability struct {
	Enabled   bool   `json:"enabled"`
	Available bool   `json:"available"`
	Backend   string `json:"backend,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// DisplayInfo describes a physical or logical display attached to the remote host.
type DisplayInfo struct {
	ID      string  `json:"id"`
	Index   int     `json:"index"`
	Name    string  `json:"name,omitempty"`
	Primary bool    `json:"primary,omitempty"`
	Bounds  Rect    `json:"bounds"`
	Scale   float64 `json:"scale,omitempty"`
}

// WindowInfo describes a top-level desktop window on the remote host.
type WindowInfo struct {
	ID         string `json:"id"`
	PID        int    `json:"pid,omitempty"`
	Process    string `json:"process,omitempty"`
	Executable string `json:"executable,omitempty"`
	Title      string `json:"title,omitempty"`
	Class      string `json:"class,omitempty"`
	Bounds     Rect   `json:"bounds"`
	DisplayID  string `json:"display_id,omitempty"`
	Visible    bool   `json:"visible"`
	Minimized  bool   `json:"minimized,omitempty"`
	Active     bool   `json:"active,omitempty"`
}

type ScreenDisplaysResult struct {
	Backend  string        `json:"backend"`
	Virtual  Rect          `json:"virtual_bounds"`
	Displays []DisplayInfo `json:"displays"`
}

type ScreenWindowsParams struct {
	PID              int    `json:"pid,omitempty"`
	Process          string `json:"process,omitempty"`
	Title            string `json:"title,omitempty"`
	TitleRegex       bool   `json:"title_regex,omitempty"`
	IncludeHidden    bool   `json:"include_hidden,omitempty"`
	IncludeMinimized *bool  `json:"include_minimized,omitempty"` // defaults to true in listing
}

type ScreenWindowsResult struct {
	Backend string       `json:"backend"`
	Windows []WindowInfo `json:"windows"`
}

type ScreenCaptureParams struct {
	ScopeParams
	// Target selection
	Mode        string `json:"mode,omitempty"`         // "display" | "all" | "window" | "active" | "region" (auto-inferred if empty)
	Display     *int   `json:"display,omitempty"`      // 0-based display index
	DisplayID   string `json:"display_id,omitempty"`   // display ID from screen.displays
	AllDisplays bool   `json:"all_displays,omitempty"` // capture combined virtual desktop
	WindowID    string `json:"window_id,omitempty"`    // platform window ID from screen.windows
	PID         int    `json:"pid,omitempty"`          // filter window by PID
	Process     string `json:"process,omitempty"`      // filter window by process name (substring/glob, case-insensitive)
	Title       string `json:"title,omitempty"`        // filter window by title (substring or regex)
	TitleRegex  bool   `json:"title_regex,omitempty"`  // interpret Title as regex
	Active      bool   `json:"active,omitempty"`       // capture currently focused foreground window
	Pick        string `json:"pick,omitempty"`         // multi-match policy: "auto" (default) | "strict" | "largest" | "first" | "active"
	Region      *Rect  `json:"region,omitempty"`       // explicit desktop rectangle x,y,width,height
	Restore     bool   `json:"restore,omitempty"`      // restore minimized window before capturing (where supported)
	UseScreenDC bool   `json:"use_screen_dc,omitempty"` // Windows: force screen-DC BitBlt instead of PrintWindow

	// Encoding & post-processing
	Format    string `json:"format,omitempty"`     // "png" (default) | "jpeg"
	Quality   int    `json:"quality,omitempty"`    // JPEG quality 1..100 (default 85)
	MaxWidth  int    `json:"max_width,omitempty"`  // optional max width downscale preserving aspect ratio
	MaxHeight int    `json:"max_height,omitempty"` // optional max height downscale preserving aspect ratio

	// Output options
	RemotePath  string `json:"remote_path,omitempty"`  // save screenshot on remote host (relative to project/session cwd or absolute)
	IncludeData bool   `json:"include_data,omitempty"` // for JSON-RPC screen.capture: include base64 image payload
}

type ScreenCaptureMeta struct {
	Mode         string       `json:"mode"`
	Backend      string       `json:"backend"`
	Format       string       `json:"format"`
	MimeType     string       `json:"mime_type"`
	Width        int          `json:"width"`
	Height       int          `json:"height"`
	OrigWidth    int          `json:"orig_width"`
	OrigHeight   int          `json:"orig_height"`
	Scale        float64      `json:"scale,omitempty"`
	Bounds       Rect         `json:"bounds"`
	Bytes        int64        `json:"bytes"`
	SHA256       string       `json:"sha256"`
	RemotePath   string       `json:"remote_path,omitempty"`
	Display      *DisplayInfo `json:"display,omitempty"`
	Window       *WindowInfo  `json:"window,omitempty"`
	MatchedCount int          `json:"matched_count,omitempty"`
	CapturedAt   time.Time    `json:"captured_at"`
}

type ScreenCaptureResult struct {
	ScreenCaptureMeta
	DataBase64 string `json:"data_base64,omitempty"`
}

// ---- cua.* (Computer Use via iFurySt/open-computer-use MCP stdio bridge) ----

// CUACapability describes Computer Use (open-computer-use / ocu) availability on the remote host.
type CUACapability struct {
	Enabled   bool   `json:"enabled"`
	Available bool   `json:"available"`
	Provider  string `json:"provider,omitempty"` // "open-computer-use"
	Binary    string `json:"binary,omitempty"`
	Bundled   bool   `json:"bundled,omitempty"`
	Version   string `json:"version,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// CUAStatusParams optionally requests a fresh binary/version probe.
type CUAStatusParams struct {
	Refresh bool `json:"refresh,omitempty"`
}

// CUATool mirrors an MCP tool definition exposed by open-computer-use.
type CUATool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
}

// CUAToolsResult is returned by cua.tools.
type CUAToolsResult struct {
	Capability CUACapability `json:"capability"`
	Tools      []CUATool     `json:"tools"`
}

// CUACallParams invokes a single tool on the remote open-computer-use MCP server.
type CUACallParams struct {
	Tool       string          `json:"tool"`
	Arguments  json.RawMessage `json:"arguments,omitempty"`
	TimeoutSec int             `json:"timeout_sec,omitempty"`
}

// CUAContent mirrors an MCP content block (text or base64 image) returned by open-computer-use.
type CUAContent struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mime_type,omitempty"`
}

// CUACallResult is returned by cua.call.
type CUACallResult struct {
	Tool       string       `json:"tool"`
	Content    []CUAContent `json:"content"`
	IsError    bool         `json:"is_error,omitempty"`
	DurationMs int64        `json:"duration_ms"`
}

// CUADoctorResult is returned by cua.doctor (runs `<binary> doctor`).
type CUADoctorResult struct {
	OK       bool   `json:"ok"`
	Binary   string `json:"binary,omitempty"`
	ExitCode int    `json:"exit_code"`
	Output   string `json:"output,omitempty"`
	Stderr   string `json:"stderr,omitempty"`
}

// ---- mcp.* (Upstream MCP Server Forwarding / Proxy Hub) ----

// MCPServerConfig defines an upstream MCP server managed and forwarded by remkit-agent.
// Persisted in agent.json under "mcp_servers".
type MCPServerConfig struct {
	Name        string            `json:"name"`
	Transport   string            `json:"transport"` // "stdio" (default) | "http"
	Enabled     bool              `json:"enabled"`
	Aggregate   *bool             `json:"aggregate,omitempty"` // include in aggregated /mcp & remkit mcp (defaults to true)
	Description string            `json:"description,omitempty"`
	ToolPrefix  string            `json:"tool_prefix,omitempty"` // defaults to "remote_mcp_<name>_"
	TimeoutSec  int               `json:"timeout_sec,omitempty"` // default 60

	// Stdio transport settings
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Cwd     string            `json:"cwd,omitempty"`
	Env     map[string]string `json:"env,omitempty"`

	// Streamable HTTP transport settings
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

// IsAggregated reports whether this server's tools are included in aggregated /mcp and remkit mcp.
func (c MCPServerConfig) IsAggregated() bool {
	if c.Aggregate == nil {
		return true
	}
	return *c.Aggregate
}

// MCPHubSettings controls behavior of remkit-agent's aggregated /mcp endpoint.
type MCPHubSettings struct {
	IncludeAgentTools bool `json:"include_agent_tools"`
}

// EffectiveToolPrefix returns the MCP tool name prefix used when aggregating tools.
func (c MCPServerConfig) EffectiveToolPrefix() string {
	if c.ToolPrefix != "" {
		return c.ToolPrefix
	}
	return "remote_mcp_" + c.Name + "_"
}

// MCPServerStatus summarizes the runtime state of an upstream MCP server (safe for non-admin RPC).
type MCPServerStatus struct {
	Name        string `json:"name"`
	Transport   string `json:"transport"`
	Enabled     bool   `json:"enabled"`
	Aggregated  bool   `json:"aggregated"`
	Running     bool   `json:"running"`
	ToolCount   int    `json:"tool_count"`
	ToolPrefix  string `json:"tool_prefix"`
	Description string `json:"description,omitempty"`
	Endpoint    string `json:"endpoint"` // e.g. "/mcp/<name>"
	LastError   string `json:"last_error,omitempty"`
}

// MCPServerAdminView combines full config + live status + cached tools for the Web console.
type MCPServerAdminView struct {
	Config    MCPServerConfig `json:"config"`
	Running   bool            `json:"running"`
	ToolCount int             `json:"tool_count"`
	Endpoint  string          `json:"endpoint"`
	LastError string          `json:"last_error,omitempty"`
	Tools     []MCPTool       `json:"tools,omitempty"`
}

// MCPTool mirrors a tool discovered from an upstream MCP server.
type MCPTool struct {
	Server      string          `json:"server"`
	Name        string          `json:"name"`
	ExposedName string          `json:"exposed_name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
}

// MCPListResult is returned by mcp.list.
type MCPListResult struct {
	Servers []MCPServerStatus `json:"servers"`
}

// MCPToolsResult is returned by mcp.tools.
type MCPToolsResult struct {
	Servers []MCPServerStatus `json:"servers"`
	Tools   []MCPTool         `json:"tools"`
}

// MCPCallParams invokes a tool on a forwarded upstream MCP server.
type MCPCallParams struct {
	Server     string          `json:"server"`
	Tool       string          `json:"tool"`
	Arguments  json.RawMessage `json:"arguments,omitempty"`
	TimeoutSec int             `json:"timeout_sec,omitempty"`
}

// MCPCallResult is returned by mcp.call.
type MCPCallResult struct {
	Server     string       `json:"server"`
	Tool       string       `json:"tool"`
	Content    []CUAContent `json:"content"`
	IsError    bool         `json:"is_error,omitempty"`
	DurationMs int64        `json:"duration_ms"`
}

// ---- browser.* (RemKit Browser Bridge via Chrome/Edge Native Messaging + CDP) ----

// BrowserExtensionID is the deterministic Chrome/Edge unpacked extension ID for browser_extension/.
const BrowserExtensionID = "kniefdookoljpiiaocgepnpmfighdlmm"

// BrowserNativeHostName is the Chrome Native Messaging host name registered for remkit-agent.
const BrowserNativeHostName = "dev.remkit.browser"

// BaoCodeExtensionID is the official BaoCode Chrome/Edge extension ID supported in compat mode.
const BaoCodeExtensionID = "jfjagocghaaheooicmdnhcholmgdkngk"

// BaoCodeNativeHostName is the Native Messaging host name used by the BaoCode browser extension.
const BaoCodeNativeHostName = "dev.baocode.browser"

// BrowserConnInfo describes one connected browser extension instance.
type BrowserConnInfo struct {
	ID         int    `json:"id"`
	Source     string `json:"source,omitempty"` // "remkit" | "baocode"
	Browser    string `json:"browser"`
	Engine     string `json:"engine,omitempty"`
	Version    string `json:"version,omitempty"`
	Executable string `json:"executable,omitempty"`
	FileAccess *bool  `json:"file_access,omitempty"`
	TabCount   int    `json:"tab_count"`
}

// BrowserCapability summarizes the remote browser bridge state in sys.info and browser.status.
type BrowserCapability struct {
	Enabled       bool              `json:"enabled"`
	Connected     bool              `json:"connected"`
	HostInstalled bool              `json:"host_installed"`
	CompatBaoCode bool              `json:"compat_baocode,omitempty"`
	ExtensionID   string            `json:"extension_id,omitempty"`
	HostName      string            `json:"host_name,omitempty"`
	Browsers      []BrowserConnInfo `json:"browsers,omitempty"`
	Reason        string            `json:"reason,omitempty"`
}

// BrowserTab describes a tab shared with RemKit (inside the "RemKit" tab group).
type BrowserTab struct {
	BrowserID int    `json:"browser_id"`
	Browser   string `json:"browser,omitempty"`
	TabID     int    `json:"tab_id"`
	WindowID  int    `json:"window_id,omitempty"`
	Title     string `json:"title"`
	URL       string `json:"url"`
	Active    bool   `json:"active"`
	Loading   bool   `json:"loading,omitempty"`
}

type BrowserTabsResult struct {
	Tabs []BrowserTab `json:"tabs"`
}

type BrowserOpenParams struct {
	BrowserID int    `json:"browser_id,omitempty"`
	URL       string `json:"url,omitempty"`
	Active    *bool  `json:"active,omitempty"`
}

type BrowserTabParams struct {
	BrowserID int `json:"browser_id,omitempty"`
	TabID     int `json:"tab_id"`
}

type BrowserNavigateParams struct {
	BrowserID int    `json:"browser_id,omitempty"`
	TabID     int    `json:"tab_id"`
	URL       string `json:"url,omitempty"`
	Action    string `json:"action,omitempty"` // "back" | "forward" | "reload"
}

type BrowserSnapshotParams struct {
	BrowserID   int  `json:"browser_id,omitempty"`
	TabID       int  `json:"tab_id"`
	MaxElements int  `json:"max_elements,omitempty"` // default 150
	IncludeText bool `json:"include_text,omitempty"` // include page text excerpt
}

type BrowserElement struct {
	Ref         string  `json:"ref"`
	Tag         string  `json:"tag"`
	Role        string  `json:"role,omitempty"`
	Type        string  `json:"type,omitempty"`
	Name        string  `json:"name,omitempty"`
	Value       string  `json:"value,omitempty"`
	Placeholder string  `json:"placeholder,omitempty"`
	Href        string  `json:"href,omitempty"`
	Disabled    bool    `json:"disabled,omitempty"`
	Checked     *bool   `json:"checked,omitempty"`
	X           float64 `json:"x"`
	Y           float64 `json:"y"`
	Width       float64 `json:"width"`
	Height      float64 `json:"height"`
}

type BrowserSnapshotResult struct {
	TabID       int              `json:"tab_id"`
	URL         string           `json:"url"`
	Title       string           `json:"title"`
	ViewportW   int              `json:"viewport_w"`
	ViewportH   int              `json:"viewport_h"`
	ScrollX     int              `json:"scroll_x"`
	ScrollY     int              `json:"scroll_y"`
	Elements    []BrowserElement `json:"elements"`
	TextExcerpt string           `json:"text_excerpt,omitempty"`
}

type BrowserScreenshotParams struct {
	BrowserID int    `json:"browser_id,omitempty"`
	TabID     int    `json:"tab_id"`
	Format    string `json:"format,omitempty"`    // "png" (default) | "jpeg"
	Quality   int    `json:"quality,omitempty"`   // 1..100 for jpeg
	FullPage  bool   `json:"full_page,omitempty"` // capture beyond viewport
}

type BrowserScreenshotResult struct {
	TabID      int    `json:"tab_id"`
	URL        string `json:"url,omitempty"`
	Title      string `json:"title,omitempty"`
	Format     string `json:"format"`
	MimeType   string `json:"mime_type"`
	DataBase64 string `json:"data_base64"`
	Bytes      int    `json:"bytes"`
}

type BrowserClickParams struct {
	BrowserID  int      `json:"browser_id,omitempty"`
	TabID      int      `json:"tab_id"`
	Ref        string   `json:"ref,omitempty"`
	Selector   string   `json:"selector,omitempty"`
	X          *float64 `json:"x,omitempty"`
	Y          *float64 `json:"y,omitempty"`
	Button     string   `json:"button,omitempty"`      // "left" (default) | "right" | "middle"
	ClickCount int      `json:"click_count,omitempty"` // 1 (default) | 2
}

type BrowserTypeParams struct {
	BrowserID int    `json:"browser_id,omitempty"`
	TabID     int    `json:"tab_id"`
	Ref       string `json:"ref,omitempty"`
	Selector  string `json:"selector,omitempty"`
	Text      string `json:"text"`
	Clear     bool   `json:"clear,omitempty"`
	Submit    bool   `json:"submit,omitempty"`
}

type BrowserPressParams struct {
	BrowserID int    `json:"browser_id,omitempty"`
	TabID     int    `json:"tab_id"`
	Key       string `json:"key"` // e.g. "Enter", "Escape", "Tab", "Control+a"
}

type BrowserScrollParams struct {
	BrowserID int    `json:"browser_id,omitempty"`
	TabID     int    `json:"tab_id"`
	Ref       string `json:"ref,omitempty"`
	Selector  string `json:"selector,omitempty"`
	Direction string `json:"direction,omitempty"` // "down" (default) | "up" | "left" | "right"
	Amount    int    `json:"amount,omitempty"`    // pixels (default 500)
}

type BrowserEvalParams struct {
	BrowserID  int    `json:"browser_id,omitempty"`
	TabID      int    `json:"tab_id"`
	Expression string `json:"expression"`
}

type BrowserEvalResult struct {
	TabID     int             `json:"tab_id"`
	Value     json.RawMessage `json:"value,omitempty"`
	Type      string          `json:"type,omitempty"`
	Exception string          `json:"exception,omitempty"`
}

type BrowserConsoleParams struct {
	BrowserID int    `json:"browser_id,omitempty"`
	TabID     int    `json:"tab_id"`
	Level     string `json:"level,omitempty"` // optional filter: "error", "warning", "log", "info"
	Limit     int    `json:"limit,omitempty"` // default 50
	Clear     bool   `json:"clear,omitempty"`
}

type BrowserConsoleEntry struct {
	Time   time.Time `json:"time"`
	Level  string    `json:"level"`
	Text   string    `json:"text"`
	Source string    `json:"source,omitempty"`
	URL    string    `json:"url,omitempty"`
	Line   int       `json:"line,omitempty"`
}

type BrowserConsoleResult struct {
	TabID   int                   `json:"tab_id"`
	Entries []BrowserConsoleEntry `json:"entries"`
}

type BrowserNetworkParams struct {
	BrowserID   int    `json:"browser_id,omitempty"`
	TabID       int    `json:"tab_id"`
	URLContains string `json:"url_contains,omitempty"`
	FailedOnly  bool   `json:"failed_only,omitempty"`
	Limit       int    `json:"limit,omitempty"` // default 50
	Clear       bool   `json:"clear,omitempty"`
}

type BrowserNetworkEntry struct {
	RequestID    string    `json:"request_id"`
	Time         time.Time `json:"time"`
	Method       string    `json:"method"`
	URL          string    `json:"url"`
	ResourceType string    `json:"resource_type,omitempty"`
	Status       int       `json:"status,omitempty"`
	StatusText   string    `json:"status_text,omitempty"`
	MimeType     string    `json:"mime_type,omitempty"`
	Failed       bool      `json:"failed,omitempty"`
	ErrorText    string    `json:"error_text,omitempty"`
}

type BrowserNetworkResult struct {
	TabID   int                   `json:"tab_id"`
	Entries []BrowserNetworkEntry `json:"entries"`
}

type BrowserCDPParams struct {
	BrowserID int             `json:"browser_id,omitempty"`
	TabID     int             `json:"tab_id"`
	SessionID string          `json:"session_id,omitempty"`
	Method    string          `json:"method"`
	Params    json.RawMessage `json:"params,omitempty"`
}

type BrowserActionResult struct {
	OK      bool   `json:"ok"`
	TabID   int    `json:"tab_id,omitempty"`
	Message string `json:"message,omitempty"`
}
