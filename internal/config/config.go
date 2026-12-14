package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Target represents connection settings for one remote PC_B agent.
type Target struct {
	Host           string `json:"host"`
	Token          string `json:"token"`
	Description    string `json:"description,omitempty"`
	Insecure       bool   `json:"insecure,omitempty"`
	TLSFingerprint string `json:"tls_fingerprint,omitempty"`
}

// Store holds named remote targets on PC_A (~/.remkit/config.json).
type Store struct {
	Default string            `json:"default,omitempty"`
	Targets map[string]Target `json:"targets"`
}

func DefaultPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".remkit", "config.json"), nil
}

func Load(path string) (*Store, error) {
	if path == "" {
		if envPath := strings.TrimSpace(os.Getenv("REMKIT_CONFIG")); envPath != "" {
			path = envPath
		}
	}
	if path == "" {
		var err error
		path, err = DefaultPath()
		if err != nil {
			return nil, err
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &Store{Targets: make(map[string]Target)}, nil
		}
		return nil, err
	}
	var s Store
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	if s.Targets == nil {
		s.Targets = make(map[string]Target)
	}
	return &s, nil
}

func Save(path string, s *Store) error {
	if path == "" {
		if envPath := strings.TrimSpace(os.Getenv("REMKIT_CONFIG")); envPath != "" {
			path = envPath
		}
	}
	if path == "" {
		var err error
		path, err = DefaultPath()
		if err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if s.Targets == nil {
		s.Targets = make(map[string]Target)
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o600)
}

// Resolve merges config file target, environment variables, and explicit overrides.
// Precedence: explicit flags > env vars > named/default config target.
func Resolve(configPath, targetName string, flagHost, flagToken string, flagInsecure bool, flagFingerprint string) (Target, error) {
	var t Target

	store, err := Load(configPath)
	if err == nil {
		name := strings.TrimSpace(targetName)
		fromExplicit := name != ""
		if name == "" {
			if envTarget := strings.TrimSpace(os.Getenv("REMKIT_TARGET")); envTarget != "" {
				name = envTarget
				fromExplicit = true
			}
		}
		if name == "" {
			name = store.Default
		}
		if name != "" {
			if saved, ok := store.Targets[name]; ok {
				t = saved
			} else if fromExplicit {
				return Target{}, fmt.Errorf("target %q not found in config", name)
			}
		}
	}

	if v := strings.TrimSpace(os.Getenv("REMKIT_HOST")); v != "" {
		t.Host = v
	}
	if v := strings.TrimSpace(os.Getenv("REMKIT_TOKEN")); v != "" {
		t.Token = v
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("REMKIT_INSECURE"))); v == "1" || v == "true" {
		t.Insecure = true
	}
	if v := strings.TrimSpace(os.Getenv("REMKIT_TLS_FINGERPRINT")); v != "" {
		t.TLSFingerprint = v
	}

	if strings.TrimSpace(flagHost) != "" {
		t.Host = strings.TrimSpace(flagHost)
	}
	if strings.TrimSpace(flagToken) != "" {
		t.Token = strings.TrimSpace(flagToken)
	}
	if flagInsecure {
		t.Insecure = true
	}
	if strings.TrimSpace(flagFingerprint) != "" {
		t.TLSFingerprint = strings.TrimSpace(flagFingerprint)
	}

	if t.Host == "" {
		return Target{}, errors.New("remote host is required (pass --host, set REMKIT_HOST, or run 'remkit config set')")
	}
	if !strings.HasPrefix(t.Host, "http://") && !strings.HasPrefix(t.Host, "https://") {
		t.Host = "http://" + t.Host
	}
	t.Host = strings.TrimRight(t.Host, "/")

	if t.Token == "" {
		return Target{}, errors.New("auth token is required (pass --token, set REMKIT_TOKEN, or run 'remkit config set')")
	}
	return t, nil
}
