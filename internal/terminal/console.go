package terminal

import (
	"bytes"
	"context"
	"io"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/rivo/uniseg"
	"golang.org/x/term"

	"github.com/hypernewbie/psi/internal/event"
	"github.com/hypernewbie/psi/internal/secretmem"
	pitheme "github.com/hypernewbie/psi/internal/theme"
)

type Input struct {
	Key      []byte
	FollowUp bool   // Alt+Enter; when idle, behaves like Enter
	Reply    []byte // bounded terminal reply, never interpreted as editor input
	Err      error
	// Resize is a viewport change, never an editor key or pasted content.
	Resize bool
	// Paste transaction markers from the bounded decoder.
	Paste      bool
	PasteStart bool
	PasteEnd   bool
	// Rejected signals an oversized paste rejected as a whole edit.
	Rejected bool
	// owned marks a byte payload created by the terminal reader. Borrowed
	// inputs are left untouched by release.
	owned bool
}

// Console owns the inline terminal document and its active prompt. Completed
// display blocks retain safe source so a resize can rebuild the main screen.
// All drawing occurs in the application's event-loop goroutine through one Writer.
const maxActiveFragmentBytes = 64 * 1024

// ExitHintText is the confirmation shown above the editor after the user
// submits a bare quit or exit keyword. A second keyword confirms.
const ExitHintText = "Type quit or exit again to exit."

type Console struct {
	In     *os.File
	Out    io.Writer
	Editor *Editor
	Inputs <-chan Input
	// SizeFunc is a deterministic layout seam for VT tests. Production consoles
	// use the terminal descriptor size.
	SizeFunc func() (int, int)

	stop   context.CancelFunc
	done   chan struct{}
	closed bool
	// released permanently blocks every write after the terminal is handed
	// back for process exit. Restoration output flushes before it engages.
	released           bool
	err                error
	hidden             bool
	deferDraw          bool
	themeNotifications bool
	heldInputs         []Input

	writer  *Writer
	decoder *Decoder

	secret              *secretEditor
	secretPaste         []byte
	secretPasteActive   bool
	secretPasteRejected bool
	pasteActive         bool
	pasteBuf            []byte
	pasteNotice         bool
	inputLimitShown     bool
	lastDraft           string
	lastCursor          int
	lastW, lastH        int
	appliedSize         resizeState
	visibleTail         []string
	presentation        PresentationSnapshot
	activity            string
	streamFragment      []byte
	streamRows          []string
	markdownStream      *MarkdownStream
	completionItems     []string
	completionRows      []string
	completionSelected  int
	completionDismissed bool
	picker              *pickerRegion
	toolRow             string
	toolCard            *ConsoleToolCard
	shellRows           []string
	steeringRows        []string
	steeringTexts       []string
	followUpTexts       []string
	loopRows            []string
	loopText            string
	exitHint            string
	thinking            bool
	thinkingStream      *MarkdownStream
	thinkingRows        []string
	thinkingLive        bool
	thinkingLabelShown  bool
	thinkingBlockIndex  int
	dirty               bool
	frameDepth          int
	firstFrameAppend    string
	pendingAppend       strings.Builder
	transcriptSpacing   transcriptSpacing
	documentBlocks      []DocumentBlock
	// documentGapPending: the last block is a tool row, so the next block of
	// another kind opens after a blank row unless a gap block arrives first.
	documentGapPending bool
	// documentStatusPending: the last block is a command's reply (raw text or
	// a status message). Raw output, boundaries, and notices stay tight with
	// it; the next content block opens after a blank row.
	documentStatusPending bool
	fullDocumentRedraw    bool
	streamDocumentIndex   int
	streamDocumentLive    bool
	viewCache             editorViewCache

	// streamGapText holds the blank row the live assistant block owes the
	// block before it until the stream shows visible text, so an empty reply
	// opens no gap. streamHeldGap and streamHeldStatus are the pending flags
	// the block consumed, restored when the reply ends without output.
	streamGapText                   string
	streamHeldGap, streamHeldStatus bool
	lastDraw                        time.Time
	// Completion sources (no exec/scan/provider).
	Commands               []string
	Skills                 []string
	CompletionDescriptions map[string]string
}

func NewConsole(in *os.File, out io.Writer) *Console {
	c := &Console{In: in, Out: out, Editor: NewEditor(), writer: NewWriter(out)}
	c.Resume()
	return c
}

// Pause releases input ownership before the terminal returns to the shell.
func (c *Console) Pause() {
	if c.stop == nil {
		return
	}
	c.stop()
	<-c.done
	c.stop = nil
	// The producer has stopped; release any events that never reached the app.
	for c.Inputs != nil {
		select {
		case input, ok := <-c.Inputs:
			if !ok {
				c.Inputs = nil
				break
			}
			input.Release()
		default:
			c.Inputs = nil
		}
	}
	_ = c.emit(Frame{ShowCursor: c.hidden})
	c.hidden = false
	c.visibleTail = nil
	// Cleanup bypasses the sticky frame error. A recovered output descriptor
	// still needs cursor and paste restoration even when tail state is unknown.
	if c.themeNotifications {
		c.mode("\x1b[?2031l")
	}
	c.mode("\x1b[?25h\x1b[?2004l")
}

func (c *Console) Resume() {
	if c.closed || c.stop != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	inputs, done := make(chan Input, 64), make(chan struct{})
	decoder := NewDecoder()
	c.stop, c.done, c.Inputs, c.decoder = cancel, done, inputs, decoder
	c.pasteActive = false
	c.resetPaste()
	c.mode("\x1b[?2004h")
	if c.themeNotifications {
		c.mode("\x1b[?2031h")
	}
	resizeDone := make(chan struct{})
	if runtime.GOOS == "windows" {
		fd := c.In.Fd()
		if output, ok := c.Out.(*os.File); ok {
			fd = output.Fd()
		}
		go func() {
			defer close(resizeDone)
			watchConsoleResize(ctx, func() (int, int, error) { return term.GetSize(int(fd)) }, &c.appliedSize, inputs, 100*time.Millisecond)
		}()
	} else {
		close(resizeDone)
	}
	go func() {
		defer close(done)
		defer close(inputs)
		readInputs(ctx, c.In, inputs, decoder)
		cancel()
		<-resizeDone
	}()
}

func (c *Console) Close() {
	if c.closed {
		return
	}
	c.Pause()
	if c.secret != nil {
		c.secret.discard()
		c.secret = nil
	}
	c.resetSecretPaste()
	c.resetPaste()
	for i := range c.heldInputs {
		c.heldInputs[i].Release()
	}
	c.heldInputs = nil
	c.closed = true
}

func (c *Console) resetPaste() {
	secretmem.Wipe(c.pasteBuf[:cap(c.pasteBuf)])
	c.pasteBuf = nil
	c.pasteActive = false
}

// Release permanently retires the console for process exit. It runs the
// normal Close (stop input, restore cursor and paste modes, leave the
// retained transcript in scrollback) and then drops every further write,
// so settlement after terminal release stays silent. Unlike Pause, a
// released console never resumes; Suspend keeps using Pause/Resume.
// Release is idempotent with Close and the Run cleanup defers.
func (c *Console) Release() {
	c.Close()
	c.released = true
}

