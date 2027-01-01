//go:build profile && windows && acceptance

package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProfileLongLaunchPath(t *testing.T) {
	dir, child := profileChild(t, "")
	if !child {
		return
	}
	// This acceptance check requires Windows long-path support. Exceed the
	// legacy MAX_PATH limit without exceeding the per-component limit.
	component := strings.Repeat("x", 90)
	cwd := filepath.Join(dir, component, component, component)
	if err := os.MkdirAll(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	p := startProfile(cwd, true, "")
	if p == nil || p.done == nil {
		t.Fatal("trace did not start in a long launch directory")
	}
	p.stop()
	if p.traceErr != nil {
		t.Fatal(p.traceErr)
	}
	if _, err := os.Stat(filepath.Join(p.dir, "trace.out")); err != nil {
		t.Fatal(err)
	}
}
