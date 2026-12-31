package terminal

import (
	"bytes"
	"strings"
	"unicode/utf8"

	"github.com/hypernewbie/psi/internal/secretmem"
	pitheme "github.com/hypernewbie/psi/internal/theme"
)

const maxMarkdownActiveSource = 64 * 1024

// Keep the start of the line for block classification after rows retire.
const fallbackPrefixLimit = 256

// fallbackBuffer holds the unresolved bytes of one oversized source line.
// Storage stays lazy while data is smaller than maxMarkdownActiveSource: the
// live bytes are contiguous in data[:size] with head at zero. A full-window
// slice uses head as the oldest live byte and wraps appends without moving
// live spans.
type fallbackBuffer struct {
	data []byte
	head int
	size int
}

// MarkdownStream commits complete, stable blocks and keeps only the unresolved
// block in its active tail. Oversized blocks switch to sanitized source rows
// until a safe block boundary. RenderMarkdown uses this same path for replay.
type MarkdownStream struct {
	width   int
	noColor bool
	palette *pitheme.Theme
	display DisplaySettings
	style   mdStyle
	filter  Sanitizer

	pending          []byte
	activePreviewLen int
	blockGeneration  uint64
	tailGeneration   uint64
	lineStart        int
	fenceByte        byte
	fenceLen         int
	fenceLanguage    string
	fenceHasLine     bool
	listBase         int
	inQuote          bool
	indentedCode     bool
	candidateStart   int
	candidateEnd     int

	fallback          bool
	fallbackLine      fallbackBuffer
	fallbackLineStart []byte
	fallbackCandidate bool
	fallbackNoResume  bool

	pendingCR      bool
	needsSeparator bool
	seenOutput     bool
	tailRows       []string
	tailCells      int
	emittedRows    int
	emittedPlain   []string
	needsRedraw    bool
	source         strings.Builder
	finishedSource string
	finishedOutput bool
}

func NewMarkdownStream(width int, noColor bool) *MarkdownStream {
	return &MarkdownStream{width: max(1, width), noColor: noColor, display: DefaultDisplaySettings(), style: mdStyle{token: TokenText}, listBase: -1, candidateStart: -1}
}

// SetStyle sets the base text style of the rendered blocks.
func (m *MarkdownStream) SetStyle(style mdStyle) {
	m.style = style
}

// feedStable ingests one chunk and returns settled rows without updating the
// borrowed plain preview. A stream used through this private path must never
// call Feed: the two paths keep different preview state.
func (m *MarkdownStream) feedStable(chunk string) []string {
	m.finishedSource = ""
	m.finishedOutput = false
	var stable []string
	text := m.normalizeNewlines(m.filter.Feed(chunk))
	m.source.WriteString(text)
	m.consume([]byte(text), &stable)
	return stable
}

// Feed returns stable rows and a borrowed active-tail slice. The tail remains
// valid only until the next call that changes this stream.
func (m *MarkdownStream) Feed(chunk string) (stable, tail []string) {
	generation := m.blockGeneration
	stable = m.feedStable(chunk)
	m.updateTail(generation)
	return stable, m.tailRows
}

// Finish commits the remaining active block and resets the stream for the next
// assistant message or tool-separated response segment.
func (m *MarkdownStream) Finish() []string {
	var rows []string
	if m.pendingCR {
		m.pendingCR = false
		m.source.WriteByte('\n')
		m.consume([]byte{'\n'}, &rows)
	}
	m.filter.pendingUTF8 = ""
	m.filter.state = 0
	if m.fallback {
		if m.fallbackLine.size > 0 {
			m.appendRawFallbackLine(m.fallbackLine.text(), &rows)
		}
	} else if m.fenceByte != 0 {
		if len(m.pending) > 0 && !isMarkdownFenceClose(m.pending, m.fenceByte, m.fenceLen) {
			m.commitCodeLine(m.pending, &rows)
		}
		m.commitFenceEnd(&rows)
	} else if len(m.pending) > 0 {
		if m.needsSeparator {
			rows = append(rows, "")
			m.needsSeparator = false
		}
		rows = append(rows, renderMarkdownCoreWithStyle(string(m.pending), m.width, m.noColor, m.display, m.style, m.palette)...)
		m.seenOutput = m.seenOutput || len(rows) > 0
	}
	if m.fallback && m.fenceByte != 0 {
		m.commitFenceEnd(&rows)
	}
	m.finishedSource = m.source.String()
	m.source.Reset()
	m.finishedOutput = m.seenOutput
	rows = m.skipEmitted(rows)
	m.reset()
	return rows
}

// SetWidth re-renders only the bounded active source region. Stable scrollback
// rows are left to the terminal's native resize/reflow behavior.
func (m *MarkdownStream) SetTheme(palette *pitheme.Theme) {
	if m.palette == palette {
		return
	}
	m.palette = palette
	m.renderTail()
}

