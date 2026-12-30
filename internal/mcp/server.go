package mcp

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"remkit/internal/client"
	"remkit/internal/protocol"
)

const (
	mcpProtocolVersion      = "2024-11-05"
	remoteCUAToolPrefix     = "remote_cua_"
	remoteBrowserToolPrefix = "remote_browser_"
	cuaToolsListTimeout     = 10 * time.Second
)

type mcpToolRoute struct {
	server string
	tool   string
}

// Server exposes all remote agent capabilities as an MCP (Model Context Protocol)
// JSON-RPC 2.0 server so AI coding agents can operate the remote host natively.
type Server struct {
	client  *client.Client
	targets *TargetManager
	in      io.Reader
	out     io.Writer

	mu            sync.RWMutex
	mcpToolRoutes map[string]mcpToolRoute
}

func NewServer(c *client.Client, in io.Reader, out io.Writer) *Server {
	return &Server{
		client:        c,
		in:            in,
		out:           out,
		mcpToolRoutes: make(map[string]mcpToolRoute),
	}
}

// SetTargetManager enables multi-target support: exposes the remote_targets tool
// and allows every remote_* tool call to optionally pass "target": "<name>" to
// route that single call to another configured machine in config.json.
func (s *Server) SetTargetManager(tm *TargetManager) {
	s.targets = tm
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
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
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
	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusNoContent)
		return
	}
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
				"tools": s.listTools(ctx),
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

