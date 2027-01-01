package terminal

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"slices"
	"strings"
	"testing"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/vt"
)

type checkedTerminal struct {
	t      *testing.T
	model  *vt.Emulator
	frames int
}

func (w *checkedTerminal) Write(p []byte) (int, error) {
	n, err := w.model.Write(p)
	w.frames++
	// Check each completed write, not only the final screenshot. The writer is
	// allowed to change its tail but cannot erase the committed marker.
	if !strings.Contains(w.model.String(), "COMMITTED_SENTINEL") && w.model.ScrollbackLen() == 0 {
		w.t.Fatal("committed conversation disappeared in an intermediate frame")
	}
	if w.model.IsAltScreen() {
		w.t.Fatal("application entered alternate screen")
	}
	return n, err
}
func requireSameLiveTerminal(t *testing.T, got, want *vt.Emulator) {
	t.Helper()
	if got.Width() != want.Width() || got.Height() != want.Height() || got.ScrollbackLen() != want.ScrollbackLen() ||
		got.CursorPosition() != want.CursorPosition() || got.CursorHidden() != want.CursorHidden() {
		t.Fatalf("terminal state differs: cursor %v/%v hidden %t/%t scrollback %d/%d", got.CursorPosition(), want.CursorPosition(), got.CursorHidden(), want.CursorHidden(), got.ScrollbackLen(), want.ScrollbackLen())
	}
	requireLiveRows(t, got, want, want.ScrollbackLen()+want.Height())
}

func requireLiveRows(t *testing.T, got, want *vt.Emulator, rows int) {
	t.Helper()
	for y := range rows {
		for x := range want.Width() {
			a, b := liveCell(got, x, y), liveCell(want, x, y)
			if !a.Equal(b) {
				t.Fatalf("styled cell (%d,%d) differs: %#v != %#v", x, y, a, b)
			}
		}
	}
}

func enableTestColor(t *testing.T) {
	t.Helper()
	// Setenv restores the original environment at cleanup. Even an empty
	// NO_COLOR disables styles, so remove it for the styled comparisons.
	t.Setenv("NO_COLOR", "")
	if err := os.Unsetenv("NO_COLOR"); err != nil {
		t.Fatal(err)
	}
}

func TestLiveFence(t *testing.T) {
	enableTestColor(t)
	for _, soft := range []bool{false, true} {
		t.Run(fmt.Sprintf("soft=%t", soft), func(t *testing.T) {
			var models [2]*vt.Emulator
			var wires [2]bytes.Buffer
			var consoles [2]*Console
			var streams [2]*Streamer
			for i := range models {
				models[i] = vt.NewEmulator(80, 24)
				t.Cleanup(func() { models[i].Close() })
				out := io.MultiWriter(models[i], &wires[i])
				c := &Console{Editor: NewEditor(), Out: out, writer: NewWriter(out), SizeFunc: func() (int, int) { return 80, 24 }}
				display := DefaultDisplaySettings()
				display.SoftWrap = soft
				c.SetPresentation(PresentationSnapshot{Display: display, Model: "MODEL"})
				consoles[i] = c
				streams[i] = NewStreamer(StreamOutput{Console: c}, true)
			}
			check := func(phase string) {
				t.Helper()
				requireSameLiveTerminal(t, models[0], models[1])
				for i, model := range models {
					if streams[i].err != nil || consoles[i].Err() != nil || strings.Count(model.String(), "func greet() {") != 1 || model.ScrollbackLen() != 0 {
						t.Fatalf("%s: fence content changed in terminal %d: %q", phase, i, model.String())
					}
				}
			}
			for i, delta := range []string{"~~~go\nfunc greet() {", "\n", "~~~\n"} {
				for j, stream := range streams {
					wires[j].Reset()
					if j == 1 && i > 0 {
						// Suppress promotion without invalidating the control tail.
						consoles[j].writer.prevTailCellWidth = nil
					}
					stream.Delta(delta)
					stream.Flush()
				}
				check(fmt.Sprintf("flush %d", i))
				if i == 1 {
					got, control := wires[0].String(), wires[1].String()
					t.Logf("newline wire: optimized=%d bytes control=%d bytes", len(got), len(control))
					if !strings.Contains(control, "greet") {
						t.Fatal("control did not exercise ordinary append")
					}
					if len(got) >= len(control) || strings.Contains(got, "greet") || strings.Contains(got, "MODEL") {
						t.Error("newline repainted the code line or unchanged footer")
					}
				}
			}
			for _, stream := range streams {
				stream.Close()
			}
			check("close")
			for _, c := range consoles {
				c.Editor.Insert("EDIT")
				c.Draw()
			}
			check("edit")
			if !strings.Contains(models[0].String(), "EDIT") {
				t.Fatal("next edit missing")
			}
		})
	}
}

