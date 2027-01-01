//go:build localperf

package terminal

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func corpusRows(source string, width int, soft bool) []string {
	display := DefaultDisplaySettings()
	display.SoftWrap = soft
	rows := renderMarkdownCoreWithStyle(Sanitize(source), width, false, display, mdStyle{token: TokenText})
	if rows == nil {
		return []string{} // an empty reference is still checked
	}
	return rows
}

func corpusCase(source string, width int, soft bool, chunks []string, previews int) error {
	want := corpusRows(source, width, soft)
	if _, err := collectLiveSettlement(source, width, soft, slices.Values([]string{source}), want, 0); err != nil {
		return fmt.Errorf("whole feed: %w", err)
	}
	if _, err := collectLiveSettlement(source, width, soft, slices.Values(chunks), want, previews); err != nil {
		return fmt.Errorf("fragmented feed: %w", err)
	}
	return nil
}

func corpusChunks(source string, schedule *rand.Rand, maxStep int) []string {
	var chunks []string
	for len(source) > 0 {
		n := min(1+schedule.Intn(maxStep), len(source))
		chunks = append(chunks, source[:n])
		source = source[n:]
	}
	return chunks
}

func TestLiveCorpus(t *testing.T) {
	const expected = 39_474
	count := 0
	failures := 0
	check := func(family string, seed int64, index, width int, soft bool, source string, chunks []string) {
		count++
		if err := corpusCase(source, width, soft, chunks, 0); err != nil {
			failures++
			if failures <= 12 {
				t.Errorf("%s seed=%d case=%d width=%d soft=%t source=%q chunks=%q: %v", family, seed, index, width, soft, source, chunks, err)
			}
		}
	}
	pieces := []string{"text", "**x**", "_z_", "~~x~~", "`code`", "# one", "a\nb", "---", "1. first", "1. next", "1.", "- item", "  child", "> q", "[id]", "[id]: /dest", "~~~go\nx\n~~~", "a|b\n---|---\nx|y", "    abc", "界👩‍💻", "#\u20e3", "a\tb", "> ~~~\n> x\n> ~~~"}
	groups := []struct {
		name string
		seed int64
		docs []string
	}{{name: "structured"}, {name: "noise", seed: 4107}, {name: "holdout", seed: 9352}}
	for _, a := range pieces {
		for _, b := range pieces {
			groups[0].docs = append(groups[0].docs, a+"\n\n"+b+"\n")
		}
	}
	rng := rand.New(rand.NewSource(4107))
	for range 512 {
		var b strings.Builder
		for i := rng.Intn(7) + 1; i > 0; i-- {
			s := pieces[rng.Intn(len(pieces))]
			b.WriteString(s[:1+rng.Intn(len(s))])
			b.WriteString([]string{"", " ", "\n", "\n\n", "*", "\t", "\xff"}[rng.Intn(7)])
		}
		groups[1].docs = append(groups[1].docs, b.String())
	}
	more := append(slices.Clone(pieces), "~~~go\n> ~~~\nstill code\n~~~", "```\n  ```\n", "~~~`abc\nx\n~~~", "-", "2)", "***", "[id]: <url>", "[ref][id]", "<div>", "</div>", "<!--", "-->", "###", " > quote", "\tcode", "# hi\n\n> ", "~~~go\nblank\n\nmore\n~~~", "```go\na\tb\n```", "   ~~~\nx\n   ~~~")
	rng = rand.New(rand.NewSource(9352))
	for range 2000 {
		var b strings.Builder
		for i := rng.Intn(4) + 2; i > 0; i-- {
			b.WriteString(more[rng.Intn(len(more))])
			b.WriteString([]string{"\n", "\n\n", "\n\n ", "\n\n\t", " "}[rng.Intn(5)])
		}
		groups[2].docs = append(groups[2].docs, b.String())
	}
	for _, group := range groups {
		for i, source := range group.docs {
			for _, soft := range []bool{false, true} {
				check(group.name, group.seed, i, []int{17, 80}[i%2], soft, source, fallbackParityChunks(source, 1))
			}
		}
	}
	if count != 6082 {
		t.Fatalf("structured, noise and holdout cases: %d, want 6082", count)
	}

	const freshSeed = 92031
	rng = rand.New(rand.NewSource(freshSeed))
	atoms := []string{"[id]: /target", "[id]", "  - a", "1)", "1. first", "<div>", "</div>", "----", "|t|u|", "---|---", "x|y", "~", "```go", "~~~", " > ```", "> x", "\t*foo*", "x\t", "x  ", "==", "<https://example.test>", "<b>", "界", "#", "x\u0301", "**", "|", "_", "`", "\\", "  ", "\r", "\xff", "\n\n"}
	for group := 0; group < 2; group++ {
		for i := range 2048 {
			var b strings.Builder
			if group == 0 {
				for n := 1 + rng.Intn(14); n > 0; n-- {
					b.WriteString(atoms[rng.Intn(len(atoms))])
					b.WriteString([]string{"\n", "\n\n", " ", ""}[rng.Intn(4)])
				}
			} else {
				data := make([]byte, 1+rng.Intn(127))
				_, _ = rng.Read(data)
				b.Write(data)
			}
			source := b.String()
			for _, soft := range []bool{false, true} {
				check(fmt.Sprintf("fresh-%d", group), freshSeed, i, []int{9, 33, 80}[i%3], soft, source, fallbackParityChunks(source, 3))
			}
		}
	}
	if count != 6082+8192 {
		t.Fatalf("fresh cases: %d, want 8192", count-6082)
	}

	atoms = []string{"[id]", "[id]: /a", "[id]: /b", "[x](url)", "a\tb", "<https://a.test>", "<b>", "</b>", "|u|v|", "~~~|**", "```go", "```", "~~~", " > ~~~", "> x", "- \t[x] z", "- item", "2. aa", "  next", "    c", "<div>", "---|---", "---", "#", "*", "**ok**", "_word_", "x", "界", "\u0301", "`[id]`", "[a][id]", " ![id]", "[id][]", "# [id]", "[x](/a) [id]", "[a](<z>)", "a|b", "\\[id]", "#x", "   ", "\t"}
	for _, seed := range []int64{7871, 8459, 9157, 9677, 13691, 29837, 38053} {
		rng = rand.New(rand.NewSource(seed))
		schedule := rand.New(rand.NewSource(seed + 1))
		for i := range 1800 {
			var b strings.Builder
			for n := 2 + rng.Intn(12); n > 0; n-- {
				b.WriteString(atoms[rng.Intn(len(atoms))])
				b.WriteString([]string{"\n", "\n\n", "\n\n", " ", ""}[rng.Intn(5)])
			}
			source := b.String()
			for _, soft := range []bool{true, false} {
				check("novel", seed, i, []int{9, 33, 80}[i%3], soft, source, corpusChunks(source, schedule, 7))
			}
		}
	}
	if count != expected {
		t.Fatalf("total cases: %d, want %d", count, expected)
	}
	t.Logf("%d historical comparisons (6082 + 8192 + 25200), %d failed", count, failures)
	t.Run("generated and mutated", testGeneratedLiveMarkdown)
	t.Run("byte_ingestion_at_cap", testMarkdownByteIngestionAtCap)
}

