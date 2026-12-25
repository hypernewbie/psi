//go:build windows && acceptance

package app

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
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

	"github.com/hypernewbie/psi/internal/testutil"
)

const (
	winManagedShellLifecycleTest    = "TestWinManagedShellLifecycle"
	winManagedShellLifecycleRelease = "release"
	winManagedShellLifecycleStdout  = "psi-managed-shell-lifecycle-stdout"
	winManagedShellLifecycleStderr  = "psi-managed-shell-lifecycle-stderr"
)

func TestWinManagedShellLifecycle(t *testing.T) {
	if testutil.MCPTreeHelperActive(winManagedShellLifecycleTest) {
		testutil.RunMCPTreeHelperWithCommands(t, winManagedShellLifecycleTest, winManagedShellLifecycleLeader)
		return
	}
	binary := rpcTestBinary()
	if binary == "" {
		t.Skip("managed shell lifecycle proof requires -psi-test-binary")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("normal completion", func(t *testing.T) {
		runWinManagedShellNormal(t, binary)
	})
	t.Run("abort after readiness", func(t *testing.T) {
		runWinManagedShellAbort(t, binary)
	})
}

func winManagedShellLifecycleLeader(_ net.Conn, _ testutil.MCPTreeEvent, commands <-chan string) error {
	for command := range commands {
		if command != winManagedShellLifecycleRelease {
			continue
		}
		if _, err := fmt.Fprintln(os.Stdout, winManagedShellLifecycleStdout); err != nil {
			return err
		}
		if _, err := fmt.Fprintln(os.Stderr, winManagedShellLifecycleStderr); err != nil {
			return err
		}
		os.Exit(7)
	}
	return nil
}

func newWinManagedShellLaunch(t *testing.T) (*testutil.MCPTreeFixture, string, []string) {
	t.Helper()
	home := t.TempDir()
	work := t.TempDir()
	agentDir := filepath.Join(home, "agent")
	tmpDir := filepath.Join(home, "tmp")
	for _, dir := range []string{agentDir, tmpDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	fixture := testutil.NewMCPTreeFixture(t, winManagedShellLifecycleTest)
	fixture.StartControl()
	env := appTestEnv(home, agentDir)
	env = append(env, "PSI_SHELL="+fixture.Executable())
	for name, value := range fixture.Env("leader") {
		env = append(env, name+"="+value)
	}
	env = append(env,
		testutil.MCPTreeHelperTestEnv+"="+winManagedShellLifecycleTest,
		testutil.MCPTreeNullChildStdioEnv+"=1",
	)
	return fixture, work, env
}

func assertWinManagedShellJob(t *testing.T, fixture *testutil.MCPTreeFixture, psiPID uint32) {
	t.Helper()
	job := fixture.QueryJob("leader")
	leaderPID := fixture.PID("leader")
	childPID := fixture.PID("child")
	grandchildPID := fixture.PID("grandchild")
	controlPID := fixture.PID("control")
	allowed := map[uint32]string{leaderPID: "leader", childPID: "child", grandchildPID: "grandchild"}
	seen := make(map[uint32]bool, len(job.PIDs))
	for _, pid := range job.PIDs {
		if pid == psiPID {
			t.Fatal("managed shell job contains the Psi process")
		}
		if pid == controlPID {
			t.Fatal("managed shell job contains the control process")
		}
		if _, ok := allowed[pid]; !ok {
			t.Fatalf("managed shell job contains unexpected PID %d", pid)
		}
		if seen[pid] {
			t.Fatalf("managed shell job lists PID %d twice", pid)
		}
		seen[pid] = true
	}
	if len(seen) != 3 || !seen[leaderPID] || !seen[childPID] || !seen[grandchildPID] {
		t.Fatalf("managed shell job must contain exactly leader, child, and grandchild; found %d members", len(seen))
	}
	if job.Flags&windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE == 0 {
		t.Fatal("managed shell job lacks kill-on-close")
	}
}

func runWinManagedShellNormal(t *testing.T, binary string) {
	t.Helper()
	fixture, work, env := newWinManagedShellLaunch(t)
	rpc := startWinShellRPC(t, binary, work, env)
	rpc.send(map[string]any{"id": "tree", "type": "bash", "command": fixture.RunID()})

	fixture.AcceptReady()
	if got := fixture.ParentPID("leader"); got != rpc.psiPID {
		t.Fatalf("leader parent PID = %d; want Psi PID %d", got, rpc.psiPID)
	}
	fixture.OpenHandles()
	roles := []string{"leader", "child", "grandchild", "control"}
	fixture.RequireLive(roles...)
	for _, role := range roles {
		fixture.Ping(role)
	}
	assertWinManagedShellJob(t, fixture, rpc.psiPID)
	if event, err := windows.WaitForSingleObject(rpc.handle, 0); err != nil || event != uint32(windows.WAIT_TIMEOUT) {
		t.Fatalf("Psi before release wait = %#x, %v; want WAIT_TIMEOUT", event, err)
	}

	fixture.SendControl("leader", winManagedShellLifecycleRelease)
	frames := rpc.frames.wait(t, "normal bash completion response", func(frames []map[string]any) bool {
		return findWinShellResponse(frames, "tree", "bash") != nil
	})
	response := findWinShellResponse(frames, "tree", "bash")
	if response == nil || response["success"] != true {
		t.Fatalf("normal bash response = %+v", response)
	}
	data, _ := response["data"].(map[string]any)
	wantOutput := winManagedShellLifecycleStdout + "\n" + winManagedShellLifecycleStderr + "\n"
	if data == nil || data["output"] != wantOutput || data["exitCode"] != float64(7) ||
		data["cancelled"] != false || data["truncated"] != false {
		t.Fatalf("normal bash result = %+v, want merged output and exit 7", data)
	}

	for _, role := range []string{"leader", "child", "grandchild"} {
		fixture.RequireDead(role)
	}
	if exited, code := fixture.Exited("leader"); !exited || code != 7 {
		t.Fatalf("leader exit = signaled:%v code:%d, want code 7", exited, code)
	}
	for _, role := range []string{"child", "grandchild"} {
		exited, code := fixture.Exited(role)
		if !exited {
			t.Fatalf("%s remained live without teardown", role)
		}
		if code == 2 || code == 3 {
			t.Fatalf("%s exited with fixture failure code %d", role, code)
		}
	}
	fixture.RequireLive("control")
	fixture.Ping("control")
	if event, err := windows.WaitForSingleObject(rpc.handle, 0); err != nil || event != uint32(windows.WAIT_TIMEOUT) {
		t.Fatalf("Psi after shell completion wait = %#x, %v; want WAIT_TIMEOUT", event, err)
	}
	if count := countWinShellResponses(rpc.frames.snapshot(), "tree", "bash"); count != 1 {
		t.Fatalf("normal bash responses = %d, want one", count)
	}
	if err := rpc.closeStdinAndWait(); err != nil {
		t.Fatalf("normal RPC shutdown: %v", err)
	}
}

func runWinManagedShellAbort(t *testing.T, binary string) {
	t.Helper()
	fixture, work, env := newWinManagedShellLaunch(t)
	rpc := startWinShellRPC(t, binary, work, env)
	rpc.send(map[string]any{"id": "tree", "type": "bash", "command": fixture.RunID()})

	fixture.AcceptReady()
	if got := fixture.ParentPID("leader"); got != rpc.psiPID {
		t.Fatalf("leader parent PID = %d; want Psi PID %d", got, rpc.psiPID)
	}
	fixture.OpenHandles()
	roles := []string{"leader", "child", "grandchild", "control"}
	fixture.RequireLive(roles...)
	for _, role := range roles {
		fixture.Ping(role)
	}
	assertWinManagedShellJob(t, fixture, rpc.psiPID)

	rpc.send(map[string]any{"id": "abort", "type": "abort_bash"})
	rpc.frames.wait(t, "abort acknowledgement and cancelled bash result", func(frames []map[string]any) bool {
		abort := findWinShellResponse(frames, "abort", "abort_bash")
		bash := findWinShellResponse(frames, "tree", "bash")
		if abort == nil || abort["success"] != true || bash == nil || bash["success"] != true {
			return false
		}
		data, _ := bash["data"].(map[string]any)
		return data != nil && data["cancelled"] == true
	})
	if count := countWinShellResponses(rpc.frames.snapshot(), "tree", "bash"); count != 1 {
		t.Fatalf("cancelled bash responses = %d, want one", count)
	}

	for _, role := range []string{"leader", "child", "grandchild"} {
		fixture.RequireDead(role)
		exited, code := fixture.Exited(role)
		if !exited || code != 1 {
			t.Fatalf("%s exit = signaled:%v code:%d, want explicit termination code 1", role, exited, code)
		}
	}
	fixture.RequireLive("control")
	fixture.Ping("control")

	rpc.send(map[string]any{"id": "state", "type": "get_state"})
	frames := rpc.frames.wait(t, "get_state response after abort", func(frames []map[string]any) bool {
		return findWinShellResponse(frames, "state", "get_state") != nil
	})
	state := findWinShellResponse(frames, "state", "get_state")
	if state == nil || state["success"] != true {
		t.Fatalf("get_state response after abort = %+v", state)
	}
	if count := countWinShellResponses(frames, "tree", "bash"); count != 1 {
		t.Fatalf("bash responses after get_state = %d, want one", count)
	}
	if response := findWinShellResponse(frames, "tree", "bash"); response == nil || response["success"] != true {
		t.Fatalf("cancelled bash response = %+v", response)
	} else if data, _ := response["data"].(map[string]any); data == nil || data["cancelled"] != true {
		t.Fatalf("cancelled bash result = %+v", data)
	}
	if err := rpc.closeStdinAndWait(); err != nil {
		t.Fatalf("abort RPC shutdown: %v", err)
	}
}

func findWinShellResponse(frames []map[string]any, id, command string) map[string]any {
	var found map[string]any
	for _, frame := range frames {
		if frame["type"] == "response" && frame["id"] == id && frame["command"] == command {
			found = frame
		}
	}
	return found
}

func countWinShellResponses(frames []map[string]any, id, command string) int {
	count := 0
	for _, frame := range frames {
		if frame["type"] == "response" && frame["id"] == id && frame["command"] == command {
			count++
		}
	}
	return count
}

type winShellFrameLog struct {
	mu      sync.Mutex
	frames  []map[string]any
	readErr error
	done    bool
	changed chan struct{}
}

func newWinShellFrameLog() *winShellFrameLog {
	return &winShellFrameLog{changed: make(chan struct{}, 1)}
}

func (l *winShellFrameLog) notifyLocked() {
	select {
	case l.changed <- struct{}{}:
	default:
	}
}

func (l *winShellFrameLog) add(frame map[string]any) {
	l.mu.Lock()
	l.frames = append(l.frames, frame)
	l.notifyLocked()
	l.mu.Unlock()
}

func (l *winShellFrameLog) finish(err error) {
	l.mu.Lock()
	l.readErr = err
	l.done = true
	l.notifyLocked()
	l.mu.Unlock()
}

func (l *winShellFrameLog) snapshot() []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]map[string]any(nil), l.frames...)
}

