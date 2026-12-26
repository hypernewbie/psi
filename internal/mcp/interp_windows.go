//go:build windows

package mcp

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/windows"

	"github.com/hypernewbie/psi/internal/managedproc"
	"github.com/hypernewbie/psi/internal/shellutil"
)

// runInterpolationProcess runs the Windows interpolation command on managed
// named-pipe endpoints. The leader wait, stdout/stderr pumps, optional stdin
// pump, and one non-resetting one-second drain timer are settled explicitly:
// the job is retired only after the endpoints finish or the bounded drain
// interrupts and joins them.
func runInterpolationProcess(ctx context.Context, shellCfg shellutil.Config, command string, opts interpolationOptions) (string, error) {
	args, stdinCommand := interpolationCommandArgs(shellCfg, command)
	stdoutSink := &limitedBuffer{limit: maxCommandOutput}
	stderrSink := &ringBuffer{limit: maxCommandStderr}

	stdoutPipe, stdoutChild, err := managedproc.NewReadPipe()
	if err != nil {
		return interpolationStartFailure(ctx)
	}
	stderrPipe, stderrChild, err := managedproc.NewReadPipe()
	if err != nil {
		_ = stdoutPipe.Close()
		_ = stdoutChild.Close()
		return interpolationStartFailure(ctx)
	}
	var stdinPipe *managedproc.Pipe
	var stdinChild *os.File
	if stdinCommand {
		stdinPipe, stdinChild, err = managedproc.NewWritePipe()
		if err != nil {
			_ = stdoutPipe.Close()
			_ = stdoutChild.Close()
			_ = stderrPipe.Close()
			_ = stderrChild.Close()
			return interpolationStartFailure(ctx)
		}
	}
	closeChildren := func() {
		_ = stdoutChild.Close()
		_ = stderrChild.Close()
		if stdinChild != nil {
			_ = stdinChild.Close()
		}
	}
	// The Windows launcher requires a true nil Stdin for null input; a typed
	// nil *os.File would be rejected.
	var stdinStream io.Reader
	if stdinChild != nil {
		stdinStream = stdinChild
	}
	proc, err := managedproc.Start(ctx, managedproc.Spec{
		Path:       shellCfg.Shell,
		Args:       args,
		Env:        os.Environ(),
		Stdin:      stdinStream,
		Stdout:     stdoutChild,
		Stderr:     stderrChild,
		HideWindow: true,
	})
	closeChildren()
	if err != nil {
		_ = stdoutPipe.Close()
		_ = stderrPipe.Close()
		if stdinPipe != nil {
			_ = stdinPipe.Close()
		}
		return interpolationStartFailure(ctx)
	}

	if err := stdoutPipe.StartRead(stdoutSink); err != nil {
		return abortInterpolationStart(ctx, proc, stdoutPipe, stderrPipe, stdinPipe)
	}
	if err := stderrPipe.StartRead(stderrSink); err != nil {
		return abortInterpolationStart(ctx, proc, stdoutPipe, stderrPipe, stdinPipe)
	}
	if stdinPipe != nil {
		if err := stdinPipe.StartWrite(strings.NewReader(command)); err != nil {
			return abortInterpolationStart(ctx, proc, stdoutPipe, stderrPipe, stdinPipe)
		}
	}

	leaderCh := make(chan managedproc.Exit, 1)
	go func() { leaderCh <- proc.Wait() }()
	stdoutDone := stdoutPipe.Done()
	stderrDone := stderrPipe.Done()
	var stdinDone <-chan struct{}
	if stdinPipe != nil {
		stdinDone = stdinPipe.Done()
	}
	ctxDone := ctx.Done()

	var (
		drainTimer   interpolationDrainTimer
		drainC       <-chan time.Time
		drainStarted bool
		drainFired   bool
		drainExpired bool
	)
	startDrain := func() {
		if drainStarted {
			return
		}
		drainStarted = true
		drainTimer = opts.newDrainTimer(commandDrainDelay)
		drainC = drainTimer.C
	}

	var (
		leaderExit managedproc.Exit
		leaderDone bool
		ctxHandled bool
	)
	for {
		if ctx.Err() != nil && !ctxHandled {
			ctxHandled = true
			startDrain()
			_ = proc.Signal(true)
		}
		allPipesDone := stdoutDone == nil && stderrDone == nil && stdinDone == nil
		if leaderDone && allPipesDone {
			break
		}
		if drainFired {
			drainExpired = true
			break
		}
		select {
		case exit := <-leaderCh:
			leaderExit = exit
			leaderDone = true
			leaderCh = nil
			startDrain()
		case <-stdoutDone:
			stdoutDone = nil
		case <-stderrDone:
			stderrDone = nil
		case <-stdinDone:
			stdinDone = nil
		case <-ctxDone:
			ctxDone = nil
		case <-drainC:
			drainC = nil
			drainFired = true
		}
	}
	if drainStarted {
		drainTimer.stopTimer()
	}

	// Interrupt every outstanding pump on expiry before joining any worker,
	// then close all endpoints before retiring the job.
	if drainExpired {
		stdoutPipe.Stop()
		stderrPipe.Stop()
		if stdinPipe != nil {
			stdinPipe.Stop()
		}
	}
	stdoutCloseErr := stdoutPipe.Close()
	stderrCloseErr := stderrPipe.Close()
	var stdinCloseErr error
	if stdinPipe != nil {
		stdinCloseErr = stdinPipe.Close()
	}
	retireErr := proc.Retire()
	if !leaderDone {
		// The timer fired after context completion while the leader was still
		// being reaped. Retiring the job stops members; collect the waiter.
		leaderExit = <-leaderCh
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}
	if leaderExit.Err != nil {
		return "", configErr("command", "interpolation command failed")
	}
	if leaderExit.ProcessCloseErr != nil ||
		interpolationOutputPipeFailed(stdoutCloseErr) ||
		interpolationOutputPipeFailed(stderrCloseErr) ||
		interpolationStdinPipeFailed(stdinCloseErr) ||
		retireErr != nil {
		return "", configErr("command", "interpolation command failed")
	}
	if drainExpired {
		return "", configErr("command", "interpolation command output pipes stayed open")
	}
	if stdoutSink.overflow {
		return "", errLimit("interpolation command output")
	}
	return strings.TrimRight(stdoutSink.String(), "\r\n"), nil
}

func interpolationStartFailure(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return "", configErr("command", "cannot start interpolation command")
}

func abortInterpolationStart(ctx context.Context, proc *managedproc.Process, pipes ...*managedproc.Pipe) (string, error) {
	// Retire closes the kill-on-close job before waiting. There is no
	// job handle left for a second termination attempt.
	_ = proc.Retire()
	for _, pipe := range pipes {
		if pipe != nil {
			_ = pipe.Close()
		}
	}
	_ = proc.Wait()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return "", configErr("command", "interpolation command failed")
}

func interpolationOutputPipeFailed(err error) bool {
	return err != nil && !errors.Is(err, managedproc.ErrPipeStopped)
}

func interpolationStdinPipeFailed(err error) bool {
	if err == nil || errors.Is(err, managedproc.ErrPipeStopped) {
		return false
	}
	return !errors.Is(err, windows.ERROR_BROKEN_PIPE) &&
		!errors.Is(err, windows.ERROR_NO_DATA) &&
		!errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED)
}
