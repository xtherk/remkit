package agent

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"net"
	"net/http"
	"strconv"
	"strings"

	"remkit/internal/protocol"
)

//go:embed web/index.html
var webIndexHTML []byte

func isLoopbackWebRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	// Reject cross-site fetches (e.g. if a browser ever attempts a cross-site subresource request).
	if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs == "cross-site" {
		return false
	}
	remoteHost, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		remoteHost = strings.TrimSpace(r.RemoteAddr)
	}
	remoteIP := net.ParseIP(strings.Trim(remoteHost, "[]"))
	if remoteIP == nil || !remoteIP.IsLoopback() {
		return false
	}
	// Also validate Host header is loopback to prevent DNS rebinding attacks.
	reqHost := strings.TrimSpace(r.Host)
	if h, _, err := net.SplitHostPort(reqHost); err == nil {
		reqHost = h
	}
	reqHost = strings.Trim(strings.ToLower(reqHost), "[]")
	if reqHost == "localhost" {
		return true
	}
	hostIP := net.ParseIP(reqHost)
	return hostIP != nil && hostIP.IsLoopback()
}

func (a *Agent) registerWebRoutes(mux *http.ServeMux) {
	if a.webUI {
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/" && r.URL.Path != "/index.html" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Frame-Options", "DENY")
			body := webIndexHTML
			if isLoopbackWebRequest(r) && a.token != "" {
				tokJSON, _ := json.Marshal(a.token)
				inject := append([]byte("<script>window.__REMKIT_LOCAL_TOKEN__="), tokJSON...)
				inject = append(inject, []byte(";</script></head>")...)
				body = bytes.Replace(webIndexHTML, []byte("</head>"), inject, 1)
			}
			_, _ = w.Write(body)
		})
	}

	mux.HandleFunc(protocol.AdminPrefix+"/overview", a.requireAuth(a.handleAdminOverview))
	mux.HandleFunc(protocol.AdminPrefix+"/projects", a.requireAuth(a.handleAdminProjects))
	mux.HandleFunc(protocol.AdminPrefix+"/projects/default", a.requireAuth(a.handleAdminProjectDefault))
	mux.HandleFunc(protocol.AdminPrefix+"/sessions", a.requireAuth(a.handleAdminSessions))
	mux.HandleFunc(protocol.AdminPrefix+"/procs", a.requireAuth(a.handleAdminProcs))
	mux.HandleFunc(protocol.AdminPrefix+"/procs/logs", a.requireAuth(a.handleAdminProcLogs))
	mux.HandleFunc(protocol.AdminPrefix+"/permissions", a.requireAuth(a.handleAdminPermissions))
	mux.HandleFunc(protocol.AdminPrefix+"/mcp", a.requireAuth(a.handleAdminMCP))
	mux.HandleFunc(protocol.AdminPrefix+"/mcp/test", a.requireAuth(a.handleAdminMCPTest))
	mux.HandleFunc(protocol.AdminPrefix+"/mcp/restart", a.requireAuth(a.handleAdminMCPRestart))
	mux.HandleFunc(protocol.AdminPrefix+"/mcp/call", a.requireAuth(a.handleAdminMCPCall))
	mux.HandleFunc(protocol.AdminPrefix+"/mcp/import", a.requireAuth(a.handleAdminMCPImport))
	mux.HandleFunc(protocol.AdminPrefix+"/mcp/settings", a.requireAuth(a.handleAdminMCPSettings))
	mux.HandleFunc(protocol.AdminPrefix+"/peers", a.requireAuth(a.handleAdminPeers))
	mux.HandleFunc(protocol.AdminPrefix+"/peers/test", a.requireAuth(a.handleAdminPeerTest))
	mux.HandleFunc(protocol.AdminPrefix+"/browser/install-host", a.requireAuth(a.handleAdminBrowserHost))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeAdminErr(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	if rpcErr, ok := err.(*protocol.RPCError); ok {
		switch rpcErr.Code {
		case protocol.ErrCodeInvalidParams:
			status = http.StatusBadRequest
		case protocol.ErrCodeNotFound:
			status = http.StatusNotFound
		case protocol.ErrCodeConflict:
			status = http.StatusConflict
		case protocol.ErrCodeForbidden:
			status = http.StatusForbidden
		}
	}
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func (a *Agent) handleAdminOverview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"info":         a.SysInfo(),
		"projects":     a.AdminProjectList(),
		"peers":        a.AdminPeerList(),
		"sessions":     a.AdminSessionList(),
		"processes":    a.AllProcesses(),
		"permissions":  a.PermissionsView(r.Context()),
		"mcp":          a.MCPAdminList(),
		"mcp_settings": a.MCPHubSettings(),
	})
}

