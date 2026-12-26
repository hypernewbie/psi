//go:build windows

package managedproc

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWinManagedUTF16GrowthWipesRetiredAllocation(t *testing.T) {
	old := make([]uint16, 0, 2)
	old = appendOwnedUTF16(old, 'a')
	alias := old[:cap(old)]
	// U+1F680 ROCKET requires a surrogate pair, so appending it forces growth.
	got := appendOwnedUTF16(old, '\U0001F680')
	want := []uint16{'a', 0xD83D, 0xDE80}
	if !slices.Equal(got, want) {
		t.Fatalf("grown UTF-16 = %#x; want %#x", got, want)
	}
	for i, unit := range alias {
		if unit != 0 {
			t.Fatalf("old UTF-16 unit %d survived growth: %#x", i, unit)
		}
	}
}

func TestWinManagedWipeOwnedUTF16ClearsCapacity(t *testing.T) {
	backing := []uint16{'a', 'b', 'c', 'd', 'e', 'f', 'g', 'h'}
	buf := backing[:4:cap(backing)]
	wipeOwnedUTF16(buf)
	for i, unit := range backing {
		if unit != 0 {
			t.Fatalf("UTF-16 backing unit %d survived wipe: %#x", i, unit)
		}
	}
}

func TestWinManagedEnvBlockEncoding(t *testing.T) {
	cases := []struct {
		name    string
		entries []string
		want    []uint16
	}{
		{"empty environment", nil, []uint16{0, 0}},
		{"single entry", []string{"A=B"}, []uint16{'A', '=', 'B', 0, 0}},
		{
			"surrogate pair and multiple entries",
			[]string{"A=\U0001F680", "B=1"},
			[]uint16{'A', '=', 0xD83D, 0xDE80, 0, 'B', '=', '1', 0, 0},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := encodeEnvBlock(tc.entries)
			if err != nil {
				t.Fatalf("encodeEnvBlock: %v", err)
			}
			defer wipeOwnedUTF16(got)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("env block = %#x; want %#x", got, tc.want)
			}
		})
	}
	if _, err := encodeEnvBlock([]string{"A=1\x00B"}); !errors.Is(err, ErrLaunch) {
		t.Fatalf("encoded NUL entry error = %v; want ErrLaunch", err)
	}
	cmd := exec.Command("cmd")
	cmd.Env = []string{"A=1\x00B"}
	if _, err := envBlock(cmd); !errors.Is(err, ErrLaunch) {
		t.Fatalf("explicit NUL entry error = %v; want ErrLaunch", err)
	}
}

func TestWinManagedJobHandleRejected(t *testing.T) {
	event, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		t.Fatalf("create event handle: %v", err)
	}
	defer windows.CloseHandle(event)
	err = configureJob(event)
	if err == nil {
		t.Fatal("configureJob accepted an event handle as a job")
	}
	if !errors.Is(err, ErrJobSetup) {
		t.Fatalf("configureJob error = %v; want ErrJobSetup", err)
	}
}

func TestWinManagedStartRejectsInvalidStreams(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	valid, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer valid.Close()
	closed, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	var typedNil *os.File
	cases := []struct {
		name string
		spec Spec
	}{
		{"nil stdout", Spec{Path: exe, Stderr: valid}},
		{"nil stderr", Spec{Path: exe, Stdout: valid}},
		{"writer stdout", Spec{Path: exe, Stdout: bytes.NewBuffer(nil), Stderr: valid}},
		{"typed nil stderr", Spec{Path: exe, Stdout: valid, Stderr: typedNil}},
		{"closed stdin", Spec{Path: exe, Stdin: closed, Stdout: valid, Stderr: valid}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			proc, err := Start(context.Background(), tc.spec)
			if proc != nil || err == nil {
				t.Fatalf("Start = %v, %v; want no process and an error", proc, err)
			}
			if !errors.Is(err, ErrLaunch) {
				t.Fatalf("Start error = %v; want ErrLaunch", err)
			}
		})
	}
}