// liveCell indexes the transcript from the start of scrollback, including
// unused screen padding below the footer as empty cells.
func liveCell(model *vt.Emulator, x, y int) *uv.Cell {
	history := model.ScrollbackLen()
	var cell *uv.Cell
	if y < history {
		cell = model.ScrollbackCellAt(x, y)
	} else if y-history < model.Height() {
		cell = model.CellAt(x, y-history)
	}
	if cell == nil {
		return &uv.EmptyCell
	}
	return cell
}

func TestLivePropertyInterruptedMarkdown(t *testing.T) {
	enableTestColor(t)
	const width, height = 60, 24
	const next = "Plain **bold** *italic* `code` [ref]"
	for _, prefix := range []string{
		"**strong", "*emphasis", "~~strike", "`inline", "[link](url",
		"[ref]: /old\n\ntext", "> quote", "1. item", "a|b\n---|---\nx|",
		"~~~go\npartial", "first\n\n**late", "text\x1b]unfinished",
	} {
		for _, thinking := range []bool{false, true} {
			t.Run(fmt.Sprintf("thinking=%t/%q", thinking, prefix), func(t *testing.T) {
				got, want := vt.NewEmulator(width, height), vt.NewEmulator(width, height)
				defer got.Close()
				defer want.Close()
				c, _, _ := newTestConsole(width, height)
				c.writer = NewWriter(got)
				display := DefaultDisplaySettings()
				c.SetPresentation(PresentationSnapshot{Display: display})
				reason := NewStreamer(ThinkingOutput{Console: c}, false)
				answer := NewStreamer(StreamOutput{Console: c}, false)
				active, style := answer, mdStyle{token: TokenText}
				if thinking {
					active, style = reason, thinkingStyle()
				}
				active.Delta(prefix)
				active.Flush()
				// Escape and retry close both streams. Reuse the same objects,
				// but render the reference messages independently of each other.
				reason.Close()
				answer.Close()
				writeReference := func(source string, style mdStyle) {
					t.Helper()
					rows := renderMarkdownCoreWithStyle(source, width, false, display, style)
					if _, err := want.WriteString(rowsAppend(rows) + "\r\n"); err != nil {
						t.Fatal(err)
					}
				}
				writeReference(Sanitize(prefix)+"\n", style)
				checkNext := func(stream *Streamer, style mdStyle) {
					t.Helper()
					writeReference(next, style)
					stream.Delta(next)
					stream.Flush()
					// The trailing gap appears only after settlement.
					requireLiveRows(t, got, want, want.CursorPosition().Y-1)
					stream.Close()
					requireLiveRows(t, got, want, want.CursorPosition().Y)
				}
				if thinking {
					checkNext(reason, thinkingStyle())
				}
				checkNext(answer, mdStyle{token: TokenText})
				if reason.err != nil || answer.err != nil || c.Err() != nil {
					t.Fatalf("reason=%v answer=%v console=%v", reason.err, answer.err, c.Err())
				}
			})
		}
	}
}

