//go:build unix

package mcp

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"

	"github.com/hypernewbie/psi/internal/managedproc"
	"github.com/hypernewbie/psi/internal/shellutil"
)

// runInterpolationProcess keeps the Unix interpolation lifecycle on Go's
// exec.Cmd stream copying, CommandContext checks, and WaitDelay pipe drain.
func runInterpolationProcess(ctx context.Context, shellCfg shellutil.Config, command string, _ interpolationOptions) (string, error) {
	args, stdinCommand := interpolationCommandArgs(shellCfg, command)
	var stdin *strings.Reader
	if stdinCommand {
		stdin = strings.NewReader(command)
	}
	stdout := &limitedBuffer{limit: maxCommandOutput}
	stderr := &ringBuffer{limit: maxCommandStderr}
	spec := managedproc.Spec{
		Path:       shellCfg.Shell,
		Args:       args,
		Env:        os.Environ(),
		Stdout:     stdout,
		Stderr:     stderr,
		HideWindow: true,
		WaitDelay:  commandDrainDelay,
	}
	if stdin != nil {
		spec.Stdin = stdin
	}
	proc, err := managedproc.Start(ctx, spec)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		return "", configErr("command", "cannot start interpolation command")
	}
	done := make(chan managedproc.Exit, 1)
	go func() { done <- proc.Wait() }()
	var exit managedproc.Exit
	select {
	case exit = <-done:
	case <-ctx.Done():
		_ = proc.Signal(true)
		<-done
		_ = proc.Retire()
		return "", ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		_ = proc.Retire()
		return "", err
	}
	if errors.Is(exit.Err, exec.ErrWaitDelay) {
		_ = proc.Retire()
		return "", configErr("command", "interpolation command output pipes stayed open")
	}
	if exit.Err != nil {
		_ = proc.Retire()
		return "", configErr("command", "interpolation command failed")
	}
	if retireErr := proc.Retire(); retireErr != nil {
		return "", configErr("command", "interpolation command failed")
	}
	if stdout.overflow {
		return "", errLimit("interpolation command output")
	}
	return strings.TrimRight(stdout.String(), "\r\n"), nil
}
