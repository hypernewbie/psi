package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/tools"
)

func TestMCPPanelWriteFailure(t *testing.T) {
	r := testRuntime(t)
	t.Setenv("PI_CODING_AGENT_DIR", r.agentDir)
	t.Setenv("PSI_CODING_AGENT_DIR", r.agentDir)
	fixture := newMCPPanelHTTPFixture(t)
	target := fixture.Endpoint("/target")
	target.HoldFirstInitialize(t)
	writeAppFile(t, filepath.Join(r.agentDir, "mcp.json"), `{"mcpServers":{`+fixture.ServerEntry("target", "/target")+`}}`)
	r.startMCP()
	t.Cleanup(func() {
		r.stopMCP()
		r.waitMCP(5 * time.Second)
	})
	manager := r.mcpManager()
	if manager == nil {
		t.Fatal("MCP manager was not started")
	}
	target.WaitInitializeHeld(t)

	_, out, send, finish := startBumpREPL(t, r)
	screen := newMCPPanelScreen(out)
	send("/mcp\r")
	waitMCPPanelScreen(t, screen, "list connecting target", func(text string) bool {
		if !strings.Contains(text, mcpPanelTitle) {
			return false
		}
		line, ok := mcpPanelSelectedLine(text, "target")
		return ok && strings.Contains(line, "target · connecting")
	})
	target.ReleaseInitializeGate()
	waitMCPPanelScreen(t, screen, "visible ready row", func(text string) bool {
		if !strings.Contains(text, mcpPanelTitle) {
			return false
		}
		line, ok := mcpPanelSelectedLine(text, "target")
		return ok && strings.Contains(line, "target · ready")
	})
	tool, ok := manager.Snapshot().Find("mcp__target__echo")
	if !ok {
		t.Fatal("declared target tool missing after visible ready row")
	}
	preferencePath := filepath.Join(r.agentDir, "mcp-disabled.json")
	if err := os.MkdirAll(preferencePath+".lock", 0o700); err != nil {
		t.Fatal(err)
	}

	send("\r")
	waitMCPPanelScreen(t, screen, "target actions", func(text string) bool {
		return strings.Contains(text, "MCP server target") && mcpPanelSelectedOption(text, "Disable for this project")
	})
	send("\r")
	waitMCPPanelScreen(t, screen, "fixed write error in list context", func(text string) bool {
		return strings.Contains(text, mcpPanelTitle) && strings.Contains(text, mcpPreferenceWriteError)
	})
	if _, err := os.Stat(preferencePath); !os.IsNotExist(err) {
		t.Fatalf("failed write created preference file: %v", err)
	}
	result := manager.Call(context.Background(), tool, tools.Invocation{Name: tool.Name, Arguments: map[string]any{"text": "still-live"}})
	if result.IsError || len(result.Content) != 1 || result.Content[0].Text != "MCP_PANEL_FIXTURE|still-live" {
		t.Fatalf("tool after failed write = %+v", result)
	}

	send("\x1b")
	waitMCPPanelScreen(t, screen, "editor after list", func(string) bool {
		return semanticEditorReady(screen.model)
	})
	send("/mcp status\r")
	waitMCPPanelScreen(t, screen, "text status prefix", func(text string) bool {
		for _, line := range strings.Split(text, "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 4 && fields[0] == "user" && fields[1] == "target" && fields[2] == "http" && fields[3] == "ready" {
				return true
			}
		}
		return false
	})
	send("/quit\r")
	finish()
}
