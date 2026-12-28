---
name: remkit
description: Operate a remote computer (running remkit-agent) from the local machine using remkit MCP tools (`remkit mcp`) or the `remkit` CLI. Activate whenever the user asks to inspect directories, read/write/edit code, search with grep/glob, build/compile/test, run Python/Node/Go/shell commands, manage background services, transfer files, capture remote screenshots/windows, or automate remote desktop GUI applications (Computer Use via open-computer-use) on a remote machine or named remote project managed by remkit.
---

# remkit — Remote Machine Operating Skill

Use this skill to work on a remote machine through **remkit** just as cleanly and safely as working locally.

## 1. Choose Interface Automatically

Check which interface is available in your current environment:

- **MCP mode (preferred when `remote_*` tools are present)**: Use `remote_projects`, `remote_session_create`, `remote_read`, `remote_edit`, `remote_bash`, `remote_screenshot`, and (when available) `remote_cua_*`. See [references/mcp.md](references/mcp.md) for the tool catalog and [references/cua.md](references/cua.md) for remote desktop automation.
- **CLI mode (when MCP tools are absent, using local shell)**: Invoke `remkit` commands with `--json` for structured results. See [references/cli.md](references/cli.md) for exact flags and multiline edit idioms, and [references/cua.md](references/cua.md) for `remkit cua`.
- **Installation, initialization & service setup**: When asked to deploy, configure `agent.json`/`config.json`, resolve port conflicts, register/uninstall background auto-start services, or wire Codex/Claude Code MCP configs, follow [references/setup.md](references/setup.md).

## 2. Standard Operating Loop

Follow this exact order on every remote task:

1. **Discover projects & host**
   - MCP: `remote_projects` (and `remote_sysinfo` if you need OS/toolchain details; on Windows with multiple Visual Studio installs, check `vs_instances` and use `toolchains.msbuild_cpp` / `vcvars64` for C++ builds).
   - CLI: `remkit project list --json` (and `remkit info --json`).
   - Match the user's requested project name against the returned list. If ambiguous, ask briefly before modifying files.

2. **Bind an isolated session (for multi-step work)**
   - MCP: `remote_session_create(project="<name>", label="<short-task>")` → capture `session_id`.
   - CLI: `remkit session create <name> --label "<short-task>" --json` → pass `-s <session_id>` (or `export REMKIT_SESSION=<session_id>`).
   - Pass `session_id` on **every** subsequent call so your `cwd`, `sandbox`, and background processes stay isolated from other work.
   - *(For a single quick lookup, passing `project` / `-p <name>` without a session is fine.)*

3. **Inspect before changing anything**
   - Browse & locate: `remote_ls` / `remote_glob` / `remote_grep` (CLI: `ls`, `glob`, `grep`).
   - Always `read` the target file first to inspect exact lines and record `sha256`.

4. **Edit safely**
   - Prefer **`edit`** over full-file `write` for existing files; `edit` preserves CRLF/LF, UTF-8 BOM, and POSIX permissions (`0755`, etc.) and returns a Unified Diff.
   - Pass `expected_sha256` from `read` when concurrent edits are possible; use `dry_run: true` (`--dry-run`) to preview tricky batch edits.
   - In CLI mode, **never** hand-escape multiline code inside `--old`/`--new` flags — pipe JSON via `remkit -s <sid> edit <path> --edits-json -` or use `--old-file` / `--new-file`.

5. **Build, test, and run commands via `bash`**
   - Prefer **`remote_bash`** / **`remkit bash`**: the remote agent runs bundled `bash.exe` (with built-in `rg`, `fd`, `jq`, `sed`, `awk`, UTF-8) on Windows and native `/bin/bash` on Linux/macOS. Standard POSIX Bash commands work identically across both OSes.
   - For long-running dev servers or watchers, use `proc start` / `proc status` / `proc kill` (`remote_proc_*`) instead of blocking `bash`.

6. **Transfer binary or large files directly**
   - Never use `read` / `write` for binaries (images, `.zip`, `.exe`, `.so`, databases) or large files.
   - Always use `remote_upload` / `remote_download` (CLI: `remkit upload` / `remkit download`) for streaming SHA-256 verified transfer without consuming LLM context.

7. **Inspect remote UI & capture screenshots when debugging GUI apps**
   - MCP: Call `remote_screen_windows(process="<app>")` or `remote_screen_displays`, then `remote_screenshot(process="<app>")` (returns metadata + MCP `image` block; defaults `max_width: 1920`, supports `format: "jpeg"` / `window_id` / `pid` / `title` / `active` / `all_displays` / `region`).
   - CLI: `remkit screen windows --process <app> --json` and `remkit screenshot --process <app> -o ./shot.png` (or `--remote-out`).

8. **Automate remote desktop GUI apps (optional Computer Use via `open-computer-use`)**
   - Only available when the remote host has `open-computer-use` (`ocu`) installed and enabled (`remote_sysinfo.cua.available == true` / `remote_cua_*` tools present, or `remkit cua status --json`).
   - Always call `remote_cua_get_app_state` before interacting each turn, prefer `element_index` over pixel coordinates, use `remote_cua_set_value` for verified form entry, and pass `include_screenshot: false` when the Accessibility tree alone suffices. See [references/cua.md](references/cua.md) for the full workflow and OS caveats.

9. **Clean up when finished**
   - Close your session (`remote_session_close` / `remkit session close <id>`) so any background processes started during the task are terminated cleanly.

## 3. Hard Guardrails

- **Never assume a file's contents without reading it first.**
- **Respect sandboxed projects**: If a project reports `sandbox: true`, all file paths and command `cwd`s must remain inside that project directory.
- **Stop and report on edit conflicts**: If `edit` reports multiple matches, include more surrounding context lines rather than blindly setting `replace_all: true`.
- **Do not leave orphan servers running**: Always stop background processes or close the owning session before finishing, unless the user explicitly asked to keep the service running.
