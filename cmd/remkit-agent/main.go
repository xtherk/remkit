package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"remkit/internal/agent"
	"remkit/internal/client"
	"remkit/internal/mcp"
	"remkit/internal/protocol"
	"remkit/internal/security"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "init":
			if err := runAgentInit(os.Args[2:]); err != nil {
				fmt.Fprintf(os.Stderr, "remkit-agent init: %v\n", err)
				os.Exit(1)
			}
			return
		case "service", "svc":
			if err := runAgentService(os.Args[2:]); err != nil {
				fmt.Fprintf(os.Stderr, "remkit-agent service: %v\n", err)
				os.Exit(1)
			}
			return
		case "browser-host":
			if err := agent.RunBrowserHost(os.Stdin, os.Stdout, os.Args[2:]); err != nil {
				fmt.Fprintf(os.Stderr, "remkit-agent browser-host: %v\n", err)
				os.Exit(1)
			}
			return
		case "browser":
			if err := runAgentBrowser(os.Args[2:]); err != nil {
				fmt.Fprintf(os.Stderr, "remkit-agent browser: %v\n", err)
				os.Exit(1)
			}
			return
		case "version":
			fmt.Printf("remkit-agent %s\n", protocol.Version)
			return
		case "help":
			printAgentUsage()
			return
		}
	}

	var (
		configPath    = flag.String("config", "", "Path to agent.json config file (precedence: --config > REMKIT_AGENT_CONFIG > <exe_dir>/agent.json > ~/.remkit/agent.json)")
		initConfig    = flag.Bool("init", false, "Generate a starter agent.json config file with a persistent random token and exit (legacy non-interactive shorthand; prefer 'remkit-agent init')")
		name          = flag.String("name", "", "Friendly name for this machine (e.g. win-dev, linux-build)")
		description   = flag.String("description", "", "Short description of this machine")
		listen        = flag.String("listen", "127.0.0.1:9876", "Address to listen on (use 0.0.0.0:9876 for LAN access)")
		project       = flag.String("project", "", "Project directory on this machine (defaults to cwd)")
		sandbox       = flag.Bool("sandbox", false, "Strictly restrict all file and command cwd paths inside --project")
		bashExe       = flag.String("bash-exe", "", "Path to bash executable (e.g. bundled baocode-dev/bash-exe on Windows; or REMKIT_BASH_EXE)")
		token         = flag.String("token", "", "Bearer auth token (falls back to REMKIT_TOKEN / agent.json; auto-generated and saved if empty)")
		webUI         = flag.Bool("web", true, "Enable embedded Web management console at /")
		screenEnabled = flag.Bool("screen", true, "Enable screen and window capture commands (or REMKIT_SCREEN=false)")
		noScreen      = flag.Bool("no-screen", false, "Disable screen and window capture commands (shorthand for --screen=false)")
		cuaEnabled    = flag.Bool("cua", true, "Enable open-computer-use (ocu) desktop automation when binary is present (or REMKIT_CUA=false)")
		noCUA         = flag.Bool("no-cua", false, "Disable open-computer-use (ocu) integration (shorthand for --cua=false)")
		cuaBin        = flag.String("cua-bin", "", "Path to open-computer-use / ocu executable (or REMKIT_CUA_BIN)")
		browserEnable = flag.Bool("browser", true, "Enable RemKit Browser Bridge for Chrome/Edge extension (or REMKIT_BROWSER=false)")
		noBrowser     = flag.Bool("no-browser", false, "Disable RemKit Browser Bridge (shorthand for --browser=false)")
		browserCompat = flag.Bool("browser-compat-baocode", true, "Also accept connections from an already-installed BaoCode browser extension when BaoCode Desktop is not running")
		tlsSelfSigned = flag.Bool("tls-self-signed", false, "Enable HTTPS with an auto-generated self-signed TLS certificate")
		tlsHosts      = flag.String("tls-hosts", "", "Comma-separated extra IPs or hostnames for self-signed TLS certificate")
		tlsCert       = flag.String("tls-cert", "", "Path to TLS certificate PEM file")
		tlsKey        = flag.String("tls-key", "", "Path to TLS private key PEM file")
		showVersion   = flag.Bool("version", false, "Print version and exit")
	)
	flag.Usage = printAgentUsage
	flag.Parse()

	if *showVersion {
		fmt.Printf("remkit-agent %s\n", protocol.Version)
		return
	}

	// Track which flags were explicitly supplied on the command line so config file
	// values are not overwritten by Go flag defaults.
	visited := make(map[string]bool)
	flag.Visit(func(f *flag.Flag) {
		visited[f.Name] = true
	})

	resolvedCfgPath, explicitCfg, err := agent.ResolveAgentConfigPath(*configPath)
	if err != nil {
		log.Fatalf("resolve config path: %v", err)
	}

	if *initConfig {
		if _, statErr := os.Stat(resolvedCfgPath); statErr == nil {
			log.Fatalf("config file already exists: %s (remove it first or edit it directly)", resolvedCfgPath)
		}
		genToken, err := security.GenerateToken()
		if err != nil {
			log.Fatalf("generate token: %v", err)
		}
		projDir := strings.TrimSpace(*project)
		if projDir == "" {
			projDir, _ = os.Getwd()
		}
		hostName := strings.TrimSpace(*name)
		if hostName == "" {
			hostName, _ = os.Hostname()
		}
		starter := &agent.FileConfig{
			Name:           hostName,
			Description:    strings.TrimSpace(*description),
			Listen:         *listen,
			Project:        projDir,
			DefaultProject: "default",
			Projects: []protocol.ProjectConfig{
				{
					Name:        "default",
					Path:        projDir,
					Sandbox:     *sandbox,
					Description: "Default project",
				},
			},
			Sandbox:       agent.BoolPtr(*sandbox),
			Token:         genToken,
			BashExe:       strings.TrimSpace(*bashExe),
			WebUI:         agent.BoolPtr(*webUI),
			Screen:        agent.BoolPtr(*screenEnabled && !*noScreen),
			CUA:           agent.BoolPtr(*cuaEnabled && !*noCUA),
			CUABin:        strings.TrimSpace(*cuaBin),
			TLSSelfSigned: agent.BoolPtr(*tlsSelfSigned),
		}
		if err := agent.SaveFileConfig(resolvedCfgPath, starter); err != nil {
			log.Fatalf("write config file %s: %v", resolvedCfgPath, err)
		}
		fmt.Printf("Created agent config: %s\n", resolvedCfgPath)
		fmt.Printf("  Project : %s\n", starter.Project)
		fmt.Printf("  Listen  : %s\n", starter.Listen)
		fmt.Printf("  Token   : %s\n", starter.Token)
		fmt.Println("Edit this file as needed, then run 'remkit-agent' to start.")
		return
	}

	fileCfg, cfgExisted, err := agent.LoadFileConfig(resolvedCfgPath, explicitCfg)
	if err != nil {
		log.Fatalf("load config %s: %v", resolvedCfgPath, err)
	}

	var overrides agent.CLIOverrides
	if visited["name"] {
		overrides.Name = name
	}
	if visited["description"] {
		overrides.Description = description
	}
	if visited["listen"] {
		overrides.Listen = listen
	}
	if visited["project"] {
		overrides.Project = project
	}
	if visited["sandbox"] {
		overrides.Sandbox = sandbox
	}
	if visited["token"] {
		overrides.Token = token
	}
	if visited["bash-exe"] {
		overrides.BashExe = bashExe
	}
	if visited["web"] {
		overrides.WebUI = webUI
	}
	if visited["screen"] {
		overrides.Screen = screenEnabled
	}
	if visited["no-screen"] && *noScreen {
		overrides.Screen = agent.BoolPtr(false)
	}
	if visited["cua"] {
		overrides.CUA = cuaEnabled
	}
	if visited["no-cua"] && *noCUA {
		overrides.CUA = agent.BoolPtr(false)
	}
	if visited["cua-bin"] {
		overrides.CUABin = cuaBin
	}
	if visited["browser"] {
		overrides.Browser = browserEnable
	}
	if visited["no-browser"] && *noBrowser {
		overrides.Browser = agent.BoolPtr(false)
	}
	if visited["browser-compat-baocode"] {
		overrides.BrowserCompatBaoCode = browserCompat
	}
	if visited["tls-self-signed"] {
		overrides.TLSSelfSigned = tlsSelfSigned
	}
	if visited["tls-hosts"] {
		overrides.TLSHosts = tlsHosts
	}
	if visited["tls-cert"] {
		overrides.TLSCert = tlsCert
	}
	if visited["tls-key"] {
		overrides.TLSKey = tlsKey
	}

	settings := agent.MergeRuntimeSettings(fileCfg, os.Getenv, overrides)

	generatedToken := false
	persistedToken := false
	if settings.Token == "" {
		gen, err := security.GenerateToken()
		if err != nil {
			log.Fatalf("failed to generate token: %v", err)
		}
		settings.Token = gen
		generatedToken = true

		// Persist auto-generated token to agent.json so clients stay connected across agent restarts.
		fileCfg.Token = gen
		if err := agent.SaveFileConfig(resolvedCfgPath, fileCfg); err != nil {
			log.Printf("warning: could not persist auto-generated token to %s: %v", resolvedCfgPath, err)
		} else {
			persistedToken = true
			cfgExisted = true
		}
	}

	ag, err := agent.New(agent.Config{
		Name:           settings.Name,
		Description:    settings.Description,
		Project:        settings.Project,
		DefaultProject: settings.DefaultProject,
		Projects:       settings.Projects,
		Sandbox:        settings.Sandbox,
		Token:          settings.Token,
		BashPath:       settings.BashExe,
		ConfigPath:     resolvedCfgPath,
		WebUI:          settings.WebUI,
		Screen:         agent.BoolPtr(settings.Screen),
		CUA:            agent.BoolPtr(settings.CUA),
		CUABin:         settings.CUABin,
		Browser:              agent.BoolPtr(settings.Browser),
		BrowserCompatBaoCode: agent.BoolPtr(settings.BrowserCompatBaoCode),
		Permissions:    &settings.Permissions,
		MCPServers:     settings.MCPServers,
		MCPHub:         &settings.MCPHub,
		Peers:          settings.Peers,
	})
	if err != nil {
		log.Fatalf("initialize agent: %v", err)
	}
	if inProcClient, cerr := client.New(client.Options{
		Host:      "http://remkit-agent.local",
		Token:     settings.Token,
		Transport: inProcessRoundTripper{handler: ag.Handler()},
	}); cerr == nil {
		ag.SetBuiltinMCPHandler(mcp.NewServer(inProcClient, nil, nil))
	}

	var tlsCfg *tls.Config
	var certFingerprint string
	scheme := "http"

	if settings.TLSCert != "" || settings.TLSKey != "" {
		if settings.TLSCert == "" || settings.TLSKey == "" {
			log.Fatalf("both --tls-cert and --tls-key must be provided together")
		}
		cert, err := tls.LoadX509KeyPair(settings.TLSCert, settings.TLSKey)
		if err != nil {
			log.Fatalf("load TLS keypair: %v", err)
		}
		tlsCfg = &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{cert},
		}
		scheme = "https"
	} else if settings.TLSSelfSigned {
		cert, fp, err := security.GenerateSelfSignedCert(settings.TLSHosts)
		if err != nil {
			log.Fatalf("generate self-signed cert: %v", err)
		}
		certFingerprint = fp
		tlsCfg = &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{cert},
		}
		scheme = "https"
	}

	ln, err := net.Listen("tcp", settings.Listen)
	if err != nil {
		log.Fatalf("listen on %s: %v", settings.Listen, err)
	}

	srv := &http.Server{
		Handler:           ag.Handler(),
		ReadHeaderTimeout: 30 * time.Second,
		TLSConfig:         tlsCfg,
	}

	addr := ln.Addr().String()
	displayHost := fmt.Sprintf("%s://%s", scheme, addr)
	if strings.HasPrefix(addr, "0.0.0.0:") || strings.HasPrefix(addr, "[::]:") {
		port := strings.TrimPrefix(addr, "0.0.0.0:")
		port = strings.TrimPrefix(port, "[::]:")
		displayHost = fmt.Sprintf("%s://<REMOTE_HOST>:%s", scheme, port)
	}

	defShell, bashPath, bashBundled := ag.ShellInfo()
	fmt.Println("============================================================")
	fmt.Printf("  remkit-agent v%s listening on %s (%s)\n", protocol.Version, addr, scheme)
	if settings.Name != "" {
		fmt.Printf("  Agent Name     : %s\n", settings.Name)
	}
	if cfgExisted {
		fmt.Printf("  Config File    : %s\n", resolvedCfgPath)
	}
	allProjs := ag.AdminProjectList().Projects
	enabledProjs := ag.ProjectList().Projects
	projDisplay := ag.Project()
	defProjName := ag.DefaultProjectName()
	if projDisplay == "" {
		projDisplay = "(none enabled)"
	}
	if defProjName == "" {
		defProjName = "none"
	}
	if len(enabledProjs) < len(allProjs) {
		fmt.Printf("  Project Dir    : %s (default=%s, enabled=%d/%d)\n", projDisplay, defProjName, len(enabledProjs), len(allProjs))
	} else {
		fmt.Printf("  Project Dir    : %s (default=%s, total=%d)\n", projDisplay, defProjName, len(allProjs))
	}
	fmt.Printf("  Sandbox Mode   : %v\n", settings.Sandbox)
	if sc := ag.ScreenCapability(); sc != nil {
		if !sc.Enabled {
			fmt.Printf("  Screen Capture : disabled\n")
		} else if sc.Available {
			fmt.Printf("  Screen Capture : enabled (%s)\n", sc.Backend)
		} else {
			fmt.Printf("  Screen Capture : unavailable (%s)\n", sc.Reason)
		}
	}
	if cc := ag.CUACapability(false); cc != nil {
		if !cc.Enabled {
			fmt.Printf("  Computer Use   : disabled\n")
		} else if cc.Available {
			tag := ""
			if cc.Bundled {
				tag = " (bundled)"
			}
			ver := ""
			if cc.Version != "" {
				ver = " " + cc.Version
			}
			fmt.Printf("  Computer Use   : enabled (%s%s -> %s%s)\n", cc.Provider, ver, cc.Binary, tag)
		} else {
			fmt.Printf("  Computer Use   : unavailable (%s)\n", cc.Reason)
		}
	}
	if bc := ag.BrowserCapability(); bc != nil {
		if !bc.Enabled {
			fmt.Printf("  Browser Bridge : disabled\n")
		} else {
			compatTag := ""
			if bc.CompatBaoCode {
				compatTag = " + BaoCode compat"
			}
			if bc.HostInstalled {
				fmt.Printf("  Browser Bridge : ready (host=%s%s)\n", bc.HostName, compatTag)
			} else {
				fmt.Printf("  Browser Bridge : listening%s (run 'remkit-agent browser install-host' to register host)\n", compatTag)
			}
		}
	}
	if perms := ag.Permissions(); perms.IsRestricted() {
		var parts []string
		if len(perms.DisabledGroups) > 0 {
			parts = append(parts, "disabled_groups="+strings.Join(perms.DisabledGroups, ","))
		}
		if len(perms.DisabledTools) > 0 {
			parts = append(parts, "disabled_tools="+strings.Join(perms.DisabledTools, ","))
		}
		fmt.Printf("  Permissions    : restricted (%s)\n", strings.Join(parts, "; "))
	} else {
		fmt.Printf("  Permissions    : full access (configurable in Web Console)\n")
	}
	if settings.WebUI {
		fmt.Printf("  Web Console    : %s/\n", displayHost)
	}
	fmt.Printf("  MCP Proxy Hub  : %s/mcp (configured servers=%d)\n", displayHost, len(settings.MCPServers))
	if bashPath != "" {
		tag := ""
		if bashBundled {
			tag = " (bundled)"
		}
		fmt.Printf("  Default Shell  : %s -> %s%s\n", defShell, bashPath, tag)
	} else {
		fmt.Printf("  Default Shell  : %s\n", defShell)
	}
	if generatedToken {
		suffix := "(auto-generated)"
		if persistedToken {
			suffix = fmt.Sprintf("(auto-generated & saved to %s)", resolvedCfgPath)
		}
		fmt.Printf("  Auth Token     : %s %s\n", settings.Token, suffix)
	} else {
		fmt.Printf("  Auth Token     : <configured>\n")
	}
	if certFingerprint != "" {
		fmt.Printf("  TLS SHA-256    : %s\n", certFingerprint)
	}
	if isLoopbackListen(addr) {
		fmt.Println("------------------------------------------------------------")
		fmt.Println("  [!] Notice: listening on loopback only (127.0.0.1 / ::1).")
		fmt.Println("      Other machines cannot connect directly.")
		fmt.Println("      For LAN/remote access, restart with: --listen 0.0.0.0:9876 --tls-self-signed")
	}
	fmt.Println("------------------------------------------------------------")
	fmt.Println("  Connect from client:")
	fpFlag := ""
	if certFingerprint != "" {
		fpFlag = fmt.Sprintf(" --tls-fingerprint %s", certFingerprint)
	}
	targetAlias := settings.Name
	if targetAlias == "" {
		targetAlias = "remote"
	}
	fmt.Printf("    remkit config set %s --host %s --token %s%s --default\n", targetAlias, displayHost, settings.Token, fpFlag)
	fmt.Printf("    remkit info\n")
	fmt.Println("============================================================")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		if tlsCfg != nil {
			errCh <- srv.Serve(tls.NewListener(ln, tlsCfg))
		} else {
			errCh <- srv.Serve(ln)
		}
	}()

	select {
	case err := <-errCh:
		if err != nil && err != http.ErrServerClosed {
			log.Fatalf("server error: %v", err)
		}
	case <-ctx.Done():
		log.Println("shutting down remkit-agent...")
		ag.ShutdownAll()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}
}

