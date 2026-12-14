package agent

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"remkit/internal/client"
	"remkit/internal/protocol"
)

func TestFilterWindows(t *testing.T) {
	sample := []protocol.WindowInfo{
		{ID: "0x1", PID: 100, Process: "chrome.exe", Executable: `C:\Program Files\Chrome\chrome.exe`, Title: "GitHub - Google Chrome", Bounds: protocol.Rect{X: 0, Y: 0, Width: 1400, Height: 900}, Visible: true, Active: true},
		{ID: "0x2", PID: 100, Process: "chrome.exe", Executable: `C:\Program Files\Chrome\chrome.exe`, Title: "DevTools - chrome", Bounds: protocol.Rect{X: 100, Y: 100, Width: 800, Height: 600}, Visible: true},
		{ID: "0x3", PID: 200, Process: "notepad.exe", Executable: `C:\Windows\notepad.exe`, Title: "notes.txt - Notepad", Bounds: protocol.Rect{X: 50, Y: 50, Width: 600, Height: 400}, Visible: true, Minimized: true},
		{ID: "0x4", PID: 300, Process: "hidden.exe", Title: "Ghost Window", Bounds: protocol.Rect{X: 0, Y: 0, Width: 300, Height: 200}, Visible: false},
	}

	// Default hides invisible, keeps minimized
	vis, err := filterWindows(sample, protocol.ScreenWindowsParams{})
	if err != nil {
		t.Fatal(err)
	}
	if len(vis) != 3 {
		t.Fatalf("expected 3 visible/minimized windows, got %d", len(vis))
	}

	// Filter by process without .exe suffix
	chrome, err := filterWindows(sample, protocol.ScreenWindowsParams{Process: "CHROME"})
	if err != nil {
		t.Fatal(err)
	}
	if len(chrome) != 2 {
		t.Fatalf("expected 2 chrome windows, got %d", len(chrome))
	}

	// Filter by process glob
	np, err := filterWindows(sample, protocol.ScreenWindowsParams{Process: "note*"})
	if err != nil {
		t.Fatal(err)
	}
	if len(np) != 1 || np[0].ID != "0x3" {
		t.Fatalf("unexpected glob filter result: %+v", np)
	}

	// Exclude minimized
	noMin := false
	npNoMin, err := filterWindows(sample, protocol.ScreenWindowsParams{Process: "notepad", IncludeMinimized: &noMin})
	if err != nil {
		t.Fatal(err)
	}
	if len(npNoMin) != 0 {
		t.Fatalf("expected 0 windows with IncludeMinimized=false, got %d", len(npNoMin))
	}

	// Filter by PID + title regex
	dev, err := filterWindows(sample, protocol.ScreenWindowsParams{PID: 100, Title: `^DevTools`, TitleRegex: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(dev) != 1 || dev[0].ID != "0x2" {
		t.Fatalf("unexpected regex filter result: %+v", dev)
	}

	// Include hidden
	all, err := filterWindows(sample, protocol.ScreenWindowsParams{IncludeHidden: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 4 {
		t.Fatalf("expected 4 windows with IncludeHidden=true, got %d", len(all))
	}
}

func TestPickWindowPolicies(t *testing.T) {
	matches := []protocol.WindowInfo{
		{ID: "0x1", PID: 10, Process: "app.exe", Title: "Small Active", Bounds: protocol.Rect{Width: 400, Height: 300}, Visible: true, Active: true},
		{ID: "0x2", PID: 10, Process: "app.exe", Title: "Main Large", Bounds: protocol.Rect{Width: 1600, Height: 900}, Visible: true},
	}

	// auto prefers active
	w, err := pickWindow(matches, "auto")
	if err != nil || w.ID != "0x1" {
		t.Fatalf("auto pick: got %+v err=%v", w, err)
	}

	// largest picks biggest area
	w, err = pickWindow(matches, "largest")
	if err != nil || w.ID != "0x2" {
		t.Fatalf("largest pick: got %+v err=%v", w, err)
	}

	// strict fails with candidate list
	_, err = pickWindow(matches, "strict")
	if err == nil || !strings.Contains(err.Error(), "multiple windows") {
		t.Fatalf("expected strict conflict error, got: %v", err)
	}

	// auto without active falls back to largest
	matches[0].Active = false
	w, err = pickWindow(matches, "")
	if err != nil || w.ID != "0x2" {
		t.Fatalf("auto fallback largest: got %+v err=%v", w, err)
	}
}

func TestResizeAndEncodeImage(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 400, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 400; x++ {
			src.SetRGBA(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 128, A: 255})
		}
	}

	// No-op when max >= src
	same := resizeImage(src, 800, 800)
	if same.Bounds().Dx() != 400 || same.Bounds().Dy() != 200 {
		t.Fatalf("expected unchanged 400x200, got %v", same.Bounds())
	}

	// Downscale preserving 2:1 aspect ratio
	scaled := resizeImage(src, 100, 0)
	if scaled.Bounds().Dx() != 100 || scaled.Bounds().Dy() != 50 {
		t.Fatalf("expected 100x50, got %dx%d", scaled.Bounds().Dx(), scaled.Bounds().Dy())
	}

	// Encode PNG
	pngBytes, fmtName, mime, err := encodeImage(scaled, "png", 0)
	if err != nil || fmtName != "png" || mime != "image/png" {
		t.Fatalf("encode png: fmt=%q mime=%q err=%v", fmtName, mime, err)
	}
	decPNG, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil || decPNG.Bounds().Dx() != 100 || decPNG.Bounds().Dy() != 50 {
		t.Fatalf("decode png failed: err=%v bounds=%v", err, decPNG.Bounds())
	}

	// Encode JPEG
	jpgBytes, fmtName, mime, err := encodeImage(scaled, "jpg", 80)
	if err != nil || fmtName != "jpeg" || mime != "image/jpeg" {
		t.Fatalf("encode jpg: fmt=%q mime=%q err=%v", fmtName, mime, err)
	}
	decJPG, err := jpeg.Decode(bytes.NewReader(jpgBytes))
	if err != nil || decJPG.Bounds().Dx() != 100 || decJPG.Bounds().Dy() != 50 {
		t.Fatalf("decode jpg failed: err=%v bounds=%v", err, decJPG.Bounds())
	}
}

func TestScreenDisabledReturnsForbidden(t *testing.T) {
	root := t.TempDir()
	token := "screen-disabled-token"
	ag, err := New(Config{
		Project: root,
		Token:   token,
		Screen:  BoolPtr(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ag.ShutdownAll()

	info := ag.SysInfo()
	if info.Screen == nil || info.Screen.Enabled {
		t.Fatalf("expected Screen.Enabled=false, got %+v", info.Screen)
	}

	srv := httptest.NewServer(ag.Handler())
	defer srv.Close()

	cli, err := client.New(client.Options{Host: srv.URL, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if _, err := cli.ScreenDisplays(ctx); err == nil {
		t.Fatal("expected error from ScreenDisplays when screen is disabled")
	}
	if _, err := cli.ScreenWindows(ctx, protocol.ScreenWindowsParams{}); err == nil {
		t.Fatal("expected error from ScreenWindows when screen is disabled")
	}
	if _, _, err := cli.ScreenCapture(ctx, protocol.ScreenCaptureParams{}); err == nil {
		t.Fatal("expected error from ScreenCapture when screen is disabled")
	}
}

type fakeScreenBackend struct {
	displays []protocol.DisplayInfo
	windows  []protocol.WindowInfo
}

func (f fakeScreenBackend) Probe() protocol.ScreenCapability {
	return protocol.ScreenCapability{Available: true, Backend: "fake"}
}

func (f fakeScreenBackend) ListDisplays() (*protocol.ScreenDisplaysResult, error) {
	return &protocol.ScreenDisplaysResult{
		Backend:  "fake",
		Virtual:  computeVirtualBounds(f.displays),
		Displays: append([]protocol.DisplayInfo(nil), f.displays...),
	}, nil
}

func (f fakeScreenBackend) ListWindows(includeHidden bool) (string, []protocol.WindowInfo, error) {
	return "fake", append([]protocol.WindowInfo(nil), f.windows...), nil
}

func makeCheckerImage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8((x * 3) % 256), G: uint8((y * 5) % 256), B: 200, A: 255})
		}
	}
	return img
}

func (f fakeScreenBackend) CaptureDisplay(disp protocol.DisplayInfo, allDisplays bool, virtual protocol.Rect) (image.Image, string, error) {
	if allDisplays {
		return makeCheckerImage(virtual.Width, virtual.Height), "fake-all", nil
	}
	return makeCheckerImage(disp.Bounds.Width, disp.Bounds.Height), "fake-display", nil
}

func (f fakeScreenBackend) CaptureRegion(region protocol.Rect) (image.Image, string, error) {
	return makeCheckerImage(region.Width, region.Height), "fake-region", nil
}

func (f fakeScreenBackend) CaptureWindow(win protocol.WindowInfo, restore bool, useScreenDC bool) (image.Image, protocol.Rect, string, error) {
	return makeCheckerImage(win.Bounds.Width, win.Bounds.Height), win.Bounds, "fake-window", nil
}

func TestScreenFullPipelineWithFakeBackend(t *testing.T) {
	root := t.TempDir()
	token := "screen-fake-token"
	ag, err := New(Config{
		Project: root,
		Token:   token,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ag.ShutdownAll()

	ag.screen = fakeScreenBackend{
		displays: []protocol.DisplayInfo{
			{ID: "display-0", Index: 0, Name: "HDMI-1", Primary: true, Bounds: protocol.Rect{X: 0, Y: 0, Width: 1920, Height: 1080}, Scale: 1.5},
			{ID: "display-1", Index: 1, Name: "DP-1", Primary: false, Bounds: protocol.Rect{X: 1920, Y: 0, Width: 1280, Height: 720}, Scale: 1.0},
		},
		windows: []protocol.WindowInfo{
			{ID: "0x100", PID: 42, Process: "myapp.exe", Title: "MyApp Main", Bounds: protocol.Rect{X: 100, Y: 100, Width: 800, Height: 600}, Visible: true, Active: true},
			{ID: "0x101", PID: 42, Process: "myapp.exe", Title: "MyApp Log", Bounds: protocol.Rect{X: 2000, Y: 50, Width: 400, Height: 300}, Visible: true},
		},
	}

	srv := httptest.NewServer(ag.Handler())
	defer srv.Close()

	cli, err := client.New(client.Options{Host: srv.URL, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// 1. SysInfo reports screen capability
	info, err := cli.SysInfo(ctx)
	if err != nil || info.Screen == nil || !info.Screen.Enabled || !info.Screen.Available || info.Screen.Backend != "fake" {
		t.Fatalf("unexpected SysInfo.Screen: %+v err=%v", info.Screen, err)
	}

	// 2. Displays + virtual desktop bounds
	dispRes, err := cli.ScreenDisplays(ctx)
	if err != nil || len(dispRes.Displays) != 2 || dispRes.Virtual.Width != 3200 || dispRes.Virtual.Height != 1080 {
		t.Fatalf("unexpected displays: %+v err=%v", dispRes, err)
	}

	// 3. Windows + auto-assigned display IDs + process filter
	winRes, err := cli.ScreenWindows(ctx, protocol.ScreenWindowsParams{Process: "myapp"})
	if err != nil || len(winRes.Windows) != 2 {
		t.Fatalf("unexpected windows: %+v err=%v", winRes, err)
	}
	if winRes.Windows[0].DisplayID != "display-0" || winRes.Windows[1].DisplayID != "display-1" {
		t.Fatalf("expected display assignments display-0 / display-1, got %+v", winRes.Windows)
	}

	// 4. Window capture filtered by process (auto picks active window 0x100) + JPEG + resize
	data, meta, err := cli.ScreenCapture(ctx, protocol.ScreenCaptureParams{
		Process:  "myapp",
		Format:   "jpeg",
		Quality:  80,
		MaxWidth: 400,
	})
	if err != nil {
		t.Fatalf("ScreenCapture process: %v", err)
	}
	if meta.Mode != "window" || meta.Window == nil || meta.Window.ID != "0x100" || meta.MatchedCount != 2 {
		t.Fatalf("unexpected window capture meta: %+v", meta)
	}
	if meta.Width != 400 || meta.Height != 300 || meta.OrigWidth != 800 || meta.OrigHeight != 600 {
		t.Fatalf("unexpected resize meta: %+v", meta)
	}
	if _, err := jpeg.Decode(bytes.NewReader(data)); err != nil {
		t.Fatalf("invalid JPEG returned: %v", err)
	}

	// 5. Strict pick fails when multiple windows match
	if _, _, err := cli.ScreenCapture(ctx, protocol.ScreenCaptureParams{Process: "myapp", Pick: "strict"}); err == nil {
		t.Fatal("expected error for strict pick with 2 matching windows")
	}

	// 6. Remote-only save via RPC (no base64 bloat)
	rpcRes, err := cli.ScreenCaptureRPC(ctx, protocol.ScreenCaptureParams{
		AllDisplays: true,
		MaxWidth:    320,
		RemotePath:  "shots/all.png",
	})
	if err != nil {
		t.Fatalf("ScreenCaptureRPC remote save: %v", err)
	}
	if rpcRes.DataBase64 != "" || rpcRes.Mode != "all" || rpcRes.Width != 320 {
		t.Fatalf("unexpected RPC remote save result: %+v", rpcRes)
	}
	savedBytes, err := os.ReadFile(filepath.Join(root, "shots", "all.png"))
	if err != nil {
		t.Fatalf("remote saved file missing: %v", err)
	}
	if _, err := png.Decode(bytes.NewReader(savedBytes)); err != nil {
		t.Fatalf("remote saved PNG invalid: %v", err)
	}

	// 7. Capture to local file
	localShot := filepath.Join(t.TempDir(), "local.png")
	fileMeta, absLocal, err := cli.ScreenCaptureToFile(ctx, protocol.ScreenCaptureParams{
		Region: &protocol.Rect{X: 10, Y: 20, Width: 200, Height: 120},
	}, localShot)
	if err != nil || fileMeta.Mode != "region" || fileMeta.Width != 200 || absLocal == "" {
		t.Fatalf("ScreenCaptureToFile: meta=%+v path=%q err=%v", fileMeta, absLocal, err)
	}
	if b, err := os.ReadFile(absLocal); err != nil || len(b) == 0 {
		t.Fatalf("local file missing/empty: err=%v", err)
	}
}

func TestScreenEndToEndCapture(t *testing.T) {
	root := t.TempDir()
	token := "screen-live-token"
	ag, err := New(Config{
		Project: root,
		Token:   token,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ag.ShutdownAll()

	capInfo := ag.ScreenCapability()
	if !capInfo.Enabled {
		t.Fatalf("screen should be enabled by default")
	}
	if !capInfo.Available {
		t.Skipf("interactive desktop not available in test environment (%s): %s", capInfo.Backend, capInfo.Reason)
	}

	srv := httptest.NewServer(ag.Handler())
	defer srv.Close()

	cli, err := client.New(client.Options{Host: srv.URL, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	displays, err := cli.ScreenDisplays(ctx)
	if err != nil {
		t.Fatalf("ScreenDisplays: %v", err)
	}
	if len(displays.Displays) == 0 {
		t.Fatalf("expected at least 1 display")
	}
	t.Logf("Live displays: backend=%s count=%d virtual=%+v", displays.Backend, len(displays.Displays), displays.Virtual)

	wins, err := cli.ScreenWindows(ctx, protocol.ScreenWindowsParams{})
	if err != nil {
		t.Fatalf("ScreenWindows: %v", err)
	}
	t.Logf("Live windows: backend=%s count=%d", wins.Backend, len(wins.Windows))

	d0 := displays.Displays[0].Bounds
	regW := min(320, d0.Width)
	regH := min(240, d0.Height)
	data, meta, err := cli.ScreenCapture(ctx, protocol.ScreenCaptureParams{
		Region:   &protocol.Rect{X: d0.X, Y: d0.Y, Width: regW, Height: regH},
		Format:   "jpeg",
		Quality:  80,
		MaxWidth: 160,
	})
	if err != nil {
		t.Fatalf("ScreenCapture region: %v", err)
	}
	if meta.Format != "jpeg" || meta.MimeType != "image/jpeg" || meta.Width != 160 {
		t.Fatalf("unexpected capture meta: %+v", meta)
	}
	if _, err := jpeg.Decode(bytes.NewReader(data)); err != nil {
		t.Fatalf("invalid JPEG bytes returned: %v", err)
	}
}
