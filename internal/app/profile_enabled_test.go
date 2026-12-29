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
	"runtime/trace"
	"strings"
	"testing"
	"time"
)

// Trace ownership is process-wide. Run only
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
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run="+selection)
	cmd.Dir = dir
	cmd.Env = append(appTestEnv(home, filepath.Join(home, "agent")), "USERPROFILE="+home, "APPDATA="+home, "PSI_PROFILE_TEST_CHILD="+t.Name(), "GODEBUG="+debug)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("profile child: %v: %s", err, out)
	}
	return dir, false
}

func testProfileDir(t *testing.T, dir string) *runProfile {
	t.Helper()
	p, err := openProfileDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestProfileLifecycle(t *testing.T) {
	dir, child := profileChild(t, "")
	if !child {
		checkTrace(t, filepath.Join(dir, "trace.out"))
		checkTrace(t, filepath.Join(dir, "owner.out"))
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
	p.stop()
	p.stop()
	owner, err := os.Create(filepath.Join(dir, "owner.out"))
	if err != nil {
		t.Fatal(err)
	}
	if err := trace.Start(owner); err != nil {
		t.Fatal(err)
	}
	other := testProfileDir(t, dir)
	if err := other.startTrace(); err == nil {
		t.Fatal("second trace started")
	}
	other.stop()
	if !trace.IsEnabled() {
		t.Fatal("stopped another owner")
	}
	trace.Log(t.Context(), "profile", "still active")
	trace.Stop()
	if err := owner.Close(); err != nil {
		t.Fatal(err)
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
func (f *failingCapture) Close() error { f.closed++; return errors.Join(f.File.Close(), f.closeErr) }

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
	if err := p.checkDir(); err == nil {
		t.Fatal("accepted a replacement directory before creating a capture")
	}
}

// Move the original file into a different directory at the same path once
// the handle closes. File identity and size alone cannot detect this change.
type relocatedCapture struct{ *os.File }

func (f relocatedCapture) Close() error {
	if err := f.File.Close(); err != nil {
		return err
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
	dir, err := os.MkdirTemp(t.TempDir(), "profiles-*")
	if err != nil {
		t.Fatal(err)
	}
	p := testProfileDir(t, dir)
	f, err := os.Create(filepath.Join(p.dir, "trace.out.partial"))
	if err != nil {
		t.Fatal(err)
	}
	c := &capture{file: relocatedCapture{f}}
	if name, err := c.finish(p, nil); err == nil || !strings.Contains(err.Error(), "profiling directory changed") || name != "" {
		t.Fatalf("expected directory change, got %q %v", name, err)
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
	first := filepath.Join(dir, "previous.out")
	original := []byte("previous capture")
	if err := os.WriteFile(first, original, 0600); err != nil {
		t.Fatal(err)
	}
	disabled := startProfile(first, true)
	if disabled != nil || startProfile("", true) != nil {
		t.Fatal("invalid directory accepted")
	}
	disabled.stop()
	if msg := profileError(errors.New("a\n\x1b[2J")); strings.ContainsAny(msg, "\n\x1b") || !strings.Contains(msg, `\n\x1b`) {
		t.Fatalf("unsafe error %q", msg)
	}
	for _, tc := range []struct {
		name           string
		writer         io.Writer
		closeErr, want error
	}{
		{"short", shortProfileWriter{}, nil, io.ErrShortWrite},
		{"close", nil, io.ErrClosedPipe, io.ErrClosedPipe},
		{"collision", nil, nil, os.ErrExist},
	} {
		path := filepath.Join(dir, tc.name+".partial")
		if tc.name == "collision" {
			path = first + ".partial"
		}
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
		t.Fatal("previous capture lost")
	}
	gate := blockedWrite{make(chan struct{}), make(chan struct{})}
	file, err := os.Create(filepath.Join(dir, "trace.out.partial"))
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
}

type shortProfileWriter struct{}

func (shortProfileWriter) Write(b []byte) (int, error) { return len(b) - 1, nil }
