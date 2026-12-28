package agent

import (
	"encoding/json"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

// BrowserHostInstallResult reports where the Native Messaging host manifest was registered.
type BrowserHostInstallResult struct {
	HostName     string   `json:"host_name"`
	ExtensionID  string   `json:"extension_id"`
	LauncherPath string   `json:"launcher_path"`
	Manifests    []string `json:"manifests"`
}

// RunBrowserHost runs the Chrome/Edge Native Messaging host loop (`remkit-agent browser-host`).
// Pass "--baocode" to dial the BaoCode-compatible bridge endpoint (used when registered as dev.baocode.browser).
func RunBrowserHost(stdin io.Reader, stdout io.Writer, args []string) error {
	origin := ""
	useBaoCode := false
	for _, a := range args {
		if a == "--baocode" {
			useBaoCode = true
			continue
		}
		if strings.HasPrefix(a, "chrome-extension://") && !strings.ContainsAny(a, "\"\\") {
			origin = a
		}
	}

	dialFn := dialBrowserBridge
	if useBaoCode {
		dialFn = dialBaoCodeBridge
	}

	var outMu sync.Mutex
	toBrowser := func(payload []byte) error {
		outMu.Lock()
		defer outMu.Unlock()
		return writeNativeFrame(stdout, payload)
	}
	tellBrowser := func(connected bool) {
		if connected {
			_ = toBrowser([]byte(`{"type":"bridge","connected":true}`))
		} else {
			_ = toBrowser([]byte(`{"type":"bridge","connected":false}`))
		}
	}

	var connMu sync.Mutex
	var active net.Conn
	done := make(chan struct{})

	tellBrowser(false)

	// Background goroutine: keep connected to remkit-agent bridge and relay agent -> extension.
	go func() {
		for {
			select {
			case <-done:
				return
			default:
			}
			conn, tok, err := dialFn()
			if err != nil {
				select {
				case <-done:
					return
				case <-time.After(1 * time.Second):
					continue
				}
			}

			helloBytes, _ := json.Marshal(map[string]any{
				"type":   "hello",
				"origin": origin,
				"token":  tok,
				"path":   detectParentBrowserPath(),
			})
			if err := writeNativeFrame(conn, helloBytes); err != nil {
				_ = conn.Close()
				time.Sleep(1 * time.Second)
				continue
			}

			connMu.Lock()
			active = conn
			connMu.Unlock()
			tellBrowser(true)

			for {
				frame, err := readNativeFrame(conn)
				if err != nil {
					break
				}
				if werr := toBrowser(frame); werr != nil {
					_ = conn.Close()
					return
				}
			}

			connMu.Lock()
			if active == conn {
				active = nil
			}
			connMu.Unlock()
			_ = conn.Close()
			tellBrowser(false)

			select {
			case <-done:
				return
			case <-time.After(1 * time.Second):
			}
		}
	}()

	// Main goroutine: read Chrome stdin frames and relay extension -> agent.
	// When Chrome closes stdin (EOF), exit cleanly.
	defer close(done)
	for {
		frame, err := readNativeFrame(stdin)
		if err != nil {
			connMu.Lock()
			if active != nil {
				_ = active.Close()
			}
			connMu.Unlock()
			if err == io.EOF {
				return nil
			}
			return nil
		}
		connMu.Lock()
		c := active
		if c != nil {
			if werr := writeNativeFrame(c, frame); werr != nil {
				_ = c.Close()
			}
		}
		connMu.Unlock()
	}
}

func browserBridgeDir() string {
	if env := strings.TrimSpace(os.Getenv("REMKIT_BROWSER_DIR")); env != "" {
		return env
	}
	return defaultBrowserBridgeDir()
}
