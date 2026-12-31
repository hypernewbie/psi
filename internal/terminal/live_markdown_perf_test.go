//go:build localperf

package terminal

import (
	"crypto/sha256"
	"fmt"
	"io"
	"iter"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/hypernewbie/psi/internal/testutil"
)

type flowCase struct {
	name     string
	size     int
	thinking bool
}

var flowCases = []flowCase{
	{"Text50", 313, false}, {"Text95", 2120, false}, {"Text99", 6423, false},
	{"Mixed95", 2120, false}, {"Mixed99", 6423, false}, {"Mixed16K", 16384, false},
	{"Reason50", 38, true}, {"Reason95", 8126, true}, {"Reason99", 22687, true},
	{"MixedReason99", 22687, true}, {"Plain16K", 16384, false}, {"Unicode16K", 16384, false},
	{"Token16K", 16384, false}, {"Late16K", 16384, false}, {"Plain64K", 65536, false},
	{"Over68K", 69632, false}, {"ReasonOver", 66560, true},
}

func (c flowCase) input() string {
	seed := "Weigh the layout budget first. Check the Markdown tail, footer rows, and wrapping width, then confirm that visible reasoning reaches the final answer. "
	switch {
	case strings.HasPrefix(c.name, "Mixed"):
		seed = perfMarkdownAnswer + "\n"
	case c.name == "Token16K":
		return strings.Repeat("x", c.size-7) + "ENDMARK"
	case c.name == "Unicode16K":
		seed = "世界 hello café 🌍 text "
	case c.name == "Late16K":
		return "**" + strings.Repeat("word ", c.size/5)[:c.size-12] + "** ENDMARK"
	}
	text := strings.Repeat(seed, c.size/len(seed)+1)[:c.size-8]
	for !utf8.ValidString(text) {
		text = text[:len(text)-1]
	}
	return text + strings.Repeat(" ", c.size-len(text)-7) + "ENDMARK"
}

func (c flowCase) start(out io.Writer) (*perfTerminalSession, *Streamer) {
	s := newPerfTerminalSession(perfTerminalCase{thinking: c.thinking}, out, nil)
	p := s.console.GetPresentation()
	p.Display.SoftWrap = true
	s.console.SetPresentation(p)
	if c.thinking {
		return s, s.thinking
	}
	return s, s.text
}

func flowFeed(s *perfTerminalSession, stream *Streamer, chunks []string) {
	for i, chunk := range chunks {
		stream.Delta(chunk)
		if (i+1)%8 == 0 || i == len(chunks)-1 {
			s.flush()
		}
	}
}

func flowCheck(t testing.TB, s *perfTerminalSession, stream *Streamer, source string) {
	t.Helper()
	blocks := s.console.documentBlocks
	if stream.err != nil || s.endFrameErr != nil || s.console.Err() != nil || s.sink.teeErr != nil || len(blocks) != 1 || blocks[0].Streaming || blocks[0].Text != source+"\n" {
		t.Fatal("stream error or ledger mismatch")
	}
}

func BenchmarkFlow(b *testing.B) {
	for _, c := range flowCases {
		b.Run(c.name, func(b *testing.B) {
			source := c.input()
			chunks := perfFixedChunks(source, 32)
			b.ReportAllocs()
			b.ResetTimer()
			b.StopTimer()
			for range b.N {
				s, stream := c.start(nil)
				b.StartTimer()
				flowFeed(s, stream, chunks)
				stream.Close()
				b.StopTimer()
				flowCheck(b, s, stream, source)
				b.ReportMetric(float64(s.sink.bytes), "wire/op")
				b.ReportMetric(float64(s.sink.calls), "writes/op")
			}
		})
	}
}

func BenchmarkFlowLast(b *testing.B) {
	for _, size := range []int{2048, 6423, 16384, 64512, 69632} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			c := flowCase{"Last", size, false}
			source := c.input()
			cut := len(source) - 256 // All inputs in this benchmark are ASCII.
			prefix, suffix := perfFixedChunks(source[:cut], 32), perfFixedChunks(source[cut:], 32)
			b.ReportAllocs()
			b.ResetTimer()
			b.StopTimer()
			for range b.N {
				s, stream := c.start(nil)
				flowFeed(s, stream, prefix)
				bytesBefore, writesBefore := s.sink.bytes, s.sink.calls
				b.StartTimer()
				flowFeed(s, stream, suffix)
				b.StopTimer()
				b.ReportMetric(float64(s.sink.bytes-bytesBefore), "wire/op")
				b.ReportMetric(float64(s.sink.calls-writesBefore), "writes/op")
				stream.Close()
				flowCheck(b, s, stream, source)
			}
		})
	}
}

