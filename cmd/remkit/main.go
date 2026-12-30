package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	"remkit/internal/client"
	"remkit/internal/config"
	"remkit/internal/local"
	"remkit/internal/mcp"
	"remkit/internal/protocol"
)

type globalOpts struct {
	configPath     string
	target         string
	host           string
	token          string
	project        string
	sessionID      string
	insecure       bool
	tlsFingerprint string
	asJSON         bool
}

func (g globalOpts) scope() protocol.ScopeParams {
	proj := strings.TrimSpace(g.project)
	if proj == "" {
		proj = strings.TrimSpace(os.Getenv("REMKIT_PROJECT"))
	}
	sess := strings.TrimSpace(g.sessionID)
	if sess == "" {
		sess = strings.TrimSpace(os.Getenv("REMKIT_SESSION"))
	}
	return protocol.ScopeParams{
		SessionID: sess,
		Project:   proj,
	}
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "remkit: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	var g globalOpts
	fs := flag.NewFlagSet("remkit", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&g.configPath, "config", "", "Path to config file (default ~/.remkit/config.json)")
	fs.StringVar(&g.target, "target", "", "Named remote target from config")
	fs.StringVar(&g.target, "t", "", "Named remote target from config (shorthand)")
	fs.StringVar(&g.host, "host", "", "Remote agent URL (e.g. http://192.168.1.20:9876)")
	fs.StringVar(&g.host, "H", "", "Remote agent URL (shorthand)")
	fs.StringVar(&g.token, "token", "", "Bearer auth token")
	fs.StringVar(&g.project, "project", "", "Remote project name registered on the agent (or env REMKIT_PROJECT)")
	fs.StringVar(&g.project, "p", "", "Remote project name (shorthand)")
	fs.StringVar(&g.sessionID, "session", "", "Remote isolated session ID (or env REMKIT_SESSION)")
	fs.StringVar(&g.sessionID, "s", "", "Remote session ID (shorthand)")
	fs.BoolVar(&g.insecure, "insecure", false, "Skip TLS certificate verification")
	fs.StringVar(&g.tlsFingerprint, "tls-fingerprint", "", "Expected SHA-256 fingerprint of remote self-signed TLS cert")
	fs.BoolVar(&g.asJSON, "json", false, "Output raw JSON")
	fs.Usage = printUsage

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	rest := fs.Args()
	if len(rest) == 0 {
		printUsage()
		return nil
	}

	cmd := rest[0]
	subArgs := rest[1:]

	if cmd == "help" && len(subArgs) > 0 {
		if printSubcommandHelp(os.Stdout, subArgs[0]) {
			return nil
		}
	}
	if wantsSubcommandHelp(cmd, subArgs) {
		if printSubcommandHelp(os.Stdout, cmd) {
			return nil
		}
	}

	switch cmd {
	case "help", "-h", "--help":
		printUsage()
		return nil
	case "version":
		fmt.Printf("remkit %s\n", protocol.Version)
		return nil
	case "init":
		return runInit(g, subArgs)
	case "service", "svc":
		return runService(g, subArgs)
	case "config":
		return runConfig(g, subArgs)
	case "mcp":
		return runMCP(context.Background(), g, subArgs)
	case "serve", "gateway":
		return runServe(context.Background(), g, subArgs)
	}

	c, err := newClient(g)
	if err != nil {
		return err
	}
	ctx := context.Background()

	switch cmd {
	case "ping":
		return runPing(ctx, c, g)
	case "info":
		return runInfo(ctx, c, g)
	case "project", "projects":
		return runProject(ctx, c, g, subArgs)
	case "session", "sessions":
		return runSession(ctx, c, g, subArgs)
	case "ls":
		return runLs(ctx, c, g, subArgs)
	case "read":
		return runRead(ctx, c, g, subArgs)
	case "write":
		return runWrite(ctx, c, g, subArgs)
	case "edit":
		return runEdit(ctx, c, g, subArgs)
	case "glob":
		return runGlob(ctx, c, g, subArgs)
	case "grep":
		return runGrep(ctx, c, g, subArgs)
	case "stat":
		return runStat(ctx, c, g, subArgs)
	case "mkdir":
		return runMkdir(ctx, c, g, subArgs)
	case "rm":
		return runRm(ctx, c, g, subArgs)
	case "mv":
		return runMv(ctx, c, g, subArgs)
	case "bash":
		return runBash(ctx, c, g, subArgs)
	case "exec", "run":
		return runExec(ctx, c, g, subArgs)
	case "push", "upload":
		return runPush(ctx, c, g, subArgs)
	case "pull", "download":
		return runPull(ctx, c, g, subArgs)
	case "proc":
		return runProc(ctx, c, g, subArgs)
	case "screen":
		return runScreen(ctx, c, g, subArgs)
	case "screenshot", "shot":
		return runScreenshot(ctx, c, g, subArgs)
	case "cua", "ocu":
		return runCUA(ctx, c, g, subArgs)
	case "shell", "sh":
		return runShell(ctx, c, g, subArgs)
	default:
		return fmt.Errorf("unknown command %q (run 'remkit help')", cmd)
	}
}

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(val string) error {
	for _, part := range strings.Split(val, ",") {
		if v := strings.TrimSpace(part); v != "" {
			*s = append(*s, v)
		}
	}
	return nil
}