func (a *Agent) handleAdminProjects(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, a.AdminProjectList())

	case http.MethodPost:
		defer r.Body.Close()
		var p protocol.ProjectAddParams
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		res, err := a.AdminProjectAdd(p)
		if err != nil {
			writeAdminErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)

	case http.MethodPut:
		defer r.Body.Close()
		var p protocol.ProjectUpdateParams
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		res, err := a.AdminProjectUpdate(p)
		if err != nil {
			writeAdminErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)

	case http.MethodDelete:
		name := strings.TrimSpace(r.URL.Query().Get("name"))
		res, err := a.AdminProjectRemove(protocol.ProjectNameParams{Name: name})
		if err != nil {
			writeAdminErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (a *Agent) handleAdminProjectDefault(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	defer r.Body.Close()
	var p protocol.ProjectNameParams
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	res, err := a.AdminProjectSetDefault(p)
	if err != nil {
		writeAdminErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *Agent) handleAdminSessions(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, a.AdminSessionList())

	case http.MethodPost:
		defer r.Body.Close()
		var p protocol.SessionCreateParams
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		res, err := a.SessionCreate(p)
		if err != nil {
			writeAdminErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)

	case http.MethodDelete:
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		res, err := a.SessionClose(protocol.SessionIDParams{ID: id})
		if err != nil {
			writeAdminErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (a *Agent) handleAdminProcs(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"processes": a.AllProcesses()})
	case http.MethodDelete:
		scope := strings.TrimSpace(r.URL.Query().Get("scope"))
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		pm, ok := a.findProcManagerByScope(scope)
		if !ok {
			writeAdminErr(w, notFoundErr("process scope not found"))
			return
		}
		res, err := pm.kill(id)
		if err != nil {
			writeAdminErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (a *Agent) handleAdminProcLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	scope := strings.TrimSpace(r.URL.Query().Get("scope"))
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	pm, ok := a.findProcManagerByScope(scope)
	if !ok {
		writeAdminErr(w, notFoundErr("process scope not found"))
		return
	}
	res, err := pm.status(id, tail)
	if err != nil {
		writeAdminErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *Agent) handleAdminPermissions(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, a.PermissionsView(r.Context()))

	case http.MethodPut, http.MethodPost:
		defer r.Body.Close()
		var p protocol.ToolPermissions
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if _, err := a.SetPermissions(p); err != nil {
			writeAdminErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, a.PermissionsView(r.Context()))

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (a *Agent) handleAdminMCP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"servers": a.MCPAdminList()})

	case http.MethodPost:
		defer r.Body.Close()
		var cfg protocol.MCPServerConfig
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		view, err := a.MCPAdminUpsert(cfg, false, true)
		if err != nil {
			writeAdminErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, view)

	case http.MethodPut:
		defer r.Body.Close()
		var cfg protocol.MCPServerConfig
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		view, err := a.MCPAdminUpsert(cfg, true, false)
		if err != nil {
			writeAdminErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, view)

	case http.MethodDelete:
		name := strings.TrimSpace(r.URL.Query().Get("name"))
		if err := a.MCPAdminRemove(name); err != nil {
			writeAdminErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"removed": name})

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (a *Agent) handleAdminMCPTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	defer r.Body.Close()
	var p struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	view, durMs, err := a.MCPAdminTest(r.Context(), p.Name)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error":       err.Error(),
			"server":      view,
			"duration_ms": durMs,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"server":      view,
		"duration_ms": durMs,
	})
}

func (a *Agent) handleAdminMCPRestart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	defer r.Body.Close()
	var p struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	view, err := a.MCPAdminRestart(r.Context(), p.Name)
	if err != nil {
		writeAdminErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (a *Agent) handleAdminMCPCall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	defer r.Body.Close()
	var p protocol.MCPCallParams
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	res, err := a.MCPCall(r.Context(), p)
	if err != nil {
		writeAdminErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *Agent) handleAdminMCPImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	defer r.Body.Close()
	var body json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	imported, err := a.MCPAdminImport(body)
	if err != nil {
		writeAdminErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"imported": imported,
		"servers":  a.MCPAdminList(),
	})
}

func (a *Agent) handleAdminMCPSettings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, a.MCPHubSettings())

	case http.MethodPut, http.MethodPost:
		defer r.Body.Close()
		var s protocol.MCPHubSettings
		if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		updated, err := a.SetMCPHubSettings(s)
		if err != nil {
			writeAdminErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, updated)

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (a *Agent) handleAdminPeers(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, a.AdminPeerList())

	case http.MethodPost, http.MethodPut:
		defer r.Body.Close()
		var p protocol.PeerConfig
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		info, err := a.AdminPeerUpsert(p)
		if err != nil {
			writeAdminErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, info)

	case http.MethodDelete:
		name := strings.TrimSpace(r.URL.Query().Get("name"))
		if err := a.AdminPeerRemove(name); err != nil {
			writeAdminErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"removed": name})

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (a *Agent) handleAdminPeerTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	defer r.Body.Close()
	var p protocol.PeerConfig
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, a.AdminPeerTest(r.Context(), p))
}

func (a *Agent) handleAdminBrowserHost(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		res, err := InstallBrowserHost("")
		if err != nil {
			writeAdminErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	case http.MethodDelete:
		if err := UninstallBrowserHost(); err != nil {
			writeAdminErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"uninstalled": true})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}
