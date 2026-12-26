package mcp_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"remkit/internal/agent"
	"remkit/internal/client"
	"remkit/internal/mcp"
	"remkit/internal/protocol"
)

func TestMCPStdioLifecycle(t *testing.T) {
	root := t.TempDir()
	token := "mcp-test-token"

	ag, err := agent.New(agent.Config{
		Project: root,
		Sandbox: true,
		Token:   token,
		CUA:     agent.BoolPtr(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ag.ShutdownAll()

	httpSrv := httptest.NewServer(ag.Handler())
	defer httpSrv.Close()

	cli, err := client.New(client.Options{
		Host:  httpSrv.URL,
		Token: token,
	})
	if err != nil {
		t.Fatal(err)
	}

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"remote_projects","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"remote_session_create","arguments":{"project":"default","label":"mcp-test"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"remote_write","arguments":{"session_id":"sess-1","path":"hello.txt","content":"hello remote\nline two\n"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"remote_edit","arguments":{"session_id":"sess-1","path":"hello.txt","old_text":"remote","new_text":"remote_host"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"remote_read","arguments":{"session_id":"sess-1","path":"hello.txt"}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"remote_grep","arguments":{"session_id":"sess-1","pattern":"remote_host"}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"remote_session_close","arguments":{"id":"sess-1"}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	srv := mcp.NewServer(cli, strings.NewReader(input), &out)
	if err := srv.Serve(context.Background()); err != nil {
		t.Fatalf("Serve: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 9 {
		t.Fatalf("expected 9 JSON-RPC responses (notification produces none), got %d:\n%s", len(lines), out.String())
	}

	// Verify initialize response
	var resp1 struct {
		ID     int `json:"id"`
		Result struct {
			ServerInfo struct {
				Name string `json:"name"`
			} `json:"serverInfo"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &resp1); err != nil || resp1.Result.ServerInfo.Name != "remkit" {
		t.Fatalf("unexpected initialize response: %s", lines[0])
	}

	// Verify tools/list returns all 26 tools (including project/session, remote_bash, and screen tools)
	var resp2 struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &resp2); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	if len(resp2.Result.Tools) != 26 {
		t.Fatalf("expected 26 MCP tools, got %d", len(resp2.Result.Tools))
	}

	// Verify remote_projects returned default project
	if !strings.Contains(lines[2], "default") {
		t.Fatalf("expected default project in remote_projects response, got: %s", lines[2])
	}

	// Verify remote_read saw the edited text via sess-1
	if !strings.Contains(lines[6], "hello remote_host") {
		t.Fatalf("expected edited content in remote_read response, got: %s", lines[6])
	}

	// Verify remote_grep matched line 1 via sess-1
	if !strings.Contains(lines[7], `"line": 1`) && !strings.Contains(lines[7], `\"line\": 1`) {
		t.Fatalf("expected grep match on line 1, got: %s", lines[7])
	}

	// Verify remote_session_close succeeded
	if !strings.Contains(lines[8], "closed") {
		t.Fatalf("expected closed in remote_session_close response, got: %s", lines[8])
	}
}

func TestMCPScreenshotImageContent(t *testing.T) {
	// Deterministic mock agent HTTP server for /api/v1/rpc (screen.displays) and /api/v1/screen/capture
	// so MCP image content block formatting is always verified even in headless/locked sessions.
	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 120, 80)))
	pngBytes := pngBuf.Bytes()

	mux := http.NewServeMux()
	mux.HandleFunc(protocol.RPCEndpoint, func(w http.ResponseWriter, r *http.Request) {
		var req protocol.RPCRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		resBytes, _ := json.Marshal(protocol.ScreenDisplaysResult{
			Backend:  "mock",
			Virtual:  protocol.Rect{Width: 1920, Height: 1080},
			Displays: []protocol.DisplayInfo{{ID: "display-0", Index: 0, Primary: true, Bounds: protocol.Rect{Width: 1920, Height: 1080}, Scale: 1}},
		})
		_ = json.NewEncoder(w).Encode(protocol.RPCResponse{JSONRPC: "2.0", ID: req.ID, Result: resBytes})
	})
	mux.HandleFunc(protocol.ScreenCapturePath, func(w http.ResponseWriter, r *http.Request) {
		metaBytes, _ := json.Marshal(protocol.ScreenCaptureMeta{
			Mode:       "region",
			Backend:    "mock",
			Format:     "png",
			MimeType:   "image/png",
			Width:      120,
			Height:     80,
			OrigWidth:  120,
			OrigHeight: 80,
			Bytes:      int64(len(pngBytes)),
		})
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("X-Remkit-Screen-Meta", base64.StdEncoding.EncodeToString(metaBytes))
		_, _ = w.Write(pngBytes)
	})

	httpSrv := httptest.NewServer(mux)
	defer httpSrv.Close()

	cli, err := client.New(client.Options{Host: httpSrv.URL, Token: "test-token"})
	if err != nil {
		t.Fatal(err)
	}

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"remote_screen_displays","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"remote_screenshot","arguments":{"region":{"x":0,"y":0,"width":120,"height":80},"format":"png"}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	srv := mcp.NewServer(cli, strings.NewReader(input), &out)
	if err := srv.Serve(context.Background()); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 responses, got %d", len(lines))
	}

	var shotResp struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Type     string `json:"type"`
				Text     string `json:"text"`
				Data     string `json:"data"`
				MimeType string `json:"mimeType"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &shotResp); err != nil {
		t.Fatalf("decode screenshot response: %v", err)
	}
	if shotResp.Result.IsError || len(shotResp.Result.Content) != 2 {
		t.Fatalf("unexpected screenshot tool result: %+v", shotResp.Result)
	}
	if shotResp.Result.Content[0].Type != "text" || shotResp.Result.Content[1].Type != "image" {
		t.Fatalf("expected [text, image] content blocks, got: %+v", shotResp.Result.Content)
	}
	if shotResp.Result.Content[1].MimeType != "image/png" || shotResp.Result.Content[1].Data == "" {
		t.Fatalf("expected non-empty PNG base64 image block")
	}
	raw, err := base64.StdEncoding.DecodeString(shotResp.Result.Content[1].Data)
	if err != nil || !bytes.Equal(raw, pngBytes) {
		t.Fatalf("decoded image bytes mismatch: err=%v len=%d", err, len(raw))
	}
}

func TestMCPCUADynamicToolsAndPassthrough(t *testing.T) {
	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 16, 16)))
	pngBytes := pngBuf.Bytes()
	pngB64 := base64.StdEncoding.EncodeToString(pngBytes)

	var lastCalledTool string
	var lastCalledArgs string

	mux := http.NewServeMux()
	mux.HandleFunc(protocol.RPCEndpoint, func(w http.ResponseWriter, r *http.Request) {
		var req protocol.RPCRequest
		_ = json.NewDecoder(r.Body).Decode(&req)

		switch req.Method {
		case "cua.tools":
			resBytes, _ := json.Marshal(protocol.CUAToolsResult{
				Capability: protocol.CUACapability{
					Enabled:   true,
					Available: true,
					Provider:  "open-computer-use",
					Binary:    "/usr/local/bin/open-computer-use",
				},
				Tools: []protocol.CUATool{
					{
						Name:        "list_apps",
						Description: "List running apps",
						InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
					},
					{
						Name:        "get_app_state",
						Description: "Get app AX tree and screenshot",
						InputSchema: json.RawMessage(`{"type":"object","properties":{"app":{"type":"string"}},"required":["app"]}`),
					},
				},
			})
			_ = json.NewEncoder(w).Encode(protocol.RPCResponse{JSONRPC: "2.0", ID: req.ID, Result: resBytes})

		case "cua.call":
			var p protocol.CUACallParams
			_ = json.Unmarshal(req.Params, &p)
			lastCalledTool = p.Tool
			lastCalledArgs = string(p.Arguments)

			resBytes, _ := json.Marshal(protocol.CUACallResult{
				Tool: p.Tool,
				Content: []protocol.CUAContent{
					{Type: "text", Text: `{"app":"Calculator","nodes":5}`},
					{Type: "image", Data: pngB64, MimeType: "image/png"},
				},
			})
			_ = json.NewEncoder(w).Encode(protocol.RPCResponse{JSONRPC: "2.0", ID: req.ID, Result: resBytes})
		}
	})

	httpSrv := httptest.NewServer(mux)
	defer httpSrv.Close()

	cli, err := client.New(client.Options{Host: httpSrv.URL, Token: "test-token"})
	if err != nil {
		t.Fatal(err)
	}

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"remote_cua_get_app_state","arguments":{"app":"Calculator"}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	srv := mcp.NewServer(cli, strings.NewReader(input), &out)
	if err := srv.Serve(context.Background()); err != nil {
		t.Fatalf("Serve: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 responses, got %d:\n%s", len(lines), out.String())
	}

	var listResp struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &listResp); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	if len(listResp.Result.Tools) != 28 {
		t.Fatalf("expected 26 base + 2 dynamic CUA tools = 28, got %d", len(listResp.Result.Tools))
	}
	foundListApps, foundGetAppState := false, false
	for _, tool := range listResp.Result.Tools {
		if tool.Name == "remote_cua_list_apps" {
			foundListApps = true
		}
		if tool.Name == "remote_cua_get_app_state" {
			foundGetAppState = true
		}
	}
	if !foundListApps || !foundGetAppState {
		t.Fatalf("missing proxied CUA tools in tools/list: %+v", listResp.Result.Tools)
	}

	if lastCalledTool != "get_app_state" || !strings.Contains(lastCalledArgs, "Calculator") {
		t.Fatalf("unexpected forwarded CUA call: tool=%q args=%s", lastCalledTool, lastCalledArgs)
	}

	var callResp struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Type     string `json:"type"`
				Text     string `json:"text"`
				Data     string `json:"data"`
				MimeType string `json:"mimeType"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &callResp); err != nil {
		t.Fatalf("decode tools/call: %v", err)
	}
	if callResp.Result.IsError || len(callResp.Result.Content) != 2 {
		t.Fatalf("unexpected CUA tool result: %+v", callResp.Result)
	}
	if callResp.Result.Content[0].Type != "text" || !strings.Contains(callResp.Result.Content[0].Text, "Calculator") {
		t.Fatalf("unexpected text content: %+v", callResp.Result.Content[0])
	}
	if callResp.Result.Content[1].Type != "image" || callResp.Result.Content[1].MimeType != "image/png" {
		t.Fatalf("unexpected image content: %+v", callResp.Result.Content[1])
	}
	decoded, err := base64.StdEncoding.DecodeString(callResp.Result.Content[1].Data)
	if err != nil || !bytes.Equal(decoded, pngBytes) {
		t.Fatalf("CUA image bytes mismatch: err=%v len=%d", err, len(decoded))
	}
}