func (m *MarkdownStream) SetDisplay(display DisplaySettings) {
	display = display.normalized()
	if m.display == display {
		return
	}
	m.display = display
	m.renderTail()
}

func (m *MarkdownStream) SetWidth(width int) []string {
	m.width = max(1, width)
	m.renderTail()
	return append([]string(nil), m.tailRows...)
}

func (m *MarkdownStream) BufferedBytes() int {
	return len(m.pending) + m.fallbackLine.size + len(m.fallbackLineStart)
}

func (m *MarkdownStream) HasOutput() bool { return m.seenOutput || m.finishedOutput }

// Source returns the sanitized, newline-normalized source received so far.
func (m *MarkdownStream) Source() string { return m.source.String() }

// TakeFinishedSource returns source settled by the last Finish call.
func (m *MarkdownStream) TakeFinishedSource() string {
	source := m.finishedSource
	m.finishedSource = ""
	return source
}

// CommittedSource returns the prefix already moved out of the active tail.
func (m *MarkdownStream) CommittedSource() string {
	source := m.source.String()
	first, second := m.previewParts()
	activeLen := len(first) + len(second)
	if activeLen == 0 || activeLen > len(source) {
		return source
	}
	start := len(source) - activeLen
	split := start + len(first)
	if string(first) != source[start:split] || string(second) != source[split:] {
		return source
	}
	return source[:start]
}

func (m *MarkdownStream) Tail() []string { return append([]string(nil), m.tailRows...) }

// DisplayTail formats the current unresolved block once per scheduled draw.
// Feed itself only appends a plain active preview, so tiny provider deltas do
// not repeatedly parse the growing block.
func (m *MarkdownStream) DisplayTail() []string {
	rows := m.displayRows()
	if m.emittedRows >= len(rows) {
		return nil
	}
	return append([]string(nil), rows[m.emittedRows:]...)
}

func (m *MarkdownStream) displayRows() []string {
	first, second := m.previewParts()
	if len(first)+len(second) == 0 {
		return nil
	}
	// The live tail is addressed by logical row, so it stays hard-wrapped.
	// A soft row's visual height changes as it grows and would desync the
	// writer's relative cursor movement.
	display := m.display
	display.SoftWrap = false
	var rows []string
	switch {
	case m.fallback:
		rows = wrapAssistantFragment(Sanitize(joinPreviewSpans(first, second)), m.width)
	case m.fenceByte != 0:
		rows = renderCodeRows(first, m.width, m.noColor, m.palette, display)
	default:
		rows = renderMarkdownCoreWithStyle(joinPreviewSpans(first, second), m.width, m.noColor, display, m.style, m.palette)
	}
	if m.needsSeparator && len(rows) > 0 {
		rows = append([]string{""}, rows...)
	}
	return rows
}

// SplitRows returns the rows to commit and the live tail in one render.
// redraw reports that later source changed rows already displayed.
func (m *MarkdownStream) SplitRows(keep int) (committed, tail []string, redraw bool) {
	if keep < 0 {
		return nil, nil, false
	}
	rows := m.displayRows()
	if m.needsRedraw || m.emittedChanged(rows) {
		return nil, nil, true
	}
	if m.canCommitRows() && len(rows) > m.emittedRows+keep {
		end := len(rows) - keep
		if end > m.emittedRows {
			committed = append([]string(nil), rows[m.emittedRows:end]...)
			m.setEmitted(rows, end)
		}
	}
	if m.emittedRows >= len(rows) {
		return committed, nil, false
	}
	return committed, append([]string(nil), rows[m.emittedRows:]...), false
}

// MarkDisplayed records that the full active block was rendered by a document
// redraw, so the next tail contains only rows that are not on screen.
func (m *MarkdownStream) MarkDisplayed() {
	rows := m.displayRows()
	m.setEmitted(rows, len(rows))
	m.needsRedraw = false
}

func (m *MarkdownStream) setEmitted(rows []string, n int) {
	m.emittedRows = 0
	clear(m.emittedPlain)
	m.emittedPlain = m.emittedPlain[:0]
	m.appendEmitted(rows[:n])
}

func (m *MarkdownStream) appendEmitted(rows []string) {
	m.emittedRows += len(rows)
	for _, row := range rows {
		m.emittedPlain = append(m.emittedPlain, Sanitize(row))
	}
}

func (m *MarkdownStream) emittedChanged(rows []string) bool {
	if len(rows) < m.emittedRows || len(m.emittedPlain) != m.emittedRows {
		return m.emittedRows > 0
	}
	for i := 0; i < m.emittedRows; i++ {
		if Sanitize(rows[i]) != m.emittedPlain[i] {
			return true
		}
	}
	return false
}

func (m *MarkdownStream) skipEmitted(rows []string) []string {
	if m.emittedRows <= 0 {
		return rows
	}
	n := min(m.emittedRows, len(rows))
	m.emittedRows -= n
	if m.emittedRows > len(rows)-n {
		m.emittedRows = 0
	}
	return rows[n:]
}

