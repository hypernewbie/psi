package terminal

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/hypernewbie/psi/internal/secretmem"
)

// Frame represents one inline main-screen update. Ordinary frames append source
// and replace only the bounded active tail; FullRedraw replaces the retained document.
// Content is sanitized before composition. Cursor coordinates are tail-relative.
type Frame struct {
	Append       string
	DocumentRows []string
	FullRedraw   bool
	Tail         []string
	// TailCellWidth carries plain-text cell widths when Tail rows contain
	// trusted presentation SGR. Content width must never count ANSI bytes.
	TailCellWidth []int
	CursorRow     int
	CursorCol     int
	CursorVisible bool
	HideCursor    bool
	ShowCursor    bool
	Height        int
	Width         int
}

// Writer is owned by the application event loop. No other writer may move its cursor.
type Writer struct {
	Out                          io.Writer
	prevTail                     []string
	prevTailCellWidth            []int
	prevCursorRow, prevCursorCol int
	prevWidth, prevHeight        int
	resizeCursorRow              int
	resizeCursorKnown            bool
	writes, frames, bytes        int
	unchanged                    int
	invalidTail                  bool
	frameScratch                 []byte
}

func NewWriter(out io.Writer) *Writer { return &Writer{Out: out} }

// InvalidateTail discards differential row assumptions for the compatibility
// path that redraws only an owned tail. Full-document reflow uses Frame.FullRedraw.
func (w *Writer) InvalidateTail() { w.invalidTail = true }

// SetResizeCursorPosition supplies a cursor position for the owned-tail
// compatibility path. Coordinates are zero-based screen cells.
func (w *Writer) SetResizeCursorPosition(row, _ int) {
	w.resizeCursorRow = max(0, row)
	w.resizeCursorKnown = true
}

func (w *Writer) Stats() (writes, frames, bytes, unchanged int) {
	return w.writes, w.frames, w.bytes, w.unchanged
}

// promotedRows counts complete leading rows that can settle in place. The
// physical cursor must remain in the portion still owned by the tail.
func (w *Writer) promotedRows(f Frame) int {
	if f.Append == "" || w.invalidTail || f.Width <= 0 || f.Height <= 0 ||
		f.Width != w.prevWidth || f.Height != w.prevHeight || len(w.prevTail) > f.Height ||
		len(f.Tail) == 0 || len(f.Tail) > f.Height || w.prevCursorRow >= len(w.prevTail) ||
		f.CursorRow < 0 || f.CursorRow >= len(f.Tail) {
		return 0
	}
	text := f.Append
	for i, old := range w.prevTail {
		if i >= w.prevCursorRow || i >= len(w.prevTailCellWidth) {
			return 0
		}
		cells := w.prevTailCellWidth[i]
		// Even serialized bytes must fit short of the last cell. Some
		// terminals display joined emoji separately, and tabs can expand.
		if cells < 0 || cells >= f.Width || len(old) >= f.Width || strings.ContainsAny(old, "\r\n\t") {
			return 0
		}
		line, rest, complete := strings.Cut(text, "\r\n")
		if !complete || line != old {
			return 0
		}
		if rest == "" {
			return i + 1
		}
		text = rest
	}
	return 0
}

// A frame may contain user input. This append-only buffer wipes any retired
// allocation on growth, which bytes.Buffer does not do.
type frameBytes []byte

func (b *frameBytes) Write(p []byte) (int, error) {
	*b = appendOwnedBytes(*b, p)
	return len(p), nil
}

func (b *frameBytes) WriteString(s string) (int, error) {
	*b = appendOwnedBytes(*b, []byte(s))
	return len(s), nil
}

func (b *frameBytes) WriteByte(c byte) error {
	*b = appendOwnedBytes(*b, []byte{c})
	return nil
}

func (b *frameBytes) Grow(extra int) {
	if len(*b)+extra > cap(*b) {
		next := make(frameBytes, len(*b), len(*b)+extra)
		copy(next, *b)
		secretmem.Wipe((*b)[:cap(*b)])
		*b = next
	}
}

func (w *Writer) takeFrameScratch() frameBytes {
	b := frameBytes(w.frameScratch)
	w.frameScratch = nil
	return b
}

func (w *Writer) retireFrameScratch(b *frameBytes) {
	const maxRetainedFrameBytes = 4 * 1024
	data := *b
	if cap(data) > maxRetainedFrameBytes {
		secretmem.Wipe(data[:cap(data)])
		return
	}
	secretmem.Wipe(data)
	w.frameScratch = data[:0]
}

