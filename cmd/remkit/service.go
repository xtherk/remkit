package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"remkit/internal/config"
	"remkit/internal/svc"
)

func runService(g globalOpts, args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printRemkitServiceHelp()
		return nil
	}

	action := strings.ToLower(strings.TrimSpace(args[0]))
	fs := flag.NewFlagSet("remkit service "+action, flag.ContinueOnError)
	var (
		configPath = fs.String("config", g.configPath, "Path to config.json (precedence: --config > REMKIT_CONFIG > <exe_dir>/config.json > ~/.remkit/config.json)")
		target     = fs.String("target", g.target, "Override target name (persisted into config.json on install)")
		listen     = fs.String("listen", "", "Override HTTP MCP listen IP:port (persisted into config.json on install)")
		name       = fs.String("name", "remkit-mcp", "Service identifier")
		system     = fs.Bool("system", false, "Manage system-level service (requires root/Administrator)")
		asJSON     = fs.Bool("json", g.asJSON, "Output status as JSON")
	)
	fs.Usage = printRemkitServiceHelp
	if err := parseInterspersed(fs, args[1:]); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}

	visited := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { visited[f.Name] = true })

	resolvedCfg, _, err := config.ResolvePath(*configPath)
	if err != nil {
		return err
	}
	if abs, err := filepath.Abs(resolvedCfg); err == nil {
		resolvedCfg = abs
	}

	store, err := config.Load(resolvedCfg)
	if err != nil {
		return err
	}

	effTarget := strings.TrimSpace(*target)
	if effTarget == "" && store.MCP != nil {
		effTarget = strings.TrimSpace(store.MCP.Target)
	}
	if effTarget == "" {
		effTarget = store.Default
	}

	effListen := strings.TrimSpace(*listen)
	if effListen == "" && store.MCP != nil {
		effListen = strings.TrimSpace(store.MCP.Listen)
	}
	if effListen == "" {
		effListen = "127.0.0.1:9877"
	}

	spec, err := buildRemkitServiceSpec(*name, resolvedCfg, effListen, *system)
	if err != nil {
		return err
	}

	switch action {
	case "install":
		if _, err := os.Stat(resolvedCfg); err != nil {
			return fmt.Errorf("config.json not found at %s (run 'remkit init --mode http' first)", resolvedCfg)
		}
		if _, _, err := svc.ValidateListenAddr(effListen); err != nil {
			return err
		}
		// Persist updated mcp settings into config.json so restart/reboot always uses them.
		if store.MCP == nil {
			store.MCP = &config.MCPConfig{}
		}
		needSave := store.MCP.Transport != "http" || store.MCP.Listen != effListen || (visited["target"] && store.MCP.Target != effTarget)
		store.MCP.Transport = "http"
		store.MCP.Listen = effListen
		if effTarget != "" {
			store.MCP.Target = effTarget
		}
		if needSave {
			if err := config.Save(resolvedCfg, store); err != nil {
				return fmt.Errorf("persist mcp settings to %s: %w", resolvedCfg, err)
			}
		}

		curStatus, _ := svc.GetStatus(spec)
		if !curStatus.Running {
			if perr := svc.CheckPortAvailable(effListen); perr != nil {
				if suggested, ok := svc.FindNextAvailablePort(effListen, 50); ok {
					return fmt.Errorf("listen address %s is already in use (%v); pass --listen %s or edit mcp.listen in %s", effListen, perr, suggested, resolvedCfg)
				}
				return fmt.Errorf("listen address %s is already in use (%v); edit mcp.listen in %s", effListen, perr, resolvedCfg)
			}
		}

		st, err := svc.Install(spec)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(st)
		}
		fmt.Printf("[OK] Installed and started HTTP MCP service %q (%s).\n", st.Name, st.Backend)
		printRemkitServiceStatus(st, resolvedCfg, effTarget, effListen)
		return nil

	case "uninstall", "remove", "rm":
		if err := svc.Uninstall(spec); err != nil {
			return err
		}
		if *asJSON {
			return printJSON(map[string]any{
				"name":            spec.Name,
				"uninstalled":     true,
				"config_retained": resolvedCfg,
			})
		}
		fmt.Printf("[OK] Uninstalled HTTP MCP service %q (stopped process and removed auto-start registration).\n", spec.Name)
		fmt.Printf("     Config retained: %s\n", resolvedCfg)
		return nil

	case "start":
		if _, err := os.Stat(resolvedCfg); err != nil {
			return fmt.Errorf("config.json not found at %s (run 'remkit init --mode http' first)", resolvedCfg)
		}
		st, err := svc.Start(spec)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(st)
		}
		fmt.Printf("[OK] Started HTTP MCP service %q.\n", st.Name)
		printRemkitServiceStatus(st, resolvedCfg, effTarget, effListen)
		return nil

	case "stop":
		if err := svc.Stop(spec); err != nil {
			return err
		}
		if *asJSON {
			return printJSON(map[string]any{"name": spec.Name, "stopped": true})
		}
		fmt.Printf("[OK] Stopped HTTP MCP service %q.\n", spec.Name)
		return nil

	case "restart":
		st, err := svc.Restart(spec)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(st)
		}
		fmt.Printf("[OK] Restarted HTTP MCP service %q.\n", st.Name)
		printRemkitServiceStatus(st, resolvedCfg, effTarget, effListen)
		return nil

	case "status":
		st, err := svc.GetStatus(spec)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(st)
		}
		printRemkitServiceStatus(st, resolvedCfg, effTarget, effListen)
		if !st.Running {
			os.Exit(1)
		}
		return nil

	default:
		printRemkitServiceHelp()
		return fmt.Errorf("unknown service action %q (expected install|uninstall|start|stop|restart|status)", action)
	}
}

