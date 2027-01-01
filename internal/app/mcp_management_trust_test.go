package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMCPManagementPathRefusesProjectDirectoryRedirect(t *testing.T) {
	root := t.TempDir()
	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(root, ".pi")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := mcpManagementPath("en", "project", root, filepath.Join(root, "agent")); err == nil {
		t.Fatal("redirected project .pi directory was accepted")
	}
	if _, err := os.Stat(filepath.Join(target, "mcp.json")); !os.IsNotExist(err) {
		t.Fatalf("redirected target changed: %v", err)
	}
}
