//go:build windows

package agent

import (
	"fmt"
	"image"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"remkit/internal/protocol"
)

var (
	modUser32   = syscall.NewLazyDLL("user32.dll")
	modGdi32    = syscall.NewLazyDLL("gdi32.dll")
	modDwmapi   = syscall.NewLazyDLL("dwmapi.dll")
	modKernel32 = syscall.NewLazyDLL("kernel32.dll")
	modShcore   = syscall.NewLazyDLL("shcore.dll")

	procSetProcessDpiAwarenessContext = modUser32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware            = modUser32.NewProc("SetProcessDPIAware")
	procEnumDisplayMonitors           = modUser32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfoW               = modUser32.NewProc("GetMonitorInfoW")
	procEnumWindows                   = modUser32.NewProc("EnumWindows")
	procIsWindowVisible               = modUser32.NewProc("IsWindowVisible")
	procIsIconic                      = modUser32.NewProc("IsIconic")
	procGetWindowTextLengthW          = modUser32.NewProc("GetWindowTextLengthW")
	procGetWindowTextW                = modUser32.NewProc("GetWindowTextW")
	procGetClassNameW                 = modUser32.NewProc("GetClassNameW")
	procGetWindowRect                 = modUser32.NewProc("GetWindowRect")
	procGetWindowThreadProcessId      = modUser32.NewProc("GetWindowThreadProcessId")
	procGetForegroundWindow           = modUser32.NewProc("GetForegroundWindow")
	procGetDC                         = modUser32.NewProc("GetDC")
	procReleaseDC                     = modUser32.NewProc("ReleaseDC")
	procPrintWindow                   = modUser32.NewProc("PrintWindow")
	procShowWindow                    = modUser32.NewProc("ShowWindow")
	procGetSystemMetrics              = modUser32.NewProc("GetSystemMetrics")
	procIsWindow                      = modUser32.NewProc("IsWindow")
	procOpenInputDesktop              = modUser32.NewProc("OpenInputDesktop")
	procCloseDesktop                  = modUser32.NewProc("CloseDesktop")

	procCreateCompatibleDC     = modGdi32.NewProc("CreateCompatibleDC")
	procDeleteDC               = modGdi32.NewProc("DeleteDC")
	procCreateCompatibleBitmap = modGdi32.NewProc("CreateCompatibleBitmap")
	procSelectObject           = modGdi32.NewProc("SelectObject")
	procDeleteObject           = modGdi32.NewProc("DeleteObject")
	procBitBlt                 = modGdi32.NewProc("BitBlt")
	procGetDIBits              = modGdi32.NewProc("GetDIBits")

	procDwmGetWindowAttribute = modDwmapi.NewProc("DwmGetWindowAttribute")

	procOpenProcess               = modKernel32.NewProc("OpenProcess")
	procCloseHandle               = modKernel32.NewProc("CloseHandle")
	procQueryFullProcessImageName = modKernel32.NewProc("QueryFullProcessImageNameW")

	procGetDpiForMonitor = modShcore.NewProc("GetDpiForMonitor")

	dpiInitOnce sync.Once
)

const (
	winMonitorInfoPrimary = 0x00000001
	winSRCCOPY            = 0x00CC0020
	winCAPTUREBLT         = 0x40000000
	winDIBRGBColors       = 0
	winBIRGB              = 0
	winPWRenderFull       = 0x00000002
	winSWRestore          = 9

	winDWMWAExtendedFrameBounds = 9
	winDWMWACloaked             = 14

	winProcessQueryLimitedInfo = 0x1000
	winMDTEffectiveDPI         = 0

	winSMXVirtualScreen  = 76
	winSMYVirtualScreen  = 77
	winSMCXVirtualScreen = 78
	winSMCYVirtualScreen = 79
)

type winRect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

type winMonitorInfoEx struct {
	CbSize    uint32
	RcMonitor winRect
	RcWork    winRect
	DwFlags   uint32
	SzDevice  [32]uint16
}

