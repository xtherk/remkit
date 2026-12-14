# remkit mcp — AI Agent MCP Operating Guide

This guide is for AI coding assistants connected to a remote machine (running `remkit-agent`) through `remkit mcp`.

---

## 1. Client Registration

### Stdio Transport (Default — Claude Code, T3 Code, Cursor, Antigravity, Codex)
```json
{
  "mcpServers": {
    "dev-server": {
      "command": "/path/to/remkit",
      "args": ["mcp", "--target", "dev-server"]
    }
  }
}
```
Or pass connection variables directly without `~/.remkit/config.json`:
```json
{
  "mcpServers": {
    "dev-server": {
      "command": "/path/to/remkit",
      "args": ["mcp"],
      "env": {
        "REMKIT_HOST": "https://192.168.1.20:9876",
        "REMKIT_TOKEN": "<bearer-token>",
        "REMKIT_TLS_FINGERPRINT": "<optional-sha256>"
      }
    }
  }
}
```

### Streamable HTTP Transport
```bash
remkit mcp --target dev-server --transport http --listen 127.0.0.1:9877
# Endpoint: POST http://127.0.0.1:9877/mcp (JSON-RPC 2.0)
```

---

## 2. Standard AI Operating Protocol

1. **Discover environment & projects first**:
   - Call `remote_projects` to see every registered project (`name`, `path`, `sandbox`, `description`, `is_default`).
   - Call `remote_sysinfo` if you need to check the remote OS, `default_shell`, `bash_bundled`, or available toolchains (`python`, `node`, `go`, `cargo`, `gcc`, `msbuild`, `msbuild_cpp`, `vcvars64`, `docker`, etc.). On Windows hosts with multiple Visual Studio versions, check `vs_instances` (capabilities & `vc_toolsets`) and prefer `toolchains.msbuild_cpp` for C++ `.sln`/`.vcxproj` builds.
2. **Choose scope (`session_id` vs `project`)**:
   - **Multi-step / build / background process tasks (Recommended)**: Call `remote_session_create(project="<name>", label="<task>")` once, then pass the returned `session_id` to every subsequent `remote_*` call. This isolates your `cwd`, `sandbox`, and background process table from other tasks.
   - **Quick single read/grep**: Pass `project: "<name>"` directly without creating a session.
   - **Default project**: Omit both `session_id` and `project` to target the agent's default project.
3. **Read before editing**:
   - Call `remote_read` to inspect exact lines and obtain `sha256`.
   - Use `remote_edit` with exact `old_text` / `new_text` (or atomic batch `edits`) and optional `expected_sha256` / `dry_run: true`. Inspect the returned Unified `diff`.
4. **Run commands with `remote_bash`**:
   - Prefer `remote_bash` over `remote_exec` for uniform cross-platform behavior: on Windows hosts it runs bundled `bash.exe` (with built-in `rg`, `fd`, `jq`, `sed`, `awk`, UTF-8); on Linux/macOS hosts it runs native `/bin/bash`.
   - Use `remote_exec(shell="pwsh"|"cmd")` only when you specifically need Windows PowerShell/CMD syntax (both default to UTF-8, and `cmd` preserves double-quoted paths with spaces such as `call "<vcvars64>" && ...`).
5. **Clean up**:
   - Call `remote_session_close(id="<session_id>")` when done to terminate any background processes spawned inside the session.

---

## 3. Complete Tool Catalog (26 Tools)

All **Scoped Tools** accept optional `project` (string) and `session_id` (string, takes precedence over `project`).

### Discovery & Sessions
| Tool | Purpose | Key Arguments |
| :--- | :--- | :--- |
| `remote_sysinfo` | Inspect remote OS, arch, shell, toolchains, projects | *(none)* |
| `remote_projects` | List all projects registered on the remote agent | *(none)* |
| `remote_session_create` | Create isolated session bound to a project | `project?`, `label?` |
| `remote_session_list` | List active sessions on the remote host | *(none)* |
| `remote_session_close` | Close session and kill its background processes | `id` |

