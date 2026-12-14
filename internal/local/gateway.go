package local

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"remkit/internal/client"
	"remkit/internal/mcp"
	"remkit/internal/protocol"
)

// GatewayHandler creates a local loopback HTTP handler pre-authenticated to a remote agent.
// It exposes:
//   - GET  /healthz      : local gateway status + remote ping
//   - POST /api/v1/rpc   : JSON-RPC 2.0 proxy to the remote agent (no token needed on localhost)
//   - POST /mcp          : Streamable HTTP MCP endpoint for HTTP-based AI clients
func GatewayHandler(c *client.Client) http.Handler {
	mcpSrv := mcp.NewServer(c, nil, nil)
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

	mux.Handle("/mcp", mcpSrv)
	return mux
}