type winBitmapInfoHeader struct {
	BiSize          uint32
	BiWidth         int32
	BiHeight        int32
	BiPlanes        uint16
	BiBitCount      uint16
	BiCompression   uint32
	BiSizeImage     uint32
	BiXPelsPerMeter int32
	BiYPelsPerMeter int32
	BiClrUsed       uint32
	BiClrImportant  uint32
}

type winBitmapInfo struct {
	BmiHeader winBitmapInfoHeader
	BmiColors [3]uint32
}

func ensureWinDPIAwareness() {
	dpiInitOnce.Do(func() {
		if procSetProcessDpiAwarenessContext.Find() == nil {
			// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = -4
			r, _, _ := procSetProcessDpiAwarenessContext.Call(^uintptr(3))
			if r != 0 {
				return
			}
			// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE = -3
			r, _, _ = procSetProcessDpiAwarenessContext.Call(^uintptr(2))
			if r != 0 {
				return
			}
		}
		if procSetProcessDPIAware.Find() == nil {
			_, _, _ = procSetProcessDPIAware.Call()
		}
	})
}

func platformScreenProbe() protocol.ScreenCapability {
	ensureWinDPIAwareness()
	vw, _, _ := procGetSystemMetrics.Call(winSMCXVirtualScreen)
	vh, _, _ := procGetSystemMetrics.Call(winSMCYVirtualScreen)
	if int(vw) <= 0 || int(vh) <= 0 {
		return protocol.ScreenCapability{
			Available: false,
			Backend:   "win32",
			Reason:    "no interactive desktop session detected (running in Session 0 / service?)",
		}
	}
	// Verify the current desktop is interactive and readable (fails when locked, RDP disconnected, or sandboxed).
	if procOpenInputDesktop.Find() == nil {
		const desktopReadObjects = 0x0001
		hDesk, _, err := procOpenInputDesktop.Call(0, 0, desktopReadObjects)
		if hDesk == 0 {
			return protocol.ScreenCapability{
				Available: false,
				Backend:   "win32",
				Reason:    fmt.Sprintf("input desktop unavailable (%v; screen may be locked, RDP disconnected, or non-interactive)", err),
			}
		}
		_, _, _ = procCloseDesktop.Call(hDesk)
	}
	return protocol.ScreenCapability{
		Available: true,
		Backend:   "win32",
	}
}

func platformListDisplays() (*protocol.ScreenDisplaysResult, error) {
	ensureWinDPIAwareness()
	var displays []protocol.DisplayInfo

	cb := syscall.NewCallback(func(hMonitor, hdcMonitor uintptr, lprcMonitor *winRect, dwData uintptr) uintptr {
		var mi winMonitorInfoEx
		mi.CbSize = uint32(unsafe.Sizeof(mi))
		ret, _, _ := procGetMonitorInfoW.Call(hMonitor, uintptr(unsafe.Pointer(&mi)))
		if ret == 0 {
			return 1
		}
		name := syscall.UTF16ToString(mi.SzDevice[:])
		scale := queryMonitorScale(hMonitor)
		idx := len(displays)
		displays = append(displays, protocol.DisplayInfo{
			ID:      fmt.Sprintf("display-%d", idx),
			Index:   idx,
			Name:    name,
			Primary: (mi.DwFlags & winMonitorInfoPrimary) != 0,
			Bounds: protocol.Rect{
				X:      int(mi.RcMonitor.Left),
				Y:      int(mi.RcMonitor.Top),
				Width:  int(mi.RcMonitor.Right - mi.RcMonitor.Left),
				Height: int(mi.RcMonitor.Bottom - mi.RcMonitor.Top),
			},
			Scale: scale,
		})
		return 1
	})

	ret, _, err := procEnumDisplayMonitors.Call(0, 0, cb, 0)
	if ret == 0 && len(displays) == 0 {
		return nil, fmt.Errorf("EnumDisplayMonitors failed: %v", err)
	}

	vx, _, _ := procGetSystemMetrics.Call(winSMXVirtualScreen)
	vy, _, _ := procGetSystemMetrics.Call(winSMYVirtualScreen)
	vw, _, _ := procGetSystemMetrics.Call(winSMCXVirtualScreen)
	vh, _, _ := procGetSystemMetrics.Call(winSMCYVirtualScreen)
	virtual := protocol.Rect{
		X:      int(int32(vx)),
		Y:      int(int32(vy)),
		Width:  int(int32(vw)),
		Height: int(int32(vh)),
	}
	if virtual.Width <= 0 || virtual.Height <= 0 {
		virtual = computeVirtualBounds(displays)
	}

	return &protocol.ScreenDisplaysResult{
		Backend:  "win32",
		Virtual:  virtual,
		Displays: displays,
	}, nil
}

