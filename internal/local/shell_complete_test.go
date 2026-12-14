package local

import (
	"bytes"
	"context"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ergochat/readline"

	"remkit/internal/agent"
	"remkit/internal/client"
	"remkit/internal/protocol"
)

func toStrings(rs [][]rune) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = string(r)
	}
	return out
}

func TestShellCompleterBuiltins(t *testing.T) {
	sc := newShellCompleter(context.Background(), protocol.ScopeParams{}, "linux", "/work", nil)

	// Unique match with appendSpace
	cands, length := sc.Do([]rune(":r"), 2)
	if length != 2 {
		t.Fatalf("expected length 2, got %d", length)
	}
	got := toStrings(cands)
	if len(got) != 1 || got[0] != "ead " {
		t.Fatalf("expected [\"ead \"], got %#v", got)
	}

	// Multiple matches (no trailing space)
	cands, length = sc.Do([]rune(":p"), 2)
	if length != 2 {
		t.Fatalf("expected length 2, got %d", length)
	}
	got = toStrings(cands)
	want := []string{"roc", "rojects", "ull", "ush", "wd"}
	if len(got) != len(want) {
		t.Fatalf("expected %#v, got %#v", want, got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("expected %#v, got %#v", want, got)
		}
	}

	// Subcommand completion for :screen and :proc
	cands, length = sc.Do([]rune(":screen d"), 9)
	if length != 1 || len(cands) != 1 || string(cands[0]) != "isplays " {
		t.Fatalf("expected [\"isplays \"] for ':screen d', got %#v len %d", toStrings(cands), length)
	}
	cands, length = sc.Do([]rune(":proc st"), 8)
	if length != 2 || len(cands) != 2 || string(cands[0]) != "art" || string(cands[1]) != "atus" {
		t.Fatalf("expected [\"art\", \"atus\"] for ':proc st', got %#v len %d", toStrings(cands), length)
	}

	// 'c' matches cd, clear, cls
	cands, length = sc.Do([]rune("c"), 1)
	if length != 1 {
		t.Fatalf("expected length 1, got %d", length)
	}
	got = toStrings(cands)
	if len(got) != 3 || got[0] != "d" || got[1] != "lear" || got[2] != "ls" {
		t.Fatalf("unexpected candidates for 'c': %#v", got)
	}
}

