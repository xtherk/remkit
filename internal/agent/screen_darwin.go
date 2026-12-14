//go:build darwin

package agent

import (
	"fmt"
	"image"
	"image/png"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"

	"remkit/internal/protocol"
)

type cgPoint struct {
	X float64
	Y float64
}

type cgSize struct {
	Width  float64
	Height float64
}

type cgRect struct {
	Origin cgPoint
	Size   cgSize
}

const (
	kCGWindowListOptionAll                 = 0
	kCGWindowListOptionOnScreenOnly        = 1 << 0
	kCGWindowListExcludeDesktopElements    = 1 << 4
	kCFStringEncodingUTF8                  = 0x08000100
	kCFNumberSInt64Type                    = 4
)

var (
	macInitOnce sync.Once
	macInitErr  error

	fnCGGetActiveDisplayList               func(maxDisplays uint32, activeDisplays *uint32, displayCount *uint32) int32
	fnCGMainDisplayID                      func() uint32
	fnCGDisplayBounds                      func(display uint32) cgRect
	fnCGDisplayPixelsWide                  func(display uint32) uintptr
	fnCGPreflightScreenCaptureAccess       func() bool
	fnCGWindowListCopyWindowInfo           func(option uint32, relativeToWindow uint32) uintptr
	fnCGRectMakeWithDictionaryRep          func(dict uintptr, rect *cgRect) bool
	fnCFArrayGetCount                      func(arr uintptr) int64
	fnCFArrayGetValueAtIndex               func(arr uintptr, idx int64) uintptr
	fnCFDictionaryGetValue                 func(dict uintptr, key uintptr) uintptr
	fnCFStringCreateWithCString            func(alloc uintptr, cStr string, encoding uint32) uintptr
	fnCFStringGetCString                   func(str uintptr, buf *byte, bufSize int64, encoding uint32) bool
	fnCFNumberGetValue                     func(num uintptr, theType int64, valuePtr unsafe.Pointer) bool
	fnCFBooleanGetValue                    func(b uintptr) bool
	fnCFRelease                            func(ref uintptr)
)

func initDarwinScreen() error {
	macInitOnce.Do(func() {
		cg, err := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			macInitErr = fmt.Errorf("dlopen CoreGraphics: %w", err)
			return
		}
		cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			macInitErr = fmt.Errorf("dlopen CoreFoundation: %w", err)
			return
		}

		purego.RegisterLibFunc(&fnCGGetActiveDisplayList, cg, "CGGetActiveDisplayList")
		purego.RegisterLibFunc(&fnCGMainDisplayID, cg, "CGMainDisplayID")
		purego.RegisterLibFunc(&fnCGDisplayBounds, cg, "CGDisplayBounds")
		purego.RegisterLibFunc(&fnCGDisplayPixelsWide, cg, "CGDisplayPixelsWide")
		purego.RegisterLibFunc(&fnCGWindowListCopyWindowInfo, cg, "CGWindowListCopyWindowInfo")
		purego.RegisterLibFunc(&fnCGRectMakeWithDictionaryRep, cg, "CGRectMakeWithDictionaryRepresentation")
		if sym, serr := purego.Dlsym(cg, "CGPreflightScreenCaptureAccess"); serr == nil && sym != 0 {
			purego.RegisterFunc(&fnCGPreflightScreenCaptureAccess, sym)
		}

		purego.RegisterLibFunc(&fnCFArrayGetCount, cf, "CFArrayGetCount")
		purego.RegisterLibFunc(&fnCFArrayGetValueAtIndex, cf, "CFArrayGetValueAtIndex")
		purego.RegisterLibFunc(&fnCFDictionaryGetValue, cf, "CFDictionaryGetValue")
		purego.RegisterLibFunc(&fnCFStringCreateWithCString, cf, "CFStringCreateWithCString")
		purego.RegisterLibFunc(&fnCFStringGetCString, cf, "CFStringGetCString")
		purego.RegisterLibFunc(&fnCFNumberGetValue, cf, "CFNumberGetValue")
		purego.RegisterLibFunc(&fnCFBooleanGetValue, cf, "CFBooleanGetValue")
		purego.RegisterLibFunc(&fnCFRelease, cf, "CFRelease")
	})
	return macInitErr
}

