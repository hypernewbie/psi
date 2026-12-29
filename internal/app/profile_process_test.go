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

	"github.com/hypernewbie/psi/internal/testutil"
)

// Do not glob the parent path: temp directories can contain pattern characters.
func profilePaths(t *testing.T, dir, prefix string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), prefix) {
			paths = append(paths, filepath.Join(dir, entry.Name()))
		}
	}
	return paths
}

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
	// Both tools read local files. Do not inherit the developer's profile
	// or let Go select and download another toolchain for the repository.
	home := t.TempDir()
	// Go can build trace and pprof on demand. Reuse the build cache rather
	// than recompiling the tools for each capture in a fresh home.
	cache := os.Getenv("GOCACHE")
	if cache == "" {
		if dir, err := os.UserCacheDir(); err == nil {
			cache = filepath.Join(dir, "go-build")
		}
	}
	cmd.Env = testutil.ChildEnv(home, map[string]string{
		"GOCACHE": cache, "GOENV": "off", "GOWORK": "off",
		"GOPROXY": "off", "GOTOOLCHAIN": "local",
		"TMPDIR": home, "TMP": home, "TEMP": home,
	})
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
