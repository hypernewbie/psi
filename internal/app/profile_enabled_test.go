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
		return
	}
	// Settings are the first fallible step after RPC starts the trace.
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
	files, err := os.ReadDir(filepath.Join(dir, entries[0].Name()))
	if err != nil || len(files) != 1 || files[0].Name() != "trace.out" {
		t.Fatalf("expected one finalized trace, got %v, %v", files, err)
	}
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
	if name, err := c.finish(p, nil); err == nil || !strings.Contains(err.Error(), want) || name != "" {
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
	if name, err := c.finish(p, nil); err == nil || name != "" {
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
	disabled := startProfile(first, true)
	if disabled != nil || startProfile("", true) != nil {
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
		final, err := c.finish(good, nil)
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