func queryMonitorScale(hMonitor uintptr) float64 {
	if procGetDpiForMonitor.Find() != nil {
		return 1.0
	}
	var dpiX, dpiY uint32
	hr, _, _ := procGetDpiForMonitor.Call(
		hMonitor,
		winMDTEffectiveDPI,
		uintptr(unsafe.Pointer(&dpiX)),
		uintptr(unsafe.Pointer(&dpiY)),
	)
	if hr == 0 && dpiX > 0 {
		return float64(dpiX) / 96.0
	}
	return 1.0
}

func platformListWindows(includeHidden bool) (string, []protocol.WindowInfo, error) {
	ensureWinDPIAwareness()
	fgHwnd, _, _ := procGetForegroundWindow.Call()

	var windows []protocol.WindowInfo
	procCache := make(map[uint32][2]string)

	cb := syscall.NewCallback(func(hwnd, lParam uintptr) uintptr {
		visibleRet, _, _ := procIsWindowVisible.Call(hwnd)
		visible := visibleRet != 0
		if !includeHidden && !visible {
			return 1
		}
		if !includeHidden && isWindowCloaked(hwnd) {
			return 1
		}

		iconicRet, _, _ := procIsIconic.Call(hwnd)
		minimized := iconicRet != 0

		bounds, ok := getWindowVisibleRect(hwnd)
		if !ok && !minimized {
			if !includeHidden {
				return 1
			}
		}
		if !includeHidden && !minimized && (bounds.Width <= 0 || bounds.Height <= 0) {
			return 1
		}

		title := getWindowText(hwnd)
		className := getWindowClass(hwnd)
		if !includeHidden && title == "" && !minimized {
			// Filter untitled helper / shell overlay windows from default listings.
			return 1
		}

		var pid uint32
		_, _, _ = procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		procName, exePath := lookupProcessInfo(pid, procCache)

		windows = append(windows, protocol.WindowInfo{
			ID:         fmt.Sprintf("0x%X", hwnd),
			PID:        int(pid),
			Process:    procName,
			Executable: exePath,
			Title:      title,
			Class:      className,
			Bounds:     bounds,
			Visible:    visible,
			Minimized:  minimized,
			Active:     hwnd == fgHwnd,
		})
		return 1
	})

	ret, _, err := procEnumWindows.Call(cb, 0)
	if ret == 0 && len(windows) == 0 {
		if errno, ok := err.(syscall.Errno); ok && errno != 0 {
			return "win32", nil, fmt.Errorf("EnumWindows failed: %v", err)
		}
	}
	return "win32", windows, nil
}

func isWindowCloaked(hwnd uintptr) bool {
	if procDwmGetWindowAttribute.Find() != nil {
		return false
	}
	var cloaked uint32
	hr, _, _ := procDwmGetWindowAttribute.Call(
		hwnd,
		winDWMWACloaked,
		uintptr(unsafe.Pointer(&cloaked)),
		unsafe.Sizeof(cloaked),
	)
	return hr == 0 && cloaked != 0
}

