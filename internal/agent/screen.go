package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"remkit/internal/protocol"
)

const (
	defaultJPEGQuality = 85
	maxCaptureDim      = 16384
)

type screenBackend interface {
	Probe() protocol.ScreenCapability
	ListDisplays() (*protocol.ScreenDisplaysResult, error)
	ListWindows(includeHidden bool) (string, []protocol.WindowInfo, error)
	CaptureDisplay(disp protocol.DisplayInfo, allDisplays bool, virtual protocol.Rect) (image.Image, string, error)
	CaptureRegion(region protocol.Rect) (image.Image, string, error)
	CaptureWindow(win protocol.WindowInfo, restore bool, useScreenDC bool) (image.Image, protocol.Rect, string, error)
}

type nativeScreenBackend struct{}

func (nativeScreenBackend) Probe() protocol.ScreenCapability { return platformScreenProbe() }
func (nativeScreenBackend) ListDisplays() (*protocol.ScreenDisplaysResult, error) {
	return platformListDisplays()
}
func (nativeScreenBackend) ListWindows(includeHidden bool) (string, []protocol.WindowInfo, error) {
	return platformListWindows(includeHidden)
}
func (nativeScreenBackend) CaptureDisplay(disp protocol.DisplayInfo, allDisplays bool, virtual protocol.Rect) (image.Image, string, error) {
	return platformCaptureDisplay(disp, allDisplays, virtual)
}
func (nativeScreenBackend) CaptureRegion(region protocol.Rect) (image.Image, string, error) {
	return platformCaptureRegion(region)
}
func (nativeScreenBackend) CaptureWindow(win protocol.WindowInfo, restore bool, useScreenDC bool) (image.Image, protocol.Rect, string, error) {
	return platformCaptureWindow(win, restore, useScreenDC)
}

func (a *Agent) screenBackend() screenBackend {
	if a.screen != nil {
		return a.screen
	}
	return nativeScreenBackend{}
}

// ScreenCapability reports whether screen capture is enabled and available on this host.
func (a *Agent) ScreenCapability() *protocol.ScreenCapability {
	if !a.screenEnabled {
		return &protocol.ScreenCapability{
			Enabled:   false,
			Available: false,
			Reason:    "screen capture is disabled on this agent (--screen=false / REMKIT_SCREEN=false)",
		}
	}
	cap := a.screenBackend().Probe()
	cap.Enabled = true
	return &cap
}

// ScreenDisplays lists attached displays and combined virtual desktop bounds.
func (a *Agent) ScreenDisplays() (*protocol.ScreenDisplaysResult, error) {
	if !a.screenEnabled {
		return nil, forbiddenErr(errors.New("screen capture is disabled on this agent"))
	}
	res, err := a.screenBackend().ListDisplays()
	if err != nil {
		return nil, internalErr(err.Error())
	}
	if res.Virtual.Width == 0 && res.Virtual.Height == 0 && len(res.Displays) > 0 {
		res.Virtual = computeVirtualBounds(res.Displays)
	}
	return res, nil
}

// ScreenWindows lists desktop windows matching optional filters (PID, process name, title).
func (a *Agent) ScreenWindows(p protocol.ScreenWindowsParams) (*protocol.ScreenWindowsResult, error) {
	if !a.screenEnabled {
		return nil, forbiddenErr(errors.New("screen capture is disabled on this agent"))
	}
	sb := a.screenBackend()
	backend, rawWindows, err := sb.ListWindows(p.IncludeHidden)
	if err != nil {
		return nil, internalErr(err.Error())
	}
	if dispRes, derr := sb.ListDisplays(); derr == nil && dispRes != nil && len(dispRes.Displays) > 0 {
		assignWindowDisplays(rawWindows, dispRes.Displays)
	}
	filtered, err := filterWindows(rawWindows, p)
	if err != nil {
		return nil, err
	}
	return &protocol.ScreenWindowsResult{
		Backend: backend,
		Windows: filtered,
	}, nil
}

