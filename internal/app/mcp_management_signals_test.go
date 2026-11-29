//go:build unix

package app

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestMCPManagementPanelDoesNotConsumeShutdown(t *testing.T) {
	for _, tc := range []struct {
		name   string
		signal os.Signal
		masked bool
	}{
		{name: "scope choice", signal: syscall.SIGTERM},
		{name: "masked input", signal: syscall.SIGHUP, masked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := testRuntime(t)
			r.signals = make(chan os.Signal, 1)
			_, out, send, finish := startBumpREPL(t, r)
			send("/mcp add\r")
			waitAppOutput(t, out, "MCP configuration scope")
			if tc.masked {
				send("\r")
				waitAppOutput(t, out, "MCP server name")
			}
			r.signals <- tc.signal
			finish()
			if _, err := os.Stat(filepath.Join(r.agentDir, "mcp.json")); !os.IsNotExist(err) {
				t.Fatalf("shutdown wrote MCP configuration: %v", err)
			}
		})
	}
}
