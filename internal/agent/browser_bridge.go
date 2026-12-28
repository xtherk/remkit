package agent

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"remkit/internal/protocol"
	"remkit/internal/security"
)

const (
	browserMaxFrameBytes = 64 * 1024 * 1024
	browserMaxLogEntries = 200
	browserRPCTimeout    = 30 * time.Second
)

func readNativeFrame(r io.Reader) ([]byte, error) {
	var lenBuf [4]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return nil, err
	}
	n := binary.LittleEndian.Uint32(lenBuf[:])
	if n > browserMaxFrameBytes {
		return nil, fmt.Errorf("native message too large: %d bytes", n)
	}
	buf := make([]byte, n)
	if n > 0 {
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
	}
	return buf, nil
}

func writeNativeFrame(w io.Writer, payload []byte) error {
	if len(payload) > browserMaxFrameBytes {
		return fmt.Errorf("native message too large: %d bytes", len(payload))
	}
	var lenBuf [4]byte
	binary.LittleEndian.PutUint32(lenBuf[:], uint32(len(payload)))
	if _, err := w.Write(lenBuf[:]); err != nil {
		return err
	}
	if len(payload) > 0 {
		if _, err := w.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

type browserTabRecord struct {
	mu       sync.Mutex
	observed bool
	console  []protocol.BrowserConsoleEntry
	network  []*protocol.BrowserNetworkEntry
	netByID  map[string]*protocol.BrowserNetworkEntry
}

func newBrowserTabRecord() *browserTabRecord {
	return &browserTabRecord{
		netByID: make(map[string]*protocol.BrowserNetworkEntry),
	}
}

func (r *browserTabRecord) addConsole(e protocol.BrowserConsoleEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.console = append(r.console, e)
	if len(r.console) > browserMaxLogEntries {
		r.console = r.console[len(r.console)-browserMaxLogEntries:]
	}
}

func (r *browserTabRecord) upsertNetwork(reqID string, fn func(*protocol.BrowserNetworkEntry)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ent, ok := r.netByID[reqID]
	if !ok {
		ent = &protocol.BrowserNetworkEntry{RequestID: reqID, Time: time.Now()}
		r.netByID[reqID] = ent
		r.network = append(r.network, ent)
		if len(r.network) > browserMaxLogEntries {
			evicted := r.network[0]
			r.network = r.network[1:]
			delete(r.netByID, evicted.RequestID)
		}
	}
	fn(ent)
}

type browserRPCResponse struct {
	result json.RawMessage
	err    error
}

type browserConn struct {
	id         int
	source     string // "remkit" | "baocode"
	conn       net.Conn
	executable string

	writeMu sync.Mutex

	mu         sync.RWMutex
	ready      bool
	browser    string
	engine     string
	version    string
	fileAccess *bool
	tabs       map[int]protocol.BrowserTab
	records    map[int]*browserTabRecord

	pendingMu sync.Mutex
	nextReqID atomic.Int64
	pending   map[int64]chan browserRPCResponse
	closed    bool
}

func newBrowserConn(id int, source string, conn net.Conn, executable string) *browserConn {
	return &browserConn{
		id:         id,
		source:     source,
		conn:       conn,
		executable: executable,
		tabs:       make(map[int]protocol.BrowserTab),
		records:    make(map[int]*browserTabRecord),
		pending:    make(map[int64]chan browserRPCResponse),
	}
}

func (c *browserConn) sendJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return writeNativeFrame(c.conn, b)
}

func (c *browserConn) close() {
	c.pendingMu.Lock()
	if !c.closed {
		c.closed = true
		for id, ch := range c.pending {
			ch <- browserRPCResponse{err: errors.New("browser connection closed")}
			delete(c.pending, id)
		}
	}
	c.pendingMu.Unlock()
	_ = c.conn.Close()
}

func (c *browserConn) recordForTab(tabID int) *browserTabRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	rec, ok := c.records[tabID]
	if !ok {
		rec = newBrowserTabRecord()
		c.records[tabID] = rec
	}
	return rec
}

