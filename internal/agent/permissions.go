package agent

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"remkit/internal/protocol"
)

// PermissionToolItem describes a single controllable tool in the Web admin UI.
type PermissionToolItem struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	MCPName     string `json:"mcp_name,omitempty"`
	Description string `json:"description"`
	Enabled     bool   `json:"enabled"`
}

// PermissionGroupView describes a capability group and its tools in the Web admin UI.
type PermissionGroupView struct {
	ID          string               `json:"id"`
	Label       string               `json:"label"`
	Description string               `json:"description"`
	Risk        string               `json:"risk"` // "read" | "write" | "high" | "admin"
	Enabled     bool                 `json:"enabled"`
	Note        string               `json:"note,omitempty"`
	Tools       []PermissionToolItem `json:"tools"`
}

// PermissionsView is returned by GET/PUT /api/v1/admin/permissions and /api/v1/admin/overview.
type PermissionsView struct {
	Permissions protocol.ToolPermissions `json:"permissions"`
	Groups      []PermissionGroupView    `json:"groups"`
}

var defaultCUAToolSpecs = []struct {
	name string
	desc string
}{
	{name: "list_apps", desc: "列出远端正在运行的桌面应用"},
	{name: "list_windows", desc: "列出应用可见窗口及 window_id"},
	{name: "get_app_state", desc: "获取应用无障碍树（AX）和/或窗口截图"},
	{name: "click", desc: "点击界面元素或坐标"},
	{name: "perform_secondary_action", desc: "触发元素次级无障碍动作（如右键）"},
	{name: "scroll", desc: "滚动界面元素"},
	{name: "drag", desc: "鼠标拖拽操作"},
	{name: "type_text", desc: "模拟键盘输入文本"},
	{name: "press_key", desc: "模拟按键或快捷键"},
	{name: "set_value", desc: "直接设置控件文本/数值并校验"},
	{name: "query", desc: "按文本或角色定向查询控件（macOS）"},
	{name: "select_text", desc: "选择文本或定位光标（macOS）"},
}

func normalizeToolPermissions(p protocol.ToolPermissions) protocol.ToolPermissions {
	return p.Normalize()
}

// Permissions returns a copy of the current live global tool permissions.
func (a *Agent) Permissions() protocol.ToolPermissions {
	a.mu.RLock()
	p := a.permissions
	a.mu.RUnlock()
	return p.Normalize()
}

// SetPermissions updates global tool permissions in memory and persists them to agent.json.
// This method is intentionally ONLY exposed to the Web console / Admin API (never via MCP/RPC).
func (a *Agent) SetPermissions(p protocol.ToolPermissions) (protocol.ToolPermissions, error) {
	norm := p.Normalize()

	a.mu.Lock()
	a.permissions = norm
	err := a.persistPermissionsLocked()
	a.mu.Unlock()
	if err != nil {
		return norm, internalErr(fmt.Sprintf("persist permissions: %v", err))
	}
	return norm, nil
}

func (a *Agent) persistPermissionsLocked() error {
	if a.configPath == "" {
		return nil
	}
	fc, _, err := LoadFileConfig(a.configPath, false)
	if err != nil {
		return err
	}
	if a.permissions.IsRestricted() {
		cp := a.permissions.Normalize()
		fc.Permissions = &cp
	} else {
		fc.Permissions = nil
	}
	return SaveFileConfig(a.configPath, fc)
}

func (a *Agent) checkPermission(toolID string) *protocol.RPCError {
	p := a.Permissions()
	if p.Allows(toolID) {
		return nil
	}
	id := protocol.CanonicalToolID(toolID)
	grp := protocol.ToolGroupForID(id)
	if grp != "" && !p.GroupAllowed(grp) {
		return &protocol.RPCError{
			Code:    protocol.ErrCodeForbidden,
			Message: fmt.Sprintf("permission denied: tool group %q is disabled on this agent (configure via Web console or agent.json)", grp),
		}
	}
	return &protocol.RPCError{
		Code:    protocol.ErrCodeForbidden,
		Message: fmt.Sprintf("permission denied: tool %q is disabled on this agent (configure via Web console or agent.json)", id),
	}
}

