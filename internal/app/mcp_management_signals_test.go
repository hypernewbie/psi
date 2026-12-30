//go:build unix

package app

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestMCPManagementPanelDoesNotConsumeShutdown(t *testing.T) {
	for _, tc := range []struct {
		name     string
		signal   os.Signal
		masked   bool
		liveList bool
	}{
		{name: "scope choice", signal: syscall.SIGTERM},
		{name: "masked input", signal: syscall.SIGHUP, masked: true},
		{name: "live list", signal: syscall.SIGTERM, liveList: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := testRuntime(t)
			r.signals = make(chan os.Signal, 1)
			if tc.liveList {
				t.Setenv("PI_CODING_AGENT_DIR", r.agentDir)
				t.Setenv("PSI_CODING_AGENT_DIR", r.agentDir)
				r.projectTrust = approvedProject(t, r.store.Cwd())
				fixture := newMCPPanelHTTPFixture(t)
				endpoint := fixture.Endpoint("/signal-live")
				configPath := filepath.Join(r.agentDir, "mcp.json")
				baseline := `{"mcpServers":{` + fixture.ServerEntry("live", "/signal-live") + `}}`
				writeAppFile(t, configPath, baseline)
				r.startMCP()
				t.Cleanup(func() {
					r.stopMCP()
					r.waitMCP(5 * time.Second)
				})
				_, out, send, finish := startBumpREPL(t, r)
				endpoint.WaitInitialize(t, 1)
				send("/mcp\r")
				waitAppOutput(t, out, mcpPanelTitle)
				r.signals <- tc.signal
				finish()
				if data, err := os.ReadFile(configPath); err != nil || string(data) != baseline {
					t.Fatalf("live list shutdown changed config: %q, %v", data, err)
				}
				return
			}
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