// shortcut: inline spans and tables stay active until close; upgrade only if
// committed rows can be revised safely.
func (m *MarkdownStream) canCommitRows() bool {
	if m.fallback || m.fenceByte != 0 || m.fallbackNoResume {
		return false
	}
	source := string(m.pending)
	return !strings.ContainsAny(source, "|*_`[]<\\")
}

func (m *MarkdownStream) normalizeNewlines(text string) string {
	if !m.pendingCR && strings.IndexByte(text, '\r') < 0 {
		return text
	}
	var out strings.Builder
	out.Grow(len(text) + 1)
	if m.pendingCR {
		out.WriteByte('\n')
		m.pendingCR = false
		if strings.HasPrefix(text, "\n") {
			text = text[1:]
		}
	}
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case '\r':
			if i+1 == len(text) {
				m.pendingCR = true
				continue
			}
			out.WriteByte('\n')
			if text[i+1] == '\n' {
				i++
			}
		case '\n':
			out.WriteByte('\n')
		default:
			out.WriteByte(text[i])
		}
	}
	return out.String()
}

func (m *MarkdownStream) consume(text []byte, stable *[]string) {
	for len(text) > 0 {
		if m.fallback {
			text = m.consumeFallback(text, stable)
			continue
		}
		newline := bytes.IndexByte(text, '\n')
		if newline < 0 {
			room := maxMarkdownActiveSource - len(m.pending)
			if len(text) <= room {
				m.pending = append(m.pending, text...)
				m.commitPartialBoundary(stable)
				return
			}
			if room > 0 {
				m.pending = append(m.pending, text[:room]...)
				text = text[room:]
			}
			m.enterFallback(stable)
			continue
		}
		lineBytes := text[:newline+1]
		room := maxMarkdownActiveSource - len(m.pending)
		if len(lineBytes) > room {
			lineTail := lineBytes[max(0, room):]
			rest := text[newline+1:]
			if room > 0 {
				m.pending = append(m.pending, lineBytes[:room]...)
			}
			m.enterFallback(stable)
			text = make([]byte, 0, len(lineTail)+len(rest))
			text = append(text, lineTail...)
			text = append(text, rest...)
			continue
		}
		m.pending = append(m.pending, lineBytes...)
		text = text[newline+1:]
		m.processNormalLine(stable)
	}
}

func (m *MarkdownStream) processNormalLine(stable *[]string) {
	for {
		if m.lineStart >= len(m.pending) || m.pending[len(m.pending)-1] != '\n' {
			return
		}
		start, end := m.lineStart, len(m.pending)
		lineBytes := m.pending[start : end-1]
		line := string(lineBytes)
		m.lineStart = end

		if m.fenceByte != 0 {
			if isMarkdownFenceClose(lineBytes, m.fenceByte, m.fenceLen) {
				m.commitFenceEnd(stable)
				m.clearPending()
				m.resetBlockState()
				m.needsSeparator = true
				return
			}
			m.commitCodeLine(lineBytes, stable)
			m.clearPending()
			return
		}
		if marker, count, ok := markdownFenceStart(lineBytes); ok {
			if m.candidateStart >= 0 && m.safeNormalBoundary(lineBytes, false) {
				block := m.pending[:m.candidateStart]
				rest := append([]byte(nil), m.pending[m.candidateEnd:]...)
				m.commitBlock(block, stable)
				m.clearPending()
				m.pending = append(m.pending, rest...)
				m.resetBlockState()
				m.processNormalLine(stable)
				return
			}
			if len(bytes.TrimSpace(m.pending[:start])) > 0 {
				// The fence belongs to an unfinished block, for example a list
				// item. Keep the block together so the Markdown renderer can
				// nest the fence inside it.
				m.noteBlockShape(line)
				return
			}
			m.fenceByte, m.fenceLen = marker, count
			m.fenceHasLine = false
			if info := markdownFenceInfoText(lineBytes); info != "" {
				m.fenceLanguage = info
			}
			m.commitFenceStart(stable)
			m.clearPending()
			return
		}
		if markdownBlank(lineBytes) {
			if m.candidateStart < 0 {
				m.candidateStart = start
			}
			m.candidateEnd = end
			return
		}
		if m.candidateStart >= 0 {
			if m.safeNormalBoundary(lineBytes, false) {
				block := m.pending[:m.candidateStart]
				rest := append([]byte(nil), m.pending[m.candidateEnd:]...)
				m.commitBlock(block, stable)
				m.clearPending()
				m.pending = append(m.pending, rest...)
				m.resetBlockState()
				m.processNormalLine(stable)
				return
			}
			m.candidateStart, m.candidateEnd = -1, -1
		}
		m.noteBlockShape(line)
		return
	}
}

