package terminal

import (
	"bytes"
	"fmt"
	"math/rand"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/hypernewbie/psi/internal/testutil"
)

func renderMarkdownChunks(chunks []string, width int) ([]string, int, *MarkdownStream) {
	stream := NewMarkdownStream(width, true)
	var rows []string
	maxBuffered := 0
	for _, chunk := range chunks {
		stable, _ := stream.Feed(chunk)
		rows = append(rows, stable...)
		if size := stream.BufferedBytes(); size > maxBuffered {
			maxBuffered = size
		}
	}
	rows = append(rows, stream.Finish()...)
	return rows, maxBuffered, stream
}

func TestMarkdownStreamSoftSettlementMatchesRenderer(t *testing.T) {
	display := DefaultDisplaySettings()
	display.SoftWrap = true
	for _, fragments := range [][]string{
		{"plain paragraph"}, {"plain paragraph\n"}, {`an escaped \*`},
		{"a &amp; b"}, {"a **bold** word"}, {"before ~~old~~ after"},
		{"a  \nb"}, {"first\n\n", "second"},
	} {
		source := strings.Join(fragments, "")
		t.Run(source, func(t *testing.T) {
			m := NewMarkdownStream(12, true)
			m.SetDisplay(display)
			want := renderMarkdownCoreWithStyle(Sanitize(source), m.width, true, display, m.style)
			var rows []string
			for _, fragment := range fragments {
				rows = append(rows, m.feedStableBytes([]byte(fragment))...)
			}
			rows = append(rows, m.Finish()...)
			if !slices.Equal(rows, want) {
				t.Fatalf("settled rows = %q, want %q", rows, want)
			}
		})
	}
}

func TestMarkdownStreamDisplayTailUsesUnsettledSuffix(t *testing.T) {
	const tail = "**second paragraph wraps**"
	m := NewMarkdownStream(12, true)
	display := DefaultDisplaySettings()
	display.SoftWrap = true
	m.SetDisplay(display)
	stable := m.feedStableBytes([]byte("first\n\n"))
	stable = append(stable, m.feedStableBytes([]byte(tail))...)
	if want := []string{display.transcriptIndent() + "first"}; !slices.Equal(stable, want) || m.CommittedSource() != "first\n\n" {
		t.Fatalf("first paragraph not settled: rows=%q, committed=%q", stable, m.CommittedSource())
	}
	display.SoftWrap = false
	want := append([]string{""}, renderMarkdownCoreWithStyle(tail, m.width, m.noColor, display, m.style, m.palette)...)
	if got := m.DisplayTail(); !slices.Equal(got, want) {
		t.Fatalf("display tail = %q, want %q", got, want)
	}
}

func TestMarkdownStreamByteIngestion(t *testing.T) {
	const runeText = "界"
	t.Run("split_controls_and_rune", func(t *testing.T) {
		checkMarkdownByteIngestion(t, []string{"A", "\x1b]", "CONTROL_PAYLOAD", "\a", "B\r", "\nC", runeText[:1], runeText[1:]}, "AB\nC界")
	})
	t.Run("interrupted_rune", func(t *testing.T) {
		checkMarkdownByteIngestion(t, []string{runeText[:1], "plain", runeText[1:]}, "plain")
	})
	t.Run("late_bold_closure", func(t *testing.T) {
		checkMarkdownByteIngestion(t, []string{"**late ", "bold", "**"}, "**late bold**")
	})
	t.Run("whitespace", func(t *testing.T) {
		checkMarkdownByteIngestion(t, []string{"   ", "  ", "\u00a0"}, "     \u00a0")
	})
}

func TestMarkdownStreamRebuildAfterBytePreview(t *testing.T) {
	candidate, control := NewMarkdownStream(38, true), NewMarkdownStream(38, true)
	candidate.feedStableBytes([]byte("Plain first line"))
	control.feedStable("Plain first line")
	checkMarkdownBytePreview(t, candidate, control)
	const narrowWidth = 7
	if rows := candidate.rebuildSettled(narrowWidth); len(rows) != 0 {
		t.Fatalf("rebuild settled an unfinished line: %q", rows)
	}
	// Resize the reference without replaying its source. Calling
	// rebuildSettled on both could hide a missed width change.
	control.SetWidth(narrowWidth)
	checkMarkdownBytePreview(t, candidate, control)
	candidate.feedStableBytes([]byte(" continued"))
	control.feedStable(" continued")
	checkMarkdownBytePreview(t, candidate, control)
	got, want := candidate.Finish(), control.Finish()
	if !slices.Equal(got, want) || candidate.TakeFinishedSource() != "Plain first line continued" {
		t.Fatalf("settlement after rebuild = %q, want %q with the complete source", got, want)
	}
}

func checkMarkdownBytePreview(t *testing.T, candidate, control *MarkdownStream) {
	t.Helper()
	if candidate.Source() != control.Source() || candidate.CommittedSource() != control.CommittedSource() || candidate.BufferedBytes() != control.BufferedBytes() {
		t.Fatal("byte ingestion changed source, committed prefix or buffered byte count")
	}
	cold := control.DisplayTail()
	if got := candidate.DisplayTail(); !slices.Equal(got, cold) {
		t.Fatalf("display tail %q, want %q", got, cold)
	}
	checkPreviewSuffix(t, candidate, 5, cold)
}

