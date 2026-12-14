package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"remkit/internal/client"
	"remkit/internal/protocol"
)

const mcpProtocolVersion = "2024-11-05"

// Server exposes all remote PC_B capabilities as an MCP (Model Context Protocol)
// JSON-RPC 2.0 stdio server on PC_A so AI coding agents can operate PC_B natively.
type Server struct {
	client *client.Client
	in     io.Reader
	out    io.Writer
}

func NewServer(c *client.Client, in io.Reader, out io.Writer) *Server {
	return &Server{
		client: c,
		in:     in,
		out:    out,
	}
}

type rpcReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcErr         `json:"error,omitempty"`
}

type rpcErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type toolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type callToolParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type toolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type callToolResult struct {
	Content []toolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

// Serve runs the stdio JSON-RPC loop until EOF or context cancellation.
func (s *Server) Serve(ctx context.Context) error {
	scanner := bufio.NewScanner(s.in)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	enc := json.NewEncoder(s.out)

	for scanner.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		var req rpcReq
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			_ = enc.Encode(rpcResp{
				JSONRPC: "2.0",
				Error:   &rpcErr{Code: -32700, Message: fmt.Sprintf("parse error: %v", err)},
			})
			continue
		}

		// Notifications have no ID and expect no response.
		isNotification := len(req.ID) == 0 || string(req.ID) == "null"
		resp := s.handleRequest(ctx, req)
		if !isNotification && resp != nil {
			if err := enc.Encode(resp); err != nil {
				return err
			}
		}
	}
	return scanner.Err()
}

// ServeHTTP exposes MCP over Streamable HTTP (POST JSON-RPC 2.0) for HTTP-based MCP clients.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed; use POST with JSON-RPC 2.0", http.StatusMethodNotAllowed)
		return
	}
	defer r.Body.Close()

	body, err := io.ReadAll(io.LimitReader(r.Body, 16*1024*1024))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var req rpcReq
	if err := json.Unmarshal(body, &req); err != nil {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rpcResp{
			JSONRPC: "2.0",
			Error:   &rpcErr{Code: -32700, Message: fmt.Sprintf("parse error: %v", err)},
		})
		return
	}

	isNotification := len(req.ID) == 0 || string(req.ID) == "null"
	resp := s.handleRequest(r.Context(), req)
	if isNotification || resp == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (s *Server) handleRequest(ctx context.Context, req rpcReq) *rpcResp {
	switch req.Method {
	case "initialize":
		return &rpcResp{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": mcpProtocolVersion,
				"capabilities": map[string]any{
					"tools": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    "remkit",
					"version": protocol.Version,
				},
			},
		}

	case "notifications/initialized":
		return nil

	case "ping":
		return &rpcResp{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{},
		}

	case "tools/list":
		return &rpcResp{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": s.toolDefinitions(),
			},
		}

	case "tools/call":
		var p callToolParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return &rpcResp{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcErr{Code: -32602, Message: fmt.Sprintf("invalid params: %v", err)},
			}
		}
		res := s.callTool(ctx, p.Name, p.Arguments)
		return &rpcResp{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  res,
		}

	default:
		return &rpcResp{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcErr{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)},
		}
	}
}

