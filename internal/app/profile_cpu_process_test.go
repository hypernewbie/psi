//go:build profile && (unix || windows)

package app

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func profileRPCCustom(t *testing.T, work, operand string, stderr *bytes.Buffer) {
	t.Helper()
	_, out, err := runProfileProcessIn(t, work, stderr, "--mode", "rpc", "--deny-project", "--no-session", "--no-tools", "--cpu-profile", operand)
	if err != nil {
		t.Fatalf("rpc: %v\n%s", err, stderr.String())
	}
	checkProfileRPCResponse(t, out)
}

func TestProfileRPCCustomPath(t *testing.T) {
	for _, tc := range []struct {
		name     string
		parent   string
		relative bool
	}{
		{name: "relative", parent: "captures", relative: true},
		{name: "absolute", parent: "captures-abs", relative: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			parent := filepath.Join(work, tc.parent)
			if err := os.Mkdir(parent, 0700); err != nil {
				t.Fatal(err)
			}
			operand := filepath.Join(tc.parent, "cpu-custom.pprof")
			if !tc.relative {
				operand = filepath.Join(parent, "cpu-custom.pprof")
			}
			var stderr bytes.Buffer
			_, out, err := runProfileProcessIn(t, work, &stderr, "--mode", "rpc", "--deny-project", "--no-session", "--no-tools", "--cpu-profile", operand)
			if err != nil {
				t.Fatalf("rpc: %v\n%s", err, stderr.String())
			}
			checkProfileRPCResponse(t, out)
			if strings.Contains(stderr.String(), "Profiling error:") || !strings.Contains(stderr.String(), "Profiling directory:") {
				t.Fatalf("unexpected stderr: %q", stderr.String())
			}
			checkCustomCaptures(t, work, filepath.Join(parent, "cpu-custom.pprof"), nil)
		})
	}
}

func TestProfileRPCCPUErrors(t *testing.T) {
	fresh := func(t *testing.T) string {
		t.Helper()
		work, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return work
	}
	t.Run("existing final", func(t *testing.T) {
		work := fresh(t)
		captures := filepath.Join(work, "captures")
		if err := os.Mkdir(captures, 0700); err != nil {
			t.Fatal(err)
		}
		final := filepath.Join(captures, "cpu-custom.pprof")
		writeAppFile(t, final, "existing final")
		var stderr bytes.Buffer
		profileRPCCustom(t, work, filepath.Join("captures", "cpu-custom.pprof"), &stderr)
		if !strings.Contains(stderr.String(), "Profiling error:") || !strings.Contains(stderr.String(), "CPU profile destination") {
			t.Fatalf("unexpected stderr: %q", stderr.String())
		}
		if data, err := os.ReadFile(final); err != nil || string(data) != "existing final" {
			t.Fatalf("existing final changed: %q %v", data, err)
		}
		checkRegularFiles(t, captures, "cpu-custom.pprof")
		dir := checkCaptureDir(t, work, "trace.out")
		checkTrace(t, filepath.Join(dir, "trace.out"))
	})
	t.Run("existing stage", func(t *testing.T) {
		work := fresh(t)
		captures := filepath.Join(work, "captures")
		if err := os.Mkdir(captures, 0700); err != nil {
			t.Fatal(err)
		}
		stage := filepath.Join(captures, "cpu-custom.pprof.partial")
		writeAppFile(t, stage, "existing stage")
		var stderr bytes.Buffer
		profileRPCCustom(t, work, filepath.Join("captures", "cpu-custom.pprof"), &stderr)
		if !strings.Contains(stderr.String(), "Profiling error:") || !strings.Contains(stderr.String(), "cpu-custom.pprof.partial") {
			t.Fatalf("unexpected stderr: %q", stderr.String())
		}
		if data, err := os.ReadFile(stage); err != nil || string(data) != "existing stage" {
			t.Fatalf("existing stage changed: %q %v", data, err)
		}
		checkRegularFiles(t, captures, "cpu-custom.pprof.partial")
		if _, err := os.Stat(filepath.Join(captures, "cpu-custom.pprof")); !os.IsNotExist(err) {
			t.Fatalf("stage collision created a final: %v", err)
		}
		dir := checkCaptureDir(t, work, "trace.out")
		checkTrace(t, filepath.Join(dir, "trace.out"))
	})
	t.Run("existing destination directory", func(t *testing.T) {
		work := fresh(t)
		captures := filepath.Join(work, "captures")
		if err := os.Mkdir(captures, 0700); err != nil {
			t.Fatal(err)
		}
		finalDir := filepath.Join(captures, "target-dir")
		if err := os.Mkdir(finalDir, 0700); err != nil {
			t.Fatal(err)
		}
		var stderr bytes.Buffer
		profileRPCCustom(t, work, filepath.Join("captures", "target-dir"), &stderr)
		if !strings.Contains(stderr.String(), "Profiling error:") {
			t.Fatalf("unexpected stderr: %q", stderr.String())
		}
		if info, err := os.Stat(finalDir); err != nil || !info.IsDir() {
			t.Fatalf("destination directory changed: %v %v", info, err)
		}
		if _, err := os.Stat(finalDir + ".partial"); !os.IsNotExist(err) {
			t.Fatalf("destination directory created a stage: %v", err)
		}
		dir := checkCaptureDir(t, work, "trace.out")
		checkTrace(t, filepath.Join(dir, "trace.out"))
	})
	t.Run("missing parent", func(t *testing.T) {
		work := fresh(t)
		var stderr bytes.Buffer
		profileRPCCustom(t, work, filepath.Join("missing-parent", "cpu.pprof"), &stderr)
		if !strings.Contains(stderr.String(), "Profiling error:") {
			t.Fatalf("unexpected stderr: %q", stderr.String())
		}
		if _, err := os.Stat(filepath.Join(work, "missing-parent")); !os.IsNotExist(err) {
			t.Fatalf("missing parent was created: %v", err)
		}
		dir := checkCaptureDir(t, work, "trace.out")
		checkTrace(t, filepath.Join(dir, "trace.out"))
	})
	t.Run("parent is a file", func(t *testing.T) {
		work := fresh(t)
		writeAppFile(t, filepath.Join(work, "not-a-dir"), "parent file")
		var stderr bytes.Buffer
		profileRPCCustom(t, work, filepath.Join("not-a-dir", "cpu.pprof"), &stderr)
		if !strings.Contains(stderr.String(), "Profiling error:") {
			t.Fatalf("unexpected stderr: %q", stderr.String())
		}
		if data, err := os.ReadFile(filepath.Join(work, "not-a-dir")); err != nil || string(data) != "parent file" {
			t.Fatalf("parent file changed: %q %v", data, err)
		}
		dir := checkCaptureDir(t, work, "trace.out")
		checkTrace(t, filepath.Join(dir, "trace.out"))
	})
}
