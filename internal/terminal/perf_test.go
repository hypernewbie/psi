//go:build localperf

package terminal

import (
	"crypto/sha256"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/hypernewbie/psi/internal/testutil"
)

const perfMarkdownAnswer = `A multilingual answer with **emphasis** and Unicode 世界: 你好，世界。こんにちは。This opening paragraph is deliberately long so it wraps across several terminal rows and remains active while the console resizes during streaming. The resized live Markdown tail must keep the footer composed, preserve committed rows, and avoid dropping or duplicating any text while further chunks arrive from the stream.

~~~go
fmt.Println("hello 世界")
~~~

| Name | Value |
| --- | --- |
| alpha | 1 |
| beta | 2 |
| gamma | 3 |

Final answer marker: PERF_ANSWER_MARKER_9c41.
`

const (
	perfThinkingMarker    = "PERF_REASONING_MARKER_7f3a"
	perfThinkingText      = "Weigh the layout budget first. " + perfThinkingMarker + " Check the Markdown tail, footer rows, and wrapping width, then confirm that visible and hidden reasoning both reach the final answer."
	perfChunkBytes        = 32
	perfResizeBeforeChunk = 8
	perfInitialWidth      = 80
	perfInitialHeight     = 24
	perfResizeWidth       = 40
	perfResizeHeight      = 24
	perfAnswerMarker      = "PERF_ANSWER_MARKER_9c41"
)

var (
	perfAnswerChunks   = perfFixedChunks(perfMarkdownAnswer, perfChunkBytes)
	perfThinkingChunks = perfFixedChunks(perfThinkingText, perfChunkBytes)
)

type perfTerminalCase struct {
	name         string
	thinking     bool
	hideThinking bool
	resize       bool
}

var perfTerminalCases = []perfTerminalCase{
	{name: "Text"},
	{name: "VisibleThinking", thinking: true},
	{name: "HiddenThinking", thinking: true, hideThinking: true},
	{name: "Resize", resize: true},
}

type perfCountingSink struct {
	calls  int
	bytes  int
	tee    io.Writer
	teeErr error
}

func (s *perfCountingSink) Write(p []byte) (int, error) {
	s.calls++
	s.bytes += len(p)
	if s.tee != nil {
		if _, err := s.tee.Write(p); err != nil {
			s.teeErr = err
			return 0, err
		}
	}
	return len(p), nil
}

type perfTerminalOutcome struct {
	frames      int
	writes      int
	outputBytes int
	textErr     error
	thinkingErr error
	endFrameErr error
	consoleErr  error
	teeErr      error
}

func (o perfTerminalOutcome) failed() error {
	switch {
	case o.textErr != nil:
		return o.textErr
	case o.thinkingErr != nil:
		return o.thinkingErr
	case o.endFrameErr != nil:
		return o.endFrameErr
	case o.consoleErr != nil:
		return o.consoleErr
	case o.teeErr != nil:
		return o.teeErr
	}
	return nil
}

func perfFixedChunks(text string, maxBytes int) []string {
	var chunks []string
	for start := 0; start < len(text); {
		end := start + maxBytes
		if end >= len(text) {
			chunks = append(chunks, text[start:])
			break
		}
		for end > start && !utf8.RuneStart(text[end]) {
			end--
		}
		chunks = append(chunks, text[start:end])
		start = end
	}
	return chunks
}

type perfTerminalSession struct {
	tc           perfTerminalCase
	console      *Console
	sink         *perfCountingSink
	width        int
	height       int
	text         *Streamer
	thinking     *Streamer
	beforeFrames int
	endFrameErr  error
	onResize     func()
}

