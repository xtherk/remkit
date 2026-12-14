package protocol

import (
	"encoding/json"
	"time"
)

const (
	Version        = "1.0.1"
	RPCEndpoint    = "/api/v1/rpc"
	TransferPath   = "/api/v1/transfer"
	HealthEndpoint = "/healthz"
	AdminPrefix    = "/api/v1/admin"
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

// ---- project.* & session.* ----

type ProjectConfig struct {
	Name        string `json:"name"`
	Path        string `json:"path"`
	Sandbox     bool   `json:"sandbox,omitempty"`
	Description string `json:"description,omitempty"`
	IsDefault   bool   `json:"is_default,omitempty"`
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
	SetDefault  bool   `json:"set_default,omitempty"`
}

type ProjectUpdateParams struct {
	Name        string  `json:"name"`
	Path        *string `json:"path,omitempty"`
	Sandbox     *bool   `json:"sandbox,omitempty"`
	Description *string `json:"description,omitempty"`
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