func platformScreenProbe() protocol.ScreenCapability {
	if err := initDarwinScreen(); err != nil {
		return protocol.ScreenCapability{
			Available: false,
			Backend:   "macos",
			Reason:    err.Error(),
		}
	}
	if _, err := exec.LookPath("/usr/sbin/screencapture"); err != nil {
		return protocol.ScreenCapability{
			Available: false,
			Backend:   "macos",
			Reason:    "/usr/sbin/screencapture not found",
		}
	}
	if fnCGPreflightScreenCaptureAccess != nil && !fnCGPreflightScreenCaptureAccess() {
		return protocol.ScreenCapability{
			Available: false,
			Backend:   "macos-screencapture",
			Reason:    "macOS Screen Recording permission not granted to remkit-agent (System Settings -> Privacy & Security -> Screen Recording)",
		}
	}
	return protocol.ScreenCapability{
		Available: true,
		Backend:   "macos-screencapture",
	}
}

func platformListDisplays() (*protocol.ScreenDisplaysResult, error) {
	if err := initDarwinScreen(); err != nil {
		return nil, err
	}

	const maxDisplays = 32
	ids := make([]uint32, maxDisplays)
	var count uint32
	if st := fnCGGetActiveDisplayList(maxDisplays, &ids[0], &count); st != 0 {
		return nil, fmt.Errorf("CGGetActiveDisplayList failed (status=%d)", st)
	}
	mainID := fnCGMainDisplayID()

	displays := make([]protocol.DisplayInfo, 0, count)
	for i := uint32(0); i < count; i++ {
		id := ids[i]
		b := fnCGDisplayBounds(id)
		scale := 1.0
		if b.Size.Width > 0 {
			if pxW := fnCGDisplayPixelsWide(id); pxW > 0 {
				scale = math.Round((float64(pxW)/b.Size.Width)*100) / 100
			}
		}
		displays = append(displays, protocol.DisplayInfo{
			ID:      fmt.Sprintf("%d", id),
			Index:   int(i),
			Name:    fmt.Sprintf("display-%d", i),
			Primary: id == mainID,
			Bounds: protocol.Rect{
				X:      int(math.Round(b.Origin.X)),
				Y:      int(math.Round(b.Origin.Y)),
				Width:  int(math.Round(b.Size.Width)),
				Height: int(math.Round(b.Size.Height)),
			},
			Scale: scale,
		})
	}

	return &protocol.ScreenDisplaysResult{
		Backend:  "macos-coregraphics",
		Virtual:  computeVirtualBounds(displays),
		Displays: displays,
	}, nil
}

func platformListWindows(includeHidden bool) (string, []protocol.WindowInfo, error) {
	if err := initDarwinScreen(); err != nil {
		return "macos-coregraphics", nil, err
	}

	opts := uint32(kCGWindowListOptionOnScreenOnly | kCGWindowListExcludeDesktopElements)
	if includeHidden {
		opts = kCGWindowListOptionAll
	}
	arr := fnCGWindowListCopyWindowInfo(opts, 0)
	if arr == 0 {
		return "macos-coregraphics", nil, fmt.Errorf("CGWindowListCopyWindowInfo returned null")
	}
	defer fnCFRelease(arr)

	kNumber := cfStr("kCGWindowNumber")
	kOwnerPID := cfStr("kCGWindowOwnerPID")
	kOwnerName := cfStr("kCGWindowOwnerName")
	kName := cfStr("kCGWindowName")
	kLayer := cfStr("kCGWindowLayer")
	kBounds := cfStr("kCGWindowBounds")
	kIsOnscreen := cfStr("kCGWindowIsOnscreen")
	defer func() {
		for _, k := range []uintptr{kNumber, kOwnerPID, kOwnerName, kName, kLayer, kBounds, kIsOnscreen} {
			if k != 0 {
				fnCFRelease(k)
			}
		}
	}()

	count := fnCFArrayGetCount(arr)
	windows := make([]protocol.WindowInfo, 0, count)
	foundActive := false

	for i := int64(0); i < count; i++ {
		dict := fnCFArrayGetValueAtIndex(arr, i)
		if dict == 0 {
			continue
		}
		layer, _ := cfDictInt64(dict, kLayer)
		if !includeHidden && layer != 0 {
			continue
		}
		winNum, ok := cfDictInt64(dict, kNumber)
		if !ok || winNum == 0 {
			continue
		}
		pid, _ := cfDictInt64(dict, kOwnerPID)
		owner := cfDictString(dict, kOwnerName)
		title := cfDictString(dict, kName)
		visible := cfDictBool(dict, kIsOnscreen, true)

		var bounds protocol.Rect
		if bDict := fnCFDictionaryGetValue(dict, kBounds); bDict != 0 {
			var r cgRect
			if fnCGRectMakeWithDictionaryRep(bDict, &r) {
				bounds = protocol.Rect{
					X:      int(math.Round(r.Origin.X)),
					Y:      int(math.Round(r.Origin.Y)),
					Width:  int(math.Round(r.Size.Width)),
					Height: int(math.Round(r.Size.Height)),
				}
			}
		}

		if !includeHidden && (!visible || bounds.Width <= 0 || bounds.Height <= 0) {
			continue
		}

		active := false
		if !foundActive && visible && layer == 0 && bounds.Width > 0 && bounds.Height > 0 {
			active = true
			foundActive = true
		}

		windows = append(windows, protocol.WindowInfo{
			ID:      strconv.FormatInt(winNum, 10),
			PID:     int(pid),
			Process: owner,
			Title:   title,
			Bounds:  bounds,
			Visible: visible,
			Active:  active,
		})
	}
	return "macos-coregraphics", windows, nil
}

