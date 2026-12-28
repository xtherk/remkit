package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"remkit/internal/agent"
	"remkit/internal/protocol"
)

func runAgentBrowser(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printAgentBrowserHelp()
		return nil
	}

	action := strings.ToLower(strings.TrimSpace(args[0]))
	fs := flag.NewFlagSet("remkit-agent browser "+action, flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Output result as JSON")
	baocode := fs.Bool("baocode", false, "Register/manage dev.baocode.browser host for an already-installed BaoCode browser extension")
	fs.Usage = printAgentBrowserHelp
	if err := fs.Parse(args[1:]); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}

	switch action {
	case "install-host", "install":
		var res *agent.BrowserHostInstallResult
		var err error
		if *baocode {
			res, err = agent.InstallBaoCodeBrowserHost("")
		} else {
			res, err = agent.InstallBrowserHost("")
		}
		if err != nil {
			return err
		}
		if *asJSON {
			return encodeIndentedJSON(res)
		}
		fmt.Printf("[OK] Registered Browser Native Messaging host (%s).\n", res.HostName)
		fmt.Printf("     Extension ID : %s\n", res.ExtensionID)
		fmt.Printf("     Launcher     : %s\n", res.LauncherPath)
		for _, m := range res.Manifests {
			fmt.Printf("     Registered   : %s\n", m)
		}
		fmt.Println()
		if *baocode {
			fmt.Println("Already-installed BaoCode browser extension will now connect directly to remkit-agent (when BaoCode Desktop is not running).")
		} else {
			fmt.Println("Next step: load browser_extension/ as an unpacked extension in chrome://extensions or edge://extensions.")
		}
		return nil

	case "uninstall-host", "uninstall", "remove":
		var err error
		hostName := protocol.BrowserNativeHostName
		if *baocode {
			hostName = protocol.BaoCodeNativeHostName
			err = agent.UninstallBaoCodeBrowserHost()
		} else {
			err = agent.UninstallBrowserHost()
		}
		if err != nil {
			return err
		}
		if *asJSON {
			return encodeIndentedJSON(map[string]any{"uninstalled": true, "host_name": hostName})
		}
		fmt.Printf("[OK] Uninstalled Browser Native Messaging host (%s).\n", hostName)
		return nil

	case "status":
		remkitInstalled := agent.BrowserHostInstalled()
		baocodeInstalled := agent.BaoCodeBrowserHostInstalled()
		if *asJSON {
			return encodeIndentedJSON(map[string]any{
				"host_name":              protocol.BrowserNativeHostName,
				"extension_id":           protocol.BrowserExtensionID,
				"host_installed":         remkitInstalled,
				"baocode_host_name":      protocol.BaoCodeNativeHostName,
				"baocode_extension_id":   protocol.BaoCodeExtensionID,
				"baocode_host_installed": baocodeInstalled,
			})
		}
		fmt.Printf("  RemKit Host   : %s (installed=%v, ext=%s)\n", protocol.BrowserNativeHostName, remkitInstalled, protocol.BrowserExtensionID)
		fmt.Printf("  BaoCode Host  : %s (installed=%v, ext=%s)\n", protocol.BaoCodeNativeHostName, baocodeInstalled, protocol.BaoCodeExtensionID)
		return nil

	default:
		printAgentBrowserHelp()
		return fmt.Errorf("unknown browser action %q (expected install-host|uninstall-host|status)", action)
	}
}

func printAgentBrowserHelp() {
	fmt.Fprint(os.Stderr, `Usage:
  remkit-agent browser <action> [flags]

Manage Chrome / Edge / Brave Native Messaging Host for RemKit Browser Bridge
(and optional compatibility with an already-installed BaoCode browser extension).
No administrator or root privileges are required (registers under the current user profile).

Actions:
  install-host     Register native messaging manifest for Chrome/Edge/Brave/Chromium
  uninstall-host   Remove native messaging manifest and launcher script
  status           Show whether RemKit and BaoCode native messaging hosts are installed

Flags:
  --baocode        Target dev.baocode.browser (for machines with BaoCode browser extension installed without BaoCode Desktop)
  --json           Output result as JSON
`)
}
