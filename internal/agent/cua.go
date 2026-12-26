package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"remkit/internal/protocol"
)

const (
	cuaProviderName       = "open-computer-use"
	cuaMCPProtocolVersion = "2024-11-05"
	cuaInitTimeout        = 15 * time.Second
	cuaDefaultCallTimeout = 60 * time.Second
	cuaDoctorTimeout      = 20 * time.Second
	cuaVersionTimeout     = 3 * time.Second
	cuaMaxMessageBytes    = 32 * 1024 * 1024
	cuaStderrMaxBytes     = 8 * 1024
)

// cuaBridge manages optional discovery and a lazy-started stdio MCP connection
// to the remote iFurySt/open-computer-use (ocu) binary.
type cuaBridge struct {
	enabled     bool
	explicitBin string

	// Test-only hooks for invoking a mock MCP helper subprocess without requiring
	// an external binary on the test machine.
	extraArgs []string
	extraEnv  []string

	capMu     sync.Mutex
	cachedCap *protocol.CUACapability

	mu          sync.Mutex
	cmd         *exec.Cmd
	stdin       io.WriteCloser
	stdout      *bufio.Reader
	stderr      *tailBuffer
	done        chan struct{}
	waitErr     error
	nextID      atomic.Int64
	cachedTools []protocol.CUATool
}

func newCUABridge(enabled bool, explicitBin string) *cuaBridge {
	return &cuaBridge{
		enabled:     enabled,
		explicitBin: strings.TrimSpace(explicitBin),
	}
}

// CUACapability reports whether open-computer-use (ocu) is enabled and available on this host.
func (a *Agent) CUACapability(refresh bool) *protocol.CUACapability {
	if a.cua == nil {
		return &protocol.CUACapability{
			Enabled:   false,
			Available: false,
			Provider:  cuaProviderName,
			Reason:    "computer use is disabled on this agent",
		}
	}
	return a.cua.capability(refresh)
}

// CUAStatus handles the cua.status JSON-RPC method.
func (a *Agent) CUAStatus(p protocol.CUAStatusParams) (*protocol.CUACapability, error) {
	return a.CUACapability(p.Refresh), nil
}

// CUATools handles the cua.tools JSON-RPC method.
// If CUA is disabled or no binary is installed, it returns Capability.Available=false with empty Tools.
func (a *Agent) CUATools(ctx context.Context) (*protocol.CUAToolsResult, error) {
	perms := a.Permissions()
	if !perms.GroupAllowed(protocol.PermGroupCUA) {
		return &protocol.CUAToolsResult{
			Capability: protocol.CUACapability{
				Enabled:   false,
				Available: false,
				Provider:  cuaProviderName,
				Reason:    "computer use is disabled by agent permissions",
			},
		}, nil
	}

	cap := a.CUACapability(false)
	if !cap.Enabled {
		return &protocol.CUAToolsResult{Capability: *cap}, nil
	}
	if !cap.Available {
		// Re-probe once in case open-computer-use was installed after agent startup.
		cap = a.CUACapability(true)
		if !cap.Available {
			return &protocol.CUAToolsResult{Capability: *cap}, nil
		}
	}

	tools, err := a.cua.listTools(ctx, cap.Binary)
	if err != nil {
		return nil, internalErr(err.Error())
	}
	allowed := make([]protocol.CUATool, 0, len(tools))
	for _, t := range tools {
		if perms.Allows("cua." + t.Name) {
			allowed = append(allowed, t)
		}
	}
	return &protocol.CUAToolsResult{
		Capability: *cap,
		Tools:      allowed,
	}, nil
}

