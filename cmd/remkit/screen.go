package main

import (
	"context"
	"flag"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"remkit/internal/client"
	"remkit/internal/protocol"
)

func runScreen(ctx context.Context, c *client.Client, g globalOpts, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: remkit screen <displays|windows|capture> [flags]")
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "displays", "display":
		return runScreenDisplays(ctx, c, g)
	case "windows", "window", "win", "ls":
		return runScreenWindows(ctx, c, g, rest)
	case "capture", "cap", "shot":
		return runScreenshot(ctx, c, g, rest)
	default:
		return fmt.Errorf("unknown screen subcommand %q (expected displays, windows, or capture)", sub)
	}
}

func runScreenDisplays(ctx context.Context, c *client.Client, g globalOpts) error {
	res, err := c.ScreenDisplays(ctx)
	if err != nil {
		return err
	}
	if g.asJSON {
		return printJSON(res)
	}
	fmt.Printf("Backend : %s\n", res.Backend)
	fmt.Printf("Virtual : %dx%d @ (%d,%d)\n", res.Virtual.Width, res.Virtual.Height, res.Virtual.X, res.Virtual.Y)
	for _, d := range res.Displays {
		mark := " "
		if d.Primary {
			mark = "*"
		}
		scaleStr := ""
		if d.Scale > 0 {
			scaleStr = fmt.Sprintf(" scale=%.2fx", d.Scale)
		}
		fmt.Printf("  %s [%d] %-12s %-18s %dx%d @ (%d,%d)%s\n",
			mark, d.Index, d.ID, d.Name, d.Bounds.Width, d.Bounds.Height, d.Bounds.X, d.Bounds.Y, scaleStr)
	}
	return nil
}

func runScreenWindows(ctx context.Context, c *client.Client, g globalOpts, args []string) error {
	fs := flag.NewFlagSet("screen windows", flag.ContinueOnError)
	pid := fs.Int("pid", 0, "Filter by process ID")
	process := fs.String("process", "", "Filter by process name (substring or glob, case-insensitive)")
	title := fs.String("title", "", "Filter by window title (substring or regex with --regex)")
	regex := fs.Bool("regex", false, "Treat --title as a regular expression")
	all := fs.Bool("all", false, "Include hidden windows")
	fs.BoolVar(all, "a", false, "Include hidden windows (shorthand)")
	noMinimized := fs.Bool("no-minimized", false, "Exclude minimized windows")
	if err := parseInterspersed(fs, args); err != nil {
		return err
	}

	incMin := !*noMinimized
	res, err := c.ScreenWindows(ctx, protocol.ScreenWindowsParams{
		PID:              *pid,
		Process:          *process,
		Title:            *title,
		TitleRegex:       *regex,
		IncludeHidden:    *all,
		IncludeMinimized: &incMin,
	})
	if err != nil {
		return err
	}
	if g.asJSON {
		return printJSON(res)
	}
	if len(res.Windows) == 0 {
		fmt.Println("(no matching windows)")
		return nil
	}
	fmt.Printf("%-14s %-7s %-20s %-14s %-8s %s\n", "WINDOW_ID", "PID", "PROCESS", "SIZE", "STATE", "TITLE")
	for _, w := range res.Windows {
		state := "vis"
		if w.Active {
			state = "active"
		} else if w.Minimized {
			state = "min"
		} else if !w.Visible {
			state = "hidden"
		}
		size := fmt.Sprintf("%dx%d", w.Bounds.Width, w.Bounds.Height)
		fmt.Printf("%-14s %-7d %-20s %-14s %-8s %s\n",
			w.ID, w.PID, truncateText(w.Process, 20), size, state, w.Title)
	}
	return nil
}

