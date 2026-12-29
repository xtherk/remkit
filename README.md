<div align="center">

# remkit

**Lightweight Cross-Platform Remote Development & AI Agent Toolkit in Go**

Operate remote **Windows / Linux / macOS** machines from your local computer or AI coding assistant as seamlessly as working locally — files, precision edits, unified Bash, background processes, screen capture, desktop GUI automation (CUA), Chrome/Edge browser control, and MCP forwarding in a single zero-dependency static binary.

<p>
  <a href="https://github.com/xtherk/remkit/releases"><img src="https://img.shields.io/badge/version-v1.6.0-2563EB?style=flat-square" alt="Version" /></a>
  <a href="https://go.dev/"><img src="https://img.shields.io/badge/Go-1.25%2B-00ADD8?style=flat-square&logo=go&logoColor=white" alt="Go 1.25+" /></a>
  <a href="./LICENSE"><img src="https://img.shields.io/badge/license-MIT-10B981?style=flat-square" alt="MIT License" /></a>
  <img src="https://img.shields.io/badge/platform-Windows%20%7C%20Linux%20%7C%20macOS-6366F1?style=flat-square" alt="Platforms" />
  <img src="https://img.shields.io/badge/MCP-stdio%20%26%20Streamable%20HTTP-F59E0B?style=flat-square" alt="MCP" />
  <img src="https://img.shields.io/badge/CGO-0%20(Static%20Binary)-475569?style=flat-square" alt="CGO_ENABLED=0" />
</p>

<p>
  <strong>English</strong> &nbsp;·&nbsp; <a href="./README.zh-CN.md">简体中文</a>
</p>

<p>
  <a href="#features">Features</a> &nbsp;·&nbsp;
  <a href="#architecture">Architecture</a> &nbsp;·&nbsp;
  <a href="#quick-start">Quick Start</a> &nbsp;·&nbsp;
  <a href="#usage-modes">Usage Modes</a> &nbsp;·&nbsp;
  <a href="#browser-bridge">Browser Bridge</a> &nbsp;·&nbsp;
  <a href="#service-config">Service &amp; Config</a> &nbsp;·&nbsp;
  <a href="#ai-guides">AI Guides</a>
</p>

</div>

---

<a id="features"></a>
## ✨ Key Features

