package main

import (
	"bytes"
	"flag"
	"reflect"
	"strings"
	"testing"
)

func TestParseInterspersed(t *testing.T) {
	fs := flag.NewFlagSet("edit", flag.ContinueOnError)
	oldText := fs.String("old", "", "")
	newText := fs.String("new", "", "")
	dryRun := fs.Bool("dry-run", false, "")

	args := []string{"src/demo.py", "--old", "foo", "--dry-run", "--new", "bar"}
	if err := parseInterspersed(fs, args); err != nil {
		t.Fatalf("parseInterspersed failed: %v", err)
	}
	if *oldText != "foo" || *newText != "bar" || !*dryRun {
		t.Fatalf("unexpected flags: old=%q new=%q dry=%v", *oldText, *newText, *dryRun)
	}
	if !reflect.DeepEqual(fs.Args(), []string{"src/demo.py"}) {
		t.Fatalf("unexpected positional args: %v", fs.Args())
	}
}

func TestSubcommandHelpDetectionAndOutput(t *testing.T) {
	for _, cmd := range []string{"config", "project", "session", "proc", "screen", "screenshot", "edit", "write", "read", "bash", "exec", "mcp", "shell", "serve"} {
		if !wantsSubcommandHelp(cmd, []string{"--help"}) {
			t.Errorf("expected wantsSubcommandHelp(%q, --help) = true", cmd)
		}
		var buf bytes.Buffer
		if !printSubcommandHelp(&buf, cmd) || !strings.Contains(buf.String(), "Usage:") {
			t.Errorf("expected Usage help text for %q, got: %q", cmd, buf.String())
		}
	}

	// Remote command arguments containing --help must NOT be intercepted as remkit help.
	if wantsSubcommandHelp("bash", []string{"ls", "--help"}) {
		t.Errorf("did not expect wantsSubcommandHelp(bash, ['ls', '--help']) to intercept remote command flag")
	}
	if wantsSubcommandHelp("exec", []string{"git", "status", "--help"}) {
		t.Errorf("did not expect wantsSubcommandHelp(exec, ['git', 'status', '--help']) to intercept remote command flag")
	}
}

func TestParseRectCSV(t *testing.T) {
	r, err := parseRectCSV("10, 20, 640, 480")
	if err != nil {
		t.Fatalf("parseRectCSV: %v", err)
	}
	if r.X != 10 || r.Y != 20 || r.Width != 640 || r.Height != 480 {
		t.Fatalf("unexpected rect: %+v", r)
	}
	if _, err := parseRectCSV("0,0,0,100"); err == nil {
		t.Fatalf("expected error for non-positive width")
	}
	if _, err := parseRectCSV("10,20,30"); err == nil {
		t.Fatalf("expected error for wrong field count")
	}
}