// newPerfTerminalSession prepares a fresh console and streamers. Benchmarks
// construct it outside the measured region.
func newPerfTerminalSession(tc perfTerminalCase, tee io.Writer, onResize func()) *perfTerminalSession {
	session := &perfTerminalSession{
		tc:       tc,
		sink:     &perfCountingSink{tee: tee},
		width:    perfInitialWidth,
		height:   perfInitialHeight,
		onResize: onResize,
	}
	session.console = &Console{
		Editor:   NewEditor(),
		Out:      session.sink,
		writer:   NewWriter(session.sink),
		SizeFunc: func() (int, int) { return session.width, session.height },
	}
	session.console.SetPresentation(PresentationSnapshot{
		WorkingDirectory: filepath.FromSlash("/home/operator/work"),
		HomeDirectory:    filepath.FromSlash("/home/operator"),
		Provider:         "anthropic",
		ProviderCount:    2,
		Model:            "example-model",
		Thinking:         "high",
		NoColor:          true,
		Display:          DisplaySettings{HideThinking: tc.hideThinking},
	})
	session.console.Status("⠋ Working…")
	session.sink.calls, session.sink.bytes = 0, 0

	session.text = NewStreamer(StreamOutput{Console: session.console}, true)
	if tc.thinking {
		session.thinking = NewStreamer(ThinkingOutput{Console: session.console}, true)
	}
	_, session.beforeFrames, _, _ = session.console.FrameStats()
	return session
}

func (s *perfTerminalSession) flush() {
	s.console.BeginFrame()
	if s.thinking != nil {
		s.thinking.Flush()
	}
	s.text.Flush()
	s.console.Flush()
	if err := s.console.EndFrame(); err != nil && s.endFrameErr == nil {
		s.endFrameErr = err
	}
}

func (s *perfTerminalSession) stream(answerChunks, thinkingChunks []string) perfTerminalOutcome {
	deltas := 0
	if s.thinking != nil {
		for _, chunk := range thinkingChunks {
			s.thinking.Delta(chunk)
			deltas++
			if deltas%8 == 0 {
				s.flush()
			}
		}
		if deltas%8 != 0 {
			s.flush()
		}
		s.thinking.Close()
		deltas = 0
	}
	for index, chunk := range answerChunks {
		if s.tc.resize && index == perfResizeBeforeChunk {
			s.width, s.height = perfResizeWidth, perfResizeHeight
			if s.onResize != nil {
				s.onResize()
			}
			s.console.Draw()
		}
		s.text.Delta(chunk)
		deltas++
		if deltas%8 == 0 {
			s.flush()
		}
	}
	if deltas%8 != 0 {
		s.flush()
	}
	s.text.Close()

	_, afterFrames, _, _ := s.console.FrameStats()
	outcome := perfTerminalOutcome{
		frames:      afterFrames - s.beforeFrames,
		writes:      s.sink.calls,
		outputBytes: s.sink.bytes,
		textErr:     s.text.err,
		endFrameErr: s.endFrameErr,
		consoleErr:  s.console.Err(),
		teeErr:      s.sink.teeErr,
	}
	if s.thinking != nil {
		outcome.thinkingErr = s.thinking.err
	}
	return outcome
}

// runPerfTerminalScenario streams the answer through a fresh console. The tee
// receives console output for VT correctness tests; benchmarks pass nil so VT
// emulation stays outside timing.
func runPerfTerminalScenario(tc perfTerminalCase, answerChunks, thinkingChunks []string, tee io.Writer, onResize func()) perfTerminalOutcome {
	return newPerfTerminalSession(tc, tee, onResize).stream(answerChunks, thinkingChunks)
}

func perfVisible(vt *testutil.VTModel) string {
	return strings.Join(vt.Scrollback, "\n") + "\n" + vt.Text()
}

func runPerfTerminalTestScenario(t *testing.T, tc perfTerminalCase, answerChunks, thinkingChunks []string) (perfTerminalOutcome, *testutil.VTModel) {
	t.Helper()
	vt := testutil.NewVTModel(perfInitialWidth, perfInitialHeight)
	var onResize func()
	if tc.resize {
		onResize = func() { vt.Resize(perfResizeWidth, perfResizeHeight) }
	}
	outcome := runPerfTerminalScenario(tc, answerChunks, thinkingChunks, vtFeed{vt}, onResize)
	if outcome.textErr != nil {
		t.Fatalf("%s text streamer error: %v", tc.name, outcome.textErr)
	}
	if outcome.thinkingErr != nil {
		t.Fatalf("%s thinking streamer error: %v", tc.name, outcome.thinkingErr)
	}
	if outcome.endFrameErr != nil {
		t.Fatalf("%s EndFrame error: %v", tc.name, outcome.endFrameErr)
	}
	if outcome.consoleErr != nil {
		t.Fatalf("%s Console.Err(): %v", tc.name, outcome.consoleErr)
	}
	if outcome.teeErr != nil {
		t.Fatalf("%s tee error: %v", tc.name, outcome.teeErr)
	}
	return outcome, vt
}

