//go:build windows

package testutil

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

const (
	testJobListHelperEnv = "PSI_TEST_MCP_TREE_JOB_LIST_HELPER"
	testJobListCount     = 17
	testJobListWait      = 10 * time.Second
	testJobListWatchdog  = 30 * time.Second
)

// TestWinMCPTreeJobListHelper is the exact-selector idle helper used to fill
// a job beyond the initial 16 process-list slots.
func TestWinMCPTreeJobListHelper(t *testing.T) {
	if os.Getenv(testJobListHelperEnv) != "1" {
		return
	}
	watchdog := time.AfterFunc(testJobListWatchdog, func() { os.Exit(3) })
	defer watchdog.Stop()
	if _, err := fmt.Fprintln(os.Stdout, "ready"); err != nil {
		os.Exit(2)
	}
	select {}
}

// TestWinMCPTreeJobQueryGrowsPastInitialBuffer proves the job query retries
// ERROR_MORE_DATA and returns every member of a job larger than 16 processes.
func TestWinMCPTreeJobQueryGrowsPastInitialBuffer(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe, err = filepath.Abs(exe)
	if err != nil {
		t.Fatal(err)
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	readPipe, writePipe, err := os.Pipe()
	if err != nil {
		_ = windows.CloseHandle(job)
		t.Fatal(err)
	}
	var (
		cmds    []*exec.Cmd
		handles []windows.Handle
	)
	t.Cleanup(func() {
		_ = windows.TerminateJobObject(job, 0)
		for _, cmd := range cmds {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
		}
		allExited := false
		if len(handles) > 0 {
			event, waitErr := windows.WaitForMultipleObjects(
				handles,
				true,
				uint32(testJobListWait/time.Millisecond),
			)
			allExited = waitErr == nil && event == windows.WAIT_OBJECT_0
			if !allExited {
				t.Errorf("job helpers exit wait = %#x, %v; want WAIT_OBJECT_0", event, waitErr)
			}
		}
		if allExited {
			for _, cmd := range cmds {
				if cmd.Process != nil {
					_ = cmd.Wait()
				}
			}
		}
		for _, handle := range handles {
			_ = windows.CloseHandle(handle)
		}
		_ = readPipe.Close()
		_ = writePipe.Close()
		_ = windows.CloseHandle(job)
	})

	helperEnv := mergeMCPTreeEnv(os.Environ(), map[string]string{testJobListHelperEnv: "1"})
	for i := 0; i < testJobListCount; i++ {
		cmd := exec.Command(exe, "-test.run=^TestWinMCPTreeJobListHelper$")
		cmd.Env = helperEnv
		cmd.Stdout = writePipe
		if err := cmd.Start(); err != nil {
			t.Fatalf("start job helper %d: %v", i, err)
		}
		cmds = append(cmds, cmd)
		handle, err := windows.OpenProcess(
			windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE,
			false,
			uint32(cmd.Process.Pid),
		)
		if err != nil {
			t.Fatalf("open job helper %d: %v", i, err)
		}
		handles = append(handles, handle)
		if err := windows.AssignProcessToJobObject(job, handle); err != nil {
			t.Fatalf("assign job helper %d: %v", i, err)
		}
	}
	if err := writePipe.Close(); err != nil {
		t.Fatalf("close helper stdout writer: %v", err)
	}

	ready := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(readPipe)
		for i := 0; i < testJobListCount; i++ {
			if !scanner.Scan() {
				if err := scanner.Err(); err != nil {
					ready <- err
				} else {
					ready <- fmt.Errorf("helper stdout closed after %d ready lines", i)
				}
				return
			}
			if line := scanner.Text(); line != "ready" {
				ready <- fmt.Errorf("helper %d wrote %q; want ready", i, line)
				return
			}
		}
		ready <- nil
	}()
	select {
	case err := <-ready:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(testJobListWait):
		t.Fatal("job helpers did not report readiness")
	}

	report := queryMCPTreeJobHandle(job)
	if report.Error != "" || report.Incomplete {
		t.Fatalf("job query report incomplete: %+v", report)
	}
	if report.Assigned != testJobListCount || report.Listed != testJobListCount || len(report.PIDs) != testJobListCount {
		t.Fatalf("job process counts = assigned %d, listed %d, pids %d; want %d",
			report.Assigned, report.Listed, len(report.PIDs), testJobListCount)
	}
	want := make(map[uint32]bool, len(cmds))
	for _, cmd := range cmds {
		want[uint32(cmd.Process.Pid)] = true
	}
	seen := make(map[uint32]bool, len(report.PIDs))
	for _, pid := range report.PIDs {
		if !want[pid] {
			t.Fatalf("job query returned unexpected PID %d", pid)
		}
		if seen[pid] {
			t.Fatalf("job query returned PID %d twice", pid)
		}
		seen[pid] = true
	}
}
