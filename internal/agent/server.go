package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"remkit/internal/protocol"
	"remkit/internal/security"
)

// Config holds runtime configuration for the remote agent.
type Config struct {
	Name           string
	Description    string
	Project        string
	DefaultProject string
	Projects       []protocol.ProjectConfig
	Sandbox        bool
	Token          string
	BashPath       string // Optional explicit path to bash / baocode-dev/bash-exe
	ConfigPath     string // Optional agent.json path to persist dynamic project edits
	WebUI          bool   // Serve embedded Web management console at "/"
	Screen         *bool  // Enable screen/window capture (defaults to true when nil)
	CUA            *bool                     // Enable open-computer-use integration when binary is present (defaults to true when nil)
	CUABin         string                     // Optional explicit path to open-computer-use (ocu) binary
	Browser              *bool                      // Enable RemKit Browser Bridge (defaults to true when nil)
	BrowserCompatBaoCode *bool                      // Also listen for BaoCode browser extension when BaoCode Desktop isn't running (defaults to true when nil)
	Permissions    *protocol.ToolPermissions  // Optional initial global tool permissions (defaults to full access)
	MCPServers     []protocol.MCPServerConfig // Optional upstream MCP servers to forward
	MCPHub         *protocol.MCPHubSettings   // Optional settings for aggregated /mcp endpoint
	Peers          []protocol.PeerConfig      // Optional downstream remkit-agent peers for chained relay
}

// Agent executes local filesystem, search, process, and shell operations on the host.
type Agent struct {
	mu             sync.RWMutex
	name           string
	description    string
	configPath     string
	webUI          bool
	screenEnabled  bool
	screen         screenBackend
	cua               *cuaBridge
	browser           *browserBridge
	mcpProxy          *mcpProxyManager
	mcpHub            protocol.MCPHubSettings
	builtinMCPHandler http.Handler
	permissions       protocol.ToolPermissions
	projects       map[string]*projectEntry
	defaultProject string
	peers          map[string]*peerEntry
	sessions       map[string]*sessionEntry
	sessionSeq     atomic.Uint64
	shell          shellRuntime
	token          string
}

// New creates a new Agent instance.
func New(cfg Config) (*Agent, error) {
	if strings.TrimSpace(cfg.Token) == "" {
		return nil, errors.New("agent token cannot be empty")
	}
	screenEnabled := true
	if cfg.Screen != nil {
		screenEnabled = *cfg.Screen
	}
	cuaEnabled := true
	if cfg.CUA != nil {
		cuaEnabled = *cfg.CUA
	}
	browserEnabled := true
	if cfg.Browser != nil {
		browserEnabled = *cfg.Browser
	}
	browserCompatBaoCode := true
	if cfg.BrowserCompatBaoCode != nil {
		browserCompatBaoCode = *cfg.BrowserCompatBaoCode
	}
	var perms protocol.ToolPermissions
	if cfg.Permissions != nil {
		perms = cfg.Permissions.Normalize()
	}
	mcpHub := protocol.MCPHubSettings{IncludeAgentTools: true}
	if cfg.MCPHub != nil {
		mcpHub = *cfg.MCPHub
	}
	a := &Agent{
		name:          strings.TrimSpace(cfg.Name),
		description:   strings.TrimSpace(cfg.Description),
		configPath:    strings.TrimSpace(cfg.ConfigPath),
		webUI:         cfg.WebUI,
		screenEnabled: screenEnabled,
		cua:           newCUABridge(cuaEnabled, cfg.CUABin),
		browser:       newBrowserBridge(browserEnabled, browserCompatBaoCode),
		mcpProxy:      newMCPProxyManager(cfg.MCPServers),
		mcpHub:        mcpHub,
		permissions:   perms,
		sessions:      make(map[string]*sessionEntry),
		token:         cfg.Token,
	}
	if err := a.initProjects(cfg); err != nil {
		return nil, err
	}
	a.initPeers(cfg)
	a.shell = detectShellRuntime(cfg.BashPath, a.Project())
	return a, nil
}

// ShellInfo returns the detected default shell name and resolved bash path.
func (a *Agent) ShellInfo() (defaultShell, bashPath string, bundled bool) {
	return a.shell.defaultShell, a.shell.bashPath, a.shell.bashBundled
}

