//go:build unix

package mcp

import (
	"context"
	"os"
	"os/exec"
	"syscall"
)

func openStdioPipe() (*os.File, *os.File, error) { return os.Pipe() }

type stdioProcess struct {
	cmd *exec.Cmd
}

func startStdioProcess(ctx context.Context, cmd *exec.Cmd) (*stdioProcess, error) {
	prepareCommand(cmd)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &stdioProcess{cmd: cmd}, nil
}

func (p *stdioProcess) signal(force bool) {
	if p == nil {
		return
	}
	signalCommand(p.cmd, force)
}

func (p *stdioProcess) wait() error {
	if p == nil || p.cmd == nil {
		return nil
	}
	err := p.cmd.Wait()
	// Stop remaining owned descendants before publishing exit, even if the
	// launcher exits first.
	terminateCommand(p.cmd)
	return err
}

func (p *stdioProcess) closeErr() error { return nil }

// prepareCommand starts the child in its own process group so cleanup can
// signal the owned group and not the psi process.
func prepareCommand(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

func signalCommand(cmd *exec.Cmd, force bool) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	sig := syscall.SIGTERM
	if force {
		sig = syscall.SIGKILL
	}
	// The negative PID targets the owned process group.
	_ = syscall.Kill(-cmd.Process.Pid, sig)
}

func terminateCommand(cmd *exec.Cmd) { signalCommand(cmd, true) }
