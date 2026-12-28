package agent

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"remkit/internal/protocol"
)

type sessionEntry struct {
	mu          sync.Mutex
	info        protocol.SessionInfo
	projectPath string
	sandbox     bool
	procs       *procManager
}

func (s *sessionEntry) snapshot() protocol.SessionInfo {
	s.mu.Lock()
	info := s.info
	s.mu.Unlock()
	info.ProcCount = s.procs.runningCount()
	return info
}

type execScope struct {
	label string // e.g. "sess-1" or "project:my-app"
	paths *PathResolver
	procs *procManager
}

// resolveScope resolves an incoming operation's session_id or project into an isolated execScope.
func (a *Agent) resolveScope(scope protocol.ScopeParams) (*execScope, *protocol.RPCError) {
	if sid := strings.TrimSpace(scope.SessionID); sid != "" {
		a.mu.RLock()
		sess, ok := a.sessions[sid]
		enabled := ok && a.isProjectEnabledLocked(sess.info.Project)
		a.mu.RUnlock()
		if !ok || !enabled {
			return nil, notFoundErr(fmt.Sprintf("session %q not found", sid))
		}
		sess.mu.Lock()
		sess.info.LastUsed = time.Now()
		cwd := sess.info.Cwd
		projPath := sess.projectPath
		sandbox := sess.sandbox
		sess.mu.Unlock()

		resolver, err := NewPathResolverWithCwd(projPath, cwd, sandbox)
		if err != nil {
			return nil, internalErr(err.Error())
		}
		return &execScope{
			label: sid,
			paths: resolver,
			procs: sess.procs,
		}, nil
	}

	a.mu.RLock()
	defer a.mu.RUnlock()

	projName := strings.TrimSpace(scope.Project)
	if projName == "" {
		projName = a.defaultProject
		if projName == "" {
			return nil, notFoundErr("no enabled project available")
		}
		entry, ok := a.projects[projName]
		if !ok || entry.cfg.Disabled {
			return nil, notFoundErr("no enabled project available")
		}
		return &execScope{
			label: "project:" + projName,
			paths: entry.paths,
			procs: entry.procs,
		}, nil
	}
	entry, ok := a.projects[projName]
	if !ok || entry.cfg.Disabled {
		return nil, notFoundErr(fmt.Sprintf("project %q not found", projName))
	}
	return &execScope{
		label: "project:" + projName,
		paths: entry.paths,
		procs: entry.procs,
	}, nil
}

func (a *Agent) SessionCreate(p protocol.SessionCreateParams) (*protocol.SessionInfo, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	projName := strings.TrimSpace(p.Project)
	if projName == "" {
		projName = a.defaultProject
		if projName == "" {
			return nil, notFoundErr("no enabled project available")
		}
		entry, ok := a.projects[projName]
		if !ok || entry.cfg.Disabled {
			return nil, notFoundErr("no enabled project available")
		}
		return a.createSessionLocked(entry, p.Label), nil
	}
	entry, ok := a.projects[projName]
	if !ok || entry.cfg.Disabled {
		return nil, notFoundErr(fmt.Sprintf("project %q not found", projName))
	}
	return a.createSessionLocked(entry, p.Label), nil
}

func (a *Agent) createSessionLocked(entry *projectEntry, label string) *protocol.SessionInfo {
	now := time.Now()
	id := fmt.Sprintf("sess-%d", a.sessionSeq.Add(1))
	se := &sessionEntry{
		info: protocol.SessionInfo{
			ID:        id,
			Project:   entry.cfg.Name,
			Path:      entry.cfg.Path,
			Cwd:       entry.cfg.Path,
			Sandbox:   entry.cfg.Sandbox,
			Label:     strings.TrimSpace(label),
			CreatedAt: now,
			LastUsed:  now,
		},
		projectPath: entry.cfg.Path,
		sandbox:     entry.cfg.Sandbox,
		procs:       newProcManager(),
	}
	a.sessions[id] = se
	snap := se.snapshot()
	return &snap
}

// SessionList returns active sessions belonging to enabled projects (for remkit clients).
func (a *Agent) SessionList() *protocol.SessionListResult {
	return a.sessionList(false)
}