func getWindowRawRect(hwnd uintptr) (protocol.Rect, bool) {
	var r winRect
	ret, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
	if ret == 0 {
		return protocol.Rect{}, false
	}
	return protocol.Rect{
		X:      int(r.Left),
		Y:      int(r.Top),
		Width:  int(r.Right - r.Left),
		Height: int(r.Bottom - r.Top),
	}, true
}

func getWindowVisibleRect(hwnd uintptr) (protocol.Rect, bool) {
	if procDwmGetWindowAttribute.Find() == nil {
		var r winRect
		hr, _, _ := procDwmGetWindowAttribute.Call(
			hwnd,
			winDWMWAExtendedFrameBounds,
			uintptr(unsafe.Pointer(&r)),
			unsafe.Sizeof(r),
		)
		if hr == 0 && r.Right > r.Left && r.Bottom > r.Top {
			return protocol.Rect{
				X:      int(r.Left),
				Y:      int(r.Top),
				Width:  int(r.Right - r.Left),
				Height: int(r.Bottom - r.Top),
			}, true
		}
	}
	return getWindowRawRect(hwnd)
}

func getWindowText(hwnd uintptr) string {
	length, _, _ := procGetWindowTextLengthW.Call(hwnd)
	if length == 0 {
		return ""
	}
	buf := make([]uint16, length+1)
	_, _, _ = procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return syscall.UTF16ToString(buf)
}

func getWindowClass(hwnd uintptr) string {
	buf := make([]uint16, 256)
	n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}

func lookupProcessInfo(pid uint32, cache map[uint32][2]string) (string, string) {
	if pid == 0 {
		return "", ""
	}
	if v, ok := cache[pid]; ok {
		return v[0], v[1]
	}
	h, _, _ := procOpenProcess.Call(winProcessQueryLimitedInfo, 0, uintptr(pid))
	if h == 0 {
		cache[pid] = [2]string{"", ""}
		return "", ""
	}
	defer procCloseHandle.Call(h)

	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	ret, _, _ := procQueryFullProcessImageName.Call(
		h,
		0,
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&size)),
	)
	if ret == 0 || size == 0 {
		cache[pid] = [2]string{"", ""}
		return "", ""
	}
	exe := syscall.UTF16ToString(buf[:size])
	name := filepath.Base(exe)
	cache[pid] = [2]string{name, exe}
	return name, exe
}

func platformCaptureDisplay(disp protocol.DisplayInfo, allDisplays bool, virtual protocol.Rect) (image.Image, string, error) {
	ensureWinDPIAwareness()
	rect := disp.Bounds
	if allDisplays {
		rect = virtual
	}
	img, err := captureScreenRectWin32(rect)
	return img, "win32-bitblt", err
}

func platformCaptureRegion(region protocol.Rect) (image.Image, string, error) {
	ensureWinDPIAwareness()
	img, err := captureScreenRectWin32(region)
	return img, "win32-bitblt", err
}

