package agent_test

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"remkit/internal/agent"
	"remkit/internal/client"
	"remkit/internal/protocol"
	"remkit/internal/security"
)

func setupTestEnv(t *testing.T, sandbox bool) (*agent.Agent, *client.Client, string) {
	t.Helper()
	root := t.TempDir()
	token := "test-secret-token-123456"

	ag, err := agent.New(agent.Config{
		Name:        "test-pc",
		Description: "unit test agent",
		Project:     root,
		Sandbox:     sandbox,
		Token:       token,
	})
	if err != nil {
		t.Fatalf("agent.New: %v", err)
	}
	t.Cleanup(ag.ShutdownAll)

	srv := httptest.NewServer(ag.Handler())
	t.Cleanup(srv.Close)

	cli, err := client.New(client.Options{
		Host:  srv.URL,
		Token: token,
	})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	return ag, cli, root
}

func TestAuthRejected(t *testing.T) {
	_, _, _ = setupTestEnv(t, true)
	root := t.TempDir()
	ag, err := agent.New(agent.Config{Project: root, Token: "correct-token"})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(ag.Handler())
	defer srv.Close()

	badCli, err := client.New(client.Options{Host: srv.URL, Token: "wrong-token"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := badCli.Ping(context.Background()); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected HTTP 401 for wrong token, got: %v", err)
	}
}

func TestFilesystemLifecycleAndSearch(t *testing.T) {
	_, cli, _ := setupTestEnv(t, true)
	ctx := context.Background()

	// Ping & SysInfo
	ping, err := cli.Ping(ctx)
	if err != nil || !ping.OK {
		t.Fatalf("Ping failed: %v", err)
	}
	info, err := cli.SysInfo(ctx)
	if err != nil || info.OS != runtime.GOOS {
		t.Fatalf("SysInfo failed: %v, got %+v", err, info)
	}

	// Write nested file
	wRes, err := cli.Write(ctx, protocol.WriteParams{
		Path:    "src/app.py",
		Content: "def greet(name):\n    return f'Hello, {name}!'\n\nprint(greet('world'))\n",
	})
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if wRes.BytesWritten == 0 {
		t.Fatalf("expected bytes written > 0")
	}

	// Read with line range
	rRes, err := cli.Read(ctx, protocol.ReadParams{
		Path:      "src/app.py",
		StartLine: 1,
		EndLine:   2,
	})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if rRes.TotalLines != 4 || rRes.StartLine != 1 || rRes.EndLine != 2 {
		t.Fatalf("unexpected read metadata: %+v", rRes)
	}
	if !strings.Contains(rRes.Content, "def greet") {
		t.Fatalf("unexpected content: %q", rRes.Content)
	}

	// Edit single target
	eRes, err := cli.Edit(ctx, protocol.EditParams{
		Path:    "src/app.py",
		OldText: "greet('world')",
		NewText: "greet('remote')",
	})
	if err != nil {
		t.Fatalf("Edit: %v", err)
	}
	if eRes.Replacements != 1 {
		t.Fatalf("expected 1 replacement, got %d", eRes.Replacements)
	}

	// Ambiguous edit should fail cleanly when replace_all=false
	_, err = cli.Write(ctx, protocol.WriteParams{
		Path:    "dup.txt",
		Content: "foo\nbar\nfoo\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.Edit(ctx, protocol.EditParams{
		Path:    "dup.txt",
		OldText: "foo",
		NewText: "baz",
	}); err == nil {
		t.Fatalf("expected conflict error on ambiguous edit")
	}
	eAll, err := cli.Edit(ctx, protocol.EditParams{
		Path:       "dup.txt",
		OldText:    "foo",
		NewText:    "baz",
		ReplaceAll: true,
	})
	if err != nil || eAll.Replacements != 2 {
		t.Fatalf("expected 2 replacements with replace_all, got %+v, err=%v", eAll, err)
	}

	// Glob
	gRes, err := cli.Glob(ctx, protocol.GlobParams{Pattern: "**/*.py"})
	if err != nil {
		t.Fatalf("Glob: %v", err)
	}
	if len(gRes.Matches) != 1 || gRes.Matches[0] != "src/app.py" {
		t.Fatalf("unexpected glob matches: %+v", gRes.Matches)
	}

	// Grep with context lines & include filter
	grepRes, err := cli.Grep(ctx, protocol.GrepParams{
		Pattern:      "remote",
		Include:      "*.py",
		ContextLines: 1,
	})
	if err != nil {
		t.Fatalf("Grep: %v", err)
	}
	if len(grepRes.Matches) != 1 || grepRes.Matches[0].Line != 4 {
		t.Fatalf("unexpected grep matches: %+v", grepRes.Matches)
	}

	// Ls recursive
	lsRes, err := cli.Ls(ctx, protocol.LsParams{Recursive: true})
	if err != nil {
		t.Fatalf("Ls: %v", err)
	}
	if len(lsRes.Entries) < 3 {
		t.Fatalf("expected at least 3 entries, got %d", len(lsRes.Entries))
	}

	// Mkdir, Mv, Stat, Rm
	if _, err := cli.Mkdir(ctx, protocol.MkdirParams{Path: "archive"}); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if _, err := cli.Mv(ctx, protocol.MvParams{Src: "dup.txt", Dst: "archive/dup.txt"}); err != nil {
		t.Fatalf("Mv: %v", err)
	}
	st, err := cli.Stat(ctx, protocol.StatParams{Path: "archive/dup.txt"})
	if err != nil || !st.Exists {
		t.Fatalf("Stat failed: %+v, err=%v", st, err)
	}
	if _, err := cli.Rm(ctx, protocol.RmParams{Path: "archive", Recursive: true}); err != nil {
		t.Fatalf("Rm: %v", err)
	}
	st2, err := cli.Stat(ctx, protocol.StatParams{Path: "archive"})
	if err != nil || st2.Exists {
		t.Fatalf("expected archive to be removed, got %+v", st2)
	}
}

func TestSandboxBlocksEscape(t *testing.T) {
	_, cli, _ := setupTestEnv(t, true)
	ctx := context.Background()

	if _, err := cli.Read(ctx, protocol.ReadParams{Path: "../outside.txt"}); err == nil {
		t.Fatalf("expected sandbox to reject ../ path traversal")
	}
	if _, err := cli.Write(ctx, protocol.WriteParams{Path: "../../evil.txt", Content: "no"}); err == nil {
		t.Fatalf("expected sandbox to reject write outside root")
	}
	if _, err := cli.Exec(ctx, protocol.ExecParams{Command: "echo hi", Cwd: ".."}); err == nil {
		t.Fatalf("expected sandbox to reject exec cwd outside root")
	}
}

func TestExecAndBackgroundProcess(t *testing.T) {
	_, cli, _ := setupTestEnv(t, true)
	ctx := context.Background()

	// Normal bash command (uses bundled bash.exe on Windows, /bin/bash on Linux!)
	info, err := cli.SysInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.BashPath != "" {
		// Test unified bash + UTF-8 + built-ins (works identically on Windows bash.exe and Linux bash!)
		bRes, err := cli.Bash(ctx, `echo "hello-$REMKIT_TEST-中文" && echo '{"ok":true}' | grep ok`, "", 30)
		if err != nil {
			t.Fatalf("Bash: %v", err)
		}
		if bRes.ExitCode != 0 || !strings.Contains(bRes.Stdout, "中文") {
			t.Fatalf("unexpected bash result: %+v", bRes)
		}
		// Test custom env with bash
		envRes, err := cli.Exec(ctx, protocol.ExecParams{
			Command: `echo "hello-$REMKIT_TEST"`,
			Shell:   "bash",
			Env:     map[string]string{"REMKIT_TEST": "world"},
		})
		if err != nil {
			t.Fatalf("Exec bash env: %v", err)
		}
		if envRes.ExitCode != 0 || !strings.Contains(envRes.Stdout, "hello-world") {
			t.Fatalf("unexpected bash env result: %+v", envRes)
		}
		// On Windows with baocode-dev/bash-exe, verify built-in jq/rg work out of the box!
		if runtime.GOOS == "windows" && info.BashBundled {
			jqRes, err := cli.Bash(ctx, `echo '{"tool":"remkit"}' | jq -r .tool`, "", 30)
			if err != nil {
				t.Fatalf("bundled bash.exe jq: %v", err)
			}
			if jqRes.ExitCode != 0 || strings.TrimSpace(jqRes.Stdout) != "remkit" {
				t.Fatalf("unexpected bundled jq output: %+v", jqRes)
			}
		}
		// On Windows, also verify explicit pwsh/cmd UTF-8 output (no GBK garbling).
		if runtime.GOOS == "windows" {
			if _, hasPwsh := info.Toolchains["pwsh"]; hasPwsh {
				pwRes, err := cli.Exec(ctx, protocol.ExecParams{
					Command: `Write-Output "PowerShell中文UTF-8正常"`,
					Shell:   "pwsh",
				})
				if err != nil || pwRes.ExitCode != 0 || !strings.Contains(pwRes.Stdout, "PowerShell中文UTF-8正常") {
					t.Fatalf("pwsh UTF-8 failed: %+v, err=%v", pwRes, err)
				}
			}
		}
	} else {
		cmdStr := "echo hello-$REMKIT_TEST"
		if runtime.GOOS == "windows" {
			cmdStr = "Write-Output \"hello-$env:REMKIT_TEST\""
		}
		res, err := cli.Exec(ctx, protocol.ExecParams{
			Command: cmdStr,
			Env:     map[string]string{"REMKIT_TEST": "world"},
		})
		if err != nil {
			t.Fatalf("Exec: %v", err)
		}
		if res.ExitCode != 0 || !strings.Contains(res.Stdout, "hello-world") {
			t.Fatalf("unexpected exec result: %+v", res)
		}
	}

	// Timeout command
	sleepCmd := "sleep 10"
	if info.DefaultShell == "pwsh" || info.DefaultShell == "powershell" {
		sleepCmd = "Start-Sleep -Seconds 10"
	}
	tRes, err := cli.Exec(ctx, protocol.ExecParams{
		Command:    sleepCmd,
		TimeoutSec: 1,
	})
	if err != nil {
		t.Fatalf("Exec timeout: %v", err)
	}
	if !tRes.TimedOut {
		t.Fatalf("expected timed_out=true, got %+v", tRes)
	}

	// Background process start, status/logs, list, kill
	bgCmd := "echo bg-started; sleep 30"
	if info.DefaultShell == "pwsh" || info.DefaultShell == "powershell" {
		bgCmd = "Write-Output 'bg-started'; Start-Sleep -Seconds 30"
	}
	pInfo, err := cli.ProcStart(ctx, protocol.ProcStartParams{Command: bgCmd})
	if err != nil {
		t.Fatalf("ProcStart: %v", err)
	}
	if pInfo.ID == "" || pInfo.PID <= 0 {
		t.Fatalf("invalid proc info: %+v", pInfo)
	}

	// Wait briefly for log output
	deadline := time.Now().Add(5 * time.Second)
	gotLog := false
	for time.Now().Before(deadline) {
		st, err := cli.ProcStatus(ctx, protocol.ProcStatusParams{ID: pInfo.ID})
		if err != nil {
			t.Fatalf("ProcStatus: %v", err)
		}
		if strings.Contains(st.Logs, "bg-started") {
			gotLog = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !gotLog {
		t.Fatalf("did not observe background process stdout log in time")
	}

	list, err := cli.ProcList(ctx)
	if err != nil || len(list.Processes) != 1 {
		t.Fatalf("unexpected ProcList: %+v, err=%v", list, err)
	}

	kRes, err := cli.ProcKill(ctx, protocol.ProcKillParams{ID: pInfo.ID})
	if err != nil || !kRes.Killed {
		t.Fatalf("ProcKill failed: %+v, err=%v", kRes, err)
	}
}

func TestTransferUploadAndDownload(t *testing.T) {
	_, cli, _ := setupTestEnv(t, true)
	ctx := context.Background()

	localDir := t.TempDir()
	srcLocal := filepath.Join(localDir, "payload.bin")
	payload := []byte{0x00, 0x01, 0x02, 'R', 'E', 'M', 'K', 'I', 'T', 0xff, 0xfe}
	if err := os.WriteFile(srcLocal, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	up, err := cli.UploadFile(ctx, srcLocal, "bin/payload.bin")
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	if up.Bytes != int64(len(payload)) {
		t.Fatalf("uploaded %d bytes, want %d", up.Bytes, len(payload))
	}

	// Binary detection on Read
	rRes, err := cli.Read(ctx, protocol.ReadParams{Path: "bin/payload.bin"})
	if err != nil {
		t.Fatalf("Read binary: %v", err)
	}
	if !rRes.IsBinary {
		t.Fatalf("expected IsBinary=true for binary payload")
	}

	dstLocal := filepath.Join(localDir, "downloaded.bin")
	down, err := cli.DownloadFile(ctx, "bin/payload.bin", dstLocal)
	if err != nil {
		t.Fatalf("DownloadFile: %v", err)
	}
	if down.SHA256 != up.SHA256 {
		t.Fatalf("SHA256 mismatch: upload=%s download=%s", up.SHA256, down.SHA256)
	}
}

func TestSelfSignedTLSFingerprintPinning(t *testing.T) {
	root := t.TempDir()
	token := "tls-token"
	ag, err := agent.New(agent.Config{Project: root, Token: token})
	if err != nil {
		t.Fatal(err)
	}

	cert, fp, err := security.GenerateSelfSignedCert(nil)
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewUnstartedServer(ag.Handler())
	srv.TLS = &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{cert},
	}
	srv.StartTLS()
	defer srv.Close()

	// Correct fingerprint succeeds
	goodCli, err := client.New(client.Options{
		Host:           srv.URL,
		Token:          token,
		TLSFingerprint: fp,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := goodCli.Ping(context.Background()); err != nil {
		t.Fatalf("expected pinned TLS connection to succeed, got: %v", err)
	}

	// Wrong fingerprint fails
	badCli, err := client.New(client.Options{
		Host:           srv.URL,
		Token:          token,
		TLSFingerprint: strings.Repeat("0", 64),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := badCli.Ping(context.Background()); err == nil {
		t.Fatalf("expected TLS fingerprint mismatch error")
	}
	_ = http.StatusOK
}