func (w *Writer) Emit(f Frame) error {
	w.frames++
	if f.FullRedraw {
		return w.emitFullDocument(f)
	}
	if !w.invalidTail && f.Append == "" && f.Width == w.prevWidth && f.Height == w.prevHeight &&
		slices.Equal(w.prevTail, f.Tail) && f.CursorRow == w.prevCursorRow && f.CursorCol == w.prevCursorCol && !f.HideCursor && !f.ShowCursor {
		if !slices.Equal(w.prevTailCellWidth, f.TailCellWidth) {
			w.rememberTailWidths(f)
		}
		w.unchanged++
		return nil
	}
	if w.invalidTail && w.resizeCursorKnown && f.Width > 0 && f.Height > 0 {
		return w.emitResizedFrame(f)
	}
	b := w.takeFrameScratch()
	defer w.retireFrameScratch(&b)
	row, col := w.prevCursorRow, w.prevCursorCol
	move := func(r, c int) {
		if r < row {
			fmt.Fprintf(&b, "\x1b[%dA", row-r)
		} else if r > row {
			fmt.Fprintf(&b, "\x1b[%dB", r-row)
		}
		if c != col || r != row {
			b.WriteByte('\r')
			if c > 0 {
				fmt.Fprintf(&b, "\x1b[%dC", c)
			}
		}
		row, col = r, c
	}
	old := w.prevTail
	invalidated := w.invalidTail
	oldLen := len(old)
	if invalidated && f.Height > 0 && oldLen > f.Height {
		oldLen = f.Height
	}
	staleRows := oldLen
	if n := w.promotedRows(f); n > 0 {
		// Shift the logical origin without moving the physical cursor. Keep
		// the stale row count so a shrinking tail still scrolls as before.
		old = old[n:]
		oldLen -= n
		row -= n
		f.Append = ""

		// Ordinary appends grow the buffer before painting the tail. Reserve
		// space for the rows left to repaint when that append is promoted.
		reserve := 0
		for i, line := range f.Tail {
			if i >= oldLen || line != old[i] {
				reserve += len(line) + len("\x1b[1B\r\x1b[K")
			}
		}
		b.Grow(reserve)
	}
	if invalidated {
		if f.Height > 0 && row >= f.Height {
			row = f.Height - 1
		}
		move(0, 0)
		old = nil
		oldLen = 0
	}
	if f.Append != "" {
		if len(old) > 0 {
			// Remove only the old viewport, never rows preceding its anchor.
			// Erase before row bytes so the new row's surface fill survives.
			for i := len(old) - 1; i > 0; i-- {
				move(i, 0)
				b.WriteString("\x1b[K")
			}
			move(0, 0)
			b.WriteString("\x1b[K")
			if i := strings.IndexByte(f.Append, '\n'); i >= 0 {
				b.WriteString(strings.TrimSuffix(f.Append[:i], "\r"))
				b.WriteString("\r\n")
				b.WriteString(f.Append[i+1:])
			} else {
				b.WriteString(f.Append)
			}
		} else if w.invalidTail {
			// Native reflow may have left old chrome on the rows receiving
			// committed text. Clear each suffix without walking the stale
			// old row count (which can exceed the new viewport height).
			text := strings.ReplaceAll(f.Append, "\r\n", "\n")
			b.WriteString("\x1b[K")
			b.WriteString(strings.ReplaceAll(text, "\n", "\r\n\x1b[K"))
		} else {
			b.WriteString(f.Append)
		}
		old = nil
		oldLen = 0
		row, col = 0, 0
	}
	maxRows := max(max(oldLen, staleRows), len(f.Tail))
	if invalidated && f.Height > 0 && maxRows > f.Height {
		maxRows = f.Height
	}
	for i := 0; i < maxRows; i++ {
		if invalidated && i >= len(f.Tail) {
			continue // Clear stale rows after restoring the new cursor position.
		}
		if !w.invalidTail && i < len(old) && i < len(f.Tail) && old[i] == f.Tail[i] {
			continue
		}
		if i >= oldLen && i > 0 {
			// CSI down clamps at the screen edge. CRLF allocates a new row
			// and lets the terminal scroll naturally instead.
			move(i-1, 0)
			b.WriteString("\r\n")
			row, col = i, 0
		} else {
			move(i, 0)
		}
		if i < oldLen || w.invalidTail {
			b.WriteString("\x1b[K")
		}
		if i < len(f.Tail) {
			b.WriteString(f.Tail[i])
			col = frameTailWidth(f, i)
		}
	}
	if len(f.Tail) > 0 {
		targetCursorRow := f.CursorRow
		if invalidated && f.Height > 0 && targetCursorRow >= f.Height {
			targetCursorRow = f.Height - 1
		}
		// Always use the target column, not a signed column delta.
		if w.invalidTail || !slices.Equal(old, f.Tail) {
			// Keep the initial prompt positioning explicit as well.
			if row != targetCursorRow {
				move(targetCursorRow, 0)
			}
			b.WriteByte('\r')
			if f.CursorCol > 0 {
				fmt.Fprintf(&b, "\x1b[%dC", f.CursorCol)
			}
			row, col = targetCursorRow, f.CursorCol
		} else {
			move(targetCursorRow, f.CursorCol)
		}
	} else if f.Append == "" && len(old) > 0 {
		move(0, 0)
	}
	if invalidated && staleRows > len(f.Tail) {
		b.WriteString("\x1b[s")
		for i := len(f.Tail); i < min(staleRows, maxRows); i++ {
			move(i, 0)
			b.WriteString("\x1b[K")
		}
		b.WriteString("\x1b[u")
	}
	if f.HideCursor {
		b.WriteString("\x1b[?25l")
	}
	if f.ShowCursor {
		b.WriteString("\x1b[?25h")
	}
	if len(b) == 0 {
		w.rememberTail(f)
		w.unchanged++
		return nil
	}
	if changed, err := writeBoundedProgress(w.Out, b); err != nil {
		w.invalidTail = w.invalidTail || changed
		return err
	}
	w.invalidTail = false
	w.writes++
	w.bytes += len(b)
	w.rememberTail(f)
	return nil
}