func (l *winShellFrameLog) wait(t *testing.T, what string, predicate func([]map[string]any) bool) []map[string]any {
	t.Helper()
	timer := time.NewTimer(winManagedShellWait)
	defer timer.Stop()
	for {
		l.mu.Lock()
		frames := append([]map[string]any(nil), l.frames...)
		done := l.done
		readErr := l.readErr
		ok := predicate(frames)
		l.mu.Unlock()
		if ok {
			return frames
		}
		if done {
			t.Fatalf("RPC stdout ended before %s: %v", what, readErr)
		}
		select {
		case <-l.changed:
		case <-timer.C:
			t.Fatalf("timed out waiting for %s; frames=%v", what, frames)
		}
	}
}

type winShellStderrLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *winShellStderrLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *winShellStderrLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

type winShellRPC struct {
	t         *testing.T
	cmd       *exec.Cmd
	psiPID    uint32
	handle    windows.Handle
	stdin     *os.File
	stdout    *os.File
	stderr    *os.File
	frames    *winShellFrameLog
	stderrLog *winShellStderrLog
	waitDone  chan error
	reaped    bool
	outDone   chan struct{}
	errDone   chan struct{}
}

func startWinShellRPC(t *testing.T, binary, work string, env []string) *winShellRPC {
	t.Helper()
	stdinReader, stdinWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdoutReader, stdoutWriter, err := os.Pipe()
	if err != nil {
		_ = stdinReader.Close()
		_ = stdinWriter.Close()
		t.Fatal(err)
	}
	stderrReader, stderrWriter, err := os.Pipe()
	if err != nil {
		_ = stdinReader.Close()
		_ = stdinWriter.Close()
		_ = stdoutReader.Close()
		_ = stdoutWriter.Close()
		t.Fatal(err)
	}
	cmd := exec.Command(binary,
		"--mode", "rpc",
		"--deny-project",
		"--no-session",
		"--no-context-files",
		"--no-skills",
		"--no-themes",
	)
	cmd.Dir = work
	cmd.Env = env
	cmd.Stdin = stdinReader
	cmd.Stdout = stdoutWriter
	cmd.Stderr = stderrWriter
	if err := cmd.Start(); err != nil {
		_ = stdinReader.Close()
		_ = stdinWriter.Close()
		_ = stdoutReader.Close()
		_ = stdoutWriter.Close()
		_ = stderrReader.Close()
		_ = stderrWriter.Close()
		t.Fatal(err)
	}
	_ = stdinReader.Close()
	_ = stdoutWriter.Close()
	_ = stderrWriter.Close()

	p := &winShellRPC{
		t:         t,
		cmd:       cmd,
		psiPID:    uint32(cmd.Process.Pid),
		stdin:     stdinWriter,
		stdout:    stdoutReader,
		stderr:    stderrReader,
		frames:    newWinShellFrameLog(),
		stderrLog: &winShellStderrLog{},
		waitDone:  make(chan error, 1),
		outDone:   make(chan struct{}),
		errDone:   make(chan struct{}),
	}
	t.Cleanup(p.cleanup)
	go func() { p.waitDone <- cmd.Wait() }()
	go func() {
		defer close(p.outDone)
		reader := bufio.NewReader(stdoutReader)
		for {
			line, readErr := reader.ReadBytes('\n')
			if len(bytes.TrimSpace(line)) > 0 {
				var frame map[string]any
				if err := json.Unmarshal(line, &frame); err != nil {
					p.frames.finish(fmt.Errorf("decode RPC frame %q: %w", line, err))
					return
				}
				p.frames.add(frame)
			}
			if readErr != nil {
				if !errors.Is(readErr, io.EOF) {
					p.frames.finish(fmt.Errorf("read RPC stdout: %w", readErr))
				} else {
					p.frames.finish(nil)
				}
				return
			}
		}
	}()
	go func() {
		defer close(p.errDone)
		_, _ = io.Copy(p.stderrLog, stderrReader)
	}()

	access := uint32(windows.SYNCHRONIZE | windows.PROCESS_TERMINATE | windows.PROCESS_QUERY_LIMITED_INFORMATION)
	handle, err := windows.OpenProcess(access, false, p.psiPID)
	if err != nil {
		t.Fatalf("open Psi process: %v", err)
	}
	p.handle = handle
	if got, err := windows.GetProcessId(handle); err != nil || got != p.psiPID {
		t.Fatalf("Psi handle identity = %d, %v; want PID %d", got, err, p.psiPID)
	}
	image, err := testutil.ProcessImage(handle)
	if err != nil {
		t.Fatalf("Psi process image: %v", err)
	}
	if !strings.EqualFold(filepath.Clean(image), filepath.Clean(binary)) {
		t.Fatalf("Psi process image = %q; want %q", image, binary)
	}
	return p
}

