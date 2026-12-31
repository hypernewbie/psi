package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/hypernewbie/psi/internal/managedproc"
)

var errSubagentCleanupUnconfirmed = errors.New("researcher exit or cleanup could not be confirmed")

// subagentLaunchSpec describes one private worker process launch.
type subagentLaunchSpec struct {
	Executable string
	Dir        string
	Start      subagentStart
}

type subagentLink struct {
	decoder *subagentFrames

	// One pump writes frames in order, from start until input closes.
	input          chan subagentInputWrite
	inputClosed    chan struct{}
	closeInputOnce sync.Once
	inputDone      chan struct{}
	inputErr       error // published when inputDone closes
}

type subagentInputWrite struct {
	data []byte
	done chan struct{}
}

func newSubagentLink(id string) *subagentLink {
	return &subagentLink{
		decoder:     newSubagentFrames(id),
		input:       make(chan subagentInputWrite),
		inputClosed: make(chan struct{}),
		inputDone:   make(chan struct{}),
	}
}

// writeFrame waits for pipe delivery, not for a worker acknowledgement.
// After handoff to the input pump, an error cannot prove non-delivery.
func (l *subagentLink) writeFrame(ctx context.Context, data []byte) (handedOff bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, rpcFrameTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	write := subagentInputWrite{data: data, done: make(chan struct{})}
	select {
	case l.input <- write:
	case <-l.inputDone:
		return false, l.inputError()
	case <-ctx.Done():
		return false, ctx.Err()
	}
	select {
	case <-write.done:
		return true, nil
	case <-l.inputDone:
		select {
		case <-write.done:
			return true, nil
		default:
			return true, l.inputError()
		}
	case <-ctx.Done():
		select {
		case <-write.done:
			return true, nil
		default:
			return true, ctx.Err()
		}
	}
}

// inputError may be called only after inputDone has closed.
func (l *subagentLink) inputError() error {
	if l.inputErr != nil {
		return l.inputErr
	}
	return io.ErrClosedPipe
}

func (l *subagentLink) finishInput(err error) {
	l.inputErr = err
	close(l.inputDone)
}

func (l *subagentLink) closeInput() {
	l.closeInputOnce.Do(func() { close(l.inputClosed) })
}

type subagentExit struct {
	managedproc.Exit
	RetireErr error
}

func (exit subagentExit) settled() bool {
	return exit.Exited && exit.ProcessCloseErr == nil && exit.RetireErr == nil
}

type subagentProc struct {
	proc       *managedproc.Process
	stdio      *subagentStdio
	link       *subagentLink
	exitCh     chan managedproc.Exit
	leaderDone chan struct{}

	finishOnce sync.Once
	exit       subagentExit
}