func TestLivePropertyRetainedRedraw(t *testing.T) {
	enableTestColor(t)
	for _, soft := range []bool{false, true} {
		t.Run(fmt.Sprintf("soft=%t", soft), func(t *testing.T) {
			var consoles [2]*Console
			var models [2]*vt.Emulator
			for i := range consoles {
				model := vt.NewEmulator(48, 12)
				t.Cleanup(func() { _ = model.Close() })
				models[i] = model
				c := &Console{Editor: NewEditor(), Out: model, writer: NewWriter(model), SizeFunc: func() (int, int) { return 48, 12 }}
				display := DefaultDisplaySettings()
				display.SoftWrap = soft
				c.SetPresentation(PresentationSnapshot{Display: display, Model: "MODEL"})
				consoles[i] = c
				reason := NewStreamer(ThinkingOutput{Console: c}, true)
				for n := range 12 {
					reason.Delta(fmt.Sprintf("Reason %02d\n\n", n))
					reason.Flush()
				}
				reason.Close()
				answer := NewStreamer(StreamOutput{Console: c}, true)
				answer.Delta("**answer")
				answer.Flush()
				answer.Delta("**\n\nFinal marker")
				answer.Close()
				if i == 1 {
					c.RequestFullRedraw()
					c.Draw()
				}
				if c.Err() != nil || models[i].ScrollbackLen() == 0 {
					t.Fatal("the settled transcript did not reach scrollback")
				}
			}
			check := func() {
				t.Helper()
				a, b := models[0], models[1]
				ca, cb := a.CursorPosition(), b.CursorPosition()
				ah, bh := a.ScrollbackLen(), b.ScrollbackLen()
				// Native appends can scroll old viewport rows before erasing them.
				// Compare logical rows and the cursor relative to the transcript;
				// only unused screen padding below the footer can differ.
				if ca.X != cb.X || ca.Y+ah != cb.Y+bh || a.CursorHidden() || b.CursorHidden() {
					t.Fatalf("cursor differs relative to document: %v + %d, %v + %d", ca, ah, cb, bh)
				}
				requireLiveRows(t, a, b, max(ah, bh)+a.Height())
			}
			check()
			for _, c := range consoles {
				c.Editor.Insert("NEXT_EDIT")
				c.Draw()
			}
			check()
			if !strings.Contains(models[0].String(), "NEXT_EDIT") {
				t.Fatal("the next edit was not drawn")
			}
		})
	}
}

func TestLivePromotionRejectsUncertainLeadingRows(t *testing.T) {
	for _, tc := range []struct {
		name, row, appendText        string
		width, height, cells, cursor int
		invalidate                   bool
	}{
		{"restyled", "text", "\x1b[1mtext\x1b[0m\r\n", 10, 5, 4, 2, false},
		{"partial", "text", "text", 10, 5, 4, 2, false},
		{"line feed only", "text", "text\n", 10, 5, 4, 2, false},
		{"different second row", "text", "text\r\nother\r\n", 10, 5, 4, 2, false},
		{"resize", "text", "text\r\n", 11, 5, 4, 2, false},
		{"height change", "text", "text\r\n", 10, 6, 4, 2, false},
		{"clipped", "text", "text\r\n", 10, 2, 4, 2, false},
		{"right edge", "text", "text\r\n", 10, 5, 10, 2, false},
		{"serialized right edge", "\x1b[1mtext\x1b[0m", "\x1b[1mtext\x1b[0m\r\n", 10, 5, 4, 2, false},
		{"tab", "a\tb", "a\tb\r\n", 10, 5, 3, 2, false},
		{"unknown width", "text", "text\r\n", 10, 5, -1, 2, false},
		{"at cursor", "text", "text\r\n", 10, 5, 4, 0, false},
		{"invalid cursor", "text", "text\r\n", 10, 5, 4, 3, false},
		{"invalidated", "text", "text\r\n", 10, 5, 4, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got, want bytes.Buffer
			a, b := NewWriter(&got), NewWriter(&want)
			initial := Frame{Tail: []string{tc.row, "text", ">"}, CursorRow: tc.cursor, Width: 10, Height: 5}
			if tc.name == "clipped" {
				initial.Height = tc.height
			}
			if tc.cells >= 0 {
				initial.TailCellWidth = []int{tc.cells, 4, 1}
			}
			for _, writer := range []*Writer{a, b} {
				if err := writer.Emit(initial); err != nil {
					t.Fatal(err)
				}
				if tc.invalidate {
					writer.InvalidateTail()
				}
			}
			got.Reset()
			want.Reset()
			b.prevTailCellWidth = nil
			final := Frame{Append: tc.appendText, Tail: []string{">"}, TailCellWidth: []int{1}, Width: tc.width, Height: tc.height}
			for _, writer := range []*Writer{a, b} {
				if err := writer.Emit(final); err != nil {
					t.Fatal(err)
				}
			}
			if !bytes.Equal(got.Bytes(), want.Bytes()) || len(got.Bytes()) == 0 {
				t.Fatalf("uncertain append did not use ordinary output: %q != %q", got.Bytes(), want.Bytes())
			}
		})
	}
}