func TestWinManagedTerminateFailureStopsJobBeforeWait(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	proc, err := Start(context.Background(), Spec{
		Path:   exe,
		Args:   []string{"-test.run=^TestWinManagedLateStartHelperProcess$"},
		Stdout: devNull,
		Stderr: devNull,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = proc.Retire()
		_ = proc.Wait()
	}()

	// Keep only a handle without JOB_OBJECT_TERMINATE. Explicit termination
	// will fail, but closing the last handle still stops the live process.
	var restricted windows.Handle
	current := windows.CurrentProcess()
	if err := windows.DuplicateHandle(current, proc.job, current, &restricted, windows.READ_CONTROL, false, 0); err != nil {
		t.Fatal(err)
	}
	if err := windows.CloseHandle(proc.job); err != nil {
		_ = windows.CloseHandle(restricted)
		t.Fatal(err)
	}
	proc.job = restricted
	if event, err := windows.WaitForSingleObject(proc.process, 0); err != nil || event != uint32(windows.WAIT_TIMEOUT) {
		t.Fatalf("leader was not live before termination: event=%#x err=%v", event, err)
	}

	if err := proc.Terminate(); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("Terminate = %v; want ERROR_ACCESS_DENIED", err)
	}
	// The caller waits for the leader before it calls Retire. Do not let
	// test cleanup retire the job until we have checked that wait.
	if event, err := windows.WaitForSingleObject(proc.process, uint32(10*time.Second/time.Millisecond)); err != nil || event != windows.WAIT_OBJECT_0 {
		t.Fatalf("leader did not exit without caller retirement: event=%#x err=%v", event, err)
	}
	if exit := proc.Wait(); !exit.Exited || exit.Code == 3 {
		t.Fatalf("leader was not stopped by the job: %+v", exit)
	}
}

func TestWinManagedLateStart(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var (
		retained windows.Handle
		dupErr   error
		hookRan  bool
	)
	proc, err := Start(ctx, Spec{
		Path:   exe,
		Args:   []string{"-test.run=^TestWinManagedLateStartHelperProcess$"},
		Dir:    t.TempDir(),
		Stdout: devNull,
		Stderr: devNull,
		afterCreate: func(process uintptr) {
			hookRan = true
			dupErr = windows.DuplicateHandle(
				windows.CurrentProcess(),
				windows.Handle(process),
				windows.CurrentProcess(),
				&retained,
				0,
				false,
				windows.DUPLICATE_SAME_ACCESS,
			)
			cancel()
		},
	})
	if !hookRan {
		t.Fatal("creation seam did not run")
	}
	if proc != nil {
		_ = proc.Terminate()
		_ = proc.Retire()
		t.Fatalf("late start published process %+v", proc)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("late start error = %v, want context.Canceled", err)
	}
	if dupErr != nil {
		t.Fatalf("duplicate created process handle: %v", dupErr)
	}
	if retained == 0 || retained == windows.InvalidHandle {
		t.Fatal("duplicate created process handle is invalid")
	}
	t.Cleanup(func() { _ = windows.CloseHandle(retained) })
	event, waitErr := windows.WaitForSingleObject(retained, uint32(10*time.Second/time.Millisecond))
	if waitErr != nil || event != windows.WAIT_OBJECT_0 {
		_ = windows.TerminateProcess(retained, 1)
		t.Fatalf("created process was not stopped on retirement: wait=%#x err=%v", event, waitErr)
	}
}

func TestWinManagedLateStartHelperProcess(t *testing.T) {
	lookup := flag.Lookup("test.run")
	if lookup == nil || lookup.Value.String() != "^TestWinManagedLateStartHelperProcess$" {
		return
	}
	time.AfterFunc(30*time.Second, func() { os.Exit(3) })
	select {}
}
