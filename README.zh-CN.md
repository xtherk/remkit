<div align="center">

# remkit

**用 Go 编写的轻量跨平台远程开发与 AI 代理工具集**

在本地电脑或 AI 编程助手中，**像操作本机一样直接操作远端 Windows / Linux / macOS 机器** —— 集文件读写与精确代码编辑、统一 Bash、后台进程管理、跨平台截图、桌面 GUI 自动化（CUA）、Chrome/Edge 浏览器桥接与 MCP 转发于一身，单文件静态分发、零运行依赖。

<p>
  <a href="https://github.com/xtherk/remkit/releases"><img src="https://img.shields.io/badge/version-v1.7.0-2563EB?style=flat-square" alt="Version" /></a>
  <a href="https://go.dev/"><img src="https://img.shields.io/badge/Go-1.25%2B-00ADD8?style=flat-square&logo=go&logoColor=white" alt="Go 1.25+" /></a>
  <a href="./LICENSE"><img src="https://img.shields.io/badge/license-MIT-10B981?style=flat-square" alt="MIT License" /></a>
  <img src="https://img.shields.io/badge/platform-Windows%20%7C%20Linux%20%7C%20macOS-6366F1?style=flat-square" alt="Platforms" />
  <img src="https://img.shields.io/badge/MCP-stdio%20%26%20Streamable%20HTTP-F59E0B?style=flat-square" alt="MCP" />
  <img src="https://img.shields.io/badge/CGO-0%20(静态单文件)-475569?style=flat-square" alt="CGO_ENABLED=0" />
</p>

<p>
  <a href="./README.md">English</a> &nbsp;·&nbsp; <strong>简体中文</strong>
</p>

<p>
  <a href="#features">核心特性</a> &nbsp;·&nbsp;
  <a href="#architecture">整体架构</a> &nbsp;·&nbsp;
  <a href="#quick-start">快速开始</a> &nbsp;·&nbsp;
  <a href="#usage-modes">接入形态</a> &nbsp;·&nbsp;
  <a href="#browser-bridge">浏览器桥接</a> &nbsp;·&nbsp;
  <a href="#service-config">服务与配置</a> &nbsp;·&nbsp;
  <a href="#ai-guides">AI 指南</a>
</p>

</div>

---

<a id="features"></a>
## ✨ 核心特性

