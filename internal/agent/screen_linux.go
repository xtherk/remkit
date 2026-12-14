//go:build linux

package agent

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/png"
	"math/bits"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/randr"
	"github.com/jezek/xgb/xproto"

	"remkit/internal/protocol"
)

func platformScreenProbe() protocol.ScreenCapability {
	if os.Getenv("DISPLAY") != "" {
		if conn, err := xgb.NewConn(); err == nil {
			conn.Close()
			return protocol.ScreenCapability{
				Available: true,
				Backend:   "x11",
			}
		}
	}
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		if conn, err := dbus.SessionBus(); err == nil {
			_ = conn.Close()
			return protocol.ScreenCapability{
				Available: true,
				Backend:   "wayland-portal",
			}
		}
	}
	return protocol.ScreenCapability{
		Available: false,
		Backend:   "linux",
		Reason:    "no X11 (DISPLAY) or Wayland (WAYLAND_DISPLAY) graphical session detected",
	}
}

func platformListDisplays() (*protocol.ScreenDisplaysResult, error) {
	conn, err := xgb.NewConn()
	if err == nil {
		defer conn.Close()
		return listDisplaysX11(conn)
	}
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		return &protocol.ScreenDisplaysResult{
			Backend: "wayland-portal",
			Displays: []protocol.DisplayInfo{
				{
					ID:      "display-0",
					Index:   0,
					Name:    "wayland-default",
					Primary: true,
					Scale:   1.0,
				},
			},
		}, nil
	}
	return nil, fmt.Errorf("connect X11 display: %w", err)
}

func listDisplaysX11(conn *xgb.Conn) (*protocol.ScreenDisplaysResult, error) {
	setup := xproto.Setup(conn)
	screen := setup.DefaultScreen(conn)
	root := screen.Root

	var displays []protocol.DisplayInfo
	if err := randr.Init(conn); err == nil {
		var primaryOut randr.Output
		if pReply, perr := randr.GetOutputPrimary(conn, root).Reply(); perr == nil && pReply != nil {
			primaryOut = pReply.Output
		}
		var outputs []randr.Output
		var cfgTS xproto.Timestamp
		if curReply, cerr := randr.GetScreenResourcesCurrent(conn, root).Reply(); cerr == nil && curReply != nil {
			outputs = curReply.Outputs
			cfgTS = curReply.ConfigTimestamp
		} else if fullReply, ferr := randr.GetScreenResources(conn, root).Reply(); ferr == nil && fullReply != nil {
			outputs = fullReply.Outputs
			cfgTS = fullReply.ConfigTimestamp
		}
		for _, out := range outputs {
			outInfo, oerr := randr.GetOutputInfo(conn, out, cfgTS).Reply()
			if oerr != nil || outInfo == nil || outInfo.Crtc == 0 || outInfo.Connection != randr.ConnectionConnected {
				continue
			}
			crtc, cerr := randr.GetCrtcInfo(conn, outInfo.Crtc, cfgTS).Reply()
			if cerr != nil || crtc == nil || crtc.Width == 0 || crtc.Height == 0 {
				continue
			}
			idx := len(displays)
			displays = append(displays, protocol.DisplayInfo{
				ID:      fmt.Sprintf("display-%d", idx),
				Index:   idx,
				Name:    string(outInfo.Name),
				Primary: out == primaryOut,
				Bounds: protocol.Rect{
					X:      int(crtc.X),
					Y:      int(crtc.Y),
					Width:  int(crtc.Width),
					Height: int(crtc.Height),
				},
				Scale: 1.0,
			})
		}
	}

	if len(displays) == 0 {
		displays = []protocol.DisplayInfo{
			{
				ID:      "display-0",
				Index:   0,
				Name:    "root",
				Primary: true,
				Bounds: protocol.Rect{
					X:      0,
					Y:      0,
					Width:  int(screen.WidthInPixels),
					Height: int(screen.HeightInPixels),
				},
				Scale: 1.0,
			},
		}
	} else {
		hasPrimary := false
		for _, d := range displays {
			if d.Primary {
				hasPrimary = true
				break
			}
		}
		if !hasPrimary {
			displays[0].Primary = true
		}
	}

	return &protocol.ScreenDisplaysResult{
		Backend:  "x11",
		Virtual:  computeVirtualBounds(displays),
		Displays: displays,
	}, nil
}

