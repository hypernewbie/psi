//go:build unix

package app

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

type subagentStdio struct {
	stdinW  *os.File
	stdinR  *os.File
	stdoutR *os.File
	stdoutW *os.File

	outputDone chan struct{}
}

func openSubagentStdio() (*subagentStdio, error) {
	cleanup := func(files ...*os.File) {
		for _, file := range files {
			if file != nil {
				_ = file.Close()
			}
		}
	}
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("open worker stdin: %w", err)
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		cleanup(stdinR, stdinW)
		return nil, fmt.Errorf("open worker stdout: %w", err)
	}
	return &subagentStdio{
		stdinW:     stdinW,
		stdinR:     stdinR,
		stdoutR:    stdoutR,
		stdoutW:    stdoutW,
		outputDone: make(chan struct{}),
	}, nil
}

func (s *subagentStdio) childSpec() (*os.File, *os.File) {
	return s.stdinR, s.stdoutW
}

func (s *subagentStdio) closeChild() {
	for _, file := range []*os.File{s.stdinR, s.stdoutW} {
		if file != nil {
			_ = file.Close()
		}
	}
}

func (s *subagentStdio) startPumps(link *subagentLink) error {
	go s.writeInput(link)
	go s.readStdout(link)
	return nil
}

func (s *subagentStdio) writeInput(link *subagentLink) {
	var err error
	defer func() {
		_ = s.stdinW.Close()
		link.finishInput(err)
	}()
	select {
	case <-link.inputClosed:
		return
	case frame := <-link.start:
		if _, err = s.stdinW.Write(frame); err != nil {
			return
		}
		close(link.startWritten)
		<-link.inputClosed
	}
}

func (s *subagentStdio) stopInput() {
	// The parent end from os.Pipe is pollable; Close interrupts a pending
	// write as well as releasing the endpoint.
	_ = s.stdinW.Close()
}

func (s *subagentStdio) readStdout(link *subagentLink) {
	defer close(s.outputDone)
	defer s.stdoutR.Close()
	buffer := make([]byte, subagentReadChunkSize)
	var streamErr error
	for {
		n, err := s.stdoutR.Read(buffer)
		if n > 0 {
			if _, writeErr := link.decoder.Write(buffer[:n]); writeErr != nil {
				streamErr = writeErr
				break
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				streamErr = err
			}
			break
		}
	}
	link.decoder.finish(streamErr)
}

func (s *subagentStdio) interruptOutput() {
	_ = s.stdoutR.SetReadDeadline(time.Now())
}

func (s *subagentStdio) stdoutPumpDone() <-chan struct{} { return s.outputDone }

func (s *subagentStdio) close() error {
	for _, file := range []*os.File{s.stdinW, s.stdinR, s.stdoutR, s.stdoutW} {
		if file != nil {
			_ = file.Close()
		}
	}
	return nil
}
