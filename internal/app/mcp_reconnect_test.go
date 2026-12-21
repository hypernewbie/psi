package app

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMCPNamedReconnect(t *testing.T) {
	fixture := newMCPPanelHTTPFixture(t)
	targetA := fixture.Endpoint("/target-a")
	targetB := fixture.Endpoint("/target-b")
	allA := fixture.Endpoint("/all-a")
	fixture.Endpoint("/off-a")
	r := testRuntime(t)
	configPath := filepath.Join(r.agentDir, "mcp.json")
	writeConfig := func(targetPath string) {
		t.Helper()
		writeAppFile(t, configPath, `{"mcpServers":{`+
			fixture.ServerEntry("target", targetPath)+`,`+
			fixture.ServerEntry("all", "/all-a")+`,`+
			`"off":{"type":"http","url":`+mcpDisabledJSONKey(t, fixture.URLFor("/off-a"))+`,"exposure":"direct","timeout":300,"enabled":false}`+
			`}}`)
	}
	writeConfig("/target-a")
	r.startMCP()
	t.Cleanup(func() {
		r.stopMCP()
		r.waitMCP(5 * time.Second)
	})
	targetA.WaitInitialize(t, 1)
	allA.WaitInitialize(t, 1)

	run := func(arg string) string {
		t.Helper()
		var out bytes.Buffer
		quit, err := r.handleMCPCommand(arg, &out)
		if err != nil || quit {
			t.Fatalf("handle %q: quit=%v err=%v", arg, quit, err)
		}
		return out.String()
	}

	r.mcpEditPending = true
	for _, arg := range []string{"reconnect target", "reconnect all"} {
		if out := run(arg); !strings.Contains(out, mcpPendingEditNotice) {
			t.Fatalf("%q pending output = %q", arg, out)
		}
	}
	r.mcpEditPending = false
	if targetA.initializes.Load() != 1 || targetB.initializes.Load() != 0 {
		t.Fatalf("pending edit reached servers: targetA=%d targetB=%d", targetA.initializes.Load(), targetB.initializes.Load())
	}

	for _, arg := range []string{"reconnect", "reconnect target extra"} {
		if out := run(arg); !strings.Contains(out, mcpSlashUsage) {
			t.Fatalf("%q output = %q, want usage", arg, out)
		}
	}
	if out := run("reconnect ghost-canary"); !strings.Contains(out, "unknown MCP server") || strings.Contains(out, "ghost-canary") {
		t.Fatalf("unknown reconnect output = %q", out)
	}
	for _, reservedName := range []string{"status", "add", "remove", "enable", "disable", "reconnect"} {
		if out := run("reconnect " + reservedName); !strings.Contains(out, "reserved") {
			t.Fatalf("reserved reconnect %q output = %q", reservedName, out)
		}
	}
	if out := run("reconnect off"); !strings.Contains(out, "disabled in the user mcp.json") {
		t.Fatalf("config-off reconnect output = %q", out)
	}

	out := run("reconnect target")
	if !strings.Contains(out, mcpRetryScheduledNotice) || strings.Contains(out, "connected") {
		t.Fatalf("reconnect target output = %q, want scheduled warning", out)
	}
	targetA.WaitInitialize(t, 2)
	if got := targetA.initializes.Load(); got != 2 {
		t.Fatalf("target A initialize count after reconnect = %d, want 2", got)
	}
	if got := allA.initializes.Load(); got != 1 {
		t.Fatalf("sibling initialize count after target reconnect = %d, want 1", got)
	}

	// Change the on-disk endpoint. Enable "all" is an ordinary named toggle
	// and must not behave like reconnect's reserved "all" reload.
	writeConfig("/target-b")
	out = run("enable all")
	if !strings.Contains(out, "enabled for this project") {
		t.Fatalf("enable all output = %q", out)
	}
	if got := targetB.initializes.Load(); got != 0 {
		t.Fatalf("enable all reloaded config: target B initialized %d times", got)
	}
	out = run("reconnect all")
	if !strings.Contains(out, mcpReloadScheduledNotice) || strings.Contains(out, "connected") {
		t.Fatalf("reconnect all output = %q, want scheduled reload", out)
	}
	targetB.WaitInitialize(t, 1)
	if got := targetA.initializes.Load(); got != 2 {
		t.Fatalf("target A initialize count after reconnect all = %d, want 2", got)
	}

	if out := run("disable target"); !strings.Contains(out, "disabled for this project") {
		t.Fatalf("disable target output = %q", out)
	}
	if out := run("reconnect target"); !strings.Contains(out, "disabled for this project") {
		t.Fatalf("inactive reconnect output = %q", out)
	}
	if got := targetB.initializes.Load(); got != 1 {
		t.Fatalf("inactive reconnect started setup: target B initialized %d times, want 1", got)
	}
}