// PermissionsView builds the full capability catalog with current enabled/disabled states
// for the Web management console.
func (a *Agent) PermissionsView(ctx context.Context) *PermissionsView {
	p := a.Permissions()

	mkTool := func(id, label, mcpName, desc string) PermissionToolItem {
		// Individual tool enabled state reflects whether the tool itself is not explicitly disabled
		// (group toggle is tracked separately on the group so UI can distinguish group vs item state).
		toolDisabled := false
		cid := protocol.CanonicalToolID(id)
		for _, dt := range p.DisabledTools {
			if strings.EqualFold(protocol.CanonicalToolID(dt), cid) {
				toolDisabled = true
				break
			}
		}
		return PermissionToolItem{
			ID:          cid,
			Label:       label,
			MCPName:     mcpName,
			Description: desc,
			Enabled:     !toolDisabled,
		}
	}

	// Build CUA tool list dynamically when open-computer-use is already running/available,
	// falling back cleanly to the standard known tool catalog so users can pre-configure policy.
	cuaTools := a.cuaPermissionTools(ctx, p, mkTool)
	cuaNote := ""
	if cap := a.CUACapability(false); cap != nil {
		if !cap.Enabled {
			cuaNote = "启动参数已禁用 (--no-cua)"
		} else if !cap.Available {
			cuaNote = "未检测到 open-computer-use 二进制（可预先配置策略）"
		} else if cap.Version != "" {
			cuaNote = fmt.Sprintf("已就绪 (%s %s)", cap.Provider, cap.Version)
		} else {
			cuaNote = fmt.Sprintf("已就绪 (%s)", cap.Provider)
		}
	}

	screenNote := ""
	if sc := a.ScreenCapability(); sc != nil {
		if !sc.Enabled {
			screenNote = "启动参数已禁用 (--no-screen)"
		} else if !sc.Available {
			screenNote = "当前会话不可用: " + sc.Reason
		} else {
			screenNote = "后端: " + sc.Backend
		}
	}

	groups := []PermissionGroupView{
		{
			ID:          protocol.PermGroupFSRead,
			Label:       "文件只读与搜索",
			Description: "浏览目录、读取代码、Glob 匹配与 Grep 内容检索",
			Risk:        "read",
			Enabled:     p.GroupAllowed(protocol.PermGroupFSRead),
			Tools: []PermissionToolItem{
				mkTool("fs.ls", "列目录", "remote_ls", "列出远端文件与目录"),
				mkTool("fs.read", "读文件", "remote_read", "读取远端文本文件内容"),
				mkTool("fs.glob", "Glob 查找", "remote_glob", "按通配符查找远端文件"),
				mkTool("fs.grep", "内容搜索", "remote_grep", "正则/字面量搜索文件内容"),
				mkTool("fs.stat", "文件元信息", "remote_stat", "检查文件存在性与属性"),
			},
		},
		{
			ID:          protocol.PermGroupFSWrite,
			Label:       "文件写入与修改",
			Description: "创建、编辑、重命名或删除远端文件与目录",
			Risk:        "write",
			Enabled:     p.GroupAllowed(protocol.PermGroupFSWrite),
			Tools: []PermissionToolItem{
				mkTool("fs.write", "写文件", "remote_write", "创建、覆盖或追加写入文件"),
				mkTool("fs.edit", "精确编辑", "remote_edit", "搜索替换与批量 Diff 编辑"),
				mkTool("fs.mkdir", "建目录", "remote_mkdir", "创建目录"),
				mkTool("fs.mv", "移动/重命名", "remote_mv", "移动或重命名文件/目录"),
				mkTool("fs.rm", "删除文件", "remote_rm", "删除文件或目录（含递归）"),
			},
		},
		{
			ID:          protocol.PermGroupExec,
			Label:       "命令执行与终端",
			Description: "在远端执行 Shell 命令（覆盖 exec / bash / 交互式 shell）",
			Risk:        "high",
			Enabled:     p.GroupAllowed(protocol.PermGroupExec),
			Tools: []PermissionToolItem{
				mkTool("exec.run", "执行命令 (exec / bash)", "remote_exec / remote_bash", "运行任意 Shell 命令或脚本"),
			},
		},
		{
			ID:          protocol.PermGroupProc,
			Label:       "托管后台进程",
			Description: "启动、查看与终止远端长驻后台服务进程",
			Risk:        "high",
			Enabled:     p.GroupAllowed(protocol.PermGroupProc),
			Tools: []PermissionToolItem{
				mkTool("proc.start", "启动进程", "remote_proc_start", "启动后台长驻命令"),
				mkTool("proc.list", "列出进程", "remote_proc_list", "查看托管进程列表"),
				mkTool("proc.status", "查看日志", "remote_proc_status", "查看进程状态与输出日志"),
				mkTool("proc.kill", "终止进程", "remote_proc_kill", "强制终止后台进程树"),
			},
		},
		{
			ID:          protocol.PermGroupTransfer,
			Label:       "文件上传与下载",
			Description: "本地与远端之间的二进制/大文件流式传输",
			Risk:        "write",
			Enabled:     p.GroupAllowed(protocol.PermGroupTransfer),
			Tools: []PermissionToolItem{
				mkTool("transfer.upload", "上传文件", "remote_upload", "从客户端上传文件到远端 (PUT)"),
				mkTool("transfer.download", "下载文件", "remote_download", "从远端下载文件到客户端 (GET)"),
			},
		},
		{
			ID:          protocol.PermGroupScreen,
			Label:       "屏幕截图与窗口查看",
			Description: "查看显示器、窗口列表并截取远端屏幕画面",
			Risk:        "read",
			Enabled:     p.GroupAllowed(protocol.PermGroupScreen),
			Note:        screenNote,
			Tools: []PermissionToolItem{
				mkTool("screen.displays", "显示器列表", "remote_screen_displays", "列出显示器分辨率与 DPI"),
				mkTool("screen.windows", "窗口列表", "remote_screen_windows", "枚举远端桌面窗口信息"),
				mkTool("screen.capture", "屏幕/窗口截图", "remote_screenshot", "截取屏幕、窗口或区域画面"),
			},
		},
		{
			ID:          protocol.PermGroupCUA,
			Label:       "桌面自动化 (open-computer-use)",
			Description: "通过无障碍树与键鼠模拟操控远端桌面应用",
			Risk:        "high",
			Enabled:     p.GroupAllowed(protocol.PermGroupCUA),
			Note:        cuaNote,
			Tools:       cuaTools,
		},
		{
			ID:          protocol.PermGroupMCPProxy,
			Label:       "MCP 转发服务",
			Description: "控制通过 remkit-agent 转发的上游外部 MCP 服务（按服务级开关）",
			Risk:        "high",
			Enabled:     p.GroupAllowed(protocol.PermGroupMCPProxy),
			Note:        a.mcpProxyPermissionNote(),
			Tools:       a.mcpProxyPermissionTools(mkTool),
		},
		{
			ID:          protocol.PermGroupSession,
			Label:       "隔离会话管理",
			Description: "创建、切换目录与关闭隔离 Session",
			Risk:        "read",
			Enabled:     p.GroupAllowed(protocol.PermGroupSession),
			Tools: []PermissionToolItem{
				mkTool("session.create", "创建 Session", "remote_session_create", "创建绑定项目的隔离会话"),
				mkTool("session.list", "列出会话", "remote_session_list", "列出活跃会话"),
				mkTool("session.chdir", "切换目录", "session.chdir", "在会话中切换当前工作目录"),
				mkTool("session.close", "关闭 Session", "remote_session_close", "关闭会话并清理其后台进程"),
			},
		},
		{
			ID:          protocol.PermGroupBrowser,
			Label:       "浏览器插件控制",
			Description: "通过 RemKit Chrome/Edge 扩展操控用户共享标签页（CDP 协议）",
			Risk:        "high",
			Enabled:     p.GroupAllowed(protocol.PermGroupBrowser),
			Tools: []PermissionToolItem{
				mkTool("browser.tabs", "标签列表", "remote_browser_tabs", "列出已共享的浏览器标签页"),
				mkTool("browser.open", "打开标签", "remote_browser_open", "新建共享标签页并打开 URL"),
				mkTool("browser.navigate", "页面导航", "remote_browser_navigate", "跳转 URL、前进、后退或刷新"),
				mkTool("browser.snapshot", "元素快照", "remote_browser_snapshot", "提取页面可交互元素 ref 及文本"),
				mkTool("browser.screenshot", "网页截图", "remote_browser_screenshot", "截取当前网页或整页截图"),
				mkTool("browser.click", "点击元素", "remote_browser_click", "按 ref、选择器或坐标点击页面元素"),
				mkTool("browser.type", "输入文本", "remote_browser_type", "向输入框填入文本并可选回车提交"),
				mkTool("browser.press", "按键", "remote_browser_press", "发送键盘按键或组合快捷键"),
				mkTool("browser.scroll", "滚动页面", "remote_browser_scroll", "滚动窗口或指定容器"),
				mkTool("browser.evaluate", "执行 JS", "remote_browser_evaluate", "在页面上下文执行 JavaScript"),
				mkTool("browser.console", "控制台日志", "remote_browser_console", "查看捕获的 console 输出与 JS 异常"),
				mkTool("browser.network", "网络请求", "remote_browser_network", "查看捕获的网络请求、状态码与失败记录"),
				mkTool("browser.close", "关闭标签", "remote_browser_close", "关闭指定共享标签页"),
				mkTool("browser.cdp", "原始 CDP", "remote_browser_cdp", "发送底层 Chrome DevTools Protocol 命令"),
			},
		},
		{
			ID:          protocol.PermGroupProjectAdmin,
			Label:       "远端项目配置管理",
			Description: "通过 CLI/RPC 添加、修改、删除登记项目（不影响 Web 控制台管理）",
			Risk:        "admin",
			Enabled:     p.GroupAllowed(protocol.PermGroupProjectAdmin),
			Tools: []PermissionToolItem{
				mkTool("project.add", "添加项目", "project.add", "通过远端客户端登记新项目"),
				mkTool("project.update", "修改项目", "project.update", "修改项目路径或沙箱配置"),
				mkTool("project.remove", "移除项目", "project.remove", "从配置中移除项目"),
				mkTool("project.set_default", "切换默认项目", "project.set_default", "修改远端默认项目"),
			},
		},
		{
			ID:          protocol.PermGroupRelay,
			Label:       "下级节点链式转发",
			Description: "允许上游客户端经由本机转发控制「下级节点」中登记的其他 remkit-agent（A → B → C）",
			Risk:        "high",
			Enabled:     p.GroupAllowed(protocol.PermGroupRelay),
			Tools: []PermissionToolItem{
				mkTool("relay.forward", "转发请求到下级节点", "/api/v1/relay/<peer>/...", "允许上游通过本机中转 RPC、文件传输、截图、CUA 与浏览器控制"),
			},
		},
	}

	return &PermissionsView{
		Permissions: p,
		Groups:      groups,
	}
}

