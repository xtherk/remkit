package agent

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

	"remkit/internal/client"
	"remkit/internal/protocol"
)

func TestPermissionsEnforcementAndAdminPersistence(t *testing.T) {
	root := t.TempDir()
	cfgPath := filepath.Join(t.TempDir(), "agent.json")
	token := "perm-test-token"

	seedFile := filepath.Join(root, "hello.txt")
	if err := os.WriteFile(seedFile, []byte("hello permissions\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ag, err := New(Config{
		Project:    root,
		Sandbox:    true,
		Token:      token,
		ConfigPath: cfgPath,
		WebUI:      true,
		CUA:        BoolPtr(false),
	})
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

	// 1. Default: unrestricted (write + exec succeed)
	if _, err := cli.Write(ctx, protocol.WriteParams{Path: "ok.txt", Content: "initial\n"}); err != nil {
		t.Fatalf("expected write allowed by default, got: %v", err)
	}

	// 2. Update permissions via Admin API (PUT /api/v1/admin/permissions):
	// disable fs_write, exec, project_admin, and transfer.upload
	newPerms := protocol.ToolPermissions{
		DisabledGroups: []string{protocol.PermGroupFSWrite, protocol.PermGroupExec, protocol.PermGroupProjectAdmin},
		DisabledTools:  []string{"transfer.upload", "screen.capture"},
	}
	bodyBytes, _ := json.Marshal(newPerms)
	req, _ := http.NewRequest(http.MethodPut, srv.URL+protocol.AdminPrefix+"/permissions", bytes.NewReader(bodyBytes))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("PUT /admin/permissions: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from PUT /admin/permissions, got %d", resp.StatusCode)
	}
	var view PermissionsView
	if err := json.NewDecoder(resp.Body).Decode(&view); err != nil {
		t.Fatalf("decode PermissionsView: %v", err)
	}
	if len(view.Groups) < 8 || !view.Permissions.IsRestricted() {
		t.Fatalf("unexpected PermissionsView: %+v", view)
	}

	// 3. Verify read-only sys.permissions & sys.info reflect active restrictions
	gotPerms, err := cli.Permissions(ctx)
	if err != nil {
		t.Fatalf("cli.Permissions: %v", err)
	}
	if gotPerms.Allows("fs.write") || gotPerms.Allows("exec.run") || gotPerms.Allows("transfer.upload") || !gotPerms.Allows("fs.read") || !gotPerms.Allows("transfer.download") {
		t.Fatalf("unexpected remote permissions: %+v", gotPerms)
	}
	info, err := cli.SysInfo(ctx)
	if err != nil {
		t.Fatalf("cli.SysInfo: %v", err)
	}
	if info.Permissions == nil || !info.Permissions.IsRestricted() {
		t.Fatalf("expected SysInfo.Permissions restricted, got %+v", info.Permissions)
	}

	// 4. Verify server-side enforcement:
	// - fs.read allowed
	rRes, err := cli.Read(ctx, protocol.ReadParams{Path: "hello.txt"})
	if err != nil || !strings.Contains(rRes.Content, "hello permissions") {
		t.Fatalf("expected fs.read allowed, got res=%+v err=%v", rRes, err)
	}
	// - fs.write & exec.run blocked with forbidden
	if _, err := cli.Write(ctx, protocol.WriteParams{Path: "blocked.txt", Content: "no"}); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("expected fs.write permission denied, got: %v", err)
	}
	if _, err := cli.Exec(ctx, protocol.ExecParams{Command: "echo hi"}); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("expected exec.run permission denied, got: %v", err)
	}
	// - transfer.upload blocked (403) while transfer.download still allowed
	localSrc := filepath.Join(t.TempDir(), "up.bin")
	_ = os.WriteFile(localSrc, []byte("upload-bytes"), 0o644)
	if _, err := cli.UploadFile(ctx, localSrc, "up.bin"); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("expected transfer.upload HTTP 403, got: %v", err)
	}
	localDst := filepath.Join(t.TempDir(), "down.txt")
	if _, err := cli.DownloadFile(ctx, "hello.txt", localDst); err != nil {
		t.Fatalf("expected transfer.download allowed, got: %v", err)
	}
	// - screen.capture blocked over binary HTTP endpoint
	if _, _, err := cli.ScreenCapture(ctx, protocol.ScreenCaptureParams{}); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("expected screen.capture HTTP 403, got: %v", err)
	}
	// - project.add blocked over RPC, but Admin API still works for Web console operator!
	extraProjDir := t.TempDir()
	if _, err := cli.ProjectAdd(ctx, protocol.ProjectAddParams{Name: "rpc-proj", Path: extraProjDir}); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("expected RPC project.add blocked, got: %v", err)
	}
	addBody, _ := json.Marshal(protocol.ProjectAddParams{Name: "admin-proj", Path: extraProjDir})
	adminReq, _ := http.NewRequest(http.MethodPost, srv.URL+protocol.AdminPrefix+"/projects", bytes.NewReader(addBody))
	adminReq.Header.Set("Authorization", "Bearer "+token)
	adminReq.Header.Set("Content-Type", "application/json")
	adminResp, err := http.DefaultClient.Do(adminReq)
	if err != nil {
		t.Fatalf("POST /admin/projects: %v", err)
	}
	adminResp.Body.Close()
	if adminResp.StatusCode != http.StatusOK {
		t.Fatalf("expected Web Admin POST /projects to stay allowed (200), got %d", adminResp.StatusCode)
	}

	// 5. Verify permissions persisted to agent.json and survive reload
	loaded, exists, err := LoadFileConfig(cfgPath, true)
	if err != nil || !exists || loaded.Permissions == nil {
		t.Fatalf("expected persisted permissions in agent.json: exists=%v err=%v perms=%+v", exists, err, loaded)
	}
	merged := MergeRuntimeSettings(loaded, func(string) string { return "" }, CLIOverrides{})
	if merged.Permissions.Allows("fs.write") || merged.Permissions.Allows("transfer.upload") || !merged.Permissions.Allows("fs.read") {
		t.Fatalf("reloaded permissions mismatch: %+v", merged.Permissions)
	}
}

