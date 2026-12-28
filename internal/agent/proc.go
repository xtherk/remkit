package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"remkit/internal/protocol"
)

const defaultProcLogCapacity = 512 * 1024 // 512 KiB rolling log buffer per managed process

type ringLog struct {
	mu       sync.Mutex
	data     []byte
	capacity int
	total    int
}

func newRingLog(capacity int) *ringLog {
	return &ringLog{capacity: capacity}
}

func (r *ringLog) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.total += len(p)
	r.data = append(r.data, p...)
	if len(r.data) > r.capacity {
		excess := len(r.data) - r.capacity
		r.data = append([]byte(nil), r.data[excess:]...)
	}
	return len(p), nil
}

func (r *ringLog) Snapshot(tailLines int) (string, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	text := string(r.data)
	if tailLines > 0 {
		lines := strings.Split(text, "\n")
		if len(lines) > tailLines {
			text = strings.Join(lines[len(lines)-tailLines:], "\n")
		}
	}
	return text, r.total
}

type managedProc struct {
	mu   sync.Mutex
	info protocol.ProcInfo
	cmd  *exec.Cmd
	logs *ringLog
}

func (mp *managedProc) snapshotInfo() protocol.ProcInfo {
	mp.mu.Lock()
	defer mp.mu.Unlock()
	return mp.info
}

type procManager struct {
	mu    sync.RWMutex
	seq   atomic.Uint64
	procs map[string]*managedProc
}

func newProcManager() *procManager {
	return &procManager{
		procs: make(map[string]*managedProc),
	}
}

func (pm *procManager) list() []protocol.ProcInfo {
	pm.mu.RLock()
	list := make([]protocol.ProcInfo, 0, len(pm.procs))
	for _, mp := range pm.procs {
		list = append(list, mp.snapshotInfo())
	}
	pm.mu.RUnlock()

	sort.Slice(list, func(i, j int) bool {
		return list[i].StartedAt.Before(list[j].StartedAt)
	})
	return list
}

func (pm *procManager) runningCount() int {
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	n := 0
	for _, mp := range pm.procs {
		if mp.snapshotInfo().Status == "running" {
			n++
		}
	}
	return n
}

func (pm *procManager) status(id string, tailLines int) (*protocol.ProcStatusResult, error) {
	pm.mu.RLock()
	mp, ok := pm.procs[id]
	pm.mu.RUnlock()
	if !ok {
		return nil, notFoundErr(fmt.Sprintf("process %q not found", id))
	}
	logs, total := mp.logs.Snapshot(tailLines)
	return &protocol.ProcStatusResult{
		Info:          mp.snapshotInfo(),
		Logs:          logs,
		TotalLogBytes: total,
	}, nil
}

func (pm *procManager) kill(id string) (*protocol.ProcKillResult, error) {
	pm.mu.RLock()
	mp, ok := pm.procs[id]
	pm.mu.RUnlock()
	if !ok {
		return nil, notFoundErr(fmt.Sprintf("process %q not found", id))
	}

	mp.mu.Lock()
	alreadyDone := mp.info.Status != "running"
	if !alreadyDone {
		mp.info.Status = "killed"
	}
	mp.mu.Unlock()

	if alreadyDone {
		return &protocol.ProcKillResult{ID: id, Killed: false}, nil
	}
	if err := killProcessTree(mp.cmd); err != nil {
		return nil, internalErr(fmt.Sprintf("kill process %s: %v", id, err))
	}
	return &protocol.ProcKillResult{ID: id, Killed: true}, nil
}

func (pm *procManager) shutdownAll() int {
	pm.mu.RLock()
	running := make([]*managedProc, 0, len(pm.procs))
	for _, mp := range pm.procs {
		if mp.snapshotInfo().Status == "running" {
			running = append(running, mp)
		}
	}
	pm.mu.RUnlock()

	killed := 0
	for _, mp := range running {
		mp.mu.Lock()
		if mp.info.Status == "running" {
			mp.info.Status = "killed"
		}
		mp.mu.Unlock()
		_ = killProcessTree(mp.cmd)
		killed++
	}
	return killed
}

func (a *Agent) ProcStart(p protocol.ProcStartParams) (*protocol.ProcInfo, error) {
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

	cmd, _, err := a.shell.buildCommand(context.Background(), p.Shell, p.Command)
	if err != nil {
		return nil, invalidParamsErr(err.Error())
	}
	cmd.Dir = cwd
	cmd.Env = mergeEnv(p.Env)
	configureProcAttr(cmd)

	logs := newRingLog(defaultProcLogCapacity)
	cmd.Stdout = logs
	cmd.Stderr = logs

	if err := cmd.Start(); err != nil {
		return nil, internalErr(fmt.Sprintf("start background process: %v", err))
	}

	id := fmt.Sprintf("proc-%d", sc.procs.seq.Add(1))
	mp := &managedProc{
		info: protocol.ProcInfo{
			ID:        id,
			Scope:     sc.label,
			Command:   p.Command,
			Cwd:       cwd,
			PID:       cmd.Process.Pid,
			Status:    "running",
			StartedAt: time.Now(),
		},
		cmd:  cmd,
		logs: logs,
	}

	sc.procs.mu.Lock()
	sc.procs.procs[id] = mp
	sc.procs.mu.Unlock()

	go func() {
		waitErr := cmd.Wait()
		mp.mu.Lock()
		defer mp.mu.Unlock()
		mp.info.EndedAt = time.Now()
		if mp.info.Status == "running" {
			mp.info.Status = "exited"
		}
		if waitErr != nil {
			var exitErr *exec.ExitError
			if errors.As(waitErr, &exitErr) {
				mp.info.ExitCode = exitErr.ExitCode()
			} else {
				mp.info.ExitCode = -1
			}
		} else {
			mp.info.ExitCode = 0
		}
	}()

	snap := mp.snapshotInfo()
	return &snap, nil
}

func (a *Agent) ProcList(p protocol.ProcListParams) (*protocol.ProcListResult, error) {
	sc, rpcErr := a.resolveScope(p.ScopeParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	return &protocol.ProcListResult{Processes: sc.procs.list()}, nil
}

func (a *Agent) ProcStatus(p protocol.ProcStatusParams) (*protocol.ProcStatusResult, error) {
	if strings.TrimSpace(p.ID) == "" {
		return nil, invalidParamsErr("id is required")
	}
	sc, rpcErr := a.resolveScope(p.ScopeParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	return sc.procs.status(p.ID, p.TailLines)
}

func (a *Agent) ProcKill(p protocol.ProcKillParams) (*protocol.ProcKillResult, error) {
	if strings.TrimSpace(p.ID) == "" {
		return nil, invalidParamsErr("id is required")
	}
	sc, rpcErr := a.resolveScope(p.ScopeParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	return sc.procs.kill(p.ID)
}

// ShutdownAll terminates all still-running managed background processes across every project and session.
func (a *Agent) ShutdownAll() {
	a.mu.RLock()
	var managers []*procManager
	for _, proj := range a.projects {
		managers = append(managers, proj.procs)
	}
	for _, sess := range a.sessions {
		managers = append(managers, sess.procs)
	}
	a.mu.RUnlock()

	for _, pm := range managers {
		pm.shutdownAll()
	}
	if a.cua != nil {
		a.cua.Close()
	}
	if a.browser != nil {
		a.browser.close()
	}
	if a.mcpProxy != nil {
		a.mcpProxy.CloseAll()
	}
}
