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

// subagentLaunchSpec describes one private worker process launch.
type subagentLaunchSpec struct {
	Executable string
	Dir        string
	Start      subagentStart
}

type subagentLink struct {
	decoder *subagentFrames

	// The launcher sends exactly one start frame, after ready. The pipe
	// writer keeps stdin open after delivery so the worker can detect EOF.
	start          chan []byte
	startWritten   chan struct{}
	inputClosed    chan struct{}
	closeInputOnce sync.Once
	inputDone      chan struct{}
	inputErr       error // published when inputDone closes
}

func newSubagentLink(id string) *subagentLink {
	return &subagentLink{
		decoder:      newSubagentFrames(id),
		start:        make(chan []byte, 1),
		startWritten: make(chan struct{}),
		inputClosed:  make(chan struct{}),
		inputDone:    make(chan struct{}),
	}
}

// writeStart waits for pipe delivery, not for the worker's accepted frame.
// An error is terminal for this launch; the caller must reap, not resend.
func (l *subagentLink) writeStart(ctx context.Context, data []byte) error {
	ctx, cancel := context.WithTimeout(ctx, rpcFrameTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	l.start <- data
	select {
	case <-l.startWritten:
		return ctx.Err()
	case <-l.inputDone:
		if l.inputErr != nil {
			return l.inputErr
		}
		return io.ErrClosedPipe
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *subagentLink) finishInput(err error) {
	l.inputErr = err
	close(l.inputDone)
}

func (l *subagentLink) closeInput() {
	l.closeInputOnce.Do(func() { close(l.inputClosed) })
}

type subagentExit struct {
	Code            int
	ShellCode       int
	Exited          bool
	Err             error
	ProcessCloseErr error
	RetireErr       error
}

type subagentProc struct {
	proc   *managedproc.Process
	stdio  *subagentStdio
	link   *subagentLink
	exitCh chan managedproc.Exit

	finishOnce sync.Once
	exit       subagentExit
}

// launchSubagentWorker validates the start, launches the absolute executable
// through managedproc, waits for ready and delivers the start frame. On
// failure it terminates and reaps the worker before returning.
func launchSubagentWorker(ctx context.Context, spec subagentLaunchSpec) (*subagentProc, error) {
	if !filepath.IsAbs(spec.Executable) {
		return nil, errors.New("worker executable must be an absolute path")
	}
	if !filepath.IsAbs(spec.Dir) {
		return nil, errors.New("worker directory must be an absolute path")
	}
	if _, err := validateSubagentStart(spec.Start); err != nil {
		return nil, fmt.Errorf("invalid worker start: %w", err)
	}
	startBytes, err := encodeSubagentFrame(spec.Start)
	if err != nil {
		return nil, fmt.Errorf("encode worker start: %w", err)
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
	go func() { exitCh <- process.Wait() }()
	link := newSubagentLink(spec.Start.ID)
	if err := stdio.startPumps(link); err != nil {
		_ = process.Terminate()
		<-exitCh
		_ = stdio.close()
		_ = process.Retire()
		return nil, fmt.Errorf("start worker I/O: %w", err)
	}
	proc := &subagentProc{proc: process, stdio: stdio, link: link, exitCh: exitCh}
	launched := false
	defer func() {
		if !launched {
			proc.terminate()
			proc.wait()
		}
	}()
	// The decoder allows only ready as the first frame.
	if _, err := proc.next(ctx); err != nil {
		return nil, fmt.Errorf("worker handshake: %w", err)
	}
	if err := link.writeStart(ctx, startBytes); err != nil {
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
	_ = p.proc.Terminate()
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
		retireErr := p.proc.Retire()
		p.exit = subagentExit{
			Code:            exit.Code,
			ShellCode:       exit.ShellCode,
			Exited:          exit.Exited,
			Err:             exit.Err,
			ProcessCloseErr: exit.ProcessCloseErr,
			RetireErr:       retireErr,
		}
	})
	return p.exit
}
