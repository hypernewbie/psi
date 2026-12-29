//go:build windows

package tools

import (
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/hypernewbie/psi/internal/managedproc"
	"github.com/hypernewbie/psi/internal/shellutil"
	"github.com/hypernewbie/psi/internal/testutil"
	"github.com/hypernewbie/psi/internal/testutil/leakcheck"
)

const (
	winManagedShellHelperTest = "TestWinManagedShellHelper"
	winManagedShellWait       = 10 * time.Second
)

func winManagedShellHelperArgs(mode string) []string {
	return []string{winManagedShellHelperRunArg, "--", mode}
}

func winManagedShellHelperMode() (string, bool) {
	lookup := flag.Lookup("test.run")
	if lookup == nil || lookup.Value.String() != "^"+winManagedShellHelperTest+"$" {
		return "", false
	}
	args := flag.Args()
	if len(args) == 0 {
		return "", false
	}
	switch args[0] {
	case "stdin", "inspect", "streams", "cancel":
		return args[0], true
	default:
		return "", false
	}
}

func winManagedShellStartupHidden() int {
	var info windows.StartupInfo
	info.Cb = uint32(unsafe.Sizeof(info))
	_ = windows.GetStartupInfo(&info)
	if info.Flags&windows.STARTF_USESHOWWINDOW != 0 && info.ShowWindow == windows.SW_HIDE {
		return 1
	}
	return 0
}

// TestWinManagedShellHelper is the exact-selector synthetic shell used by the
// managed shell tests. Normal test runs return without doing anything.
func TestWinManagedShellHelper(t *testing.T) {
	mode, active := winManagedShellHelperMode()
	if !active {
		return
	}
	time.AfterFunc(30*time.Second, func() { os.Exit(3) })
	hidden := winManagedShellStartupHidden()
	cwd, cwdErr := os.Getwd()
	if cwdErr != nil && mode == "inspect" {
		os.Exit(2)
	}
	writeExit := func(text string) {
		if _, err := os.Stdout.WriteString(text); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
	switch mode {
	case "stdin":
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			os.Exit(2)
		}
		writeExit(hex.EncodeToString(data) + "\nEOF\n")
	case "inspect":
		args := flag.Args()
		command := ""
		if len(args) > 1 {
			command = args[len(args)-1]
		}
		writeExit("hidden=" + strconv.Itoa(hidden) +
			"\ncwd=" + cwd +
			"\nlast=" + command +
			"\nparent=" + os.Getenv("PSI_WIN_MANAGED_PARENT") +
			"\ntelemetry=" + os.Getenv("POWERSHELL_TELEMETRY_OPTOUT") + "\n")
	case "streams":
		if _, err := os.Stdout.WriteString("out-line\n"); err != nil {
			os.Exit(2)
		}
		if _, err := os.Stderr.WriteString("err-line\n"); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	case "cancel":
		handle, err := windows.GetStdHandle(windows.STD_OUTPUT_HANDLE)
		if err != nil {
			os.Exit(2)
		}
		if _, err := os.Stdout.WriteString(fmt.Sprintf("ready pid=%d out=%d\n", os.Getpid(), uintptr(handle))); err != nil {
			os.Exit(2)
		}
		select {}
	}
	os.Exit(2)
}

func winManagedShellResolver(exe, mode string, transport shellutil.CommandTransport) func() (shellutil.Config, error) {
	return func() (shellutil.Config, error) {
		return shellutil.Config{
			Shell:            exe,
			Args:             winManagedShellHelperArgs(mode),
			CommandTransport: transport,
		}, nil
	}
}

func TestWinManagedShellDrainKeepsQueuedOutput(t *testing.T) {
	output, child, err := openShellOutput()
	if err != nil {
		t.Fatal(err)
	}
	first := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer func() {
		unblock()
		child.Close()
		output.Stop()
		output.Wait()
	}()

	now := time.Unix(0, 0)
	var spool strings.Builder
	capture := &tailCapture{
		output: output,
		now:    func() time.Time { return now },
		write: func(p []byte) (int, error) {
			if spool.Len() == 0 {
				close(first)
				<-release
			}
			return spool.Write(p)
		},
	}
	// Model a leader that exits before the pump gets its first turn.
	// The inherited writer stays open, with bytes already queued.
	if _, err := child.WriteString("first"); err != nil {
		t.Fatal(err)
	}
	capture.touch()
	now = now.Add(idleDrainGrace + time.Nanosecond)
	if idle, err := capture.idle(); err != nil || idle {
		t.Fatalf("before first read: idle=%t err=%v; want queued output preserved", idle, err)
	}
	if err := output.StartPump(capture); err != nil {
		t.Fatal(err)
	}

	// Queue more output while the first spool write prevents a second read.
	waitWinManagedSignal(t, first, "first spool write")
	if _, err := child.WriteString("-queued"); err != nil {
		t.Fatal(err)
	}
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	now = now.Add(idleDrainGrace + time.Nanosecond)
	if idle, err := capture.idle(); err != nil {
		t.Fatal(err)
	} else if idle {
		output.Stop()
	}
	unblock()
	waitWinManagedSignal(t, output.Done(), "pump completion after child close")
	if err := output.Wait(); err != nil {
		t.Fatal(err)
	}
	if got := spool.String(); got != "first-queued" {
		t.Fatalf("drain captured %q, want first-queued", got)
	}
}