func testMarkdownByteIngestionAtCap(t *testing.T) {
	short := strings.Repeat("a", maxMarkdownActiveSource-1)
	full := short + "a"
	const runeText = "界"
	for _, tc := range []struct {
		name      string
		fragments []string
		want      string
	}{
		{"below", []string{short}, short},
		{"at", []string{full}, full},
		{"over", []string{full, "x"}, full + "x"},
		{"newline", []string{full, "\n"}, full + "\n"},
		{"split_rune", []string{short, runeText[:1], runeText[1:]}, short + runeText},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkMarkdownByteIngestion(t, tc.fragments, tc.want)
		})
	}
}

const maxCorpusSource = 2048
const maxCorpusEvents = 32

// A tree node owns its inline source or wraps one other block. The generator
// never reads a delivery schedule. Depth is at most four.
type corpusBlock struct {
	kind  int
	text  string
	child *corpusBlock
}

const (
	corpusParagraph = iota
	corpusHeading
	corpusList
	corpusQuote
	corpusFence
	corpusTable
	corpusKinds
)

func (b corpusBlock) markdown() string {
	switch b.kind {
	case corpusHeading:
		return "## " + b.text
	case corpusList:
		return "- first\n  " + strings.ReplaceAll(b.child.markdown(), "\n", "\n  ") + "\n-"
	case corpusQuote:
		return "> " + strings.ReplaceAll(b.child.markdown(), "\n", "\n> ")
	case corpusFence:
		return "~~~go\n" + b.text + "\n~~~"
	case corpusTable:
		return "| cell | number |\n| --- | --- |\n| " + b.text + " | 1 |"
	default:
		return b.text
	}
}

func generatedCorpusSource(rng *rand.Rand, root int, covered *[corpusKinds]bool) string {
	inlines := []string{"`code`", "**emphasis**", "~~strike~~", "\\*escape", "[link](/dest)", "[ref]", "**_adjacent_**", "界👩🏽‍🚀⌚︎ 1\u20e3 e\u0301"}
	var node func(int, int) *corpusBlock
	node = func(kind, depth int) *corpusBlock {
		if depth == 1 && (kind == corpusList || kind == corpusQuote) {
			kind = corpusParagraph
		}
		covered[kind] = true
		b := &corpusBlock{kind: kind, text: inlines[rng.Intn(len(inlines))]}
		if kind == corpusList || kind == corpusQuote {
			b.child = node(rng.Intn(corpusKinds), depth-1)
		}
		return b
	}
	var doc strings.Builder
	for i, blocks := 0, 3+rng.Intn(3); i < blocks; i++ {
		kind := rng.Intn(corpusKinds)
		if i == 0 {
			kind = root
		}
		doc.WriteString(node(kind, 4).markdown())
		doc.WriteString("\n\n")
	}
	doc.WriteString("[ref]: /target\n")
	return doc.String()
}

