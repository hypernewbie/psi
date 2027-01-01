package terminal

import (
	"bytes"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
	gmparser "github.com/yuin/goldmark/parser"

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
	data     []byte
	head     int
	size     int
	variable bool // widths are not uniform for the current line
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
	layout  *literalLayout

	// sourceSplit is the start of the verified pending suffix of source.
	// It is not used in fallback, where retirement uses the ring's spans.
	sourceSplit      int
	pending          []byte
	activePreviewLen int
	blockGeneration  uint64
	tailGeneration   uint64
	lineStart        int
	fenceByte        byte
	fenceLen         int
	fenceHasLine     bool
	inList           bool
	inQuote          bool
	indentedCode     bool
	candidateStart   int
	candidateEnd     int
	nextInspection   int

	deferredLine      bool // the first printable ASCII line still lives only in source
	fallback          bool
	fallbackLine      fallbackBuffer
	fallbackLineStart []byte
	fallbackRetired   bool // the ring no longer contains the entire source line
	fallbackCandidate bool
	fallbackNoResume  bool

	pendingCR        bool
	needsSeparator   bool
	gapRequiresBlank bool
	hasContent       bool // non-whitespace Markdown source or literal fallback
	seenOutput       bool
	tailRows         []string
	tailCells        int
	source           strings.Builder
	finishedSource   string
	finishedOutput   bool
}

func NewMarkdownStream(width int, noColor bool) *MarkdownStream {
	return &MarkdownStream{width: max(1, width), noColor: noColor, display: DefaultDisplaySettings(), style: mdStyle{token: TokenText}, candidateStart: -1}
}

// SetStyle sets the base text style of the rendered blocks.
func (m *MarkdownStream) SetStyle(style mdStyle) {
	if m.style != style {
		m.layout = nil
		m.style = style
	}
}

// feedStable ingests one chunk and returns settled rows without updating the
// borrowed plain preview. A stream used through this private path must never
// call Feed: the two paths keep different preview state.
func (m *MarkdownStream) feedStable(chunk string) []string {
	text := m.normalizeNewlines(m.filter.Feed(chunk))
	m.source.WriteString(text)
	return m.consumeStable([]byte(text))
}

// feedStableBytes borrows a console batch until it returns. Only clean ASCII
// with no decoder state can skip sanitation and newline normalization.
func (m *MarkdownStream) feedStableBytes(p []byte) []string {
	if m.filter.state != 0 || m.filter.pendingUTF8 != "" || m.pendingCR || !previewASCII(p) {
		m.materializeFirstLine()
		return m.feedStable(string(p))
	}
	if len(p) > 0 && (m.deferredLine || m.source.Len() == 0) &&
		len(p) <= maxMarkdownActiveSource-m.source.Len() && bytes.IndexByte(p, '\n') < 0 {
		m.source.Write(p)
		m.deferredLine = true
		m.finishedSource = ""
		m.finishedOutput = false
		m.sourceSplit = 0
		return nil
	}
	m.materializeFirstLine()
	m.source.Write(p)
	return m.consumeStable(p)
}

func (m *MarkdownStream) materializeFirstLine() {
	if !m.deferredLine {
		return
	}
	m.deferredLine = false
	// The prior ledger fits the active limit and contains no LF. Replaying
	// it restores pending at source offset zero without settling any rows.
	var stable []string
	m.consume([]byte(m.Source()), &stable)
}

func (m *MarkdownStream) consumeStable(text []byte) []string {
	m.finishedSource = ""
	m.finishedOutput = false
	var stable []string
	hadPending := len(m.pending) > 0 && !m.fallback
	generation := m.blockGeneration
	m.consume(text, &stable)
	if !m.fallback {
		source := m.Source()
		start := len(source) - len(m.pending)
		// Consumption appends to pending until it replaces the active block.
		// Only replacement or retirement can invalidate a verified offset.
		if !hadPending || generation != m.blockGeneration || start != m.sourceSplit {
			m.verifySourceSplit(source, start)
		}
	}
	return stable
}