func TestMCPPanelRetry(t *testing.T) {
	r := testRuntime(t)
	t.Setenv("PI_CODING_AGENT_DIR", r.agentDir)
	t.Setenv("PSI_CODING_AGENT_DIR", r.agentDir)
	fixture := newMCPPanelHTTPFixture(t)
	targetA := fixture.Endpoint("/target-a")
	targetB := fixture.Endpoint("/target-b")
	targetA.QueueInitializeStatus(403)
	configPath := filepath.Join(r.agentDir, "mcp.json")
	writeAppFile(t, configPath, `{"mcpServers":{`+fixture.ServerEntry("target", "/target-a")+`}}`)
	r.startMCP()
	t.Cleanup(func() {
		r.stopMCP()
		r.waitMCP(5 * time.Second)
	})
	_, out, send, finish := startBumpREPL(t, r)
	screen := newMCPPanelScreen(out)

	send("/mcp\r")
	waitMCPPanelScreen(t, screen, "failed row in list", func(text string) bool {
		if !strings.Contains(text, mcpPanelTitle) {
			return false
		}
		line, ok := mcpPanelSelectedLine(text, "target")
		return ok && strings.Contains(line, "target · failed · the server rejected authentication")
	})
	send("\r")
	waitMCPPanelScreen(t, screen, "failed action menu", func(text string) bool {
		return strings.Contains(text, "MCP server target") && mcpPanelSelectedOption(text, "Disable for this project")
	})
	send("\x1b[B")
	waitMCPPanelScreen(t, screen, "retry option selected", func(text string) bool {
		return strings.Contains(text, "MCP server target") && mcpPanelSelectedOption(text, "Retry connection")
	})
	send("\r")
	waitMCPPanelScreen(t, screen, "retry scheduled notice", func(text string) bool {
		return strings.Contains(text, mcpPanelTitle) && strings.Contains(text, mcpRetryScheduledNotice)
	})
	targetA.WaitInitialize(t, 2)
	waitMCPPanelScreen(t, screen, "ready row after retry", func(text string) bool {
		return strings.Contains(text, mcpPanelTitle) && mcpPanelTextHasRow(text, "target · ready")
	})

	writeAppFile(t, configPath, `{"mcpServers":{`+fixture.ServerEntry("target", "/target-b")+`}}`)
	send("\x1b[B")
	waitMCPPanelScreen(t, screen, "reload action selected", func(text string) bool {
		return strings.Contains(text, mcpPanelTitle) && mcpPanelSelectedOption(text, "Reload configuration")
	})
	send("\r")
	waitMCPPanelScreen(t, screen, "reload scheduled notice", func(text string) bool {
		return strings.Contains(text, mcpPanelTitle) && strings.Contains(text, mcpReloadScheduledNotice)
	})
	targetB.WaitInitialize(t, 1)
	if got := targetA.initializes.Load(); got != 2 {
		t.Fatalf("target A initialize count after reload = %d, want 2", got)
	}
	waitMCPPanelScreen(t, screen, "ready row after reload", func(text string) bool {
		return strings.Contains(text, mcpPanelTitle) && mcpPanelTextHasRow(text, "target · ready")
	})

	send("\x1b")
	waitMCPPanelScreen(t, screen, "editor after retry panel", func(string) bool {
		return semanticEditorReady(screen.model)
	})
	send("/quit\r")
	finish()
}
