package terminal

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"

	pitheme "github.com/hypernewbie/psi/internal/theme"
	"github.com/rivo/uniseg"
)

func liveLayoutTheme(t *testing.T) *pitheme.Theme {
	t.Helper()
	doc, err := pitheme.BuiltinDocument("dark")
	if err != nil {
		t.Fatal(err)
	}
	palette, err := doc.Compile(pitheme.ColorModeTruecolor)
	if err != nil {
		t.Fatal(err)
	}
	return palette
}

type markdownPropertyTest interface {
	Helper()
	Fatalf(format string, args ...any)
}

func checkPreviewSuffix(t markdownPropertyTest, m *MarkdownStream, height int, cold []string) []string {
	t.Helper()
	got := m.previewWindow(height)
	want := cold[max(0, len(cold)-height):]
	if !slices.Equal(got, want) {
		t.Fatalf("source=%q width=%d height=%d: preview=%q cold=%q", m.Source(), m.width, height, got, want)
	}
	return got
}

func TestStackTraversal(t *testing.T) {
	for _, text := range []string{
		"", "plain ASCII", "a\u0301bc", "key 1️⃣ end", "👩🏽‍🚀 then 🇺🇸", "⌚︎✈️",
		"\xff\x80abcd\u0301\xfe", "12345678\tx\t世界", "a\r\nb", "界abc\u0301de",
	} {
		t.Run(fmt.Sprintf("%q", text), func(t *testing.T) {
			cells := 0
			gr := uniseg.NewGraphemes(text)
			for gr.Next() {
				if gr.Str() == "\t" {
					cells += 8 - cells%8
				} else {
					cells += literalTestWidth(gr.Str(), uniseg.StringWidth(gr.Str()))
				}
			}
			if got := CellWidth(text); got != cells {
				t.Fatalf("CellWidth(%q) = %d, want %d", text, got, cells)
			}
			gr = uniseg.NewGraphemes(text)
			rest, state := text, -1
			for rest != "" {
				cluster, next, width, nextState := nextMarkdownCluster(rest, state)
				if len(next) >= len(rest) || len(cluster)+len(next) != len(rest) || rest[len(cluster):] != next {
					t.Fatalf("invalid cluster boundary: stepped from %q to %q with cluster %q", rest, next, cluster)
				}
				if !gr.Next() || cluster != gr.Str() || width != literalTestWidth(gr.Str(), gr.Width()) {
					t.Fatalf("cluster %q (%d cells), want %q (%d cells)", cluster, width, gr.Str(), literalTestWidth(gr.Str(), gr.Width()))
				}
				rest, state = next, nextState
			}
			if gr.Next() {
				t.Fatalf("traversal left cluster %q unprocessed", gr.Str())
			}
		})
	}
}

func TestStreamWindowMatchesFullTail(t *testing.T) {
	palette := liveLayoutTheme(t)
	for _, src := range []string{
		"A ⌚︎ and 1️⃣", "A café é 👩🏽‍🚀", "Word " + strings.Repeat("x", 19) + " end", "**late bold** punctuation", "text www.example.org",
		"[link](/url)\n\nPlain next", "~~~go\nprint()\n~~~\nNext", "a | b\n--- | ---\nc | d", "A\x1b[31mred\x1b[0m\tend",
	} {
		t.Run(src, func(t *testing.T) {
			for cut := 0; cut <= len(src); cut++ {
				m := NewMarkdownStream(9, false)
				m.feedStable(src[:cut])
				checkPreviewSuffix(t, m, 4, m.DisplayTail())
				m.SetWidth(13)
				m.SetTheme(palette)
				checkPreviewSuffix(t, m, 2, m.DisplayTail())
				m.feedStable(src[cut:])
				checkPreviewSuffix(t, m, 5, m.DisplayTail())
				m.Finish()
				if m.layout != nil {
					t.Fatal("finished stream kept its literal cursor")
				}
			}
		})
	}
}

func TestThinkingFenceMatchesThemedMarkdown(t *testing.T) {
	enableTestColor(t)
	const source = "~~~go\nbody\n~~~\n"
	m := NewMarkdownStream(40, false)
	m.SetTheme(liveLayoutTheme(t))
	m.SetStyle(thinkingStyle())
	rows := m.feedStable(source)
	rows = append(rows, m.Finish()...)
	want := renderMarkdownCoreWithStyle(source, 40, false, m.display, thinkingStyle(), m.palette)
	if !slices.Equal(rows, want) {
		t.Fatalf("themed reasoning fence: got %q, want %q", rows, want)
	}
}

func TestLiveLateStrong(t *testing.T) {
	enableTestColor(t)
	m := NewMarkdownStream(26, false)
	m.feedStable("**Plain until the closing")
	before := slices.Clone(checkPreviewSuffix(t, m, 4, m.DisplayTail()))
	if m.layout == nil || m.layout.stopped || !strings.Contains(strings.Join(before, "\n"), "**Plain") {
		t.Fatalf("open strong marker was not previewed literally: %q", before)
	}
	m.feedStable(" marker**")
	after := checkPreviewSuffix(t, m, 4, m.DisplayTail())
	bold := StyledRow{Spans: []StyledSpan{{Text: "Plain", Token: TokenText, Bold: true}}}.SerializeWithTheme(nil, false)
	if !m.layout.stopped || bold == "Plain" || !strings.Contains(after[0], strings.TrimSuffix(bold, "\x1b[0m")) || strings.Contains(strings.Join(after, "\n"), "**") {
		t.Fatalf("closing delimiter did not replace the literal preview with bold: %q", after)
	}
}