// ScreenCapture executes a screenshot via JSON-RPC.
// When RemotePath is set, the image is saved directly on the remote host.
// When IncludeData is true (or RemotePath is empty), DataBase64 is populated.
func (a *Agent) ScreenCapture(ctx context.Context, p protocol.ScreenCaptureParams) (*protocol.ScreenCaptureResult, error) {
	data, meta, err := a.captureScreenBytes(ctx, p)
	if err != nil {
		return nil, err
	}
	res := &protocol.ScreenCaptureResult{
		ScreenCaptureMeta: *meta,
	}
	if p.IncludeData || strings.TrimSpace(p.RemotePath) == "" {
		res.DataBase64 = base64.StdEncoding.EncodeToString(data)
	}
	return res, nil
}

// handleScreenCapture serves POST /api/v1/screen/capture and streams raw image bytes
// along with base64-encoded JSON metadata in the X-Remkit-Screen-Meta response header.
func (a *Agent) handleScreenCapture(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	defer r.Body.Close()

	body, err := io.ReadAll(io.LimitReader(r.Body, 4*1024*1024))
	if err != nil {
		http.Error(w, fmt.Sprintf("read body: %v", err), http.StatusBadRequest)
		return
	}
	var p protocol.ScreenCaptureParams
	if len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, &p); err != nil {
			http.Error(w, fmt.Sprintf("invalid json: %v", err), http.StatusBadRequest)
			return
		}
	}

	data, meta, err := a.captureScreenBytes(r.Context(), p)
	if err != nil {
		status := http.StatusInternalServerError
		msg := err.Error()
		if rpcErr, ok := err.(*protocol.RPCError); ok {
			switch rpcErr.Code {
			case protocol.ErrCodeInvalidParams:
				status = http.StatusBadRequest
			case protocol.ErrCodeForbidden:
				status = http.StatusForbidden
			case protocol.ErrCodeNotFound:
				status = http.StatusNotFound
			case protocol.ErrCodeConflict:
				status = http.StatusConflict
			}
		}
		http.Error(w, msg, status)
		return
	}

	metaJSON, err := json.Marshal(meta)
	if err != nil {
		http.Error(w, fmt.Sprintf("marshal metadata: %v", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", meta.MimeType)
	w.Header().Set("X-Remkit-Screen-Meta", base64.StdEncoding.EncodeToString(metaJSON))
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
	_, _ = w.Write(data)
}

func (a *Agent) captureScreenBytes(ctx context.Context, p protocol.ScreenCaptureParams) ([]byte, *protocol.ScreenCaptureMeta, error) {
	if !a.screenEnabled {
		return nil, nil, forbiddenErr(errors.New("screen capture is disabled on this agent"))
	}
	if rpcErr := a.checkPermission("screen.capture"); rpcErr != nil {
		return nil, nil, rpcErr
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	mode, err := resolveCaptureMode(p)
	if err != nil {
		return nil, nil, err
	}

	var (
		img          image.Image
		backend      string
		capturedRect protocol.Rect
		scale        float64
		dispInfo     *protocol.DisplayInfo
		winInfo      *protocol.WindowInfo
		matchedCount int
	)

	sb := a.screenBackend()

	switch mode {
	case "display", "all":
		dispRes, derr := sb.ListDisplays()
		if derr != nil {
			return nil, nil, internalErr(derr.Error())
		}
		if len(dispRes.Displays) == 0 {
			return nil, nil, notFoundErr("no active displays found")
		}
		virtual := dispRes.Virtual
		if virtual.Width == 0 && virtual.Height == 0 {
			virtual = computeVirtualBounds(dispRes.Displays)
		}

		if mode == "all" {
			img, backend, err = sb.CaptureDisplay(dispRes.Displays[0], true, virtual)
			if err != nil {
				return nil, nil, internalErr(err.Error())
			}
			capturedRect = virtual
			scale = dispRes.Displays[0].Scale
		} else {
			chosen, cerr := selectDisplay(dispRes.Displays, p.Display, p.DisplayID)
			if cerr != nil {
				return nil, nil, cerr
			}
			img, backend, err = sb.CaptureDisplay(chosen, false, virtual)
			if err != nil {
				return nil, nil, internalErr(err.Error())
			}
			capturedRect = chosen.Bounds
			scale = chosen.Scale
			chosenCopy := chosen
			dispInfo = &chosenCopy
		}

	case "region":
		if p.Region == nil || p.Region.Width <= 0 || p.Region.Height <= 0 {
			return nil, nil, invalidParamsErr("region width and height must be positive")
		}
		if p.Region.Width > maxCaptureDim || p.Region.Height > maxCaptureDim {
			return nil, nil, invalidParamsErr(fmt.Sprintf("region dimensions exceed maximum (%d)", maxCaptureDim))
		}
		img, backend, err = sb.CaptureRegion(*p.Region)
		if err != nil {
			return nil, nil, internalErr(err.Error())
		}
		capturedRect = *p.Region

	case "window", "active":
		_, rawWindows, werr := sb.ListWindows(false)
		if werr != nil {
			return nil, nil, internalErr(werr.Error())
		}
		var displays []protocol.DisplayInfo
		if dispRes, derr := sb.ListDisplays(); derr == nil && dispRes != nil {
			displays = dispRes.Displays
			assignWindowDisplays(rawWindows, displays)
		}

		var target protocol.WindowInfo
		if mode == "active" {
			found := false
			for _, w := range rawWindows {
				if w.Active {
					target = w
					found = true
					break
				}
			}
			if !found {
				return nil, nil, notFoundErr("no active foreground window found")
			}
			matchedCount = 1
		} else if strings.TrimSpace(p.WindowID) != "" {
			wantID := strings.TrimSpace(p.WindowID)
			found := false
			for _, w := range rawWindows {
				if strings.EqualFold(w.ID, wantID) {
					target = w
					found = true
					break
				}
			}
			if !found {
				// Retry including hidden windows in case caller passed an explicit window ID.
				if _, allWin, err2 := sb.ListWindows(true); err2 == nil {
					assignWindowDisplays(allWin, displays)
					for _, w := range allWin {
						if strings.EqualFold(w.ID, wantID) {
							target = w
							found = true
							break
						}
					}
				}
			}
			if !found {
				return nil, nil, notFoundErr(fmt.Sprintf("window %q not found", wantID))
			}
			matchedCount = 1
		} else {
			incMin := true
			matches, ferr := filterWindows(rawWindows, protocol.ScreenWindowsParams{
				PID:              p.PID,
				Process:          p.Process,
				Title:            p.Title,
				TitleRegex:       p.TitleRegex,
				IncludeHidden:    false,
				IncludeMinimized: &incMin,
			})
			if ferr != nil {
				return nil, nil, ferr
			}
			matchedCount = len(matches)
			chosen, perr := pickWindow(matches, p.Pick)
			if perr != nil {
				return nil, nil, perr
			}
			target = chosen
		}

		var winRect protocol.Rect
		img, winRect, backend, err = sb.CaptureWindow(target, p.Restore, p.UseScreenDC)
		if err != nil {
			return nil, nil, internalErr(err.Error())
		}
		if winRect.Width > 0 && winRect.Height > 0 {
			target.Bounds = winRect
			capturedRect = winRect
		} else {
			capturedRect = target.Bounds
		}
		for _, d := range displays {
			if d.ID == target.DisplayID {
				scale = d.Scale
				break
			}
		}
		targetCopy := target
		winInfo = &targetCopy

	default:
		return nil, nil, invalidParamsErr(fmt.Sprintf("unsupported capture mode %q", mode))
	}

	if img == nil {
		return nil, nil, internalErr("capture returned empty image")
	}

	origBounds := img.Bounds()
	origW, origH := origBounds.Dx(), origBounds.Dy()
	if origW <= 0 || origH <= 0 {
		return nil, nil, internalErr("captured image has zero dimensions")
	}

	resized := resizeImage(img, p.MaxWidth, p.MaxHeight)
	finalBounds := resized.Bounds()

	encoded, format, mimeType, err := encodeImage(resized, p.Format, p.Quality)
	if err != nil {
		return nil, nil, err
	}
	sum := sha256.Sum256(encoded)

	meta := &protocol.ScreenCaptureMeta{
		Mode:         mode,
		Backend:      backend,
		Format:       format,
		MimeType:     mimeType,
		Width:        finalBounds.Dx(),
		Height:       finalBounds.Dy(),
		OrigWidth:    origW,
		OrigHeight:   origH,
		Scale:        scale,
		Bounds:       capturedRect,
		Bytes:        int64(len(encoded)),
		SHA256:       hex.EncodeToString(sum[:]),
		Display:      dispInfo,
		Window:       winInfo,
		MatchedCount: matchedCount,
		CapturedAt:   time.Now().UTC(),
	}

	if strings.TrimSpace(p.RemotePath) != "" {
		sc, rpcErr := a.resolveScope(p.ScopeParams)
		if rpcErr != nil {
			return nil, nil, rpcErr
		}
		absPath, rerr := sc.paths.Resolve(p.RemotePath)
		if rerr != nil {
			return nil, nil, forbiddenErr(rerr)
		}
		if err := writeBytesAtomic(absPath, encoded); err != nil {
			return nil, nil, mapOSErr(err)
		}
		meta.RemotePath = absPath
	}

	return encoded, meta, nil
}

func writeBytesAtomic(target string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".remkit-cap-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, target); err != nil {
		if cerr := copyFileFallback(tmpName, target); cerr != nil {
			return err
		}
		return nil
	}
	cleanup = false
	return nil
}

func resolveCaptureMode(p protocol.ScreenCaptureParams) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(p.Mode))
	if mode != "" {
		switch mode {
		case "display", "screen", "fullscreen":
			return "display", nil
		case "all", "all_displays", "virtual":
			return "all", nil
		case "window":
			return "window", nil
		case "active":
			return "active", nil
		case "region":
			return "region", nil
		default:
			return "", invalidParamsErr(fmt.Sprintf("invalid mode %q (expected display, all, window, active, or region)", p.Mode))
		}
	}
	if p.Region != nil {
		return "region", nil
	}
	if strings.TrimSpace(p.WindowID) != "" || p.PID > 0 || strings.TrimSpace(p.Process) != "" || strings.TrimSpace(p.Title) != "" {
		return "window", nil
	}
	if p.Active {
		return "active", nil
	}
	if p.AllDisplays {
		return "all", nil
	}
	return "display", nil
}