func (w *Writer) rememberTail(f Frame) {
	// Drop storage from a much larger viewport. Subtract before comparing
	// so a positive height need not fit twice in an int.
	if f.Height <= 0 || cap(w.prevTail)-f.Height > f.Height {
		w.prevTail = slices.Clone(f.Tail)
	} else {
		oldLen := len(w.prevTail)
		w.prevTail = append(w.prevTail[:0], f.Tail...)
		if len(w.prevTail) < oldLen {
			clear(w.prevTail[len(w.prevTail):oldLen])
		}
	}
	w.rememberTailWidths(f)
	w.prevCursorRow, w.prevCursorCol = f.CursorRow, f.CursorCol
	w.prevWidth, w.prevHeight = f.Width, f.Height
}

func (w *Writer) rememberTailWidths(f Frame) {
	if f.Height <= 0 || cap(w.prevTailCellWidth)-f.Height > f.Height {
		w.prevTailCellWidth = slices.Clone(f.TailCellWidth)
		return
	}
	w.prevTailCellWidth = append(w.prevTailCellWidth[:0], f.TailCellWidth...)
}

func (w *Writer) emitFullDocument(f Frame) error {
	width := max(1, f.Width)
	progress := false
	write := func(s string) error {
		changed, err := writeBoundedProgress(w.Out, []byte(s))
		progress = progress || changed
		if err == nil {
			w.bytes += len(s)
		}
		return err
	}
	fail := func(err error) error {
		_ = write("\x1b[?2026l") // Best effort; preserve the first error.
		w.invalidTail = w.invalidTail || progress
		return err
	}
	if err := write("\x1b[?2026h"); err != nil {
		return fail(err)
	}
	// Match Pi's main-screen rebuild: clear the viewport, home the cursor, then
	// erase native scrollback before writing the retained document.
	if err := write("\x1b[2J\x1b[H\x1b[3J"); err != nil {
		return fail(err)
	}
	for _, line := range f.DocumentRows {
		if err := write(line + "\r\n"); err != nil {
			return fail(err)
		}
	}
	tailRows := len(f.Tail)
	if tailRows > 0 {
		for i, line := range f.Tail {
			if err := write(line); err != nil {
				return fail(err)
			}
			if i+1 < tailRows {
				if err := write("\r\n"); err != nil {
					return fail(err)
				}
			}
		}
		cursorRow := min(tailRows-1, max(0, f.CursorRow))
		if delta := tailRows - 1 - cursorRow; delta > 0 {
			if err := write(fmt.Sprintf("\x1b[%dA", delta)); err != nil {
				return fail(err)
			}
		}
		if err := write("\r"); err != nil {
			return fail(err)
		}
		if col := min(width-1, max(0, f.CursorCol)); col > 0 {
			if err := write(fmt.Sprintf("\x1b[%dC", col)); err != nil {
				return fail(err)
			}
		}
	}
	if f.HideCursor {
		if err := write("\x1b[?25l"); err != nil {
			return fail(err)
		}
	}
	if f.ShowCursor {
		if err := write("\x1b[?25h"); err != nil {
			return fail(err)
		}
	}
	if err := write("\x1b[?2026l"); err != nil {
		return fail(err)
	}
	w.invalidTail = false
	w.resizeCursorKnown = false
	w.writes++
	w.rememberTail(f)
	return nil
}

