package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"remkit/internal/protocol"
)

// FileConfig represents the persisted JSON configuration for remkit-agent (agent.json).
type FileConfig struct {
	Name           string                   `json:"name,omitempty"`
	Description    string                   `json:"description,omitempty"`
	Listen         string                   `json:"listen,omitempty"`
	Project        string                   `json:"project,omitempty"`
	DefaultProject string                   `json:"default_project,omitempty"`
	Projects       []protocol.ProjectConfig `json:"projects,omitempty"`
	Sandbox        *bool                    `json:"sandbox,omitempty"`
	Token          string                   `json:"token,omitempty"`
	BashExe        string                   `json:"bash_exe,omitempty"`
	WebUI          *bool                    `json:"web_ui,omitempty"`
	Screen         *bool                    `json:"screen,omitempty"`
	CUA            *bool                    `json:"cua,omitempty"`
	CUABin         string                   `json:"cua_bin,omitempty"`
	Browser              *bool                    `json:"browser,omitempty"`
	BrowserCompatBaoCode *bool                    `json:"browser_compat_baocode,omitempty"`
	Permissions    *protocol.ToolPermissions `json:"permissions,omitempty"`
	MCPServers     []protocol.MCPServerConfig `json:"mcp_servers,omitempty"`
	MCPHub         *protocol.MCPHubSettings  `json:"mcp_hub,omitempty"`
	Peers          []protocol.PeerConfig      `json:"peers,omitempty"`
	TLSSelfSigned  *bool                    `json:"tls_self_signed,omitempty"`
	TLSHosts       []string                 `json:"tls_hosts,omitempty"`
	TLSCert        string                   `json:"tls_cert,omitempty"`
	TLSKey         string                   `json:"tls_key,omitempty"`
}

// RuntimeSettings holds the fully resolved startup settings after merging
// CLI flags > environment variables > agent.json > defaults.
type RuntimeSettings struct {
	Name           string
	Description    string
	Listen         string
	Project        string
	DefaultProject string
	Projects       []protocol.ProjectConfig
	Sandbox        bool
	Token          string
	BashExe        string
	WebUI          bool
	Screen         bool
	CUA            bool
	CUABin         string
	Browser              bool
	BrowserCompatBaoCode bool
	Permissions    protocol.ToolPermissions
	MCPServers     []protocol.MCPServerConfig
	MCPHub         protocol.MCPHubSettings
	Peers          []protocol.PeerConfig
	TLSSelfSigned  bool
	TLSHosts       []string
	TLSCert        string
	TLSKey         string
}

// CLIOverrides carries explicitly provided CLI flags (nil means flag was not passed).
type CLIOverrides struct {
	Name          *string
	Description   *string
	Listen        *string
	Project       *string
	Sandbox       *bool
	Token         *string
	BashExe       *string
	WebUI         *bool
	Screen        *bool
	CUA           *bool
	CUABin        *string
	Browser              *bool
	BrowserCompatBaoCode *bool
	TLSSelfSigned *bool
	TLSHosts      *string
	TLSCert       *string
	TLSKey        *string
}

// DefaultAgentConfigPath returns ~/.remkit/agent.json.
func DefaultAgentConfigPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".remkit", "agent.json"), nil
}

// PortableAgentConfigPath returns <exe_dir>/agent.json next to the remkit-agent executable.
func PortableAgentConfigPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("resolve executable path: %w", err)
	}
	return filepath.Join(filepath.Dir(exe), "agent.json"), nil
}

// ResolveAgentConfigPath finds the agent.json path using precedence:
// 1. Explicit --config flag
// 2. REMKIT_AGENT_CONFIG env var
// 3. agent.json sitting next to the remkit-agent executable (if it exists)
// 4. ~/.remkit/agent.json
func ResolveAgentConfigPath(flagPath string) (path string, explicit bool, err error) {
	if p := strings.TrimSpace(flagPath); p != "" {
		return p, true, nil
	}
	if p := strings.TrimSpace(os.Getenv("REMKIT_AGENT_CONFIG")); p != "" {
		return p, true, nil
	}
	if portable, perr := PortableAgentConfigPath(); perr == nil {
		if info, serr := os.Stat(portable); serr == nil && !info.IsDir() {
			return portable, false, nil
		}
	}
	def, err := DefaultAgentConfigPath()
	return def, false, err
}

