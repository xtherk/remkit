package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"remkit/internal/protocol"
)

const (
	mcpProxyProtocolVersion = "2024-11-05"
	mcpProxyInitTimeout     = 20 * time.Second
	mcpProxyDefaultTimeout  = 60 * time.Second
)

var validMCPServerNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,47}$`)

type mcpProxyManager struct {
	mu      sync.RWMutex
	servers map[string]*mcpUpstream
}

func newMCPProxyManager(initial []protocol.MCPServerConfig) *mcpProxyManager {
	m := &mcpProxyManager{
		servers: make(map[string]*mcpUpstream),
	}
	for _, cfg := range initial {
		norm, err := normalizeMCPServerConfig(cfg)
		if err != nil {
			continue
		}
		m.servers[norm.Name] = newMCPUpstream(norm)
	}
	return m
}

func normalizeMCPServerConfig(cfg protocol.MCPServerConfig) (protocol.MCPServerConfig, error) {
	cfg.Name = strings.ToLower(strings.TrimSpace(cfg.Name))
	if !validMCPServerNameRe.MatchString(cfg.Name) {
		return cfg, fmt.Errorf("invalid MCP server name %q (must match ^[a-z0-9][a-z0-9_-]{0,47}$)", cfg.Name)
	}
	cfg.Transport = strings.ToLower(strings.TrimSpace(cfg.Transport))
	if cfg.Transport == "" {
		if strings.TrimSpace(cfg.URL) != "" && strings.TrimSpace(cfg.Command) == "" {
			cfg.Transport = "http"
		} else {
			cfg.Transport = "stdio"
		}
	}
	cfg.Description = strings.TrimSpace(cfg.Description)
	cfg.ToolPrefix = strings.TrimSpace(cfg.ToolPrefix)
	cfg.Command = strings.TrimSpace(cfg.Command)
	cfg.Cwd = strings.TrimSpace(cfg.Cwd)
	cfg.URL = strings.TrimSpace(cfg.URL)
	if cfg.TimeoutSec < 0 {
		cfg.TimeoutSec = 0
	}

	switch cfg.Transport {
	case "stdio":
		if cfg.Command == "" {
			return cfg, fmt.Errorf("command is required for stdio MCP server %q", cfg.Name)
		}
	case "http":
		if cfg.URL == "" || (!strings.HasPrefix(cfg.URL, "http://") && !strings.HasPrefix(cfg.URL, "https://")) {
			return cfg, fmt.Errorf("valid http:// or https:// url is required for http MCP server %q", cfg.Name)
		}
	default:
		return cfg, fmt.Errorf("unsupported transport %q (expected stdio or http)", cfg.Transport)
	}

	// Clean empty map entries.
	if len(cfg.Env) > 0 {
		cleanEnv := make(map[string]string, len(cfg.Env))
		for k, v := range cfg.Env {
			kk := strings.TrimSpace(k)
			if kk != "" {
				cleanEnv[kk] = v
			}
		}
		cfg.Env = cleanEnv
	}
	if len(cfg.Headers) > 0 {
		cleanHdr := make(map[string]string, len(cfg.Headers))
		for k, v := range cfg.Headers {
			kk := strings.TrimSpace(k)
			if kk != "" {
				cleanHdr[kk] = v
			}
		}
		cfg.Headers = cleanHdr
	}
	return cfg, nil
}

func (m *mcpProxyManager) CloseAll() {
	if m == nil {
		return
	}
	m.mu.RLock()
	list := make([]*mcpUpstream, 0, len(m.servers))
	for _, s := range m.servers {
		list = append(list, s)
	}
	m.mu.RUnlock()
	for _, s := range list {
		s.Close()
	}
}

func (m *mcpProxyManager) count() int {
	if m == nil {
		return 0
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.servers)
}

func (m *mcpProxyManager) configsSnapshot() []protocol.MCPServerConfig {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]protocol.MCPServerConfig, 0, len(m.servers))
	for _, s := range m.servers {
		out = append(out, s.configCopy())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (m *mcpProxyManager) get(name string) (*mcpUpstream, bool) {
	if m == nil {
		return nil, false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.servers[strings.ToLower(strings.TrimSpace(name))]
	return s, ok
}

func (m *mcpProxyManager) all() []*mcpUpstream {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*mcpUpstream, 0, len(m.servers))
	for _, s := range m.servers {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].cfg.Name < out[j].cfg.Name })
	return out
}

// ---- Agent public methods (RPC + Admin) ----

func (a *Agent) persistMCPServersLocked() error {
	if a.configPath == "" {
		return nil
	}
	fc, _, err := LoadFileConfig(a.configPath, false)
	if err != nil {
		return err
	}
	fc.MCPServers = a.mcpProxy.configsSnapshot()
	return SaveFileConfig(a.configPath, fc)
}

// MCPAdminList returns full config + live runtime state for the Web console.
func (a *Agent) MCPAdminList() []protocol.MCPServerAdminView {
	servers := a.mcpProxy.all()
	out := make([]protocol.MCPServerAdminView, 0, len(servers))
	for _, s := range servers {
		out = append(out, s.adminView())
	}
	return out
}

// MCPAdminUpsert adds or updates an upstream MCP server (Admin API only).
func (a *Agent) MCPAdminUpsert(cfg protocol.MCPServerConfig, mustExist, mustNotExist bool) (protocol.MCPServerAdminView, error) {
	norm, err := normalizeMCPServerConfig(cfg)
	if err != nil {
		return protocol.MCPServerAdminView{}, invalidParamsErr(err.Error())
	}

	var replaced *mcpUpstream
	a.mcpProxy.mu.Lock()
	existing, exists := a.mcpProxy.servers[norm.Name]
	if mustNotExist && exists {
		a.mcpProxy.mu.Unlock()
		return protocol.MCPServerAdminView{}, conflictErr(fmt.Sprintf("MCP server %q already exists", norm.Name))
	}
	if mustExist && !exists {
		a.mcpProxy.mu.Unlock()
		return protocol.MCPServerAdminView{}, notFoundErr(fmt.Sprintf("MCP server %q not found", norm.Name))
	}
	replaced = existing
	fresh := newMCPUpstream(norm)
	a.mcpProxy.servers[norm.Name] = fresh
	a.mcpProxy.mu.Unlock()

	if replaced != nil {
		replaced.Close()
	}

	a.mu.Lock()
	perr := a.persistMCPServersLocked()
	a.mu.Unlock()
	if perr != nil {
		return fresh.adminView(), internalErr(fmt.Sprintf("persist mcp_servers: %v", perr))
	}
	return fresh.adminView(), nil
}

// MCPAdminRemove stops and removes a configured upstream MCP server (Admin API only).
func (a *Agent) MCPAdminRemove(name string) error {
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" {
		return invalidParamsErr("name is required")
	}

	a.mcpProxy.mu.Lock()
	existing, ok := a.mcpProxy.servers[key]
	if !ok {
		a.mcpProxy.mu.Unlock()
		return notFoundErr(fmt.Sprintf("MCP server %q not found", key))
	}
	delete(a.mcpProxy.servers, key)
	a.mcpProxy.mu.Unlock()

	existing.Close()

	a.mu.Lock()
	perr := a.persistMCPServersLocked()
	a.mu.Unlock()
	if perr != nil {
		return internalErr(fmt.Sprintf("persist mcp_servers: %v", perr))
	}
	return nil
}

// MCPAdminTest connects to (or refreshes) a configured MCP server and fetches its tools/list.
func (a *Agent) MCPAdminTest(ctx context.Context, name string) (protocol.MCPServerAdminView, int64, error) {
	s, ok := a.mcpProxy.get(name)
	if !ok {
		return protocol.MCPServerAdminView{}, 0, notFoundErr(fmt.Sprintf("MCP server %q not found", name))
	}
	start := time.Now()
	testCtx, cancel := context.WithTimeout(ctx, mcpProxyInitTimeout)
	defer cancel()
	_, err := s.listTools(testCtx, true)
	dur := time.Since(start).Milliseconds()
	view := s.adminView()
	if err != nil {
		return view, dur, internalErr(err.Error())
	}
	return view, dur, nil
}

// MCPAdminRestart stops the upstream subprocess/session and re-fetches tools if enabled.
func (a *Agent) MCPAdminRestart(ctx context.Context, name string) (protocol.MCPServerAdminView, error) {
	s, ok := a.mcpProxy.get(name)
	if !ok {
		return protocol.MCPServerAdminView{}, notFoundErr(fmt.Sprintf("MCP server %q not found", name))
	}
	s.Close()
	if s.configCopy().Enabled {
		testCtx, cancel := context.WithTimeout(ctx, mcpProxyInitTimeout)
		defer cancel()
		_, _ = s.listTools(testCtx, true)
	}
	return s.adminView(), nil
}

// MCPAdminImport imports standard Claude/Cursor/Codex `{"mcpServers": { ... }}` JSON blocks.
func (a *Agent) MCPAdminImport(raw []byte) ([]protocol.MCPServerAdminView, error) {
	var wrapper struct {
		MCPServers map[string]struct {
			Transport   string            `json:"transport,omitempty"`
			Type        string            `json:"type,omitempty"`
			Command     string            `json:"command,omitempty"`
			Args        []string          `json:"args,omitempty"`
			Env         map[string]string `json:"env,omitempty"`
			Cwd         string            `json:"cwd,omitempty"`
			URL         string            `json:"url,omitempty"`
			Headers     map[string]string `json:"headers,omitempty"`
			Description string            `json:"description,omitempty"`
			ToolPrefix  string            `json:"tool_prefix,omitempty"`
			Enabled     *bool             `json:"enabled,omitempty"`
			Aggregate   *bool             `json:"aggregate,omitempty"`
			TimeoutSec  int               `json:"timeout_sec,omitempty"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &wrapper); err != nil {
		return nil, invalidParamsErr(fmt.Sprintf("invalid JSON: %v", err))
	}
	if len(wrapper.MCPServers) == 0 {
		// Also accept a flat map { "name": { "command": ... } } without mcpServers wrapper.
		if err := json.Unmarshal(raw, &wrapper.MCPServers); err != nil || len(wrapper.MCPServers) == 0 {
			return nil, invalidParamsErr("JSON must contain a non-empty \"mcpServers\" object")
		}
	}

	var imported []protocol.MCPServerAdminView
	for rawName, spec := range wrapper.MCPServers {
		name := sanitizeMCPName(rawName)
		if name == "" {
			return nil, invalidParamsErr(fmt.Sprintf("cannot derive valid server name from %q", rawName))
		}
		transport := spec.Transport
		if transport == "" {
			transport = spec.Type
		}
		if strings.EqualFold(transport, "streamable-http") || strings.EqualFold(transport, "streamable_http") {
			transport = "http"
		}
		enabled := true
		if spec.Enabled != nil {
			enabled = *spec.Enabled
		}
		view, err := a.MCPAdminUpsert(protocol.MCPServerConfig{
			Name:        name,
			Transport:   transport,
			Enabled:     enabled,
			Aggregate:   spec.Aggregate,
			Description: spec.Description,
			ToolPrefix:  spec.ToolPrefix,
			TimeoutSec:  spec.TimeoutSec,
			Command:     spec.Command,
			Args:        spec.Args,
			Cwd:         spec.Cwd,
			Env:         spec.Env,
			URL:         spec.URL,
			Headers:     spec.Headers,
		}, false, false)
		if err != nil {
			return nil, err
		}
		imported = append(imported, view)
	}
	return imported, nil
}

