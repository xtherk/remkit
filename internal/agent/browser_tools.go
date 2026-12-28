package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"remkit/internal/protocol"
)

// BrowserCapability returns the live status of the RemKit Browser Bridge.
func (a *Agent) BrowserCapability() *protocol.BrowserCapability {
	if a.browser == nil {
		return &protocol.BrowserCapability{
			Enabled:     false,
			ExtensionID: protocol.BrowserExtensionID,
			HostName:    protocol.BrowserNativeHostName,
			Reason:      "disabled",
		}
	}
	return a.browser.capability()
}

func (a *Agent) BrowserTabs(ctx context.Context) (*protocol.BrowserTabsResult, error) {
	if a.browser == nil || !a.browser.enabled {
		return nil, invalidParamsErr("browser bridge is disabled on this agent")
	}
	conns := a.browser.readyConns()
	out := &protocol.BrowserTabsResult{Tabs: []protocol.BrowserTab{}}
	for _, c := range conns {
		raw, err := c.request(ctx, "tabs.list", nil)
		if err != nil {
			continue
		}
		var list []extTabPayload
		if err := json.Unmarshal(raw, &list); err != nil {
			continue
		}
		c.mu.Lock()
		bName := c.browser
		c.tabs = make(map[int]protocol.BrowserTab, len(list))
		for _, item := range list {
			pt := item.toProtocol(c.id, bName)
			c.tabs[pt.TabID] = pt
			out.Tabs = append(out.Tabs, pt)
		}
		c.mu.Unlock()
	}
	return out, nil
}

func (a *Agent) BrowserOpen(ctx context.Context, p protocol.BrowserOpenParams) (*protocol.BrowserTab, error) {
	conn, err := a.browser.resolveConn(p.BrowserID)
	if err != nil {
		return nil, notFoundErr(err.Error())
	}
	active := true
	if p.Active != nil {
		active = *p.Active
	}
	raw, err := conn.request(ctx, "tabs.create", map[string]any{
		"url":    strings.TrimSpace(p.URL),
		"active": active,
	})
	if err != nil {
		return nil, internalErr(err.Error())
	}
	var tab extTabPayload
	if err := json.Unmarshal(raw, &tab); err != nil {
		return nil, internalErr(fmt.Sprintf("decode tab: %v", err))
	}
	conn.mu.Lock()
	pt := tab.toProtocol(conn.id, conn.browser)
	conn.tabs[pt.TabID] = pt
	conn.mu.Unlock()
	conn.ensureObserved(ctx, pt.TabID)
	return &pt, nil
}

func (a *Agent) BrowserClose(ctx context.Context, p protocol.BrowserTabParams) (*protocol.BrowserActionResult, error) {
	if p.TabID <= 0 {
		return nil, invalidParamsErr("tab_id is required")
	}
	conn, err := a.browser.resolveConnForTab(p.BrowserID, p.TabID)
	if err != nil {
		return nil, notFoundErr(err.Error())
	}
	if _, err := conn.request(ctx, "tabs.close", map[string]any{"tabId": p.TabID}); err != nil {
		return nil, internalErr(err.Error())
	}
	conn.mu.Lock()
	delete(conn.tabs, p.TabID)
	delete(conn.records, p.TabID)
	conn.mu.Unlock()
	return &protocol.BrowserActionResult{OK: true, TabID: p.TabID, Message: "tab closed"}, nil
}

