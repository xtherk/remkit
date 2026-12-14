package local

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"remkit/internal/agent"
	"remkit/internal/client"
	"remkit/internal/protocol"
)

func TestShellDownloadUploadAndProc(t *testing.T) {
	remoteRoot := t.TempDir()
	localDir := t.TempDir()
	token := "shell-cmd-token"

	ag, err := agent.New(agent.Config{Project: remoteRoot, Sandbox: true, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	defer ag.ShutdownAll()

	srv := httptest.NewServer(ag.Handler())
	defer srv.Close()

	cli, err := client.New(client.Options{Host: srv.URL, Token: token})
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	if _, err := cli.Write(ctx, protocol.WriteParams{
		Path:    "sub/remote.txt",
		Content: "from remote host\n",
	}); err != nil {
		t.Fatal(err)
	}

	localUploadSrc := filepath.Join(localDir, "local_in.txt")
	if err := os.WriteFile(localUploadSrc, []byte("from local host\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	localDownloadDir := filepath.Join(localDir, "dl")
	if err := os.MkdirAll(localDownloadDir, 0o755); err != nil {
		t.Fatal(err)
	}
	localDownloadExplicit := filepath.Join(localDir, "explicit.txt")

	script := strings.Join([]string{
		"cd sub",
		fmt.Sprintf(`:download remote.txt "%s"`, localDownloadExplicit),
		fmt.Sprintf(`:pull remote.txt "%s"`, localDownloadDir),
		fmt.Sprintf(`:upload "%s" uploaded.txt`, localUploadSrc),
		fmt.Sprintf(`:push "%s"`, localUploadSrc),
		":read uploaded.txt",
		":proc list",
		":proc start echo hello-proc",
		":proc list",
		":exit",
	}, "\n") + "\n"

	var stdout, stderr bytes.Buffer
	if err := RunShell(ctx, cli, strings.NewReader(script), &stdout, &stderr, "", ""); err != nil {
		t.Fatalf("RunShell: %v (stderr=%s)", err, stderr.String())
	}

	if stderr.Len() != 0 {
		t.Fatalf("unexpected stderr:\n%s\nstdout:\n%s", stderr.String(), stdout.String())
	}

	// Verify explicit download
	data, err := os.ReadFile(localDownloadExplicit)
	if err != nil || string(data) != "from remote host\n" {
		t.Fatalf("explicit download mismatch: err=%v data=%q", err, string(data))
	}
	// Verify directory-target download (:pull)
	data, err = os.ReadFile(filepath.Join(localDownloadDir, "remote.txt"))
	if err != nil || string(data) != "from remote host\n" {
		t.Fatalf("dir download mismatch: err=%v data=%q", err, string(data))
	}

	// Verify uploads landed in session's remote cwd (sub/)
	for _, name := range []string{"uploaded.txt", "local_in.txt"} {
		b, err := os.ReadFile(filepath.Join(remoteRoot, "sub", name))
		if err != nil || string(b) != "from local host\n" {
			t.Fatalf("uploaded file %s mismatch: err=%v data=%q", name, err, string(b))
		}
	}

	outStr := stdout.String()
	for _, want := range []string{
		"downloaded ",
		"uploaded ",
		"from local host",
		"no managed background processes",
		"started proc-",
		"hello-proc",
	} {
		if !strings.Contains(outStr, want) {
			t.Fatalf("expected stdout to contain %q, got:\n%s", want, outStr)
		}
	}
}

func TestShellScreenCommands(t *testing.T) {
	localDir := t.TempDir()
	fakePNG := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3, 4}

	var lastRemoteCapturePath string
	mux := http.NewServeMux()
	mux.HandleFunc(protocol.RPCEndpoint, func(w http.ResponseWriter, r *http.Request) {
		var req protocol.RPCRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var result any
		switch req.Method {
		case "sys.info":
			result = protocol.SysInfoResult{
				Hostname:     "fake-host",
				OS:           "linux",
				Arch:         "amd64",
				DefaultShell: "bash",
			}
		case "session.create":
			result = protocol.SessionInfo{
				ID:      "sess-screen",
				Project: "demo",
				Path:    "/demo",
				Cwd:     "/demo",
			}
		case "session.close":
			result = protocol.SessionCloseResult{ID: "sess-screen", Closed: true}
		case "screen.displays":
			result = protocol.ScreenDisplaysResult{
				Backend: "mock",
				Virtual: protocol.Rect{X: 0, Y: 0, Width: 1920, Height: 1080},
				Displays: []protocol.DisplayInfo{
					{Index: 0, ID: "disp-0", Name: "Primary", Bounds: protocol.Rect{Width: 1920, Height: 1080}, Scale: 1.5, Primary: true},
				},
			}
		case "screen.windows":
			result = protocol.ScreenWindowsResult{
				Backend: "mock",
				Windows: []protocol.WindowInfo{
					{ID: "0x42", PID: 1234, Process: "code.exe", Title: "remkit", Bounds: protocol.Rect{Width: 1200, Height: 800}, Visible: true, Active: true},
				},
			}
		case "screen.capture":
			var p protocol.ScreenCaptureParams
			_ = json.Unmarshal(req.Params, &p)
			lastRemoteCapturePath = p.RemotePath
			result = protocol.ScreenCaptureResult{
				ScreenCaptureMeta: protocol.ScreenCaptureMeta{
					Mode:       "display",
					Backend:    "mock",
					Format:     "png",
					Width:      1920,
					Height:     1080,
					OrigWidth:  1920,
					OrigHeight: 1080,
					Bytes:      int64(len(fakePNG)),
					SHA256:     "abcdef1234567890",
					RemotePath: "/demo/" + p.RemotePath,
				},
			}
		default:
			http.Error(w, "unknown method "+req.Method, http.StatusBadRequest)
			return
		}
		rawRes, _ := json.Marshal(result)
		_ = json.NewEncoder(w).Encode(protocol.RPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  rawRes,
		})
	})

	mux.HandleFunc(protocol.ScreenCapturePath, func(w http.ResponseWriter, r *http.Request) {
		meta := protocol.ScreenCaptureMeta{
			Mode:       "window",
			Backend:    "mock",
			Format:     "png",
			Width:      1200,
			Height:     800,
			OrigWidth:  1200,
			OrigHeight: 800,
			Bytes:      int64(len(fakePNG)),
			SHA256:     "1122334455667788",
			Window:     &protocol.WindowInfo{ID: "0x42", PID: 1234, Process: "code.exe", Title: "remkit"},
		}
		metaBytes, _ := json.Marshal(meta)
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("X-Remkit-Screen-Meta", base64.StdEncoding.EncodeToString(metaBytes))
		_, _ = w.Write(fakePNG)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	cli, err := client.New(client.Options{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}

	shotOut := filepath.Join(localDir, "win.png")
	script := strings.Join([]string{
		":screen displays",
		`:screen windows --process code`,
		fmt.Sprintf(`:shot --active "%s"`, shotOut),
		`:screen capture --remote-out remote_shot.png`,
		":exit",
	}, "\n") + "\n"

	var stdout, stderr bytes.Buffer
	if err := RunShell(context.Background(), cli, strings.NewReader(script), &stdout, &stderr, "", ""); err != nil {
		t.Fatalf("RunShell: %v (stderr=%s)", err, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("unexpected stderr:\n%s\nstdout:\n%s", stderr.String(), stdout.String())
	}

	saved, err := os.ReadFile(shotOut)
	if err != nil || !bytes.Equal(saved, fakePNG) {
		t.Fatalf("saved screenshot mismatch: err=%v len=%d", err, len(saved))
	}
	if lastRemoteCapturePath != "remote_shot.png" {
		t.Fatalf("expected remote capture path remote_shot.png, got %q", lastRemoteCapturePath)
	}

	outStr := stdout.String()
	for _, want := range []string{
		"Backend : mock",
		"disp-0",
		"code.exe",
		"Saved    :",
		"Window   : id=0x42",
		"Remote   : /demo/remote_shot.png",
	} {
		if !strings.Contains(outStr, want) {
			t.Fatalf("expected stdout to contain %q, got:\n%s", want, outStr)
		}
	}
}

func TestShellCompleterLocalAndRemoteMixed(t *testing.T) {
	localDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(localDir, "local_asset.bin"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	remoteLs := func(_ context.Context, p protocol.LsParams) (*protocol.LsResult, error) {
		return &protocol.LsResult{
			Entries: []protocol.FileEntry{
				{Name: "remote_report.log", IsDir: false},
				{Name: "logs", IsDir: true},
			},
		}, nil
	}

	sc := newShellCompleter(context.Background(), protocol.ScopeParams{SessionID: "s1"}, "linux", "/app", remoteLs)

	// :download arg1 -> remote path
	cands, length := sc.Do([]rune(":download rem"), 13)
	if length != 3 || len(cands) != 1 || string(cands[0]) != "ote_report.log" {
		t.Fatalf(":download arg1 expected remote match, got %#v len %d", toStrings(cands), length)
	}

	// :download arg2 -> local path
	dlArg2 := fmt.Sprintf(":download remote_report.log %s/local_", filepath.ToSlash(localDir))
	cands, length = sc.Do([]rune(dlArg2), len([]rune(dlArg2)))
	if length != 6 || len(cands) != 1 || string(cands[0]) != "asset.bin" {
		t.Fatalf(":download arg2 expected local match, got %#v len %d", toStrings(cands), length)
	}

	// :upload arg1 -> local path
	upArg1 := fmt.Sprintf(":upload %s/local_", filepath.ToSlash(localDir))
	cands, length = sc.Do([]rune(upArg1), len([]rune(upArg1)))
	if length != 6 || len(cands) != 1 || string(cands[0]) != "asset.bin" {
		t.Fatalf(":upload arg1 expected local match, got %#v len %d", toStrings(cands), length)
	}

	// :upload arg2 -> remote path
	upArg2 := ":upload local_asset.bin lo"
	cands, length = sc.Do([]rune(upArg2), len([]rune(upArg2)))
	if length != 2 || len(cands) != 1 || string(cands[0]) != "gs/" {
		t.Fatalf(":upload arg2 expected remote match, got %#v len %d", toStrings(cands), length)
	}

	// :shot --remote-out -> remote path
	shotRemote := ":shot --remote-out rem"
	cands, length = sc.Do([]rune(shotRemote), len([]rune(shotRemote)))
	if length != 3 || len(cands) != 1 || string(cands[0]) != "ote_report.log" {
		t.Fatalf(":shot --remote-out expected remote match, got %#v len %d", toStrings(cands), length)
	}

	// :shot --ac -> flag completion
	shotFlag := ":shot --ac"
	cands, length = sc.Do([]rune(shotFlag), len([]rune(shotFlag)))
	if length != 4 || len(cands) != 1 || string(cands[0]) != "tive" {
		t.Fatalf(":shot flag expected [\"tive\"], got %#v len %d", toStrings(cands), length)
	}

	// :cua subcommand completion
	cands, length = sc.Do([]rune(":cua to"), 7)
	if length != 2 || len(cands) != 1 || string(cands[0]) != "ols " {
		t.Fatalf(":cua subcommand expected [\"ols \"], got %#v len %d", toStrings(cands), length)
	}
}

func TestShellCUACommands(t *testing.T) {
	localDir := t.TempDir()
	fakePNG := []byte("\x89PNG\r\n\x1a\ncua-png")
	fakePNGB64 := base64.StdEncoding.EncodeToString(fakePNG)

	mux := http.NewServeMux()
	mux.HandleFunc(protocol.RPCEndpoint, func(w http.ResponseWriter, r *http.Request) {
		var req protocol.RPCRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		writeOK := func(v any) {
			raw, _ := json.Marshal(v)
			_ = json.NewEncoder(w).Encode(protocol.RPCResponse{JSONRPC: "2.0", ID: req.ID, Result: raw})
		}
		switch req.Method {
		case "session.create":
			writeOK(protocol.SessionInfo{ID: "sess-cua", Project: "demo", Path: "/demo", Cwd: "/demo"})
		case "session.close":
			writeOK(protocol.SessionCloseResult{ID: "sess-cua", Closed: true})
		case "sys.info":
			writeOK(protocol.SysInfoResult{
				Hostname: "mock-host",
				OS:       "linux",
				Arch:     "amd64",
				CUA:      &protocol.CUACapability{Enabled: true, Available: true, Provider: "open-computer-use", Binary: "/usr/bin/ocu"},
			})
		case "cua.status":
			writeOK(protocol.CUACapability{Enabled: true, Available: true, Provider: "open-computer-use", Binary: "/usr/bin/ocu", Version: "0.9.0"})
		case "cua.tools":
			writeOK(protocol.CUAToolsResult{
				Capability: protocol.CUACapability{Enabled: true, Available: true, Provider: "open-computer-use", Binary: "/usr/bin/ocu"},
				Tools: []protocol.CUATool{
					{Name: "list_apps", Description: "List running apps"},
					{Name: "get_app_state", Description: "Get app state and screenshot"},
				},
			})
		case "cua.call":
			var p protocol.CUACallParams
			_ = json.Unmarshal(req.Params, &p)
			writeOK(protocol.CUACallResult{
				Tool: p.Tool,
				Content: []protocol.CUAContent{
					{Type: "text", Text: `{"ok":true,"tool":"` + p.Tool + `"}`},
					{Type: "image", Data: fakePNGB64, MimeType: "image/png"},
				},
			})
		}
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	cli, err := client.New(client.Options{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}

	imgOut := filepath.Join(localDir, "cua_state.png")
	script := strings.Join([]string{
		":cua status",
		":cua tools",
		fmt.Sprintf(`:ocu call get_app_state '{"app":"Notepad"}' --save-image "%s"`, imgOut),
		":exit",
	}, "\n") + "\n"

	var stdout, stderr bytes.Buffer
	if err := RunShell(context.Background(), cli, strings.NewReader(script), &stdout, &stderr, "", ""); err != nil {
		t.Fatalf("RunShell: %v (stderr=%s)", err, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("unexpected stderr:\n%s", stderr.String())
	}
	saved, err := os.ReadFile(imgOut)
	if err != nil || !bytes.Equal(saved, fakePNG) {
		t.Fatalf("saved CUA image mismatch: err=%v len=%d", err, len(saved))
	}
	outStr := stdout.String()
	for _, want := range []string{"open-computer-use", "list_apps", "get_app_state", `"ok":true`, "saved image ->"} {
		if !strings.Contains(outStr, want) {
			t.Fatalf("expected stdout to contain %q, got:\n%s", want, outStr)
		}
	}
}