func sanitizeMCPName(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-_")
	if len(out) > 48 {
		out = out[:48]
	}
	return out
}

// MCPList handles the read-only `mcp.list` JSON-RPC method.
func (a *Agent) MCPList() *protocol.MCPListResult {
	servers := a.mcpProxy.all()
	out := make([]protocol.MCPServerStatus, 0, len(servers))
	for _, s := range servers {
		out = append(out, s.status())
	}
	return &protocol.MCPListResult{Servers: out}
}

// MCPHubSettings returns the current aggregated /mcp endpoint settings.
func (a *Agent) MCPHubSettings() protocol.MCPHubSettings {
	a.mu.RLock()
	s := a.mcpHub
	a.mu.RUnlock()
	return s
}

// SetMCPHubSettings updates aggregated /mcp endpoint settings and persists them to agent.json.
func (a *Agent) SetMCPHubSettings(s protocol.MCPHubSettings) (protocol.MCPHubSettings, error) {
	a.mu.Lock()
	a.mcpHub = s
	var err error
	if a.configPath != "" {
		var fc *FileConfig
		fc, _, err = LoadFileConfig(a.configPath, false)
		if err == nil {
			cp := s
			fc.MCPHub = &cp
			err = SaveFileConfig(a.configPath, fc)
		}
	}
	a.mu.Unlock()
	if err != nil {
		return s, internalErr(fmt.Sprintf("persist mcp_hub: %v", err))
	}
	return s, nil
}

