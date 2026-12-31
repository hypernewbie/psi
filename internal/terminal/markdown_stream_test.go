package terminal

import (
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

func TestMarkdownStreamEveryByteSplit(t *testing.T) {
	check := func(source, clean string) {
		t.Helper()
		// Use the whole-message renderer so a bug shared by all partitions
		// cannot hide a lost block or restarted list.
		want := renderMarkdownCore(clean, 40, true)
		for cut := 1; cut <= len(source); cut++ {
			chunks := []string{source[:cut]}
			if cut < len(source) {
				chunks = append(chunks, source[cut:])
			}
			got, buffered, stream := renderMarkdownChunks(chunks, 40)
			if buffered > len(clean) {
				t.Fatalf("%q split at byte %d: retained %d bytes for %d bytes of source", source, cut, buffered, len(clean))
			}
			if text := stream.TakeFinishedSource(); text != clean {
				t.Fatalf("%q split at byte %d: source %q, want %q", source, cut, text, clean)
			}
			if !slices.Equal(got, want) {
				t.Errorf("%q split at byte %d: rows %q, want %q", source, cut, got, want)
			}
		}
	}
	for _, source := range []string{
		"1. first\n\n1. second\n",
		"  9) first\n\n  123456789)\tsecond\n",
		"- first\n\n- second\n",
		"1. item\n\n2026.01 is a date\n",
		"1. item\n\n    continuation\n\nOutside\n",
		"> quoted\n\n> another quote\n",
		"| a | b |\n|---|---|\n| 1 | 2 |\n",
		"```go\nα\n```\n\n**done**",
		"[link][id]\n\n[id]: https://example.test/",
	} {
		check(source, source)
	}
	check("a\x1b]hidden\x1b\\b\r\ne\u0301👩‍👩‍👧\xff", "ab\ne\u0301👩‍👩‍👧")
}

func TestMarkdownStreamWaitsOnlyForPossibleListMarkers(t *testing.T) {
	for _, prefix := range []string{"-", "+", "*", "1.", "1)", "123456789"} {
		stream := NewMarkdownStream(40, true)
		if rows, _ := stream.Feed("- item\n\n" + prefix); len(rows) != 0 {
			t.Fatalf("committed list before resolving %q: %q", prefix, rows)
		}
		// A digit instead of whitespace (or a tenth digit) rules out a marker.
		rows, tail := stream.Feed("0")
		wantTail := []string{"", MessageIndent + prefix + "0"}
		if !slices.Equal(rows, []string{MessageIndent + "- item"}) || !slices.Equal(tail, wantTail) {
			t.Fatalf("after %q: settled %q, preview %q", prefix+"0", rows, tail)
		}
	}
}

func TestMarkdownStreamMatchesWholeMessageRendererBelowFallback(t *testing.T) {
	cases := []string{
		"A paragraph with **emphasis** and a link [docs](https://example.test).\n\nSecond paragraph.",
		"## Heading\nText without a blank separator.\n\n- one\n- two\n\n  nested continuation\n\nOutside list.",
		"1. first\n\n1.",
		"1. first\n\n1.\n",
		"1)\n\n1) second\n",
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

func TestMarkdownStreamWipesVacatedBlockBytes(t *testing.T) {
	// The retained line is longer than the settled prefix, so the copy overlaps.
	const prefix, digits = "1. a\n\n", "123456789"
	stream := NewMarkdownStream(40, true)
	// Reserve space for the newline so the alias observes the same storage.
	stream.pending = make([]byte, 0, len(prefix+digits)+1)
	stream.Feed(prefix + digits)
	if string(stream.pending) != prefix+digits {
		t.Fatal("settled before the digits could be classified")
	}
	storage := stream.pending[:cap(stream.pending)]
	stream.Feed("\n") // Digits alone on a complete line are not a list marker.
	if got := stream.CommittedSource(); got != prefix {
		t.Fatalf("committed %q, want %q", got, prefix)
	}
	for i := len(digits + "\n"); i < len(storage); i++ {
		if storage[i] != 0 {
			t.Fatalf("vacated byte %d survived settlement", i)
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

func TestFallbackBufferMatchesQueue(t *testing.T) {
	// Use a linear queue as the model. Vary both ends independently so a
	// retirement can cross the physical seam left by an earlier append.
	rng := rand.New(rand.NewSource(42))
	var buffer fallbackBuffer
	var queue []byte
	for step := range 256 {
		// Favor longer append/retire sequences over resets.
		room := maxMarkdownActiveSource - len(queue)
		switch {
		case rng.Intn(32) == 0:
			buffer.clear()
			queue = nil
		case room == 0 || (len(queue) > 0 && rng.Intn(2) == 0):
			n := 1 + rng.Intn(len(queue))
			buffer.retire(n)
			queue = queue[n:]
		default:
			chunk := make([]byte, 1+rng.Intn(room))
			rng.Read(chunk)
			queue = append(queue, chunk...)
			buffer.appendOwned(chunk)
			clear(chunk)
		}
		if got := buffer.text(); got != string(queue) {
			t.Fatalf("step %d: got %d bytes, want %d; first difference at %d", step, len(got), len(queue), fallbackStringMismatch(got, string(queue)))
		}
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