func (m *MarkdownStream) verifySourceSplit(source string, start int) {
	m.sourceSplit = -1
	if start >= 0 && source[start:] == string(m.pending) {
		m.sourceSplit = start
	}
}

// rebuildSettled reflows only the settled rows of a live stream. The ledger
// is already normalized. Preserve input fragments the sanitizer and newline
// decoder are still holding for the next delta.
func (m *MarkdownStream) rebuildSettled(width int) []string {
	pendingCR := m.pendingCR
	m.reset()
	m.pendingCR = pendingCR
	m.width = max(1, width)
	source := m.Source()
	var rows []string
	for _, batch := range Batches(source, maxMarkdownActiveSource) {
		m.consume([]byte(batch), &rows)
	}
	if !m.fallback {
		m.verifySourceSplit(source, len(source)-len(m.pending))
	}
	return rows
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
	m.materializeFirstLine()
	var rows []string
	if m.pendingCR {
		m.pendingCR = false
		m.source.WriteByte('\n')
		m.consume([]byte{'\n'}, &rows)
	}
	m.filter = Sanitizer{}
	if m.fallback {
		line := m.fallbackLine.text()
		if line != "" {
			m.appendRawFallbackLine(line, &rows)
		}
		// Only a formatted opener needs a synthetic close. A real closer
		// without a final LF was already emitted as literal fallback text.
		if m.fenceByte != 0 && m.fenceHasLine && (m.fallbackRetired || !isMarkdownFenceClose([]byte(line), m.fenceByte, m.fenceLen)) {
			m.commitFenceEnd(&rows)
		}
	} else if m.fenceByte != 0 {
		if len(m.pending) > 0 && !isMarkdownFenceClose(m.pending, m.fenceByte, m.fenceLen) {
			m.commitCodeLine(m.pending, &rows)
		}
		m.commitFenceEnd(&rows)
	} else if m.hasContent && len(m.pending) > 0 {
		m.commitBlock(m.pending, &rows)
	}
	m.finishedSource = m.source.String()
	m.source.Reset()
	m.finishedOutput = m.seenOutput
	m.reset()
	return rows
}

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

// SetWidth reflows the plain preview, not settled history.
func (m *MarkdownStream) SetWidth(width int) []string {
	m.width = max(1, width)
	m.renderTail()
	return m.Tail()
}

func (m *MarkdownStream) BufferedBytes() int {
	if m.deferredLine {
		return m.source.Len()
	}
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
	if !m.fallback {
		if m.sourceSplit >= 0 {
			return source[:m.sourceSplit]
		}
		return source
	}
	first, second := m.fallbackLine.parts()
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
	first, second := m.previewParts()
	if !m.deferredLine && len(first)+len(second) == 0 {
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
		rows = m.renderCodeRows(first, display)
	default:
		var text string
		if m.sourceSplit >= 0 {
			text = m.Source()[m.sourceSplit:]
		} else {
			text = joinPreviewSpans(first, second)
		}
		rows = renderMarkdownCoreWithStyle(text, m.width, m.noColor, display, m.style, m.palette)
	}
	if m.needsSeparator && len(rows) > 0 {
		rows = append([]string{""}, rows...)
	}
	return rows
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
		// A new batch is not a source boundary. Only a decisive byte after
		// the verified separator can retire an unambiguous block early.
		if m.candidateStart >= 0 && m.candidateEnd == len(m.pending) && text[0] != '\n' && m.safeNormalBoundary(text[:1], false) {
			m.retireBlock(stable)
		}
		newline := bytes.IndexByte(text, '\n')
		lineSize := len(text)
		if newline >= 0 {
			lineSize = newline + 1
		}
		// Suppress whitespace-only replies, not individual paragraphs. A
		// non-breaking space, for example, is content in CommonMark.
		if !m.hasContent {
			m.hasContent = len(bytes.TrimSpace(text[:lineSize])) > 0
		}
		room := maxMarkdownActiveSource - len(m.pending)
		if lineSize > room {
			m.pending = append(m.pending, text[:room]...)
			text = text[room:]
			m.enterFallback(stable)
			continue
		}
		m.pending = append(m.pending, text[:lineSize]...)
		text = text[lineSize:]
		if newline >= 0 {
			m.processNormalLine(stable)
		}
	}
}