func (c *Console) mode(s string) {
	if c.released {
		return
	}
	if err := WriteBounded(c.Out, []byte(s)); c.err == nil {
		c.err = err
	}
}

func (c *Console) emit(f Frame) error {
	if c.released {
		return nil
	}
	if c.err == nil {
		c.err = c.writer.Emit(f)
		if c.err == nil {
			c.transcriptSpacing.observe(f.Append)
		}
	}
	return c.err
}

// Write routes transcript, command, and status output through the same owner as
// the editor. RawOutput performs newline conversion before this boundary.
func (c *Console) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	text := string(p)
	block := DocumentBlock{Kind: DocumentRaw, Text: text}
	if strings.Trim(text, "\r\n") == "" && strings.ContainsAny(text, "\r\n") {
		block = DocumentBlock{Kind: DocumentGap}
	}
	if err := c.emitDocumentBlock(block, text); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *Console) emitDocumentBlock(block DocumentBlock, text string) error {
	start, wasGapPending, wasStatusPending := len(c.documentBlocks), c.documentGapPending, c.documentStatusPending
	prefix := c.recordDocumentBlock(block)
	if err := c.emitComposed(prefix + text); err != nil {
		c.documentBlocks = c.documentBlocks[:start]
		c.documentGapPending, c.documentStatusPending = wasGapPending, wasStatusPending
		return err
	}
	return nil
}

// AppendTranscriptBlock adds one semantic display occurrence and emits its
// current layout. Resize rebuilds use the retained source and latest geometry.
// A status block replaces the previous status when it is still the last
// block, like Pi's showStatus reusing the trailing status component.
func (c *Console) AppendTranscriptBlock(block DocumentBlock) error {
	if block.Kind == DocumentStatus && len(c.documentBlocks) > 0 && c.documentBlocks[len(c.documentBlocks)-1].Kind == DocumentStatus {
		c.documentBlocks[len(c.documentBlocks)-1] = block
		c.fullDocumentRedraw = true
		return c.emitComposed("")
	}
	rows := FormatDocumentBlock(block, c.currentWidth(), c.presentation)
	return c.emitDocumentBlock(block, rowsAppend(rows))
}

// FinishTranscriptGroup records the blank separator after a compact tool batch.
func (c *Console) FinishTranscriptGroup() error {
	return c.AppendTranscriptBlock(DocumentBlock{Kind: DocumentGap})
}

// recordDocumentBlock appends a block to the retained document and returns the
// text that must precede its rows on screen. Two blocks open a blank row
// before what follows them: a tool row, before the next block of another kind,
// and a command's reply such as /fast or /ac output, before the next content
// block, so a reply streaming after a status line never sticks to it. Raw
// output stays tight with itself and with boundaries and notices, so the
// banner and startup diagnostics keep their layout.
func (c *Console) recordDocumentBlock(block DocumentBlock) string {
	prefix := ""
	toolRow := block.Kind == DocumentTool
	if !toolRow && block.Kind != DocumentGap && c.documentGapPending {
		c.documentBlocks = append(c.documentBlocks, DocumentBlock{Kind: DocumentGap})
		c.documentGapPending = false
		prefix = "\r\n"
	}
	if isContentBlock(block.Kind) && c.documentStatusPending {
		if prefix == "" {
			c.documentBlocks = append(c.documentBlocks, DocumentBlock{Kind: DocumentGap})
			prefix = "\r\n"
		}
		c.documentStatusPending = false
	}
	c.documentBlocks = append(c.documentBlocks, block)
	switch {
	case toolRow:
		c.documentGapPending = true
	case isStatusBlock(block):
		c.documentStatusPending = true
	case block.Kind == DocumentGap || block.Kind == DocumentBoundary:
		c.documentGapPending, c.documentStatusPending = false, false
	}
	return prefix
}

// isStatusBlock reports whether a block is a command's one-line or multi-line
// reply, written as raw text or as a status message. Startup banners and
// diagnostics are raw text too and follow the same rule.
func isStatusBlock(block DocumentBlock) bool {
	return (block.Kind == DocumentRaw || block.Kind == DocumentStatus) && strings.TrimSpace(block.Text) != ""
}

// isContentBlock reports whether a block is conversation content: a message,
// reasoning, a shell block, or a tool row. Only these open a blank row after a
// command's reply.
func isContentBlock(kind DocumentKind) bool {
	switch kind {
	case DocumentUser, DocumentAssistant, DocumentThinking, DocumentTool, DocumentShell:
		return true
	}
	return false
}

func rowsAppend(rows []string) string {
	if len(rows) == 0 {
		return ""
	}
	if len(rows) == 1 {
		return rows[0] + "\r\n"
	}
	size := 0
	for _, row := range rows {
		size += len(row) + len("\r\n")
	}
	var b strings.Builder
	b.Grow(size)
	for _, row := range rows {
		b.WriteString(row)
		b.WriteString("\r\n")
	}
	return b.String()
}

// AppendDocumentBlock is the structured counterpart to Write for callers that
// own a RawOutput wrapper.
func (w RawOutput) AppendDocumentBlock(block DocumentBlock) error {
	if sink, ok := w.W.(interface{ AppendTranscriptBlock(DocumentBlock) error }); ok {
		return sink.AppendTranscriptBlock(block)
	}
	rows := FormatDocumentBlock(block, w.StatusWidth(), PresentationSnapshot{NoColor: true})
	_, err := io.WriteString(w, rowsAppend(rows))
	return err
}

// StreamWrite keeps the final incomplete assistant line in the active tail.
// Semantic Markdown streams retain their complete display source for resize reflow.
func (c *Console) StreamWrite(p []byte) (int, error) {
	text := Sanitize(string(p))
	text = strings.ReplaceAll(text, "\r\n", "\n")
	width := c.currentWidth()
	var stable strings.Builder
	commitLine := func() {
		if len(c.streamFragment) > 0 {
			stable.WriteString("  ")
			stable.Write(c.streamFragment)
		}
		stable.WriteString("\r\n")
		c.streamFragment = c.streamFragment[:0]
	}
	for len(text) > 0 {
		if newline := strings.IndexByte(text, '\n'); newline >= 0 {
			c.streamFragment = append(c.streamFragment, text[:newline]...)
			text = text[newline+1:]
			commitLine()
		} else {
			c.streamFragment = append(c.streamFragment, text...)
			text = ""
		}
		for len(c.streamFragment) > maxActiveFragmentBytes {
			end := streamPrefixLen(c.streamFragment, width)
			if end <= 0 || end > len(c.streamFragment) {
				end = len(c.streamFragment)
			}
			stable.WriteString("  ")
			stable.Write(c.streamFragment[:end])
			stable.WriteString("\r\n")
			c.streamFragment = c.streamFragment[end:]
		}
	}
	var err error
	if stable.Len() > 0 {
		err = c.emitComposed(stable.String())
	} else {
		c.Draw()
		err = c.err
	}
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *Console) currentWidth() int {
	width, _ := c.size()
	return width
}

