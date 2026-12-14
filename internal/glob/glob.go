package glob

import (
	"path"
	"strings"
)

// Match matches a slash-separated path against a glob pattern supporting
// '*', '?', '[...]', and '**' (zero or more path segments).
func Match(pattern, name string) (bool, error) {
	pattern = strings.TrimPrefix(path.Clean(strings.ReplaceAll(pattern, "\\", "/")), "./")
	name = strings.TrimPrefix(path.Clean(strings.ReplaceAll(name, "\\", "/")), "./")

	// Validate segments first so syntax errors are reported.
	patSegs := splitSegments(pattern)
	for _, seg := range patSegs {
		if seg == "**" {
			continue
		}
		if _, err := path.Match(seg, ""); err != nil {
			return false, err
		}
	}

	nameSegs := splitSegments(name)
	return matchSegments(patSegs, nameSegs), nil
}

func splitSegments(p string) []string {
	if p == "" || p == "." {
		return nil
	}
	return strings.Split(p, "/")
}

func matchSegments(pat, name []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			// Collapse consecutive "**" segments
			for len(pat) > 1 && pat[1] == "**" {
				pat = pat[1:]
			}
			// Trailing "**" matches everything remaining
			if len(pat) == 1 {
				return true
			}
			// Try matching remaining pattern at every possible offset in name
			for i := 0; i <= len(name); i++ {
				if matchSegments(pat[1:], name[i:]) {
					return true
				}
			}
			return false
		}
		if len(name) == 0 {
			return false
		}
		ok, err := path.Match(pat[0], name[0])
		if err != nil || !ok {
			return false
		}
		pat = pat[1:]
		name = name[1:]
	}
	return len(name) == 0
}
