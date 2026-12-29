//go:build windows

package tools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/windows"

	"github.com/hypernewbie/psi/internal/managedproc"
	"github.com/hypernewbie/psi/internal/shellutil"
)

// pipeShellOutput owns the parent endpoint of the named shell output pipe.
// The managed pipe worker copies child output into the capture; Wait closes
// the endpoint and joins the worker. An intentional Stop is not an error.
type pipeShellOutput struct {
	pipe *managedproc.Pipe
}

func openShellOutput() (shellOutput, *os.File, error) {
	pipe, child, err := managedproc.NewReadPipe()
	if err != nil {
		return nil, nil, err
	}
	return &pipeShellOutput{pipe: pipe}, child, nil
}

func (o *pipeShellOutput) StartPump(dst io.Writer) error {
	return o.pipe.StartRead(dst)
}

func (o *pipeShellOutput) CanStopForIdle() (bool, error) { return o.pipe.WaitingForInput() }

func (o *pipeShellOutput) Stop() { o.pipe.Stop() }

func (o *pipeShellOutput) Done() <-chan struct{} { return o.pipe.Done() }

func (o *pipeShellOutput) Wait() error {
	err := o.pipe.Close()
	if errors.Is(err, managedproc.ErrPipeStopped) {
		return nil
	}
	return err
}

type shellProcess struct {
	proc  *managedproc.Process
	stdin *shellStdin
}

// shellStdin feeds legacy command-on-stdin transport into a child-side pipe.
// The parent write end is closed on EOF; the child read end is borrowed by the
// managed launcher only through Start.
type shellStdin struct {
	pipe *managedproc.Pipe
}

func (s *shellStdin) start(input string) error {
	return s.pipe.StartWrite(strings.NewReader(input))
}

func (s *shellStdin) stop() {
	s.pipe.Stop()
}

func (s *shellStdin) close() error {
	err := s.pipe.Close()
	if err == nil ||
		errors.Is(err, managedproc.ErrPipeStopped) ||
		errors.Is(err, windows.ERROR_BROKEN_PIPE) ||
		errors.Is(err, windows.ERROR_NO_DATA) ||
		errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) {
		return nil
	}
	return err
}

func startShellProcess(ctx context.Context, shellCfg shellutil.Config, resolvedCmd, cwd string, env []string, stdout *os.File) (*shellProcess, error) {
	var (
		args      []string
		stdinFile *os.File
		stdin     *shellStdin
	)
	if shellCfg.CommandTransport == shellutil.TransportStdin {
		pipe, read, err := managedproc.NewWritePipe()
		if err != nil {
			return nil, fmt.Errorf("create stdin pipe: %w", err)
		}
		args = shellCfg.Args
		stdinFile = read
		stdin = &shellStdin{pipe: pipe}
		// Start the writer before process creation. It fills the pipe buffer
		// or waits for the child to read, and a launch failure becomes a
		// single rollback with no spawned process to reap.
		if err := stdin.start(resolvedCmd); err != nil {
			_ = stdinFile.Close()
			_ = stdin.close()
			return nil, fmt.Errorf("start stdin transport: %w", err)
		}
	} else {
		args = make([]string, len(shellCfg.Args)+1)
		copy(args, shellCfg.Args)
		args[len(shellCfg.Args)] = resolvedCmd
	}
	var stdinStream io.Reader
	if stdinFile != nil {
		stdinStream = stdinFile
	}
	spec := managedproc.Spec{
		Path:       shellCfg.Shell,
		Args:       args,
		Dir:        cwd,
		Env:        env,
		Stdin:      stdinStream,
		Stdout:     stdout,
		Stderr:     stdout,
		HideWindow: true,
	}
	proc, err := managedproc.Start(ctx, spec)
	if stdinFile != nil {
		_ = stdinFile.Close()
	}
	if err != nil {
		if stdin != nil {
			_ = stdin.close()
		}
		return nil, err
	}
	return &shellProcess{proc: proc, stdin: stdin}, nil
}

func (p *shellProcess) wait() shellLeaderExit {
	return windowsShellExit(p.proc.Wait())
}

func windowsShellExit(ex managedproc.Exit) shellLeaderExit {
	if !ex.Exited {
		return shellLeaderExit{InfraErr: ex.Err}
	}
	code := ex.Code
	out := shellLeaderExit{At: time.Now(), ShellExitCode: ex.ShellCode, ExitCode: &code}
	if ex.Err != nil {
		out.Text = ex.Err.Error()
	} else if ex.ProcessCloseErr != nil {
		out.InfraErr = fmt.Errorf("close shell process: %w", ex.ProcessCloseErr)
	}
	return out
}

func (p *shellProcess) kill() error {
	if p.stdin != nil {
		p.stdin.stop()
	}
	return p.proc.Terminate()
}

func (p *shellProcess) retire() error {
	var stdinErr error
	if p.stdin != nil {
		stdinErr = p.stdin.close()
	}
	jobErr := p.proc.Retire()
	return errors.Join(jobErr, stdinErr)
}