func selectDisplay(displays []protocol.DisplayInfo, index *int, displayID string) (protocol.DisplayInfo, error) {
	if id := strings.TrimSpace(displayID); id != "" {
		for _, d := range displays {
			if strings.EqualFold(d.ID, id) || strings.EqualFold(d.Name, id) {
				return d, nil
			}
		}
		return protocol.DisplayInfo{}, notFoundErr(fmt.Sprintf("display %q not found (available: %d)", id, len(displays)))
	}
	if index != nil {
		idx := *index
		if idx < 0 || idx >= len(displays) {
			return protocol.DisplayInfo{}, invalidParamsErr(fmt.Sprintf("display index %d out of range (0..%d)", idx, len(displays)-1))
		}
		return displays[idx], nil
	}
	for _, d := range displays {
		if d.Primary {
			return d, nil
		}
	}
	return displays[0], nil
}

func filterWindows(all []protocol.WindowInfo, p protocol.ScreenWindowsParams) ([]protocol.WindowInfo, error) {
	includeMinimized := true
	if p.IncludeMinimized != nil {
		includeMinimized = *p.IncludeMinimized
	}

	var titleRe *regexp.Regexp
	titleQuery := strings.TrimSpace(p.Title)
	if titleQuery != "" && p.TitleRegex {
		re, err := regexp.Compile(titleQuery)
		if err != nil {
			return nil, invalidParamsErr(fmt.Sprintf("invalid title_regex %q: %v", titleQuery, err))
		}
		titleRe = re
	}

	procQuery := strings.ToLower(strings.TrimSpace(p.Process))
	procHasGlob := strings.ContainsAny(procQuery, "*?[")
	titleLower := strings.ToLower(titleQuery)

	out := make([]protocol.WindowInfo, 0, len(all))
	for _, w := range all {
		if !p.IncludeHidden {
			if !w.Visible {
				continue
			}
			if !w.Minimized && (w.Bounds.Width <= 0 || w.Bounds.Height <= 0) {
				continue
			}
		}
		if !includeMinimized && w.Minimized {
			continue
		}
		if p.PID > 0 && w.PID != p.PID {
			continue
		}
		if procQuery != "" && !matchProcessName(w.Process, w.Executable, procQuery, procHasGlob) {
			continue
		}
		if titleQuery != "" {
			if titleRe != nil {
				if !titleRe.MatchString(w.Title) {
					continue
				}
			} else if !strings.Contains(strings.ToLower(w.Title), titleLower) {
				continue
			}
		}
		out = append(out, w)
	}
	return out, nil
}