func streamPrefixLen(fragment []byte, width int) int {
	limit, indent := max(1, width-1), CellWidth(MessageIndent)
	cells, end, state := indent, 0, -1
	for end < len(fragment) {
		cluster, _, clusterWidth, nextState := uniseg.FirstGraphemeCluster(fragment[end:], state)
		clusterWidth = secretGraphemeWidth(cluster, clusterWidth)
		if len(cluster) == 1 && cluster[0] == '\t' {
			clusterWidth = 8 - cells%8
		}
		if cells > indent && cells+clusterWidth > limit {
			break
		}
		cells += clusterWidth
		end += len(cluster)
		state = nextState
	}
	return end
}

func (c *Console) Err() error { return c.err }

// SetPresentation installs an application-computed snapshot. Draw never reads
// session files, credentials, or provider state.
func (c *Console) GetPresentation() PresentationSnapshot { return c.presentation }

func (c *Console) SetDeferDraw(deferDraw bool) { c.deferDraw = deferDraw }

func (c *Console) SetTerminalColorSchemeNotifications(enabled bool) {
	if c.themeNotifications == enabled {
		return
	}
	c.themeNotifications = enabled
	if c.stop != nil {
		if enabled {
			c.mode("\x1b[?2031h")
		} else {
			c.mode("\x1b[?2031l")
		}
	}
}

func (c *Console) QueryTerminalColors() error {
	if c.released {
		return nil
	}
	return WriteBounded(c.Out, pitheme.ColorQuery())
}

// HoldInput transfers ownership of input to the console-owned queue. The
// caller must not release or reuse the input after this call.
func (c *Console) HoldInput(input Input) { c.heldInputs = append(c.heldInputs, input) }

// TakeHeldInputs transfers ownership of every held input to the caller.
func (c *Console) TakeHeldInputs() []Input {
	inputs := append([]Input(nil), c.heldInputs...)
	c.heldInputs = nil
	return inputs
}

// SetThroughput schedules a footer update without rebuilding the active
// Markdown and thinking tails on each live speed sample.
func (c *Console) SetThroughput(label string) {
	if c.presentation.Throughput != label {
		c.presentation.Throughput = label
		c.dirty = true
	}
}

func (c *Console) SetPresentation(snapshot PresentationSnapshot) {
	snapshot.Display = snapshot.Display.normalized()
	c.presentation = snapshot
	if c.markdownStream != nil {
		c.markdownStream.noColor = snapshot.NoColor
		c.markdownStream.SetTheme(snapshot.Theme)
		c.markdownStream.SetDisplay(snapshot.Display)
		c.refreshAssistantPreview(c.size())
	}
	if c.thinkingStream != nil {
		c.thinkingStream.noColor = snapshot.NoColor
		c.thinkingStream.SetTheme(snapshot.Theme)
		c.thinkingStream.SetDisplay(snapshot.Display)
		c.refreshThinkingPreview(c.size())
	}
	if len(c.completionItems) > 0 {
		c.renderCompletionRows()
	}
}

// PickerSize returns the width and row budget available to the picker list.
// The budget matches the region that the picker replaces.
func (c *Console) PickerSize() (width, rows int) {
	width, height := c.size()
	return width, EditorComponentRowBudget(height)
}

// pickerRegion is the application-owned picker that replaces the editor
// region, matching Pi's showSelector behavior.
type pickerRegion struct {
	rows  []string
	mode  PickerMode
	drawn bool
}

// PickerFrameCurrent reports whether the installed picker was drawn at its
// intended size and the terminal has not since resized. A resize can prepare
// new rows before the draw, or a status update can redraw old rows first.
func (c *Console) PickerFrameCurrent(width, budget int) bool {
	if c.picker == nil || !c.picker.drawn || c.err != nil {
		return false
	}
	if c.lastW != width || max(1, EditorComponentRowBudget(c.lastH)) != budget {
		return false
	}
	currentWidth, currentHeight := c.size()
	return currentWidth == c.lastW && currentHeight == c.lastH
}

// SetPicker installs the app-owned picker in place of the editor region.
// The picker owns its borders and any search or masked input row.
func (c *Console) SetPicker(rows []string, mode PickerMode) {
	if len(rows) == 0 {
		c.picker = nil
		return
	}
	c.picker = &pickerRegion{rows: append([]string(nil), rows...), mode: mode}
	c.clearCompletion(false)
}

// SetPickerRows installs the searchable picker that owns a query row.
func (c *Console) SetPickerRows(rows []string) { c.SetPicker(rows, PickerSearch) }

// SetPickerChoiceRows installs a choice picker without a query.
func (c *Console) SetPickerChoiceRows(rows []string) { c.SetPicker(rows, PickerChoice) }

func (c *Console) ClearPickerRows() {
	c.picker = nil
}

// SetCompletionCatalog recomputes matches for a draft that survived reload.
// Unlike a draft restore, a catalog change must respect an earlier Escape.
func (c *Console) SetCompletionCatalog(skills []string, descriptions map[string]string) {
	c.Skills = skills
	c.CompletionDescriptions = descriptions
	c.refreshCompletion()
}

// RefreshCompletion recomputes suggestions after an application-owned draft restore.
func (c *Console) RefreshCompletion() {
	c.completionDismissed = false
	c.refreshCompletion()
}

func inputFromDecoded(d Decoded) Input {
	switch {
	case d.Reply:
		return Input{Reply: d.Key, owned: true}
	case d.PasteStart:
		return Input{Paste: true, PasteStart: true, owned: true}
	case d.PasteEnd:
		return Input{Paste: true, PasteEnd: true, Rejected: d.Rejected, owned: true}
	case d.Paste:
		return Input{Key: d.Key, Paste: true, owned: true}
	default:
		return Input{Key: d.Key, FollowUp: d.FollowUp, owned: true}
	}
}

// sendDecodedInputs consumes one decoded batch. A successful send transfers
// the payload to the receiver. An aborted send wipes the unsent payloads.
func sendDecodedInputs(ctx context.Context, out chan<- Input, units []Decoded) bool {
	for i := range units {
		input := inputFromDecoded(units[i])
		select {
		case out <- input:
			// Ownership moved to the receiver.
		case <-ctx.Done():
			input.Release()
			for _, unsent := range units[i+1:] {
				secretmem.Wipe(unsent.Key[:cap(unsent.Key)])
			}
			return false
		}
	}
	return true
}

func readInputs(ctx context.Context, in *os.File, out chan<- Input, dec *Decoder) {
	send := func(input Input) bool {
		select {
		case out <- input:
			return true
		case <-ctx.Done():
			return false
		}
	}
	buf := make([]byte, 4096)
	defer func() {
		secretmem.Wipe(buf)
		dec.reset()
	}()
	for ctx.Err() == nil {
		ready, err := waitInputReady(in, 20)
		if err != nil {
			send(Input{Err: err})
			return
		}
		if !ready {
			// Timeout tick: flush incomplete Escape prefix (50ms rule).
			if !sendDecodedInputs(ctx, out, dec.Feed(nil)) {
				return
			}
			continue
		}
		n, err := in.Read(buf)
		if err != nil {
			send(Input{Err: err})
			return
		}
		if n == 0 {
			send(Input{Err: io.EOF})
			return
		}
		units := dec.Feed(buf[:n])
		secretmem.Wipe(buf)
		if !sendDecodedInputs(ctx, out, units) {
			return
		}
	}
}

