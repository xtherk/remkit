package agent_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"remkit/internal/agent"
	"remkit/internal/protocol"
)

func TestAgentFileConfigAndPrecedence(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "agent.json")

	// Missing file with mustExist=false succeeds cleanly
	empty, exists, err := agent.LoadFileConfig(cfgPath, false)
	if err != nil || exists || empty == nil {
		t.Fatalf("LoadFileConfig missing: exists=%v err=%v", exists, err)
	}
	// Missing file with mustExist=true errors
	if _, _, err := agent.LoadFileConfig(cfgPath, true); err == nil {
		t.Fatalf("expected error when explicit config file does not exist")
	}

	// Save & reload agent.json
	saved := &agent.FileConfig{
		Name:          "win-dev",
		Description:   "Windows dev box",
		Listen:        "0.0.0.0:9876",
		Project:       dir,
		Sandbox:       agent.BoolPtr(true),
		Token:         "file-token-abc",
		TLSSelfSigned: agent.BoolPtr(true),
		TLSHosts:      []string{"192.168.1.20"},
	}
	if err := agent.SaveFileConfig(cfgPath, saved); err != nil {
		t.Fatalf("SaveFileConfig: %v", err)
	}
	loaded, exists, err := agent.LoadFileConfig(cfgPath, true)
	if err != nil || !exists {
		t.Fatalf("LoadFileConfig reload: exists=%v err=%v", exists, err)
	}

	// Precedence: CLI > env > agent.json > defaults
	envMap := map[string]string{
		"REMKIT_LISTEN":  "0.0.0.0:9900",
		"REMKIT_TOKEN":   "env-token",
		"REMKIT_SANDBOX": "true",
	}
	getenv := func(k string) string { return envMap[k] }

	cliToken := "cli-token"
	cliSandboxFalse := false
	merged := agent.MergeRuntimeSettings(loaded, getenv, agent.CLIOverrides{
		Token:   &cliToken,
		Sandbox: &cliSandboxFalse,
	})

	if merged.Name != "win-dev" {
		t.Errorf("Name = %q, want win-dev (from file)", merged.Name)
	}
	if merged.Listen != "0.0.0.0:9900" {
		t.Errorf("Listen = %q, want 0.0.0.0:9900 (from env)", merged.Listen)
	}
	if merged.Token != "cli-token" {
		t.Errorf("Token = %q, want cli-token (from CLI)", merged.Token)
	}
	if merged.Sandbox != false {
		t.Errorf("Sandbox = %v, want false (explicit CLI override)", merged.Sandbox)
	}
	if !merged.TLSSelfSigned {
		t.Errorf("TLSSelfSigned = false, want true (from file)")
	}
	if !merged.Screen {
		t.Errorf("Screen = false, want true (default)")
	}

	// Verify REMKIT_SCREEN=false disables screen and explicit CLI override re-enables it
	envMap["REMKIT_SCREEN"] = "false"
	mergedNoScreen := agent.MergeRuntimeSettings(loaded, getenv, agent.CLIOverrides{})
	if mergedNoScreen.Screen {
		t.Errorf("Screen = true, want false (from REMKIT_SCREEN=false)")
	}
	cliScreenTrue := true
	mergedReEnabled := agent.MergeRuntimeSettings(loaded, getenv, agent.CLIOverrides{Screen: &cliScreenTrue})
	if !mergedReEnabled.Screen {
		t.Errorf("Screen = false, want true (from explicit CLI override)")
	}

	// Verify CUA defaults, env vars, and CLI overrides
	if !merged.CUA {
		t.Errorf("CUA = false, want true (default)")
	}
	envMap["REMKIT_CUA"] = "false"
	envMap["REMKIT_CUA_BIN"] = "/env/ocu"
	mergedCUAEnv := agent.MergeRuntimeSettings(loaded, getenv, agent.CLIOverrides{})
	if mergedCUAEnv.CUA {
		t.Errorf("CUA = true, want false (from REMKIT_CUA=false)")
	}
	if mergedCUAEnv.CUABin != "/env/ocu" {
		t.Errorf("CUABin = %q, want /env/ocu (from REMKIT_CUA_BIN)", mergedCUAEnv.CUABin)
	}
	cliCUATrue := true
	cliCUABin := "/cli/open-computer-use"
	mergedCUACLI := agent.MergeRuntimeSettings(loaded, getenv, agent.CLIOverrides{
		CUA:    &cliCUATrue,
		CUABin: &cliCUABin,
	})
	if !mergedCUACLI.CUA || mergedCUACLI.CUABin != "/cli/open-computer-use" {
		t.Errorf("unexpected CLI CUA overrides: CUA=%v CUABin=%q", mergedCUACLI.CUA, mergedCUACLI.CUABin)
	}
}

func TestProjectNonSandboxAllowsExternalAbsolutePath(t *testing.T) {
	_, cli, _ := setupTestEnv(t, false)
	ctx := context.Background()

	// SysInfo reports Name, Description, and Project
	info, err := cli.SysInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.Name != "test-pc" || info.Description != "unit test agent" || info.Project == "" {
		t.Fatalf("unexpected SysInfo metadata: %+v", info)
	}

	// Create a file OUTSIDE the project directory and verify default non-sandbox mode can read it
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "external.txt")
	if err := os.WriteFile(outsideFile, []byte("outside content\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rRes, err := cli.Read(ctx, protocol.ReadParams{Path: outsideFile})
	if err != nil {
		t.Fatalf("expected non-sandbox agent to read absolute external path, got: %v", err)
	}
	if rRes.Content != "outside content" {
		t.Fatalf("unexpected external file content: %q", rRes.Content)
	}
}
