# remkit Remote Computer Use Guide (for AI Agents)

`remkit` optionally bridges **`iFurySt/open-computer-use`** (`open-computer-use` / `ocu`) running on the remote agent host so you can observe and drive native desktop applications across **Windows, Linux, and macOS** using OS Accessibility APIs (UIA / AT-SPI / AX) and screenshots.

> **Important**: Never run local `ocu` commands on your own machine to control a remote host. Always operate through `remkit`'s proxied MCP tools (`remote_cua_*`) or the `remkit cua` CLI.

---

## 1. Check Availability First

Computer Use is **optional** on each remote host (enabled automatically when the `open-computer-use` / `ocu` binary is present on the remote agent host; unavailable otherwise):

- **MCP**: Check `remote_sysinfo` -> `cua.available`, or check whether `remote_cua_*` tools appear in `tools/list`.
  - If `cua.available` is `false`, do **not** attempt `remote_cua_*` calls; report that `open-computer-use` is not installed (or disabled via `--no-cua`) on the remote host. You can still use `remote_screenshot` / `remote_screen_windows` for read-only visual inspection.
- **CLI**:
  ```bash
  remkit cua status --json     # Check availability, binary path, and version
  remkit cua doctor            # Verify OS desktop session & permissions on the remote host
  remkit cua tools --json      # Inspect exact tools & schemas exposed by the remote binary
  ```

---

## 2. Core Observe-Before-Act Loop

Follow this workflow on every desktop automation turn:

1. **Discover the target app (and window if multi-window)**
   - MCP: `remote_cua_list_apps()` -> find the exact running app name / bundle ID.
   - If the app has multiple windows (Windows/macOS), call `remote_cua_list_windows(app="<app>")` to obtain `window_id`.
   - On Windows, the primary taskbar is app `"Taskbar"` (additional monitors: `"Taskbar 2"`, `"Taskbar 3"`, left to right).

2. **Observe fresh state at the start of every turn**
   - Call `remote_cua_get_app_state(app="<app>")` (or pass `window_id` to target a non-main window; subsequent actions operate on the last observed window).
   - **Save tokens and latency when appropriate**:
     - Pass `include_screenshot: false` when the Accessibility tree (AX) alone is enough.
     - Pass `include_ax: false` when you only need a visual check.
     - Tune `max_nodes` (default `1200`) or `text_limit` (default `500`, or `"max"`) for dense UIs.
   - Open menus, dropdowns, and popups of the observed app appear as extra **"Popup window"** sections in `get_app_state` and accept element-index actions.

3. **Prefer semantic element actions over pixel coordinates**
   - Always prefer `element_index` from the latest `get_app_state` over raw `(x, y)` coordinates:
     - Click button/menu/item: `remote_cua_click(app="<app>", element_index="<idx>")`
     - Set text/value directly (verified): `remote_cua_set_value(app="<app>", element_index="<idx>", value="...")` (pass `""` to clear; fails cleanly if verification does not match)
     - Secondary accessibility action: `remote_cua_perform_secondary_action(app="<app>", element_index="<idx>", action="<name>")`
     - Scroll element: `remote_cua_scroll(app="<app>", element_index="<idx>", direction="down", pages=1)`
   - Fall back to coordinate actions (`click` with `x, y`, `drag` with `from_x, from_y, to_x, to_y`) only when no `element_index` exists (e.g. canvas/custom-drawn UI) AND `get_app_state` returned a usable screenshot.

4. **Keyboard input**
   - Literal text: `remote_cua_type_text(app="<app>", text="hello")`
   - Navigation / shortcuts (xdotool key syntax, e.g. `"Return"`, `"Tab"`, `"Up"`, `"super+c"`, `"ctrl+s"`): `remote_cua_press_key(app="<app>", key="Return")`

5. **Verify after acting**
   - Re-run `remote_cua_get_app_state` after significant UI transitions (opening dialogs, submitting forms, navigating views) because `element_index` values refresh on each snapshot.

---

## 3. Tool Reference (MCP <-> CLI)

| MCP Tool (`remkit mcp`) | CLI Equivalent (`remkit cua call ...`) | Purpose |
| :--- | :--- | :--- |
| `remote_cua_list_apps` | `remkit cua call list_apps` | List running/recent desktop apps |
| `remote_cua_list_windows` *(Win/macOS)* | `remkit cua call list_windows '{"app":"..."}'` | List visible windows with `window_id` and bounds |
| `remote_cua_get_app_state` | `remkit cua call get_app_state '{"app":"..."}' --save-image ./app.png` | Fetch AX tree and/or app screenshot (call before acting) |
| `remote_cua_click` | `remkit cua call click '{"app":"...","element_index":"..."}'` | Click element by index or screenshot `(x, y)` |
| `remote_cua_perform_secondary_action` | `remkit cua call perform_secondary_action '{"app":"...","element_index":"...","action":"..."}'` | Invoke secondary AX action |
| `remote_cua_set_value` | `remkit cua call set_value '{"app":"...","element_index":"...","value":"..."}'` | Set & verify control value directly |
| `remote_cua_type_text` | `remkit cua call type_text '{"app":"...","text":"..."}'` | Type literal text |
| `remote_cua_press_key` | `remkit cua call press_key '{"app":"...","key":"Return"}'` | Press key or shortcut (xdotool syntax) |
| `remote_cua_scroll` | `remkit cua call scroll '{"app":"...","element_index":"...","direction":"down","pages":1}'` | Scroll element by page count |
| `remote_cua_drag` | `remkit cua call drag '{"app":"...","from_x":10,"from_y":20,"to_x":200,"to_y":20}'` | Drag between screenshot coordinates |
| `remote_cua_query` *(macOS)* | `remkit cua call query '{"app":"..."}'` | Targeted AX search by text/role without full snapshot |
| `remote_cua_select_text` *(macOS)* | `remkit cua call select_text '{"app":"..."}'` | Select text range or move caret inside a text element |

> Interactive shell (`remkit shell`) also supports `:cua status`, `:cua doctor`, `:cua tools`, and `:cua call <tool> '<json>' [--save-image ./out.png]` (alias `:ocu`).

---

## 4. Platform Behavior & Pitfalls

- **Interactive desktop session required**: `remkit-agent` must run inside a signed-in user desktop session (not a headless Windows Session 0 service). Run `remkit cua doctor` if actions fail unexpectedly.
- **Windows background-safe default**:
  - `open-computer-use` uses UI Automation patterns first and Win32 `HWND` messages as fallback without intentionally stealing foreground focus or auto-launching apps.
  - Hidden, minimized, cloaked, or off-screen windows may return only the AX tree (no screenshot).
  - In default `auto` mode, `press_key` uses window messages and refuses modifier combinations (`ctrl+...`, `alt+...`). Global physical pointer/keyboard delivery (`click_method: "global"`, `key_method: "global"`) requires the remote agent environment to set `OPEN_COMPUTER_USE_ALLOW_GLOBAL_POINTER_FALLBACKS=1`.
- **macOS permissions**: Requires macOS 14+ with **Accessibility** and **Screen Recording** granted to the host process/terminal running `remkit-agent`.
- **Linux**: Requires an active GUI session (`DISPLAY` / `WAYLAND_DISPLAY`) with AT-SPI accessibility enabled.
- **Choosing between `remote_screenshot` and `remote_cua_get_app_state`**:
  - Use **`remote_screenshot`** for full-screen / multi-display / arbitrary desktop region captures or saving screenshots directly to remote/local files.
  - Use **`remote_cua_get_app_state`** when you need an app's live Accessibility tree and `element_index` handles to drive UI interactions.