func (m *MarkdownStream) processNormalLine(stable *[]string) {
	for {
		if m.lineStart >= len(m.pending) || m.pending[len(m.pending)-1] != '\n' {
			return
		}
		start, end := m.lineStart, len(m.pending)
		lineBytes := m.pending[start : end-1]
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
			standalone := lineBytes[0] == marker && !bytes.ContainsRune(lineBytes, '\t') &&
				(marker != '`' || !bytes.ContainsRune(lineBytes[count:], '`'))
			if standalone && m.candidateStart >= 0 && m.safeNormalBoundary(lineBytes, true) {
				m.retireBlock(stable)
				continue
			}
			if !standalone || len(bytes.TrimLeft(m.pending[:start], " \t\n")) > 0 {
				// Goldmark must see the full block for nested, ambiguous, or
				// invalid openers. The old separator no longer reaches the tail.
				m.candidateStart, m.candidateEnd = -1, -1
				m.fallbackNoResume = true
				m.noteBlockShape(lineBytes)
				return
			}
			m.fenceByte, m.fenceLen = marker, count
			m.fenceHasLine = false
			m.commitFenceStart(strings.TrimSpace(string(lineBytes[count:])), stable)
			m.clearPending()
			return
		}
		if markdownBlank(lineBytes) {
			if m.hasContent && m.candidateStart < 0 && start >= m.nextInspection && markdownCanInspectLeaf(m.pending[:start]) && m.settleThroughLeaf(m.pending[:start], stable) {
				m.clearPending()
				m.resetBlockState()
				return
			}
			if m.candidateStart < 0 {
				m.candidateStart = start
			}
			m.candidateEnd = end
			return
		}
		if m.candidateStart >= 0 {
			if m.safeNormalBoundary(lineBytes, true) {
				m.retireBlock(stable)
				continue
			}
			m.candidateStart, m.candidateEnd = -1, -1
		}
		m.noteBlockShape(lineBytes)
		return
	}
}

func (m *MarkdownStream) retireBlock(stable *[]string) {
	m.commitBlock(m.pending[:m.candidateStart], stable)
	if m.candidateEnd == len(m.pending) {
		m.clearPending()
	} else {
		n := copy(m.pending, m.pending[m.candidateEnd:])
		secretmem.Wipe(m.pending[n:])
		m.pending = m.pending[:n]
		m.lineStart = 0
		m.blockGeneration++
		m.layout = nil
	}
	m.resetBlockState()
}

func (m *MarkdownStream) safeNormalBoundary(nextLine []byte, complete bool) bool {
	if !m.canStartBlock(nextLine) {
		return false
	}
	// A single UTF-8 lead byte cannot prove that a whitespace-only
	// prefix belongs to a nonempty reply. Wait for the complete line.
	if !m.hasContent && m.candidateStart > 0 && nextLine[0] >= utf8.RuneSelf {
		return false
	}
	prior := m.pending[:m.candidateStart]
	if bytes.ContainsAny(prior, "[]<>\t") {
		return false
	}
	if m.inList || m.inQuote || m.indentedCode || bytes.ContainsRune(prior, '|') {
		if !complete || bytes.ContainsAny(nextLine, "|\t") {
			return false
		}
	}
	if bytes.Contains(prior, []byte("```")) || bytes.Contains(prior, []byte("~~~")) {
		return false
	}
	// Ambiguous containers are kept active above. A blank line is therefore a
	// safe boundary for the remaining CommonMark block types.
	return true
}

func (m *MarkdownStream) commitFenceStart(language string, stable *[]string) {
	m.gapRequiresBlank = false
	if m.needsSeparator {
		*stable = append(*stable, "")
		m.needsSeparator = false
	}
	m.commitFenceRow("```"+SanitizeStatusRow(language), stable)
}

