//go:build unix

package tools

// Post-exit cancellation depends on Unix process-group kills. Windows
// stops the leader only (see proc_windows.go).

import (
	"context"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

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
