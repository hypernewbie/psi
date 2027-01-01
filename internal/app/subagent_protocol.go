package app

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/tools"
)

const (
	subagentProtocolVersion = 2
	// subagentMaxFrameBytes bounds one encoded private JSONL line, including
	// its terminating newline.
	subagentMaxFrameBytes = 10 << 20
	// subagentMaxDeadline is the worker's own bound from process startup until
	// the host supplied remaining deadline takes over.
	subagentMaxDeadline = 5 * time.Minute
	subagentFrameQueue  = 16
	// subagentDrainTimeout bounds the trailing stdout drain after the worker
	// exits.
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
)

func subagentProtocolError(message string) error {
	return fmt.Errorf("%w: %s", errSubagentProtocol, message)
}

type subagentRole struct {
	Name         string `json:"name"`
	Instructions string `json:"instructions"`
}

// subagentPolicy carries an explicit tool grant bounded by the host.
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
	Provider      string `json:"provider"`
	ID            string `json:"id"`
	API           string `json:"api"`
	ContextWindow int    `json:"contextWindow"`
	MaxTokens     int    `json:"maxTokens"`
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
	Type       string
	Version    int
	ID         string
	Text       string
	Status     string
	Error      string
	Request    *subagentInferenceRequest
	Correction *subagentCorrectionAck
}

var subagentIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func validSubagentID(id string) bool { return subagentIDPattern.MatchString(id) }

// subagentFileToolNames is the exact set a file-mode researcher can receive,
// in the order used for parent schema enums and file-mode notices.
var subagentFileToolNames = []string{tools.Read, tools.Edit, tools.Write}

func subagentFileTools(toolNames []string) []string {
	allowed := make([]string, 0, len(subagentFileToolNames))
	for _, name := range subagentFileToolNames {
		if slices.Contains(toolNames, name) {
			allowed = append(allowed, name)
		}
	}
	return allowed
}

func validateSubagentGrant(toolNames []string) error {
	if toolNames == nil {
		return errors.New("tool grant must be an explicit list")
	}
	seen := make(map[string]struct{}, len(toolNames))
	for _, name := range toolNames {
		switch name {
		case tools.Read, tools.Edit, tools.Write:
		default:
			return errors.New("worker tool grants are not supported")
		}
		if _, duplicate := seen[name]; duplicate {
			return errors.New("worker tool grant is duplicated")
		}
		seen[name] = struct{}{}
	}
	return nil
}

func subagentGrantMutates(toolNames []string) bool {
	return slices.Contains(toolNames, tools.Edit) || slices.Contains(toolNames, tools.Write)
}

func cloneSubagentGrant(toolNames []string) []string {
	grant := make([]string, len(toolNames))
	copy(grant, toolNames)
	return grant
}

func validateSubagentStart(start subagentStart) (provider.ModelMeta, error) {
	if start.Type != subagentFrameStart {
		return provider.ModelMeta{}, errors.New("start frame type is invalid")
	}
	if start.Version != subagentProtocolVersion {
		return provider.ModelMeta{}, errors.New("worker protocol version is incompatible")
	}
	if !validSubagentID(start.ID) {
		return provider.ModelMeta{}, errors.New("worker ID is invalid")
	}
	if strings.TrimSpace(start.Task) == "" {
		return provider.ModelMeta{}, errors.New("task is empty")
	}
	if !config.ValidLanguage(start.Language) {
		return provider.ModelMeta{}, errors.New("language is invalid")
	}
	if start.DeadlineMs <= 0 || start.DeadlineMs > subagentMaxDeadline.Milliseconds() {
		return provider.ModelMeta{}, errors.New("deadline must be positive and at most five minutes")
	}
	if err := validateSubagentGrant(start.Policy.Tools); err != nil {
		return provider.ModelMeta{}, errors.New("worker tool grant is invalid: " + err.Error())
	}
	switch start.Role.Name {
	case "researcher":
		if subagentGrantMutates(start.Policy.Tools) {
			return provider.ModelMeta{}, errors.New("researcher role cannot mutate files")
		}
	case "executor":
		if !subagentGrantMutates(start.Policy.Tools) {
			return provider.ModelMeta{}, errors.New("executor role requires edit or write")
		}
	default:
		return provider.ModelMeta{}, errors.New("role name is invalid")
	}
	if strings.TrimSpace(start.Role.Instructions) == "" {
		return provider.ModelMeta{}, errors.New("role instructions are empty")
	}
	for _, file := range start.Context {
		if strings.TrimSpace(file.Path) == "" {
			return provider.ModelMeta{}, errors.New("context file path is empty")
		}
		if file.Kind != "agents" && file.Kind != "agents-override" {
			return provider.ModelMeta{}, errors.New("context file kind is unsupported")
		}
	}
	if !slices.Contains(provider.ValidLevels, start.Thinking) {
		return provider.ModelMeta{}, errors.New("thinking level is invalid")
	}
	return start.Model.workerModel()
}

