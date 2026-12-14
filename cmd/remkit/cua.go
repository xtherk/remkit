package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"remkit/internal/client"
	"remkit/internal/protocol"
)

func runCUA(ctx context.Context, c *client.Client, g globalOpts, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: remkit cua <status|doctor|tools|call> [flags] [args]")
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "status":
		return runCUAStatus(ctx, c, g, rest)
	case "doctor":
		return runCUADoctor(ctx, c, g)
	case "tools", "list", "ls":
		return runCUATools(ctx, c, g)
	case "call", "run":
		return runCUACall(ctx, c, g, rest)
	default:
		return fmt.Errorf("unknown cua subcommand %q (expected status, doctor, tools, or call)", sub)
	}
}

func runCUAStatus(ctx context.Context, c *client.Client, g globalOpts, args []string) error {
	fs := flag.NewFlagSet("cua status", flag.ContinueOnError)
	refresh := fs.Bool("refresh", false, "Re-probe remote host for open-computer-use binary")
	if err := parseInterspersed(fs, args); err != nil {
		return err
	}
	res, err := c.CUAStatus(ctx, *refresh)
	if err != nil {
		return err
	}
	if g.asJSON {
		return printJSON(res)
	}
	fmt.Printf("Provider  : %s\n", res.Provider)
	fmt.Printf("Enabled   : %v\n", res.Enabled)
	fmt.Printf("Available : %v\n", res.Available)
	if res.Binary != "" {
		tag := ""
		if res.Bundled {
			tag = " (bundled)"
		}
		fmt.Printf("Binary    : %s%s\n", res.Binary, tag)
	}
	if res.Version != "" {
		fmt.Printf("Version   : %s\n", res.Version)
	}
	if res.Reason != "" {
		fmt.Printf("Reason    : %s\n", res.Reason)
	}
	return nil
}

func runCUADoctor(ctx context.Context, c *client.Client, g globalOpts) error {
	res, err := c.CUADoctor(ctx)
	if err != nil {
		return err
	}
	if g.asJSON {
		return printJSON(res)
	}
	if res.Output != "" {
		fmt.Println(res.Output)
	}
	if res.Stderr != "" {
		fmt.Fprintln(os.Stderr, res.Stderr)
	}
	if !res.OK {
		return fmt.Errorf("open-computer-use doctor exited with code %d", res.ExitCode)
	}
	return nil
}

func runCUATools(ctx context.Context, c *client.Client, g globalOpts) error {
	res, err := c.CUATools(ctx)
	if err != nil {
		return err
	}
	if g.asJSON {
		return printJSON(res)
	}
	if !res.Capability.Available {
		fmt.Printf("Computer Use unavailable: %s\n", res.Capability.Reason)
		return nil
	}
	if len(res.Tools) == 0 {
		fmt.Println("(no tools exposed by open-computer-use)")
		return nil
	}
	fmt.Printf("Provider: %s (%s)\n", res.Capability.Provider, res.Capability.Binary)
	for _, t := range res.Tools {
		desc := strings.TrimSpace(strings.ReplaceAll(t.Description, "\n", " "))
		fmt.Printf("  %-28s %s\n", t.Name, desc)
	}
	return nil
}

func runCUACall(ctx context.Context, c *client.Client, g globalOpts, args []string) error {
	fs := flag.NewFlagSet("cua call", flag.ContinueOnError)
	rawArgsFlag := fs.String("args", "", "JSON object of tool arguments (alternative to 2nd positional arg)")
	argsFile := fs.String("args-file", "", "Read JSON tool arguments from a local file")
	timeoutSec := fs.Int("timeout", 60, "Timeout in seconds")
	saveImage := fs.String("save-image", "", "Save returned image content block(s) to this local file path")
	if err := parseInterspersed(fs, args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: remkit cua call [--args JSON | --args-file PATH] [--timeout SEC] [--save-image PATH] <tool> [json-args]")
	}
	toolName := strings.TrimSpace(fs.Arg(0))

	var argBytes []byte
	switch {
	case strings.TrimSpace(*argsFile) != "":
		data, err := os.ReadFile(*argsFile)
		if err != nil {
			return fmt.Errorf("read --args-file: %w", err)
		}
		argBytes = data
	case strings.TrimSpace(*rawArgsFlag) != "":
		argBytes = []byte(*rawArgsFlag)
	case fs.NArg() >= 2:
		argBytes = []byte(strings.Join(fs.Args()[1:], " "))
	default:
		argBytes = []byte("{}")
	}

	if !json.Valid(argBytes) {
		return fmt.Errorf("invalid JSON arguments: %s", strings.TrimSpace(string(argBytes)))
	}

	res, err := c.CUACall(ctx, protocol.CUACallParams{
		Tool:       toolName,
		Arguments:  json.RawMessage(argBytes),
		TimeoutSec: *timeoutSec,
	})
	if err != nil {
		return err
	}

	imgCount := 0
	if *saveImage != "" {
		for _, item := range res.Content {
			if item.Type != "image" || item.Data == "" {
				continue
			}
			raw, derr := base64.StdEncoding.DecodeString(item.Data)
			if derr != nil {
				return fmt.Errorf("decode image block: %w", derr)
			}
			imgCount++
			dst := numberedImagePath(*saveImage, imgCount)
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(dst, raw, 0o644); err != nil {
				return err
			}
			if !g.asJSON {
				abs, _ := filepath.Abs(dst)
				fmt.Fprintf(os.Stderr, "Saved image -> %s (%d bytes, %s)\n", abs, len(raw), item.MimeType)
			}
		}
	}

	if g.asJSON {
		return printJSON(res)
	}

	for _, item := range res.Content {
		switch item.Type {
		case "text":
			fmt.Println(item.Text)
		case "image":
			if *saveImage == "" {
				approxBytes := len(item.Data) * 3 / 4
				fmt.Printf("[image: %s, ~%d bytes; pass --save-image <path> to save locally]\n", item.MimeType, approxBytes)
			}
		default:
			b, _ := json.Marshal(item)
			fmt.Println(string(b))
		}
	}
	if res.IsError {
		return fmt.Errorf("cua tool %q returned an error", toolName)
	}
	return nil
}

func numberedImagePath(base string, idx int) string {
	if idx <= 1 {
		return base
	}
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	return fmt.Sprintf("%s-%d%s", stem, idx, ext)
}