func checkMarkdownByteIngestion(t *testing.T, fragments []string, wantSource string) {
	t.Helper()
	candidate, control := NewMarkdownStream(38, true), NewMarkdownStream(38, true)
	display := DefaultDisplaySettings()
	display.SoftWrap = true
	candidate.SetDisplay(display)
	control.SetDisplay(display)
	feed := func(fragment string) {
		t.Helper()
		p := []byte(fragment)
		rows := candidate.feedStableBytes(p)
		clear(p) // The caller may reuse the entire borrowed batch immediately.
		wantRows := control.feedStable(fragment)
		if !slices.Equal(rows, wantRows) {
			t.Fatalf("after %q: stable rows %q, want %q", fragment, rows, wantRows)
		}
		checkMarkdownBytePreview(t, candidate, control)
	}
	finish := func(wantSource string) {
		t.Helper()
		rows, wantRows := candidate.Finish(), control.Finish()
		if !slices.Equal(rows, wantRows) || candidate.HasOutput() != control.HasOutput() {
			t.Fatalf("at finish: rows %q, want %q, or output state differs", rows, wantRows)
		}
		if got, reference := candidate.TakeFinishedSource(), control.TakeFinishedSource(); got != wantSource || reference != wantSource {
			t.Fatalf("at finish: byte source %q and string source %q, want %q", got, reference, wantSource)
		}
	}
	for _, fragment := range fragments {
		feed(fragment)
	}
	finish(wantSource)
	feed("Fresh reply")
	finish("Fresh reply")
}

func TestMarkdownStreamChunkIndependentAcrossMarkdownBoundaries(t *testing.T) {
	source := "# Heading\n\nA **bold** phrase with `inline code` and [a link](https://example.test).\n\n- one\n- two\n\n> quote\n> continuation\n\n```go\nfmt.Println(\"ok\")\n```\n\nAfter the fence."
	want := RenderMarkdown(source, 42, true)
	chunks := make([]string, 0, len(source))
	for i := range source {
		chunks = append(chunks, source[i:i+1])
	}
	got, maxBuffered, _ := renderMarkdownChunks(chunks, 42)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("byte chunking changed Markdown output\nwant:\n%s\ngot:\n%s", strings.Join(want, "\n"), strings.Join(got, "\n"))
	}
	if maxBuffered > maxMarkdownActiveSource {
		t.Fatalf("active Markdown source retained %d bytes", maxBuffered)
	}
}

func TestMarkdownStreamMatchesWholeMessageRendererBelowFallback(t *testing.T) {
	cases := []string{
		"A paragraph with **emphasis** and a link [docs](https://example.test).\n\nSecond paragraph.",
		"## Heading\nText without a blank separator.\n\n- one\n- two\n\n  nested continuation\n\nOutside list.",
		"> first paragraph\n>\n> second paragraph\n\nOutside quote.",
		"```go\nfmt.Println(1)\n```\n\nAfter code.",
		"A [guide] reference.\n\n[guide]: https://example.test/docs\n\nNext paragraph.",
		"<div>raw html</div>\n\nNext paragraph.",
	}
	for _, source := range cases {
		got := RenderMarkdown(source, 48, true)
		want := renderMarkdownCore(source, 48, true)
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("block streaming changed bounded message output for %q\nwhole:\n%s\nstreamed:\n%s", source, strings.Join(want, "\n"), strings.Join(got, "\n"))
		}
	}
}

// Compare settled rows, not the replaceable preview. The whole parser is the
// reference, independent of the retirement rules and the delivery schedule.
func checkMarkdownSettlement(t *testing.T, src string, chunks []string, width int, display DisplaySettings) {
	t.Helper()
	m := NewMarkdownStream(width, false)
	m.SetDisplay(display)
	want := renderMarkdownCoreWithStyle(Sanitize(src), width, false, display, mdStyle{token: TokenText})
	var got []string
	for _, chunk := range chunks {
		got = append(got, m.feedStable(chunk)...)
		if len(got) > len(want) || !slices.Equal(got, want[:len(got)]) {
			t.Fatalf("unstable settlement after %q (%q): got %q, want prefix of %q", chunk, src, got, want)
		}
	}
	got = append(got, m.Finish()...)
	if !slices.Equal(got, want) || m.TakeFinishedSource() != Sanitize(src) || m.BufferedBytes() != 0 {
		t.Fatalf("final settlement of %q: got %q, want %q", src, got, want)
	}
	next := m.feedStable("**independent**")
	next = append(next, m.Finish()...)
	if want := renderMarkdownCoreWithStyle("**independent**", width, false, display, mdStyle{token: TokenText}); !slices.Equal(next, want) {
		t.Fatalf("second reply: got %q, want %q", next, want)
	}
}

func TestMarkdownStreamRetiresOnlyVerifiedBoundaries(t *testing.T) {
	for _, src := range []string{
		"|t|u|\n\n~~~|**\nx\t\n\nx\t ~\n\n|</div> x\t",
		"~~~go\na\tb\n> ~~~\nstill code\n~~~",
		"```foo`bar\nx\n```",
		// A non-breaking space is paragraph content unless the entire reply is whitespace.
		"\u00a0\n~~~\ncode\n~~~",
		"start\n\n\u00a0\n\nend",
		"start\n\n\u00a0",
		"\t\u00a0\n\n",
		"text\n#x\n\nend",
		"1. first\n\n1. item",
		"  1. first\n\n1. second\n",
		"1. first\n\n1.\n",
		"1. first\n\n1",
		"two\twords\n\nnext",
		"[a](/b)\n\nnext",
		"<https://example.test>\n\nnext",
		"`[id]`\n\nnext",
		"A [guide] reference.\n\n[guide]: https://example.test/docs\n\nNext paragraph.",
		"[id]\n\nmiddle\n\n[id]: /late\n",
		"[id]: /first\n\n[id]\n\n[id]: /second\n",
		"[ref][id]\n\n[id]: /abc\n\n[id]",
		"- item\n\n|a|b|\n|---|---|\n|x|y|",
		"text\n---\n\nend",
	} {
		t.Run(src, func(t *testing.T) {
			for _, soft := range []bool{true, false} {
				display := DefaultDisplaySettings()
				display.SoftWrap = soft
				for _, step := range []int{1, 3, len(src)} {
					checkMarkdownSettlement(t, src, fallbackParityChunks(src, step), 33, display)
				}
			}
		})
	}
}

