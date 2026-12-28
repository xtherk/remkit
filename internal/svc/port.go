package svc

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ValidateListenAddr verifies that listenAddr is a valid host:port string with port 1..65535.
func ValidateListenAddr(listenAddr string) (host string, port int, err error) {
	trimmed := strings.TrimSpace(listenAddr)
	if trimmed == "" {
		return "", 0, fmt.Errorf("listen address cannot be empty")
	}
	h, pStr, err := net.SplitHostPort(trimmed)
	if err != nil {
		return "", 0, fmt.Errorf("invalid listen address %q (expected host:port, e.g. 127.0.0.1:9876): %w", listenAddr, err)
	}
	p, err := strconv.Atoi(pStr)
	if err != nil || p < 1 || p > 65535 {
		return "", 0, fmt.Errorf("invalid port %q in %q (must be 1..65535)", pStr, listenAddr)
	}
	return h, p, nil
}

// CheckPortAvailable tests whether the given host:port can be bound on TCP right now.
// Returns nil if available, or an error describing why it cannot be bound.
func CheckPortAvailable(listenAddr string) error {
	if _, _, err := ValidateListenAddr(listenAddr); err != nil {
		return err
	}
	ln, err := net.Listen("tcp", strings.TrimSpace(listenAddr))
	if err != nil {
		return err
	}
	_ = ln.Close()
	return nil
}

// FindNextAvailablePort scans ports starting from port+1 up to maxTries to suggest a free host:port.
func FindNextAvailablePort(listenAddr string, maxTries int) (string, bool) {
	host, port, err := ValidateListenAddr(listenAddr)
	if err != nil {
		return "", false
	}
	if maxTries <= 0 {
		maxTries = 50
	}
	for i := 1; i <= maxTries; i++ {
		nextPort := port + i
		if nextPort > 65535 {
			break
		}
		cand := net.JoinHostPort(host, strconv.Itoa(nextPort))
		if CheckPortAvailable(cand) == nil {
			return cand, true
		}
	}
	return "", false
}

// ProbeAddress converts wildcard bind addresses (0.0.0.0, [::], *, empty host) into a loopback dial target.
func ProbeAddress(listenAddr string) string {
	host, port, err := ValidateListenAddr(listenAddr)
	if err != nil {
		return strings.TrimSpace(listenAddr)
	}
	switch strings.ToLower(strings.TrimSpace(host)) {
	case "", "0.0.0.0", "*":
		return net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	case "::":
		return net.JoinHostPort("localhost", strconv.Itoa(port))
	default:
		return net.JoinHostPort(host, strconv.Itoa(port))
	}
}

// ProbeAgentHealth probes GET /healthz on a local/loopback remkit-agent instance.
func ProbeAgentHealth(listenAddr string, useTLS bool) (bool, string) {
	scheme := "http"
	if useTLS {
		scheme = "https"
	}
	u := fmt.Sprintf("%s://%s/healthz", scheme, ProbeAddress(listenAddr))
	cli := &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
	}
	resp, err := cli.Get(u)
	if err != nil {
		return false, ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, ""
	}
	var body struct {
		OK      bool   `json:"ok"`
		Version string `json:"version"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return false, ""
	}
	return body.OK, body.Version
}

// ProbeMCPEndpoint sends an MCP initialize request to http://<probe>/mcp to verify health.
func ProbeMCPEndpoint(listenAddr string) (bool, string) {
	u := fmt.Sprintf("http://%s/mcp", ProbeAddress(listenAddr))
	cli := &http.Client{Timeout: 2 * time.Second}
	payload := []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
	resp, err := cli.Post(u, "application/json", bytes.NewReader(payload))
	if err != nil {
		return false, ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, ""
	}
	var body struct {
		Result struct {
			ServerInfo struct {
				Version string `json:"version"`
			} `json:"serverInfo"`
		} `json:"result"`
		Error any `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body.Error != nil {
		return false, ""
	}
	return true, body.Result.ServerInfo.Version
}

// FetchTLSFingerprint connects to an https:// URL and returns the SHA-256 hex fingerprint
// of the remote peer's leaf TLS certificate.
func FetchTLSFingerprint(hostURL string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(hostURL))
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return "", fmt.Errorf("not an https URL: %s", hostURL)
	}
	addr := u.Host
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(addr, "443")
	}
	dialer := &net.Dialer{Timeout: 4 * time.Second}
	conn, err := tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true,
	})
	if err != nil {
		return "", err
	}
	defer conn.Close()
	certs := conn.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return "", fmt.Errorf("no TLS certificate presented by %s", addr)
	}
	sum := sha256.Sum256(certs[0].Raw)
	return hex.EncodeToString(sum[:]), nil
}

// WaitReady polls check until it succeeds or timeout elapses.
func WaitReady(timeout time.Duration, check func() (bool, string)) (bool, string) {
	if check == nil {
		return true, ""
	}
	deadline := time.Now().Add(timeout)
	for {
		if ok, detail := check(); ok {
			return true, detail
		}
		if time.Now().After(deadline) {
			return false, ""
		}
		time.Sleep(200 * time.Millisecond)
	}
}
