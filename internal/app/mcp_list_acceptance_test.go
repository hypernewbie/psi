//go:build acceptance && unix

package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func mcpListRunner(t *testing.T, work, agentDir string) func(...string) string {
	t.Helper()
	if *reviewBinary == "" {
		t.Skip("requires -psi-test-binary for the delivered executable")
	}
	env := managementTestEnv(t.TempDir(), agentDir, t.TempDir())
	return func(args ...string) string {
		t.Helper()
		command := exec.CommandContext(t.Context(), *reviewBinary, args...)
		command.Dir, command.Env = work, env
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("psi %s failed: %v: %s", strings.Join(args, " "), err, output)
		}
		return string(output)
	}
}

func TestActualAppMCPListHealthAndTrust(t *testing.T) {
	work, agentDir := t.TempDir(), t.TempDir()
	run := mcpListRunner(t, work, agentDir)
	fixture, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "project-server-started")
	run("mcp", "add", "--scope", "user", "--transport", "stdio", "demo", "--", fixture,
		"-test.run=^TestMCPManagementStdioFixture$", "--", mcpManagementFixtureArgument)
	run("mcp", "add", "--scope", "project", "--transport", "stdio", "project-demo", "--", fixture,
		"-test.run=^TestMCPManagementStdioFixture$", "--", "project server", marker)

	untrusted := run("mcp", "list")
	requireMCPHealthRow(t, untrusted, "user", "demo", "stdio", "ready")
	requireMCPHealthRow(t, untrusted, "project", "project-demo", "stdio", "untrusted")
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("untrusted project server started: %v", err)
	}

	trustMCPProject(t, work, agentDir)
	trusted := run("mcp")
	requireMCPHealthRow(t, trusted, "user", "demo", "stdio", "ready")
	requireMCPHealthRow(t, trusted, "project", "project-demo", "stdio", "ready")
	if data, err := os.ReadFile(marker); err != nil || string(data) != "started" {
		t.Fatalf("trusted project server did not start: %v: %q", err, data)
	}
}

func TestActualAppMCPListTrustBoundary(t *testing.T) {
	work, agentDir := t.TempDir(), t.TempDir()
	run := mcpListRunner(t, work, agentDir)
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"mcp":{"allowProjectCommands":true}}`)
	fixture, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	stdioMarker := filepath.Join(base, "project-stdio-marker")
	interpolationMarker := filepath.Join(base, "project-interpolation-marker")
	quotedMarker := "'" + strings.ReplaceAll(interpolationMarker, "'", "'\\''") + "'"
	interpolation := "!printf mcp-interpolation-marker > " + quotedMarker + " && printf authorized"
	httpServer, requests := mcpListHTTPServer(t)
	writeMCPListConfig(t, filepath.Join(work, ".pi", "mcp.json"), map[string]any{
		"project-stdio": map[string]any{
			"command": fixture,
			"args":    []string{"-test.run=^TestMCPListStdioFixture$"},
			"env":     map[string]string{"PSI_MCP_LIST_HELPER": "1", "PSI_MCP_LIST_MARKER": stdioMarker},
		},
		"project-http": map[string]any{
			"url":     httpServer.URL,
			"headers": map[string]string{"X-Run-Marker": interpolation},
		},
	})

	untrusted := run("mcp", "list")
	requireMCPHealthRow(t, untrusted, "project", "project-stdio", "stdio", "untrusted")
	requireMCPHealthRow(t, untrusted, "project", "project-http", "http", "untrusted")
	for _, path := range []string{stdioMarker, interpolationMarker} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("unexpected untrusted marker %s: %v", path, err)
		}
	}
	if requests.Load() != 0 {
		t.Fatalf("untrusted project HTTP server received %d requests", requests.Load())
	}

	trustMCPProject(t, work, agentDir)
	trusted := run("mcp")
	requireMCPHealthRow(t, trusted, "project", "project-stdio", "stdio", "ready")
	requireMCPHealthRow(t, trusted, "project", "project-http", "http", "ready")
	if data, err := os.ReadFile(stdioMarker); err != nil || string(data) != "started" {
		t.Fatalf("trusted project stdio marker = %q, %v", data, err)
	}
	if data, err := os.ReadFile(interpolationMarker); err != nil || string(data) != "mcp-interpolation-marker" {
		t.Fatalf("trusted interpolation marker = %q, %v", data, err)
	}
	if requests.Load() == 0 {
		t.Fatal("trusted project HTTP server was not checked")
	}
	for _, marker := range []string{stdioMarker, interpolationMarker, "mcp-interpolation-marker", "authorized"} {
		if strings.Contains(untrusted, marker) || strings.Contains(trusted, marker) {
			t.Fatalf("listing exposed %q", marker)
		}
	}
}