func (m *MarkdownStream) commitPartialBoundary(stable *[]string) {
	if m.candidateStart < 0 || m.lineStart >= len(m.pending) {
		return
	}
	nextLine := m.pending[m.lineStart:]
	if markdownBlank(nextLine) || !m.safeNormalBoundary(nextLine, true) {
		return
	}
	block := m.pending[:m.candidateStart]
	rest := append([]byte(nil), m.pending[m.candidateEnd:]...)
	m.commitBlock(block, stable)
	m.clearPending()
	m.pending = append(m.pending, rest...)
	m.resetBlockState()
}

func (m *MarkdownStream) safeNormalBoundary(nextLine []byte, partial bool) bool {
	if m.fenceByte != 0 || m.fallbackNoResume {
		return false
	}
	if m.indentedCode && markdownContentIndent(nextLine) >= 4 {
		return false
	}
	if m.listBase >= 0 {
		indent, marker := markdownListIndent(nextLine, partial)
		if marker && indent >= m.listBase {
			return false
		}
		if markdownLineIndent(nextLine) > m.listBase {
			return false
		}
	}
	if m.inQuote && markdownQuoteLine(nextLine) {
		return false
	}
	// Ambiguous containers are kept active above. A blank line is therefore a
	// safe boundary for the remaining CommonMark block types.
	return true
}

func (m *MarkdownStream) commitFenceStart(stable *[]string) {
	if m.needsSeparator {
		*stable = append(*stable, "")
		m.needsSeparator = false
	}
	label := "```" + SanitizeStatusRow(m.fenceLanguage)
	row := markdownFenceRow(label, mdIndent(m.display.transcriptIndent(), TokenText), max(1, m.width-1), TokenText)
	*stable = append(*stable, row.SerializeWithTheme(m.palette, colorDisabled(PresentationSnapshot{NoColor: m.noColor})))
	m.seenOutput = true
}

func (m *MarkdownStream) commitCodeLine(line []byte, stable *[]string) {
	// The next partial line can match the old preview and mask its settlement.
	m.needsRedraw = m.needsRedraw || m.emittedRows > 0
	m.fenceHasLine = true
	*stable = append(*stable, renderCodeRows(line, m.width, m.noColor, m.palette, m.display)...)
	m.seenOutput = true
}

func renderCodeRows(line []byte, width int, noColor bool, palette *pitheme.Theme, display DisplaySettings) []string {
	text := strings.TrimSuffix(string(line), "\r")
	spans := []StyledSpan{{Text: Sanitize(text), Token: TokenCodeBlock}}
	display = display.normalized()
	prefix := mdIndent(display.transcriptIndent()+display.CodeBlockIndent, TokenText)
	var rows []StyledRow
	if display.SoftWrap {
		rows = softWrapMarkdown(spans, prefix, prefix)
	} else {
		rows = wrapMarkdown(spans, max(1, width-1), prefix, prefix)
	}
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.SerializeWithTheme(palette, colorDisabled(PresentationSnapshot{NoColor: noColor})))
	}
	return out
}

func (m *MarkdownStream) commitFenceEnd(stable *[]string) {
	if !m.fenceHasLine {
		m.commitCodeLine(nil, stable)
	}
	row := markdownFenceRow("```", mdIndent(m.display.transcriptIndent(), TokenText), max(1, m.width-1), TokenText)
	*stable = append(*stable, row.SerializeWithTheme(m.palette, colorDisabled(PresentationSnapshot{NoColor: m.noColor})))
	m.seenOutput = true
}

func (m *MarkdownStream) commitBlock(source []byte, stable *[]string) {
	if strings.TrimSpace(string(source)) == "" {
		return
	}
	rows := renderMarkdownCoreWithStyle(string(source), m.width, m.noColor, m.display, m.style, m.palette)
	if len(rows) == 0 {
		return
	}
	if m.needsSeparator {
		rows = append([]string{""}, rows...)
	}
	// A whole block may settle before SplitRows sees the changed rendering.
	m.needsRedraw = m.needsRedraw || m.emittedChanged(rows)
	rows = m.skipEmitted(rows)
	*stable = append(*stable, rows...)
	m.emittedRows = 0
	m.emittedPlain = nil
	m.needsSeparator = true
	m.seenOutput = true
}

func (m *MarkdownStream) enterFallback(stable *[]string) {
	m.fallback = true
	if m.needsSeparator && len(m.pending) > 0 {
		*stable = append(*stable, "")
		m.needsSeparator = false
	}
	if m.lineStart > 0 {
		complete := m.pending[:m.lineStart]
		for len(complete) > 0 {
			n := bytes.IndexByte(complete, '\n')
			if n < 0 {
				break
			}
			m.appendRawFallbackLine(string(complete[:n]), stable)
			complete = complete[n+1:]
		}
	}
	m.fallbackCandidate = m.candidateStart >= 0
	m.fallbackNoResume = m.fallbackNoResume || markdownHasReferenceCandidate(m.pending)
	m.clearFallbackLine()
	partial := m.pending[m.lineStart:]
	m.fallbackLine.appendOwned(partial)
	m.fallbackLineStart = appendOwnedBytes(m.fallbackLineStart, partial[:min(len(partial), fallbackPrefixLimit)])
	m.clearPending()
	m.flushOversizedFallbackLine(stable)
}