func TestFlowOutput(t *testing.T) {
	for _, c := range flowCases {
		t.Run(c.name, func(t *testing.T) {
			source := c.input()
			wire := sha256.New()
			vt := testutil.NewVTModel(80, 24)
			s, stream := c.start(io.MultiWriter(wire, vtFeed{vt}))
			chunks := perfFixedChunks(source, 32)
			cut := min(8, len(chunks))
			flowFeed(s, stream, chunks[:cut])
			first := vt.Text()
			flowFeed(s, stream, chunks[cut:])
			live := perfVisible(vt)
			liveBytes, liveWrites := s.sink.bytes, s.sink.calls
			stream.Close()
			flowCheck(t, s, stream, source)
			final := perfVisible(vt)
			if !strings.Contains(vt.Text(), "example-model") {
				t.Fatal("footer missing")
			}
			// Hash the exact visible rows. Reasoning and long tokens can lose
			// or wrap the marker on the baseline, so report counts separately.
			t.Logf("flow %s live=%d bytes/%d writes close=%d bytes/%d writes marker=%d wire=%x view=%x", c.name, liveBytes, liveWrites, s.sink.bytes-liveBytes, s.sink.calls-liveWrites, strings.Count(final, "ENDMARK"), wire.Sum(nil), sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s:%d:%d", first, live, final, vt.CursorRow, vt.CursorCol))))
		})
	}
}

// Include construction, the initial draw and settlement. Change the activity
// line every frame and the footer less frequently in the dynamic fixture.
func chromeTraffic(t testing.TB, chunks []string, dynamic bool, out io.Writer) *perfCountingSink {
	s, stream := (flowCase{thinking: true}).start(out)
	c := s.console
	for i, chunk := range chunks {
		stream.Delta(chunk)
		if (i+1)%8 != 0 && i != len(chunks)-1 {
			continue
		}
		frame := i / 8
		if dynamic {
			c.activity = []string{"⠋ Working…", "⠹ Working…"}[frame%2]
			if frame%8 == 0 {
				c.presentation.Throughput = fmt.Sprintf("%d t/s", frame)
			}
		}
		s.flush()
	}
	stream.Close()
	if stream.err != nil || s.endFrameErr != nil || c.Err() != nil {
		t.Fatal("frame failure")
	}
	return s.sink
}

func chromeChunks() []string {
	return perfFixedChunks((flowCase{"ReasonMax", 155301, true}).input(), 32)
}

func BenchmarkChrome(b *testing.B) {
	chunks := chromeChunks()
	for _, dynamic := range []bool{false, true} {
		b.Run(fmt.Sprintf("dynamic=%t", dynamic), func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				sink := chromeTraffic(b, chunks, dynamic, nil)
				b.ReportMetric(float64(sink.bytes), "wire/op")
				b.ReportMetric(float64(sink.calls), "writes/op")
			}
		})
	}
}

func trialLiveSettlement(t *testing.T, source string, width int, soft bool, step int, want []string) []string {
	t.Helper()
	rows, err := collectLiveSettlement(source, width, soft, slices.Values(fallbackParityChunks(source, step)), want, 0)
	if err != nil {
		t.Fatalf("step=%d soft=%t width=%d: %v", step, soft, width, err)
	}
	return rows
}

func collectLiveSettlement(source string, width int, soft bool, chunks iter.Seq[string], want []string, previews int) ([]string, error) {
	m := NewMarkdownStream(width, false)
	display := DefaultDisplaySettings()
	display.SoftWrap = soft
	m.SetDisplay(display)
	var rows []string
	var prefix int
	checkPreview := previews > 0
	for chunk := range chunks {
		prefix += len(chunk)
		settled := m.feedStable(chunk)
		rows = append(rows, settled...)
		if want != nil && (len(rows) > len(want) || !slices.Equal(settled, want[len(rows)-len(settled):len(rows)])) {
			i := fallbackRowMismatch(rows, want)
			return nil, fmt.Errorf("unstable prefix after byte %d at row %d (got %q, want %q)", prefix, i, rows, want)
		}
		if m.BufferedBytes() > maxMarkdownActiveSource {
			return nil, fmt.Errorf("byte limit exceeded at %d: %d", prefix, m.BufferedBytes())
		}
		if previews > 0 && chunk != "" {
			const height = 5
			previews--
			cold := m.DisplayTail()
			preview := m.previewWindow(height)
			if !slices.Equal(preview, cold[max(0, len(cold)-height):]) {
				return nil, fmt.Errorf("preview differs after byte %d: got %q, want suffix of %q", prefix, preview, cold)
			}
			prior := slices.Clone(preview)
			if repeated := m.previewWindow(height); !slices.Equal(repeated, prior) {
				return nil, fmt.Errorf("repeated preview differs at unchanged offset %d: %q", prefix, repeated)
			}
		}
	}
	rows = append(rows, m.Finish()...)
	if want != nil && !slices.Equal(rows, want) {
		return nil, fmt.Errorf("final rows differ at %d: got %q, want %q", fallbackRowMismatch(rows, want), rows, want)
	}
	if m.BufferedBytes() != 0 || m.TakeFinishedSource() != Sanitize(source) {
		return nil, fmt.Errorf("finished source or reset mismatch after byte %d", prefix)
	}
	if checkPreview {
		for _, row := range rows {
			if !utf8.ValidString(row) || strings.Contains(row, "\x1b]") {
				return nil, fmt.Errorf("invalid UTF-8 or unsanitized terminal payload: %q", row)
			}
		}
		const next = "second run"
		nextRows := append(m.feedStable(next), m.Finish()...)
		if !slices.Equal(nextRows, corpusRows(next, width, soft)) || m.TakeFinishedSource() != next {
			return nil, fmt.Errorf("second run was not independent: %q", nextRows)
		}
	}
	return rows, nil
}

