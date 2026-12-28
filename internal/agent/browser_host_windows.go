//go:build windows

package agent

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"remkit/internal/protocol"
	"remkit/internal/security"
)

var windowsBrowserRegKeys = []string{
	`HKCU\Software\Google\Chrome\NativeMessagingHosts\` + protocol.BrowserNativeHostName,
	`HKCU\Software\Microsoft\Edge\NativeMessagingHosts\` + protocol.BrowserNativeHostName,
	`HKCU\Software\BraveSoftware\Brave-Browser\NativeMessagingHosts\` + protocol.BrowserNativeHostName,
	`HKCU\Software\Chromium\NativeMessagingHosts\` + protocol.BrowserNativeHostName,
}

func defaultBrowserBridgeDir() string {
	if local := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); local != "" {
		return filepath.Join(local, "RemKit")
	}
	return filepath.Join(os.TempDir(), "RemKit")
}

func browserPortFilePath() string {
	return filepath.Join(browserBridgeDir(), "remkit-browser.port")
}

func listenBrowserBridge() (net.Listener, string, func(), error) {
	dir := browserBridgeDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", nil, fmt.Errorf("create browser bridge dir: %w", err)
	}
	tok, err := security.GenerateToken()
	if err != nil {
		return nil, "", nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, "", nil, fmt.Errorf("listen browser bridge: %w", err)
	}
	tcpAddr := ln.Addr().(*net.TCPAddr)
	portFile := browserPortFilePath()
	content := fmt.Sprintf("%d %s", tcpAddr.Port, tok)
	if err := os.WriteFile(portFile, []byte(content), 0o600); err != nil {
		_ = ln.Close()
		return nil, "", nil, fmt.Errorf("write browser port file: %w", err)
	}
	cleanup := func() {
		if data, rerr := os.ReadFile(portFile); rerr == nil && strings.TrimSpace(string(data)) == content {
			_ = os.Remove(portFile)
		}
	}
	return ln, tok, cleanup, nil
}

func dialBrowserBridge() (net.Conn, string, error) {
	data, err := os.ReadFile(browserPortFilePath())
	if err != nil {
		return nil, "", err
	}
	parts := strings.Fields(strings.TrimSpace(string(data)))
	if len(parts) != 2 {
		return nil, "", fmt.Errorf("invalid browser port file")
	}
	port, err := strconv.Atoi(parts[0])
	if err != nil || port <= 0 || port > 65535 {
		return nil, "", fmt.Errorf("invalid browser bridge port")
	}
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 2*time.Second)
	if err != nil {
		return nil, "", err
	}
	return conn, parts[1], nil
}

func detectParentBrowserPath() string {
	return ""
}

// InstallBrowserHost writes the Windows .bat native host wrapper + manifest JSON and registers
// HKCU NativeMessagingHosts keys for Chrome, Edge, Brave, and Chromium (no Admin needed).
func InstallBrowserHost(exePath string) (*BrowserHostInstallResult, error) {
	if strings.TrimSpace(exePath) == "" {
		var err error
		exePath, err = os.Executable()
		if err != nil {
			return nil, err
		}
	}
	if abs, err := filepath.Abs(exePath); err == nil {
		exePath = abs
	}

	dir := browserBridgeDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create native host dir: %w", err)
	}

	launcherPath := filepath.Join(dir, "remkit-browser-host.bat")
	batContent := fmt.Sprintf("@echo off\r\n\"%s\" browser-host %%*\r\n", exePath)
	if err := os.WriteFile(launcherPath, []byte(batContent), 0o755); err != nil {
		return nil, fmt.Errorf("write launcher %s: %w", launcherPath, err)
	}

	manifestPath := filepath.Join(dir, protocol.BrowserNativeHostName+".json")
	manifest := map[string]any{
		"name":        protocol.BrowserNativeHostName,
		"description": "RemKit Browser Bridge Native Messaging Host",
		"path":        launcherPath,
		"type":        "stdio",
		"allowed_origins": []string{
			"chrome-extension://" + protocol.BrowserExtensionID + "/",
		},
	}
	b, _ := json.MarshalIndent(manifest, "", "  ")
	if err := os.WriteFile(manifestPath, append(b, '\n'), 0o644); err != nil {
		return nil, fmt.Errorf("write native host manifest: %w", err)
	}

	var registered []string
	for _, key := range windowsBrowserRegKeys {
		cmd := exec.Command("reg.exe", "add", key, "/ve", "/t", "REG_SZ", "/d", manifestPath, "/f")
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		if out, err := cmd.CombinedOutput(); err != nil {
			return nil, fmt.Errorf("register %s: %v (%s)", key, err, strings.TrimSpace(string(out)))
		}
		registered = append(registered, key)
	}

	return &BrowserHostInstallResult{
		HostName:     protocol.BrowserNativeHostName,
		ExtensionID:  protocol.BrowserExtensionID,
		LauncherPath: launcherPath,
		Manifests:    append([]string{manifestPath}, registered...),
	}, nil
}

// UninstallBrowserHost removes the Windows HKCU NativeMessagingHosts keys and wrapper/manifest files.
func UninstallBrowserHost() error {
	for _, key := range windowsBrowserRegKeys {
		cmd := exec.Command("reg.exe", "delete", key, "/f")
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		_ = cmd.Run()
	}
	dir := browserBridgeDir()
	_ = os.Remove(filepath.Join(dir, protocol.BrowserNativeHostName+".json"))
	_ = os.Remove(filepath.Join(dir, "remkit-browser-host.bat"))
	return nil
}

// BrowserHostInstalled checks whether the Native Messaging host manifest is registered in HKCU.
func BrowserHostInstalled() bool {
	manifestPath := filepath.Join(browserBridgeDir(), protocol.BrowserNativeHostName+".json")
	if _, err := os.Stat(manifestPath); err != nil {
		return false
	}
	cmd := exec.Command("reg.exe", "query", windowsBrowserRegKeys[0], "/ve")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Run() == nil
}

// ---- BaoCode browser extension compatibility (dev.baocode.browser) ----

var windowsBaoCodeRegKeys = []string{
	`HKCU\Software\Google\Chrome\NativeMessagingHosts\` + protocol.BaoCodeNativeHostName,
	`HKCU\Software\Microsoft\Edge\NativeMessagingHosts\` + protocol.BaoCodeNativeHostName,
	`HKCU\Software\BraveSoftware\Brave-Browser\NativeMessagingHosts\` + protocol.BaoCodeNativeHostName,
	`HKCU\Software\Chromium\NativeMessagingHosts\` + protocol.BaoCodeNativeHostName,
}

func baocodeBridgeDir() string {
	if env := strings.TrimSpace(os.Getenv("REMKIT_BAOCODE_BROWSER_DIR")); env != "" {
		return env
	}
	// Keep isolated test runs hermetic when REMKIT_BROWSER_DIR is set without REMKIT_BAOCODE_BROWSER_DIR.
	if strings.TrimSpace(os.Getenv("REMKIT_BROWSER_DIR")) != "" {
		return ""
	}
	if local := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); local != "" {
		return filepath.Join(local, "BaoCode")
	}
	return os.TempDir()
}

func baocodePortFilePath() string {
	dir := baocodeBridgeDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "baocode-browser.port")
}

func isPortFileLive(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	parts := strings.Fields(strings.TrimSpace(string(data)))
	if len(parts) != 2 {
		return false
	}
	port, err := strconv.Atoi(parts[0])
	if err != nil || port <= 0 || port > 65535 {
		return false
	}
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 200*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

func listenBaoCodeCompatBridge() (net.Listener, string, func(), error) {
	dir := baocodeBridgeDir()
	if dir == "" {
		return nil, "", nil, fmt.Errorf("baocode compat dir disabled")
	}
	portFile := filepath.Join(dir, "baocode-browser.port")
	// Never hijack an actively running BaoCode Desktop instance.
	if isPortFileLive(portFile) {
		return nil, "", nil, fmt.Errorf("baocode bridge is already held by a running BaoCode process")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", nil, err
	}
	tok, err := security.GenerateToken()
	if err != nil {
		return nil, "", nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, "", nil, err
	}
	tcpAddr := ln.Addr().(*net.TCPAddr)
	// Exact format expected by BaoCode's host.cpp: "<port> <lowercase-hex-token>" with no trailing newline.
	content := fmt.Sprintf("%d %s", tcpAddr.Port, tok)
	if err := os.WriteFile(portFile, []byte(content), 0o600); err != nil {
		_ = ln.Close()
		return nil, "", nil, err
	}
	cleanup := func() {
		if data, rerr := os.ReadFile(portFile); rerr == nil && string(data) == content {
			_ = os.Remove(portFile)
		}
	}
	return ln, tok, cleanup, nil
}

func dialBaoCodeBridge() (net.Conn, string, error) {
	portFile := baocodePortFilePath()
	if portFile == "" {
		return nil, "", fmt.Errorf("baocode bridge dir unavailable")
	}
	data, err := os.ReadFile(portFile)
	if err != nil {
		return nil, "", err
	}
	parts := strings.Fields(strings.TrimSpace(string(data)))
	if len(parts) != 2 {
		return nil, "", fmt.Errorf("invalid baocode port file")
	}
	port, err := strconv.Atoi(parts[0])
	if err != nil || port <= 0 || port > 65535 {
		return nil, "", fmt.Errorf("invalid baocode bridge port")
	}
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 2*time.Second)
	if err != nil {
		return nil, "", err
	}
	return conn, parts[1], nil
}

// InstallBaoCodeBrowserHost registers dev.baocode.browser pointing to `remkit-agent browser-host --baocode`
// for machines that installed the BaoCode browser extension without BaoCode Desktop.
func InstallBaoCodeBrowserHost(exePath string) (*BrowserHostInstallResult, error) {
	if strings.TrimSpace(exePath) == "" {
		var err error
		exePath, err = os.Executable()
		if err != nil {
			return nil, err
		}
	}
	if abs, err := filepath.Abs(exePath); err == nil {
		exePath = abs
	}

	dir := browserBridgeDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create native host dir: %w", err)
	}

	launcherPath := filepath.Join(dir, "remkit-baocode-host.bat")
	batContent := fmt.Sprintf("@echo off\r\n\"%s\" browser-host --baocode %%*\r\n", exePath)
	if err := os.WriteFile(launcherPath, []byte(batContent), 0o755); err != nil {
		return nil, fmt.Errorf("write launcher %s: %w", launcherPath, err)
	}

	manifestPath := filepath.Join(dir, protocol.BaoCodeNativeHostName+".json")
	manifest := map[string]any{
		"name":        protocol.BaoCodeNativeHostName,
		"description": "RemKit Browser Bridge (BaoCode Extension Compatible Native Messaging Host)",
		"path":        launcherPath,
		"type":        "stdio",
		"allowed_origins": []string{
			"chrome-extension://" + protocol.BaoCodeExtensionID + "/",
		},
	}
	b, _ := json.MarshalIndent(manifest, "", "  ")
	if err := os.WriteFile(manifestPath, append(b, '\n'), 0o644); err != nil {
		return nil, fmt.Errorf("write native host manifest: %w", err)
	}

	var registered []string
	for _, key := range windowsBaoCodeRegKeys {
		cmd := exec.Command("reg.exe", "add", key, "/ve", "/t", "REG_SZ", "/d", manifestPath, "/f")
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		if out, err := cmd.CombinedOutput(); err != nil {
			return nil, fmt.Errorf("register %s: %v (%s)", key, err, strings.TrimSpace(string(out)))
		}
		registered = append(registered, key)
	}

	return &BrowserHostInstallResult{
		HostName:     protocol.BaoCodeNativeHostName,
		ExtensionID:  protocol.BaoCodeExtensionID,
		LauncherPath: launcherPath,
		Manifests:    append([]string{manifestPath}, registered...),
	}, nil
}

// UninstallBaoCodeBrowserHost removes dev.baocode.browser HKCU keys and RemKit's BaoCode compat launcher.
func UninstallBaoCodeBrowserHost() error {
	for _, key := range windowsBaoCodeRegKeys {
		cmd := exec.Command("reg.exe", "delete", key, "/f")
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		_ = cmd.Run()
	}
	dir := browserBridgeDir()
	_ = os.Remove(filepath.Join(dir, protocol.BaoCodeNativeHostName+".json"))
	_ = os.Remove(filepath.Join(dir, "remkit-baocode-host.bat"))
	return nil
}

// BaoCodeBrowserHostInstalled reports whether dev.baocode.browser is registered in HKCU (by BaoCode or RemKit).
func BaoCodeBrowserHostInstalled() bool {
	cmd := exec.Command("reg.exe", "query", windowsBaoCodeRegKeys[0], "/ve")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Run() == nil
}