func (m *MarkdownStream) consumeFallback(text []byte, stable *[]string) []byte {
	for len(text) > 0 {
		newline := bytes.IndexByte(text, '\n')
		if newline < 0 {
			m.appendFallbackBytes(text, stable)
			return nil
		}
		m.appendFallbackBytes(text[:newline], stable)
		line := m.fallbackLine.text()
		classLine := line
		if len(m.fallbackLineStart) > 0 {
			classLine = string(m.fallbackLineStart)
		}
		text = text[newline+1:]
		if m.fallbackCandidate && m.fallbackSafeBoundary(classLine) {
			m.fallback = false
			m.fallbackCandidate = false
			m.fallbackNoResume = false
			m.needsSeparator = false // the fallback already emitted the source blank line
			m.clearFallbackLine()
			m.resetBlockState()
			m.consume([]byte(line+"\n"), stable)
			if len(text) > 0 {
				m.consume(text, stable)
			}
			return nil
		}
		m.appendRawFallbackLine(line, stable)
		m.clearFallbackLine()
		if m.fenceByte != 0 {
			if isMarkdownFenceClose([]byte(classLine), m.fenceByte, m.fenceLen) {
				m.fallback = false
				m.needsSeparator = true
				m.fallbackCandidate = false
				m.fallbackNoResume = false
				m.resetBlockState()
				if len(text) > 0 {
					m.consume(text, stable)
				}
				return nil
			}
			continue
		}
		if markdownBlank([]byte(classLine)) {
			m.fallbackCandidate = true
			continue
		}
		m.fallbackCandidate = false
		m.noteBlockShape(classLine)
		if marker, count, ok := markdownFenceStart([]byte(classLine)); ok {
			m.fenceByte, m.fenceLen = marker, count
		}
		if markdownHasReferenceCandidate([]byte(classLine)) || markdownRawHTMLStart([]byte(classLine)) {
			m.fallbackNoResume = true
		}
	}
	return nil
}

func (m *MarkdownStream) fallbackSafeBoundary(nextLine string) bool {
	if m.fallbackNoResume || m.fenceByte != 0 {
		return false
	}
	if m.indentedCode && markdownContentIndent([]byte(nextLine)) >= 4 {
		return false
	}
	if m.listBase >= 0 {
		indent, marker := markdownListIndent([]byte(nextLine), false)
		if marker && indent >= m.listBase {
			return false
		}
		if markdownLineIndent([]byte(nextLine)) > m.listBase {
			return false
		}
	}
	return !(m.inQuote && markdownQuoteLine([]byte(nextLine)))
}

// parts borrows the live bytes in logical order as at most two spans.
func (b *fallbackBuffer) parts() (first, second []byte) {
	firstLen := min(b.size, len(b.data)-b.head)
	return b.data[b.head : b.head+firstLen], b.data[:b.size-firstLen]
}

// text copies the live spans into one immutable renderer string. The caller
// owns that string copy; it is not part of this buffer's storage and is not
// wiped here.
func (b *fallbackBuffer) text() string {
	return joinPreviewSpans(b.parts())
}

// joinPreviewSpans copies two borrowed spans into one immutable renderer
// string and reserves the exact combined length once when both spans are
// present. The returned string is outside this buffer's ownership and is not
// wiped here.
func joinPreviewSpans(first, second []byte) string {
	if len(second) == 0 {
		return string(first)
	}
	var out strings.Builder
	out.Grow(len(first) + len(second))
	out.Write(first)
	out.Write(second)
	return out.String()
}

// clear wipes both used spans and resets the logical line after the caller has
// rendered them. A full-window allocation stays allocated for reuse.
func (b *fallbackBuffer) clear() {
	if b.size > 0 {
		first, second := b.parts()
		secretmem.Wipe(first)
		secretmem.Wipe(second)
	}
	b.head = 0
	b.size = 0
	if len(b.data) < maxMarkdownActiveSource {
		b.data = b.data[:0]
	}
}

func (b *fallbackBuffer) appendOwned(src []byte) {
	if len(src) == 0 {
		return
	}
	newSize := b.size + len(src)
	if newSize > maxMarkdownActiveSource {
		panic("terminal: fallback line exceeds active source limit")
	}
	// Switch to the full window if appendOwnedBytes would double past it.
	if newSize > cap(b.data) && 2*cap(b.data) > maxMarkdownActiveSource {
		b.ensureWindow()
	}
	if len(b.data) < maxMarkdownActiveSource {
		b.data = appendOwnedBytes(b.data, src)
	} else {
		tail := (b.head + b.size) % len(b.data)
		n := copy(b.data[tail:], src)
		copy(b.data, src[n:])
	}
	b.size = newSize
}

