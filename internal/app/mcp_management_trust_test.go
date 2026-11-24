package app

import (
	"os"
	"path/filepath"
	"testing"
)

// A folder with no trust-gated resources skips the startup prompt. That
// shortcut must not authorize an MCP file that appears later, so only an
// explicit trust decision may activate project MCP servers.
func TestProjectMCPTrustDoesNotUseNoResourceShortcut(t *testing.T) {
	dir := t.TempDir()
	work := filepath.Join(dir, "project")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	agentDir := filepath.Join(dir, "agent")
	decision, err := resolveProjectTrust(Options{}, work, agentDir, "ask", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if decision != projectPromptSkipped {
		t.Fatalf("trust decision for an empty project = %v, want the skipped-prompt shortcut", decision)
	}
	cases := []struct {
		name      string
		options   Options
		defaultTT string
		trusted   bool
	}{
		{name: "no resources skips prompt", defaultTT: "ask"},
		{name: "default allow", defaultTT: "always", trusted: true},
		{name: "default deny", defaultTT: "never"},
		{name: "explicit allow", options: Options{AllowProj: true}, defaultTT: "ask", trusted: true},
		{name: "explicit deny", options: Options{DenyProj: true}, defaultTT: "always"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			decision, err := resolveProjectTrust(tc.options, work, agentDir, tc.defaultTT, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			r := &runtime{projectTrust: decision}
			if got := r.projectMCPTrusted(); got != tc.trusted {
				t.Fatalf("project MCP trusted = %v, want %v (decision %v)", got, tc.trusted, decision)
			}
		})
	}
}

func TestMCPManagementPathRefusesProjectDirectoryRedirect(t *testing.T) {
	root := t.TempDir()
	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(root, ".pi")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := mcpManagementPath("project", root, filepath.Join(root, "agent")); err == nil {
		t.Fatal("redirected project .pi directory was accepted")
	}
	if _, err := os.Stat(filepath.Join(target, "mcp.json")); !os.IsNotExist(err) {
		t.Fatalf("redirected target changed: %v", err)
	}
}
