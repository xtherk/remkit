# remkit — 跨平台远程开发与 AI 代理工具集

**remkit** 是一套用 Go 编写、轻量跨平台的远程操作工具集，让你（或 AI 编程助手）在本地电脑上，**像操作本机一样直接操作远端 Windows / Linux / macOS 机器**：浏览目录、读写和精确编辑代码、正则搜索、执行 Bash / 编译 / 测试、管理后台服务、流式传输文件、以及跨平台截取远端屏幕与窗口。

## 为什么用 remkit？

- **抹平 Windows 与 Linux 平台差异**：Linux / macOS 原生使用 `/bin/bash`；Windows 自动集成预编译的 [`baocode-dev/bash-exe`](https://github.com/baocode-dev/bash-exe)（内置 Bash 5.3 与 `rg`/`fd`/`jq`/`sd`/`sed`/`awk`/`tar`/`diff`/`rsync` 等 80+ 常用工具，强制 UTF-8 避免中文 GBK 乱码），`pwsh`/`powershell`/`cmd` 同样默认启用 UTF-8 并正确处理带空格引号路径；同一套命令两端一致执行。
- **一台远端机只跑一个 Agent，管多个项目**：远端 `remkit-agent` 内置轻量 Web 控制台，可随时添加/编辑/删除项目，自动持久化到 `agent.json`；引入 `session_id` 强隔离上下文，不同任务互不干扰。
- **高可靠文件读写与代码编辑**：原子写盘、自动保留 CRLF/LF、UTF-8 BOM 与 POSIX 权限位（`0755`/`0600`）；批量 `edit` 基于编辑前快照定位，防串改、防重叠，支持 `--dry-run`、乐观锁（`expected_sha256`）与 Unified Diff 输出。
- **多种本地接入形态**：单个 `remkit` 二进制同时涵盖一次性 CLI、交互式远程 Shell、本地 HTTP 网关与标准 MCP Server（`remkit mcp`），并配套 Agent Skill，人类、脚本与 AI 编程助手均可开箱即用。
- **单文件静态分发**：纯 Go 实现，`CGO_ENABLED=0` 一键交叉编译多平台二进制，无运行环境依赖。
- **跨平台远端截图与窗口过滤**：原生支持 Windows（Win32 `PrintWindow` / `BitBlt` + Per-Monitor DPI 感知）、Linux（X11 / Wayland Portal）与 macOS（CoreGraphics + `screencapture`），可枚举显示器/窗口、按 PID/进程名/标题过滤截图、支持区域裁剪、缩略图缩放与 PNG/JPEG 编码，且在 `remkit mcp` 中直接返回标准 MCP `image` 内容块供 AI 视觉检查。

---

## 整体架构

```text
  本地电脑（客户端）                                    远端主机（被控机器 / 服务器）
┌──────────────────────────────────┐               ┌────────────────────────────────────┐
│  • remkit          (CLI / Shell) │   HTTPS +     │  remkit-agent (单进程守护服务)      │
│  • remkit serve    (本地 HTTP 网关)│  Bearer Token │  ├── 内嵌 Web 控制台 (/)            │
│  • remkit mcp      (MCP Server)  │ ────────────▶ │  ├── 多项目注册表 (agent.json)      │
│  • pkg/remkit      (Go SDK)      │  JSON-RPC 2.0 │  ├── Session 强隔离 (cwd/沙箱/进程) │
│                                  │  & 流式传输    │  ├── fs / glob / grep / edit 引擎   │
└──────────────────────────────────┘               │  └── 统一 Bash (bash.exe / bash)    │
                                                   └────────────────────────────────────┘
```

---

## 快速开始

### 第一步：构建分发包

**Windows (PowerShell)：**

```powershell
# 构建当前平台（若存在 bin\bash.exe 会自动打包进 dist\windows-amd64\）
.\scripts\build.ps1

# 一次性交叉编译 Windows / Linux / macOS 全部平台
.\scripts\build.ps1 -AllPlatforms
```

**Linux / macOS：**

```bash
make build      # 当前平台
make build-all  # 全平台交叉编译
```

构建完成后，每个平台产物位于 `dist/<os>-<arch>/`，包含 `remkit`、`remkit-agent`（Windows 额外自带 `bash.exe`）以及面向 AI 的 `docs/` 与 `skills/remkit/`。

---

### 第二步：在远端主机启动 `remkit-agent`

将对应平台的 `remkit-agent`（Windows 将 `remkit-agent.exe` 与 `bash.exe` 放在同一目录）复制到远端主机：

```bash
# 1. 生成配置文件 agent.json（自动生成并持久化随机 Bearer Token）
./remkit-agent --init \
  --name dev-server \
  --listen 0.0.0.0:9876 \
  --project /path/to/your-project \
  --tls-self-signed

# 2. 启动 Agent（自动读取同目录或 ~/.remkit/agent.json）
./remkit-agent
```

也可以不先 `--init`，直接命令行启动（未指定 `--token` 时会自动生成并持久化保存，重启后客户端无需重配）：

```bash
./remkit-agent --listen 0.0.0.0:9876 --project /path/to/your-project --tls-self-signed
```

> - **监听地址（`--listen`）**：默认仅监听 `127.0.0.1:9876`（本机回环）；需要跨机器/局域网连接时请显式指定 `--listen 0.0.0.0:9876`。
> - **项目目录（`--project`）**：默认为启动时的当前目录 `cwd`。默认模式下相对路径落在项目目录内，绝对路径允许访问外部文件；如需严格限制仅可访问项目目录内部，可添加 `--sandbox`。
> - **Web 控制台**：启动后用浏览器访问 `http(s)://<远端IP>:9876/`，输入启动日志打印的 Token 登录，即可可视化管理项目列表、查看活跃 Session 和后台进程日志（支持明/暗双主题；如需关闭 Web 页面，可加 `--web=false`）。

---

### 第三步：在本地电脑连接并使用

#### 1. 保存远端主机配置（支持管理多台主机）

```bash
remkit config set dev-server \
  --host https://<远端IP>:9876 \
  --token <启动日志中的token> \
  --tls-fingerprint <自签名TLS的sha256指纹> \
  --description "远端开发机" \
  --default

# 检测连通性与远端环境（OS、项目列表、工具链含 Windows 多版本 VS/MSBuild/MSVC 能力、Bash 状态）
remkit ping
remkit info
```

> 后续可通过 `-t <目标名>` 或环境变量 `REMKIT_TARGET=<目标名>` 在多台已配置的远端主机间随时切换。

#### 2. 形态 A：一次性命令行工具（CLI）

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
remkit -s sess-1 proc start 'go run .'            # 后台启动服务，返回 proc-1
remkit -s sess-1 proc status proc-1 --tail 50     # 查看滚动日志
remkit session close sess-1                       # 关闭 Session 并自动清理其后台进程

# 搜索、写入与二进制/大文件流式传输
remkit glob "**/*.go"
remkit grep "TODO" -C 2 --include "*.go"
remkit write notes.txt --file ./local_notes.txt --create-only
remkit upload ./artifact.zip releases/artifact.zip
remkit download dist/app.bin ./app.bin

# 远端桌面与窗口截图（默认允许，可在 Agent 端用 --no-screen / --screen=false 关闭）
remkit screen displays
remkit screen windows --process chrome
remkit screenshot -o ./desktop.png                        # 主屏全屏截图
remkit screenshot --all-displays --max-width 1920 -o ./all.jpg
remkit screenshot --process notepad -o ./notepad.png      # 按进程名过滤窗口截图
remkit screenshot --window 0x1A0F2 --remote-out shots/win.png

# 远端桌面自动化（可选集成 iFurySt/open-computer-use；远端有 open-computer-use / ocu 二进制则自动启用，没有则报告不可用）
remkit cua status
remkit cua doctor
remkit cua tools
remkit cua call list_apps
remkit cua call get_app_state '{"app":"Notepad","include_screenshot":true}' --save-image ./notepad.png
```

> 所有子命令均支持离线 `--help`（如 `remkit config --help`、`remkit edit --help`）以及全局 `--json` 参数，便于在 Python / Node.js / Shell 脚本与 AI 中直接使用。

#### 3. 形态 B：交互式远程 Shell

```bash
remkit shell --project backend
# 自动创建隔离 Session，支持 Tab 补全（内置命令 + 本地/远端路径）、Ctrl+L 清屏、上下键历史、
# cd 切换目录、直接执行远端命令，以及 :ls / :read / :grep / :glob / :download / :upload /
# :screen / :screenshot / :cua / :proc / :clear 等内置命令，退出自动清理 Session
```

#### 4. 形态 C：本地 HTTP 网关

```bash
remkit serve --listen 127.0.0.1:9878
# 本机脚本/程序可直接向 http://127.0.0.1:9878/api/v1/rpc 或 /mcp 发请求，无需重复处理远端 Token 与 TLS
```

#### 5. 形态 D：接入 AI 编程助手（MCP Server + Agent Skill）

在 Claude Code、T3 Code、Cursor、Antigravity、Codex 等支持 MCP 的客户端中配置 `remkit mcp`（内置 26 个 `remote_*` 工具，支持操作远端登记的任意项目、隔离 Session 以及截图与窗口检查；当远端 Agent 主机安装了 `iFurySt/open-computer-use` 时，还会自动透传其所有工具为 `remote_cua_*`）：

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

也可启动 Streamable HTTP 模式供多个客户端共用：

```bash
remkit mcp --target dev-server --transport http --listen 127.0.0.1:9877
```

**面向 AI 的文档与即插即用 Skill（已自动打包进每个 `dist/` 目录）：**
- **CLI 面向 AI 指南**：[docs/AI-CLI-GUIDE.md](docs/AI-CLI-GUIDE.md)
- **MCP 面向 AI 指南**：[docs/AI-MCP-GUIDE.md](docs/AI-MCP-GUIDE.md)
- **Computer Use 面向 AI 指南**：[docs/AI-CUA-GUIDE.md](docs/AI-CUA-GUIDE.md)
- **Agent Skill**：[skills/remkit/](skills/remkit/) — 将整个 `skills/remkit` 目录拷贝到客户端 Skills 目录（如 `~/.claude/skills/remkit`、`~/.agents/skills/remkit` 或项目内 `.claude/skills/remkit`），AI 即可自动按最佳实践调用 `remkit mcp`、`remkit` CLI 及远端 Computer Use（当远端安装 `open-computer-use` 时）。

---

## 配置优先级与文件位置

| 端 | 默认配置文件 | 优先级（从高到低） |
| :--- | :--- | :--- |
| **远端 `remkit-agent`** | `--config` → `REMKIT_AGENT_CONFIG` → 程序同目录 `agent.json` → `~/.remkit/agent.json` | 显式命令行参数 > 环境变量 > `agent.json` > 默认值 |
| **本地 `remkit`** | `--config` → `REMKIT_CONFIG` → `~/.remkit/config.json` | 显式命令行参数 > 环境变量 > `config.json` |

---

## 目录结构

```text
remkit/
├── bin/
│   ├── bash.exe         # Windows 预编译 baocode-dev/bash-exe（自动检测并打包）
│   └── open-computer-use-cli-<ver>-<os>-<arch>.zip|.tar.gz  # 可选：iFurySt/open-computer-use 发布包或二进制（存在则自动解包打入对应 dist/）
├── docs/
│   ├── AI-CLI-GUIDE.md  # remkit CLI 面向 AI 使用说明（自动打入分发包）
│   ├── AI-MCP-GUIDE.md  # remkit mcp 面向 AI 使用说明（自动打入分发包）
│   └── AI-CUA-GUIDE.md  # 远端 Computer Use 面向 AI 使用说明（自动打入分发包）
├── skills/
│   └── remkit/          # 标准 Agent Skill（自动打入分发包）
│       ├── SKILL.md
│       └── references/
├── cmd/
│   ├── remkit/          # 本地统一入口（CLI + shell + serve + mcp）
│   └── remkit-agent/    # 远端 Agent 守护进程与 Web 控制台入口
├── pkg/
│   └── remkit/          # 可复用 Go 客户端 SDK
├── internal/
│   ├── agent/           # 远端核心引擎（fs / diff / exec / proc / projects / sessions / webui）
│   ├── client/          # HTTP / JSON-RPC / Transfer 客户端
│   ├── config/          # 本地多目标配置存储
│   ├── glob/            # 支持 ** 的跨平台 Glob 匹配器
│   ├── local/           # 交互式远程 Shell 与本地 HTTP 网关
│   ├── mcp/             # MCP Server（stdio + Streamable HTTP）
│   ├── protocol/        # 共享协议与数据结构
│   └── security/        # Bearer Token & 自签名 ECDSA TLS / 指纹校验
├── scripts/
│   └── build.ps1        # Windows PowerShell 交叉编译与自动打包脚本
└── Makefile
```