// ensureWindow reserves the full active-source window before the first head
// advance so circular writes never grow or compact live spans.
func (b *fallbackBuffer) ensureWindow() {
	if cap(b.data) == maxMarkdownActiveSource {
		b.data = b.data[:maxMarkdownActiveSource]
		return
	}
	next := make([]byte, maxMarkdownActiveSource)
	copy(next, b.data[:b.size])
	secretmem.Wipe(b.data[:cap(b.data)])
	b.data = next
}

// retire wipes the first n live bytes after the caller rendered them. A partial
// retirement advances head in the full window; retiring the whole line resets
// the buffer.
func (b *fallbackBuffer) retire(n int) {
	if n <= 0 {
		return
	}
	if n >= b.size {
		b.clear()
		return
	}
	b.ensureWindow()
	first, second := b.parts()
	take := min(n, len(first))
	secretmem.Wipe(first[:take])
	if take < n {
		secretmem.Wipe(second[:n-take])
	}
	b.head = (b.head + n) % len(b.data)
	b.size -= n
}

func (m *MarkdownStream) appendFallbackBytes(text []byte, stable *[]string) {
	for len(text) > 0 {
		if len(m.fallbackLineStart) < fallbackPrefixLimit {
			prefix := min(len(text), fallbackPrefixLimit-len(m.fallbackLineStart))
			m.fallbackLineStart = appendOwnedBytes(m.fallbackLineStart, text[:prefix])
		}
		// At exact fit, ingest one more byte to trigger row retirement.
		room := maxMarkdownActiveSource - m.fallbackLine.size - len(m.fallbackLineStart)
		n := min(len(text), max(1, room))
		m.fallbackLine.appendOwned(text[:n])
		text = text[n:]
		m.flushOversizedFallbackLine(stable)
	}
}

func (m *MarkdownStream) flushOversizedFallbackLine(stable *[]string) {
	for m.fallbackLine.size+len(m.fallbackLineStart) > maxMarkdownActiveSource {
		row, n := m.nextFallbackRow()
		m.appendRawFallbackLine(row, stable)
		m.fallbackLine.retire(n)
		m.blockGeneration++
	}
}

// nextFallbackRow returns one owned row string and how many source bytes it
// consumed. A wrapped first-span cut is accepted only when two printable ASCII
// bytes follow the rejected cluster inside that span, which fixes the cluster
// boundary and width without looking at the second span. Otherwise both spans
// are copied in order into the idle pending scratch and measured as one view.
func (m *MarkdownStream) nextFallbackRow() (string, int) {
	front, back := m.fallbackLine.parts()
	end := streamPrefixLen(front, m.width)
	if len(back) == 0 || (end > 0 && end < len(front) && fallbackBoundaryClear(front[end:])) {
		end = fallbackRowEnd(front, end)
		return string(front[:end]), end
	}
	m.clearPending()
	scratch := appendOwnedBytes(m.pending, front)
	scratch = appendOwnedBytes(scratch, back)
	end = fallbackRowEnd(scratch, streamPrefixLen(scratch, m.width))
	row := string(scratch[:end])
	secretmem.Wipe(scratch)
	m.pending = scratch[:0]
	return row, end
}

// fallbackBoundaryClear reports whether the cluster rejected at rest[0] ends
// inside the first span. Two consecutive printable ASCII bytes (0x20 space
// through 0x7e tilde) cannot join a combining sequence across the physical
// span boundary, so the first byte is a complete one-cell cluster and the cut
// does not depend on the second span.
func fallbackBoundaryClear(rest []byte) bool {
	return len(rest) >= 2 && printableASCII(rest[0]) && printableASCII(rest[1])
}

func printableASCII(b byte) bool {
	const (
		firstPrintableASCII = 0x20 // space
		lastPrintableASCII  = 0x7e // tilde
	)
	return b >= firstPrintableASCII && b <= lastPrintableASCII
}

// fallbackRowEnd keeps the existing oversized-grapheme policy on a complete
// view; it advances by one decoded rune, never by an assumed byte bound.
func fallbackRowEnd(view []byte, end int) int {
	if end <= 0 || end > len(view) {
		_, size := utf8.DecodeRune(view)
		if size <= 0 {
			size = 1
		}
		end = size
	}
	return end
}

func (m *MarkdownStream) appendRawFallbackLine(line string, stable *[]string) {
	m.needsRedraw = m.needsRedraw || m.emittedRows > 0
	if m.needsSeparator {
		*stable = append(*stable, "")
		m.needsSeparator = false
	}
	if line == "" {
		*stable = append(*stable, "")
	} else {
		*stable = append(*stable, wrapAssistantFragment(Sanitize(line), m.width)...)
	}
	m.seenOutput = true
}

