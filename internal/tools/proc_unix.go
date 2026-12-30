//go:build unix

package tools

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/hypernewbie/psi/internal/managedproc"
	"github.com/hypernewbie/psi/internal/shellutil"
	"golang.org/x/sys/unix"
)

// pipeShellOutput owns the read end of the Unix shell output pipe. The
// background pump copies bytes into the capture; Stop closes the read end to
// unblock it, and Wait joins the pump before the endpoint is released.
type pipeShellOutput struct {
	file    *os.File
	done    chan struct{}
	started bool
	stopped bool
	waitErr error
}

func openShellOutput() (shellOutput, *os.File, error) {
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	return &pipeShellOutput{file: pr, done: make(chan struct{})}, pw, nil
}

func (o *pipeShellOutput) StartPump(dst io.Writer) error {
	if o.started {
		return errors.New("shell output pump already started")
	}
	o.started = true
	if o.stopped {
		close(o.done)
		return nil
	}
	go func() {
		defer close(o.done)
		buf := make([]byte, 32*1024)
		for {
			n, rerr := o.file.Read(buf)
			if n > 0 {
				if _, werr := dst.Write(buf[:n]); werr != nil {
					o.waitErr = werr
					return
				}
			}
			if rerr != nil {
				return
			}
		}
	}()
	return nil
}

// An expired grace period does not mean the pipe is empty: the pump may
// not have read the queued bytes yet. Stop would discard those bytes; Wait
// only joins delivery of a chunk the pump already read. Readiness is a
// snapshot, not a guarantee against a later write.
func (o *pipeShellOutput) CanStopForIdle() (bool, error) {
	conn, err := o.file.SyscallConn()
	if err != nil {
		return false, err
	}
	var ready int
	var events int16
	var pollErr error
	if err := conn.Control(func(fd uintptr) {
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		ready, pollErr = unix.Poll(fds, 0)
		events = fds[0].Revents
	}); err != nil {
		return false, err
	}
	if pollErr == unix.EINTR {
		return false, nil // Recheck on the next drain tick.
	}
	if pollErr != nil {
		return false, pollErr
	}
	if events&unix.POLLNVAL != 0 {
		return false, errors.New("checking shell output readiness: invalid pipe descriptor")
	}
	if events&unix.POLLERR != 0 {
		return false, errors.New("checking shell output readiness: pipe error")
	}
	// Input and hangup both let the pump make progress toward EOF.
	return ready == 0, nil
}

func (o *pipeShellOutput) Stop() {
	o.stopped = true
	_ = o.file.Close()
}

func (o *pipeShellOutput) Done() <-chan struct{} { return o.done }

func (o *pipeShellOutput) Wait() error {
	if !o.started {
		return nil
	}
	<-o.done
	return o.waitErr
}

type shellProcess struct {
	proc *managedproc.Process
}

func startShellProcess(ctx context.Context, shellCfg shellutil.Config, resolvedCmd, cwd string, env []string, stdout *os.File) (*shellProcess, error) {
	args := make([]string, len(shellCfg.Args)+1)
	copy(args, shellCfg.Args)
	args[len(shellCfg.Args)] = resolvedCmd
	var stdin io.Reader
	if shellCfg.CommandTransport == shellutil.TransportStdin {
		args = shellCfg.Args
		stdin = strings.NewReader(resolvedCmd)
	}
	proc, err := managedproc.Start(ctx, managedproc.Spec{
		Path:       shellCfg.Shell,
		Args:       args,
		Dir:        cwd,
		Env:        env,
		Stdin:      stdin,
		Stdout:     stdout,
		Stderr:     stdout,
		HideWindow: true,
	})
	if err != nil {
		return nil, err
	}
	return &shellProcess{proc: proc}, nil
}

func (p *shellProcess) wait() shellLeaderExit {
	ex := p.proc.Wait()
	out := shellLeaderExit{At: time.Now(), ShellExitCode: ex.ShellCode}
	if ex.Err != nil {
		out.Text = ex.Err.Error()
		code := 1
		var exitErr *exec.ExitError
		if errors.As(ex.Err, &exitErr) {
			code = exitErr.ExitCode()
		}
		out.ExitCode = &code
	} else if ex.ProcessState != nil {
		code := ex.Code
		out.ExitCode = &code
	}
	return out
}

func (p *shellProcess) kill() error {
	return p.proc.Terminate()
}

func (p *shellProcess) retire() error {
	return p.proc.Retire()
}
