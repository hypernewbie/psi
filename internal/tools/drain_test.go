//go:build acceptance

package tools

// Phase E regressions for PLAN3 F07: post-exit drain follows the Pi idle
// policy (100ms grace re-armed by every chunk) instead of a fixed deadline.
//
// Pi reference (recorded survey behavior): 16 chunks at 40ms gaps complete
// (~671ms total, exit success); a quiet inherited pipe releases with the
// leader status instead of failing the command.

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestBashTimeoutReportsExitedShellWithInheritedPipe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires Unix process-group cleanup")
	}
	reg := NewRegistry(t.TempDir())
	// Hold the idle clock still so the inherited pipe remains open until the
	// timeout, independent of the host's scheduling of the drain ticker.
	reg.Bash.now = func() time.Time { return time.Unix(1, 0) }
	res := reg.Bash.ExecuteCtx(context.Background(), Invocation{Name: Bash, Arguments: map[string]any{
		"command": "sleep 30 & exit 7", "timeout": 1,
	}})
	if !res.IsError || !strings.Contains(res.Content[0].Text, "The shell exited with code 7 after ") || !strings.Contains(res.Content[0].Text, "background processes it started kept writing output until the timeout") {
		t.Fatalf("missing shell exit in timeout: %+v", res)
	}
}

func TestF07ActiveDescendantOutputCompletes(t *testing.T) {
	dir := t.TempDir()
	const chunks = 16
	// Each simulated gap is inside the grace period, but the total exceeds it.
	const gap = 3 * idleDrainGrace / 4
	var clock atomic.Int64
	sampled := make(chan int64)
	tool := BashTool{Cwd: dir, now: func() time.Time {
		at := clock.Load()
		select {
		case sampled <- at:
		default:
		}
		return time.Unix(0, at)
	}}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	observed := make(chan struct{}, chunks)
	done := make(chan struct{})
	var run BashRunResult
	go func() {
		defer close(done)
		// Only the descendant writes. The sleep backs off gate polling; it
		// does not control the interval between writes in the idle clock.
		run = tool.Run(ctx, `(i=1; while [ "$i" -le `+strconv.Itoa(chunks)+` ]; do
			while [ ! -e "chunk-$i" ] && [ ! -e stop ]; do sleep 0.01; done
			[ ! -e stop ] || exit
			printf 'chunk-%s\n' "$i"
			i=$((i + 1))
		done) & exit 0`, 0, func(p []byte) {
			for range bytes.Count(p, []byte("\n")) {
				select {
				case observed <- struct{}{}:
				case <-ctx.Done():
					return
				}
			}
		})
	}()
	defer func() {
		_ = os.WriteFile(filepath.Join(dir, "stop"), nil, 0o600)
		cancel()
		<-done
	}()

	awaitClock := func(at int64, count int, phase string) {
		t.Helper()
		for count > 0 {
			select {
			case got := <-sampled:
				if got == at {
					count--
				}
			case <-done:
				t.Fatalf("drain ended %s: %+v", phase, run)
			case <-ctx.Done():
				t.Fatalf("waiting for idle clock %s: %v", phase, ctx.Err())
			}
		}
	}
	// Without output, only startup and leader exit can sample the clock
	// outside the idle loop. A third sample confirms that drain has started.
	awaitClock(0, 3, "before the first clock advance")
	want := make([]string, 0, chunks)
	for i := 1; i <= chunks; i++ {
		marker := "chunk-" + strconv.Itoa(i)
		want = append(want, marker)
		at := int64(time.Duration(i) * gap)
		clock.Store(at)
		// The second idle sample proves the previous check at this time
		// kept the pipe open. Only then may the descendant write again.
		awaitClock(at, 2, "before "+marker)
		if err := os.WriteFile(filepath.Join(dir, marker), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if i < chunks {
			select {
			case <-observed:
			case <-done:
				t.Fatalf("drain ended waiting for %s: %+v", marker, run)
			case <-ctx.Done():
				t.Fatalf("waiting for %s: %v", marker, ctx.Err())
			}
			// The observer's final clock read must use this chunk's time,
			// even if the test receives the output before the observer returns.
			awaitClock(at, 1, "after "+marker)
		}
	}
	<-done
	res := formatShellResult(run, "en")
	if res.IsError || !slices.Equal(strings.Fields(res.Content[0].Text), want) {
		t.Fatalf("want all %d chunks and successful exit, got %+v", chunks, res)
	}
}

func TestF07QuietPipeReleasesWithLeaderStatus(t *testing.T) {
	if testing.Short() {
		t.Skip("shell drain timing")
	}
	dir := t.TempDir()
	reg := NewRegistry(dir)
	start := time.Now()
	res := reg.Dispatch(Invocation{ID: "b1", Name: "bash", Arguments: map[string]any{
		"command": "sleep 30 &",
	}})
	elapsed := time.Since(start)
	if res.IsError {
		t.Fatalf("quiet pipe must preserve leader success: %s", res.Content[0].Text)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("quiet pipe held too long: %v", elapsed)
	}
	t.Logf("quiet pipe released in %v", elapsed)
}

func TestF07QuietPipePreservesLeaderFailure(t *testing.T) {
	dir := t.TempDir()
	reg := NewRegistry(dir)
	res := reg.Dispatch(Invocation{ID: "b1", Name: "bash", Arguments: map[string]any{
		"command": "echo part-out; echo part-err >&2; sleep 30 & exit 3",
	}})
	if !res.IsError || !strings.Contains(res.Content[0].Text, "exit 3") {
		t.Fatalf("leader failure lost: %+v", res)
	}
	if !strings.Contains(res.Content[0].Text, "part-out") {
		t.Fatalf("stdout lost: %q", res.Content[0].Text)
	}
}

func TestF07StderrOnlyAndPartialLine(t *testing.T) {
	dir := t.TempDir()
	reg := NewRegistry(dir)
	res := reg.Dispatch(Invocation{ID: "b1", Name: "bash", Arguments: map[string]any{
		"command": "printf 'no-newline'; echo err-only >&2",
	}})
	if res.IsError {
		t.Fatalf("stderr-only failed: %s", res.Content[0].Text)
	}
	if !strings.Contains(res.Content[0].Text, "no-newline") || !strings.Contains(res.Content[0].Text, "err-only") {
		t.Fatalf("streams lost: %q", res.Content[0].Text)
	}
}

func TestF07CancelDuringDrainKillsGroup(t *testing.T) {
	if testing.Short() {
		t.Skip("shell drain timing")
	}
	// Windows stops the leader only; descendants outlive cancellation
	// (see proc_windows.go).
	if runtime.GOOS == "windows" {
		t.Skip("process-group cleanup is Unix-only")
	}
	dir := t.TempDir()
	reg := NewRegistry(dir)
	marker := filepath.Join(dir, "chunks.log")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan Result, 1)
	go func() {
		done <- reg.DispatchCtx(ctx, Invocation{ID: "b1", Name: "bash", Arguments: map[string]any{
			"command": "for i in $(seq 1 100); do echo $i >> " + marker + "; sleep 0.05; done & wait",
		}})
	}()
	time.Sleep(300 * time.Millisecond)
	cancel()
	res := <-done
	if !res.IsError || !strings.Contains(strings.ToLower(res.Content[0].Text), "cancel") {
		t.Fatalf("expected cancellation: %+v", res)
	}
	before, _ := os.ReadFile(marker)
	time.Sleep(700 * time.Millisecond)
	after, _ := os.ReadFile(marker)
	if len(after) != len(before) {
		t.Fatalf("descendant survived cancellation: %d -> %d bytes", len(before), len(after))
	}
}