func (m *MarkdownStream) previewParts() (first, second []byte) {
	if m.fallback {
		return m.fallbackLine.parts()
	}
	return m.pending, nil
}

func (m *MarkdownStream) updateTail(previousGeneration uint64) {
	first, second := m.previewParts()
	size := len(first) + len(second)
	incremental := previousGeneration == m.blockGeneration && m.tailGeneration == m.blockGeneration && size >= m.activePreviewLen
	if incremental && size > m.activePreviewLen {
		// Trim the previous preview once, then validate both spans before
		// appending either to the borrowed rows.
		if m.activePreviewLen < len(first) {
			first = first[m.activePreviewLen:]
		} else {
			second = second[m.activePreviewLen-len(first):]
			first = nil
		}
		if previewASCII(first) && previewASCII(second) {
			m.appendPreviewASCII(first)
			m.appendPreviewASCII(second)
		} else {
			incremental = false
		}
	}
	if !incremental {
		m.renderTail()
	}
	m.activePreviewLen = size
	m.tailGeneration = m.blockGeneration
}

func previewASCII(text []byte) bool {
	for _, b := range text {
		if b != '\n' && !printableASCII(b) {
			return false
		}
	}
	return true
}

func (m *MarkdownStream) appendPreviewASCII(text []byte) {
	if len(text) == 0 {
		return
	}
	if len(m.tailRows) == 0 {
		if m.needsSeparator {
			m.tailRows = append(m.tailRows, "")
		}
		m.tailRows = append(m.tailRows, "  ")
		m.tailCells = 2
	}
	limit := max(1, m.width-1)
	for _, b := range text {
		if b == '\n' {
			m.tailRows = append(m.tailRows, "  ")
			m.tailCells = 2
			continue
		}
		last := len(m.tailRows) - 1
		row := m.tailRows[last]
		if m.tailCells > 2 && m.tailCells+1 > limit {
			m.tailRows = append(m.tailRows, "  ")
			last++
			row = m.tailRows[last]
			m.tailCells = 2
		}
		m.tailRows[last] = row + string(b)
		m.tailCells++
	}
}

func (m *MarkdownStream) renderTail() {
	clear(m.tailRows)
	m.tailRows = m.tailRows[:0]
	m.tailCells = 0
	first, second := m.previewParts()
	if len(first)+len(second) == 0 {
		return
	}
	rows := wrapAssistantFragment(Sanitize(joinPreviewSpans(first, second)), m.width)
	if m.needsSeparator && len(rows) > 0 {
		m.tailRows = append(m.tailRows, "")
	}
	m.tailRows = append(m.tailRows, rows...)
	m.tailCells = CellWidth(m.tailRows[len(m.tailRows)-1])
}

func (m *MarkdownStream) reset() {
	m.clearPending()
	m.clearFallbackLine()
	clear(m.tailRows)
	m.tailRows = m.tailRows[:0]
	m.lineStart = 0
	m.fallback = false
	m.fallbackCandidate = false
	m.fallbackNoResume = false
	m.pendingCR = false
	m.needsSeparator = false
	m.seenOutput = false
	m.activePreviewLen = 0
	m.emittedRows = 0
	m.emittedPlain = nil
	m.needsRedraw = false
	m.blockGeneration++
	m.tailGeneration = m.blockGeneration
	m.resetBlockState()
}

func (m *MarkdownStream) clearPending() {
	if len(m.pending) > 0 {
		m.blockGeneration++
	}
	secretmem.Wipe(m.pending)
	m.pending = m.pending[:0]
	m.lineStart = 0
}

func (m *MarkdownStream) clearFallbackLine() {
	if m.fallbackLine.size > 0 || len(m.fallbackLineStart) > 0 {
		m.blockGeneration++
	}
	m.fallbackLine.clear()
	secretmem.Wipe(m.fallbackLineStart)
	m.fallbackLineStart = m.fallbackLineStart[:0]
}

func (m *MarkdownStream) resetBlockState() {
	m.fenceByte, m.fenceLen, m.fenceLanguage = 0, 0, ""
	m.fenceHasLine = false
	m.listBase, m.inQuote, m.indentedCode = -1, false, false
	m.candidateStart, m.candidateEnd = -1, -1
	m.fallbackNoResume = false
}

func (m *MarkdownStream) noteBlockShape(line string) {
	if indent, ok := markdownListIndent([]byte(line), false); ok && m.listBase < 0 {
		m.listBase = indent
	}
	if markdownQuoteLine([]byte(line)) {
		m.inQuote = true
	}
	if m.listBase < 0 && markdownContentIndent([]byte(line)) >= 4 {
		m.indentedCode = true
	}
	if markdownHasReferenceCandidate([]byte(line)) || markdownRawHTMLStart([]byte(line)) {
		m.fallbackNoResume = true
	}
}

