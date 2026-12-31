//go:build windows

package app

import (
	"fmt"
	"io"
	"os"

	"github.com/hypernewbie/psi/internal/managedproc"
)

type subagentStdio struct {
	inputPipe  *managedproc.Pipe
	outputPipe *managedproc.Pipe

	stdinChild  *os.File
	stdoutChild *os.File

	outputDone chan struct{}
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
	return &subagentStdio{
		inputPipe:   inPipe,
		outputPipe:  outPipe,
		stdinChild:  stdinChild,
		stdoutChild: stdoutChild,
		outputDone:  make(chan struct{}),
	}, nil
}

func (s *subagentStdio) childSpec() (*os.File, *os.File) {
	return s.stdinChild, s.stdoutChild
}

func (s *subagentStdio) closeChild() {
	for _, file := range []*os.File{s.stdinChild, s.stdoutChild} {
		if file != nil {
			_ = file.Close()
		}
	}
}

func (s *subagentStdio) startPumps(link *subagentLink) error {
	if err := s.outputPipe.StartRead(link.decoder); err != nil {
		return err
	}
	if err := s.inputPipe.StartWrite(&subagentStartSource{link: link}); err != nil {
		return err
	}
	go func() { link.finishInput(s.inputPipe.Wait()) }()
	go func() {
		link.decoder.finish(s.outputPipe.Wait())
		close(s.outputDone)
	}()
	return nil
}

func (s *subagentStdio) stopInput() {
	s.inputPipe.Stop()
}

func (s *subagentStdio) interruptOutput() {
	if s.outputPipe != nil {
		s.outputPipe.Stop()
	}
}

func (s *subagentStdio) stdoutPumpDone() <-chan struct{} { return s.outputDone }

func (s *subagentStdio) close() error {
	s.stopInput()
	s.interruptOutput()
	for _, pipe := range []*managedproc.Pipe{s.inputPipe, s.outputPipe} {
		if pipe != nil {
			_ = pipe.Close()
		}
	}
	return nil
}

// subagentStartSource feeds the one start frame to the managed pipe. The
// pipe calls Read again only after writing the previous chunk successfully.
type subagentStartSource struct {
	link    *subagentLink
	frame   []byte
	started bool
}

func (s *subagentStartSource) Read(p []byte) (int, error) {
	if !s.started {
		select {
		case <-s.link.inputClosed:
			return 0, io.EOF
		case s.frame = <-s.link.start:
			s.started = true
		}
	}
	if len(s.frame) == 0 {
		close(s.link.startWritten)
		<-s.link.inputClosed
		return 0, io.EOF
	}
	n := copy(p, s.frame)
	s.frame = s.frame[n:]
	return n, nil
}