func TestPerfMarkdownShortFixture(t *testing.T) {
	if got := strings.Join(perfAnswerChunks, ""); got != perfMarkdownAnswer {
		t.Fatal("answer chunks do not round-trip")
	}
	if len(perfAnswerChunks) < 16 {
		t.Fatalf("answer chunks = %d, want at least 16", len(perfAnswerChunks))
	}
	if strings.Count(perfMarkdownAnswer, perfAnswerMarker) != 1 {
		t.Fatalf("answer marker count = %d, want 1", strings.Count(perfMarkdownAnswer, perfAnswerMarker))
	}
	if strings.Count(perfThinkingText, perfThinkingMarker) != 1 {
		t.Fatalf("reasoning marker count = %d, want 1", strings.Count(perfThinkingText, perfThinkingMarker))
	}
	firstParagraphEnd := strings.Index(perfMarkdownAnswer, "\n\n")
	if firstParagraphEnd < 0 {
		t.Fatal("answer has no paragraph break")
	}
	resizeOffset := len(strings.Join(perfAnswerChunks[:perfResizeBeforeChunk], ""))
	if resizeOffset <= 0 || resizeOffset >= firstParagraphEnd {
		t.Fatalf("resize offset %d is not inside the first paragraph ending at %d", resizeOffset, firstParagraphEnd)
	}

	rows := RenderMarkdown(perfMarkdownAnswer, perfInitialWidth, true)
	rendered := strings.Join(rows, "\n")
	for _, want := range []string{"emphasis", "世界", "hello", "│ alpha │", "Final answer marker", perfAnswerMarker} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("markdown short output missing %q:\n%s", want, rendered)
		}
	}
	if strings.Contains(rendered, "**emphasis**") || strings.Contains(rendered, "\x1b") {
		t.Fatalf("markdown short output kept source styling:\n%s", rendered)
	}
}

func TestPerfTerminalStreaming(t *testing.T) {
	for _, tc := range perfTerminalCases {
		t.Run(tc.name, func(t *testing.T) {
			outcome, vt := runPerfTerminalTestScenario(t, tc, perfAnswerChunks, perfThinkingChunks)
			if outcome.frames <= 0 || outcome.writes <= 0 || outcome.outputBytes <= 0 {
				t.Fatalf("empty output: frames=%d writes=%d bytes=%d", outcome.frames, outcome.writes, outcome.outputBytes)
			}
			visible := perfVisible(vt)
			if got := strings.Count(visible, perfAnswerMarker); got != 1 {
				t.Fatalf("answer marker count = %d, want 1:\n%s", got, visible)
			}
			if !strings.Contains(visible, "Final answer marker") {
				t.Fatalf("final answer text missing:\n%s", visible)
			}
			if !strings.Contains(visible, "example-model") {
				t.Fatalf("footer model missing:\n%s", visible)
			}
			wantReasoning := 0
			if tc.thinking && !tc.hideThinking {
				wantReasoning = 1
			}
			if got := strings.Count(visible, perfThinkingMarker); got != wantReasoning {
				t.Fatalf("reasoning marker count = %d, want %d:\n%s", got, wantReasoning, visible)
			}
			if tc.hideThinking && strings.Contains(visible, "Weigh the layout budget") {
				t.Fatalf("hidden reasoning leaked into output:\n%s", visible)
			}
			if tc.resize && (vt.Width != perfResizeWidth || vt.Height != perfResizeHeight) {
				t.Fatalf("VT geometry = %dx%d, want %dx%d", vt.Width, vt.Height, perfResizeWidth, perfResizeHeight)
			}
		})
	}
}

