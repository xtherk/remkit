package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"remkit/internal/protocol"
)

var validProjectNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

type projectEntry struct {
	cfg   protocol.ProjectConfig
	paths *PathResolver
	procs *procManager
}

func validateProjectName(name string) error {
	n := strings.TrimSpace(name)
	if !validProjectNameRe.MatchString(n) {
		return fmt.Errorf("invalid project name %q (must match ^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$)", name)
	}
	return nil
}

func validateProjectDir(rawPath string) (string, error) {
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return "", fmt.Errorf("project path is required")
	}
	norm := normalizeOSPath(p)
	abs, err := filepath.Abs(norm)
	if err != nil {
		return "", fmt.Errorf("resolve project path %q: %w", rawPath, err)
	}
	if realPath, err := filepath.EvalSymlinks(abs); err == nil {
		abs = realPath
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("project path %q: %w", rawPath, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("project path %q is not a directory", rawPath)
	}
	return abs, nil
}

func (a *Agent) initProjects(cfg Config) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.projects = make(map[string]*projectEntry)

	for _, pc := range cfg.Projects {
		name := strings.TrimSpace(pc.Name)
		if name == "" {
			continue
		}
		if err := validateProjectName(name); err != nil {
			return err
		}
		abs, err := validateProjectDir(pc.Path)
		if err != nil {
			return err
		}
		res, err := NewPathResolver(abs, pc.Sandbox)
		if err != nil {
			return err
		}
		pc.Name = name
		pc.Path = res.Project
		pc.Description = strings.TrimSpace(pc.Description)
		a.projects[name] = &projectEntry{
			cfg:   pc,
			paths: res,
			procs: newProcManager(),
		}
		if a.defaultProject == "" {
			a.defaultProject = name
		}
	}

	// Ensure --project (or cwd when no projects exist) is registered.
	if len(a.projects) == 0 || strings.TrimSpace(cfg.Project) != "" {
		res, err := NewPathResolver(cfg.Project, cfg.Sandbox)
		if err != nil {
			return err
		}
		// Check if an existing project already matches this exact directory.
		matchedName := ""
		for name, entry := range a.projects {
			if sameCleanPath(entry.cfg.Path, res.Project) {
				matchedName = name
				break
			}
		}
		if matchedName != "" {
			if strings.TrimSpace(cfg.DefaultProject) == "" {
				a.defaultProject = matchedName
			}
		} else {
			name := "default"
			if _, taken := a.projects[name]; taken {
				base := sanitizeProjectName(filepath.Base(res.Project))
				if base == "" {
					base = "project"
				}
				name = base
				for i := 2; ; i++ {
					if _, exists := a.projects[name]; !exists {
						break
					}
					name = fmt.Sprintf("%s-%d", base, i)
				}
			}
			a.projects[name] = &projectEntry{
				cfg: protocol.ProjectConfig{
					Name:    name,
					Path:    res.Project,
					Sandbox: cfg.Sandbox,
				},
				paths: res,
				procs: newProcManager(),
			}
			if strings.TrimSpace(cfg.DefaultProject) == "" {
				a.defaultProject = name
			}
		}
	}

	if def := strings.TrimSpace(cfg.DefaultProject); def != "" {
		if entry, ok := a.projects[def]; ok && !entry.cfg.Disabled {
			a.defaultProject = def
		}
	}
	a.ensureValidDefaultProjectLocked()
	return nil
}

func (a *Agent) isProjectEnabledLocked(name string) bool {
	entry, ok := a.projects[name]
	return ok && !entry.cfg.Disabled
}

