package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/mcp"
)

func TestMCPManagementHelpIsVisible(t *testing.T) {
	help := helpText("test")
	for _, want := range []string{"psi mcp add --scope user|project --transport stdio", "psi mcp add --scope user|project --transport http", "psi mcp remove --scope user|project", "/mcp add and /mcp remove"} {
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
	args := []string{"mcp", "add", "--scope", "user", "--transport", "stdio", "demo", "--", "/fixture/server", "--literal", "two words"}
	handled, err := runMCPManagementCLI(args, cwd, agentDir)
	if !handled || err != nil {
		t.Fatalf("add handled=%v err=%v", handled, err)
	}
	path := filepath.Join(agentDir, "mcp.json")
	cfg, err := mcp.LoadConfig(path, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Servers) != 1 || cfg.Servers[0].Command != "/fixture/server" || len(cfg.Servers[0].Args) != 2 || cfg.Servers[0].Args[0] != "--literal" || cfg.Servers[0].Args[1] != "two words" {
		t.Fatalf("saved server = %+v", cfg.Servers)
	}
	handled, err = runMCPManagementCLI([]string{"mcp", "remove", "--scope=user", "demo"}, cwd, agentDir)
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
}

func TestMCPManagementCLIRejectsBadSyntax(t *testing.T) {
	const privateArgument = "fixture-private-value"
	for _, args := range [][]string{
		{"mcp", "add", "--scope", "user", "--transport", "stdio", "demo"},
		{"mcp", "add", "--scope", "user", "--transport", "stdio", "demo", "--no-mcp"},
		{"mcp", "remove", "--scope", "user", "demo", "--no-mcp"},
		{"mcp", "remove", "--scope", "user", "demo", "--headers=" + privateArgument},
		{"mcp", "remove", "--scope", "user", "demo", "--transport="},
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