// Handle returns submitted prompt, quit, or cancellation.
// State first, draw only when visible state changes (P2 flashing fix).
// Busy input remains editable; Enter submits text for steering. Esc/Ctrl+C cancel.
func (c *Console) Handle(input Input, busy bool) (text string, submitted, quit, cancel bool) {
	if input.Err != nil {
		return "", false, true, busy
	}
	if input.Resize {
		c.RequestResizeDraw()
		return "", false, false, false
	}
	if len(input.Reply) > 0 {
		return "", false, false, false
	}
	// Bracketed paste transaction: buffer separately, single insert+draw on end marker.
	// Bracketed paste transaction: buffer separately, single insert+draw on end marker.
	// A paste is a whole edit and never submits, so it applies during a run too.
	if input.PasteStart {
		c.resetPaste()
		c.pasteActive = true
		return "", false, false, false
	}
	if c.pasteActive && (input.Paste || input.PasteEnd) {
		if len(input.Key) > 0 {
			c.pasteBuf = appendOwnedBytes(c.pasteBuf, input.Key)
		}
		if input.PasteEnd {
			c.pasteActive = false
			if input.Rejected || len(c.pasteBuf)+len(c.Editor.Text()) > editorBudget {
				c.resetPaste()
				if !busy {
					_, _ = c.Write([]byte(chromeText(c.presentation.Language, "editor.paste-too-large") + "\r\n"))
					c.Draw()
				}
				return "", false, false, false
			}
			content := c.pasteBuf
			text := string(content)
			c.resetPaste()
			c.inputLimitShown = false
			prev := c.Editor.Text()
			if text != "" {
				c.Editor.Insert(Sanitize(text))
			}
			if c.Editor.Text() != prev {
				c.completionDismissed = false
				c.refreshCompletion()
				c.drawIfChanged(false)
			}
		}
		return "", false, false, false
	}
	if input.FollowUp {
		if busy {
			c.inputLimitShown = false
			text := c.Editor.Submit()
			c.clearCompletion(false)
			c.Draw()
			return text, true, false, false
		}
		input.Key = []byte{'\r'}
	}
	// While a run is active the editor stays usable, like Pi's editor during
	// streaming. Only the cancel keys are intercepted; every other key follows
	// the normal editing path, and Enter returns the text so the application
	// can queue it as a steering or follow-up message.
	if busy && len(input.Key) == 1 && (input.Key[0] == 3 || input.Key[0] == 27) {
		return "", false, false, true
	}
	if len(input.Key) == 1 {
		switch input.Key[0] {
		case 3: // Ctrl+C idle: clear draft first, exit when empty.
			if c.Editor.Text() == "" && len(c.completionItems) == 0 {
				return "", false, true, false
			}
			c.Editor.Clear()
			c.inputLimitShown = false
			c.completionDismissed = false
			c.refreshCompletion()
			c.drawIfChanged(false)
			return "", false, false, false
		case 4: // Ctrl+D: delete at cursor when nonempty, exit when empty.
			if c.Editor.Text() == "" {
				return "", false, true, false
			}
			c.Editor.Delete()
			c.drawIfChanged(false)
			return "", false, false, false
		case 27: // Escape dismisses completion before it reaches the editor.
			c.resetPaste()
			if len(c.completionItems) > 0 {
				c.clearCompletion(true)
				c.Draw()
			}
			return "", false, false, false
		case '\r': // Enter accepts an active completion, then classifies/submits.
			if len(c.completionItems) > 0 {
				c.applyCompletion()
			}
			c.inputLimitShown = false
			text := c.Editor.Submit()
			c.clearCompletion(false)
			c.Draw()
			return text, true, false, false
		}
	}
	// Tab: complete slash-command/skill names (P2-022). No overlay, no exec.
	if len(input.Key) == 1 && input.Key[0] == 9 {
		c.complete()
		return "", false, false, false
	}
	// Completion navigation precedes editor visual-row navigation.
	s := string(input.Key)
	if len(c.completionItems) > 0 && (s == "\x1b[A" || s == "\x1bOA" || s == "\x1b[B" || s == "\x1bOB") {
		delta := -1
		if s == "\x1b[B" || s == "\x1bOB" {
			delta = 1
		}
		c.moveCompletion(delta)
		c.Draw()
		return "", false, false, false
	}
	// Up/Down move through visual rows. Pi does not bind prompt history to
	// these keys; Ctrl+P is handled by the app as model cycling.
	switch s {
	case "\x1b[A", "\x1bOA", "\x1b[B", "\x1bOB":
		w, _ := c.size()
		_, draftWidth := c.presentation.Display.editorGeometry(w)
		if s == "\x1b[A" || s == "\x1bOA" {
			c.Editor.MoveUp(draftWidth)
		} else {
			c.Editor.MoveDown(draftWidth)
		}
		c.drawIfChanged(false)
		return "", false, false, false
	}
	prevDraft, prevPos := c.Editor.Text(), c.Editor.Pos()
	c.Editor.rejectedInsert = false
	c.Editor.HandleKey(input.Key, false)
	if c.Editor.rejectedInsert {
		c.inputLimit()
	}
	if c.Editor.Text() != prevDraft {
		c.inputLimitShown = false
	}
	if c.Editor.Text() != prevDraft || c.Editor.Pos() != prevPos {
		if c.Editor.Text() != prevDraft {
			c.completionDismissed = false
		}
		c.refreshCompletion()
		c.drawIfChanged(false)
	}
	return "", false, false, false
}

// complete accepts the selected slash-command or skill suggestion in place.
func (c *Console) complete() {
	if len(c.completionItems) == 0 {
		c.completionDismissed = false
		c.refreshCompletion()
	}
	if c.applyCompletion() {
		c.Draw()
	}
}

func (c *Console) hasCompletion() bool { return len(c.completionItems) > 0 }

func (c *Console) refreshCompletion() {
	if c.Commands == nil {
		c.Commands = CommandNames()
	}
	if c.completionDismissed || c.picker != nil {
		c.clearCompletion(false)
		return
	}
	previous := ""
	if c.completionSelected >= 0 && c.completionSelected < len(c.completionItems) {
		previous = c.completionItems[c.completionSelected]
	}
	items, _ := Complete(c.Editor.Text(), c.Editor.Pos(), c.Commands, c.Skills)
	clear(c.completionItems)
	c.completionItems = append(c.completionItems[:0], items...)
	if len(items) == 0 {
		c.completionSelected = 0
		c.completionRows = nil
		return
	}
	c.completionSelected = 0
	for i, item := range items {
		if item == previous {
			c.completionSelected = i
			break
		}
	}
	c.renderCompletionRows()
}