func TestMCPPermissionsDynamicFiltering(t *testing.T) {
	root := t.TempDir()
	token := "mcp-perm-token"

	ag, err := agent.New(agent.Config{
		Project: root,
		Sandbox: true,
		Token:   token,
		CUA:     agent.BoolPtr(false),
		Permissions: &protocol.ToolPermissions{
			DisabledGroups: []string{protocol.PermGroupFSWrite, protocol.PermGroupExec},
			DisabledTools:  []string{"transfer.upload", "screen.capture"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ag.ShutdownAll()

	httpSrv := httptest.NewServer(ag.Handler())
	defer httpSrv.Close()

	cli, err := client.New(client.Options{Host: httpSrv.URL, Token: token})
	if err != nil {
		t.Fatal(err)
	}

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"remote_write","arguments":{"path":"a.txt","content":"no"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"remote_sysinfo","arguments":{}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	srv := mcp.NewServer(cli, strings.NewReader(input), &out)
	if err := srv.Serve(context.Background()); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 responses, got %d:\n%s", len(lines), out.String())
	}

	var listResp struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &listResp); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}

	names := make(map[string]bool, len(listResp.Result.Tools))
	for _, tool := range listResp.Result.Tools {
		names[tool.Name] = true
	}

	// Disabled tools must be hidden from tools/list
	for _, forbidden := range []string{
		"remote_write", "remote_edit", "remote_mkdir", "remote_rm", "remote_mv",
		"remote_bash", "remote_exec", "remote_upload", "remote_screenshot",
	} {
		if names[forbidden] {
			t.Fatalf("expected %q to be hidden from MCP tools/list", forbidden)
		}
	}
	// Allowed tools must remain visible
	for _, allowed := range []string{
		"remote_sysinfo", "remote_projects", "remote_read", "remote_ls",
		"remote_download", "remote_screen_displays",
	} {
		if !names[allowed] {
			t.Fatalf("expected %q to remain visible in MCP tools/list", allowed)
		}
	}

	// Direct invocation of hidden tool must still be rejected by agent with isError=true
	var writeResp struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &writeResp); err != nil {
		t.Fatalf("decode remote_write response: %v", err)
	}
	if !writeResp.Result.IsError || len(writeResp.Result.Content) == 0 || !strings.Contains(writeResp.Result.Content[0].Text, "permission denied") {
		t.Fatalf("expected remote_write blocked with permission denied, got %+v", writeResp.Result)
	}
}

func TestMCPForwardedUpstreamServers(t *testing.T) {
	var calledServer, calledTool, calledArgs string

	mux := http.NewServeMux()
	mux.HandleFunc(protocol.RPCEndpoint, func(w http.ResponseWriter, r *http.Request) {
		var req protocol.RPCRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		writeOK := func(v any) {
			b, _ := json.Marshal(v)
			_ = json.NewEncoder(w).Encode(protocol.RPCResponse{JSONRPC: "2.0", ID: req.ID, Result: b})
		}
		switch req.Method {
		case "sys.permissions":
			writeOK(protocol.ToolPermissions{})
		case "cua.tools":
			writeOK(protocol.CUAToolsResult{})
		case "mcp.tools":
			writeOK(protocol.MCPToolsResult{
				Tools: []protocol.MCPTool{
					{
						Server:      "postgres",
						Name:        "query",
						ExposedName: "remote_mcp_postgres_query",
						Description: "Run SQL query",
						InputSchema: json.RawMessage(`{"type":"object","properties":{"sql":{"type":"string"}},"required":["sql"]}`),
					},
				},
			})
		case "mcp.call":
			var p protocol.MCPCallParams
			_ = json.Unmarshal(req.Params, &p)
			calledServer = p.Server
			calledTool = p.Tool
			calledArgs = string(p.Arguments)
			writeOK(protocol.MCPCallResult{
				Server: p.Server,
				Tool:   p.Tool,
				Content: []protocol.CUAContent{
					{Type: "text", Text: `[{"count":42}]`},
				},
			})
		}
	})

	httpSrv := httptest.NewServer(mux)
	defer httpSrv.Close()

	cli, err := client.New(client.Options{Host: httpSrv.URL, Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"remote_mcp_postgres_query","arguments":{"sql":"SELECT 42"}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	srv := mcp.NewServer(cli, strings.NewReader(input), &out)
	if err := srv.Serve(context.Background()); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 responses, got %d:\n%s", len(lines), out.String())
	}
	if !strings.Contains(lines[0], "remote_mcp_postgres_query") {
		t.Fatalf("expected remote_mcp_postgres_query in tools/list, got: %s", lines[0])
	}
	if calledServer != "postgres" || calledTool != "query" || !strings.Contains(calledArgs, "SELECT 42") {
		t.Fatalf("unexpected forwarded mcp.call: server=%q tool=%q args=%s", calledServer, calledTool, calledArgs)
	}
	if !strings.Contains(lines[1], "42") {
		t.Fatalf("expected result 42 in response, got: %s", lines[1])
	}
}