func platformCaptureWindow(win protocol.WindowInfo, restore bool, useScreenDC bool) (image.Image, protocol.Rect, string, error) {
	ensureWinDPIAwareness()
	hwnd, err := parseWinHWND(win.ID)
	if err != nil {
		return nil, protocol.Rect{}, "win32", err
	}
	if r, _, _ := procIsWindow.Call(hwnd); r == 0 {
		return nil, protocol.Rect{}, "win32", fmt.Errorf("window %s no longer exists", win.ID)
	}

	if iconic, _, _ := procIsIconic.Call(hwnd); iconic != 0 {
		if !restore {
			return nil, protocol.Rect{}, "win32", fmt.Errorf("window %s (%q) is minimized; pass --restore to restore it before capturing", win.ID, win.Title)
		}
		_, _, _ = procShowWindow.Call(hwnd, winSWRestore)
		time.Sleep(180 * time.Millisecond)
	}

	rawRect, ok := getWindowRawRect(hwnd)
	if !ok || rawRect.Width <= 0 || rawRect.Height <= 0 {
		return nil, protocol.Rect{}, "win32", fmt.Errorf("window %s has invalid dimensions (%dx%d)", win.ID, rawRect.Width, rawRect.Height)
	}
	visRect, hasVis := getWindowVisibleRect(hwnd)
	if !hasVis || visRect.Width <= 0 || visRect.Height <= 0 {
		visRect = rawRect
	}

	if useScreenDC {
		img, err := captureScreenRectWin32(visRect)
		return img, visRect, "win32-bitblt", err
	}

	// Prefer PrintWindow(PW_RENDERFULLCONTENT) so occluded and hardware-accelerated windows capture cleanly.
	if img, perr := captureWindowPrintWin32(hwnd, rawRect, visRect, winPWRenderFull); perr == nil && !isAllBlackRGBA(img) {
		return img, visRect, "win32-printwindow", nil
	}
	if img, perr := captureWindowPrintWin32(hwnd, rawRect, visRect, 0); perr == nil && !isAllBlackRGBA(img) {
		return img, visRect, "win32-printwindow-compat", nil
	}

	// Final fallback: capture visible rect from screen DC.
	img, err := captureScreenRectWin32(visRect)
	return img, visRect, "win32-bitblt-fallback", err
}

func parseWinHWND(id string) (uintptr, error) {
	s := strings.TrimSpace(id)
	if s == "" {
		return 0, fmt.Errorf("empty window_id")
	}
	v, err := strconv.ParseUint(s, 0, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid window_id %q: %w", id, err)
	}
	return uintptr(v), nil
}

func captureScreenRectWin32(r protocol.Rect) (*image.RGBA, error) {
	if r.Width <= 0 || r.Height <= 0 {
		return nil, fmt.Errorf("invalid capture rectangle %dx%d", r.Width, r.Height)
	}
	screenDC, _, err := procGetDC.Call(0)
	if screenDC == 0 {
		return nil, fmt.Errorf("GetDC(0) failed: %v", err)
	}
	defer procReleaseDC.Call(0, screenDC)

	memDC, _, err := procCreateCompatibleDC.Call(screenDC)
	if memDC == 0 {
		return nil, fmt.Errorf("CreateCompatibleDC failed: %v", err)
	}
	defer procDeleteDC.Call(memDC)

	bmp, _, err := procCreateCompatibleBitmap.Call(screenDC, uintptr(r.Width), uintptr(r.Height))
	if bmp == 0 {
		return nil, fmt.Errorf("CreateCompatibleBitmap(%dx%d) failed: %v", r.Width, r.Height, err)
	}
	defer procDeleteObject.Call(bmp)

	oldObj, _, _ := procSelectObject.Call(memDC, bmp)
	defer procSelectObject.Call(memDC, oldObj)

	ret, _, err := procBitBlt.Call(
		memDC,
		0, 0,
		uintptr(r.Width), uintptr(r.Height),
		screenDC,
		uintptr(r.X), uintptr(r.Y),
		winSRCCOPY|winCAPTUREBLT,
	)
	if ret == 0 {
		// Retry without CAPTUREBLT for virtual/RDP drivers that reject layered capture.
		ret, _, err = procBitBlt.Call(
			memDC,
			0, 0,
			uintptr(r.Width), uintptr(r.Height),
			screenDC,
			uintptr(r.X), uintptr(r.Y),
			winSRCCOPY,
		)
	}
	if ret == 0 {
		if errno, ok := err.(syscall.Errno); ok && errno == syscall.ERROR_ACCESS_DENIED {
			return nil, fmt.Errorf("BitBlt failed: Access is denied (desktop may be locked, RDP disconnected, or running in a restricted/non-interactive session)")
		}
		return nil, fmt.Errorf("BitBlt failed: %v", err)
	}

	return readBitmapToRGBA(memDC, bmp, r.Width, r.Height)
}

