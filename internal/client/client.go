package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"remkit/internal/config"
	"remkit/internal/protocol"
	"remkit/internal/security"
)

const defaultProbeTimeout = 1500 * time.Millisecond

// Options configures a Client connecting to a remote remkit-agent.
type Options struct {
	Host           string
	Hosts          []string      // Optional failover endpoints for the same remote machine across networks
	Token          string
	Insecure       bool
	TLSFingerprint string
	Timeout        time.Duration
	ProbeTimeout   time.Duration     // Timeout per /healthz probe when multiple Hosts are configured (default 1.5s)
	Transport      http.RoundTripper // Optional custom RoundTripper (e.g. in-process handler)
}

// Client invokes remote tools on a remkit-agent instance.
type Client struct {
	endpoints    []string
	activeMu     sync.RWMutex
	activeURL    string
	probed       bool
	probeTimeout time.Duration
	token        string
	http         *http.Client
	probeHTTP    *http.Client
	reqSeq       atomic.Uint64
}

// New creates a new Client.
func New(opts Options) (*Client, error) {
	endpoints := config.NormalizeHosts(opts.Host, opts.Hosts)
	if len(endpoints) == 0 {
		return nil, fmt.Errorf("host is required")
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	probeTimeout := opts.ProbeTimeout
	if probeTimeout <= 0 {
		probeTimeout = defaultProbeTimeout
	}

	var rt http.RoundTripper = opts.Transport
	if rt == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.TLSClientConfig = security.ClientTLSConfig(opts.Insecure, opts.TLSFingerprint)
		rt = tr
	}

	return &Client{
		endpoints:    endpoints,
		activeURL:    endpoints[0],
		probed:       len(endpoints) <= 1,
		probeTimeout: probeTimeout,
		token:        opts.Token,
		http: &http.Client{
			Transport: rt,
			Timeout:   timeout,
		},
		probeHTTP: &http.Client{
			Transport: rt,
			Timeout:   probeTimeout,
		},
	}, nil
}

// Endpoints returns all configured candidate URLs for this client.
func (c *Client) Endpoints() []string {
	out := make([]string, len(c.endpoints))
	copy(out, c.endpoints)
	return out
}

func (c *Client) isProbed() bool {
	c.activeMu.RLock()
	defer c.activeMu.RUnlock()
	return c.probed
}

func (c *Client) setActiveURL(u string) {
	c.activeMu.Lock()
	c.activeURL = u
	c.probed = true
	c.activeMu.Unlock()
}

// Probe concurrently checks /healthz on all configured endpoints and switches
// activeURL to the first reachable one (Happy Eyeballs style).
func (c *Client) Probe(ctx context.Context) (string, error) {
	if len(c.endpoints) == 1 {
		c.setActiveURL(c.endpoints[0])
		return c.endpoints[0], nil
	}

	probeCtx, cancel := context.WithTimeout(ctx, c.probeTimeout)
	defer cancel()

	type probeResult struct {
		url string
		err error
	}
	winCh := make(chan string, 1)
	errCh := make(chan probeResult, len(c.endpoints))

	var wg sync.WaitGroup
	for _, ep := range c.endpoints {
		wg.Add(1)
		go func(endpoint string) {
			defer wg.Done()
			req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, endpoint+protocol.HealthEndpoint, nil)
			if err != nil {
				errCh <- probeResult{url: endpoint, err: err}
				return
			}
			if c.token != "" {
				req.Header.Set("Authorization", "Bearer "+c.token)
			}
			resp, err := c.probeHTTP.Do(req)
			if err != nil {
				errCh <- probeResult{url: endpoint, err: err}
				return
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				select {
				case winCh <- endpoint:
					cancel()
				default:
				}
				return
			}
			errCh <- probeResult{url: endpoint, err: fmt.Errorf("HTTP %d", resp.StatusCode)}
		}(ep)
	}

	doneCh := make(chan struct{})
	go func() {
		wg.Wait()
		close(doneCh)
	}()

	select {
	case winner := <-winCh:
		c.setActiveURL(winner)
		return winner, nil
	case <-doneCh:
		select {
		case winner := <-winCh:
			c.setActiveURL(winner)
			return winner, nil
		default:
		}
		var errs []string
		close(errCh)
		for r := range errCh {
			errs = append(errs, fmt.Sprintf("%s (%v)", r.url, r.err))
		}
		return "", fmt.Errorf("no reachable endpoint among %v: %s", c.endpoints, strings.Join(errs, "; "))
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// isSafeFailoverError reports whether err is a connection/transport failure
// (TCP dial error, DNS failure, or dead keep-alive socket EOF/reset/broken pipe)
// where failing over to a DIFFERENT newly probed healthy endpoint is safe.
func isSafeFailoverError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	return false
}

