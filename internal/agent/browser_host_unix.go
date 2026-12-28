//go:build !windows

package agent

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"remkit/internal/protocol"
)

func defaultBrowserBridgeDir() string {
	if runtime.GOOS == "linux" {
		if rt := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); rt != "" {
			return rt
		}
	}
	return os.TempDir()
}

func browserSocketPath() string {
	return filepath.Join(browserBridgeDir(), "remkit-browser.sock")
}

func listenBrowserBridge() (net.Listener, string, func(), error) {
	dir := browserBridgeDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", nil, fmt.Errorf("create browser bridge dir: %w", err)
	}
	sockPath := browserSocketPath()
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, "", nil, fmt.Errorf("listen browser bridge unix socket %s: %w", sockPath, err)
	}
	_ = os.Chmod(sockPath, 0o600)
	cleanup := func() {
		_ = os.Remove(sockPath)
	}
	return ln, "", cleanup, nil
}

func dialBrowserBridge() (net.Conn, string, error) {
	conn, err := net.DialTimeout("unix", browserSocketPath(), 2*time.Second)
	if err != nil {
		return nil, "", err
	}
	return conn, "", nil
}

func detectParentBrowserPath() string {
	if runtime.GOOS == "linux" {
		if target, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", os.Getppid())); err == nil {
			return target
		}
	}
	return ""
}

func unixNativeHostDirs() ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	if runtime.GOOS == "darwin" {
		base := filepath.Join(home, "Library", "Application Support")
		return []string{
			filepath.Join(base, "Google", "Chrome", "NativeMessagingHosts"),
			filepath.Join(base, "Microsoft Edge", "NativeMessagingHosts"),
			filepath.Join(base, "BraveSoftware", "Brave-Browser", "NativeMessagingHosts"),
			filepath.Join(base, "Chromium", "NativeMessagingHosts"),
		}, nil
	}
	cfg := filepath.Join(home, ".config")
	return []string{
		filepath.Join(cfg, "google-chrome", "NativeMessagingHosts"),
		filepath.Join(cfg, "microsoft-edge", "NativeMessagingHosts"),
		filepath.Join(cfg, "BraveSoftware", "Brave-Browser", "NativeMessagingHosts"),
		filepath.Join(cfg, "chromium", "NativeMessagingHosts"),
	}, nil
}

func unixLauncherPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".remkit", "remkit-browser-host.sh"), nil
}

// InstallBrowserHost installs the Unix shell launcher and NativeMessagingHosts JSON manifests
// for Chrome, Edge, Brave, and Chromium under the current user's profile (no root needed).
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

	launcherPath, err := unixLauncherPath()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(launcherPath), 0o755); err != nil {
		return nil, err
	}
	escaped := strings.ReplaceAll(exePath, `"`, `\"`)
	script := fmt.Sprintf("#!/bin/sh\nexec \"%s\" browser-host \"$@\"\n", escaped)
	if err := os.WriteFile(launcherPath, []byte(script), 0o755); err != nil {
		return nil, fmt.Errorf("write launcher %s: %w", launcherPath, err)
	}

	dirs, err := unixNativeHostDirs()
	if err != nil {
		return nil, err
	}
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
	b = append(b, '\n')

	var written []string
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			continue
		}
		p := filepath.Join(d, protocol.BrowserNativeHostName+".json")
		if err := os.WriteFile(p, b, 0o644); err == nil {
			written = append(written, p)
		}
	}
	if len(written) == 0 {
		return nil, fmt.Errorf("failed to write any NativeMessagingHosts manifest")
	}

	return &BrowserHostInstallResult{
		HostName:     protocol.BrowserNativeHostName,
		ExtensionID:  protocol.BrowserExtensionID,
		LauncherPath: launcherPath,
		Manifests:    written,
	}, nil
}

// UninstallBrowserHost removes the Unix NativeMessagingHosts manifests and launcher script.
func UninstallBrowserHost() error {
	if dirs, err := unixNativeHostDirs(); err == nil {
		for _, d := range dirs {
			_ = os.Remove(filepath.Join(d, protocol.BrowserNativeHostName+".json"))
		}
	}
	if launcherPath, err := unixLauncherPath(); err == nil {
		_ = os.Remove(launcherPath)
	}
	return nil
}