func (a *Agent) BrowserNavigate(ctx context.Context, p protocol.BrowserNavigateParams) (*protocol.BrowserActionResult, error) {
	if p.TabID <= 0 {
		return nil, invalidParamsErr("tab_id is required")
	}
	conn, err := a.browser.resolveConnForTab(p.BrowserID, p.TabID)
	if err != nil {
		return nil, notFoundErr(err.Error())
	}
	conn.ensureObserved(ctx, p.TabID)

	urlStr := strings.TrimSpace(p.URL)
	action := strings.ToLower(strings.TrimSpace(p.Action))

	switch {
	case urlStr != "":
		if _, err := conn.cdp(ctx, p.TabID, "", "Page.navigate", map[string]any{"url": urlStr}); err != nil {
			return nil, internalErr(err.Error())
		}
	case action == "reload":
		if _, err := conn.cdp(ctx, p.TabID, "", "Page.reload", nil); err != nil {
			return nil, internalErr(err.Error())
		}
	case action == "back":
		if _, err := cdpEvalJSON(ctx, conn, p.TabID, "history.back()"); err != nil {
			return nil, internalErr(err.Error())
		}
	case action == "forward":
		if _, err := cdpEvalJSON(ctx, conn, p.TabID, "history.forward()"); err != nil {
			return nil, internalErr(err.Error())
		}
	default:
		return nil, invalidParamsErr("either url or action (back|forward|reload) is required")
	}

	waitForDocumentReady(ctx, conn, p.TabID, 5*time.Second)
	return &protocol.BrowserActionResult{OK: true, TabID: p.TabID, Message: "navigated"}, nil
}

const browserSnapshotJS = `((maxElements, includeText) => {
  const refs = Object.create(null);
  let seq = 0;
  const elements = [];
  const interactiveSel = 'a[href],button,input,textarea,select,summary,[role="button"],[role="link"],[role="textbox"],[role="checkbox"],[role="radio"],[role="tab"],[role="menuitem"],[role="combobox"],[role="switch"],[contenteditable="true"],[tabindex]:not([tabindex="-1"])';

  function isVisible(el) {
    if (!el || !el.getBoundingClientRect) return false;
    const style = window.getComputedStyle(el);
    if (!style || style.display === 'none' || style.visibility === 'hidden' || parseFloat(style.opacity) === 0) return false;
    const rect = el.getBoundingClientRect();
    return rect.width > 0.5 && rect.height > 0.5;
  }

  function labelOf(el) {
    const aria = el.getAttribute('aria-label');
    if (aria && aria.trim()) return aria.trim().slice(0, 140);
    const labelledBy = el.getAttribute('aria-labelledby');
    if (labelledBy) {
      const txt = labelledBy.split(/\s+/).map(id => {
        const n = document.getElementById(id);
        return n ? (n.innerText || n.textContent || '').trim() : '';
      }).filter(Boolean).join(' ');
      if (txt) return txt.slice(0, 140);
    }
    if (el.id) {
      const lbl = document.querySelector('label[for="' + CSS.escape(el.id) + '"]');
      if (lbl && (lbl.innerText || lbl.textContent)) return (lbl.innerText || lbl.textContent).trim().slice(0, 140);
    }
    const title = el.getAttribute('title') || el.getAttribute('alt') || el.getAttribute('placeholder');
    const txt = (el.innerText || el.textContent || '').replace(/\s+/g, ' ').trim();
    return (txt || title || '').slice(0, 140);
  }

  function collect(root) {
    if (!root || elements.length >= maxElements) return;
    const nodes = root.querySelectorAll(interactiveSel);
    for (const el of nodes) {
      if (elements.length >= maxElements) break;
      if (!isVisible(el)) continue;
      const rect = el.getBoundingClientRect();
      const ref = 'e' + (++seq);
      refs[ref] = el;
      const tag = el.tagName.toLowerCase();
      const item = {
        ref,
        tag,
        role: el.getAttribute('role') || '',
        type: (el.getAttribute('type') || '').toLowerCase(),
        name: labelOf(el),
        placeholder: el.getAttribute('placeholder') || '',
        href: tag === 'a' ? (el.href || '').slice(0, 200) : '',
        disabled: !!el.disabled || el.getAttribute('aria-disabled') === 'true',
        x: Math.round(rect.left + rect.width / 2),
        y: Math.round(rect.top + rect.height / 2),
        width: Math.round(rect.width),
        height: Math.round(rect.height),
      };
      if (tag === 'input' || tag === 'textarea' || tag === 'select') {
        if (item.type === 'checkbox' || item.type === 'radio') {
          item.checked = !!el.checked;
        } else if (item.type !== 'password') {
          item.value = String(el.value || '').slice(0, 200);
        }
      }
      elements.push(item);
    }
    // Walk open shadow roots
    const all = root.querySelectorAll('*');
    for (const node of all) {
      if (elements.length >= maxElements) break;
      if (node.shadowRoot) collect(node.shadowRoot);
    }
  }

  collect(document);
  window.__remkitRefs = refs;
  const out = {
    url: location.href,
    title: document.title || '',
    viewport_w: window.innerWidth || 0,
    viewport_h: window.innerHeight || 0,
    scroll_x: Math.round(window.scrollX || 0),
    scroll_y: Math.round(window.scrollY || 0),
    elements,
  };
  if (includeText && document.body) {
    out.text_excerpt = (document.body.innerText || '').replace(/\n{3,}/g, '\n\n').trim().slice(0, 4000);
  }
  return out;
})`

