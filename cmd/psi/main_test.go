package main

import (
	"bytes"
	"debug/buildinfo"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/testutil"
)

func TestBinarySmoke(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping binary smoke test in short mode")
	}

	binDir := t.TempDir()
	binPath := filepath.Join(binDir, "psi")
	if runtime.GOOS == "windows" {
		// CreateProcess only resolves names ending in .exe.
		binPath += ".exe"
	}

	// Build binary
	buildCmd := exec.Command("go", "build", "-o", binPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\nOutput: %s", err, string(out))
	}

	// A checkout build can succeed even if the documented go install path is wrong.
	info, err := buildinfo.ReadFile(binPath)
	if err != nil {
		t.Fatalf("read binary build info: %v", err)
	}
	const modulePath = "github.com/hypernewbie/psi"
	const installPath = modulePath + "/cmd/psi"
	if info.Path != installPath || info.Main.Path != modulePath {
		t.Fatalf("binary package = %q, module = %q; want %q and %q", info.Path, info.Main.Path, installPath, modulePath)
	}

	// 1. --version
	cmd := exec.Command(binPath, "--version")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("--version failed: %v\nOutput: %s", err, string(out))
	}
	// The report identifies the build: release, VCS stamp, and toolchain. Only the
	// line prefixes are asserted because the commit and toolchain vary per build.
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected three version lines, got %d: %q", len(lines), lines)
	}
	if lines[0] != "psi "+version {
		t.Errorf("expected first version line %q, got %q", "psi "+version, lines[0])
	}
	if !strings.HasPrefix(lines[1], "commit ") {
		t.Errorf("expected commit line, got %q", lines[1])
	}
	if !strings.HasPrefix(lines[2], "build ") {
		t.Errorf("expected build line, got %q", lines[2])
	}

	// 2. --help
	cmd = exec.Command(binPath, "--help")
	out, err = cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("--help failed: %v\nOutput: %s", err, string(out))
	}
	if !strings.Contains(string(out), "Usage:") {
		t.Errorf("expected help output containing 'Usage:', got: %s", string(out))
	}

	// Leave stdin disconnected even when the test binary runs in a terminal.
	for _, tc := range []struct {
		name   string
		args   []string
		code   int
		stdout string
		stderr string
	}{
		{"usage after separator", []string{"--", "usage"}, 1, "", "noninteractive input"},
		{"usage after flags", []string{"--provider", "zai", "usage"}, 1, "", "noninteractive input"},
		{"usage without arguments", []string{"usage"}, 2, "", "Usage: psi usage"},
		{"usage with empty profile", []string{"usage", "--provider", "zai", "--json"}, 1, `"code":"no_credential"`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), binPath, tc.args...)
			cmd.Env = testutil.ChildEnv(t.TempDir(), nil)
			stdout, err := cmd.Output()
			exit, ok := err.(*exec.ExitError)
			if !ok || exit.ExitCode() != tc.code {
				t.Fatalf("exit %v, want status %d", err, tc.code)
			}
			checkStream := func(name string, got []byte, want string) {
				if want == "" && len(got) != 0 {
					t.Errorf("expected empty %s, got %q", name, got)
				} else if !strings.Contains(string(got), want) {
					t.Errorf("%s = %q, want %q", name, got, want)
				}
			}
			checkStream("stdout", stdout, tc.stdout)
			checkStream("stderr", exit.Stderr, tc.stderr)
		})
	}

	t.Run("usage with closed stdout", func(t *testing.T) {
		// Close the reader before launch so the write always fails, regardless of scheduling.
		reader, writer, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer writer.Close()
		if err := reader.Close(); err != nil {
			t.Fatal(err)
		}
		var stderr bytes.Buffer
		cmd := exec.CommandContext(t.Context(), binPath, "usage", "--help")
		cmd.Env = testutil.ChildEnv(t.TempDir(), nil)
		cmd.Stdout, cmd.Stderr = writer, &stderr
		err = cmd.Run()
		if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 || stderr.String() != "psi usage: output failed\n" {
			t.Fatalf("closed stdout: exit %v, stderr %q", err, stderr.String())
		}
	})

	// 3. Bad flag should exit with code 1
	cmd = exec.Command(binPath, "--definitely-invalid-flag-12345")
	out, err = cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected error for bad flag, got nil. Output: %s", string(out))
	}
	if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != 1 {
		t.Errorf("expected exit code 1, got: %v", err)
	}
}

func TestBinaryDoesNotLinkGoleak(t *testing.T) {
	cmd := exec.Command("go", "list", "-deps", ".")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps failed: %v\nOutput: %s", err, string(out))
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, "goleak") {
			t.Fatalf("real binary must not depend on goleak: %s", line)
		}
	}
}
