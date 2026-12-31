//go:build unix

package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestReviewEscapedQuietPipeCannotHoldReader(t *testing.T) {
	dir := t.TempDir()
	gate := filepath.Join(dir, "release")
	if err := unix.Mkfifo(gate, 0o600); err != nil {
		t.Fatal(err)
	}
	// Open a reader first so opening the writer never needs to wait for
	// the shell. Close the writer after Run returns to release the child.
	reader, err := os.OpenFile(gate, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	writer, err := os.OpenFile(gate, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()

	now := time.Unix(0, 0)
	tool := &BashTool{Cwd: dir, ShellPath: "bash", now: func() time.Time {
		// With no output, successive samples expire the post-exit grace.
		now = now.Add(idleDrainGrace + time.Nanosecond)
		return now
	}}
	// Open the gate before forking so the child can always read EOF on
	// cleanup. Bash monitor mode puts the child in a separate process group
	// so terminating the leader's group cannot close the inherited stdout.
	run := tool.Run(t.Context(), `
set -m || exit 1
exec 3<release || exit 1
read -r _ <&3 &
exit 7
`, 0, nil)
	if run.InfraErr != nil || run.Cancelled || run.TimedOut || run.ExitCode == nil || *run.ExitCode != 7 {
		t.Fatalf("quiet inherited pipe changed the leader status: %+v", run)
	}
	if run.Output != "" {
		t.Fatalf("quiet pipe fixture emitted output: %q", run.Output)
	}
}

// Windows stops the leader only, not its process group (see proc_windows.go).
func TestReviewCancellationAfterLeaderExit(t *testing.T) {
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "leader.pid")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reg := NewRegistry(dir)
	reg.Bash.ShellPath = "bash"
	done := make(chan Result, 1)
	go func() {
		done <- reg.DispatchCtx(ctx, Invocation{Name: Bash, Arguments: map[string]any{
			"command": "echo $$ > leader.pid; (for ((i=0;i<200;i++)); do printf x; sleep 0.02; done) &",
		}})
	}()
	pid := reviewWaitPID(t, pidPath)
	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
	// The shell has no wait command. Its background child keeps the drain
	// active after the leader exits, unlike the earlier '& wait' regression.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if err := syscall.Kill(pid, 0); err == syscall.ESRCH {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fixture leader did not exit")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case res := <-done:
		if !res.IsError || !strings.Contains(strings.ToLower(res.Content[0].Text), "cancel") {
			t.Fatalf("cancellation lost: %+v", res)
		}
	case <-time.After(500 * time.Millisecond):
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		<-done
		t.Fatal("cancellation during post-exit drain did not stop the descendants")
	}
}