func isLoopbackListen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// inProcessRoundTripper invokes an http.Handler directly in memory without opening sockets.
type inProcessRoundTripper struct {
	handler http.Handler
}

func (rt inProcessRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := &inProcessResponseWriter{
		header: make(http.Header),
		status: http.StatusOK,
	}
	rt.handler.ServeHTTP(rec, req)
	return &http.Response{
		StatusCode: rec.status,
		Status:     fmt.Sprintf("%d %s", rec.status, http.StatusText(rec.status)),
		Header:     rec.header,
		Body:       io.NopCloser(bytes.NewReader(rec.buf.Bytes())),
		Request:    req,
	}, nil
}

type inProcessResponseWriter struct {
	header http.Header
	buf    bytes.Buffer
	status int
}

func (w *inProcessResponseWriter) Header() http.Header         { return w.header }
func (w *inProcessResponseWriter) WriteHeader(code int)        { w.status = code }
func (w *inProcessResponseWriter) Write(p []byte) (int, error) { return w.buf.Write(p) }

func printAgentUsage() {
	fmt.Fprintf(os.Stderr, `remkit-agent v%s - Remote Development & MCP Forwarding Agent

Usage:
  remkit-agent [flags]                  Start the agent server (foreground)
  remkit-agent init [flags]             Interactive (or --non-interactive) config & port check wizard
  remkit-agent service <action> [flags] Manage background auto-start service (install|uninstall|start|stop|restart|status)
  remkit-agent browser <action> [flags] Manage Chrome/Edge Native Messaging host (install-host|uninstall-host|status)
  remkit-agent version                  Print version and exit

Config File Precedence:
  1. --config <path>
  2. REMKIT_AGENT_CONFIG environment variable
  3. <exe_dir>/agent.json (portable, if present)
  4. ~/.remkit/agent.json (lowest priority fallback)

Flags:
`, protocol.Version)
	flag.PrintDefaults()
}
