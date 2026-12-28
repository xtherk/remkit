package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"remkit/internal/agent"
	"remkit/internal/svc"
)

func runAgentService(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printAgentServiceHelp()
		return nil
	}

	action := strings.ToLower(strings.TrimSpace(args[0]))
	fs := flag.NewFlagSet("remkit-agent service "+action, flag.ContinueOnError)
	var (
		configPath = fs.String("config", "", "Path to agent.json (defaults to precedence: --config > env > <exe_dir>/agent.json > ~/.remkit/agent.json)")
		name       = fs.String("name", "remkit-agent", "Service identifier")
		system     = fs.Bool("system", false, "Manage system-level service (requires root/Administrator)")
		asJSON     = fs.Bool("json", false, "Output status as JSON")
	)
	fs.Usage = printAgentServiceHelp
	if err := fs.Parse(args[1:]); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}

	resolvedCfg, _, err := agent.ResolveAgentConfigPath(*configPath)
	if err != nil {
		return err
	}
	if abs, err := filepath.Abs(resolvedCfg); err == nil {
		resolvedCfg = abs
	}

	spec, err := buildAgentServiceSpec(*name, resolvedCfg, *system)
	if err != nil {
		return err
	}

	switch action {
	case "install":
		if _, err := os.Stat(resolvedCfg); err != nil {
			return fmt.Errorf("agent config not found at %s (run 'remkit-agent init' first)", resolvedCfg)
		}
		fc, _, err := agent.LoadFileConfig(resolvedCfg, true)
		if err != nil {
			return err
		}
		settings := agent.MergeRuntimeSettings(fc, os.Getenv, agent.CLIOverrides{})
		curStatus, _ := svc.GetStatus(spec)
		if !curStatus.Running {
			if perr := svc.CheckPortAvailable(settings.Listen); perr != nil {
				if suggested, ok := svc.FindNextAvailablePort(settings.Listen, 50); ok {
					return fmt.Errorf("configured listen address %s is already in use (%v); update 'listen' in %s (suggested: %s)", settings.Listen, perr, resolvedCfg, suggested)
				}
				return fmt.Errorf("configured listen address %s is already in use (%v); update 'listen' in %s", settings.Listen, perr, resolvedCfg)
			}
		}
		st, err := svc.Install(spec)
		if err != nil {
			return err
		}
		if *asJSON {
			return encodeIndentedJSON(st)
		}
		fmt.Printf("[OK] Installed and started service %q (%s).\n", st.Name, st.Backend)
		printAgentServiceStatus(st, fc, resolvedCfg)
		return nil

	case "uninstall", "remove", "rm":
		if err := svc.Uninstall(spec); err != nil {
			return err
		}
		if *asJSON {
			return encodeIndentedJSON(map[string]any{
				"name":            spec.Name,
				"uninstalled":     true,
				"config_retained": resolvedCfg,
			})
		}
		fmt.Printf("[OK] Uninstalled service %q (stopped process and removed auto-start registration).\n", spec.Name)
		fmt.Printf("     Config retained: %s\n", resolvedCfg)
		return nil

	case "start":
		if _, err := os.Stat(resolvedCfg); err != nil {
			return fmt.Errorf("agent config not found at %s (run 'remkit-agent init' first)", resolvedCfg)
		}
		fc, _, _ := agent.LoadFileConfig(resolvedCfg, false)
		st, err := svc.Start(spec)
		if err != nil {
			return err
		}
		if *asJSON {
			return encodeIndentedJSON(st)
		}
		fmt.Printf("[OK] Started service %q.\n", st.Name)
		printAgentServiceStatus(st, fc, resolvedCfg)
		return nil

	case "stop":
		if err := svc.Stop(spec); err != nil {
			return err
		}
		if *asJSON {
			return encodeIndentedJSON(map[string]any{"name": spec.Name, "stopped": true})
		}
		fmt.Printf("[OK] Stopped service %q.\n", spec.Name)
		return nil

	case "restart":
		fc, _, _ := agent.LoadFileConfig(resolvedCfg, false)
		st, err := svc.Restart(spec)
		if err != nil {
			return err
		}
		if *asJSON {
			return encodeIndentedJSON(st)
		}
		fmt.Printf("[OK] Restarted service %q.\n", st.Name)
		printAgentServiceStatus(st, fc, resolvedCfg)
		return nil

	case "status":
		fc, _, _ := agent.LoadFileConfig(resolvedCfg, false)
		st, err := svc.GetStatus(spec)
		if err != nil {
			return err
		}
		if *asJSON {
			return encodeIndentedJSON(st)
		}
		printAgentServiceStatus(st, fc, resolvedCfg)
		if !st.Running {
			os.Exit(1)
		}
		return nil

	default:
		printAgentServiceHelp()
		return fmt.Errorf("unknown service action %q (expected install|uninstall|start|stop|restart|status)", action)
	}
}