func (a *Agent) BrowserSnapshot(ctx context.Context, p protocol.BrowserSnapshotParams) (*protocol.BrowserSnapshotResult, error) {
	if p.TabID <= 0 {
		return nil, invalidParamsErr("tab_id is required")
	}
	conn, err := a.browser.resolveConnForTab(p.BrowserID, p.TabID)
	if err != nil {
		return nil, notFoundErr(err.Error())
	}
	conn.ensureObserved(ctx, p.TabID)

	maxEl := p.MaxElements
	if maxEl <= 0 {
		maxEl = 150
	}
	if maxEl > 500 {
		maxEl = 500
	}
	expr := fmt.Sprintf("%s(%d, %v)", browserSnapshotJS, maxEl, p.IncludeText)
	rawVal, err := cdpEvalJSON(ctx, conn, p.TabID, expr)
	if err != nil {
		return nil, internalErr(err.Error())
	}
	var res protocol.BrowserSnapshotResult
	if err := json.Unmarshal(rawVal, &res); err != nil {
		return nil, internalErr(fmt.Sprintf("decode snapshot: %v", err))
	}
	res.TabID = p.TabID
	if res.Elements == nil {
		res.Elements = []protocol.BrowserElement{}
	}
	return &res, nil
}

func (a *Agent) BrowserScreenshot(ctx context.Context, p protocol.BrowserScreenshotParams) (*protocol.BrowserScreenshotResult, error) {
	if p.TabID <= 0 {
		return nil, invalidParamsErr("tab_id is required")
	}
	conn, err := a.browser.resolveConnForTab(p.BrowserID, p.TabID)
	if err != nil {
		return nil, notFoundErr(err.Error())
	}
	conn.ensureObserved(ctx, p.TabID)

	format := strings.ToLower(strings.TrimSpace(p.Format))
	if format == "" || format == "png" {
		format = "png"
	} else if format == "jpg" || format == "jpeg" {
		format = "jpeg"
	} else {
		return nil, invalidParamsErr("format must be 'png' or 'jpeg'")
	}

	params := map[string]any{"format": format}
	if format == "jpeg" {
		q := p.Quality
		if q <= 0 || q > 100 {
			q = 82
		}
		params["quality"] = q
	}
	if p.FullPage {
		params["captureBeyondViewport"] = true
	}

	raw, err := conn.cdp(ctx, p.TabID, "", "Page.captureScreenshot", params)
	if err != nil {
		return nil, internalErr(err.Error())
	}
	var shot struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(raw, &shot); err != nil || shot.Data == "" {
		return nil, internalErr("empty screenshot returned by browser")
	}
	decoded, err := base64.StdEncoding.DecodeString(shot.Data)
	if err != nil {
		return nil, internalErr(fmt.Sprintf("decode screenshot base64: %v", err))
	}

	mime := "image/png"
	if format == "jpeg" {
		mime = "image/jpeg"
	}
	conn.mu.RLock()
	tabInfo := conn.tabs[p.TabID]
	conn.mu.RUnlock()

	return &protocol.BrowserScreenshotResult{
		TabID:      p.TabID,
		URL:        tabInfo.URL,
		Title:      tabInfo.Title,
		Format:     format,
		MimeType:   mime,
		DataBase64: shot.Data,
		Bytes:      len(decoded),
	}, nil
}

