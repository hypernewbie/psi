//go:build windows && acceptance

package app

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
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
	winManagedShellOwnerTest = "TestWinManagedShellOwnerExit"
	winManagedShellMarker    = "psi-managed-shell-marker"
	winManagedShellWait      = 10 * time.Second
)

var managedLegacyShell = flag.Bool("managed-legacy", false, "expect the legacy shell launch path in managed process acceptance tests")

// winManagedShellHelperTests is the closed allowlist of helper tests that
// TestMain may select for a fixture leader.
var winManagedShellHelperTests = map[string]bool{
	winManagedShellOwnerTest:     true,
	winManagedShellLifecycleTest: true,
	winMCPJobShellHelperTest:     true,
}

// TestMain recognizes only the fixture leader launched as Psi's shell with the
// exact -c <run-id> pair. That invocation becomes the selected tagged helper
// test (defaulting to the owner-exit helper when no selector is set); all
// other test binary invocations stay unchanged.
func TestMain(m *testing.M) {
	if os.Getenv(testutil.MCPTreeHelperEnv) == "1" &&
		os.Getenv(testutil.MCPTreeRoleEnv) == "leader" &&
		len(os.Args) == 3 &&
		os.Args[1] == "-c" &&
		os.Args[2] == os.Getenv(testutil.MCPTreeRunEnv) {
		helperTest := os.Getenv(testutil.MCPTreeHelperTestEnv)
		if !winManagedShellHelperTests[helperTest] {
			helperTest = winManagedShellOwnerTest
		}
		os.Args = []string{os.Args[0], "-test.run=^" + helperTest + "$"}
	}
	os.Exit(m.Run())
}