func TestPerfTerminalChunkParity(t *testing.T) {
	for _, tc := range perfTerminalCases {
		if tc.resize {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			_, chunked := runPerfTerminalTestScenario(t, tc, perfAnswerChunks, perfThinkingChunks)
			_, whole := runPerfTerminalTestScenario(t, tc, []string{perfMarkdownAnswer}, []string{perfThinkingText})
			got := strings.TrimRight(perfVisible(chunked), "\n")
			want := strings.TrimRight(perfVisible(whole), "\n")
			if got != want {
				t.Fatalf("chunking changed final view\nchunked:\n%s\nwhole:\n%s", got, want)
			}
		})
	}
}

func TestPerfTerminalResizeKeepsActiveAnswerOnce(t *testing.T) {
	tc := perfTerminalCase{name: "Resize", resize: true}
	outcome, vt := runPerfTerminalTestScenario(t, tc, perfAnswerChunks, perfThinkingChunks)
	if outcome.frames <= 0 || outcome.outputBytes <= 0 {
		t.Fatalf("empty output: %+v", outcome)
	}
	visible := perfVisible(vt)
	for _, want := range []string{"A multilingual answer", "emphasis", "fmt.Println", perfAnswerMarker} {
		if !strings.Contains(visible, want) {
			t.Fatalf("resized output missing %q:\n%s", want, visible)
		}
	}
	if got := strings.Count(visible, perfAnswerMarker); got != 1 {
		t.Fatalf("answer marker count after resize = %d, want 1:\n%s", got, visible)
	}
}

func TestAllocationFeed(t *testing.T) {
	const input = "plain 世界"
	var sanitizer Sanitizer
	var output string
	allocs := testing.AllocsPerRun(100, func() {
		output = sanitizer.Feed(input)
	})
	if output != input {
		t.Fatalf("clean Feed output = %q, want %q", output, input)
	}
	if allocs != 0 {
		t.Fatalf("clean Feed allocations = %v, want 0", allocs)
	}
}

func TestAllocationStatusRow(t *testing.T) {
	const input = "plain 世界"
	var output string
	allocs := testing.AllocsPerRun(100, func() {
		output = SanitizeStatusRow(input)
	})
	if output != input {
		t.Fatalf("clean SanitizeStatusRow output = %q, want %q", output, input)
	}
	if allocs != 0 {
		t.Fatalf("clean SanitizeStatusRow allocations = %v, want 0", allocs)
	}
}

func TestAllocationNormalizeNewlines(t *testing.T) {
	const input = "plain 世界"
	stream := NewMarkdownStream(80, true)
	var output string
	allocs := testing.AllocsPerRun(100, func() {
		output = stream.normalizeNewlines(input)
	})
	if output != input {
		t.Fatalf("clean normalizeNewlines output = %q, want %q", output, input)
	}
	if allocs != 0 {
		t.Fatalf("clean normalizeNewlines allocations = %v, want 0", allocs)
	}
}

func BenchmarkPerfMarkdownShort(b *testing.B) {
	var rows []string
	b.ReportAllocs()
	for b.Loop() {
		rows = RenderMarkdown(perfMarkdownAnswer, perfInitialWidth, true)
	}
	if len(rows) == 0 {
		b.Fatal("markdown short rendered no rows")
	}
}

// The streaming fixture has no context or quota readings. Measure both
// meter layouts separately, including serialization of their colored spans.
func BenchmarkFooterMeters(b *testing.B) {
	for _, tc := range []struct {
		name  string
		quota FooterQuota
	}{
		{"context", FooterQuota{}},
		{"paired", FooterQuota{Label: "Codex: 58% Left", HasMeter: true, RemainingPercent: 58}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			snapshot := PresentationSnapshot{
				Usage: "↑80k", ContextEstimate: "40.0%/200k", ContextPercent: 40,
				ContextUsageLabel: "40.0%", ContextWindowLabel: "200k",
				Model: "example-model", Thinking: "high", Throughput: "~87 tok/s", Quota: tc.quota,
			}
			b.ReportAllocs()
			var rows []string
			for b.Loop() {
				rows, _ = formatFooter(snapshot, 160, 24, false)
			}
			b.ReportMetric(float64(len(rows[1])), "output-bytes/op")
		})
	}
}

