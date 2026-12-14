package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"remkit/internal/agent"
	"remkit/internal/client"
	"remkit/internal/mcp"
)

func TestMCPStdioLifecycle(t *testing.T) {
	root := t.TempDir()
	token := "mcp-test-token"

	ag, err := agent.New(agent.Config{
		Project: root,
		Sandbox: true,
		Token:   token,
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

	// Verify tools/list returns all 23 tools (including project/session & remote_bash)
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
	if len(resp2.Result.Tools) != 23 {
		t.Fatalf("expected 23 MCP tools, got %d", len(resp2.Result.Tools))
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
