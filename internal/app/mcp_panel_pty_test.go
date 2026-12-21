//go:build unix

package app

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/creack/pty"

	"github.com/hypernewbie/psi/internal/testutil"
)

func waitMCPPanelListSelected(t *testing.T, q *reviewPTY, name string) {
	t.Helper()
	q.waitScreenMatch("MCP server list selecting "+name, func(text string) bool {
		if !strings.Contains(text, mcpPanelTitle) {
			return false
		}
		_, ok := mcpPanelSelectedLine(text, name)
		return ok
	})
}

func waitMCPPanelAction(t *testing.T, q *reviewPTY, name, selectedOption string) {
	t.Helper()
	q.waitScreenMatch("MCP action menu "+name, func(text string) bool {
		return strings.Contains(text, "MCP server "+name) && mcpPanelSelectedOption(text, selectedOption)
	})
}

func mcpStatusTextHasRow(text, name, state string) bool {
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 4 && fields[0] == "user" && fields[1] == name && fields[2] == "http" && fields[3] == state {
			return true
		}
	}
	return false
}

func mcpPanelReadDisabled(t *testing.T, path string) map[string][]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read preference store: %v", err)
	}
	var entries map[string][]string
	if err := json.Unmarshal(raw, &entries); err != nil || entries == nil {
		t.Fatalf("decode preference store %q: %v", raw, err)
	}
	return entries
}

func mcpPanelAssertFile(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s changed: got %s, want %s", path, got, want)
	}
}

func TestActualMCPPanelProjectToggle(t *testing.T) {
	home := t.TempDir()
	work := t.TempDir()
	agentDir := filepath.Join(home, "agent")
	fixture := newMCPPanelHTTPFixture(t)
	fixture.Endpoint("/alpha")
	alphaNext := fixture.Endpoint("/alpha-next")
	beta := fixture.Endpoint("/beta")
	fixture.Endpoint("/fixed")
	beta.HoldFirstInitialize(t)
	reviewSettings(t, agentDir, fixture.URL())

	userPath := filepath.Join(agentDir, "mcp.json")
	projectPath := filepath.Join(work, ".pi", "mcp.json")
	userBaseline := []byte(`{"mcpServers":{` +
		fixture.ServerEntry("alpha", "/alpha") + `,` +
		fixture.ServerEntry("beta", "/beta") + `,` +
		fixture.ServerEntry("fixed", "/fixed") + `}}`)
	projectBaseline := []byte(`{"mcpServers":{"fixed":{"enabled":false}}}`)
	writeAppFile(t, userPath, string(userBaseline))
	writeAppFile(t, projectPath, string(projectBaseline))

	q := startReviewPTY(t, home, work, agentDir, "--allow-project", "--no-context-files", "--no-skills", "--no-themes", "--session-dir", filepath.Join(home, "sessions"))
	waitScreenState(q, "ready editor", semanticEditorReady)
	beta.WaitInitializeHeld(t)
	if got := beta.initializes.Load(); got != 1 {
		t.Fatalf("held beta initialize count = %d, want 1", got)
	}

	q.write("/mcp\r")
	waitMCPPanelListSelected(t, q, "alpha")
	q.write("\x1b[B")
	waitMCPPanelListSelected(t, q, "beta")
	q.write("\r")
	waitMCPPanelAction(t, q, "beta", "Disable for this project")
	q.write("\r")
	q.waitScreenMatch("beta disabled row", func(text string) bool {
		return strings.Contains(text, mcpPanelTitle) &&
			mcpPanelSelectedOption(text, "beta · disabled · disabled for this project")
	})
	beta.WaitInitializeCancelled(t, 1)

	preferencePath := filepath.Join(agentDir, "mcp-disabled.json")
	entries := mcpPanelReadDisabled(t, preferencePath)
	wantKey := canonicalTrustPath(work)
	if len(entries) != 1 || len(entries[wantKey]) != 1 || entries[wantKey][0] != "beta" {
		t.Fatalf("preference store = %#v, want exactly %q -> [beta]", entries, wantKey)
	}
	mcpPanelAssertFile(t, userPath, userBaseline)
	mcpPanelAssertFile(t, projectPath, projectBaseline)

	q.write("\x1b")
	waitScreenState(q, "editor after list", semanticEditorReady)

	updatedUser := []byte(`{"mcpServers":{` +
		fixture.ServerEntry("alpha", "/alpha-next") + `,` +
		fixture.ServerEntry("beta", "/beta") + `,` +
		fixture.ServerEntry("fixed", "/fixed") + `}}`)
	writeAppFile(t, userPath, string(updatedUser))
	q.write("/reload\r")
	alphaNext.WaitInitialize(t, 1)
	q.waitScreen("Reloaded themes, display settings")
	waitScreenState(q, "editor after reload", semanticEditorReady)

	q.write("/mcp\r")
	q.waitScreenMatch("beta remains disabled after reload", func(text string) bool {
		return strings.Contains(text, mcpPanelTitle) &&
			mcpPanelTextHasRow(text, "beta · disabled · disabled for this project")
	})
	if got := beta.initializes.Load(); got != 1 {
		t.Fatalf("beta initialize count after reload = %d, want 1", got)
	}
	q.write("\x1b[B")
	waitMCPPanelListSelected(t, q, "beta")
	q.write("\r")
	waitMCPPanelAction(t, q, "beta", "Enable for this project")
	q.write("\r")
	q.waitScreenMatch("beta enabled row", func(text string) bool {
		if !strings.Contains(text, mcpPanelTitle) {
			return false
		}
		line, ok := mcpPanelSelectedLine(text, "beta")
		return ok && !strings.Contains(line, "disabled for this project")
	})
	beta.WaitInitialize(t, 2)
	if got := beta.initializes.Load(); got != 2 {
		t.Fatalf("beta initialize count after enable = %d, want 2", got)
	}
	entries = mcpPanelReadDisabled(t, preferencePath)
	if len(entries) != 0 {
		t.Fatalf("preference store after enable = %#v, want pruned {}", entries)
	}
	mcpPanelAssertFile(t, userPath, updatedUser)
	mcpPanelAssertFile(t, projectPath, projectBaseline)

	q.write("\x1b[B")
	waitMCPPanelListSelected(t, q, "fixed")
	q.write("\r")
	q.waitScreenMatch("fixed hard-off action menu", func(text string) bool {
		return strings.Contains(text, "MCP server fixed") &&
			strings.Contains(text, "disabled in the project mcp.json") &&
			mcpPanelSelectedOption(text, "Remove") &&
			strings.Contains(text, "Back") &&
			!strings.Contains(text, "Enable for this project") &&
			!strings.Contains(text, "Disable for this project")
	})
	q.write("\x1b")
	waitMCPPanelListSelected(t, q, "fixed")
	q.write("\x1b")
	waitScreenState(q, "editor after fixed list", semanticEditorReady)

	q.write("/mcp status\r")
	q.waitScreenMatch("fixed disabled status", func(text string) bool {
		return mcpStatusTextHasRow(text, "fixed", "disabled") &&
			strings.Contains(text, "reason: disabled in the project mcp.json")
	})
	q.write("/quit\r")
	q.finish()
}

