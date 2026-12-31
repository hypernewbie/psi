package app

import (
	"context"
	"errors"
	"fmt"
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

// subagentWorkerEnvironment returns an explicit empty environment. The worker
// must not inherit host credentials, proxy settings, agent profiles or
// temporary paths. managedproc adds SYSTEMROOT on Windows when the explicit
// set omits it.
func subagentWorkerEnvironment() []string {
	return []string{}
}

type subagentLink struct {
	frames  chan subagentFrame
	decoder *subagentFrames

	mu     sync.Mutex
	out    chan []byte
	closed bool
}

func newSubagentLink(id string) *subagentLink {
	decoder := newSubagentFrames(id)
	return &subagentLink{
		frames:  decoder.out,
		decoder: decoder,
		out:     make(chan []byte, subagentOutboundQueue),
	}
}

func (l *subagentLink) sendEncoded(data []byte) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return errSubagentLinkClosed
	}
	select {
	case l.out <- data:
		return nil
	default:
		return errSubagentQueueFull
	}
}

func (l *subagentLink) closeInput() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.closed {
		l.closed = true
		close(l.out)
	}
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
	finishDone chan struct{}
	exit       subagentExit
}

// launchSubagentWorker validates the start, launches the absolute executable
// through managedproc, completes the private handshake and queues the start
// frame. The handshake is bounded by ctx; a failure terminates and reaps the
// worker before returning.
func launchSubagentWorker(ctx context.Context, spec subagentLaunchSpec) (*subagentProc, error) {
	if !filepath.IsAbs(spec.Executable) {
		return nil, errors.New("worker executable must be an absolute path")
	}
	if !filepath.IsAbs(spec.Dir) {
		return nil, errors.New("worker directory must be an absolute path")
	}
	if err := validateSubagentStart(spec.Start); err != nil {
		return nil, fmt.Errorf("invalid worker start: %w", err)
	}
	startBytes, err := encodeSubagentFrame(spec.Start)
	if err != nil {
		return nil, fmt.Errorf("encode worker start: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	stdio, err := openSubagentStdio()
	if err != nil {
		return nil, err
	}
	stdin, stdout, stderr := stdio.childSpec()
	process, err := managedproc.Start(ctx, managedproc.Spec{
		Path:       spec.Executable,
		Args:       []string{"--mode", "worker"},
		Dir:        spec.Dir,
		Env:        subagentWorkerEnvironment(),
		Stdin:      stdin,
		Stdout:     stdout,
		Stderr:     stderr,
		HideWindow: true,
	})
	stdio.closeChild()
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
	proc := &subagentProc{
		proc:       process,
		stdio:      stdio,
		link:       link,
		exitCh:     exitCh,
		finishDone: make(chan struct{}),
	}
	ready, err := proc.next(ctx)
	if err != nil {
		proc.terminate()
		proc.wait()
		return nil, fmt.Errorf("worker handshake: %w", err)
	}
	if ready.Type != subagentFrameReady {
		proc.terminate()
		proc.wait()
		return nil, subagentProtocolError("worker did not send ready")
	}
	if err := ctx.Err(); err != nil {
		proc.terminate()
		proc.wait()
		return nil, err
	}
	if err := link.sendEncoded(startBytes); err != nil {
		proc.terminate()
		proc.wait()
		return nil, fmt.Errorf("send worker start: %w", err)
	}
	return proc, nil
}

// next returns the next validated worker frame. It returns io.EOF when the
// stream ends without a protocol error, or the first protocol/read error after
// buffered frames. A cancelled ctx only stops this call; it does not terminate
// the worker.
func (p *subagentProc) next(ctx context.Context) (subagentFrame, error) {
	select {
	case frame, ok := <-p.link.frames:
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
		drainC := drain.C
		stdoutDone, stderrDone := p.stdio.stdoutPumpDone(), p.stdio.stderrPumpDone()
		for stdoutDone != nil || stderrDone != nil {
			select {
			case <-stdoutDone:
				stdoutDone = nil
			case <-stderrDone:
				stderrDone = nil
			case <-drainC:
				drainC = nil
				p.stdio.interruptOutput()
			}
		}
		<-p.stdio.inputPumpDone()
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
		close(p.finishDone)
	})
	<-p.finishDone
	return p.exit
}