func platformCaptureDisplay(disp protocol.DisplayInfo, allDisplays bool, virtual protocol.Rect) (image.Image, string, error) {
	if allDisplays {
		img, err := runMacScreenCapture("-x", "-t", "png", "-R", fmt.Sprintf("%d,%d,%d,%d", virtual.X, virtual.Y, virtual.Width, virtual.Height))
		return img, "macos-screencapture", err
	}
	// screencapture -D is 1-based display index.
	img, err := runMacScreenCapture("-x", "-t", "png", "-D", strconv.Itoa(disp.Index+1))
	return img, "macos-screencapture", err
}

func platformCaptureRegion(region protocol.Rect) (image.Image, string, error) {
	img, err := runMacScreenCapture("-x", "-t", "png", "-R", fmt.Sprintf("%d,%d,%d,%d", region.X, region.Y, region.Width, region.Height))
	return img, "macos-screencapture", err
}

func platformCaptureWindow(win protocol.WindowInfo, restore bool, useScreenDC bool) (image.Image, protocol.Rect, string, error) {
	if useScreenDC && win.Bounds.Width > 0 && win.Bounds.Height > 0 {
		img, err := runMacScreenCapture("-x", "-t", "png", "-R", fmt.Sprintf("%d,%d,%d,%d", win.Bounds.X, win.Bounds.Y, win.Bounds.Width, win.Bounds.Height))
		return img, win.Bounds, "macos-screencapture-region", err
	}
	wid := strings.TrimSpace(win.ID)
	if wid == "" {
		return nil, protocol.Rect{}, "macos-screencapture", fmt.Errorf("empty macOS window_id")
	}
	// -o omits the window drop shadow.
	img, err := runMacScreenCapture("-x", "-o", "-t", "png", "-l", wid)
	return img, win.Bounds, "macos-screencapture-window", err
}

func runMacScreenCapture(args ...string) (image.Image, error) {
	tmp, err := os.CreateTemp("", "remkit-cap-*.png")
	if err != nil {
		return nil, err
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(tmpPath)

	fullArgs := append(args, tmpPath)
	cmd := exec.Command("/usr/sbin/screencapture", fullArgs...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return nil, fmt.Errorf("screencapture failed: %v (%s)", err, msg)
		}
		return nil, fmt.Errorf("screencapture failed: %w (ensure Screen Recording permission is granted)", err)
	}

	f, err := os.Open(tmpPath)
	if err != nil {
		return nil, fmt.Errorf("open captured screenshot: %w", err)
	}
	defer f.Close()

	img, err := png.Decode(f)
	if err != nil {
		return nil, fmt.Errorf("decode captured png: %w", err)
	}
	return img, nil
}

func cfStr(s string) uintptr {
	return fnCFStringCreateWithCString(0, s, kCFStringEncodingUTF8)
}

func cfDictString(dict, key uintptr) string {
	val := fnCFDictionaryGetValue(dict, key)
	if val == 0 {
		return ""
	}
	buf := make([]byte, 1024)
	if !fnCFStringGetCString(val, &buf[0], int64(len(buf)), kCFStringEncodingUTF8) {
		return ""
	}
	for i, b := range buf {
		if b == 0 {
			return string(buf[:i])
		}
	}
	return string(buf)
}

func cfDictInt64(dict, key uintptr) (int64, bool) {
	val := fnCFDictionaryGetValue(dict, key)
	if val == 0 {
		return 0, false
	}
	var out int64
	if !fnCFNumberGetValue(val, kCFNumberSInt64Type, unsafe.Pointer(&out)) {
		return 0, false
	}
	return out, true
}

func cfDictBool(dict, key uintptr, def bool) bool {
	val := fnCFDictionaryGetValue(dict, key)
	if val == 0 {
		return def
	}
	return fnCFBooleanGetValue(val)
}