func (a *Agent) ensureValidDefaultProjectLocked() {
	if a.defaultProject != "" && a.isProjectEnabledLocked(a.defaultProject) {
		return
	}
	names := make([]string, 0, len(a.projects))
	for name, entry := range a.projects {
		if !entry.cfg.Disabled {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	if len(names) > 0 {
		a.defaultProject = names[0]
	} else {
		a.defaultProject = ""
	}
}

func sameCleanPath(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

func sanitizeProjectName(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-._")
	if len(out) > 48 {
		out = out[:48]
	}
	return out
}

func (a *Agent) snapshotProjectsLocked(includeDisabled bool) (string, []protocol.ProjectConfig) {
	def := a.defaultProject
	if !a.isProjectEnabledLocked(def) {
		def = ""
	}
	list := make([]protocol.ProjectConfig, 0, len(a.projects))
	for _, entry := range a.projects {
		if !includeDisabled && entry.cfg.Disabled {
			continue
		}
		c := entry.cfg
		c.IsDefault = (!c.Disabled && c.Name == def)
		list = append(list, c)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].IsDefault != list[j].IsDefault {
			return list[i].IsDefault
		}
		if list[i].Disabled != list[j].Disabled {
			return !list[i].Disabled
		}
		return list[i].Name < list[j].Name
	})
	return def, list
}

func (a *Agent) persistProjectsLocked() error {
	if a.configPath == "" {
		return nil
	}
	fc, _, err := LoadFileConfig(a.configPath, false)
	if err != nil {
		return err
	}
	def, list := a.snapshotProjectsLocked(true)
	clean := make([]protocol.ProjectConfig, 0, len(list))
	for _, p := range list {
		p.IsDefault = false
		clean = append(clean, p)
	}
	fc.DefaultProject = def
	fc.Projects = clean
	if entry, ok := a.projects[def]; ok && !entry.cfg.Disabled {
		fc.Project = entry.cfg.Path
	} else {
		fc.Project = ""
	}
	return SaveFileConfig(a.configPath, fc)
}

// ProjectList returns enabled projects visible to remkit clients.
func (a *Agent) ProjectList() *protocol.ProjectListResult {
	a.mu.RLock()
	def, list := a.snapshotProjectsLocked(false)
	a.mu.RUnlock()
	return &protocol.ProjectListResult{
		Default:  def,
		Projects: list,
	}
}

// AdminProjectList returns all registered projects (including disabled ones) for Web Console management.
func (a *Agent) AdminProjectList() *protocol.ProjectListResult {
	a.mu.RLock()
	def, list := a.snapshotProjectsLocked(true)
	a.mu.RUnlock()
	return &protocol.ProjectListResult{
		Default:  def,
		Projects: list,
	}
}

func (a *Agent) ProjectAdd(p protocol.ProjectAddParams) (*protocol.ProjectConfig, error) {
	return a.projectAdd(p, false)
}

func (a *Agent) AdminProjectAdd(p protocol.ProjectAddParams) (*protocol.ProjectConfig, error) {
	return a.projectAdd(p, true)
}

func (a *Agent) projectAdd(p protocol.ProjectAddParams, isAdmin bool) (*protocol.ProjectConfig, error) {
	name := strings.TrimSpace(p.Name)
	if err := validateProjectName(name); err != nil {
		return nil, invalidParamsErr(err.Error())
	}
	abs, err := validateProjectDir(p.Path)
	if err != nil {
		return nil, invalidParamsErr(err.Error())
	}
	disabled := false
	if isAdmin {
		disabled = p.Disabled
	}
	if disabled && p.SetDefault {
		return nil, invalidParamsErr("cannot set a disabled project as default")
	}
	res, err := NewPathResolver(abs, p.Sandbox)
	if err != nil {
		return nil, internalErr(err.Error())
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if _, exists := a.projects[name]; exists {
		return nil, conflictErr(fmt.Sprintf("project %q already exists", name))
	}
	cfg := protocol.ProjectConfig{
		Name:        name,
		Path:        res.Project,
		Sandbox:     p.Sandbox,
		Description: strings.TrimSpace(p.Description),
		Disabled:    disabled,
	}
	a.projects[name] = &projectEntry{
		cfg:   cfg,
		paths: res,
		procs: newProcManager(),
	}
	if !disabled && (p.SetDefault || a.defaultProject == "") {
		a.defaultProject = name
	}
	a.ensureValidDefaultProjectLocked()
	if err := a.persistProjectsLocked(); err != nil {
		return nil, internalErr(fmt.Sprintf("persist config: %v", err))
	}
	cfg.IsDefault = (!cfg.Disabled && a.defaultProject == name)
	return &cfg, nil
}

func (a *Agent) ProjectUpdate(p protocol.ProjectUpdateParams) (*protocol.ProjectConfig, error) {
	return a.projectUpdate(p, false)
}

func (a *Agent) AdminProjectUpdate(p protocol.ProjectUpdateParams) (*protocol.ProjectConfig, error) {
	return a.projectUpdate(p, true)
}

func (a *Agent) projectUpdate(p protocol.ProjectUpdateParams, isAdmin bool) (*protocol.ProjectConfig, error) {
	name := strings.TrimSpace(p.Name)
	if name == "" {
		return nil, invalidParamsErr("name is required")
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	entry, ok := a.projects[name]
	if !ok || (!isAdmin && entry.cfg.Disabled) {
		return nil, notFoundErr(fmt.Sprintf("project %q not found", name))
	}
	newPath := entry.cfg.Path
	if p.Path != nil {
		abs, err := validateProjectDir(*p.Path)
		if err != nil {
			return nil, invalidParamsErr(err.Error())
		}
		newPath = abs
	}
	newSandbox := entry.cfg.Sandbox
	if p.Sandbox != nil {
		newSandbox = *p.Sandbox
	}
	newDesc := entry.cfg.Description
	if p.Description != nil {
		newDesc = strings.TrimSpace(*p.Description)
	}
	newDisabled := entry.cfg.Disabled
	if isAdmin && p.Disabled != nil {
		newDisabled = *p.Disabled
	}
	if newDisabled && p.SetDefault {
		return nil, invalidParamsErr("cannot set a disabled project as default")
	}

	res, err := NewPathResolver(newPath, newSandbox)
	if err != nil {
		return nil, internalErr(err.Error())
	}
	entry.cfg.Path = res.Project
	entry.cfg.Sandbox = newSandbox
	entry.cfg.Description = newDesc
	entry.cfg.Disabled = newDisabled
	entry.paths = res

	if !newDisabled && p.SetDefault {
		a.defaultProject = name
	}
	a.ensureValidDefaultProjectLocked()
	if err := a.persistProjectsLocked(); err != nil {
		return nil, internalErr(fmt.Sprintf("persist config: %v", err))
	}
	out := entry.cfg
	out.IsDefault = (!out.Disabled && a.defaultProject == name)
	return &out, nil
}

func (a *Agent) ProjectRemove(p protocol.ProjectNameParams) (*protocol.ProjectListResult, error) {
	return a.projectRemove(p, false)
}

func (a *Agent) AdminProjectRemove(p protocol.ProjectNameParams) (*protocol.ProjectListResult, error) {
	return a.projectRemove(p, true)
}

func (a *Agent) projectRemove(p protocol.ProjectNameParams, isAdmin bool) (*protocol.ProjectListResult, error) {
	name := strings.TrimSpace(p.Name)
	if name == "" {
		return nil, invalidParamsErr("name is required")
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	entry, ok := a.projects[name]
	if !ok || (!isAdmin && entry.cfg.Disabled) {
		return nil, notFoundErr(fmt.Sprintf("project %q not found", name))
	}
	if len(a.projects) <= 1 {
		return nil, conflictErr("cannot remove the last remaining project")
	}

	// Terminate any project-scoped background processes.
	entry.procs.shutdownAll()
	delete(a.projects, name)

	if a.defaultProject == name {
		a.defaultProject = ""
	}
	a.ensureValidDefaultProjectLocked()
	if err := a.persistProjectsLocked(); err != nil {
		return nil, internalErr(fmt.Sprintf("persist config: %v", err))
	}
	def, list := a.snapshotProjectsLocked(isAdmin)
	return &protocol.ProjectListResult{Default: def, Projects: list}, nil
}

func (a *Agent) ProjectSetDefault(p protocol.ProjectNameParams) (*protocol.ProjectListResult, error) {
	return a.projectSetDefault(p, false)
}

func (a *Agent) AdminProjectSetDefault(p protocol.ProjectNameParams) (*protocol.ProjectListResult, error) {
	return a.projectSetDefault(p, true)
}

func (a *Agent) projectSetDefault(p protocol.ProjectNameParams, isAdmin bool) (*protocol.ProjectListResult, error) {
	name := strings.TrimSpace(p.Name)
	if name == "" {
		return nil, invalidParamsErr("name is required")
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	entry, ok := a.projects[name]
	if !ok || (!isAdmin && entry.cfg.Disabled) {
		return nil, notFoundErr(fmt.Sprintf("project %q not found", name))
	}
	if entry.cfg.Disabled {
		return nil, invalidParamsErr(fmt.Sprintf("project %q is disabled; enable it before setting as default", name))
	}
	a.defaultProject = name
	if err := a.persistProjectsLocked(); err != nil {
		return nil, internalErr(fmt.Sprintf("persist config: %v", err))
	}
	def, list := a.snapshotProjectsLocked(isAdmin)
	return &protocol.ProjectListResult{Default: def, Projects: list}, nil
}