func (a *Agent) BrowserClick(ctx context.Context, p protocol.BrowserClickParams) (*protocol.BrowserActionResult, error) {
	if p.TabID <= 0 {
		return nil, invalidParamsErr("tab_id is required")
	}
	conn, err := a.browser.resolveConnForTab(p.BrowserID, p.TabID)
	if err != nil {
		return nil, notFoundErr(err.Error())
	}
	conn.ensureObserved(ctx, p.TabID)

	var x, y float64
	if strings.TrimSpace(p.Ref) != "" || strings.TrimSpace(p.Selector) != "" {
		cx, cy, err := resolveElementPoint(ctx, conn, p.TabID, p.Ref, p.Selector)
		if err != nil {
			return nil, err
		}
		x, y = cx, cy
	} else if p.X != nil && p.Y != nil {
		x, y = *p.X, *p.Y
	} else {
		return nil, invalidParamsErr("ref, selector, or both x and y are required")
	}

	button := strings.ToLower(strings.TrimSpace(p.Button))
	if button == "" {
		button = "left"
	}
	if button != "left" && button != "right" && button != "middle" {
		return nil, invalidParamsErr("button must be left, right, or middle")
	}
	clicks := p.ClickCount
	if clicks <= 0 {
		clicks = 1
	}

	if _, err := conn.cdp(ctx, p.TabID, "", "Input.dispatchMouseEvent", map[string]any{
		"type": "mouseMoved",
		"x":    x,
		"y":    y,
	}); err != nil {
		return nil, internalErr(err.Error())
	}
	for i := 1; i <= clicks; i++ {
		if _, err := conn.cdp(ctx, p.TabID, "", "Input.dispatchMouseEvent", map[string]any{
			"type":       "mousePressed",
			"x":          x,
			"y":          y,
			"button":     button,
			"clickCount": i,
		}); err != nil {
			return nil, internalErr(err.Error())
		}
		if _, err := conn.cdp(ctx, p.TabID, "", "Input.dispatchMouseEvent", map[string]any{
			"type":       "mouseReleased",
			"x":          x,
			"y":          y,
			"button":     button,
			"clickCount": i,
		}); err != nil {
			return nil, internalErr(err.Error())
		}
	}

	return &protocol.BrowserActionResult{
		OK:      true,
		TabID:   p.TabID,
		Message: fmt.Sprintf("clicked (%d, %d)", int(x), int(y)),
	}, nil
}

func (a *Agent) BrowserType(ctx context.Context, p protocol.BrowserTypeParams) (*protocol.BrowserActionResult, error) {
	if p.TabID <= 0 {
		return nil, invalidParamsErr("tab_id is required")
	}
	conn, err := a.browser.resolveConnForTab(p.BrowserID, p.TabID)
	if err != nil {
		return nil, notFoundErr(err.Error())
	}
	conn.ensureObserved(ctx, p.TabID)

	if strings.TrimSpace(p.Ref) != "" || strings.TrimSpace(p.Selector) != "" {
		refJSON, _ := json.Marshal(strings.TrimSpace(p.Ref))
		selJSON, _ := json.Marshal(strings.TrimSpace(p.Selector))
		focusExpr := fmt.Sprintf(`(() => {
  const ref = %s;
  const sel = %s;
  const el = ref ? (window.__remkitRefs && window.__remkitRefs[ref]) : document.querySelector(sel);
  if (!el) return { ok: false, error: 'element not found' };
  el.scrollIntoView({ block: 'center', inline: 'center', behavior: 'instant' });
  el.focus();
  if (%v) {
    if ('value' in el) {
      const proto = Object.getPrototypeOf(el);
      const desc = Object.getOwnPropertyDescriptor(proto, 'value');
      if (desc && desc.set) desc.set.call(el, '');
      else el.value = '';
      el.dispatchEvent(new Event('input', { bubbles: true }));
    } else if (el.isContentEditable) {
      el.textContent = '';
    }
  }
  return { ok: true };
})()`, string(refJSON), string(selJSON), p.Clear)

		raw, err := cdpEvalJSON(ctx, conn, p.TabID, focusExpr)
		if err != nil {
			return nil, internalErr(err.Error())
		}
		var fr struct {
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &fr) == nil && !fr.OK {
			return nil, notFoundErr(fr.Error)
		}
	} else if p.Clear {
		// Select all + backspace on currently focused element
		_ = dispatchCDPKeyChord(ctx, conn, p.TabID, "Control+a")
		_ = dispatchCDPKeyChord(ctx, conn, p.TabID, "Backspace")
	}

	if p.Text != "" {
		if _, err := conn.cdp(ctx, p.TabID, "", "Input.insertText", map[string]any{"text": p.Text}); err != nil {
			return nil, internalErr(err.Error())
		}
	}
	if p.Submit {
		if err := dispatchCDPKeyChord(ctx, conn, p.TabID, "Enter"); err != nil {
			return nil, internalErr(err.Error())
		}
	}

	return &protocol.BrowserActionResult{OK: true, TabID: p.TabID, Message: "typed text"}, nil
}