func (c *browserConn) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.nextReqID.Add(1)
	ch := make(chan browserRPCResponse, 1)

	c.pendingMu.Lock()
	if c.closed {
		c.pendingMu.Unlock()
		return nil, errors.New("browser connection closed")
	}
	c.pending[id] = ch
	c.pendingMu.Unlock()

	cleanup := func() {
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
	}

	req := map[string]any{
		"id":     id,
		"method": method,
		"params": params,
	}
	if params == nil {
		req["params"] = map[string]any{}
	}
	if err := c.sendJSON(req); err != nil {
		cleanup()
		return nil, err
	}

	timer := time.NewTimer(browserRPCTimeout)
	defer timer.Stop()

	select {
	case resp := <-ch:
		return resp.result, resp.err
	case <-ctx.Done():
		cleanup()
		return nil, ctx.Err()
	case <-timer.C:
		cleanup()
		return nil, fmt.Errorf("browser request %q timed out", method)
	}
}

func (c *browserConn) cdp(ctx context.Context, tabID int, sessionID, method string, params any) (json.RawMessage, error) {
	reqParams := map[string]any{
		"tabId":  tabID,
		"method": method,
	}
	if sessionID != "" {
		reqParams["sessionId"] = sessionID
	}
	if params != nil {
		reqParams["params"] = params
	} else {
		reqParams["params"] = map[string]any{}
	}
	return c.request(ctx, "cdp", reqParams)
}

func (c *browserConn) ensureObserved(ctx context.Context, tabID int) {
	rec := c.recordForTab(tabID)
	rec.mu.Lock()
	already := rec.observed
	rec.observed = true
	rec.mu.Unlock()
	if already {
		return
	}
	_, _ = c.cdp(ctx, tabID, "", "Runtime.enable", nil)
	_, _ = c.cdp(ctx, tabID, "", "Log.enable", nil)
	_, _ = c.cdp(ctx, tabID, "", "Network.enable", nil)
	_, _ = c.cdp(ctx, tabID, "", "Page.enable", nil)
}