// CUACall handles the cua.call JSON-RPC method by forwarding tools/call to open-computer-use.
func (a *Agent) CUACall(ctx context.Context, p protocol.CUACallParams) (*protocol.CUACallResult, error) {
	toolName := strings.TrimSpace(p.Tool)
	if toolName == "" {
		return nil, invalidParamsErr("tool is required")
	}
	if rpcErr := a.checkPermission("cua." + toolName); rpcErr != nil {
		return nil, rpcErr
	}

	cap := a.CUACapability(false)
	if !cap.Enabled {
		return nil, forbiddenErr(errors.New(cap.Reason))
	}
	if !cap.Available {
		cap = a.CUACapability(true)
		if !cap.Available {
			return nil, notFoundErr(cap.Reason)
		}
	}

	timeout := cuaDefaultCallTimeout
	if p.TimeoutSec > 0 {
		timeout = time.Duration(p.TimeoutSec) * time.Second
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	content, isErr, err := a.cua.callTool(callCtx, cap.Binary, toolName, p.Arguments)
	if err != nil {
		return nil, internalErr(err.Error())
	}
	return &protocol.CUACallResult{
		Tool:       toolName,
		Content:    content,
		IsError:    isErr,
		DurationMs: time.Since(start).Milliseconds(),
	}, nil
}

// CUADoctor handles the cua.doctor JSON-RPC method by running `<binary> doctor`.
func (a *Agent) CUADoctor(ctx context.Context) (*protocol.CUADoctorResult, error) {
	if rpcErr := a.checkPermission("cua.doctor"); rpcErr != nil {
		return nil, rpcErr
	}
	cap := a.CUACapability(false)
	if !cap.Enabled {
		return nil, forbiddenErr(errors.New(cap.Reason))
	}
	if !cap.Available {
		cap = a.CUACapability(true)
		if !cap.Available {
			return nil, notFoundErr(cap.Reason)
		}
	}

	runCtx, cancel := context.WithTimeout(ctx, cuaDoctorTimeout)
	defer cancel()

	cmd := buildCUACommand(runCtx, cap.Binary, a.cua.extraArgs, "doctor")
	if len(a.cua.extraEnv) > 0 {
		cmd.Env = append(os.Environ(), a.cua.extraEnv...)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			return nil, internalErr(fmt.Sprintf("run %s doctor: %v", cap.Binary, err))
		}
	}
	return &protocol.CUADoctorResult{
		OK:       exitCode == 0,
		Binary:   cap.Binary,
		ExitCode: exitCode,
		Output:   strings.TrimSpace(stdout.String()),
		Stderr:   strings.TrimSpace(stderr.String()),
	}, nil
}

// Close terminates any running open-computer-use MCP subprocess.
func (b *cuaBridge) Close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stopLocked()
}

func (b *cuaBridge) capability(refresh bool) *protocol.CUACapability {
	b.capMu.Lock()
	defer b.capMu.Unlock()

	if !b.enabled {
		return &protocol.CUACapability{
			Enabled:   false,
			Available: false,
			Provider:  cuaProviderName,
			Reason:    "computer use is disabled on this agent (--no-cua / REMKIT_CUA=false)",
		}
	}

	if !refresh && b.cachedCap != nil {
		cp := *b.cachedCap
		return &cp
	}

	bin, bundled, reason := detectCUABinary(b.explicitBin)
	cap := protocol.CUACapability{
		Enabled:   true,
		Available: bin != "",
		Provider:  cuaProviderName,
		Binary:    bin,
		Bundled:   bundled,
		Reason:    reason,
	}
	if cap.Available {
		cap.Version = b.probeVersion(bin)
	}
	b.cachedCap = &cap
	cp := cap
	return &cp
}

func (b *cuaBridge) probeVersion(binary string) string {
	ctx, cancel := context.WithTimeout(context.Background(), cuaVersionTimeout)
	defer cancel()

	cmd := buildCUACommand(ctx, binary, b.extraArgs, "--version")
	if len(b.extraEnv) > 0 {
		cmd.Env = append(os.Environ(), b.extraEnv...)
	}
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(out))
	if idx := strings.IndexByte(line, '\n'); idx >= 0 {
		line = strings.TrimSpace(line[:idx])
	}
	return line
}

