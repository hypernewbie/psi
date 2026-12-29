//go:build profile && unix

package app

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A detached log reader must not turn the profiling notice into a fatal SIGPIPE.
func TestProfileBrokenStderr(t *testing.T) {
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer write.Close()
	if err := read.Close(); err != nil {
		t.Fatal(err)
	}
	checkProfileRPC(t, write)
}

func TestProfileReplacedDirectory(t *testing.T) {
	dir, child := profileChild(t, "")
	if !child {
		return
	}
	p := startProfile(dir, false)
	if p == nil || p.done == nil {
		t.Fatal("trace did not start")
	}
	defer p.stop()
	// Keep the original trace open while a different directory takes its name.
	if err := os.Rename(p.dir, p.dir+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p.dir, 0700); err != nil {
		t.Fatal(err)
	}
	partial := filepath.Join(p.dir, "trace.out.partial")
	if err := os.WriteFile(partial, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	heapCommand(t, p, 0)
	p.stop()
	if p.traceErr == nil {
		t.Error("published a replacement trace")
	}
	files, err := os.ReadDir(p.dir)
	if err != nil || len(files) != 1 || files[0].Name() != "trace.out.partial" {
		t.Fatalf("modified replacement directory: %v %v", files, err)
	}
}

func waitProfileCancellation(t *testing.T, f *quitFixture) {
	t.Helper()
	select {
	case <-f.cancelled:
	case <-time.After(8 * time.Second):
		t.Fatal("provider request not cancelled")
	}
	if n := f.requests.Load(); n != 1 {
		t.Fatalf("requests: %d", n)
	}
}

func TestProfileStalled(t *testing.T) {
	if rpcTestBinary() == "" {
		t.Skip("requires -psi-test-binary")
	}
	f := newQuitFixture(t)
	q := startReviewPTY(t, f.home, f.work, f.agentDir, "--deny-project", "--no-tools")
	waitScreenState(q, "ready", semanticEditorReady)
	q.write("partial work\r")
	q.waitScreen(quitPartial)
	q.write("/heap\x01\rx") // Ctrl+A moves the cursor before submission.
	q.waitScreen("\nx/heap\n")
	screen := q.screen.Text()
	if strings.Contains(screen, "Steering: /heap") || strings.Contains(screen, "Follow-up: /heap") {
		t.Fatal("busy heap queued")
	}
	dirs := profilePaths(t, f.work, "psi-profile-")
	if len(dirs) != 1 || len(profilePaths(t, dirs[0], "heap-")) != 0 {
		t.Fatal("expected a trace directory with no busy heap")
	}
	q.write("\x05\x15\x1b") // Ctrl+E, Ctrl+U, Escape: clear the draft and interrupt.
	waitProfileCancellation(t, f)
	q.waitScreen("interrupted")
	waitScreenState(q, "idle after interrupt", semanticEditorReady)
	heap := saveProfileHeap(q, nil)
	q.write("/quit\r")
	q.finish()
	f.assertSettled(t, q.drainOutputAfterExit(), 1)
	checkCaptures(t, f.work, true, []string{heap})
}

func TestProfileSignal(t *testing.T) {
	if rpcTestBinary() == "" {
		t.Skip("requires -psi-test-binary")
	}
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		t.Run(sig.String(), func(t *testing.T) {
			f := newQuitFixture(t)
			if err := os.MkdirAll(filepath.Join(f.home, "tmp"), 0700); err != nil {
				t.Fatal(err)
			}
			child := startRPCChild(t, f)
			child.send(map[string]any{"id": "proof", "type": "prompt", "message": "partial work"})
			child.log.waitObjects(t, "partial response", rpcSawPartial)
			if err := child.cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-child.done:
				child.joined = true
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 143 {
					t.Fatalf("signal exit: %v", err)
				}
			case <-time.After(8 * time.Second):
				t.Fatal("RPC child did not exit")
			}
			if !strings.HasSuffix(child.log.rawString(), "\n") || len(child.log.objects(t)) == 0 {
				t.Fatal("incomplete RPC output")
			}
			waitProfileCancellation(t, f)
			assertAbortedQuitSession(t, f.work, f.agentDir)
			checkCaptures(t, f.work, true, nil)
		})
	}
	t.Run("idle editor", func(t *testing.T) {
		f := newQuitFixture(t)
		q := startReviewPTY(t, f.home, f.work, f.agentDir, "--deny-project", "--no-tools")
		waitScreenState(q, "ready", semanticEditorReady)
		if err := q.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		q.finish()
		if !strings.HasSuffix(q.drainOutputAfterExit(), quitReleaseMarker) {
			t.Fatal("terminal not released cleanly")
		}
		checkCaptures(t, f.work, true, nil)
	})
}
