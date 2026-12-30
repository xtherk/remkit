# remkit — AI Autonomous Setup & Service Configuration Guide

> **Audience**: AI coding agents (Codex, Claude Code, Cursor, Antigravity, etc.) tasked with installing, configuring, starting, updating, or uninstalling **`remkit-agent`** (remote controlled host) and **`remkit`** (local client / MCP server).
> Follow these deterministic commands directly — always prefer `--non-interactive` flags when executing from a shell tool so commands never block waiting for stdin.

---

## 1. Architecture & Mode Decision Matrix

Before configuring, choose the right topology:

| Component | Runs on | Role | Needs background service? |
| :--- | :--- | :--- | :--- |
| **`remkit-agent`** | Remote/controlled machine (Windows / Linux / macOS) | Exposes RPC, Web Console (`/`), and native HTTP MCP Hub (`/mcp`) | **Yes (recommended)** via `remkit-agent service install` |
| **`remkit` (`stdio` mode)** | Developer machine / shared SSH server | Spawned on demand by Codex / Claude Code per session; **0 ports** | **NO — never install a service for `stdio` mode** |
| **`remkit` (`http` mode)** | Developer machine / local workstation | Persistent local HTTP MCP daemon (`remkit mcp --transport http`) | **Optional** via `remkit service install` |
| **Direct to `remkit-agent /mcp`** | AI client connects directly to `http://<agent-ip>:<port>/mcp` | 0 local `remkit` process (use when LAN HTTP or trusted TLS; note: `remote_upload`/`remote_download` and self-signed TLS fingerprint pinning require local `remkit`) | Only `remkit-agent` service on remote host |

**Shared multi-user SSH server rule (important)**:
- Never write per-user secrets into a shared `~/.remkit/config.json` or global `~/.codex/config.toml` if multiple users share one OS account.
- Use **per-user/per-project `config.json`** + **project-level `.codex/config.toml`** with **`stdio` mode** (`--config /path/to/user/config.json --transport stdio`). Zero ports, full process isolation.

---

## 2. Config File Precedence (Unified for Both Binaries)

Both `remkit-agent` (`agent.json`) and `remkit` (`config.json`) follow the **exact same 4-level precedence** (highest to lowest):

| Priority | `remkit-agent` | `remkit` |
| :---: | :--- | :--- |
| **1 (Highest)** | `--config <path>` CLI flag | `--config <path>` CLI flag |
| **2** | `REMKIT_AGENT_CONFIG` env var | `REMKIT_CONFIG` env var |
| **3 (Portable default)** | `<exe_dir>/agent.json` (if file exists) | `<exe_dir>/config.json` (if file exists) |
| **4 (Lowest fallback)** | `~/.remkit/agent.json` | `~/.remkit/config.json` |

**Best practice**: For portable / self-contained deployments, save config next to the binary (`--portable` or `--config <dir>/agent.json`). All runtime parameters (including `listen` IP and port) are persisted inside the JSON file — editing the JSON and running `service restart` applies changes immediately without reinstalling the service.

---

## 3. Configure & Run `remkit-agent` (Controlled Host)

### Step 3.1 — One-Shot Non-Interactive Initialization (`remkit-agent init`)

Run `remkit-agent init --non-interactive` with the desired parameters. It automatically checks whether the chosen TCP port is free; if occupied, it fails with the next available port suggestion so you can re-run with a free port.

```bash
# Portable config next to remkit-agent executable, LAN access, auto-generated token, install & start service:
remkit-agent init \
  --non-interactive \
  --portable \
  --name "win-dev" \
  --listen "0.0.0.0:9876" \
  --project "/path/to/workspace" \
  --web=true \
  --screen=true \
  --cua=true \
  --install-service
```