// launchSubagentWorker validates the start, launches the absolute executable
// through managedproc, waits for ready and delivers the start frame. On
// failure it terminates and reaps the worker before returning.
func launchSubagentWorker(ctx context.Context, spec subagentLaunchSpec) (_ *subagentProc, launchErr error) {
	if !filepath.IsAbs(spec.Executable) {
		return nil, errors.New("worker executable must be an absolute path")
	}
	if !filepath.IsAbs(spec.Dir) {
		return nil, errors.New("worker directory must be an absolute path")
	}
	if _, err := validateSubagentStart(spec.Start); err != nil {
		return nil, fmt.Errorf("invalid worker start: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Raw worker diagnostics are never retained. Give stderr a file rather
	// than a pipe that the parent must drain and join.
	stderr, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return nil, fmt.Errorf("open worker stderr: %w", err)
	}
	stdio, err := openSubagentStdio()
	if err != nil {
		_ = stderr.Close()
		return nil, err
	}
	stdin, stdout := stdio.childSpec()
	process, err := managedproc.Start(ctx, managedproc.Spec{
		Path: spec.Executable,
		Args: []string{"--mode", "worker"},
		Dir:  spec.Dir,
		// A nil environment inherits host settings. managedproc adds only
		// the required SYSTEMROOT on Windows to this explicit empty set.
		Env:        []string{},
		Stdin:      stdin,
		Stdout:     stdout,
		Stderr:     stderr,
		HideWindow: true,
	})
	stdio.closeChild()
	_ = stderr.Close()
	if err != nil {
		_ = stdio.close()
		return nil, fmt.Errorf("start worker: %w", err)
	}
	exitCh := make(chan managedproc.Exit, 1)
	leaderDone := make(chan struct{})
	go func() {
		exit := process.Wait()
		close(leaderDone)
		exitCh <- exit
	}()
	link := newSubagentLink(spec.Start.ID)
	if err := stdio.startPumps(link); err != nil {
		_ = process.Terminate()
		exit := <-exitCh
		_ = stdio.close()
		result := subagentExit{Exit: exit, RetireErr: process.Retire()}
		if !result.settled() {
			return nil, errSubagentCleanupUnconfirmed
		}
		return nil, fmt.Errorf("start worker I/O: %w", err)
	}
	proc := &subagentProc{proc: process, stdio: stdio, link: link, exitCh: exitCh, leaderDone: leaderDone}
	launched := false
	defer func() {
		if !launched {
			proc.terminate()
			if !proc.wait().settled() {
				launchErr = errSubagentCleanupUnconfirmed
			}
		}
	}()
	// The decoder allows only ready as the first frame.
	if _, err := proc.next(ctx); err != nil {
		return nil, fmt.Errorf("worker handshake: %w", err)
	}
	if deadline, ok := ctx.Deadline(); ok {
		spec.Start.DeadlineMs = min(spec.Start.DeadlineMs, time.Until(deadline).Milliseconds())
		if spec.Start.DeadlineMs <= 0 {
			return nil, context.DeadlineExceeded
		}
	}
	startBytes, err := encodeSubagentFrame(spec.Start)
	if err != nil {
		return nil, fmt.Errorf("encode worker start: %w", err)
	}
	// A failed start write is terminal. Reap the worker; do not resend.
	if _, err := link.writeFrame(ctx, startBytes); err != nil {
		return nil, fmt.Errorf("send worker start: %w", err)
	}
	launched = true
	return proc, nil
}

// next returns the next validated worker frame. It returns io.EOF when the
// stream ends without a protocol error, or the first protocol/read error after
// buffered frames. A cancelled ctx only stops this call; it does not terminate
// the worker.
func (p *subagentProc) next(ctx context.Context) (subagentFrame, error) {
	select {
	case frame, ok := <-p.link.decoder.out:
		if ok {
			return frame, nil
		}
		return subagentFrame{}, p.link.decoder.terminalErr()
	case <-ctx.Done():
		return subagentFrame{}, ctx.Err()
	}
}

// terminate stops the worker process without waiting for any pipe operation.
func (p *subagentProc) terminate() {
	if p == nil || p.proc == nil {
		return
	}
	select {
	case <-p.leaderDone:
		return
	default:
		_ = p.proc.Terminate()
	}
}

// wait owns the single process Wait, ends input, bounds the trailing output
// drain, joins the I/O pumps, releases the pipes and retires the managed
// process. Repeated calls return the same result.
func (p *subagentProc) wait() subagentExit {
	p.finishOnce.Do(func() {
		exit := <-p.exitCh
		p.link.closeInput()
		p.stdio.stopInput()
		drain := time.NewTimer(subagentDrainTimeout)
		defer drain.Stop()
		stdoutDone := p.stdio.stdoutPumpDone()
		select {
		case <-stdoutDone:
		case <-drain.C:
			p.stdio.interruptOutput()
			<-stdoutDone
		}
		<-p.link.inputDone
		_ = p.stdio.close()
		p.exit = subagentExit{Exit: exit, RetireErr: p.proc.Retire()}
	})
	return p.exit
}
