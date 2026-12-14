package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"remkit/internal/client"
	"remkit/internal/protocol"
)

// TestCUAHelperProcess is invoked as a child subprocess by CUA tests to emulate
// iFurySt/open-computer-use (ocu) CLI & MCP stdio server without external binaries.
func TestCUAHelperProcess(t *testing.T) {
	if os.Getenv("REMKIT_CUA_TEST_HELPER") != "1" {
		return
	}

	args := os.Args
	sep := -1
	for i, a := range args {
		if a == "--" {
			sep = i
			break
		}
	}
	if sep < 0 || sep+1 >= len(args) {
		os.Exit(2)
	}
	subArgs := args[sep+1:]

	switch subArgs[0] {
	case "--version":
		fmt.Println("open-computer-use 0.9.0-test")
		os.Exit(0)

	case "doctor":
		if os.Getenv("REMKIT_CUA_TEST_DOCTOR_FAIL") == "1" {
			fmt.Fprintln(os.Stderr, "accessibility permission missing")
			os.Exit(1)
		}
		fmt.Println("OK: accessibility ready")
		os.Exit(0)

	case "mcp":
		runMockCUAMCPServer(os.Getenv("REMKIT_CUA_TEST_FRAMING") == "content-length")
		os.Exit(0)

	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand: %s\n", subArgs[0])
		os.Exit(2)
	}
}

func runMockCUAMCPServer(useContentLength bool) {
	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 8, 8)))
	pngB64 := base64.StdEncoding.EncodeToString(pngBuf.Bytes())

	writeResp := func(v any) {
		b, _ := json.Marshal(v)
		if useContentLength {
			fmt.Fprintf(os.Stdout, "Content-Length: %d\r\n\r\n%s", len(b), string(b))
		} else {
			fmt.Fprintln(os.Stdout, string(b))
		}
	}

	// Emit a stray banner line on startup to verify the reader ignores non-JSON noise.
	if !useContentLength {
		fmt.Fprintln(os.Stdout, "open-computer-use mcp starting...")
	}

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			continue
		}

		switch req.Method {
		case "initialize":
			writeResp(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": "2024-11-05",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "open-computer-use", "version": "0.9.0-test"},
				},
			})

		case "notifications/initialized":
			// No response for notifications.

		case "tools/list":
			writeResp(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools": []map[string]any{
						{
							"name":        "list_apps",
							"description": "List running desktop applications",
							"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
						},
						{
							"name":        "get_app_state",
							"description": "Inspect app accessibility tree and optional screenshot",
							"inputSchema": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"app":                map[string]any{"type": "string"},
									"include_screenshot": map[string]any{"type": "boolean"},
								},
								"required": []string{"app"},
							},
						},
						{
							"name":        "click",
							"description": "Click at window-relative coordinates",
							"inputSchema": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"x": map[string]any{"type": "integer"},
									"y": map[string]any{"type": "integer"},
								},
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

			switch p.Name {
			case "list_apps":
				writeResp(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"content": []map[string]any{
							{"type": "text", "text": `[{"name":"Notepad","pid":4242}]`},
						},
					},
				})

			case "get_app_state":
				appName, _ := p.Arguments["app"].(string)
				writeResp(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"content": []map[string]any{
							{"type": "text", "text": fmt.Sprintf(`{"app":%q,"ax_nodes":3}`, appName)},
							{"type": "image", "data": pngB64, "mimeType": "image/png"},
						},
					},
				})

			case "err_tool":
				writeResp(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"isError": true,
						"content": []map[string]any{
							{"type": "text", "text": "element not found"},
						},
					},
				})

			case "crash_now":
				fmt.Fprintln(os.Stderr, "simulated crash")
				os.Exit(1)

			case "slow":
				time.Sleep(5 * time.Second)
				writeResp(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"content": []map[string]any{{"type": "text", "text": "done"}},
					},
				})

			default:
				writeResp(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"error":   map[string]any{"code": -32602, "message": "unknown tool " + p.Name},
				})
			}
		}
	}
}