### Filesystem & Search *(Scoped)*
| Tool | Purpose | Key Arguments |
| :--- | :--- | :--- |
| `remote_ls` | List files/directories | `path?`, `recursive?`, `max_depth?`, `show_hidden?`, `max_entries?` |
| `remote_glob` | Find files using `**` glob patterns | `pattern`, `path?`, `show_hidden?`, `max_results?` |
| `remote_grep` | Regex/literal content search with context lines | `pattern`, `path?`, `include?`, `fixed_string?`, `ignore_case?`, `context_lines?`, `max_matches?` |
| `remote_read` | Read text file with line numbers, `sha256`, `line_ending`, `has_bom` | `path`, `start_line?`, `end_line?`, `max_bytes?` |
| `remote_write` | Create/overwrite/append file atomically (preserves perms) | `path`, `content`, `append?`, `create_only?`, `expected_sha256?` |
| `remote_edit` | Exact single or atomic batch search-and-replace + Unified Diff | `path`, `old_text?`, `new_text?`, `edits?`, `replace_all?`, `dry_run?`, `expected_sha256?` |
| `remote_stat` | Check existence and metadata | `path` |
| `remote_mkdir` | Create directory (auto-creates parents) | `path` |
| `remote_mv` | Move/rename file or directory | `src`, `dst` |
| `remote_rm` | Remove file or directory | `path`, `recursive?` |

### Execution & Background Processes *(Scoped)*
| Tool | Purpose | Key Arguments |
| :--- | :--- | :--- |
| `remote_bash` | Run Bash command (Windows bundled `bash.exe` / Linux `/bin/bash`) | `command`, `cwd?`, `timeout_sec?`, `env?` |
| `remote_exec` | Run command in default or specified shell | `command`, `cwd?`, `shell?`, `timeout_sec?`, `env?` |
| `remote_proc_start` | Launch long-running background process (server/watcher) | `command`, `cwd?`, `shell?`, `env?` |
| `remote_proc_list` | List background processes in current session/project | *(scope only)* |
| `remote_proc_status` | Inspect process status + rolling stdout/stderr tail | `id`, `tail_lines?` |
| `remote_proc_kill` | Terminate background process and its child tree | `id` |

### Binary / Large File Transfer *(Scoped)*
| Tool | Purpose | Key Arguments |
| :--- | :--- | :--- |
| `remote_upload` | Stream local file -> remote path + SHA-256 | `local_path`, `remote_path` |
| `remote_download` | Stream remote file -> local path + SHA-256 | `remote_path`, `local_path` |

### Screen & Window Capture
| Tool | Purpose | Key Arguments |
| :--- | :--- | :--- |
| `remote_screen_displays` | List displays, bounds, DPI scale, and virtual desktop size | *(none)* |
| `remote_screen_windows` | List windows with `window_id`, PID, process, title, bounds, state | `pid?`, `process?`, `title?`, `title_regex?`, `include_hidden?`, `include_minimized?` |
| `remote_screenshot` | Capture display, all displays, window (by ID/PID/process/title), active window, or region; returns metadata + MCP `image` block | `display?`, `display_id?`, `all_displays?`, `window_id?`, `pid?`, `process?`, `title?`, `title_regex?`, `active?`, `pick?`, `region?`, `restore?`, `use_screen_dc?`, `format?`, `quality?`, `max_width?` (default 1920; `0` for native), `max_height?`, `remote_path?`, `local_path?`, `include_image?` |

### Remote Computer Use (`remote_cua_*`, Dynamic — Optional)
When `iFurySt/open-computer-use` (`open-computer-use` / `ocu`) is installed and enabled on the remote agent host, `tools/list` automatically proxies every tool exposed by `open-computer-use mcp` under the `remote_cua_` prefix (for example `remote_cua_list_apps`, `remote_cua_list_windows`, `remote_cua_get_app_state`, `remote_cua_click`, `remote_cua_perform_secondary_action`, `remote_cua_scroll`, `remote_cua_drag`, `remote_cua_type_text`, `remote_cua_press_key`, `remote_cua_set_value`, plus macOS-only `remote_cua_query` and `remote_cua_select_text`), preserving both text and MCP `image` content blocks. If the binary is absent or disabled (`--no-cua`), no `remote_cua_*` tools are exposed and `remote_sysinfo.cua.available` is `false`. See [AI-CUA-GUIDE.md](AI-CUA-GUIDE.md) / [cua.md](cua.md) for the full desktop automation loop and platform rules.

---

## 4. Guardrails for AI Agents

- **Always use `remote_edit` for code modifications** rather than rewriting whole files with `remote_write`. If `remote_edit` reports multiple matches, add surrounding context lines (or pass `replace_all: true` only when every occurrence is intended).
- **Use `remote_upload` / `remote_download` for binary or large files** so file contents never bloat the LLM context window.
- **Respect sandbox boundaries**: If a project has `sandbox: true`, all paths and `cwd` must stay inside that project directory. If `sandbox: false`, relative paths resolve inside the project while absolute paths may access external directories.
- **Keep sessions tidy**: Always call `remote_session_close` after finishing a task that created a session.