// MCPTools handles the `mcp.tools` JSON-RPC method, aggregating tools across all enabled,
// aggregated, and permitted upstream MCP servers.
func (a *Agent) MCPTools(ctx context.Context) (*protocol.MCPToolsResult, error) {
	perms := a.Permissions()
	servers := a.mcpProxy.all()
	statuses := make([]protocol.MCPServerStatus, 0, len(servers))
	if !perms.GroupAllowed(protocol.PermGroupMCPProxy) {
		for _, s := range servers {
			statuses = append(statuses, s.status())
		}
		return &protocol.MCPToolsResult{Servers: statuses}, nil
	}

	var allTools []protocol.MCPTool
	for _, s := range servers {
		cfg := s.configCopy()
		if !cfg.Enabled || !cfg.IsAggregated() || !perms.Allows("mcp."+cfg.Name) {
			statuses = append(statuses, s.status())
			continue
		}
		listCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		tools, err := s.listTools(listCtx, false)
		cancel()
		statuses = append(statuses, s.status())
		if err != nil {
			// Don't fail the entire aggregation if one upstream server is temporarily down.
			continue
		}
		for _, t := range tools {
			if perms.Allows("mcp." + cfg.Name + "." + t.Name) {
				allTools = append(allTools, t)
			}
		}
	}
	return &protocol.MCPToolsResult{
		Servers: statuses,
		Tools:   allTools,
	}, nil
}

