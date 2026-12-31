package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"remkit/internal/client"
	"remkit/internal/config"
	"remkit/internal/protocol"
	"remkit/internal/security"
)

const (
	relayHopsHeader = "X-Remkit-Hops"
	maxRelayHops    = 8
)

type peerEntry struct {
	cfg       protocol.PeerConfig
	cli       *client.Client
	transport *http.Transport
}

func validatePeerName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("peer name is required")
	}
	if len(name) > 64 {
		return fmt.Errorf("peer name too long (max 64 chars)")
	}
	if name == "." || name == ".." || strings.Contains(name, "..") {
		return fmt.Errorf("invalid peer name %q", name)
	}
	for _, r := range name {
		ok := (r >= 'a' && r <= 'z') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') ||
			r == '-' || r == '_' || r == '.'
		if !ok {
			return fmt.Errorf("peer name %q contains invalid character %q (allowed: a-z, A-Z, 0-9, -, _, .)", name, r)
		}
	}
	return nil
}

func normalizePeerConfig(p protocol.PeerConfig) (protocol.PeerConfig, error) {
	p.Name = strings.TrimSpace(p.Name)
	if err := validatePeerName(p.Name); err != nil {
		return protocol.PeerConfig{}, err
	}
	endpoints := config.NormalizeHosts(p.Host, p.Hosts)
	if len(endpoints) == 0 {
		return protocol.PeerConfig{}, fmt.Errorf("peer %q requires at least one host URL", p.Name)
	}
	p.Host = endpoints[0]
	if len(endpoints) > 1 {
		p.Hosts = endpoints
	} else {
		p.Hosts = nil
	}
	p.Token = strings.TrimSpace(p.Token)
	p.Description = strings.TrimSpace(p.Description)
	p.TLSFingerprint = strings.TrimSpace(p.TLSFingerprint)
	return p, nil
}

func newPeerEntry(cfg protocol.PeerConfig) (*peerEntry, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = security.ClientTLSConfig(cfg.Insecure, cfg.TLSFingerprint)
	cli, err := client.New(client.Options{
		Host:           cfg.Host,
		Hosts:          cfg.Hosts,
		Token:          cfg.Token,
		Insecure:       cfg.Insecure,
		TLSFingerprint: cfg.TLSFingerprint,
		Transport:      tr,
	})
	if err != nil {
		return nil, err
	}
	return &peerEntry{
		cfg:       cfg,
		cli:       cli,
		transport: tr,
	}, nil
}

func (a *Agent) initPeers(cfg Config) {
	a.peers = make(map[string]*peerEntry)
	for _, raw := range cfg.Peers {
		norm, err := normalizePeerConfig(raw)
		if err != nil || norm.Token == "" {
			continue
		}
		if ent, err := newPeerEntry(norm); err == nil {
			a.peers[norm.Name] = ent
		}
	}
}

func (a *Agent) snapshotPeersLocked(includeDisabled, includeHosts bool) []protocol.PeerInfo {
	list := make([]protocol.PeerInfo, 0, len(a.peers))
	for _, ent := range a.peers {
		if !includeDisabled && ent.cfg.Disabled {
			continue
		}
		info := protocol.PeerInfo{
			Name:        ent.cfg.Name,
			Description: ent.cfg.Description,
			Disabled:    ent.cfg.Disabled,
		}
		if includeHosts {
			info.Hosts = config.NormalizeHosts(ent.cfg.Host, ent.cfg.Hosts)
			info.Insecure = ent.cfg.Insecure
			info.TLSFingerprint = ent.cfg.TLSFingerprint
			info.HasToken = ent.cfg.Token != ""
		}
		list = append(list, info)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Disabled != list[j].Disabled {
			return !list[i].Disabled
		}
		return list[i].Name < list[j].Name
	})
	return list
}

func (a *Agent) persistPeersLocked() error {
	if a.configPath == "" {
		return nil
	}
	fc, _, err := LoadFileConfig(a.configPath, false)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(a.peers))
	for name := range a.peers {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]protocol.PeerConfig, 0, len(names))
	for _, name := range names {
		out = append(out, a.peers[name].cfg)
	}
	fc.Peers = out
	return SaveFileConfig(a.configPath, fc)
}

// PeerList returns enabled downstream peers visible to upstream clients via peer.list RPC.
// Returns an empty list when the relay permission group is disabled.
func (a *Agent) PeerList() *protocol.PeerListResult {
	if !a.Permissions().GroupAllowed(protocol.PermGroupRelay) {
		return &protocol.PeerListResult{Peers: []protocol.PeerInfo{}}
	}
	a.mu.RLock()
	list := a.snapshotPeersLocked(false, false)
	a.mu.RUnlock()
	return &protocol.PeerListResult{Peers: list}
}