// BrowserHostInstalled checks whether at least one user NativeMessagingHosts manifest exists.
func BrowserHostInstalled() bool {
	launcherPath, err := unixLauncherPath()
	if err != nil {
		return false
	}
	if _, err := os.Stat(launcherPath); err != nil {
		return false
	}
	dirs, err := unixNativeHostDirs()
	if err != nil {
		return false
	}
	for _, d := range dirs {
		if _, err := os.Stat(filepath.Join(d, protocol.BrowserNativeHostName+".json")); err == nil {
			return true
		}
	}
	return false
}

// ---- BaoCode browser extension compatibility (dev.baocode.browser) ----

func baocodeBridgeDir() string {
	if env := strings.TrimSpace(os.Getenv("REMKIT_BAOCODE_BROWSER_DIR")); env != "" {
		return env
	}
	if strings.TrimSpace(os.Getenv("REMKIT_BROWSER_DIR")) != "" {
		return ""
	}
	return defaultBrowserBridgeDir()
}

func baocodeSocketPath() string {
	dir := baocodeBridgeDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "baocode-browser.sock")
}

func listenBaoCodeCompatBridge() (net.Listener, string, func(), error) {
	sockPath := baocodeSocketPath()
	if sockPath == "" {
		return nil, "", nil, fmt.Errorf("baocode compat dir disabled")
	}
	// Never hijack an actively running BaoCode Desktop instance.
	if probe, err := net.DialTimeout("unix", sockPath, 200*time.Millisecond); err == nil {
		_ = probe.Close()
		return nil, "", nil, fmt.Errorf("baocode bridge socket is already held by a running BaoCode process")
	}
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o700); err != nil {
		return nil, "", nil, err
	}
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, "", nil, err
	}
	_ = os.Chmod(sockPath, 0o600)
	cleanup := func() {
		_ = os.Remove(sockPath)
	}
	return ln, "", cleanup, nil
}

func dialBaoCodeBridge() (net.Conn, string, error) {
	sockPath := baocodeSocketPath()
	if sockPath == "" {
		return nil, "", fmt.Errorf("baocode bridge dir unavailable")
	}
	conn, err := net.DialTimeout("unix", sockPath, 2*time.Second)
	if err != nil {
		return nil, "", err
	}
	return conn, "", nil
}

func unixBaoCodeLauncherPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".remkit", "remkit-baocode-host.sh"), nil
}

// InstallBaoCodeBrowserHost registers dev.baocode.browser pointing to `remkit-agent browser-host --baocode`.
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

	launcherPath, err := unixBaoCodeLauncherPath()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(launcherPath), 0o755); err != nil {
		return nil, err
	}
	escaped := strings.ReplaceAll(exePath, `"`, `\"`)
	script := fmt.Sprintf("#!/bin/sh\nexec \"%s\" browser-host --baocode \"$@\"\n", escaped)
	if err := os.WriteFile(launcherPath, []byte(script), 0o755); err != nil {
		return nil, fmt.Errorf("write launcher %s: %w", launcherPath, err)
	}

	dirs, err := unixNativeHostDirs()
	if err != nil {
		return nil, err
	}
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
	b = append(b, '\n')

	var written []string
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			continue
		}
		p := filepath.Join(d, protocol.BaoCodeNativeHostName+".json")
		if err := os.WriteFile(p, b, 0o644); err == nil {
			written = append(written, p)
		}
	}
	if len(written) == 0 {
		return nil, fmt.Errorf("failed to write any NativeMessagingHosts manifest")
	}
	return &BrowserHostInstallResult{
		HostName:     protocol.BaoCodeNativeHostName,
		ExtensionID:  protocol.BaoCodeExtensionID,
		LauncherPath: launcherPath,
		Manifests:    written,
	}, nil
}

// UninstallBaoCodeBrowserHost removes dev.baocode.browser manifests and launcher script.
func UninstallBaoCodeBrowserHost() error {
	if dirs, err := unixNativeHostDirs(); err == nil {
		for _, d := range dirs {
			_ = os.Remove(filepath.Join(d, protocol.BaoCodeNativeHostName+".json"))
		}
	}
	if launcherPath, err := unixBaoCodeLauncherPath(); err == nil {
		_ = os.Remove(launcherPath)
	}
	return nil
}

// BaoCodeBrowserHostInstalled checks whether dev.baocode.browser is registered (by BaoCode or RemKit).
func BaoCodeBrowserHostInstalled() bool {
	dirs, err := unixNativeHostDirs()
	if err != nil {
		return false
	}
	for _, d := range dirs {
		if _, err := os.Stat(filepath.Join(d, protocol.BaoCodeNativeHostName+".json")); err == nil {
			return true
		}
	}
	return false
}