// MCPCall handles the `mcp.call` JSON-RPC method.
func (a *Agent) MCPCall(ctx context.Context, p protocol.MCPCallParams) (*protocol.MCPCallResult, error) {
	serverName := strings.ToLower(strings.TrimSpace(p.Server))
	toolName := strings.TrimSpace(p.Tool)
	if serverName == "" {
		return nil, invalidParamsErr("server is required")
	}
	if toolName == "" {
		return nil, invalidParamsErr("tool is required")
	}
	if rpcErr := a.checkPermission("mcp." + serverName); rpcErr != nil {
		return nil, rpcErr
	}
	if rpcErr := a.checkPermission("mcp." + serverName + "." + toolName); rpcErr != nil {
		return nil, rpcErr
	}

	s, ok := a.mcpProxy.get(serverName)
	if !ok {
		return nil, notFoundErr(fmt.Sprintf("MCP server %q not found", serverName))
	}
	cfg := s.configCopy()
	if !cfg.Enabled {
		return nil, forbiddenErr(fmt.Errorf("MCP server %q is disabled", serverName))
	}

	timeout := mcpProxyDefaultTimeout
	if p.TimeoutSec > 0 {
		timeout = time.Duration(p.TimeoutSec) * time.Second
	} else if cfg.TimeoutSec > 0 {
		timeout = time.Duration(cfg.TimeoutSec) * time.Second
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	content, isErr, err := s.callTool(callCtx, toolName, p.Arguments)
	if err != nil {
		return nil, internalErr(err.Error())
	}
	return &protocol.MCPCallResult{
		Server:     serverName,
		Tool:       toolName,
		Content:    content,
		IsError:    isErr,
		DurationMs: time.Since(start).Milliseconds(),
	}, nil
}

// ---- Direct Streamable HTTP MCP Forwarding Endpoints (/mcp and /mcp/<name>) ----

func (a *Agent) handleMCPProxyHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed; use POST with JSON-RPC 2.0", http.StatusMethodNotAllowed)
		return
	}

	// Determine target: /mcp (or /mcp/) for aggregated hub, or /mcp/<server_name> for single-server forwarding.
	sub := strings.TrimPrefix(r.URL.Path, protocol.MCPProxyPath)
	sub = strings.Trim(sub, "/")

	// When aggregated /mcp is requested with IncludeAgentTools enabled, delegate to the
	// unified built-in MCP server (which exposes built-in remote_* + CUA + aggregated upstream MCPs).
	if sub == "" {
		a.mu.RLock()
		includeBuiltin := a.mcpHub.IncludeAgentTools
		builtinH := a.builtinMCPHandler
		a.mu.RUnlock()
		if includeBuiltin && builtinH != nil {
			builtinH.ServeHTTP(w, r)
			return
		}
	}

	defer r.Body.Close()

	body, err := io.ReadAll(io.LimitReader(r.Body, 32*1024*1024))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	var req struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id,omitempty"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params,omitempty"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"jsonrpc": "2.0",
			"error":   map[string]any{"code": -32700, "message": fmt.Sprintf("parse error: %v", err)},
		})
		return
	}

	isNotification := len(req.ID) == 0 || string(bytes.TrimSpace(req.ID)) == "null"
	if req.Method == "notifications/initialized" || isNotification {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	writeOK := func(result any) {
		writeJSON(w, http.StatusOK, map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  result,
		})
	}
	writeErr := func(code int, msg string) {
		writeJSON(w, http.StatusOK, map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"error":   map[string]any{"code": code, "message": msg},
		})
	}

	switch req.Method {
	case "initialize":
		srvName := "remkit-mcp-hub"
		if sub != "" {
			srvName = "remkit-mcp-" + sub
		}
		writeOK(map[string]any{
			"protocolVersion": mcpProxyProtocolVersion,
			"capabilities": map[string]any{
				"tools": map[string]any{},
			},
			"serverInfo": map[string]any{
				"name":    srvName,
				"version": protocol.Version,
			},
		})
		return

	case "ping":
		writeOK(map[string]any{})
		return
	}

	// Aggregated hub: POST /mcp
	if sub == "" {
		switch req.Method {
		case "tools/list":
			res, err := a.MCPTools(r.Context())
			if err != nil {
				writeErr(-32603, err.Error())
				return
			}
			tools := make([]map[string]any, 0, len(res.Tools))
			for _, t := range res.Tools {
				var schema any = map[string]any{"type": "object", "properties": map[string]any{}}
				if len(t.InputSchema) > 0 {
					var parsed any
					if json.Unmarshal(t.InputSchema, &parsed) == nil && parsed != nil {
						schema = parsed
					}
				}
				tools = append(tools, map[string]any{
					"name":        t.ExposedName,
					"description": fmt.Sprintf("[MCP:%s] %s", t.Server, t.Description),
					"inputSchema": schema,
				})
			}
			writeOK(map[string]any{"tools": tools})
			return

		case "tools/call":
			var p struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				writeErr(-32602, fmt.Sprintf("invalid params: %v", err))
				return
			}
			serverName, toolName, found := a.resolveExposedMCPTool(r.Context(), p.Name)
			if !found {
				writeErr(-32602, fmt.Sprintf("unknown forwarded MCP tool %q", p.Name))
				return
			}
			callRes, err := a.MCPCall(r.Context(), protocol.MCPCallParams{
				Server:    serverName,
				Tool:      toolName,
				Arguments: p.Arguments,
			})
			if err != nil {
				writeOK(map[string]any{
					"content": []map[string]any{{"type": "text", "text": err.Error()}},
					"isError": true,
				})
				return
			}
			writeOK(formatMCPCallResultForJSONRPC(callRes))
			return

		default:
			writeErr(-32601, fmt.Sprintf("method not found on aggregated /mcp hub: %s", req.Method))
			return
		}
	}

	// Single-server direct forward: POST /mcp/<server_name>
	serverName := strings.ToLower(sub)
	if rpcErr := a.checkPermission("mcp." + serverName); rpcErr != nil {
		writeErr(rpcErr.Code, rpcErr.Message)
		return
	}
	upstream, ok := a.mcpProxy.get(serverName)
	if !ok {
		writeErr(protocol.ErrCodeNotFound, fmt.Sprintf("MCP server %q not found", serverName))
		return
	}
	if !upstream.configCopy().Enabled {
		writeErr(protocol.ErrCodeForbidden, fmt.Sprintf("MCP server %q is disabled", serverName))
		return
	}

	switch req.Method {
	case "tools/list":
		tools, err := upstream.listTools(r.Context(), false)
		if err != nil {
			writeErr(-32603, err.Error())
			return
		}
		perms := a.Permissions()
		out := make([]map[string]any, 0, len(tools))
		for _, t := range tools {
			if !perms.Allows("mcp." + serverName + "." + t.Name) {
				continue
			}
			var schema any = map[string]any{"type": "object", "properties": map[string]any{}}
			if len(t.InputSchema) > 0 {
				var parsed any
				if json.Unmarshal(t.InputSchema, &parsed) == nil && parsed != nil {
					schema = parsed
				}
			}
			out = append(out, map[string]any{
				"name":        t.Name,
				"description": t.Description,
				"inputSchema": schema,
			})
		}
		writeOK(map[string]any{"tools": out})
		return

	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			writeErr(-32602, fmt.Sprintf("invalid params: %v", err))
			return
		}
		callRes, err := a.MCPCall(r.Context(), protocol.MCPCallParams{
			Server:    serverName,
			Tool:      p.Name,
			Arguments: p.Arguments,
		})
		if err != nil {
			writeOK(map[string]any{
				"content": []map[string]any{{"type": "text", "text": err.Error()}},
				"isError": true,
			})
			return
		}
		writeOK(formatMCPCallResultForJSONRPC(callRes))
		return

	default:
		rawRes, err := upstream.rawRequest(r.Context(), req.Method, req.Params)
		if err != nil {
			writeErr(-32603, err.Error())
			return
		}
		writeOK(rawRes)
	}
}

