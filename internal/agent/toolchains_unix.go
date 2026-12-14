//go:build !windows

package agent

import "remkit/internal/protocol"

func detectExtraToolchains(_ map[string]string) []protocol.VSInstance {
	// Standard POSIX toolchains are already discovered via exec.LookPath.
	return nil
}
