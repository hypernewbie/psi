package terminal

import (
	"reflect"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/testutil"
)

func TestTranscriptGapUsesCommittedRowsAndPendingFrames(t *testing.T) {
	for _, batched := range []bool{false, true} {
		for _, prefix := range []string{"", "notice\r\n", "notice\r\n\r\n", "notice\r\n\x1b[2m   \x1b[0m\r\n"} {
			vt := testutil.NewVTModel(50, 20)
			c := &Console{Editor: NewEditor(), Out: vtFeed{vt}, writer: NewWriter(vtFeed{vt}), SizeFunc: func() (int, int) { return 50, 20 }}
			c.SetPresentation(PresentationSnapshot{NoColor: true})
			c.Draw()
			if batched {
				c.BeginFrame()
			}
			c.Write([]byte(prefix))
			if err := c.EnsureTranscriptGap(); err != nil {
				t.Fatal(err)
			}
			if err := c.EnsureTranscriptGap(); err != nil {
				t.Fatal(err)
			}
			c.Write([]byte("NEXT_BLOCK\r\n"))
			if batched {
				if err := c.EndFrame(); err != nil {
					t.Fatal(err)
				}
			}
			rows := append(append([]string{}, vt.Scrollback...), strings.Split(vt.Text(), "\n")...)
			next := -1
			for i, row := range rows {
				if row == "NEXT_BLOCK" {
					next = i
				}
			}
			want := 2
			if prefix == "" {
				want = 0
			}
			if next != want {
				t.Fatalf("gap count changed for %q batch=%v: %q", prefix, batched, rows)
			}
		}
	}
}

func TestEditorTopBorderKeepsConstantLeadingSpacer(t *testing.T) {
	// Pi's widgetContainerAbove always holds one Spacer row above the editor
	// container (renderWidgetContainer spacerWhenEmpty), so the row directly
	// above the top border is blank in every state, even when the committed
	// transcript or an active fragment ends without padding of its own.
	border := func(rows []string) int {
		for i, row := range rows {
			if strings.Contains(Sanitize(row), "\u2500") {
				return i
			}
		}
		return -1
	}
	check := func(t *testing.T, name string, rows []string, wantBlanks int) {
		t.Helper()
		i := border(rows)
		if i < wantBlanks {
			t.Fatalf("%s: no editor border in %q", name, rows)
		}
		for b := 1; b <= wantBlanks; b++ {
			if strings.TrimSpace(rows[i-b]) != "" {
				t.Fatalf("%s: %d blank row(s) expected above border, got %q", name, wantBlanks, rows)
			}
		}
		if wantBlanks == 0 && strings.TrimSpace(rows[i-1]) != "" {
			t.Fatalf("%s: expected content directly above border, got %q", name, rows)
		}
	}
	newConsole := func(t *testing.T) (*Console, *testutil.VTModel) {
		vt := testutil.NewVTModel(50, 20)
		c := &Console{Editor: NewEditor(), Out: vtFeed{vt}, writer: NewWriter(vtFeed{vt}), SizeFunc: func() (int, int) { return 50, 20 }}
		c.SetPresentation(PresentationSnapshot{NoColor: true})
		return c, vt
	}
	all := func(vt *testutil.VTModel) []string {
		return append(append([]string{}, vt.Scrollback...), strings.Split(vt.Text(), "\n")...)
	}

	t.Run("startup", func(t *testing.T) {
		c, vt := newConsole(t)
		c.Draw()
		check(t, "startup", all(vt), 1)
	})
	t.Run("unpadded committed row", func(t *testing.T) {
		c, vt := newConsole(t)
		c.Draw()
		c.Write([]byte("tool row\r\n"))
		rows := all(vt)
		check(t, "committed", rows, 1)
		if !strings.Contains(rows[border(rows)-2], "tool row") {
			t.Fatalf("spacer duplicated padding above tool row: %q", rows)
		}
	})
	t.Run("streaming fragment", func(t *testing.T) {
		c, vt := newConsole(t)
		c.Draw()
		c.MarkdownWrite([]byte("streaming answer"))
		rows := all(vt)
		check(t, "streaming", rows, 1)
		if !strings.Contains(rows[border(rows)-2], "streaming answer") {
			t.Fatalf("fragment does not sit directly above the spacer: %q", rows)
		}
	})
	t.Run("thinking row", func(t *testing.T) {
		c, vt := newConsole(t)
		c.Draw()
		c.SetThinking(true)
		c.Draw()
		check(t, "thinking", all(vt), 1)
	})
	t.Run("completion rows", func(t *testing.T) {
		c, vt := newConsole(t)
		c.Draw()
		c.Editor.Insert("/")
		c.RefreshCompletion()
		c.Draw()
		check(t, "completion", all(vt), 1)
	})
	t.Run("search picker", func(t *testing.T) {
		c, vt := newConsole(t)
		c.Draw()
		c.SetPickerRows([]string{"one", "two"})
		c.Draw()
		check(t, "picker", all(vt), 1)
	})
	t.Run("choice picker", func(t *testing.T) {
		c, vt := newConsole(t)
		c.Draw()
		c.SetPickerChoiceRows([]string{"one", "two"})
		c.Draw()
		check(t, "choice", all(vt), 1)
	})
	t.Run("settled message keeps its own pad plus spacer", func(t *testing.T) {
		c, vt := newConsole(t)
		c.Draw()
		stream := NewStreamer(StreamOutput{Console: c}, true)
		stream.Delta("answer")
		stream.Close()
		check(t, "settled", all(vt), 2)
	})
}