| 能力模块 | 核心亮点 |
| :--- | :--- |
| **🐚 抹平平台差异的统一 Shell** | Linux / macOS 原生使用 `/bin/bash`；Windows 自动集成预编译的 [`baocode-dev/bash-exe`](https://github.com/baocode-dev/bash-exe)（内置 Bash 5.3 及 `rg`/`fd`/`jq`/`sed`/`awk`/`tar`/`diff`/`rsync` 等 80+ 常用工具，强制 UTF-8 避免中文 GBK 乱码），`pwsh`/`powershell`/`cmd` 同样默认 UTF-8 并安全处理空格引号。 |
| **📁 一机一 Agent 管多项目** | 单台远端机运行一个 `remkit-agent`，所有项目持久化到 `agent.json`；支持单项目 **沙箱（Sandbox）开关**、**启用/禁用开关**（禁用后对 `remkit` 客户端完全不可见），并引入 `session_id` 强隔离上下文（独立 `cwd`、沙箱边界与后台进程表）。 |
| **✏️ 高可靠文件读写与代码编辑** | 原子写盘，自动保留 CRLF/LF、UTF-8 BOM 与 POSIX 权限位（`0755`/`0600`）；批量 `edit` 基于编辑前快照定位，防串改、防重叠，支持 `--dry-run`、乐观锁（`expected_sha256`）、Unified Diff 输出及大文件/二进制流式 `upload`/`download`。 |
| **🤖 原生 MCP Server 与远端 MCP Hub** | 内置 **26 个核心 `remote_*` 工具** + **14 个 `remote_browser_*` CDP 工具** + 动态 **`remote_cua_*`** 桌面工具 + 远端 stdio/HTTP MCP 服务代理转发。同时支持 `stdio` 与 Streamable HTTP，并支持客户端直连 `remkit-agent` 的 `/mcp`。 |
| **🖥️ 跨平台截图与桌面 CUA** | 原生支持 Windows（Win32 `PrintWindow`/`BitBlt` + Per-Monitor DPI）、Linux（X11 / Wayland Portal）与 macOS（CoreGraphics），按显示器/进程/窗口精准截图并在 MCP 中直接返回标准 `image` 内容块；远端安装 [`open-computer-use`](https://github.com/iFurySt/open-computer-use) 时自动开启 GUI 自动化。 |
| **🌐 Chrome / Edge 浏览器桥接** | 纯 Go 实现 Native Messaging Host + Manifest V3 插件（`browser_extension/`），**零 Node / Playwright 依赖**；仅控制用户主动加入蓝色 **RemKit** 标签组的页面以保护隐私；在未运行 BaoCode Desktop 时自动兼容已有 BaoCode 浏览器插件。 |
| **🎛️ 内嵌 Web 控制台** | 启动即带 `/` 控制台（支持明/暗双主题），可视化管理项目、活跃 Session、进程日志、工具权限矩阵、浏览器桥接与远端 MCP 代理。本机回环访问安全免密，远端登录支持“记住此设备”持久化。 |
| **🚀 统一初始化向导与跨平台服务** | 交互式及 `--non-interactive` `init` 向导内置实时 TCP 端口占用检测；两端统一 4 级 JSON 配置优先级；内置跨平台 `service`（`install`/`start`/`stop`/`restart`/`status`/`uninstall`），覆盖 Windows、Linux（`systemd`）与 macOS（`launchd`）。 |

---

<a id="architecture"></a>
## 🏗️ 整体架构

```mermaid
flowchart LR
    subgraph Local["💻 本地电脑（开发者 / AI 客户端）"]
        direction TB
        CLI["remkit CLI & 交互式远程 Shell"]
        GW["remkit serve（本地 HTTP 网关）"]
        MCP["remkit mcp（stdio / Streamable HTTP）"]
        SDK["pkg/remkit（Go SDK）"]
    end

    subgraph Remote["🖥️ 远端主机（remkit-agent · 静态单文件）"]
        direction TB
        WEB["内嵌 Web 控制台 (/) & 权限矩阵"]
        CORE["多项目注册表 & Session 强隔离引擎"]
        FS["文件读写 / 批量 Edit / Glob / Grep / 流式传输"]
        EXEC["统一 Bash & 后台进程托管"]
        GUI["跨平台截图 & Computer Use (CUA)"]
        BR["浏览器桥接（Chrome/Edge MV3 + CDP）"]
        HUB["远端 MCP Hub (/mcp)"]
    end

    Local -- "HTTPS + Bearer Token · JSON-RPC 2.0 & 流式传输" --> Remote
```

---

<a id="quick-start"></a>
## 🚀 快速开始

### 第一步：构建多平台分发包

> [!NOTE]
> 纯 Go 实现（`CGO_ENABLED=0`），交叉编译产物位于 `dist/<os>-<arch>/`，自动打包 `docs/`、`skills/remkit/`、`browser_extension/`；若 `bin/` 中存在 `bash.exe` 或 `open-computer-use` 发布包会自动打入对应平台目录。

**Windows（PowerShell）：**

```powershell
# 构建当前平台
.\scripts\build.ps1

# 一次性交叉编译 Windows / Linux / macOS 全部平台
.\scripts\build-all.ps1
```

**Linux / macOS：**

```bash
make build      # 当前平台
make build-all  # 全平台交叉编译（或运行 ./scripts/build.sh --all）
```

---

### 第二步：在远端主机初始化并启动 `remkit-agent`

将对应平台的 `dist/<os>-<arch>/` 复制到远端主机，运行统一初始化向导：

```bash
# 交互式向导（自动检测端口占用、生成 Token、可选注册后台开机服务）
./remkit-agent init --portable
```

<details>
<summary><strong>⚡ 非交互式一键初始化与后台服务安装（适合脚本与 AI 自动化）</strong></summary>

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

也可以不先 `init`，直接前台命令行启动（未指定 `--token` 时首次自动生成并持久化保存，重启后客户端无需重配）：

```bash
./remkit-agent --listen 0.0.0.0:9876 --project /path/to/your-project --tls-self-signed
```

</details>

> [!TIP]
> **Web 控制台**：浏览器打开 `http(s)://<远端IP>:9876/` 即可可视化管理项目、Session、权限矩阵与浏览器桥接。本机访问（`127.0.0.1` / `localhost`）自动安全免密；远端访问输入启动日志中的 Bearer Token 登录（可勾选记住此设备）。如需关闭 Web 页面，可传 `--web=false`。

---

### 第三步：在本地电脑连接远端主机

```bash
# 交互式客户端初始化向导
remkit init
```

或通过 CLI 保存远端主机配置（支持管理多台远端机）：

```bash
remkit config set dev-server \
  --host https://<远端IP>:9876 \
  --token <Agent启动日志中的token> \
  --tls-fingerprint <自签名TLS的sha256指纹> \
  --description "远端开发机" \
  --default

# 检测连通性与远端环境（OS、项目列表、工具链含 Windows VS/MSBuild/MSVC、Bash 状态）
remkit ping
remkit info
```

> 后续可通过 `-t <目标名>` 或环境变量 `REMKIT_TARGET=<目标名>` 在多台已配置的远端主机间随时切换。

---

<a id="usage-modes"></a>
## 🧩 四种本地接入形态

单个 `remkit` 二进制同时覆盖以下 **4 种使用方式**：

### 1. 一次性命令行工具（CLI）

```bash
# 管理远端项目（变更同步持久化到远端 agent.json）
remkit project list
remkit project add backend --path /home/dev/backend --description "Go 后端" --sandbox
remkit -p backend ls

# 创建强隔离 Session 操作指定项目（独立 cwd、沙箱边界与后台进程表）
remkit session create backend --label "fix-bug"   # 返回 sess-1
remkit -s sess-1 read main.go --start 1 --end 80
remkit -s sess-1 edit main.go --old "foo" --new "bar" --dry-run
remkit -s sess-1 edit main.go --old "foo" --new "bar"
remkit -s sess-1 bash 'go test ./...'
remkit -s sess-1 proc start 'go run .'            # 返回 proc-1
remkit -s sess-1 proc status proc-1 --tail 50     # 查看滚动日志
remkit session close sess-1                       # 关闭 Session 并自动清理其后台进程

# 搜索、原子写入与二进制/大文件流式传输
remkit glob "**/*.go"
remkit grep "TODO" -C 2 --include "*.go"
remkit write notes.txt --file ./local_notes.txt --create-only
remkit upload ./artifact.zip releases/artifact.zip
remkit download dist/app.bin ./app.bin
```

<details>
<summary><strong>🖥️ 远端截图与桌面自动化（CUA）命令示例</strong></summary>

```bash
# 远端桌面与窗口截图（可在 Agent 端用 --no-screen 关闭）
remkit screen displays
remkit screen windows --process chrome
remkit screenshot -o ./desktop.png
remkit screenshot --all-displays --max-width 1920 -o ./all.jpg
remkit screenshot --process notepad -o ./notepad.png
remkit screenshot --window 0x1A0F2 --remote-out shots/win.png

# 远端桌面自动化（远端存在 open-computer-use / ocu 时自动启用）
remkit cua status
remkit cua doctor
remkit cua tools
remkit cua call list_apps
remkit cua call get_app_state '{"app":"Notepad","include_screenshot":true}' --save-image ./notepad.png
```

</details>

> 所有子命令均支持离线 `--help` 与全局 `--json` 输出，便于脚本和 AI 直接解析。

---

### 2. 交互式远程 Shell

```bash
remkit shell --project backend
```

自动创建隔离 Session，支持 Tab 补全（内置命令 + 本地/远端路径）、上下键历史、`Ctrl+L` 清屏、远端 `cd`，以及 `:ls` / `:read` / `:grep` / `:glob` / `:upload` / `:download` / `:screen` / `:screenshot` / `:cua` / `:proc` / `:clear` 等内置命令，退出时自动清理 Session。

---

### 3. 本地 HTTP 网关

```bash
remkit serve --listen 127.0.0.1:9878
```

在本机暴露 `/api/v1/rpc` 与 `/mcp`，供本地脚本或程序直接调用，无需重复处理远端 Token 与 TLS 证书指纹。

---

### 4. 接入 AI 编程助手（MCP Server + Agent Skill）

支持 **Claude Code**、**Codex**、**Cursor**、**T3 Code**、**Antigravity** 等所有 MCP 客户端，提供三种接入方式：

<table>
<tr>
<td width="50%" valign="top">

**方式 A：`stdio` 模式（推荐，零端口占用）**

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

**方式 B：本地 Streamable HTTP 守护模式**

```bash
# 直接运行，或用 `remkit service install` 托管
remkit mcp --target dev-server \
  --transport http --listen 127.0.0.1:9877
```

**方式 C：直连远端 `remkit-agent /mcp`**

客户端直接配置 `http://<远端IP>:9876/mcp` 并附带 `Authorization: Bearer <token>` 即可，零本地进程。

</td>
</tr>
</table>

#### MCP 工具总览

| 分类 | 数量 | 工具列表 |
| :--- | :---: | :--- |
| **系统、项目与会话** | 5 | `remote_sysinfo`、`remote_projects`、`remote_session_create`、`remote_session_list`、`remote_session_close` |
| **文件读写与精确编辑** | 10 | `remote_ls`、`remote_read`、`remote_write`、`remote_edit`、`remote_glob`、`remote_grep`、`remote_stat`、`remote_mkdir`、`remote_rm`、`remote_mv` |
| **命令执行与后台进程** | 6 | `remote_bash`、`remote_exec`、`remote_proc_start`、`remote_proc_list`、`remote_proc_status`、`remote_proc_kill` |
| **流式文件传输** | 2 | `remote_upload`、`remote_download` |
| **远端截图与窗口检查** | 3 | `remote_screen_displays`、`remote_screen_windows`、`remote_screenshot` |
| **浏览器桥接（CDP）** | 14 | `remote_browser_tabs`、`open`、`close`、`navigate`、`snapshot`、`screenshot`、`click`、`type`、`press`、`scroll`、`evaluate`、`console`、`network`、`cdp` |
| **桌面 CUA 与远端 MCP Hub** | 动态 | `remote_cua_*`（远端存在 `open-computer-use` 时自动暴露）+ 远端代理的其他 MCP 工具 |

> 以上所有分组与单个工具均可在 **Web 控制台 → 权限矩阵** 中实时细粒度开关。

---

<a id="browser-bridge"></a>
## 🌐 浏览器桥接（Chrome / Edge）

跨机器直接操控远端真实的 Chrome / Edge / Brave 已登录标签页 —— **无需 Node.js、Playwright 或 Puppeteer**。

1. **在运行 `remkit-agent` 的机器上注册 Native Messaging Host**（用户级，无需管理员/root 权限）：
   ```bash
   remkit-agent browser install-host
   ```
   *（也可在 Web 控制台总览页一键点击安装。）*
2. **加载 [`browser_extension/`](./browser_extension/README.md)**：打开 `chrome://extensions`（或 `edge://extensions`）→ 开启开发者模式 → 加载已解压的扩展程序（扩展 ID：`kniefdookoljpiiaocgepnpmfighdlmm`）。
3. 在希望分享给 AI 操作的标签页上点击工具栏 **RemKit** 图标，加入蓝色 **RemKit** 标签组即可开始远程操控。

> [!IMPORTANT]
> **隐私边界与 BaoCode 插件兼容**
> - `remkit-agent` **只能**看到和操作蓝色 **RemKit** 标签组内的标签页，其他个人标签页完全隔离不可见。
> - 若机器上已装过 BaoCode 浏览器插件，当 BaoCode Desktop **未运行**时 `remkit-agent` 会自动安全接管桥接；若 BaoCode Desktop 正在运行则绝不抢占。

---

<a id="service-config"></a>
## ⚙️ 服务托管与配置优先级

### 跨平台后台服务管理

`remkit-agent` 与 `remkit`（HTTP MCP 模式）内置统一的跨平台服务生命周期命令：

```bash
# 远端 Agent 后台服务（推荐）
remkit-agent service install
remkit-agent service status --json
remkit-agent service restart      # 修改 agent.json 后重启即生效，无需重装服务
remkit-agent service stop
remkit-agent service uninstall    # 干净卸载，自动保留 agent.json

# 本地 HTTP MCP 守护服务（可选；stdio 模式无需安装服务）
remkit service install --listen 127.0.0.1:9877 --target dev-server
remkit service status --json
remkit service restart
```

| 平台 | 默认（用户级，无需管理员权限） | `--system` 系统级 |
| :--- | :--- | :--- |
| **Windows** | `HKCU\...\Run` + 静默 `wscript.exe` 启动器 *（运行在交互桌面会话，确保截图与 CUA 正常）* | 计划任务（开机 `ONSTART` / `SYSTEM`） |
| **Linux** | `systemd --user`（`~/.config/systemd/user/<name>.service`） | `/etc/systemd/system/<name>.service` |
| **macOS** | `launchd` LaunchAgent（`~/Library/LaunchAgents/com.remkit.<name>.plist`） | `/Library/LaunchDaemons/com.remkit.<name>.plist` |

### 统一 4 级配置文件优先级

`remkit-agent`（`agent.json`）与 `remkit`（`config.json`）采用完全一致的查找顺序（从高到低）：

| 优先级 | `remkit-agent` | `remkit` |
| :---: | :--- | :--- |
| **1** | `--config <path>` | `--config <path>` |
| **2** | 环境变量 `REMKIT_AGENT_CONFIG` | 环境变量 `REMKIT_CONFIG` |
| **3** | 程序同目录 `agent.json` *（便携模式）* | 程序同目录 `config.json` *（便携模式）* |
| **4** | `~/.remkit/agent.json` | `~/.remkit/config.json` |

---

<a id="ai-guides"></a>
## 📚 AI 指南与 Skill

每个 `dist/<os>-<arch>/` 分发包均内置面向 AI 编程助手的文档与即插即用 Skill：

| 文档 / 目录 | 说明 |
| :--- | :--- |
| [`docs/AI-SETUP-GUIDE.md`](./docs/AI-SETUP-GUIDE.md) | 面向 AI 的完整安装、配置、服务托管与浏览器桥接确定性指南 |
| [`docs/AI-CLI-GUIDE.md`](./docs/AI-CLI-GUIDE.md) | `remkit` CLI 面向 AI 使用说明与最佳实践 |
| [`docs/AI-MCP-GUIDE.md`](./docs/AI-MCP-GUIDE.md) | `remkit mcp` 工具列表与协作工作流说明 |
| [`docs/AI-CUA-GUIDE.md`](./docs/AI-CUA-GUIDE.md) | 远端桌面 Computer Use（`remote_cua_*`）使用指南 |
| [`skills/remkit/`](./skills/remkit/SKILL.md) | 标准 Agent Skill —— 拷贝到 `~/.claude/skills/remkit`、`~/.agents/skills/remkit` 或 `.claude/skills/remkit` 即插即用 |

---

## 📂 目录结构

<details>
<summary><strong>点击展开项目目录结构</strong></summary>

```text
remkit/
├── browser_extension/        # Chrome / Edge / Brave Manifest V3 扩展（RemKit 浏览器桥接）
├── cmd/
│   ├── remkit/               # 本地统一入口（CLI、init、shell、serve、mcp、service、screen、cua）
│   └── remkit-agent/         # 远端 Agent 守护进程（init、service、browser host、Web UI、RPC/MCP）
├── docs/                     # 面向 AI 的使用与配置指南（Setup / CLI / MCP / CUA）
├── skills/remkit/            # 标准 Agent Skill（SKILL.md + references）
├── pkg/remkit/               # 可复用 Go 客户端 SDK
├── internal/
│   ├── agent/                # 远端核心引擎（fs、diff、exec、proc、projects、sessions、screen、cua、browser、mcp_proxy、webui）
│   ├── client/               # HTTPS / JSON-RPC 2.0 / 流式传输客户端
│   ├── config/               # 统一 JSON 配置读写与优先级解析
│   ├── glob/                 # 支持 ** 的跨平台 Glob 匹配器
│   ├── local/                # 交互式远程 Shell 与本地 HTTP 网关
│   ├── mcp/                  # MCP Server（stdio + Streamable HTTP）
│   ├── protocol/             # 共享协议与权限分组定义
│   ├── security/             # Bearer Token & 自签名 ECDSA TLS / 指纹校验
│   └── svc/                  # 跨平台服务管理与端口检测
├── scripts/                  # 多平台交叉编译与 Windows 服务脚本
├── Makefile
└── LICENSE
```

</details>

---

## 📄 开源协议

本项目基于 [MIT License](./LICENSE) 开源。

<div align="center">
  <sub><a href="./README.md">Switch to English README →</a></sub>
</div>