func (c *Console) renderCompletionRows() {
	visible := c.presentation.Display.normalized().AutocompleteMaxVisible
	c.completionRows = c.completionRows[:0]
	start := max(0, min(c.completionSelected-visible/2, len(c.completionItems)-visible))
	end := min(len(c.completionItems), start+visible)
	for i := start; i < end; i++ {
		selected := i == c.completionSelected
		marker, token := "  ", TokenMuted
		if selected {
			// Pi's completion list is a SelectList, so the selected row uses
			// the same pointer as the model picker.
			marker, token = "→ ", TokenAccent
		}
		item := c.completionItems[i]
		spans := []StyledSpan{{Text: marker, Token: token}, {Text: item, Token: token}}
		if description := c.CompletionDescriptions[item]; description != "" {
			spans = append(spans, StyledSpan{Text: "  " + description, Token: TokenMuted})
		}
		row := StyledRow{Spans: spans}
		if selected {
			row.Surface = TokenSelectedBg
		}
		c.completionRows = append(c.completionRows, FormatStyledRow(row, c.currentWidth(), c.presentation.NoColor, c.presentation.Theme))
	}
}

func (c *Console) moveCompletion(delta int) {
	if len(c.completionItems) == 0 {
		return
	}
	c.completionSelected = (c.completionSelected + delta + len(c.completionItems)) % len(c.completionItems)
	c.renderCompletionRows()
}

func (c *Console) applyCompletion() bool {
	if !c.hasCompletion() {
		return false
	}
	item := c.completionItems[c.completionSelected]
	if !c.Editor.ReplaceCurrentToken(item) {
		c.inputLimit()
		return false
	}
	c.inputLimitShown = false
	c.clearCompletion(true)
	return true
}

func (c *Console) clearCompletion(dismiss bool) {
	clear(c.completionItems)
	clear(c.completionRows)
	c.completionItems, c.completionRows = nil, nil
	c.completionSelected = 0
	if dismiss {
		c.completionDismissed = true
	}
}

// recallLimit surfaces a skipped oversized recall entry once (F11).
func (c *Console) recallLimit() {
	if !c.Editor.rejectedRecall {
		return
	}
	c.Editor.rejectedRecall = false
	c.inputLimit()
}

func (c *Console) inputLimit() {
	if c.inputLimitShown {
		return
	}
	c.inputLimitShown = true
	_, _ = c.Write([]byte(chromeText(c.presentation.Language, "editor.input-too-large") + "\r\n"))
	c.Draw()
}

// RequestFullRedraw rebuilds the retained document even when the geometry is
// unchanged. Explicit UI repaints use this; resize notifications use
// RequestResizeDraw.
func (c *Console) RequestFullRedraw() {
	c.fullDocumentRedraw = true
	c.dirty = true
}

// RequestResizeDraw schedules a draw and requests a document rebuild only when
// previously emitted geometry changed. It preserves any pending rebuild;
// same-size notifications alone do not erase native scrollback.
func (c *Console) RequestResizeDraw() {
	width, height := c.size()
	if c.lastW > 0 && (c.lastW != width || c.lastH != height) {
		c.fullDocumentRedraw = true
	}
	c.dirty = true
}

// drawIfChanged draws only when visible state changes.
func (c *Console) drawIfChanged(force bool) {
	editor := c.activeEditor()
	draft, pos := string(editor.DisplayBuffer()), editor.DisplayPos()
	w, h := c.size()
	if !force && draft == c.lastDraft && pos == c.lastCursor && w == c.lastW && h == c.lastH {
		return
	}
	if !force && time.Since(c.lastDraw) < time.Second/maxFPS {
		c.dirty = true
		return
	}
	c.Draw()
}

func (c *Console) StatusWidth() int {
	width, _ := c.size()
	return width
}

func (c *Console) size() (int, int) {
	if c.released {
		// Settlement can still format transcript entries, but no longer
		// owns the terminal descriptor. Use the last drawn dimensions.
		if c.lastW > 0 && c.lastH > 0 {
			return c.lastW, c.lastH
		}
		return 80, 24
	}
	if c.SizeFunc != nil {
		width, height := c.SizeFunc()
		return max(1, width), max(1, height)
	}
	fd := c.In.Fd()
	if runtime.GOOS == "windows" {
		// GetConsoleScreenBufferInfo reports ConPTY's resized viewport from
		// the output handle; the input handle can retain the old dimensions.
		if output, ok := c.Out.(*os.File); ok {
			fd = output.Fd()
		}
	}
	width, height, err := term.GetSize(int(fd))
	if err != nil || width <= 0 {
		width = 80
	}
	if err != nil || height <= 0 {
		height = 24
	}
	return width, height
}

func (c *Console) NeedsDraw() bool { return c.dirty }

// FrameStats reports the writer's cumulative frame and write counters.
func (c *Console) FrameStats() (writes, frames, bytes, unchanged int) {
	if c.writer == nil {
		return 0, 0, 0, 0
	}
	return c.writer.Stats()
}

func (c *Console) Flush() {
	if c.dirty {
		c.Draw()
	}
}

// SetSteeringRows shows the queued steering messages above the editor, like
// Pi's pendingMessages container: one leading blank row, then one dim row per
// queued message. An empty slice clears the block. Unchanged rows keep the
// current frame: a redraw would rebuild the whole tail for nothing.
func (c *Console) SetSteeringRows(texts []string) {
	if slices.Equal(c.steeringTexts, texts) {
		return
	}
	c.steeringTexts = append(c.steeringTexts[:0], texts...)
	c.Draw()
}

// SetFollowUpRows shows queued messages that wait for the current run to end.
func (c *Console) SetFollowUpRows(texts []string) {
	if slices.Equal(c.followUpTexts, texts) {
		return
	}
	c.followUpTexts = append(c.followUpTexts[:0], texts...)
	c.Draw()
}

func (c *Console) renderSteeringRows(width int) {
	if len(c.steeringTexts)+len(c.followUpTexts) == 0 {
		c.steeringRows = nil
		return
	}
	width = max(1, width-1)
	rows := make([]string, 0, len(c.steeringTexts)+len(c.followUpTexts)+2)
	rows = append(rows, "")
	appendRow := func(label, text string) {
		row := StyledRow{Spans: []StyledSpan{{Text: label, Token: TokenMuted}, {Text: TruncateToWidth(Sanitize(text), max(1, width-CellWidth(label))), Token: TokenMuted}}}
		rows = append(rows, FormatStyledRow(row, width, c.presentation.NoColor, c.presentation.Theme))
	}
	for _, text := range c.steeringTexts {
		appendRow("Steering: ", text)
	}
	for _, text := range c.followUpTexts {
		appendRow("Follow-up: ", text)
	}
	// Pi's pending area names the action that takes the queued messages back
	// to the editor. psi has no keybinding layer, so the command stands in
	// for Pi's dequeue key.
	hint := StyledRow{Spans: []StyledSpan{{Text: "↳ /dequeue to edit all queued messages", Token: TokenMuted}}}
	rows = append(rows, FormatStyledRow(hint, width, c.presentation.NoColor, c.presentation.Theme))
	c.steeringRows = rows
}

