package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/mcp"
)

func TestMCPManagementHelpIsVisible(t *testing.T) {
	help := helpText("test")
	for _, want := range []string{"psi mcp add --scope user|project --transport stdio", "psi mcp add --scope user --transport http [--oauth]", "psi mcp login <name>", "psi mcp logout <name>", "psi mcp remove --scope user|project", "/mcp login", "Use --name=<name>"} {
		if !strings.Contains(help, want) {
			t.Errorf("help text missing %q", want)
		}
	}
}

func TestMCPManagementCLIAddRemove(t *testing.T) {
	dir := t.TempDir()
	agentDir := filepath.Join(dir, "agent")
	cwd := filepath.Join(dir, "project")
	if err := os.Mkdir(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	args := []string{"mcp", "add", "--scope", "user", "--transport", "stdio", "--name=-demo", "--", "/fixture/server", "--literal", "two words"}
	handled, err := runMCPManagementCLI(args, cwd, agentDir)
	if !handled || err != nil {
		t.Fatalf("add handled=%v err=%v", handled, err)
	}
	path := filepath.Join(agentDir, "mcp.json")
	cfg, err := mcp.LoadConfig(path, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Servers) != 1 || cfg.Servers[0].Name != "-demo" || cfg.Servers[0].Command != "/fixture/server" || len(cfg.Servers[0].Args) != 2 || cfg.Servers[0].Args[0] != "--literal" || cfg.Servers[0].Args[1] != "two words" {
		t.Fatalf("saved server = %+v", cfg.Servers)
	}
	handled, err = runMCPManagementCLI([]string{"mcp", "remove", "--scope=user", "--name=-demo"}, cwd, agentDir)
	if !handled || err != nil {
		t.Fatalf("remove handled=%v err=%v", handled, err)
	}
	cfg, err = mcp.LoadConfig(path, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Servers) != 0 {
		t.Fatalf("servers after remove = %+v", cfg.Servers)
	}
	const endpoint = "https://example.test/mcp"
	handled, err = runMCPManagementCLI([]string{"mcp", "add", "--scope=user", "--transport=http", "--name=-http", endpoint}, cwd, agentDir)
	if !handled || err != nil {
		t.Fatalf("HTTP add handled=%v err=%v", handled, err)
	}
	cfg, err = mcp.LoadConfig(path, "", false)
	if err != nil || len(cfg.Servers) != 1 || cfg.Servers[0].Name != "-http" || cfg.Servers[0].URL != endpoint {
		t.Fatalf("saved HTTP config = %+v, err = %v", cfg, err)
	}
}

func TestMCPManagementCLIOAuthFlag(t *testing.T) {
	dir := t.TempDir()
	agentDir := filepath.Join(dir, "agent")
	handled, err := runMCPManagementCLI([]string{"mcp", "add", "--scope=user", "--transport=http", "--oauth", "demo", "http://127.0.0.1:4321/mcp"}, dir, agentDir)
	if !handled || err != nil {
		t.Fatalf("oauth add handled=%v err=%v", handled, err)
	}
	data, err := os.ReadFile(filepath.Join(agentDir, "mcp.json"))
	if err != nil || !strings.Contains(string(data), `"oauth":{}`) {
		t.Fatalf("saved OAuth config = %s, %v", data, err)
	}
	for _, args := range [][]string{
		{"mcp", "add", "--scope=project", "--transport=http", "--oauth", "demo", "http://127.0.0.1:4321/mcp"},
		{"mcp", "add", "--scope=user", "--transport=stdio", "--oauth", "demo", "--", "fixture"},
		{"mcp", "login", "--oauth", "demo"},
		{"mcp", "logout", "--scope=user", "demo"},
	} {
		if _, err := runMCPManagementCLI(args, dir, filepath.Join(dir, "other-agent")); err == nil {
			t.Fatalf("args %q unexpectedly succeeded", args)
		}
	}
}

func TestMCPManagementCLIRejectsBadSyntax(t *testing.T) {
	const privateArgument = "fixture-private-value"
	for _, args := range [][]string{
		{"mcp", "add", "--scope", "user", "--transport", "stdio", "demo"},
		{"mcp", "add", "--scope", "user", "--transport", "stdio", "demo", "--no-mcp"},
		{"mcp", "remove", "--scope", "user", "demo", "--no-mcp"},
		{"mcp", "remove", "--scope", "user", "demo", "--headers=" + privateArgument},
		{"mcp", "remove", "--scope", "user", "demo", "--transport="},
		{"mcp", "remove", "--scope", "user", "--name=demo", "other"},
		{"mcp", "add", "--scope=", "--scope=user", "--transport", "stdio", "demo", "--", "fixture"},
	} {
		agentDir := filepath.Join(t.TempDir(), "agent")
		handled, err := runMCPManagementCLI(args, t.TempDir(), agentDir)
		if !handled || err == nil || !strings.Contains(err.Error(), mcpManagementUsage) {
			t.Errorf("args %q: handled=%v err=%v, want usage error", args, handled, err)
		}
		if err != nil && strings.Contains(err.Error(), privateArgument) {
			t.Error("usage error exposed an unrecognized option's value")
		}
		if _, err := os.Stat(agentDir); !os.IsNotExist(err) {
			t.Errorf("invalid invocation touched the agent directory: %v", err)
		}
	}
	if handled, err := runMCPManagementCLI([]string{"--", "mcp", "add"}, t.TempDir(), t.TempDir()); handled || err != nil {
		t.Fatalf("prompt escape handled=%v err=%v", handled, err)
	}
}

func TestMCPRemovalPickerShowsTheSelectedServer(t *testing.T) {
	r := testRuntime(t)
	path := filepath.Join(r.agentDir, "mcp.json")
	// More entries than the fixed-height console can display. Disable the
	// fixtures so the test needs no servers or network activity.
	const entries = 32
	servers := make(map[string]any, entries)
	for i := range entries {
		servers[fmt.Sprintf("demo-%02d", i)] = map[string]any{"command": "fixture", "enabled": false}
	}
	data, err := json.Marshal(map[string]any{"mcpServers": servers})
	if err != nil {
		t.Fatal(err)
	}
	writeAppFile(t, path, string(data))
	r.startMCP()
	t.Cleanup(func() { r.waitMCP(5 * time.Second) })
	_, out, send, finish := startBumpREPL(t, r)
	send("/mcp remove\r")
	waitAppOutput(t, out, "MCP configuration scope")
	send("\r")
	waitAppOutput(t, out, "Remove MCP server from user scope")
	send(strings.Repeat("\x1b[6~", 7)) // Page Down, clamped at the last entry.
	waitAppOutput(t, out, "demo-31")
	send("\r")
	waitAppOutput(t, out, "Remove demo-31?")
	send("\x1b[A\r")
	waitAppOutput(t, out, "Saved. MCP live configuration is updating")
	names, err := mcp.ConfigServerNames(path)
	if err != nil || len(names) != entries-1 || slices.Contains(names, "demo-31") {
		t.Fatalf("remove after navigating the clipped list: names=%v err=%v", names, err)
	}
	send("/quit\r")
	finish()
}