func TestLiveFallback(t *testing.T) {
	const capBytes = maxMarkdownActiveSource
	const marker = "**bold** "
	largeLine := strings.Repeat("a", capBytes+1)
	for _, width := range []int{80, 81} {
		for _, soft := range []bool{false, true} {
			t.Run(fmt.Sprintf("width=%d/soft=%t", width, soft), func(t *testing.T) {
				display := DefaultDisplaySettings()
				display.SoftWrap = soft
				core := func(source string) []string {
					return renderMarkdownCoreWithStyle(source, width, false, display, mdStyle{token: TokenText})
				}
				for _, size := range []int{capBytes - 1, capBytes, capBytes + 1} {
					for _, ending := range []string{"", "\n"} {
						source := marker + strings.Repeat("a", size-len(marker)-len(ending)) + ending
						want := core(source)
						if size > capBytes {
							want = wrapAssistantFragment(strings.TrimSuffix(source, "\n"), width)
						}
						for _, step := range []int{len(source), len(source) - 1, 257} {
							trialLiveSettlement(t, source, width, soft, step, want)
						}
						c, vt, _ := newTestConsole(width, 24)
						c.SetPresentation(PresentationSnapshot{NoColor: true, Display: display})
						stream := NewStreamer(StreamOutput{Console: c}, true)
						stream.Delta(source)
						stream.Flush()
						stream.Close()
						text := strings.Join(vt.Scrollback, "\n") + "\n" + vt.Text()
						body := source
						if ending == "" {
							body += "\n"
						}
						count := 0
						if len(body) > capBytes {
							count = 1
						}
						if c.Err() != nil || stream.err != nil || len(c.documentBlocks) != 1 || c.documentBlocks[0].Text != body || strings.Count(text, marker) != count || strings.Count(text, "bold") != 1 {
							t.Fatalf("console close: size=%d LF=%t: literal=%d want=%d bold=%d blocks=%d (console=%v stream=%v)", size, ending != "", strings.Count(text, marker), count, strings.Count(text, "bold"), len(c.documentBlocks), c.Err(), stream.err)
						}
					}
				}
				// An interrupted fence still gets a closing row. The literal
				// fallback already supplied its body, so it is not an empty fence.
				fence := core("~~~\nx\n~~~")
				openAndBody := append([]string{fence[0]}, wrapAssistantFragment(largeLine, width)...)
				for _, ending := range []string{"\n~~~", "\n~~~\n", "", "\n"} {
					closeRow := fence[len(fence)-1]
					if strings.Contains(ending, "~~~") {
						closeRow = MessageIndent + "~~~" // A real closer stays literal in fallback.
					}
					wantFence := append(openAndBody, closeRow)
					rows := trialLiveSettlement(t, "~~~\n"+largeLine+ending, width, soft, 257, nil)
					if !slices.Equal(rows, wantFence) {
						t.Errorf("oversized fence ending %q: first difference at row %d, got %d rows, want %d", ending, fallbackRowMismatch(rows, wantFence), len(rows), len(wantFence))
					}
				}
				// A fence opened in literal mode is only tracked to prevent early resumption.
				literal := trialLiveSettlement(t, largeLine+"\n~~~\nbody", width, soft, 257, nil)
				if len(literal) == 0 || literal[len(literal)-1] != MessageIndent+"body" {
					t.Error("literal opener acquired a synthetic close")
				}
				nearCap := "**a** " + strings.Repeat("x", 65_527) + "\n\nbb\n"
				for _, step := range []int{len(nearCap), capBytes, capBytes - 1, 257} {
					trialLiveSettlement(t, nearCap, width, soft, step, core(nearCap))
				}
				for _, source := range []string{
					strings.Repeat(" ", capBytes+1) + "\n**MARK**\n\n**NEXT**\n",
					"  1. " + largeLine + "\n\n1. **MARK**\n\n**NEXT**\n",
					largeLine + "\n\n" + strings.Repeat("b", 308) + "**MARK**" + strings.Repeat("c", capBytes-316) + "\n\n**NEXT**\n",
					largeLine + "\n" + strings.Repeat(" ", 256) + "x\n**MARK**\n\n**NEXT**\n",
					"~~~\n" + largeLine + "\n~~~" + strings.Repeat(" ", 256) + "x\n\n**MARK**\n~~~\n\n**NEXT**\n",
				} {
					whole := trialLiveSettlement(t, source, width, soft, len(source), nil)
					rows := trialLiveSettlement(t, source, width, soft, 257, whole)
					var plain strings.Builder
					for _, row := range rows {
						plain.WriteString(strings.TrimPrefix(Sanitize(row), MessageIndent))
					}
					if strings.Count(plain.String(), "**MARK**") != 1 || !strings.HasSuffix(strings.Join(rows, ""), strings.Join(core("**NEXT**"), "")) || strings.Contains(plain.String(), "**NEXT**") {
						t.Fatalf("unsafe resumption or missing final bold row: width=%d soft=%t", width, soft)
					}
				}
				for _, base := range []string{"x", "界"} {
					// U+0301 COMBINING ACUTE ACCENT forces one oversized grapheme.
					source := base + strings.Repeat("\u0301", 32_768)
					for _, step := range []int{len(source), 257} {
						var joined strings.Builder
						for _, row := range trialLiveSettlement(t, source, width, soft, step, nil) {
							if !utf8.ValidString(row) || !strings.HasPrefix(row, MessageIndent) {
								t.Fatalf("invalid literal row with base %q", base)
							}
							joined.WriteString(strings.TrimPrefix(row, MessageIndent))
						}
						if joined.String() != source {
							t.Fatalf("grapheme lost bytes: base=%q got=%d want=%d", base, joined.Len(), len(source))
						}
					}
				}
			})
		}
	}
	prefixes := []string{
		"[a](/url)", "two\twords", "<https://example.test>", "`[id]`",
		"- item\n\ntwo\twords", "> quote\n\ntwo\twords", "a|b\n---|---\n\n[a](/url)",
		"- [a](/url)\n\noutside", "> [a](/url)\n\noutside", "a|b\n---|---\n[x](/z)|y\n\noutside",
		"# [a](/url)", "# <https://example.test>", "# two\twords", "- [x] task\n\noutside", "[id]",
	}
	for _, soft := range []bool{true, false} {
		display := DefaultDisplaySettings()
		display.SoftWrap = soft
		for _, prefix := range prefixes {
			t.Run(fmt.Sprintf("%s/soft=%t", prefix, soft), func(t *testing.T) {
				source := prefix + "\n\n" + strings.Repeat("**small** paragraph "+strings.Repeat("x", 100)+"\n\n", 600)
				if prefix == "[id]" {
					rows := trialLiveSettlement(t, source, 80, soft, 256, nil)
					if n := strings.Count(strings.Join(rows, ""), "**small**"); n != 600 {
						t.Fatalf("literal markers = %d, want 600", n)
					}
					return
				}
				want := renderMarkdownCoreWithStyle(source, 80, false, display, mdStyle{token: TokenText})
				trialLiveSettlement(t, source, 80, soft, 256, want)
			})
		}
	}
}