// LoadFileConfig reads agent.json. If mustExist is false and the file is absent,
// an empty FileConfig is returned with exists=false and nil error.
func LoadFileConfig(path string, mustExist bool) (*FileConfig, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && !mustExist {
			return &FileConfig{}, false, nil
		}
		return nil, false, err
	}
	var fc FileConfig
	if err := json.Unmarshal(data, &fc); err != nil {
		return nil, true, fmt.Errorf("parse agent config %s: %w", path, err)
	}
	return &fc, true, nil
}

// SaveFileConfig writes agent.json with restricted permissions (0600) to protect the token.
func SaveFileConfig(path string, fc *FileConfig) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(fc, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o600)
}

// MergeRuntimeSettings applies precedence: CLI flags > env vars > agent.json > defaults.
func MergeRuntimeSettings(fc *FileConfig, getenv func(string) string, cli CLIOverrides) RuntimeSettings {
	if fc == nil {
		fc = &FileConfig{}
	}
	if getenv == nil {
		getenv = os.Getenv
	}

	// 1. Defaults
	s := RuntimeSettings{
		Listen:  "127.0.0.1:9876",
		WebUI:   true,
		Screen:  true,
		CUA:     true,
		Browser:              true,
		BrowserCompatBaoCode: true,
		MCPHub: protocol.MCPHubSettings{
			IncludeAgentTools: true,
		},
	}

	// 2. agent.json
	if v := strings.TrimSpace(fc.Name); v != "" {
		s.Name = v
	}
	if v := strings.TrimSpace(fc.Description); v != "" {
		s.Description = v
	}
	if v := strings.TrimSpace(fc.Listen); v != "" {
		s.Listen = v
	}
	if v := strings.TrimSpace(fc.Project); v != "" {
		s.Project = v
	}
	if v := strings.TrimSpace(fc.DefaultProject); v != "" {
		s.DefaultProject = v
	}
	if len(fc.Projects) > 0 {
		s.Projects = append([]protocol.ProjectConfig(nil), fc.Projects...)
	}
	if fc.Sandbox != nil {
		s.Sandbox = *fc.Sandbox
	}
	if v := strings.TrimSpace(fc.Token); v != "" {
		s.Token = v
	}
	if v := strings.TrimSpace(fc.BashExe); v != "" {
		s.BashExe = v
	}
	if fc.WebUI != nil {
		s.WebUI = *fc.WebUI
	}
	if fc.Screen != nil {
		s.Screen = *fc.Screen
	}
	if fc.CUA != nil {
		s.CUA = *fc.CUA
	}
	if v := strings.TrimSpace(fc.CUABin); v != "" {
		s.CUABin = v
	}
	if fc.Browser != nil {
		s.Browser = *fc.Browser
	}
	if fc.BrowserCompatBaoCode != nil {
		s.BrowserCompatBaoCode = *fc.BrowserCompatBaoCode
	}
	if fc.Permissions != nil {
		s.Permissions = normalizeToolPermissions(*fc.Permissions)
	}
	if len(fc.MCPServers) > 0 {
		s.MCPServers = append([]protocol.MCPServerConfig(nil), fc.MCPServers...)
	}
	if fc.MCPHub != nil {
		s.MCPHub = *fc.MCPHub
	}
	if len(fc.Peers) > 0 {
		s.Peers = append([]protocol.PeerConfig(nil), fc.Peers...)
	}
	if fc.TLSSelfSigned != nil {
		s.TLSSelfSigned = *fc.TLSSelfSigned
	}
	if len(fc.TLSHosts) > 0 {
		s.TLSHosts = append([]string(nil), fc.TLSHosts...)
	}
	if v := strings.TrimSpace(fc.TLSCert); v != "" {
		s.TLSCert = v
	}
	if v := strings.TrimSpace(fc.TLSKey); v != "" {
		s.TLSKey = v
	}

	// 3. Environment variables
	if v := strings.TrimSpace(getenv("REMKIT_NAME")); v != "" {
		s.Name = v
	}
	if v := strings.TrimSpace(getenv("REMKIT_DESCRIPTION")); v != "" {
		s.Description = v
	}
	if v := strings.TrimSpace(getenv("REMKIT_LISTEN")); v != "" {
		s.Listen = v
	}
	if v := strings.TrimSpace(getenv("REMKIT_PROJECT")); v != "" {
		s.Project = v
	}
	if b, ok := parseEnvBool(getenv("REMKIT_SANDBOX")); ok {
		s.Sandbox = b
	}
	if v := strings.TrimSpace(getenv("REMKIT_TOKEN")); v != "" {
		s.Token = v
	}
	if v := strings.TrimSpace(getenv("REMKIT_BASH_EXE")); v != "" {
		s.BashExe = v
	}
	if b, ok := parseEnvBool(getenv("REMKIT_WEB_UI")); ok {
		s.WebUI = b
	}
	if b, ok := parseEnvBool(getenv("REMKIT_SCREEN")); ok {
		s.Screen = b
	}
	if b, ok := parseEnvBool(getenv("REMKIT_CUA")); ok {
		s.CUA = b
	}
	if v := strings.TrimSpace(getenv("REMKIT_CUA_BIN")); v != "" {
		s.CUABin = v
	}
	if b, ok := parseEnvBool(getenv("REMKIT_BROWSER")); ok {
		s.Browser = b
	}
	if b, ok := parseEnvBool(getenv("REMKIT_BROWSER_COMPAT_BAOCODE")); ok {
		s.BrowserCompatBaoCode = b
	}
	if b, ok := parseEnvBool(getenv("REMKIT_TLS_SELF_SIGNED")); ok {
		s.TLSSelfSigned = b
	}
	if v := strings.TrimSpace(getenv("REMKIT_TLS_HOSTS")); v != "" {
		s.TLSHosts = splitCSV(v)
	}
	if v := strings.TrimSpace(getenv("REMKIT_TLS_CERT")); v != "" {
		s.TLSCert = v
	}
	if v := strings.TrimSpace(getenv("REMKIT_TLS_KEY")); v != "" {
		s.TLSKey = v
	}

	// 4. Explicit CLI flags
	if cli.Name != nil {
		s.Name = strings.TrimSpace(*cli.Name)
	}
	if cli.Description != nil {
		s.Description = strings.TrimSpace(*cli.Description)
	}
	if cli.Listen != nil {
		s.Listen = strings.TrimSpace(*cli.Listen)
	}
	if cli.Project != nil {
		s.Project = strings.TrimSpace(*cli.Project)
	}
	if cli.Sandbox != nil {
		s.Sandbox = *cli.Sandbox
	}
	if cli.Token != nil {
		s.Token = strings.TrimSpace(*cli.Token)
	}
	if cli.BashExe != nil {
		s.BashExe = strings.TrimSpace(*cli.BashExe)
	}
	if cli.WebUI != nil {
		s.WebUI = *cli.WebUI
	}
	if cli.Screen != nil {
		s.Screen = *cli.Screen
	}
	if cli.CUA != nil {
		s.CUA = *cli.CUA
	}
	if cli.CUABin != nil {
		s.CUABin = strings.TrimSpace(*cli.CUABin)
	}
	if cli.Browser != nil {
		s.Browser = *cli.Browser
	}
	if cli.BrowserCompatBaoCode != nil {
		s.BrowserCompatBaoCode = *cli.BrowserCompatBaoCode
	}
	if cli.TLSSelfSigned != nil {
		s.TLSSelfSigned = *cli.TLSSelfSigned
	}
	if cli.TLSHosts != nil {
		s.TLSHosts = splitCSV(*cli.TLSHosts)
	}
	if cli.TLSCert != nil {
		s.TLSCert = strings.TrimSpace(*cli.TLSCert)
	}
	if cli.TLSKey != nil {
		s.TLSKey = strings.TrimSpace(*cli.TLSKey)
	}

	return s
}

func parseEnvBool(raw string) (bool, bool) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return false, false
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, false
	}
	return b, true
}

func splitCSV(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func BoolPtr(v bool) *bool {
	return &v
}