func TestLivePropertySettlement(t *testing.T) {
	for _, fork := range []struct {
		prefix      string
		completions []string
	}{
		{"1. first\n\n1", []string{"", ".", ". item", " thing"}},
		{"\u00a0\n\n", []string{"\u00a0", "end"}},
		{"text\n#", []string{"", "x", " heading"}},
		{"text\n-", []string{"", "--\n", " item\n"}},
		{"a|b\n-", []string{"", "--|---\nx|y", " item"}},
		{"~~~go\ncode\n~~", []string{"", "~", "~not-close\n~~~"}},
		{"[id]\n\nother", []string{"", "\n\n[id]: /link", "\n\n[id]: /link\n\n[id]: /later"}},
		{"para\n\n**strong", []string{"", "**", "\n\nnext"}},
	} {
		for _, suffix := range fork.completions {
			t.Run(fmt.Sprintf("%q+%q", fork.prefix, suffix), func(t *testing.T) {
				for _, soft := range []bool{false, true} {
					display := DefaultDisplaySettings()
					display.SoftWrap = soft
					prefix := fallbackParityChunks(fork.prefix, 1)
					checkMarkdownSettlement(t, fork.prefix+suffix, append(prefix, suffix), 33, display)
				}
			})
		}
	}
}

func TestMarkdownStreamLongFenceCommitsLinesAndStaysBounded(t *testing.T) {
	code := strings.Repeat("line of code\n", maxMarkdownActiveSource/8)
	source := "```go\n" + code + "```\n\nAfter the oversized fence."
	stream := NewMarkdownStream(50, true)
	var rows []string
	maxBuffered := 0
	for offset := 0; offset < len(source); {
		end := min(len(source), offset+1024)
		stable, _ := stream.Feed(source[offset:end])
		rows = append(rows, stable...)
		maxBuffered = max(maxBuffered, stream.BufferedBytes())
		offset = end
	}
	rows = append(rows, stream.Finish()...)
	joined := strings.Join(rows, "\n")
	if maxBuffered > maxMarkdownActiveSource {
		t.Fatalf("oversized fence retained %d bytes", maxBuffered)
	}
	if !strings.Contains(joined, "```go") || !strings.Contains(joined, "  line of code") || !strings.Contains(joined, "After the oversized fence.") {
		t.Fatalf("long fence lost visible source or did not resume Markdown: prefix=%q suffix=%q", joined[:min(100, len(joined))], joined[max(0, len(joined)-200):])
	}
	if strings.Contains(joined, "\x1b[") {
		t.Fatalf("NO_COLOR fallback emitted SGR: %q", joined)
	}
	if got := strings.Count(joined, "line of code"); got != maxMarkdownActiveSource/8 {
		t.Fatalf("stream lost or duplicated code lines: got=%d want=%d rows=%d", got, maxMarkdownActiveSource/8, len(rows))
	}
	if replay := strings.Join(RenderMarkdown(source, 50, true), "\n"); replay != joined {
		t.Fatal("stream and replay code formatting differ")
	}
}

func TestMarkdownStreamEmptyFenceMatchesRenderer(t *testing.T) {
	for _, source := range []string{"```text\n```", "~~~go\n~~~"} {
		want := strings.Join(RenderMarkdown(source, 40, true), "\n")
		for split := 1; split <= len(source); split++ {
			got, _, _ := renderMarkdownChunks([]string{source[:split], source[split:]}, 40)
			if strings.Join(got, "\n") != want {
				t.Fatalf("empty fence changed at split %d: got=%q want=%q", split, got, want)
			}
		}
	}
}

func TestMarkdownStreamTildeFenceKeepsLeadingBacktickInInfo(t *testing.T) {
	const source = "~~~`abc\nx\n~~~\n"
	for split := 1; split <= len(source); split++ {
		got, _, _ := renderMarkdownChunks([]string{source[:split], source[split:]}, 40)
		if len(got) != 3 || got[0] != "  ````abc" {
			t.Fatalf("split %d lost the info string: %q", split, got)
		}
	}
}

func TestMarkdownStreamOversizedCodeLineStaysBoundedAndChunkIndependent(t *testing.T) {
	line := strings.Repeat("x", maxMarkdownActiveSource+4096)
	source := "```go\n" + line + "\n```\n\nAfter."
	want := strings.Join(RenderMarkdown(source, 50, true), "\n")
	for _, chunkSize := range []int{1, 257, 1024, len(source)} {
		var chunks []string
		for offset := 0; offset < len(source); offset += chunkSize {
			chunks = append(chunks, source[offset:min(len(source), offset+chunkSize)])
		}
		got, maxBuffered, _ := renderMarkdownChunks(chunks, 50)
		if maxBuffered > maxMarkdownActiveSource {
			t.Fatalf("chunk size %d retained %d active bytes", chunkSize, maxBuffered)
		}
		if strings.Join(got, "\n") != want {
			t.Fatalf("oversized line output changed for chunk size %d", chunkSize)
		}
	}
}

