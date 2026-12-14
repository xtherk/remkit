//go:build windows

package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"remkit/internal/protocol"
)

func TestWindowsCmdQuotingAndSpacesPath(t *testing.T) {
	root := t.TempDir()
	a, err := New(Config{
		Project: root,
		Token:   "test-token",
	})
	if err != nil {
		t.Fatalf("New agent: %v", err)
	}

	ctx := context.Background()

	// 1. Quotes must not be escaped as \"
	res, err := a.Exec(ctx, protocol.ExecParams{
		Shell:   "cmd",
		Command: `echo "hello world"`,
	})
	if err != nil {
		t.Fatalf("exec echo: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("expected exit 0, got %d (stderr=%q)", res.ExitCode, res.Stderr)
	}
	got := strings.TrimSpace(res.Stdout)
	if got != `"hello world"` {
		t.Fatalf("expected verbatim %q, got %q", `"hello world"`, got)
	}

	// 2. Calling a .bat file in a directory containing spaces (e.g. vcvars64.bat)
	spacedDir := filepath.Join(root, "Program Files", "Mock VS 2022", "Build")
	if err := os.MkdirAll(spacedDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	batPath := filepath.Join(spacedDir, "vcvars64.bat")
	batContent := "@echo off\r\nset MOCK_VC_ENV=v143_ready\r\necho 中文环境初始化成功\r\n"
	if err := os.WriteFile(batPath, []byte(batContent), 0o644); err != nil {
		t.Fatalf("write bat: %v", err)
	}

	res2, err := a.Exec(ctx, protocol.ExecParams{
		Shell:   "cmd",
		Command: fmt.Sprintf(`call "%s" && set MOCK_VC_ENV`, batPath),
	})
	if err != nil {
		t.Fatalf("exec call bat: %v", err)
	}
	if res2.ExitCode != 0 {
		t.Fatalf("expected exit 0 calling bat with spaces, got %d (stdout=%q, stderr=%q)", res2.ExitCode, res2.Stdout, res2.Stderr)
	}
	if !strings.Contains(res2.Stdout, "中文环境初始化成功") {
		t.Fatalf("expected UTF-8 Chinese output, got %q", res2.Stdout)
	}
	if !strings.Contains(res2.Stdout, "MOCK_VC_ENV=v143_ready") {
		t.Fatalf("expected env var set by bat, got %q", res2.Stdout)
	}

	// 3. Exit code propagation through cmd wrapper
	res3, err := a.Exec(ctx, protocol.ExecParams{
		Shell:   "cmd",
		Command: `exit /b 7`,
	})
	if err != nil {
		t.Fatalf("exec exit code: %v", err)
	}
	if res3.ExitCode != 7 {
		t.Fatalf("expected exit code 7, got %d", res3.ExitCode)
	}
}
