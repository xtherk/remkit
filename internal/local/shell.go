package local

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/ergochat/readline"

	"remkit/internal/client"
	"remkit/internal/protocol"
)

func formatShellPrompt(project, cwd string) string {
	return fmt.Sprintf("remkit[%s:%s]> ", project, cwd)
}

func isInteractiveTTY(in io.Reader, out io.Writer) bool {
	inFile, okIn := in.(*os.File)
	outFile, okOut := out.(*os.File)
	if !okIn || !okOut {
		return false
	}
	if inFile.Fd() != os.Stdin.Fd() || outFile.Fd() != os.Stdout.Fd() {
		return false
	}
	inInfo, err := inFile.Stat()
	if err != nil || (inInfo.Mode()&os.ModeCharDevice) == 0 {
		return false
	}
	outInfo, err := outFile.Stat()
	if err != nil || (outInfo.Mode()&os.ModeCharDevice) == 0 {
		return false
	}
	return true
}

// RunShell starts an interactive remote REPL bound to a dedicated isolated Session on the remote agent.
// 'cd <dir>' updates the session's remote cwd via session.chdir; exiting closes the session
// and terminates any background processes spawned inside it.
func RunShell(ctx context.Context, c *client.Client, in io.Reader, out io.Writer, errOut io.Writer, shellOverride string, projectName string) error {
	info, err := c.SysInfo(ctx)
	if err != nil {
		return fmt.Errorf("connect to remote agent: %w", err)
	}

	sess, err := c.SessionCreate(ctx, protocol.SessionCreateParams{
		Project: projectName,
		Label:   "interactive-shell",
	})
	if err != nil {
		return fmt.Errorf("create remote session: %w", err)
	}
	defer func() {
		_, _ = c.SessionClose(context.Background(), sess.ID)
	}()

	scope := protocol.ScopeParams{SessionID: sess.ID}
	cwd := sess.Cwd
	useShell := strings.TrimSpace(shellOverride)
	if useShell == "" {
		useShell = info.DefaultShell
	}

	fmt.Fprintf(out, "Connected to %s (%s/%s, shell=%s, project=%s, session=%s)\n",
		info.Hostname, info.OS, info.Arch, useShell, sess.Project, sess.ID)
	fmt.Fprintf(out, "Type shell commands directly, 'cd <dir>' to change directory, Tab to autocomplete, Ctrl+L to clear, or ':help' for built-ins.\n")

	completer := newShellCompleter(ctx, scope, info.OS, cwd, c.Ls)

	var (
		rl      *readline.Instance
		scanner *bufio.Scanner
	)
	if isInteractiveTTY(in, out) {
		rlInst, rlErr := readline.NewFromConfig(&readline.Config{
			Prompt:          formatShellPrompt(sess.Project, cwd),
			AutoComplete:    completer,
			HistoryLimit:    500,
			InterruptPrompt: "^C",
			EOFPrompt:       "\n",
			Stdin:           in,
			Stdout:          out,
			Stderr:          errOut,
		})
		if rlErr == nil {
			rl = rlInst
			defer rl.Close()
			stopWatch := context.AfterFunc(ctx, func() { _ = rl.Close() })
			defer stopWatch()
		}
	}
	if rl == nil {
		scanner = bufio.NewScanner(in)
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	}

	for {
		var rawLine string
		if rl != nil {
			rl.SetPrompt(formatShellPrompt(sess.Project, cwd))
			var readErr error
			rawLine, readErr = rl.ReadLine()
			if readErr != nil {
				if errors.Is(readErr, readline.ErrInterrupt) {
					continue
				}
				if errors.Is(readErr, io.EOF) {
					return nil
				}
				return readErr
			}
		} else {
			fmt.Fprint(out, formatShellPrompt(sess.Project, cwd))
			if !scanner.Scan() {
				fmt.Fprintln(out)
				return scanner.Err()
			}
			rawLine = scanner.Text()
		}

		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}

		switch {
		case line == "exit" || line == "quit" || line == ":exit" || line == ":quit":
			return nil

		case line == "clear" || line == "cls" || line == ":clear":
			if rl != nil {
				rl.ClearScreen()
			} else {
				fmt.Fprint(out, "\x1b[H\x1b[2J")
			}
			continue

		case line == ":help":
			fmt.Fprintln(out, "Built-in commands:")
			fmt.Fprintln(out, "  cd <dir>                        Change session remote working directory")
			fmt.Fprintln(out, "  :pwd                            Show current remote working directory")
			fmt.Fprintln(out, "  :projects                       List registered projects on the remote agent")
			fmt.Fprintln(out, "  :info                           Show remote host info and toolchains")
			fmt.Fprintln(out, "  :ls [path]                      List files in current or given remote directory")
			fmt.Fprintln(out, "  :read <file>                    Read remote file with line numbers")
			fmt.Fprintln(out, "  :glob <pattern>                 Find files matching glob pattern")
			fmt.Fprintln(out, "  :grep <pattern>                 Search file contents in current remote directory")
			fmt.Fprintln(out, "  :download <remote> [local]      Download remote file to local path (alias: :pull)")
			fmt.Fprintln(out, "  :upload <local> [remote]        Upload local file to remote path (alias: :push)")
			fmt.Fprintln(out, "  :screen displays|windows|capture Inspect remote displays/windows or capture screen")
			fmt.Fprintln(out, "  :screenshot [flags] [out]       Capture remote screenshot (alias: :shot)")
			fmt.Fprintln(out, "  :cua status|doctor|tools|call   Remote desktop automation via open-computer-use (alias: :ocu)")
			fmt.Fprintln(out, "  :proc start|list|status|kill    Manage background processes in this session")
			fmt.Fprintln(out, "  :clear / clear                  Clear terminal screen (shortcut: Ctrl+L)")
			fmt.Fprintln(out, "  :exit                           Close session and exit interactive shell")
			fmt.Fprintln(out, "Shortcuts (interactive TTY):")
			fmt.Fprintln(out, "  Tab                             Autocomplete built-in commands and local/remote paths")
			fmt.Fprintln(out, "  Ctrl+L                          Clear screen and redraw current prompt")
			fmt.Fprintln(out, "  Up / Down                       Browse command history")
			fmt.Fprintln(out, "Any other input executes directly in the remote shell inside this session.")
			continue

		case line == ":pwd":
			fmt.Fprintln(out, cwd)
			continue

		case line == ":projects":
			pl, err := c.ProjectList(ctx)
			if err != nil {
				fmt.Fprintf(errOut, "projects: %v\n", err)
				continue
			}
			for _, p := range pl.Projects {
				mark := " "
				if p.IsDefault {
					mark = "*"
				}
				fmt.Fprintf(out, "%s %-16s %s\n", mark, p.Name, p.Path)
			}
			continue

		case line == ":info":
			cur, err := c.SysInfo(ctx)
			if err != nil {
				fmt.Fprintf(errOut, "error: %v\n", err)
				continue
			}
			fmt.Fprintf(out, "Hostname: %s | OS/Arch: %s/%s | Shell: %s | Session: %s | Project: %s\n",
				cur.Hostname, cur.OS, cur.Arch, cur.DefaultShell, sess.ID, sess.Project)
			if cur.CUA != nil {
				if !cur.CUA.Enabled {
					fmt.Fprintln(out, "CUA: disabled")
				} else if cur.CUA.Available {
					fmt.Fprintf(out, "CUA: available (%s -> %s)\n", cur.CUA.Provider, cur.CUA.Binary)
				} else {
					fmt.Fprintf(out, "CUA: unavailable (%s)\n", cur.CUA.Reason)
				}
			}
			continue

		case line == "cd" || strings.HasPrefix(line, "cd "):
			arg := unquotePathArg(strings.TrimPrefix(line, "cd"))
			target := sess.Path
			if arg != "" {
				target = arg
			}
			updated, err := c.SessionChdir(ctx, sess.ID, target)
			if err != nil {
				fmt.Fprintf(errOut, "cd: %v\n", err)
				continue
			}
			cwd = updated.Cwd
			completer.SetCwd(cwd)
			continue

		case line == ":ls" || strings.HasPrefix(line, ":ls "):
			arg := unquotePathArg(strings.TrimPrefix(line, ":ls"))
			res, err := c.Ls(ctx, protocol.LsParams{ScopeParams: scope, Path: arg})
			if err != nil {
				fmt.Fprintf(errOut, "ls: %v\n", err)
				continue
			}
			for _, e := range res.Entries {
				suffix := ""
				if e.IsDir {
					suffix = "/"
				}
				fmt.Fprintf(out, "%10d  %s%s\n", e.Size, e.Name, suffix)
			}
			continue

		case strings.HasPrefix(line, ":read "):
			arg := unquotePathArg(strings.TrimPrefix(line, ":read "))
			res, err := c.Read(ctx, protocol.ReadParams{ScopeParams: scope, Path: arg})
			if err != nil {
				fmt.Fprintf(errOut, "read: %v\n", err)
				continue
			}
			if res.IsBinary {
				fmt.Fprintf(out, "[binary file: %d bytes]\n", res.Size)
				continue
			}
			if res.Content != "" {
				for i, l := range strings.Split(res.Content, "\n") {
					fmt.Fprintf(out, "%6d | %s\n", res.StartLine+i, l)
				}
			}
			continue

		case strings.HasPrefix(line, ":glob "):
			pat := strings.TrimSpace(strings.TrimPrefix(line, ":glob "))
			res, err := c.Glob(ctx, protocol.GlobParams{ScopeParams: scope, Pattern: pat})
			if err != nil {
				fmt.Fprintf(errOut, "glob: %v\n", err)
				continue
			}
			for _, m := range res.Matches {
				fmt.Fprintln(out, m)
			}
			continue

		case strings.HasPrefix(line, ":grep "):
			pat := strings.TrimSpace(strings.TrimPrefix(line, ":grep "))
			res, err := c.Grep(ctx, protocol.GrepParams{ScopeParams: scope, Pattern: pat})
			if err != nil {
				fmt.Fprintf(errOut, "grep: %v\n", err)
				continue
			}
			for _, m := range res.Matches {
				fmt.Fprintf(out, "%s:%d:%s\n", m.File, m.Line, m.Text)
			}
			continue

		case hasShellCmd(line, ":download", ":pull"):
			args, err := splitShellArgs(trimShellCmd(line, ":download", ":pull"))
			if err != nil {
				fmt.Fprintf(errOut, "download: %v\n", err)
				continue
			}
			if err := runShellDownload(ctx, c, scope, args, out); err != nil {
				fmt.Fprintf(errOut, "download: %v\n", err)
			}
			continue

		case hasShellCmd(line, ":upload", ":push"):
			args, err := splitShellArgs(trimShellCmd(line, ":upload", ":push"))
			if err != nil {
				fmt.Fprintf(errOut, "upload: %v\n", err)
				continue
			}
			if err := runShellUpload(ctx, c, scope, args, out); err != nil {
				fmt.Fprintf(errOut, "upload: %v\n", err)
			} else {
				completer.Invalidate()
			}
			continue

		case hasShellCmd(line, ":screen"):
			args, err := splitShellArgs(trimShellCmd(line, ":screen"))
			if err != nil {
				fmt.Fprintf(errOut, "screen: %v\n", err)
				continue
			}
			modified, err := runShellScreen(ctx, c, scope, args, out, errOut)
			if err != nil {
				fmt.Fprintf(errOut, "screen: %v\n", err)
			}
			if modified {
				completer.Invalidate()
			}
			continue

		case hasShellCmd(line, ":screenshot", ":shot"):
			args, err := splitShellArgs(trimShellCmd(line, ":screenshot", ":shot"))
			if err != nil {
				fmt.Fprintf(errOut, "screenshot: %v\n", err)
				continue
			}
			modified, err := runShellScreenshot(ctx, c, scope, args, out, errOut)
			if err != nil {
				fmt.Fprintf(errOut, "screenshot: %v\n", err)
			}
			if modified {
				completer.Invalidate()
			}
			continue

		case hasShellCmd(line, ":cua", ":ocu"):
			args, err := splitShellArgs(trimShellCmd(line, ":cua", ":ocu"))
			if err != nil {
				fmt.Fprintf(errOut, "cua: %v\n", err)
				continue
			}
			if err := runShellCUA(ctx, c, args, out, errOut); err != nil {
				fmt.Fprintf(errOut, "cua: %v\n", err)
			}
			continue

		case hasShellCmd(line, ":proc"):
			args, err := splitShellArgs(trimShellCmd(line, ":proc"))
			if err != nil {
				fmt.Fprintf(errOut, "proc: %v\n", err)
				continue
			}
			if err := runShellProc(ctx, c, scope, useShell, args, out, errOut); err != nil {
				fmt.Fprintf(errOut, "proc: %v\n", err)
			}
			continue
		}

		res, err := c.Exec(ctx, protocol.ExecParams{
			ScopeParams: scope,
			Command:     line,
			Shell:       useShell,
		})
		completer.Invalidate()
		if err != nil {
			fmt.Fprintf(errOut, "exec error: %v\n", err)
			continue
		}
		if res.Stdout != "" {
			fmt.Fprint(out, res.Stdout)
			if !strings.HasSuffix(res.Stdout, "\n") {
				fmt.Fprintln(out)
			}
		}
		if res.Stderr != "" {
			fmt.Fprint(errOut, res.Stderr)
			if !strings.HasSuffix(res.Stderr, "\n") {
				fmt.Fprintln(errOut)
			}
		}
		if res.ExitCode != 0 {
			fmt.Fprintf(errOut, "[exit %d in %dms]\n", res.ExitCode, res.DurationMs)
		}
	}
}