func TestChromeWire(t *testing.T) {
	chunks := chromeChunks()
	for _, dynamic := range []bool{false, true} {
		h := sha256.New()
		sink := chromeTraffic(t, chunks, dynamic, h)
		t.Logf("signature dynamic=%t %d bytes/%d writes %x", dynamic, sink.bytes, sink.calls, h.Sum(nil))
	}
	h := sha256.New()
	s, _ := (flowCase{}).start(h)
	c := s.console
	for i, width := range []int{80, 80, 40, 25, 80, 80, 80, 80, 80, 80} {
		s.width = width
		s.height = []int{24, 24, 10, 4, 12, 24, 24, 24, 24, 24}[i]
		if i == 1 {
			c.Editor.Insert("Hello 世界\nsecond line")
		}
		if i == 5 {
			c.Editor.Clear()
		}
		p := c.GetPresentation()
		p.NoColor = i < 4
		p.Quota = FooterQuota{Label: "quota 20%"}
		if i == 8 {
			p.Quota.Deadline = time.Unix(1, 0)
		}
		if i > 5 {
			p.Model = "model-two"
		}
		c.SetPresentation(p)
		c.Status([]string{"⠋ Waiting…", "⠹ Active…"}[i%2])
		c.Draw()
		if c.Err() != nil {
			t.Fatal(c.Err())
		}
	}
	t.Logf("signature changes %d bytes/%d writes %x", s.sink.bytes, s.sink.calls, h.Sum(nil))
}
