//go:build windows

package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/hypernewbie/psi/internal/shellutil"
	"github.com/hypernewbie/psi/internal/testutil"
)

const (
	winManagedInterpHelperTest = "TestWinManagedInterpolationHelper"
	winManagedInterpRunArg     = "-test.run=^" + winManagedInterpHelperTest + "$"
	winManagedInterpSecret     = "MCP_SECRET_INTERPOLATION_SENTINEL_7f3a"
	winManagedInterpWait       = 10 * time.Second
)

type winManagedInterpEvent struct {
	LeaderPID     int `json:"leader_pid"`
	DescendantPID int `json:"descendant_pid"`
}

func winManagedInterpHelperActive() bool {
	lookup := flag.Lookup("test.run")
	return lookup != nil && lookup.Value.String() == "^"+winManagedInterpHelperTest+"$"
}

// TestWinManagedInterpolationHelper is the synthetic shell selected by exact
// test arguments. The synthetic command is the single argument after "--"
// (argv transport) or the complete stdin stream (stdin transport).
func TestWinManagedInterpolationHelper(t *testing.T) {
	if !winManagedInterpHelperActive() {
		return
	}
	time.AfterFunc(30*time.Second, func() { os.Exit(3) })
	args := flag.Args()
	var command string
	if len(args) > 0 {
		command = args[0]
	} else {
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			os.Exit(2)
		}
		command = string(data)
	}
	fields := strings.Fields(command)
	if len(fields) == 0 {
		os.Exit(2)
	}
	mode := fields[0]
	control := ""
	if len(fields) > 1 {
		control = fields[1]
	}
	writeStdout := func(data []byte) {
		if _, err := os.Stdout.Write(data); err != nil {
			os.Exit(2)
		}
	}
	writeStderr := func(data []byte) {
		if _, err := os.Stderr.Write(data); err != nil {
			os.Exit(2)
		}
	}
	switch mode {
	case "stdin-exec":
		writeStdout([]byte("stdin:" + command))
		os.Exit(0)
	case "separate-stderr":
		writeStdout([]byte("stdout-value\n"))
		writeStderr([]byte(winManagedInterpSecret + "-stderr\n"))
		os.Exit(0)
	case "fail-with-stderr":
		writeStdout([]byte("partial\n"))
		writeStderr([]byte(winManagedInterpSecret + "-stderr\n"))
		os.Exit(7)
	case "exact-limit":
		writeStdout(bytes.Repeat([]byte("a"), maxCommandOutput))
		os.Exit(0)
	case "over-limit":
		writeStdout(bytes.Repeat([]byte("b"), maxCommandOutput+1))
		os.Exit(0)
	case "inherit-success", "inherit-fail":
		descendant := winManagedInterpSpawnHolder()
		conn := winManagedInterpControlConnect(control)
		if err := json.NewEncoder(conn).Encode(winManagedInterpEvent{
			LeaderPID:     os.Getpid(),
			DescendantPID: descendant,
		}); err != nil {
			os.Exit(2)
		}
		line, err := bufio.NewReader(conn).ReadString('\n')
		if err != nil || line != "exit\n" {
			os.Exit(2)
		}
		if mode == "inherit-fail" {
			os.Exit(7)
		}
		os.Exit(0)
	case "live-tree":
		descendant := winManagedInterpSpawnHolder()
		conn := winManagedInterpControlConnect(control)
		if err := json.NewEncoder(conn).Encode(winManagedInterpEvent{
			LeaderPID:     os.Getpid(),
			DescendantPID: descendant,
		}); err != nil {
			os.Exit(2)
		}
		select {}
	case "hold-open":
		select {}
	default:
		os.Exit(2)
	}
}

func winManagedInterpSpawnHolder() int {
	exe, err := os.Executable()
	if err != nil {
		os.Exit(2)
	}
	child := exec.Command(exe, winManagedInterpRunArg, "--", "hold-open", "-")
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := child.Start(); err != nil {
		os.Exit(2)
	}
	// The holder deliberately outlives the leader and keeps the inherited
	// output handles open until the managed job is stopped or retired.
	return child.Process.Pid
}

func winManagedInterpControlConnect(addr string) net.Conn {
	conn, err := net.DialTimeout("tcp4", addr, 5*time.Second)
	if err != nil {
		os.Exit(2)
	}
	return conn
}

type winManagedInterpTimer struct {
	duration time.Duration
	fire     chan time.Time
	stopOnce sync.Once
	stopped  chan struct{}
}