func TestLivePromotionUsesUpdatedWidthWithoutWrite(t *testing.T) {
	var wire bytes.Buffer
	writer := NewWriter(&wire)
	frame := Frame{Tail: []string{"same", "same", "> ", "footer"}, TailCellWidth: []int{20, 4, 2, 6}, CursorRow: 2, CursorCol: 2, Width: 20, Height: 5}
	if err := writer.Emit(frame); err != nil {
		t.Fatal(err)
	}
	wire.Reset()
	before, _, _, _ := writer.Stats()
	frame.TailCellWidth = []int{4, 4, 2, 6}
	if err := writer.Emit(frame); err != nil {
		t.Fatal(err)
	}
	after, _, _, _ := writer.Stats()
	if wire.Len() != 0 || after != before {
		t.Fatal("width metadata update wrote to the terminal")
	}
	frame.Append = "same\r\nsame\r\n"
	// The caller can reuse both input slices after the unchanged frame.
	frame.Tail[0] = "changed"
	frame.TailCellWidth[0] = 20
	frame.Tail, frame.TailCellWidth = frame.Tail[2:], frame.TailCellWidth[2:]
	frame.CursorRow = 0
	if err := writer.Emit(frame); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(wire.String(), "same") || strings.Contains(wire.String(), "footer") {
		t.Fatalf("corrected widths did not permit promotion: %q", wire.String())
	}
}

func TestLivePropertyEmission(t *testing.T) {
	for _, sourceSeed := range []int64{4107, 92031} {
		for _, scheduleSeed := range []int64{17, 257} {
			t.Run(fmt.Sprintf("%d/%d", sourceSeed, scheduleSeed), func(t *testing.T) {
				source := rand.New(rand.NewSource(sourceSeed))
				text := fmt.Sprintf("item-%02d", source.Intn(100))
				count := 2 + source.Intn(2)
				for _, whole := range []bool{false, true} {
					for _, change := range []string{"match", "restyle", "clip"} {
						// Replaying a single subtest must inject the same fault as the full run.
						schedule := rand.New(rand.NewSource(scheduleSeed))
						// Keep identical repeated rows in the preview. A comparison
						// must use their position and style, not a text search.
						leading := "\x1b[32m" + text + "\x1b[0m"
						rows := make([]string, count)
						for i := range rows {
							rows[i] = leading
						}
						width, height := 32+schedule.Intn(9), count+3
						frame := func(tail []string, cursor int) Frame {
							widths := make([]int, len(tail))
							for i, row := range tail {
								widths[i] = CellWidth(Sanitize(row))
							}
							return Frame{Tail: tail, TailCellWidth: widths, CursorRow: cursor, CursorCol: schedule.Intn(3), Width: width, Height: height}
						}
						chrome := []string{"", "> ", "MODEL"}
						initial := frame(slices.Concat(rows, chrome), count+1)
						initial.HideCursor = schedule.Intn(2) == 0
						operations := []Frame{initial}
						for start := 0; start < count; {
							end := count
							if !whole {
								end = min(count, start+1+schedule.Intn(2))
							}
							settled := slices.Clone(rows[start:end])
							if start == 0 {
								switch change {
								case "restyle":
									settled[0] = "\x1b[1m" + text + "\x1b[0m"
								case "clip":
									// This row entered history without fitting in the preview.
									settled = append([]string{"outside preview"}, settled...)
								}
							}
							next := frame(slices.Concat(rows[end:], chrome), count-end+1)
							next.Append = rowsAppend(settled)
							operations = append(operations, next)
							start = end
						}
						width += 3
						height--
						redraw := frame(chrome, 1)
						redraw.FullRedraw = true
						for _, op := range operations[1:] {
							redraw.DocumentRows = append(redraw.DocumentRows, strings.Split(strings.TrimSuffix(op.Append, "\r\n"), "\r\n")...)
						}
						redraw.ShowCursor = true
						edit := frame([]string{"", "> next", "MODEL"}, 1)
						operations = append(operations, redraw, edit)
						name := fmt.Sprintf("whole=%t/%s", whole, change)
						t.Run(name, func(t *testing.T) {
							checkLiveEmissionSchedule(t, text, operations, change != "match", schedule)
						})
					}
				}
			})
		}
	}
}