func TestShellCompleterRemotePathsAndCache(t *testing.T) {
	var lsCalls atomic.Int32
	fakeEntries := map[string][]protocol.FileEntry{
		"": {
			{Name: ".git", IsDir: true},
			{Name: ".env", IsDir: false},
			{Name: "sub", IsDir: true},
			{Name: "src", IsDir: true},
			{Name: "README.md", IsDir: false},
		},
		"sub": {
			{Name: "nested", IsDir: true},
			{Name: "hello.txt", IsDir: false},
			{Name: "my file.txt", IsDir: false},
			{Name: "中文目录", IsDir: true},
			{Name: "中文文档.txt", IsDir: false},
		},
	}

	ls := func(_ context.Context, p protocol.LsParams) (*protocol.LsResult, error) {
		lsCalls.Add(1)
		return &protocol.LsResult{Entries: fakeEntries[p.Path]}, nil
	}

	sc := newShellCompleter(context.Background(), protocol.ScopeParams{SessionID: "sess-1"}, "linux", "/work", ls)

	// cd completes directories only and skips hidden dotfiles unless '.' typed
	cands, length := sc.Do([]rune("cd "), 3)
	if length != 0 {
		t.Fatalf("expected length 0, got %d", length)
	}
	got := toStrings(cands)
	if len(got) != 2 || got[0] != "src/" || got[1] != "sub/" {
		t.Fatalf("expected [\"src/\", \"sub/\"], got %#v", got)
	}

	// Second call in same dir uses cache (lsCalls stays 1)
	cands, length = sc.Do([]rune("cd su"), 5)
	if length != 2 || len(cands) != 1 || string(cands[0]) != "b/" {
		t.Fatalf("expected [\"b/\"] len 2, got %#v len %d", toStrings(cands), length)
	}
	if lsCalls.Load() != 1 {
		t.Fatalf("expected cached ls (1 call), got %d", lsCalls.Load())
	}

	// Hidden file completion when '.' is typed
	cands, length = sc.Do([]rune("cat ."), 5)
	if length != 1 {
		t.Fatalf("expected length 1, got %d", length)
	}
	got = toStrings(cands)
	if len(got) != 2 || got[0] != "env" || got[1] != "git/" {
		t.Fatalf("expected [\"env\", \"git/\"], got %#v", got)
	}

	// Nested file completion + compound shell commands + redirection
	for _, line := range []string{
		":read sub/he",
		"cat sub/he",
		"echo hi && cat sub/he",
		"echo hi > sub/he",
	} {
		r := []rune(line)
		cands, length = sc.Do(r, len(r))
		if length != 2 || len(cands) != 1 || string(cands[0]) != "llo.txt" {
			t.Fatalf("line %q: expected [\"llo.txt\"] len 2, got %#v len %d", line, toStrings(cands), length)
		}
	}

	// Quoted path with spaces closes quote on unique file match
	line := `cat "sub/my f`
	cands, length = sc.Do([]rune(line), len([]rune(line)))
	if length != 4 || len(cands) != 1 || string(cands[0]) != `ile.txt"` {
		t.Fatalf("quoted completion: got %#v len %d", toStrings(cands), length)
	}

	// UTF-8 / CJK filenames slice by runes, not bytes
	cjkLine := []rune("cat sub/中文")
	cands, length = sc.Do(cjkLine, len(cjkLine))
	if length != 2 {
		t.Fatalf("expected CJK length 2, got %d", length)
	}
	got = toStrings(cands)
	if len(got) != 2 || got[0] != "文档.txt" || got[1] != "目录/" {
		t.Fatalf("unexpected CJK candidates: %#v", got)
	}

	// '..' completes '../'
	cands, length = sc.Do([]rune("cd .."), 5)
	if length != 2 || len(cands) != 1 || string(cands[0]) != "/" {
		t.Fatalf("expected [\"/\"] for 'cd ..', got %#v len %d", toStrings(cands), length)
	}

	// Backslash separator preserved when user types backslash
	cands, length = sc.Do([]rune(`cd sub\ne`), 9)
	if length != 2 || len(cands) != 1 || string(cands[0]) != `sted\` {
		t.Fatalf("expected [\"sted\\\\\"], got %#v len %d", toStrings(cands), length)
	}

	// First token containing slash completes remote paths
	cands, length = sc.Do([]rune("sub/he"), 6)
	if length != 2 || len(cands) != 1 || string(cands[0]) != "llo.txt" {
		t.Fatalf("expected [\"llo.txt\"] for path-like first token, got %#v len %d", toStrings(cands), length)
	}

	// Invalidate forces re-fetch
	before := lsCalls.Load()
	sc.Invalidate()
	_, _ = sc.Do([]rune("cd "), 3)
	if lsCalls.Load() != before+1 {
		t.Fatalf("expected ls re-fetch after Invalidate, calls %d -> %d", before, lsCalls.Load())
	}

	// Windows case-insensitive fallback
	winSC := newShellCompleter(context.Background(), protocol.ScopeParams{}, "windows", `C:\work`, ls)
	cands, length = winSC.Do([]rune("cat read"), 8)
	if length != 4 || len(cands) != 1 || string(cands[0]) != "ME.md" {
		t.Fatalf("expected Windows case-insensitive match [\"ME.md\"], got %#v len %d", toStrings(cands), length)
	}
}

func TestReadlineTabCompletionAndCtrlLClearScreen(t *testing.T) {
	root := t.TempDir()
	token := "rl-test-token"
	ag, err := agent.New(agent.Config{Project: root, Sandbox: true, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	defer ag.ShutdownAll()

	srv := httptest.NewServer(ag.Handler())
	defer srv.Close()

	cli, err := client.New(client.Options{Host: srv.URL, Token: token})
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	if _, err := cli.Write(ctx, protocol.WriteParams{
		Path:    "sub/hello.txt",
		Content: "hello readline\n",
	}); err != nil {
		t.Fatal(err)
	}

	sess, err := cli.SessionCreate(ctx, protocol.SessionCreateParams{Label: "rl-test"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = cli.SessionClose(ctx, sess.ID) }()

	completer := newShellCompleter(ctx, protocol.ScopeParams{SessionID: sess.ID}, "linux", sess.Cwd, cli.Ls)

	// Simulate a readline input stream (FuncIsTerminal=false avoids Windows
	// SetConsoleMode on go test's non-console stdout while still exercising
	// ergochat/readline's Tab AutoComplete and Ctrl+L clearScreen handlers):
	// 1) Type ":r" + Tab -> completes to ":read "
	// 2) Type "sub/he" + Tab -> completes to ":read sub/hello.txt"
	// 3) Press Ctrl+L (\x0c) -> clears screen (\x1b[H\x1b[J) and keeps buffer intact
	// 4) Press Enter (\r) -> returns completed line
	input := ":r\tsub/he\t\x0c\r"
	var outBuf, errBuf bytes.Buffer

	rl, err := readline.NewFromConfig(&readline.Config{
		Prompt:         formatShellPrompt(sess.Project, sess.Cwd),
		AutoComplete:   completer,
		Stdin:          strings.NewReader(input),
		Stdout:         &outBuf,
		Stderr:         &errBuf,
		FuncIsTerminal: func() bool { return false },
		FuncMakeRaw:    func() error { return nil },
		FuncExitRaw:    func() error { return nil },
		FuncGetSize:    func() (int, int) { return 80, 24 },
	})
	if err != nil {
		t.Fatalf("readline.NewFromConfig: %v", err)
	}
	defer rl.Close()

	line, err := rl.ReadLine()
	if err != nil {
		t.Fatalf("ReadLine: %v", err)
	}
	if line != ":read sub/hello.txt" {
		t.Fatalf("expected completed line %q, got %q", ":read sub/hello.txt", line)
	}
	if !strings.Contains(outBuf.String(), "\x1b[H\x1b[J") {
		t.Fatalf("expected Ctrl+L to emit ANSI clear-screen sequence, stdout=%q", outBuf.String())
	}
}

func TestRunShellClearAndQuotedCd(t *testing.T) {
	root := t.TempDir()
	token := "clear-test-token"
	ag, err := agent.New(agent.Config{Project: root, Sandbox: true, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	defer ag.ShutdownAll()

	srv := httptest.NewServer(ag.Handler())
	defer srv.Close()

	cli, err := client.New(client.Options{Host: srv.URL, Token: token})
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	if _, err := cli.Write(ctx, protocol.WriteParams{
		Path:    "my dir/note.txt",
		Content: "spaced dir ok\n",
	}); err != nil {
		t.Fatal(err)
	}

	script := strings.Join([]string{
		`cd "my dir"`,
		`:read "note.txt"`,
		":clear",
		":exit",
	}, "\n") + "\n"

	var stdout, stderr bytes.Buffer
	if err := RunShell(ctx, cli, strings.NewReader(script), &stdout, &stderr, "", ""); err != nil {
		t.Fatalf("RunShell: %v (stderr=%s)", err, stderr.String())
	}
	outStr := stdout.String()
	if !strings.Contains(outStr, "spaced dir ok") {
		t.Fatalf("expected file content from quoted cd/read, got:\n%s", outStr)
	}
	if !strings.Contains(outStr, "\x1b[H\x1b[2J") {
		t.Fatalf("expected :clear to write ANSI clear sequence, got:\n%q", outStr)
	}
}