func TestWinManagedShellOwnerExit(t *testing.T) {
	if testutil.MCPTreeHelperActive(winManagedShellOwnerTest) {
		testutil.RunMCPTreeHelper(t, winManagedShellOwnerTest, func(_ net.Conn, _ testutil.MCPTreeEvent) error {
			if _, err := fmt.Fprintln(os.Stdout, winManagedShellMarker); err != nil {
				return err
			}
			select {}
		})
		return
	}

	binary := rpcTestBinary()
	if binary == "" {
		t.Skip("managed shell owner-exit proof requires -psi-test-binary")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}

	home := t.TempDir()
	work := t.TempDir()
	agentDir := filepath.Join(home, "agent")
	tmpDir := filepath.Join(home, "tmp")
	for _, dir := range []string{agentDir, tmpDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	fixture := testutil.NewMCPTreeFixture(t, winManagedShellOwnerTest)
	fixture.StartControl()

	env := appTestEnv(home, agentDir)
	env = append(env, "PSI_SHELL="+fixture.Executable())
	for name, value := range fixture.Env("leader") {
		env = append(env, name+"="+value)
	}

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
	psiPID := uint32(cmd.Process.Pid)
	_ = stdinReader.Close()
	_ = stdoutWriter.Close()
	_ = stderrWriter.Close()

	psiAccess := uint32(windows.SYNCHRONIZE | windows.PROCESS_TERMINATE | windows.PROCESS_QUERY_LIMITED_INFORMATION)
	psiHandle, err := windows.OpenProcess(psiAccess, false, psiPID)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("open Psi process: %v", err)
	}
	psiReaped := false
	t.Cleanup(func() {
		if psiHandle != 0 {
			event, _ := windows.WaitForSingleObject(psiHandle, 0)
			if event == uint32(windows.WAIT_TIMEOUT) {
				_ = windows.TerminateProcess(psiHandle, 1)
				_, _ = windows.WaitForSingleObject(psiHandle, uint32(winManagedShellWait/time.Millisecond))
			}
			_ = windows.CloseHandle(psiHandle)
			psiHandle = 0
		}
		if !psiReaped {
			_ = cmd.Wait()
			psiReaped = true
		}
		_ = stdinWriter.Close()
	})
	if got, err := windows.GetProcessId(psiHandle); err != nil || got != psiPID {
		t.Fatalf("Psi handle identity = %d, %v; want PID %d", got, err, psiPID)
	}
	image, err := testutil.ProcessImage(psiHandle)
	if err != nil {
		t.Fatalf("Psi process image: %v", err)
	}
	if !strings.EqualFold(filepath.Clean(image), filepath.Clean(binary)) {
		t.Fatalf("Psi process image = %q; want %q", image, binary)
	}

	var markerOnce sync.Once
	markerSeen := make(chan struct{})
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		defer stdoutReader.Close()
		reader := bufio.NewReader(stdoutReader)
		var deltas strings.Builder
		for {
			line, readErr := reader.ReadBytes('\n')
			if len(bytes.TrimSpace(line)) > 0 {
				var frame map[string]any
				if json.Unmarshal(line, &frame) == nil &&
					frame["type"] == "bash_execution_update" &&
					frame["id"] == "tree" {
					if delta, ok := frame["delta"].(string); ok {
						deltas.WriteString(delta)
						if strings.Contains(deltas.String(), winManagedShellMarker) {
							markerOnce.Do(func() { close(markerSeen) })
						}
					}
				}
			}
			if readErr != nil {
				return
			}
		}
	}()
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		defer stderrReader.Close()
		_, _ = io.Copy(io.Discard, stderrReader)
	}()

	command, err := json.Marshal(map[string]any{
		"id":      "tree",
		"type":    "bash",
		"command": fixture.RunID(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stdinWriter.Write(append(command, '\n')); err != nil {
		t.Fatal(err)
	}

	fixture.AcceptReady()
	if got := fixture.ParentPID("leader"); got != psiPID {
		t.Fatalf("leader parent PID = %d; want Psi process PID", got)
	}
	select {
	case <-markerSeen:
	case <-streamDone:
		t.Fatal("Psi output stream ended before the shell marker arrived")
	case <-time.After(winManagedShellWait):
		t.Fatal("shell marker did not arrive on bash_execution_update")
	}

	fixture.OpenHandles()
	roles := []string{"leader", "child", "grandchild", "control"}
	fixture.RequireLive(roles...)
	for _, role := range roles {
		fixture.Ping(role)
	}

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
	killOnClose := job.Flags&windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE != 0
	if *managedLegacyShell {
		if !seen[leaderPID] {
			t.Fatal("legacy shell job does not contain the leader")
		}
		if killOnClose {
			t.Fatal("legacy shell job has kill-on-close enabled")
		}
	} else {
		if len(seen) != 3 || !seen[leaderPID] || !seen[childPID] || !seen[grandchildPID] {
			t.Fatalf("managed shell job must contain exactly leader, child, and grandchild; found %d members", len(seen))
		}
		if !killOnClose {
			t.Fatal("managed shell job lacks kill-on-close")
		}
	}

	// Terminate only the verified Psi process, then reap it.
	if err := windows.TerminateProcess(psiHandle, 1); err != nil {
		t.Fatalf("terminate Psi process: %v", err)
	}
	event, err := windows.WaitForSingleObject(psiHandle, uint32(winManagedShellWait/time.Millisecond))
	if err != nil || event != windows.WAIT_OBJECT_0 {
		t.Fatalf("Psi termination wait = %#x, %v; want WAIT_OBJECT_0", event, err)
	}
	_ = cmd.Wait()
	psiReaped = true
	closeErr := windows.CloseHandle(psiHandle)
	psiHandle = 0
	if closeErr != nil {
		t.Fatalf("close Psi process handle: %v", closeErr)
	}

	checkFixtureExit := func(role string) {
		t.Helper()
		exited, code := fixture.Exited(role)
		if exited && (code == 2 || code == 3) {
			t.Fatalf("%s exited with fixture failure code %d", role, code)
		}
	}
	if *managedLegacyShell {
		fixture.Ping("leader")
		for _, role := range []string{"leader", "child", "grandchild"} {
			checkFixtureExit(role)
		}
		fixture.RequireLive("control")
		fixture.Ping("control")
	} else {
		for _, role := range []string{"leader", "child", "grandchild"} {
			fixture.RequireDead(role)
			exited, code := fixture.Exited(role)
			if !exited || code == 2 || code == 3 {
				t.Fatalf("%s did not exit cleanly after Psi death: exited=%v code=%d", role, exited, code)
			}
		}
		fixture.RequireLive("control")
		fixture.Ping("control")
	}
}