func (m *MarkdownStream) commitFenceRow(label string, stable *[]string) {
	row := markdownFenceRow(label, mdIndent(m.display.transcriptIndent(), m.style.token), max(1, m.width-1), m.style.token)
	*stable = append(*stable, row.SerializeWithTheme(m.palette, colorDisabled(PresentationSnapshot{NoColor: m.noColor})))
	m.seenOutput = true
}

func (m *MarkdownStream) commitCodeLine(line []byte, stable *[]string) {
	m.fenceHasLine = true
	*stable = append(*stable, m.renderCodeRows(line, m.display)...)
	m.seenOutput = true
}

func (m *MarkdownStream) renderCodeRows(line []byte, display DisplaySettings) []string {
	text := normalizeMarkdownTabs(strings.TrimSuffix(string(line), "\r"))
	prefix := mdIndent(display.transcriptIndent()+display.CodeBlockIndent, m.style.token)
	rows := wrapCodeLine(text, max(1, m.width-1), prefix, display.SoftWrap)
	return serializeMarkdownRows(rows, m.palette, m.noColor)
}

func (m *MarkdownStream) commitFenceEnd(stable *[]string) {
	if !m.fenceHasLine {
		m.commitCodeLine(nil, stable)
	}
	m.commitFenceRow("```", stable)
}

// Inspection facts belong to one parse, not the pooled parser.
type markdownReferenceProbe struct {
	gmparser.Context
	missing, defined bool
}

func (p *markdownReferenceProbe) Reference(label string) (gmparser.Reference, bool) {
	ref, ok := p.Context.Reference(label)
	p.missing = p.missing || !ok
	return ref, ok
}

func (p *markdownReferenceProbe) AddReference(ref gmparser.Reference) {
	p.Context.AddReference(ref)
	p.defined = true
}

func markdownCanInspectLeaf(source []byte) bool {
	if bytes.ContainsAny(source, "[]<>\t") {
		return true
	}
	if !bytes.ContainsRune(source, '|') {
		return false
	}
	// If the last line contains a pipe, the table can still be the final
	// block. Wait for the normal boundary check or a later leaf.
	last := bytes.TrimSuffix(source, []byte{'\n'})
	last = last[bytes.LastIndexByte(last, '\n')+1:]
	return !bytes.ContainsRune(last, '|')
}

// A real blank after a top-level leaf can release the preceding blocks too.
// An open container (such as a loose list) cannot prove closure this way.
func (m *MarkdownStream) settleThroughLeaf(source []byte, stable *[]string) bool {
	probe := &markdownReferenceProbe{Context: gmparser.NewContext()}
	doc, input := parseMarkdown(string(source), gmparser.WithContext(probe))
	if probe.defined || probe.missing {
		m.fallbackNoResume = true
		m.nextInspection = maxMarkdownActiveSource + 1
		return false
	}
	switch doc.LastChild().(type) {
	case *ast.Paragraph, *ast.Heading:
	default:
		// Bound repeated inspections inside an open block.
		m.nextInspection = 2 * len(source)
		return false
	}
	m.commitParsedBlock(doc, input, stable)
	return true
}

func (m *MarkdownStream) commitBlock(source []byte, stable *[]string) {
	if len(bytes.TrimLeft(source, " \t\n")) == 0 {
		return
	}
	doc, input := parseMarkdown(string(source))
	m.commitParsedBlock(doc, input, stable)
}

// plainParagraph returns the parser input only when inline rendering would
// leave the whole body unchanged. Input is already normalized for the parser.
func plainParagraph(doc ast.Node, input []byte) []byte {
	paragraph, ok := doc.FirstChild().(*ast.Paragraph)
	if !ok || paragraph.NextSibling() != nil {
		return nil
	}
	body := bytes.TrimSuffix(input, []byte{'\n'})
	if len(body) == 0 {
		return nil
	}
	for _, b := range body {
		// Backslash escapes punctuation, ampersand can introduce an entity,
		// and the inline renderer handles tilde strikethrough after parsing.
		if !printableASCII(b) || b == '\\' || b == '&' || b == '~' {
			return nil
		}
	}
	offset := 0
	for child := paragraph.FirstChild(); child != nil; child = child.NextSibling() {
		text, ok := child.(*ast.Text)
		if !ok || text.SoftLineBreak() || text.HardLineBreak() {
			return nil
		}
		segment := text.Segment
		if segment.Start != offset || segment.Stop <= offset || segment.Stop > len(body) || segment.Padding != 0 || segment.ForceNewline {
			return nil
		}
		offset = segment.Stop
	}
	if offset != len(body) {
		return nil
	}
	return body
}

