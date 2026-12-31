package app

import (
	"bytes"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	subagentFrameQueue    = 16
	subagentReadChunkSize = 32 << 10

	subagentFrameReady    = "ready"
	subagentFrameAccepted = "accepted"
	subagentFrameReport   = "report"
	subagentFrameFinal    = "final"

	subagentStatusCompleted = "completed"
	subagentStatusFailed    = "failed"
	subagentStatusCancelled = "cancelled"
)

type subagentReadyFrame struct {
	Type    string `json:"type"`
	Version int    `json:"version"`
}

type subagentAcceptedFrame struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

type subagentReportFrame struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Text string `json:"text"`
}

type subagentFinalFrame struct {
	Type   string `json:"type"`
	ID     string `json:"id"`
	Status string `json:"status"`
	Text   string `json:"text,omitempty"`
	Error  string `json:"error,omitempty"`
}

// subagentFrame is one validated child frame delivered to the host.
type subagentFrame struct {
	Type    string
	Version int
	ID      string
	Text    string
	Status  string
	Error   string
}

// decodeSubagentChildFrame validates one worker-to-host private JSONL frame.
func decodeSubagentChildFrame(line []byte) (subagentFrame, error) {
	payload, err := subagentPayload(line)
	if err != nil {
		return subagentFrame{}, err
	}
	var envelope struct {
		Type string `json:"type"`
	}
	if err := jsonv2.Unmarshal(payload, &envelope); err != nil {
		return subagentFrame{}, subagentProtocolError("malformed worker frame")
	}
	switch envelope.Type {
	case subagentFrameReady:
		var frame subagentReadyFrame
		if err := decodeStrictSubagentJSON(payload, &frame); err != nil {
			return subagentFrame{}, subagentProtocolError("malformed ready frame")
		}
		if frame.Version != subagentProtocolVersion {
			return subagentFrame{}, subagentProtocolError("worker protocol version is incompatible")
		}
		return subagentFrame{Type: frame.Type, Version: frame.Version}, nil
	case subagentFrameAccepted:
		var frame subagentAcceptedFrame
		if err := decodeStrictSubagentJSON(payload, &frame); err != nil {
			return subagentFrame{}, subagentProtocolError("malformed accepted frame")
		}
		if !validSubagentID(frame.ID) {
			return subagentFrame{}, subagentProtocolError("accepted frame has an invalid worker ID")
		}
		return subagentFrame{Type: frame.Type, ID: frame.ID}, nil
	case subagentFrameReport:
		var frame subagentReportFrame
		if err := decodeStrictSubagentJSON(payload, &frame); err != nil {
			return subagentFrame{}, subagentProtocolError("malformed report frame")
		}
		if !validSubagentID(frame.ID) {
			return subagentFrame{}, subagentProtocolError("report frame has an invalid worker ID")
		}
		if strings.TrimSpace(frame.Text) == "" {
			return subagentFrame{}, subagentProtocolError("report frame has empty text")
		}
		return subagentFrame{Type: frame.Type, ID: frame.ID, Text: frame.Text}, nil
	case subagentFrameFinal:
		var frame subagentFinalFrame
		if err := decodeStrictSubagentJSON(payload, &frame); err != nil {
			return subagentFrame{}, subagentProtocolError("malformed final frame")
		}
		if !validSubagentID(frame.ID) {
			return subagentFrame{}, subagentProtocolError("final frame has an invalid worker ID")
		}
		switch frame.Status {
		case subagentStatusCompleted:
			if strings.TrimSpace(frame.Text) == "" || frame.Error != "" {
				return subagentFrame{}, subagentProtocolError("completed final frame requires text without error")
			}
		case subagentStatusFailed:
			if strings.TrimSpace(frame.Error) == "" || frame.Text != "" {
				return subagentFrame{}, subagentProtocolError("failed final frame requires error without text")
			}
		case subagentStatusCancelled:
			if frame.Text != "" {
				return subagentFrame{}, subagentProtocolError("cancelled final frame must not contain text")
			}
		default:
			return subagentFrame{}, subagentProtocolError("final frame has an invalid status")
		}
		return subagentFrame{Type: frame.Type, ID: frame.ID, Status: frame.Status, Text: frame.Text, Error: frame.Error}, nil
	default:
		return subagentFrame{}, subagentProtocolError("unsupported worker frame type")
	}
}

