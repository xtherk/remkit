package main

import (
	"fmt"
	"io"
)

// wantsSubcommandHelp detects whether the user asked for help on a subcommand
// (e.g. "remkit config --help", "remkit project -h", "remkit edit --help").
// For bash/exec/proc start, only treat -h/--help/help as subcommand help when it is
// the first argument so flags inside a remote command (e.g. "remkit bash 'ls --help'") pass through.
func wantsSubcommandHelp(cmd string, args []string) bool {
	if len(args) == 0 {
		return false
	}
	if args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		return true
	}
	if cmd == "bash" || cmd == "exec" || cmd == "run" {
		return false
	}
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "-h" || a == "--help" {
			return true
		}
	}
	return false
}

func printSubcommandHelp(w io.Writer, cmd string) bool {
	switch cmd {
	case "config":
		fmt.Fprint(w, `Usage:
  remkit config <subcommand> [flags] [args]

Subcommands:
  set <name> --host URL --token TOKEN [--description TEXT] [--tls-fingerprint SHA256] [--insecure] [--default]
                         Save or update a named remote target in ~/.remkit/config.json
  list | ls              List all configured remote targets (* marks default)
  use <name>             Set the default remote target
  rm | remove <name>     Delete a saved remote target
`)
		return true

	case "project", "projects":
		fmt.Fprint(w, `Usage:
  remkit project <subcommand> [flags] [args]

Subcommands:
  list | ls              List all projects registered on the remote agent
  add <name> --path DIR [--description TEXT] [--sandbox] [--default]
                         Register a new project on the remote agent (persisted to agent.json)
  default | use <name>   Switch the remote agent's default project
  rm | remove <name>     Remove a project from agent config (does not delete files on disk)
`)
		return true

	case "session", "sessions":
		fmt.Fprint(w, `Usage:
  remkit session <subcommand> [flags] [args]

Subcommands:
  list | ls              List active isolated sessions on the remote agent
  create | new [project] [--project NAME] [--label TEXT]
                         Create an isolated session bound to a project (returns session_id)
  chdir | cd <id> <path> Change working directory inside a session
  close | rm <id>        Close a session and terminate all background processes inside it
`)
		return true

	case "proc":
		fmt.Fprint(w, `Usage:
  remkit proc <subcommand> [flags] [args]

Subcommands:
  start [--cwd DIR] [--shell SH] <command>
                         Start a background process (scoped to -s session or -p project)
  list | ls              List managed background processes in the current scope
  status | logs [--tail N] <id>
                         Inspect process status and recent stdout/stderr logs
  kill <id>              Terminate a managed background process and its child tree
`)
		return true

	case "ls":
		fmt.Fprint(w, `Usage:
  remkit [-p PROJECT | -s SESSION] ls [path] [flags]

Flags:
  -r, --recursive        List recursively
      --depth N          Max recursion depth when -r is set
  -a, --all              Include hidden dot-files and ignored directories
      --max N            Maximum entries to return (default 500)
`)
		return true

	case "read":
		fmt.Fprint(w, `Usage:
  remkit [-p PROJECT | -s SESSION] read <path> [flags]

Flags:
      --start N          1-indexed start line (inclusive)
      --end M            1-indexed end line (inclusive)
      --max-bytes N      Maximum bytes to return
      --no-lines         Print raw content without line numbers
`)
		return true

	case "write":
		fmt.Fprint(w, `Usage:
  remkit [-p PROJECT | -s SESSION] write <path> [flags]

Flags:
      --content TEXT           Text content to write (reads stdin if --content and --file are omitted)
      --file LOCAL_PATH        Read content from a local file
      --append                 Append instead of overwriting
      --create-only            Fail if the remote file already exists
      --expected-sha256 HASH   Optimistic lock: require current remote SHA-256 to match
`)
		return true

	case "edit":
		fmt.Fprint(w, `Usage:
  remkit [-p PROJECT | -s SESSION] edit <path> [flags]

Flags:
      --old TEXT               Exact existing text to replace
      --new TEXT               Replacement text
      --old-file LOCAL_PATH    Read old_text from a local file
      --new-file LOCAL_PATH    Read new_text from a local file
      --edits-json PATH|-      JSON array of {"old_text","new_text"} batch edits (or '-' for stdin)
      --all                    Replace all occurrences instead of requiring a unique match
      --dry-run                Preview Unified Diff without modifying the remote file
      --expected-sha256 HASH   Optimistic lock: require current remote SHA-256 to match
`)
		return true

	case "glob":
		fmt.Fprint(w, `Usage:
  remkit [-p PROJECT | -s SESSION] glob <pattern> [path] [flags]

Flags:
  -a, --all              Include hidden files and ignored directories
      --max N            Maximum matches to return (default 500)
`)
		return true

	case "grep":
		fmt.Fprint(w, `Usage:
  remkit [-p PROJECT | -s SESSION] grep <pattern> [path] [flags]

Flags:
      --include GLOB     Filename/path glob filter (e.g. '*.go', 'src/**/*.ts')
  -F, --fixed            Treat pattern as a fixed literal string
  -i, --ignore-case      Case-insensitive search
  -C, --context N        Context lines before and after each match
      --max N            Maximum matches to return (default 200)
      --all              Include hidden files
`)
		return true

	case "stat":
		fmt.Fprint(w, "Usage:\n  remkit [-p PROJECT | -s SESSION] stat <path>\n")
		return true

	case "mkdir":
		fmt.Fprint(w, "Usage:\n  remkit [-p PROJECT | -s SESSION] mkdir <path>\n")
		return true

	case "rm":
		fmt.Fprint(w, "Usage:\n  remkit [-p PROJECT | -s SESSION] rm [-r|--recursive] <path>\n")
		return true

	case "mv":
		fmt.Fprint(w, "Usage:\n  remkit [-p PROJECT | -s SESSION] mv <src> <dst>\n")
		return true

	case "bash":
		fmt.Fprint(w, `Usage:
  remkit [-p PROJECT | -s SESSION] bash [--cwd DIR] [--timeout SEC] <command>

Runs a Bash command on the remote host (uses bundled bash.exe on Windows, /bin/bash on Linux/macOS).
`)
		return true

	case "exec", "run":
		fmt.Fprint(w, `Usage:
  remkit [-p PROJECT | -s SESSION] exec [--cwd DIR] [--shell SH] [--timeout SEC] <command>

Runs a command in the remote default shell or an explicit shell (bash, sh, pwsh, powershell, cmd).
`)
		return true

	case "push", "upload":
		fmt.Fprint(w, "Usage:\n  remkit [-p PROJECT | -s SESSION] upload <local-file> <remote-path>\n  (alias: push)\n")
		return true

	case "pull", "download":
		fmt.Fprint(w, "Usage:\n  remkit [-p PROJECT | -s SESSION] download <remote-path> <local-file>\n  (alias: pull)\n")
		return true

	case "ping":
		fmt.Fprint(w, "Usage:\n  remkit ping [--json]\n")
		return true

	case "info":
		fmt.Fprint(w, "Usage:\n  remkit info [--json]\n\nInspect remote OS, projects, shell, and installed toolchains.\n")
		return true

	case "shell", "sh":
		fmt.Fprint(w, `Usage:
  remkit shell [--project NAME] [--shell SH]

Start an interactive remote REPL bound to a dedicated isolated session.
`)
		return true

	case "serve", "gateway":
		fmt.Fprint(w, `Usage:
  remkit serve [--listen 127.0.0.1:9878]

Start a local loopback HTTP gateway exposing /api/v1/rpc and /mcp pre-authenticated to the remote agent.
`)
		return true

	case "mcp":
		fmt.Fprint(w, `Usage:
  remkit mcp [flags]

Flags:
  -t, --target NAME            Named remote target from ~/.remkit/config.json
  -H, --host URL               Remote agent URL (or REMKIT_HOST)
      --token TOKEN            Bearer auth token (or REMKIT_TOKEN)
      --config PATH            Override config file path
      --tls-fingerprint HEX    Pinned remote TLS SHA-256 fingerprint
      --insecure               Skip TLS verification
      --transport stdio|http   MCP transport (default stdio)
      --listen ADDR            Listen address when --transport http (default 127.0.0.1:9877)
`)
		return true
	}
	return false
}
