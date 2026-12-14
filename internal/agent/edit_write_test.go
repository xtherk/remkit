package agent_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"remkit/internal/protocol"
)

func TestEditPreservesCRLFAndUTF8BOM(t *testing.T) {
	_, cli, root := setupTestEnv(t, true)
	ctx := context.Background()

	// Seed a Windows file with UTF-8 BOM + CRLF + Chinese text
	bom := []byte{0xEF, 0xBB, 0xBF}
	orig := append(bom, []byte("第一行: alpha\r\n第二行: beta\r\n第三行: gamma\r\n")...)
	p := filepath.Join(root, "win_bom.txt")
	if err := os.WriteFile(p, orig, 0o644); err != nil {
		t.Fatal(err)
	}

	rRes, err := cli.Read(ctx, protocol.ReadParams{Path: "win_bom.txt"})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if !rRes.HasBOM || rRes.LineEnding != "crlf" || rRes.Encoding != "utf-8" || rRes.SHA256 == "" {
		t.Fatalf("unexpected Read metadata: %+v", rRes)
	}

	// Edit using LF-only old_text/new_text against a CRLF+BOM file
	eRes, err := cli.Edit(ctx, protocol.EditParams{
		Path:           "win_bom.txt",
		OldText:        "第一行: alpha\n第二行: beta",
		NewText:        "第一行: ALPHA\n第二行: BETA",
		ExpectedSHA256: rRes.SHA256,
	})
	if err != nil {
		t.Fatalf("Edit: %v", err)
	}
	if eRes.Replacements != 1 {
		t.Fatalf("expected 1 replacement, got %d", eRes.Replacements)
	}
	if !strings.Contains(eRes.Diff, "-第一行: alpha") || !strings.Contains(eRes.Diff, "+第一行: ALPHA") {
		t.Fatalf("unexpected diff:\n%s", eRes.Diff)
	}

	rawAfter, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(rawAfter, bom) {
		t.Fatalf("UTF-8 BOM was lost after Edit")
	}
	wantBody := "第一行: ALPHA\r\n第二行: BETA\r\n第三行: gamma\r\n"
	if string(rawAfter[len(bom):]) != wantBody {
		t.Fatalf("CRLF or body corrupted: got %q, want %q", string(rawAfter[len(bom):]), wantBody)
	}
}

