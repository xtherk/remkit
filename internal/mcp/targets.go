package mcp

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"remkit/internal/client"
	"remkit/internal/config"
)

// TargetSummary describes one configured remote target without leaking its auth token.
type TargetSummary struct {
	Name        string   `json:"name"`
	Hosts       []string `json:"hosts"`
	ActiveHost  string   `json:"active_host,omitempty"`
	Description string   `json:"description,omitempty"`
	Default     bool     `json:"default"`
	Reachable   *bool    `json:"reachable,omitempty"`
	Error       string   `json:"error,omitempty"`
}

// TargetManager resolves named targets from config.json on demand and caches
// per-target Client instances (preserving each client's active failover endpoint).
type TargetManager struct {
	configPath    string
	defaultName   string
	defaultClient *client.Client

	mu          sync.RWMutex
	clients     map[string]*client.Client
	signatures  map[string]string
}

// NewTargetManager creates a TargetManager backed by configPath.
// defaultClient is used whenever a tool call omits the optional "target" argument.
func NewTargetManager(configPath, defaultName string, defaultClient *client.Client) *TargetManager {
	tm := &TargetManager{
		configPath:    configPath,
		defaultName:   strings.TrimSpace(defaultName),
		defaultClient: defaultClient,
		clients:       make(map[string]*client.Client),
		signatures:    make(map[string]string),
	}
	if tm.defaultName != "" && defaultClient != nil {
		tm.clients[tm.defaultName] = defaultClient
		if store, err := config.Load(configPath); err == nil {
			if t, _, rerr := config.ResolveTarget(store, tm.defaultName); rerr == nil {
				tm.signatures[tm.defaultName] = targetSignature(t)
			}
		}
	}
	return tm
}

func targetSignature(t config.Target) string {
	return fmt.Sprintf("%s|%s|%v|%s",
		strings.Join(t.EffectiveHosts(), ","),
		t.Token,
		t.Insecure,
		t.TLSFingerprint,
	)
}

// DefaultName returns the default target name (if known).
func (m *TargetManager) DefaultName() string {
	if m == nil {
		return ""
	}
	if m.defaultName != "" {
		return m.defaultName
	}
	if store, err := config.Load(m.configPath); err == nil {
		return strings.TrimSpace(store.Default)
	}
	return ""
}

// Resolve returns the Client for targetName, or the default client when targetName is empty.
func (m *TargetManager) Resolve(targetName string) (*client.Client, error) {
	name := strings.TrimSpace(targetName)
	if name == "" {
		if m.defaultClient != nil {
			return m.defaultClient, nil
		}
		return nil, fmt.Errorf("no default client configured")
	}

	store, err := config.Load(m.configPath)
	if err != nil {
		return nil, fmt.Errorf("load config for target %q: %w", name, err)
	}
	t, resolvedName, err := config.ResolveTarget(store, name)
	if err != nil {
		return nil, err
	}
	sig := targetSignature(t)

	m.mu.RLock()
	if cached, ok := m.clients[resolvedName]; ok && m.signatures[resolvedName] == sig {
		m.mu.RUnlock()
		return cached, nil
	}
	m.mu.RUnlock()

	cli, err := client.New(client.Options{
		Host:           t.Host,
		Hosts:          t.Hosts,
		Token:          t.Token,
		Insecure:       t.Insecure,
		TLSFingerprint: t.TLSFingerprint,
	})
	if err != nil {
		return nil, fmt.Errorf("init client for target %q: %w", resolvedName, err)
	}

	m.mu.Lock()
	m.clients[resolvedName] = cli
	m.signatures[resolvedName] = sig
	m.mu.Unlock()
	return cli, nil
}

// List returns all configured targets from config.json. When probe is true,
// each target is concurrently checked for reachability (2s timeout).
func (m *TargetManager) List(ctx context.Context, probe bool) ([]TargetSummary, string, error) {
	store, err := config.Load(m.configPath)
	if err != nil {
		return nil, "", err
	}
	defName := m.DefaultName()
	names := make([]string, 0, len(store.Targets))
	for name := range store.Targets {
		names = append(names, name)
	}
	sort.Strings(names)

	items := make([]TargetSummary, len(names))
	for i, name := range names {
		t := store.Targets[name]
		item := TargetSummary{
			Name:        name,
			Hosts:       t.EffectiveHosts(),
			Description: t.Description,
			Default:     name == defName,
		}
		m.mu.RLock()
		if cached, ok := m.clients[name]; ok {
			item.ActiveHost = cached.BaseURL()
		}
		m.mu.RUnlock()
		items[i] = item
	}

	if probe && len(items) > 0 {
		var wg sync.WaitGroup
		for i := range items {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				cli, rerr := m.Resolve(items[idx].Name)
				if rerr != nil {
					ok := false
					items[idx].Reachable = &ok
					items[idx].Error = rerr.Error()
					return
				}
				pCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
				defer cancel()
				if _, perr := cli.Ping(pCtx); perr != nil {
					ok := false
					items[idx].Reachable = &ok
					items[idx].Error = perr.Error()
					return
				}
				ok := true
				items[idx].Reachable = &ok
				items[idx].ActiveHost = cli.BaseURL()
			}(i)
		}
		wg.Wait()
	}

	return items, defName, nil
}