func (t *winManagedInterpTimer) stop() {
	t.stopOnce.Do(func() { close(t.stopped) })
}

type winManagedInterpTimers struct {
	mu      sync.Mutex
	timers  []*winManagedInterpTimer
	created chan *winManagedInterpTimer
}

func newWinManagedInterpTimers() *winManagedInterpTimers {
	return &winManagedInterpTimers{created: make(chan *winManagedInterpTimer, 8)}
}

func (f *winManagedInterpTimers) newTimer(delay time.Duration) interpolationDrainTimer {
	timer := &winManagedInterpTimer{
		duration: delay,
		fire:     make(chan time.Time, 1),
		stopped:  make(chan struct{}),
	}
	f.mu.Lock()
	f.timers = append(f.timers, timer)
	f.mu.Unlock()
	f.created <- timer
	return interpolationDrainTimer{C: timer.fire, stop: timer.stop}
}

func (f *winManagedInterpTimers) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.timers)
}

func (f *winManagedInterpTimers) waitCreated(t *testing.T) *winManagedInterpTimer {
	t.Helper()
	timer := time.NewTimer(winManagedInterpWait)
	defer timer.Stop()
	select {
	case created := <-f.created:
		return created
	case <-timer.C:
		t.Fatal("interpolation drain timer was not armed")
		return nil
	}
}

func waitWinManagedInterpStopped(t *testing.T, timer *winManagedInterpTimer) {
	t.Helper()
	select {
	case <-timer.stopped:
	case <-time.After(winManagedInterpWait):
		t.Fatal("interpolation drain timer was not stopped")
	}
}

type winManagedInterpResult struct {
	output string
	err    error
}

func startWinManagedInterpolation(t *testing.T, parent context.Context, command string, opts interpolationOptions) <-chan winManagedInterpResult {
	t.Helper()
	results := make(chan winManagedInterpResult, 1)
	go func() {
		out, err := runInterpolationCommandWith(parent, command, opts)
		results <- winManagedInterpResult{output: out, err: err}
	}()
	return results
}

func waitWinManagedInterpolation(t *testing.T, results <-chan winManagedInterpResult) winManagedInterpResult {
	t.Helper()
	timer := time.NewTimer(winManagedInterpWait)
	defer timer.Stop()
	select {
	case result := <-results:
		return result
	case <-timer.C:
		t.Fatal("interpolation command did not settle")
		return winManagedInterpResult{}
	}
}

func winManagedInterpShell(exe string, transport shellutil.CommandTransport) shellutil.Config {
	return shellutil.Config{
		Shell:            exe,
		Args:             []string{winManagedInterpRunArg, "--"},
		CommandTransport: transport,
	}
}

func winManagedInterpOptions(exe string, transport shellutil.CommandTransport, timers *winManagedInterpTimers) interpolationOptions {
	opts := interpolationOptions{
		resolveShell: func() (shellutil.Config, error) {
			return winManagedInterpShell(exe, transport), nil
		},
	}
	if timers != nil {
		opts.newDrainTimer = timers.newTimer
	}
	return opts
}

type winManagedInterpControl struct {
	t        *testing.T
	listener *net.TCPListener
	conn     net.Conn
}

func newWinManagedInterpControl(t *testing.T) *winManagedInterpControl {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	c := &winManagedInterpControl{t: t, listener: listener}
	t.Cleanup(func() {
		if c.conn != nil {
			_ = c.conn.Close()
		}
		_ = listener.Close()
	})
	return c
}

func (c *winManagedInterpControl) addr() string { return c.listener.Addr().String() }

func (c *winManagedInterpControl) acceptEvent() winManagedInterpEvent {
	c.t.Helper()
	deadline := time.Now().Add(winManagedInterpWait)
	if err := c.listener.SetDeadline(deadline); err != nil {
		c.t.Fatal(err)
	}
	conn, err := c.listener.AcceptTCP()
	if err != nil {
		c.t.Fatalf("accept interpolation fixture: %v", err)
	}
	c.conn = conn
	if err := conn.SetDeadline(deadline); err != nil {
		c.t.Fatal(err)
	}
	var event winManagedInterpEvent
	if err := json.NewDecoder(conn).Decode(&event); err != nil {
		c.t.Fatalf("decode interpolation fixture event: %v", err)
	}
	if event.LeaderPID <= 0 || event.DescendantPID <= 0 || event.LeaderPID == event.DescendantPID {
		c.t.Fatalf("invalid interpolation fixture event: %+v", event)
	}
	return event
}

