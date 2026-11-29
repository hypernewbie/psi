//go:build darwin || linux || windows

package mcp

import (
	"os"
	"testing"
)

func TestMCPConfigEditKeepsFileSpecificAccessControls(t *testing.T) {
	const original = `{"mcpServers":{"fixture":{"command":"fixture"}}}`
	path := writeTestFile(t, t.TempDir(), "mcp.json", original)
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
}