func buildRemkitServiceSpec(name, configPath, listenAddr string, system bool) (svc.Spec, error) {
	exe, err := os.Executable()
	if err != nil {
		return svc.Spec{}, fmt.Errorf("resolve executable: %w", err)
	}
	if abs, err := filepath.Abs(exe); err == nil {
		exe = abs
	}
	workDir := filepath.Dir(configPath)
	if workDir == "" || workDir == "." {
		workDir = filepath.Dir(exe)
	}
	return svc.Spec{
		Name:        name,
		Description: "remkit HTTP MCP server",
		ExePath:     exe,
		// Pass --config and --transport http; listen IP/port and target are read from config.json
		// so editing config.json + 'remkit service restart' applies changes without reinstalling.
		Args:       []string{"mcp", "--config", configPath, "--transport", "http"},
		ConfigPath: configPath,
		WorkDir:    workDir,
		LogDir:     filepath.Join(workDir, "logs"),
		System:     system,
		HealthCheck: func() (bool, string) {
			return svc.ProbeMCPEndpoint(listenAddr)
		},
	}, nil
}

func printRemkitServiceStatus(st svc.Status, configPath, target, listenAddr string) {
	state := "STOPPED"
	if st.Running {
		if st.Healthy {
			state = "RUNNING (healthy)"
		} else {
			state = "RUNNING (health check pending/unresponsive)"
		}
	}
	fmt.Printf("  Status    : %s\n", state)
	fmt.Printf("  Service   : %s (%s, installed=%v)\n", st.Name, st.Backend, st.Installed)
	if st.PID > 0 {
		fmt.Printf("  PID       : %d\n", st.PID)
	}
	fmt.Printf("  Config    : %s\n", configPath)
	if target != "" {
		fmt.Printf("  Target    : %s\n", target)
	}
	fmt.Printf("  MCP URL   : http://%s/mcp (listen=%s)\n", svc.ProbeAddress(listenAddr), listenAddr)
	if st.UnitPath != "" {
		fmt.Printf("  Unit/Task : %s\n", st.UnitPath)
	}
	fmt.Printf("  Logs      : %s | %s\n", st.LogOutPath, st.LogErrPath)
}

func printRemkitServiceHelp() {
	fmt.Fprint(os.Stderr, `Usage:
  remkit service <action> [flags]

Manage the local HTTP MCP server ('remkit mcp --transport http') as a background auto-start
service across Windows, Linux, and macOS (replaces platform-specific start/stop scripts).

Important:
  - This command is ONLY for HTTP MCP mode ('--transport http').
  - stdio mode ('remkit mcp') is spawned on demand by Codex/Claude Code and needs NO service.
  - Listen IP/port and target are persisted in config.json ('mcp.listen', 'mcp.target'); edit
    config.json and run 'remkit service restart' to change ports without reinstalling.

Actions:
  install     Register auto-start service and start HTTP MCP server in the background
  uninstall   Stop HTTP MCP server and completely remove auto-start registration (keeps config.json)
  start       Start the HTTP MCP service in the background
  stop        Stop the running HTTP MCP service
  restart     Restart the HTTP MCP service (reloads config.json)
  status      Show installation, PID, health, MCP URL, and log paths

Flags:
  --config PATH   Path to config.json (default: --config > REMKIT_CONFIG > <exe_dir>/config.json > ~/.remkit/config.json)
  --target NAME   Target alias (persisted to config.json on install)
  --listen ADDR   HTTP MCP listen IP:port (persisted to config.json on install, default 127.0.0.1:9877)
  --name NAME     Service name (default: remkit-mcp; use distinct names for multiple instances)
  --system        Use system-level service (requires root/Administrator)
  --json          Output status as JSON
`)
}