func runScreenshot(ctx context.Context, c *client.Client, g globalOpts, args []string) error {
	fs := flag.NewFlagSet("screenshot", flag.ContinueOnError)
	outPath := fs.String("output", "", "Local output file path (defaults to ./screenshot-<timestamp>.<ext> unless --remote-out is set)")
	fs.StringVar(outPath, "o", "", "Local output file path (shorthand)")
	remoteOut := fs.String("remote-out", "", "Save screenshot directly to a path on the remote host")
	displayIdx := fs.Int("display", -1, "Capture specific display by 0-based index")
	displayID := fs.String("display-id", "", "Capture specific display by ID or name")
	allDisplays := fs.Bool("all-displays", false, "Capture combined virtual desktop across all displays")
	fs.BoolVar(allDisplays, "all", false, "Capture all displays (shorthand)")
	windowID := fs.String("window", "", "Capture specific window by ID from 'remkit screen windows'")
	fs.StringVar(windowID, "w", "", "Capture specific window by ID (shorthand)")
	pid := fs.Int("pid", 0, "Capture window belonging to process ID")
	process := fs.String("process", "", "Capture window matching process name (substring or glob, case-insensitive)")
	title := fs.String("title", "", "Capture window matching title (substring or regex with --regex)")
	regex := fs.Bool("regex", false, "Treat --title as a regular expression")
	active := fs.Bool("active", false, "Capture currently focused foreground window")
	pick := fs.String("pick", "", "Multi-window selection policy: auto (default), strict, largest, first, active")
	regionStr := fs.String("region", "", "Capture rectangular desktop region: x,y,width,height")
	restore := fs.Bool("restore", false, "Restore minimized window before capturing")
	screenDC := fs.Bool("screen-dc", false, "Windows: capture window via screen DC BitBlt instead of PrintWindow")
	format := fs.String("format", "", "Image format: png (default) or jpeg")
	quality := fs.Int("quality", 85, "JPEG quality 1-100")
	maxWidth := fs.Int("max-width", 0, "Downscale image to at most this width (preserving aspect ratio)")
	maxHeight := fs.Int("max-height", 0, "Downscale image to at most this height (preserving aspect ratio)")

	if err := parseInterspersed(fs, args); err != nil {
		return err
	}

	// Allow positional output path: `remkit screenshot out.png`
	if *outPath == "" && fs.NArg() > 0 {
		*outPath = fs.Arg(0)
	}

	var region *protocol.Rect
	if strings.TrimSpace(*regionStr) != "" {
		r, err := parseRectCSV(*regionStr)
		if err != nil {
			return err
		}
		region = &r
	}

	var dispPtr *int
	if *displayIdx >= 0 {
		d := *displayIdx
		dispPtr = &d
	}

	// Infer image format from output filename extension when --format is omitted.
	fmtVal := strings.TrimSpace(*format)
	if fmtVal == "" {
		hintPath := *outPath
		if hintPath == "" {
			hintPath = *remoteOut
		}
		switch strings.ToLower(filepath.Ext(hintPath)) {
		case ".jpg", ".jpeg":
			fmtVal = "jpeg"
		default:
			fmtVal = "png"
		}
	}

	p := protocol.ScreenCaptureParams{
		ScopeParams: g.scope(),
		Display:     dispPtr,
		DisplayID:   strings.TrimSpace(*displayID),
		AllDisplays: *allDisplays,
		WindowID:    strings.TrimSpace(*windowID),
		PID:         *pid,
		Process:     strings.TrimSpace(*process),
		Title:       strings.TrimSpace(*title),
		TitleRegex:  *regex,
		Active:      *active,
		Pick:        strings.TrimSpace(*pick),
		Region:      region,
		Restore:     *restore,
		UseScreenDC: *screenDC,
		Format:      fmtVal,
		Quality:     *quality,
		MaxWidth:    *maxWidth,
		MaxHeight:   *maxHeight,
		RemotePath:  strings.TrimSpace(*remoteOut),
	}

	// Remote-only save: no need to stream image bytes back over the network.
	if p.RemotePath != "" && strings.TrimSpace(*outPath) == "" {
		res, err := c.ScreenCaptureRPC(ctx, p)
		if err != nil {
			return err
		}
		if g.asJSON {
			return printJSON(&res.ScreenCaptureMeta)
		}
		printCaptureSummary(&res.ScreenCaptureMeta, "")
		return nil
	}

	localTarget := strings.TrimSpace(*outPath)
	if localTarget == "" {
		ext := "png"
		if strings.EqualFold(fmtVal, "jpeg") || strings.EqualFold(fmtVal, "jpg") {
			ext = "jpg"
		}
		localTarget = fmt.Sprintf("screenshot-%s.%s", time.Now().Format("20060102-150405"), ext)
	}

	meta, absLocal, err := c.ScreenCaptureToFile(ctx, p, localTarget)
	if err != nil {
		return err
	}
	if g.asJSON {
		out := struct {
			*protocol.ScreenCaptureMeta
			LocalPath string `json:"local_path,omitempty"`
		}{
			ScreenCaptureMeta: meta,
			LocalPath:         absLocal,
		}
		return printJSON(out)
	}
	printCaptureSummary(meta, absLocal)
	return nil
}

func printCaptureSummary(meta *protocol.ScreenCaptureMeta, localPath string) {
	if localPath != "" {
		fmt.Printf("Saved    : %s (%d bytes, %s)\n", localPath, meta.Bytes, meta.Format)
	}
	if meta.RemotePath != "" {
		fmt.Printf("Remote   : %s\n", meta.RemotePath)
	}
	dim := fmt.Sprintf("%dx%d", meta.Width, meta.Height)
	if meta.OrigWidth != meta.Width || meta.OrigHeight != meta.Height {
		dim = fmt.Sprintf("%dx%d (from %dx%d)", meta.Width, meta.Height, meta.OrigWidth, meta.OrigHeight)
	}
	fmt.Printf("Capture  : mode=%s backend=%s size=%s bounds=(%d,%d %dx%d)\n",
		meta.Mode, meta.Backend, dim, meta.Bounds.X, meta.Bounds.Y, meta.Bounds.Width, meta.Bounds.Height)
	if meta.Window != nil {
		fmt.Printf("Window   : id=%s pid=%d process=%s title=%q\n",
			meta.Window.ID, meta.Window.PID, meta.Window.Process, meta.Window.Title)
	} else if meta.Display != nil {
		fmt.Printf("Display  : [%d] %s (%s)\n", meta.Display.Index, meta.Display.ID, meta.Display.Name)
	}
	fmt.Printf("SHA-256  : %s\n", meta.SHA256)
}

func parseRectCSV(raw string) (protocol.Rect, error) {
	parts := strings.Split(strings.TrimSpace(raw), ",")
	if len(parts) != 4 {
		return protocol.Rect{}, fmt.Errorf("invalid --region %q (expected x,y,width,height)", raw)
	}
	vals := make([]int, 4)
	for i, p := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil {
			return protocol.Rect{}, fmt.Errorf("invalid --region %q: %w", raw, err)
		}
		vals[i] = n
	}
	if vals[2] <= 0 || vals[3] <= 0 {
		return protocol.Rect{}, fmt.Errorf("invalid --region %q: width and height must be positive", raw)
	}
	return protocol.Rect{X: vals[0], Y: vals[1], Width: vals[2], Height: vals[3]}, nil
}

func truncateText(s string, maxLen int) string {
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	if maxLen <= 1 {
		return string(r[:maxLen])
	}
	return string(r[:maxLen-1]) + "…"
}
