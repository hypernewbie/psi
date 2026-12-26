//go:build unix

package mcp

import (
	"context"
	"os"

	"github.com/hypernewbie/psi/internal/managedproc"
)

func openStdioPipe() (*os.File, *os.File, error) { return os.Pipe() }

type stdioProcess struct {
	proc *managedproc.Process
}

func startStdioProcess(ctx context.Context, spec managedproc.Spec) (*stdioProcess, error) {
	proc, err := managedproc.Start(ctx, spec)
	if err != nil {
		return nil, err
	}
	return &stdioProcess{proc: proc}, nil
}

func (p *stdioProcess) pid() int {
	if p == nil || p.proc == nil {
		return 0
	}
	return p.proc.Pid()
}

func (p *stdioProcess) signal(force bool) {
	if p == nil || p.proc == nil {
		return
	}
	_ = p.proc.Signal(force)
}

func (p *stdioProcess) wait() error {
	if p == nil || p.proc == nil {
		return nil
	}
	exit := p.proc.Wait()
	// Stop remaining owned descendants before publishing exit, even if the
	// launcher exits first.
	_ = p.proc.Signal(true)
	return exit.Err
}

func (p *stdioProcess) closeErr() error { return nil }