func newClient(g globalOpts) (*client.Client, error) {
	t, err := config.Resolve(g.configPath, g.target, g.host, g.token, g.insecure, g.tlsFingerprint)
	if err != nil {
		return nil, err
	}
	return client.New(client.Options{
		Host:           t.Host,
		Hosts:          t.Hosts,
		Token:          t.Token,
		Insecure:       t.Insecure,
		TLSFingerprint: t.TLSFingerprint,
	})
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func runPing(ctx context.Context, c *client.Client, g globalOpts) error {
	start := time.Now()
	res, err := c.Ping(ctx)
	if err != nil {
		return err
	}
	if g.asJSON {
		return printJSON(res)
	}
	fmt.Printf("pong (version=%s, rtt=%s, remote_time=%s)\n", res.Version, time.Since(start).Round(time.Millisecond), res.Time.Format(time.RFC3339))
	return nil
}

func runInfo(ctx context.Context, c *client.Client, g globalOpts) error {
	res, err := c.SysInfo(ctx)
	if err != nil {
		return err
	}
	if g.asJSON {
		return printJSON(res)
	}
	if res.Name != "" {
		fmt.Printf("Name     : %s\n", res.Name)
	}
	if res.Description != "" {
		fmt.Printf("Desc     : %s\n", res.Description)
	}
	fmt.Printf("Hostname : %s\n", res.Hostname)
	fmt.Printf("OS/Arch  : %s/%s (%d CPUs)\n", res.OS, res.Arch, res.NumCPU)
	fmt.Printf("Project  : %s (default=%s, sandbox=%v)\n", res.Project, res.DefaultProject, res.Sandbox)
	if len(res.Projects) > 0 {
		fmt.Printf("Projects : %d registered (active sessions: %d)\n", len(res.Projects), res.ActiveSessions)
		for _, p := range res.Projects {
			mark := " "
			if p.IsDefault {
				mark = "*"
			}
			extra := ""
			if p.Sandbox {
				extra += " [sandbox]"
			}
			if p.Description != "" {
				extra += " - " + p.Description
			}
			fmt.Printf("  %s %-14s %s%s\n", mark, p.Name, p.Path, extra)
		}
	}
	fmt.Printf("Shell    : %s\n", res.DefaultShell)
	if res.BashPath != "" {
		tag := ""
		if res.BashBundled {
			tag = " (bundled)"
		}
		fmt.Printf("Bash     : %s%s\n", res.BashPath, tag)
	}
	fmt.Printf("Agent    : remkit-agent v%s\n", res.Version)
	if res.Screen != nil {
		if !res.Screen.Enabled {
			fmt.Printf("Screen   : disabled\n")
		} else if res.Screen.Available {
			fmt.Printf("Screen   : enabled (%s)\n", res.Screen.Backend)
		} else {
			fmt.Printf("Screen   : unavailable (%s)\n", res.Screen.Reason)
		}
	}
	if res.CUA != nil {
		if !res.CUA.Enabled {
			fmt.Printf("CUA      : disabled\n")
		} else if res.CUA.Available {
			tag := ""
			if res.CUA.Bundled {
				tag = " (bundled)"
			}
			ver := ""
			if res.CUA.Version != "" {
				ver = " " + res.CUA.Version
			}
			fmt.Printf("CUA      : enabled (%s%s -> %s%s)\n", res.CUA.Provider, ver, res.CUA.Binary, tag)
		} else {
			fmt.Printf("CUA      : unavailable (%s)\n", res.CUA.Reason)
		}
	}
	if res.Permissions != nil && res.Permissions.IsRestricted() {
		var parts []string
		if len(res.Permissions.DisabledGroups) > 0 {
			parts = append(parts, "disabled_groups="+strings.Join(res.Permissions.DisabledGroups, ","))
		}
		if len(res.Permissions.DisabledTools) > 0 {
			parts = append(parts, "disabled_tools="+strings.Join(res.Permissions.DisabledTools, ","))
		}
		fmt.Printf("Perms    : restricted (%s)\n", strings.Join(parts, "; "))
	}
	if len(res.Toolchains) > 0 {
		fmt.Println("Toolchains:")
		keys := make([]string, 0, len(res.Toolchains))
		for k := range res.Toolchains {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Printf("  %-12s %s\n", k, res.Toolchains[k])
		}
	}
	if len(res.VSInstances) > 0 {
		fmt.Println("Visual Studio:")
		for _, vs := range res.VSInstances {
			ver := vs.Version
			if vs.IsPrerelease {
				if ver != "" {
					ver += " prerelease"
				} else {
					ver = "prerelease"
				}
			}
			var capTags []string
			for _, capName := range vs.Capabilities {
				if capName == "cpp" && len(vs.VCToolsets) > 0 {
					capTags = append(capTags, "cpp: "+strings.Join(vs.VCToolsets, ","))
				} else {
					capTags = append(capTags, capName)
				}
			}
			header := vs.Name
			if ver != "" {
				header += " (" + ver + ")"
			}
			if len(capTags) > 0 {
				header += " [" + strings.Join(capTags, ", ") + "]"
			}
			fmt.Printf("  * %s\n", header)
			fmt.Printf("      path     : %s\n", vs.InstallPath)
			if vs.MSBuild != "" {
				fmt.Printf("      msbuild  : %s\n", vs.MSBuild)
			}
			if vs.MSVCCL != "" {
				fmt.Printf("      msvc_cl  : %s\n", vs.MSVCCL)
			}
			if vs.VCVars64 != "" {
				fmt.Printf("      vcvars64 : %s\n", vs.VCVars64)
			}
		}
	}
	return nil
}

func runLs(ctx context.Context, c *client.Client, g globalOpts, args []string) error {
	fs := flag.NewFlagSet("ls", flag.ContinueOnError)
	recursive := fs.Bool("recursive", false, "List recursively")
	fs.BoolVar(recursive, "r", false, "List recursively")
	maxDepth := fs.Int("depth", 0, "Max depth when recursive")
	showHidden := fs.Bool("all", false, "Include hidden files")
	fs.BoolVar(showHidden, "a", false, "Include hidden files")
	maxEntries := fs.Int("max", 500, "Maximum entries")
	if err := parseInterspersed(fs, args); err != nil {
		return err
	}
	path := ""
	if fs.NArg() > 0 {
		path = fs.Arg(0)
	}
	res, err := c.Ls(ctx, protocol.LsParams{
		ScopeParams: g.scope(),
		Path:        path,
		Recursive:   *recursive,
		MaxDepth:    *maxDepth,
		ShowHidden:  *showHidden,
		MaxEntries:  *maxEntries,
	})
	if err != nil {
		return err
	}
	if g.asJSON {
		return printJSON(res)
	}
	for _, e := range res.Entries {
		kind := "f"
		name := e.RelPath
		if name == "" {
			name = e.Name
		}
		if e.IsDir {
			kind = "d"
			name += "/"
		}
		fmt.Printf("%s %10d  %s  %s\n", kind, e.Size, e.ModTime.Format("2006-01-02 15:04"), name)
	}
	if res.Truncated {
		fmt.Fprintf(os.Stderr, "(truncated at %d entries)\n", len(res.Entries))
	}
	return nil
}

func runRead(ctx context.Context, c *client.Client, g globalOpts, args []string) error {
	fs := flag.NewFlagSet("read", flag.ContinueOnError)
	startLine := fs.Int("start", 0, "1-indexed start line")
	endLine := fs.Int("end", 0, "1-indexed end line")
	maxBytes := fs.Int("max-bytes", 0, "Maximum bytes")
	noLines := fs.Bool("no-lines", false, "Omit line numbers")
	if err := parseInterspersed(fs, args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: remkit read [--start N] [--end M] <path>")
	}
	res, err := c.Read(ctx, protocol.ReadParams{
		ScopeParams: g.scope(),
		Path:        fs.Arg(0),
		StartLine:   *startLine,
		EndLine:     *endLine,
		MaxBytes:    *maxBytes,
	})
	if err != nil {
		return err
	}
	if g.asJSON {
		return printJSON(res)
	}
	if res.IsBinary {
		fmt.Printf("[binary file: %s (%d bytes)]\n", res.Path, res.Size)
		return nil
	}
	if *noLines {
		fmt.Println(res.Content)
		return nil
	}
	if res.Content != "" {
		for i, line := range strings.Split(res.Content, "\n") {
			fmt.Printf("%6d | %s\n", res.StartLine+i, line)
		}
	}
	if res.Truncated {
		fmt.Fprintf(os.Stderr, "(showing lines %d-%d of %d)\n", res.StartLine, res.EndLine, res.TotalLines)
	}
	return nil
}

func runWrite(ctx context.Context, c *client.Client, g globalOpts, args []string) error {
	fs := flag.NewFlagSet("write", flag.ContinueOnError)
	content := fs.String("content", "", "Text content to write (if omitted, reads --file or stdin)")
	fromFile := fs.String("file", "", "Read text content from a local file")
	hasContent := false
	appendMode := fs.Bool("append", false, "Append instead of overwrite")
	createOnly := fs.Bool("create-only", false, "Fail if the remote file already exists")
	expectedSHA := fs.String("expected-sha256", "", "Optimistic lock: expected SHA-256 of existing remote file")
	if err := parseInterspersed(fs, args); err != nil {
		return err
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "content" {
			hasContent = true
		}
	})
	if fs.NArg() < 1 {
		return errors.New("usage: remkit write [--content TEXT | --file LOCAL] [--append] [--create-only] <path>")
	}
	var text string
	switch {
	case *fromFile != "":
		data, err := os.ReadFile(*fromFile)
		if err != nil {
			return fmt.Errorf("read local --file: %w", err)
		}
		text = string(data)
	case hasContent:
		text = *content
	default:
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		text = string(data)
	}
	res, err := c.Write(ctx, protocol.WriteParams{
		ScopeParams:    g.scope(),
		Path:           fs.Arg(0),
		Content:        text,
		Append:         *appendMode,
		CreateOnly:     *createOnly,
		ExpectedSHA256: *expectedSHA,
	})
	if err != nil {
		return err
	}
	if g.asJSON {
		return printJSON(res)
	}
	fmt.Printf("wrote %d bytes to %s (sha256=%s)\n", res.BytesWritten, res.Path, shortHash(res.SHA256))
	return nil
}