func captureWindowPrintWin32(hwnd uintptr, rawRect, visRect protocol.Rect, flags uintptr) (*image.RGBA, error) {
	screenDC, _, err := procGetDC.Call(0)
	if screenDC == 0 {
		return nil, fmt.Errorf("GetDC(0) failed: %v", err)
	}
	defer procReleaseDC.Call(0, screenDC)

	memDC, _, err := procCreateCompatibleDC.Call(screenDC)
	if memDC == 0 {
		return nil, fmt.Errorf("CreateCompatibleDC failed: %v", err)
	}
	defer procDeleteDC.Call(memDC)

	bmp, _, err := procCreateCompatibleBitmap.Call(screenDC, uintptr(rawRect.Width), uintptr(rawRect.Height))
	if bmp == 0 {
		return nil, fmt.Errorf("CreateCompatibleBitmap failed: %v", err)
	}
	defer procDeleteObject.Call(bmp)

	oldObj, _, _ := procSelectObject.Call(memDC, bmp)
	defer procSelectObject.Call(memDC, oldObj)

	ret, _, err := procPrintWindow.Call(hwnd, memDC, flags)
	if ret == 0 {
		return nil, fmt.Errorf("PrintWindow(flags=%d) failed: %v", flags, err)
	}

	fullImg, err := readBitmapToRGBA(memDC, bmp, rawRect.Width, rawRect.Height)
	if err != nil {
		return nil, err
	}

	// Trim invisible Win10/11 drop-shadow resize border when DWM extended frame bounds are inset.
	insetX := visRect.X - rawRect.X
	insetY := visRect.Y - rawRect.Y
	if insetX >= 0 && insetY >= 0 &&
		insetX+visRect.Width <= rawRect.Width &&
		insetY+visRect.Height <= rawRect.Height &&
		(insetX > 0 || insetY > 0 || visRect.Width != rawRect.Width || visRect.Height != rawRect.Height) {
		return cropRGBA(fullImg, image.Rect(insetX, insetY, insetX+visRect.Width, insetY+visRect.Height)), nil
	}
	return fullImg, nil
}

func readBitmapToRGBA(hdc, hbmp uintptr, width, height int) (*image.RGBA, error) {
	var bi winBitmapInfo
	bi.BmiHeader.BiSize = uint32(unsafe.Sizeof(bi.BmiHeader))
	bi.BmiHeader.BiWidth = int32(width)
	bi.BmiHeader.BiHeight = -int32(height) // top-down DIB
	bi.BmiHeader.BiPlanes = 1
	bi.BmiHeader.BiBitCount = 32
	bi.BmiHeader.BiCompression = winBIRGB

	buf := make([]byte, width*height*4)
	lines, _, err := procGetDIBits.Call(
		hdc,
		hbmp,
		0,
		uintptr(height),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&bi)),
		winDIBRGBColors,
	)
	if lines == 0 {
		return nil, fmt.Errorf("GetDIBits failed: %v", err)
	}

	// Convert BGRA -> RGBA and force opaque alpha (GDI leaves alpha byte 0).
	for i := 0; i < len(buf); i += 4 {
		buf[i], buf[i+2] = buf[i+2], buf[i]
		buf[i+3] = 255
	}

	return &image.RGBA{
		Pix:    buf,
		Stride: width * 4,
		Rect:   image.Rect(0, 0, width, height),
	}, nil
}

func isAllBlackRGBA(img *image.RGBA) bool {
	if img == nil || len(img.Pix) == 0 {
		return true
	}
	step := len(img.Pix) / 4096
	if step < 4 {
		step = 4
	}
	step = (step / 4) * 4
	for i := 0; i+2 < len(img.Pix); i += step {
		if img.Pix[i] != 0 || img.Pix[i+1] != 0 || img.Pix[i+2] != 0 {
			return false
		}
	}
	return true
}