func buildAgentServiceSpec(name, configPath string, system bool) (svc.Spec, error) {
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

	fc, _, _ := agent.LoadFileConfig(configPath, false)
	settings := agent.MergeRuntimeSettings(fc, os.Getenv, agent.CLIOverrides{})
	useTLS := settings.TLSSelfSigned || strings.TrimSpace(settings.TLSCert) != ""

	return svc.Spec{
		Name:        name,
		Description: "remkit-agent remote development & MCP forwarding server",
		ExePath:     exe,
		Args:        []string{"--config", configPath},
		ConfigPath:  configPath,
		WorkDir:     workDir,
		LogDir:      filepath.Join(workDir, "logs"),
		System:      system,
		HealthCheck: func() (bool, string) {
			return svc.ProbeAgentHealth(settings.Listen, useTLS)
		},
	}, nil
}

func printAgentServiceStatus(st svc.Status, fc *agent.FileConfig, configPath string) {
	settings := agent.MergeRuntimeSettings(fc, os.Getenv, agent.CLIOverrides{})
	scheme := "http"
	if settings.TLSSelfSigned || strings.TrimSpace(settings.TLSCert) != "" {
		scheme = "https"
	}
	probe := svc.ProbeAddress(settings.Listen)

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
	if st.Detail != "" {
		fmt.Printf("  Version   : %s\n", st.Detail)
	}
	fmt.Printf("  Config    : %s\n", configPath)
	fmt.Printf("  Listen    : %s\n", settings.Listen)
	if settings.WebUI {
		fmt.Printf("  Web UI    : %s://%s/\n", scheme, probe)
	}
	fmt.Printf("  MCP Hub   : %s://%s/mcp\n", scheme, probe)
	if st.UnitPath != "" {
		fmt.Printf("  Unit/Task : %s\n", st.UnitPath)
	}
	fmt.Printf("  Logs      : %s | %s\n", st.LogOutPath, st.LogErrPath)
}

func printAgentServiceHelp() {
	fmt.Fprint(os.Stderr, `Usage:
  remkit-agent service <action> [flags]

Manage remkit-agent as a background auto-start service across Windows, Linux, and macOS.
Note: Service reads 'listen' and all runtime parameters from agent.json; edit agent.json
and run 'remkit-agent service restart' to apply port/IP changes without reinstalling.

Actions:
  install     Register auto-start service and start remkit-agent in the background
  uninstall   Stop remkit-agent and completely remove the auto-start service (keeps agent.json)
  start       Start remkit-agent in the background
  stop        Stop the running remkit-agent service
  restart     Restart remkit-agent (reloads agent.json)
  status      Show installation, PID, health, endpoints, and log paths

Flags:
  --config PATH   Path to agent.json (default: --config > env > <exe_dir>/agent.json > ~/.remkit/agent.json)
  --name NAME     Service name (default: remkit-agent)
  --system        Use system-level service (requires root/Administrator; on Windows defaults to user logon task for desktop/CUA access)
  --json          Output status as JSON
`)
}

func encodeIndentedJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