Optional flags for `remkit-agent init`:
- `--config <path>`: Write to an explicit `agent.json` path (instead of `--portable` or `~/.remkit/agent.json`).
- `--listen <ip:port>`: Bind IP and port (persisted to `agent.json`). Use `0.0.0.0:9876` for LAN, `127.0.0.1:9876` for localhost-only.
- `--sandbox=true`: Restrict file/command operations inside each project root.
- `--token <secret>`: Specify a custom Bearer token (omit to auto-generate a 64-char hex token).
- `--tls-self-signed=true` and `--tls-hosts "192.168.1.20,dev.local"`: Enable HTTPS with auto-generated self-signed cert.
- `--cua-bin <path>`: Explicit path to `open-computer-use` / `ocu` binary (auto-detected if bundled next to `remkit-agent` or on `PATH`).
- `--service-name <name>`: Custom service name (default `remkit-agent`; use distinct names to run multiple agents on one host).
- `--system`: Register as a system-level service (requires root/Admin). **On Windows, omit `--system`** (the default user logon task runs in the interactive desktop session so Screen Capture and CUA work; Windows Session 0 system services cannot access the desktop).
- `--skip-port-check`: Skip port occupancy check (use only when updating config for an already-running agent on the same port).

**Handling port conflicts automatically**:
If `remkit-agent init --non-interactive` returns:
`listen address 0.0.0.0:9876 is already in use (...); pick another port (suggested available: 0.0.0.0:9877)`
Re-run the command with `--listen "0.0.0.0:9877"` (or ask the user which port they prefer).

### Step 3.2 — Full `agent.json` Schema (All Tunable Fields)

An AI agent may also edit `agent.json` directly (then run `remkit-agent service restart` to apply):

```json
{
  "name": "win-dev",
  "description": "Windows dev workstation",
  "listen": "0.0.0.0:9876",
  "project": "D:\\work\\my-app",
  "default_project": "my-app",
  "projects": [
    {
      "name": "my-app",
      "path": "D:\\work\\my-app",
      "sandbox": false,
      "description": "Main repo",
      "disabled": false
    }
  ],
  "sandbox": false,
  "token": "<64-char-hex-token>",
  "bash_exe": "",
  "web_ui": true,
  "screen": true,
  "cua": true,
  "cua_bin": "",
  "tls_self_signed": false,
  "tls_hosts": [],
  "tls_cert": "",
  "tls_key": "",
  "permissions": {
    "disabled_groups": [],
    "disabled_tools": []
  },
  "mcp_servers": [],
  "mcp_hub": {
    "include_agent_tools": true
  }
}
```

Key notes:
- Set `"disabled": true` on any project entry in `projects` to hide it completely from `remkit` clients.
- Changing `"listen"` in `agent.json` and running `remkit-agent service restart` switches the listening IP/port without reinstalling the service.

### Step 3.3 — Verify `remkit-agent`

```bash
remkit-agent service status --json
# Or probe health directly:
curl -sk http://127.0.0.1:9876/healthz
```

Expected response: `{"ok":true,"version":"..."}`.

---

## 4. Configure `remkit` (Client / AI Host)

### Step 4.1 — Mode A: `stdio` Mode (Recommended — 0 Ports, No Service)

```bash
remkit init \
  --non-interactive \
  --portable \
  --target "win-dev" \
  --host "http://192.168.1.20:9876" \
  --token "<AGENT_TOKEN>" \
  --mode stdio
```

> If `remkit-agent` uses `--tls-self-signed`, also pass `--tls-fingerprint "<SHA256_HEX>"`.

Then wire into the AI client:

- **Codex** (project-level `.codex/config.toml` or `~/.codex/config.toml`):
  ```toml
  [mcp_servers.remkit]
  command = "/abs/path/to/remkit"
  args = ["mcp", "--config", "/abs/path/to/config.json", "--target", "win-dev", "--transport", "stdio"]
  ```
- **Claude Code / Cursor / Antigravity** (MCP JSON):
  ```json
  {
    "mcpServers": {
      "remkit": {
        "command": "/abs/path/to/remkit",
        "args": ["mcp", "--config", "/abs/path/to/config.json", "--target", "win-dev", "--transport", "stdio"]
      }
    }
  }
  ```

### Step 4.2 — Mode B: Local HTTP MCP Daemon (`remkit mcp --transport http` + Optional Service)

Use this when multiple local tools/sessions want a persistent loopback HTTP MCP endpoint (`http://127.0.0.1:9877/mcp`).
`remkit init --mode http` checks port availability automatically and persists `mcp.listen` in `config.json`:

```bash
remkit init \
  --non-interactive \
  --portable \
  --target "win-dev" \
  --host "http://192.168.1.20:9876" \
  --token "<AGENT_TOKEN>" \
  --mode http \
  --listen "127.0.0.1:9877" \
  --install-service
```

Then configure the AI client:
- **Codex** (`.codex/config.toml`):
  ```toml
  [mcp_servers.remkit]
  url = "http://127.0.0.1:9877/mcp"
  ```
- **Claude Code / Cursor / Antigravity**:
  ```json
  {
    "mcpServers": {
      "remkit": {
        "type": "http",
        "url": "http://127.0.0.1:9877/mcp"
      }
    }
  }
  ```

### Step 4.3 — Mode C: Direct to Remote `remkit-agent /mcp` (Zero Local Process)

When `remkit-agent` is reachable over LAN HTTP (or trusted CA HTTPS) and local-to-remote file upload/download is not required:

- **Codex** (`.codex/config.toml`):
  ```toml
  [mcp_servers.remkit]
  url = "http://192.168.1.20:9876/mcp"
  http_headers = { Authorization = "Bearer <AGENT_TOKEN>" }
  ```
- **Claude Code / Cursor / Antigravity**:
  ```json
  {
    "mcpServers": {
      "remkit": {
        "type": "http",
        "url": "http://192.168.1.20:9876/mcp",
        "headers": {
          "Authorization": "Bearer <AGENT_TOKEN>"
        }
      }
    }
  }
  ```

### Step 4.4 — Full `config.json` Schema (All Tunable Fields)

```json
{
  "default": "win-dev",
  "targets": {
    "win-dev": {
      "host": "http://192.168.1.20:9876",
      "hosts": [
        "http://192.168.1.20:9876",
        "http://10.0.10.21:9876"
      ],
      "token": "<AGENT_TOKEN>",
      "description": "Windows dev box (LAN + VPN auto-failover)",
      "tls_fingerprint": "",
      "insecure": false
    },
    "other-pc": {
      "host": "http://192.168.1.35:9876",
      "token": "<OTHER_TOKEN>",
      "description": "Secondary machine (explicit target override)"
    }
  },
  "mcp": {
    "transport": "http",
    "listen": "127.0.0.1:9877",
    "target": "win-dev"
  },
  "serve": {
    "listen": "127.0.0.1:9878",
    "target": "win-dev"
  }
}
```

Key notes:
- **`hosts` (multi-network failover for the SAME machine)**: When a target lists multiple `hosts` (or set via repeated/comma-separated `--host` in `remkit config set`), `remkit` concurrently probes `/healthz` (1.5s timeout) to pick the first reachable IP and automatically fails over on connection errors.
- **Multi-target MCP routing**: When `remkit mcp` runs with `config.json`, it exposes `remote_targets` (with optional `probe: true`) and adds an optional `"target"` argument to every `remote_*` tool so AI agents can target a secondary machine (e.g. `"target": "other-pc"`) for a single call without changing the default target.
- Changing `mcp.listen` or `mcp.target` in `config.json` and running `remkit service restart` updates the running HTTP MCP service immediately without reinstalling.

---

## 5. Cross-Platform Service Lifecycle (Install / Restart / Uninstall)

Both `remkit-agent service` and `remkit service` share the exact same subcommands and work identically on Windows, Linux, and macOS:

| Action | `remkit-agent` (Agent Host) | `remkit` (HTTP MCP Mode Only) |
| :--- | :--- | :--- |
| **Install & start** | `remkit-agent service install [--config PATH] [--name NAME] [--system]` | `remkit service install [--config PATH] [--listen IP:PORT] [--target NAME] [--name NAME] [--system]` |
| **Check status** | `remkit-agent service status [--name NAME] [--json]` | `remkit service status [--name NAME] [--json]` |
| **Restart (reload JSON)** | `remkit-agent service restart [--name NAME]` | `remkit service restart [--name NAME]` |
| **Stop** | `remkit-agent service stop [--name NAME]` | `remkit service stop [--name NAME]` |
| **Uninstall cleanly** | `remkit-agent service uninstall [--name NAME]` | `remkit service uninstall [--name NAME]` |