// doWithFailover sends a request using the active endpoint, probing first when
// multiple endpoints are configured and automatically failing over if the
// current endpoint becomes unreachable.
func (c *Client) doWithFailover(ctx context.Context, buildReq func(baseURL string) (*http.Request, error)) (*http.Response, string, error) {
	if len(c.endpoints) > 1 && !c.isProbed() {
		if _, err := c.Probe(ctx); err != nil {
			// Fall through to report a concise error if all endpoints are down.
			return nil, c.BaseURL(), err
		}
	}

	ep := c.BaseURL()
	req, err := buildReq(ep)
	if err != nil {
		return nil, ep, err
	}
	resp, err := c.http.Do(req)
	if err == nil || len(c.endpoints) <= 1 || ctx.Err() != nil {
		return resp, ep, err
	}

	// Re-probe all endpoints so subsequent calls (and safe retries) move to a live IP.
	newEP, probeErr := c.Probe(ctx)
	if probeErr != nil || newEP == "" {
		return nil, ep, err
	}
	// Only retry automatically when we actually failed over to a DIFFERENT
	// healthy endpoint on a connection/transport error, or for a pure GET.
	if (newEP != ep && isSafeFailoverError(err)) || req.Method == http.MethodGet {
		retryReq, rerr := buildReq(newEP)
		if rerr != nil {
			return nil, newEP, rerr
		}
		retryResp, retryErr := c.http.Do(retryReq)
		return retryResp, newEP, retryErr
	}
	return nil, ep, err
}