func (p *winShellRPC) send(frame map[string]any) {
	p.t.Helper()
	if p.stdin == nil {
		p.t.Fatal("RPC stdin is closed")
	}
	line, err := json.Marshal(frame)
	if err != nil {
		p.t.Fatal(err)
	}
	if _, err := p.stdin.Write(append(line, '\n')); err != nil {
		p.t.Fatalf("write RPC command %v: %v", frame["type"], err)
	}
}

func (p *winShellRPC) closeStdinAndWait() error {
	if p.stdin != nil {
		err := p.stdin.Close()
		p.stdin = nil
		if err != nil {
			return fmt.Errorf("close RPC stdin: %w", err)
		}
	}
	select {
	case err := <-p.waitDone:
		p.reaped = true
		if err != nil {
			return fmt.Errorf("Psi RPC exit: %w; stderr: %s", err, p.stderrLog.String())
		}
		return nil
	case <-time.After(winManagedShellWait):
		return fmt.Errorf("Psi RPC did not exit after stdin close; stderr: %s", p.stderrLog.String())
	}
}

func (p *winShellRPC) cleanup() {
	if p.stdin != nil {
		_ = p.stdin.Close()
		p.stdin = nil
	}
	if p.handle != 0 {
		event, _ := windows.WaitForSingleObject(p.handle, 0)
		if event == uint32(windows.WAIT_TIMEOUT) {
			_ = windows.TerminateProcess(p.handle, 1)
			_, _ = windows.WaitForSingleObject(p.handle, uint32(winManagedShellWait/time.Millisecond))
		}
		_ = windows.CloseHandle(p.handle)
		p.handle = 0
	}
	if !p.reaped {
		select {
		case <-p.waitDone:
			p.reaped = true
		case <-time.After(winManagedShellWait):
			p.t.Errorf("Psi RPC process did not reap")
		}
	}
	for _, item := range []struct {
		name string
		done <-chan struct{}
		file *os.File
	}{
		{"stdout reader", p.outDone, p.stdout},
		{"stderr reader", p.errDone, p.stderr},
	} {
		select {
		case <-item.done:
		case <-time.After(winManagedShellWait):
			_ = item.file.Close()
			p.t.Errorf("Psi %s did not finish", item.name)
		}
	}
	_ = p.stdout.Close()
	_ = p.stderr.Close()
}