func (s *Server) callTool(ctx context.Context, name string, rawArgs json.RawMessage) callToolResult {
	decode := func(dst any) error {
		if len(rawArgs) == 0 || string(rawArgs) == "null" {
			return nil
		}
		return json.Unmarshal(rawArgs, dst)
	}

	okJSON := func(v any) callToolResult {
		b, _ := json.MarshalIndent(v, "", "  ")
		return callToolResult{
			Content: []toolContent{{Type: "text", Text: string(b)}},
		}
	}
	errRes := func(err error) callToolResult {
		return callToolResult{
			Content: []toolContent{{Type: "text", Text: err.Error()}},
			IsError: true,
		}
	}

	switch name {
	case "remote_sysinfo":
		res, err := s.client.SysInfo(ctx)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_projects":
		res, err := s.client.ProjectList(ctx)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_session_create":
		var p protocol.SessionCreateParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := s.client.SessionCreate(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_session_list":
		res, err := s.client.SessionList(ctx)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_session_close":
		var p protocol.SessionIDParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := s.client.SessionClose(ctx, p.ID)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_ls":
		var p protocol.LsParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := s.client.Ls(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_read":
		var p protocol.ReadParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := s.client.Read(ctx, p)
		if err != nil {
			return errRes(err)
		}
		if res.IsBinary {
			return okJSON(res)
		}
		return callToolResult{
			Content: []toolContent{{Type: "text", Text: formatReadResult(res)}},
		}

	case "remote_write":
		var p protocol.WriteParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := s.client.Write(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_edit":
		var p protocol.EditParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := s.client.Edit(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_glob":
		var p protocol.GlobParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := s.client.Glob(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_grep":
		var p protocol.GrepParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := s.client.Grep(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_stat":
		var p protocol.StatParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := s.client.Stat(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_mkdir":
		var p protocol.MkdirParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := s.client.Mkdir(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_rm":
		var p protocol.RmParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := s.client.Rm(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_mv":
		var p protocol.MvParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := s.client.Mv(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_bash":
		var p protocol.ExecParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		p.Shell = "bash"
		res, err := s.client.Exec(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_exec":
		var p protocol.ExecParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := s.client.Exec(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_proc_start":
		var p protocol.ProcStartParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := s.client.ProcStart(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_proc_list":
		var p protocol.ProcListParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := s.client.ProcList(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_proc_status":
		var p protocol.ProcStatusParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := s.client.ProcStatus(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_proc_kill":
		var p protocol.ProcKillParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := s.client.ProcKill(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_upload":
		var p struct {
			protocol.ScopeParams
			LocalPath  string `json:"local_path"`
			RemotePath string `json:"remote_path"`
		}
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := s.client.UploadFileScoped(ctx, p.LocalPath, p.RemotePath, p.ScopeParams)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_download":
		var p struct {
			protocol.ScopeParams
			RemotePath string `json:"remote_path"`
			LocalPath  string `json:"local_path"`
		}
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := s.client.DownloadFileScoped(ctx, p.RemotePath, p.LocalPath, p.ScopeParams)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	default:
		return errRes(fmt.Errorf("unknown tool %q", name))
	}
}

func formatReadResult(r *protocol.ReadResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "File: %s (lines %d-%d of %d, line_ending=%s, encoding=%s, sha256=%s, truncated=%v)\n",
		r.Path, r.StartLine, r.EndLine, r.TotalLines, r.LineEnding, r.Encoding, r.SHA256, r.Truncated)
	if r.Content == "" {
		return b.String()
	}
	lines := strings.Split(r.Content, "\n")
	for i, line := range lines {
		fmt.Fprintf(&b, "%6d | %s\n", r.StartLine+i, line)
	}
	return b.String()
}

func (s *Server) toolDefinitions() []toolDef {
	obj := func(props map[string]any, required ...string) map[string]any {
		m := map[string]any{
			"type":       "object",
			"properties": props,
		}
		if len(required) > 0 {
			m["required"] = required
		}
		return m
	}
	scopedObj := func(props map[string]any, required ...string) map[string]any {
		props["project"] = map[string]any{
			"type":        "string",
			"description": "Optional registered project name on PC_B (see remote_projects). Defaults to the agent's default project.",
		}
		props["session_id"] = map[string]any{
			"type":        "string",
			"description": "Optional isolated session ID from remote_session_create (takes precedence over project).",
		}
		return obj(props, required...)
	}

	return []toolDef{
		{
			Name:        "remote_sysinfo",
			Description: "Inspect the remote host (PC_B): name, description, OS, CPU arch, hostname, registered projects, default shell, and installed dev toolchains.",
			InputSchema: obj(map[string]any{}),
		},
		{
			Name:        "remote_projects",
			Description: "List all projects registered on the remote agent (PC_B), including their names, directory paths, sandbox flags, descriptions, and default project.",
			InputSchema: obj(map[string]any{}),
		},
		{
			Name:        "remote_session_create",
			Description: "Create an isolated session bound to a named project on PC_B. Returns a session_id with isolated cwd, sandbox policy, and background process table.",
			InputSchema: obj(map[string]any{
				"project": map[string]any{"type": "string", "description": "Registered project name on PC_B (defaults to agent's default project)."},
				"label":   map[string]any{"type": "string", "description": "Optional human-readable label for this session."},
			}),
		},
		{
			Name:        "remote_session_list",
			Description: "List all active isolated sessions on PC_B.",
			InputSchema: obj(map[string]any{}),
		},
		{
			Name:        "remote_session_close",
			Description: "Close an isolated session on PC_B and terminate all background processes started inside it.",
			InputSchema: obj(map[string]any{
				"id": map[string]any{"type": "string", "description": "Session ID to close (e.g. sess-1)."},
			}, "id"),
		},
		{
			Name:        "remote_ls",
			Description: "List files and directories on the remote machine (PC_B).",
			InputSchema: scopedObj(map[string]any{
				"path":        map[string]any{"type": "string", "description": "Remote directory path (relative to project/session cwd or absolute). Defaults to project/session cwd."},
				"recursive":   map[string]any{"type": "boolean", "description": "List recursively."},
				"max_depth":   map[string]any{"type": "integer", "description": "Maximum recursion depth when recursive=true."},
				"show_hidden": map[string]any{"type": "boolean", "description": "Include dot-files and ignored directories."},
				"max_entries": map[string]any{"type": "integer", "description": "Maximum number of entries to return."},
			}),
		},
		{
			Name:        "remote_read",
			Description: "Read a text file on the remote machine (PC_B) with line numbers and optional line range.",
			InputSchema: scopedObj(map[string]any{
				"path":       map[string]any{"type": "string", "description": "Remote file path."},
				"start_line": map[string]any{"type": "integer", "description": "1-based start line (inclusive)."},
				"end_line":   map[string]any{"type": "integer", "description": "1-based end line (inclusive)."},
				"max_bytes":  map[string]any{"type": "integer", "description": "Maximum bytes to return."},
			}, "path"),
		},
		{
			Name:        "remote_write",
			Description: "Create, overwrite, or append to a file on the remote machine (PC_B). Parent directories are created automatically and existing permissions are preserved.",
			InputSchema: scopedObj(map[string]any{
				"path":            map[string]any{"type": "string", "description": "Remote file path."},
				"content":         map[string]any{"type": "string", "description": "Full text content to write."},
				"append":          map[string]any{"type": "boolean", "description": "Append to the file instead of overwriting."},
				"create_only":     map[string]any{"type": "boolean", "description": "Fail with conflict if the file already exists."},
				"expected_sha256": map[string]any{"type": "string", "description": "Optional optimistic-lock SHA-256 from a prior remote_read."},
			}, "path", "content"),
		},
		{
			Name:        "remote_edit",
			Description: "Perform exact text search-and-replace edits on a file on PC_B. Preserves CRLF/LF, UTF-8 BOM, and permissions. Supports transactional non-overlapping batch edits, dry_run preview, optimistic locking, and returns a unified diff.",
			InputSchema: scopedObj(map[string]any{
				"path":            map[string]any{"type": "string", "description": "Remote file path."},
				"old_text":        map[string]any{"type": "string", "description": "Exact existing text to replace (for a single edit)."},
				"new_text":        map[string]any{"type": "string", "description": "Replacement text (for a single edit)."},
				"replace_all":     map[string]any{"type": "boolean", "description": "Replace all occurrences instead of requiring a unique match."},
				"dry_run":         map[string]any{"type": "boolean", "description": "Validate edits and return unified diff without modifying disk."},
				"expected_sha256": map[string]any{"type": "string", "description": "Optional optimistic-lock SHA-256 from a prior remote_read."},
				"edits": map[string]any{
					"type":        "array",
					"description": "Batch list of {old_text, new_text} edits validated against the pre-edit snapshot and applied atomically.",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"old_text": map[string]any{"type": "string"},
							"new_text": map[string]any{"type": "string"},
						},
						"required": []string{"old_text", "new_text"},
					},
				},
			}, "path"),
		},
		{
			Name:        "remote_glob",
			Description: "Find files on the remote machine (PC_B) matching a glob pattern (supports ** recursive wildcards).",
			InputSchema: scopedObj(map[string]any{
				"pattern":     map[string]any{"type": "string", "description": "Glob pattern such as '**/*.go' or 'src/*.ts'."},
				"path":        map[string]any{"type": "string", "description": "Base directory on PC_B. Defaults to project/session cwd."},
				"show_hidden": map[string]any{"type": "boolean"},
				"max_results": map[string]any{"type": "integer"},
			}, "pattern"),
		},
		{
			Name:        "remote_grep",
			Description: "Search file contents on the remote machine (PC_B) using regular expressions or literal strings.",
			InputSchema: scopedObj(map[string]any{
				"pattern":       map[string]any{"type": "string", "description": "Regex or literal search pattern."},
				"path":          map[string]any{"type": "string", "description": "Directory or file to search. Defaults to project/session cwd."},
				"include":       map[string]any{"type": "string", "description": "Optional filename/path glob filter (e.g. '*.py' or 'src/**/*.go')."},
				"fixed_string":  map[string]any{"type": "boolean", "description": "Treat pattern as a literal string."},
				"ignore_case":   map[string]any{"type": "boolean", "description": "Case-insensitive search."},
				"context_lines": map[string]any{"type": "integer", "description": "Number of context lines before/after each match."},
				"max_matches":   map[string]any{"type": "integer", "description": "Maximum matches to return."},
			}, "pattern"),
		},
		{
			Name:        "remote_stat",
			Description: "Check whether a remote file or directory exists and inspect its metadata.",
			InputSchema: scopedObj(map[string]any{
				"path": map[string]any{"type": "string", "description": "Remote path."},
			}, "path"),
		},
		{
			Name:        "remote_mkdir",
			Description: "Create a directory (including parent directories) on the remote machine (PC_B).",
			InputSchema: scopedObj(map[string]any{
				"path": map[string]any{"type": "string", "description": "Remote directory path."},
			}, "path"),
		},
		{
			Name:        "remote_rm",
			Description: "Remove a file or directory on the remote machine (PC_B).",
			InputSchema: scopedObj(map[string]any{
				"path":      map[string]any{"type": "string", "description": "Remote path."},
				"recursive": map[string]any{"type": "boolean", "description": "Recursively remove directories."},
			}, "path"),
		},
		{
			Name:        "remote_mv",
			Description: "Move or rename a file or directory on the remote machine (PC_B).",
			InputSchema: scopedObj(map[string]any{
				"src": map[string]any{"type": "string", "description": "Source remote path."},
				"dst": map[string]any{"type": "string", "description": "Destination remote path."},
			}, "src", "dst"),
		},
		{
			Name:        "remote_bash",
			Description: "Run a Bash command on PC_B (uses bundled bash.exe with built-in rg/fd/jq/sed/awk/UTF-8 on Windows, or native /bin/bash on Linux/macOS).",
			InputSchema: scopedObj(map[string]any{
				"command":     map[string]any{"type": "string", "description": "Bash command line or script to run on PC_B."},
				"cwd":         map[string]any{"type": "string", "description": "Working directory on PC_B."},
				"timeout_sec": map[string]any{"type": "integer", "description": "Timeout in seconds (default 120)."},
				"env":         map[string]any{"type": "object", "description": "Additional environment variables.", "additionalProperties": map[string]any{"type": "string"}},
			}, "command"),
		},
		{
			Name:        "remote_exec",
			Description: "Execute a shell command on the remote machine (PC_B) for building, testing, running python/node/go/etc., and return stdout, stderr, exit_code, and duration.",
			InputSchema: scopedObj(map[string]any{
				"command":     map[string]any{"type": "string", "description": "Shell command line to run on PC_B."},
				"cwd":         map[string]any{"type": "string", "description": "Working directory on PC_B."},
				"shell":       map[string]any{"type": "string", "description": "Optional shell override (bash, sh, pwsh, powershell, cmd)."},
				"timeout_sec": map[string]any{"type": "integer", "description": "Timeout in seconds (default 120)."},
				"env":         map[string]any{"type": "object", "description": "Additional environment variables.", "additionalProperties": map[string]any{"type": "string"}},
			}, "command"),
		},
		{
			Name:        "remote_proc_start",
			Description: "Start a long-running background process (e.g. dev server, watcher, build) on PC_B and return its process ID.",
			InputSchema: scopedObj(map[string]any{
				"command": map[string]any{"type": "string", "description": "Command to launch in background."},
				"cwd":     map[string]any{"type": "string", "description": "Working directory on PC_B."},
				"shell":   map[string]any{"type": "string", "description": "Optional shell override."},
				"env":     map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
			}, "command"),
		},
		{
			Name:        "remote_proc_list",
			Description: "List managed background processes on PC_B (scoped to the given session_id or project).",
			InputSchema: scopedObj(map[string]any{}),
		},
		{
			Name:        "remote_proc_status",
			Description: "Check status and recent stdout/stderr logs of a managed background process on PC_B.",
			InputSchema: scopedObj(map[string]any{
				"id":         map[string]any{"type": "string", "description": "Managed process ID (e.g. proc-1)."},
				"tail_lines": map[string]any{"type": "integer", "description": "Return only the last N lines of logs."},
			}, "id"),
		},
		{
			Name:        "remote_proc_kill",
			Description: "Terminate a managed background process (and its child processes) on PC_B.",
			InputSchema: scopedObj(map[string]any{
				"id": map[string]any{"type": "string", "description": "Managed process ID."},
			}, "id"),
		},
		{
			Name:        "remote_upload",
			Description: "Upload a file from the local machine (PC_A) to the remote machine (PC_B).",
			InputSchema: scopedObj(map[string]any{
				"local_path":  map[string]any{"type": "string", "description": "Source path on PC_A."},
				"remote_path": map[string]any{"type": "string", "description": "Destination path on PC_B."},
			}, "local_path", "remote_path"),
		},
		{
			Name:        "remote_download",
			Description: "Download a file from the remote machine (PC_B) to the local machine (PC_A).",
			InputSchema: scopedObj(map[string]any{
				"remote_path": map[string]any{"type": "string", "description": "Source path on PC_B."},
				"local_path":  map[string]any{"type": "string", "description": "Destination path on PC_A."},
			}, "remote_path", "local_path"),
		},
	}
}