func checkLiveEmissionSchedule(t *testing.T, text string, operations []Frame, rejectFirst bool, schedule *rand.Rand) {
	t.Helper()
	t.Logf("source=%q operations=%+v", text, operations)
	type output struct {
		model  *vt.Emulator
		wire   bytes.Buffer
		writer *Writer
	}
	newOutput := func() *output {
		o := &output{model: vt.NewEmulator(operations[0].Width, operations[0].Height)}
		t.Cleanup(func() { o.model.Close() })
		o.writer = NewWriter(io.MultiWriter(o.model, &o.wire))
		return o
	}
	prepare := func(o *output, f Frame, control bool) {
		o.wire.Reset()
		if o.model.Width() != f.Width || o.model.Height() != f.Height {
			o.model.Resize(f.Width, f.Height)
		} else if control && f.Append != "" {
			o.writer.prevTailCellWidth = nil
		}
	}
	got, want := newOutput(), newOutput()
	wires := [2][]string{}
	for i, f := range operations {
		for mode, o := range []*output{got, want} {
			prepare(o, f, mode == 1)
			if err := o.writer.Emit(f); err != nil {
				t.Fatalf("operation %d: %v", i, err)
			}
			wires[mode] = append(wires[mode], o.wire.String())
		}
		t.Logf("compare after operation %d", i)
		requireSameLiveTerminal(t, got.model, want.model)
		if f.Append != "" {
			if !strings.Contains(want.wire.String(), text) || strings.Contains(got.wire.String(), text) != (i == 1 && rejectFirst) {
				t.Fatalf("operation %d: wrong promotion decision", i)
			}
		}
	}
	// Replay to a generated append and stop on the write error. Its accepted
	// bytes must match that same writer's successful wire, not the other mode.
	failedStep := 1 + schedule.Intn(len(operations)-3)
	for mode, frames := range wires {
		o := newOutput()
		for _, f := range operations[:failedStep] {
			prepare(o, f, mode == 1)
			if err := o.writer.Emit(f); err != nil {
				t.Fatal(err)
			}
		}
		prepare(o, operations[failedStep], mode == 1)
		before := *o.writer
		before.prevTail = slices.Clone(before.prevTail)
		before.prevTailCellWidth = slices.Clone(before.prevTailCellWidth)
		wire := frames[failedStep]
		offset := schedule.Intn(len(wire) + 1)
		fault := &frameWriteFault{left: offset, fail: io.ErrClosedPipe}
		o.writer.Out = fault
		t.Logf("fault at operation %d mode=%d offset=%d", failedStep, mode, offset)
		if err := o.writer.Emit(operations[failedStep]); !errors.Is(err, io.ErrClosedPipe) || fault.accepted.String() != wire[:offset] {
			t.Fatalf("operation %d: accepted bytes or error differs, got %v", failedStep, err)
		}
		w := o.writer
		if !slices.Equal(w.prevTail, before.prevTail) || !slices.Equal(w.prevTailCellWidth, before.prevTailCellWidth) ||
			w.prevWidth != before.prevWidth || w.prevHeight != before.prevHeight || w.prevCursorRow != before.prevCursorRow || w.prevCursorCol != before.prevCursorCol || w.invalidTail != (offset > 0) {
			t.Fatal("failed operation advanced the saved snapshot")
		}
	}
}

