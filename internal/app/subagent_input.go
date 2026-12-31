package app

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/hypernewbie/psi/internal/provider"
)

type subagentStartResult struct {
	start      subagentStart
	model      provider.ModelMeta
	receivedAt time.Time
	err        error
}

type subagentFrameWriter struct {
	mu     sync.Mutex
	w      io.Writer
	broken error
}

func (w *subagentFrameWriter) writeJSON(frame any) error {
	data, err := encodeSubagentFrame(frame)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.broken != nil {
		return w.broken
	}
	if out, ok := w.w.(rpcDeadlineWriter); ok {
		if err := out.SetWriteDeadline(time.Now().Add(rpcFrameTimeout)); err != nil {
			w.broken = fmt.Errorf("set worker write deadline: %w", err)
			return w.broken
		}
		defer func() { _ = out.SetWriteDeadline(time.Time{}) }()
	}
	for len(data) > 0 {
		n, err := w.w.Write(data)
		if err != nil {
			w.broken = err
			return err
		}
		if n <= 0 {
			w.broken = io.ErrShortWrite
			return w.broken
		}
		data = data[n:]
	}
	return nil
}

type subagentWorkerStop struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	status string
	reason string
}

func (s *subagentWorkerStop) setCancel(cancel context.CancelFunc) {
	s.mu.Lock()
	s.cancel = cancel
	stopped := s.status != ""
	s.mu.Unlock()
	if stopped {
		cancel()
	}
}

func (s *subagentWorkerStop) set(status, reason string) {
	s.mu.Lock()
	if s.status != "" {
		s.mu.Unlock()
		return
	}
	s.status, s.reason = status, reason
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *subagentWorkerStop) state() (string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status, s.reason
}

func subagentDeadline(started, now time.Time, deadlineMs int64) time.Time {
	limit := started.Add(subagentMaxDeadline)
	if deadlineMs <= 0 {
		return limit
	}
	requested := now.Add(time.Duration(deadlineMs) * time.Millisecond)
	if requested.Before(limit) {
		return requested
	}
	return limit
}

func readSubagentInput(r io.Reader, start chan<- subagentStartResult, stop *subagentWorkerStop) {
	reader := bufio.NewReaderSize(r, 64<<10)
	first := readSubagentStartResult(reader)
	start <- first
	if first.err != nil {
		return
	}
	// Every byte after the only permitted frame is a protocol error. Do not
	// wait for the invalid line to finish before stopping the worker.
	_, err := reader.ReadByte()
	switch {
	case err == nil:
		stop.set(subagentStatusFailed, subagentProtocolError("unexpected input after start").Error())
	case errors.Is(err, io.EOF):
		stop.set(subagentStatusCancelled, "parent closed input")
	default:
		stop.set(subagentStatusFailed, err.Error())
	}
}

func readSubagentStartResult(reader *bufio.Reader) subagentStartResult {
	line, err := readSubagentLine(reader, subagentMaxFrameBytes)
	if err != nil {
		return subagentStartResult{err: err}
	}
	receivedAt := time.Now()
	start, model, err := decodeSubagentStartLine(line)
	if err != nil {
		return subagentStartResult{err: err}
	}
	return subagentStartResult{start: start, model: model, receivedAt: receivedAt}
}

func readSubagentLine(reader *bufio.Reader, limit int) ([]byte, error) {
	var line []byte
	for {
		fragment, err := reader.ReadSlice('\n')
		if len(line)+len(fragment) > limit {
			return nil, subagentProtocolError("input frame exceeds limit")
		}
		line = append(line, fragment...)
		switch {
		case err == nil:
			return line, nil
		case errors.Is(err, bufio.ErrBufferFull):
		default:
			if errors.Is(err, io.EOF) {
				if len(line) == 0 {
					return nil, io.EOF
				}
				return nil, subagentProtocolError("input stream ended inside a frame")
			}
			return nil, err
		}
	}
}