// SetLoopStatus shows the active loop state above the editor.
func (c *Console) SetLoopStatus(text string) {
	c.loopText = text
	c.Draw()
}

func (c *Console) renderLoopRows(width int) {
	if strings.TrimSpace(c.loopText) == "" {
		c.loopRows = nil
		return
	}
	width = max(1, width-1)
	row := StyledRow{Spans: []StyledSpan{{Text: TruncateToWidth(SanitizeStatusRow(c.loopText), width), Token: TokenAccent}}}
	c.loopRows = []string{FormatStyledRow(row, width, c.presentation.NoColor, c.presentation.Theme)}
}

// exitHintFits reports whether the stored hint can occupy one complete row
// above the editor. Both the renderer and SetExitHint use this check, so a
// caller never arms a confirmation that the frame cannot show.
func (c *Console) exitHintFits(width, height int) bool {
	return c.exitHint != "" && c.picker == nil && c.secret == nil &&
		CellWidth(c.exitHint) <= width-1 &&
		len(c.completionRows) < EditorComponentRowBudget(height)
}

func (c *Console) renderExitHintRows(width, height int) []string {
	if !c.exitHintFits(width, height) {
		return nil
	}
	row := StyledRow{Spans: []StyledSpan{{Text: c.exitHint, Token: TokenMuted}}}
	return []string{FormatStyledRow(row, width, c.presentation.NoColor, c.presentation.Theme)}
}

// SetExitHint shows one confirmation row above the editor. It reports whether
// this call emitted a complete frame that contains the full hint. A hint that
// cannot be drawn is discarded, so a later resize cannot reveal a confirmation
// that was never armed.
func (c *Console) SetExitHint(text string) bool {
	if c.closed || c.released {
		return false
	}
	c.exitHint = strings.TrimSpace(SanitizeStatusRow(text))
	c.Draw()
	if c.exitHint == "" {
		return false
	}
	// Use the geometry of the emitted frame; a separate size query can
	// disagree with the draw when the terminal is resizing.
	shown := c.err == nil && !c.deferDraw && c.frameDepth == 0 && c.exitHintFits(c.lastW, c.lastH)
	if !shown {
		c.exitHint = ""
		c.dirty = true
	}
	return shown
}

// Status is the activity shown in Pi's editor top border. It remains owned by
// the composed tail until the application clears or replaces it.
// Status(text string) sets the transient activity shown in the editor's top
// border.
func (c *Console) Status(text string) {
	c.activity = SanitizeStatusRow(text)
	c.Draw()
}

// SetThinking updates the faint activity row for the next composed frame.
func (c *Console) SetThinking(active bool) {
	if c.thinking != active {
		c.thinking = active
		c.dirty = true
	}
}

// SetToolRow installs the active tool row above the editor, like Pi's
// tool-execution component. The row stays in the owned tail until the call
// settles. It keeps the shared message margin and stays on one physical line
// at the emission width.
func (c *Console) SetToolRow(text string) {
	c.SetToolRowNoDraw(text)
	c.Draw()
}

// SetToolRowNoDraw updates the owned row for a frame assembled by the caller.
func (c *Console) SetToolRowNoDraw(text string) {
	row := SanitizeStatusRow(text)
	if !strings.HasPrefix(row, MessageIndent) {
		row = MessageIndent + row
	}
	c.toolRow = TruncateToWidth(row, max(1, c.currentWidth()-1))
	c.toolCard = nil
}

// ConsoleToolCard is the structured pending card for the newest active web
// call. It is formatted at the emission width, so a resize reflows it from the
// bounded source data instead of a preformatted string.
type ConsoleToolCard struct {
	Name     string
	State    string
	Web      event.WebDisplay
	Progress *event.WebProgress
}

// SetToolCard installs the pending web card above the editor and replaces any
// one-row tool status. The card stays in the owned tail until the call settles.
func (c *Console) SetToolCard(card ConsoleToolCard) {
	c.SetToolCardNoDraw(card)
	c.Draw()
}

// SetToolCardNoDraw installs the card for a frame assembled by the caller.
func (c *Console) SetToolCardNoDraw(card ConsoleToolCard) {
	card.Name = SanitizeStatusRow(card.Name)
	c.toolCard = &card
	c.toolRow = ""
}

// ClearToolRow removes the active tool row and any pending card. The next
// frame drops them, so the settled block and the removal share one frame and
// no duplicate running row stays visible.
func (c *Console) ClearToolRow() {
	c.toolRow = ""
	c.toolCard = nil
}

// SetShellPreview installs the active direct-shell rows. The state is separate
// from the model tool row so a running shell never impersonates a tool call.
func (c *Console) SetShellPreview(rows []string) {
	c.shellRows = append(c.shellRows[:0], rows...)
	c.dirty = true
}

// ClearShellPreview removes the live shell rows before the settled block is
// appended, so one frame cannot show the output twice.
func (c *Console) ClearShellPreview() {
	if c.shellRows != nil {
		c.shellRows = nil
		c.dirty = true
	}
}

func (c *Console) Draw() {
	c.dirty = false
	_ = c.emitComposed("")
}

// MarkdownWrite streams assistant source through the bounded shared Markdown
// renderer. Stable rows append to native scrollback; only its active block is
// retained in the composed tail.
func (c *Console) MarkdownWrite(p []byte) (int, error) {
	// One live stream at a time: a text run ends the reasoning run.
	if err := c.CloseThinking(); err != nil {
		return 0, err
	}
	width, height := c.size()
	if c.markdownStream == nil {
		c.markdownStream = NewMarkdownStream(width, c.presentation.NoColor)
		c.markdownStream.SetTheme(c.presentation.Theme)
		c.markdownStream.SetDisplay(c.presentation.Display)
	}
	if !c.streamDocumentLive {
		c.streamHeldGap, c.streamHeldStatus = c.documentGapPending, c.documentStatusPending
		c.streamGapText = c.recordDocumentBlock(DocumentBlock{Kind: DocumentAssistant, Streaming: true})
		c.streamDocumentIndex = len(c.documentBlocks) - 1
		c.streamDocumentLive = true
	}
	stable := c.markdownStream.feedStableBytes(p)
	c.documentBlocks[c.streamDocumentIndex].Text = c.markdownStream.CommittedSource()
	c.refreshAssistantPreview(width, height)
	// The blank row belongs to the visible text: whitespace-only rows keep
	// holding it, and a reply that never shows text opens no gap.
	appendText := rowsAppend(stable)
	if c.streamGapText != "" {
		for _, row := range stable {
			if strings.TrimSpace(Sanitize(row)) != "" {
				appendText = c.streamGapText + appendText
				c.streamGapText = ""
				break
			}
		}
	}
	if err := c.emitComposed(appendText); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *Console) refreshAssistantPreview(width, height int) {
	if c.markdownStream.width != width {
		c.markdownStream.SetWidth(width)
	}
	c.streamRows = c.markdownStream.previewWindow(height)
}