// Project returns the resolved default enabled project directory.
func (a *Agent) Project() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if entry, ok := a.projects[a.defaultProject]; ok && !entry.cfg.Disabled {
		return entry.cfg.Path
	}
	return ""
}

// DefaultProjectName returns the name of the default project.
func (a *Agent) DefaultProjectName() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.defaultProject
}

// SetBuiltinMCPHandler attaches an in-process MCP HTTP handler (exposing built-in remote_*
// + CUA + aggregated upstream MCP tools) used when POST /mcp has IncludeAgentTools enabled.
func (a *Agent) SetBuiltinMCPHandler(h http.Handler) {
	a.mu.Lock()
	a.builtinMCPHandler = h
	a.mu.Unlock()
}

// Handler returns the HTTP handler serving Web UI, Admin API, RPC, file transfer, and health endpoints.
func (a *Agent) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(protocol.HealthEndpoint, a.handleHealth)
	mux.HandleFunc(protocol.RPCEndpoint, a.requireAuth(a.handleRPC))
	mux.HandleFunc(protocol.TransferPath, a.requireAuth(a.handleTransfer))
	mux.HandleFunc(protocol.ScreenCapturePath, a.requireAuth(a.handleScreenCapture))
	mux.HandleFunc(protocol.MCPProxyPath, a.requireAuth(a.handleMCPProxyHTTP))
	mux.HandleFunc(protocol.MCPProxyPath+"/", a.requireAuth(a.handleMCPProxyHTTP))
	mux.HandleFunc(protocol.RelayPrefix+"/", a.requireAuth(a.handleRelay))
	a.registerWebRoutes(mux)
	return mux
}

func (a *Agent) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":      true,
		"version": protocol.Version,
	})
}

func (a *Agent) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		token := ""
		if strings.HasPrefix(auth, "Bearer ") {
			token = strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		} else if q := strings.TrimSpace(r.URL.Query().Get("token")); q != "" {
			token = q
		}
		if !security.ValidateToken(a.token, token) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error": "unauthorized: invalid or missing bearer token",
			})
			return
		}
		next(w, r)
	}
}

func (a *Agent) handleRPC(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	defer r.Body.Close()

	// Limit JSON-RPC payload to 32 MiB.
	body, err := io.ReadAll(io.LimitReader(r.Body, 32*1024*1024))
	if err != nil {
		writeRPCError(w, nil, protocol.ErrCodeParse, fmt.Sprintf("read body: %v", err))
		return
	}

	var req protocol.RPCRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeRPCError(w, nil, protocol.ErrCodeParse, fmt.Sprintf("invalid json: %v", err))
		return
	}
	if req.Method == "" {
		writeRPCError(w, req.ID, protocol.ErrCodeInvalidRequest, "method is required")
		return
	}

	result, rpcErr := a.dispatch(r, req.Method, req.Params)
	if rpcErr != nil {
		writeRPCError(w, req.ID, rpcErr.Code, rpcErr.Message)
		return
	}

	rawResult, err := json.Marshal(result)
	if err != nil {
		writeRPCError(w, req.ID, protocol.ErrCodeInternal, fmt.Sprintf("encode result: %v", err))
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(protocol.RPCResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result:  rawResult,
	})
}

