//go:build (unix || windows) && acceptance

package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/session"
)

// TestRPCBashStalledPeerActualApp leaves stdout unread, so the first large
// bash_execution_update cannot complete. The frame watchdog must fail the
// connection within its 10-second bound instead of dropping the frame and
// serving forever.
func TestRPCBashStalledPeerActualApp(t *testing.T) {
	binary := rpcTestBinary()
	if binary == "" {
		t.Skip("stalled-peer proof requires -psi-test-binary")
	}
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	sessionDir := filepath.Join(home, "sessions")
	if err := os.MkdirAll(filepath.Join(home, "tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sessionDir, 0o700); err != nil {
		t.Fatal(err)
	}
	args := []string{"--mode", "rpc", "--deny-project", "--no-tools", "--session-dir", sessionDir, "--session-id", "stalled-peer"}
	cmd := exec.Command(binary, args...)
	cmd.Dir = work
	cmd.Env = appTestEnv(home, agentDir)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	joined := false
	defer func() {
		_ = stdin.Close()
		_ = stdout.Close()
		if !joined {
			_ = cmd.Process.Kill()
			<-done
		}
	}()
	command := map[string]any{"id": "stalled-1", "type": "bash", "command": "i=0; while [ $i -lt 20000 ]; do printf '%064d\\n' 0; i=$((i+1)); done"}
	line, _ := json.Marshal(command)
	if _, err := stdin.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
	// Do not read stdout. The child must cancel the blocked frame, settle the
	// shell, and exit on its own.
	select {
	case err := <-done:
		joined = true
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 || !bytes.Contains(stderr.Bytes(), []byte(os.ErrDeadlineExceeded.Error())) {
			t.Fatalf("expected fatal write deadline, got %v; stderr=%s", err, stderr.String())
		}
	case <-time.After(25 * time.Second):
		t.Fatal("child stayed blocked with unread stdout")
	}
	path := filepath.Join(sessionDir, "stalled-peer.jsonl")
	store, err := session.OpenFile(path, work, false)
	if err != nil {
		t.Fatal(err)
	}
	messages := shellMessages(store)
	if len(messages) != 1 || !messages[0].Cancelled || messages[0].Output == "" {
		t.Fatal("timed-out connection did not save exactly one cancelled shell with partial output")
	}
}