func (a *Agent) resolveExposedMCPTool(ctx context.Context, exposedName string) (serverName, toolName string, ok bool) {
	// Fast path: check cached tools first.
	for _, s := range a.mcpProxy.all() {
		if !s.configCopy().Enabled {
			continue
		}
		for _, t := range s.cachedToolsCopy() {
			if t.ExposedName == exposedName {
				return t.Server, t.Name, true
			}
		}
	}
	// Fallback: match by prefix if tools haven't been cached yet.
	for _, s := range a.mcpProxy.all() {
		cfg := s.configCopy()
		if !cfg.Enabled {
			continue
		}
		prefix := cfg.EffectiveToolPrefix()
		if strings.HasPrefix(exposedName, prefix) {
			return cfg.Name, strings.TrimPrefix(exposedName, prefix), true
		}
	}
	// Last resort: trigger discovery.
	if res, err := a.MCPTools(ctx); err == nil && res != nil {
		for _, t := range res.Tools {
			if t.ExposedName == exposedName {
				return t.Server, t.Name, true
			}
		}
	}
	return "", "", false
}

func formatMCPCallResultForJSONRPC(res *protocol.MCPCallResult) map[string]any {
	content := make([]map[string]any, 0, len(res.Content))
	for _, c := range res.Content {
		item := map[string]any{"type": c.Type}
		if c.Text != "" {
			item["text"] = c.Text
		}
		if c.Data != "" {
			item["data"] = c.Data
		}
		if c.MimeType != "" {
			item["mimeType"] = c.MimeType
		}
		content = append(content, item)
	}
	if len(content) == 0 {
		content = []map[string]any{{"type": "text", "text": "{}"}}
	}
	out := map[string]any{"content": content}
	if res.IsError {
		out["isError"] = true
	}
	return out
}

// ---- Individual Upstream MCP Server Runtime (Stdio + Streamable HTTP) ----

type mcpUpstream struct {
	mu          sync.Mutex
	cfg         protocol.MCPServerConfig
	cachedTools []protocol.MCPTool
	lastError   string

	// Stdio subprocess state
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	stderr *tailBuffer
	done   chan struct{}
	nextID atomic.Int64

	// Streamable HTTP client state
	httpClient  *http.Client
	httpSession string
	httpInited  bool
}

func newMCPUpstream(cfg protocol.MCPServerConfig) *mcpUpstream {
	return &mcpUpstream{
		cfg: cfg,
		httpClient: &http.Client{
			Timeout: 0, // per-request context deadline controls timeout
		},
	}
}

func (u *mcpUpstream) configCopy() protocol.MCPServerConfig {
	u.mu.Lock()
	defer u.mu.Unlock()
	cp := u.cfg
	if len(u.cfg.Args) > 0 {
		cp.Args = append([]string(nil), u.cfg.Args...)
	}
	if len(u.cfg.Env) > 0 {
		cp.Env = make(map[string]string, len(u.cfg.Env))
		for k, v := range u.cfg.Env {
			cp.Env[k] = v
		}
	}
	if len(u.cfg.Headers) > 0 {
		cp.Headers = make(map[string]string, len(u.cfg.Headers))
		for k, v := range u.cfg.Headers {
			cp.Headers[k] = v
		}
	}
	return cp
}