func platformListWindows(includeHidden bool) (string, []protocol.WindowInfo, error) {
	conn, err := xgb.NewConn()
	if err != nil {
		if os.Getenv("WAYLAND_DISPLAY") != "" {
			return "wayland-portal", nil, fmt.Errorf("window enumeration requires an X11 or XWayland DISPLAY (pure Wayland compositors do not expose global window lists via xdg-desktop-portal)")
		}
		return "x11", nil, fmt.Errorf("connect X11 display: %w", err)
	}
	defer conn.Close()

	setup := xproto.Setup(conn)
	root := setup.DefaultScreen(conn).Root

	activeWin := x11GetWindowPropertyWindow(conn, root, "_NET_ACTIVE_WINDOW")
	hiddenAtom := x11InternAtom(conn, "_NET_WM_STATE_HIDDEN")

	winIDs := x11GetWindowList(conn, root, "_NET_CLIENT_LIST_STACKING")
	if len(winIDs) == 0 {
		winIDs = x11GetWindowList(conn, root, "_NET_CLIENT_LIST")
	}
	// _NET_CLIENT_LIST_STACKING is bottom-to-top; reverse so top-most windows appear first.
	for i, j := 0, len(winIDs)-1; i < j; i, j = i+1, j-1 {
		winIDs[i], winIDs[j] = winIDs[j], winIDs[i]
	}

	windows := make([]protocol.WindowInfo, 0, len(winIDs))
	for _, wid := range winIDs {
		attrs, aerr := xproto.GetWindowAttributes(conn, wid).Reply()
		if aerr != nil || attrs == nil {
			continue
		}
		visible := attrs.MapState == xproto.MapStateViewable
		minimized := x11HasAtomState(conn, wid, hiddenAtom)
		if !includeHidden && !visible && !minimized {
			continue
		}

		bounds, _ := x11GetWindowBounds(conn, root, wid)
		if !includeHidden && !minimized && (bounds.Width <= 0 || bounds.Height <= 0) {
			continue
		}

		title := x11GetWindowTitle(conn, wid)
		className := x11GetWindowClass(conn, wid)
		pid := x11GetWindowPID(conn, wid)
		procName, exePath := linuxLookupProcess(pid)
		if procName == "" && className != "" {
			procName = className
		}

		windows = append(windows, protocol.WindowInfo{
			ID:         fmt.Sprintf("0x%x", uint32(wid)),
			PID:        pid,
			Process:    procName,
			Executable: exePath,
			Title:      title,
			Class:      className,
			Bounds:     bounds,
			Visible:    visible,
			Minimized:  minimized,
			Active:     wid == activeWin,
		})
	}
	return "x11", windows, nil
}

func platformCaptureDisplay(disp protocol.DisplayInfo, allDisplays bool, virtual protocol.Rect) (image.Image, string, error) {
	conn, err := xgb.NewConn()
	if err == nil {
		defer conn.Close()
		rect := disp.Bounds
		if allDisplays {
			rect = virtual
		}
		setup := xproto.Setup(conn)
		root := setup.DefaultScreen(conn).Root
		img, cerr := x11CaptureDrawable(conn, xproto.Drawable(root), rect.X, rect.Y, rect.Width, rect.Height)
		return img, "x11", cerr
	}
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		img, perr := captureWaylandPortal()
		return img, "wayland-portal", perr
	}
	return nil, "x11", fmt.Errorf("connect X11 display: %w", err)
}

func platformCaptureRegion(region protocol.Rect) (image.Image, string, error) {
	conn, err := xgb.NewConn()
	if err == nil {
		defer conn.Close()
		setup := xproto.Setup(conn)
		root := setup.DefaultScreen(conn).Root
		img, cerr := x11CaptureDrawable(conn, xproto.Drawable(root), region.X, region.Y, region.Width, region.Height)
		return img, "x11", cerr
	}
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		img, perr := captureWaylandPortal()
		if perr != nil {
			return nil, "wayland-portal", perr
		}
		rgba := toRGBA(img)
		cropped := cropRGBA(rgba, image.Rect(region.X, region.Y, region.X+region.Width, region.Y+region.Height))
		return cropped, "wayland-portal", nil
	}
	return nil, "x11", fmt.Errorf("connect X11 display: %w", err)
}

