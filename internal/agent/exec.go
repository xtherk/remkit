package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"remkit/internal/protocol"
)

const (
	defaultExecTimeoutSec = 120
	maxExecTimeoutSec     = 3600
	defaultExecMaxOutput  = 256 * 1024 // 256 KiB per stream
)

func mergeEnv(extra map[string]string) []string {
	base := os.Environ()
	existing := make(map[string]int, len(base))
	out := make([]string, 0, len(base)+len(extra)+4)
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if ok {
			existing[strings.ToUpper(k)] = len(out)
		}
		out = append(out, kv)
	}

	// Apply UTF-8 defaults if not already present in host env.
	for k, v := range defaultUTF8Env() {
		if _, has := existing[strings.ToUpper(k)]; !has {
			existing[strings.ToUpper(k)] = len(out)
			out = append(out, k+"="+v)
		}
	}

	// Apply explicit caller overrides (always win).
	for k, v := range extra {
		if idx, has := existing[strings.ToUpper(k)]; has {
			out[idx] = k + "=" + v
		} else {
			existing[strings.ToUpper(k)] = len(out)
			out = append(out, k+"="+v)
		}
	}
	return out
}

// limitedBuffer captures up to maxBytes and marks truncated when exceeded.
type limitedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	maxBytes  int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rem := b.maxBytes - b.buf.Len()
	if rem <= 0 {
		b.truncated = true
		return len(p), nil
	}
	if len(p) > rem {
		b.buf.Write(p[:rem])
		b.truncated = true
		return len(p), nil
	}
	b.buf.Write(p)
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *limitedBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}

func (a *Agent) Exec(parentCtx context.Context, p protocol.ExecParams) (*protocol.ExecResult, error) {
	if strings.TrimSpace(p.Command) == "" {
		return nil, invalidParamsErr("command is required")
	}

	sc, rpcErr := a.resolveScope(p.ScopeParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	cwd, err := sc.paths.Resolve(p.Cwd)
	if err != nil {
		return nil, forbiddenErr(err)
	}
	info, err := os.Stat(cwd)
	if err != nil {
		return nil, mapOSErr(err)
	}
	if !info.IsDir() {
		return nil, invalidParamsErr("cwd must be a directory")
	}

	timeoutSec := p.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = defaultExecTimeoutSec
	}
	if timeoutSec > maxExecTimeoutSec {
		timeoutSec = maxExecTimeoutSec
	}
	maxOut := p.MaxOutputBytes
	if maxOut <= 0 {
		maxOut = defaultExecMaxOutput
	}

	ctx, cancel := context.WithTimeout(parentCtx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	cmd, usedShell, err := a.shell.buildCommand(ctx, p.Shell, p.Command)
	if err != nil {
		return nil, invalidParamsErr(err.Error())
	}
	cmd.Dir = cwd
	cmd.Env = mergeEnv(p.Env)
	configureProcAttr(cmd)

	stdoutBuf := &limitedBuffer{maxBytes: maxOut}
	stderrBuf := &limitedBuffer{maxBytes: maxOut}
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf

	start := time.Now()
	if err := cmd.Start(); err != nil {
		return nil, internalErr(fmt.Sprintf("start command: %v", err))
	}

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()

	var waitErr error
	timedOut := false
	select {
	case waitErr = <-waitDone:
	case <-ctx.Done():
		timedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
		_ = killProcessTree(cmd)
		waitErr = <-waitDone
	}

	durationMs := time.Since(start).Milliseconds()
	exitCode := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}

	return &protocol.ExecResult{
		Stdout:     stdoutBuf.String(),
		Stderr:     stderrBuf.String(),
		ExitCode:   exitCode,
		DurationMs: durationMs,
		TimedOut:   timedOut,
		Truncated:  stdoutBuf.Truncated() || stderrBuf.Truncated(),
		Shell:      usedShell,
		Cwd:        cwd,
	}, nil
}
