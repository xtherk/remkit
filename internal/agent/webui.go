package agent

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"remkit/internal/protocol"
)

//go:embed web/index.html
var webIndexHTML []byte

func (a *Agent) registerWebRoutes(mux *http.ServeMux) {
	if a.webUI {
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/" && r.URL.Path != "/index.html" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(webIndexHTML)
		})
	}

	mux.HandleFunc(protocol.AdminPrefix+"/overview", a.requireAuth(a.handleAdminOverview))
	mux.HandleFunc(protocol.AdminPrefix+"/projects", a.requireAuth(a.handleAdminProjects))
	mux.HandleFunc(protocol.AdminPrefix+"/projects/default", a.requireAuth(a.handleAdminProjectDefault))
	mux.HandleFunc(protocol.AdminPrefix+"/sessions", a.requireAuth(a.handleAdminSessions))
	mux.HandleFunc(protocol.AdminPrefix+"/procs", a.requireAuth(a.handleAdminProcs))
	mux.HandleFunc(protocol.AdminPrefix+"/procs/logs", a.requireAuth(a.handleAdminProcLogs))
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
		"info":      a.SysInfo(),
		"projects":  a.ProjectList(),
		"sessions":  a.SessionList(),
		"processes": a.AllProcesses(),
	})
}

func (a *Agent) handleAdminProjects(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, a.ProjectList())

	case http.MethodPost:
		defer r.Body.Close()
		var p protocol.ProjectAddParams
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		res, err := a.ProjectAdd(p)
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
		res, err := a.ProjectUpdate(p)
		if err != nil {
			writeAdminErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)

	case http.MethodDelete:
		name := strings.TrimSpace(r.URL.Query().Get("name"))
		res, err := a.ProjectRemove(protocol.ProjectNameParams{Name: name})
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
	res, err := a.ProjectSetDefault(p)
	if err != nil {
		writeAdminErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *Agent) handleAdminSessions(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, a.SessionList())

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