func TestCUADisabledAndUnavailable(t *testing.T) {
	ctx := context.Background()

	// 1. Explicitly disabled via Config.CUA = false
	disabledAg, err := New(Config{
		Project: t.TempDir(),
		Token:   "tok-disabled",
		CUA:     BoolPtr(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer disabledAg.ShutdownAll()

	info := disabledAg.SysInfo()
	if info.CUA == nil || info.CUA.Enabled || info.CUA.Available {
		t.Fatalf("expected CUA disabled in SysInfo, got %+v", info.CUA)
	}
	toolsRes, err := disabledAg.CUATools(ctx)
	if err != nil {
		t.Fatalf("CUATools disabled should not error, got: %v", err)
	}
	if toolsRes.Capability.Available || len(toolsRes.Tools) != 0 {
		t.Fatalf("expected unavailable empty tools when disabled, got %+v", toolsRes)
	}
	if _, err := disabledAg.CUACall(ctx, protocol.CUACallParams{Tool: "list_apps"}); err == nil {
		t.Fatal("expected error calling CUA when disabled")
	}
	if _, err := disabledAg.CUADoctor(ctx); err == nil {
		t.Fatal("expected error running CUA doctor when disabled")
	}

	// 2. Enabled but configured binary does not exist -> unavailable
	missingBin := filepath.Join(t.TempDir(), "does-not-exist-ocu")
	unavailAg, err := New(Config{
		Project: t.TempDir(),
		Token:   "tok-missing",
		CUA:     BoolPtr(true),
		CUABin:  missingBin,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer unavailAg.ShutdownAll()

	cap := unavailAg.CUACapability(false)
	if !cap.Enabled || cap.Available || !strings.Contains(cap.Reason, "not found") {
		t.Fatalf("expected enabled=true available=false reason='not found', got %+v", cap)
	}
	toolsRes, err = unavailAg.CUATools(ctx)
	if err != nil {
		t.Fatalf("CUATools missing binary should return unavailable cleanly, got: %v", err)
	}
	if toolsRes.Capability.Available || len(toolsRes.Tools) != 0 {
		t.Fatalf("expected empty tools for missing binary, got %+v", toolsRes)
	}
	if _, err := unavailAg.CUACall(ctx, protocol.CUACallParams{Tool: "list_apps"}); err == nil {
		t.Fatal("expected error calling CUA when binary is missing")
	}
}

func TestCUABridgeEndToEnd(t *testing.T) {
	testExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	for _, framing := range []string{"ndjson", "content-length"} {
		t.Run(framing, func(t *testing.T) {
			ag, err := New(Config{
				Project: t.TempDir(),
				Token:   "tok-cua",
				CUA:     BoolPtr(true),
				CUABin:  testExe,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer ag.ShutdownAll()

			ag.cua.extraArgs = []string{"-test.run=^TestCUAHelperProcess$", "--"}
			ag.cua.extraEnv = []string{
				"REMKIT_CUA_TEST_HELPER=1",
				"REMKIT_CUA_TEST_FRAMING=" + framing,
			}

			srv := httptest.NewServer(ag.Handler())
			defer srv.Close()

			cli, err := client.New(client.Options{Host: srv.URL, Token: "tok-cua"})
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()

			// Status & SysInfo
			info, err := cli.SysInfo(ctx)
			if err != nil {
				t.Fatalf("SysInfo: %v", err)
			}
			if info.CUA == nil || !info.CUA.Available || info.CUA.Version != "open-computer-use 0.9.0-test" {
				t.Fatalf("unexpected SysInfo.CUA: %+v", info.CUA)
			}

			// Doctor
			doc, err := cli.CUADoctor(ctx)
			if err != nil {
				t.Fatalf("CUADoctor: %v", err)
			}
			if !doc.OK || !strings.Contains(doc.Output, "accessibility ready") {
				t.Fatalf("unexpected CUADoctor result: %+v", doc)
			}

			// Tools list
			toolsRes, err := cli.CUATools(ctx)
			if err != nil {
				t.Fatalf("CUATools: %v", err)
			}
			if !toolsRes.Capability.Available || len(toolsRes.Tools) != 3 {
				t.Fatalf("expected 3 tools, got %+v", toolsRes)
			}

			// Call text tool
			listRes, err := cli.CUACall(ctx, protocol.CUACallParams{Tool: "list_apps"})
			if err != nil {
				t.Fatalf("CUACall list_apps: %v", err)
			}
			if listRes.IsError || len(listRes.Content) != 1 || !strings.Contains(listRes.Content[0].Text, "Notepad") {
				t.Fatalf("unexpected list_apps result: %+v", listRes)
			}

			// Call text + image tool
			stateRes, err := cli.CUACall(ctx, protocol.CUACallParams{
				Tool:      "get_app_state",
				Arguments: json.RawMessage(`{"app":"Notepad","include_screenshot":true}`),
			})
			if err != nil {
				t.Fatalf("CUACall get_app_state: %v", err)
			}
			if len(stateRes.Content) != 2 || stateRes.Content[0].Type != "text" || stateRes.Content[1].Type != "image" {
				t.Fatalf("expected [text, image], got %+v", stateRes.Content)
			}
			if stateRes.Content[1].MimeType != "image/png" || stateRes.Content[1].Data == "" {
				t.Fatalf("unexpected image block: %+v", stateRes.Content[1])
			}

			// Application-level tool error
			errToolRes, err := cli.CUACall(ctx, protocol.CUACallParams{Tool: "err_tool"})
			if err != nil {
				t.Fatalf("CUACall err_tool unexpected RPC error: %v", err)
			}
			if !errToolRes.IsError || !strings.Contains(errToolRes.Content[0].Text, "element not found") {
				t.Fatalf("expected isError=true, got %+v", errToolRes)
			}

			// Crash recovery + timeout recovery (tested on ndjson run to keep test fast)
			if framing == "ndjson" {
				if _, err := cli.CUACall(ctx, protocol.CUACallParams{Tool: "crash_now"}); err == nil {
					t.Fatal("expected error when helper crashes")
				}
				// Next call should transparently restart the MCP subprocess and succeed.
				afterCrash, err := cli.CUACall(ctx, protocol.CUACallParams{Tool: "list_apps"})
				if err != nil || len(afterCrash.Content) != 1 {
					t.Fatalf("expected recovery after crash, got res=%+v err=%v", afterCrash, err)
				}

				// Timeout kills subprocess and subsequent call still works.
				if _, err := cli.CUACall(ctx, protocol.CUACallParams{Tool: "slow", TimeoutSec: 1}); err == nil {
					t.Fatal("expected timeout error on slow tool")
				}
				afterTimeout, err := cli.CUACall(ctx, protocol.CUACallParams{Tool: "list_apps"})
				if err != nil || len(afterTimeout.Content) != 1 {
					t.Fatalf("expected recovery after timeout, got res=%+v err=%v", afterTimeout, err)
				}
			}
		})
	}
}