func TestWinManagedShellWaitErrors(t *testing.T) {
	// A failed wait has no observed status, even though the launcher's
	// fallback code is also a valid shell exit code.
	waitErr := windows.ERROR_INVALID_HANDLE
	failed := windowsShellExit(managedproc.Exit{Err: waitErr, Code: 1, ShellCode: 1})
	if failed.ExitCode != nil || !errors.Is(failed.InfraErr, waitErr) {
		t.Errorf("failed wait reported as a command result: %+v", failed)
	}
	closed := windowsShellExit(managedproc.Exit{Exited: true, ProcessCloseErr: waitErr})
	if !errors.Is(closed.InfraErr, waitErr) {
		t.Errorf("successful command masked handle cleanup failure: %+v", closed)
	}
	command := windowsShellExit(managedproc.Exit{
		Exited: true, Code: 1, ShellCode: 1, Err: errors.New("exit status 1"), ProcessCloseErr: waitErr,
	})
	if command.ExitCode == nil || *command.ExitCode != 1 || command.InfraErr != nil || command.Text != "exit status 1" {
		t.Errorf("handle cleanup failure masked command failure: %+v", command)
	}
}

func TestWinManagedShellSyntheticLaunch(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe, err = filepath.Abs(exe)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("stdin bytes and EOF", func(t *testing.T) {
		command := "line-1\r\nhéllo €\x00tail\n"
		want := hex.EncodeToString([]byte(command)) + "\nEOF\n"
		run := runShell(context.Background(), t.TempDir(), "bash", "psi-managed-stdin-*",
			winManagedShellResolver(exe, "stdin", shellutil.TransportStdin), nil, command, 0, nil, nil)
		if run.InfraErr != nil || run.Cancelled || run.TimedOut || run.ExitCode == nil || *run.ExitCode != 0 {
			t.Fatalf("stdin shell run = %+v", run)
		}
		if run.Output != want {
			t.Fatalf("stdin shell output = %q, want encoded bytes plus EOF", run.Output)
		}
	})

	t.Run("argv cwd and parent versus explicit environment", func(t *testing.T) {
		const parentValue = "kept-parent-value"
		savedParent, hadParent := os.LookupEnv("PSI_WIN_MANAGED_PARENT")
		savedTelemetry, hadTelemetry := os.LookupEnv("POWERSHELL_TELEMETRY_OPTOUT")
		t.Cleanup(func() {
			if hadParent {
				_ = os.Setenv("PSI_WIN_MANAGED_PARENT", savedParent)
			} else {
				_ = os.Unsetenv("PSI_WIN_MANAGED_PARENT")
			}
			if hadTelemetry {
				_ = os.Setenv("POWERSHELL_TELEMETRY_OPTOUT", savedTelemetry)
			} else {
				_ = os.Unsetenv("POWERSHELL_TELEMETRY_OPTOUT")
			}
		})
		if err := os.Setenv("PSI_WIN_MANAGED_PARENT", parentValue); err != nil {
			t.Fatal(err)
		}
		if err := os.Unsetenv("POWERSHELL_TELEMETRY_OPTOUT"); err != nil {
			t.Fatal(err)
		}
		cwd := t.TempDir()
		const bashCommand = `bash "quoted" argument`
		bashRun := runShell(context.Background(), cwd, "bash", "psi-managed-argv-*",
			winManagedShellResolver(exe, "inspect", ""), nil, bashCommand, 0, nil, nil)
		if bashRun.InfraErr != nil || bashRun.ExitCode == nil || *bashRun.ExitCode != 0 {
			t.Fatalf("bash argv shell run = %+v", bashRun)
		}
		fields := parseWinManagedInspectOutput(bashRun.Output)
		if fields["hidden"] != "1" || !strings.EqualFold(filepath.Clean(fields["cwd"]), filepath.Clean(cwd)) ||
			fields["last"] != bashCommand || fields["parent"] != parentValue || fields["telemetry"] != "" {
			t.Fatalf("bash inspect fields = %v", fields)
		}

		const powerShellCommand = `powershell "quoted" argument`
		psRun := runShell(context.Background(), cwd, "PowerShell", "psi-managed-argv-*",
			winManagedShellResolver(exe, "inspect", ""), nil, powerShellCommand, 0, nil, nil)
		if psRun.InfraErr != nil || psRun.ExitCode == nil || *psRun.ExitCode != 0 {
			t.Fatalf("PowerShell argv shell run = %+v", psRun)
		}
		fields = parseWinManagedInspectOutput(psRun.Output)
		if fields["hidden"] != "1" || !strings.EqualFold(filepath.Clean(fields["cwd"]), filepath.Clean(cwd)) ||
			fields["last"] != powerShellCommand || fields["parent"] != parentValue || fields["telemetry"] != "1" {
			t.Fatalf("PowerShell inspect fields = %v", fields)
		}
	})

	t.Run("merged output streams", func(t *testing.T) {
		run := runShell(context.Background(), t.TempDir(), "bash", "psi-managed-streams-*",
			winManagedShellResolver(exe, "streams", ""), nil, "ignored", 0, nil, nil)
		if run.InfraErr != nil || run.ExitCode == nil || *run.ExitCode != 0 {
			t.Fatalf("merged streams shell run = %+v", run)
		}
		if run.Output != "out-line\nerr-line\n" {
			t.Fatalf("merged shell output = %q, want stdout then stderr", run.Output)
		}
	})
}