func (a *Agent) dispatch(r *http.Request, method string, rawParams json.RawMessage) (any, *protocol.RPCError) {
	if !strings.HasPrefix(method, "cua.") && !strings.HasPrefix(method, "mcp.") {
		if rpcErr := a.checkPermission(method); rpcErr != nil {
			return nil, rpcErr
		}
	}

	switch method {
	case "sys.ping":
		return a.Ping(), nil
	case "sys.info":
		return a.SysInfo(), nil
	case "sys.permissions":
		return a.Permissions(), nil

	case "project.list":
		return a.ProjectList(), nil
	case "peer.list":
		return a.PeerList(), nil
	case "project.add":
		var p protocol.ProjectAddParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.ProjectAdd(p))
	case "project.update":
		var p protocol.ProjectUpdateParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.ProjectUpdate(p))
	case "project.remove":
		var p protocol.ProjectNameParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.ProjectRemove(p))
	case "project.set_default":
		var p protocol.ProjectNameParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.ProjectSetDefault(p))

	case "session.create":
		var p protocol.SessionCreateParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.SessionCreate(p))
	case "session.list":
		return a.SessionList(), nil
	case "session.get":
		var p protocol.SessionIDParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.SessionGet(p))
	case "session.chdir":
		var p protocol.SessionChdirParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.SessionChdir(p))
	case "session.close":
		var p protocol.SessionIDParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.SessionClose(p))

	case "fs.ls":
		var p protocol.LsParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.Ls(p))

	case "fs.read":
		var p protocol.ReadParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.Read(p))

	case "fs.write":
		var p protocol.WriteParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.Write(p))

	case "fs.edit":
		var p protocol.EditParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.Edit(p))

	case "fs.glob":
		var p protocol.GlobParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.Glob(p))

	case "fs.grep":
		var p protocol.GrepParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.Grep(p))

	case "fs.stat":
		var p protocol.StatParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.Stat(p))

	case "fs.mkdir":
		var p protocol.MkdirParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.Mkdir(p))

	case "fs.rm":
		var p protocol.RmParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.Rm(p))

	case "fs.mv":
		var p protocol.MvParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.Mv(p))

	case "exec.run":
		var p protocol.ExecParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.Exec(r.Context(), p))

	case "proc.start":
		var p protocol.ProcStartParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.ProcStart(p))

	case "proc.list":
		var p protocol.ProcListParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.ProcList(p))

	case "proc.status":
		var p protocol.ProcStatusParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.ProcStatus(p))

	case "proc.kill":
		var p protocol.ProcKillParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.ProcKill(p))

	case "screen.displays":
		return wrapRes(a.ScreenDisplays())

	case "screen.windows":
		var p protocol.ScreenWindowsParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.ScreenWindows(p))

	case "screen.capture":
		var p protocol.ScreenCaptureParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.ScreenCapture(r.Context(), p))

	case "cua.status":
		var p protocol.CUAStatusParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.CUAStatus(p))

	case "cua.tools":
		return wrapRes(a.CUATools(r.Context()))

	case "cua.call":
		var p protocol.CUACallParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.CUACall(r.Context(), p))

	case "cua.doctor":
		return wrapRes(a.CUADoctor(r.Context()))

	case "browser.status":
		return a.BrowserCapability(), nil
	case "browser.tabs":
		return wrapRes(a.BrowserTabs(r.Context()))
	case "browser.open":
		var p protocol.BrowserOpenParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.BrowserOpen(r.Context(), p))
	case "browser.close":
		var p protocol.BrowserTabParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.BrowserClose(r.Context(), p))
	case "browser.navigate":
		var p protocol.BrowserNavigateParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.BrowserNavigate(r.Context(), p))
	case "browser.snapshot":
		var p protocol.BrowserSnapshotParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.BrowserSnapshot(r.Context(), p))
	case "browser.screenshot":
		var p protocol.BrowserScreenshotParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.BrowserScreenshot(r.Context(), p))
	case "browser.click":
		var p protocol.BrowserClickParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.BrowserClick(r.Context(), p))
	case "browser.type":
		var p protocol.BrowserTypeParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.BrowserType(r.Context(), p))
	case "browser.press":
		var p protocol.BrowserPressParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.BrowserPress(r.Context(), p))
	case "browser.scroll":
		var p protocol.BrowserScrollParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.BrowserScroll(r.Context(), p))
	case "browser.evaluate":
		var p protocol.BrowserEvalParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.BrowserEvaluate(r.Context(), p))
	case "browser.console":
		var p protocol.BrowserConsoleParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.BrowserConsole(r.Context(), p))
	case "browser.network":
		var p protocol.BrowserNetworkParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.BrowserNetwork(r.Context(), p))
	case "browser.cdp":
		var p protocol.BrowserCDPParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.BrowserCDP(r.Context(), p))

	case "mcp.list":
		return a.MCPList(), nil

	case "mcp.tools":
		return wrapRes(a.MCPTools(r.Context()))

	case "mcp.call":
		var p protocol.MCPCallParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		return wrapRes(a.MCPCall(r.Context(), p))

	default:
		return nil, &protocol.RPCError{
			Code:    protocol.ErrCodeMethodNotFound,
			Message: fmt.Sprintf("unknown method %q", method),
		}
	}
}