// AdminPeerList returns all configured downstream peers (including disabled ones) for the Web Console.
func (a *Agent) AdminPeerList() *protocol.PeerListResult {
	a.mu.RLock()
	list := a.snapshotPeersLocked(true, true)
	a.mu.RUnlock()
	return &protocol.PeerListResult{Peers: list}
}

// AdminPeerUpsert adds or updates a downstream peer and persists agent.json.
// When updating an existing peer and p.Token is empty, the existing token is preserved.
func (a *Agent) AdminPeerUpsert(p protocol.PeerConfig) (*protocol.PeerInfo, error) {
	norm, err := normalizePeerConfig(p)
	if err != nil {
		return nil, invalidParamsErr(err.Error())
	}

	a.mu.Lock()
	if norm.Token == "" {
		if existing, ok := a.peers[norm.Name]; ok && existing.cfg.Token != "" {
			norm.Token = existing.cfg.Token
		}
	}
	if norm.Token == "" {
		a.mu.Unlock()
		return nil, invalidParamsErr(fmt.Sprintf("peer %q requires a bearer token", norm.Name))
	}
	ent, err := newPeerEntry(norm)
	if err != nil {
		a.mu.Unlock()
		return nil, invalidParamsErr(err.Error())
	}
	var oldTransport *http.Transport
	if existing, ok := a.peers[norm.Name]; ok && existing != nil {
		oldTransport = existing.transport
	}
	a.peers[norm.Name] = ent
	persistErr := a.persistPeersLocked()
	a.mu.Unlock()
	if oldTransport != nil {
		oldTransport.CloseIdleConnections()
	}
	if persistErr != nil {
		return nil, internalErr(fmt.Sprintf("persist peers: %v", persistErr))
	}

	return &protocol.PeerInfo{
		Name:           norm.Name,
		Hosts:          config.NormalizeHosts(norm.Host, norm.Hosts),
		Description:    norm.Description,
		Insecure:       norm.Insecure,
		TLSFingerprint: norm.TLSFingerprint,
		Disabled:       norm.Disabled,
		HasToken:       true,
	}, nil
}

// AdminPeerRemove deletes a downstream peer by name and persists agent.json.
func (a *Agent) AdminPeerRemove(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return invalidParamsErr("peer name is required")
	}
	a.mu.Lock()
	existing, ok := a.peers[name]
	if !ok {
		a.mu.Unlock()
		return notFoundErr(fmt.Sprintf("peer %q not found", name))
	}
	delete(a.peers, name)
	persistErr := a.persistPeersLocked()
	a.mu.Unlock()
	if existing != nil && existing.transport != nil {
		existing.transport.CloseIdleConnections()
	}
	if persistErr != nil {
		return internalErr(fmt.Sprintf("persist peers: %v", persistErr))
	}
	return nil
}

// AdminPeerTest probes a configured peer (by name) or an unsaved peer draft.
func (a *Agent) AdminPeerTest(ctx context.Context, p protocol.PeerConfig) *protocol.PeerTestResult {
	start := time.Now()
	var cli *client.Client
	var name string

	p.Name = strings.TrimSpace(p.Name)
	endpoints := config.NormalizeHosts(p.Host, p.Hosts)

	if len(endpoints) == 0 && p.Name != "" {
		a.mu.RLock()
		ent, ok := a.peers[p.Name]
		a.mu.RUnlock()
		if !ok {
			return &protocol.PeerTestResult{OK: false, Name: p.Name, Error: fmt.Sprintf("peer %q not found", p.Name)}
		}
		cli = ent.cli
		name = ent.cfg.Name
	} else {
		token := strings.TrimSpace(p.Token)
		if token == "" && p.Name != "" {
			a.mu.RLock()
			if existing, ok := a.peers[p.Name]; ok {
				token = existing.cfg.Token
			}
			a.mu.RUnlock()
		}
		if len(endpoints) == 0 {
			return &protocol.PeerTestResult{OK: false, Name: p.Name, Error: "host URL is required"}
		}
		if token == "" {
			return &protocol.PeerTestResult{OK: false, Name: p.Name, Error: "bearer token is required"}
		}
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.TLSClientConfig = security.ClientTLSConfig(p.Insecure, strings.TrimSpace(p.TLSFingerprint))
		defer tr.CloseIdleConnections()
		var err error
		cli, err = client.New(client.Options{
			Host:           endpoints[0],
			Hosts:          endpoints,
			Token:          token,
			Insecure:       p.Insecure,
			TLSFingerprint: strings.TrimSpace(p.TLSFingerprint),
			Timeout:        4 * time.Second,
			ProbeTimeout:   1500 * time.Millisecond,
			Transport:      tr,
		})
		if err != nil {
			return &protocol.PeerTestResult{OK: false, Name: p.Name, Error: err.Error()}
		}
		name = p.Name
	}

	testCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	ping, err := cli.Ping(testCtx)
	if err != nil {
		return &protocol.PeerTestResult{
			OK:         false,
			Name:       name,
			ActiveHost: cli.BaseURL(),
			LatencyMS:  time.Since(start).Milliseconds(),
			Error:      err.Error(),
		}
	}
	res := &protocol.PeerTestResult{
		OK:         true,
		Name:       name,
		ActiveHost: cli.BaseURL(),
		Version:    ping.Version,
		LatencyMS:  time.Since(start).Milliseconds(),
	}
	if info, ierr := cli.SysInfo(testCtx); ierr == nil && info != nil {
		res.AgentName = info.Name
		res.OS = info.OS
		res.Arch = info.Arch
	}
	return res
}