func parseWinManagedInspectOutput(output string) map[string]string {
	fields := map[string]string{}
	for _, line := range strings.Split(output, "\n") {
		if line == "" {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if ok {
			fields[name] = value
		}
	}
	return fields
}

type winManagedReady struct {
	pid     uint32
	output  windows.Handle
	rawLine string
}

type winManagedReadyObserver struct {
	pending string
	once    sync.Once
	ready   chan winManagedReady
}

func newWinManagedReadyObserver() *winManagedReadyObserver {
	return &winManagedReadyObserver{ready: make(chan winManagedReady, 1)}
}

func (o *winManagedReadyObserver) observe(p []byte) {
	o.pending += string(p)
	for {
		idx := strings.IndexByte(o.pending, '\n')
		if idx < 0 {
			return
		}
		line := strings.TrimSpace(o.pending[:idx])
		o.pending = o.pending[idx+1:]
		if !strings.HasPrefix(line, "ready pid=") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 || !strings.HasPrefix(fields[1], "pid=") || !strings.HasPrefix(fields[2], "out=") {
			continue
		}
		pid, pidErr := strconv.ParseUint(strings.TrimPrefix(fields[1], "pid="), 10, 32)
		handle, handleErr := strconv.ParseUint(strings.TrimPrefix(fields[2], "out="), 10, 64)
		if pidErr != nil || handleErr != nil || pid == 0 || handle == 0 {
			continue
		}
		o.once.Do(func() {
			o.ready <- winManagedReady{pid: uint32(pid), output: windows.Handle(handle), rawLine: line}
		})
	}
}

func openWinManagedHelper(t *testing.T, exe string, pid uint32) windows.Handle {
	t.Helper()
	access := uint32(windows.SYNCHRONIZE | windows.PROCESS_TERMINATE | windows.PROCESS_QUERY_LIMITED_INFORMATION | windows.PROCESS_DUP_HANDLE)
	handle, err := windows.OpenProcess(access, false, pid)
	if err != nil {
		t.Fatalf("open synthetic helper process: %v", err)
	}
	got, err := windows.GetProcessId(handle)
	if err != nil || got != pid {
		_ = windows.CloseHandle(handle)
		t.Fatalf("synthetic helper identity = %d, %v; want PID %d", got, err, pid)
	}
	image, err := testutil.ProcessImage(handle)
	if err != nil {
		_ = windows.CloseHandle(handle)
		t.Fatalf("synthetic helper image: %v", err)
	}
	if !strings.EqualFold(filepath.Clean(image), filepath.Clean(exe)) {
		_ = windows.CloseHandle(handle)
		t.Fatalf("synthetic helper image = %q; want %q", image, exe)
	}
	t.Cleanup(func() {
		event, _ := windows.WaitForSingleObject(handle, 0)
		if event == uint32(windows.WAIT_TIMEOUT) {
			_ = windows.TerminateProcess(handle, 1)
			_, _ = windows.WaitForSingleObject(handle, uint32(winManagedShellWait/time.Millisecond))
		}
		_ = windows.CloseHandle(handle)
	})
	return handle
}

func waitWinManagedSignal(t *testing.T, signal <-chan struct{}, what string) {
	t.Helper()
	timer := time.NewTimer(winManagedShellWait)
	defer timer.Stop()
	select {
	case <-signal:
	case <-timer.C:
		t.Fatalf("timed out waiting for %s", what)
	}
}

func waitWinManagedReady(t *testing.T, observer *winManagedReadyObserver, done <-chan struct{}) winManagedReady {
	t.Helper()
	timer := time.NewTimer(winManagedShellWait)
	defer timer.Stop()
	select {
	case ready := <-observer.ready:
		return ready
	case <-done:
		t.Fatal("synthetic shell exited before readiness")
		return winManagedReady{}
	case <-timer.C:
		t.Fatal("synthetic shell did not report readiness")
		return winManagedReady{}
	}
}

func assertWinManagedHelperExit(t *testing.T, handle windows.Handle) {
	t.Helper()
	event, err := windows.WaitForSingleObject(handle, uint32(winManagedShellWait/time.Millisecond))
	if err != nil || event != windows.WAIT_OBJECT_0 {
		t.Fatalf("synthetic helper exit wait = %#x, %v; want WAIT_OBJECT_0", event, err)
	}
	var code uint32
	if err := windows.GetExitCodeProcess(handle, &code); err != nil {
		t.Fatalf("synthetic helper exit code: %v", err)
	}
	if code != 1 {
		t.Fatalf("synthetic helper exit code = %d, want explicit termination code 1", code)
	}
}

type winManualDeadlineContext struct {
	parent context.Context
	done   chan struct{}
	mu     sync.Mutex
	err    error
}

func newWinManualDeadlineContext(parent context.Context) *winManualDeadlineContext {
	return &winManualDeadlineContext{parent: parent, done: make(chan struct{})}
}

func (c *winManualDeadlineContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *winManualDeadlineContext) Done() <-chan struct{}       { return c.done }
func (c *winManualDeadlineContext) Value(key any) any           { return c.parent.Value(key) }

func (c *winManualDeadlineContext) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *winManualDeadlineContext) expire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return
	}
	c.err = context.DeadlineExceeded
	close(c.done)
}