func TestPermissionsFineGrainedCUA(t *testing.T) {
	testExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	ag, err := New(Config{
		Project: t.TempDir(),
		Token:   "tok-cua-perm",
		CUA:     BoolPtr(true),
		CUABin:  testExe,
		Permissions: &protocol.ToolPermissions{
			DisabledTools: []string{"cua.click"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ag.ShutdownAll()

	ag.cua.extraArgs = []string{"-test.run=^TestCUAHelperProcess$", "--"}
	ag.cua.extraEnv = []string{"REMKIT_CUA_TEST_HELPER=1"}

	srv := httptest.NewServer(ag.Handler())
	defer srv.Close()

	cli, err := client.New(client.Options{Host: srv.URL, Token: "tok-cua-perm"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// cua.click should be filtered out of CUATools, while list_apps & get_app_state remain
	toolsRes, err := cli.CUATools(ctx)
	if err != nil {
		t.Fatalf("CUATools: %v", err)
	}
	if len(toolsRes.Tools) != 2 {
		t.Fatalf("expected 2 allowed CUA tools (list_apps, get_app_state), got %+v", toolsRes.Tools)
	}
	for _, tool := range toolsRes.Tools {
		if tool.Name == "click" {
			t.Fatalf("expected click to be filtered out by permissions")
		}
	}

	// Direct call to click must fail with permission denied; list_apps succeeds
	if _, err := cli.CUACall(ctx, protocol.CUACallParams{Tool: "click"}); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("expected cua.click permission denied, got: %v", err)
	}
	if _, err := cli.CUACall(ctx, protocol.CUACallParams{Tool: "list_apps"}); err != nil {
		t.Fatalf("expected cua.list_apps allowed, got: %v", err)
	}

	// Disable entire cua group live -> CUATools returns empty & list_apps/doctor blocked
	if _, err := ag.SetPermissions(protocol.ToolPermissions{DisabledGroups: []string{protocol.PermGroupCUA}}); err != nil {
		t.Fatal(err)
	}
	toolsRes, err = cli.CUATools(ctx)
	if err != nil {
		t.Fatalf("CUATools when cua group disabled: %v", err)
	}
	if toolsRes.Capability.Available || len(toolsRes.Tools) != 0 {
		t.Fatalf("expected empty tools when cua group disabled, got %+v", toolsRes)
	}
	if _, err := cli.CUACall(ctx, protocol.CUACallParams{Tool: "list_apps"}); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("expected list_apps blocked when cua group disabled, got: %v", err)
	}
	if _, err := cli.CUADoctor(ctx); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("expected doctor blocked when cua group disabled, got: %v", err)
	}
}