func TestMarkdownStreamMalformedAndSplitEscapeInputIsSafe(t *testing.T) {
	stream := NewMarkdownStream(40, true)
	var rows []string
	for _, chunk := range []string{"Visible ", "\x1b]8;;https://secret", ".test Hidden", "\a text\n\nNext"} {
		stable, _ := stream.Feed(chunk)
		rows = append(rows, stable...)
	}
	rows = append(rows, stream.Finish()...)
	joined := strings.Join(rows, "\n")
	if strings.Contains(joined, "secret") || strings.Contains(joined, "Hidden") || strings.Contains(joined, "\x1b") {
		t.Fatalf("terminal control payload escaped filtering: %q", joined)
	}
	if !strings.Contains(joined, "Visible") || !strings.Contains(joined, "text") || !strings.Contains(joined, "Next") {
		t.Fatalf("sanitizer discarded visible text: %q", joined)
	}
}

const liveDecodeClean = "Hello 界🌍\nworld"

var liveDecodeControls = []string{"", "\x1b[1m", "\x1b]CONTROL_PAYLOAD\x1b\\"}

func checkLiveDecode(t markdownPropertyTest, raw, known string, cuts []int, rejectControlPayload bool) {
	t.Helper()
	var filter Sanitizer
	var decoded strings.Builder
	var wire bytes.Buffer
	stream := NewStreamer(&wire, true)
	start := 0
	for _, end := range cuts {
		delta := raw[start:end]
		decoded.WriteString(filter.Feed(delta))
		stream.Delta(delta)
		stream.Flush()
		stream.Delta("")
		stream.Flush()
		start = end
	}
	want := Sanitize(raw)
	if decoded.String() != want || known != "" && want != known ||
		rejectControlPayload && strings.Contains(want, "CONTROL_PAYLOAD") || !utf8.ValidString(want) {
		t.Fatalf("decode raw=%q cuts=%v: got %q, one-shot %q, known %q", raw, cuts, decoded.String(), want, known)
	}
	stream.Close()
	stream.Close()
	if want != "" && !strings.HasSuffix(want, "\n") {
		want += "\n"
	}
	stream.Delta("NEXT_RUN")
	stream.Close()
	if stream.err != nil || wire.String() != want+"NEXT_RUN\n" {
		t.Fatalf("stream raw=%q cuts=%v: got %q, want %q (err %v)", raw, cuts, wire.String(), want+"NEXT_RUN\n", stream.err)
	}
}

func TestLivePropertyDecode(t *testing.T) {
	for _, raw := range []string{"a\x1b[1mb\r\nc", "a\x1b]CONTROL_PAYLOAD\ab", "x\x1b]CONTROL_PAYLOAD", "A\xff界\xf0\x9f", "\x1b[12;"} {
		for cut := 0; cut <= len(raw); cut++ {
			checkLiveDecode(t, raw, "", []int{cut, len(raw)}, true)
		}
	}
	for _, sourceSeed := range []int64{4107, 92031} {
		source := rand.New(rand.NewSource(sourceSeed))
		var decorated strings.Builder
		for _, r := range liveDecodeClean {
			decorated.WriteString(liveDecodeControls[source.Intn(len(liveDecodeControls))])
			decorated.WriteRune(r)
		}
		raw := make([]byte, 96)
		for i := range raw {
			raw[i] = byte(source.Intn(256))
		}
		for _, input := range []struct{ name, raw, known string }{{"controls", decorated.String(), liveDecodeClean}, {"bytes", string(raw), ""}} {
			checkLiveDecode(t, input.raw, input.known, []int{len(input.raw)}, true)
			for _, scheduleSeed := range []int64{17, 257} {
				t.Run(fmt.Sprintf("%s/%d/%d", input.name, sourceSeed, scheduleSeed), func(t *testing.T) {
					schedule := rand.New(rand.NewSource(scheduleSeed))
					var cuts []int
					for offset := 0; offset < len(input.raw); {
						offset = min(len(input.raw), offset+5+schedule.Intn(12))
						cuts = append(cuts, offset)
					}
					checkLiveDecode(t, input.raw, input.known, cuts, true)
				})
			}
		}
	}
}

func TestMarkdownStreamPartialFenceEndsAtMessageBoundary(t *testing.T) {
	stream := NewMarkdownStream(60, true)
	stable, tail := stream.Feed("```go\nfmt.Println(\"partial\")\n``")
	if !strings.Contains(strings.Join(stable, "\n"), "fmt.Println(\"partial\")") {
		t.Fatalf("completed code line was not committed: %q", stable)
	}
	if strings.Contains(strings.Join(tail, "\n"), "``") == false {
		t.Fatalf("active fence tail lost its partial closing marker: %q", tail)
	}
	first := append(stable, stream.Finish()...)
	if !strings.Contains(strings.Join(first, "\n"), "partial") {
		t.Fatalf("message finish lost partial code: %q", first)
	}
	stable, tail = stream.Feed("new message")
	if len(stable) != 0 || !strings.Contains(strings.Join(tail, "\n"), "new message") {
		t.Fatalf("partial fence swallowed next message: stable=%q tail=%q", stable, tail)
	}
	if got := strings.Join(stream.Finish(), "\n"); !strings.Contains(got, "new message") {
		t.Fatalf("next message not finalized: %q", got)
	}
}

