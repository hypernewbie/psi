//go:build windows

package app

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/hypernewbie/psi/internal/managedproc"
)

type subagentStdio struct {
	inputPipe  *managedproc.Pipe
	outputPipe *managedproc.Pipe
	stderrPipe *managedproc.Pipe

	stdinChild  *os.File
	stdoutChild *os.File
	stderrChild *os.File

	source        *subagentOutputSource
	sourceStop    chan struct{}
	stopInputOnce sync.Once
	inputDone     chan struct{}
	outputDone    chan struct{}
	errDone       chan struct{}
}

func openSubagentStdio() (*subagentStdio, error) {
	inPipe, stdinChild, err := managedproc.NewWritePipe()
	if err != nil {
		return nil, fmt.Errorf("open worker stdin pipe: %w", err)
	}
	outPipe, stdoutChild, err := managedproc.NewReadPipe()
	if err != nil {
		_ = inPipe.Close()
		_ = stdinChild.Close()
		return nil, fmt.Errorf("open worker stdout pipe: %w", err)
	}
	errPipe, stderrChild, err := managedproc.NewReadPipe()
	if err != nil {
		_ = inPipe.Close()
		_ = stdinChild.Close()
		_ = outPipe.Close()
		_ = stdoutChild.Close()
		return nil, fmt.Errorf("open worker stderr pipe: %w", err)
	}
	return &subagentStdio{
		inputPipe:   inPipe,
		outputPipe:  outPipe,
		stderrPipe:  errPipe,
		stdinChild:  stdinChild,
		stdoutChild: stdoutChild,
		stderrChild: stderrChild,
		sourceStop:  make(chan struct{}),
		inputDone:   make(chan struct{}),
		outputDone:  make(chan struct{}),
		errDone:     make(chan struct{}),
	}, nil
}

func (s *subagentStdio) childSpec() (io.Reader, io.Writer, io.Writer) {
	return s.stdinChild, s.stdoutChild, s.stderrChild
}

func (s *subagentStdio) closeChild() {
	for _, file := range []*os.File{s.stdinChild, s.stdoutChild, s.stderrChild} {
		if file != nil {
			_ = file.Close()
		}
	}
}

func (s *subagentStdio) startPumps(link *subagentLink) error {
	s.source = &subagentOutputSource{frames: link.out, stop: s.sourceStop}
	if err := s.inputPipe.StartWrite(s.source); err != nil {
		return err
	}
	if err := s.outputPipe.StartRead(link.decoder); err != nil {
		s.inputPipe.Stop()
		return err
	}
	if err := s.stderrPipe.StartRead(io.Discard); err != nil {
		s.inputPipe.Stop()
		s.outputPipe.Stop()
		return err
	}
	go func() {
		<-s.inputPipe.Done()
		close(s.inputDone)
	}()
	go func() {
		<-s.outputPipe.Done()
		streamErr := s.outputPipe.Wait()
		if errors.Is(streamErr, managedproc.ErrPipeStopped) {
			streamErr = nil
		}
		link.decoder.finish(streamErr)
		close(s.outputDone)
	}()
	go func() {
		<-s.stderrPipe.Done()
		close(s.errDone)
	}()
	return nil
}

func (s *subagentStdio) stopInput() {
	s.stopInputOnce.Do(func() { close(s.sourceStop) })
	if s.inputPipe != nil {
		s.inputPipe.Stop()
	}
}

func (s *subagentStdio) interruptOutput() {
	if s.outputPipe != nil {
		s.outputPipe.Stop()
	}
	if s.stderrPipe != nil {
		s.stderrPipe.Stop()
	}
}

func (s *subagentStdio) inputPumpDone() <-chan struct{}  { return s.inputDone }
func (s *subagentStdio) stdoutPumpDone() <-chan struct{} { return s.outputDone }
func (s *subagentStdio) stderrPumpDone() <-chan struct{} { return s.errDone }

func (s *subagentStdio) close() error {
	s.stopInput()
	s.interruptOutput()
	for _, pipe := range []*managedproc.Pipe{s.inputPipe, s.outputPipe, s.stderrPipe} {
		if pipe != nil {
			_ = pipe.Close()
		}
	}
	return nil
}

// subagentOutputSource turns queued encoded frames into a reader for the
// managed write pipe. It stops independently when the input is closed.
type subagentOutputSource struct {
	frames  <-chan []byte
	stop    <-chan struct{}
	current []byte
}

func (s *subagentOutputSource) Read(p []byte) (int, error) {
	for len(s.current) == 0 {
		select {
		case <-s.stop:
			return 0, io.EOF
		case frame, ok := <-s.frames:
			if !ok {
				return 0, io.EOF
			}
			s.current = frame
		}
	}
	n := copy(p, s.current)
	s.current = s.current[n:]
	return n, nil
}