func mutateCorpusSource(source string, kind int, rng *rand.Rand) string {
	i := rng.Intn(len(source))
	switch kind {
	case 0:
		if at := strings.IndexAny(source, "*~`[]_#|>"); at >= 0 {
			return source[:at] + source[at+1:]
		}
		return source[:i] + source[i+1:]
	case 1:
		return source + "\n~~~text\nunclosed\n~~"
	case 2:
		return source[:i] + "\n\t " + source[i:]
	case 3:
		return source + "\nend\n---\n"
	default:
		return source[:i] + "\xff\x1b[31m\x1b]OSC_PAYLOAD\a" + source[i:]
	}
}

func boundedCorpusChunks(source string, rng *rand.Rand, width int) []string {
	var options []int
	for i := 1; i < len(source); i++ {
		if !utf8.RuneStart(source[i]) || strings.ContainsRune("*~`[]_#|>\n", rune(source[i])) || i%width == width-1 {
			options = append(options, i)
		}
	}
	rng.Shuffle(len(options), func(i, j int) { options[i], options[j] = options[j], options[i] })
	cuts := options[:min(maxCorpusEvents-3, len(options))]
	slices.Sort(cuts)
	cuts = append(cuts, len(source))
	chunks := []string{""}
	prev := 0
	for _, cut := range cuts {
		chunks = append(chunks, source[prev:cut])
		prev = cut
	}
	return append(chunks, "")
}

func testGeneratedLiveMarkdown(t *testing.T) {
	var covered [corpusKinds]bool
	count, failed := 0, 0
	for i := range 128 {
		seed := int64(4107 + i)
		rng := rand.New(rand.NewSource(seed))
		if err := checkGeneratedHardBreak(rng.Intn(1000)); err != nil {
			t.Fatalf("seed=%d: %v", seed, err)
		}
		original := generatedCorpusSource(rng, i%corpusKinds, &covered)
		for variant, source := range []string{original, mutateCorpusSource(original, i%5, rng)} {
			if len(source) > maxCorpusSource {
				t.Fatalf("seed %d exceeded source bound", seed)
			}
			width := []int{9, 33, 80}[i%3]
			for _, soft := range []bool{false, true} {
				for _, schedule := range []int64{17, 257} {
					chunks := boundedCorpusChunks(source, rand.New(rand.NewSource(schedule)), width)
					count++
					if err := corpusCase(source, width, soft, chunks, 8); err != nil {
						failed++
						if failed <= 8 {
							t.Errorf("seed=%d variant=%d schedule=%d width=%d soft=%t source=%q chunks=%q: %v", seed, variant, schedule, width, soft, source, chunks, err)
						}
					}
					if variant == 1 && i < 8 {
						// Model an interruption after all but the final event. Only
						// delivered bytes belong in the reference for this run.
						accepted := chunks[:len(chunks)-2]
						prefix := strings.Join(accepted, "")
						if err := corpusCase(prefix, width, soft, accepted, 0); err != nil {
							t.Errorf("interrupted seed=%d schedule=%d width=%d soft=%t accepted=%q: %v", seed, schedule, width, soft, prefix, err)
						}
					}
				}
			}
		}
	}
	for kind, seen := range covered {
		if !seen {
			t.Errorf("block kind %d not generated", kind)
		}
	}
	if count != 1024 {
		t.Fatalf("generated mutation matrix: %d, want 1024", count)
	}
	t.Logf("%d generated and mutated comparisons, %d failed", count, failed)
}

func checkGeneratedHardBreak(n int) error {
	label := fmt.Sprintf("part %03d", n)
	// Predict the styled span and hard break independently, then encode them.
	want := []string{"  \x1b[1m" + label + "\x1b[0m", "  next line"}
	source := "**" + label + "**  \nnext line"
	for _, soft := range []bool{false, true} {
		if _, err := collectLiveSettlement(source, 80, soft, slices.Values(fallbackParityChunks(source, 3)), want, 0); err != nil {
			return err
		}
	}
	return nil
}

func FuzzLiveMarkdown(f *testing.F) {
	for _, source := range []string{
		"a|b\n---|---\n\nnext", "1. first\n\n1. second", "text\n#x\n\nend",
		"~~~go\na\tb\n> ~~~\nstill code\n~~~", "[id]\n\n[id]: /late\n",
		"**lead ⌚︎ 👩🏽‍🚀 1\u20e3 界**", "a\xff\x1b]OSC_PAYLOAD\ab", "", "> [id]\n\n[id]: /late\n",
	} {
		f.Add([]byte(source), []byte{1, 3, 8, 17})
	}
	f.Fuzz(func(t *testing.T, raw, schedule []byte) {
		if len(raw) > maxCorpusSource || len(schedule) > maxCorpusEvents {
			return
		}
		source := string(raw)
		var chunks []string
		offset := 0
		for _, n := range schedule {
			end := min(len(source), offset+int(n))
			chunks = append(chunks, source[offset:end])
			offset = end
		}
		chunks = append(chunks, source[offset:])
		for _, soft := range []bool{false, true} {
			if err := corpusCase(source, 33, soft, chunks, 8); err != nil {
				t.Fatalf("soft=%t source=%q schedule=%v: %v", soft, source, schedule, err)
			}
		}
	})
}