func runEdit(ctx context.Context, c *client.Client, g globalOpts, args []string) error {
	fs := flag.NewFlagSet("edit", flag.ContinueOnError)
	oldText := fs.String("old", "", "Exact text to replace")
	newText := fs.String("new", "", "Replacement text")
	oldFile := fs.String("old-file", "", "Read exact old_text from a local file")
	newFile := fs.String("new-file", "", "Read exact new_text from a local file")
	editsJSON := fs.String("edits-json", "", "Path to JSON array of {old_text, new_text} edits (or '-' for stdin)")
	replaceAll := fs.Bool("all", false, "Replace all occurrences")
	dryRun := fs.Bool("dry-run", false, "Preview unified diff without writing changes")
	expectedSHA := fs.String("expected-sha256", "", "Optimistic lock: expected SHA-256 of existing remote file")
	if err := parseInterspersed(fs, args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: remkit edit [--old TEXT --new TEXT | --old-file F --new-file F | --edits-json F] [--all] [--dry-run] <path>")
	}

	params := protocol.EditParams{
		ScopeParams:    g.scope(),
		Path:           fs.Arg(0),
		ReplaceAll:     *replaceAll,
		DryRun:         *dryRun,
		ExpectedSHA256: *expectedSHA,
	}

	if *editsJSON != "" {
		var raw []byte
		var err error
		if *editsJSON == "-" {
			raw, err = io.ReadAll(os.Stdin)
		} else {
			raw, err = os.ReadFile(*editsJSON)
		}
		if err != nil {
			return fmt.Errorf("read edits json: %w", err)
		}
		if err := json.Unmarshal(raw, &params.Edits); err != nil {
			return fmt.Errorf("parse edits json: %w", err)
		}
	} else {
		oldStr := *oldText
		newStr := *newText
		if *oldFile != "" {
			b, err := os.ReadFile(*oldFile)
			if err != nil {
				return fmt.Errorf("read --old-file: %w", err)
			}
			oldStr = string(b)
		}
		if *newFile != "" {
			b, err := os.ReadFile(*newFile)
			if err != nil {
				return fmt.Errorf("read --new-file: %w", err)
			}
			newStr = string(b)
		}
		if oldStr == "" {
			return errors.New("either --old/--old-file or --edits-json is required")
		}
		params.OldText = oldStr
		params.NewText = newStr
	}

	res, err := c.Edit(ctx, params)
	if err != nil {
		return err
	}
	if g.asJSON {
		return printJSON(res)
	}
	prefix := "edited"
	if res.DryRun {
		prefix = "dry-run"
	}
	fmt.Printf("%s %s (%d replacement(s), lines %d -> %d, sha256=%s)\n",
		prefix, res.Path, res.Replacements, res.LinesBefore, res.LinesAfter, shortHash(res.SHA256After))
	if res.Diff != "" {
		fmt.Print(res.Diff)
	}
	return nil
}

func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