**Platform backends used under the hood**:
- **Windows**: Current-user logon Run key (`HKCU\Software\Microsoft\Windows\CurrentVersion\Run\remkit.<name>`, no Administrator required, runs in interactive desktop session so Screen Capture & CUA work) + silent `wscript.exe` launcher (no console window) + process-tree termination on stop/uninstall; or boot-time Scheduled Task `remkit\<name>` (`ONSTART` + `SYSTEM`) when `--system` is passed as Administrator.
- **Linux**: `systemd --user` (`~/.config/systemd/user/<name>.service`) by default, or `/etc/systemd/system/<name>.service` with `--system`.
- **macOS**: `launchd` user LaunchAgent (`~/Library/LaunchAgents/com.remkit.<name>.plist`) by default, or `/Library/LaunchDaemons/com.remkit.<name>.plist` with `--system`.

**Clean Uninstall Guarantee**:
- `uninstall` stops the running process tree, unregisters auto-start (Scheduled Task / systemd unit / launchd plist), and removes launcher/PID state files.
- User config files (`agent.json` / `config.json`) are intentionally **preserved** so accidental uninstall never destroys tokens, projects, or MCP forwarding configs.

---

## 6. Optional: RemKit Browser Bridge (Chrome / Edge Extension + BaoCode Extension Compat)

To let remote AI agents directly inspect and operate real Chrome/Edge tabs on the `remkit-agent` machine (with zero Node/Playwright dependency):

- **Option A — Dedicated RemKit extension (recommended, coexists with BaoCode Desktop)**:
  1. Register the Native Messaging host (user-level, no admin/root required):
     ```bash
     remkit-agent browser install-host
     ```
     *(To remove later: `remkit-agent browser uninstall-host`.)*
  2. Load `browser_extension/` as an unpacked extension in `chrome://extensions` or `edge://extensions` (Extension ID: `kniefdookoljpiiaocgepnpmfighdlmm`).
  3. Click the **RemKit** toolbar icon on any tab you want to share (adds it to the blue **RemKit** tab group; other tabs remain private).

- **Option B — Reuse an already-installed BaoCode browser extension (`jfjagocghaaheooicmdnhcholmgdkngk`)**:
  - `remkit-agent` automatically listens on the BaoCode bridge endpoint (`baocode-browser.port` / `baocode-browser.sock`) whenever **BaoCode Desktop is not running** (it safely detects and never hijacks an actively running BaoCode Desktop).
  - If BaoCode Desktop was previously installed on the machine, the existing `baocode-browser-host` connects to `remkit-agent` automatically with zero extra setup.
  - If only the BaoCode Chrome/Edge extension was installed (without BaoCode Desktop), run:
    ```bash
    remkit-agent browser install-host --baocode
    ```
  - Disable BaoCode compat if undesired via `"browser_compat_baocode": false` in `agent.json` or `--browser-compat-baocode=false`.

Once either extension connects, `remkit mcp` and `remkit-agent`'s `/mcp` automatically expose 14 `remote_browser_*` tools (`tabs`, `open`, `navigate`, `snapshot`, `screenshot`, `click`, `type`, `press`, `scroll`, `evaluate`, `console`, `network`, `close`, `cdp`), controllable via the Web Console Permission Matrix.

---

## 7. Post-Setup Verification Checklist (For AI Agents)

After completing configuration, always verify:

1. **Agent host**: `remkit-agent service status --json` → confirm `"running": true` and `"healthy": true`.
2. **Client connectivity**: `remkit --config <path> ping --json` → confirm `"ok": true`.
3. **Host & project inspection**: `remkit --config <path> info --json` → confirm expected OS, enabled projects, shell, and capabilities.
4. **If HTTP MCP mode**: `remkit service status --json` → confirm `"running": true` and `"healthy": true`.
5. **If uninstalling**: `remkit-agent service uninstall` / `remkit service uninstall` followed by `service status --json` → confirm `"installed": false` and `"running": false`.
