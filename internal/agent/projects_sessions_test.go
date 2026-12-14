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
