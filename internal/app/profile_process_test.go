//go:build unix || windows

package app

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func checkTrace(t *testing.T, path string) {
	t.Helper()
	data := profileTool(t, "trace", "-pprof=sched", path)
	sched := filepath.Join(t.TempDir(), "sched.pprof")
	if err := os.WriteFile(sched, data, 0600); err != nil {
		t.Fatal(err)
	}
	profileTool(t, "pprof", "-top", sched)
}

func profileTool(t *testing.T, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", append([]string{"tool"}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	// A scheduler profile converted from a trace has no binary mapping.
	missingMapping := len(args) == 3 && args[0] == "pprof" && filepath.Base(args[2]) == "sched.pprof" && strings.TrimSpace(stderr.String()) == "Main binary filename not available."
	if err != nil || len(data) == 0 || stderr.Len() != 0 && !missingMapping {
		t.Fatalf("go tool %v: %v: %s", args, err, stderr.String())
	}
	return data
}