func TestEditBatchAtomicSwapAndOverlapRejection(t *testing.T) {
	_, cli, root := setupTestEnv(t, true)
	ctx := context.Background()

	_, err := cli.Write(ctx, protocol.WriteParams{
		Path:    "swap.go",
		Content: "a := foo\nb := bar\n",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Simultaneous batch swap: foo -> bar AND bar -> foo must NOT cross-contaminate!
	eRes, err := cli.Edit(ctx, protocol.EditParams{
		Path: "swap.go",
		Edits: []protocol.EditItem{
			{OldText: "foo", NewText: "bar"},
			{OldText: "bar", NewText: "foo"},
		},
	})
	if err != nil {
		t.Fatalf("batch swap Edit failed: %v", err)
	}
	if eRes.Replacements != 2 {
		t.Fatalf("expected 2 replacements, got %d", eRes.Replacements)
	}
	got, err := os.ReadFile(filepath.Join(root, "swap.go"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "a := bar\nb := foo\n" {
		t.Fatalf("batch swap corrupted content: got %q", string(got))
	}

	// Overlapping edits must fail atomically without modifying disk
	_, err = cli.Edit(ctx, protocol.EditParams{
		Path: "swap.go",
		Edits: []protocol.EditItem{
			{OldText: "a := bar", NewText: "a := 1"},
			{OldText: "bar\nb", NewText: "2\nb"},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "overlaps") {
		t.Fatalf("expected overlap error, got: %v", err)
	}
	gotAfterErr, _ := os.ReadFile(filepath.Join(root, "swap.go"))
	if string(gotAfterErr) != "a := bar\nb := foo\n" {
		t.Fatalf("file was mutated despite overlap error")
	}
}

func TestEditDryRunLockingHintsAndWriteSafety(t *testing.T) {
	_, cli, root := setupTestEnv(t, true)
	ctx := context.Background()

	// Write with create_only=true
	w1, err := cli.Write(ctx, protocol.WriteParams{
		Path:       "guard.txt",
		Content:    "line 1\n    indented_target()\nline 3\n",
		CreateOnly: true,
	})
	if err != nil || !w1.Created || w1.SHA256 == "" {
		t.Fatalf("CreateOnly write failed: %+v, err=%v", w1, err)
	}
	// Second create_only must fail
	if _, err := cli.Write(ctx, protocol.WriteParams{
		Path:       "guard.txt",
		Content:    "overwrite",
		CreateOnly: true,
	}); err == nil {
		t.Fatalf("expected conflict on second create_only write")
	}

	// Wrong expected_sha256 on Write must fail
	if _, err := cli.Write(ctx, protocol.WriteParams{
		Path:           "guard.txt",
		Content:        "overwrite",
		ExpectedSHA256: "0000000000000000000000000000000000000000000000000000000000000000",
	}); err == nil {
		t.Fatalf("expected conflict on stale expected_sha256 in Write")
	}

	// Mismatch hint when indentation differs (tab vs 4 spaces)
	_, err = cli.Edit(ctx, protocol.EditParams{
		Path:    "guard.txt",
		OldText: "\tindented_target()", // tab instead of 4 spaces -> not found, should hint line 2
		NewText: "changed()",
	})
	if err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("expected mismatch hint pointing to line 2, got: %v", err)
	}

	// DryRun must NOT modify file on disk
	dry, err := cli.Edit(ctx, protocol.EditParams{
		Path:    "guard.txt",
		OldText: "line 1",
		NewText: "LINE ONE",
		DryRun:  true,
	})
	if err != nil || !dry.DryRun || !strings.Contains(dry.Diff, "+LINE ONE") {
		t.Fatalf("unexpected dry-run result: %+v, err=%v", dry, err)
	}
	raw, _ := os.ReadFile(filepath.Join(root, "guard.txt"))
	if !strings.HasPrefix(string(raw), "line 1") {
		t.Fatalf("dry-run unexpectedly modified file: %q", string(raw))
	}

	// Identical old_text and new_text rejected
	if _, err := cli.Edit(ctx, protocol.EditParams{
		Path:    "guard.txt",
		OldText: "line 1",
		NewText: "line 1",
	}); err == nil {
		t.Fatalf("expected error for identical old_text and new_text")
	}
}

func TestReadEmptyAndUTF8BoundaryTruncation(t *testing.T) {
	_, cli, _ := setupTestEnv(t, true)
	ctx := context.Background()

	// Empty file
	if _, err := cli.Write(ctx, protocol.WriteParams{Path: "empty.txt", Content: ""}); err != nil {
		t.Fatal(err)
	}
	rEmpty, err := cli.Read(ctx, protocol.ReadParams{Path: "empty.txt"})
	if err != nil {
		t.Fatalf("Read empty: %v", err)
	}
	if rEmpty.TotalLines != 0 || rEmpty.Content != "" || rEmpty.IsBinary {
		t.Fatalf("unexpected empty read: %+v", rEmpty)
	}

	// Multi-byte UTF-8 Chinese single line truncated mid-rune must stay valid UTF-8
	chinese := strings.Repeat("中文测试", 20)
	if _, err := cli.Write(ctx, protocol.WriteParams{Path: "utf8.txt", Content: chinese}); err != nil {
		t.Fatal(err)
	}
	rTrunc, err := cli.Read(ctx, protocol.ReadParams{Path: "utf8.txt", MaxBytes: 10})
	if err != nil {
		t.Fatalf("Read truncated utf8: %v", err)
	}
	if !rTrunc.Truncated || !utf8.ValidString(rTrunc.Content) || len(rTrunc.Content) == 0 {
		t.Fatalf("UTF-8 boundary truncation failed: %+v", rTrunc)
	}
}

func TestUnixPermissionPreservation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX execute mode bits apply on Unix")
	}
	_, cli, root := setupTestEnv(t, true)
	ctx := context.Background()

	scriptPath := filepath.Join(root, "run.sh")
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\necho v1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := cli.Edit(ctx, protocol.EditParams{
		Path:    "run.sh",
		OldText: "echo v1",
		NewText: "echo v2",
	}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(scriptPath)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o755 {
		t.Fatalf("expected mode 0755 preserved, got %o", fi.Mode().Perm())
	}
}