func (c *winManagedInterpControl) releaseExit() {
	c.t.Helper()
	if c.conn == nil {
		c.t.Fatal("interpolation fixture is not connected")
	}
	if _, err := io.WriteString(c.conn, "exit\n"); err != nil {
		c.t.Fatalf("release interpolation leader: %v", err)
	}
}

func openWinManagedInterpProcess(t *testing.T, exe string, pid int) windows.Handle {
	t.Helper()
	access := uint32(windows.SYNCHRONIZE | windows.PROCESS_TERMINATE | windows.PROCESS_QUERY_LIMITED_INFORMATION)
	handle, err := windows.OpenProcess(access, false, uint32(pid))
	if err != nil {
		t.Fatalf("open interpolation fixture PID %d: %v", pid, err)
	}
	got, err := windows.GetProcessId(handle)
	if err != nil || got != uint32(pid) {
		_ = windows.CloseHandle(handle)
		t.Fatalf("interpolation fixture identity = %d, %v; want PID %d", got, err, pid)
	}
	image, err := testutil.ProcessImage(handle)
	if err != nil {
		_ = windows.CloseHandle(handle)
		t.Fatalf("interpolation fixture image: %v", err)
	}
	if !strings.EqualFold(filepath.Clean(image), filepath.Clean(exe)) {
		_ = windows.CloseHandle(handle)
		t.Fatalf("interpolation fixture image = %q; want %q", image, exe)
	}
	t.Cleanup(func() {
		event, _ := windows.WaitForSingleObject(handle, 0)
		if event == uint32(windows.WAIT_TIMEOUT) {
			_ = windows.TerminateProcess(handle, 1)
			_, _ = windows.WaitForSingleObject(handle, uint32(winManagedInterpWait/time.Millisecond))
		}
		_ = windows.CloseHandle(handle)
	})
	return handle
}

func assertWinManagedInterpLive(t *testing.T, name string, handle windows.Handle) {
	t.Helper()
	event, err := windows.WaitForSingleObject(handle, 0)
	if err != nil || event != uint32(windows.WAIT_TIMEOUT) {
		t.Fatalf("%s before assertion wait = %#x, %v; want WAIT_TIMEOUT", name, event, err)
	}
}

func assertWinManagedInterpExited(t *testing.T, name string, handle windows.Handle) uint32 {
	t.Helper()
	event, err := windows.WaitForSingleObject(handle, uint32(winManagedInterpWait/time.Millisecond))
	if err != nil || event != windows.WAIT_OBJECT_0 {
		t.Fatalf("%s exit wait = %#x, %v; want WAIT_OBJECT_0", name, event, err)
	}
	var code uint32
	if err := windows.GetExitCodeProcess(handle, &code); err != nil {
		t.Fatalf("%s exit code: %v", name, err)
	}
	if code == 3 {
		t.Fatalf("%s exited from the fixture watchdog", name)
	}
	return code
}

func assertWinManagedInterpNoSecret(t *testing.T, text string) {
	t.Helper()
	if strings.Contains(text, winManagedInterpSecret) {
		t.Fatalf("interpolation result leaked the synthetic secret: %q", text)
	}
}

