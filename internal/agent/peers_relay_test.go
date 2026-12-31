package agent_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"remkit/internal/agent"
	"remkit/internal/client"
	"remkit/internal/config"
	"remkit/internal/mcp"
	"remkit/internal/protocol"
)

func TestAgentRelayChainAndMCPAutoDiscovery(t *testing.T) {
	ctx := context.Background()

	// Node D (leaf test machine)
	dirD := t.TempDir()
	agD, err := agent.New(agent.Config{
		Name:    "node-d",
		Project: dirD,
		Token:   "token-node-d",
		Browser: agent.BoolPtr(false),
	})
	if err != nil {
		t.Fatalf("agent.New D: %v", err)
	}
	defer agD.ShutdownAll()
	srvD := httptest.NewServer(agD.Handler())
	defer srvD.Close()

	// Node C (test machine reachable from B, has peer node-d)
	dirC := t.TempDir()
	agC, err := agent.New(agent.Config{
		Name:    "node-c",
		Project: dirC,
		Token:   "token-node-c",
		Browser: agent.BoolPtr(false),
		Peers: []protocol.PeerConfig{{
			Name:        "node-d",
			Host:        srvD.URL,
			Token:       "token-node-d",
			Description: "Leaf machine D",
		}},
	})
	if err != nil {
		t.Fatalf("agent.New C: %v", err)
	}
	defer agC.ShutdownAll()
	srvC := httptest.NewServer(agC.Handler())
	defer srvC.Close()

	// Node B (dev machine reachable from A, persists agent.json)
	dirB := t.TempDir()
	cfgPathB := filepath.Join(t.TempDir(), "agent-b.json")
	agB, err := agent.New(agent.Config{
		Name:       "node-b",
		Project:    dirB,
		Token:      "token-node-b",
		ConfigPath: cfgPathB,
		WebUI:      true,
		Browser:    agent.BoolPtr(false),
	})
	if err != nil {
		t.Fatalf("agent.New B: %v", err)
	}
	defer agB.ShutdownAll()
	srvB := httptest.NewServer(agB.Handler())
	defer srvB.Close()

	// 1. Register Node C on Node B via B's Web Console Admin API (POST /api/v1/admin/peers)
	addPayload, _ := json.Marshal(protocol.PeerConfig{
		Name:        "test-c",
		Hosts:       []string{srvC.URL},
		Token:       "token-node-c",
		Description: "Internal test box C",
	})
	req, _ := http.NewRequest(http.MethodPost, srvB.URL+protocol.AdminPrefix+"/peers", bytes.NewReader(addPayload))
	req.Header.Set("Authorization", "Bearer token-node-b")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("admin upsert peer failed: status=%v err=%v", resp.StatusCode, err)
	}
	resp.Body.Close()

	// Verify persisted to agent-b.json
	fc, _, err := agent.LoadFileConfig(cfgPathB, true)
	if err != nil || len(fc.Peers) != 1 || fc.Peers[0].Name != "test-c" {
		t.Fatalf("expected peer persisted in agent-b.json, got %+v err=%v", fc.Peers, err)
	}

	// Verify Admin Test API (POST /api/v1/admin/peers/test)
	testReq, _ := http.NewRequest(http.MethodPost, srvB.URL+protocol.AdminPrefix+"/peers/test", strings.NewReader(`{"name":"test-c"}`))
	testReq.Header.Set("Authorization", "Bearer token-node-b")
	testResp, err := http.DefaultClient.Do(testReq)
	if err != nil || testResp.StatusCode != http.StatusOK {
		t.Fatalf("admin peer test failed: %v", err)
	}
	var testRes protocol.PeerTestResult
	_ = json.NewDecoder(testResp.Body).Decode(&testRes)
	testResp.Body.Close()
	if !testRes.OK || testRes.AgentName != "node-c" {
		t.Fatalf("expected peer test OK for node-c, got %+v", testRes)
	}

	// 2. Machine A's config.json ONLY knows about Node B (ZERO mention of C or D!)
	cfgPathA := filepath.Join(t.TempDir(), "config-a.json")
	if err := config.Save(cfgPathA, &config.Store{
		Default: "node-b",
		Targets: map[string]config.Target{
			"node-b": {
				Host:        srvB.URL,
				Token:       "token-node-b",
				Description: "Dev machine B",
			},
		},
	}); err != nil {
		t.Fatalf("save config A: %v", err)
	}

	// 3. CLI / Client chained target A -> B -> C (RPC + File Transfer)
	tC, err := config.Resolve(cfgPathA, "node-b/test-c", "", "", false, "")
	if err != nil {
		t.Fatalf("config.Resolve node-b/test-c: %v", err)
	}
	cliC, err := client.New(client.Options{Host: tC.Host, Hosts: tC.Hosts, Token: tC.Token})
	if err != nil {
		t.Fatalf("client.New C: %v", err)
	}
	infoC, err := cliC.SysInfo(ctx)
	if err != nil || infoC.Name != "node-c" {
		t.Fatalf("expected relayed SysInfo node-c, got %+v err=%v", infoC, err)
	}

	// Streaming Upload & Download through B -> C
	localSrc := filepath.Join(t.TempDir(), "hello.txt")
	if err := os.WriteFile(localSrc, []byte("relayed-payload-123"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := cliC.UploadFile(ctx, localSrc, "uploaded.txt"); err != nil {
		t.Fatalf("relayed UploadFile failed: %v", err)
	}
	gotCBytes, err := os.ReadFile(filepath.Join(dirC, "uploaded.txt"))
	if err != nil || string(gotCBytes) != "relayed-payload-123" {
		t.Fatalf("expected uploaded file on C, got %q err=%v", string(gotCBytes), err)
	}
	localDst := filepath.Join(t.TempDir(), "downloaded.txt")
	if _, err := cliC.DownloadFile(ctx, "uploaded.txt", localDst); err != nil {
		t.Fatalf("relayed DownloadFile failed: %v", err)
	}
	gotDown, _ := os.ReadFile(localDst)
	if string(gotDown) != "relayed-payload-123" {
		t.Fatalf("expected downloaded bytes relayed-payload-123, got %q", string(gotDown))
	}

	// 4. Multi-hop A -> B -> C -> D
	tD, err := config.Resolve(cfgPathA, "node-b/test-c/node-d", "", "", false, "")
	if err != nil {
		t.Fatalf("config.Resolve node-b/test-c/node-d: %v", err)
	}
	cliD, err := client.New(client.Options{Host: tD.Host, Hosts: tD.Hosts, Token: tD.Token})
	if err != nil {
		t.Fatalf("client.New D: %v", err)
	}
	infoD, err := cliD.SysInfo(ctx)
	if err != nil || infoD.Name != "node-d" {
		t.Fatalf("expected multi-hop SysInfo node-d, got %+v err=%v", infoD, err)
	}

	// 5. MCP zero-config auto-discovery (remote_targets) + explicit & shorthand routing
	tB, _ := config.Resolve(cfgPathA, "node-b", "", "", false, "")
	cliB, _ := client.New(client.Options{Host: tB.Host, Token: tB.Token})

	mcpInput := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"remote_targets","arguments":{"probe":true}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"remote_sysinfo","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"remote_sysinfo","arguments":{"target":"node-b/test-c"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"remote_sysinfo","arguments":{"target":"test-c"}}}`,
	}, "\n") + "\n"
	var mcpOut bytes.Buffer
	mcpSrv := mcp.NewServer(cliB, strings.NewReader(mcpInput), &mcpOut)
	mcpSrv.SetTargetManager(mcp.NewTargetManager(cfgPathA, "node-b", cliB))
	if err := mcpSrv.Serve(ctx); err != nil {
		t.Fatalf("mcp Serve: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(mcpOut.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 MCP responses, got %d:\n%s", len(lines), mcpOut.String())
	}
	if !strings.Contains(lines[0], "node-b/test-c") || !strings.Contains(lines[0], `\"via\": \"node-b\"`) {
		t.Fatalf("expected remote_targets to auto-discover node-b/test-c: %s", lines[0])
	}
	if strings.Contains(lines[0], "token-node-c") || strings.Contains(lines[0], "token-node-b") {
		t.Fatalf("remote_targets must never leak tokens: %s", lines[0])
	}
	if !strings.Contains(lines[1], `\"name\": \"node-b\"`) {
		t.Fatalf("expected default call to hit node-b: %s", lines[1])
	}
	if !strings.Contains(lines[2], `\"name\": \"node-c\"`) {
		t.Fatalf("expected node-b/test-c call to hit node-c: %s", lines[2])
	}
	if !strings.Contains(lines[3], `\"name\": \"node-c\"`) {
		t.Fatalf("expected shorthand target test-c to hit node-c: %s", lines[3])
	}

	// 6. Security: block admin subpath, enforce hop limit, disable peer, disable relay group
	adminRelayReq, _ := http.NewRequest(http.MethodGet, srvB.URL+protocol.RelayPrefix+"/test-c"+protocol.AdminPrefix+"/overview", nil)
	adminRelayReq.Header.Set("Authorization", "Bearer token-node-b")
	adminRelayResp, err := http.DefaultClient.Do(adminRelayReq)
	if err != nil || adminRelayResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for relayed admin path, got status=%v err=%v", adminRelayResp.StatusCode, err)
	}
	adminRelayResp.Body.Close()

	loopReq, _ := http.NewRequest(http.MethodGet, srvB.URL+protocol.RelayPrefix+"/test-c"+protocol.HealthEndpoint, nil)
	loopReq.Header.Set("Authorization", "Bearer token-node-b")
	loopReq.Header.Set("X-Remkit-Hops", "8")
	loopResp, err := http.DefaultClient.Do(loopReq)
	if err != nil || loopResp.StatusCode != http.StatusLoopDetected {
		t.Fatalf("expected 508 Loop Detected, got status=%v err=%v", loopResp.StatusCode, err)
	}
	loopResp.Body.Close()

	// Disable peer on B (token omitted on update should preserve existing token)
	if _, err := agB.AdminPeerUpsert(protocol.PeerConfig{
		Name:     "test-c",
		Hosts:    []string{srvC.URL},
		Disabled: true,
	}); err != nil {
		t.Fatalf("disable peer: %v", err)
	}
	if peers := agB.PeerList(); len(peers.Peers) != 0 {
		t.Fatalf("expected disabled peer hidden from PeerList, got %+v", peers.Peers)
	}
	if _, err := cliC.SysInfo(ctx); err == nil {
		t.Fatalf("expected relayed call to fail when peer is disabled")
	}

	// Re-enable peer, then disable relay permission group
	if _, err := agB.AdminPeerUpsert(protocol.PeerConfig{
		Name:     "test-c",
		Hosts:    []string{srvC.URL},
		Disabled: false,
	}); err != nil {
		t.Fatalf("re-enable peer: %v", err)
	}
	if _, err := agB.SetPermissions(protocol.ToolPermissions{DisabledGroups: []string{protocol.PermGroupRelay}}); err != nil {
		t.Fatalf("disable relay group: %v", err)
	}
	if peers := agB.PeerList(); len(peers.Peers) != 0 {
		t.Fatalf("expected empty PeerList when relay group disabled, got %+v", peers.Peers)
	}
	if _, err := cliC.SysInfo(ctx); err == nil {
		t.Fatalf("expected relayed call rejected when relay group disabled")
	}
}