func (m *MarkdownStream) commitParsedBlock(doc ast.Node, input []byte, stable *[]string) {
	indent := m.display.transcriptIndent()
	var plain []byte
	if m.noColor && m.display.SoftWrap {
		plain = plainParagraph(doc, input)
	}
	var rows []StyledRow
	if plain == nil {
		rows = renderParsedMarkdownRows(doc, input, m.width, m.style, m.display, indent)
	}
	if plain == nil && len(rows) == 0 {
		return
	}
	// A transformed table can lose the preceding blank flag.
	if m.needsSeparator && (!m.gapRequiresBlank || doc.FirstChild().HasBlankPreviousLines()) {
		*stable = append(*stable, "")
	}
	if plain != nil {
		*stable = append(*stable, indent+string(plain))
	} else {
		*stable = append(*stable, serializeMarkdownRows(rows, m.palette, m.noColor)...)
	}
	m.gapRequiresBlank = !markdownAddsSpacingAfter(doc.LastChild(), nil)
	m.needsSeparator = true
	m.seenOutput = true
}

func (m *MarkdownStream) enterFallback(stable *[]string) {
	// Fallback renders even a line of spaces literally. A block that
	// resumes afterwards is never the entire reply.
	m.hasContent = true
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
	m.fallbackCandidate = m.candidateStart >= 0 && m.candidateEnd == m.lineStart
	if m.fenceByte != 0 {
		// The oversized code line supplies the body of this rendered fence.
		m.fenceHasLine = true
	} else {
		m.fallbackNoResume = m.fallbackNoResume || markdownHasReferenceCandidate(m.pending)
	}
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
		text = text[newline+1:]
		if !m.fallbackRetired && m.fallbackCandidate && m.canStartBlock([]byte(line)) {
			m.fallback = false
			m.fallbackCandidate = false
			m.needsSeparator = false // fallback already emitted the blank line
			m.clearFallbackLine()
			m.resetBlockState()
			m.pending = appendOwnedBytes(m.pending, []byte(line))
			m.pending = appendOwnedBytes(m.pending, []byte{'\n'})
			m.processNormalLine(stable)
			return text
		}
		retired := m.fallbackRetired
		if !retired || line != "" {
			m.appendRawFallbackLine(line, stable)
		}
		if m.fenceByte != 0 {
			closed := !retired && isMarkdownFenceClose([]byte(line), m.fenceByte, m.fenceLen)
			m.clearFallbackLine()
			if closed && !m.fallbackNoResume {
				m.fallback = false
				m.needsSeparator = true
				m.fallbackCandidate = false
				m.resetBlockState()
				return text
			}
			if closed {
				m.fenceByte, m.fenceLen = 0, 0
			}
			continue
		}
		// Only the complete line can prove a blank or start a tracked
		// fence. A retired prefix can only rule out resumption.
		m.fallbackCandidate = !retired && markdownBlank([]byte(line))
		if retired {
			prefix := normalizeMarkdownTabs(string(m.fallbackLineStart))
			m.noteBlockShape([]byte(prefix))
			_, _, fence := markdownFenceStart([]byte(prefix))
			m.fallbackNoResume = m.fallbackNoResume || fence || strings.ContainsAny(line, "[<>")
		} else if !m.fallbackCandidate {
			shape := []byte(normalizeMarkdownTabs(line))
			m.noteBlockShape(shape)
			if marker, count, ok := markdownFenceStart(shape); ok {
				if shape[0] == marker && (marker != '`' || !bytes.ContainsRune(shape[count:], '`')) {
					m.fenceByte, m.fenceLen = marker, count
				} else {
					m.fallbackNoResume = true
				}
			}
		}
		m.clearFallbackLine()
	}
	return nil
}

