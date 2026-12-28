package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"remkit/internal/client"
	"remkit/internal/config"
	"remkit/internal/protocol"
	"remkit/internal/svc"
)

func runInit(g globalOpts, args []string) error {
	fs := flag.NewFlagSet("remkit init", flag.ContinueOnError)
	var (
		configPath     = fs.String("config", g.configPath, "Explicit path to write config.json")
		portable       = fs.Bool("portable", false, "Save config.json next to the remkit executable")
		targetName     = fs.String("target", g.target, "Target alias name (e.g. win-dev, remote)")
		host           = fs.String("host", g.host, "Remote remkit-agent URL (e.g. http://192.168.1.20:9876)")
		token          = fs.String("token", g.token, "Remote remkit-agent Bearer token")
		description    = fs.String("description", "", "Optional target description")
		tlsFingerprint = fs.String("tls-fingerprint", g.tlsFingerprint, "Optional SHA-256 fingerprint for self-signed HTTPS")
		insecure       = fs.Bool("insecure", g.insecure, "Skip TLS certificate verification")
		mode           = fs.String("mode", "", "MCP integration mode: stdio (recommended, no port/service), http (local HTTP MCP daemon), or direct (connect AI directly to remkit-agent /mcp)")
		listen         = fs.String("listen", "", "Local HTTP MCP listen IP:port when --mode http (default 127.0.0.1:9877)")
		serveListen    = fs.String("serve-listen", "", "Local gateway listen IP:port persisted under serve.listen (default 127.0.0.1:9878)")
		installService = fs.Bool("install-service", false, "Install and start HTTP MCP auto-start service (only for --mode http)")
		systemService  = fs.Bool("system", false, "Register system-level service (requires root/Administrator)")
		serviceName    = fs.String("service-name", "remkit-mcp", "Service name when installing HTTP MCP service")
		nonInteractive = fs.Bool("non-interactive", false, "Run without interactive prompts (for scripts and AI agents)")
		skipPortCheck  = fs.Bool("skip-port-check", false, "Skip local TCP port occupancy check")
		skipPing       = fs.Bool("skip-ping", false, "Skip remote connectivity ping test")
	)
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, `Usage:
  remkit init [flags]

Interactive (or --non-interactive) setup wizard that configures config.json (remote target,
persistent MCP transport/listen IP:port, and serve listen IP:port), checks local port
availability for HTTP MCP mode, tests connectivity, prints ready-to-use AI client configs,
and optionally installs an auto-start service for HTTP MCP mode.

Note:
  - stdio mode (default, recommended for Codex/Claude Code) needs NO port and NO service.
  - http mode runs 'remkit mcp --transport http' and supports 'remkit service install|uninstall'.

Config file precedence when running remkit:
  1. --config <path>
  2. REMKIT_CONFIG env var
  3. <exe_dir>/config.json (portable, recommended)
  4. ~/.remkit/config.json (user-level fallback)

Flags:
`)
		fs.PrintDefaults()
	}
	if err := parseInterspersed(fs, args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}

	visited := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { visited[f.Name] = true })

	p := svc.NewPrompter(os.Stdin, os.Stdout)
	portablePath, _ := config.PortablePath()
	homePath, _ := config.DefaultPath()
	exePath, _ := os.Executable()
	if abs, err := filepath.Abs(exePath); err == nil {
		exePath = abs
	}

	// 1. Resolve target config.json path.
	targetCfgPath := strings.TrimSpace(*configPath)
	if targetCfgPath == "" && *portable {
		targetCfgPath = portablePath
	}
	if targetCfgPath == "" {
		if *nonInteractive {
			resolved, _, err := config.ResolvePath("")
			if err != nil {
				return err
			}
			targetCfgPath = resolved
		} else {
			fmt.Println("============================================================")
			fmt.Printf("  remkit v%s — Interactive Setup Wizard\n", protocol.Version)
			fmt.Println("============================================================")
			fmt.Println("Config search priority: --config > REMKIT_CONFIG > <exe_dir>/config.json > ~/.remkit/config.json")
			fmt.Println()
			choice := p.Choice("Where should config.json be saved?", []svc.ChoiceOption{
				{Value: "portable", Label: fmt.Sprintf("Next to executable (portable, higher priority): %s", portablePath)},
				{Value: "home", Label: fmt.Sprintf("User home directory (fallback): %s", homePath)},
				{Value: "custom", Label: "Custom path (e.g. project directory on a shared SSH server)"},
			}, 0)
			switch choice {
			case "portable":
				targetCfgPath = portablePath
			case "home":
				targetCfgPath = homePath
			default:
				cwd, _ := os.Getwd()
				targetCfgPath = p.RequiredString("Config file path", filepath.Join(cwd, "config.json"))
			}
		}
	}
	if abs, err := filepath.Abs(targetCfgPath); err == nil {
		targetCfgPath = abs
	}

	store, err := config.Load(targetCfgPath)
	if err != nil {
		return err
	}

	defTarget := strings.TrimSpace(*targetName)
	if defTarget == "" {
		if store.Default != "" {
			defTarget = store.Default
		} else {
			defTarget = "remote"
		}
	}
	existingTarget := store.Targets[defTarget]

	defHost := strings.TrimSpace(*host)
	if defHost == "" {
		defHost = existingTarget.Host
	}
	defToken := strings.TrimSpace(*token)
	if defToken == "" {
		defToken = existingTarget.Token
	}
	defDesc := strings.TrimSpace(*description)
	if defDesc == "" {
		defDesc = existingTarget.Description
	}
	defFP := strings.TrimSpace(*tlsFingerprint)
	if defFP == "" {
		defFP = existingTarget.TLSFingerprint
	}
	defInsecure := *insecure || (!visited["insecure"] && existingTarget.Insecure)

	defMode := strings.ToLower(strings.TrimSpace(*mode))
	if defMode == "" {
		if store.MCP != nil && strings.EqualFold(store.MCP.Transport, "http") {
			defMode = "http"
		} else {
			defMode = "stdio"
		}
	}
	defListen := strings.TrimSpace(*listen)
	if defListen == "" {
		if store.MCP != nil && strings.TrimSpace(store.MCP.Listen) != "" {
			defListen = store.MCP.Listen
		} else {
			defListen = "127.0.0.1:9877"
		}
	}
	defServeListen := strings.TrimSpace(*serveListen)
	if defServeListen == "" {
		if store.Serve != nil && strings.TrimSpace(store.Serve.Listen) != "" {
			defServeListen = store.Serve.Listen
		} else {
			defServeListen = "127.0.0.1:9878"
		}
	}

	finalTarget := defTarget
	finalHost := defHost
	finalToken := defToken
	finalDesc := defDesc
	finalFP := defFP
	finalInsecure := defInsecure
	finalMode := defMode
	finalListen := defListen
	finalServeListen := defServeListen
	doInstallSvc := *installService
	useSystemSvc := *systemService
	svcName := strings.TrimSpace(*serviceName)
	if svcName == "" {
		svcName = "remkit-mcp"
	}

	if *nonInteractive {
		if finalHost == "" {
			return fmt.Errorf("--host is required in --non-interactive mode")
		}
		if finalToken == "" {
			return fmt.Errorf("--token is required in --non-interactive mode")
		}
		finalHost = normalizeAgentURL(finalHost)
		if finalMode != "stdio" && finalMode != "http" && finalMode != "direct" {
			return fmt.Errorf("invalid --mode %q (expected stdio, http, or direct)", finalMode)
		}
		if finalMode == "http" {
			if _, _, err := svc.ValidateListenAddr(finalListen); err != nil {
				return err
			}
			if !*skipPortCheck {
				if err := svc.CheckPortAvailable(finalListen); err != nil {
					if suggested, ok := svc.FindNextAvailablePort(finalListen, 50); ok {
						return fmt.Errorf("listen address %s is already in use (%v); pick another port (suggested available: %s) or pass --skip-port-check", finalListen, err, suggested)
					}
					return fmt.Errorf("listen address %s is already in use (%v); pick another port or pass --skip-port-check", finalListen, err)
				}
			}
		} else if doInstallSvc {
			return fmt.Errorf("--install-service is only valid for --mode http (stdio and direct modes do not need a local service)")
		}
	} else {
		finalTarget = p.RequiredString("Target alias name", defTarget)
		if t, ok := store.Targets[finalTarget]; ok && finalTarget != defTarget {
			if defHost == "" {
				defHost = t.Host
			}
			if defToken == "" {
				defToken = t.Token
			}
			if defDesc == "" {
				defDesc = t.Description
			}
			if defFP == "" {
				defFP = t.TLSFingerprint
			}
		}
		finalHost = normalizeAgentURL(p.RequiredString("Remote remkit-agent URL (e.g. http://192.168.1.20:9876)", defHost))
		finalToken = p.RequiredString("Remote remkit-agent Bearer token", defToken)
		finalDesc = p.String("Target description (optional)", defDesc)

		if strings.HasPrefix(strings.ToLower(finalHost), "https://") && finalFP == "" && !finalInsecure {
			if p.YesNo("HTTPS detected — auto-fetch self-signed TLS certificate SHA-256 fingerprint?", true) {
				if fp, ferr := svc.FetchTLSFingerprint(finalHost); ferr == nil {
					finalFP = fp
					fmt.Printf("  [OK] Fetched TLS SHA-256: %s\n", fp)
				} else {
					fmt.Printf("  [WARN] Could not fetch TLS fingerprint: %v\n", ferr)
					finalFP = p.String("TLS SHA-256 fingerprint (leave empty if using a trusted CA cert)", "")
				}
			}
		}

		fmt.Println()
		defaultModeIdx := 0
		if finalMode == "http" {
			defaultModeIdx = 1
		} else if finalMode == "direct" {
			defaultModeIdx = 2
		}
		finalMode = p.Choice("Choose MCP integration mode:", []svc.ChoiceOption{
			{Value: "stdio", Label: "stdio (Recommended — 0 ports, per-session process isolation, NO background service needed)"},
			{Value: "http", Label: "http  (Local HTTP MCP daemon 'remkit mcp --transport http', optional auto-start service)"},
			{Value: "direct", Label: "direct (Connect AI client directly to remote remkit-agent /mcp — 0 local process)"},
		}, defaultModeIdx)

		if finalMode == "http" {
			finalListen = p.ListenAddr("Local HTTP MCP listen IP:Port", defListen, !*skipPortCheck)
			if !visited["install-service"] {
				doInstallSvc = p.YesNo("Install and start HTTP MCP as an auto-start background service now?", false)
			}
		} else {
			doInstallSvc = false
		}
	}

	// Optional connectivity test.
	if !*skipPing {
		cli, cerr := client.New(client.Options{
			Host:           finalHost,
			Token:          finalToken,
			Insecure:       finalInsecure,
			TLSFingerprint: finalFP,
		})
		if cerr == nil {
			pingCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			res, perr := cli.Ping(pingCtx)
			cancel()
			if perr == nil {
				fmt.Printf("[OK] Connected to remote agent (version=%s).\n", res.Version)
			} else {
				fmt.Printf("[WARN] Ping to %s failed: %v (config will still be saved).\n", finalHost, perr)
			}
		}
	}

	// Persist everything to config.json.
	store.Targets[finalTarget] = config.Target{
		Host:           finalHost,
		Token:          finalToken,
		Description:    finalDesc,
		Insecure:       finalInsecure,
		TLSFingerprint: finalFP,
	}
	store.Default = finalTarget
	mcpTransport := "stdio"
	if finalMode == "http" {
		mcpTransport = "http"
	}
	store.MCP = &config.MCPConfig{
		Transport: mcpTransport,
		Listen:    finalListen,
		Target:    finalTarget,
	}
	store.Serve = &config.ServeConfig{
		Listen: finalServeListen,
		Target: finalTarget,
	}

	if err := config.Save(targetCfgPath, store); err != nil {
		return fmt.Errorf("save config %s: %w", targetCfgPath, err)
	}

	fmt.Println()
	fmt.Println("============================================================")
	fmt.Printf("  Saved client config: %s\n", targetCfgPath)
	fmt.Println("============================================================")

	if finalMode == "http" && doInstallSvc {
		spec, err := buildRemkitServiceSpec(svcName, targetCfgPath, finalListen, useSystemSvc)
		if err != nil {
			return err
		}
		st, err := svc.Install(spec)
		if err != nil {
			return fmt.Errorf("install service: %w", err)
		}
		printRemkitServiceStatus(st, targetCfgPath, finalTarget, finalListen)
	}

	fmt.Printf("  Default Target : %s -> %s\n", finalTarget, finalHost)
	fmt.Printf("  MCP Mode       : %s", finalMode)
	if finalMode == "http" {
		fmt.Printf(" (listen=%s persisted in config.json)\n", finalListen)
	} else {
		fmt.Println(" (no background service or port required)")
	}
	fmt.Println("------------------------------------------------------------")
	fmt.Println("  Verify connectivity:")
	fmt.Printf("    remkit --config \"%s\" ping\n", targetCfgPath)
	fmt.Printf("    remkit --config \"%s\" info\n", targetCfgPath)
	fmt.Println("------------------------------------------------------------")

	switch finalMode {
	case "stdio":
		fmt.Println("  Codex (.codex/config.toml):")
		fmt.Println("    [mcp_servers.remkit]")
		fmt.Printf("    command = %q\n", exePath)
		fmt.Printf("    args = [\"mcp\", \"--config\", %q, \"--target\", %q, \"--transport\", \"stdio\"]\n", targetCfgPath, finalTarget)
		fmt.Println()
		fmt.Println("  Claude Code / Cursor / Antigravity MCP JSON:")
		fmt.Printf(`    {"mcpServers":{"remkit":{"command":%q,"args":["mcp","--config",%q,"--target",%q,"--transport","stdio"]}}}`, exePath, targetCfgPath, finalTarget)
		fmt.Println()
	case "http":
		mcpURL := fmt.Sprintf("http://%s/mcp", svc.ProbeAddress(finalListen))
		fmt.Println("  Codex (.codex/config.toml):")
		fmt.Println("    [mcp_servers.remkit]")
		fmt.Printf("    url = %q\n", mcpURL)
		fmt.Println()
		fmt.Println("  Claude Code / Cursor / Antigravity MCP JSON:")
		fmt.Printf(`    {"mcpServers":{"remkit":{"type":"http","url":%q}}}`, mcpURL)
		fmt.Println()
		fmt.Println("------------------------------------------------------------")
		if !doInstallSvc {
			fmt.Println("  Run HTTP MCP in foreground:")
			fmt.Printf("    remkit mcp --config \"%s\" --transport http\n", targetCfgPath)
			fmt.Println("  Or install as auto-start background service:")
			fmt.Printf("    remkit service install --config \"%s\" --name %s\n", targetCfgPath, svcName)
		} else {
			fmt.Println("  Manage HTTP MCP service:")
			fmt.Printf("    remkit service status    --name %s --config \"%s\"\n", svcName, targetCfgPath)
			fmt.Printf("    remkit service restart   --name %s --config \"%s\"\n", svcName, targetCfgPath)
			fmt.Printf("    remkit service stop      --name %s --config \"%s\"\n", svcName, targetCfgPath)
			fmt.Printf("    remkit service uninstall --name %s --config \"%s\"\n", svcName, targetCfgPath)
		}
	case "direct":
		directURL := strings.TrimRight(finalHost, "/") + "/mcp"
		fmt.Println("  Codex (.codex/config.toml — direct to remkit-agent):")
		fmt.Println("    [mcp_servers.remkit]")
		fmt.Printf("    url = %q\n", directURL)
		fmt.Printf("    http_headers = { Authorization = \"Bearer %s\" }\n", finalToken)
		fmt.Println()
		fmt.Println("  Claude Code / Cursor / Antigravity MCP JSON:")
		fmt.Printf(`    {"mcpServers":{"remkit":{"type":"http","url":%q,"headers":{"Authorization":"Bearer %s"}}}}`, directURL, finalToken)
		fmt.Println()
	}
	fmt.Println("============================================================")
	return nil
}

func normalizeAgentURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.HasPrefix(s, "http://") && !strings.HasPrefix(s, "https://") {
		s = "http://" + s
	}
	return strings.TrimRight(s, "/")
}