func literalTestWidth(cluster string, width int) int {
	// COMBINING ENCLOSING KEYCAP takes two cells with an ASCII base.
	if len(cluster) > 0 && strings.ContainsRune("#*0123456789", rune(cluster[0])) && strings.HasSuffix(cluster, "\u20e3") {
		return 2
	}
	return width
}

// This whole-source wrapper groups words and separator runs before it places
// any of their graphemes. It does not use or inspect the incremental cursor.
func literalTestRows(text string, width int, indent string) []string {
	var rows []string
	var row strings.Builder
	cells := 0
	limit := width - 1 - len(indent)
	flush := func() {
		rows = append(rows, indent+row.String())
		row.Reset()
		cells = 0
	}
	for text != "" {
		wordStart := len(text) - len(strings.TrimLeft(text, " "))
		spaces := text[:wordStart]
		word, _, _ := strings.Cut(text[wordStart:], " ")
		text = text[wordStart+len(word):]
		if word == "" {
			break
		}
		wordCells := 0
		gr := uniseg.NewGraphemes(word)
		for gr.Next() {
			wordCells += literalTestWidth(gr.Str(), gr.Width())
		}
		if cells > 0 {
			if cells+len(spaces)+wordCells > limit {
				flush()
			} else {
				row.WriteString(spaces)
				cells += len(spaces)
			}
		}
		gr.Reset()
		for gr.Next() {
			w := literalTestWidth(gr.Str(), gr.Width())
			if cells+w > limit {
				flush()
			}
			row.WriteString(gr.Str())
			cells += w
		}
	}
	if row.Len() > 0 {
		flush()
	}
	return rows
}

var liveLayoutWords = []string{"world", "⌚︎", "1️⃣", "Café", "👩🏽‍🚀", "世界", strings.Repeat("x", 43)}

func checkLiveLayoutPrefix(t markdownPropertyTest, live *MarkdownStream, palette *pitheme.Theme, text string, start, end, width, height int) {
	t.Helper()
	live.feedStable(text[start:end])
	live.SetWidth(width)
	if end%2 == 0 {
		live.SetTheme(palette)
	} else {
		live.SetTheme(nil)
	}
	if end%3 == 0 {
		live.layout = nil // Simulate loss of the resumable cursor.
	}
	cold := NewMarkdownStream(width, false)
	cold.SetTheme(live.palette)
	cold.feedStable(text[:end])
	got := checkPreviewSuffix(t, live, height, cold.DisplayTail())
	want := literalTestRows(cold.Source(), width, cold.display.transcriptIndent())
	want = want[max(0, len(want)-height):]
	plain := make([]string, len(got))
	for i, row := range got {
		plain[i] = Sanitize(row)
	}
	if !slices.Equal(plain, want) {
		t.Fatalf("literal breaks differ: %q != %q", plain, want)
	}
}

func TestLivePropertyLayout(t *testing.T) {
	palette := liveLayoutTheme(t)
	for _, sample := range []struct {
		text  string
		cells int
	}{
		{"⌚", 2}, {"⌚︎", 1}, {"1️⃣", 2}, {"é", 1}, {"👩🏽‍🚀", 2}, {"界", 2},
	} {
		g := uniseg.NewGraphemes(sample.text)
		if !g.Next() || literalTestWidth(g.Str(), g.Width()) != sample.cells || g.Next() {
			t.Fatalf("literal width for %q is not %d cells", sample.text, sample.cells)
		}
	}
	// Adding VARIATION SELECTOR-15 must retract a speculative wrap.
	m := NewMarkdownStream(9, true)
	indent := m.display.transcriptIndent()
	limit := m.width - 1 - len(indent)
	m.feedStable(strings.Repeat("A", limit-1) + "⌚")
	if got := checkPreviewSuffix(t, m, 5, m.DisplayTail()); len(got) != 2 {
		t.Fatal("WATCH preview should occupy two rows")
	}
	m.feedStable("\ufe0e")
	if got := checkPreviewSuffix(t, m, 5, m.DisplayTail()); len(got) != 1 || m.layout == nil || m.layout.stopped {
		t.Fatal("variation selector did not replace the pending cluster")
	}
	for _, sourceSeed := range []int64{4107, 92031} {
		gen := rand.New(rand.NewSource(sourceSeed))
		var source strings.Builder
		source.WriteString("Start")
		for range 9 {
			source.WriteString(strings.Repeat(" ", 1+gen.Intn(4)))
			source.WriteString(liveLayoutWords[gen.Intn(len(liveLayoutWords))])
		}
		text := source.String()
		for _, scheduleSeed := range []int64{17, 257} {
			t.Run(fmt.Sprintf("%d/%d", sourceSeed, scheduleSeed), func(t *testing.T) {
				t.Logf("input: %q", text)
				schedule := rand.New(rand.NewSource(scheduleSeed))
				live := NewMarkdownStream(19, false)
				for start := 0; start < len(text); {
					end := min(len(text), start+1+schedule.Intn(24))
					height := 1 + schedule.Intn(8)
					width := 8 + schedule.Intn(22)
					t.Logf("offset=%d next=%d width=%d height=%d evicted=%t", start, end, width, height, end%3 == 0)
					checkLiveLayoutPrefix(t, live, palette, text, start, end, width, height)
					start = end
				}
			})
		}
	}
}