func detectCUABinary(explicit string) (binary string, bundled bool, reason string) {
	if cand := strings.TrimSpace(explicit); cand != "" {
		if cuaIsExecutableFile(cand) {
			return cuaAbsClean(cand), true, ""
		}
		if !strings.ContainsAny(cand, `/\`) {
			if found, err := exec.LookPath(cand); err == nil {
				return cuaAbsClean(found), false, ""
			}
		}
		return "", false, fmt.Sprintf("configured open-computer-use binary not found: %s", cand)
	}

	var names []string
	if runtime.GOOS == "windows" {
		names = []string{
			"open-computer-use.exe",
			"ocu.exe",
			"open-computer-use.cmd",
			"ocu.cmd",
			"open-computer-use.bat",
			"ocu.bat",
		}
	} else {
		names = []string{"open-computer-use", "ocu"}
	}

	// 1. Bundled next to remkit-agent executable or nearby bin/ directories.
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		dirs := []string{
			exeDir,
			filepath.Join(exeDir, "bin"),
			filepath.Join(exeDir, "..", "bin"),
		}
		for _, dir := range dirs {
			for _, name := range names {
				cand := filepath.Join(dir, name)
				if cuaIsExecutableFile(cand) {
					return cuaAbsClean(cand), true, ""
				}
			}
		}
	}

	// 2. System PATH lookup.
	for _, name := range []string{"open-computer-use", "ocu"} {
		if found, err := exec.LookPath(name); err == nil {
			return cuaAbsClean(found), false, ""
		}
	}

	return "", false, "open-computer-use (ocu) binary not found in bundled dirs or PATH (install via 'npm i -g open-computer-use' or pass --cua-bin)"
}

func cuaIsExecutableFile(p string) bool {
	info, err := os.Stat(p)
	if err != nil || info.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return info.Mode()&0o111 != 0
}

func cuaAbsClean(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return filepath.Clean(p)
}

func buildCUACommand(ctx context.Context, binary string, extraArgs []string, subArgs ...string) *exec.Cmd {
	allArgs := make([]string, 0, len(extraArgs)+len(subArgs))
	allArgs = append(allArgs, extraArgs...)
	allArgs = append(allArgs, subArgs...)

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		low := strings.ToLower(binary)
		if strings.HasSuffix(low, ".cmd") || strings.HasSuffix(low, ".bat") {
			cmdArgs := append([]string{"/D", "/C", binary}, allArgs...)
			cmd = exec.CommandContext(ctx, "cmd.exe", cmdArgs...)
		}
	}
	if cmd == nil {
		cmd = exec.CommandContext(ctx, binary, allArgs...)
	}
	configureProcAttr(cmd)
	return cmd
}

func (b *cuaBridge) listTools(ctx context.Context, binary string) ([]protocol.CUATool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.isRunningLocked() && len(b.cachedTools) > 0 {
		out := make([]protocol.CUATool, len(b.cachedTools))
		copy(out, b.cachedTools)
		return out, nil
	}

	if err := b.ensureStartedLocked(ctx, binary); err != nil {
		return nil, err
	}

	res, err := b.sendRequestWithRetryLocked(ctx, binary, "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}

	var parsed struct {
		Tools []struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			InputSchema json.RawMessage `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(res, &parsed); err != nil {
		return nil, fmt.Errorf("parse open-computer-use tools/list response: %w", err)
	}

	tools := make([]protocol.CUATool, 0, len(parsed.Tools))
	for _, t := range parsed.Tools {
		if strings.TrimSpace(t.Name) == "" {
			continue
		}
		schema := t.InputSchema
		if len(bytes.TrimSpace(schema)) == 0 {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		tools = append(tools, protocol.CUATool{
			Name:        t.Name,
			Description: t.Description,
			InputSchema: schema,
		})
	}
	b.cachedTools = tools

	out := make([]protocol.CUATool, len(tools))
	copy(out, tools)
	return out, nil
}

func (b *cuaBridge) callTool(ctx context.Context, binary, toolName string, rawArgs json.RawMessage) ([]protocol.CUAContent, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if err := b.ensureStartedLocked(ctx, binary); err != nil {
		return nil, false, err
	}

	argsPayload := rawArgs
	if len(bytes.TrimSpace(argsPayload)) == 0 || string(bytes.TrimSpace(argsPayload)) == "null" {
		argsPayload = json.RawMessage(`{}`)
	}

	params := struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}{
		Name:      toolName,
		Arguments: argsPayload,
	}

	res, err := b.sendRequestWithRetryLocked(ctx, binary, "tools/call", params)
	if err != nil {
		return nil, false, err
	}

	var parsed struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text,omitempty"`
			Data     string `json:"data,omitempty"`
			MimeType string `json:"mimeType,omitempty"`
		} `json:"content"`
		IsError bool `json:"isError,omitempty"`
	}
	if err := json.Unmarshal(res, &parsed); err != nil {
		return nil, false, fmt.Errorf("parse open-computer-use tools/call response: %w", err)
	}

	out := make([]protocol.CUAContent, 0, len(parsed.Content))
	for _, c := range parsed.Content {
		out = append(out, protocol.CUAContent{
			Type:     c.Type,
			Text:     c.Text,
			Data:     c.Data,
			MimeType: c.MimeType,
		})
	}
	return out, parsed.IsError, nil
}

