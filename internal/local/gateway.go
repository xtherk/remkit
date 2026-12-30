package local

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"remkit/internal/client"
	"remkit/internal/mcp"
	"remkit/internal/protocol"
)

// MCPHTTPHandler returns an HTTP handler exposing:
//   - POST /mcp (or /mcp/)      : aggregated MCP (remote agent built-in + CUA + aggregated upstream MCPs)
//   - POST /mcp/<server_name>   : direct pass-through to the remote agent's /mcp/<server_name>
func MCPHTTPHandler(c *client.Client) http.Handler {
	return MCPHTTPHandlerWithServer(mcp.NewServer(c, nil, nil), c)
}

// MCPHTTPHandlerWithServer is like MCPHTTPHandler but uses a pre-configured mcp.Server
// (for example one with a TargetManager attached for multi-target routing).
func MCPHTTPHandlerWithServer(mcpSrv *mcp.Server, c *client.Client) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sub := strings.Trim(strings.TrimPrefix(r.URL.Path, protocol.MCPProxyPath), "/")
		if sub == "" {
			if r.Method == http.MethodDelete {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			mcpSrv.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed; use POST with JSON-RPC 2.0", http.StatusMethodNotAllowed)
			return
		}
		defer r.Body.Close()
		body, err := io.ReadAll(io.LimitReader(r.Body, 32*1024*1024))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		respBody, status, ct, err := c.ForwardMCPHTTP(r.Context(), sub, body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		if ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		if status == 0 {
			status = http.StatusOK
		}
		w.WriteHeader(status)
		_, _ = w.Write(respBody)
	})
}

// GatewayHandler creates a local loopback HTTP handler pre-authenticated to a remote agent.
// It exposes:
//   - GET  /healthz      : local gateway status + remote ping
//   - POST /api/v1/rpc   : JSON-RPC 2.0 proxy to the remote agent (no token needed on localhost)
//   - POST /mcp          : Streamable HTTP aggregated MCP endpoint for HTTP-based AI clients
//   - POST /mcp/<name>   : Direct Streamable HTTP proxy to a specific forwarded upstream MCP server
func GatewayHandler(c *client.Client) http.Handler {
	mcpHandler := MCPHTTPHandler(c)
	mux := http.NewServeMux()

	mux.HandleFunc(protocol.HealthEndpoint, func(w http.ResponseWriter, r *http.Request) {
		ping, err := c.Ping(r.Context())
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":     false,
				"remote": c.BaseURL(),
				"error":  err.Error(),
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":             true,
			"remote":         c.BaseURL(),
			"remote_version": ping.Version,
		})
	})

	mux.HandleFunc(protocol.RPCEndpoint, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		defer r.Body.Close()

		body, err := io.ReadAll(io.LimitReader(r.Body, 32*1024*1024))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var req protocol.RPCRequest
		if err := json.Unmarshal(body, &req); err != nil {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.RPCResponse{
				JSONRPC: "2.0",
				Error:   &protocol.RPCError{Code: protocol.ErrCodeParse, Message: err.Error()},
			})
			return
		}

		var rawResult json.RawMessage
		if err := c.Call(r.Context(), req.Method, req.Params, &rawResult); err != nil {
			code := protocol.ErrCodeInternal
			if rpcErr, ok := err.(*protocol.RPCError); ok {
				code = rpcErr.Code
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.RPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &protocol.RPCError{Code: code, Message: err.Error()},
			})
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(protocol.RPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  rawResult,
		})
	})

	mux.HandleFunc(protocol.ScreenCapturePath, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		defer r.Body.Close()

		body, err := io.ReadAll(io.LimitReader(r.Body, 4*1024*1024))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var p protocol.ScreenCaptureParams
		if len(body) > 0 {
			if err := json.Unmarshal(body, &p); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
		data, meta, err := c.ScreenCapture(r.Context(), p)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		metaJSON, _ := json.Marshal(meta)
		w.Header().Set("Content-Type", meta.MimeType)
		w.Header().Set("X-Remkit-Screen-Meta", base64.StdEncoding.EncodeToString(metaJSON))
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
		_, _ = w.Write(data)
	})

	mux.Handle(protocol.MCPProxyPath, mcpHandler)
	mux.Handle(protocol.MCPProxyPath+"/", mcpHandler)
	return mux
}
