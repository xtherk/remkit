package glob

import "testing"

func TestMatch(t *testing.T) {
	cases := []struct {
		pattern string
		name    string
		want    bool
	}{
		{"*.go", "main.go", true},
		{"*.go", "dir/main.go", false},
		{"**/*.go", "main.go", true},
		{"**/*.go", "a/b/c/main.go", true},
		{"src/**/*.ts", "src/index.ts", true},
		{"src/**/*.ts", "src/a/b/app.ts", true},
		{"src/**/*.ts", "lib/app.ts", false},
		{"a/**/z", "a/z", true},
		{"a/**/z", "a/b/c/z", true},
		{"a/b/*", `a\b\file.txt`, true},
		{"docs/**", "docs/guide/intro.md", true},
	}

	for _, tc := range cases {
		got, err := Match(tc.pattern, tc.name)
		if err != nil {
			t.Fatalf("Match(%q, %q) unexpected error: %v", tc.pattern, tc.name, err)
		}
		if got != tc.want {
			t.Errorf("Match(%q, %q) = %v, want %v", tc.pattern, tc.name, got, tc.want)
		}
	}

	if _, err := Match("[invalid", "a"); err == nil {
		t.Errorf("expected syntax error for malformed glob pattern")
	}
}