// parseInterspersed parses flags even when positional arguments appear before flags
// (e.g. "remkit edit demo.py --old A --new B --dry-run"). Respects "--" as end of flags.
func parseInterspersed(fs *flag.FlagSet, args []string) error {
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

		// Extract flag name (supports -x, --flag, --flag=val)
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

func runGlob(ctx context.Context, c *client.Client, g globalOpts, args []string) error {
	fs := flag.NewFlagSet("glob", flag.ContinueOnError)
	showHidden := fs.Bool("all", false, "Include hidden files")
	fs.BoolVar(showHidden, "a", false, "Include hidden files")
	maxResults := fs.Int("max", 500, "Max results")
	if err := parseInterspersed(fs, args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: remkit glob <pattern> [path]")
	}
	path := ""
	if fs.NArg() > 1 {
		path = fs.Arg(1)
	}
	res, err := c.Glob(ctx, protocol.GlobParams{
		ScopeParams: g.scope(),
		Pattern:     fs.Arg(0),
		Path:        path,
		ShowHidden:  *showHidden,
		MaxResults:  *maxResults,
	})
	if err != nil {
		return err
	}
	if g.asJSON {
		return printJSON(res)
	}
	for _, m := range res.Matches {
		fmt.Println(m)
	}
	return nil
}

func runGrep(ctx context.Context, c *client.Client, g globalOpts, args []string) error {
	fs := flag.NewFlagSet("grep", flag.ContinueOnError)
	include := fs.String("include", "", "Include file glob (e.g. '*.go')")
	fixed := fs.Bool("fixed", false, "Fixed literal string search")
	fs.BoolVar(fixed, "F", false, "Fixed literal string search")
	ignoreCase := fs.Bool("ignore-case", false, "Case-insensitive search")
	fs.BoolVar(ignoreCase, "i", false, "Case-insensitive search")
	ctxLines := fs.Int("context", 0, "Context lines before and after match")
	fs.IntVar(ctxLines, "C", 0, "Context lines")
	maxMatches := fs.Int("max", 200, "Maximum matches")
	showHidden := fs.Bool("all", false, "Include hidden files")
	if err := parseInterspersed(fs, args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: remkit grep [flags] <pattern> [path]")
	}
	path := ""
	if fs.NArg() > 1 {
		path = fs.Arg(1)
	}
	res, err := c.Grep(ctx, protocol.GrepParams{
		ScopeParams:  g.scope(),
		Pattern:      fs.Arg(0),
		Path:         path,
		Include:      *include,
		FixedString:  *fixed,
		IgnoreCase:   *ignoreCase,
		ContextLines: *ctxLines,
		MaxMatches:   *maxMatches,
		ShowHidden:   *showHidden,
	})
	if err != nil {
		return err
	}
	if g.asJSON {
		return printJSON(res)
	}
	for _, m := range res.Matches {
		for i, b := range m.Before {
			fmt.Printf("%s-%d-%s\n", m.File, m.Line-len(m.Before)+i, b)
		}
		fmt.Printf("%s:%d:%s\n", m.File, m.Line, m.Text)
		for i, a := range m.After {
			fmt.Printf("%s-%d-%s\n", m.File, m.Line+1+i, a)
		}
	}
	if res.Truncated {
		fmt.Fprintf(os.Stderr, "(truncated at %d matches)\n", len(res.Matches))
	}
	return nil
}

func runStat(ctx context.Context, c *client.Client, g globalOpts, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: remkit stat <path>")
	}
	res, err := c.Stat(ctx, protocol.StatParams{ScopeParams: g.scope(), Path: args[0]})
	if err != nil {
		return err
	}
	if g.asJSON {
		return printJSON(res)
	}
	if !res.Exists {
		fmt.Println("not found")
		return nil
	}
	e := res.Entry
	fmt.Printf("Path    : %s\n", e.Path)
	fmt.Printf("IsDir   : %v\n", e.IsDir)
	fmt.Printf("Size    : %d\n", e.Size)
	fmt.Printf("Mode    : %s\n", e.Mode)
	fmt.Printf("ModTime : %s\n", e.ModTime.Format(time.RFC3339))
	return nil
}

func runMkdir(ctx context.Context, c *client.Client, g globalOpts, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: remkit mkdir <path>")
	}
	res, err := c.Mkdir(ctx, protocol.MkdirParams{ScopeParams: g.scope(), Path: args[0]})
	if err != nil {
		return err
	}
	if g.asJSON {
		return printJSON(res)
	}
	fmt.Printf("created %s\n", res.Path)
	return nil
}

func runRm(ctx context.Context, c *client.Client, g globalOpts, args []string) error {
	fs := flag.NewFlagSet("rm", flag.ContinueOnError)
	recursive := fs.Bool("recursive", false, "Remove recursively")
	fs.BoolVar(recursive, "r", false, "Remove recursively")
	if err := parseInterspersed(fs, args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: remkit rm [-r] <path>")
	}
	res, err := c.Rm(ctx, protocol.RmParams{
		ScopeParams: g.scope(),
		Path:        fs.Arg(0),
		Recursive:   *recursive,
	})
	if err != nil {
		return err
	}
	if g.asJSON {
		return printJSON(res)
	}
	fmt.Printf("removed %s\n", res.Path)
	return nil
}

func runMv(ctx context.Context, c *client.Client, g globalOpts, args []string) error {
	if len(args) < 2 {
		return errors.New("usage: remkit mv <src> <dst>")
	}
	res, err := c.Mv(ctx, protocol.MvParams{ScopeParams: g.scope(), Src: args[0], Dst: args[1]})
	if err != nil {
		return err
	}
	if g.asJSON {
		return printJSON(res)
	}
	fmt.Printf("moved %s -> %s\n", res.Src, res.Dst)
	return nil
}

