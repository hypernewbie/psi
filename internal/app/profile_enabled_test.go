//go:build profile && (unix || windows)

package app

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"runtime/trace"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/terminal"
)

const expectProfile = true

// Trace ownership, sampling and forced GC counts are process-wide. Run only
// the named case in a fresh process, then analyze files in the parent.
func profileChild(t *testing.T, debug string) (dir string, child bool) {
	t.Helper()
	selection := "^" + t.Name() + "$"
	if os.Getenv("PSI_PROFILE_TEST_CHILD") == t.Name() && flag.Lookup("test.run").Value.String() == selection {
		work, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		return work, true
	}
	dir = t.TempDir()
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "tmp"), 0700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run="+selection)
	cmd.Dir = dir
	cmd.Env = append(appTestEnv(home, filepath.Join(home, "agent")), "USERPROFILE="+home, "APPDATA="+home, "PSI_PROFILE_TEST_CHILD="+t.Name(), "GODEBUG="+debug)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("profile child: %v: %s", err, out)
	}
	return dir, false
}

func heapCommand(t *testing.T, p *runProfile, wantGC uint32) string {
	t.Helper()
	r := &runtime{profile: p}
	var out bytes.Buffer
	var before, after goruntime.MemStats
	goruntime.ReadMemStats(&before)
	quit, err := r.command(&terminal.Command{Name: "heap"}, &out)
	goruntime.ReadMemStats(&after)
	if err != nil || quit || after.NumForcedGC-before.NumForcedGC != wantGC {
		t.Fatalf("heap: quit=%v err=%v forced=%d output=%q", quit, err, after.NumForcedGC-before.NumForcedGC, out.String())
	}
	if wantGC == 0 {
		if !strings.HasPrefix(out.String(), "Profiling ") || strings.Contains(out.String(), "Heap saved:") {
			t.Fatalf("false success: %q", out.String())
		}
		return ""
	}
	path, err := strconv.Unquote(strings.TrimSpace(strings.TrimPrefix(out.String(), "Heap saved: ")))
	if err != nil || filepath.Dir(path) != p.dir || !strings.HasSuffix(path, ".pprof") {
		t.Fatalf("heap output: %q", out.String())
	}
	return path
}

func testProfileDir(t *testing.T, dir string) *runProfile {
	t.Helper()
	p, err := openProfileDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestProfileRPCStartupFailure(t *testing.T) {
	dir, child := profileChild(t, "")
	if !child {
		dirs := profilePaths(t, dir, "psi-profile-")
		if len(dirs) != 1 {
			t.Fatalf("expected one profiling directory, got %v", dirs)
		}
		checkRegularFiles(t, dirs[0], "trace.out", "cpu.pprof")
		checkTrace(t, filepath.Join(dirs[0], "trace.out"))
		checkCPUProfile(t, os.Args[0], filepath.Join(dirs[0], "cpu.pprof"))
		return
	}
	// Settings are the first fallible step after RPC starts the captures.
	agent := t.TempDir()
	t.Setenv("PSI_CODING_AGENT_DIR", agent)
	writeAppFile(t, filepath.Join(agent, "settings.json"), "{")
	err := Run([]string{"--mode", "rpc", "--no-session", "--deny-project"}, "test")
	if err == nil || !strings.Contains(err.Error(), "malformed JSON") {
		t.Fatalf("expected settings error, got %v", err)
	}
	if trace.IsEnabled() {
		t.Fatal("RPC startup failure left tracing active")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), "psi-profile-") {
		t.Fatalf("expected one profiling directory, got %v, %v", entries, err)
	}
	checkRegularFiles(t, filepath.Join(dir, entries[0].Name()), "trace.out", "cpu.pprof")
}

