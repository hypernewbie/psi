//go:build acceptance && unix

package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func requireMCPHealthRow(t *testing.T, output, scope, name, transport, state string) {
	t.Helper()
	fields := strings.Fields(findMCPOutputRow(output, name))
	if len(fields) < 4 || fields[0] != scope || fields[2] != transport || fields[3] != state {
		t.Fatalf("want %s %s %s %s in listing:\n%s", scope, name, transport, state, output)
	}
}

// TestActualAppMCPListHealthAndTrust runs the built binary so the health
// check, child startup, and cleanup are verified outside the unit seam.
func TestActualAppMCPListHealthAndTrust(t *testing.T) {
	if *reviewBinary == "" {
		t.Skip("requires -psi-test-binary for the delivered executable")
	}
	base := t.TempDir()
	home := filepath.Join(base, "home")
	agentDir := filepath.Join(base, "agent")
	work := filepath.Join(base, "work")
	tmp := filepath.Join(base, "tmp")
	for _, dir := range []string{home, agentDir, work, tmp} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	fixture, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	cliEnv := managementTestEnv(home, agentDir, tmp)
	run := func(args ...string) []byte {
		t.Helper()
		command := exec.Command(*reviewBinary, args...)
		command.Dir, command.Env = work, cliEnv
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("psi %s failed: %v: %s", strings.Join(args, " "), err, output)
		}
		return output
	}
	run("mcp", "add", "--scope", "user", "--transport", "stdio", "demo", "--", fixture,
		"-test.run=^TestMCPManagementStdioFixture$", "--", mcpManagementFixtureArgument)
	marker := filepath.Join(base, "project-server-started")
	run("mcp", "add", "--scope", "project", "--transport", "stdio", "project-demo", "--", fixture,
		"-test.run=^TestMCPManagementStdioFixture$", "--", "project server", filepath.ToSlash(marker))

	untrusted := string(run("mcp", "list"))
	requireMCPHealthRow(t, untrusted, "user", "demo", "stdio", "ready")
	requireMCPHealthRow(t, untrusted, "project", "project-demo", "stdio", "untrusted")
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("untrusted project server started: %v", err)
	}

	trusted := true
	if err := newProjectTrustStore(agentDir).setMany([]projectTrustUpdate{{path: canonicalTrustPath(work), decision: &trusted}}); err != nil {
		t.Fatal(err)
	}
	trustedList := string(run("mcp"))
	requireMCPHealthRow(t, trustedList, "user", "demo", "stdio", "ready")
	requireMCPHealthRow(t, trustedList, "project", "project-demo", "stdio", "ready")
	if data, err := os.ReadFile(marker); err != nil || string(data) != "started" {
		t.Fatalf("trusted project server did not start: %v: %q", err, data)
	}
}

func TestActualAppMCPListTrustBoundary(t *testing.T) {
	if *reviewBinary == "" {
		t.Skip("requires -psi-test-binary for the delivered executable")
	}
	base := t.TempDir()
	home := filepath.Join(base, "home")
	agentDir := filepath.Join(base, "agent")
	work := filepath.Join(base, "work")
	tmp := filepath.Join(base, "tmp")
	for _, dir := range []string{home, agentDir, work, tmp, filepath.Join(work, ".pi")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), []byte(`{"mcp":{"allowProjectCommands":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fixture, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	stdioMarker := filepath.Join(base, "project-stdio-marker")
	interpolationMarker := filepath.Join(base, "project-interpolation-marker")
	quotedMarker := "'" + strings.ReplaceAll(interpolationMarker, "'", "'\\''") + "'"
	interpolation := "!printf mcp-interpolation-marker > " + quotedMarker + " && printf authorized"
	httpServer, requests := mcpListHTTPServer(t)
	writeMCPListConfig(t, filepath.Join(work, ".pi", "mcp.json"), map[string]any{
		"project-stdio": map[string]any{
			"type": "stdio", "command": fixture,
			"args":    []string{"-test.run=^TestMCPListStdioFixture$"},
			"env":     map[string]string{"PSI_MCP_LIST_HELPER": "1", "PSI_MCP_LIST_MARKER": stdioMarker},
			"timeout": 5,
		},
		"project-http": map[string]any{
			"type": "http", "url": httpServer.URL,
			"headers": map[string]string{"X-Run-Marker": interpolation},
			"timeout": 5,
		},
	})
	cliEnv := managementTestEnv(home, agentDir, tmp)
	run := func(args ...string) []byte {
		t.Helper()
		command := exec.Command(*reviewBinary, args...)
		command.Dir, command.Env = work, cliEnv
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("psi %s failed: %v: %s", strings.Join(args, " "), err, output)
		}
		return output
	}

	untrusted := string(run("mcp", "list"))
	requireMCPHealthRow(t, untrusted, "project", "project-stdio", "stdio", "untrusted")
	requireMCPHealthRow(t, untrusted, "project", "project-http", "http", "untrusted")
	for _, marker := range []string{stdioMarker, interpolationMarker, "mcp-interpolation-marker", "authorized"} {
		if strings.Contains(untrusted, marker) {
			t.Fatalf("untrusted list exposed %q:\n%s", marker, untrusted)
		}
	}
	if _, err := os.Stat(stdioMarker); !os.IsNotExist(err) {
		t.Fatalf("untrusted project stdio server started: %v", err)
	}
	if _, err := os.Stat(interpolationMarker); !os.IsNotExist(err) {
		t.Fatalf("untrusted project interpolation ran: %v", err)
	}
	if requests.Load() != 0 {
		t.Fatalf("untrusted project HTTP server received %d requests", requests.Load())
	}

	trusted := true
	if err := newProjectTrustStore(agentDir).setMany([]projectTrustUpdate{{path: canonicalTrustPath(work), decision: &trusted}}); err != nil {
		t.Fatal(err)
	}
	trustedList := string(run("mcp"))
	requireMCPHealthRow(t, trustedList, "project", "project-stdio", "stdio", "ready")
	requireMCPHealthRow(t, trustedList, "project", "project-http", "http", "ready")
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
		if strings.Contains(trustedList, marker) {
			t.Fatalf("trusted list exposed %q:\n%s", marker, trustedList)
		}
	}
}
