package terminal

import (
	"fmt"
	"io"

	"github.com/hypernewbie/psi/internal/event"
	"github.com/hypernewbie/psi/internal/secretmem"
	pitheme "github.com/hypernewbie/psi/internal/theme"
)

type ToolState string

const (
	ToolRunning     ToolState = "running"
	ToolDone        ToolState = "done"
	ToolFailed      ToolState = "failed"
	ToolCancelled   ToolState = "cancelled"
	ToolNotStarted  ToolState = "not started"
	ToolInterrupted ToolState = "interrupted"
)

func FormatStatus(name string, st ToolState) string {
	return fmt.Sprintf("%s: %s", SanitizeStatusRow(name), SanitizeStatusRow(string(st)))
}

// FormatSettledStatus clips the untrusted tool name while retaining the state
// label on one physical row. State styling comes from the Pi semantic palette.
// The row keeps the shared message margin so a settled tool line stays
// aligned with the prose around it.
func FormatSettledStatus(name string, st ToolState, terminalWidth int) string {
	maxCells := max(0, terminalWidth-1) // preserve the last cell against autowrap
	maxCells = max(0, maxCells-CellWidth(MessageIndent))
	state := SanitizeStatusRow(string(st))
	suffix := ": " + state
	if CellWidth(suffix) > maxCells {
		suffix = TruncateToWidth(state, maxCells)
		if suffix == "" {
			return ""
		}
		maxCells = CellWidth(suffix)
	}
	nameWidth := max(0, maxCells-CellWidth(suffix))
	name = TruncateToWidth(SanitizeStatusRow(name), nameWidth)
	stateToken := TokenMuted
	switch st {
	case ToolDone:
		stateToken = TokenSuccess
	case ToolFailed:
		stateToken = TokenError
	case ToolCancelled, ToolNotStarted, ToolInterrupted:
		stateToken = TokenWarning
	}
	row := StyledRow{Spans: []StyledSpan{{Text: MessageIndent, Token: TokenText}, {Text: name, Token: TokenText}, {Text: suffix, Token: stateToken}}}
	return row.Serialize(colorDisabled(PresentationSnapshot{}))
}

// StatusWriter commits one settled line. A running state belongs to the owned
// live tail; settled summaries remain as structured display source for reflow.
type StatusWriter struct {
	w    io.Writer
	last map[string]ToolState
}

func NewStatusWriter(w io.Writer) *StatusWriter {
	return &StatusWriter{w: w, last: map[string]ToolState{}}
}

func (s *StatusWriter) UpdateSummary(name, callID string, summary event.ToolSummary, state string, display DisplaySettings, palette *pitheme.Theme, noColor bool) {
	st := toolOutcomeState(state)
	key := name + "\x00" + callID
	if s.last[key] == st {
		return
	}
	if len(s.last) >= 1024 {
		clear(s.last)
	}
	s.last[key] = st
	if st == ToolRunning {
		return
	}
	block := DocumentBlock{Kind: DocumentTool, ToolName: name, ToolState: state, CallID: callID, Summary: summary}
	if sink, ok := s.w.(interface{ AppendDocumentBlock(DocumentBlock) error }); ok {
		_ = sink.AppendDocumentBlock(block)
		return
	}
	width := 80
	if sized, ok := s.w.(interface{ StatusWidth() int }); ok {
		width = sized.StatusWidth()
	}
	line := FormatToolRowsWithDisplay(summary, name, state, width, noColor, display, palette)
	for _, row := range line {
		if row != "" {
			fmt.Fprintln(s.w, row)
		}
	}
}

func (s *StatusWriter) Update(name, callID string, st ToolState) {
	key := name + "\x00" + callID
	if s.last[key] == st {
		return
	}
	if len(s.last) >= 1024 {
		clear(s.last)
	}
	s.last[key] = st
	if st != ToolRunning {
		width := 80
		if sized, ok := s.w.(interface{ StatusWidth() int }); ok {
			width = sized.StatusWidth()
		}
		line := FormatSettledStatus(name, st, width)
		if line != "" {
			fmt.Fprintln(s.w, line)
		}
	}
}

// StreamOutput routes a sanitized response fragment through the console's
// owned active tail instead of appending arbitrary partial lines directly.
type StreamOutput struct{ Console *Console }

func (w StreamOutput) Write(p []byte) (int, error) {
	if w.Console == nil {
		return 0, fmt.Errorf("stream output has no console")
	}
	return w.Console.MarkdownWrite(p)
}

func (w StreamOutput) CloseStream() error {
	if w.Console == nil {
		return fmt.Errorf("stream output has no console")
	}
	return w.Console.CloseMarkdown()
}

type ThinkingOutput struct{ Console *Console }

func (w ThinkingOutput) Write(p []byte) (int, error) {
	if w.Console == nil {
		return 0, fmt.Errorf("thinking output has no console")
	}
	return w.Console.ThinkingWrite(p)
}

func (w ThinkingOutput) CloseStream() error {
	if w.Console == nil {
		return fmt.Errorf("thinking output has no console")
	}
	return w.Console.CloseThinking()
}

// Streamer buffers deltas until the event loop's frame timer or an operation
// boundary. It shares the console writer and bounds pending output by bytes.
type Streamer struct {
	w       io.Writer
	needsNL bool
	filter  Sanitizer
	pending []byte
	err     error
}

func NewStreamer(w io.Writer, noColor bool) *Streamer { return &Streamer{w: w} }

func (s *Streamer) PrintUser(text string) {
	s.Close()
	fmt.Fprintln(s.w, Sanitize(text))
}

func (s *Streamer) Delta(t string) {
	text := s.filter.Feed(t)
	for len(text) > 0 {
		n := min(len(text), maxWriteUnit-len(s.pending))
		s.pending = appendOwnedBytes(s.pending, []byte(text[:n]))
		text = text[n:]
		if len(s.pending) == maxWriteUnit {
			s.Flush()
		}
	}
}

func (s *Streamer) Pending() bool { return len(s.pending) > 0 }

func (s *Streamer) Flush() {
	if !s.Pending() {
		return
	}
	s.needsNL = s.pending[len(s.pending)-1] != '\n'
	if s.err == nil {
		s.err = WriteBounded(s.w, s.pending)
	}
	// Growth can overshoot the write limit. Do not pin that allocation.
	if cap(s.pending) > maxWriteUnit {
		secretmem.Wipe(s.pending[:cap(s.pending)])
		s.pending = nil
	} else {
		secretmem.Wipe(s.pending)
		s.pending = s.pending[:0]
	}
}

func (s *Streamer) Close() {
	s.Flush()
	s.filter = Sanitizer{}
	if s.needsNL {
		if s.err == nil {
			s.err = WriteBounded(s.w, []byte("\n"))
		}
		s.needsNL = false
	}
	if closer, ok := s.w.(interface{ CloseStream() error }); ok {
		if err := closer.CloseStream(); s.err == nil {
			s.err = err
		}
	}
}