func runBash(ctx context.Context, c *client.Client, g globalOpts, args []string) error {
	fs := flag.NewFlagSet("bash", flag.ContinueOnError)
	cwd := fs.String("cwd", "", "Remote working directory")
	timeout := fs.Int("timeout", 120, "Timeout in seconds")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: remkit bash [--cwd DIR] [--timeout SEC] <command>")
	}
	command := strings.Join(fs.Args(), " ")
	res, err := c.Exec(ctx, protocol.ExecParams{
		ScopeParams: g.scope(),
		Command:     command,
		Cwd:         *cwd,
		Shell:       "bash",
		TimeoutSec:  *timeout,
	})
	if err != nil {
		return err
	}
	if g.asJSON {
		return printJSON(res)
	}
	if res.Stdout != "" {
		fmt.Print(res.Stdout)
		if !strings.HasSuffix(res.Stdout, "\n") {
			fmt.Println()
		}
	}
	if res.Stderr != "" {
		fmt.Fprint(os.Stderr, res.Stderr)
		if !strings.HasSuffix(res.Stderr, "\n") {
			fmt.Fprintln(os.Stderr)
		}
	}
	if res.TimedOut {
		return fmt.Errorf("remote bash timed out after %dms", res.DurationMs)
	}
	if res.ExitCode != 0 {
		os.Exit(res.ExitCode)
	}
	return nil
}

func runExec(ctx context.Context, c *client.Client, g globalOpts, args []string) error {
	fs := flag.NewFlagSet("exec", flag.ContinueOnError)
	cwd := fs.String("cwd", "", "Remote working directory")
	shell := fs.String("shell", "", "Remote shell override (bash, sh, pwsh, cmd)")
	timeout := fs.Int("timeout", 120, "Timeout in seconds")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: remkit exec [--cwd DIR] [--shell SH] [--timeout SEC] <command>")
	}
	command := strings.Join(fs.Args(), " ")
	res, err := c.Exec(ctx, protocol.ExecParams{
		ScopeParams: g.scope(),
		Command:     command,
		Cwd:         *cwd,
		Shell:       *shell,
		TimeoutSec:  *timeout,
	})
	if err != nil {
		return err
	}
	if g.asJSON {
		return printJSON(res)
	}
	if res.Stdout != "" {
		fmt.Print(res.Stdout)
		if !strings.HasSuffix(res.Stdout, "\n") {
			fmt.Println()
		}
	}
	if res.Stderr != "" {
		fmt.Fprint(os.Stderr, res.Stderr)
		if !strings.HasSuffix(res.Stderr, "\n") {
			fmt.Fprintln(os.Stderr)
		}
	}
	if res.TimedOut {
		return fmt.Errorf("remote command timed out after %dms", res.DurationMs)
	}
	if res.ExitCode != 0 {
		os.Exit(res.ExitCode)
	}
	return nil
}

func runPush(ctx context.Context, c *client.Client, g globalOpts, args []string) error {
	if len(args) < 2 {
		return errors.New("usage: remkit push <local-file> <remote-path>")
	}
	res, err := c.UploadFileScoped(ctx, args[0], args[1], g.scope())
	if err != nil {
		return err
	}
	if g.asJSON {
		return printJSON(res)
	}
	fmt.Printf("uploaded %d bytes -> %s (sha256=%s)\n", res.Bytes, res.Path, res.SHA256[:12])
	return nil
}

func runPull(ctx context.Context, c *client.Client, g globalOpts, args []string) error {
	if len(args) < 2 {
		return errors.New("usage: remkit pull <remote-path> <local-file>")
	}
	res, err := c.DownloadFileScoped(ctx, args[0], args[1], g.scope())
	if err != nil {
		return err
	}
	if g.asJSON {
		return printJSON(res)
	}
	fmt.Printf("downloaded %d bytes -> %s (sha256=%s)\n", res.Bytes, res.Path, res.SHA256[:12])
	return nil
}

func runProc(ctx context.Context, c *client.Client, g globalOpts, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: remkit proc <start|list|status|kill> ...")
	}
	sub := args[0]
	rest := args[1:]

	switch sub {
	case "start":
		fs := flag.NewFlagSet("proc start", flag.ContinueOnError)
		cwd := fs.String("cwd", "", "Remote working directory")
		shell := fs.String("shell", "", "Remote shell")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: remkit proc start [--cwd DIR] <command>")
		}
		res, err := c.ProcStart(ctx, protocol.ProcStartParams{
			ScopeParams: g.scope(),
			Command:     strings.Join(fs.Args(), " "),
			Cwd:         *cwd,
			Shell:       *shell,
		})
		if err != nil {
			return err
		}
		if g.asJSON {
			return printJSON(res)
		}
		fmt.Printf("started %s (pid=%d, cwd=%s)\n", res.ID, res.PID, res.Cwd)
		return nil

	case "list", "ls":
		res, err := c.ProcList(ctx, protocol.ProcListParams{ScopeParams: g.scope()})
		if err != nil {
			return err
		}
		if g.asJSON {
			return printJSON(res)
		}
		if len(res.Processes) == 0 {
			fmt.Println("no managed background processes")
			return nil
		}
		for _, p := range res.Processes {
			fmt.Printf("%-8s pid=%-7d status=%-8s exit=%-3d cmd=%s\n", p.ID, p.PID, p.Status, p.ExitCode, p.Command)
		}
		return nil

	case "status", "logs":
		fs := flag.NewFlagSet("proc status", flag.ContinueOnError)
		tail := fs.Int("tail", 100, "Last N log lines")
		if err := parseInterspersed(fs, rest); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: remkit proc status [--tail N] <id>")
		}
		res, err := c.ProcStatus(ctx, protocol.ProcStatusParams{
			ScopeParams: g.scope(),
			ID:          fs.Arg(0),
			TailLines:   *tail,
		})
		if err != nil {
			return err
		}
		if g.asJSON {
			return printJSON(res)
		}
		fmt.Printf("%s pid=%d status=%s exit=%d (total_log_bytes=%d)\n",
			res.Info.ID, res.Info.PID, res.Info.Status, res.Info.ExitCode, res.TotalLogBytes)
		if res.Logs != "" {
			fmt.Println("--- logs ---")
			fmt.Print(res.Logs)
			if !strings.HasSuffix(res.Logs, "\n") {
				fmt.Println()
			}
		}
		return nil

	case "kill":
		if len(rest) < 1 {
			return errors.New("usage: remkit proc kill <id>")
		}
		res, err := c.ProcKill(ctx, protocol.ProcKillParams{ScopeParams: g.scope(), ID: rest[0]})
		if err != nil {
			return err
		}
		if g.asJSON {
			return printJSON(res)
		}
		fmt.Printf("process %s killed=%v\n", res.ID, res.Killed)
		return nil

	default:
		return fmt.Errorf("unknown proc subcommand %q", sub)
	}
}

