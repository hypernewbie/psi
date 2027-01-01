//go:build profile && unix

package app

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestProfileLogicalLaunchPath(t *testing.T) {
	dir, child := profileChild(t, "")
	if !child {
		actual := filepath.Join(dir, "actual")
		var defaultCPU string
		for _, profileDir := range profilePaths(t, actual, "psi-profile-") {
			if _, err := os.Stat(filepath.Join(profileDir, "cpu.pprof")); err == nil {
				defaultCPU = filepath.Join(profileDir, "cpu.pprof")
			}
		}
		if defaultCPU == "" {
			t.Fatal("default CPU profile missing")
		}
		checkCPUProfile(t, os.Args[0], defaultCPU)
		checkCPUProfile(t, os.Args[0], filepath.Join(actual, "custom-captures", "custom.pprof"))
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
	// creation modes for either the directory or the captures.
	oldMask := unix.Umask(0)
	defer unix.Umask(oldMask)
	checkPrivate := func(path string) {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		// Neither group nor other users should have any access.
		if info.Mode().Perm()&0o077 != 0 {
			t.Fatalf("%s has public permissions %o", path, info.Mode().Perm())
		}
	}
	p := startProfile(link+"/..", true, "")
	if p == nil || p.done == nil {
		t.Fatal("trace did not start under the logical launch path")
	}
	p.stop()
	if p.traceErr != nil {
		t.Fatal(p.traceErr)
	}
	profileDir := filepath.Join(actual, filepath.Base(p.dir))
	checkRegularFiles(t, profileDir, "trace.out", "cpu.pprof")
	for _, path := range []string{profileDir, filepath.Join(profileDir, "trace.out"), filepath.Join(profileDir, "cpu.pprof")} {
		checkPrivate(path)
	}

	customDir := filepath.Join(actual, "custom-captures")
	if err := os.Mkdir(customDir, 0700); err != nil {
		t.Fatal(err)
	}
	p2 := startProfile(link+"/..", true, filepath.Join("custom-captures", "custom.pprof"))
	if p2 == nil || p2.done == nil {
		t.Fatal("trace did not start for the custom path")
	}
	secondDir := filepath.Join(actual, filepath.Base(p2.dir))
	partial := filepath.Join(customDir, "custom.pprof.partial")
	for _, path := range []string{
		secondDir,
		filepath.Join(secondDir, "trace.out.partial"),
		customDir,
		partial,
	} {
		checkPrivate(path)
	}
	checkRegularFiles(t, secondDir, "trace.out.partial")
	checkRegularFiles(t, customDir, "custom.pprof.partial")
	if _, err := os.Stat(filepath.Join(secondDir, "cpu.pprof.partial")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("custom path created a default CPU stage: %v", err)
	}
	p2.stop()
	if p2.traceErr != nil {
		t.Fatal(p2.traceErr)
	}
	checkRegularFiles(t, secondDir, "trace.out")
	checkRegularFiles(t, customDir, "custom.pprof")
	for _, path := range []string{
		filepath.Join(secondDir, "trace.out"),
		filepath.Join(customDir, "custom.pprof"),
	} {
		checkPrivate(path)
	}
}

func TestProfileCPUSymlinkDestination(t *testing.T) {
	dir := t.TempDir()
	p := testProfileDir(t, dir)
	defer p.stop()
	captures := filepath.Join(dir, "captures")
	if err := os.Mkdir(captures, 0700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(dir, "sentinel")
	writeAppFile(t, sentinel, "keep")
	link := filepath.Join(captures, "cpu.pprof")
	if err := os.Symlink(sentinel, link); err != nil {
		t.Fatal(err)
	}
	target, err := resolveCPUProfileTarget(dir, filepath.Join("captures", "cpu.pprof"))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.startCPU(target); !errors.Is(err, os.ErrExist) {
		t.Fatalf("existing symlink error = %v", err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("existing symlink changed: %v %v", info, err)
	}
	if data, err := os.ReadFile(sentinel); err != nil || string(data) != "keep" {
		t.Fatalf("symlink target changed: %q %v", data, err)
	}
	if _, err := os.Stat(link + ".partial"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("existing symlink created a stage: %v", err)
	}
	dangling := filepath.Join(captures, "dangling.pprof")
	missing := filepath.Join(dir, "missing-target")
	if err := os.Symlink(missing, dangling); err != nil {
		t.Fatal(err)
	}
	target, err = resolveCPUProfileTarget(dir, filepath.Join("captures", "dangling.pprof"))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.startCPU(target); !errors.Is(err, os.ErrExist) {
		t.Fatalf("dangling symlink error = %v", err)
	}
	if info, err := os.Lstat(dangling); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("dangling symlink changed: %v %v", info, err)
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dangling symlink target created: %v", err)
	}
	if _, err := os.Stat(dangling + ".partial"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dangling symlink created a stage: %v", err)
	}
}