func BenchmarkPerfTerminal(b *testing.B) {
	for _, tc := range perfTerminalCases {
		b.Run(tc.name, func(b *testing.B) {
			b.StopTimer()
			b.ResetTimer()
			b.ReportAllocs()
			var frames, writes, outputBytes int
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				session := newPerfTerminalSession(tc, nil, nil)
				b.StartTimer()
				outcome := session.stream(perfAnswerChunks, perfThinkingChunks)
				b.StopTimer()
				if err := outcome.failed(); err != nil {
					b.Fatal(err)
				}
				if outcome.frames <= 0 || outcome.writes <= 0 || outcome.outputBytes <= 0 {
					b.Fatalf("empty output: frames=%d writes=%d bytes=%d", outcome.frames, outcome.writes, outcome.outputBytes)
				}
				frames += outcome.frames
				writes += outcome.writes
				outputBytes += outcome.outputBytes
			}
			n := float64(b.N)
			b.ReportMetric(float64(frames)/n, "frames/op")
			b.ReportMetric(float64(writes)/n, "writes/op")
			b.ReportMetric(float64(outputBytes)/n, "output-bytes/op")
		})
	}
}

type perfFallbackConsoleCase struct {
	name   string
	kind   DocumentKind
	chunks []string
}

func buildPerfFallbackConsoleCases() []perfFallbackConsoleCase {
	single := []string{strings.Repeat("x", 65_664)}
	repeated := []string{strings.Repeat("a", 65_537)}
	for _, letter := range "bcdefghi" {
		repeated = append(repeated, strings.Repeat(string(letter), 512))
	}
	return []perfFallbackConsoleCase{
		{"Markdown/Single", DocumentAssistant, single},
		{"Thinking/Single", DocumentThinking, single},
		{"Markdown/Repeated", DocumentAssistant, repeated},
		{"Thinking/Repeated", DocumentThinking, repeated},
	}
}

type perfFallbackRenderCase struct {
	name  string
	input string
}

var perfFallbackConsoleCases = buildPerfFallbackConsoleCases()

var perfFallbackWholeRenderControls = []perfFallbackRenderCase{
	{name: "WholeRender/69632", input: strings.Repeat("a", 69_632)},
	{name: "WholeRender/ShortLines", input: strings.Repeat(strings.Repeat("a", 64)+"\n", 1_024) + "tail"},
}

func perfFallbackOneMiBInputs() []perfFallbackRenderCase {
	styledUnit := "A paragraph with Unicode 世界, **bold**, and `inline code`. "
	plainUnit := "A plain paragraph with Unicode 世界 and ordinary words. "
	return []perfFallbackRenderCase{
		{name: "RenderMarkdown1MiB", input: strings.Repeat(styledUnit, (1<<20)/len(styledUnit)+1)},
		{name: "RenderMarkdownPlain1MiB", input: strings.Repeat(plainUnit, (1<<20)/len(plainUnit)+1)},
	}
}

func newPerfFallbackSession(tb testing.TB, tc perfFallbackConsoleCase, tee io.Writer) *perfTerminalSession {
	tb.Helper()
	session := newPerfTerminalSession(perfTerminalCase{name: tc.name}, tee, nil)
	session.width = 40
	session.console.Draw()
	if err := session.console.Err(); err != nil {
		tb.Fatalf("resize Console.Err(): %v", err)
	}
	session.sink.calls, session.sink.bytes = 0, 0
	_, session.beforeFrames, _, _ = session.console.FrameStats()
	return session
}

func writePerfFallback(tc perfFallbackConsoleCase, session *perfTerminalSession) error {
	for _, chunk := range tc.chunks {
		var n int
		var err error
		if tc.kind == DocumentThinking {
			n, err = session.console.ThinkingWrite([]byte(chunk))
		} else {
			n, err = session.console.MarkdownWrite([]byte(chunk))
		}
		if err != nil {
			return err
		}
		if n != len(chunk) {
			return fmt.Errorf("write returned %d for %d bytes", n, len(chunk))
		}
	}
	if tc.kind == DocumentThinking {
		return session.console.CloseThinking()
	}
	return session.console.CloseMarkdown()
}