func platformCaptureWindow(win protocol.WindowInfo, restore bool, useScreenDC bool) (image.Image, protocol.Rect, string, error) {
	conn, err := xgb.NewConn()
	if err != nil {
		return nil, protocol.Rect{}, "x11", fmt.Errorf("connect X11 display: %w", err)
	}
	defer conn.Close()

	widVal, err := strconv.ParseUint(strings.TrimSpace(win.ID), 0, 32)
	if err != nil {
		return nil, protocol.Rect{}, "x11", fmt.Errorf("invalid X11 window_id %q: %w", win.ID, err)
	}
	wid := xproto.Window(widVal)
	setup := xproto.Setup(conn)
	root := setup.DefaultScreen(conn).Root

	if win.Minimized {
		if !restore {
			return nil, protocol.Rect{}, "x11", fmt.Errorf("window %s (%q) is minimized; pass --restore to map it before capturing", win.ID, win.Title)
		}
		_ = xproto.MapWindowChecked(conn, wid).Check()
		time.Sleep(150 * time.Millisecond)
	}

	bounds, berr := x11GetWindowBounds(conn, root, wid)
	if berr != nil || bounds.Width <= 0 || bounds.Height <= 0 {
		return nil, protocol.Rect{}, "x11", fmt.Errorf("window %s has invalid geometry", win.ID)
	}

	if !useScreenDC {
		if img, cerr := x11CaptureDrawable(conn, xproto.Drawable(wid), 0, 0, bounds.Width, bounds.Height); cerr == nil {
			return img, bounds, "x11-window", nil
		}
	}

	// Fallback: capture window region from root window.
	img, cerr := x11CaptureDrawable(conn, xproto.Drawable(root), bounds.X, bounds.Y, bounds.Width, bounds.Height)
	return img, bounds, "x11-root", cerr
}

func x11InternAtom(conn *xgb.Conn, name string) xproto.Atom {
	reply, err := xproto.InternAtom(conn, true, uint16(len(name)), name).Reply()
	if err != nil || reply == nil {
		return 0
	}
	return reply.Atom
}

func x11GetProperty(conn *xgb.Conn, win xproto.Window, atomName string, maxLen uint32) (*xproto.GetPropertyReply, error) {
	atom := x11InternAtom(conn, atomName)
	if atom == 0 {
		return nil, fmt.Errorf("atom %s not found", atomName)
	}
	return xproto.GetProperty(conn, false, win, atom, xproto.GetPropertyTypeAny, 0, maxLen).Reply()
}

func x11GetWindowPropertyWindow(conn *xgb.Conn, win xproto.Window, atomName string) xproto.Window {
	reply, err := x11GetProperty(conn, win, atomName, 1)
	if err != nil || reply == nil || len(reply.Value) < 4 {
		return 0
	}
	return xproto.Window(binary.LittleEndian.Uint32(reply.Value[:4]))
}

func x11GetWindowList(conn *xgb.Conn, root xproto.Window, atomName string) []xproto.Window {
	reply, err := x11GetProperty(conn, root, atomName, 4096)
	if err != nil || reply == nil || len(reply.Value) < 4 {
		return nil
	}
	n := len(reply.Value) / 4
	out := make([]xproto.Window, 0, n)
	for i := 0; i < n; i++ {
		w := xproto.Window(binary.LittleEndian.Uint32(reply.Value[i*4 : i*4+4]))
		if w != 0 {
			out = append(out, w)
		}
	}
	return out
}

func x11HasAtomState(conn *xgb.Conn, win xproto.Window, target xproto.Atom) bool {
	if target == 0 {
		return false
	}
	reply, err := x11GetProperty(conn, win, "_NET_WM_STATE", 64)
	if err != nil || reply == nil {
		return false
	}
	for i := 0; i+4 <= len(reply.Value); i += 4 {
		a := xproto.Atom(binary.LittleEndian.Uint32(reply.Value[i : i+4]))
		if a == target {
			return true
		}
	}
	return false
}

func x11GetWindowBounds(conn *xgb.Conn, root, win xproto.Window) (protocol.Rect, error) {
	geom, err := xproto.GetGeometry(conn, xproto.Drawable(win)).Reply()
	if err != nil || geom == nil {
		return protocol.Rect{}, err
	}
	tr, err := xproto.TranslateCoordinates(conn, win, root, 0, 0).Reply()
	if err != nil || tr == nil {
		return protocol.Rect{
			X:      int(geom.X),
			Y:      int(geom.Y),
			Width:  int(geom.Width),
			Height: int(geom.Height),
		}, nil
	}
	return protocol.Rect{
		X:      int(tr.DstX),
		Y:      int(tr.DstY),
		Width:  int(geom.Width),
		Height: int(geom.Height),
	}, nil
}

func x11GetWindowTitle(conn *xgb.Conn, win xproto.Window) string {
	if reply, err := x11GetProperty(conn, win, "_NET_WM_NAME", 1024); err == nil && reply != nil && len(reply.Value) > 0 {
		return strings.TrimRight(string(reply.Value), "\x00")
	}
	if reply, err := x11GetProperty(conn, win, "WM_NAME", 1024); err == nil && reply != nil && len(reply.Value) > 0 {
		return strings.TrimRight(string(reply.Value), "\x00")
	}
	return ""
}

