package mcp

import (
	"os/exec"
	"testing"
)

func setConfigTestACL(t *testing.T, path string) {
	t.Helper()
	if output, err := exec.CommandContext(t.Context(), "/bin/chmod", "+a", "everyone deny execute", path).CombinedOutput(); err != nil {
		t.Fatalf("set file-specific ACL: %v: %s", err, output)
	}
}
