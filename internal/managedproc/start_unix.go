//go:build unix

package managedproc

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"syscall"
)

// Start launches one subprocess in its own process group on Unix. It keeps
// Go's exec.Cmd stream copying and WaitDelay behavior while the managed
// Process owns the process group boundary. Callers keep policy for signals,
// stream draining, and timeouts.
func Start(ctx context.Context, spec Spec) (*Process, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, spec.Path, spec.Args...)
	cmd.Dir = spec.Dir
	cmd.Env = spec.Env
	cmd.Stdin = spec.Stdin
	cmd.Stdout = spec.Stdout
	cmd.Stderr = spec.Stderr
	// The caller owns cancellation through Process.Signal/Terminate so it can
	// choose the group policy and drain behavior. CommandContext still checks
	// the context before creation and applies WaitDelay when requested.
	cmd.Cancel = nil
	cmd.WaitDelay = spec.WaitDelay
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &Process{cmd: cmd, pid: cmd.Process.Pid}, nil
}

// Process owns one launched process and the Unix process group created at
// launch. Its group identifier is the leader PID.
type Process struct {
	cmd *exec.Cmd
	pid int
}

// Pid returns the leader process identifier.
func (p *Process) Pid() int {
	if p == nil {
		return 0
	}
	return p.pid
}

// Signal sends SIGTERM when force is false or SIGKILL when force is true to
// the managed process group. MCP stdio uses the two stages for graceful close
// and abort; interpolation uses force on cancellation and expiry.
func (p *Process) Signal(force bool) error {
	if p == nil || p.pid <= 0 {
		return nil
	}
	sig := syscall.SIGTERM
	if force {
		sig = syscall.SIGKILL
	}
	return syscall.Kill(-p.pid, sig)
}

// Terminate stops the shell process group. On macOS it stops group members
// before SIGKILL so a `a; b` shell cannot start `b` during cancellation; if the
// group kill fails it falls back to the leader. Errors stay ignored to match
// the shell's existing kill policy.
func (p *Process) Terminate() error {
	if p == nil || p.pid <= 0 {
		return nil
	}
	if runtime.GOOS == "darwin" {
		_ = syscall.Kill(-p.pid, syscall.SIGSTOP)
	}
	if err := syscall.Kill(-p.pid, syscall.SIGKILL); err != nil {
		_ = syscall.Kill(p.pid, syscall.SIGKILL)
	}
	return nil
}

// Retire releases launcher-owned resources. Unix has no kernel job handle and
// normal completion must not sweep the process group, so Retire is a no-op.
func (p *Process) Retire() error { return nil }

// Wait waits for the leader process exactly once and reports Go's raw process
// state. Code stays -1 for signal death while ShellCode maps it to 128+signal.
func (p *Process) Wait() Exit {
	if p == nil || p.cmd == nil {
		return Exit{}
	}
	err := p.cmd.Wait()
	state := p.cmd.ProcessState
	exit := Exit{Err: err, ProcessState: state}
	if state != nil {
		exit.Exited = true
		exit.Code = state.ExitCode()
		exit.ShellCode = shellExitCode(state)
	} else {
		exit.Code = 1
		exit.ShellCode = 1
	}
	return exit
}

func shellExitCode(state *os.ProcessState) int {
	if state == nil {
		return 1
	}
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return state.ExitCode()
}