func TestWhitespaceOnlyMarkdownDoesNotAddTranscriptGaps(t *testing.T) {
	for _, text := range []string{"", " ", "\n\n", " \r\n\t "} {
		t.Run(strings.ReplaceAll(text, "\n", "NL"), func(t *testing.T) {
			vt := testutil.NewVTModel(60, 20)
			c := &Console{Editor: NewEditor(), Out: vtFeed{vt}, writer: NewWriter(vtFeed{vt}), SizeFunc: func() (int, int) { return 60, 20 }}
			c.SetPresentation(PresentationSnapshot{NoColor: true})
			c.Draw()
			// Tool rows, not raw command output: raw text has its own rule,
			// which opens a gap before content (see
			// TestCommandReplyOpensGapBeforeContentOnly).
			_ = c.AppendTranscriptBlock(DocumentBlock{Kind: DocumentTool, ToolName: "FIRST_TOOL", ToolState: "done"})
			stream := NewStreamer(StreamOutput{Console: c}, true)
			stream.Delta(text)
			stream.Flush()
			if text == "\n\n" {
				c.RequestFullRedraw()
				c.Draw()
			}
			stream.Close()
			stream.Close()
			_ = c.AppendTranscriptBlock(DocumentBlock{Kind: DocumentTool, ToolName: "NEXT_TOOL", ToolState: "done"})
			check := func(stage string) {
				t.Helper()
				rows := strings.Split(thinkingVisible(vt), "\n")
				for i := 1; i < len(rows); i++ {
					if strings.Contains(rows[i-1], "FIRST_TOOL") && strings.Contains(rows[i], "NEXT_TOOL") {
						return
					}
				}
				t.Fatalf("%s: expected adjacent tool rows: %q", stage, rows)
			}
			check("close")
			c.RequestFullRedraw()
			c.Draw()
			check("redraw")
		})
	}
}

