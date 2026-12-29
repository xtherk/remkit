package agent_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"remkit/internal/agent"
	"remkit/internal/client"
	"remkit/internal/protocol"
)

func TestMultiProjectPersistenceAndSessionIsolation(t *testing.T) {
	base := t.TempDir()
	projADir := filepath.Join(base, "proj-a")
	projASub := filepath.Join(projADir, "sub")
	projBDir := filepath.Join(base, "proj-b")
	outsideDir := filepath.Join(base, "outside")
	for _, d := range []string{projASub, projBDir, outsideDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	outsideFile := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("external data\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfgPath := filepath.Join(base, "agent.json")
	token := "multi-proj-token"
	ag, err := agent.New(agent.Config{
		Name:       "multi-box",
		Project:    projADir,
		Sandbox:    true,
		Token:      token,
		ConfigPath: cfgPath,
		WebUI:      true,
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

	// 1. Add second project (non-sandboxed) and verify persistence to agent.json
	added, err := cli.ProjectAdd(ctx, protocol.ProjectAddParams{
		Name:        "backend",
		Path:        projBDir,
		Sandbox:     false,
		Description: "Go backend service",
	})
	if err != nil {
		t.Fatalf("ProjectAdd: %v", err)
	}
	if added.Name != "backend" || added.Sandbox {
		t.Fatalf("unexpected added project: %+v", added)
	}

	persisted, exists, err := agent.LoadFileConfig(cfgPath, true)
	if err != nil || !exists || len(persisted.Projects) != 2 {
		t.Fatalf("expected 2 persisted projects in agent.json, got %+v, err=%v", persisted, err)
	}

	// 2. Write distinct files in default vs backend by Project scope
	if _, err := cli.Write(ctx, protocol.WriteParams{
		ScopeParams: protocol.ScopeParams{Project: "default"},
		Path:        "sub/a.txt",
		Content:     "from-proj-a\n",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := cli.Write(ctx, protocol.WriteParams{
		ScopeParams: protocol.ScopeParams{Project: "backend"},
		Path:        "b.txt",
		Content:     "from-proj-b\n",
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Create two isolated sessions: sessA (sandbox=true on default) & sessB (sandbox=false on backend)
	sessA, err := cli.SessionCreate(ctx, protocol.SessionCreateParams{Project: "default", Label: "task-a"})
	if err != nil {
		t.Fatalf("SessionCreate A: %v", err)
	}
	sessB, err := cli.SessionCreate(ctx, protocol.SessionCreateParams{Project: "backend", Label: "task-b"})
	if err != nil {
		t.Fatalf("SessionCreate B: %v", err)
	}

	// sessA sandbox blocks external file; sessB non-sandbox reads it!
	if _, err := cli.Read(ctx, protocol.ReadParams{
		ScopeParams: protocol.ScopeParams{SessionID: sessA.ID},
		Path:        outsideFile,
	}); err == nil {
		t.Fatalf("expected sandboxed sessA to reject external file")
	}
	rOut, err := cli.Read(ctx, protocol.ReadParams{
		ScopeParams: protocol.ScopeParams{SessionID: sessB.ID},
		Path:        outsideFile,
	})
	if err != nil || rOut.Content != "external data" {
		t.Fatalf("expected non-sandboxed sessB to read external file, got %+v, err=%v", rOut, err)
	}

	// SessionChdir in sessA only changes sessA's cwd
	updatedA, err := cli.SessionChdir(ctx, sessA.ID, "sub")
	if err != nil {
		t.Fatalf("SessionChdir: %v", err)
	}
	if !strings.HasSuffix(updatedA.Cwd, "sub") {
		t.Fatalf("unexpected cwd after chdir: %s", updatedA.Cwd)
	}
	// Reading "a.txt" relative to sessA now succeeds!
	rA, err := cli.Read(ctx, protocol.ReadParams{
		ScopeParams: protocol.ScopeParams{SessionID: sessA.ID},
		Path:        "a.txt",
	})
	if err != nil || rA.Content != "from-proj-a" {
		t.Fatalf("expected relative read in sessA/sub to succeed, got %+v, err=%v", rA, err)
	}

	// 4. Background process isolation between sessA and sessB
	sleepCmd := "sleep 30"
	info, _ := cli.SysInfo(ctx)
	if runtime.GOOS == "windows" && (info.DefaultShell == "pwsh" || info.DefaultShell == "powershell") {
		sleepCmd = "Start-Sleep -Seconds 30"
	}
	pA, err := cli.ProcStart(ctx, protocol.ProcStartParams{
		ScopeParams: protocol.ScopeParams{SessionID: sessA.ID},
		Command:     sleepCmd,
	})
	if err != nil {
		t.Fatalf("ProcStart in sessA: %v", err)
	}

	// sessB MUST NOT see sessA's process and MUST NOT be able to kill it
	listB, err := cli.ProcList(ctx, protocol.ProcListParams{ScopeParams: protocol.ScopeParams{SessionID: sessB.ID}})
	if err != nil || len(listB.Processes) != 0 {
		t.Fatalf("expected 0 processes visible in sessB, got %+v, err=%v", listB, err)
	}
	if _, err := cli.ProcKill(ctx, protocol.ProcKillParams{
		ScopeParams: protocol.ScopeParams{SessionID: sessB.ID},
		ID:          pA.ID,
	}); err == nil {
		t.Fatalf("expected sessB to be unable to kill sessA's process")
	}

	// Closing sessA terminates its background process
	closedA, err := cli.SessionClose(ctx, sessA.ID)
	if err != nil || !closedA.Closed || closedA.KilledProcs != 1 {
		t.Fatalf("expected SessionClose to kill 1 proc, got %+v, err=%v", closedA, err)
	}

	// 5. Embedded Web UI & Admin API checks
	respHTML, err := http.Get(srv.URL + "/")
	if err != nil || respHTML.StatusCode != http.StatusOK {
		t.Fatalf("GET / web UI failed: err=%v status=%v", err, respHTML)
	}
	htmlBytes, _ := io.ReadAll(respHTML.Body)
	_ = respHTML.Body.Close()
	if !strings.Contains(string(htmlBytes), "remkit-agent") {
		t.Fatalf("unexpected Web UI HTML")
	}

	// Admin API rejects unauthenticated requests
	unauthResp, err := http.Get(srv.URL + "/api/v1/admin/overview")
	if err != nil || unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated admin overview, got %v, err=%v", unauthResp, err)
	}
	_ = unauthResp.Body.Close()

	// Admin API succeeds with Bearer token
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/admin/overview", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	authResp, err := http.DefaultClient.Do(req)
	if err != nil || authResp.StatusCode != http.StatusOK {
		t.Fatalf("admin overview failed: err=%v status=%v", err, authResp)
	}
	var ov struct {
		Projects protocol.ProjectListResult `json:"projects"`
		Sessions protocol.SessionListResult `json:"sessions"`
	}
	if err := json.NewDecoder(authResp.Body).Decode(&ov); err != nil {
		t.Fatalf("decode admin overview: %v", err)
	}
	_ = authResp.Body.Close()
	if len(ov.Projects.Projects) != 2 || len(ov.Sessions.Sessions) != 1 {
		t.Fatalf("unexpected admin overview: projects=%d sessions=%d", len(ov.Projects.Projects), len(ov.Sessions.Sessions))
	}

	// SetDefault + Remove project
	if _, err := cli.ProjectSetDefault(ctx, "backend"); err != nil {
		t.Fatalf("ProjectSetDefault: %v", err)
	}
	rem, err := cli.ProjectRemove(ctx, "default")
	if err != nil || len(rem.Projects) != 1 || rem.Default != "backend" {
		t.Fatalf("ProjectRemove failed: %+v, err=%v", rem, err)
	}
	// Cannot remove last remaining project
	if _, err := cli.ProjectRemove(ctx, "backend"); err == nil {
		t.Fatalf("expected conflict when removing the last remaining project")
	}
}

func TestProjectDisableVisibilityAndPersistence(t *testing.T) {
	base := t.TempDir()
	projADir := filepath.Join(base, "proj-a")
	projBDir := filepath.Join(base, "proj-b")
	for _, d := range []string{projADir, projBDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(projADir, "a.txt"), []byte("alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projBDir, "b.txt"), []byte("beta\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfgPath := filepath.Join(base, "agent.json")
	token := "disable-proj-token"
	ag, err := agent.New(agent.Config{
		Name:           "vis-box",
		DefaultProject: "alpha",
		Projects: []protocol.ProjectConfig{
			{Name: "alpha", Path: projADir, Sandbox: true},
			{Name: "beta", Path: projBDir, Sandbox: true},
		},
		Token:      token,
		ConfigPath: cfgPath,
		WebUI:      true,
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

	adminDo := func(method, path string, body any) *http.Response {
		t.Helper()
		var r io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			r = strings.NewReader(string(b))
		}
		req, err := http.NewRequest(method, srv.URL+path, r)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// Create a session on beta before disabling it.
	sessBeta, err := cli.SessionCreate(ctx, protocol.SessionCreateParams{Project: "beta"})
	if err != nil {
		t.Fatalf("SessionCreate beta: %v", err)
	}

	// 1. Disable beta via Admin API.
	resp := adminDo(http.MethodPut, "/api/v1/admin/projects", map[string]any{
		"name":     "beta",
		"disabled": true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin disable beta failed: status=%d", resp.StatusCode)
	}
	_ = resp.Body.Close()

	// Admin API still sees both projects (beta marked disabled).
	adminResp := adminDo(http.MethodGet, "/api/v1/admin/projects", nil)
	var adminList protocol.ProjectListResult
	if err := json.NewDecoder(adminResp.Body).Decode(&adminList); err != nil {
		t.Fatal(err)
	}
	_ = adminResp.Body.Close()
	if len(adminList.Projects) != 2 {
		t.Fatalf("expected 2 projects in admin list, got %+v", adminList.Projects)
	}
	foundBetaDisabled := false
	for _, p := range adminList.Projects {
		if p.Name == "beta" && p.Disabled {
			foundBetaDisabled = true
		}
	}
	if !foundBetaDisabled {
		t.Fatalf("expected beta to be marked disabled in admin list: %+v", adminList.Projects)
	}

	// remkit client MUST NOT see beta in project.list or sys.info.
	visList, err := cli.ProjectList(ctx)
	if err != nil {
		t.Fatalf("cli.ProjectList: %v", err)
	}
	if len(visList.Projects) != 1 || visList.Projects[0].Name != "alpha" || visList.Default != "alpha" {
		t.Fatalf("expected only alpha visible to remkit, got %+v", visList)
	}
	info, err := cli.SysInfo(ctx)
	if err != nil {
		t.Fatalf("cli.SysInfo: %v", err)
	}
	if len(info.Projects) != 1 || info.Projects[0].Name != "alpha" || info.DefaultProject != "alpha" {
		t.Fatalf("expected only alpha in sys.info, got %+v", info.Projects)
	}

	// Direct project access, session creation, set_default, update, remove on beta MUST fail as not found.
	if _, err := cli.Read(ctx, protocol.ReadParams{ScopeParams: protocol.ScopeParams{Project: "beta"}, Path: "b.txt"}); err == nil {
		t.Fatalf("expected Read on disabled project beta to fail")
	}
	if _, err := cli.SessionCreate(ctx, protocol.SessionCreateParams{Project: "beta"}); err == nil {
		t.Fatalf("expected SessionCreate on disabled project beta to fail")
	}
	if _, err := cli.ProjectSetDefault(ctx, "beta"); err == nil {
		t.Fatalf("expected ProjectSetDefault on disabled project beta to fail")
	}
	enFalse := false
	if _, err := cli.ProjectUpdate(ctx, protocol.ProjectUpdateParams{Name: "beta", Disabled: &enFalse}); err == nil {
		t.Fatalf("expected remkit RPC ProjectUpdate on disabled project beta to fail")
	}
	if _, err := cli.ProjectRemove(ctx, "beta"); err == nil {
		t.Fatalf("expected remkit RPC ProjectRemove on disabled project beta to fail")
	}

	// Existing session on beta MUST be hidden and inaccessible from remkit.
	sessList, err := cli.SessionList(ctx)
	if err != nil {
		t.Fatalf("cli.SessionList: %v", err)
	}
	if len(sessList.Sessions) != 0 {
		t.Fatalf("expected disabled project's session hidden from remkit, got %+v", sessList.Sessions)
	}
	if _, err := cli.Read(ctx, protocol.ReadParams{ScopeParams: protocol.ScopeParams{SessionID: sessBeta.ID}, Path: "b.txt"}); err == nil {
		t.Fatalf("expected Read via session on disabled project to fail")
	}

	// 2. Disable default project (alpha) -> all projects disabled -> default becomes empty & default-scoped calls fail.
	resp = adminDo(http.MethodPut, "/api/v1/admin/projects", map[string]any{
		"name":     "alpha",
		"disabled": true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin disable alpha failed: status=%d", resp.StatusCode)
	}
	_ = resp.Body.Close()

	visList, err = cli.ProjectList(ctx)
	if err != nil {
		t.Fatalf("cli.ProjectList when all disabled: %v", err)
	}
	if len(visList.Projects) != 0 || visList.Default != "" {
		t.Fatalf("expected 0 visible projects and empty default, got %+v", visList)
	}
	if _, err := cli.Read(ctx, protocol.ReadParams{Path: "a.txt"}); err == nil {
		t.Fatalf("expected default-scoped Read to fail when all projects disabled")
	}

	// 3. Re-enable beta -> beta automatically becomes default and visible again!
	resp = adminDo(http.MethodPut, "/api/v1/admin/projects", map[string]any{
		"name":     "beta",
		"disabled": false,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin enable beta failed: status=%d", resp.StatusCode)
	}
	_ = resp.Body.Close()

	visList, err = cli.ProjectList(ctx)
	if err != nil {
		t.Fatalf("cli.ProjectList after enabling beta: %v", err)
	}
	if len(visList.Projects) != 1 || visList.Projects[0].Name != "beta" || visList.Default != "beta" {
		t.Fatalf("expected beta enabled and default, got %+v", visList)
	}
	readBeta, err := cli.Read(ctx, protocol.ReadParams{Path: "b.txt"})
	if err != nil || readBeta.Content != "beta" {
		t.Fatalf("expected Read on re-enabled beta to succeed, got %+v, err=%v", readBeta, err)
	}

	// 4. Verify persistence across reload from agent.json (alpha remains disabled, beta enabled & default).
	fc, existed, err := agent.LoadFileConfig(cfgPath, true)
	if err != nil || !existed {
		t.Fatalf("LoadFileConfig: existed=%v err=%v", existed, err)
	}
	settings := agent.MergeRuntimeSettings(fc, nil, agent.CLIOverrides{})
	ag2, err := agent.New(agent.Config{
		Name:           settings.Name,
		Project:        settings.Project,
		DefaultProject: settings.DefaultProject,
		Projects:       settings.Projects,
		Sandbox:        settings.Sandbox,
		Token:          token,
		ConfigPath:     cfgPath,
	})
	if err != nil {
		t.Fatalf("reloaded agent.New: %v", err)
	}
	defer ag2.ShutdownAll()

	vis2 := ag2.ProjectList()
	if len(vis2.Projects) != 1 || vis2.Projects[0].Name != "beta" || vis2.Default != "beta" {
		t.Fatalf("expected reloaded agent visible list to have only beta, got %+v", vis2)
	}
	admin2 := ag2.AdminProjectList()
	if len(admin2.Projects) != 2 {
		t.Fatalf("expected reloaded agent admin list to preserve 2 projects, got %+v", admin2)
	}
}

func TestWebUILoopbackAutoTokenSafety(t *testing.T) {
	token := "super-secret-local-token-xyz"
	ag, err := agent.New(agent.Config{
		Name:    "local-ui-box",
		Project: t.TempDir(),
		Token:   token,
		WebUI:   true,
	})
	if err != nil {
		t.Fatalf("agent.New: %v", err)
	}
	defer ag.ShutdownAll()

	h := ag.Handler()

	// 1. Loopback RemoteAddr + loopback Host -> injects __REMKIT_LOCAL_TOKEN__ so local user never has to paste token.
	reqLocal := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9876/", nil)
	reqLocal.RemoteAddr = "127.0.0.1:54321"
	reqLocal.Host = "127.0.0.1:9876"
	recLocal := httptest.NewRecorder()
	h.ServeHTTP(recLocal, reqLocal)
	if recLocal.Code != http.StatusOK || !strings.Contains(recLocal.Body.String(), "__REMKIT_LOCAL_TOKEN__") {
		t.Fatalf("expected loopback HTML to include __REMKIT_LOCAL_TOKEN__, status=%d", recLocal.Code)
	}

	// 2. Non-loopback RemoteAddr (LAN client) -> MUST NOT inject token.
	reqLAN := httptest.NewRequest(http.MethodGet, "http://192.168.1.20:9876/", nil)
	reqLAN.RemoteAddr = "192.168.1.99:54321"
	reqLAN.Host = "192.168.1.20:9876"
	recLAN := httptest.NewRecorder()
	h.ServeHTTP(recLAN, reqLAN)
	if recLAN.Code != http.StatusOK || strings.Contains(recLAN.Body.String(), token) {
		t.Fatalf("expected LAN HTML to NOT leak token")
	}

	// 3. DNS rebinding attempt (loopback RemoteAddr but external Host) -> MUST NOT inject token.
	reqRebind := httptest.NewRequest(http.MethodGet, "http://evil.example:9876/", nil)
	reqRebind.RemoteAddr = "127.0.0.1:54321"
	reqRebind.Host = "evil.example:9876"
	recRebind := httptest.NewRecorder()
	h.ServeHTTP(recRebind, reqRebind)
	if recRebind.Code != http.StatusOK || strings.Contains(recRebind.Body.String(), token) {
		t.Fatalf("expected DNS rebinding Host to NOT leak token")
	}

	// 4. Admin API still enforces Bearer token even on loopback.
	reqAPI := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9876/api/v1/admin/overview", nil)
	reqAPI.RemoteAddr = "127.0.0.1:54321"
	reqAPI.Host = "127.0.0.1:9876"
	recAPI := httptest.NewRecorder()
	h.ServeHTTP(recAPI, reqAPI)
	if recAPI.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated loopback admin API, got %d", recAPI.Code)
	}
}
