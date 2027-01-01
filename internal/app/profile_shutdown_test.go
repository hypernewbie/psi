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
	if len(dirs) != 1 {
		t.Fatalf("expected one capture directory, got %v", dirs)
	}
	checkRegularFiles(t, dirs[0], "cpu.pprof.partial", "trace.out.partial")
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

func TestProfileCustomPathStalled(t *testing.T) {
	if rpcTestBinary() == "" {
		t.Skip("requires -psi-test-binary")
	}
	f := newQuitFixture(t)
	captures := filepath.Join(f.work, "captures")
	if err := os.Mkdir(captures, 0700); err != nil {
		t.Fatal(err)
	}
	q := startReviewPTY(t, f.home, f.work, f.agentDir, "--deny-project", "--no-tools", "--cpu-profile", filepath.Join("captures", "custom.pprof"))
	waitScreenState(q, "ready", semanticEditorReady)
	q.write("partial work\r")
	q.waitScreen(quitPartial)
	dirs := profilePaths(t, f.work, "psi-profile-")
	if len(dirs) != 1 {
		t.Fatalf("expected one capture directory, got %v", dirs)
	}
	checkRegularFiles(t, dirs[0], "trace.out.partial")
	checkRegularFiles(t, captures, "custom.pprof.partial")
	q.write("\x05\x15\x1b")
	waitProfileCancellation(t, f)
	q.waitScreen("interrupted")
	waitScreenState(q, "idle after interrupt", semanticEditorReady)
	heap := saveProfileHeap(q, nil)
	q.write("/quit\r")
	q.finish()
	f.assertSettled(t, q.drainOutputAfterExit(), 1)
	checkCustomCaptures(t, f.work, filepath.Join(captures, "custom.pprof"), []string{heap})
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
