//go:build windows

package mcp

import (
	"context"
	"fmt"

	"github.com/hypernewbie/psi/internal/managedproc"
)

type stdioProcess struct {
	proc *managedproc.Process
}

func startStdioProcess(ctx context.Context, spec managedproc.Spec) (*stdioProcess, error) {
	proc, err := managedproc.Start(ctx, spec)
	if err != nil {
		return nil, classifyStdioStartError(err)
	}
	return &stdioProcess{proc: proc}, nil
}

func (p *stdioProcess) pid() int {
	if p == nil || p.proc == nil {
		return 0
	}
	return p.proc.Pid()
}

// signal retires the job handle for both signal stages; force is kept for the
// shared platform boundary, and closing the job always stops its members.
func (p *stdioProcess) signal(force bool) {
	if p == nil || p.proc == nil {
		return
	}
	_ = p.proc.Signal(force)
}

func (p *stdioProcess) closeErr() error {
	if p == nil || p.proc == nil {
		return nil
	}
	if err := p.proc.Retire(); err != nil {
		return fmt.Errorf("close stdio job: %w", err)
	}
	return nil
}

func (p *stdioProcess) wait() error {
	if p == nil || p.proc == nil {
		return nil
	}
	exit := p.proc.Wait()
	// Stop remaining job members before publishing done.
	jobErr := p.proc.Retire()
	var waitErr error
	switch {
	case !exit.Exited:
		waitErr = fmt.Errorf("wait stdio process: %w", exit.Err)
	case exit.Err != nil:
		// MCP reports Windows exit status in decimal.
		waitErr = fmt.Errorf("stdio process exited with status %d", exit.Code)
	}
	if waitErr != nil {
		return waitErr
	}
	if jobErr != nil {
		return fmt.Errorf("close stdio job: %w", jobErr)
	}
	if exit.ProcessCloseErr != nil {
		return fmt.Errorf("close stdio process: %w", exit.ProcessCloseErr)
	}
	return nil
}