func TestMaintainedVTIntermediateFramesAndScrollback(t *testing.T) {
	model := vt.NewEmulator(40, 8)
	defer model.Close()
	model.WriteString("COMMITTED_SENTINEL\r\n")
	out := &checkedTerminal{t: t, model: model}
	c := &Console{Editor: NewEditor(), Out: out, writer: NewWriter(out), decoder: NewDecoder()}
	c.Draw()
	c.Editor.Insert("hello e\u0301 界 🌍")
	c.Draw()
	c.Editor.MoveLeft()
	c.Editor.Backspace()
	c.Draw()
	c.Editor.Insert("\nsecond\nthird")
	c.Draw()
	c.Editor.DocStart()
	c.Draw()
	c.Handle(Input{Key: []byte{'\r'}}, false)
	c.Draw()
	for i := 0; i < 30; i++ {
		fmt.Fprintf(RawOutput{W: c}, "committed line %02d\n", i)
		c.Draw()
	}
	if model.ScrollbackLen() == 0 {
		t.Fatal("no native scrollback")
	}
	found := false
	for y := 0; y < model.ScrollbackLen(); y++ {
		var line strings.Builder
		for x := 0; x < 40; x++ {
			if cell := model.ScrollbackCellAt(x, y); cell != nil {
				line.WriteString(cell.Content)
			}
		}
		if strings.Contains(line.String(), "COMMITTED_SENTINEL") {
			found = true
		}
	}
	if !found {
		t.Fatal("committed sentinel lost from scrollback")
	}
	model.Resize(20, 5)
	c.Draw()
	model.Resize(40, 8)
	c.Draw()
	if out.frames > 100 {
		t.Fatal("unexpected frame storm")
	}
}

func TestMaintainedVTResizeKeepsActiveDraftAndCommittedHistory(t *testing.T) {
	model := vt.NewEmulator(80, 24)
	defer model.Close()
	width, height := 80, 24
	c := &Console{Editor: NewEditor(), Out: model, writer: NewWriter(model), SizeFunc: func() (int, int) { return width, height }}
	c.SetPresentation(PresentationSnapshot{WorkingDirectory: "/work", Model: "model", NoColor: true})
	fmt.Fprintln(RawOutput{W: c}, "COMMITTED_SENTINEL")
	c.Editor.Insert("resize-draft")
	c.Draw()
	for _, size := range [][2]int{{120, 40}, {80, 24}, {60, 16}, {40, 12}, {20, 6}, {80, 24}} {
		width, height = size[0], size[1]
		model.Resize(width, height)
		c.Draw()
		if !strings.Contains(model.String(), "resize-draft") {
			t.Fatalf("resize to %dx%d hid the active draft: %q", width, height, model.String())
		}
		sentinel := strings.Contains(model.String(), "COMMITTED_SENTINEL")
		for y := 0; y < model.ScrollbackLen() && !sentinel; y++ {
			var line strings.Builder
			for x := 0; x < width; x++ {
				if cell := model.ScrollbackCellAt(x, y); cell != nil {
					line.WriteString(cell.Content)
				}
			}
			sentinel = strings.Contains(line.String(), "COMMITTED_SENTINEL")
		}
		if !sentinel {
			t.Fatalf("resize to %dx%d lost the committed sentinel", width, height)
		}
	}
}