func (c *Console) refreshThinkingPreview(width, height int) {
	if c.thinkingStream.width != width {
		c.thinkingStream.SetWidth(width)
	}
	if c.presentation.Display.HideThinking || !c.thinkingLive {
		c.thinkingRows = nil
		return
	}
	c.thinkingRows = c.thinkingStream.previewWindow(height)
}

// ThinkingWrite streams reasoning source into the transcript. The source is
// always retained in the document ledger so the visibility toggle can reveal
// it later; hidden runs show only Pi's collapsed label.
func (c *Console) ThinkingWrite(p []byte) (int, error) {
	if len(p) == 0 {
		return len(p), nil
	}
	if c.err != nil {
		return 0, c.err
	}
	if c.thinkingStream == nil {
		c.thinkingStream = NewMarkdownStream(c.currentWidth(), c.presentation.NoColor)
		c.thinkingStream.SetTheme(c.presentation.Theme)
		c.thinkingStream.SetDisplay(c.presentation.Display)
		c.thinkingStream.SetStyle(thinkingStyle())
	}
	// The stream's sanitizer retains incomplete UTF-8 and control sequences.
	stable := c.thinkingStream.feedStableBytes(p)
	appendText := ""
	if !c.thinkingLive {
		// Whitespace-only reasoning never becomes a visible block, but it stays
		// in the stream so the words around it keep their spacing.
		if strings.TrimSpace(c.thinkingStream.Source()) == "" {
			return len(p), nil
		}
		// Only visible, sanitized reasoning ends the text run. Invisible
		// deltas must not insert a message gap into an unfinished answer.
		if err := c.CloseMarkdown(); err != nil {
			return 0, err
		}
		streamPrefix := c.recordDocumentBlock(DocumentBlock{Kind: DocumentThinking, Streaming: true})
		c.thinkingBlockIndex = len(c.documentBlocks) - 1
		c.thinkingLive = true
		appendText = streamPrefix
	}
	c.documentBlocks[c.thinkingBlockIndex].Text = c.thinkingStream.Source()
	if c.presentation.Display.HideThinking {
		c.thinkingRows = nil
		if !c.thinkingLabelShown {
			c.thinkingLabelShown = true
			appendText += rowsAppend(formatThinkingLabel(c.currentWidth(), c.presentation.NoColor, c.presentation.Display, c.presentation.Language, c.presentation.Theme))
		}
	} else {
		c.refreshThinkingPreview(c.size())
		appendText += rowsAppend(stable)
	}
	if err := c.emitComposed(appendText); err != nil {
		return 0, err
	}
	return len(p), nil
}

// CloseThinking settles the live reasoning run and keeps its source in the
// ledger.
func (c *Console) CloseThinking() error {
	if c.thinkingStream == nil {
		return c.err
	}
	rows := c.thinkingStream.Finish()
	hadOutput := c.thinkingStream.HasOutput()
	if c.thinkingLive {
		block := &c.documentBlocks[c.thinkingBlockIndex]
		block.Text = c.thinkingStream.TakeFinishedSource()
		block.Streaming = false
		if !hadOutput {
			c.documentBlocks = append(c.documentBlocks[:c.thinkingBlockIndex], c.documentBlocks[c.thinkingBlockIndex+1:]...)
		}
	}
	c.thinkingStream = nil
	c.thinkingRows = nil
	c.thinkingLive = false
	c.thinkingLabelShown = false
	for _, row := range rows {
		hadOutput = hadOutput || strings.TrimSpace(Sanitize(row)) != ""
	}
	if !hadOutput || c.presentation.Display.HideThinking {
		return c.emitComposed("")
	}
	return c.emitComposed(rowsAppend(rows) + "\r\n")
}

// CloseMarkdown settles the current assistant message at a tool or run boundary.
func (c *Console) CloseMarkdown() error {
	if c.markdownStream == nil {
		return c.err
	}
	rows := c.markdownStream.Finish()
	hadOutput := c.markdownStream.HasOutput()
	if c.streamDocumentLive {
		block := &c.documentBlocks[c.streamDocumentIndex]
		block.Text = c.markdownStream.TakeFinishedSource()
		block.Streaming = false
		if !hadOutput {
			start := c.streamDocumentIndex
			if c.streamGapText != "" {
				// recordDocumentBlock inserted the held gap immediately before the reply.
				start--
			}
			c.documentBlocks = slices.Delete(c.documentBlocks, start, c.streamDocumentIndex+1)
		}
	}
	clear(c.streamRows)
	c.streamRows = nil
	c.streamDocumentLive = false
	for _, row := range rows {
		hadOutput = hadOutput || strings.TrimSpace(Sanitize(row)) != ""
	}
	if !hadOutput {
		// An empty reply consumed the pending blank row without showing it;
		// hand it back so the next block is spaced as if the reply never came.
		if c.streamGapText != "" {
			c.documentGapPending, c.documentStatusPending = c.streamHeldGap, c.streamHeldStatus
		}
		c.streamGapText = ""
		return c.emitComposed("")
	}
	gap := c.streamGapText
	c.streamGapText = ""
	return c.emitComposed(gap + rowsAppend(rows) + "\r\n")
}

// redrawDocument reflows live blocks without finishing them. The same stream
// state supplies the settled replacement and the separately composed preview.
func (c *Console) redrawDocument(width, height int) []string {
	return formatDocument(c.documentBlocks, width, c.presentation, func(index int) ([]string, bool) {
		switch {
		case c.streamGapText != "" && index == c.streamDocumentIndex-1:
			// A pending gap belongs to the preview until the reply settles.
			return nil, true
		case c.streamDocumentLive && index == c.streamDocumentIndex:
			rows := c.markdownStream.rebuildSettled(width)
			c.documentBlocks[index].Text = c.markdownStream.CommittedSource()
			c.refreshAssistantPreview(width, height)
			return rows, true
		case c.thinkingLive && index == c.thinkingBlockIndex:
			rows := c.thinkingStream.rebuildSettled(width)
			c.refreshThinkingPreview(width, height)
			if c.presentation.Display.HideThinking {
				return formatThinkingLabel(width, c.presentation.NoColor, c.presentation.Display, c.presentation.Language, c.presentation.Theme), true
			}
			return rows, true
		default:
			return nil, false
		}
	})
}

func (c *Console) documentRedrawn() {
	// The collapsed label is already in the new document.
	c.thinkingLabelShown = c.thinkingLive && c.presentation.Display.HideThinking
	c.fullDocumentRedraw = false
}

func (c *Console) BeginFrame() { c.frameDepth++ }

func (c *Console) batchedAppend() string {
	if c.firstFrameAppend != "" {
		return c.firstFrameAppend
	}
	return c.pendingAppend.String()
}

// EndFrame emits one combined append-and-tail update for the current batch.
func (c *Console) EndFrame() error {
	if c.frameDepth == 0 {
		return c.err
	}
	c.frameDepth--
	if c.frameDepth > 0 {
		return c.err
	}
	appendText := c.batchedAppend()
	c.firstFrameAppend = ""
	c.pendingAppend.Reset()
	if !c.dirty && appendText == "" {
		return c.err
	}
	c.dirty = false
	return c.emitComposed(appendText)
}

