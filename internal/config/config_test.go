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

func TestMultiHostNormalizationAndResolve(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	st := &Store{
		Default: "work-pc",
		Targets: map[string]Target{
			"work-pc": {
				Host:  "192.168.1.144:9876/",
				Hosts: []string{"http://192.168.1.144:9876", "10.0.10.21:9876/"},
				Token: "tok-1",
			},
			"pc-35": {
				Host:  "192.168.1.35:9876",
				Token: "tok-35",
			},
		},
	}
	if err := Save(cfgPath, st); err != nil {
		t.Fatalf("Save: %v", err)
	}

	got, err := Resolve(cfgPath, "", "", "", false, "")
	if err != nil {
		t.Fatalf("Resolve default: %v", err)
	}
	if got.Host != "http://192.168.1.144:9876" {
		t.Fatalf("expected primary host http://192.168.1.144:9876, got %q", got.Host)
	}
	if len(got.Hosts) != 2 || got.Hosts[0] != "http://192.168.1.144:9876" || got.Hosts[1] != "http://10.0.10.21:9876" {
		t.Fatalf("unexpected deduplicated hosts: %+v", got.Hosts)
	}

	// Explicit comma-separated --host overrides saved hosts
	over, err := Resolve(cfgPath, "work-pc", "10.0.10.21:9876, https://example.com:9876/", "", false, "")
	if err != nil {
		t.Fatalf("Resolve override: %v", err)
	}
	if len(over.Hosts) != 2 || over.Hosts[0] != "http://10.0.10.21:9876" || over.Hosts[1] != "https://example.com:9876" {
		t.Fatalf("unexpected override hosts: %+v", over.Hosts)
	}

	// ResolveTarget picks explicit named target without mutating default
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	t35, name35, err := ResolveTarget(loaded, "pc-35")
	if err != nil || name35 != "pc-35" || t35.Host != "http://192.168.1.35:9876" || len(t35.Hosts) != 0 {
		t.Fatalf("unexpected ResolveTarget(pc-35): target=%+v name=%q err=%v", t35, name35, err)
	}
}
