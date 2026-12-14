//go:build !windows && !linux && !darwin

package agent

import (
	"fmt"
	"image"
	"runtime"

	"remkit/internal/protocol"
)

func platformScreenProbe() protocol.ScreenCapability {
	return protocol.ScreenCapability{
		Available: false,
		Backend:   runtime.GOOS,
		Reason:    fmt.Sprintf("screen capture is not implemented on %s", runtime.GOOS),
	}
}

func platformListDisplays() (*protocol.ScreenDisplaysResult, error) {
	return nil, fmt.Errorf("screen capture is not supported on %s", runtime.GOOS)
}

func platformListWindows(includeHidden bool) (string, []protocol.WindowInfo, error) {
	return runtime.GOOS, nil, fmt.Errorf("window listing is not supported on %s", runtime.GOOS)
}

func platformCaptureDisplay(disp protocol.DisplayInfo, allDisplays bool, virtual protocol.Rect) (image.Image, string, error) {
	return nil, runtime.GOOS, fmt.Errorf("screen capture is not supported on %s", runtime.GOOS)
}

func platformCaptureRegion(region protocol.Rect) (image.Image, string, error) {
	return nil, runtime.GOOS, fmt.Errorf("screen capture is not supported on %s", runtime.GOOS)
}

func platformCaptureWindow(win protocol.WindowInfo, restore bool, useScreenDC bool) (image.Image, protocol.Rect, string, error) {
	return nil, protocol.Rect{}, runtime.GOOS, fmt.Errorf("window capture is not supported on %s", runtime.GOOS)
}