func runConfig(g globalOpts, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: remkit config <set|list|use|rm> ...")
	}
	store, err := config.Load(g.configPath)
	if err != nil {
		return err
	}

	switch args[0] {
	case "set":
		fs := flag.NewFlagSet("config set", flag.ContinueOnError)
		var hosts stringSliceFlag
		fs.Var(&hosts, "host", "Agent URL (repeatable or comma-separated for multi-network failover, e.g. --host http://192.168.1.144:9876 --host http://10.0.10.21:9876)")
		token := fs.String("token", "", "Auth token")
		desc := fs.String("description", "", "Short description of this machine")
		insecure := fs.Bool("insecure", false, "Skip TLS verify")
		fp := fs.String("tls-fingerprint", "", "Pinned TLS SHA-256 fingerprint")
		makeDefault := fs.Bool("default", false, "Set as default target")
		if err := parseInterspersed(fs, args[1:]); err != nil {
			return err
		}
		endpoints := config.NormalizeHosts("", hosts)
		if fs.NArg() < 1 || len(endpoints) == 0 || *token == "" {
			return errors.New("usage: remkit config set <name> --host URL [--host URL2 ...] --token TOKEN [--description TEXT] [--tls-fingerprint SHA256] [--default]")
		}
		name := fs.Arg(0)
		target := config.Target{
			Host:           endpoints[0],
			Token:          *token,
			Description:    strings.TrimSpace(*desc),
			Insecure:       *insecure,
			TLSFingerprint: *fp,
		}
		if len(endpoints) > 1 {
			target.Hosts = endpoints
		}
		store.Targets[name] = target
		if *makeDefault || store.Default == "" {
			store.Default = name
		}
		if err := config.Save(g.configPath, store); err != nil {
			return err
		}
		fmt.Printf("saved target %q (hosts=%s, default=%v)\n", name, strings.Join(endpoints, ", "), store.Default == name)
		return nil

	case "list", "ls":
		if g.asJSON {
			return printJSON(store)
		}
		if len(store.Targets) == 0 {
			fmt.Println("no targets configured")
			return nil
		}
		names := make([]string, 0, len(store.Targets))
		for k := range store.Targets {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, name := range names {
			t := store.Targets[name]
			mark := " "
			if name == store.Default {
				mark = "*"
			}
			hostDisplay := strings.Join(t.EffectiveHosts(), ", ")
			if hostDisplay == "" {
				hostDisplay = t.Host
			}
			if t.Description != "" {
				fmt.Printf("%s %-15s %-32s %s\n", mark, name, hostDisplay, t.Description)
			} else {
				fmt.Printf("%s %-15s %s\n", mark, name, hostDisplay)
			}
		}
		return nil

	case "use":
		if len(args) < 2 {
			return errors.New("usage: remkit config use <name>")
		}
		name := args[1]
		if _, ok := store.Targets[name]; !ok {
			return fmt.Errorf("target %q not found", name)
		}
		store.Default = name
		if err := config.Save(g.configPath, store); err != nil {
			return err
		}
		fmt.Printf("default target set to %q\n", name)
		return nil

	case "rm", "remove":
		if len(args) < 2 {
			return errors.New("usage: remkit config rm <name>")
		}
		name := args[1]
		delete(store.Targets, name)
		if store.Default == name {
			store.Default = ""
		}
		if err := config.Save(g.configPath, store); err != nil {
			return err
		}
		fmt.Printf("removed target %q\n", name)
		return nil

	default:
		return fmt.Errorf("unknown config subcommand %q", args[0])
	}
}

func runProject(ctx context.Context, c *client.Client, g globalOpts, args []string) error {
	sub := "list"
	var rest []string
	if len(args) > 0 {
		sub = args[0]
		rest = args[1:]
	}

	switch sub {
	case "list", "ls":
		res, err := c.ProjectList(ctx)
		if err != nil {
			return err
		}
		if g.asJSON {
			return printJSON(res)
		}
		for _, p := range res.Projects {
			mark := " "
			if p.IsDefault {
				mark = "*"
			}
			extra := ""
			if p.Sandbox {
				extra += " [sandbox]"
			}
			if p.Description != "" {
				extra += " - " + p.Description
			}
			fmt.Printf("%s %-16s %s%s\n", mark, p.Name, p.Path, extra)
		}
		return nil

	case "add":
		fs := flag.NewFlagSet("project add", flag.ContinueOnError)
		path := fs.String("path", "", "Absolute project directory on the remote host")
		desc := fs.String("description", "", "Project description")
		sandbox := fs.Bool("sandbox", false, "Restrict operations inside project dir")
		setDef := fs.Bool("default", false, "Set as default project")
		if err := parseInterspersed(fs, rest); err != nil {
			return err
		}
		if fs.NArg() < 1 || *path == "" {
			return errors.New("usage: remkit project add <name> --path DIR [--description TEXT] [--sandbox] [--default]")
		}
		res, err := c.ProjectAdd(ctx, protocol.ProjectAddParams{
			Name:        fs.Arg(0),
			Path:        *path,
			Sandbox:     *sandbox,
			Description: *desc,
			SetDefault:  *setDef,
		})
		if err != nil {
			return err
		}
		if g.asJSON {
			return printJSON(res)
		}
		fmt.Printf("added project %q -> %s (default=%v, sandbox=%v)\n", res.Name, res.Path, res.IsDefault, res.Sandbox)
		return nil

	case "rm", "remove":
		if len(rest) < 1 {
			return errors.New("usage: remkit project rm <name>")
		}
		res, err := c.ProjectRemove(ctx, rest[0])
		if err != nil {
			return err
		}
		if g.asJSON {
			return printJSON(res)
		}
		fmt.Printf("removed project %q (default=%s)\n", rest[0], res.Default)
		return nil

	case "default", "use":
		if len(rest) < 1 {
			return errors.New("usage: remkit project default <name>")
		}
		res, err := c.ProjectSetDefault(ctx, rest[0])
		if err != nil {
			return err
		}
		if g.asJSON {
			return printJSON(res)
		}
		fmt.Printf("default project set to %q\n", res.Default)
		return nil

	default:
		return fmt.Errorf("unknown project subcommand %q (expected list|add|rm|default)", sub)
	}
}

