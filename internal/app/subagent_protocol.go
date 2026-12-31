package app

import (
	"bytes"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
)

const (
	subagentProtocolVersion = 1
	// subagentMaxFrameBytes bounds one encoded private JSONL line, including
	// its terminating newline.
	subagentMaxFrameBytes = 10 << 20
	// subagentMaxDeadline is the worker's own bound from process startup until
	// the host supplied remaining deadline takes over.
	subagentMaxDeadline   = 5 * time.Minute
	subagentFrameQueue    = 16
	subagentOutboundQueue = 8
	// subagentDrainTimeout bounds the trailing stdout/stderr drain after the
	// worker exits.
	subagentDrainTimeout  = 5 * time.Second
	subagentReadChunkSize = 32 << 10

	subagentFrameReady    = "ready"
	subagentFrameStart    = "start"
	subagentFrameAccepted = "accepted"
	subagentFrameReport   = "report"
	subagentFrameFinal    = "final"

	subagentStatusCompleted = "completed"
	subagentStatusFailed    = "failed"
	subagentStatusCancelled = "cancelled"
)

var (
	errSubagentProtocol      = errors.New("worker protocol error")
	errSubagentFrameTooLarge = errors.New("worker frame exceeds limit")
	errSubagentLinkClosed    = errors.New("worker input is closed")
	errSubagentQueueFull     = errors.New("worker frame queue is full")
)

func subagentProtocolError(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errSubagentProtocol, fmt.Sprintf(format, args...))
}

type subagentRole struct {
	Name         string `json:"name"`
	Instructions string `json:"instructions"`
}

// subagentPolicy carries the host bounded grants. The MVP worker accepts only
// an explicit empty tool list; later landings extend this structure.
type subagentPolicy struct {
	Tools []string `json:"tools"`
}

// subagentContextFile carries only host-approved context-file content, so the
// worker does not need to rediscover project files.
type subagentContextFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Kind    string `json:"kind"`
}

// subagentStartModel is the allowed model metadata from the host. Credentials
// and headers are deliberately absent.
type subagentStartModel struct {
	Provider         string             `json:"provider"`
	ID               string             `json:"id"`
	API              string             `json:"api"`
	BaseURL          string             `json:"baseUrl"`
	ContextWindow    int                `json:"contextWindow"`
	MaxTokens        int                `json:"maxTokens"`
	Reasoning        bool               `json:"reasoning"`
	InputImage       bool               `json:"inputImage"`
	ThinkingLevelMap map[string]*string `json:"thinkingLevelMap,omitempty"`
	Compat           config.ModelCompat `json:"compat,omitempty"`
	Custom           bool               `json:"custom"`
}

type subagentStart struct {
	Type       string                `json:"type"`
	Version    int                   `json:"version"`
	ID         string                `json:"id"`
	Task       string                `json:"task"`
	Role       subagentRole          `json:"role"`
	Language   string                `json:"language"`
	DeadlineMs int64                 `json:"deadlineMs"`
	Thinking   string                `json:"thinking"`
	Model      subagentStartModel    `json:"model"`
	Policy     subagentPolicy        `json:"policy"`
	Context    []subagentContextFile `json:"context,omitempty"`
}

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

func validSubagentID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case i > 0 && (c == '-' || c == '_' || c == '.'):
		default:
			return false
		}
	}
	return true
}

func validSubagentThinkingLevel(level string) bool {
	for _, candidate := range provider.ValidLevels {
		if candidate == level {
			return true
		}
	}
	return false
}

func validateSubagentStart(start subagentStart) error {
	if start.Type != subagentFrameStart {
		return errors.New("start frame type is invalid")
	}
	if start.Version != subagentProtocolVersion {
		return errors.New("worker protocol version is incompatible")
	}
	if !validSubagentID(start.ID) {
		return errors.New("worker ID is invalid")
	}
	if strings.TrimSpace(start.Task) == "" {
		return errors.New("task is empty")
	}
	if !config.ValidLanguage(start.Language) {
		return errors.New("language is invalid")
	}
	if start.DeadlineMs <= 0 || start.DeadlineMs > int64(subagentMaxDeadline/time.Millisecond) {
		return errors.New("deadline must be positive and at most five minutes")
	}
	if !validSubagentID(start.Role.Name) {
		return errors.New("role name is invalid")
	}
	if strings.TrimSpace(start.Role.Instructions) == "" {
		return errors.New("role instructions are empty")
	}
	if start.Policy.Tools == nil {
		return errors.New("tool policy must be an explicit list")
	}
	if len(start.Policy.Tools) != 0 {
		return errors.New("worker tool grants are not supported")
	}
	for _, file := range start.Context {
		if strings.TrimSpace(file.Path) == "" {
			return errors.New("context file path is empty")
		}
		if file.Kind != "agents" && file.Kind != "agents-override" {
			return errors.New("context file kind is unsupported")
		}
	}
	route, err := validateSubagentModelRoute(start.Model)
	if err != nil {
		return err
	}
	if !validSubagentThinkingLevel(start.Thinking) {
		return errors.New("thinking level is invalid")
	}
	level := provider.ClampThinkingLevel(route.model, start.Thinking)
	if _, err := provider.BuildRequest(provider.Request{Model: route.model, Thinking: level}); err != nil {
		return fmt.Errorf("model request is invalid: %w", err)
	}
	return nil
}

