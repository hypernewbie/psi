//go:build profile && unix

package app

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestProfileLogicalLaunchPath(t *testing.T) {
	dir, child := profileChild(t, "")
	if !child {
		return
	}
	actual := filepath.Join(dir, "actual")
	target := filepath.Join(actual, "child")
	if err := os.MkdirAll(target, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	// Getwd can preserve a logical PWD. The kernel resolves the link before
	// the parent component, so link/.. names actual, not dir.
	// In this isolated child, do not let a restrictive umask hide unsafe
	// creation modes for either the directory or the capture.
	oldMask := unix.Umask(0)
	defer unix.Umask(oldMask)
	p := startProfile(link+"/..", true)
	if p == nil || p.done == nil {
		t.Fatal("trace did not start under the logical launch path")
	}
	p.stop()
	if p.traceErr != nil {
		t.Fatal(p.traceErr)
	}
	profileDir := filepath.Join(actual, filepath.Base(p.dir))
	for _, path := range []string{profileDir, filepath.Join(profileDir, "trace.out")} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		// Neither group nor other users should have any access.
		if info.Mode().Perm()&0o077 != 0 {
			t.Fatalf("%s has public permissions %o", path, info.Mode().Perm())
		}
	}
}