func (u *mcpUpstream) cachedToolsCopy() []protocol.MCPTool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.cachedTools) == 0 {
		return nil
	}
	out := make([]protocol.MCPTool, len(u.cachedTools))
	copy(out, u.cachedTools)
	return out
}

func (u *mcpUpstream) isRunningLocked() bool {
	if u.cfg.Transport == "http" {
		return u.httpInited
	}
	if u.cmd == nil || u.done == nil {
		return false
	}
	select {
	case <-u.done:
		return false
	default:
		return true
	}
}

func (u *mcpUpstream) status() protocol.MCPServerStatus {
	u.mu.Lock()
	defer u.mu.Unlock()
	return protocol.MCPServerStatus{
		Name:        u.cfg.Name,
		Transport:   u.cfg.Transport,
		Enabled:     u.cfg.Enabled,
		Aggregated:  u.cfg.IsAggregated(),
		Running:     u.isRunningLocked(),
		ToolCount:   len(u.cachedTools),
		ToolPrefix:  u.cfg.EffectiveToolPrefix(),
		Description: u.cfg.Description,
		Endpoint:    protocol.MCPProxyPath + "/" + u.cfg.Name,
		LastError:   u.lastError,
	}
}

func (u *mcpUpstream) adminView() protocol.MCPServerAdminView {
	u.mu.Lock()
	defer u.mu.Unlock()
	cp := u.cfg
	tools := make([]protocol.MCPTool, len(u.cachedTools))
	copy(tools, u.cachedTools)
	return protocol.MCPServerAdminView{
		Config:    cp,
		Running:   u.isRunningLocked(),
		ToolCount: len(u.cachedTools),
		Endpoint:  protocol.MCPProxyPath + "/" + u.cfg.Name,
		LastError: u.lastError,
		Tools:     tools,
	}
}

func (u *mcpUpstream) Close() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.stopLocked()
}

func (u *mcpUpstream) stopLocked() {
	if u.stdin != nil {
		_ = u.stdin.Close()
		u.stdin = nil
	}
	if u.cmd != nil {
		_ = killProcessTree(u.cmd)
		if u.done != nil {
			select {
			case <-u.done:
			case <-time.After(2 * time.Second):
			}
		}
		u.cmd = nil
	}
	u.stdout = nil
	u.stderr = nil
	u.done = nil
	u.httpInited = false
	u.httpSession = ""
}

func (u *mcpUpstream) listTools(ctx context.Context, forceRefresh bool) ([]protocol.MCPTool, error) {
	u.mu.Lock()
	defer u.mu.Unlock()

	if !forceRefresh && u.isRunningLocked() && len(u.cachedTools) > 0 {
		out := make([]protocol.MCPTool, len(u.cachedTools))
		copy(out, u.cachedTools)
		return out, nil
	}

	res, err := u.requestLocked(ctx, "tools/list", map[string]any{})
	if err != nil {
		u.lastError = err.Error()
		return nil, err
	}

	var parsed struct {
		Tools []struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			InputSchema json.RawMessage `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(res, &parsed); err != nil {
		u.lastError = fmt.Sprintf("parse tools/list: %v", err)
		return nil, errors.New(u.lastError)
	}

	prefix := u.cfg.EffectiveToolPrefix()
	tools := make([]protocol.MCPTool, 0, len(parsed.Tools))
	for _, t := range parsed.Tools {
		if strings.TrimSpace(t.Name) == "" {
			continue
		}
		schema := t.InputSchema
		if len(bytes.TrimSpace(schema)) == 0 {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		tools = append(tools, protocol.MCPTool{
			Server:      u.cfg.Name,
			Name:        t.Name,
			ExposedName: prefix + t.Name,
			Description: t.Description,
			InputSchema: schema,
		})
	}
	u.cachedTools = tools
	u.lastError = ""

	out := make([]protocol.MCPTool, len(tools))
	copy(out, tools)
	return out, nil
}

func (u *mcpUpstream) callTool(ctx context.Context, toolName string, rawArgs json.RawMessage) ([]protocol.CUAContent, bool, error) {
	u.mu.Lock()
	defer u.mu.Unlock()

	argsPayload := rawArgs
	if len(bytes.TrimSpace(argsPayload)) == 0 || string(bytes.TrimSpace(argsPayload)) == "null" {
		argsPayload = json.RawMessage(`{}`)
	}
	params := struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}{
		Name:      toolName,
		Arguments: argsPayload,
	}

	res, err := u.requestLocked(ctx, "tools/call", params)
	if err != nil {
		u.lastError = err.Error()
		return nil, false, err
	}

	var parsed struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text,omitempty"`
			Data     string `json:"data,omitempty"`
			MimeType string `json:"mimeType,omitempty"`
		} `json:"content"`
		IsError bool `json:"isError,omitempty"`
	}
	if err := json.Unmarshal(res, &parsed); err != nil {
		return nil, false, fmt.Errorf("parse MCP tools/call response: %w", err)
	}

	out := make([]protocol.CUAContent, 0, len(parsed.Content))
	for _, c := range parsed.Content {
		out = append(out, protocol.CUAContent{
			Type:     c.Type,
			Text:     c.Text,
			Data:     c.Data,
			MimeType: c.MimeType,
		})
	}
	u.lastError = ""
	return out, parsed.IsError, nil
}