func TestWinManagedInterpolation(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe, err = filepath.Abs(exe)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("separate stderr", func(t *testing.T) {
		command := "separate-stderr - " + winManagedInterpSecret
		result := waitWinManagedInterpolation(t, startWinManagedInterpolation(t, context.Background(), command, winManagedInterpOptions(exe, shellutil.TransportArgv, nil)))
		if result.err != nil || result.output != "stdout-value" {
			t.Fatalf("separate stderr result = %q, %v", result.output, result.err)
		}
		assertWinManagedInterpNoSecret(t, result.output)
	})

	t.Run("leader failure hides stderr", func(t *testing.T) {
		command := "fail-with-stderr - " + winManagedInterpSecret
		result := waitWinManagedInterpolation(t, startWinManagedInterpolation(t, context.Background(), command, winManagedInterpOptions(exe, shellutil.TransportArgv, nil)))
		if result.output != "" || result.err == nil || result.err.Error() != "interpolation command failed" || ErrorClass(result.err) != "command" {
			t.Fatalf("leader failure result = %q, %v", result.output, result.err)
		}
		assertWinManagedInterpNoSecret(t, result.err.Error())
	})

	t.Run("exact output limit", func(t *testing.T) {
		command := "exact-limit - " + winManagedInterpSecret
		result := waitWinManagedInterpolation(t, startWinManagedInterpolation(t, context.Background(), command, winManagedInterpOptions(exe, shellutil.TransportArgv, nil)))
		if result.err != nil || len(result.output) != maxCommandOutput || result.output != strings.Repeat("a", maxCommandOutput) {
			t.Fatalf("exact limit result length=%d err=%v", len(result.output), result.err)
		}
	})

	t.Run("one byte over output limit", func(t *testing.T) {
		command := "over-limit - " + winManagedInterpSecret
		result := waitWinManagedInterpolation(t, startWinManagedInterpolation(t, context.Background(), command, winManagedInterpOptions(exe, shellutil.TransportArgv, nil)))
		if result.output != "" || result.err == nil || ErrorClass(result.err) != "limit" ||
			result.err.Error() != "interpolation command output exceeds the configured limit" {
			t.Fatalf("overflow result = %q, %v", result.output, result.err)
		}
	})

	t.Run("stdin transport", func(t *testing.T) {
		command := "stdin-exec - " + winManagedInterpSecret
		result := waitWinManagedInterpolation(t, startWinManagedInterpolation(t, context.Background(), command, winManagedInterpOptions(exe, shellutil.TransportStdin, nil)))
		if result.err != nil || result.output != "stdin:"+command {
			t.Fatalf("stdin transport result = %q, %v", result.output, result.err)
		}
	})

	t.Run("start failure hides command", func(t *testing.T) {
		opts := interpolationOptions{
			resolveShell: func() (shellutil.Config, error) {
				return shellutil.Config{
					Shell: filepath.Join(t.TempDir(), "missing-"+winManagedInterpSecret+".exe"),
					Args:  []string{winManagedInterpSecret + "-arg"},
				}, nil
			},
		}
		result := waitWinManagedInterpolation(t, startWinManagedInterpolation(t, context.Background(), winManagedInterpSecret+"-command", opts))
		if result.output != "" || result.err == nil || result.err.Error() != "cannot start interpolation command" || ErrorClass(result.err) != "command" {
			t.Fatalf("start failure result = %q, %v", result.output, result.err)
		}
		assertWinManagedInterpNoSecret(t, result.err.Error())

		opts.resolveShell = func() (shellutil.Config, error) {
			return shellutil.Config{}, errors.New("resolution secret " + winManagedInterpSecret)
		}
		result = waitWinManagedInterpolation(t, startWinManagedInterpolation(t, context.Background(), winManagedInterpSecret+"-command", opts))
		if result.output != "" || result.err == nil || result.err.Error() != "cannot start interpolation command" || ErrorClass(result.err) != "command" {
			t.Fatalf("resolution failure result = %q, %v", result.output, result.err)
		}
		assertWinManagedInterpNoSecret(t, result.err.Error())
	})

	t.Run("inherited output successful leader", func(t *testing.T) {
		control := newWinManagedInterpControl(t)
		timers := newWinManagedInterpTimers()
		command := "inherit-success " + control.addr() + " " + winManagedInterpSecret
		results := startWinManagedInterpolation(t, context.Background(), command, winManagedInterpOptions(exe, shellutil.TransportArgv, timers))
		event := control.acceptEvent()
		leader := openWinManagedInterpProcess(t, exe, event.LeaderPID)
		descendant := openWinManagedInterpProcess(t, exe, event.DescendantPID)
		assertWinManagedInterpLive(t, "leader", leader)
		assertWinManagedInterpLive(t, "descendant", descendant)
		if timers.count() != 0 {
			t.Fatalf("drain timer armed before leader exit: %d", timers.count())
		}
		control.releaseExit()
		drain := timers.waitCreated(t)
		if drain.duration != commandDrainDelay {
			t.Fatalf("drain timer duration = %v; want %v", drain.duration, commandDrainDelay)
		}
		drain.fire <- time.Now()
		result := waitWinManagedInterpolation(t, results)
		if result.output != "" || result.err == nil || result.err.Error() != "interpolation command output pipes stayed open" || ErrorClass(result.err) != "command" {
			t.Fatalf("inherited success result = %q, %v", result.output, result.err)
		}
		assertWinManagedInterpNoSecret(t, result.err.Error())
		assertWinManagedInterpExited(t, "leader", leader)
		assertWinManagedInterpExited(t, "descendant", descendant)
		waitWinManagedInterpStopped(t, drain)
	})

	t.Run("inherited output failing leader", func(t *testing.T) {
		control := newWinManagedInterpControl(t)
		timers := newWinManagedInterpTimers()
		command := "inherit-fail " + control.addr() + " " + winManagedInterpSecret
		results := startWinManagedInterpolation(t, context.Background(), command, winManagedInterpOptions(exe, shellutil.TransportArgv, timers))
		event := control.acceptEvent()
		leader := openWinManagedInterpProcess(t, exe, event.LeaderPID)
		descendant := openWinManagedInterpProcess(t, exe, event.DescendantPID)
		assertWinManagedInterpLive(t, "leader", leader)
		assertWinManagedInterpLive(t, "descendant", descendant)
		if timers.count() != 0 {
			t.Fatalf("drain timer armed before leader exit: %d", timers.count())
		}
		control.releaseExit()
		drain := timers.waitCreated(t)
		drain.fire <- time.Now()
		result := waitWinManagedInterpolation(t, results)
		if result.output != "" || result.err == nil || result.err.Error() != "interpolation command failed" || ErrorClass(result.err) != "command" {
			t.Fatalf("inherited failure result = %q, %v", result.output, result.err)
		}
		assertWinManagedInterpNoSecret(t, result.err.Error())
		if code := assertWinManagedInterpExited(t, "leader", leader); code != 7 {
			t.Fatalf("leader exit code = %d; want 7", code)
		}
		assertWinManagedInterpExited(t, "descendant", descendant)
		waitWinManagedInterpStopped(t, drain)
	})

	t.Run("cancellation during drain", func(t *testing.T) {
		control := newWinManagedInterpControl(t)
		timers := newWinManagedInterpTimers()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		command := "inherit-success " + control.addr() + " " + winManagedInterpSecret
		results := startWinManagedInterpolation(t, ctx, command, winManagedInterpOptions(exe, shellutil.TransportArgv, timers))
		event := control.acceptEvent()
		leader := openWinManagedInterpProcess(t, exe, event.LeaderPID)
		descendant := openWinManagedInterpProcess(t, exe, event.DescendantPID)
		assertWinManagedInterpLive(t, "leader", leader)
		assertWinManagedInterpLive(t, "descendant", descendant)
		control.releaseExit()
		drain := timers.waitCreated(t)
		select {
		case <-drain.stopped:
			t.Fatal("drain timer stopped before completion")
		default:
		}
		cancel()
		result := waitWinManagedInterpolation(t, results)
		if result.output != "" || !errors.Is(result.err, context.Canceled) || ErrorClass(result.err) != "cancelled" {
			t.Fatalf("cancellation during drain result = %q, %v", result.output, result.err)
		}
		assertWinManagedInterpNoSecret(t, result.err.Error())
		if timers.count() != 1 {
			t.Fatalf("drain timers after cancellation = %d; want one non-resetting timer", timers.count())
		}
		waitWinManagedInterpStopped(t, drain)
		assertWinManagedInterpExited(t, "leader", leader)
		assertWinManagedInterpExited(t, "descendant", descendant)
	})

	t.Run("live tree cancellation", func(t *testing.T) {
		control := newWinManagedInterpControl(t)
		timers := newWinManagedInterpTimers()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		command := "live-tree " + control.addr() + " " + winManagedInterpSecret
		results := startWinManagedInterpolation(t, ctx, command, winManagedInterpOptions(exe, shellutil.TransportArgv, timers))
		event := control.acceptEvent()
		leader := openWinManagedInterpProcess(t, exe, event.LeaderPID)
		descendant := openWinManagedInterpProcess(t, exe, event.DescendantPID)
		assertWinManagedInterpLive(t, "leader", leader)
		assertWinManagedInterpLive(t, "descendant", descendant)
		if timers.count() != 0 {
			t.Fatalf("drain timer armed before cancellation: %d", timers.count())
		}
		cancel()
		result := waitWinManagedInterpolation(t, results)
		if result.output != "" || !errors.Is(result.err, context.Canceled) || ErrorClass(result.err) != "cancelled" {
			t.Fatalf("live cancellation result = %q, %v", result.output, result.err)
		}
		assertWinManagedInterpNoSecret(t, result.err.Error())
		if timers.count() != 1 {
			t.Fatalf("drain timers after live cancellation = %d; want one", timers.count())
		}
		drain := timers.waitCreated(t)
		if drain.duration != commandDrainDelay {
			t.Fatalf("live cancellation timer duration = %v; want %v", drain.duration, commandDrainDelay)
		}
		waitWinManagedInterpStopped(t, drain)
		assertWinManagedInterpExited(t, "leader", leader)
		assertWinManagedInterpExited(t, "descendant", descendant)
	})
}
