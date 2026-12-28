package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolvePathPrecedenceAndPersistence(t *testing.T) {
	tmp := t.TempDir()
	explicitPath := filepath.Join(tmp, "explicit.json")
	envPath := filepath.Join(tmp, "env.json")

	t.Setenv("REMKIT_CONFIG", envPath)

	// 1. Explicit flag beats REMKIT_CONFIG.
	got, explicit, err := ResolvePath(explicitPath)
	if err != nil || !explicit || got != explicitPath {
		t.Fatalf("expected explicit path %q, got %q (explicit=%v, err=%v)", explicitPath, got, explicit, err)
	}

	// 2. REMKIT_CONFIG beats portable and home.
	got, explicit, err = ResolvePath("")
	if err != nil || !explicit || got != envPath {
		t.Fatalf("expected env path %q, got %q (explicit=%v, err=%v)", envPath, got, explicit, err)
	}

	// 3. Persist and reload MCP & Serve config fields.
	st := &Store{
		Default: "dev",
		Targets: map[string]Target{
			"dev": {Host: "http://10.0.0.5:9876", Token: "secret-tok"},
		},
		MCP: &MCPConfig{
			Transport: "http",
			Listen:    "127.0.0.1:9888",
			Target:    "dev",
		},
		Serve: &ServeConfig{
			Listen: "127.0.0.1:9889",
			Target: "dev",
		},
	}
	if err := Save(explicitPath, st); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(explicitPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.MCP == nil || loaded.MCP.Transport != "http" || loaded.MCP.Listen != "127.0.0.1:9888" || loaded.MCP.Target != "dev" {
		t.Fatalf("unexpected loaded MCP config: %+v", loaded.MCP)
	}
	if loaded.Serve == nil || loaded.Serve.Listen != "127.0.0.1:9889" || loaded.Serve.Target != "dev" {
		t.Fatalf("unexpected loaded Serve config: %+v", loaded.Serve)
	}

	// 4. Empty REMKIT_CONFIG falls back to DefaultPath when no portable config exists next to test binary.
	t.Setenv("REMKIT_CONFIG", "")
	if portable, err := PortablePath(); err == nil {
		_ = os.Remove(portable)
	}
	got, explicit, err = ResolvePath("")
	if err != nil || explicit {
		t.Fatalf("expected fallback non-explicit path, got %q (explicit=%v, err=%v)", got, explicit, err)
	}
	def, _ := DefaultPath()
	if got != def {
		t.Fatalf("expected default path %q, got %q", def, got)
	}
}
