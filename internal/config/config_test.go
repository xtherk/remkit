package config

import (
	"path/filepath"
	"testing"
)

func TestResolveWithEnvTargetAndDescription(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	store := &Store{
		Default: "win-dev",
		Targets: map[string]Target{
			"win-dev": {
				Host:        "http://192.168.1.20:9876",
				Token:       "tok-win",
				Description: "Windows test PC",
			},
			"linux-build": {
				Host:        "http://192.168.1.30:9876",
				Token:       "tok-linux",
				Description: "Linux build server",
			},
		},
	}
	if err := Save(cfgPath, store); err != nil {
		t.Fatalf("Save: %v", err)
	}

	t.Setenv("REMKIT_CONFIG", cfgPath)
	t.Setenv("REMKIT_TARGET", "linux-build")

	got, err := Resolve("", "", "", "", false, "")
	if err != nil {
		t.Fatalf("Resolve via REMKIT_TARGET: %v", err)
	}
	if got.Host != "http://192.168.1.30:9876" || got.Token != "tok-linux" || got.Description != "Linux build server" {
		t.Fatalf("unexpected target: %+v", got)
	}

	// Explicit flag target overrides REMKIT_TARGET
	gotWin, err := Resolve("", "win-dev", "", "", false, "")
	if err != nil {
		t.Fatalf("Resolve explicit target: %v", err)
	}
	if gotWin.Token != "tok-win" {
		t.Fatalf("expected tok-win, got %q", gotWin.Token)
	}
}
