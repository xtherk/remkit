# RemKit Browser Bridge Extension

Chrome / Edge / Brave Manifest V3 extension that lets `remkit-agent` (and remote AI agents via `remkit mcp`) control only the tabs you explicitly share in the **RemKit** tab group.

- **Extension ID**: `kniefdookoljpiiaocgepnpmfighdlmm`
- **Native Messaging Host**: `dev.remkit.browser`

## Quick Setup (2 Steps)

1. **Register the Native Messaging Host** on the machine running `remkit-agent`:
   ```bash
   remkit-agent browser install-host
   ```
   *(Or click "安装桥接" in the `remkit-agent` Web Console Overview page.)*

2. **Load the Extension** in Chrome / Edge / Brave:
   - Open `chrome://extensions` (or `edge://extensions`)
   - Enable **Developer mode**
   - Click **Load unpacked** and select this `browser_extension/` folder
   - Click the **RemKit** toolbar icon on any tab you want to share (or let the AI open a new tab automatically via `remote_browser_open`).

## Privacy Boundary

`remkit-agent` can **only** see and control tabs inside the blue **RemKit** tab group. Your other personal tabs are never visible or accessible.