func TestMCPPanelLive(t *testing.T) {
	home := t.TempDir()
	work := t.TempDir()
	agentDir := filepath.Join(home, "agent")
	fixture := newMCPPanelHTTPFixture(t)
	fixture.Endpoint("/alpha")
	beta := fixture.Endpoint("/beta")
	beta.HoldFirstInitialize(t)
	reviewSettings(t, agentDir, fixture.URL())
	writeAppFile(t, filepath.Join(agentDir, "mcp.json"), `{"mcpServers":{`+
		fixture.ServerEntry("alpha", "/alpha")+`,`+
		fixture.ServerEntry("beta", "/beta")+`}}`)

	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-context-files", "--no-skills", "--no-themes", "--session-dir", filepath.Join(home, "sessions"))
	waitScreenState(q, "ready editor", semanticEditorReady)
	beta.WaitInitializeHeld(t)

	q.write("/mcp\r")
	waitMCPPanelListSelected(t, q, "alpha")
	q.write("\x1b[B")
	q.waitScreenMatch("beta selected connecting", func(text string) bool {
		if !strings.Contains(text, mcpPanelTitle) {
			return false
		}
		line, ok := mcpPanelSelectedLine(text, "beta")
		return ok && strings.Contains(line, "beta · connecting")
	})
	beta.ReleaseInitializeGate()
	q.waitScreenMatch("beta selected ready without typing", func(text string) bool {
		if !strings.Contains(text, mcpPanelTitle) {
			return false
		}
		line, ok := mcpPanelSelectedLine(text, "beta")
		return ok && strings.Contains(line, "beta · ready")
	})

	q.write("\r")
	waitMCPPanelAction(t, q, "beta", "Disable for this project")
	q.write("\x1b[B")
	q.waitScreenMatch("Tools option selected", func(text string) bool {
		return strings.Contains(text, "MCP server beta") && mcpPanelSelectedOption(text, "Tools")
	})
	q.write("\r")
	q.waitScreenMatch("tool identifier and exposure", func(text string) bool {
		if !strings.Contains(text, "Tools for beta") {
			return false
		}
		line, ok := mcpPanelSelectedLine(text, "echo")
		return ok && strings.Contains(line, "direct")
	})
	q.write("\x1b")
	waitMCPPanelAction(t, q, "beta", "Disable for this project")
	q.write("\x1b")
	waitMCPPanelListSelected(t, q, "beta")

	if err := pty.Setsize(q.master, &pty.Winsize{Rows: 6, Cols: 80}); err != nil {
		t.Fatal(err)
	}
	q.screen.Resize(80, 6)
	q.waitScreenMatch("enlarge notice", func(text string) bool {
		return strings.Contains(text, "Enlarge terminal to select")
	})
	q.write("\r")
	q.write("\x1b")
	// Keep the terminal small until the picker has processed Enter and Esc.
	waitScreenState(q, "editor at small size", semanticEditorReady)
	if err := pty.Setsize(q.master, &pty.Winsize{Rows: 40, Cols: 80}); err != nil {
		t.Fatal(err)
	}
	q.screen.Resize(80, 40)
	waitScreenState(q, "editor after tiny list", func(screen *testutil.VTModel) bool {
		if screen.Width != 80 || screen.Height != 40 || !semanticEditorReady(screen) {
			return false
		}
		text := screen.Text()
		return !strings.Contains(text, mcpPanelTitle) &&
			!strings.Contains(text, "MCP server beta") &&
			!strings.Contains(text, "Enlarge terminal to select")
	})

	q.write("/mcp\r")
	waitMCPPanelListSelected(t, q, "alpha")
	q.write("\x1b[200~\x1b[B\n\x1b[201~")
	q.write("\r")
	q.waitScreenMatch("original server actions after paste", func(text string) bool {
		return strings.Contains(text, "MCP server alpha") && mcpPanelSelectedOption(text, "Disable for this project")
	})
	q.write("\x1b")
	waitMCPPanelListSelected(t, q, "alpha")
	q.write("\x1b")
	waitScreenState(q, "editor before quit", semanticEditorReady)
	q.write("/quit\r")
	q.finish()
}