func (u *mcpUpstream) rawRequest(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	var p any
	if len(bytes.TrimSpace(params)) > 0 {
		p = params
	}
	res, err := u.requestLocked(ctx, method, p)
	if err != nil {
		u.lastError = err.Error()
		return nil, err
	}
	u.lastError = ""
	return res, nil
}

func (u *mcpUpstream) requestLocked(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if u.cfg.Transport == "http" {
		return u.httpRequestLocked(ctx, method, params)
	}
	return u.stdioRequestWithRetryLocked(ctx, method, params)
}

// ---- Stdio transport ----

func (u *mcpUpstream) buildStdioCmdLocked() *exec.Cmd {
	command := u.cfg.Command
	args := append([]string(nil), u.cfg.Args...)

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		low := strings.ToLower(command)
		needsCmd := strings.HasSuffix(low, ".cmd") || strings.HasSuffix(low, ".bat")
		if !needsCmd && !strings.ContainsAny(command, `/\`) {
			if resolved, err := exec.LookPath(command); err == nil {
				rlow := strings.ToLower(resolved)
				if strings.HasSuffix(rlow, ".cmd") || strings.HasSuffix(rlow, ".bat") {
					command = resolved
					needsCmd = true
				}
			}
		}
		if needsCmd {
			cmdArgs := append([]string{"/D", "/C", command}, args...)
			cmd = exec.Command("cmd.exe", cmdArgs...)
		}
	}
	if cmd == nil {
		cmd = exec.Command(command, args...)
	}
	if u.cfg.Cwd != "" {
		cmd.Dir = u.cfg.Cwd
	}
	if len(u.cfg.Env) > 0 {
		env := os.Environ()
		for k, v := range u.cfg.Env {
			env = append(env, k+"="+v)
		}
		cmd.Env = env
	}
	configureProcAttr(cmd)
	return cmd
}

func (u *mcpUpstream) ensureStdioStartedLocked(ctx context.Context) error {
	if u.isRunningLocked() {
		return nil
	}
	u.stopLocked()

	cmd := u.buildStdioCmdLocked()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("mcp[%s] stdin pipe: %w", u.cfg.Name, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return fmt.Errorf("mcp[%s] stdout pipe: %w", u.cfg.Name, err)
	}
	stderrBuf := newTailBuffer(cuaStderrMaxBytes)
	cmd.Stderr = stderrBuf

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return fmt.Errorf("start mcp[%s] (%s): %w", u.cfg.Name, u.cfg.Command, err)
	}

	done := make(chan struct{})
	u.cmd = cmd
	u.stdin = stdin
	u.stdout = bufio.NewReaderSize(stdout, 64*1024)
	u.stderr = stderrBuf
	u.done = done

	go func() {
		_ = cmd.Wait()
		close(done)
	}()

	initCtx, cancel := context.WithTimeout(ctx, mcpProxyInitTimeout)
	defer cancel()

	initParams := map[string]any{
		"protocolVersion": mcpProxyProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo": map[string]any{
			"name":    "remkit-agent-proxy",
			"version": protocol.Version,
		},
	}
	if _, err := u.stdioSendLocked(initCtx, "initialize", initParams); err != nil {
		stderrMsg := strings.TrimSpace(stderrBuf.String())
		u.stopLocked()
		if stderrMsg != "" {
			return fmt.Errorf("mcp[%s] initialize failed: %w (stderr: %s)", u.cfg.Name, err, stderrMsg)
		}
		return fmt.Errorf("mcp[%s] initialize failed: %w", u.cfg.Name, err)
	}

	if err := u.stdioWriteLocked(map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/initialized",
	}); err != nil {
		u.stopLocked()
		return fmt.Errorf("mcp[%s] send initialized notification: %w", u.cfg.Name, err)
	}
	return nil
}

func (u *mcpUpstream) stdioRequestWithRetryLocked(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if err := u.ensureStdioStartedLocked(ctx); err != nil {
		return nil, err
	}
	res, err := u.stdioSendLocked(ctx, method, params)
	if err == nil {
		return res, nil
	}
	if ctx.Err() != nil || isMCPAppError(err) {
		return nil, err
	}
	u.stopLocked()
	if startErr := u.ensureStdioStartedLocked(ctx); startErr != nil {
		return nil, startErr
	}
	return u.stdioSendLocked(ctx, method, params)
}

func (u *mcpUpstream) stdioWriteLocked(msg any) error {
	payload, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	_, err = u.stdin.Write(payload)
	return err
}

func (u *mcpUpstream) stdioSendLocked(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := u.nextID.Add(1)
	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
	}
	if params != nil {
		req["params"] = params
	}
	if err := u.stdioWriteLocked(req); err != nil {
		u.stopLocked()
		return nil, fmt.Errorf("mcp[%s] write %s: %w", u.cfg.Name, method, err)
	}

	type readResult struct {
		result json.RawMessage
		err    error
	}
	ch := make(chan readResult, 1)
	stdout := u.stdout
	stderr := u.stderr
	srvName := u.cfg.Name

	go func() {
		for {
			raw, err := readMCPMessage(stdout)
			if err != nil {
				detail := strings.TrimSpace(stderr.String())
				if detail != "" {
					ch <- readResult{err: fmt.Errorf("mcp[%s] read %s: %w (stderr: %s)", srvName, method, err, detail)}
				} else {
					ch <- readResult{err: fmt.Errorf("mcp[%s] read %s: %w", srvName, method, err)}
				}
				return
			}
			var env struct {
				ID     json.RawMessage `json:"id"`
				Result json.RawMessage `json:"result"`
				Error  *struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal(raw, &env); err != nil {
				continue
			}
			if len(env.ID) == 0 || string(bytes.TrimSpace(env.ID)) == "null" {
				continue
			}
			var respID int64
			if err := json.Unmarshal(env.ID, &respID); err != nil {
				var respIDStr string
				if serr := json.Unmarshal(env.ID, &respIDStr); serr != nil {
					continue
				}
				parsed, perr := strconv.ParseInt(respIDStr, 10, 64)
				if perr != nil {
					continue
				}
				respID = parsed
			}
			if respID != id {
				continue
			}
			if env.Error != nil {
				ch <- readResult{err: &mcpAppError{code: env.Error.Code, message: env.Error.Message}}
				return
			}
			ch <- readResult{result: env.Result}
			return
		}
	}()

	select {
	case r := <-ch:
		return r.result, r.err
	case <-ctx.Done():
		u.stopLocked()
		<-ch
		return nil, fmt.Errorf("mcp[%s] %s timed out/canceled: %w", srvName, method, ctx.Err())
	}
}

// ---- Streamable HTTP transport ----

func (u *mcpUpstream) ensureHTTPInitedLocked(ctx context.Context) error {
	if u.httpInited {
		return nil
	}
	initCtx, cancel := context.WithTimeout(ctx, mcpProxyInitTimeout)
	defer cancel()

	initParams := map[string]any{
		"protocolVersion": mcpProxyProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo": map[string]any{
			"name":    "remkit-agent-proxy",
			"version": protocol.Version,
		},
	}
	if _, err := u.httpPostRPCLocked(initCtx, "initialize", initParams, false); err != nil {
		return fmt.Errorf("mcp[%s] HTTP initialize failed: %w", u.cfg.Name, err)
	}
	// Best-effort initialized notification.
	_, _ = u.httpPostRPCLocked(initCtx, "notifications/initialized", nil, true)
	u.httpInited = true
	return nil
}

func (u *mcpUpstream) httpRequestLocked(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if err := u.ensureHTTPInitedLocked(ctx); err != nil {
		return nil, err
	}
	res, err := u.httpPostRPCLocked(ctx, method, params, false)
	if err == nil {
		return res, nil
	}
	if ctx.Err() != nil || isMCPAppError(err) {
		return nil, err
	}
	// Session may have expired; re-initialize once and retry.
	u.httpInited = false
	u.httpSession = ""
	if initErr := u.ensureHTTPInitedLocked(ctx); initErr != nil {
		return nil, initErr
	}
	return u.httpPostRPCLocked(ctx, method, params, false)
}

func (u *mcpUpstream) httpPostRPCLocked(ctx context.Context, method string, params any, isNotification bool) (json.RawMessage, error) {
	id := u.nextID.Add(1)
	payload := map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
	}
	if !isNotification {
		payload["id"] = id
	}
	if params != nil {
		payload["params"] = params
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.cfg.URL, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range u.cfg.Headers {
		req.Header.Set(k, v)
	}
	if u.httpSession != "" {
		req.Header.Set("Mcp-Session-Id", u.httpSession)
	}

	resp, err := u.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("POST %s: %w", u.cfg.URL, err)
	}
	defer resp.Body.Close()

	if sid := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); sid != "" {
		u.httpSession = sid
	}

	if isNotification {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil, nil
	}

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, cuaMaxMessageBytes))
	if err != nil {
		return nil, fmt.Errorf("read HTTP MCP response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d from %s: %s", resp.StatusCode, u.cfg.URL, strings.TrimSpace(string(respBytes)))
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "text/event-stream") {
		return parseSSEMCPResponse(respBytes, id)
	}
	return parseJSONMCPResponse(respBytes)
}

func parseJSONMCPResponse(raw []byte) (json.RawMessage, error) {
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("decode MCP JSON response: %w", err)
	}
	if env.Error != nil {
		return nil, &mcpAppError{code: env.Error.Code, message: env.Error.Message}
	}
	return env.Result, nil
}

func parseSSEMCPResponse(raw []byte, expectedID int64) (json.RawMessage, error) {
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 64*1024), cuaMaxMessageBytes)
	var lastResult json.RawMessage
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var env struct {
			ID     json.RawMessage `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &env); err != nil {
			continue
		}
		if len(env.ID) > 0 {
			var respID int64
			if json.Unmarshal(env.ID, &respID) == nil && respID == expectedID {
				if env.Error != nil {
					return nil, &mcpAppError{code: env.Error.Code, message: env.Error.Message}
				}
				return env.Result, nil
			}
		}
		if len(env.Result) > 0 {
			lastResult = env.Result
		}
	}
	if len(lastResult) > 0 {
		return lastResult, nil
	}
	return nil, errors.New("no JSON-RPC response found in SSE stream")
}