func matchProcessName(procName, exePath, queryLower string, hasGlob bool) bool {
	candidates := []string{strings.ToLower(strings.TrimSpace(procName))}
	if exe := strings.TrimSpace(exePath); exe != "" {
		base := strings.ToLower(filepath.Base(exe))
		if base != candidates[0] {
			candidates = append(candidates, base)
		}
	}
	queryNoExe := strings.TrimSuffix(queryLower, ".exe")
	for _, c := range candidates {
		if c == "" {
			continue
		}
		cNoExe := strings.TrimSuffix(c, ".exe")
		if hasGlob {
			if ok, _ := path.Match(queryLower, c); ok {
				return true
			}
			if ok, _ := path.Match(queryNoExe, cNoExe); ok {
				return true
			}
		} else {
			if strings.Contains(c, queryLower) || strings.Contains(cNoExe, queryNoExe) {
				return true
			}
		}
	}
	return false
}

func pickWindow(matches []protocol.WindowInfo, policy string) (protocol.WindowInfo, error) {
	if len(matches) == 0 {
		return protocol.WindowInfo{}, notFoundErr("no matching window found")
	}

	pol := strings.ToLower(strings.TrimSpace(policy))
	if pol == "" {
		pol = "auto"
	}

	switch pol {
	case "strict":
		if len(matches) == 1 {
			return matches[0], nil
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "multiple windows (%d) matched; specify window_id or --pick largest|first|active:\n", len(matches))
		limit := len(matches)
		if limit > 10 {
			limit = 10
		}
		for i := 0; i < limit; i++ {
			w := matches[i]
			fmt.Fprintf(&sb, "  - id=%s pid=%d process=%q title=%q (%dx%d)\n", w.ID, w.PID, w.Process, w.Title, w.Bounds.Width, w.Bounds.Height)
		}
		return protocol.WindowInfo{}, conflictErr(strings.TrimSpace(sb.String()))

	case "first":
		return matches[0], nil

	case "active":
		for _, w := range matches {
			if w.Active {
				return w, nil
			}
		}
		return protocol.WindowInfo{}, notFoundErr("none of the matching windows is currently active")

	case "largest":
		return pickLargestWindow(matches), nil

	case "auto":
		if len(matches) == 1 {
			return matches[0], nil
		}
		for _, w := range matches {
			if w.Active && !w.Minimized && w.Bounds.Width > 0 && w.Bounds.Height > 0 {
				return w, nil
			}
		}
		return pickLargestWindow(matches), nil

	default:
		return protocol.WindowInfo{}, invalidParamsErr(fmt.Sprintf("invalid pick policy %q (expected auto, strict, largest, first, or active)", policy))
	}
}

