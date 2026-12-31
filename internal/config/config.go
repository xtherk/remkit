package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"remkit/internal/protocol"
)

// Target represents connection settings for one remote agent.
// Host is the primary URL; Hosts optionally lists multiple candidate URLs for
// the same remote machine across different networks (e.g. LAN + VPN) so remkit
// automatically probes and fails over to whichever endpoint is reachable.
type Target struct {
	Host           string   `json:"host,omitempty"`
	Hosts          []string `json:"hosts,omitempty"`
	Token          string   `json:"token"`
	Description    string   `json:"description,omitempty"`
	Insecure       bool     `json:"insecure,omitempty"`
	TLSFingerprint string   `json:"tls_fingerprint,omitempty"`
}

// NormalizeHosts parses, normalizes, and deduplicates candidate agent URLs.
// Entries in hosts take precedence in order, followed by host if not already included.
// Any entry may contain comma-separated URLs.
func NormalizeHosts(host string, hosts []string) []string {
	var raw []string
	for _, h := range hosts {
		for _, part := range strings.Split(h, ",") {
			if s := strings.TrimSpace(part); s != "" {
				raw = append(raw, s)
			}
		}
	}
	for _, part := range strings.Split(host, ",") {
		if s := strings.TrimSpace(part); s != "" {
			raw = append(raw, s)
		}
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		if !strings.HasPrefix(s, "http://") && !strings.HasPrefix(s, "https://") {
			s = "http://" + s
		}
		s = strings.TrimRight(s, "/")
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

// EffectiveHosts returns all normalized, deduplicated candidate URLs for this target.
func (t Target) EffectiveHosts() []string {
	return NormalizeHosts(t.Host, t.Hosts)
}

// MCPConfig persists local `remkit mcp` defaults so transport, listen IP/port, and target
// can be modified directly in config.json without changing service or CLI commands.
type MCPConfig struct {
	Transport string `json:"transport,omitempty"` // "stdio" (default) or "http"
	Listen    string `json:"listen,omitempty"`    // e.g. "127.0.0.1:9877" (for http transport)
	Target    string `json:"target,omitempty"`    // optional target override for mcp
}

// ServeConfig persists local `remkit serve` gateway defaults.
type ServeConfig struct {
	Listen string `json:"listen,omitempty"` // e.g. "127.0.0.1:9878"
	Target string `json:"target,omitempty"` // optional target override for serve
}

// Store holds named remote targets and persistent local client settings (config.json).
type Store struct {
	Default string            `json:"default,omitempty"`
	Targets map[string]Target `json:"targets"`
	MCP     *MCPConfig        `json:"mcp,omitempty"`
	Serve   *ServeConfig      `json:"serve,omitempty"`
}

func DefaultPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".remkit", "config.json"), nil
}

// PortablePath returns <exe_dir>/config.json next to the remkit executable.
func PortablePath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("resolve executable path: %w", err)
	}
	return filepath.Join(filepath.Dir(exe), "config.json"), nil
}

// ResolvePath resolves config.json using unified precedence:
// 1. Explicit --config flag
// 2. REMKIT_CONFIG environment variable
// 3. <exe_dir>/config.json next to the remkit binary (if it exists)
// 4. ~/.remkit/config.json (lowest priority fallback)
func ResolvePath(flagPath string) (path string, explicit bool, err error) {
	if p := strings.TrimSpace(flagPath); p != "" {
		return p, true, nil
	}
	if p := strings.TrimSpace(os.Getenv("REMKIT_CONFIG")); p != "" {
		return p, true, nil
	}
	if portable, perr := PortablePath(); perr == nil {
		if info, serr := os.Stat(portable); serr == nil && !info.IsDir() {
			return portable, false, nil
		}
	}
	def, err := DefaultPath()
	return def, false, err
}

func Load(path string) (*Store, error) {
	resolved, _, err := ResolvePath(path)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &Store{Targets: make(map[string]Target)}, nil
		}
		return nil, err
	}
	var s Store
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", resolved, err)
	}
	if s.Targets == nil {
		s.Targets = make(map[string]Target)
	}
	return &s, nil
}

func Save(path string, s *Store) error {
	resolved, _, err := ResolvePath(path)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(resolved), 0o700); err != nil {
		return err
	}
	if s.Targets == nil {
		s.Targets = make(map[string]Target)
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(resolved, append(data, '\n'), 0o600)
}