func x11GetWindowClass(conn *xgb.Conn, win xproto.Window) string {
	reply, err := x11GetProperty(conn, win, "WM_CLASS", 256)
	if err != nil || reply == nil || len(reply.Value) == 0 {
		return ""
	}
	parts := bytes.Split(reply.Value, []byte{0})
	// WM_CLASS is "instance\0Class\0"; prefer Class if present.
	if len(parts) >= 2 && len(parts[1]) > 0 {
		return string(parts[1])
	}
	if len(parts) >= 1 {
		return string(parts[0])
	}
	return ""
}

func x11GetWindowPID(conn *xgb.Conn, win xproto.Window) int {
	reply, err := x11GetProperty(conn, win, "_NET_WM_PID", 1)
	if err != nil || reply == nil || len(reply.Value) < 4 {
		return 0
	}
	return int(binary.LittleEndian.Uint32(reply.Value[:4]))
}

func linuxLookupProcess(pid int) (string, string) {
	if pid <= 0 {
		return "", ""
	}
	commBytes, _ := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	comm := strings.TrimSpace(string(commBytes))
	exe, _ := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if comm == "" && exe != "" {
		comm = filepath.Base(exe)
	}
	return comm, exe
}

func x11CaptureDrawable(conn *xgb.Conn, drawable xproto.Drawable, x, y, w, h int) (*image.RGBA, error) {
	geom, err := xproto.GetGeometry(conn, drawable).Reply()
	if err != nil || geom == nil {
		return nil, fmt.Errorf("X11 GetGeometry failed: %w", err)
	}

	// Clamp to drawable bounds to prevent X11 BadMatch errors.
	if x < 0 {
		w += x
		x = 0
	}
	if y < 0 {
		h += y
		y = 0
	}
	maxW := int(geom.Width) - x
	maxH := int(geom.Height) - y
	if w > maxW {
		w = maxW
	}
	if h > maxH {
		h = maxH
	}
	if w <= 0 || h <= 0 {
		return nil, fmt.Errorf("capture region is outside drawable bounds (%dx%d)", geom.Width, geom.Height)
	}

	reply, err := xproto.GetImage(
		conn,
		xproto.ImageFormatZPixmap,
		drawable,
		int16(x),
		int16(y),
		uint16(w),
		uint16(h),
		0xffffffff,
	).Reply()
	if err != nil {
		return nil, fmt.Errorf("X11 GetImage failed: %w", err)
	}

	setup := xproto.Setup(conn)
	rMask, gMask, bMask := x11FindVisualMasks(setup, reply.Visual)
	bpp := x11BitsPerPixel(setup, reply.Depth)
	bytesPerPixel := bpp / 8
	if bytesPerPixel < 3 {
		return nil, fmt.Errorf("unsupported X11 pixel format (%d bpp, depth %d)", bpp, reply.Depth)
	}

	data := reply.Data
	expectedMin := w * h * bytesPerPixel
	if len(data) < expectedMin {
		return nil, fmt.Errorf("short X11 image data: got %d, expected at least %d", len(data), expectedMin)
	}

	rShift, rBits := maskShiftBits(rMask)
	gShift, gBits := maskShiftBits(gMask)
	bShift, bBits := maskShiftBits(bMask)
	bigEndian := setup.ImageByteOrder == xproto.ImageOrderMSBFirst

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	stride := len(data) / h
	for row := 0; row < h; row++ {
		srcRow := row * stride
		dstRow := row * img.Stride
		for col := 0; col < w; col++ {
			off := srcRow + col*bytesPerPixel
			var px uint32
			if bytesPerPixel == 4 {
				if bigEndian {
					px = binary.BigEndian.Uint32(data[off : off+4])
				} else {
					px = binary.LittleEndian.Uint32(data[off : off+4])
				}
			} else {
				if bigEndian {
					px = uint32(data[off])<<16 | uint32(data[off+1])<<8 | uint32(data[off+2])
				} else {
					px = uint32(data[off]) | uint32(data[off+1])<<8 | uint32(data[off+2])<<16
				}
			}
			doff := dstRow + col*4
			img.Pix[doff] = scaleMaskChannel(px, rMask, rShift, rBits)
			img.Pix[doff+1] = scaleMaskChannel(px, gMask, gShift, gBits)
			img.Pix[doff+2] = scaleMaskChannel(px, bMask, bShift, bBits)
			img.Pix[doff+3] = 255
		}
	}
	return img, nil
}