func encodeSubagentFrame(frame any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(frame); err != nil {
		return nil, fmt.Errorf("encode worker frame: %w", err)
	}
	if buf.Len() > subagentMaxFrameBytes {
		return nil, fmt.Errorf("%w: %d bytes", errSubagentFrameTooLarge, buf.Len())
	}
	return buf.Bytes(), nil
}

// decodeStrictSubagentJSON validates one JSON document with duplicate member
// names, unknown members, invalid Unicode and trailing data rejected.
func decodeStrictSubagentJSON(payload []byte, value any) error {
	return jsonv2.Unmarshal(payload, value, jsonv2.RejectUnknownMembers(true))
}

func subagentPayload(line []byte) ([]byte, error) {
	if len(line) == 0 || line[len(line)-1] != '\n' {
		return nil, subagentProtocolError("incomplete frame")
	}
	if len(line) > subagentMaxFrameBytes {
		return nil, subagentProtocolError("frame exceeds limit")
	}
	payload := line[:len(line)-1]
	if !utf8.Valid(payload) {
		return nil, subagentProtocolError("frame is not valid UTF-8")
	}
	return payload, nil
}

// decodeSubagentStartLine validates one host-to-worker private JSONL frame.
func decodeSubagentStartLine(line []byte) (subagentStart, error) {
	payload, err := subagentPayload(line)
	if err != nil {
		return subagentStart{}, err
	}
	var envelope struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return subagentStart{}, subagentProtocolError("malformed input frame")
	}
	if envelope.Type != subagentFrameStart {
		return subagentStart{}, subagentProtocolError("unexpected input frame type")
	}
	var start subagentStart
	if err := decodeStrictSubagentJSON(payload, &start); err != nil {
		return subagentStart{}, subagentProtocolError("malformed start frame")
	}
	if err := validateSubagentStart(start); err != nil {
		return subagentStart{}, subagentProtocolError("invalid start frame: %s", err.Error())
	}
	return start, nil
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
	if err := json.Unmarshal(payload, &envelope); err != nil {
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
	f.buf = append(f.buf, p...)
	for {
		index := bytes.IndexByte(f.buf, '\n')
		if index < 0 {
			break
		}
		line := f.buf[:index+1]
		if len(line) > subagentMaxFrameBytes {
			return 0, f.fail(subagentProtocolError("worker frame exceeds limit"))
		}
		frame, err := decodeSubagentChildFrame(line)
		if err != nil {
			return 0, f.fail(err)
		}
		if err := f.accept(frame); err != nil {
			return 0, f.fail(err)
		}
		remaining := copy(f.buf, f.buf[index+1:])
		f.buf = f.buf[:remaining]
	}
	if len(f.buf) > subagentMaxFrameBytes-1 {
		return 0, f.fail(subagentProtocolError("worker frame exceeds limit"))
	}
	if len(f.buf) == 0 && cap(f.buf) > 64<<10 {
		f.buf = nil
	}
	return len(p), nil
}

func (f *subagentFrames) accept(frame subagentFrame) error {
	switch f.state {
	case subagentAwaitReady:
		if frame.Type != subagentFrameReady {
			return subagentProtocolError("worker frame is out of order")
		}
		f.state = subagentAwaitAccepted
	case subagentAwaitAccepted:
		if frame.Type != subagentFrameAccepted {
			return subagentProtocolError("worker frame is out of order")
		}
		if frame.ID != f.id {
			return subagentProtocolError("worker frame ID does not match start")
		}
		f.state = subagentActive
	case subagentActive:
		switch frame.Type {
		case subagentFrameReport:
			if frame.ID != f.id {
				return subagentProtocolError("worker frame ID does not match start")
			}
		case subagentFrameFinal:
			if frame.ID != f.id {
				return subagentProtocolError("worker frame ID does not match start")
			}
			f.state = subagentFinalized
		default:
			return subagentProtocolError("worker frame is out of order")
		}
	default:
		return subagentProtocolError("worker frame follows final")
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