// subagentFrames validates the child frame sequence and publishes it to a
// bounded channel. One transport goroutine calls Write; completion calls
// finish exactly once.
type subagentFrames struct {
	id       string
	out      chan subagentFrame
	buf      []byte
	state    int
	err      error
	finished bool
}

const (
	subagentAwaitReady = iota
	subagentAwaitAccepted
	subagentActive
	subagentFinalized
)

func newSubagentFrames(id string) *subagentFrames {
	return &subagentFrames{id: id, out: make(chan subagentFrame, subagentFrameQueue)}
}

// Write implements io.Writer for the stdout drain. It returns an error as soon
// as the stream violates the protocol or the bounded frame queue overflows.
func (f *subagentFrames) Write(p []byte) (int, error) {
	if f.finished {
		return 0, errors.New("worker frame sink is finished")
	}
	if f.err != nil {
		return 0, f.err
	}
	written := 0
	for len(p) > 0 {
		// Search only new bytes, reserving space for the terminating newline.
		remaining := subagentMaxFrameBytes - len(f.buf)
		end := bytes.IndexByte(p[:min(len(p), remaining)], '\n')
		if end < 0 {
			if len(p) >= remaining {
				return written, f.fail(subagentProtocolError("worker frame exceeds limit"))
			}
			f.buf = append(f.buf, p...)
			return written + len(p), nil
		}
		line := p[:end+1]
		if len(f.buf) > 0 {
			line = append(f.buf, line...)
			f.buf = nil
		}
		frame, err := decodeSubagentChildFrame(line)
		if err != nil {
			return written, f.fail(err)
		}
		if err := f.accept(frame); err != nil {
			return written, f.fail(err)
		}
		written += end + 1
		p = p[end+1:]
	}
	return written, nil
}

func (f *subagentFrames) accept(frame subagentFrame) error {
	if frame.Type != subagentFrameReady && frame.ID != f.id {
		return subagentProtocolError("worker frame ID does not match start")
	}
	switch {
	case f.state == subagentAwaitReady && frame.Type == subagentFrameReady:
		f.state = subagentAwaitAccepted
	case f.state == subagentAwaitAccepted && frame.Type == subagentFrameAccepted:
		f.state = subagentActive
	case f.state == subagentActive && frame.Type == subagentFrameReport:
		// Reports leave the worker active.
	case f.state == subagentActive && frame.Type == subagentFrameFinal:
		f.state = subagentFinalized
	case f.state == subagentFinalized:
		return subagentProtocolError("worker frame follows final")
	default:
		return subagentProtocolError("worker frame is out of order")
	}
	select {
	case f.out <- frame:
		return nil
	default:
		return subagentProtocolError("worker frame queue overflow")
	}
}

func (f *subagentFrames) fail(err error) error {
	if f.err == nil {
		f.err = err
	}
	return f.err
}

// finish closes the frame stream after the stdout transport ends. A clean EOF
// after the final frame is io.EOF for later reads; earlier protocol errors stay
// terminal, and a stream that ends before final is a protocol error.
func (f *subagentFrames) finish(streamErr error) {
	if f.finished {
		return
	}
	f.finished = true
	if f.err == nil {
		switch {
		case len(f.buf) > 0:
			f.err = subagentProtocolError("worker stream ended inside a frame")
		case streamErr != nil && !errors.Is(streamErr, io.EOF):
			f.err = fmt.Errorf("worker stream read: %w", streamErr)
		case f.state != subagentFinalized:
			f.err = subagentProtocolError("worker stream ended before final")
		}
	}
	f.buf = nil
	close(f.out)
}

func (f *subagentFrames) terminalErr() error {
	if f.err != nil {
		return f.err
	}
	return io.EOF
}
