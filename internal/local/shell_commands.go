package local

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"remkit/internal/client"
	"remkit/internal/protocol"
)

func hasShellCmd(line string, names ...string) bool {
	for _, name := range names {
		if line == name || strings.HasPrefix(line, name+" ") || strings.HasPrefix(line, name+"\t") {
			return true
		}
	}
	return false
}

func trimShellCmd(line string, names ...string) string {
	for _, name := range names {
		if line == name {
			return ""
		}
		if strings.HasPrefix(line, name+" ") || strings.HasPrefix(line, name+"\t") {
			return strings.TrimSpace(line[len(name):])
		}
	}
	return line
}

// splitShellArgs splits a built-in command line into arguments supporting single
// and double quotes while preserving Windows backslashes inside paths.
func splitShellArgs(input string) ([]string, error) {
	var (
		args      []string
		cur       strings.Builder
		inToken   bool
		openQuote rune
	)
	runes := []rune(input)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if openQuote != 0 {
			if openQuote == '"' && r == '\\' && i+1 < len(runes) && runes[i+1] == '"' {
				cur.WriteRune('"')
				i++
				continue
			}
			if r == openQuote {
				openQuote = 0
				continue
			}
			cur.WriteRune(r)
			continue
		}

		switch {
		case r == '"' || r == '\'':
			openQuote = r
			inToken = true
		case unicode.IsSpace(r):
			if inToken {
				args = append(args, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}
	if openQuote != 0 {
		return nil, fmt.Errorf("unterminated quote %c", openQuote)
	}
	if inToken {
		args = append(args, cur.String())
	}
	return args, nil
}

// parseShellInterspersed parses flags even when positional arguments precede flags.
func parseShellInterspersed(fs *flag.FlagSet, args []string) error {
	var reordered []string
	var positionals []string

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positionals = append(positionals, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			positionals = append(positionals, arg)
			continue
		}

		name := strings.TrimLeft(arg, "-")
		hasEq := false
		if eq := strings.IndexByte(name, '='); eq >= 0 {
			name = name[:eq]
			hasEq = true
		}

		reordered = append(reordered, arg)
		if !hasEq {
			f := fs.Lookup(name)
			if f != nil {
				if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); !ok || !bf.IsBoolFlag() {
					if i+1 < len(args) {
						i++
						reordered = append(reordered, args[i])
					}
				}
			}
		}
	}

	if len(positionals) > 0 {
		reordered = append(reordered, "--")
		reordered = append(reordered, positionals...)
	}
	return fs.Parse(reordered)
}