func BenchmarkMarkdownStream1MiB(b *testing.B) {
	paragraph := strings.Repeat("A paragraph with **bold** text, [a link](https://example.test), and Unicode 世界. ", 42)
	source := strings.Repeat(paragraph+"\n\n", 300)
	b.SetBytes(int64(len(source)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		stream := NewMarkdownStream(80, true)
		for offset := 0; offset < len(source); offset += 8 * 1024 {
			end := min(len(source), offset+8*1024)
			stream.Feed(source[offset:end])
		}
		stream.Finish()
	}
}

func TestDisplayTailFormatsOnlyTheCurrentMarkdownBlock(t *testing.T) {
	stream := NewMarkdownStream(60, true)
	stream.Feed("A **bold** answer with a [link](https://example.test)")
	tail := strings.Join(stream.DisplayTail(), "\n")
	if !strings.Contains(tail, "bold") || strings.Contains(tail, "**") || strings.Contains(tail, "](") {
		t.Fatalf("scheduled active-tail render did not format Markdown: %q", tail)
	}
}

func TestConsoleMarkdownChunksKeepBorrowedActiveTail(t *testing.T) {
	vt := testutil.NewVTModel(80, 24)
	c := &Console{Editor: NewEditor(), Out: vtFeed{vt}, writer: NewWriter(vtFeed{vt}), SizeFunc: func() (int, int) { return 80, 24 }}
	c.SetPresentation(PresentationSnapshot{WorkingDirectory: "/work", Model: "model", NoColor: true})
	for _, chunk := range []string{"A partial ", "answer with **bold", " text**."} {
		if _, err := c.MarkdownWrite([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
	}
	visible := strings.Join(vt.Scrollback, "\n") + "\n" + vt.Text()
	if !strings.Contains(visible, "A partial answer with bold text.") {
		t.Fatalf("borrowed tail lost prior stream chunks: %q", visible)
	}
	if err := c.CloseMarkdown(); err != nil {
		t.Fatal(err)
	}
	final := strings.Join(vt.Scrollback, "\n") + "\n" + vt.Text()
	if !strings.Contains(final, "A partial answer with bold text.") {
		t.Fatalf("message settlement did not use the shared Markdown renderer: %q", final)
	}
}

func TestStreamedMarkdownMatchesSharedMessageFormatting(t *testing.T) {
	source := "## Assistant\n\nA **bold** answer with a [link](https://example.test).\n\n```go\nfmt.Println(\"done\")\n```"
	vt := testutil.NewVTModel(80, 24)
	c := &Console{Editor: NewEditor(), Out: vtFeed{vt}, writer: NewWriter(vtFeed{vt}), SizeFunc: func() (int, int) { return 80, 24 }}
	c.SetPresentation(PresentationSnapshot{WorkingDirectory: "/work", Model: "model", NoColor: true})
	if n, err := c.MarkdownWrite([]byte(source)); err != nil || n != len(source) {
		t.Fatalf("markdown write n=%d err=%v", n, err)
	}
	if err := c.CloseMarkdown(); err != nil {
		t.Fatal(err)
	}
	visible := strings.Join(vt.Scrollback, "\n")
	if len(vt.Scrollback) > 0 {
		visible += "\n"
	}
	visible += vt.Text()
	if border := strings.Index(visible, "\n────"); border >= 0 {
		visible = visible[:border]
	}
	got := strings.TrimRight(visible, "\n")
	want := strings.TrimRight(strings.Join(FormatMessage(source, 80, true), "\n"), "\n")
	if got != want {
		t.Fatalf("live Markdown differs from replay formatting\nwant:\n%s\ngot:\n%s\nscroll=%q screen=%q", want, got, vt.Scrollback, vt.Text())
	}
	if !strings.Contains(vt.Text(), "model") {
		t.Fatalf("footer disappeared after Markdown settlement: %s", vt.Text())
	}
}

func TestMarkdownActiveTailKeepsFooterAndReflowsOnResize(t *testing.T) {
	vt := testutil.NewVTModel(50, 12)
	width := 50
	c := &Console{Editor: NewEditor(), Out: vtFeed{vt}, writer: NewWriter(vtFeed{vt}), SizeFunc: func() (int, int) { return width, 12 }}
	c.SetPresentation(PresentationSnapshot{WorkingDirectory: "/work", Model: "model", NoColor: true})
	c.Status("⠋ Working…")
	if _, err := c.MarkdownWrite([]byte("## Active\n\nA partial **bold** assistant answer with enough words to wrap.")); err != nil {
		t.Fatal(err)
	}
	before := strings.Join(c.streamRows, "\n")
	if !strings.Contains(vt.Text(), "model") || !strings.Contains(vt.Text(), "Working…") {
		t.Fatalf("active Markdown tail hid status/footer: %s", vt.Text())
	}
	width = 30
	c.Draw()
	after := strings.Join(c.streamRows, "\n")
	if before == after || !strings.Contains(after, "partial") || !strings.Contains(vt.Text(), "model") {
		t.Fatalf("resize did not reflow only the active Markdown tail: before=%q after=%q screen=%s", before, after, vt.Text())
	}
}

func TestMarkdownStreamNormalizeNewlinesCarriesLoneCR(t *testing.T) {
	for _, tc := range []struct{ name, next, want string }{
		{"LF", "\n", "\n"},
		{"text", "plain", "\nplain"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stream MarkdownStream
			if got := stream.normalizeNewlines("\r"); got != "" {
				t.Fatalf("lone CR output = %q, want empty", got)
			}
			if got := stream.normalizeNewlines(tc.next); got != tc.want {
				t.Fatalf("output after lone CR = %q, want %q", got, tc.want)
			}
			if got := stream.normalizeNewlines("tail"); got != "tail" {
				t.Fatalf("chunk after carried CR = %q, want tail", got)
			}
		})
	}
}

func TestMarkdownStreamSetWidthOnlyReflowsTail(t *testing.T) {
	stream := NewMarkdownStream(30, true)
	stable, _ := stream.Feed("A completed paragraph.\n\nAn active paragraph with enough words to wrap at the current width")
	if len(stable) == 0 {
		t.Fatal("first block was not committed")
	}
	before := fmt.Sprint(stable)
	tailBefore := strings.Join(stream.Tail(), "\n")
	tailAfter := strings.Join(stream.SetWidth(60), "\n")
	if before != fmt.Sprint(stable) || tailBefore == tailAfter {
		t.Fatalf("resize changed committed rows or failed to reflow active tail: stable=%q before=%q after=%q", stable, tailBefore, tailAfter)
	}
}

func TestMarkdownStreamDeltaAllocationGrowthBounded(t *testing.T) {
	allocated := func(size int) uint64 {
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		stream := NewMarkdownStream(80, true)
		for i := 0; i < size; i++ {
			stream.Feed("a")
		}
		stream.Finish()
		runtime.ReadMemStats(&after)
		return after.TotalAlloc - before.TotalAlloc
	}

	small, large := allocated(1000), allocated(10000)
	if large > small*15 {
		t.Fatalf("10x input grew allocations more than 15x: 1k=%d bytes, 10k=%d bytes", small, large)
	}
	t.Logf("1k/10k single-character delta allocations: %d/%d bytes", small, large)
}

func BenchmarkMarkdownStreamSingleCharacterDeltas(b *testing.B) {
	for _, size := range []int{1000, 10000} {
		b.Run(fmt.Sprintf("%d", size), func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for run := 0; run < b.N; run++ {
				stream := NewMarkdownStream(80, true)
				for i := 0; i < size; i++ {
					stream.Feed("a")
				}
				stream.Finish()
			}
		})
	}
}

func fallbackParityChunks(text string, size int) []string {
	var chunks []string
	for len(text) > 0 {
		n := min(size, len(text))
		chunks = append(chunks, text[:n])
		text = text[n:]
	}
	return chunks
}

func fallbackStringMismatch(got, want string) int {
	n := min(len(got), len(want))
	for i := 0; i < n; i++ {
		if got[i] != want[i] {
			return i
		}
	}
	if len(got) != len(want) {
		return n
	}
	return -1
}

func fallbackRowMismatch(got, want []string) int {
	n := min(len(got), len(want))
	for i := 0; i < n; i++ {
		if got[i] != want[i] {
			return i
		}
	}
	if len(got) != len(want) {
		return n
	}
	return -1
}

func checkFallbackChunkParity(t *testing.T, raw, wantSource string, chunks []string) []string {
	t.Helper()
	chunked, chunkedMax, chunkedStream := renderMarkdownChunks(chunks, 80)
	whole, wholeMax, wholeStream := renderMarkdownChunks([]string{raw}, 80)
	if chunkedMax > maxMarkdownActiveSource || wholeMax > maxMarkdownActiveSource {
		t.Fatalf("active source exceeded: chunked=%d whole=%d limit=%d", chunkedMax, wholeMax, maxMarkdownActiveSource)
	}
	if !slices.Equal(chunked, whole) {
		t.Fatalf("chunked rows differ from single feed: chunked=%d whole=%d first difference=%d", len(chunked), len(whole), fallbackRowMismatch(chunked, whole))
	}
	if got := chunkedStream.TakeFinishedSource(); got != wantSource {
		t.Fatalf("chunked finished source len=%d want=%d first mismatch=%d", len(got), len(wantSource), fallbackStringMismatch(got, wantSource))
	}
	if got := wholeStream.TakeFinishedSource(); got != wantSource {
		t.Fatalf("single-feed finished source len=%d want=%d first mismatch=%d", len(got), len(wantSource), fallbackStringMismatch(got, wantSource))
	}
	return chunked
}

func TestFallbackRingParity(t *testing.T) {
	t.Run("boundaries", func(t *testing.T) {
		for _, size := range []int{65_535, 65_536, 65_537} {
			t.Run(fmt.Sprintf("%d", size), func(t *testing.T) {
				// Only an oversized block should show literal Markdown markers.
				const marker = "**bold** "
				source := marker + strings.Repeat("a", size-len(marker))
				rows := checkFallbackChunkParity(t, source, source, []string{source[:size-1], source[size-1:]})
				want := "bold"
				if size > 65_536 {
					want = marker
				}
				if len(rows) == 0 || !strings.HasPrefix(rows[0], MessageIndent+want) {
					t.Fatalf("%d-byte input: want first row to start with %q after indentation", size, want)
				}
			})
		}
	})

	t.Run("multiple-wraps", func(t *testing.T) {
		source := strings.Repeat("abcdefghij", 21_000)
		rows := checkFallbackChunkParity(t, source, source, fallbackParityChunks(source, 65_536))
		want := wrapAssistantFragment(source, 80)
		if !slices.Equal(rows, want) {
			t.Fatalf("wrapped rows differ from contiguous formatter: got=%d want=%d first difference=%d", len(rows), len(want), fallbackRowMismatch(rows, want))
		}
	})

	t.Run("settlement", func(t *testing.T) {
		a := strings.Repeat("a", 65_537)
		chunks := []string{a, "\tX\x1b]", "hidden\aY\xff\r", "\nZ"}
		raw := strings.Join(chunks, "")
		wantSource := a + "\tXY\nZ"
		rows := checkFallbackChunkParity(t, raw, wantSource, chunks)
		if strings.Contains(strings.Join(rows, "\n"), "hidden") {
			t.Fatal("settlement rows contain the OSC payload")
		}
		for i, row := range rows {
			if !utf8.ValidString(row) {
				t.Fatalf("settlement row %d is not valid UTF-8", i)
			}
			for _, r := range row {
				if r < 0x20 || r == 0x7f {
					t.Fatalf("settlement row %d contains a control byte", i)
				}
			}
		}
	})

	t.Run("intermediate", func(t *testing.T) {
		sourceText := strings.Repeat("abcdefghijklmnopqrstuvwxyz", 4_000)
		// The one-byte feed extends the wrapped preview without retiring a
		// row. Larger feeds exercise rebuilding it after retirement.
		chunks := []string{sourceText[:34_000], sourceText[34_000:68_000], sourceText[68_000:68_001], sourceText[68_001:]}
		stream := NewMarkdownStream(80, true)
		var source, committed strings.Builder
		sawFallback := false
		for i, chunk := range chunks {
			stable, preview := stream.Feed(chunk)
			source.WriteString(chunk)
			if got := stream.Source(); got != source.String() {
				t.Fatalf("chunk %d Source len=%d want=%d first mismatch=%d", i, len(got), source.Len(), fallbackStringMismatch(got, source.String()))
			}
			for _, row := range stable {
				if !strings.HasPrefix(row, MessageIndent) {
					t.Fatalf("chunk %d stable row missing MessageIndent (len=%d)", i, len(row))
				}
				committed.WriteString(row[len(MessageIndent):])
			}
			committedSource := stream.CommittedSource()
			if committedSource != committed.String() {
				t.Fatalf("chunk %d CommittedSource len=%d want=%d first mismatch=%d", i, len(committedSource), committed.Len(), fallbackStringMismatch(committedSource, committed.String()))
			}
			if buffered := stream.BufferedBytes(); buffered > maxMarkdownActiveSource {
				t.Fatalf("chunk %d BufferedBytes=%d exceeds limit %d", i, buffered, maxMarkdownActiveSource)
			}
			if stream.fallback {
				sawFallback = true
				displayed := stream.DisplayTail()
				if !slices.Equal(preview, displayed) {
					t.Fatalf("chunk %d preview differs from display at row %d", i, fallbackRowMismatch(preview, displayed))
				}
				var tail strings.Builder
				for _, row := range displayed {
					if !strings.HasPrefix(row, MessageIndent) {
						t.Fatalf("chunk %d tail row missing MessageIndent (len=%d)", i, len(row))
					}
					tail.WriteString(row[len(MessageIndent):])
				}
				remaining := source.String()[len(committedSource):]
				if tail.String() != remaining {
					t.Fatalf("chunk %d DisplayTail len=%d want=%d first mismatch=%d", i, tail.Len(), len(remaining), fallbackStringMismatch(tail.String(), remaining))
				}
			}
		}
		if !sawFallback {
			t.Fatal("intermediate input never entered fallback")
		}
		for _, row := range stream.Finish() {
			if !strings.HasPrefix(row, MessageIndent) {
				t.Fatalf("finish row missing MessageIndent (len=%d)", len(row))
			}
			committed.WriteString(row[len(MessageIndent):])
		}
		if got := stream.TakeFinishedSource(); got != sourceText {
			t.Fatalf("finished source len=%d want=%d first mismatch=%d", len(got), len(sourceText), fallbackStringMismatch(got, sourceText))
		}
		if buffered := stream.BufferedBytes(); buffered != 0 {
			t.Fatalf("BufferedBytes after Finish = %d, want 0", buffered)
		}
		if committed.String() != sourceText {
			t.Fatalf("stable rows cover len=%d want=%d first mismatch=%d", committed.Len(), len(sourceText), fallbackStringMismatch(committed.String(), sourceText))
		}
		nextStable, _ := stream.Feed("next")
		nextRows := append(nextStable, stream.Finish()...)
		if got := stream.TakeFinishedSource(); got != "next" {
			t.Fatalf("next finished source len=%d want=4 first mismatch=%d", len(got), fallbackStringMismatch(got, "next"))
		}
		if want := []string{MessageIndent + "next"}; !slices.Equal(nextRows, want) {
			t.Fatalf("next rows = %d, want %d", len(nextRows), len(want))
		}
	})

	t.Run("physical-wrap", func(t *testing.T) {
		markers := []struct {
			name   string
			marker string
		}{
			{"emoji", "\U0001F600"},
			{"joined-emoji", "\U0001F469\u200d\U0001F469\u200d\U0001F467"},
			{"combining", "e\u0301"},
		}
		for _, tc := range markers {
			t.Run(tc.name, func(t *testing.T) {
				// Split the feed inside the marker at the second physical wrap.
				// The single feed crosses the same seam with an intact marker.
				const seam = 2 * 65_536
				source := strings.Repeat("a", seam-2) + tc.marker + strings.Repeat("b", 65_536)
				want := wrapAssistantFragment(source, 80)
				rows := checkFallbackChunkParity(t, source, source, []string{source[:seam], source[seam:]})
				if !slices.Equal(rows, want) {
					t.Fatalf("wrapped rows differ from contiguous formatter: got=%d want=%d first difference=%d", len(rows), len(want), fallbackRowMismatch(rows, want))
				}
			})
		}
	})
}

func TestLivePropertyFallback(t *testing.T) {
	allZero := func(s []byte) bool {
		for _, b := range s {
			if b != 0 {
				return false
			}
		}
		return true
	}
	for _, seed := range []int64{4107, 92031} {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			rng := rand.New(rand.NewSource(seed))
			var ring fallbackBuffer
			var queue, received, retired []byte
			for step := 0; step < 192; step++ {
				switch rng.Intn(7) {
				case 0:
					first, second := ring.parts()
					retired = append(retired, first...)
					retired = append(retired, second...)
					ring.clear()
					queue = queue[:0]
					if !allZero(first) || !allZero(second) {
						t.Fatalf("step %d: clear left bytes in the used spans", step)
					}
				case 1, 2:
					n := rng.Intn(len(queue) + 1)
					first, second := ring.parts()
					retired = append(retired, queue[:n]...)
					queue = queue[n:]
					ring.retire(n)
					take := min(n, len(first))
					if !allZero(first[:take]) || !allZero(second[:n-take]) {
						t.Fatalf("step %d: retire left bytes in the oldest spans", step)
					}
				default:
					input := make([]byte, min(1+rng.Intn(1024), maxMarkdownActiveSource-len(queue)))
					_, _ = rng.Read(input)
					queue = append(queue, input...)
					received = append(received, input...)
					ring.appendOwned(input)
					clear(input)
				}
				first, second := ring.parts()
				if len(first)+len(second) != len(queue) || !bytes.Equal(first, queue[:len(first)]) || !bytes.Equal(second, queue[len(first):]) {
					t.Fatalf("step %d: ring does not match the linear queue", step)
				}
			}
			if !bytes.Equal(append(retired, queue...), received) {
				t.Fatal("retired and remaining bytes do not reconstruct input")
			}
		})
	}
}