func x11FindVisualMasks(setup *xproto.SetupInfo, visualID xproto.Visualid) (uint32, uint32, uint32) {
	for _, s := range setup.Roots {
		for _, d := range s.AllowedDepths {
			for _, v := range d.Visuals {
				if v.VisualId == visualID {
					return v.RedMask, v.GreenMask, v.BlueMask
				}
			}
		}
	}
	// Standard X11 TrueColor BGRA/RGBX fallback.
	return 0x00ff0000, 0x0000ff00, 0x000000ff
}

func x11BitsPerPixel(setup *xproto.SetupInfo, depth byte) int {
	for _, pf := range setup.PixmapFormats {
		if pf.Depth == depth {
			return int(pf.BitsPerPixel)
		}
	}
	return 32
}

func maskShiftBits(mask uint32) (uint, uint) {
	if mask == 0 {
		return 0, 8
	}
	shift := uint(bits.TrailingZeros32(mask))
	width := uint(bits.OnesCount32(mask))
	return shift, width
}

func scaleMaskChannel(px, mask uint32, shift, width uint) uint8 {
	if mask == 0 || width == 0 {
		return 0
	}
	v := (px & mask) >> shift
	if width == 8 {
		return uint8(v)
	}
	maxVal := uint32((1 << width) - 1)
	return uint8((v * 255) / maxVal)
}

// captureWaylandPortal requests a non-interactive desktop screenshot via xdg-desktop-portal over D-Bus.
func captureWaylandPortal() (image.Image, error) {
	conn, err := dbus.SessionBus()
	if err != nil {
		return nil, fmt.Errorf("connect session D-Bus for Wayland portal: %w", err)
	}
	defer conn.Close()

	token := fmt.Sprintf("remkit_%d", time.Now().UnixNano())
	sender := strings.TrimPrefix(conn.Names()[0], ":")
	sender = strings.ReplaceAll(sender, ".", "_")
	expectedPath := dbus.ObjectPath(fmt.Sprintf("/org/freedesktop/portal/desktop/request/%s/%s", sender, token))

	if err := conn.AddMatchSignal(
		dbus.WithMatchInterface("org.freedesktop.portal.Request"),
		dbus.WithMatchMember("Response"),
		dbus.WithMatchObjectPath(expectedPath),
	); err != nil {
		return nil, fmt.Errorf("subscribe portal response: %w", err)
	}

	sigCh := make(chan *dbus.Signal, 2)
	conn.Signal(sigCh)
	defer conn.RemoveSignal(sigCh)

	obj := conn.Object("org.freedesktop.portal.Desktop", "/org/freedesktop/portal/desktop")
	opts := map[string]dbus.Variant{
		"handle_token": dbus.MakeVariant(token),
		"interactive":  dbus.MakeVariant(false),
	}
	var reqPath dbus.ObjectPath
	if err := obj.Call("org.freedesktop.portal.Screenshot.Screenshot", 0, "", opts).Store(&reqPath); err != nil {
		return nil, fmt.Errorf("xdg-desktop-portal Screenshot call failed: %w", err)
	}

	timeout := time.NewTimer(15 * time.Second)
	defer timeout.Stop()

	for {
		select {
		case sig := <-sigCh:
			if sig == nil {
				continue
			}
			if sig.Path != expectedPath && sig.Path != reqPath {
				continue
			}
			if len(sig.Body) < 2 {
				return nil, fmt.Errorf("unexpected portal response payload")
			}
			respCode, _ := sig.Body[0].(uint32)
			if respCode != 0 {
				return nil, fmt.Errorf("Wayland portal screenshot rejected or cancelled (response=%d)", respCode)
			}
			results, _ := sig.Body[1].(map[string]dbus.Variant)
			uriVar, ok := results["uri"]
			if !ok {
				return nil, fmt.Errorf("Wayland portal response missing screenshot uri")
			}
			rawURI, _ := uriVar.Value().(string)
			parsed, err := url.Parse(rawURI)
			if err != nil || parsed.Scheme != "file" {
				return nil, fmt.Errorf("unsupported portal screenshot uri %q", rawURI)
			}
			filePath, err := url.PathUnescape(parsed.Path)
			if err != nil {
				filePath = parsed.Path
			}
			f, err := os.Open(filePath)
			if err != nil {
				return nil, fmt.Errorf("open portal screenshot %s: %w", filePath, err)
			}
			defer f.Close()
			img, err := png.Decode(f)
			if err != nil {
				return nil, fmt.Errorf("decode portal png: %w", err)
			}
			return img, nil

		case <-timeout.C:
			return nil, fmt.Errorf("timed out waiting for Wayland xdg-desktop-portal screenshot response")
		}
	}
}
