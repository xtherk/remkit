package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"remkit/internal/agent"
	"remkit/internal/client"
	"remkit/internal/config"
	"remkit/internal/mcp"
)

func deadLocalEndpoint(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return "http://" + addr
}

func TestMCPMultiTargetRoutingAndRemoteTargets(t *testing.T) {
	// Start two distinct remote agents: dev-pc (default) and pc-35 (explicit target).
	agDev, err := agent.New(agent.Config{
		Name:    "dev-pc",
		Project: t.TempDir(),
		Token:   "secret-dev-token",
		Browser: agent.BoolPtr(false),
	})
	if err != nil {
		t.Fatalf("agent.New dev-pc: %v", err)
	}
	defer agDev.ShutdownAll()
	srvDev := httptest.NewServer(agDev.Handler())
	defer srvDev.Close()

	ag35, err := agent.New(agent.Config{
		Name:    "pc-35",
		Project: t.TempDir(),
		Token:   "secret-35-token",
		Browser: agent.BoolPtr(false),
	})
	if err != nil {
		t.Fatalf("agent.New pc-35: %v", err)
	}
	defer ag35.ShutdownAll()
	srv35 := httptest.NewServer(ag35.Handler())
	defer srv35.Close()

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	store := &config.Store{
		Default: "dev-pc",
		Targets: map[string]config.Target{
			"dev-pc": {
				Hosts:       []string{deadLocalEndpoint(t), srvDev.URL},
				Token:       "secret-dev-token",
				Description: "Main PC (LAN + VPN failover)",
			},
			"pc-35": {
				Host:        srv35.URL,
				Token:       "secret-35-token",
				Description: "Secondary PC 35",
			},
		},
	}
	if err := config.Save(cfgPath, store); err != nil {
		t.Fatalf("config.Save: %v", err)
	}

	resolvedDev, err := config.Resolve(cfgPath, "", "", "", false, "")
	if err != nil {
		t.Fatalf("config.Resolve: %v", err)
	}
	defClient, err := client.New(client.Options{
		Host:  resolvedDev.Host,
		Hosts: resolvedDev.Hosts,
		Token: resolvedDev.Token,
	})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}

	mcpInput := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"remote_targets","arguments":{"probe":true}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"remote_sysinfo","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"remote_sysinfo","arguments":{"target":"pc-35"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"remote_sysinfo","arguments":{}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	srv := mcp.NewServer(defClient, strings.NewReader(mcpInput), &out)
	srv.SetTargetManager(mcp.NewTargetManager(cfgPath, "dev-pc", defClient))

	if err := srv.Serve(context.Background()); err != nil {
		t.Fatalf("mcp Serve: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 5 {
		t.Fatalf("expected 5 responses, got %d:\n%s", len(lines), out.String())
	}

	// 1. tools/list includes remote_targets and optional "target" property
	if !strings.Contains(lines[0], `"name":"remote_targets"`) {
		t.Fatalf("expected remote_targets in tools/list: %s", lines[0])
	}
	if !strings.Contains(lines[0], `"target":{"description":`) {
		t.Fatalf("expected optional target property in tools/list schemas: %s", lines[0])
	}

	// 2. remote_targets lists both targets, probes reachability, and never leaks tokens
	if strings.Contains(lines[1], "secret-dev-token") || strings.Contains(lines[1], "secret-35-token") {
		t.Fatalf("remote_targets must never leak tokens: %s", lines[1])
	}
	if !strings.Contains(lines[1], "dev-pc") || !strings.Contains(lines[1], "pc-35") || !strings.Contains(lines[1], `\"reachable\": true`) {
		t.Fatalf("unexpected remote_targets output: %s", lines[1])
	}

	extractText := func(line string) string {
		var resp struct {
			Result struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
				IsError bool `json:"isError"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatalf("unmarshal resp: %v", err)
		}
		if resp.Result.IsError || len(resp.Result.Content) == 0 {
			t.Fatalf("unexpected tool error response: %s", line)
		}
		return resp.Result.Content[0].Text
	}

	// 3. Default call auto-fails over past dead endpoint to dev-pc
	if txt := extractText(lines[2]); !strings.Contains(txt, `"name": "dev-pc"`) {
		t.Fatalf("expected default call to hit dev-pc, got: %s", txt)
	}
	// 4. Explicit target="pc-35" routes to pc-35
	if txt := extractText(lines[3]); !strings.Contains(txt, `"name": "pc-35"`) {
		t.Fatalf("expected explicit target call to hit pc-35, got: %s", txt)
	}
	// 5. Next default call still hits dev-pc (default unchanged)
	if txt := extractText(lines[4]); !strings.Contains(txt, `"name": "dev-pc"`) {
		t.Fatalf("expected subsequent default call to still hit dev-pc, got: %s", txt)
	}
}