func encodeSubagentFrame(frame any) ([]byte, error) {
	// Reject invalid UTF-8 instead of replacing it. A missing tool policy must
	// stay null, not turn into the explicit empty list required by the worker.
	payload, err := jsonv2.Marshal(frame, jsonv2.FormatNilSliceAsNull(true), jsonv2.FormatNilMapAsNull(true))
	if err != nil {
		return nil, errors.New("cannot encode worker frame")
	}
	if len(payload) >= subagentMaxFrameBytes {
		return nil, fmt.Errorf("%w: %d bytes", errSubagentFrameTooLarge, len(payload)+1)
	}
	return append(payload, '\n'), nil
}

// The provider adapters retain tool argument numbers as json.Number. Keep
// their exact literals through both inference directions without changing
// typed numeric fields such as call IDs and usage counts.
var subagentJSONOptions = jsonv2.JoinOptions(
	jsonv2.RejectUnknownMembers(true),
	jsonv2.WithUnmarshalers(jsonv2.UnmarshalFromFunc(func(dec *jsontext.Decoder, value *any) error {
		if dec.PeekKind() != '0' { // jsontext uses '0' for any JSON number.
			return errors.ErrUnsupported
		}
		var number json.Number
		if err := number.UnmarshalJSONFrom(dec); err != nil {
			return err
		}
		*value = number
		return nil
	})),
)

// decodeStrictSubagentJSON validates one JSON document with duplicate member
// names, unknown members, invalid Unicode and trailing data rejected.
func decodeStrictSubagentJSON(payload []byte, value any) error {
	return jsonv2.Unmarshal(payload, value, subagentJSONOptions)
}

func subagentPayload(line []byte) ([]byte, error) {
	if len(line) == 0 || line[len(line)-1] != '\n' {
		return nil, subagentProtocolError("incomplete frame")
	}
	if len(line) > subagentMaxFrameBytes {
		return nil, subagentProtocolError("frame exceeds limit")
	}
	return line[:len(line)-1], nil
}

// decodeSubagentStartLine validates one host-to-worker private JSONL frame.
func decodeSubagentStartLine(line []byte) (subagentStart, provider.ModelMeta, error) {
	payload, err := subagentPayload(line)
	if err != nil {
		return subagentStart{}, provider.ModelMeta{}, err
	}
	var start subagentStart
	if err := decodeStrictSubagentJSON(payload, &start); err != nil {
		return subagentStart{}, provider.ModelMeta{}, subagentProtocolError("malformed start frame")
	}
	model, err := validateSubagentStart(start)
	if err != nil {
		return subagentStart{}, provider.ModelMeta{}, subagentProtocolError("invalid start frame: " + err.Error())
	}
	return start, model, nil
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
	case subagentFrameInference:
		var frame subagentInferenceRequest
		if err := decodeStrictSubagentJSON(payload, &frame); err != nil || !validSubagentID(frame.ID) || frame.Call == 0 || len(frame.Messages) == 0 {
			return subagentFrame{}, subagentProtocolError("malformed inference request")
		}
		return subagentFrame{Type: frame.Type, ID: frame.ID, Request: &frame}, nil
	case subagentFrameCorrectionAck:
		var frame subagentCorrectionAck
		if err := decodeStrictSubagentJSON(payload, &frame); err != nil || !validSubagentID(frame.ID) || frame.Command == 0 || (frame.State != subagentCorrectionQueued && frame.State != subagentCorrectionApplied) {
			return subagentFrame{}, subagentProtocolError("malformed correction acknowledgement")
		}
		return subagentFrame{Type: frame.Type, ID: frame.ID, Correction: &frame}, nil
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
	lastCall uint64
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
	case f.state == subagentActive && frame.Type == subagentFrameInference:
		if frame.Request.Call != f.lastCall+1 {
			return subagentProtocolError("inference call is out of order")
		}
		f.lastCall = frame.Request.Call
	case f.state == subagentActive && (frame.Type == subagentFrameReport || frame.Type == subagentFrameCorrectionAck):
		// Reports and correction acknowledgements leave the worker active.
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