// AdminSessionList returns all active sessions regardless of project enabled state (for Web Console).
func (a *Agent) AdminSessionList() *protocol.SessionListResult {
	return a.sessionList(true)
}

func (a *Agent) sessionList(includeDisabled bool) *protocol.SessionListResult {
	a.mu.RLock()
	list := make([]protocol.SessionInfo, 0, len(a.sessions))
	for _, se := range a.sessions {
		if !includeDisabled && !a.isProjectEnabledLocked(se.info.Project) {
			continue
		}
		list = append(list, se.snapshot())
	}
	a.mu.RUnlock()

	sort.Slice(list, func(i, j int) bool {
		return list[i].CreatedAt.Before(list[j].CreatedAt)
	})
	return &protocol.SessionListResult{Sessions: list}
}

func (a *Agent) SessionGet(p protocol.SessionIDParams) (*protocol.SessionInfo, error) {
	id := strings.TrimSpace(p.ID)
	if id == "" {
		return nil, invalidParamsErr("id is required")
	}
	a.mu.RLock()
	se, ok := a.sessions[id]
	enabled := ok && a.isProjectEnabledLocked(se.info.Project)
	a.mu.RUnlock()
	if !ok || !enabled {
		return nil, notFoundErr(fmt.Sprintf("session %q not found", id))
	}
	snap := se.snapshot()
	return &snap, nil
}

func (a *Agent) SessionChdir(p protocol.SessionChdirParams) (*protocol.SessionInfo, error) {
	id := strings.TrimSpace(p.ID)
	if id == "" {
		return nil, invalidParamsErr("id is required")
	}
	a.mu.RLock()
	se, ok := a.sessions[id]
	enabled := ok && a.isProjectEnabledLocked(se.info.Project)
	a.mu.RUnlock()
	if !ok || !enabled {
		return nil, notFoundErr(fmt.Sprintf("session %q not found", id))
	}

	se.mu.Lock()
	defer se.mu.Unlock()

	resolver, err := NewPathResolverWithCwd(se.projectPath, se.info.Cwd, se.sandbox)
	if err != nil {
		return nil, internalErr(err.Error())
	}
	target, err := resolver.Resolve(p.Path)
	if err != nil {
		return nil, forbiddenErr(err)
	}
	info, err := os.Stat(target)
	if err != nil {
		return nil, mapOSErr(err)
	}
	if !info.IsDir() {
		return nil, invalidParamsErr("target path is not a directory")
	}

	se.info.Cwd = target
	se.info.LastUsed = time.Now()
	out := se.info
	out.ProcCount = se.procs.runningCount()
	return &out, nil
}

func (a *Agent) SessionClose(p protocol.SessionIDParams) (*protocol.SessionCloseResult, error) {
	id := strings.TrimSpace(p.ID)
	if id == "" {
		return nil, invalidParamsErr("id is required")
	}

	a.mu.Lock()
	se, ok := a.sessions[id]
	if ok {
		delete(a.sessions, id)
	}
	a.mu.Unlock()

	if !ok {
		return nil, notFoundErr(fmt.Sprintf("session %q not found", id))
	}
	killed := se.procs.shutdownAll()
	return &protocol.SessionCloseResult{
		ID:          id,
		Closed:      true,
		KilledProcs: killed,
	}, nil
}

// AllProcesses returns all managed processes across every project and session (for admin Web UI).
func (a *Agent) AllProcesses() []protocol.ProcInfo {
	a.mu.RLock()
	var managers []*procManager
	for _, proj := range a.projects {
		managers = append(managers, proj.procs)
	}
	for _, sess := range a.sessions {
		managers = append(managers, sess.procs)
	}
	a.mu.RUnlock()

	var all []protocol.ProcInfo
	for _, pm := range managers {
		all = append(all, pm.list()...)
	}
	sort.Slice(all, func(i, j int) bool {
		return all[i].StartedAt.After(all[j].StartedAt)
	})
	return all
}

func (a *Agent) findProcManagerByScope(scope string) (*procManager, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if strings.HasPrefix(scope, "project:") {
		projName := strings.TrimPrefix(scope, "project:")
		if entry, ok := a.projects[projName]; ok {
			return entry.procs, true
		}
		return nil, false
	}
	if sess, ok := a.sessions[scope]; ok {
		return sess.procs, true
	}
	return nil, false
}