// A command's reply (raw output or a status message) opens one blank row
// before the conversation content that follows it, so a reply streaming after
// /fast output never sticks to it. Raw output, boundaries, and notices stay
// tight with it, so the banner and startup diagnostics keep their layout.
func TestCommandReplyOpensGapBeforeContentOnly(t *testing.T) {
	rows := func(c *Console, vt *testutil.VTModel) []string {
		return append(append([]string{}, vt.Scrollback...), strings.Split(vt.Text(), "\n")...)
	}
	find := func(t *testing.T, rows []string, want ...string) []int {
		t.Helper()
		indexes := make([]int, len(want))
		for i, needle := range want {
			indexes[i] = -1
			for n, row := range rows {
				if strings.Contains(row, needle) {
					indexes[i] = n
					break
				}
			}
			if indexes[i] < 0 {
				t.Fatalf("row %q missing: %q", needle, rows)
			}
		}
		return indexes
	}
	newConsole := func() (*Console, *testutil.VTModel) {
		vt := testutil.NewVTModel(60, 20)
		c := &Console{Editor: NewEditor(), Out: vtFeed{vt}, writer: NewWriter(vtFeed{vt}), SizeFunc: func() (int, int) { return 60, 20 }}
		c.SetPresentation(PresentationSnapshot{NoColor: true})
		c.Draw()
		return c, vt
	}
	t.Run("streamed reply after a status line", func(t *testing.T) {
		c, vt := newConsole()
		c.Write([]byte("Fast mode off.\r\n"))
		stream := NewStreamer(StreamOutput{Console: c}, true)
		stream.Delta("answer")
		checkGap := func(stage string) {
			t.Helper()
			all := rows(c, vt)
			at := find(t, all, "Fast mode off.", "answer")
			if at[1] != at[0]+2 || strings.TrimSpace(all[at[0]+1]) != "" {
				t.Fatalf("%s: expected one gap before the answer: %q", stage, all)
			}
		}
		stream.Flush()
		checkGap("preview")
		c.RequestFullRedraw()
		c.Draw()
		checkGap("redraw")
		stream.Close()
		checkGap("close")
	})
	t.Run("tool row after a status message", func(t *testing.T) {
		c, vt := newConsole()
		_ = c.AppendTranscriptBlock(DocumentBlock{Kind: DocumentStatus, Text: "Model: gpt-6.3-astra"})
		_ = c.AppendTranscriptBlock(DocumentBlock{Kind: DocumentTool, ToolName: "read", ToolState: "done"})
		all := rows(c, vt)
		at := find(t, all, "Model: gpt-6.3-astra", "read")
		if strings.TrimSpace(all[at[0]+1]) != "" || at[1] != at[0]+2 {
			t.Fatalf("tool row stuck to the status message: %q", all)
		}
	})
	t.Run("raw output and boundaries stay tight", func(t *testing.T) {
		c, vt := newConsole()
		c.Write([]byte("banner line\r\n"))
		c.Write([]byte("hint line\r\n"))
		_ = c.AppendTranscriptBlock(DocumentBlock{Kind: DocumentBoundary, Text: "session"})
		all := rows(c, vt)
		at := find(t, all, "banner line", "hint line", "--- session ---")
		if at[1] != at[0]+1 || at[2] != at[1]+1 {
			t.Fatalf("startup output gained blank rows: %q", all)
		}
	})
	t.Run("a gap block settles the pending blank", func(t *testing.T) {
		c, vt := newConsole()
		c.Write([]byte("Fast mode off.\r\n"))
		// A prompt submission calls EnsureTranscriptGap before its block.
		_ = c.EnsureTranscriptGap()
		_ = c.AppendTranscriptBlock(DocumentBlock{Kind: DocumentUser, Text: "hello"})
		all := rows(c, vt)
		at := find(t, all, "Fast mode off.", "hello")
		if at[1] != at[0]+2 || strings.TrimSpace(all[at[0]+1]) != "" {
			t.Fatalf("prompt after a status line = %q", all)
		}
	})
}

func TestLiveMarkdownFirstFrameUsesReplayDisplay(t *testing.T) {
	for _, noColor := range []bool{false, true} {
		for _, source := range []string{"answer", "```go\ncode\n```", "## Header\n\nfirst\n\nsecond\n"} {
			vt := testutil.NewVTModel(50, 20)
			c := &Console{Editor: NewEditor(), Out: vtFeed{vt}, writer: NewWriter(vtFeed{vt}), SizeFunc: func() (int, int) { return 50, 20 }}
			display := DisplaySettings{OutputPad: 0, CodeBlockIndent: "> ", AutocompleteMaxVisible: 3}
			c.SetPresentation(PresentationSnapshot{NoColor: noColor, Display: display})
			c.Draw()
			stream := NewStreamer(StreamOutput{Console: c}, noColor)
			stream.Delta(source)
			stream.Close()
			want := FormatAssistantMessageWithDisplay(source, 50, noColor, display)
			rows := append(append([]string{}, vt.Scrollback...), strings.Split(vt.Text(), "\n")...)
			for i := range want {
				want[i] = strings.TrimRight(Sanitize(want[i]), " ")
			}
			if len(rows) < len(want) || !reflect.DeepEqual(rows[:len(want)], want) {
				t.Fatalf("live/replay display differs for %q color=%v: got %q want %q", source, !noColor, rows, want)
			}
		}
	}
}