func pickLargestWindow(matches []protocol.WindowInfo) protocol.WindowInfo {
	bestIdx := -1
	bestArea := int64(-1)
	for i, w := range matches {
		if w.Minimized {
			continue
		}
		area := int64(w.Bounds.Width) * int64(w.Bounds.Height)
		if area > bestArea {
			bestArea = area
			bestIdx = i
		}
	}
	if bestIdx >= 0 {
		return matches[bestIdx]
	}
	return matches[0]
}

func computeVirtualBounds(displays []protocol.DisplayInfo) protocol.Rect {
	if len(displays) == 0 {
		return protocol.Rect{}
	}
	minX := displays[0].Bounds.X
	minY := displays[0].Bounds.Y
	maxX := displays[0].Bounds.X + displays[0].Bounds.Width
	maxY := displays[0].Bounds.Y + displays[0].Bounds.Height
	for _, d := range displays[1:] {
		if d.Bounds.X < minX {
			minX = d.Bounds.X
		}
		if d.Bounds.Y < minY {
			minY = d.Bounds.Y
		}
		if rx := d.Bounds.X + d.Bounds.Width; rx > maxX {
			maxX = rx
		}
		if by := d.Bounds.Y + d.Bounds.Height; by > maxY {
			maxY = by
		}
	}
	return protocol.Rect{
		X:      minX,
		Y:      minY,
		Width:  maxX - minX,
		Height: maxY - minY,
	}
}

