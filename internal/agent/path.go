package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// PathResolver resolves relative paths against Cwd (defaulting to Project)
// and optionally enforces sandbox containment against Project.
type PathResolver struct {
	Project string
	Cwd     string
	Sandbox bool
}

// NewPathResolver normalizes and validates the project directory.
func NewPathResolver(project string, sandbox bool) (*PathResolver, error) {
	return NewPathResolverWithCwd(project, "", sandbox)
}

// NewPathResolverWithCwd creates a PathResolver where relative paths resolve against cwd
// while sandbox containment is enforced strictly against project.
func NewPathResolverWithCwd(project, cwd string, sandbox bool) (*PathResolver, error) {
	if project == "" {
		var err error
		project, err = os.Getwd()
		if err != nil {
			return nil, fmt.Errorf("get working directory: %w", err)
		}
	}
	absProject, err := filepath.Abs(normalizeOSPath(project))
	if err != nil {
		return nil, fmt.Errorf("resolve project path: %w", err)
	}
	if realProject, err := filepath.EvalSymlinks(absProject); err == nil {
		absProject = realProject
	}

	absCwd := absProject
	if strings.TrimSpace(cwd) != "" {
		c, err := filepath.Abs(normalizeOSPath(cwd))
		if err != nil {
			return nil, fmt.Errorf("resolve cwd path: %w", err)
		}
		if realCwd, err := filepath.EvalSymlinks(c); err == nil {
			c = realCwd
		}
		if sandbox && !isWithin(absProject, c) {
			return nil, fmt.Errorf("cwd %q escapes sandbox project directory %q", cwd, absProject)
		}
		absCwd = c
	}

	return &PathResolver{
		Project: absProject,
		Cwd:     absCwd,
		Sandbox: sandbox,
	}, nil
}

// Resolve converts an input path (empty, relative, or absolute) into an absolute cleaned path.
// On Windows, MSYS/WSL drive paths (/c/foo, /mnt/c/foo) are normalized before containment checks.
// When Sandbox is true, any path escaping Project (including via symlinks) returns an error.
func (r *PathResolver) Resolve(input string) (string, error) {
	p := normalizeOSPath(input)
	baseCwd := r.Cwd
	if baseCwd == "" {
		baseCwd = r.Project
	}
	if p == "" {
		return baseCwd, nil
	}

	var candidate string
	if filepath.IsAbs(p) {
		candidate = filepath.Clean(p)
	} else {
		candidate = filepath.Clean(filepath.Join(baseCwd, p))
	}

	if !r.Sandbox {
		return candidate, nil
	}

	// Check lexical containment first.
	if !isWithin(r.Project, candidate) {
		return "", fmt.Errorf("path %q escapes sandbox project directory %q", input, r.Project)
	}

	// Resolve symlinks for the deepest existing ancestor to block symlink escapes.
	resolved, err := resolveDeepestSymlinks(candidate)
	if err != nil {
		return "", err
	}
	if !isWithin(r.Project, resolved) {
		return "", fmt.Errorf("resolved path %q escapes sandbox project directory %q", input, r.Project)
	}
	return candidate, nil
}

func isWithin(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

func resolveDeepestSymlinks(target string) (string, error) {
	cur := target
	var suffix []string
	for {
		realPath, err := filepath.EvalSymlinks(cur)
		if err == nil {
			parts := append([]string{realPath}, suffix...)
			return filepath.Join(parts...), nil
		}
		if !os.IsNotExist(err) {
			return target, nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return target, nil
		}
		suffix = append([]string{filepath.Base(cur)}, suffix...)
		cur = parent
	}
}