func TestMaintainedVTTallPickerShrinkRedrawsOwnedTail(t *testing.T) {
	model := vt.NewEmulator(80, 24)
	defer model.Close()
	width, height := 80, 24
	c := &Console{Editor: NewEditor(), Out: model, writer: NewWriter(model), SizeFunc: func() (int, int) { return width, height }}
	c.SetPresentation(PresentationSnapshot{WorkingDirectory: "/work", Model: "model", NoColor: true})
	fmt.Fprintln(RawOutput{W: c}, "COMMITTED_SENTINEL")
	for _, size := range [][2]int{{120, 40}, {80, 24}, {60, 16}, {40, 12}, {20, 6}, {80, 24}} {
		width, height = size[0], size[1]
		model.Resize(width, height)
		rows := make([]string, min(13, EditorComponentRowBudget(height)))
		for i := range rows {
			rows[i] = fmt.Sprintf("choice-%02d", i)
		}
		rows[len(rows)/2] = "→ selected"
		c.SetPickerRows(rows)
		c.Draw()
		visible := model.String()
		if !strings.Contains(visible, "→ selected") || !strings.Contains(visible, "model") {
			t.Fatalf("resize to %dx%d hid selected row/footer: %q", width, height, visible)
		}
		pos := model.CursorPosition()
		if pos.Y <= 0 || pos.Y >= height-1 {
			t.Fatalf("resize to %dx%d lost editor cursor: %+v screen=%q", width, height, pos, visible)
		}
		found := strings.Contains(visible, "COMMITTED_SENTINEL")
		for y := 0; y < model.ScrollbackLen() && !found; y++ {
			var line strings.Builder
			for x := 0; x < width; x++ {
				if cell := model.ScrollbackCellAt(x, y); cell != nil {
					line.WriteString(cell.Content)
				}
			}
			found = strings.Contains(line.String(), "COMMITTED_SENTINEL")
		}
		if !found {
			t.Fatalf("resize to %dx%d erased committed history", width, height)
		}
	}
}

