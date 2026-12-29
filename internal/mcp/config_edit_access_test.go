//go:build darwin || linux || windows

package mcp

import (
	"os"
	"testing"
)

func TestMCPConfigEditKeepsFileSpecificAccessControls(t *testing.T) {
	const original = `{"mcpServers":{"fixture":{"command":"fixture"}}}`
	dir := t.TempDir()
	path := writeTestFile(t, dir, "mcp.json", original)
	plain, err := readEditTarget(path, true)
	if err != nil {
		t.Fatal(err)
	}
	setConfigTestACL(t, path)
	protected, err := readEditTarget(path, true)
	if err != nil || protected.access == plain.access {
		t.Fatalf("file-specific access controls are not visible: %v", err)
	}

	if err := RemoveServer(t.Context(), path, "fixture"); ErrorClass(err) != "access" {
		t.Fatalf("remove returned %v, want refusal to drop the file-specific ACL", err)
	}
	after, err := readEditTarget(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if after.access != protected.access || after.info.Mode() != protected.info.Mode() || !os.SameFile(after.info, protected.info) {
		t.Fatal("refused edit changed the original file or its access controls")
	}
	assertFileBytes(t, path, []byte(original))

	// The access check refuses the edit while the stage is still open.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "mcp.json" {
		t.Fatalf("after access refusal, want only mcp.json, got %v", entries)
	}
}
