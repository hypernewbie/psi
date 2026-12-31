package terminal

import (
	"strings"
	"unicode"
	"unicode/utf8"

	pitheme "github.com/hypernewbie/psi/internal/theme"
	"github.com/rivo/uniseg"
	"github.com/yuin/goldmark/ast"
)

// literalLayout describes one identity-mapped paragraph. All offsets are in
// the pending source, not the rendered rows. It never settles Markdown.
type literalLayout struct {
	checked, end int
	stopped      bool
	width        int
	indent       string
	theme        *pitheme.Theme
	noColor      bool
	lines        []literalLine
	cursor       literalCursor
	paint        []string
	first, safe  int
}

type literalLine struct{ start, end int }

type literalCursor struct {
	pos, start, cells int
	word, wordCells   int
	beforeWord        int // end of the preceding word, before separating spaces
}

// literalExtension checks only new text and the lookbehind for a www autolink.
// Return the end of the last non-space cluster without rescanning trailing
// spaces on every append.
func literalExtension(text string, from, end int) (int, bool) {
	for offset, r := range text[from:] {
		at := from + offset
		switch r {
		case ' ':
			continue
		case ',', '!', '?', ';', ':', '，', '。':
		case '.':
			if at >= 3 && strings.EqualFold(text[at-3:at], "www") {
				return 0, false
			}
		default:
			switch {
			case unicode.IsLetter(r), unicode.IsNumber(r), unicode.Is(unicode.So, r):
			// Marks include variation selectors and the combining enclosing
			// keycap. Keep them, emoji modifiers, and ZERO WIDTH JOINER with
			// a base. Leave clusters attached to spaces to the full wrapper.
			case unicode.IsMark(r), r == '\u200d', r >= '\U0001f3fb' && r <= '\U0001f3ff':
				if at == 0 || text[at-1] == ' ' {
					return 0, false
				}
			default:
				return 0, false
			}
		}
		end = at + utf8.RuneLen(r)
	}
	return end, true
}

// Goldmark must confirm one literal span. An unclosed leading strong opener
// can qualify, but any later star ends reuse before it can close that span.
func initialLiteral(text string, style mdStyle) (int, bool) {
	body := strings.TrimPrefix(text, "**")
	first, _ := utf8.DecodeRuneInString(body)
	if !unicode.IsLetter(first) {
		return 0, false
	}
	end, ok := literalExtension(body, 0, 0)
	if !ok {
		return 0, false
	}
	end += len(text) - len(body)
	doc, input := parseMarkdown(text[:end])
	paragraph, ok := doc.FirstChild().(*ast.Paragraph)
	if !ok || paragraph.NextSibling() != nil {
		return 0, false
	}
	spans := renderInlineChildren(paragraph, input, style, false)
	return end, len(spans) == 1 && spans[0] == style.span(text[:end])
}

// previewWindow borrows the visible suffix until the next stream mutation.
// Keep full rendering for anything outside the literal paragraph path.
func (m *MarkdownStream) previewWindow(height int) []string {
	height = max(1, height)
	if m.fallback && !m.fallbackLine.variable && m.fallbackLine.size > 0 && m.width > len(MessageIndent)+1 && !m.needsSeparator {
		return m.asciiFallbackWindow(height)
	}
	cold := func() []string {
		rows := m.DisplayTail()
		return rows[max(0, len(rows)-height):]
	}
	if m.fallback || m.fenceByte != 0 || len(m.pending) == 0 || m.sourceSplit < 0 || m.width < 8 {
		return cold()
	}
	indent := m.display.transcriptIndent()
	limit := m.width - 1 - len(indent) // Leave the final terminal cell clear.
	if limit < 2 {
		return cold()
	}
	text := strings.TrimSuffix(m.Source()[m.sourceSplit:], "\n")
	layout := m.layout
	if layout == nil {
		end, ok := initialLiteral(text, m.style)
		if !ok {
			return cold()
		}
		layout = &literalLayout{end: end, checked: len(text)}
		m.layout = layout
	} else {
		if layout.stopped || layout.checked > len(text) {
			return cold()
		}
		end, ok := literalExtension(text, layout.checked, layout.end)
		if !ok {
			layout.stopped = true
			return cold()
		}
		layout.end, layout.checked = end, len(text)
	}
	if layout.width != m.width || layout.indent != indent {
		*layout = literalLayout{checked: layout.checked, end: layout.end, width: m.width, indent: indent}
	}
	oldSafe := layout.safe
	noColor := colorDisabled(PresentationSnapshot{NoColor: m.noColor})
	if layout.theme != m.palette || layout.noColor != noColor {
		oldSafe = 0
		layout.theme, layout.noColor = m.palette, noColor
	}
	text = text[:layout.end]
	layout.advance(text, limit)
	first := max(0, len(layout.lines)-height)
	rows := layout.materialize(text, first, oldSafe, m.style)
	if m.needsSeparator && len(rows) > 0 && len(rows) < height {
		// The blank line is not part of the paragraph's coordinates.
		return append([]string{""}, rows...)
	}
	return rows
}