func isAllowedRelaySubpath(rest string) bool {
	if rest == protocol.HealthEndpoint ||
		rest == protocol.RPCEndpoint ||
		rest == protocol.TransferPath ||
		rest == protocol.ScreenCapturePath ||
		rest == protocol.MCPProxyPath ||
		strings.HasPrefix(rest, protocol.MCPProxyPath+"/") ||
		strings.HasPrefix(rest, protocol.RelayPrefix+"/") {
		return true
	}
	return false
}

// handleRelay streams authenticated requests from /api/v1/relay/<peer>/<subpath>
// to the named downstream peer agent, replacing the Bearer token and enforcing
// loop protection and permission checks.
func (a *Agent) handleRelay(w http.ResponseWriter, r *http.Request) {
	if rpcErr := a.checkPermission("relay.forward"); rpcErr != nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": rpcErr.Message})
		return
	}

	hops := 0
	if rawHops := strings.TrimSpace(r.Header.Get(relayHopsHeader)); rawHops != "" {
		if n, err := strconv.Atoi(rawHops); err == nil && n > 0 {
			hops = n
		}
	}
	if hops >= maxRelayHops {
		writeJSON(w, http.StatusLoopDetected, map[string]string{
			"error": fmt.Sprintf("relay hop limit exceeded (%d >= %d); possible routing loop", hops, maxRelayHops),
		})
		return
	}

	trimmed := strings.TrimPrefix(r.URL.Path, protocol.RelayPrefix+"/")
	if trimmed == "" || trimmed == r.URL.Path {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing peer name in relay path"})
		return
	}
	peerName := trimmed
	restPath := ""
	if idx := strings.IndexByte(trimmed, '/'); idx >= 0 {
		peerName = trimmed[:idx]
		restPath = trimmed[idx:]
	}
	if decoded, err := url.PathUnescape(peerName); err == nil {
		peerName = decoded
	}
	if !isAllowedRelaySubpath(restPath) {
		writeJSON(w, http.StatusForbidden, map[string]string{
			"error": fmt.Sprintf("relay subpath %q is not allowed", restPath),
		})
		return
	}

	a.mu.RLock()
	ent, ok := a.peers[peerName]
	a.mu.RUnlock()
	if !ok || ent.cfg.Disabled {
		writeJSON(w, http.StatusNotFound, map[string]string{
			"error": fmt.Sprintf("peer %q not found or disabled", peerName),
		})
		return
	}

	// Probe multi-host peers on first use so the reverse proxy targets a live IP.
	if len(ent.cli.Endpoints()) > 1 {
		if _, perr := ent.cli.Probe(r.Context()); perr != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{
				"error": fmt.Sprintf("relay to peer %q failed: %v", peerName, perr),
			})
			return
		}
	}

	targetBase := ent.cli.BaseURL()
	targetURL, err := url.Parse(targetBase)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": fmt.Sprintf("invalid peer URL: %v", err)})
		return
	}

	var once sync.Once
	proxy := &httputil.ReverseProxy{
		Transport:     ent.transport,
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(targetURL)
			// Combine targetURL base path (supports chained targets) with restPath.
			basePath := strings.TrimRight(targetURL.Path, "/")
			pr.Out.URL.Path = basePath + restPath
			pr.Out.URL.RawPath = ""
			if q := r.URL.Query(); q.Has("token") {
				q.Del("token")
				pr.Out.URL.RawQuery = q.Encode()
			} else {
				pr.Out.URL.RawQuery = r.URL.RawQuery
			}
			pr.Out.Host = targetURL.Host
			pr.Out.Header.Set("Authorization", "Bearer "+ent.cfg.Token)
			pr.Out.Header.Set(relayHopsHeader, strconv.Itoa(hops+1))
		},
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, proxyErr error) {
			once.Do(func() {
				rw.Header().Set("Content-Type", "application/json")
				rw.WriteHeader(http.StatusBadGateway)
				_ = json.NewEncoder(rw).Encode(map[string]string{
					"error": fmt.Sprintf("relay to peer %q (%s) failed: %v", peerName, targetBase, proxyErr),
				})
			})
		},
	}

	proxy.ServeHTTP(w, r)
}