func TestFallbackWipesRetiredBytes(t *testing.T) {
	stream := NewMarkdownStream(80, true)
	stream.Feed(strings.Repeat("a", maxMarkdownActiveSource) + "b")
	// Keep aliases so resetting the slices alone cannot satisfy the check.
	line, prefix := stream.fallbackLine.data, stream.fallbackLineStart
	if len(line) == 0 || len(prefix) == 0 {
		t.Fatal("expected a wrapped fallback line and classification prefix")
	}
	// The final b reuses the first retired byte. The rest of the retired
	// prefix must already be clear, without wiping any live text.
	retired := len(stream.CommittedSource())
	if retired <= 1 || retired >= len(line) || line[0] != 'b' {
		t.Fatalf("expected a partial retirement and wrap; committed=%d", retired)
	}
	for i := 1; i < len(line); i++ {
		var want byte
		if i >= retired {
			want = 'a'
		}
		if line[i] != want {
			t.Fatalf("incorrect wipe boundary at byte %d", i)
		}
	}
	stream.Finish()
	for _, storage := range [][]byte{line, prefix} {
		for i, b := range storage {
			if b != 0 {
				t.Fatalf("fallback byte %d survived Finish", i)
			}
		}
	}
}

func TestStreamWindowFallback(t *testing.T) {
	m := NewMarkdownStream(80, true)
	for i, part := range []string{strings.Repeat("x", maxMarkdownActiveSource), "first", strings.Repeat("y", 4096), "🔥", "\tmore"} {
		m.feedStable(part)
		if i == 0 {
			continue // Exact fit: fallback starts at the next byte.
		}
		if !m.fallback || m.fallbackLine.variable != (i >= 3) {
			t.Fatalf("step %d: unexpected fallback or variable-width state", i)
		}
		for _, width := range []int{80, 81} {
			m.SetWidth(width)
			want := m.DisplayTail()
			for _, height := range []int{1, 9, 24} {
				got := m.previewWindow(height)
				if !slices.Equal(got, want[max(0, len(want)-height):]) {
					t.Fatalf("step %d at %dx%d: fallback window differs", i, width, height)
				}
			}
		}
	}
	m.feedStable("\n" + strings.Repeat("z", maxMarkdownActiveSource+1))
	if !m.fallback || m.fallbackLine.variable {
		t.Fatal("non-ASCII classification survived the end of the source line")
	}
}

