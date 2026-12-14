package main

import (
	"flag"
	"reflect"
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