func runSession(ctx context.Context, c *client.Client, g globalOpts, args []string) error {
	sub := "list"
	var rest []string
	if len(args) > 0 {
		sub = args[0]
		rest = args[1:]
	}

	switch sub {
	case "list", "ls":
		res, err := c.SessionList(ctx)
		if err != nil {
			return err
		}
		if g.asJSON {
			return printJSON(res)
		}
		if len(res.Sessions) == 0 {
			fmt.Println("no active sessions")
			return nil
		}
		for _, s := range res.Sessions {
			fmt.Printf("%-10s project=%-14s procs=%-2d cwd=%s", s.ID, s.Project, s.ProcCount, s.Cwd)
			if s.Label != "" {
				fmt.Printf(" (%s)", s.Label)
			}
			fmt.Println()
		}
		return nil

	case "create", "new":
		fs := flag.NewFlagSet("session create", flag.ContinueOnError)
		proj := fs.String("project", g.project, "Project name on the remote host")
		label := fs.String("label", "", "Optional label")
		if err := parseInterspersed(fs, rest); err != nil {
			return err
		}
		if *proj == "" && fs.NArg() > 0 {
			*proj = fs.Arg(0)
		}
		res, err := c.SessionCreate(ctx, protocol.SessionCreateParams{
			Project: *proj,
			Label:   *label,
		})
		if err != nil {
			return err
		}
		if g.asJSON {
			return printJSON(res)
		}
		fmt.Printf("created session %s (project=%s, cwd=%s, sandbox=%v)\n", res.ID, res.Project, res.Cwd, res.Sandbox)
		return nil

	case "chdir", "cd":
		if len(rest) < 2 {
			return errors.New("usage: remkit session chdir <session-id> <path>")
		}
		res, err := c.SessionChdir(ctx, rest[0], rest[1])
		if err != nil {
			return err
		}
		if g.asJSON {
			return printJSON(res)
		}
		fmt.Printf("session %s cwd -> %s\n", res.ID, res.Cwd)
		return nil

	case "close", "rm":
		if len(rest) < 1 {
			return errors.New("usage: remkit session close <session-id>")
		}
		res, err := c.SessionClose(ctx, rest[0])
		if err != nil {
			return err
		}
		if g.asJSON {
			return printJSON(res)
		}
		fmt.Printf("closed session %s (killed_procs=%d)\n", res.ID, res.KilledProcs)
		return nil

	default:
		return fmt.Errorf("unknown session subcommand %q (expected list|create|chdir|close)", sub)
	}
}

func runShell(ctx context.Context, c *client.Client, g globalOpts, args []string) error {
	fs := flag.NewFlagSet("shell", flag.ContinueOnError)
	sh := fs.String("shell", "", "Remote shell override (bash, pwsh, cmd, sh)")
	proj := fs.String("project", g.project, "Remote project name")
	if err := parseInterspersed(fs, args); err != nil {
		return err
	}
	return local.RunShell(ctx, c, os.Stdin, os.Stdout, os.Stderr, *sh, *proj)
}