func TestFallbackPreviewAfterSlide(t *testing.T) {
	stream := NewMarkdownStream(80, true)
	a := strings.Repeat("a", 65_537)
	stable, _ := stream.Feed(a)
	var emitted strings.Builder
	for _, row := range stable {
		if !strings.HasPrefix(row, MessageIndent) {
			t.Fatalf("first feed row missing MessageIndent (len=%d)", len(row))
		}
		emitted.WriteString(row[len(MessageIndent):])
	}
	firstTail := stream.Tail()

	b := strings.Repeat("b", 77)
	stable, _ = stream.Feed(b)
	// Retiring exactly as many bytes as arrived keeps the preview length
	// unchanged. This is the case where length alone missed the slide.
	if len(stable) != 1 || stable[0] != MessageIndent+a[:len(b)] {
		t.Fatalf("second feed: want one %d-byte row of old text, got %d rows", len(b), len(stable))
	}
	emitted.WriteString(stable[0][len(MessageIndent):])
	secondTail := stream.Tail()
	fresh := stream.SetWidth(80)

	var remaining strings.Builder
	for _, row := range fresh {
		if !strings.HasPrefix(row, MessageIndent) {
			t.Fatalf("fresh row missing MessageIndent (len=%d)", len(row))
		}
		remaining.WriteString(row[len(MessageIndent):])
	}
	source := a + b
	if !strings.HasPrefix(a, emitted.String()) {
		t.Fatal("stable rows differ from the original prefix")
	}
	wantRemaining := source[emitted.Len():]
	if remaining.String() != wantRemaining {
		t.Fatalf("fresh rows len=%d want=%d first mismatch=%d", remaining.Len(), len(wantRemaining), fallbackStringMismatch(remaining.String(), wantRemaining))
	}
	if !strings.HasSuffix(remaining.String(), b) {
		t.Fatalf("fresh rows do not end in all %d b bytes (len=%d)", len(b), remaining.Len())
	}
	if !slices.Equal(secondTail, fresh) {
		t.Fatalf("saved tail differs from fresh rows: tail=%d fresh=%d first difference=%d unchanged=%v", len(secondTail), len(fresh), fallbackRowMismatch(secondTail, fresh), slices.Equal(secondTail, firstTail))
	}
}