// asciiFallbackWindow slices the live ring before joining its spans. Each byte
// is one cell; the literal margin and the last column do not hold source.
func (m *MarkdownStream) asciiFallbackWindow(keep int) []string {
	stride := m.width - len(MessageIndent) - 1
	count := 1 + (m.fallbackLine.size-1)/stride
	skip := max(0, count-keep) * stride
	first, second := m.fallbackLine.parts()
	if skip >= len(first) {
		second = second[skip-len(first):]
		first = nil
	} else {
		first = first[skip:]
	}
	text := joinPreviewSpans(first, second)
	rows := make([]string, 0, min(count, keep))
	for len(text) > 0 {
		end := min(stride, len(text))
		rows = append(rows, MessageIndent+text[:end])
		text = text[end:]
	}
	return rows
}

// Move a word to the next row only when it no longer fits. Split a word wider
// than a row at a grapheme boundary.
func (l *literalLayout) add(c *literalCursor, cluster string, width, limit int) {
	if cluster == " " {
		if c.wordCells != 0 {
			c.beforeWord = c.pos
		}
		c.word = c.pos + 1
		c.wordCells = 0
	} else {
		if c.cells+width > limit {
			if c.word > c.start {
				l.lines = append(l.lines, literalLine{c.start, c.beforeWord})
				c.start, c.cells = c.word, c.wordCells
			} else {
				l.lines = append(l.lines, literalLine{c.start, c.pos})
				c.start, c.word, c.cells, c.wordCells = c.pos, c.pos, 0, 0
			}
		}
		c.wordCells += width
	}
	c.cells += width
	c.pos += len(cluster)
}

// Preview is not EOF. Project the last grapheme on a copy of the cursor. New
// bytes can change its width and the break before its word.
func (l *literalLayout) advance(text string, limit int) {
	l.lines = l.lines[:l.safe]
	state := -1 // uniseg starts a walk at a known grapheme boundary.
	for l.cursor.pos < len(text) {
		cluster, rest, width, next := uniseg.FirstGraphemeClusterInString(text[l.cursor.pos:], state)
		width = mdGraphemeWidth(cluster, width)
		if rest == "" {
			l.safe = len(l.lines)
			preview := l.cursor
			l.add(&preview, cluster, width, limit)
			l.lines = append(l.lines, literalLine{preview.start, preview.pos})
			return
		}
		l.add(&l.cursor, cluster, width, limit)
		state = next
	}
}

func (l *literalLayout) materialize(text string, first, oldSafe int, style mdStyle) []string {
	shared := 0
	if first >= l.first && first < oldSafe {
		shared = copy(l.paint, l.paint[first-l.first:oldSafe-l.first])
	}
	clear(l.paint[shared:])
	l.paint = l.paint[:shared]
	for _, row := range l.lines[first+shared:] {
		body := text[row.start:row.end]
		if l.noColor {
			l.paint = append(l.paint, l.indent+body)
		} else {
			spans := []StyledSpan{{Text: l.indent, Token: style.token}, style.span(body)}
			l.paint = append(l.paint, StyledRow{Spans: spans}.SerializeWithTheme(l.theme, false))
		}
	}
	l.first = first
	return l.paint
}