// SplitChainedTarget splits a target reference such as "remote/test-c" or
// "remote/test-c/node-d" into its base target name ("remote") and relay hops
// (["test-c"] or ["test-c", "node-d"]).
func SplitChainedTarget(spec string) (base string, hops []string, err error) {
	spec = strings.TrimSpace(spec)
	if !strings.Contains(spec, "/") {
		return spec, nil, nil
	}
	parts := strings.Split(spec, "/")
	base = strings.TrimSpace(parts[0])
	if base == "" {
		return "", nil, fmt.Errorf("invalid chained target %q: missing base target", spec)
	}
	for _, raw := range parts[1:] {
		h := strings.TrimSpace(raw)
		if h == "" || h == "." || h == ".." {
			return "", nil, fmt.Errorf("invalid chained target %q: invalid hop %q", spec, raw)
		}
		hops = append(hops, h)
	}
	return base, hops, nil
}

// ApplyRelayHops appends /api/v1/relay/<hop> segments to each candidate host URL.
func ApplyRelayHops(hosts []string, hops []string) []string {
	if len(hops) == 0 {
		return hosts
	}
	var suffix strings.Builder
	for _, h := range hops {
		suffix.WriteString(protocol.RelayPrefix)
		suffix.WriteByte('/')
		suffix.WriteString(url.PathEscape(h))
	}
	suf := suffix.String()
	out := make([]string, len(hosts))
	for i, u := range hosts {
		out[i] = strings.TrimRight(u, "/") + suf
	}
	return out
}

// ResolveTarget resolves a named (or default) target from an already-loaded Store.
// Supports chained relay target syntax "<target>/<peer>[/<peer2>...]" so clients
// can reach downstream peers registered on an intermediate agent without local config edits.
func ResolveTarget(store *Store, targetName string) (Target, string, error) {
	if store == nil {
		return Target{}, "", errors.New("config store is empty")
	}
	name := strings.TrimSpace(targetName)
	fromExplicit := name != ""
	if name == "" {
		if envTarget := strings.TrimSpace(os.Getenv("REMKIT_TARGET")); envTarget != "" {
			name = envTarget
			fromExplicit = true
		}
	}
	if name == "" {
		name = strings.TrimSpace(store.Default)
	}
	if name == "" {
		return Target{}, "", errors.New("no target specified and no default target configured")
	}
	baseName, hops, err := SplitChainedTarget(name)
	if err != nil {
		return Target{}, "", err
	}
	saved, ok := store.Targets[baseName]
	if !ok {
		if fromExplicit {
			return Target{}, "", fmt.Errorf("target %q not found in config", baseName)
		}
		return Target{}, "", fmt.Errorf("default target %q not found in config", baseName)
	}
	endpoints := saved.EffectiveHosts()
	if len(endpoints) == 0 {
		return Target{}, "", fmt.Errorf("target %q has no host configured", baseName)
	}
	if len(hops) > 0 {
		endpoints = ApplyRelayHops(endpoints, hops)
	}
	saved.Host = endpoints[0]
	if len(endpoints) > 1 {
		saved.Hosts = endpoints
	} else {
		saved.Hosts = nil
	}
	if strings.TrimSpace(saved.Token) == "" {
		return Target{}, "", fmt.Errorf("target %q has no token configured", baseName)
	}
	return saved, name, nil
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
			baseName, hops, serr := SplitChainedTarget(name)
			if serr != nil {
				return Target{}, serr
			}
			if saved, ok := store.Targets[baseName]; ok {
				t = saved
				if len(hops) > 0 {
					relayed := ApplyRelayHops(t.EffectiveHosts(), hops)
					if len(relayed) > 0 {
						t.Host = relayed[0]
						if len(relayed) > 1 {
							t.Hosts = relayed
						} else {
							t.Hosts = nil
						}
					}
				}
			} else if fromExplicit {
				return Target{}, fmt.Errorf("target %q not found in config", baseName)
			}
		}
	}

	if v := strings.TrimSpace(os.Getenv("REMKIT_HOST")); v != "" {
		t.Host = v
		t.Hosts = nil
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
		t.Hosts = nil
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

	endpoints := t.EffectiveHosts()
	if len(endpoints) == 0 {
		return Target{}, errors.New("remote host is required (pass --host, set REMKIT_HOST, or run 'remkit config set')")
	}
	t.Host = endpoints[0]
	if len(endpoints) > 1 {
		t.Hosts = endpoints
	} else {
		t.Hosts = nil
	}

	if t.Token == "" {
		return Target{}, errors.New("auth token is required (pass --token, set REMKIT_TOKEN, or run 'remkit config set')")
	}
	return t, nil
}