// extractTarget pulls out and removes an optional top-level "target" string field
// from tool arguments so downstream RPC / CUA / forwarded MCP schemas never see it.
func extractTarget(rawArgs json.RawMessage) (string, json.RawMessage) {
	if len(rawArgs) == 0 || string(rawArgs) == "null" {
		return "", rawArgs
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(rawArgs, &m); err != nil || len(m) == 0 {
		return "", rawArgs
	}
	rawTarget, ok := m["target"]
	if !ok {
		return "", rawArgs
	}
	var targetName string
	if err := json.Unmarshal(rawTarget, &targetName); err != nil {
		return "", rawArgs
	}
	delete(m, "target")
	cleaned, err := json.Marshal(m)
	if err != nil {
		return strings.TrimSpace(targetName), rawArgs
	}
	return strings.TrimSpace(targetName), cleaned
}

func (s *Server) callTool(ctx context.Context, name string, rawArgs json.RawMessage) callToolResult {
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

	if name == "remote_targets" {
		var p struct {
			Probe bool `json:"probe,omitempty"`
		}
		if len(rawArgs) > 0 && string(rawArgs) != "null" {
			if err := json.Unmarshal(rawArgs, &p); err != nil {
				return errRes(err)
			}
		}
		if s.targets != nil {
			items, defName, err := s.targets.List(ctx, p.Probe)
			if err != nil {
				return errRes(err)
			}
			return okJSON(map[string]any{
				"default": defName,
				"targets": items,
			})
		}
		return okJSON(map[string]any{
			"default": "",
			"targets": []TargetSummary{{
				Name:       "default",
				Hosts:      s.client.Endpoints(),
				ActiveHost: s.client.BaseURL(),
				Default:    true,
			}},
		})
	}

	targetName, cleanArgs := extractTarget(rawArgs)
	cli := s.client
	if targetName != "" {
		if s.targets == nil {
			return errRes(fmt.Errorf("target override %q is unavailable (MCP server was not started with config.json multi-target support)", targetName))
		}
		var err error
		cli, err = s.targets.Resolve(targetName)
		if err != nil {
			return errRes(err)
		}
	}

	return s.callToolWithClient(ctx, cli, name, cleanArgs)
}

func (s *Server) callToolWithClient(ctx context.Context, cli *client.Client, name string, rawArgs json.RawMessage) callToolResult {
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
		res, err := cli.SysInfo(ctx)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_projects":
		res, err := cli.ProjectList(ctx)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_session_create":
		var p protocol.SessionCreateParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.SessionCreate(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_session_list":
		res, err := cli.SessionList(ctx)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_session_close":
		var p protocol.SessionIDParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.SessionClose(ctx, p.ID)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_ls":
		var p protocol.LsParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.Ls(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_read":
		var p protocol.ReadParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.Read(ctx, p)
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
		res, err := cli.Write(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_edit":
		var p protocol.EditParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.Edit(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_glob":
		var p protocol.GlobParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.Glob(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_grep":
		var p protocol.GrepParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.Grep(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_stat":
		var p protocol.StatParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.Stat(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_mkdir":
		var p protocol.MkdirParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.Mkdir(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_rm":
		var p protocol.RmParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.Rm(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_mv":
		var p protocol.MvParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.Mv(ctx, p)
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
		res, err := cli.Exec(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_exec":
		var p protocol.ExecParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.Exec(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_proc_start":
		var p protocol.ProcStartParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.ProcStart(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_proc_list":
		var p protocol.ProcListParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.ProcList(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_proc_status":
		var p protocol.ProcStatusParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.ProcStatus(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_proc_kill":
		var p protocol.ProcKillParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.ProcKill(ctx, p)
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
		res, err := cli.UploadFileScoped(ctx, p.LocalPath, p.RemotePath, p.ScopeParams)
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
		res, err := cli.DownloadFileScoped(ctx, p.RemotePath, p.LocalPath, p.ScopeParams)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_screen_displays":
		res, err := cli.ScreenDisplays(ctx)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_screen_windows":
		var p protocol.ScreenWindowsParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.ScreenWindows(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_screenshot":
		var args struct {
			protocol.ScopeParams
			Mode         string         `json:"mode,omitempty"`
			Display      *int           `json:"display,omitempty"`
			DisplayID    string         `json:"display_id,omitempty"`
			AllDisplays  bool           `json:"all_displays,omitempty"`
			WindowID     string         `json:"window_id,omitempty"`
			PID          int            `json:"pid,omitempty"`
			Process      string         `json:"process,omitempty"`
			Title        string         `json:"title,omitempty"`
			TitleRegex   bool           `json:"title_regex,omitempty"`
			Active       bool           `json:"active,omitempty"`
			Pick         string         `json:"pick,omitempty"`
			Region       *protocol.Rect `json:"region,omitempty"`
			Restore      bool           `json:"restore,omitempty"`
			UseScreenDC  bool           `json:"use_screen_dc,omitempty"`
			Format       string         `json:"format,omitempty"`
			Quality      int            `json:"quality,omitempty"`
			MaxWidth     *int           `json:"max_width,omitempty"`
			MaxHeight    *int           `json:"max_height,omitempty"`
			RemotePath   string         `json:"remote_path,omitempty"`
			LocalPath    string         `json:"local_path,omitempty"`
			IncludeImage *bool          `json:"include_image,omitempty"`
		}
		if err := decode(&args); err != nil {
			return errRes(err)
		}

		// Default max_width=1920 for MCP callers so 4K/5K displays stay LLM-friendly;
		// callers may pass max_width: 0 explicitly to keep native full resolution.
		maxW := 1920
		if args.MaxWidth != nil {
			maxW = *args.MaxWidth
		}
		maxH := 0
		if args.MaxHeight != nil {
			maxH = *args.MaxHeight
		}

		p := protocol.ScreenCaptureParams{
			ScopeParams: args.ScopeParams,
			Mode:        args.Mode,
			Display:     args.Display,
			DisplayID:   args.DisplayID,
			AllDisplays: args.AllDisplays,
			WindowID:    args.WindowID,
			PID:         args.PID,
			Process:     args.Process,
			Title:       args.Title,
			TitleRegex:  args.TitleRegex,
			Active:      args.Active,
			Pick:        args.Pick,
			Region:      args.Region,
			Restore:     args.Restore,
			UseScreenDC: args.UseScreenDC,
			Format:      args.Format,
			Quality:     args.Quality,
			MaxWidth:    maxW,
			MaxHeight:   maxH,
			RemotePath:  args.RemotePath,
		}

		includeImg := true
		if args.IncludeImage != nil {
			includeImg = *args.IncludeImage
		}

		if !includeImg && strings.TrimSpace(args.LocalPath) == "" && strings.TrimSpace(args.RemotePath) != "" {
			res, err := cli.ScreenCaptureRPC(ctx, p)
			if err != nil {
				return errRes(err)
			}
			return okJSON(&res.ScreenCaptureMeta)
		}

		data, meta, err := cli.ScreenCapture(ctx, p)
		if err != nil {
			return errRes(err)
		}

		var absLocal string
		if lp := strings.TrimSpace(args.LocalPath); lp != "" {
			if err := os.MkdirAll(filepath.Dir(lp), 0o755); err != nil {
				return errRes(err)
			}
			if err := os.WriteFile(lp, data, 0o644); err != nil {
				return errRes(err)
			}
			absLocal, _ = filepath.Abs(lp)
		}

		metaPayload := struct {
			*protocol.ScreenCaptureMeta
			LocalPath string `json:"local_path,omitempty"`
		}{
			ScreenCaptureMeta: meta,
			LocalPath:         absLocal,
		}
		metaBytes, _ := json.MarshalIndent(metaPayload, "", "  ")

		content := []toolContent{
			{Type: "text", Text: string(metaBytes)},
		}
		if includeImg {
			content = append(content, toolContent{
				Type:     "image",
				Data:     base64.StdEncoding.EncodeToString(data),
				MimeType: meta.MimeType,
			})
		}
		return callToolResult{Content: content}

	case "remote_browser_tabs":
		res, err := cli.BrowserTabs(ctx)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_browser_open":
		var p protocol.BrowserOpenParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.BrowserOpen(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_browser_close":
		var p protocol.BrowserTabParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.BrowserClose(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_browser_navigate":
		var p protocol.BrowserNavigateParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.BrowserNavigate(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_browser_snapshot":
		var p protocol.BrowserSnapshotParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.BrowserSnapshot(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_browser_screenshot":
		var p protocol.BrowserScreenshotParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.BrowserScreenshot(ctx, p)
		if err != nil {
			return errRes(err)
		}
		metaBytes, _ := json.MarshalIndent(map[string]any{
			"tab_id":    res.TabID,
			"url":       res.URL,
			"title":     res.Title,
			"format":    res.Format,
			"mime_type": res.MimeType,
			"bytes":     res.Bytes,
		}, "", "  ")
		return callToolResult{
			Content: []toolContent{
				{Type: "text", Text: string(metaBytes)},
				{Type: "image", Data: res.DataBase64, MimeType: res.MimeType},
			},
		}

	case "remote_browser_click":
		var p protocol.BrowserClickParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.BrowserClick(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_browser_type":
		var p protocol.BrowserTypeParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.BrowserType(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_browser_press":
		var p protocol.BrowserPressParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.BrowserPress(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_browser_scroll":
		var p protocol.BrowserScrollParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.BrowserScroll(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_browser_evaluate":
		var p protocol.BrowserEvalParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.BrowserEvaluate(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_browser_console":
		var p protocol.BrowserConsoleParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.BrowserConsole(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_browser_network":
		var p protocol.BrowserNetworkParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.BrowserNetwork(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return okJSON(res)

	case "remote_browser_cdp":
		var p protocol.BrowserCDPParams
		if err := decode(&p); err != nil {
			return errRes(err)
		}
		res, err := cli.BrowserCDP(ctx, p)
		if err != nil {
			return errRes(err)
		}
		return callToolResult{Content: []toolContent{{Type: "text", Text: string(res)}}}

	default:
		if strings.HasPrefix(name, remoteCUAToolPrefix) {
			cuaTool := strings.TrimPrefix(name, remoteCUAToolPrefix)
			res, err := cli.CUACall(ctx, protocol.CUACallParams{
				Tool:      cuaTool,
				Arguments: rawArgs,
			})
			if err != nil {
				return errRes(err)
			}
			content := make([]toolContent, 0, len(res.Content))
			for _, c := range res.Content {
				content = append(content, toolContent{
					Type:     c.Type,
					Text:     c.Text,
					Data:     c.Data,
					MimeType: c.MimeType,
				})
			}
			if len(content) == 0 {
				content = []toolContent{{Type: "text", Text: "{}"}}
			}
			return callToolResult{
				Content: content,
				IsError: res.IsError,
			}
		}
		if route, ok := s.lookupMCPToolRoute(ctx, cli, name); ok {
			res, err := cli.MCPCall(ctx, protocol.MCPCallParams{
				Server:    route.server,
				Tool:      route.tool,
				Arguments: rawArgs,
			})
			if err != nil {
				return errRes(err)
			}
			content := make([]toolContent, 0, len(res.Content))
			for _, c := range res.Content {
				content = append(content, toolContent{
					Type:     c.Type,
					Text:     c.Text,
					Data:     c.Data,
					MimeType: c.MimeType,
				})
			}
			if len(content) == 0 {
				content = []toolContent{{Type: "text", Text: "{}"}}
			}
			return callToolResult{
				Content: content,
				IsError: res.IsError,
			}
		}
		return errRes(fmt.Errorf("unknown tool %q", name))
	}
}

func (s *Server) lookupMCPToolRoute(ctx context.Context, cli *client.Client, exposedName string) (mcpToolRoute, bool) {
	if cli == s.client {
		s.mu.RLock()
		route, ok := s.mcpToolRoutes[exposedName]
		s.mu.RUnlock()
		if ok {
			return route, true
		}
	}

	// Refresh forwarded MCP routes once in case tools/call arrived before tools/list
	// or when routing to a non-default target.
	mcpCtx, cancel := context.WithTimeout(ctx, cuaToolsListTimeout)
	defer cancel()
	res, err := cli.MCPTools(mcpCtx)
	if err != nil || res == nil || len(res.Tools) == 0 {
		return mcpToolRoute{}, false
	}
	if cli == s.client {
		s.mu.Lock()
		for _, t := range res.Tools {
			if t.ExposedName != "" {
				s.mcpToolRoutes[t.ExposedName] = mcpToolRoute{server: t.Server, tool: t.Name}
			}
		}
		route, ok := s.mcpToolRoutes[exposedName]
		s.mu.Unlock()
		return route, ok
	}
	for _, t := range res.Tools {
		if t.ExposedName == exposedName {
			return mcpToolRoute{server: t.Server, tool: t.Name}, true
		}
	}
	return mcpToolRoute{}, false
}

func mcpToolPermissionID(mcpName string) string {
	switch mcpName {
	case "remote_session_create":
		return "session.create"
	case "remote_session_list":
		return "session.list"
	case "remote_session_close":
		return "session.close"
	case "remote_ls":
		return "fs.ls"
	case "remote_read":
		return "fs.read"
	case "remote_write":
		return "fs.write"
	case "remote_edit":
		return "fs.edit"
	case "remote_glob":
		return "fs.glob"
	case "remote_grep":
		return "fs.grep"
	case "remote_stat":
		return "fs.stat"
	case "remote_mkdir":
		return "fs.mkdir"
	case "remote_rm":
		return "fs.rm"
	case "remote_mv":
		return "fs.mv"
	case "remote_bash", "remote_exec":
		return "exec.run"
	case "remote_proc_start":
		return "proc.start"
	case "remote_proc_list":
		return "proc.list"
	case "remote_proc_status":
		return "proc.status"
	case "remote_proc_kill":
		return "proc.kill"
	case "remote_upload":
		return "transfer.upload"
	case "remote_download":
		return "transfer.download"
	case "remote_screen_displays":
		return "screen.displays"
	case "remote_screen_windows":
		return "screen.windows"
	case "remote_screenshot":
		return "screen.capture"
	}
	if strings.HasPrefix(mcpName, remoteCUAToolPrefix) {
		return "cua." + strings.TrimPrefix(mcpName, remoteCUAToolPrefix)
	}
	if strings.HasPrefix(mcpName, remoteBrowserToolPrefix) {
		return "browser." + strings.TrimPrefix(mcpName, remoteBrowserToolPrefix)
	}
	return ""
}

func (s *Server) listTools(ctx context.Context) []toolDef {
	var perms protocol.ToolPermissions
	permCtx, permCancel := context.WithTimeout(ctx, 3*time.Second)
	if p, err := s.client.Permissions(permCtx); err == nil && p != nil {
		perms = p.Normalize()
	}
	permCancel()

	baseDefs := s.toolDefinitions()
	defs := make([]toolDef, 0, len(baseDefs))
	for _, d := range baseDefs {
		if pid := mcpToolPermissionID(d.Name); pid != "" && !perms.Allows(pid) {
			continue
		}
		defs = append(defs, d)
	}

	if perms.GroupAllowed(protocol.PermGroupCUA) {
		cuaCtx, cancel := context.WithTimeout(ctx, cuaToolsListTimeout)
		res, err := s.client.CUATools(cuaCtx)
		cancel()
		if err == nil && res != nil && res.Capability.Available && len(res.Tools) > 0 {
			for _, t := range res.Tools {
				if strings.TrimSpace(t.Name) == "" || !perms.Allows("cua."+t.Name) {
					continue
				}
				schema := map[string]any{
					"type":       "object",
					"properties": map[string]any{},
				}
				if len(t.InputSchema) > 0 {
					var parsed map[string]any
					if uerr := json.Unmarshal(t.InputSchema, &parsed); uerr == nil && len(parsed) > 0 {
						schema = parsed
					}
				}
				desc := strings.TrimSpace(t.Description)
				if desc != "" {
					desc = "[Remote Computer Use / open-computer-use] " + desc
				} else {
					desc = fmt.Sprintf("[Remote Computer Use / open-computer-use] Execute %s on the remote desktop.", t.Name)
				}
				defs = append(defs, toolDef{
					Name:        remoteCUAToolPrefix + t.Name,
					Description: desc,
					InputSchema: schema,
				})
			}
		}
	}

	if perms.GroupAllowed(protocol.PermGroupBrowser) {
		brCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		brCap, err := s.client.BrowserStatus(brCtx)
		cancel()
		if err == nil && brCap != nil && brCap.Enabled && brCap.Connected {
			for _, bd := range s.browserToolDefinitions() {
				if pid := mcpToolPermissionID(bd.Name); pid != "" && !perms.Allows(pid) {
					continue
				}
				defs = append(defs, bd)
			}
		}
	}

	if perms.GroupAllowed(protocol.PermGroupMCPProxy) {
		mcpCtx, cancel := context.WithTimeout(ctx, cuaToolsListTimeout)
		mcpRes, err := s.client.MCPTools(mcpCtx)
		cancel()
		if err == nil && mcpRes != nil && len(mcpRes.Tools) > 0 {
			routes := make(map[string]mcpToolRoute, len(mcpRes.Tools))
			for _, t := range mcpRes.Tools {
				if strings.TrimSpace(t.ExposedName) == "" {
					continue
				}
				if !perms.Allows("mcp."+t.Server) || !perms.Allows("mcp."+t.Server+"."+t.Name) {
					continue
				}
				schema := map[string]any{
					"type":       "object",
					"properties": map[string]any{},
				}
				if len(t.InputSchema) > 0 {
					var parsed map[string]any
					if uerr := json.Unmarshal(t.InputSchema, &parsed); uerr == nil && len(parsed) > 0 {
						schema = parsed
					}
				}
				desc := strings.TrimSpace(t.Description)
				if desc != "" {
					desc = fmt.Sprintf("[Remote MCP:%s] %s", t.Server, desc)
				} else {
					desc = fmt.Sprintf("[Remote MCP:%s] Execute %s via remkit-agent MCP proxy.", t.Server, t.Name)
				}
				routes[t.ExposedName] = mcpToolRoute{server: t.Server, tool: t.Name}
				defs = append(defs, toolDef{
					Name:        t.ExposedName,
					Description: desc,
					InputSchema: schema,
				})
			}
			s.mu.Lock()
			s.mcpToolRoutes = routes
			s.mu.Unlock()
		}
	}

	if s.targets != nil {
		targetProp := map[string]any{
			"type":        "string",
			"description": "Optional named remote target from config.json (omit to use the default target; call remote_targets to list available targets).",
		}
		for i := range defs {
			if defs[i].InputSchema == nil {
				defs[i].InputSchema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			props, ok := defs[i].InputSchema["properties"].(map[string]any)
			if !ok || props == nil {
				props = map[string]any{}
				defs[i].InputSchema["properties"] = props
			}
			if _, exists := props["target"]; !exists {
				props["target"] = targetProp
			}
		}
		targetsTool := toolDef{
			Name:        "remote_targets",
			Description: "List all named remote hosts configured in config.json (default target, failover hosts, descriptions, and optional reachability probe). Pass any target name via the optional 'target' parameter on other remote_* tools to operate that specific machine without changing the default.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"probe": map[string]any{
						"type":        "boolean",
						"description": "If true, concurrently ping each configured target to check reachability and active failover host.",
					},
				},
			},
		}
		defs = append([]toolDef{targetsTool}, defs...)
	}

	return defs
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
			"description": "Optional registered project name on the remote agent (see remote_projects). Defaults to the agent's default project.",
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
			Description: "Inspect the remote host: name, description, OS, CPU arch, hostname, registered projects, default shell, screen/computer-use capabilities, and installed dev toolchains.",
			InputSchema: obj(map[string]any{}),
		},
		{
			Name:        "remote_projects",
			Description: "List all projects registered on the remote agent, including their names, directory paths, sandbox flags, descriptions, and default project.",
			InputSchema: obj(map[string]any{}),
		},
		{
			Name:        "remote_session_create",
			Description: "Create an isolated session bound to a named project on the remote host. Returns a session_id with isolated cwd, sandbox policy, and background process table.",
			InputSchema: obj(map[string]any{
				"project": map[string]any{"type": "string", "description": "Registered project name on the remote agent (defaults to agent's default project)."},
				"label":   map[string]any{"type": "string", "description": "Optional human-readable label for this session."},
			}),
		},
		{
			Name:        "remote_session_list",
			Description: "List all active isolated sessions on the remote host.",
			InputSchema: obj(map[string]any{}),
		},
		{
			Name:        "remote_session_close",
			Description: "Close an isolated session on the remote host and terminate all background processes started inside it.",
			InputSchema: obj(map[string]any{
				"id": map[string]any{"type": "string", "description": "Session ID to close (e.g. sess-1)."},
			}, "id"),
		},
		{
			Name:        "remote_ls",
			Description: "List files and directories on the remote host.",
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
			Description: "Read a text file on the remote host with line numbers and optional line range.",
			InputSchema: scopedObj(map[string]any{
				"path":       map[string]any{"type": "string", "description": "Remote file path."},
				"start_line": map[string]any{"type": "integer", "description": "1-based start line (inclusive)."},
				"end_line":   map[string]any{"type": "integer", "description": "1-based end line (inclusive)."},
				"max_bytes":  map[string]any{"type": "integer", "description": "Maximum bytes to return."},
			}, "path"),
		},
		{
			Name:        "remote_write",
			Description: "Create, overwrite, or append to a file on the remote host. Parent directories are created automatically and existing permissions are preserved.",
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
			Description: "Perform exact text search-and-replace edits on a remote file. Preserves CRLF/LF, UTF-8 BOM, and permissions. Supports transactional non-overlapping batch edits, dry_run preview, optimistic locking, and returns a unified diff.",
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
			Description: "Find files on the remote host matching a glob pattern (supports ** recursive wildcards).",
			InputSchema: scopedObj(map[string]any{
				"pattern":     map[string]any{"type": "string", "description": "Glob pattern such as '**/*.go' or 'src/*.ts'."},
				"path":        map[string]any{"type": "string", "description": "Remote base directory. Defaults to project/session cwd."},
				"show_hidden": map[string]any{"type": "boolean"},
				"max_results": map[string]any{"type": "integer"},
			}, "pattern"),
		},
		{
			Name:        "remote_grep",
			Description: "Search file contents on the remote host using regular expressions or literal strings.",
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
			Description: "Create a directory (including parent directories) on the remote host.",
			InputSchema: scopedObj(map[string]any{
				"path": map[string]any{"type": "string", "description": "Remote directory path."},
			}, "path"),
		},
		{
			Name:        "remote_rm",
			Description: "Remove a file or directory on the remote host.",
			InputSchema: scopedObj(map[string]any{
				"path":      map[string]any{"type": "string", "description": "Remote path."},
				"recursive": map[string]any{"type": "boolean", "description": "Recursively remove directories."},
			}, "path"),
		},
		{
			Name:        "remote_mv",
			Description: "Move or rename a file or directory on the remote host.",
			InputSchema: scopedObj(map[string]any{
				"src": map[string]any{"type": "string", "description": "Source remote path."},
				"dst": map[string]any{"type": "string", "description": "Destination remote path."},
			}, "src", "dst"),
		},
		{
			Name:        "remote_bash",
			Description: "Run a Bash command on the remote host (uses bundled bash.exe with built-in rg/fd/jq/sed/awk/UTF-8 on Windows, or native /bin/bash on Linux/macOS).",
			InputSchema: scopedObj(map[string]any{
				"command":     map[string]any{"type": "string", "description": "Bash command line or script to run remotely."},
				"cwd":         map[string]any{"type": "string", "description": "Remote working directory."},
				"timeout_sec": map[string]any{"type": "integer", "description": "Timeout in seconds (default 120)."},
				"env":         map[string]any{"type": "object", "description": "Additional environment variables.", "additionalProperties": map[string]any{"type": "string"}},
			}, "command"),
		},
		{
			Name:        "remote_exec",
			Description: "Execute a shell command on the remote host for building, testing, running python/node/go/etc., and return stdout, stderr, exit_code, and duration.",
			InputSchema: scopedObj(map[string]any{
				"command":     map[string]any{"type": "string", "description": "Shell command line to run remotely."},
				"cwd":         map[string]any{"type": "string", "description": "Remote working directory."},
				"shell":       map[string]any{"type": "string", "description": "Optional shell override (bash, sh, pwsh, powershell, cmd)."},
				"timeout_sec": map[string]any{"type": "integer", "description": "Timeout in seconds (default 120)."},
				"env":         map[string]any{"type": "object", "description": "Additional environment variables.", "additionalProperties": map[string]any{"type": "string"}},
			}, "command"),
		},
		{
			Name:        "remote_proc_start",
			Description: "Start a long-running background process (e.g. dev server, watcher, build) on the remote host and return its process ID.",
			InputSchema: scopedObj(map[string]any{
				"command": map[string]any{"type": "string", "description": "Command to launch in background."},
				"cwd":     map[string]any{"type": "string", "description": "Remote working directory."},
				"shell":   map[string]any{"type": "string", "description": "Optional shell override."},
				"env":     map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
			}, "command"),
		},
		{
			Name:        "remote_proc_list",
			Description: "List managed background processes on the remote host (scoped to the given session_id or project).",
			InputSchema: scopedObj(map[string]any{}),
		},
		{
			Name:        "remote_proc_status",
			Description: "Check status and recent stdout/stderr logs of a managed background process on the remote host.",
			InputSchema: scopedObj(map[string]any{
				"id":         map[string]any{"type": "string", "description": "Managed process ID (e.g. proc-1)."},
				"tail_lines": map[string]any{"type": "integer", "description": "Return only the last N lines of logs."},
			}, "id"),
		},
		{
			Name:        "remote_proc_kill",
			Description: "Terminate a managed background process (and its child processes) on the remote host.",
			InputSchema: scopedObj(map[string]any{
				"id": map[string]any{"type": "string", "description": "Managed process ID."},
			}, "id"),
		},
		{
			Name:        "remote_upload",
			Description: "Upload a file from the local machine to the remote host.",
			InputSchema: scopedObj(map[string]any{
				"local_path":  map[string]any{"type": "string", "description": "Local source path."},
				"remote_path": map[string]any{"type": "string", "description": "Remote destination path."},
			}, "local_path", "remote_path"),
		},
		{
			Name:        "remote_download",
			Description: "Download a file from the remote host to the local machine.",
			InputSchema: scopedObj(map[string]any{
				"remote_path": map[string]any{"type": "string", "description": "Remote source path."},
				"local_path":  map[string]any{"type": "string", "description": "Local destination path."},
			}, "remote_path", "local_path"),
		},
		{
			Name:        "remote_screen_displays",
			Description: "List physical/logical displays attached to the remote host, including index, ID, bounds, DPI scale, and combined virtual desktop bounds.",
			InputSchema: obj(map[string]any{}),
		},
		{
			Name:        "remote_screen_windows",
			Description: "List top-level desktop windows on the remote host with window_id, PID, process name, title, bounds, and state. Supports filtering by pid, process name, and title.",
			InputSchema: obj(map[string]any{
				"pid":               map[string]any{"type": "integer", "description": "Filter by exact process ID."},
				"process":           map[string]any{"type": "string", "description": "Filter by process name (case-insensitive substring or glob, e.g. 'chrome', 'notepad', 'code*')."},
				"title":             map[string]any{"type": "string", "description": "Filter by window title (case-insensitive substring, or regex when title_regex=true)."},
				"title_regex":       map[string]any{"type": "boolean", "description": "Interpret title as a regular expression."},
				"include_hidden":    map[string]any{"type": "boolean", "description": "Include hidden/invisible windows (default false)."},
				"include_minimized": map[string]any{"type": "boolean", "description": "Include minimized windows (default true)."},
			}),
		},
		{
			Name:        "remote_screenshot",
			Description: "Capture a screenshot on the remote host (primary display, specific display, all displays, specific window, active window, window filtered by PID/process/title, or desktop region). Returns structured metadata plus an MCP image content block by default.",
			InputSchema: scopedObj(map[string]any{
				"mode":          map[string]any{"type": "string", "description": "Optional explicit mode: display, all, window, active, or region (auto-inferred from target parameters if omitted)."},
				"display":       map[string]any{"type": "integer", "description": "0-based display index from remote_screen_displays."},
				"display_id":    map[string]any{"type": "string", "description": "Display ID or name from remote_screen_displays."},
				"all_displays":  map[string]any{"type": "boolean", "description": "Capture the combined virtual desktop across all displays."},
				"window_id":     map[string]any{"type": "string", "description": "Exact window_id from remote_screen_windows."},
				"pid":           map[string]any{"type": "integer", "description": "Capture window belonging to this process ID."},
				"process":       map[string]any{"type": "string", "description": "Capture window matching this process name (case-insensitive substring or glob)."},
				"title":         map[string]any{"type": "string", "description": "Capture window matching this title (substring or regex when title_regex=true)."},
				"title_regex":   map[string]any{"type": "boolean", "description": "Interpret title as a regular expression."},
				"active":        map[string]any{"type": "boolean", "description": "Capture the currently focused foreground window."},
				"pick":          map[string]any{"type": "string", "description": "Multi-window selection policy: auto (default: active or largest), strict (error with candidates), largest, first, active."},
				"region": map[string]any{
					"type":        "object",
					"description": "Capture a rectangular desktop region in screen coordinates.",
					"properties": map[string]any{
						"x":      map[string]any{"type": "integer"},
						"y":      map[string]any{"type": "integer"},
						"width":  map[string]any{"type": "integer"},
						"height": map[string]any{"type": "integer"},
					},
					"required": []string{"x", "y", "width", "height"},
				},
				"restore":       map[string]any{"type": "boolean", "description": "Restore a minimized window before capturing."},
				"use_screen_dc": map[string]any{"type": "boolean", "description": "Windows: force screen-DC BitBlt instead of PrintWindow for window capture."},
				"format":        map[string]any{"type": "string", "description": "Image format: png (default) or jpeg."},
				"quality":       map[string]any{"type": "integer", "description": "JPEG quality 1-100 (default 85)."},
				"max_width":     map[string]any{"type": "integer", "description": "Downscale width preserving aspect ratio (defaults to 1920 in MCP; pass 0 for native resolution)."},
				"max_height":    map[string]any{"type": "integer", "description": "Optional max height downscale preserving aspect ratio."},
				"remote_path":   map[string]any{"type": "string", "description": "Optional path on the remote host to also save the screenshot file."},
				"local_path":    map[string]any{"type": "string", "description": "Optional path on the local host to also save the screenshot file."},
				"include_image": map[string]any{"type": "boolean", "description": "Include MCP image block in response (default true)."},
			}),
		},
	}
}

func (s *Server) browserToolDefinitions() []toolDef {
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
	tabProps := func(extra map[string]any) map[string]any {
		props := map[string]any{
			"tab_id":     map[string]any{"type": "integer", "description": "Shared browser tab ID (from remote_browser_tabs or remote_browser_open)."},
			"browser_id": map[string]any{"type": "integer", "description": "Optional connected browser ID when multiple browsers are connected."},
		}
		for k, v := range extra {
			props[k] = v
		}
		return props
	}

	return []toolDef{
		{
			Name:        "remote_browser_tabs",
			Description: "[Remote Browser] List all tabs currently shared in the 'RemKit' tab group on the remote machine's Chrome/Edge browser.",
			InputSchema: obj(map[string]any{}),
		},
		{
			Name:        "remote_browser_open",
			Description: "[Remote Browser] Open a new shared tab in the 'RemKit' tab group on the remote browser.",
			InputSchema: obj(map[string]any{
				"url":        map[string]any{"type": "string", "description": "URL to open (e.g. http://localhost:3000)."},
				"active":     map[string]any{"type": "boolean", "description": "Focus the new tab (default true)."},
				"browser_id": map[string]any{"type": "integer", "description": "Optional browser ID."},
			}),
		},
		{
			Name:        "remote_browser_close",
			Description: "[Remote Browser] Close a shared tab in the remote browser.",
			InputSchema: obj(tabProps(nil), "tab_id"),
		},
		{
			Name:        "remote_browser_navigate",
			Description: "[Remote Browser] Navigate a shared tab to a URL or trigger back/forward/reload.",
			InputSchema: obj(tabProps(map[string]any{
				"url":    map[string]any{"type": "string", "description": "Target URL to navigate to."},
				"action": map[string]any{"type": "string", "description": "History/reload action: back, forward, or reload."},
			}), "tab_id"),
		},
		{
			Name:        "remote_browser_snapshot",
			Description: "[Remote Browser] Capture a compact snapshot of visible interactive elements (each assigned a ref like e1, e2 for click/type/scroll) plus optional page text excerpt.",
			InputSchema: obj(tabProps(map[string]any{
				"max_elements": map[string]any{"type": "integer", "description": "Max interactive elements to return (default 150, max 500)."},
				"include_text": map[string]any{"type": "boolean", "description": "Include visible page text excerpt (up to 4000 chars)."},
			}), "tab_id"),
		},
		{
			Name:        "remote_browser_screenshot",
			Description: "[Remote Browser] Capture a PNG/JPEG screenshot of a shared tab and return it as an MCP image block.",
			InputSchema: obj(tabProps(map[string]any{
				"format":    map[string]any{"type": "string", "description": "Image format: png (default) or jpeg."},
				"quality":   map[string]any{"type": "integer", "description": "JPEG quality 1-100 (default 82)."},
				"full_page": map[string]any{"type": "boolean", "description": "Capture full scrollable page beyond viewport."},
			}), "tab_id"),
		},
		{
			Name:        "remote_browser_click",
			Description: "[Remote Browser] Click an element by ref (from remote_browser_snapshot), CSS selector, or viewport coordinates (x, y).",
			InputSchema: obj(tabProps(map[string]any{
				"ref":         map[string]any{"type": "string", "description": "Element ref from remote_browser_snapshot (e.g. e12)."},
				"selector":    map[string]any{"type": "string", "description": "CSS selector (alternative to ref)."},
				"x":           map[string]any{"type": "number", "description": "Viewport X coordinate (alternative to ref/selector)."},
				"y":           map[string]any{"type": "number", "description": "Viewport Y coordinate (alternative to ref/selector)."},
				"button":      map[string]any{"type": "string", "description": "Mouse button: left (default), right, or middle."},
				"click_count": map[string]any{"type": "integer", "description": "1 (default) for single click, 2 for double click."},
			}), "tab_id"),
		},
		{
			Name:        "remote_browser_type",
			Description: "[Remote Browser] Focus an element (by ref or CSS selector) and insert text, optionally clearing existing value and pressing Enter.",
			InputSchema: obj(tabProps(map[string]any{
				"ref":      map[string]any{"type": "string", "description": "Element ref from remote_browser_snapshot."},
				"selector": map[string]any{"type": "string", "description": "CSS selector (alternative to ref)."},
				"text":     map[string]any{"type": "string", "description": "Text to type."},
				"clear":    map[string]any{"type": "boolean", "description": "Clear existing input value before typing."},
				"submit":   map[string]any{"type": "boolean", "description": "Press Enter after typing."},
			}), "tab_id", "text"),
		},
		{
			Name:        "remote_browser_press",
			Description: "[Remote Browser] Press a keyboard key or shortcut chord (e.g. Enter, Escape, Tab, Control+a, Meta+c) in the shared tab.",
			InputSchema: obj(tabProps(map[string]any{
				"key": map[string]any{"type": "string", "description": "Key or chord such as Enter, Escape, Tab, ArrowDown, Control+a."},
			}), "tab_id", "key"),
		},
		{
			Name:        "remote_browser_scroll",
			Description: "[Remote Browser] Scroll the page or a specific scrollable element (by ref or CSS selector).",
			InputSchema: obj(tabProps(map[string]any{
				"ref":       map[string]any{"type": "string", "description": "Optional scrollable element ref."},
				"selector":  map[string]any{"type": "string", "description": "Optional scrollable element CSS selector."},
				"direction": map[string]any{"type": "string", "description": "Scroll direction: down (default), up, left, or right."},
				"amount":    map[string]any{"type": "integer", "description": "Scroll distance in pixels (default 500)."},
			}), "tab_id"),
		},
		{
			Name:        "remote_browser_evaluate",
			Description: "[Remote Browser] Evaluate a JavaScript expression in the shared tab (supports async promises and returns JSON value).",
			InputSchema: obj(tabProps(map[string]any{
				"expression": map[string]any{"type": "string", "description": "JavaScript expression to evaluate."},
			}), "tab_id", "expression"),
		},
		{
			Name:        "remote_browser_console",
			Description: "[Remote Browser] Read captured console messages and uncaught page exceptions for a shared tab.",
			InputSchema: obj(tabProps(map[string]any{
				"level": map[string]any{"type": "string", "description": "Optional level filter (error, warning, log, info)."},
				"limit": map[string]any{"type": "integer", "description": "Max entries to return (default 50)."},
				"clear": map[string]any{"type": "boolean", "description": "Clear buffered console entries after reading."},
			}), "tab_id"),
		},
		{
			Name:        "remote_browser_network",
			Description: "[Remote Browser] Read captured network requests, HTTP status codes, and failures for a shared tab.",
			InputSchema: obj(tabProps(map[string]any{
				"url_contains": map[string]any{"type": "string", "description": "Filter requests whose URL contains this substring."},
				"failed_only":  map[string]any{"type": "boolean", "description": "Only return failed or HTTP >= 400 requests."},
				"limit":        map[string]any{"type": "integer", "description": "Max entries to return (default 50)."},
				"clear":        map[string]any{"type": "boolean", "description": "Clear buffered network entries after reading."},
			}), "tab_id"),
		},
		{
			Name:        "remote_browser_cdp",
			Description: "[Remote Browser] Send a raw Chrome DevTools Protocol (CDP 1.3) command to a shared tab.",
			InputSchema: obj(tabProps(map[string]any{
				"method":     map[string]any{"type": "string", "description": "CDP method name (e.g. Network.getResponseBody, DOM.getDocument)."},
				"params":     map[string]any{"type": "object", "description": "Optional CDP command parameters object."},
				"session_id": map[string]any{"type": "string", "description": "Optional child frame/worker CDP sessionId."},
			}), "tab_id", "method"),
		},
	}
}