| Capability | Highlights |
| :--- | :--- |
| **🐚 Unified Cross-Platform Shell** | Uses native `/bin/bash` on Linux/macOS and bundles [`baocode-dev/bash-exe`](https://github.com/baocode-dev/bash-exe) on Windows (Bash 5.3 + 80+ Unix tools including `rg`, `fd`, `jq`, `sed`, `awk`, `tar`, `diff`, `rsync`, forced UTF-8). `pwsh`/`powershell`/`cmd` also default to UTF-8 with safe quoting. |
| **📁 Multi-Project Single Agent** | One `remkit-agent` manages multiple projects persisted in `agent.json`, with per-project **Sandbox** toggle, **Enable/Disable** switch (disabled projects are completely invisible to clients), and strict `session_id` isolation (`cwd`, sandbox boundary, background process table). |
| **✏️ High-Reliability File & Code Engine** | Atomic writes preserving CRLF/LF, UTF-8 BOM, and POSIX mode bits (`0755`/`0600`). Snapshot-based batch `edit` prevents overlapping/corrupted patches and supports `--dry-run`, optimistic locking (`expected_sha256`), Unified Diff output, and streaming binary `upload`/`download`. |
| **🤖 Native MCP Server & Remote MCP Hub** | Built-in **26 core `remote_*` tools** + **14 `remote_browser_*` CDP tools** + dynamic **`remote_cua_*`** GUI tools + proxying of remote stdio/HTTP MCP servers. Supports both `stdio` and Streamable HTTP transports, plus direct `/mcp` access on `remkit-agent`. |
| **🖥️ Screen Capture & Desktop CUA** | Native cross-platform screen & window capture (Win32 `PrintWindow`/`BitBlt` + Per-Monitor DPI, Linux X11/Wayland Portal, macOS CoreGraphics) returning standard MCP `image` blocks, plus optional [`open-computer-use`](https://github.com/iFurySt/open-computer-use) GUI automation. |
| **🌐 Chrome / Edge Browser Bridge** | Pure-Go Native Messaging Host + Manifest V3 extension (`browser_extension/`) with **zero Node/Playwright dependency**. Privacy-isolated to tabs you place in the blue **RemKit** tab group, plus automatic compatibility with the BaoCode browser extension when BaoCode Desktop is not running. |
| **🎛️ Embedded Web Console** | Built-in management UI at `/` with light/dark themes for managing projects, active sessions, process logs, permission matrix, browser bridge, and remote MCP servers. Safe loopback auto-auth on localhost + optional persistent login (`localStorage`) for remote browsers. |
| **🚀 Unified Wizards & Service Manager** | Interactive & `--non-interactive` `init` wizards with live TCP port conflict detection, unified 4-level JSON config precedence, and built-in cross-platform `service` (`install` / `start` / `stop` / `restart` / `status` / `uninstall`) for Windows, Linux (`systemd`), and macOS (`launchd`). |

---

<a id="architecture"></a>
## 🏗️ Architecture

```mermaid
flowchart LR
    subgraph Local["💻 Local Machine (Developer / AI Client)"]
        direction TB
        CLI["remkit CLI & Interactive Shell"]
        GW["remkit serve (Local HTTP Gateway)"]
        MCP["remkit mcp (stdio / Streamable HTTP)"]
        SDK["pkg/remkit (Go SDK)"]
    end

    subgraph Remote["🖥️ Remote Host (remkit-agent · Single Static Binary)"]
        direction TB
        WEB["Embedded Web Console (/) & Permission Matrix"]
        CORE["Multi-Project & Session Isolation Engine"]
        FS["FS / Batch Edit / Glob / Grep / Transfer"]
        EXEC["Unified Bash & Background Process Manager"]
        GUI["Screen Capture & Computer Use (CUA)"]
        BR["Browser Bridge (Chrome/Edge MV3 + CDP)"]
        HUB["Remote MCP Hub (/mcp)"]
    end

    Local -- "HTTPS + Bearer Token · JSON-RPC 2.0 & Streaming" --> Remote
```

---

<a id="quick-start"></a>
## 🚀 Quick Start

### Step 1 — Build Distribution Packages

> [!NOTE]
> Pure Go (`CGO_ENABLED=0`) cross-compilation produces zero-dependency static binaries under `dist/<os>-<arch>/`, automatically bundling `docs/`, `skills/remkit/`, `browser_extension/`, plus `bash.exe` / `open-computer-use` when present in `bin/`.

**Windows (PowerShell):**

```powershell
# Build for current platform (auto-bundles bin\bash.exe & open-computer-use if present)
.\scripts\build.ps1

# Cross-compile all platforms (Windows / Linux / macOS · amd64 & arm64)
.\scripts\build-all.ps1
```

**Linux / macOS:**

```bash
make build      # Current platform
make build-all  # All platforms (or ./scripts/build.sh --all)
```

---

### Step 2 — Initialize & Start `remkit-agent` on the Remote Host

Copy the target platform folder from `dist/<os>-<arch>/` to your remote machine, then run the unified setup wizard:

```bash
# Interactive wizard (checks port occupancy, generates token, optionally installs background service)
./remkit-agent init --portable
```

<details>
<summary><strong>⚡ One-shot non-interactive setup &amp; background service install (ideal for scripts &amp; AI)</strong></summary>

```bash
./remkit-agent init \
  --non-interactive \
  --portable \
  --name "dev-server" \
  --listen "0.0.0.0:9876" \
  --project "/path/to/your-project" \
  --tls-self-signed=true \
  --web=true \
  --screen=true \
  --cua=true \
  --install-service
```

Or run directly in the foreground without running `init` first (a random Bearer Token is auto-generated and persisted on first launch):

```bash
./remkit-agent --listen 0.0.0.0:9876 --project /path/to/your-project --tls-self-signed
```

</details>

> [!TIP]
> **Web Console**: Open `http(s)://<remote-ip>:9876/` in your browser. Localhost visits (`127.0.0.1` / `localhost`) authenticate automatically; remote visits log in with the Bearer Token printed in startup logs (with an optional *"Remember this device"* toggle). Pass `--web=false` to disable the Web UI.

---

### Step 3 — Connect from Your Local Machine

```bash
# Interactive local config wizard
remkit init
```

Or save a remote target directly via CLI (supports managing multiple remote hosts):

```bash
remkit config set dev-server \
  --host https://<remote-ip>:9876 \
  --token <agent-token> \
  --tls-fingerprint <sha256-fingerprint> \
  --description "Remote Dev Workstation" \
  --default

# Verify connectivity, OS, toolchains (including VS/MSBuild/MSVC on Windows), projects, and capabilities
remkit ping
remkit info
```

> Switch between multiple configured hosts anytime with `-t <target>` or `REMKIT_TARGET=<target>`.

---

<a id="usage-modes"></a>
## 🧩 Usage Modes

A single `remkit` binary supports **4 local integration modes**:

### 1. One-Shot CLI

```bash
# Manage remote projects (persisted to remote agent.json)
remkit project list
remkit project add backend --path /home/dev/backend --description "Go API" --sandbox
remkit -p backend ls

# Operate inside an isolated session (independent cwd, sandbox, and process table)
remkit session create backend --label "fix-bug"   # -> sess-1
remkit -s sess-1 read main.go --start 1 --end 80
remkit -s sess-1 edit main.go --old "foo" --new "bar" --dry-run
remkit -s sess-1 edit main.go --old "foo" --new "bar"
remkit -s sess-1 bash 'go test ./...'
remkit -s sess-1 proc start 'go run .'            # -> proc-1
remkit -s sess-1 proc status proc-1 --tail 50
remkit session close sess-1                       # stops all processes in sess-1

# Search, atomic write, and streaming binary transfer
remkit glob "**/*.go"
remkit grep "TODO" -C 2 --include "*.go"
remkit write notes.txt --file ./local_notes.txt --create-only
remkit upload ./artifact.zip releases/artifact.zip
remkit download dist/app.bin ./app.bin
```

<details>
<summary><strong>🖥️ Screen Capture &amp; Desktop CUA CLI Examples</strong></summary>

```bash
# Cross-platform screen & window capture (disable on agent via --no-screen)
remkit screen displays
remkit screen windows --process chrome
remkit screenshot -o ./desktop.png
remkit screenshot --all-displays --max-width 1920 -o ./all.jpg
remkit screenshot --process notepad -o ./notepad.png
remkit screenshot --window 0x1A0F2 --remote-out shots/win.png

# Remote Computer Use (auto-enabled when open-computer-use / ocu is on the remote host)
remkit cua status
remkit cua doctor
remkit cua tools
remkit cua call list_apps
remkit cua call get_app_state '{"app":"Notepad","include_screenshot":true}' --save-image ./notepad.png
```

</details>

> Every subcommand supports offline `--help` and global `--json` output for scripts and AI automation.

---

### 2. Interactive Remote Shell

```bash
remkit shell --project backend
```

Automatically creates an isolated session with Tab completion (built-in commands + local/remote paths), command history, `Ctrl+L` clear, remote `cd`, and built-in commands (`:ls`, `:read`, `:grep`, `:glob`, `:upload`, `:download`, `:screen`, `:screenshot`, `:cua`, `:proc`, `:clear`). Cleans up the session automatically on exit.

---

### 3. Local HTTP Gateway

```bash
remkit serve --listen 127.0.0.1:9878
```

Exposes local `/api/v1/rpc` and `/mcp` endpoints so local scripts and services can call the remote host without managing remote Bearer Tokens or TLS pinning.

---

### 4. AI Coding Assistants (MCP Server + Agent Skill)

Connect **Claude Code**, **Codex**, **Cursor**, **T3 Code**, **Antigravity**, or any MCP client in three ways:

<table>
<tr>
<td width="50%" valign="top">

**Mode A — `stdio` (Recommended, 0 ports)**

```json
{
  "mcpServers": {
    "remkit": {
      "command": "/path/to/remkit",
      "args": ["mcp", "--target", "dev-server"]
    }
  }
}
```

</td>
<td width="50%" valign="top">

**Mode B — Local Streamable HTTP Daemon**

```bash
# Run directly or install via `remkit service install`
remkit mcp --target dev-server \
  --transport http --listen 127.0.0.1:9877
```

**Mode C — Direct to Remote `remkit-agent /mcp`**

Point your MCP client straight to `http://<remote-ip>:9876/mcp` with `Authorization: Bearer <token>`.

</td>
</tr>
</table>

#### Exposed MCP Tool Matrix

| Category | Count | Tool Names |
| :--- | :---: | :--- |
| **System, Projects & Sessions** | 5 | `remote_sysinfo`, `remote_projects`, `remote_session_create`, `remote_session_list`, `remote_session_close` |
| **Filesystem & Code Editing** | 10 | `remote_ls`, `remote_read`, `remote_write`, `remote_edit`, `remote_glob`, `remote_grep`, `remote_stat`, `remote_mkdir`, `remote_rm`, `remote_mv` |
| **Shell & Background Processes** | 6 | `remote_bash`, `remote_exec`, `remote_proc_start`, `remote_proc_list`, `remote_proc_status`, `remote_proc_kill` |
| **Streaming File Transfer** | 2 | `remote_upload`, `remote_download` |
| **Screen & Window Capture** | 3 | `remote_screen_displays`, `remote_screen_windows`, `remote_screenshot` |
| **Browser Bridge (CDP)** | 14 | `remote_browser_tabs`, `open`, `close`, `navigate`, `snapshot`, `screenshot`, `click`, `type`, `press`, `scroll`, `evaluate`, `console`, `network`, `cdp` |
| **Desktop CUA & Remote MCP Hub** | Dynamic | `remote_cua_*` (when `open-computer-use` is present) + proxied remote MCP server tools |

> All tool groups and individual tools can be toggled in real time from the **Web Console → Permission Matrix**.

---

<a id="browser-bridge"></a>
## 🌐 Browser Bridge (Chrome / Edge)

Control real logged-in Chrome / Edge / Brave tabs on the remote host via CDP — **no Playwright, Puppeteer, or Node.js required**.

1. **Register the Native Messaging Host** on the `remkit-agent` machine (user-level, no admin/root needed):
   ```bash
   remkit-agent browser install-host
   ```
   *(Or click the one-click install button in the Web Console Overview page.)*
2. **Load [`browser_extension/`](./browser_extension/README.md)** as an unpacked extension in `chrome://extensions` or `edge://extensions` (Extension ID: `kniefdookoljpiiaocgepnpmfighdlmm`).
3. Click the **RemKit** toolbar icon on any tab you want to share — it joins the blue **RemKit** tab group.

> [!IMPORTANT]
> **Privacy Boundary & BaoCode Compatibility**
> - `remkit-agent` can **only** see and control tabs inside the blue **RemKit** tab group. All other personal tabs remain completely private.
> - If you already have the BaoCode browser extension installed, `remkit-agent` automatically bridges it whenever BaoCode Desktop is **not** running (it probes safely and never hijacks an active BaoCode Desktop instance).

---

<a id="service-config"></a>
## ⚙️ Service Management & Config

### Cross-Platform Background Service

Both `remkit-agent` and `remkit` (HTTP MCP mode) include native service management on Windows, Linux, and macOS:

```bash
# Agent host (recommended)
remkit-agent service install
remkit-agent service status --json
remkit-agent service restart      # reloads edited agent.json without reinstalling
remkit-agent service stop
remkit-agent service uninstall    # clean removal; preserves agent.json

# Local HTTP MCP daemon (optional; never needed for stdio mode)
remkit service install --listen 127.0.0.1:9877 --target dev-server
remkit service status --json
remkit service restart
```

| Platform | Default (User Mode — No Admin Required) | `--system` Mode |
| :--- | :--- | :--- |
| **Windows** | `HKCU\...\Run` + silent `wscript.exe` launcher *(runs in interactive desktop session so Screen Capture & CUA work)* | Scheduled Task (`ONSTART` / `SYSTEM`) |
| **Linux** | `systemd --user` (`~/.config/systemd/user/<name>.service`) | `/etc/systemd/system/<name>.service` |
| **macOS** | `launchd` LaunchAgent (`~/Library/LaunchAgents/com.remkit.<name>.plist`) | `/Library/LaunchDaemons/com.remkit.<name>.plist` |

### Unified 4-Level Config Precedence

Both `remkit-agent` (`agent.json`) and `remkit` (`config.json`) share the exact same lookup order (highest to lowest):

| Priority | `remkit-agent` | `remkit` |
| :---: | :--- | :--- |
| **1** | `--config <path>` | `--config <path>` |
| **2** | `REMKIT_AGENT_CONFIG` env var | `REMKIT_CONFIG` env var |
| **3** | `<exe_dir>/agent.json` *(portable)* | `<exe_dir>/config.json` *(portable)* |
| **4** | `~/.remkit/agent.json` | `~/.remkit/config.json` |

---

<a id="ai-guides"></a>
## 📚 AI Guides & Skills

Every release package in `dist/<os>-<arch>/` ships ready-to-use guides and a plug-and-play Agent Skill:

| Document | Purpose |
| :--- | :--- |
| [`docs/AI-SETUP-GUIDE.md`](./docs/AI-SETUP-GUIDE.md) | End-to-end deterministic installation, service lifecycle & browser bridge guide for AI agents |
| [`docs/AI-CLI-GUIDE.md`](./docs/AI-CLI-GUIDE.md) | `remkit` CLI command reference & best practices for AI agents |
| [`docs/AI-MCP-GUIDE.md`](./docs/AI-MCP-GUIDE.md) | `remkit mcp` tool catalog & workflow recommendations |
| [`docs/AI-CUA-GUIDE.md`](./docs/AI-CUA-GUIDE.md) | Remote desktop Computer Use (`remote_cua_*`) guide |
| [`skills/remkit/`](./skills/remkit/SKILL.md) | Drop-in Agent Skill — copy to `~/.claude/skills/remkit`, `~/.agents/skills/remkit`, or `.claude/skills/remkit` |

---

## 📂 Project Structure

<details>
<summary><strong>Click to expand repository layout</strong></summary>

```text
remkit/
├── browser_extension/        # Chrome / Edge / Brave Manifest V3 extension (RemKit Browser Bridge)
├── cmd/
│   ├── remkit/               # Local entry point (CLI, init, shell, serve, mcp, service, screen, cua)
│   └── remkit-agent/         # Remote agent daemon (init, service, browser host, Web UI, RPC/MCP)
├── docs/                     # AI-facing guides (Setup, CLI, MCP, CUA)
├── skills/remkit/            # Standard Agent Skill (SKILL.md + references)
├── pkg/remkit/               # Reusable Go client SDK
├── internal/
│   ├── agent/                # Remote core engine (fs, diff, exec, proc, projects, sessions, screen, cua, browser, mcp_proxy, webui)
│   ├── client/               # HTTPS / JSON-RPC 2.0 / streaming transfer client
│   ├── config/               # Unified JSON config loader & persistence
│   ├── glob/                 # Cross-platform glob matcher with ** support
│   ├── local/                # Interactive remote shell & local HTTP gateway
│   ├── mcp/                  # MCP Server (stdio + Streamable HTTP)
│   ├── protocol/             # Shared RPC types & tool permission groups
│   ├── security/             # Bearer Token & self-signed ECDSA TLS / fingerprint pinning
│   └── svc/                  # Cross-platform service manager & live port checker
├── scripts/                  # Cross-platform build & Windows service helper scripts
├── Makefile
└── LICENSE
```

</details>

---

## 📄 License

Released under the [MIT License](./LICENSE).

<div align="center">
  <sub><a href="./README.zh-CN.md">切换到简体中文文档 →</a></sub>
</div>