func TestProfileLifecycle(t *testing.T) {
	dir, child := profileChild(t, "")
	if !child {
		// Analysis must not depend on the caller's Go settings.
		t.Setenv("GOTOOLCHAIN", "invalid")
		checkTrace(t, filepath.Join(dir, "trace.out"))
		checkTrace(t, filepath.Join(dir, "owner.out"))
		heaps := profilePaths(t, dir, "heap-")
		if len(heaps) != 2 {
			t.Fatalf("heaps %v", heaps)
		}
		for _, path := range heaps {
			profileTool(t, "pprof", "-top", os.Args[0], path)
		}
		return
	}
	p := testProfileDir(t, dir)
	f, err := os.Create(filepath.Join(dir, "trace.out.partial"))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.record(&capture{file: f}, 1); err != nil {
		t.Fatal(err)
	}
	trace.Log(t.Context(), "profile", "soft stop")
	<-p.done
	if p.traceErr != nil {
		t.Fatal(p.traceErr)
	}
	heapCommand(t, p, 1)
	p.stop()
	owner, err := os.Create(filepath.Join(dir, "owner.out"))
	if err != nil {
		t.Fatal(err)
	}
	if err := trace.Start(owner); err != nil {
		t.Fatal(err)
	}
	// A repeated shutdown after a soft stop must not stop a newer trace.
	p.stop()
	if !trace.IsEnabled() {
		t.Fatal("previous owner stopped the new trace")
	}
	other := testProfileDir(t, dir)
	partial, err := os.CreateTemp(dir, "second-*.partial")
	if err != nil {
		t.Fatal(err)
	}
	failed := &failingCapture{File: partial, closeErr: io.ErrClosedPipe}
	startErr := other.record(&capture{file: failed}, traceSoftLimit)
	other.stop()
	if !errors.Is(startErr, failed.closeErr) || failed.closed != 1 {
		t.Fatalf("failed start: %v, closes=%d", startErr, failed.closed)
	}
	if !trace.IsEnabled() {
		t.Fatal("stopped another owner")
	}
	trace.Log(t.Context(), "profile", "still active")
	heapCommand(t, other, 1)
	trace.Stop()
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestProfileCPULifecycle(t *testing.T) {
	dir, child := profileChild(t, "")
	if !child {
		heaps := profilePaths(t, dir, "heap-")
		if len(heaps) != 1 {
			t.Fatalf("heaps %v", heaps)
		}
		profileTool(t, "pprof", "-top", "-inuse_space", os.Args[0], heaps[0])
		checkCPUProfile(t, os.Args[0], filepath.Join(dir, "cpu.pprof"))
		if _, err := os.Stat(filepath.Join(dir, "cpu.pprof.partial")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("finalization left a CPU stage: %v", err)
		}
		return
	}
	p := testProfileDir(t, dir)
	if err := p.startCPU(p.defaultCPUTarget()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "cpu.pprof.partial")); err != nil {
		p.stop()
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "cpu.pprof")); !errors.Is(err, os.ErrNotExist) {
		p.stop()
		t.Fatalf("CPU profile published before stop: %v", err)
	}
	heapCommand(t, p, 1)
	second := testProfileDir(t, t.TempDir())
	secondTarget := second.defaultCPUTarget()
	if err := second.startCPU(secondTarget); err == nil {
		second.stop()
		p.stop()
		t.Fatal("started a second CPU profiler")
	}
	if _, err := os.Stat(secondTarget.final + ".partial"); err != nil {
		p.stop()
		t.Fatalf("failed CPU start did not leave its stage: %v", err)
	}
	if err := os.Remove(secondTarget.final + ".partial"); err != nil {
		p.stop()
		t.Fatalf("failed CPU start left an open stage: %v", err)
	}
	second.stop()
	third := testProfileDir(t, t.TempDir())
	if err := third.startCPU(third.defaultCPUTarget()); err == nil {
		third.stop()
		p.stop()
		t.Fatal("stopping a failed owner stopped the active CPU profiler")
	}
	third.stop()
	p.stop()
	if _, err := os.Stat(filepath.Join(dir, "cpu.pprof.partial")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("shutdown left a CPU stage: %v", err)
	}
	p.stop()
	fourth := testProfileDir(t, t.TempDir())
	if err := fourth.startCPU(fourth.defaultCPUTarget()); err != nil {
		t.Fatal(err)
	}
	p.stop()
	fifth := testProfileDir(t, t.TempDir())
	if err := fifth.startCPU(fifth.defaultCPUTarget()); err == nil {
		fifth.stop()
		fourth.stop()
		t.Fatal("repeated shutdown stopped a newer CPU profiler")
	}
	fifth.stop()
	fourth.stop()
}