func runPerfFallback(session *perfTerminalSession, tc perfFallbackConsoleCase) perfTerminalOutcome {
	err := writePerfFallback(tc, session)
	_, afterFrames, _, _ := session.console.FrameStats()
	outcome := perfTerminalOutcome{
		frames:      afterFrames - session.beforeFrames,
		writes:      session.sink.calls,
		outputBytes: session.sink.bytes,
		consoleErr:  session.console.Err(),
		teeErr:      session.sink.teeErr,
	}
	if tc.kind == DocumentThinking {
		outcome.thinkingErr = err
	} else {
		outcome.textErr = err
	}
	return outcome
}

func perfFallbackRowsDigest(rows []string) [32]byte {
	h := sha256.New()
	for _, row := range rows {
		h.Write([]byte(row))
		h.Write([]byte{0})
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum
}

func TestFallbackConsoleOutput(t *testing.T) {
	for _, tc := range perfFallbackConsoleCases {
		t.Run(tc.name, func(t *testing.T) {
			digest := sha256.New()
			session := newPerfFallbackSession(t, tc, digest)
			digest.Reset()
			outcome := runPerfFallback(session, tc)
			if err := outcome.failed(); err != nil {
				t.Fatal(err)
			}
			if outcome.frames <= 0 || outcome.writes <= 0 || outcome.outputBytes <= 0 {
				t.Fatalf("empty output: frames=%d writes=%d bytes=%d", outcome.frames, outcome.writes, outcome.outputBytes)
			}
			if len(session.console.documentBlocks) != 1 {
				t.Fatalf("document blocks = %d, want 1", len(session.console.documentBlocks))
			}
			block := session.console.documentBlocks[0]
			if block.Kind != tc.kind || block.Streaming {
				t.Fatalf("document block kind=%q streaming=%v, want %q settled", block.Kind, block.Streaming, tc.kind)
			}
			wantSource := strings.Join(tc.chunks, "")
			if block.Text != wantSource {
				t.Fatalf("document source len=%d want=%d first mismatch=%d", len(block.Text), len(wantSource), fallbackStringMismatch(block.Text, wantSource))
			}
			t.Logf("case=%s digest=%x writes=%d bytes=%d frames=%d", tc.name, digest.Sum(nil), outcome.writes, outcome.outputBytes, outcome.frames)
		})
	}
	for _, tc := range append(perfFallbackWholeRenderControls, perfFallbackOneMiBInputs()...) {
		t.Run(tc.name, func(t *testing.T) {
			rows := RenderMarkdown(tc.input, 80, true)
			if len(rows) == 0 {
				t.Fatal("whole render produced no rows")
			}
			t.Logf("case=%s rows=%d digest=%x", tc.name, len(rows), perfFallbackRowsDigest(rows))
		})
	}
}

func BenchmarkFallbackConsole(b *testing.B) {
	for _, tc := range perfFallbackConsoleCases {
		b.Run(tc.name, func(b *testing.B) {
			b.StopTimer()
			b.ResetTimer()
			b.ReportAllocs()
			var frames, writes, outputBytes int
			for i := 0; i < b.N; i++ {
				session := newPerfFallbackSession(b, tc, nil)
				b.StartTimer()
				outcome := runPerfFallback(session, tc)
				b.StopTimer()
				if err := outcome.failed(); err != nil {
					b.Fatal(err)
				}
				if outcome.frames <= 0 || outcome.writes <= 0 || outcome.outputBytes <= 0 {
					b.Fatalf("empty output: frames=%d writes=%d bytes=%d", outcome.frames, outcome.writes, outcome.outputBytes)
				}
				frames += outcome.frames
				writes += outcome.writes
				outputBytes += outcome.outputBytes
			}
			n := float64(b.N)
			b.ReportMetric(float64(frames)/n, "frames/op")
			b.ReportMetric(float64(writes)/n, "writes/op")
			b.ReportMetric(float64(outputBytes)/n, "output-bytes/op")
		})
	}
	for _, tc := range perfFallbackWholeRenderControls {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			var rows []string
			for b.Loop() {
				rows = RenderMarkdown(tc.input, 80, true)
			}
			if len(rows) == 0 {
				b.Fatal("whole render produced no rows")
			}
		})
	}
}
