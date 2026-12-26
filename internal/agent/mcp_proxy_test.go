package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"remkit/internal/client"
	"remkit/internal/protocol"
)

func TestMCPProxyStdioAndHTTPForwarding(t *testing.T) {
	testExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	// 1. Mock upstream Streamable HTTP MCP server (returns SSE for tools/call, JSON for others)
	upstreamHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Mcp-Session-Id", "up-sess-1")

		switch req.Method {
		case "initialize":
			writeJSON(w, http.StatusOK, map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": "2024-11-05",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "mock-http-mcp", "version": "1.0"},
				},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			writeJSON(w, http.StatusOK, map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools": []map[string]any{
						{
							"name":        "echo_query",
							"description": "Echo query via HTTP MCP",
							"inputSchema": map[string]any{
								"type":       "object",
								"properties": map[string]any{"q": map[string]any{"type": "string"}},
							},
						},
					},
				},
			})
		case "tools/call":
			var p struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			_ = json.Unmarshal(req.Params, &p)
			w.Header().Set("Content-Type", "text/event-stream")
			payload, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"content": []map[string]any{
						{"type": "text", "text": fmt.Sprintf("http-echo:%v", p.Arguments["q"])},
					},
				},
			})
			fmt.Fprintf(w, "event: message\ndata: %s\n\n", string(payload))
		}
	}))
	defer upstreamHTTP.Close()

	cfgPath := filepath.Join(t.TempDir(), "agent.json")
	token := "mcp-proxy-token"
	ag, err := New(Config{
		Project:    t.TempDir(),
		Token:      token,
		ConfigPath: cfgPath,
		WebUI:      true,
		CUA:        BoolPtr(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ag.ShutdownAll()

	srv := httptest.NewServer(ag.Handler())
	defer srv.Close()

	adminDo := func(method, path string, body any) *http.Response {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, _ := http.NewRequest(method, srv.URL+path, rdr)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return resp
	}

	// 2. Add Stdio MCP server via Admin API
	stdioCfg := protocol.MCPServerConfig{
		Name:        "demo-stdio",
		Transport:   "stdio",
		Enabled:     true,
		Description: "Mock stdio MCP server",
		Command:     testExe,
		Args:        []string{"-test.run=^TestCUAHelperProcess$", "--", "mcp"},
		Env:         map[string]string{"REMKIT_CUA_TEST_HELPER": "1"},
	}
	resp := adminDo(http.MethodPost, protocol.AdminPrefix+"/mcp", stdioCfg)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /admin/mcp status=%d", resp.StatusCode)
	}
	resp.Body.Close()

	// 3. Import HTTP MCP server via standard mcpServers JSON
	importPayload := map[string]any{
		"mcpServers": map[string]any{
			"demo-http": map[string]any{
				"url": upstreamHTTP.URL,
				"headers": map[string]string{
					"X-Test-Header": "ok",
				},
			},
		},
	}
	resp = adminDo(http.MethodPost, protocol.AdminPrefix+"/mcp/import", importPayload)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /admin/mcp/import status=%d", resp.StatusCode)
	}
	resp.Body.Close()

	// 4. Verify persistence to agent.json
	loaded, exists, err := LoadFileConfig(cfgPath, true)
	if err != nil || !exists || len(loaded.MCPServers) != 2 {
		t.Fatalf("expected 2 persisted mcp_servers in agent.json, got exists=%v err=%v len=%d", exists, err, len(loaded.MCPServers))
	}

	// 5. Test connection via Admin API
	resp = adminDo(http.MethodPost, protocol.AdminPrefix+"/mcp/test", map[string]string{"name": "demo-stdio"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /admin/mcp/test demo-stdio status=%d", resp.StatusCode)
	}
	resp.Body.Close()

	// 6. Verify remkit client RPC mcp.tools & mcp.call across both Stdio & HTTP servers
	cli, err := client.New(client.Options{Host: srv.URL, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	toolsRes, err := cli.MCPTools(ctx)
	if err != nil {
		t.Fatalf("cli.MCPTools: %v", err)
	}
	if len(toolsRes.Tools) != 4 { // 3 from demo-stdio + 1 from demo-http
		t.Fatalf("expected 4 aggregated MCP tools, got %d: %+v", len(toolsRes.Tools), toolsRes.Tools)
	}

	// Call stdio tool
	stdioCall, err := cli.MCPCall(ctx, protocol.MCPCallParams{
		Server: "demo-stdio",
		Tool:   "list_apps",
	})
	if err != nil || len(stdioCall.Content) != 1 || !strings.Contains(stdioCall.Content[0].Text, "Notepad") {
		t.Fatalf("unexpected demo-stdio call result: res=%+v err=%v", stdioCall, err)
	}

	// Call HTTP SSE tool
	httpCall, err := cli.MCPCall(ctx, protocol.MCPCallParams{
		Server:    "demo-http",
		Tool:      "echo_query",
		Arguments: json.RawMessage(`{"q":"hello-sse"}`),
	})
	if err != nil || len(httpCall.Content) != 1 || httpCall.Content[0].Text != "http-echo:hello-sse" {
		t.Fatalf("unexpected demo-http call result: res=%+v err=%v", httpCall, err)
	}

	// 7. Verify Direct Streamable HTTP endpoints: POST /mcp/<name> and aggregated POST /mcp
	postDirectMCP := func(path string, req map[string]any) map[string]any {
		t.Helper()
		r := adminDo(http.MethodPost, path, req)
		defer r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("POST %s status=%d", path, r.StatusCode)
		}
		var out map[string]any
		if err := json.NewDecoder(r.Body).Decode(&out); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		return out
	}

	// Direct single-server /mcp/demo-http
	directCall := postDirectMCP("/mcp/demo-http", map[string]any{
		"jsonrpc": "2.0",
		"id":      10,
		"method":  "tools/call",
		"params":  map[string]any{"name": "echo_query", "arguments": map[string]any{"q": "direct-http"}},
	})
	rawDirect, _ := json.Marshal(directCall)
	if !strings.Contains(string(rawDirect), "http-echo:direct-http") {
		t.Fatalf("unexpected /mcp/demo-http response: %s", string(rawDirect))
	}

	// Aggregated hub /mcp
	aggList := postDirectMCP("/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      11,
		"method":  "tools/list",
	})
	rawAggList, _ := json.Marshal(aggList)
	if !strings.Contains(string(rawAggList), "remote_mcp_demo-http_echo_query") || !strings.Contains(string(rawAggList), "remote_mcp_demo-stdio_list_apps") {
		t.Fatalf("unexpected aggregated /mcp tools/list: %s", string(rawAggList))
	}

	aggCall := postDirectMCP("/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      12,
		"method":  "tools/call",
		"params":  map[string]any{"name": "remote_mcp_demo-http_echo_query", "arguments": map[string]any{"q": "via-hub"}},
	})
	rawAggCall, _ := json.Marshal(aggCall)
	if !strings.Contains(string(rawAggCall), "http-echo:via-hub") {
		t.Fatalf("unexpected aggregated /mcp tools/call: %s", string(rawAggCall))
	}

	// 8. Verify permission blocking on mcp_proxy / mcp.<server>
	if _, err := ag.SetPermissions(protocol.ToolPermissions{
		DisabledTools: []string{"mcp.demo-stdio"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := cli.MCPCall(ctx, protocol.MCPCallParams{Server: "demo-stdio", Tool: "list_apps"}); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("expected mcp.demo-stdio permission denied, got: %v", err)
	}
	// demo-http still allowed
	if _, err := cli.MCPCall(ctx, protocol.MCPCallParams{Server: "demo-http", Tool: "echo_query", Arguments: json.RawMessage(`{"q":"ok"}`)}); err != nil {
		t.Fatalf("expected demo-http still allowed, got: %v", err)
	}

	// 9. Verify aggregate=false keeps single-server /mcp/demo-http working while excluding from aggregated /mcp & mcp.tools
	if _, err := ag.SetPermissions(protocol.ToolPermissions{}); err != nil {
		t.Fatal(err)
	}
	noAgg := false
	if _, err := ag.MCPAdminUpsert(protocol.MCPServerConfig{
		Name:      "demo-http",
		Transport: "http",
		Enabled:   true,
		Aggregate: &noAgg,
		URL:       upstreamHTTP.URL,
	}, true, false); err != nil {
		t.Fatal(err)
	}
	toolsAfterNoAgg, err := cli.MCPTools(ctx)
	if err != nil {
		t.Fatalf("cli.MCPTools after aggregate=false: %v", err)
	}
	for _, tl := range toolsAfterNoAgg.Tools {
		if tl.Server == "demo-http" {
			t.Fatalf("expected demo-http excluded from aggregated mcp.tools when aggregate=false")
		}
	}
	// Single-server /mcp/demo-http still forwards directly (also testing ?token= query auth & trailing slash on /mcp/)
	qReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/mcp/demo-http?token="+token, bytes.NewReader([]byte(`{"jsonrpc":"2.0","id":20,"method":"tools/call","params":{"name":"echo_query","arguments":{"q":"standalone"}}}`)))
	qReq.Header.Set("Content-Type", "application/json")
	qResp, err := http.DefaultClient.Do(qReq)
	if err != nil || qResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /mcp/demo-http?token=... failed: err=%v resp=%v", err, qResp)
	}
	var qBody bytes.Buffer
	_, _ = qBody.ReadFrom(qResp.Body)
	qResp.Body.Close()
	if !strings.Contains(qBody.String(), "http-echo:standalone") {
		t.Fatalf("expected standalone /mcp/demo-http response, got: %s", qBody.String())
	}

	// 10. Verify /mcp/ trailing slash & MCPHubSettings toggle
	slashRes := postDirectMCP("/mcp/", map[string]any{"jsonrpc": "2.0", "id": 21, "method": "tools/list"})
	rawSlash, _ := json.Marshal(slashRes)
	if !strings.Contains(string(rawSlash), "remote_mcp_demo-stdio_list_apps") || strings.Contains(string(rawSlash), "demo-http") {
		t.Fatalf("unexpected /mcp/ response: %s", string(rawSlash))
	}
	setResp := adminDo(http.MethodPut, protocol.AdminPrefix+"/mcp/settings", protocol.MCPHubSettings{IncludeAgentTools: false})
	if setResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /admin/mcp/settings status=%d", setResp.StatusCode)
	}
	setResp.Body.Close()
	if ag.MCPHubSettings().IncludeAgentTools {
		t.Fatalf("expected IncludeAgentTools=false after update")
	}
}
