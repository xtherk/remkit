package main

import (
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"remkit/internal/agent"
	"remkit/internal/protocol"
	"remkit/internal/security"
	"remkit/internal/svc"
)

func runAgentInit(args []string) error {
	fs := flag.NewFlagSet("remkit-agent init", flag.ContinueOnError)
	var (
		configPath     = fs.String("config", "", "Explicit path to write agent.json")
		portable       = fs.Bool("portable", false, "Save agent.json next to the remkit-agent executable")
		name           = fs.String("name", "", "Friendly machine name (defaults to hostname)")
		description    = fs.String("description", "", "Short machine description")
		listen         = fs.String("listen", "", "Listen address host:port (e.g. 0.0.0.0:9876 or 127.0.0.1:9876)")
		project        = fs.String("project", "", "Default project directory path")
		sandbox        = fs.Bool("sandbox", false, "Restrict file/command access inside project directory")
		token          = fs.String("token", "", "Bearer auth token (auto-generated if empty)")
		webUI          = fs.Bool("web", true, "Enable embedded Web management console")
		screen         = fs.Bool("screen", true, "Enable screen and window capture")
		cua            = fs.Bool("cua", true, "Enable open-computer-use (ocu) desktop automation when installed")
		cuaBin         = fs.String("cua-bin", "", "Optional explicit path to open-computer-use / ocu binary")
		tlsSelfSigned  = fs.Bool("tls-self-signed", false, "Enable HTTPS with an auto-generated self-signed TLS certificate")
		tlsHosts       = fs.String("tls-hosts", "", "Comma-separated extra IPs/hostnames for self-signed TLS cert")
		installService = fs.Bool("install-service", false, "Register and start remkit-agent as an auto-start background service")
		systemService  = fs.Bool("system", false, "Register as a system-level service (requires root/Administrator)")
		serviceName    = fs.String("service-name", "remkit-agent", "Service name when installing auto-start service")
		nonInteractive = fs.Bool("non-interactive", false, "Run without interactive prompts (for scripts and AI agents)")
		skipPortCheck  = fs.Bool("skip-port-check", false, "Skip local TCP port occupancy check")
	)
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, `Usage:
  remkit-agent init [flags]

Interactive (or --non-interactive) setup wizard that configures agent.json (including
persistent listen IP/port, default project, auth token, TLS, and capabilities), checks
whether the chosen port is free, and optionally installs an auto-start background service.

Config file precedence when running remkit-agent:
  1. --config <path>
  2. REMKIT_AGENT_CONFIG env var
  3. <exe_dir>/agent.json (portable, recommended)
  4. ~/.remkit/agent.json (user-level fallback)

Flags:
`)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}

	visited := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { visited[f.Name] = true })

	p := svc.NewPrompter(os.Stdin, os.Stdout)
	hostname, _ := os.Hostname()
	cwd, _ := os.Getwd()
	portablePath, _ := agent.PortableAgentConfigPath()
	homePath, _ := agent.DefaultAgentConfigPath()

	// 1. Resolve target agent.json path.
	targetCfgPath := strings.TrimSpace(*configPath)
	if targetCfgPath == "" && *portable {
		targetCfgPath = portablePath
	}
	if targetCfgPath == "" {
		if *nonInteractive {
			resolved, _, err := agent.ResolveAgentConfigPath("")
			if err != nil {
				return err
			}
			targetCfgPath = resolved
		} else {
			fmt.Println("============================================================")
			fmt.Printf("  remkit-agent v%s — Interactive Setup Wizard\n", protocol.Version)
			fmt.Println("============================================================")
			fmt.Println("Config search priority: --config > env > <exe_dir>/agent.json > ~/.remkit/agent.json")
			fmt.Println()
			choice := p.Choice("Where should agent.json be saved?", []svc.ChoiceOption{
				{Value: "portable", Label: fmt.Sprintf("Next to executable (portable, higher priority): %s", portablePath)},
				{Value: "home", Label: fmt.Sprintf("User home directory (fallback): %s", homePath)},
				{Value: "custom", Label: "Custom path"},
			}, 0)
			switch choice {
			case "portable":
				targetCfgPath = portablePath
			case "home":
				targetCfgPath = homePath
			default:
				targetCfgPath = p.RequiredString("Config file path", portablePath)
			}
		}
	}
	if abs, err := filepath.Abs(targetCfgPath); err == nil {
		targetCfgPath = abs
	}

	// Load existing config if present so we preserve projects, permissions, MCP servers, token, etc.
	existingCfg, existed, err := agent.LoadFileConfig(targetCfgPath, false)
	if err != nil {
		return fmt.Errorf("load existing config %s: %w", targetCfgPath, err)
	}
	if existed && !*nonInteractive {
		fmt.Printf("\n[INFO] Existing config found at %s (existing values are pre-filled as defaults).\n\n", targetCfgPath)
	}

	// Compute defaults merging existing config + flags.
	defName := existingCfg.Name
	if defName == "" {
		defName = hostname
	}
	if visited["name"] {
		defName = strings.TrimSpace(*name)
	}

	defDesc := existingCfg.Description
	if visited["description"] {
		defDesc = strings.TrimSpace(*description)
	}

	defListen := existingCfg.Listen
	if defListen == "" {
		defListen = "0.0.0.0:9876"
	}
	if visited["listen"] {
		defListen = strings.TrimSpace(*listen)
	}

	defProject := existingCfg.Project
	if defProject == "" {
		defProject = cwd
	}
	if visited["project"] {
		defProject = strings.TrimSpace(*project)
	}

	defSandbox := false
	if existingCfg.Sandbox != nil {
		defSandbox = *existingCfg.Sandbox
	}
	if visited["sandbox"] {
		defSandbox = *sandbox
	}

	defWeb := true
	if existingCfg.WebUI != nil {
		defWeb = *existingCfg.WebUI
	}
	if visited["web"] {
		defWeb = *webUI
	}

	defScreen := true
	if existingCfg.Screen != nil {
		defScreen = *existingCfg.Screen
	}
	if visited["screen"] {
		defScreen = *screen
	}

	defCUA := true
	if existingCfg.CUA != nil {
		defCUA = *existingCfg.CUA
	}
	if visited["cua"] {
		defCUA = *cua
	}

	defTLS := false
	if existingCfg.TLSSelfSigned != nil {
		defTLS = *existingCfg.TLSSelfSigned
	}
	if visited["tls-self-signed"] {
		defTLS = *tlsSelfSigned
	}

	finalName := defName
	finalDesc := defDesc
	finalListen := defListen
	finalProject := defProject
	finalSandbox := defSandbox
	finalToken := existingCfg.Token
	if visited["token"] {
		finalToken = strings.TrimSpace(*token)
	}
	finalWeb := defWeb
	finalScreen := defScreen
	finalCUA := defCUA
	finalCUABin := existingCfg.CUABin
	if visited["cua-bin"] {
		finalCUABin = strings.TrimSpace(*cuaBin)
	}
	finalTLS := defTLS
	finalTLSHosts := existingCfg.TLSHosts
	if visited["tls-hosts"] {
		finalTLSHosts = splitCSV(*tlsHosts)
	}
	doInstallSvc := *installService
	useSystemSvc := *systemService
	svcName := strings.TrimSpace(*serviceName)
	if svcName == "" {
		svcName = "remkit-agent"
	}

	if *nonInteractive {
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
	} else {
		finalName = p.RequiredString("Agent name", defName)
		finalDesc = p.String("Description (optional)", defDesc)
		finalListen = p.ListenAddr("Listen IP:Port (use 0.0.0.0:<port> for LAN, 127.0.0.1:<port> for local only)", defListen, !*skipPortCheck)

		for {
			projInput := p.RequiredString("Default project directory", finalProject)
			if abs, err := filepath.Abs(projInput); err == nil {
				projInput = abs
			}
			info, statErr := os.Stat(projInput)
			if statErr != nil || !info.IsDir() {
				fmt.Fprintf(os.Stdout, "  [!] Directory does not exist: %s\n", projInput)
				if p.YesNo("Create this directory?", true) {
					if mkErr := os.MkdirAll(projInput, 0o755); mkErr != nil {
						fmt.Fprintf(os.Stdout, "  [!] Failed to create directory: %v\n", mkErr)
						continue
					}
					finalProject = projInput
					break
				}
				continue
			}
			finalProject = projInput
			break
		}

		finalSandbox = p.YesNo("Enable sandbox mode (restrict file/command access inside project dir)?", defSandbox)

		if finalToken != "" {
			if p.YesNo("Keep existing auth token?", true) {
				// keep finalToken
			} else {
				custom := p.String("New auth token (leave empty to auto-generate)", "")
				finalToken = strings.TrimSpace(custom)
			}
		} else {
			custom := p.String("Auth token (leave empty to auto-generate)", "")
			finalToken = strings.TrimSpace(custom)
		}

		finalTLS = p.YesNo("Enable self-signed HTTPS (TLS)?", defTLS)
		finalWeb = p.YesNo("Enable Web management console at / ?", defWeb)
		finalScreen = p.YesNo("Enable screen/window capture?", defScreen)
		finalCUA = p.YesNo("Enable desktop automation (open-computer-use when installed)?", defCUA)
		if !visited["install-service"] {
			doInstallSvc = p.YesNo("Install and start remkit-agent as an auto-start background service now?", false)
			if doInstallSvc && runtime.GOOS == "windows" {
				fmt.Println("  [INFO] Using current-user login task by default so Screen Capture & CUA work in the desktop session.")
			}
		}
	}

	if abs, err := filepath.Abs(finalProject); err == nil {
		finalProject = abs
	}
	if _, err := os.Stat(finalProject); err != nil {
		return fmt.Errorf("default project directory %q does not exist: %w", finalProject, err)
	}

	if finalToken == "" {
		gen, err := security.GenerateToken()
		if err != nil {
			return err
		}
		finalToken = gen
	}

	// Build updated FileConfig preserving existing extra projects, permissions, MCP servers, etc.
	outCfg := *existingCfg
	outCfg.Name = finalName
	outCfg.Description = finalDesc
	outCfg.Listen = finalListen
	outCfg.Project = finalProject
	outCfg.Sandbox = agent.BoolPtr(finalSandbox)
	outCfg.Token = finalToken
	outCfg.WebUI = agent.BoolPtr(finalWeb)
	outCfg.Screen = agent.BoolPtr(finalScreen)
	outCfg.CUA = agent.BoolPtr(finalCUA)
	outCfg.CUABin = finalCUABin
	outCfg.TLSSelfSigned = agent.BoolPtr(finalTLS)
	outCfg.TLSHosts = finalTLSHosts

	if len(outCfg.Projects) == 0 {
		outCfg.DefaultProject = "default"
		outCfg.Projects = []protocol.ProjectConfig{
			{
				Name:        "default",
				Path:        finalProject,
				Sandbox:     finalSandbox,
				Description: "Default project",
			},
		}
	} else {
		defProjName := outCfg.DefaultProject
		if defProjName == "" {
			defProjName = outCfg.Projects[0].Name
			outCfg.DefaultProject = defProjName
		}
		updatedDef := false
		for i := range outCfg.Projects {
			if outCfg.Projects[i].Name == defProjName {
				outCfg.Projects[i].Path = finalProject
				outCfg.Projects[i].Sandbox = finalSandbox
				updatedDef = true
				break
			}
		}
		if !updatedDef {
			outCfg.Projects = append([]protocol.ProjectConfig{{
				Name:        defProjName,
				Path:        finalProject,
				Sandbox:     finalSandbox,
				Description: "Default project",
			}}, outCfg.Projects...)
		}
	}

	if err := agent.SaveFileConfig(targetCfgPath, &outCfg); err != nil {
		return fmt.Errorf("save agent config %s: %w", targetCfgPath, err)
	}

	fmt.Println()
	fmt.Println("============================================================")
	fmt.Printf("  Saved agent config: %s\n", targetCfgPath)
	fmt.Println("============================================================")

	if doInstallSvc {
		spec, err := buildAgentServiceSpec(svcName, targetCfgPath, useSystemSvc)
		if err != nil {
			return err
		}
		st, err := svc.Install(spec)
		if err != nil {
			return fmt.Errorf("install service: %w", err)
		}
		printAgentServiceStatus(st, &outCfg, targetCfgPath)
	}

	scheme := "http"
	if finalTLS || strings.TrimSpace(outCfg.TLSCert) != "" {
		scheme = "https"
	}
	displayHost := formatAgentDisplayURL(scheme, finalListen)
	localURL := fmt.Sprintf("%s://%s", scheme, svc.ProbeAddress(finalListen))

	fmt.Printf("  Agent Name     : %s\n", finalName)
	fmt.Printf("  Listen         : %s (persisted in agent.json)\n", finalListen)
	fmt.Printf("  Default Project: %s (sandbox=%v)\n", finalProject, finalSandbox)
	fmt.Printf("  Auth Token     : %s\n", finalToken)
	if finalWeb {
		fmt.Printf("  Web Console    : %s/\n", localURL)
	}
	fmt.Printf("  MCP Proxy Hub  : %s/mcp\n", displayHost)
	fmt.Println("------------------------------------------------------------")
	if !doInstallSvc {
		fmt.Println("  Start agent manually:")
		fmt.Printf("    remkit-agent --config \"%s\"\n", targetCfgPath)
		fmt.Println("  Or install as auto-start background service:")
		fmt.Printf("    remkit-agent service install --config \"%s\"\n", targetCfgPath)
	} else {
		fmt.Println("  Manage background service:")
		fmt.Printf("    remkit-agent service status  --name %s --config \"%s\"\n", svcName, targetCfgPath)
		fmt.Printf("    remkit-agent service restart --name %s --config \"%s\"\n", svcName, targetCfgPath)
		fmt.Printf("    remkit-agent service stop    --name %s --config \"%s\"\n", svcName, targetCfgPath)
		fmt.Printf("    remkit-agent service uninstall --name %s --config \"%s\"\n", svcName, targetCfgPath)
	}
	fmt.Println("------------------------------------------------------------")
	fmt.Println("  Connect from a client machine:")
	fmt.Printf("    remkit init --target %s --host %s --token %s\n", safeTargetSlug(finalName), displayHost, finalToken)
	if !finalTLS {
		fmt.Println("  Or connect Codex directly to remkit-agent MCP (0 client process):")
		fmt.Println("    [mcp_servers.remkit]")
		fmt.Printf("    url = \"%s/mcp\"\n", displayHost)
		fmt.Printf("    http_headers = { Authorization = \"Bearer %s\" }\n", finalToken)
	}
	fmt.Println("============================================================")
	return nil
}

func formatAgentDisplayURL(scheme, listenAddr string) string {
	host, port, err := svc.ValidateListenAddr(listenAddr)
	if err != nil {
		return fmt.Sprintf("%s://%s", scheme, listenAddr)
	}
	switch strings.ToLower(strings.TrimSpace(host)) {
	case "", "0.0.0.0", "::", "*":
		if lanIP := detectPrimaryLANIP(); lanIP != "" {
			return fmt.Sprintf("%s://%s", scheme, net.JoinHostPort(lanIP, fmt.Sprintf("%d", port)))
		}
		return fmt.Sprintf("%s://<AGENT_IP>:%d", scheme, port)
	default:
		return fmt.Sprintf("%s://%s", scheme, net.JoinHostPort(host, fmt.Sprintf("%d", port)))
	}
}

func detectPrimaryLANIP() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok || ipNet.IP == nil || ipNet.IP.IsLoopback() {
				continue
			}
			if ip4 := ipNet.IP.To4(); ip4 != nil && !ip4.IsLinkLocalUnicast() {
				return ip4.String()
			}
		}
	}
	return ""
}

func splitCSV(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if s := strings.TrimSpace(part); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func safeTargetSlug(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-_")
	if out == "" {
		return "remote"
	}
	return out
}