func TestMaintainedVTResizeUsesCursorReportWithoutScrolling(t *testing.T) {
	model := vt.NewEmulator(80, 24)
	defer model.Close()
	model.WriteString("COMMITTED_SENTINEL\r\n")
	var trace bytes.Buffer
	writer := NewWriter(io.MultiWriter(model, &trace))
	oldTail := []string{"", strings.Repeat("─", 79), "draft", "footer"}
	if err := writer.Emit(Frame{Tail: oldTail, CursorRow: 2, CursorCol: 3, Width: 80, Height: 24}); err != nil {
		t.Fatal(err)
	}
	model.Resize(80, 6)
	cursor := model.CursorPosition()
	writer.InvalidateTail()
	writer.SetResizeCursorPosition(cursor.Y, cursor.X)
	trace.Reset()
	newTail := []string{"", strings.Repeat("─", 79), "draft", "footer"}
	if err := writer.Emit(Frame{Tail: newTail, CursorRow: 2, CursorCol: 3, Width: 80, Height: 6}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(trace.String(), "\r\n") {
		t.Fatalf("resize redraw used line feeds: %q", trace.String())
	}
	visible := model.String()
	if !strings.Contains(visible, "draft") {
		t.Fatalf("resize lost active tail: %q", visible)
	}
	foundSentinel := strings.Contains(visible, "COMMITTED_SENTINEL")
	for y := 0; y < model.ScrollbackLen() && !foundSentinel; y++ {
		var line strings.Builder
		for x := 0; x < 80; x++ {
			if cell := model.ScrollbackCellAt(x, y); cell != nil {
				line.WriteString(cell.Content)
			}
		}
		foundSentinel = strings.Contains(line.String(), "COMMITTED_SENTINEL")
	}
	if !foundSentinel {
		t.Fatalf("resize lost committed history: screen=%q scrollback=%d", visible, model.ScrollbackLen())
	}
	if got := model.CursorPosition(); got.Y != cursor.Y {
		t.Fatalf("cursor row after resize = %d, want %d: %q", got.Y, cursor.Y, model.String())
	}
}

func TestMaintainedVTResizeReportClearsTailShrink(t *testing.T) {
	model := vt.NewEmulator(80, 24)
	defer model.Close()
	model.WriteString("COMMITTED_SENTINEL\r\n")
	writer := NewWriter(model)
	oldTail := []string{"", strings.Repeat("─", 79), "draft", "old-footer", "old-status"}
	if err := writer.Emit(Frame{Tail: oldTail, CursorRow: 2, CursorCol: 3, Width: 80, Height: 24}); err != nil {
		t.Fatal(err)
	}
	model.Resize(80, 8)
	cursor := model.CursorPosition()
	writer.InvalidateTail()
	writer.SetResizeCursorPosition(cursor.Y, cursor.X)
	newTail := []string{"", strings.Repeat("─", 79), "draft"}
	if err := writer.Emit(Frame{Tail: newTail, CursorRow: 2, CursorCol: 3, Width: 80, Height: 8}); err != nil {
		t.Fatal(err)
	}
	visible := model.String()
	if strings.Contains(visible, "old-footer") || strings.Contains(visible, "old-status") {
		t.Fatalf("stale tail rows remain after CPR redraw: %q", visible)
	}
	if !strings.Contains(visible, "draft") || !strings.Contains(visible, "COMMITTED_SENTINEL") {
		t.Fatalf("CPR redraw lost draft or committed output: %q", visible)
	}
	if got := model.CursorPosition(); got.Y != cursor.Y {
		t.Fatalf("cursor row after tail shrink = %d, want %d", got.Y, cursor.Y)
	}
}

func TestMaintainedVTInvalidatedTailShrinkErasesOldTail(t *testing.T) {
	model := vt.NewEmulator(40, 8)
	defer model.Close()
	model.WriteString("COMMITTED_SENTINEL\r\n")
	writer := NewWriter(model)
	if err := writer.Emit(Frame{Tail: []string{"row0", "row1", "row2", "row3", "row4"}}); err != nil {
		t.Fatal(err)
	}
	writer.InvalidateTail()
	if err := writer.Emit(Frame{Tail: []string{"new0", "new1"}}); err != nil {
		t.Fatal(err)
	}
	visible := model.String()
	if strings.Contains(visible, "row2") || strings.Contains(visible, "row3") || strings.Contains(visible, "row4") {
		t.Fatalf("stale rows retained after tail shrink: %q", visible)
	}
}

func TestMaintainedVTInvalidatedAppendErasesOnlyOldTailSuffixes(t *testing.T) {
	model := vt.NewEmulator(40, 8)
	defer model.Close()
	model.WriteString("COMMITTED_SENTINEL\r\n")
	writer := NewWriter(model)
	if err := writer.Emit(Frame{Tail: []string{"stale-long-picker-row", "stale-long-footer"}}); err != nil {
		t.Fatal(err)
	}
	writer.InvalidateTail()
	if err := writer.Emit(Frame{Append: "short\r\nnext\r\n", Tail: []string{"draft"}}); err != nil {
		t.Fatal(err)
	}
	visible := model.String()
	if strings.Contains(visible, "stale") || !strings.Contains(visible, "COMMITTED_SENTINEL\nshort\nnext\ndraft") {
		t.Fatalf("invalidated append corrupted committed rows or retained chrome: %q", visible)
	}
}

func TestMaintainedVTOverwriteEraseWrapAndCursor(t *testing.T) {
	model := vt.NewEmulator(8, 3)
	defer model.Close()
	model.WriteString("abcde\rXY\x1b[K")
	if !strings.HasPrefix(model.String(), "XY") {
		t.Fatal(model.String())
	}
	model.WriteString("\x1b[2J\x1b[H123456789")
	if model.CellAt(0, 1).Content != "9" {
		t.Fatal("reference VT did not wrap")
	}
	pos := model.CursorPosition()
	if pos.X != 1 || pos.Y != 1 {
		t.Fatalf("cursor: %+v", pos)
	}
	model.WriteString("\x1b[?25l")
	if !model.CursorHidden() {
		t.Fatal("hide cursor ignored")
	}
	model.WriteString("\x1b[?25h")
	if model.CursorHidden() {
		t.Fatal("show cursor ignored")
	}
}