func (a *Agent) cuaPermissionTools(
	ctx context.Context,
	p protocol.ToolPermissions,
	mkTool func(id, label, mcpName, desc string) PermissionToolItem,
) []PermissionToolItem {
	seen := make(map[string]PermissionToolItem)

	// Always include doctor.
	seen["cua.doctor"] = mkTool("cua.doctor", "doctor", "remkit cua doctor", "运行 open-computer-use 环境诊断")

	// Try live tools from open-computer-use if available without delaying the Web UI excessively.
	liveLoaded := false
	if cap := a.CUACapability(false); cap != nil && cap.Enabled && cap.Available && a.cua != nil {
		probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		tools, err := a.cua.listTools(probeCtx, cap.Binary)
		cancel()
		if err == nil && len(tools) > 0 {
			liveLoaded = true
			for _, t := range tools {
				id := "cua." + strings.TrimSpace(strings.ToLower(t.Name))
				desc := strings.TrimSpace(strings.ReplaceAll(t.Description, "\n", " "))
				if len(desc) > 90 {
					desc = desc[:87] + "..."
				}
				seen[id] = mkTool(id, t.Name, "remote_cua_"+t.Name, desc)
			}
		}
	}

	if !liveLoaded {
		for _, spec := range defaultCUAToolSpecs {
			id := "cua." + spec.name
			seen[id] = mkTool(id, spec.name, "remote_cua_"+spec.name, spec.desc)
		}
	}

	// Preserve any custom disabled cua.* tool IDs configured manually in agent.json.
	for _, dt := range p.DisabledTools {
		cid := protocol.CanonicalToolID(dt)
		if strings.HasPrefix(cid, "cua.") {
			if _, ok := seen[cid]; !ok {
				short := strings.TrimPrefix(cid, "cua.")
				seen[cid] = mkTool(cid, short, "remote_cua_"+short, "已禁用的 CUA 动作")
			}
		}
	}

	out := make([]PermissionToolItem, 0, len(seen))
	for _, item := range seen {
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ID == "cua.doctor" {
			return false
		}
		if out[j].ID == "cua.doctor" {
			return true
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (a *Agent) mcpProxyPermissionNote() string {
	servers := a.mcpProxy.all()
	if len(servers) == 0 {
		return "尚未配置上游 MCP 服务（可在左侧「MCP 转发」菜单添加）"
	}
	enabled := 0
	for _, s := range servers {
		if s.configCopy().Enabled {
			enabled++
		}
	}
	return fmt.Sprintf("已配置 %d 个服务（%d 个已启用），支持按服务禁用", len(servers), enabled)
}

func (a *Agent) mcpProxyPermissionTools(mkTool func(id, label, mcpName, desc string) PermissionToolItem) []PermissionToolItem {
	servers := a.mcpProxy.all()
	out := make([]PermissionToolItem, 0, len(servers))
	for _, s := range servers {
		cfg := s.configCopy()
		desc := cfg.Description
		if desc == "" {
			if cfg.Transport == "http" {
				desc = "HTTP: " + cfg.URL
			} else {
				desc = "Stdio: " + cfg.Command
			}
		}
		out = append(out, mkTool("mcp."+cfg.Name, cfg.Name, cfg.EffectiveToolPrefix()+"*", desc))
	}
	return out
}