func (a *Agent) BrowserPress(ctx context.Context, p protocol.BrowserPressParams) (*protocol.BrowserActionResult, error) {
	if p.TabID <= 0 {
		return nil, invalidParamsErr("tab_id is required")
	}
	if strings.TrimSpace(p.Key) == "" {
		return nil, invalidParamsErr("key is required")
	}
	conn, err := a.browser.resolveConnForTab(p.BrowserID, p.TabID)
	if err != nil {
		return nil, notFoundErr(err.Error())
	}
	conn.ensureObserved(ctx, p.TabID)

	if err := dispatchCDPKeyChord(ctx, conn, p.TabID, p.Key); err != nil {
		return nil, internalErr(err.Error())
	}
	return &protocol.BrowserActionResult{OK: true, TabID: p.TabID, Message: "pressed " + p.Key}, nil
}

func (a *Agent) BrowserScroll(ctx context.Context, p protocol.BrowserScrollParams) (*protocol.BrowserActionResult, error) {
	if p.TabID <= 0 {
		return nil, invalidParamsErr("tab_id is required")
	}
	conn, err := a.browser.resolveConnForTab(p.BrowserID, p.TabID)
	if err != nil {
		return nil, notFoundErr(err.Error())
	}
	conn.ensureObserved(ctx, p.TabID)

	dir := strings.ToLower(strings.TrimSpace(p.Direction))
	if dir == "" {
		dir = "down"
	}
	amount := p.Amount
	if amount <= 0 {
		amount = 500
	}
	var dx, dy int
	switch dir {
	case "down":
		dy = amount
	case "up":
		dy = -amount
	case "right":
		dx = amount
	case "left":
		dx = -amount
	default:
		return nil, invalidParamsErr("direction must be up, down, left, or right")
	}

	refJSON, _ := json.Marshal(strings.TrimSpace(p.Ref))
	selJSON, _ := json.Marshal(strings.TrimSpace(p.Selector))
	expr := fmt.Sprintf(`(() => {
  const ref = %s;
  const sel = %s;
  if (ref || sel) {
    const el = ref ? (window.__remkitRefs && window.__remkitRefs[ref]) : document.querySelector(sel);
    if (!el) return { ok: false, error: 'element not found' };
    el.scrollBy(%d, %d);
    return { ok: true, x: el.scrollLeft, y: el.scrollTop };
  }
  window.scrollBy(%d, %d);
  return { ok: true, x: Math.round(window.scrollX), y: Math.round(window.scrollY) };
})()`, string(refJSON), string(selJSON), dx, dy, dx, dy)

	raw, err := cdpEvalJSON(ctx, conn, p.TabID, expr)
	if err != nil {
		return nil, internalErr(err.Error())
	}
	var sr struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
		X     int    `json:"x"`
		Y     int    `json:"y"`
	}
	if json.Unmarshal(raw, &sr) == nil && !sr.OK {
		return nil, notFoundErr(sr.Error)
	}
	return &protocol.BrowserActionResult{OK: true, TabID: p.TabID, Message: fmt.Sprintf("scrolled %s (pos %d,%d)", dir, sr.X, sr.Y)}, nil
}