func assignWindowDisplays(windows []protocol.WindowInfo, displays []protocol.DisplayInfo) {
	if len(displays) == 0 {
		return
	}
	for i := range windows {
		w := &windows[i]
		if w.Bounds.Width <= 0 || w.Bounds.Height <= 0 {
			continue
		}
		cx := w.Bounds.X + w.Bounds.Width/2
		cy := w.Bounds.Y + w.Bounds.Height/2
		assigned := ""
		for _, d := range displays {
			if cx >= d.Bounds.X && cx < d.Bounds.X+d.Bounds.Width &&
				cy >= d.Bounds.Y && cy < d.Bounds.Y+d.Bounds.Height {
				assigned = d.ID
				break
			}
		}
		if assigned == "" {
			bestArea := int64(0)
			for _, d := range displays {
				area := rectOverlapArea(w.Bounds, d.Bounds)
				if area > bestArea {
					bestArea = area
					assigned = d.ID
				}
			}
		}
		w.DisplayID = assigned
	}
}

func rectOverlapArea(a, b protocol.Rect) int64 {
	x1 := max(a.X, b.X)
	y1 := max(a.Y, b.Y)
	x2 := min(a.X+a.Width, b.X+b.Width)
	y2 := min(a.Y+a.Height, b.Y+b.Height)
	if x2 <= x1 || y2 <= y1 {
		return 0
	}
	return int64(x2-x1) * int64(y2-y1)
}

func encodeImage(img image.Image, format string, quality int) ([]byte, string, string, error) {
	fmtName := strings.ToLower(strings.TrimSpace(format))
	if fmtName == "" {
		fmtName = "png"
	}
	if fmtName == "jpg" {
		fmtName = "jpeg"
	}

	var buf bytes.Buffer
	switch fmtName {
	case "png":
		enc := png.Encoder{CompressionLevel: png.DefaultCompression}
		if err := enc.Encode(&buf, img); err != nil {
			return nil, "", "", internalErr(fmt.Sprintf("encode png: %v", err))
		}
		return buf.Bytes(), "png", "image/png", nil

	case "jpeg":
		q := quality
		if q <= 0 {
			q = defaultJPEGQuality
		}
		if q > 100 {
			q = 100
		}
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: q}); err != nil {
			return nil, "", "", internalErr(fmt.Sprintf("encode jpeg: %v", err))
		}
		return buf.Bytes(), "jpeg", "image/jpeg", nil

	default:
		return nil, "", "", invalidParamsErr(fmt.Sprintf("unsupported format %q (expected png or jpeg)", format))
	}
}

