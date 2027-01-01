//go:build rapidtrial

package terminal

import (
	"flag"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func requireMarkdownRapidSeed(t *testing.T) {
	t.Helper()
	if flag.Lookup("rapid.seed").Value.String() == "0" {
		t.Fatal("set a nonzero Rapid seed: go test -count=1 -v -tags rapidtrial -run '^TestRapidLayout$' ./internal/terminal -args -rapid.seed=4107 -rapid.checks=100 -rapid.failfile= -rapid.nofailfile")
	}
}

func drawMarkdownCuts(t *rapid.T, source string, minStep, maxStep int) []int {
	var cuts []int
	for end := 0; end < len(source); {
		end = min(len(source), end+rapid.IntRange(minStep, maxStep).Draw(t, "byte step"))
		cuts = append(cuts, end)
	}
	return cuts
}

func TestRapidLayout(t *testing.T) {
	requireMarkdownRapidSeed(t)
	enableTestColor(t)
	palette := liveLayoutTheme(t)
	rapid.Check(t, func(t *rapid.T) {
		var source strings.Builder
		source.WriteString("Start")
		for range 9 {
			source.WriteString(strings.Repeat(" ", rapid.IntRange(1, 4).Draw(t, "spaces")))
			source.WriteString(rapid.SampledFrom(liveLayoutWords).Draw(t, "word"))
		}
		text := source.String()
		live := NewMarkdownStream(19, false)
		start := 0
		for _, end := range drawMarkdownCuts(t, text, 1, 24) {
			width := rapid.IntRange(8, 29).Draw(t, "width")
			height := rapid.IntRange(1, 8).Draw(t, "height")
			checkLiveLayoutPrefix(t, live, palette, text, start, end, width, height)
			start = end
		}
	})
}

func TestRapidDecode(t *testing.T) {
	requireMarkdownRapidSeed(t)
	rapid.Check(t, func(t *rapid.T) {
		var decorated strings.Builder
		for _, r := range liveDecodeClean {
			decorated.WriteString(rapid.SampledFrom(liveDecodeControls).Draw(t, "control"))
			decorated.WriteRune(r)
		}
		text := decorated.String()
		raw := string(rapid.SliceOfN(rapid.Byte(), 96, 96).Draw(t, "raw bytes"))
		checkLiveDecode(t, text, liveDecodeClean, []int{len(text)}, true)
		checkLiveDecode(t, text, liveDecodeClean, drawMarkdownCuts(t, text, 5, 16), true)
		checkLiveDecode(t, raw, "", []int{len(raw)}, false)
		checkLiveDecode(t, raw, "", drawMarkdownCuts(t, raw, 5, 16), false)
	})
}