func (a *Agent) BrowserEvaluate(ctx context.Context, p protocol.BrowserEvalParams) (*protocol.BrowserEvalResult, error) {
	if p.TabID <= 0 {
		return nil, invalidParamsErr("tab_id is required")
	}
	if strings.TrimSpace(p.Expression) == "" {
		return nil, invalidParamsErr("expression is required")
	}
	conn, err := a.browser.resolveConnForTab(p.BrowserID, p.TabID)
	if err != nil {
		return nil, notFoundErr(err.Error())
	}
	conn.ensureObserved(ctx, p.TabID)

	raw, err := conn.cdp(ctx, p.TabID, "", "Runtime.evaluate", map[string]any{
		"expression":    p.Expression,
		"returnByValue": true,
		"awaitPromise":  true,
	})
	if err != nil {
		return nil, internalErr(err.Error())
	}
	var evalResp struct {
		Result struct {
			Type        string          `json:"type"`
			Value       json.RawMessage `json:"value"`
			Description string          `json:"description"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception *struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(raw, &evalResp); err != nil {
		return nil, internalErr(fmt.Sprintf("decode evaluate response: %v", err))
	}
	out := &protocol.BrowserEvalResult{
		TabID: p.TabID,
		Type:  evalResp.Result.Type,
		Value: evalResp.Result.Value,
	}
	if evalResp.ExceptionDetails != nil {
		out.Exception = evalResp.ExceptionDetails.Text
		if evalResp.ExceptionDetails.Exception != nil && evalResp.ExceptionDetails.Exception.Description != "" {
			out.Exception = evalResp.ExceptionDetails.Exception.Description
		}
	}
	return out, nil
}

func (a *Agent) BrowserConsole(ctx context.Context, p protocol.BrowserConsoleParams) (*protocol.BrowserConsoleResult, error) {
	if p.TabID <= 0 {
		return nil, invalidParamsErr("tab_id is required")
	}
	conn, err := a.browser.resolveConnForTab(p.BrowserID, p.TabID)
	if err != nil {
		return nil, notFoundErr(err.Error())
	}
	conn.ensureObserved(ctx, p.TabID)

	rec := conn.recordForTab(p.TabID)
	rec.mu.Lock()
	all := append([]protocol.BrowserConsoleEntry(nil), rec.console...)
	if p.Clear {
		rec.console = nil
	}
	rec.mu.Unlock()

	levelFilter := strings.ToLower(strings.TrimSpace(p.Level))
	var filtered []protocol.BrowserConsoleEntry
	for _, e := range all {
		if levelFilter != "" && !strings.EqualFold(e.Level, levelFilter) {
			continue
		}
		filtered = append(filtered, e)
	}
	limit := p.Limit
	if limit <= 0 {
		limit = 50
	}
	if len(filtered) > limit {
		filtered = filtered[len(filtered)-limit:]
	}
	if filtered == nil {
		filtered = []protocol.BrowserConsoleEntry{}
	}
	return &protocol.BrowserConsoleResult{TabID: p.TabID, Entries: filtered}, nil
}

func (a *Agent) BrowserNetwork(ctx context.Context, p protocol.BrowserNetworkParams) (*protocol.BrowserNetworkResult, error) {
	if p.TabID <= 0 {
		return nil, invalidParamsErr("tab_id is required")
	}
	conn, err := a.browser.resolveConnForTab(p.BrowserID, p.TabID)
	if err != nil {
		return nil, notFoundErr(err.Error())
	}
	conn.ensureObserved(ctx, p.TabID)

	rec := conn.recordForTab(p.TabID)
	rec.mu.Lock()
	var copied []protocol.BrowserNetworkEntry
	for _, e := range rec.network {
		copied = append(copied, *e)
	}
	if p.Clear {
		rec.network = nil
		rec.netByID = make(map[string]*protocol.BrowserNetworkEntry)
	}
	rec.mu.Unlock()

	sub := strings.ToLower(strings.TrimSpace(p.URLContains))
	var filtered []protocol.BrowserNetworkEntry
	for _, e := range copied {
		if p.FailedOnly && !e.Failed {
			continue
		}
		if sub != "" && !strings.Contains(strings.ToLower(e.URL), sub) {
			continue
		}
		filtered = append(filtered, e)
	}
	limit := p.Limit
	if limit <= 0 {
		limit = 50
	}
	if len(filtered) > limit {
		filtered = filtered[len(filtered)-limit:]
	}
	if filtered == nil {
		filtered = []protocol.BrowserNetworkEntry{}
	}
	return &protocol.BrowserNetworkResult{TabID: p.TabID, Entries: filtered}, nil
}

func (a *Agent) BrowserCDP(ctx context.Context, p protocol.BrowserCDPParams) (json.RawMessage, error) {
	if p.TabID <= 0 {
		return nil, invalidParamsErr("tab_id is required")
	}
	if strings.TrimSpace(p.Method) == "" {
		return nil, invalidParamsErr("method is required")
	}
	conn, err := a.browser.resolveConnForTab(p.BrowserID, p.TabID)
	if err != nil {
		return nil, notFoundErr(err.Error())
	}
	var cdpParams any
	if len(p.Params) > 0 && string(p.Params) != "null" {
		if err := json.Unmarshal(p.Params, &cdpParams); err != nil {
			return nil, invalidParamsErr(fmt.Sprintf("invalid params JSON: %v", err))
		}
	}
	res, err := conn.cdp(ctx, p.TabID, p.SessionID, p.Method, cdpParams)
	if err != nil {
		return nil, internalErr(err.Error())
	}
	if len(res) == 0 {
		return json.RawMessage(`{}`), nil
	}
	return res, nil
}

func cdpEvalJSON(ctx context.Context, conn *browserConn, tabID int, expr string) (json.RawMessage, error) {
	raw, err := conn.cdp(ctx, tabID, "", "Runtime.evaluate", map[string]any{
		"expression":    expr,
		"returnByValue": true,
		"awaitPromise":  true,
	})
	if err != nil {
		return nil, err
	}
	var resp struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception *struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}
	if resp.ExceptionDetails != nil {
		msg := resp.ExceptionDetails.Text
		if resp.ExceptionDetails.Exception != nil && resp.ExceptionDetails.Exception.Description != "" {
			msg = resp.ExceptionDetails.Exception.Description
		}
		return nil, fmt.Errorf("js exception: %s", msg)
	}
	return resp.Result.Value, nil
}

func resolveElementPoint(ctx context.Context, conn *browserConn, tabID int, ref, selector string) (float64, float64, error) {
	refJSON, _ := json.Marshal(strings.TrimSpace(ref))
	selJSON, _ := json.Marshal(strings.TrimSpace(selector))
	expr := fmt.Sprintf(`(() => {
  const ref = %s;
  const sel = %s;
  const el = ref ? (window.__remkitRefs && window.__remkitRefs[ref]) : document.querySelector(sel);
  if (!el) return { ok: false, error: 'element not found (call browser_snapshot again if page changed)' };
  el.scrollIntoView({ block: 'center', inline: 'center', behavior: 'instant' });
  const r = el.getBoundingClientRect();
  return { ok: true, x: r.left + r.width / 2, y: r.top + r.height / 2 };
})()`, string(refJSON), string(selJSON))
	raw, err := cdpEvalJSON(ctx, conn, tabID, expr)
	if err != nil {
		return 0, 0, internalErr(err.Error())
	}
	var pt struct {
		OK    bool    `json:"ok"`
		Error string  `json:"error"`
		X     float64 `json:"x"`
		Y     float64 `json:"y"`
	}
	if err := json.Unmarshal(raw, &pt); err != nil {
		return 0, 0, internalErr(err.Error())
	}
	if !pt.OK {
		return 0, 0, notFoundErr(pt.Error)
	}
	return pt.X, pt.Y, nil
}

func waitForDocumentReady(ctx context.Context, conn *browserConn, tabID int, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	time.Sleep(250 * time.Millisecond)
	for time.Now().Before(deadline) {
		raw, err := cdpEvalJSON(ctx, conn, tabID, "document.readyState")
		if err == nil {
			var state string
			if json.Unmarshal(raw, &state) == nil && (state == "interactive" || state == "complete") {
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(200 * time.Millisecond):
		}
	}
}

type cdpKeySpec struct {
	key  string
	code string
	vk   int
	text string
}

var namedCDPKeys = map[string]cdpKeySpec{
	"enter":      {key: "Enter", code: "Enter", vk: 13, text: "\r"},
	"return":     {key: "Enter", code: "Enter", vk: 13, text: "\r"},
	"tab":        {key: "Tab", code: "Tab", vk: 9},
	"escape":     {key: "Escape", code: "Escape", vk: 27},
	"esc":        {key: "Escape", code: "Escape", vk: 27},
	"backspace":  {key: "Backspace", code: "Backspace", vk: 8},
	"delete":     {key: "Delete", code: "Delete", vk: 46},
	"space":      {key: " ", code: "Space", vk: 32, text: " "},
	"arrowup":    {key: "ArrowUp", code: "ArrowUp", vk: 38},
	"arrowdown":  {key: "ArrowDown", code: "ArrowDown", vk: 40},
	"arrowleft":  {key: "ArrowLeft", code: "ArrowLeft", vk: 37},
	"arrowright": {key: "ArrowRight", code: "ArrowRight", vk: 39},
	"home":       {key: "Home", code: "Home", vk: 36},
	"end":        {key: "End", code: "End", vk: 35},
	"pageup":     {key: "PageUp", code: "PageUp", vk: 33},
	"pagedown":   {key: "PageDown", code: "PageDown", vk: 34},
}

func dispatchCDPKeyChord(ctx context.Context, conn *browserConn, tabID int, chord string) error {
	parts := strings.Split(strings.TrimSpace(chord), "+")
	modifiers := 0 // CDP bitmask: Alt=1, Ctrl=2, Meta=4, Shift=8
	keyPart := ""
	for _, raw := range parts {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		switch strings.ToLower(p) {
		case "alt", "option":
			modifiers |= 1
		case "ctrl", "control":
			modifiers |= 2
		case "meta", "cmd", "command":
			modifiers |= 4
		case "shift":
			modifiers |= 8
		default:
			keyPart = p
		}
	}
	if keyPart == "" {
		return fmt.Errorf("invalid key chord %q", chord)
	}

	spec, ok := namedCDPKeys[strings.ToLower(keyPart)]
	if !ok {
		spec = cdpKeySpec{key: keyPart, text: keyPart}
		if len(keyPart) == 1 {
			r := keyPart[0]
			if r >= 'a' && r <= 'z' {
				spec.code = "Key" + strings.ToUpper(keyPart)
				spec.vk = int(strings.ToUpper(keyPart)[0])
			} else if r >= 'A' && r <= 'Z' {
				spec.code = "Key" + keyPart
				spec.vk = int(r)
			} else if r >= '0' && r <= '9' {
				spec.code = "Digit" + keyPart
				spec.vk = int(r)
			}
		}
	}

	downParams := map[string]any{
		"type":      "keyDown",
		"key":       spec.key,
		"modifiers": modifiers,
	}
	if spec.code != "" {
		downParams["code"] = spec.code
	}
	if spec.vk != 0 {
		downParams["windowsVirtualKeyCode"] = spec.vk
	}
	if spec.text != "" && (modifiers&(1|2|4)) == 0 {
		downParams["text"] = spec.text
	}
	if _, err := conn.cdp(ctx, tabID, "", "Input.dispatchKeyEvent", downParams); err != nil {
		return err
	}

	upParams := map[string]any{
		"type":      "keyUp",
		"key":       spec.key,
		"modifiers": modifiers,
	}
	if spec.code != "" {
		upParams["code"] = spec.code
	}
	if spec.vk != 0 {
		upParams["windowsVirtualKeyCode"] = spec.vk
	}
	_, err := conn.cdp(ctx, tabID, "", "Input.dispatchKeyEvent", upParams)
	return err
}