// resizeImage downscales src to fit within maxW x maxH while preserving aspect ratio.
// Uses pure-Go box/bilinear sampling with zero external dependencies.
func resizeImage(src image.Image, maxW, maxH int) image.Image {
	b := src.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	if srcW <= 0 || srcH <= 0 || (maxW <= 0 && maxH <= 0) {
		return src
	}

	scale := 1.0
	if maxW > 0 && srcW > maxW {
		scale = math.Min(scale, float64(maxW)/float64(srcW))
	}
	if maxH > 0 && srcH > maxH {
		scale = math.Min(scale, float64(maxH)/float64(srcH))
	}
	if scale >= 1.0 {
		return src
	}

	dstW := int(math.Round(float64(srcW) * scale))
	dstH := int(math.Round(float64(srcH) * scale))
	if dstW < 1 {
		dstW = 1
	}
	if dstH < 1 {
		dstH = 1
	}

	rgba := toRGBA(src)
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))

	xRatio := float64(srcW) / float64(dstW)
	yRatio := float64(srcH) / float64(dstH)

	for dy := 0; dy < dstH; dy++ {
		sy0 := float64(dy) * yRatio
		sy1 := float64(dy+1) * yRatio
		iy0 := int(math.Floor(sy0))
		iy1 := int(math.Ceil(sy1))
		if iy1 > srcH {
			iy1 = srcH
		}
		if iy1 <= iy0 {
			iy1 = min(iy0+1, srcH)
		}

		dstRow := dy * dst.Stride
		for dx := 0; dx < dstW; dx++ {
			sx0 := float64(dx) * xRatio
			sx1 := float64(dx+1) * xRatio
			ix0 := int(math.Floor(sx0))
			ix1 := int(math.Ceil(sx1))
			if ix1 > srcW {
				ix1 = srcW
			}
			if ix1 <= ix0 {
				ix1 = min(ix0+1, srcW)
			}

			var rSum, gSum, bSum, aSum, wSum float64
			for sy := iy0; sy < iy1; sy++ {
				wy := overlap1D(float64(sy), float64(sy+1), sy0, sy1)
				if wy <= 0 {
					continue
				}
				srcRow := sy * rgba.Stride
				for sx := ix0; sx < ix1; sx++ {
					wx := overlap1D(float64(sx), float64(sx+1), sx0, sx1)
					if wx <= 0 {
						continue
					}
					w := wx * wy
					off := srcRow + sx*4
					rSum += float64(rgba.Pix[off]) * w
					gSum += float64(rgba.Pix[off+1]) * w
					bSum += float64(rgba.Pix[off+2]) * w
					aSum += float64(rgba.Pix[off+3]) * w
					wSum += w
				}
			}

			doff := dstRow + dx*4
			if wSum > 0 {
				dst.Pix[doff] = clampByte(rSum / wSum)
				dst.Pix[doff+1] = clampByte(gSum / wSum)
				dst.Pix[doff+2] = clampByte(bSum / wSum)
				dst.Pix[doff+3] = clampByte(aSum / wSum)
			}
		}
	}
	return dst
}

func overlap1D(a0, a1, b0, b1 float64) float64 {
	lo := math.Max(a0, b0)
	hi := math.Min(a1, b1)
	if hi <= lo {
		return 0
	}
	return hi - lo
}

func clampByte(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(math.Round(v))
}

func toRGBA(src image.Image) *image.RGBA {
	if r, ok := src.(*image.RGBA); ok && r.Bounds().Min == (image.Point{}) {
		return r
	}
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			dst.Set(x-b.Min.X, y-b.Min.Y, color.RGBAModel.Convert(src.At(x, y)))
		}
	}
	return dst
}

func cropRGBA(src *image.RGBA, rel image.Rectangle) *image.RGBA {
	clipped := rel.Intersect(src.Bounds())
	if clipped.Empty() {
		return src
	}
	w, h := clipped.Dx(), clipped.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		srcOff := (clipped.Min.Y+y)*src.Stride + clipped.Min.X*4
		dstOff := y * dst.Stride
		copy(dst.Pix[dstOff:dstOff+w*4], src.Pix[srcOff:srcOff+w*4])
	}
	return dst
}
