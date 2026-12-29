package agent_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"remkit/internal/agent"
	"remkit/internal/client"
	"remkit/internal/mcp"
	"remkit/internal/protocol"
)

func testWriteFrame(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], uint32(len(b)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

func testReadFrame(r io.Reader) ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := binary.LittleEndian.Uint32(hdr[:])
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// shortTempDir returns a temporary directory with a short path so Unix domain
// socket paths stay well within macOS's 104-byte sun_path limit.
func shortTempDir(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "windows" {
		if dir, err := os.MkdirTemp("/tmp", "rk-"); err == nil {
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			return dir
		}
	}
	return t.TempDir()
}

func TestBrowserBridgeHostAndMCPEndToEnd(t *testing.T) {
	bridgeDir := shortTempDir(t)
	t.Setenv("REMKIT_BROWSER_DIR", bridgeDir)
	t.Setenv("REMKIT_BAOCODE_BROWSER_DIR", shortTempDir(t))

	token := "browser-e2e-token"
	ag, err := agent.New(agent.Config{
		Name:    "browser-box",
		Project: t.TempDir(),
		Token:   token,
		Browser: agent.BoolPtr(true),
	})
	if err != nil {
		t.Fatalf("agent.New: %v", err)
	}
	defer ag.ShutdownAll()

	srv := httptest.NewServer(ag.Handler())
	defer srv.Close()

	cli, err := client.New(client.Options{Host: srv.URL, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// Pipe simulating Chrome <-> remkit-agent browser-host stdin/stdout
	chromeToHostR, chromeToHostW := io.Pipe()
	hostToChromeR, hostToChromeW := io.Pipe()
	defer chromeToHostW.Close()
	defer hostToChromeR.Close()

	hostDone := make(chan error, 1)
	go func() {
		hostDone <- agent.RunBrowserHost(chromeToHostR, hostToChromeW, []string{
			"chrome-extension://" + protocol.BrowserExtensionID + "/",
		})
	}()

	// Fake Chrome Extension goroutine speaking the exact background.js wire protocol
	connectedCh := make(chan struct{}, 1)
	go func() {
		pngData := base64.StdEncoding.EncodeToString([]byte("fake-png-bytes"))
		for {
			raw, err := testReadFrame(hostToChromeR)
			if err != nil {
				return
			}
			var msg struct {
				Type      string         `json:"type"`
				Connected bool           `json:"connected"`
				ID        *int64         `json:"id"`
				Method    string         `json:"method"`
				Params    map[string]any `json:"params"`
			}
			if err := json.Unmarshal(raw, &msg); err != nil {
				continue
			}
			if msg.Type == "bridge" && msg.Connected {
				_ = testWriteFrame(chromeToHostW, map[string]any{
					"type":         "hello",
					"protocol":     1,
					"capabilities": []string{"cdp.session", "call", "configure"},
					"browser":      "Google Chrome",
					"engine":       "Chromium 135.0.0.0",
					"version":      "1.0.0",
				})
				select {
				case connectedCh <- struct{}{}:
				default:
				}
				continue
			}
			if msg.ID == nil {
				continue
			}
			switch msg.Method {
			case "tabs.create":
				_ = testWriteFrame(chromeToHostW, map[string]any{
					"id": *msg.ID,
					"result": map[string]any{
						"tabId":    42,
						"windowId": 1,
						"title":    "Demo App",
						"url":      msg.Params["url"],
						"active":   true,
						"loading":  false,
					},
				})
				// Push sample CDP console & network events
				_ = testWriteFrame(chromeToHostW, map[string]any{
					"type":   "event",
					"event":  "cdp",
					"tabId":  42,
					"method": "Runtime.consoleAPICalled",
					"params": map[string]any{
						"type": "error",
						"args": []map[string]any{{"type": "string", "value": "boom error"}},
					},
				})
				_ = testWriteFrame(chromeToHostW, map[string]any{
					"type":   "event",
					"event":  "cdp",
					"tabId":  42,
					"method": "Network.requestWillBeSent",
					"params": map[string]any{
						"requestId": "req-1",
						"type":      "Fetch",
						"request":   map[string]any{"url": "http://localhost:3000/api/items", "method": "GET"},
					},
				})
				_ = testWriteFrame(chromeToHostW, map[string]any{
					"type":   "event",
					"event":  "cdp",
					"tabId":  42,
					"method": "Network.responseReceived",
					"params": map[string]any{
						"requestId": "req-1",
						"type":      "Fetch",
						"response":  map[string]any{"url": "http://localhost:3000/api/items", "status": 500, "statusText": "Internal Server Error", "mimeType": "application/json"},
					},
				})
			case "tabs.list":
				_ = testWriteFrame(chromeToHostW, map[string]any{
					"id": *msg.ID,
					"result": []map[string]any{{
						"tabId":    42,
						"windowId": 1,
						"title":    "Demo App",
						"url":      "http://localhost:3000",
						"active":   true,
					}},
				})
			case "tabs.close":
				_ = testWriteFrame(chromeToHostW, map[string]any{"id": *msg.ID, "result": nil})
			case "cdp":
				cdpMethod, _ := msg.Params["method"].(string)
				switch cdpMethod {
				case "Page.captureScreenshot":
					_ = testWriteFrame(chromeToHostW, map[string]any{
						"id":     *msg.ID,
						"result": map[string]any{"data": pngData},
					})
				case "Runtime.evaluate":
					cdpParams, _ := msg.Params["params"].(map[string]any)
					expr, _ := cdpParams["expression"].(string)
					var val any = "ok"
					if strings.Contains(expr, "__remkitRefs") && strings.Contains(expr, "viewport_w") {
						val = map[string]any{
							"url":        "http://localhost:3000",
							"title":      "Demo App",
							"viewport_w": 1280,
							"viewport_h": 720,
							"elements": []map[string]any{{
								"ref": "e1", "tag": "button", "name": "Submit", "x": 100, "y": 200, "width": 80, "height": 32,
							}},
						}
					} else if strings.Contains(expr, "getBoundingClientRect") {
						val = map[string]any{"ok": true, "x": 100, "y": 200}
					} else if strings.Contains(expr, "scrollIntoView") {
						val = map[string]any{"ok": true}
					} else if expr == "1 + 1" {
						val = 2
					}
					_ = testWriteFrame(chromeToHostW, map[string]any{
						"id": *msg.ID,
						"result": map[string]any{
							"result": map[string]any{"type": "object", "value": val},
						},
					})
				default:
					_ = testWriteFrame(chromeToHostW, map[string]any{"id": *msg.ID, "result": map[string]any{}})
				}
			}
		}
	}()

	select {
	case <-connectedCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for browser host to connect")
	}

	// Wait briefly for extension hello to be processed by bridge.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st, err := cli.BrowserStatus(ctx)
		if err == nil && st.Connected && len(st.Browsers) == 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	st, err := cli.BrowserStatus(ctx)
	if err != nil || !st.Connected || len(st.Browsers) != 1 || st.Browsers[0].Browser != "Google Chrome" {
		t.Fatalf("unexpected browser status: %+v, err=%v", st, err)
	}

	// Open tab, list tabs, snapshot, click, type, press, evaluate, console, network, screenshot
	tab, err := cli.BrowserOpen(ctx, protocol.BrowserOpenParams{URL: "http://localhost:3000"})
	if err != nil || tab.TabID != 42 {
		t.Fatalf("BrowserOpen: %+v, err=%v", tab, err)
	}
	tabs, err := cli.BrowserTabs(ctx)
	if err != nil || len(tabs.Tabs) != 1 || tabs.Tabs[0].TabID != 42 {
		t.Fatalf("BrowserTabs: %+v, err=%v", tabs, err)
	}
	snap, err := cli.BrowserSnapshot(ctx, protocol.BrowserSnapshotParams{TabID: 42})
	if err != nil || len(snap.Elements) != 1 || snap.Elements[0].Ref != "e1" {
		t.Fatalf("BrowserSnapshot: %+v, err=%v", snap, err)
	}
	if _, err := cli.BrowserClick(ctx, protocol.BrowserClickParams{TabID: 42, Ref: "e1"}); err != nil {
		t.Fatalf("BrowserClick: %v", err)
	}
	if _, err := cli.BrowserType(ctx, protocol.BrowserTypeParams{TabID: 42, Ref: "e1", Text: "hello", Clear: true, Submit: true}); err != nil {
		t.Fatalf("BrowserType: %v", err)
	}
	if _, err := cli.BrowserPress(ctx, protocol.BrowserPressParams{TabID: 42, Key: "Control+a"}); err != nil {
		t.Fatalf("BrowserPress: %v", err)
	}
	ev, err := cli.BrowserEvaluate(ctx, protocol.BrowserEvalParams{TabID: 42, Expression: "1 + 1"})
	if err != nil || strings.TrimSpace(string(ev.Value)) != "2" {
		t.Fatalf("BrowserEvaluate: %+v, err=%v", ev, err)
	}

	// Verify captured CDP console & network events
	cons, err := cli.BrowserConsole(ctx, protocol.BrowserConsoleParams{TabID: 42, Level: "error"})
	if err != nil || len(cons.Entries) == 0 || !strings.Contains(cons.Entries[0].Text, "boom error") {
		t.Fatalf("BrowserConsole: %+v, err=%v", cons, err)
	}
	netRes, err := cli.BrowserNetwork(ctx, protocol.BrowserNetworkParams{TabID: 42, FailedOnly: true})
	if err != nil || len(netRes.Entries) == 0 || netRes.Entries[0].Status != 500 {
		t.Fatalf("BrowserNetwork: %+v, err=%v", netRes, err)
	}

	// Verify MCP tools/list exposes remote_browser_* AND remote_browser_screenshot returns image block
	mcpInput := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"remote_browser_screenshot","arguments":{"tab_id":42}}}`,
	}, "\n") + "\n"
	var mcpOut bytes.Buffer
	mcpSrv := mcp.NewServer(cli, strings.NewReader(mcpInput), &mcpOut)
	if err := mcpSrv.Serve(ctx); err != nil {
		t.Fatalf("mcp Serve: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(mcpOut.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 MCP response lines, got %d: %s", len(lines), mcpOut.String())
	}
	if !strings.Contains(lines[0], "remote_browser_snapshot") || !strings.Contains(lines[0], "remote_browser_screenshot") {
		t.Fatalf("expected remote_browser_* tools in MCP tools/list: %s", lines[0])
	}
	if !strings.Contains(lines[1], `"type":"image"`) || !strings.Contains(lines[1], `"mimeType":"image/png"`) {
		t.Fatalf("expected MCP image block from remote_browser_screenshot: %s", lines[1])
	}

	// Verify permission matrix disables browser tools cleanly
	if _, err := ag.SetPermissions(protocol.ToolPermissions{DisabledGroups: []string{protocol.PermGroupBrowser}}); err != nil {
		t.Fatalf("SetPermissions: %v", err)
	}
	if _, err := cli.BrowserTabs(ctx); err == nil {
		t.Fatalf("expected BrowserTabs to be rejected when browser permission group is disabled")
	}
	var mcpOut2 bytes.Buffer
	mcpSrv2 := mcp.NewServer(cli, strings.NewReader(`{"jsonrpc":"2.0","id":3,"method":"tools/list","params":{}}`+"\n"), &mcpOut2)
	if err := mcpSrv2.Serve(ctx); err != nil {
		t.Fatalf("mcp Serve 2: %v", err)
	}
	if strings.Contains(mcpOut2.String(), "remote_browser_") {
		t.Fatalf("expected remote_browser_* hidden when browser group disabled, got: %s", mcpOut2.String())
	}

	_ = chromeToHostW.Close()
	select {
	case <-hostDone:
	case <-time.After(3 * time.Second):
		t.Fatal("RunBrowserHost did not exit after stdin EOF")
	}
}

func TestBrowserBridgeBaoCodeCompat(t *testing.T) {
	remkitDir := shortTempDir(t)
	baocodeDir := shortTempDir(t)
	t.Setenv("REMKIT_BROWSER_DIR", remkitDir)
	t.Setenv("REMKIT_BAOCODE_BROWSER_DIR", baocodeDir)

	token := "baocode-compat-token"
	ag, err := agent.New(agent.Config{
		Name:                 "compat-box",
		Project:              t.TempDir(),
		Token:                token,
		Browser:              agent.BoolPtr(true),
		BrowserCompatBaoCode: agent.BoolPtr(true),
	})
	if err != nil {
		t.Fatalf("agent.New: %v", err)
	}
	defer ag.ShutdownAll()

	cap0 := ag.BrowserCapability()
	if !cap0.CompatBaoCode {
		t.Fatalf("expected CompatBaoCode=true when BaoCode Desktop is not running, got %+v", cap0)
	}

	// Simulate BaoCode extension connecting through `remkit-agent browser-host --baocode`
	chromeToHostR, chromeToHostW := io.Pipe()
	hostToChromeR, hostToChromeW := io.Pipe()
	defer chromeToHostW.Close()
	defer hostToChromeR.Close()

	go func() {
		_ = agent.RunBrowserHost(chromeToHostR, hostToChromeW, []string{
			"--baocode",
			"chrome-extension://" + protocol.BaoCodeExtensionID + "/",
		})
	}()

	connectedCh := make(chan struct{}, 1)
	go func() {
		for {
			raw, err := testReadFrame(hostToChromeR)
			if err != nil {
				return
			}
			var msg struct {
				Type      string `json:"type"`
				Connected bool   `json:"connected"`
				ID        *int64 `json:"id"`
				Method    string `json:"method"`
			}
			if json.Unmarshal(raw, &msg) != nil {
				continue
			}
			if msg.Type == "bridge" && msg.Connected {
				_ = testWriteFrame(chromeToHostW, map[string]any{
					"type":     "hello",
					"protocol": 1,
					"browser":  "Microsoft Edge",
					"engine":   "Chromium 135.0.0.0",
					"version":  "0.2.2",
				})
				select {
				case connectedCh <- struct{}{}:
				default:
				}
				continue
			}
			if msg.ID != nil && msg.Method == "tabs.list" {
				_ = testWriteFrame(chromeToHostW, map[string]any{
					"id": *msg.ID,
					"result": []map[string]any{{
						"tabId": 7, "windowId": 1, "title": "BaoCode Shared Tab", "url": "https://example.com", "active": true,
					}},
				})
			}
		}
	}()

	select {
	case <-connectedCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for BaoCode compat host to connect")
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st := ag.BrowserCapability()
		if st.Connected && len(st.Browsers) == 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	st := ag.BrowserCapability()
	if !st.Connected || len(st.Browsers) != 1 || st.Browsers[0].Source != "baocode" || st.Browsers[0].Browser != "Microsoft Edge" {
		t.Fatalf("unexpected BaoCode compat browser status: %+v", st)
	}

	tabs, err := ag.BrowserTabs(context.Background())
	if err != nil || len(tabs.Tabs) != 1 || tabs.Tabs[0].TabID != 7 {
		t.Fatalf("BrowserTabs over BaoCode compat failed: %+v, err=%v", tabs, err)
	}

	// Verify a second agent DOES NOT hijack the active BaoCode bridge held by ag.
	ag2, err := agent.New(agent.Config{
		Name:                 "second-box",
		Project:              t.TempDir(),
		Token:                token,
		Browser:              agent.BoolPtr(true),
		BrowserCompatBaoCode: agent.BoolPtr(true),
	})
	if err != nil {
		t.Fatalf("ag2 New: %v", err)
	}
	defer ag2.ShutdownAll()
	if ag2.BrowserCapability().CompatBaoCode {
		t.Fatalf("expected second agent to politely skip active BaoCode bridge instead of hijacking it")
	}
}
