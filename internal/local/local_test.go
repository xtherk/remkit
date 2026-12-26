package local_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"remkit/internal/agent"
	"remkit/internal/client"
	"remkit/internal/local"
	"remkit/internal/protocol"
)

func TestInteractiveShellAndGateway(t *testing.T) {
	root := t.TempDir()
	token := "local-test-token"
	ag, err := agent.New(agent.Config{Project: root, Sandbox: true, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	defer ag.ShutdownAll()

	agentSrv := httptest.NewServer(ag.Handler())
	defer agentSrv.Close()

	cli, err := client.New(client.Options{Host: agentSrv.URL, Token: token})
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	if _, err := cli.Write(ctx, protocol.WriteParams{
		Path:    "sub/hello.txt",
		Content: "hello interactive\n",
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Test interactive REPL shell (cd + :ls + :read + exit)
	script := strings.Join([]string{
		"cd sub",
		":ls",
		":read hello.txt",
		":exit",
	}, "\n") + "\n"

	var stdout, stderr bytes.Buffer
	if err := local.RunShell(ctx, cli, strings.NewReader(script), &stdout, &stderr, "", ""); err != nil {
		t.Fatalf("RunShell: %v (stderr=%s)", err, stderr.String())
	}
	outStr := stdout.String()
	if !strings.Contains(outStr, "hello.txt") || !strings.Contains(outStr, "hello interactive") {
		t.Fatalf("unexpected RunShell output:\n%s\nstderr:\n%s", outStr, stderr.String())
	}

	// 2. Test local HTTP gateway (/healthz, /api/v1/rpc, /mcp)
	gwSrv := httptest.NewServer(local.GatewayHandler(cli))
	defer gwSrv.Close()

	resp, err := http.Get(gwSrv.URL + "/healthz")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("gateway /healthz failed: err=%v status=%v", err, resp)
	}
	_ = resp.Body.Close()

	// RPC via unauthenticated localhost gateway
	rpcBody := `{"jsonrpc":"2.0","id":1,"method":"fs.read","params":{"path":"sub/hello.txt"}}`
	rpcResp, err := http.Post(gwSrv.URL+"/api/v1/rpc", "application/json", strings.NewReader(rpcBody))
	if err != nil || rpcResp.StatusCode != http.StatusOK {
		t.Fatalf("gateway /api/v1/rpc failed: %v", err)
	}
	rawRPC, _ := io.ReadAll(rpcResp.Body)
	_ = rpcResp.Body.Close()
	if !strings.Contains(string(rawRPC), "hello interactive") {
		t.Fatalf("unexpected gateway RPC body: %s", string(rawRPC))
	}

	// Streamable HTTP MCP via gateway /mcp and /mcp/
	mcpBody := `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`
	mcpResp, err := http.Post(gwSrv.URL+"/mcp", "application/json", strings.NewReader(mcpBody))
	if err != nil || mcpResp.StatusCode != http.StatusOK {
		t.Fatalf("gateway /mcp failed: %v", err)
	}
	rawMCP, _ := io.ReadAll(mcpResp.Body)
	_ = mcpResp.Body.Close()
	if !strings.Contains(string(rawMCP), "remote_bash") || !strings.Contains(string(rawMCP), "remote_edit") {
		t.Fatalf("unexpected gateway /mcp body: %s", string(rawMCP))
	}

	// Trailing slash /mcp/ also works as aggregated MCP
	mcpSlashResp, err := http.Post(gwSrv.URL+"/mcp/", "application/json", strings.NewReader(mcpBody))
	if err != nil || mcpSlashResp.StatusCode != http.StatusOK {
		t.Fatalf("gateway /mcp/ failed: %v", err)
	}
	rawSlashMCP, _ := io.ReadAll(mcpSlashResp.Body)
	_ = mcpSlashResp.Body.Close()
	if !strings.Contains(string(rawSlashMCP), "remote_bash") {
		t.Fatalf("unexpected gateway /mcp/ body: %s", string(rawSlashMCP))
	}
}