func (a *Agent) handleTransfer(w http.ResponseWriter, r *http.Request) {
	remotePath := r.URL.Query().Get("path")
	if strings.TrimSpace(remotePath) == "" {
		http.Error(w, "query parameter 'path' is required", http.StatusBadRequest)
		return
	}
	sc, rpcErr := a.resolveScope(protocol.ScopeParams{
		SessionID: r.URL.Query().Get("session_id"),
		Project:   r.URL.Query().Get("project"),
	})
	if rpcErr != nil {
		http.Error(w, rpcErr.Message, http.StatusNotFound)
		return
	}
	target, err := sc.paths.Resolve(remotePath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}

	switch r.Method {
	case http.MethodPut:
		defer r.Body.Close()
		if rpcErr := a.checkPermission("transfer.upload"); rpcErr != nil {
			http.Error(w, rpcErr.Message, http.StatusForbidden)
			return
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		tmp, err := os.CreateTemp(filepath.Dir(target), ".remkit-up-*")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		tmpName := tmp.Name()
		cleanup := true
		defer func() {
			if cleanup {
				_ = os.Remove(tmpName)
			}
		}()

		hasher := sha256.New()
		n, err := io.Copy(io.MultiWriter(tmp, hasher), r.Body)
		if cerr := tmp.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if err := os.Rename(tmpName, target); err != nil {
			// Fallback copy on Windows if target exists
			if rerr := copyFileFallback(tmpName, target); rerr != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		} else {
			cleanup = false
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(protocol.TransferResult{
			Path:   target,
			Bytes:  n,
			SHA256: hex.EncodeToString(hasher.Sum(nil)),
		})

	case http.MethodGet:
		if rpcErr := a.checkPermission("transfer.download"); rpcErr != nil {
			http.Error(w, rpcErr.Message, http.StatusForbidden)
			return
		}
		info, err := os.Stat(target)
		if err != nil {
			if os.IsNotExist(err) {
				http.Error(w, "file not found", http.StatusNotFound)
				return
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if info.IsDir() {
			http.Error(w, "cannot download a directory", http.StatusBadRequest)
			return
		}
		f, err := os.Open(target)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer f.Close()

		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Remkit-Path", target)
		_, _ = io.Copy(w, f)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func copyFileFallback(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

func decodeParams(raw json.RawMessage, dst any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func wrapRes[T any](res T, err error) (any, *protocol.RPCError) {
	if err == nil {
		return res, nil
	}
	var rpcErr *protocol.RPCError
	if errors.As(err, &rpcErr) {
		return nil, rpcErr
	}
	return nil, internalErr(err.Error())
}

func writeRPCError(w http.ResponseWriter, id any, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(protocol.RPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error: &protocol.RPCError{
			Code:    code,
			Message: msg,
		},
	})
}

func invalidParamsErr(msg string) *protocol.RPCError {
	return &protocol.RPCError{Code: protocol.ErrCodeInvalidParams, Message: msg}
}

func forbiddenErr(err error) *protocol.RPCError {
	return &protocol.RPCError{Code: protocol.ErrCodeForbidden, Message: err.Error()}
}

func notFoundErr(msg string) *protocol.RPCError {
	return &protocol.RPCError{Code: protocol.ErrCodeNotFound, Message: msg}
}

func conflictErr(msg string) *protocol.RPCError {
	return &protocol.RPCError{Code: protocol.ErrCodeConflict, Message: msg}
}

func internalErr(msg string) *protocol.RPCError {
	return &protocol.RPCError{Code: protocol.ErrCodeInternal, Message: msg}
}

func mapOSErr(err error) *protocol.RPCError {
	if os.IsNotExist(err) {
		return notFoundErr(err.Error())
	}
	if os.IsPermission(err) {
		return forbiddenErr(err)
	}
	return internalErr(err.Error())
}
