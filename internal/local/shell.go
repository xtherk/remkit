package local

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"

	"remkit/internal/client"
	"remkit/internal/protocol"
)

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
	fmt.Fprintf(out, "Type shell commands directly, 'cd <dir>' to change directory, or ':help' for built-ins.\n")

	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	for {
		fmt.Fprintf(out, "remkit[%s:%s]> ", sess.Project, cwd)
		if !scanner.Scan() {
			fmt.Fprintln(out)
			return scanner.Err()
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		switch {
		case line == "exit" || line == "quit" || line == ":exit" || line == ":quit":
			return nil

		case line == ":help":
			fmt.Fprintln(out, "Built-in commands:")
			fmt.Fprintln(out, "  cd <dir>            Change session remote working directory")
			fmt.Fprintln(out, "  :pwd                Show current remote working directory")
			fmt.Fprintln(out, "  :projects           List registered projects on the remote agent")
			fmt.Fprintln(out, "  :info               Show remote host info and toolchains")
			fmt.Fprintln(out, "  :ls [path]          List files in current or given remote directory")
			fmt.Fprintln(out, "  :read <file>        Read remote file with line numbers")
			fmt.Fprintln(out, "  :glob <pattern>     Find files matching glob pattern")
			fmt.Fprintln(out, "  :grep <pattern>     Search file contents in current remote directory")
			fmt.Fprintln(out, "  :exit               Close session and exit interactive shell")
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
			continue

		case line == "cd" || strings.HasPrefix(line, "cd "):
			arg := strings.TrimSpace(strings.TrimPrefix(line, "cd"))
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
			continue

		case line == ":ls" || strings.HasPrefix(line, ":ls "):
			arg := strings.TrimSpace(strings.TrimPrefix(line, ":ls"))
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
			arg := strings.TrimSpace(strings.TrimPrefix(line, ":read "))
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
		}

		res, err := c.Exec(ctx, protocol.ExecParams{
			ScopeParams: scope,
			Command:     line,
			Shell:       useShell,
		})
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