func TestF07TimeoutDuringDrain(t *testing.T) {
	if testing.Short() {
		t.Skip("shell drain timing")
	}
	dir := t.TempDir()
	reg := NewRegistry(dir)
	res := reg.Dispatch(Invocation{ID: "b1", Name: "bash", Arguments: map[string]any{
		"command": "sleep 30 & wait", "timeout": 0.3,
	}})
	if !res.IsError || !strings.Contains(strings.ToLower(res.Content[0].Text), "timed out") {
		t.Fatalf("expected timeout: %+v", res)
	}
}

// TestF53SpoolFailure injects a capture-descriptor failure: the error is
// recorded, the run is cancelled, and no output is trusted.
func TestF53SpoolFailure(t *testing.T) {
	dir := t.TempDir()
	f, err := os.CreateTemp("", "psi-spool-*")
	if err != nil {
		t.Fatal(err)
	}
	name := f.Name()
	f.Close()
	os.Remove(name)
	// Reopen closed semantics: use a file then close its descriptor.
	f2, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	cancelled := false
	cap := &tailCapture{file: f2, cancel: func() { cancelled = true }}
	_ = f2.Close() // descriptor failures from here on
	if _, err := cap.Write([]byte("chunk")); err == nil {
		t.Fatal("expected capture error")
	}
	if cap.err == nil {
		t.Fatal("capture error not recorded")
	}
	if !cancelled {
		t.Fatal("capture failure did not cancel the run")
	}
	run := BashRunResult{InfraErr: cap.err, Output: "untrusted partial output"}
	res, keep := formatModelShellResult(run, "", name, "en")
	if !res.IsError || keep || res.Content[0].Text != cap.err.Error() {
		t.Fatal("failed capture did not preserve its error without advertising a spill")
	}
	_ = dir
}
