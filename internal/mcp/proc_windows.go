//go:build windows

package mcp

import (
	"os/exec"
)

// prepareCommand is used by configuration interpolation. That shell command
// keeps its own lifecycle and does not use the managed stdio job object.
func prepareCommand(cmd *exec.Cmd) {}

// signalCommand and terminateCommand stop only the interpolation launcher's
// leader process. Managed MCP stdio cleanup is in stdio_windows.go.
func signalCommand(cmd *exec.Cmd, force bool) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}

func terminateCommand(cmd *exec.Cmd) { signalCommand(cmd, true) }