// Call executes a typed JSON-RPC 2.0 call against the remote agent.
func (c *Client) Call(ctx context.Context, method string, params any, out any) error {
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return fmt.Errorf("marshal params: %w", err)
		}
		rawParams = b
	}

	reqBody := protocol.RPCRequest{
		JSONRPC: "2.0",
		ID:      c.reqSeq.Add(1),
		Method:  method,
		Params:  rawParams,
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return fmt.Errorf("marshal rpc request: %w", err)
	}

	resp, usedURL, err := c.doWithFailover(ctx, func(baseURL string) (*http.Request, error) {
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+protocol.RPCEndpoint, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		if c.token != "" {
			httpReq.Header.Set("Authorization", "Bearer "+c.token)
		}
		return httpReq, nil
	})
	if err != nil {
		return fmt.Errorf("connect to %s: %w", usedURL, err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("agent returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	var rpcResp protocol.RPCResponse
	if err := json.Unmarshal(respBytes, &rpcResp); err != nil {
		return fmt.Errorf("decode rpc response: %w", err)
	}
	if rpcResp.Error != nil {
		return rpcResp.Error
	}
	if out != nil && len(rpcResp.Result) > 0 {
		if err := json.Unmarshal(rpcResp.Result, out); err != nil {
			return fmt.Errorf("decode rpc result: %w", err)
		}
	}
	return nil
}

func (c *Client) Ping(ctx context.Context) (*protocol.PingResult, error) {
	var res protocol.PingResult
	err := c.Call(ctx, "sys.ping", nil, &res)
	return &res, err
}

func (c *Client) SysInfo(ctx context.Context) (*protocol.SysInfoResult, error) {
	var res protocol.SysInfoResult
	err := c.Call(ctx, "sys.info", nil, &res)
	return &res, err
}

func (c *Client) ProjectList(ctx context.Context) (*protocol.ProjectListResult, error) {
	var res protocol.ProjectListResult
	err := c.Call(ctx, "project.list", nil, &res)
	return &res, err
}

func (c *Client) PeerList(ctx context.Context) (*protocol.PeerListResult, error) {
	var res protocol.PeerListResult
	err := c.Call(ctx, "peer.list", nil, &res)
	return &res, err
}

func (c *Client) ProjectAdd(ctx context.Context, p protocol.ProjectAddParams) (*protocol.ProjectConfig, error) {
	var res protocol.ProjectConfig
	err := c.Call(ctx, "project.add", p, &res)
	return &res, err
}

func (c *Client) ProjectUpdate(ctx context.Context, p protocol.ProjectUpdateParams) (*protocol.ProjectConfig, error) {
	var res protocol.ProjectConfig
	err := c.Call(ctx, "project.update", p, &res)
	return &res, err
}

func (c *Client) ProjectRemove(ctx context.Context, name string) (*protocol.ProjectListResult, error) {
	var res protocol.ProjectListResult
	err := c.Call(ctx, "project.remove", protocol.ProjectNameParams{Name: name}, &res)
	return &res, err
}

func (c *Client) ProjectSetDefault(ctx context.Context, name string) (*protocol.ProjectListResult, error) {
	var res protocol.ProjectListResult
	err := c.Call(ctx, "project.set_default", protocol.ProjectNameParams{Name: name}, &res)
	return &res, err
}

func (c *Client) SessionCreate(ctx context.Context, p protocol.SessionCreateParams) (*protocol.SessionInfo, error) {
	var res protocol.SessionInfo
	err := c.Call(ctx, "session.create", p, &res)
	return &res, err
}

func (c *Client) SessionList(ctx context.Context) (*protocol.SessionListResult, error) {
	var res protocol.SessionListResult
	err := c.Call(ctx, "session.list", nil, &res)
	return &res, err
}

func (c *Client) SessionGet(ctx context.Context, id string) (*protocol.SessionInfo, error) {
	var res protocol.SessionInfo
	err := c.Call(ctx, "session.get", protocol.SessionIDParams{ID: id}, &res)
	return &res, err
}

func (c *Client) SessionChdir(ctx context.Context, id, path string) (*protocol.SessionInfo, error) {
	var res protocol.SessionInfo
	err := c.Call(ctx, "session.chdir", protocol.SessionChdirParams{ID: id, Path: path}, &res)
	return &res, err
}

func (c *Client) SessionClose(ctx context.Context, id string) (*protocol.SessionCloseResult, error) {
	var res protocol.SessionCloseResult
	err := c.Call(ctx, "session.close", protocol.SessionIDParams{ID: id}, &res)
	return &res, err
}

func (c *Client) Ls(ctx context.Context, p protocol.LsParams) (*protocol.LsResult, error) {
	var res protocol.LsResult
	err := c.Call(ctx, "fs.ls", p, &res)
	return &res, err
}

func (c *Client) Read(ctx context.Context, p protocol.ReadParams) (*protocol.ReadResult, error) {
	var res protocol.ReadResult
	err := c.Call(ctx, "fs.read", p, &res)
	return &res, err
}

func (c *Client) Write(ctx context.Context, p protocol.WriteParams) (*protocol.WriteResult, error) {
	var res protocol.WriteResult
	err := c.Call(ctx, "fs.write", p, &res)
	return &res, err
}

func (c *Client) Edit(ctx context.Context, p protocol.EditParams) (*protocol.EditResult, error) {
	var res protocol.EditResult
	err := c.Call(ctx, "fs.edit", p, &res)
	return &res, err
}

func (c *Client) Glob(ctx context.Context, p protocol.GlobParams) (*protocol.GlobResult, error) {
	var res protocol.GlobResult
	err := c.Call(ctx, "fs.glob", p, &res)
	return &res, err
}

func (c *Client) Grep(ctx context.Context, p protocol.GrepParams) (*protocol.GrepResult, error) {
	var res protocol.GrepResult
	err := c.Call(ctx, "fs.grep", p, &res)
	return &res, err
}

func (c *Client) Stat(ctx context.Context, p protocol.StatParams) (*protocol.StatResult, error) {
	var res protocol.StatResult
	err := c.Call(ctx, "fs.stat", p, &res)
	return &res, err
}

func (c *Client) Mkdir(ctx context.Context, p protocol.MkdirParams) (*protocol.MkdirResult, error) {
	var res protocol.MkdirResult
	err := c.Call(ctx, "fs.mkdir", p, &res)
	return &res, err
}

func (c *Client) Rm(ctx context.Context, p protocol.RmParams) (*protocol.RmResult, error) {
	var res protocol.RmResult
	err := c.Call(ctx, "fs.rm", p, &res)
	return &res, err
}

func (c *Client) Mv(ctx context.Context, p protocol.MvParams) (*protocol.MvResult, error) {
	var res protocol.MvResult
	err := c.Call(ctx, "fs.mv", p, &res)
	return &res, err
}

func (c *Client) Exec(ctx context.Context, p protocol.ExecParams) (*protocol.ExecResult, error) {
	var res protocol.ExecResult
	err := c.Call(ctx, "exec.run", p, &res)
	return &res, err
}

// Bash executes a command specifically with bash (bundled baocode-dev/bash-exe on Windows,
// native /bin/bash on Linux/macOS).
func (c *Client) Bash(ctx context.Context, command, cwd string, timeoutSec int) (*protocol.ExecResult, error) {
	return c.Exec(ctx, protocol.ExecParams{
		Command:    command,
		Cwd:        cwd,
		Shell:      "bash",
		TimeoutSec: timeoutSec,
	})
}

// BaseURL returns the currently active remote agent base URL.
func (c *Client) BaseURL() string {
	c.activeMu.RLock()
	defer c.activeMu.RUnlock()
	return c.activeURL
}

func (c *Client) ProcStart(ctx context.Context, p protocol.ProcStartParams) (*protocol.ProcInfo, error) {
	var res protocol.ProcInfo
	err := c.Call(ctx, "proc.start", p, &res)
	return &res, err
}

func (c *Client) ProcList(ctx context.Context, p ...protocol.ProcListParams) (*protocol.ProcListResult, error) {
	var params any
	if len(p) > 0 {
		params = p[0]
	}
	var res protocol.ProcListResult
	err := c.Call(ctx, "proc.list", params, &res)
	return &res, err
}

func (c *Client) ProcStatus(ctx context.Context, p protocol.ProcStatusParams) (*protocol.ProcStatusResult, error) {
	var res protocol.ProcStatusResult
	err := c.Call(ctx, "proc.status", p, &res)
	return &res, err
}

func (c *Client) ProcKill(ctx context.Context, p protocol.ProcKillParams) (*protocol.ProcKillResult, error) {
	var res protocol.ProcKillResult
	err := c.Call(ctx, "proc.kill", p, &res)
	return &res, err
}

// UploadFile streams a local file to a remote path on the agent host.
func (c *Client) UploadFile(ctx context.Context, localPath, remotePath string) (*protocol.TransferResult, error) {
	return c.UploadFileScoped(ctx, localPath, remotePath, protocol.ScopeParams{})
}

// UploadFileScoped streams a local file to a remote path within a specific session or project.
func (c *Client) UploadFileScoped(ctx context.Context, localPath, remotePath string, scope protocol.ScopeParams) (*protocol.TransferResult, error) {
	f, err := os.Open(localPath)
	if err != nil {
		return nil, fmt.Errorf("open local file: %w", err)
	}
	defer f.Close()

	q := url.Values{}
	q.Set("path", remotePath)
	if scope.SessionID != "" {
		q.Set("session_id", scope.SessionID)
	}
	if scope.Project != "" {
		q.Set("project", scope.Project)
	}
	resp, usedURL, err := c.doWithFailover(ctx, func(baseURL string) (*http.Request, error) {
		if _, serr := f.Seek(0, io.SeekStart); serr != nil {
			return nil, serr
		}
		u := fmt.Sprintf("%s%s?%s", baseURL, protocol.TransferPath, q.Encode())
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, u, f)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/octet-stream")
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		return req, nil
	})
	if err != nil {
		return nil, fmt.Errorf("upload to %s: %w", usedURL, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("upload failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var res protocol.TransferResult
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// DownloadFile streams a remote file from the agent host to a local path.
func (c *Client) DownloadFile(ctx context.Context, remotePath, localPath string) (*protocol.TransferResult, error) {
	return c.DownloadFileScoped(ctx, remotePath, localPath, protocol.ScopeParams{})
}

// DownloadFileScoped streams a remote file within a specific session or project to a local path.
func (c *Client) DownloadFileScoped(ctx context.Context, remotePath, localPath string, scope protocol.ScopeParams) (*protocol.TransferResult, error) {
	q := url.Values{}
	q.Set("path", remotePath)
	if scope.SessionID != "" {
		q.Set("session_id", scope.SessionID)
	}
	if scope.Project != "" {
		q.Set("project", scope.Project)
	}
	resp, usedURL, err := c.doWithFailover(ctx, func(baseURL string) (*http.Request, error) {
		u := fmt.Sprintf("%s%s?%s", baseURL, protocol.TransferPath, q.Encode())
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		return req, nil
	})
	if err != nil {
		return nil, fmt.Errorf("download from %s: %w", usedURL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("download failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
		return nil, err
	}
	out, err := os.Create(localPath)
	if err != nil {
		return nil, err
	}
	hasher := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(out, hasher), resp.Body)
	closeErr := out.Close()
	if copyErr != nil {
		return nil, copyErr
	}
	if closeErr != nil {
		return nil, closeErr
	}

	absLocal, _ := filepath.Abs(localPath)
	return &protocol.TransferResult{
		Path:   absLocal,
		Bytes:  n,
		SHA256: hex.EncodeToString(hasher.Sum(nil)),
	}, nil
}

// ---- screen.* ----

func (c *Client) ScreenDisplays(ctx context.Context) (*protocol.ScreenDisplaysResult, error) {
	var res protocol.ScreenDisplaysResult
	err := c.Call(ctx, "screen.displays", nil, &res)
	return &res, err
}

func (c *Client) ScreenWindows(ctx context.Context, p protocol.ScreenWindowsParams) (*protocol.ScreenWindowsResult, error) {
	var res protocol.ScreenWindowsResult
	err := c.Call(ctx, "screen.windows", p, &res)
	return &res, err
}

// ScreenCapture captures a screenshot over the binary HTTP endpoint (/api/v1/screen/capture)
// and returns the raw encoded image bytes plus structured metadata.
func (c *Client) ScreenCapture(ctx context.Context, p protocol.ScreenCaptureParams) ([]byte, *protocol.ScreenCaptureMeta, error) {
	payload, err := json.Marshal(p)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal screen capture params: %w", err)
	}
	resp, usedURL, err := c.doWithFailover(ctx, func(baseURL string) (*http.Request, error) {
		u := baseURL + protocol.ScreenCapturePath
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		return req, nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("screen capture on %s: %w", usedURL, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("read screenshot response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("screen capture failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var meta protocol.ScreenCaptureMeta
	if rawMeta := strings.TrimSpace(resp.Header.Get("X-Remkit-Screen-Meta")); rawMeta != "" {
		metaBytes, err := base64.StdEncoding.DecodeString(rawMeta)
		if err != nil {
			return nil, nil, fmt.Errorf("decode screen metadata header: %w", err)
		}
		if err := json.Unmarshal(metaBytes, &meta); err != nil {
			return nil, nil, fmt.Errorf("parse screen metadata header: %w", err)
		}
	}
	return body, &meta, nil
}

// ScreenCaptureToFile captures a screenshot and saves it directly to a local file path.
func (c *Client) ScreenCaptureToFile(ctx context.Context, p protocol.ScreenCaptureParams, localPath string) (*protocol.ScreenCaptureMeta, string, error) {
	data, meta, err := c.ScreenCapture(ctx, p)
	if err != nil {
		return nil, "", err
	}
	if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
		return nil, "", err
	}
	if err := os.WriteFile(localPath, data, 0o644); err != nil {
		return nil, "", err
	}
	absLocal, _ := filepath.Abs(localPath)
	return meta, absLocal, nil
}

// ScreenCaptureRPC executes screen.capture over JSON-RPC (useful when only saving remotely
// via RemotePath without streaming the image back to the client).
func (c *Client) ScreenCaptureRPC(ctx context.Context, p protocol.ScreenCaptureParams) (*protocol.ScreenCaptureResult, error) {
	var res protocol.ScreenCaptureResult
	err := c.Call(ctx, "screen.capture", p, &res)
	return &res, err
}

// ---- cua.* (open-computer-use) ----

func (c *Client) CUAStatus(ctx context.Context, refresh bool) (*protocol.CUACapability, error) {
	var res protocol.CUACapability
	err := c.Call(ctx, "cua.status", protocol.CUAStatusParams{Refresh: refresh}, &res)
	return &res, err
}

func (c *Client) CUATools(ctx context.Context) (*protocol.CUAToolsResult, error) {
	var res protocol.CUAToolsResult
	err := c.Call(ctx, "cua.tools", nil, &res)
	return &res, err
}

func (c *Client) CUACall(ctx context.Context, p protocol.CUACallParams) (*protocol.CUACallResult, error) {
	var res protocol.CUACallResult
	err := c.Call(ctx, "cua.call", p, &res)
	return &res, err
}

func (c *Client) CUADoctor(ctx context.Context) (*protocol.CUADoctorResult, error) {
	var res protocol.CUADoctorResult
	err := c.Call(ctx, "cua.doctor", nil, &res)
	return &res, err
}

// Permissions queries the remote agent's active global tool permission policy (read-only).
func (c *Client) Permissions(ctx context.Context) (*protocol.ToolPermissions, error) {
	var res protocol.ToolPermissions
	err := c.Call(ctx, "sys.permissions", nil, &res)
	return &res, err
}

// ---- browser.* (RemKit Browser Bridge via Chrome/Edge extension + CDP) ----

func (c *Client) BrowserStatus(ctx context.Context) (*protocol.BrowserCapability, error) {
	var res protocol.BrowserCapability
	err := c.Call(ctx, "browser.status", nil, &res)
	return &res, err
}

func (c *Client) BrowserTabs(ctx context.Context) (*protocol.BrowserTabsResult, error) {
	var res protocol.BrowserTabsResult
	err := c.Call(ctx, "browser.tabs", nil, &res)
	return &res, err
}

func (c *Client) BrowserOpen(ctx context.Context, p protocol.BrowserOpenParams) (*protocol.BrowserTab, error) {
	var res protocol.BrowserTab
	err := c.Call(ctx, "browser.open", p, &res)
	return &res, err
}

func (c *Client) BrowserClose(ctx context.Context, p protocol.BrowserTabParams) (*protocol.BrowserActionResult, error) {
	var res protocol.BrowserActionResult
	err := c.Call(ctx, "browser.close", p, &res)
	return &res, err
}

func (c *Client) BrowserNavigate(ctx context.Context, p protocol.BrowserNavigateParams) (*protocol.BrowserActionResult, error) {
	var res protocol.BrowserActionResult
	err := c.Call(ctx, "browser.navigate", p, &res)
	return &res, err
}

func (c *Client) BrowserSnapshot(ctx context.Context, p protocol.BrowserSnapshotParams) (*protocol.BrowserSnapshotResult, error) {
	var res protocol.BrowserSnapshotResult
	err := c.Call(ctx, "browser.snapshot", p, &res)
	return &res, err
}

func (c *Client) BrowserScreenshot(ctx context.Context, p protocol.BrowserScreenshotParams) (*protocol.BrowserScreenshotResult, error) {
	var res protocol.BrowserScreenshotResult
	err := c.Call(ctx, "browser.screenshot", p, &res)
	return &res, err
}

func (c *Client) BrowserClick(ctx context.Context, p protocol.BrowserClickParams) (*protocol.BrowserActionResult, error) {
	var res protocol.BrowserActionResult
	err := c.Call(ctx, "browser.click", p, &res)
	return &res, err
}

func (c *Client) BrowserType(ctx context.Context, p protocol.BrowserTypeParams) (*protocol.BrowserActionResult, error) {
	var res protocol.BrowserActionResult
	err := c.Call(ctx, "browser.type", p, &res)
	return &res, err
}

func (c *Client) BrowserPress(ctx context.Context, p protocol.BrowserPressParams) (*protocol.BrowserActionResult, error) {
	var res protocol.BrowserActionResult
	err := c.Call(ctx, "browser.press", p, &res)
	return &res, err
}

func (c *Client) BrowserScroll(ctx context.Context, p protocol.BrowserScrollParams) (*protocol.BrowserActionResult, error) {
	var res protocol.BrowserActionResult
	err := c.Call(ctx, "browser.scroll", p, &res)
	return &res, err
}

func (c *Client) BrowserEvaluate(ctx context.Context, p protocol.BrowserEvalParams) (*protocol.BrowserEvalResult, error) {
	var res protocol.BrowserEvalResult
	err := c.Call(ctx, "browser.evaluate", p, &res)
	return &res, err
}

func (c *Client) BrowserConsole(ctx context.Context, p protocol.BrowserConsoleParams) (*protocol.BrowserConsoleResult, error) {
	var res protocol.BrowserConsoleResult
	err := c.Call(ctx, "browser.console", p, &res)
	return &res, err
}

func (c *Client) BrowserNetwork(ctx context.Context, p protocol.BrowserNetworkParams) (*protocol.BrowserNetworkResult, error) {
	var res protocol.BrowserNetworkResult
	err := c.Call(ctx, "browser.network", p, &res)
	return &res, err
}

func (c *Client) BrowserCDP(ctx context.Context, p protocol.BrowserCDPParams) (json.RawMessage, error) {
	var res json.RawMessage
	err := c.Call(ctx, "browser.cdp", p, &res)
	return res, err
}

// ---- mcp.* (Forwarded upstream MCP servers) ----

func (c *Client) MCPList(ctx context.Context) (*protocol.MCPListResult, error) {
	var res protocol.MCPListResult
	err := c.Call(ctx, "mcp.list", nil, &res)
	return &res, err
}

func (c *Client) MCPTools(ctx context.Context) (*protocol.MCPToolsResult, error) {
	var res protocol.MCPToolsResult
	err := c.Call(ctx, "mcp.tools", nil, &res)
	return &res, err
}

func (c *Client) MCPCall(ctx context.Context, p protocol.MCPCallParams) (*protocol.MCPCallResult, error) {
	var res protocol.MCPCallResult
	err := c.Call(ctx, "mcp.call", p, &res)
	return &res, err
}

// ForwardMCPHTTP forwards a raw Streamable HTTP JSON-RPC request to the remote agent's
// /mcp (when serverName == "") or /mcp/<serverName> endpoint.
func (c *Client) ForwardMCPHTTP(ctx context.Context, serverName string, body []byte) ([]byte, int, string, error) {
	path := protocol.MCPProxyPath
	if s := strings.Trim(strings.TrimSpace(serverName), "/"); s != "" {
		path += "/" + url.PathEscape(s)
	}
	resp, _, err := c.doWithFailover(ctx, func(baseURL string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+path, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		return req, nil
	})
	if err != nil {
		return nil, 0, "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32*1024*1024))
	if err != nil {
		return nil, resp.StatusCode, resp.Header.Get("Content-Type"), err
	}
	return data, resp.StatusCode, resp.Header.Get("Content-Type"), nil
}
