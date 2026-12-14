# remkit CLI — AI Agent Operating Guide

This guide is for AI coding agents invoking the local `remkit` CLI via a shell/terminal tool to inspect, edit, build, and run code on a remote host (running `remkit-agent`).

---

## 1. Golden Workflow

Follow this sequence when asked to work on a remote machine:

1. **Discover host & projects**:
   ```bash
   remkit info --json
   remkit project list --json
   ```
   Check `default_shell`, `bash_bundled`, `toolchains` (on Windows with multiple Visual Studio versions, use `toolchains.msbuild_cpp` / `vcvars64` or inspect `vs_instances[].vc_toolsets` for C++ builds), and registered `projects` (`name`, `path`, `sandbox`, `description`).
2. **Create an isolated session for the target project** (recommended for multi-step work):
   ```bash
   remkit session create <project_name> --label "<task>" --json
   ```
   Save the returned `id` (e.g. `sess-1`) and pass `-s sess-1` (or set `REMKIT_SESSION=sess-1`) on all subsequent commands.
   *(For quick one-off lookups, pass `-p <project_name>` without creating a session.)*
3. **Explore before editing**:
   Use `ls`, `glob`, `grep`, `read` with `--json` when you need structured output (`sha256`, `line_ending`, exact line numbers).
4. **Edit safely**:
   - Prefer `remkit edit` over `remkit write` for existing files.
   - Use `--dry-run` on risky/batch edits to inspect the Unified Diff first.
   - Pass `--expected-sha256 <hash>` from `read` to prevent race conditions.
5. **Build / test / run via `remkit bash`**:
   `remkit bash` runs `bash.exe` (with built-in `rg`, `fd`, `jq`, `sed`, `awk`, UTF-8) on Windows hosts and `/bin/bash` on Linux/macOS hosts — **write standard POSIX Bash commands regardless of the remote OS**.
6. **Clean up**:
   Close your session when finished (automatically terminates background processes started inside it):
   ```bash
   remkit session close sess-1
   ```

---

## 2. Global Flags & Environment Variables

Place global flags **before** the subcommand (or set environment variables for the shell session):

| Flag | Env Var | Purpose |
| :--- | :--- | :--- |
| `-t, --target <name>` | `REMKIT_TARGET` | Named target in `~/.remkit/config.json` |
| `-H, --host <url>` | `REMKIT_HOST` | Remote agent URL |
| `--token <token>` | `REMKIT_TOKEN` | Bearer token |
| `-p, --project <name>` | `REMKIT_PROJECT` | Registered project name on the remote agent |
| `-s, --session <id>` | `REMKIT_SESSION` | Isolated session ID (overrides `-p`) |
| `--tls-fingerprint <hex>` | `REMKIT_TLS_FINGERPRINT` | Pinned self-signed TLS SHA-256 |
| `--json` | — | Emit machine-readable JSON output |

---

## 3. Command Reference

### Discovery, Projects & Sessions
```bash
remkit ping --json
remkit info --json
remkit project list --json
remkit project add <name> --path <abs_remote_dir> [--sandbox] [--description "..."] [--default]
remkit project default <name>
remkit project rm <name>

remkit session create [project] [--label "..."] --json
remkit session list --json
remkit session chdir <session_id> <path>
remkit session close <session_id>
```

### Filesystem & Search
```bash
remkit -s <sid> ls [path] [-r] [--depth N] [-a] [--max N] [--json]
remkit -s <sid> glob "<pattern>" [path] [-a] [--max N] [--json]
remkit -s <sid> grep "<pattern>" [path] [--include "*.go"] [-i] [-F] [-C 2] [--max N] [--json]
remkit -s <sid> read <path> [--start 1] [--end 200] [--max-bytes 65536] [--no-lines] [--json]
remkit -s <sid> stat <path> --json
remkit -s <sid> mkdir <path>
remkit -s <sid> mv <src> <dst>
remkit -s <sid> rm [-r] <path>
```