func TestProfileTraceStartupFailureKeepsCPU(t *testing.T) {
	dir, child := profileChild(t, "")
	if !child {
		checkRegularFiles(t, dir, "cpu.pprof", "trace.out.partial")
		if data, err := os.ReadFile(filepath.Join(dir, "trace.out.partial")); err != nil || string(data) != "existing trace stage" {
			t.Fatalf("existing trace stage changed: %q %v", data, err)
		}
		checkCPUProfile(t, os.Args[0], filepath.Join(dir, "cpu.pprof"))
		return
	}
	if err := os.WriteFile(filepath.Join(dir, "trace.out.partial"), []byte("existing trace stage"), 0600); err != nil {
		t.Fatal(err)
	}
	p := testProfileDir(t, dir)
	if err := p.startTrace(); !errors.Is(err, os.ErrExist) {
		p.stop()
		t.Fatalf("trace start with existing stage: %v", err)
	}
	if p.done != nil {
		p.stop()
		t.Fatal("trace started despite its stage collision")
	}
	if err := p.startCPU(p.defaultCPUTarget()); err != nil {
		t.Fatal(err)
	}
	p.stop()
}

func TestProfileCPUStartFailureKeepsTrace(t *testing.T) {
	dir, child := profileChild(t, "")
	if !child {
		checkRegularFiles(t, dir, "trace.out", "cpu.pprof")
		if data, err := os.ReadFile(filepath.Join(dir, "cpu.pprof")); err != nil || string(data) != "existing final cpu" {
			t.Fatalf("existing CPU destination changed: %q %v", data, err)
		}
		checkTrace(t, filepath.Join(dir, "trace.out"))
		return
	}
	p := testProfileDir(t, dir)
	if err := p.startTrace(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cpu.pprof"), []byte("existing final cpu"), 0600); err != nil {
		p.stop()
		t.Fatal(err)
	}
	if err := p.startCPU(p.defaultCPUTarget()); !errors.Is(err, os.ErrExist) {
		p.stop()
		t.Fatalf("CPU start with existing final: %v", err)
	}
	if !trace.IsEnabled() || p.done == nil {
		p.stop()
		t.Fatal("CPU start failure stopped tracing")
	}
	trace.Log(t.Context(), "profile", "CPU start failure")
	p.stop()
	if p.traceErr != nil {
		t.Fatal(p.traceErr)
	}
}

func TestProfileCPUSurvivesTraceSoftStop(t *testing.T) {
	dir, child := profileChild(t, "")
	if !child {
		checkRegularFiles(t, dir, "trace.out", "cpu.pprof")
		checkTrace(t, filepath.Join(dir, "trace.out"))
		checkCPUProfile(t, os.Args[0], filepath.Join(dir, "cpu.pprof"))
		return
	}
	p := testProfileDir(t, dir)
	if err := p.startCPU(p.defaultCPUTarget()); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, "trace.out.partial"))
	if err != nil {
		p.stop()
		t.Fatal(err)
	}
	if err := p.record(&capture{file: f}, 1); err != nil {
		p.stop()
		t.Fatal(err)
	}
	trace.Log(t.Context(), "profile", "soft stop")
	<-p.done
	if p.traceErr != nil {
		p.stop()
		t.Fatal(p.traceErr)
	}
	if _, err := os.Stat(filepath.Join(dir, "cpu.pprof.partial")); err != nil {
		p.stop()
		t.Fatalf("trace soft stop ended CPU sampling: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "cpu.pprof")); !errors.Is(err, os.ErrNotExist) {
		p.stop()
		t.Fatalf("CPU profile published before orderly stop: %v", err)
	}
	other := testProfileDir(t, t.TempDir())
	if err := other.startCPU(other.defaultCPUTarget()); err == nil {
		other.stop()
		p.stop()
		t.Fatal("trace soft stop released CPU ownership")
	}
	other.stop()
	p.stop()
}