func (c *Console) emitComposed(appendText string) error {
	if c.released {
		return nil
	}
	width, height := c.size()
	if c.lastW > 0 && (c.lastW != width || c.lastH != height) {
		c.fullDocumentRedraw = true
	}
	if c.deferDraw {
		if !c.fullDocumentRedraw && appendText == "" {
			return c.err
		}
		c.lastDraw = time.Now()
		if c.fullDocumentRedraw {
			err := c.emit(Frame{FullRedraw: true, DocumentRows: c.redrawDocument(width, height),
				Width: width, Height: height})
			if err == nil {
				c.documentRedrawn()
				c.lastW, c.lastH = width, height
				c.appliedSize.setApplied(width, height)
			}
			return err
		}
		err := c.emit(Frame{Append: appendText})
		if err == nil {
			c.lastW, c.lastH = width, height
		}
		return err
	}
	if c.frameDepth > 0 {
		switch {
		case appendText == "":
		case c.pendingAppend.Len() > 0:
			c.pendingAppend.WriteString(appendText)
		case c.firstFrameAppend == "":
			c.firstFrameAppend = appendText
		default:
			c.pendingAppend.WriteString(c.firstFrameAppend)
			c.firstFrameAppend = ""
			c.pendingAppend.WriteString(appendText)
		}
		c.dirty = true
		return c.err
	}
	c.lastDraw = time.Now()
	c.renderSteeringRows(width)
	c.renderLoopRows(width)
	if c.lastW != width && len(c.completionItems) > 0 {
		c.renderCompletionRows()
	}
	fullRedraw := c.fullDocumentRedraw
	var documentRows []string
	if fullRedraw {
		appendText = ""
		documentRows = c.redrawDocument(width, height)
	} else {
		if c.markdownStream != nil && (c.markdownStream.width != width || c.lastH != height) {
			c.refreshAssistantPreview(width, height)
		}
		if c.thinkingStream != nil && (c.thinkingStream.width != width || c.lastH != height) {
			c.refreshThinkingPreview(width, height)
		}
	}
	var fragmentRows []string
	hasStream := false
	if c.markdownStream != nil && len(c.streamRows) > 0 {
		fragmentRows = c.streamRows
		if c.streamGapText != "" && len(fragmentRows) < height {
			fragmentRows = append([]string{""}, fragmentRows...)
		}
		hasStream = true
	}
	if len(c.loopRows) > 0 {
		fragmentRows = append(append([]string(nil), c.loopRows...), fragmentRows...)
	}
	if len(c.steeringRows) > 0 {
		fragmentRows = append(append([]string(nil), c.steeringRows...), fragmentRows...)
	}
	if len(c.thinkingRows) > 0 {
		if len(fragmentRows) == 0 {
			fragmentRows = slices.Clip(c.thinkingRows)
		} else {
			fragmentRows = append(append([]string(nil), c.thinkingRows...), fragmentRows...)
		}
	}
	if c.thinking {
		fragmentRows = append(append([]string(nil), fragmentRows...), formatThinkingRow(width, c.presentation.NoColor, c.presentation.Display, c.presentation.Language, c.presentation.Theme))
	}
	if c.toolCard != nil {
		card := c.toolCard
		rows := formatWebCardRows(card.Web.Call, card.Web.Result, card.Name, card.State, card.Progress, width,
			c.presentation.NoColor, c.presentation.Display, c.presentation.Language, c.presentation.Theme)
		fragmentRows = append(append([]string(nil), fragmentRows...), clipWebCardRows(rows, EditorComponentRowBudget(height)-len(c.completionRows))...)
	} else if c.toolRow != "" {
		fragmentRows = append(append([]string(nil), fragmentRows...), c.toolRow)
	}
	var view EditorView
	retainedView := false
	editor := c.activeEditor()
	buf, pos := editor.DisplayBuffer(), editor.DisplayPos()
	switch {
	case c.picker != nil:
		// A raw-fragment fallback must never replace the live shell rows; they
		// are the only visible progress while output is still arriving.
		if len(c.shellRows) > 0 {
			fragmentRows = append(append([]string(nil), fragmentRows...), c.shellRows...)
		}
		view = ComposeConsoleViewPicker(width, height, buf, pos, c.presentation, c.activity, fragmentRows, c.picker.rows, c.picker.mode)
	default:
		if !hasStream && len(c.streamFragment) > 0 && width > 3 {
			fragmentRows = wrapAssistantFragment(string(c.streamFragment), width)
		}
		if len(c.shellRows) > 0 {
			fragmentRows = append(append([]string(nil), fragmentRows...), c.shellRows...)
		}
		if hintRows := c.renderExitHintRows(width, height); len(hintRows) > 0 {
			fragmentRows = append(append([]string(nil), fragmentRows...), hintRows...)
		}
		retainedView = c.secret == nil && len(buf) == 0 && len(c.completionRows) == 0
		if retainedView {
			view = c.viewCache.compose(width, height, buf, pos, c.presentation, c.activity, fragmentRows, nil)
		} else {
			view = ComposeConsoleViewComponents(width, height, buf, pos, c.presentation, c.activity, fragmentRows, c.completionRows)
		}
	}
	hideCursor := (c.activity != "" && c.secret == nil) || (c.picker != nil && c.picker.mode == PickerChoice)
	f := Frame{Append: appendText, FullRedraw: fullRedraw,
		DocumentRows: documentRows,
		Tail:         view.Rows, TailCellWidth: view.CellWidth,
		CursorRow: view.CursorRow, CursorCol: view.CursorCol,
		ShowCursor: c.hidden && !hideCursor, HideCursor: hideCursor,
		Height: height, Width: width}
	err := c.emit(f)
	if err == nil {
		if fullRedraw {
			c.documentRedrawn()
		}
		c.lastW, c.lastH = width, height
		c.appliedSize.setApplied(width, height)
		if c.picker != nil {
			c.picker.drawn = true
		}
		c.hidden = hideCursor
		c.visibleTail = view.Rows
		if retainedView {
			c.viewCache.next = 1 - c.viewCache.next
		}
		c.lastDraft, c.lastCursor = string(editor.DisplayBuffer()), editor.DisplayPos()
	}
	return err
}

// RawOutput retains terminal line endings while raw input disables OPOST.
type RawOutput struct{ W io.Writer }

func (w RawOutput) StatusWidth() int {
	if sized, ok := w.W.(interface{ StatusWidth() int }); ok {
		return sized.StatusWidth()
	}
	return 80
}

func (w RawOutput) Write(p []byte) (int, error) {
	converted := bytes.ReplaceAll(p, []byte("\r\n"), []byte("\n"))
	converted = bytes.ReplaceAll(converted, []byte("\n"), []byte("\r\n"))
	if err := WriteBounded(w.W, converted); err != nil {
		return 0, err
	}
	return len(p), nil
}