func (w *Writer) emitResizedFrame(f Frame) error {
	width, height := max(1, f.Width), max(1, f.Height)
	oldVisualRows := visualRowsAfterResize(w.prevTail, w.prevTailCellWidth, width)
	oldCursorOffset := visualCursorOffset(w.prevTail, w.prevTailCellWidth, w.prevCursorRow, w.prevCursorCol, width)
	oldAnchor := max(0, w.resizeCursorRow-oldCursorOffset)
	anchor := max(oldAnchor, w.resizeCursorRow-f.CursorRow)
	anchor = min(height-1, anchor)

	b := w.takeFrameScratch()
	defer w.retireFrameScratch(&b)
	cup := func(row, col int) {
		fmt.Fprintf(&b, "\x1b[%d;%dH", row+1, col+1)
	}

	for logicalRow := 0; logicalRow < oldVisualRows; logicalRow++ {
		screenRow := oldAnchor + logicalRow
		if screenRow >= 0 && screenRow < height {
			cup(screenRow, 0)
			b.WriteString("\x1b[K")
		}
	}

	if f.Append != "" {
		appendRow := max(0, oldAnchor)
		if appendRow >= height {
			appendRow = height - 1
		}
		cup(appendRow, 0)
		b.WriteString(f.Append)
		anchor = min(height-1, appendRow+appendVisualRows(f.Append, width))
		if !strings.HasSuffix(f.Append, "\n") {
			anchor = max(appendRow, anchor-1)
		}
	}

	rows := max(oldVisualRows, len(f.Tail))
	for logicalRow := max(0, -anchor); logicalRow < rows; logicalRow++ {
		screenRow := anchor + logicalRow
		if screenRow < 0 || screenRow >= height {
			continue
		}
		cup(screenRow, 0)
		b.WriteString("\x1b[K")
		if logicalRow < len(f.Tail) {
			b.WriteString(f.Tail[logicalRow])
		}
	}

	cursorRow := max(0, min(height-1, anchor+f.CursorRow))
	cursorCol := max(0, min(width-1, f.CursorCol))
	cup(cursorRow, cursorCol)
	if f.HideCursor {
		b.WriteString("\x1b[?25l")
	}
	if f.ShowCursor {
		b.WriteString("\x1b[?25h")
	}
	if changed, err := writeBoundedProgress(w.Out, b); err != nil {
		w.invalidTail = w.invalidTail || changed
		return err
	}
	w.invalidTail = false
	w.resizeCursorKnown = false
	w.writes++
	w.bytes += len(b)
	w.rememberTail(f)
	return nil
}

func visualRowsAfterResize(rows []string, widths []int, width int) int {
	total := 0
	for i, row := range rows {
		cells := CellWidth(Sanitize(row))
		if i < len(widths) {
			cells = widths[i]
		}
		total += max(1, (cells+width-1)/width)
	}
	return total
}

func visualCursorOffset(rows []string, widths []int, cursorRow, cursorCol, width int) int {
	offset := 0
	for i := 0; i < min(cursorRow, len(rows)); i++ {
		cells := CellWidth(Sanitize(rows[i]))
		if i < len(widths) && widths[i] > 0 {
			cells = widths[i]
		}
		offset += max(1, (cells+width-1)/width)
	}
	return offset + max(0, cursorCol)/width
}

func appendVisualRows(text string, width int) int {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	parts := strings.Split(normalized, "\n")
	rows := strings.Count(normalized, "\n")
	for _, part := range parts {
		cells := CellWidth(Sanitize(part))
		if cells > 0 {
			rows += (cells - 1) / width
		}
	}
	return rows
}

func frameTailWidth(f Frame, row int) int {
	if row < len(f.TailCellWidth) {
		return f.TailCellWidth[row]
	}
	return CellWidth(Sanitize(f.Tail[row]))
}