func remoteBaseName(p string) string {
	cleaned := strings.TrimRight(strings.TrimSpace(p), `/\`)
	if cleaned == "" {
		return ""
	}
	idx := strings.LastIndexAny(cleaned, `/\`)
	if idx < 0 {
		return cleaned
	}
	return cleaned[idx+1:]
}

func shortShellHash(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

func runShellDownload(ctx context.Context, c *client.Client, scope protocol.ScopeParams, args []string, out io.Writer) error {
	if len(args) < 1 || len(args) > 2 {
		return errors.New("usage: :download <remote-path> [local-path]")
	}
	remotePath := args[0]
	base := remoteBaseName(remotePath)
	if base == "" {
		return fmt.Errorf("invalid remote path %q", remotePath)
	}

	localPath := base
	if len(args) == 2 {
		localPath = args[1]
		if strings.HasSuffix(localPath, "/") || strings.HasSuffix(localPath, `\`) {
			localPath = filepath.Join(localPath, base)
		} else if fi, err := os.Stat(localPath); err == nil && fi.IsDir() {
			localPath = filepath.Join(localPath, base)
		}
	}

	res, err := c.DownloadFileScoped(ctx, remotePath, localPath, scope)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "downloaded %d bytes -> %s (sha256=%s)\n", res.Bytes, res.Path, shortShellHash(res.SHA256))
	return nil
}

func runShellUpload(ctx context.Context, c *client.Client, scope protocol.ScopeParams, args []string, out io.Writer) error {
	if len(args) < 1 || len(args) > 2 {
		return errors.New("usage: :upload <local-path> [remote-path]")
	}
	localPath := args[0]
	base := filepath.Base(localPath)
	if base == "" || base == "." || base == string(filepath.Separator) {
		return fmt.Errorf("invalid local path %q", localPath)
	}

	remotePath := base
	if len(args) == 2 {
		remotePath = args[1]
		if strings.HasSuffix(remotePath, "/") || strings.HasSuffix(remotePath, `\`) {
			remotePath += base
		}
	}

	res, err := c.UploadFileScoped(ctx, localPath, remotePath, scope)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "uploaded %d bytes -> %s (sha256=%s)\n", res.Bytes, res.Path, shortShellHash(res.SHA256))
	return nil
}

func runShellScreen(ctx context.Context, c *client.Client, scope protocol.ScopeParams, args []string, out, errOut io.Writer) (remoteModified bool, err error) {
	if len(args) == 0 {
		return false, errors.New("usage: :screen <displays|windows|capture> [flags]")
	}
	sub := args[0]
	rest := args[1:]

	switch sub {
	case "displays", "display":
		res, err := c.ScreenDisplays(ctx)
		if err != nil {
			return false, err
		}
		fmt.Fprintf(out, "Backend : %s\n", res.Backend)
		fmt.Fprintf(out, "Virtual : %dx%d @ (%d,%d)\n", res.Virtual.Width, res.Virtual.Height, res.Virtual.X, res.Virtual.Y)
		for _, d := range res.Displays {
			mark := " "
			if d.Primary {
				mark = "*"
			}
			scaleStr := ""
			if d.Scale > 0 {
				scaleStr = fmt.Sprintf(" scale=%.2fx", d.Scale)
			}
			fmt.Fprintf(out, "  %s [%d] %-12s %-18s %dx%d @ (%d,%d)%s\n",
				mark, d.Index, d.ID, d.Name, d.Bounds.Width, d.Bounds.Height, d.Bounds.X, d.Bounds.Y, scaleStr)
		}
		return false, nil

	case "windows", "window", "win", "ls":
		fs := flag.NewFlagSet(":screen windows", flag.ContinueOnError)
		fs.SetOutput(errOut)
		pid := fs.Int("pid", 0, "Filter by process ID")
		process := fs.String("process", "", "Filter by process name")
		title := fs.String("title", "", "Filter by window title")
		regex := fs.Bool("regex", false, "Treat --title as a regular expression")
		all := fs.Bool("all", false, "Include hidden windows")
		fs.BoolVar(all, "a", false, "Include hidden windows")
		noMinimized := fs.Bool("no-minimized", false, "Exclude minimized windows")
		if err := parseShellInterspersed(fs, rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return false, nil
			}
			return false, err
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
			return false, err
		}
		if len(res.Windows) == 0 {
			fmt.Fprintln(out, "(no matching windows)")
			return false, nil
		}
		fmt.Fprintf(out, "%-14s %-7s %-20s %-14s %-8s %s\n", "WINDOW_ID", "PID", "PROCESS", "SIZE", "STATE", "TITLE")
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
			fmt.Fprintf(out, "%-14s %-7d %-20s %-14s %-8s %s\n",
				w.ID, w.PID, truncateShellText(w.Process, 20), size, state, w.Title)
		}
		return false, nil

	case "capture", "cap", "shot":
		return runShellScreenshot(ctx, c, scope, rest, out, errOut)

	default:
		return false, fmt.Errorf("unknown :screen subcommand %q (expected displays, windows, or capture)", sub)
	}
}

func runShellScreenshot(ctx context.Context, c *client.Client, scope protocol.ScopeParams, args []string, out, errOut io.Writer) (remoteModified bool, err error) {
	fs := flag.NewFlagSet(":screenshot", flag.ContinueOnError)
	fs.SetOutput(errOut)
	outPath := fs.String("output", "", "Local output file path")
	fs.StringVar(outPath, "o", "", "Local output file path")
	remoteOut := fs.String("remote-out", "", "Save screenshot directly on the remote host")
	displayIdx := fs.Int("display", -1, "Capture specific display by 0-based index")
	displayID := fs.String("display-id", "", "Capture specific display by ID or name")
	allDisplays := fs.Bool("all-displays", false, "Capture combined virtual desktop")
	fs.BoolVar(allDisplays, "all", false, "Capture all displays")
	windowID := fs.String("window", "", "Capture specific window by ID")
	fs.StringVar(windowID, "w", "", "Capture specific window by ID")
	pid := fs.Int("pid", 0, "Capture window belonging to process ID")
	process := fs.String("process", "", "Capture window matching process name")
	title := fs.String("title", "", "Capture window matching title")
	regex := fs.Bool("regex", false, "Treat --title as a regular expression")
	active := fs.Bool("active", false, "Capture currently focused foreground window")
	pick := fs.String("pick", "", "Multi-window selection policy")
	regionStr := fs.String("region", "", "Capture rectangular desktop region: x,y,width,height")
	restore := fs.Bool("restore", false, "Restore minimized window before capturing")
	screenDC := fs.Bool("screen-dc", false, "Windows: capture window via screen DC BitBlt")
	format := fs.String("format", "", "Image format: png or jpeg")
	quality := fs.Int("quality", 85, "JPEG quality 1-100")
	maxWidth := fs.Int("max-width", 0, "Max output width")
	maxHeight := fs.Int("max-height", 0, "Max output height")

	if err := parseShellInterspersed(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return false, nil
		}
		return false, err
	}

	if *outPath == "" && fs.NArg() > 0 {
		*outPath = fs.Arg(0)
	}

	var region *protocol.Rect
	if strings.TrimSpace(*regionStr) != "" {
		r, err := parseShellRectCSV(*regionStr)
		if err != nil {
			return false, err
		}
		region = &r
	}

	var dispPtr *int
	if *displayIdx >= 0 {
		d := *displayIdx
		dispPtr = &d
	}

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
		ScopeParams: scope,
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

	if p.RemotePath != "" && strings.TrimSpace(*outPath) == "" {
		res, err := c.ScreenCaptureRPC(ctx, p)
		if err != nil {
			return false, err
		}
		printShellCaptureSummary(out, &res.ScreenCaptureMeta, "")
		return true, nil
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
		return false, err
	}
	printShellCaptureSummary(out, meta, absLocal)
	return p.RemotePath != "", nil
}

func printShellCaptureSummary(out io.Writer, meta *protocol.ScreenCaptureMeta, localPath string) {
	if localPath != "" {
		fmt.Fprintf(out, "Saved    : %s (%d bytes, %s)\n", localPath, meta.Bytes, meta.Format)
	}
	if meta.RemotePath != "" {
		fmt.Fprintf(out, "Remote   : %s\n", meta.RemotePath)
	}
	dim := fmt.Sprintf("%dx%d", meta.Width, meta.Height)
	if meta.OrigWidth != meta.Width || meta.OrigHeight != meta.Height {
		dim = fmt.Sprintf("%dx%d (from %dx%d)", meta.Width, meta.Height, meta.OrigWidth, meta.OrigHeight)
	}
	fmt.Fprintf(out, "Capture  : mode=%s backend=%s size=%s bounds=(%d,%d %dx%d)\n",
		meta.Mode, meta.Backend, dim, meta.Bounds.X, meta.Bounds.Y, meta.Bounds.Width, meta.Bounds.Height)
	if meta.Window != nil {
		fmt.Fprintf(out, "Window   : id=%s pid=%d process=%s title=%q\n",
			meta.Window.ID, meta.Window.PID, meta.Window.Process, meta.Window.Title)
	} else if meta.Display != nil {
		fmt.Fprintf(out, "Display  : [%d] %s (%s)\n", meta.Display.Index, meta.Display.ID, meta.Display.Name)
	}
	fmt.Fprintf(out, "SHA-256  : %s\n", meta.SHA256)
}

func parseShellRectCSV(raw string) (protocol.Rect, error) {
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

func truncateShellText(s string, maxLen int) string {
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	if maxLen <= 1 {
		return string(r[:maxLen])
	}
	return string(r[:maxLen-1]) + "…"
}

func runShellProc(ctx context.Context, c *client.Client, scope protocol.ScopeParams, defaultShell string, args []string, out, errOut io.Writer) error {
	sub := "list"
	var rest []string
	if len(args) > 0 {
		sub = args[0]
		rest = args[1:]
	}

	switch sub {
	case "start":
		fs := flag.NewFlagSet(":proc start", flag.ContinueOnError)
		fs.SetOutput(errOut)
		cwd := fs.String("cwd", "", "Remote working directory")
		shell := fs.String("shell", defaultShell, "Remote shell")
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: :proc start [--cwd DIR] [--shell SH] <command>")
		}
		res, err := c.ProcStart(ctx, protocol.ProcStartParams{
			ScopeParams: scope,
			Command:     strings.Join(fs.Args(), " "),
			Cwd:         *cwd,
			Shell:       *shell,
		})
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "started %s (pid=%d, cwd=%s)\n", res.ID, res.PID, res.Cwd)
		return nil

	case "list", "ls":
		res, err := c.ProcList(ctx, protocol.ProcListParams{ScopeParams: scope})
		if err != nil {
			return err
		}
		if len(res.Processes) == 0 {
			fmt.Fprintln(out, "no managed background processes")
			return nil
		}
		for _, p := range res.Processes {
			fmt.Fprintf(out, "%-8s pid=%-7d status=%-8s exit=%-3d cmd=%s\n", p.ID, p.PID, p.Status, p.ExitCode, p.Command)
		}
		return nil

	case "status", "logs":
		fs := flag.NewFlagSet(":proc status", flag.ContinueOnError)
		fs.SetOutput(errOut)
		tail := fs.Int("tail", 100, "Last N log lines")
		if err := parseShellInterspersed(fs, rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: :proc status [--tail N] <id>")
		}
		res, err := c.ProcStatus(ctx, protocol.ProcStatusParams{
			ScopeParams: scope,
			ID:          fs.Arg(0),
			TailLines:   *tail,
		})
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "%s pid=%d status=%s exit=%d (total_log_bytes=%d)\n",
			res.Info.ID, res.Info.PID, res.Info.Status, res.Info.ExitCode, res.TotalLogBytes)
		if res.Logs != "" {
			fmt.Fprintln(out, "--- logs ---")
			fmt.Fprint(out, res.Logs)
			if !strings.HasSuffix(res.Logs, "\n") {
				fmt.Fprintln(out)
			}
		}
		return nil

	case "kill":
		if len(rest) < 1 {
			return errors.New("usage: :proc kill <id>")
		}
		res, err := c.ProcKill(ctx, protocol.ProcKillParams{ScopeParams: scope, ID: rest[0]})
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "process %s killed=%v\n", res.ID, res.Killed)
		return nil

	default:
		return fmt.Errorf("unknown :proc subcommand %q (expected start|list|status|kill)", sub)
	}
}

func runShellCUA(ctx context.Context, c *client.Client, args []string, out, errOut io.Writer) error {
	if len(args) == 0 {
		args = []string{"status"}
	}
	sub := strings.ToLower(args[0])
	rest := args[1:]

	switch sub {
	case "status":
		fs := flag.NewFlagSet(":cua status", flag.ContinueOnError)
		fs.SetOutput(errOut)
		refresh := fs.Bool("refresh", false, "Re-probe remote host for open-computer-use binary")
		if err := parseShellInterspersed(fs, rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			return err
		}
		res, err := c.CUAStatus(ctx, *refresh)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Provider: %s | Enabled: %v | Available: %v\n", res.Provider, res.Enabled, res.Available)
		if res.Binary != "" {
			tag := ""
			if res.Bundled {
				tag = " (bundled)"
			}
			fmt.Fprintf(out, "Binary  : %s%s\n", res.Binary, tag)
		}
		if res.Version != "" {
			fmt.Fprintf(out, "Version : %s\n", res.Version)
		}
		if res.Reason != "" {
			fmt.Fprintf(out, "Reason  : %s\n", res.Reason)
		}
		return nil

	case "doctor":
		res, err := c.CUADoctor(ctx)
		if err != nil {
			return err
		}
		if res.Output != "" {
			fmt.Fprintln(out, res.Output)
		}
		if res.Stderr != "" {
			fmt.Fprintln(errOut, res.Stderr)
		}
		if !res.OK {
			return fmt.Errorf("doctor exited with code %d", res.ExitCode)
		}
		return nil

	case "tools", "list", "ls":
		res, err := c.CUATools(ctx)
		if err != nil {
			return err
		}
		if !res.Capability.Available {
			fmt.Fprintf(out, "CUA unavailable: %s\n", res.Capability.Reason)
			return nil
		}
		if len(res.Tools) == 0 {
			fmt.Fprintln(out, "(no tools exposed)")
			return nil
		}
		for _, t := range res.Tools {
			desc := strings.TrimSpace(strings.ReplaceAll(t.Description, "\n", " "))
			fmt.Fprintf(out, "  %-28s %s\n", t.Name, desc)
		}
		return nil

	case "call", "run":
		fs := flag.NewFlagSet(":cua call", flag.ContinueOnError)
		fs.SetOutput(errOut)
		rawArgsFlag := fs.String("args", "", "JSON object of tool arguments")
		timeoutSec := fs.Int("timeout", 60, "Timeout in seconds")
		saveImage := fs.String("save-image", "", "Save returned image block(s) to local path")
		if err := parseShellInterspersed(fs, rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: :cua call [--args JSON] [--timeout SEC] [--save-image PATH] <tool> [json-args]")
		}
		toolName := strings.TrimSpace(fs.Arg(0))
		argStr := strings.TrimSpace(*rawArgsFlag)
		if argStr == "" && fs.NArg() >= 2 {
			argStr = strings.TrimSpace(strings.Join(fs.Args()[1:], " "))
		}
		if argStr == "" {
			argStr = "{}"
		}
		if !json.Valid([]byte(argStr)) {
			return fmt.Errorf("invalid JSON arguments: %s", argStr)
		}
		res, err := c.CUACall(ctx, protocol.CUACallParams{
			Tool:       toolName,
			Arguments:  json.RawMessage(argStr),
			TimeoutSec: *timeoutSec,
		})
		if err != nil {
			return err
		}
		imgCount := 0
		for _, item := range res.Content {
			switch item.Type {
			case "text":
				fmt.Fprintln(out, item.Text)
			case "image":
				if *saveImage != "" && item.Data != "" {
					raw, derr := base64.StdEncoding.DecodeString(item.Data)
					if derr != nil {
						return fmt.Errorf("decode image block: %w", derr)
					}
					imgCount++
					dst := *saveImage
					if imgCount > 1 {
						ext := filepath.Ext(dst)
						dst = fmt.Sprintf("%s-%d%s", strings.TrimSuffix(dst, ext), imgCount, ext)
					}
					if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
						return err
					}
					if err := os.WriteFile(dst, raw, 0o644); err != nil {
						return err
					}
					abs, _ := filepath.Abs(dst)
					fmt.Fprintf(out, "saved image -> %s (%d bytes, %s)\n", abs, len(raw), item.MimeType)
				} else {
					fmt.Fprintf(out, "[image: %s, ~%d bytes; pass --save-image <path> to save locally]\n", item.MimeType, len(item.Data)*3/4)
				}
			default:
				b, _ := json.Marshal(item)
				fmt.Fprintln(out, string(b))
			}
		}
		if res.IsError {
			return fmt.Errorf("tool %q returned an error", toolName)
		}
		return nil

	default:
		return fmt.Errorf("unknown :cua subcommand %q (expected status|doctor|tools|call)", sub)
	}
}