func (b *cuaBridge) isRunningLocked() bool {
	if b.cmd == nil || b.done == nil {
		return false
	}
	select {
	case <-b.done:
		return false
	default:
		return true
	}
}

func (b *cuaBridge) ensureStartedLocked(ctx context.Context, binary string) error {
	if b.isRunningLocked() {
		return nil
	}
	b.stopLocked()

	// Do not bind the long-lived MCP subprocess lifetime to a single request's context;
	// per-request deadlines are enforced in sendRequestLocked.
	cmd := buildCUACommand(context.Background(), binary, b.extraArgs, "mcp")
	if len(b.extraEnv) > 0 {
		cmd.Env = append(os.Environ(), b.extraEnv...)
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("open-computer-use stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return fmt.Errorf("open-computer-use stdout pipe: %w", err)
	}
	stderrBuf := newTailBuffer(cuaStderrMaxBytes)
	cmd.Stderr = stderrBuf

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return fmt.Errorf("start open-computer-use mcp (%s): %w", binary, err)
	}

	done := make(chan struct{})
	b.cmd = cmd
	b.stdin = stdin
	b.stdout = bufio.NewReaderSize(stdout, 64*1024)
	b.stderr = stderrBuf
	b.done = done
	b.waitErr = nil
	b.cachedTools = nil

	go func() {
		b.waitErr = cmd.Wait()
		close(done)
	}()

	initCtx, cancel := context.WithTimeout(ctx, cuaInitTimeout)
	defer cancel()

	initParams := map[string]any{
		"protocolVersion": cuaMCPProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo": map[string]any{
			"name":    "remkit-agent",
			"version": protocol.Version,
		},
	}
	if _, err := b.sendRequestLocked(initCtx, "initialize", initParams); err != nil {
		stderrMsg := strings.TrimSpace(stderrBuf.String())
		b.stopLocked()
		if stderrMsg != "" {
			return fmt.Errorf("open-computer-use MCP initialize failed: %w (stderr: %s)", err, stderrMsg)
		}
		return fmt.Errorf("open-computer-use MCP initialize failed: %w", err)
	}

	// Send required MCP initialized notification.
	if err := b.writeMessageLocked(map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/initialized",
	}); err != nil {
		b.stopLocked()
		return fmt.Errorf("open-computer-use send initialized notification: %w", err)
	}
	return nil
}

func (b *cuaBridge) sendRequestWithRetryLocked(ctx context.Context, binary, method string, params any) (json.RawMessage, error) {
	res, err := b.sendRequestLocked(ctx, method, params)
	if err == nil {
		return res, nil
	}
	// If the caller's context expired or the MCP server returned an application error, do not retry.
	if ctx.Err() != nil || isMCPAppError(err) {
		return nil, err
	}
	// Subprocess pipe died unexpectedly: restart once and retry.
	b.stopLocked()
	if startErr := b.ensureStartedLocked(ctx, binary); startErr != nil {
		return nil, startErr
	}
	return b.sendRequestLocked(ctx, method, params)
}

type mcpAppError struct {
	code    int
	message string
}

func (e *mcpAppError) Error() string {
	return fmt.Sprintf("open-computer-use RPC error (%d): %s", e.code, e.message)
}

func isMCPAppError(err error) bool {
	var appErr *mcpAppError
	return errors.As(err, &appErr)
}

func (b *cuaBridge) writeMessageLocked(msg any) error {
	payload, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	_, err = b.stdin.Write(payload)
	return err
}