func markdownBlank(line []byte) bool {
	for _, b := range line {
		if b != ' ' && b != '\t' {
			return false
		}
	}
	return true
}

func markdownLineIndent(line []byte) int {
	indent := 0
	for indent < len(line) && line[indent] == ' ' {
		indent++
	}
	return indent
}

// On a partial line, count a possible marker as a match. A chunk ending
// in "1" or "1." cannot yet justify closing the preceding list.
func markdownListIndent(line []byte, partial bool) (int, bool) {
	indent := markdownLineIndent(line)
	if indent > 3 || indent >= len(line) {
		return indent, false
	}
	i := indent
	if line[i] != '-' && line[i] != '+' && line[i] != '*' {
		// CommonMark permits one to nine digits before the delimiter.
		for i < len(line) && i-indent < 9 && line[i] >= '0' && line[i] <= '9' {
			i++
		}
		if i == len(line) {
			return indent, partial
		}
		if i == indent || (line[i] != '.' && line[i] != ')') {
			return indent, false
		}
	}
	if i+1 == len(line) {
		return indent, partial
	}
	return indent, line[i+1] == ' ' || line[i+1] == '\t'
}

func markdownQuoteLine(line []byte) bool {
	line = bytes.TrimLeft(line, " ")
	return len(line) > 0 && line[0] == '>'
}

func markdownContentIndent(line []byte) int {
	for {
		trimmed := bytes.TrimLeft(line, " ")
		spaces := len(line) - len(trimmed)
		if len(trimmed) == 0 || trimmed[0] != '>' {
			return spaces
		}
		line = trimmed[1:]
		if len(line) > 0 && line[0] == ' ' {
			line = line[1:]
		}
	}
}

func markdownFenceContent(line []byte) []byte {
	for {
		trimmed := bytes.TrimLeft(line, " ")
		spaces := len(line) - len(trimmed)
		if len(trimmed) == 0 || trimmed[0] != '>' {
			return line
		}
		line = trimmed[1:]
		if len(line) > 0 && line[0] == ' ' {
			line = line[1:]
		}
		if spaces > 3 {
			return nil
		}
	}
}

func markdownFenceStart(line []byte) (byte, int, bool) {
	line = markdownFenceContent(line)
	if line == nil {
		return 0, 0, false
	}
	trimmed := bytes.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 || len(trimmed) < 3 || (trimmed[0] != '`' && trimmed[0] != '~') {
		return 0, 0, false
	}
	line = trimmed
	if len(line) < 3 || (line[0] != '`' && line[0] != '~') {
		return 0, 0, false
	}
	marker := line[0]
	count := 0
	for count < len(line) && line[count] == marker {
		count++
	}
	return marker, count, count >= 3
}

// markdownFenceInfoText returns the info string that follows a fence marker.
// The marker may be indented, for example inside a list item.
func markdownFenceInfoText(line []byte) string {
	trimmed := bytes.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 {
		return ""
	}
	count := 0
	for count < len(trimmed) && (trimmed[count] == '`' || trimmed[count] == '~') {
		count++
	}
	if count < 3 {
		return ""
	}
	return strings.TrimSpace(string(trimmed[count:]))
}

func isMarkdownFenceClose(line []byte, marker byte, minimum int) bool {
	line = markdownFenceContent(line)
	if line == nil {
		return false
	}
	trimmed := bytes.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 || len(trimmed) == 0 || trimmed[0] != marker {
		return false
	}
	line = trimmed
	if len(line) == 0 || line[0] != marker {
		return false
	}
	count := 0
	for count < len(line) && line[count] == marker {
		count++
	}
	if count < minimum {
		return false
	}
	return markdownBlank(line[count:])
}

func markdownHasReferenceCandidate(source []byte) bool {
	for offset := 0; offset < len(source); {
		open := bytes.IndexByte(source[offset:], '[')
		if open < 0 {
			return false
		}
		open += offset
		close := bytes.IndexByte(source[open+1:], ']')
		if close < 0 {
			return true
		}
		close += open + 1
		after := close + 1
		for after < len(source) && (source[after] == ' ' || source[after] == '\t') {
			after++
		}
		if after < len(source) && (source[after] == '(' || source[after] == '[') {
			offset = close + 1
			continue
		}
		return true
	}
	return false
}

func markdownRawHTMLStart(line []byte) bool {
	line = bytes.TrimLeft(line, " >\t")
	if len(line) < 2 || line[0] != '<' {
		return false
	}
	if line[1] == '!' || line[1] == '/' || line[1] == '?' {
		return true
	}
	for i := 1; i < len(line); i++ {
		if line[i] == '>' || line[i] == ' ' || line[i] == '\t' {
			return true
		}
		if line[i] == ':' || line[i] == '/' {
			return false // do not treat autolinks as raw HTML blocks
		}
	}
	return false
}