### Write & Edit (Safe Patterns for Multiline Code)
```bash
# Write short text
remkit -s <sid> write <path> --content "text" [--create-only] [--expected-sha256 <hash>]

# Write multiline content via stdin (preferred over shell-escaping newlines!)
cat <<'EOF' | remkit -s <sid> write <path>
line 1
line 2
EOF

# Write from a local file
remkit -s <sid> write <path> --file ./local_file.py

# Single exact replacement (prints Unified Diff)
remkit -s <sid> edit <path> --old "old" --new "new" [--all] [--dry-run] [--expected-sha256 <hash>]

# Multiline or batch atomic edits via JSON stdin (NEVER hand-escape complex code in flags!)
cat <<'EOF' | remkit -s <sid> edit <path> --edits-json -
[
  {"old_text": "func a() {\n\treturn 1\n}", "new_text": "func a() {\n\treturn 2\n}"},
  {"old_text": "oldName", "new_text": "newName"}
]
EOF
```
> **Edit guarantees**: Preserves CRLF/LF, UTF-8 BOM, and POSIX permissions (`0755`, etc.). Batch edits match against the pre-edit snapshot simultaneously (no cross-contamination) and reject overlapping ranges atomically.

### Shell Execution & Background Processes
```bash
# Unified Bash on BOTH Windows (bundled bash.exe) and Linux (/bin/bash)
remkit -s <sid> bash 'go test ./... && echo "OK"'
remkit -s <sid> bash --cwd sub --timeout 300 'npm run build'

# Explicit shell override when needed (pwsh, powershell, cmd, sh — UTF-8 enabled on Windows)
remkit -s <sid> exec --shell pwsh 'Get-ChildItem'
remkit -s <sid> exec --shell cmd 'call "C:\Program Files\Microsoft Visual Studio\2022\Community\VC\Auxiliary\Build\vcvars64.bat" && cl /?'

# Long-running servers / watchers (scoped to session_id!)
remkit -s <sid> proc start 'npm run dev' --json       # returns proc-1
remkit -s <sid> proc list --json
remkit -s <sid> proc status proc-1 --tail 100
remkit -s <sid> proc kill proc-1
```

### Binary & Large File Transfer (Local <-> Remote)
Use `upload` / `download` (aliases `push` / `pull`) for binaries, archives, images, or large files — never `read` / `write`:
```bash
remkit -s <sid> upload ./local.zip artifacts/remote.zip
remkit -s <sid> download dist/app.bin ./app.bin
```

### Remote Screen & Window Capture
Inspect displays/windows and capture screenshots across Windows, Linux, and macOS (enabled by default on `remkit-agent`, disable with `--no-screen` or `REMKIT_SCREEN=false`):
```bash
# Discover displays and windows
remkit screen displays --json
remkit screen windows --process chrome --json
remkit screen windows --pid 1234 --title "Settings" --json

# Capture primary display, specific display, all displays, or desktop region
remkit screenshot -o ./primary.png
remkit screenshot --display 1 --max-width 1920 -o ./disp1.jpg
remkit screenshot --all-displays -o ./virtual.png
remkit screenshot --region 100,100,800,600 -o ./crop.png

# Capture specific window, foreground window, or filter by PID / process / title
remkit screenshot --active -o ./active.png
remkit screenshot --process notepad --pick largest -o ./notepad.png
remkit screenshot --window 0x1A0F2 --restore -o ./win.png

# Save directly on the remote host without downloading bytes locally
remkit -s <sid> screenshot --process myapp --remote-out artifacts/ui.png --json
```

### Remote Computer Use (`open-computer-use` / `ocu`, Optional)
When `iFurySt/open-computer-use` (`open-computer-use` or `ocu`) is installed on the remote agent host (bundled next to `remkit-agent`, in `PATH`, or via `--cua-bin` / `REMKIT_CUA_BIN`), `remkit` automatically bridges its MCP tools (disable with `--no-cua` / `REMKIT_CUA=false`; when the binary is absent, CUA reports unavailable):
```bash
remkit cua status --json
remkit cua doctor
remkit cua tools --json
remkit cua call list_apps --json
remkit cua call get_app_state '{"app":"Notepad","include_screenshot":true}' --save-image ./notepad.png
remkit cua call click '{"app":"Notepad","element_index":"12"}'
```

---

## 4. Pitfalls & Best Practices

- **Never use `read`/`write` for binary or large files**: `read` detects binary files and refuses to dump garbage; use `upload`/`download` instead.
- **Avoid shell-quoting nightmares on multiline edits**: Always pipe `--edits-json -` or `--old-file`/`--new-file` instead of putting raw quotes/newlines inside `--old`/`--new`.
- **Flags before commands**: Global flags (`-t`, `-p`, `-s`, `--json`) go *before* the subcommand; subcommand flags may appear before or after positional arguments (except `bash`/`exec`/`proc start`, where flags stop at the command string).
- **Check exit codes & JSON errors**: Non-zero exit code indicates failure; error details print to `stderr`.
- **Always close sessions**: Call `remkit session close <id>` at the end of a task so dev servers or watchers don't linger on the remote host.