func (c *browserConn) handleIncoming(raw []byte) {
	var msg struct {
		Type       string          `json:"type"`
		ID         *int64          `json:"id"`
		Result     json.RawMessage `json:"result"`
		Error      string          `json:"error"`
		Event      string          `json:"event"`
		Protocol   int             `json:"protocol"`
		Browser    string          `json:"browser"`
		Engine     string          `json:"engine"`
		Version    string          `json:"version"`
		FileAccess *bool           `json:"fileAccess"`
		TabID      int             `json:"tabId"`
		Method     string          `json:"method"`
		Params     json.RawMessage `json:"params"`
		Tab        *extTabPayload  `json:"tab"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		return
	}

	if msg.ID != nil {
		c.pendingMu.Lock()
		ch, ok := c.pending[*msg.ID]
		if ok {
			delete(c.pending, *msg.ID)
		}
		c.pendingMu.Unlock()
		if ok {
			if msg.Error != "" {
				ch <- browserRPCResponse{err: errors.New(msg.Error)}
			} else {
				ch <- browserRPCResponse{result: msg.Result}
			}
		}
		return
	}

	switch msg.Type {
	case "hello":
		c.mu.Lock()
		c.ready = (msg.Protocol == 1)
		if strings.TrimSpace(msg.Browser) != "" {
			c.browser = msg.Browser
		} else {
			c.browser = "Chromium"
		}
		c.engine = msg.Engine
		c.version = msg.Version
		c.fileAccess = msg.FileAccess
		c.mu.Unlock()

	case "event":
		switch msg.Event {
		case "tab":
			if msg.Tab != nil {
				c.mu.Lock()
				c.tabs[msg.Tab.TabID] = msg.Tab.toProtocol(c.id, c.browser)
				c.mu.Unlock()
			}
		case "closed", "unshared":
			c.mu.Lock()
			delete(c.tabs, msg.TabID)
			delete(c.records, msg.TabID)
			c.mu.Unlock()
		case "detached":
			c.mu.Lock()
			if rec, ok := c.records[msg.TabID]; ok {
				rec.mu.Lock()
				rec.observed = false
				rec.mu.Unlock()
			}
			c.mu.Unlock()
		case "cdp":
			c.handleCDPEvent(msg.TabID, msg.Method, msg.Params)
		}
	}
}

func (c *browserConn) handleCDPEvent(tabID int, method string, raw json.RawMessage) {
	if tabID <= 0 {
		return
	}
	rec := c.recordForTab(tabID)
	switch method {
	case "Runtime.consoleAPICalled":
		var p struct {
			Type string `json:"type"`
			Args []struct {
				Type        string          `json:"type"`
				Value       json.RawMessage `json:"value"`
				Description string          `json:"description"`
			} `json:"args"`
		}
		if json.Unmarshal(raw, &p) == nil {
			var parts []string
			for _, a := range p.Args {
				if a.Description != "" {
					parts = append(parts, a.Description)
				} else if len(a.Value) > 0 {
					var s string
					if json.Unmarshal(a.Value, &s) == nil {
						parts = append(parts, s)
					} else {
						parts = append(parts, string(a.Value))
					}
				} else {
					parts = append(parts, a.Type)
				}
			}
			rec.addConsole(protocol.BrowserConsoleEntry{
				Time:   time.Now(),
				Level:  strings.ToLower(p.Type),
				Text:   strings.Join(parts, " "),
				Source: "console",
			})
		}

	case "Runtime.exceptionThrown":
		var p struct {
			ExceptionDetails struct {
				Text       string `json:"text"`
				URL        string `json:"url"`
				LineNumber int    `json:"lineNumber"`
				Exception  *struct {
					Description string `json:"description"`
				} `json:"exception"`
			} `json:"exceptionDetails"`
		}
		if json.Unmarshal(raw, &p) == nil {
			txt := p.ExceptionDetails.Text
			if p.ExceptionDetails.Exception != nil && p.ExceptionDetails.Exception.Description != "" {
				txt = p.ExceptionDetails.Exception.Description
			}
			rec.addConsole(protocol.BrowserConsoleEntry{
				Time:   time.Now(),
				Level:  "error",
				Text:   txt,
				Source: "exception",
				URL:    p.ExceptionDetails.URL,
				Line:   p.ExceptionDetails.LineNumber + 1,
			})
		}

	case "Log.entryAdded":
		var p struct {
			Entry struct {
				Level      string `json:"level"`
				Text       string `json:"text"`
				Source     string `json:"source"`
				URL        string `json:"url"`
				LineNumber int    `json:"lineNumber"`
			} `json:"entry"`
		}
		if json.Unmarshal(raw, &p) == nil {
			rec.addConsole(protocol.BrowserConsoleEntry{
				Time:   time.Now(),
				Level:  strings.ToLower(p.Entry.Level),
				Text:   p.Entry.Text,
				Source: p.Entry.Source,
				URL:    p.Entry.URL,
				Line:   p.Entry.LineNumber + 1,
			})
		}

	case "Network.requestWillBeSent":
		var p struct {
			RequestID string `json:"requestId"`
			Type      string `json:"type"`
			Request   struct {
				URL    string `json:"url"`
				Method string `json:"method"`
			} `json:"request"`
		}
		if json.Unmarshal(raw, &p) == nil && p.RequestID != "" {
			rec.upsertNetwork(p.RequestID, func(e *protocol.BrowserNetworkEntry) {
				e.Method = p.Request.Method
				e.URL = p.Request.URL
				e.ResourceType = p.Type
			})
		}

	case "Network.responseReceived":
		var p struct {
			RequestID string `json:"requestId"`
			Type      string `json:"type"`
			Response  struct {
				URL        string `json:"url"`
				Status     int    `json:"status"`
				StatusText string `json:"statusText"`
				MimeType   string `json:"mimeType"`
			} `json:"response"`
		}
		if json.Unmarshal(raw, &p) == nil && p.RequestID != "" {
			rec.upsertNetwork(p.RequestID, func(e *protocol.BrowserNetworkEntry) {
				if e.URL == "" {
					e.URL = p.Response.URL
				}
				if p.Type != "" {
					e.ResourceType = p.Type
				}
				e.Status = p.Response.Status
				e.StatusText = p.Response.StatusText
				e.MimeType = p.Response.MimeType
				if p.Response.Status >= 400 {
					e.Failed = true
				}
			})
		}

	case "Network.loadingFailed":
		var p struct {
			RequestID string `json:"requestId"`
			ErrorText string `json:"errorText"`
		}
		if json.Unmarshal(raw, &p) == nil && p.RequestID != "" {
			rec.upsertNetwork(p.RequestID, func(e *protocol.BrowserNetworkEntry) {
				e.Failed = true
				e.ErrorText = p.ErrorText
			})
		}
	}
}

type extTabPayload struct {
	TabID    int    `json:"tabId"`
	WindowID int    `json:"windowId"`
	Title    string `json:"title"`
	URL      string `json:"url"`
	Active   bool   `json:"active"`
	Loading  bool   `json:"loading"`
}

func (t extTabPayload) toProtocol(browserID int, browserName string) protocol.BrowserTab {
	return protocol.BrowserTab{
		BrowserID: browserID,
		Browser:   browserName,
		TabID:     t.TabID,
		WindowID:  t.WindowID,
		Title:     t.Title,
		URL:       t.URL,
		Active:    t.Active,
		Loading:   t.Loading,
	}
}

// browserBridge listens locally for connections from `remkit-agent browser-host`
// processes (and optionally BaoCode's native messaging host when BaoCode Desktop is not running).
type browserBridge struct {
	enabled       bool
	compatBaoCode bool

	mu               sync.RWMutex
	listener         net.Listener
	authToken        string
	cleanup          func()
	baocodeListener  net.Listener
	baocodeAuthToken string
	baocodeCleanup   func()
	baocodeActive    bool
	conns            map[int]*browserConn
	connOrder        []int
	nextID           atomic.Int64
	startErr         string
}

func newBrowserBridge(enabled, compatBaoCode bool) *browserBridge {
	b := &browserBridge{
		enabled:       enabled,
		compatBaoCode: compatBaoCode,
		conns:         make(map[int]*browserConn),
	}
	if enabled {
		b.start()
	}
	return b
}

func (b *browserBridge) start() {
	ln, tok, cleanup, err := listenBrowserBridge()
	if err != nil {
		b.mu.Lock()
		b.startErr = err.Error()
		b.mu.Unlock()
		return
	}
	b.mu.Lock()
	b.listener = ln
	b.authToken = tok
	b.cleanup = cleanup
	b.mu.Unlock()

	go b.acceptLoop(ln, "remkit")

	if b.compatBaoCode {
		if bln, btok, bclean, berr := listenBaoCodeCompatBridge(); berr == nil && bln != nil {
			b.mu.Lock()
			b.baocodeListener = bln
			b.baocodeAuthToken = btok
			b.baocodeCleanup = bclean
			b.baocodeActive = true
			b.mu.Unlock()
			go b.acceptLoop(bln, "baocode")
		}
	}
}

func (b *browserBridge) close() {
	b.mu.Lock()
	ln := b.listener
	cleanup := b.cleanup
	bln := b.baocodeListener
	bcleanup := b.baocodeCleanup
	b.listener = nil
	b.cleanup = nil
	b.baocodeListener = nil
	b.baocodeCleanup = nil
	b.baocodeActive = false
	conns := make([]*browserConn, 0, len(b.conns))
	for _, c := range b.conns {
		conns = append(conns, c)
	}
	b.conns = make(map[int]*browserConn)
	b.connOrder = nil
	b.mu.Unlock()

	if ln != nil {
		_ = ln.Close()
	}
	if bln != nil {
		_ = bln.Close()
	}
	for _, c := range conns {
		c.close()
	}
	if cleanup != nil {
		cleanup()
	}
	if bcleanup != nil {
		bcleanup()
	}
}

func (b *browserBridge) acceptLoop(ln net.Listener, source string) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go b.handleHostConn(conn, source)
	}
}

func (b *browserBridge) handleHostConn(conn net.Conn, source string) {
	// Read initial host hello with a short deadline.
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	raw, err := readNativeFrame(conn)
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		_ = conn.Close()
		return
	}
	var hostHello struct {
		Type   string `json:"type"`
		Origin string `json:"origin"`
		Token  string `json:"token"`
		Path   string `json:"path"`
	}
	if err := json.Unmarshal(raw, &hostHello); err != nil || hostHello.Type != "hello" {
		_ = conn.Close()
		return
	}

	b.mu.RLock()
	expectedTok := b.authToken
	if source == "baocode" {
		expectedTok = b.baocodeAuthToken
	}
	b.mu.RUnlock()
	if expectedTok != "" && !security.ValidateToken(expectedTok, hostHello.Token) {
		_ = conn.Close()
		return
	}

	id := int(b.nextID.Add(1))
	bc := newBrowserConn(id, source, conn, hostHello.Path)

	b.mu.Lock()
	b.conns[id] = bc
	b.connOrder = append(b.connOrder, id)
	b.mu.Unlock()

	defer func() {
		bc.close()
		b.mu.Lock()
		delete(b.conns, id)
		filtered := b.connOrder[:0]
		for _, cid := range b.connOrder {
			if cid != id {
				filtered = append(filtered, cid)
			}
		}
		b.connOrder = filtered
		b.mu.Unlock()
	}()

	for {
		frame, err := readNativeFrame(conn)
		if err != nil {
			return
		}
		bc.handleIncoming(frame)
	}
}

func (b *browserBridge) readyConns() []*browserConn {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var out []*browserConn
	// Most recently connected first.
	for i := len(b.connOrder) - 1; i >= 0; i-- {
		if c, ok := b.conns[b.connOrder[i]]; ok {
			c.mu.RLock()
			ready := c.ready
			c.mu.RUnlock()
			if ready {
				out = append(out, c)
			}
		}
	}
	return out
}

func (b *browserBridge) resolveConn(browserID int) (*browserConn, error) {
	if !b.enabled {
		return nil, errors.New("browser bridge is disabled on this agent (--no-browser)")
	}
	conns := b.readyConns()
	if len(conns) == 0 {
		return nil, errors.New("no browser extension connected (install RemKit Browser Bridge extension and run 'remkit-agent browser install-host')")
	}
	if browserID > 0 {
		for _, c := range conns {
			if c.id == browserID {
				return c, nil
			}
		}
		return nil, fmt.Errorf("browser connection %d not found", browserID)
	}
	return conns[0], nil
}

func (b *browserBridge) resolveConnForTab(browserID, tabID int) (*browserConn, error) {
	if browserID > 0 {
		return b.resolveConn(browserID)
	}
	conns := b.readyConns()
	if len(conns) == 0 {
		return nil, errors.New("no browser extension connected (install RemKit Browser Bridge extension and run 'remkit-agent browser install-host')")
	}
	if tabID > 0 {
		for _, c := range conns {
			c.mu.RLock()
			_, has := c.tabs[tabID]
			c.mu.RUnlock()
			if has {
				return c, nil
			}
		}
	}
	return conns[0], nil
}

func (b *browserBridge) capability() *protocol.BrowserCapability {
	b.mu.RLock()
	baocodeActive := b.baocodeActive
	startErr := b.startErr
	b.mu.RUnlock()

	cap := &protocol.BrowserCapability{
		Enabled:       b.enabled,
		HostInstalled: BrowserHostInstalled() || BaoCodeBrowserHostInstalled(),
		CompatBaoCode: baocodeActive,
		ExtensionID:   protocol.BrowserExtensionID,
		HostName:      protocol.BrowserNativeHostName,
	}
	if !b.enabled {
		cap.Reason = "disabled by agent configuration"
		return cap
	}
	if startErr != "" {
		cap.Reason = startErr
		return cap
	}
	conns := b.readyConns()
	cap.Connected = len(conns) > 0
	for _, c := range conns {
		c.mu.RLock()
		info := protocol.BrowserConnInfo{
			ID:         c.id,
			Source:     c.source,
			Browser:    c.browser,
			Engine:     c.engine,
			Version:    c.version,
			Executable: c.executable,
			FileAccess: c.fileAccess,
			TabCount:   len(c.tabs),
		}
		c.mu.RUnlock()
		cap.Browsers = append(cap.Browsers, info)
	}
	if !cap.Connected {
		if !cap.HostInstalled {
			cap.Reason = "native host not installed (run 'remkit-agent browser install-host')"
		} else {
			cap.Reason = "waiting for RemKit or BaoCode browser extension to connect"
		}
	}
	return cap
}