func TestWinManagedShellDeadlineAndCancellation(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe, err = filepath.Abs(exe)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("deadline expiry is a timeout", func(t *testing.T) {
		created := make(chan *winManualDeadlineContext, 1)
		oldTimeout := shellTimeoutContext
		shellTimeoutContext = func(parent context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
			manual := newWinManualDeadlineContext(parent)
			created <- manual
			return manual, func() {}
		}
		t.Cleanup(func() { shellTimeoutContext = oldTimeout })

		observer := newWinManagedReadyObserver()
		ctx, cancel := context.WithCancel(context.Background())
		var run BashRunResult
		done := make(chan struct{})
		go func() {
			run = runShell(ctx, t.TempDir(), "bash", "psi-managed-deadline-*",
				winManagedShellResolver(exe, "cancel", shellutil.TransportStdin), nil, "wait-for-deadline",
				42*time.Second, observer.observe, nil)
			close(done)
		}()
		var manual *winManualDeadlineContext
		defer func() {
			cancel()
			if manual != nil {
				manual.expire()
			}
			select {
			case <-done:
			case <-time.After(winManagedShellWait):
				t.Error("deadline run did not settle during cleanup")
			}
		}()
		select {
		case manual = <-created:
		case <-time.After(winManagedShellWait):
			t.Fatal("runShell did not create the controlled timeout context")
		}
		ready := waitWinManagedReady(t, observer, done)
		helper := openWinManagedHelper(t, exe, ready.pid)
		if event, err := windows.WaitForSingleObject(helper, 0); err != nil || event != uint32(windows.WAIT_TIMEOUT) {
			t.Fatalf("helper before deadline wait = %#x, %v; want WAIT_TIMEOUT", event, err)
		}
		manual.expire()
		waitWinManagedSignal(t, done, "shell exit after deadline")
		if !run.TimedOut || run.Cancelled || run.InfraErr != nil {
			t.Fatalf("deadline run = timedOut:%v cancelled:%v infra:%v, want timeout", run.TimedOut, run.Cancelled, run.InfraErr)
		}
		if !strings.Contains(run.Output, "ready pid=") {
			t.Fatalf("deadline run lost readiness output: %q", run.Output)
		}
		if formatted := formatShellResult("bash", run); !formatted.IsError || !strings.Contains(formatted.Content[0].Text, "Command timed out after 42 seconds") {
			t.Fatalf("deadline formatted result = %+v", formatted)
		}
		assertWinManagedHelperExit(t, helper)
	})

	t.Run("cancellation stops unread input and closes parent endpoint with peer alive", func(t *testing.T) {
		observer := newWinManagedReadyObserver()
		ctx, cancel := context.WithCancel(context.Background())
		command := strings.Repeat("unread-input-", 20000) // exceeds the pipe buffer while unread
		var run BashRunResult
		done := make(chan struct{})
		go func() {
			run = runShell(ctx, t.TempDir(), "bash", "psi-managed-cancel-*",
				winManagedShellResolver(exe, "cancel", shellutil.TransportStdin), nil, command, 0, observer.observe, nil)
			close(done)
		}()

		var (
			helperHandle windows.Handle
			peer         windows.Handle
			peerOpen     bool
		)
		t.Cleanup(func() {
			if peerOpen {
				_ = windows.CloseHandle(peer)
			}
		})
		defer func() {
			cancel()
			if helperHandle != 0 {
				if event, _ := windows.WaitForSingleObject(helperHandle, 0); event == uint32(windows.WAIT_TIMEOUT) {
					_ = windows.TerminateProcess(helperHandle, 1)
				}
			}
			select {
			case <-done:
			case <-time.After(winManagedShellWait):
				t.Error("synthetic cancellation run did not settle during cleanup")
			}
		}()

		ready := waitWinManagedReady(t, observer, done)
		helperHandle = openWinManagedHelper(t, exe, ready.pid)
		if event, err := windows.WaitForSingleObject(helperHandle, 0); err != nil || event != uint32(windows.WAIT_TIMEOUT) {
			t.Fatalf("helper before cancellation wait = %#x, %v; want WAIT_TIMEOUT", event, err)
		}
		if err := windows.DuplicateHandle(helperHandle, ready.output, windows.CurrentProcess(), &peer, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
			t.Fatalf("duplicate helper output handle outside the job: %v", err)
		}
		peerOpen = true
		select {
		case <-done:
			t.Fatal("shell run exited before cancellation")
		default:
		}

		cancel()
		waitWinManagedSignal(t, done, "shell exit after cancellation")
		if !run.Cancelled || run.TimedOut || run.InfraErr != nil || run.ExitCode != nil {
			t.Fatalf("cancelled run = cancelled:%v timedOut:%v infra:%v exit:%v",
				run.Cancelled, run.TimedOut, run.InfraErr, run.ExitCode)
		}
		if !strings.Contains(run.Output, "ready pid=") {
			t.Fatalf("cancelled run lost readiness output: %q", run.Output)
		}
		assertWinManagedHelperExit(t, helperHandle)

		var written uint32
		writeErr := windows.WriteFile(peer, []byte("probe"), &written, nil)
		if writeErr == nil {
			t.Fatal("parent output endpoint stayed open while the test-owned peer handle remained alive")
		}
		if !errors.Is(writeErr, windows.ERROR_NO_DATA) &&
			!errors.Is(writeErr, windows.ERROR_BROKEN_PIPE) &&
			!errors.Is(writeErr, windows.ERROR_PIPE_NOT_CONNECTED) {
			t.Fatalf("peer write after parent endpoint close = %v", writeErr)
		}
		if err := windows.CloseHandle(peer); err != nil {
			t.Fatalf("close test-owned peer handle: %v", err)
		}
		peerOpen = false
	})
}

func TestWinManagedShellStdinCleanupOnLaunchFailure(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing-shell.exe")
	resolver := func() (shellutil.Config, error) {
		return shellutil.Config{
			Shell:            missing,
			Args:             []string{"-s"},
			CommandTransport: shellutil.TransportStdin,
		}, nil
	}
	// Exceed the pipe buffer so the pre-started stdin writer is pending when
	// the launch fails and must be stopped by the rollback.
	command := strings.Repeat("unread-input-", 32768)
	run := runShell(context.Background(), t.TempDir(), "bash", "psi-managed-stdin-failure-*",
		resolver, nil, command, 0, nil, nil)
	if run.InfraErr == nil || run.Cancelled || run.TimedOut || run.ExitCode != nil {
		t.Fatalf("failed stdin-transport launch = infra:%v cancelled:%v timedOut:%v exit:%v",
			run.InfraErr, run.Cancelled, run.TimedOut, run.ExitCode)
	}
	leakcheck.Verify(t)
}