func (m *MarkdownStream) canStartBlock(nextLine []byte) bool {
	if m.fallbackNoResume || m.fenceByte != 0 || len(nextLine) == 0 || nextLine[0] == ' ' || nextLine[0] == '\t' {
		return false
	}
	if m.indentedCode && markdownContentIndent(nextLine) >= 4 {
		return false
	}
	// A marker at column zero can continue a list that started indented.
	if m.inList && markdownListMarker(nextLine) {
		return false
	}
	return !(m.inQuote && markdownQuoteLine(nextLine))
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
	b.variable = false
	if len(b.data) < maxMarkdownActiveSource {
		b.data = b.data[:0]
	}
}

func (b *fallbackBuffer) appendOwned(src []byte) {
	if len(src) == 0 {
		return
	}
	if !b.variable {
		for _, c := range src {
			if !printableASCII(c) {
				b.variable = true
				break
			}
		}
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
		variable := b.variable
		b.clear()
		// Retiring the last stored rune does not end the source line.
		b.variable = variable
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
		m.fallbackRetired = true
		if m.fenceByte == 0 && strings.ContainsAny(row, "[<>") {
			m.fallbackNoResume = true
		}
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
	if end == len(view) {
		// The ring can end mid-rune. The next append owns the rest of
		// that rune; never send the incomplete suffix to the sanitizer.
		start := end - 1
		for start > 0 && !utf8.RuneStart(view[start]) {
			start--
		}
		if !utf8.FullRune(view[start:]) {
			end = start
		}
	}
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
	m.materializeFirstLine()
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
	m.gapRequiresBlank = false
	m.hasContent = false
	m.seenOutput = false
	m.activePreviewLen = 0
	m.sourceSplit = 0
	m.blockGeneration++
	m.tailGeneration = m.blockGeneration
	m.resetBlockState()
}

func (m *MarkdownStream) clearPending() {
	m.deferredLine = false
	m.layout = nil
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
	m.fallbackRetired = false
	secretmem.Wipe(m.fallbackLineStart)
	m.fallbackLineStart = m.fallbackLineStart[:0]
}

func (m *MarkdownStream) resetBlockState() {
	m.fenceByte, m.fenceLen = 0, 0
	m.fenceHasLine = false
	m.inList, m.inQuote, m.indentedCode = false, false, false
	m.candidateStart, m.candidateEnd = -1, -1
	m.nextInspection = 0
	m.fallbackNoResume = false
}

func (m *MarkdownStream) noteBlockShape(line []byte) {
	m.inList = m.inList || markdownListMarker(line)
	m.inQuote = m.inQuote || markdownQuoteLine(line)
	if !m.inList && markdownContentIndent(line) >= 4 {
		m.indentedCode = true
	}
	if markdownHasReferenceCandidate(line) || markdownRawHTMLStart(line) {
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

func markdownListMarker(line []byte) bool {
	indent := markdownLineIndent(line)
	if indent > 3 || indent >= len(line) {
		return false
	}
	i := indent
	if line[i] == '-' || line[i] == '+' || line[i] == '*' {
		return i+1 == len(line) || line[i+1] == ' ' || line[i+1] == '\t'
	}
	start := i
	for i < len(line) && line[i] >= '0' && line[i] <= '9' && i-start < 9 {
		i++
	}
	return i > start && i < len(line) && (line[i] == '.' || line[i] == ')') &&
		(i+1 == len(line) || line[i+1] == ' ' || line[i+1] == '\t')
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
	marker := line[0]
	count := 0
	for count < len(line) && line[count] == marker {
		count++
	}
	return marker, count, count >= 3
}

func isMarkdownFenceClose(line []byte, marker byte, minimum int) bool {
	// Streamed openers are at column zero. A quoted closer is code content.
	line = []byte(normalizeMarkdownTabs(string(line)))
	trimmed := bytes.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 || len(trimmed) == 0 || trimmed[0] != marker {
		return false
	}
	line = trimmed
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