func (b *cuaBridge) sendRequestLocked(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := b.nextID.Add(1)
	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
	}
	if params != nil {
		req["params"] = params
	}
	if err := b.writeMessageLocked(req); err != nil {
		b.stopLocked()
		return nil, fmt.Errorf("write MCP request %s: %w", method, err)
	}

	type readResult struct {
		result json.RawMessage
		err    error
	}
	ch := make(chan readResult, 1)
	stdout := b.stdout
	stderr := b.stderr

	go func() {
		for {
			raw, err := readMCPMessage(stdout)
			if err != nil {
				detail := strings.TrimSpace(stderr.String())
				if detail != "" {
					ch <- readResult{err: fmt.Errorf("read MCP response for %s: %w (stderr: %s)", method, err, detail)}
				} else {
					ch <- readResult{err: fmt.Errorf("read MCP response for %s: %w", method, err)}
				}
				return
			}

			var env struct {
				JSONRPC string          `json:"jsonrpc"`
				ID      json.RawMessage `json:"id"`
				Method  string          `json:"method"`
				Result  json.RawMessage `json:"result"`
				Error   *struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal(raw, &env); err != nil {
				continue
			}

			// Ignore server notifications or unrelated messages.
			if len(env.ID) == 0 || string(bytes.TrimSpace(env.ID)) == "null" {
				continue
			}
			var respID int64
			if err := json.Unmarshal(env.ID, &respID); err != nil {
				var respIDStr string
				if serr := json.Unmarshal(env.ID, &respIDStr); serr != nil {
					continue
				}
				parsed, perr := strconv.ParseInt(respIDStr, 10, 64)
				if perr != nil {
					continue
				}
				respID = parsed
			}
			if respID != id {
				continue
			}

			if env.Error != nil {
				ch <- readResult{err: &mcpAppError{code: env.Error.Code, message: env.Error.Message}}
				return
			}
			ch <- readResult{result: env.Result}
			return
		}
	}()

	select {
	case r := <-ch:
		return r.result, r.err
	case <-ctx.Done():
		// Terminate the subprocess so the reader goroutine unblocks and future calls
		// don't read a stale late response from the pipe.
		b.stopLocked()
		<-ch
		return nil, fmt.Errorf("open-computer-use %s timed out/canceled: %w", method, ctx.Err())
	}
}

func (b *cuaBridge) stopLocked() {
	if b.stdin != nil {
		_ = b.stdin.Close()
		b.stdin = nil
	}
	if b.cmd != nil {
		_ = killProcessTree(b.cmd)
		if b.done != nil {
			select {
			case <-b.done:
			case <-time.After(2 * time.Second):
			}
		}
		b.cmd = nil
	}
	b.stdout = nil
	b.stderr = nil
	b.done = nil
	b.cachedTools = nil
}

// readMCPMessage reads a single JSON-RPC message from an MCP stdio stream,
// supporting both standard NDJSON framing and Content-Length header framing.
func readMCPMessage(r *bufio.Reader) ([]byte, error) {
	skippedNonJSON := 0
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			trimmed := strings.TrimSpace(line)
			if errors.Is(err, io.EOF) && strings.HasPrefix(trimmed, "{") {
				return []byte(trimmed), nil
			}
			return nil, err
		}

		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}

		// Optional Content-Length header framing.
		if len(trimmed) > len("content-length:") && strings.EqualFold(trimmed[:len("content-length:")], "content-length:") {
			lengthStr := strings.TrimSpace(trimmed[len("content-length:"):])
			n, perr := strconv.Atoi(lengthStr)
			if perr != nil || n <= 0 || n > cuaMaxMessageBytes {
				return nil, fmt.Errorf("invalid Content-Length header %q", trimmed)
			}
			// Drain remaining headers until blank line.
			for {
				hdr, herr := r.ReadString('\n')
				if herr != nil {
					return nil, herr
				}
				if strings.TrimSpace(hdr) == "" {
					break
				}
			}
			buf := make([]byte, n)
			if _, rerr := io.ReadFull(r, buf); rerr != nil {
				return nil, rerr
			}
			return buf, nil
		}

		// Standard NDJSON line.
		if strings.HasPrefix(trimmed, "{") {
			if len(trimmed) > cuaMaxMessageBytes {
				return nil, fmt.Errorf("MCP message exceeds %d bytes", cuaMaxMessageBytes)
			}
			return []byte(trimmed), nil
		}

		// Skip stray non-JSON startup banner lines printed to stdout by wrapper shims.
		skippedNonJSON++
		if skippedNonJSON > 256 {
			return nil, fmt.Errorf("unexpected non-JSON output from open-computer-use: %q", trimmed)
		}
	}
}

// tailBuffer retains the last maxBytes written to it (thread-safe).
type tailBuffer struct {
	mu       sync.Mutex
	maxBytes int
	buf      []byte
}

func newTailBuffer(maxBytes int) *tailBuffer {
	return &tailBuffer{maxBytes: maxBytes}
}

func (tb *tailBuffer) Write(p []byte) (int, error) {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	tb.buf = append(tb.buf, p...)
	if len(tb.buf) > tb.maxBytes {
		tb.buf = append([]byte(nil), tb.buf[len(tb.buf)-tb.maxBytes:]...)
	}
	return len(p), nil
}

func (tb *tailBuffer) String() string {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	return string(tb.buf)
}
