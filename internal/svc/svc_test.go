package svc

import (
	"bytes"
	"net"
	"strings"
	"testing"
)

func TestCheckPortAndFindNextAvailable(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	defer ln.Close()

	busyAddr := ln.Addr().String()
	if err := CheckPortAvailable(busyAddr); err == nil {
		t.Fatalf("expected CheckPortAvailable(%q) to fail for occupied port", busyAddr)
	}

	suggested, ok := FindNextAvailablePort(busyAddr, 30)
	if !ok || suggested == "" || suggested == busyAddr {
		t.Fatalf("expected a free suggested port different from %q, got %q (ok=%v)", busyAddr, suggested, ok)
	}
	if err := CheckPortAvailable(suggested); err != nil {
		t.Fatalf("expected suggested port %q to be available, got err: %v", suggested, err)
	}
}

func TestPrompterListenAddrDetectsOccupiedPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	defer ln.Close()
	busyAddr := ln.Addr().String()

	// User enters busyAddr -> prompted "Use a different port?" -> enters "y" -> presses Enter to accept suggested free port.
	input := busyAddr + "\ny\n\n"
	var out bytes.Buffer
	p := NewPrompter(strings.NewReader(input), &out)

	picked := p.ListenAddr("Listen", busyAddr, true)
	if picked == busyAddr {
		t.Fatalf("expected prompter to pick a free port instead of busy %q; output:\n%s", busyAddr, out.String())
	}
	if !strings.Contains(out.String(), "already in use") {
		t.Fatalf("expected busy port warning in output, got:\n%s", out.String())
	}
	if err := CheckPortAvailable(picked); err != nil {
		t.Fatalf("expected picked address %q to be free: %v", picked, err)
	}
}

func TestProbeAddress(t *testing.T) {
	cases := map[string]string{
		"0.0.0.0:9876":   "127.0.0.1:9876",
		":9876":          "127.0.0.1:9876",
		"*:9876":         "127.0.0.1:9876",
		"[::]:9876":      "localhost:9876",
		"127.0.0.1:9877": "127.0.0.1:9877",
	}
	for in, want := range cases {
		if got := ProbeAddress(in); got != want {
			t.Errorf("ProbeAddress(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestValidateSpec(t *testing.T) {
	bad := Spec{Name: "../bad name"}
	if err := ValidateSpec(&bad); err == nil {
		t.Fatalf("expected invalid service name to fail")
	}
	good := Spec{Name: "remkit-agent-1"}
	if err := ValidateSpec(&good); err != nil {
		t.Fatalf("expected valid spec to pass, got: %v", err)
	}
}