func runServe(ctx context.Context, g globalOpts, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.StringVar(&g.configPath, "config", g.configPath, "Path to config.json")
	fs.StringVar(&g.target, "target", g.target, "Named remote target from config")
	fs.StringVar(&g.target, "t", g.target, "Named remote target from config (shorthand)")
	fs.StringVar(&g.host, "host", g.host, "Remote agent URL (or REMKIT_HOST)")
	fs.StringVar(&g.host, "H", g.host, "Remote agent URL (shorthand)")
	fs.StringVar(&g.token, "token", g.token, "Bearer auth token (or REMKIT_TOKEN)")
	fs.BoolVar(&g.insecure, "insecure", g.insecure, "Skip TLS verification")
	fs.StringVar(&g.tlsFingerprint, "tls-fingerprint", g.tlsFingerprint, "Expected SHA-256 fingerprint of remote TLS cert")
	listen := fs.String("listen", "", "Local loopback listen address (defaults to config.json serve.listen or 127.0.0.1:9878)")
	if err := parseInterspersed(fs, args); err != nil {
		return err
	}

	store, _ := config.Load(g.configPath)
	effListen := strings.TrimSpace(*listen)
	if effListen == "" && store != nil && store.Serve != nil && strings.TrimSpace(store.Serve.Listen) != "" {
		effListen = strings.TrimSpace(store.Serve.Listen)
	}
	if effListen == "" {
		effListen = "127.0.0.1:9878"
	}
	if strings.TrimSpace(g.target) == "" && strings.TrimSpace(os.Getenv("REMKIT_TARGET")) == "" && store != nil && store.Serve != nil && strings.TrimSpace(store.Serve.Target) != "" {
		g.target = strings.TrimSpace(store.Serve.Target)
	}

	c, err := newClient(g)
	if err != nil {
		return err
	}

	sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := &http.Server{
		Addr:              effListen,
		Handler:           local.GatewayHandler(c),
		ReadHeaderTimeout: 30 * time.Second,
	}
	fmt.Fprintf(os.Stderr, "remkit local gateway listening on http://%s -> %s\n", effListen, c.BaseURL())
	fmt.Fprintf(os.Stderr, "  RPC endpoint : http://%s%s\n", effListen, protocol.RPCEndpoint)
	fmt.Fprintf(os.Stderr, "  MCP endpoint : http://%s/mcp\n", effListen)

	go func() {
		<-sigCtx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func runMCP(ctx context.Context, g globalOpts, args []string) error {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.StringVar(&g.configPath, "config", g.configPath, "Path to config file (precedence: --config > REMKIT_CONFIG > <exe_dir>/config.json > ~/.remkit/config.json)")
	fs.StringVar(&g.target, "target", g.target, "Named remote target from config")
	fs.StringVar(&g.target, "t", g.target, "Named remote target from config (shorthand)")
	fs.StringVar(&g.host, "host", g.host, "Remote agent URL (or REMKIT_HOST)")
	fs.StringVar(&g.host, "H", g.host, "Remote agent URL (shorthand)")
	fs.StringVar(&g.token, "token", g.token, "Bearer auth token (or REMKIT_TOKEN)")
	fs.BoolVar(&g.insecure, "insecure", g.insecure, "Skip TLS verification")
	fs.StringVar(&g.tlsFingerprint, "tls-fingerprint", g.tlsFingerprint, "Expected SHA-256 fingerprint of remote TLS cert")
	transport := fs.String("transport", "", "MCP transport: stdio or http (defaults to config.json mcp.transport or stdio)")
	listen := fs.String("listen", "", "Listen address when --transport http (defaults to config.json mcp.listen or 127.0.0.1:9877)")
	if err := parseInterspersed(fs, args); err != nil {
		return err
	}

	store, _ := config.Load(g.configPath)
	effTransport := strings.ToLower(strings.TrimSpace(*transport))
	if effTransport == "" && store != nil && store.MCP != nil && strings.TrimSpace(store.MCP.Transport) != "" {
		effTransport = strings.ToLower(strings.TrimSpace(store.MCP.Transport))
	}
	if effTransport == "" {
		effTransport = "stdio"
	}

	effListen := strings.TrimSpace(*listen)
	if effListen == "" && store != nil && store.MCP != nil && strings.TrimSpace(store.MCP.Listen) != "" {
		effListen = strings.TrimSpace(store.MCP.Listen)
	}
	if effListen == "" {
		effListen = "127.0.0.1:9877"
	}

	if strings.TrimSpace(g.target) == "" && strings.TrimSpace(os.Getenv("REMKIT_TARGET")) == "" && store != nil && store.MCP != nil && strings.TrimSpace(store.MCP.Target) != "" {
		g.target = strings.TrimSpace(store.MCP.Target)
	}

	c, err := newClient(g)
	if err != nil {
		return err
	}

	resolvedTargetName := strings.TrimSpace(g.target)
	if resolvedTargetName == "" {
		resolvedTargetName = strings.TrimSpace(os.Getenv("REMKIT_TARGET"))
	}
	if resolvedTargetName == "" && store != nil {
		resolvedTargetName = strings.TrimSpace(store.Default)
	}

	srv := mcp.NewServer(c, os.Stdin, os.Stdout)
	if strings.TrimSpace(g.host) == "" && strings.TrimSpace(os.Getenv("REMKIT_HOST")) == "" {
		srv.SetTargetManager(mcp.NewTargetManager(g.configPath, resolvedTargetName, c))
	}
	switch effTransport {
	case "stdio":
		return srv.Serve(ctx)
	case "http":
		sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stop()
		mux := http.NewServeMux()
		mcpH := local.MCPHTTPHandlerWithServer(srv, c)
		mux.Handle("/mcp", mcpH)
		mux.Handle("/mcp/", mcpH)
		httpSrv := &http.Server{
			Addr:              effListen,
			Handler:           mux,
			ReadHeaderTimeout: 30 * time.Second,
		}
		fmt.Fprintf(os.Stderr, "remkit MCP HTTP server listening on http://%s/mcp -> %s\n", effListen, c.BaseURL())
		go func() {
			<-sigCtx.Done()
			shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = httpSrv.Shutdown(shutCtx)
		}()
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	default:
		return fmt.Errorf("unknown --transport %q (expected stdio or http)", effTransport)
	}
}

func printUsage() {
	fmt.Fprintf(os.Stderr, `remkit v%s - Cross-platform Remote Development & AI Agent Toolkit

Usage:
  remkit [global flags] <command> [command flags] [args]

Global Flags:
  -t, --target NAME          Named target from ~/.remkit/config.json (or REMKIT_TARGET)
  -H, --host URL             Remote agent URL (or env REMKIT_HOST)
      --token TOKEN          Bearer token (or env REMKIT_TOKEN)
  -p, --project NAME         Remote project registered on the agent (or env REMKIT_PROJECT)
  -s, --session ID           Remote isolated session ID (or env REMKIT_SESSION)
      --tls-fingerprint HEX  Pin remote self-signed TLS cert SHA-256
      --insecure             Skip TLS verification
      --json                 Print raw JSON output

Commands:
  init                       Interactive setup wizard (config.json, port check, AI client snippet, optional HTTP MCP service)
  service install|uninstall|start|stop|restart|status
                             Manage HTTP MCP daemon as an auto-start background service (stdio mode needs no service)
  config set|list|use|rm     Manage saved remote targets
  project list|add|rm|default Manage projects registered on the remote agent
  session create|list|chdir|close Manage isolated remote sessions
  ping                       Check connectivity and latency to the remote host
  info                       Inspect remote OS, shell, projects, and toolchains
  ls [path]                  List remote files/directories
  read <path>                Read a remote file with line numbers
  write <path>               Write/create/append a remote file
  edit <path>                Exact search-and-replace edit on a remote file
  glob <pattern> [path]      Find remote files matching glob (supports **)
  grep <pattern> [path]      Search remote file contents (regex/literal)
  stat <path>                Stat a remote file/directory
  mkdir <path>               Create a remote directory
  rm [-r] <path>             Remove a remote file/directory
  mv <src> <dst>             Move/rename on the remote host
  bash <command>             Run Bash on the remote host (bundled bash.exe on Windows, /bin/bash on Linux)
  exec <command>             Run shell command on the remote host (default shell or --shell override)
  upload <local> <remote>    Upload a local file to the remote host (alias: push)
  download <remote> <local>  Download a remote file to the local host (alias: pull)
  proc start|list|status|kill Manage long-running background processes on the remote host
  screen displays|windows|capture Inspect remote displays/windows and capture screenshots
  screenshot [flags] [out]   Capture remote full-screen, display, window, or region screenshot (alias: shot)
  cua status|doctor|tools|call Remote desktop automation via open-computer-use (alias: ocu)

Local Modes:
  shell                      Interactive remote REPL shell with isolated session & built-ins
  serve                      Local loopback HTTP gateway (RPC + HTTP MCP)
  mcp [--transport stdio|http] Run MCP server exposing remote tools to AI assistants
  version                    Show version
`, protocol.Version)
}