func TestProfileCPUCustomTarget(t *testing.T) {
	dir, child := profileChild(t, "")
	if !child {
		captures := filepath.Join(dir, "captures")
		checkRegularFiles(t, captures, "custom.pprof")
		checkCPUProfile(t, os.Args[0], filepath.Join(captures, "custom.pprof"))
		absParent := filepath.Join(dir, "abs-parent")
		checkRegularFiles(t, absParent, "absolute.pprof")
		checkCPUProfile(t, os.Args[0], filepath.Join(absParent, "absolute.pprof"))
		heaps := profilePaths(t, dir, "heap-")
		if len(heaps) != 1 {
			t.Fatalf("heaps %v", heaps)
		}
		profileTool(t, "pprof", "-top", "-inuse_space", os.Args[0], heaps[0])
		if _, err := os.Stat(filepath.Join(dir, "cpu.pprof")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("default CPU profile created: %v", err)
		}
		return
	}
	captures := filepath.Join(dir, "captures")
	if err := os.Mkdir(captures, 0700); err != nil {
		t.Fatal(err)
	}
	absParent := filepath.Join(dir, "abs-parent")
	if err := os.Mkdir(absParent, 0700); err != nil {
		t.Fatal(err)
	}
	p := testProfileDir(t, dir)
	relTarget, err := resolveCPUProfileTarget(dir, filepath.Join("captures", "custom.pprof"))
	if err != nil {
		t.Fatal(err)
	}
	if relTarget.final != filepath.Join(captures, "custom.pprof") || relTarget.parent.path != captures {
		t.Fatalf("relative target: %+v", relTarget)
	}
	if err := p.startCPU(relTarget); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(relTarget.final + ".partial"); err != nil {
		p.stop()
		t.Fatal(err)
	}
	if _, err := os.Stat(relTarget.final); !errors.Is(err, os.ErrNotExist) {
		p.stop()
		t.Fatalf("custom final published early: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "cpu.pprof.partial")); !errors.Is(err, os.ErrNotExist) {
		p.stop()
		t.Fatal("default CPU stage created for custom target")
	}
	heapCommand(t, p, 1)
	p.stop()
	if _, err := os.Stat(relTarget.final); err != nil {
		t.Fatal(err)
	}
	absFinal := filepath.Join(absParent, "absolute.pprof")
	absTarget, err := resolveCPUProfileTarget(dir, absFinal)
	if err != nil {
		t.Fatal(err)
	}
	if absTarget.final != absFinal || absTarget.parent.path != absParent {
		t.Fatalf("absolute target: %+v", absTarget)
	}
	if err := p.startCPU(absTarget); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(absFinal + ".partial"); err != nil {
		p.stop()
		t.Fatal(err)
	}
	p.stop()
	if _, err := os.Stat(absFinal); err != nil {
		t.Fatal(err)
	}
}

// orderedCaptureFile reports its close order without timing assumptions.
type orderedCaptureFile struct {
	captureFile
	events chan<- string
	label  string
}

func (f *orderedCaptureFile) Close() error {
	err := f.captureFile.Close()
	f.events <- f.label
	return err
}

func TestProfileCPUStopsBeforeTrace(t *testing.T) {
	dir, child := profileChild(t, "")
	if !child {
		checkRegularFiles(t, dir, "trace.out", "cpu.pprof")
		return
	}
	p := testProfileDir(t, dir)
	if err := p.startCPU(p.defaultCPUTarget()); err != nil {
		t.Fatal(err)
	}
	events := make(chan string, 2)
	p.cpu.capture.file = &orderedCaptureFile{captureFile: p.cpu.capture.file, events: events, label: "cpu"}
	f, err := os.OpenFile(filepath.Join(dir, "trace.out.partial"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		p.stop()
		t.Fatal(err)
	}
	traceFile := &orderedCaptureFile{captureFile: f, events: events, label: "trace"}
	if err := p.record(&capture{file: traceFile}, traceSoftLimit); err != nil {
		p.stop()
		t.Fatal(err)
	}
	p.stop()
	if p.traceErr != nil {
		t.Fatal(p.traceErr)
	}
	if len(events) != 2 {
		t.Fatalf("capture close events = %d, want 2", len(events))
	}
	if first, second := <-events, <-events; first != "cpu" || second != "trace" {
		t.Fatalf("capture close order = [%s %s], want [cpu trace]", first, second)
	}
	checkRegularFiles(t, dir, "trace.out", "cpu.pprof")
}

func TestProfileCPUPathErrors(t *testing.T) {
	dir := t.TempDir()
	p := testProfileDir(t, dir)
	defer p.stop()
	for _, operand := range []string{"", "captures" + string(os.PathSeparator)} {
		if _, err := resolveCPUProfileTarget(dir, operand); !errors.Is(err, errCPUProfilePath) {
			t.Errorf("resolveCPUProfileTarget(%q) = %v, want errCPUProfilePath", operand, err)
		}
	}
	if _, err := resolveCPUProfileTarget(dir, filepath.Join("missing", "cpu.pprof")); err == nil || !strings.Contains(err.Error(), "inspect capture directory") {
		t.Fatalf("missing parent error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("resolve created a parent: %v", err)
	}
	writeAppFile(t, filepath.Join(dir, "not-a-dir"), "parent file")
	if _, err := resolveCPUProfileTarget(dir, filepath.Join("not-a-dir", "cpu.pprof")); err == nil || !strings.Contains(err.Error(), "inspect capture directory") {
		t.Fatalf("file parent error = %v", err)
	}
	captures := filepath.Join(dir, "captures")
	if err := os.Mkdir(captures, 0700); err != nil {
		t.Fatal(err)
	}
	final := filepath.Join(captures, "cpu.pprof")
	writeAppFile(t, final, "existing final")
	target, err := resolveCPUProfileTarget(dir, filepath.Join("captures", "cpu.pprof"))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.startCPU(target); !errors.Is(err, os.ErrExist) {
		t.Fatalf("existing final error = %v", err)
	}
	if data, err := os.ReadFile(final); err != nil || string(data) != "existing final" {
		t.Fatalf("existing final changed: %q %v", data, err)
	}
	if _, err := os.Stat(final + ".partial"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("existing final created a stage: %v", err)
	}
	finalDir := filepath.Join(captures, "final-dir")
	if err := os.Mkdir(finalDir, 0700); err != nil {
		t.Fatal(err)
	}
	target, err = resolveCPUProfileTarget(dir, filepath.Join("captures", "final-dir"))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.startCPU(target); !errors.Is(err, os.ErrExist) {
		t.Fatalf("existing destination directory error = %v", err)
	}
	if _, err := os.Stat(finalDir + ".partial"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("existing destination directory created a stage: %v", err)
	}
	stageFinal := filepath.Join(captures, "stage.pprof")
	writeAppFile(t, stageFinal+".partial", "existing stage")
	target, err = resolveCPUProfileTarget(dir, filepath.Join("captures", "stage.pprof"))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.startCPU(target); !errors.Is(err, os.ErrExist) {
		t.Fatalf("existing stage error = %v", err)
	}
	if data, err := os.ReadFile(stageFinal + ".partial"); err != nil || string(data) != "existing stage" {
		t.Fatalf("existing stage changed: %q %v", data, err)
	}
	if _, err := os.Stat(stageFinal); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("existing stage created a final file: %v", err)
	}
	replaced := filepath.Join(dir, "replaced")
	if err := os.Mkdir(replaced, 0700); err != nil {
		t.Fatal(err)
	}
	target, err = resolveCPUProfileTarget(dir, filepath.Join("replaced", "cpu.pprof"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replaced, replaced+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(replaced, 0700); err != nil {
		t.Fatal(err)
	}
	if err := p.startCPU(target); err == nil || !strings.Contains(err.Error(), "profiling directory changed") {
		t.Fatalf("replaced parent error = %v", err)
	}
	checkRegularFiles(t, replaced)
}

func TestProfileCPUPublishCollision(t *testing.T) {
	dir, child := profileChild(t, "")
	if !child {
		captures := filepath.Join(dir, "captures")
		checkRegularFiles(t, captures, "custom.pprof", "custom.pprof.partial")
		if data, err := os.ReadFile(filepath.Join(captures, "custom.pprof")); err != nil || string(data) != "existing final at publish" {
			t.Fatalf("existing final changed: %q %v", data, err)
		}
		checkCPUProfile(t, os.Args[0], filepath.Join(captures, "custom.pprof.partial"))
		return
	}
	captures := filepath.Join(dir, "captures")
	if err := os.Mkdir(captures, 0700); err != nil {
		t.Fatal(err)
	}
	p := testProfileDir(t, dir)
	target, err := resolveCPUProfileTarget(dir, filepath.Join("captures", "custom.pprof"))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.startCPU(target); err != nil {
		t.Fatal(err)
	}
	final := filepath.Join(captures, "custom.pprof")
	writeAppFile(t, final, "existing final at publish")
	if err := p.stopCPU(); err == nil || !errors.Is(err, os.ErrExist) || !strings.Contains(err.Error(), "publish") {
		t.Fatalf("publish collision error = %v", err)
	}
	if data, err := os.ReadFile(final); err != nil || string(data) != "existing final at publish" {
		t.Fatalf("existing final changed: %q %v", data, err)
	}
	if _, err := os.Stat(final + ".partial"); err != nil {
		t.Fatalf("failed publish removed its stage: %v", err)
	}
	p.stop()
}

func TestProfileCPUParentChangedBeforePublish(t *testing.T) {
	dir, child := profileChild(t, "")
	if !child {
		captures := filepath.Join(dir, "captures")
		if goruntime.GOOS == "windows" {
			checkRegularFiles(t, captures, "custom.pprof.partial")
			checkCPUProfile(t, os.Args[0], filepath.Join(captures, "custom.pprof.partial"))
			return
		}
		checkRegularFiles(t, captures)
		old := captures + "-old"
		checkRegularFiles(t, old, "custom.pprof.partial")
		checkCPUProfile(t, os.Args[0], filepath.Join(old, "custom.pprof.partial"))
		return
	}
	captures := filepath.Join(dir, "captures")
	if err := os.Mkdir(captures, 0700); err != nil {
		t.Fatal(err)
	}
	p := testProfileDir(t, dir)
	target, err := resolveCPUProfileTarget(dir, filepath.Join("captures", "custom.pprof"))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.startCPU(target); err != nil {
		t.Fatal(err)
	}
	if goruntime.GOOS == "windows" {
		// Windows keeps an open file from being renamed with its parent. Use
		// another directory's identity to simulate a replaced parent.
		other, err := os.Stat(t.TempDir())
		if err != nil {
			p.stop()
			t.Fatal(err)
		}
		p.cpu.parent.info = other
	} else {
		if err := os.Rename(captures, captures+"-old"); err != nil {
			p.stop()
			t.Fatal(err)
		}
		if err := os.Mkdir(captures, 0700); err != nil {
			p.stop()
			t.Fatal(err)
		}
	}
	if err := p.stopCPU(); err == nil || !strings.Contains(err.Error(), "profiling directory changed") {
		t.Fatalf("replaced parent error = %v", err)
	}
	p.stop()
}

func TestProfileSoftLimitIncludesFinalFlush(t *testing.T) {
	var output bytes.Buffer
	// Start two bytes below the documented threshold without writing 64 MiB.
	c := &capture{file: &failingCapture{writer: &output}, written: (64 << 20) - 2}
	p := &runProfile{request: make(chan struct{}, 1)}
	w := traceWriter{capture: c, owner: p, limit: traceSoftLimit}
	for _, step := range []struct {
		chunk string
		stop  bool
	}{
		{"a", false},
		{"b", true},
		{"flush", true},
	} {
		if _, err := w.Write([]byte(step.chunk)); err != nil {
			t.Fatal(err)
		}
		if pending := len(p.request) != 0; pending != step.stop {
			t.Fatalf("after %q: stop pending = %t", step.chunk, pending)
		}
	}
	if output.String() != "abflush" {
		t.Fatalf("incomplete trace: %q", output.String())
	}
}

type failingCapture struct {
	*os.File
	writer   io.Writer
	closeErr error
	closed   int
}

func (f *failingCapture) Write(b []byte) (int, error) {
	if f.writer != nil {
		return f.writer.Write(b)
	}
	return f.File.Write(b)
}

func (f *failingCapture) Close() error {
	f.closed++
	return errors.Join(f.File.Close(), f.closeErr)
}

type blockedWrite struct{ entered, release chan struct{} }

func (w blockedWrite) Write([]byte) (int, error) {
	close(w.entered)
	<-w.release
	return 0, io.ErrClosedPipe
}

func TestProfileDirectoryChangedBeforeStart(t *testing.T) {
	dir, err := os.MkdirTemp(t.TempDir(), "profiles-*")
	if err != nil {
		t.Fatal(err)
	}
	p := testProfileDir(t, dir)
	if err := os.Rename(dir, dir+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := p.startTrace(); err == nil {
		p.stop()
		t.Fatal("started a trace in a replacement directory")
	}
	var out bytes.Buffer
	p.heap(&out)
	if !strings.Contains(out.String(), "profiling directory changed") {
		t.Fatalf("heap did not report the replaced directory: %q", out.String())
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("expected an empty replacement directory, got %v, %v", entries, err)
	}
}

// Replace either the directory or the file after close. The other identity
// and the size stay unchanged, so each check has to work independently.
type relocatedCapture struct {
	*os.File
	replaceFile bool
}

func (f relocatedCapture) Close() error {
	if err := f.File.Close(); err != nil {
		return err
	}
	if f.replaceFile {
		if err := os.Rename(f.Name(), f.Name()+"-old"); err != nil {
			return err
		}
		return os.WriteFile(f.Name(), nil, 0600)
	}
	dir := filepath.Dir(f.Name())
	if err := os.Rename(dir, dir+"-old"); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	return os.Rename(filepath.Join(dir+"-old", filepath.Base(f.Name())), f.Name())
}

func TestProfileDirectoryChangedBeforePublish(t *testing.T) {
	checkReplacedCapture(t, false, "profiling directory changed")
}

func TestProfileFileChangedBeforePublish(t *testing.T) {
	checkReplacedCapture(t, true, "cannot publish changed capture")
}

func checkReplacedCapture(t *testing.T, replaceFile bool, want string) {
	t.Helper()
	dir, err := os.MkdirTemp(t.TempDir(), "profiles-*")
	if err != nil {
		t.Fatal(err)
	}
	p := testProfileDir(t, dir)
	f, err := os.Create(filepath.Join(p.dir, "trace.out.partial"))
	if err != nil {
		t.Fatal(err)
	}
	c := &capture{file: relocatedCapture{File: f, replaceFile: replaceFile}}
	if name, err := c.finish(p.parent(), nil); err == nil || !strings.Contains(err.Error(), want) || name != "" {
		t.Fatalf("expected %q, got %q %v", want, name, err)
	}
	if _, err := os.Stat(f.Name()); err != nil {
		t.Fatal(err)
	}
}

func TestProfileTruncatedCapture(t *testing.T) {
	dir := t.TempDir()
	p := testProfileDir(t, dir)
	f, err := os.Create(filepath.Join(dir, "trace.out.partial"))
	if err != nil {
		t.Fatal(err)
	}
	c := &capture{file: f}
	if _, err := c.Write([]byte("trace data")); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Truncate(0); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if name, err := c.finish(p.parent(), nil); err == nil || name != "" {
		t.Fatalf("published truncated trace: %q %v", name, err)
	}
	if _, err := os.Stat(f.Name()); err != nil {
		t.Fatal(err)
	}
}

func TestProfileFailure(t *testing.T) {
	dir, child := profileChild(t, "")
	if !child {
		return
	}
	good := testProfileDir(t, dir)
	first := heapCommand(t, good, 1)
	original, err := os.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}
	disabled := startProfile(first, true, "")
	if disabled != nil || startProfile("", true, "") != nil {
		t.Fatal("invalid directory accepted")
	}
	disabled.stop()
	heapCommand(t, disabled, 0)
	good.dir = first
	heapCommand(t, good, 0)
	good.dir = dir
	retry := heapCommand(t, good, 1)
	if retry == first {
		t.Fatal("reused path")
	}
	if msg := profileError(errors.New("a\n\x1b[2J")); strings.ContainsAny(msg, "\n\x1b") || !strings.Contains(msg, `\n\x1b`) {
		t.Fatalf("unsafe error %q", msg)
	}
	for _, tc := range []struct {
		name           string
		writer         io.Writer
		closeErr, want error
	}{
		{"short", &brokenRPCOutput{}, nil, io.ErrShortWrite},
		{"close", nil, io.ErrClosedPipe, io.ErrClosedPipe},
		{filepath.Base(first), nil, nil, os.ErrExist},
	} {
		path := filepath.Join(dir, tc.name+".partial")
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		fake := &failingCapture{File: file, writer: tc.writer, closeErr: tc.closeErr}
		c := &capture{file: fake}
		c.Write([]byte("data"))
		final, err := c.finish(good.parent(), nil)
		if final != "" || !errors.Is(err, tc.want) || fake.closed != 1 {
			t.Fatalf("%s: %q %v closes=%d", tc.name, final, err, fake.closed)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
	after, err := os.ReadFile(first)
	if err != nil || !bytes.Equal(original, after) {
		t.Fatal("previous heap lost")
	}
	// A name collision before tracing must not truncate an unfinished file.
	partial := filepath.Join(dir, "trace.out.partial")
	if err := os.WriteFile(partial, original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := good.startTrace(); !errors.Is(err, os.ErrExist) {
		good.stop()
		t.Fatalf("start with an existing partial: got %v, want file exists", err)
	}
	if data, err := os.ReadFile(partial); err != nil || !bytes.Equal(data, original) {
		t.Fatalf("existing partial changed: %q, %v", data, err)
	}

	gate := blockedWrite{make(chan struct{}), make(chan struct{})}
	file, err := os.CreateTemp(dir, "failed-*.partial")
	if err != nil {
		t.Fatal(err)
	}
	fake := &failingCapture{File: file, writer: gate}
	if err := good.record(&capture{file: fake}, traceSoftLimit); err != nil {
		t.Fatal(err)
	}
	trace.Log(t.Context(), "profile", "writer failure")
	<-gate.entered
	if fake.closed != 0 {
		t.Fatal("closed before writer returned")
	}
	close(gate.release)
	<-good.done
	if !errors.Is(good.traceErr, io.ErrClosedPipe) || fake.closed != 1 {
		t.Fatalf("trace error %v closes %d", good.traceErr, fake.closed)
	}
	if _, err := os.Stat(file.Name()); err != nil {
		t.Fatalf("failed trace did not retain its partial file: %v", err)
	}
	heapCommand(t, good, 1)
}

//go:noinline
func retainedProfileAllocation() []byte { return make([]byte, 128<<10) }

func TestProfileRetention(t *testing.T) {
	dir, child := profileChild(t, "memprofilerate=1")
	before, after := filepath.Join(dir, "before.pprof"), filepath.Join(dir, "after.pprof")
	if !child {
		report := profileTool(t, "pprof", "-top", "-inuse_space", "-base="+before, "-focus=retainedProfileAllocation", "-trim=false", "-unit=bytes", os.Args[0], after)
		if !regexp.MustCompile(`(?m)^\s*[1-9][0-9]*B\s+.*\.retainedProfileAllocation\s*$`).Match(report) {
			t.Fatalf("no retained growth: %s", report)
		}
		return
	}
	if goruntime.MemProfileRate != 1 {
		t.Fatal("sampling rate not applied")
	}
	p := testProfileDir(t, dir)
	save := func(name string) {
		goruntime.GC()
		goruntime.GC()
		if err := os.Rename(heapCommand(t, p, 1), name); err != nil {
			t.Fatal(err)
		}
	}
	save(before)
	live := retainedProfileAllocation()
	save(after)
	goruntime.KeepAlive(live)
}
