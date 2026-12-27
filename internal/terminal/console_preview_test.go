package terminal

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/testutil"
	"github.com/hypernewbie/psi/internal/testutil/leakcheck"
)

const (
	previewTextMarker   = "ALPHAéTEXT"
	previewHiddenMarker = "HIDDENREASON"
	previewFinalMarker  = "OMEGATEXT"
	previewOSCPayload   = "SECRETOSC"
)

// previewStep is one console operation in the preview transition test. The
// ordering of text, hidden reasoning, closes and final text stays explicit so
// the split and unsplit runs use the same transitions.
type previewStep struct {
	thinking bool
	close    bool
	text     string
}

func runConsolePreviewSteps(t *testing.T, steps []previewStep) (*testutil.VTModel, []string) {
	t.Helper()
	c, vt, _ := newTestConsole(80, 24)
	c.SetPresentation(PresentationSnapshot{NoColor: true, Display: DisplaySettings{HideThinking: true}})
	var hiddenFrames []string
	record := func() {
		hiddenFrames = append(hiddenFrames, thinkingVisible(vt))
	}
	for _, step := range steps {
		if step.close {
			var err error
			if step.thinking {
				err = c.CloseThinking()
			} else {
				err = c.CloseMarkdown()
			}
			if err != nil {
				t.Fatalf("close thinking=%t: %v", step.thinking, err)
			}
		} else {
			var (
				n   int
				err error
			)
			if step.thinking {
				n, err = c.ThinkingWrite([]byte(step.text))
			} else {
				n, err = c.MarkdownWrite([]byte(step.text))
			}
			if err != nil || n != len(step.text) {
				t.Fatalf("write thinking=%t %q = (%d, %v), want (%d, nil)", step.thinking, step.text, n, err, len(step.text))
			}
		}
		if err := c.Err(); err != nil {
			t.Fatalf("Console.Err after step thinking=%t close=%t: %v", step.thinking, step.close, err)
		}
		record()
	}
	c.SetPresentation(PresentationSnapshot{NoColor: true})
	c.RequestFullRedraw()
	c.Draw()
	if err := c.Err(); err != nil {
		t.Fatalf("Console.Err after reveal: %v", err)
	}
	c.Close()
	if err := c.Err(); err != nil {
		t.Fatalf("Console.Err after Close: %v", err)
	}
	return vt, hiddenFrames
}

func TestConsolePreviewTransitions(t *testing.T) {
	defer leakcheck.Verify(t)

	oscPrefix := "\x1b]8;;https://example.test/" + previewOSCPayload
	splitSteps := []previewStep{
		{text: "ALPHA\xc3"},               // Split the two-byte é rune.
		{text: "\xa9TEXT\r"},              // Complete é and hold CR.
		{text: "\n"},                      // Complete the CRLF pair.
		{thinking: true, text: oscPrefix}, // Hold the OSC payload.
		{thinking: true, text: "\x07" + previewHiddenMarker + "\r\n"},
		{thinking: true, close: true},
		{text: previewFinalMarker + "\r\n"},
		{close: true},
	}
	unsplitSteps := []previewStep{
		{text: "ALPHAéTEXT\r\n"},
		{thinking: true, text: oscPrefix + "\x07" + previewHiddenMarker + "\r\n"},
		{thinking: true, close: true},
		{text: previewFinalMarker + "\r\n"},
		{close: true},
	}

	splitVT, splitHidden := runConsolePreviewSteps(t, splitSteps)
	unsplitVT, unsplitHidden := runConsolePreviewSteps(t, unsplitSteps)

	for _, run := range []struct {
		name   string
		frames []string
		want   int
	}{
		{name: "split", frames: splitHidden, want: len(splitSteps)},
		{name: "unsplit", frames: unsplitHidden, want: len(unsplitSteps)},
	} {
		if len(run.frames) != run.want {
			t.Fatalf("%s hidden frame count = %d, want %d", run.name, len(run.frames), run.want)
		}
		for i, frame := range run.frames {
			if strings.Contains(frame, previewHiddenMarker) {
				t.Fatalf("%s hidden frame %d exposed the hidden marker:\n%s", run.name, i, frame)
			}
			if strings.Contains(frame, previewOSCPayload) || strings.Contains(frame, "\x1b") {
				t.Fatalf("%s hidden frame %d exposed the escape payload:\n%q", run.name, i, frame)
			}
		}
	}

	visible := thinkingVisible(splitVT)
	for _, marker := range []string{previewTextMarker, previewHiddenMarker, previewFinalMarker} {
		if !strings.Contains(visible, marker) {
			t.Fatalf("revealed output lost %q:\n%s", marker, visible)
		}
	}
	if strings.Index(visible, previewTextMarker) > strings.Index(visible, previewHiddenMarker) ||
		strings.Index(visible, previewHiddenMarker) > strings.Index(visible, previewFinalMarker) {
		t.Fatalf("revealed output order changed:\n%s", visible)
	}
	if got := strings.Count(visible, previewHiddenMarker); got != 1 {
		t.Fatalf("revealed hidden marker count = %d, want 1:\n%s", got, visible)
	}
	if strings.Contains(visible, previewOSCPayload) || strings.Contains(visible, "\x1b") {
		t.Fatalf("revealed output exposed the escape payload:\n%q", visible)
	}

	if splitVT.Text() != unsplitVT.Text() {
		t.Fatalf("split screen differs from unsplit\nsplit:\n%s\nunsplit:\n%s", splitVT.Text(), unsplitVT.Text())
	}
	if !slices.Equal(splitVT.Scrollback, unsplitVT.Scrollback) {
		t.Fatalf("split scrollback differs from unsplit\nsplit:  %q\nunsplit: %q", splitVT.Scrollback, unsplitVT.Scrollback)
	}
}

func TestConsolePreviewPlainTail(t *testing.T) {
	stream := NewMarkdownStream(80, true)

	stable, borrowed := stream.Feed("ab")
	if len(stable) != 0 {
		t.Fatalf("stable after ab = %q, want none", stable)
	}
	expected := []string{MessageIndent + "ab"}
	if !slices.Equal(borrowed, expected) {
		t.Fatalf("borrowed preview after ab = %q, want %q", borrowed, expected)
	}
	if got := stream.Tail(); !slices.Equal(got, expected) {
		t.Fatalf("Tail after ab = %q, want %q", got, expected)
	}
	saved := stream.Tail()

	stable, borrowed = stream.Feed("c")
	if len(stable) != 0 {
		t.Fatalf("stable after c = %q, want none", stable)
	}
	expected = []string{MessageIndent + "abc"}
	if !slices.Equal(borrowed, expected) {
		t.Fatalf("borrowed preview after c = %q, want %q", borrowed, expected)
	}
	if got := stream.Tail(); !slices.Equal(got, expected) {
		t.Fatalf("Tail after c = %q, want %q", got, expected)
	}
	if !slices.Equal(saved, []string{MessageIndent + "ab"}) {
		t.Fatalf("saved Tail copy changed after the next write: %q", saved)
	}
}

func previewFeedPair(t *testing.T, label string, pub, priv *MarkdownStream, chunk string) {
	t.Helper()
	pubStable, _ := pub.Feed(chunk)
	privStable := priv.feedStable(chunk)
	if !slices.Equal(pubStable, privStable) {
		t.Fatalf("%s stable rows differ for %q\npublic:  %q\nprivate: %q", label, chunk, pubStable, privStable)
	}
	comparePreviewDisplayed(t, label, pub, priv)
}

func comparePreviewDisplayed(t *testing.T, label string, pub, priv *MarkdownStream) {
	t.Helper()
	if pub.Source() != priv.Source() {
		t.Fatalf("%s source differs\npublic:  %q\nprivate: %q", label, pub.Source(), priv.Source())
	}
	if pub.CommittedSource() != priv.CommittedSource() {
		t.Fatalf("%s committed source differs\npublic:  %q\nprivate: %q", label, pub.CommittedSource(), priv.CommittedSource())
	}
	if pubTail, privTail := pub.DisplayTail(), priv.DisplayTail(); !slices.Equal(pubTail, privTail) {
		t.Fatalf("%s display tail differs\npublic:  %q\nprivate: %q", label, pubTail, privTail)
	}
}

func previewFinishPair(t *testing.T, label string, pub, priv *MarkdownStream) {
	t.Helper()
	pubRows, privRows := pub.Finish(), priv.Finish()
	if !slices.Equal(pubRows, privRows) {
		t.Fatalf("%s Finish rows differ\npublic:  %q\nprivate: %q", label, pubRows, privRows)
	}
	pubSource, privSource := pub.TakeFinishedSource(), priv.TakeFinishedSource()
	if pubSource == "" || pubSource != privSource {
		t.Fatalf("%s finished source differs\npublic:  %q\nprivate: %q", label, pubSource, privSource)
	}
	if pub.Source() != "" || priv.Source() != "" {
		t.Fatalf("%s source not reset after Finish: public=%q private=%q", label, pub.Source(), priv.Source())
	}
}

func previewSplitPair(t *testing.T, label string, pub, priv *MarkdownStream, keep int) bool {
	t.Helper()
	pubCommitted, pubTail, pubRedraw := pub.SplitRows(keep)
	privCommitted, privTail, privRedraw := priv.SplitRows(keep)
	if !slices.Equal(pubCommitted, privCommitted) || !slices.Equal(pubTail, privTail) || pubRedraw != privRedraw {
		t.Fatalf("%s SplitRows differs\npublic:  committed=%q tail=%q redraw=%t\nprivate: committed=%q tail=%q redraw=%t",
			label, pubCommitted, pubTail, pubRedraw, privCommitted, privTail, privRedraw)
	}
	if pubRedraw {
		pub.MarkDisplayed()
		priv.MarkDisplayed()
		comparePreviewDisplayed(t, label+" after MarkDisplayed", pub, priv)
	}
	return pubRedraw
}

func TestConsolePreviewParity(t *testing.T) {
	defer leakcheck.Verify(t)

	oldTheme := markdownHeadingTheme(t, "#123456")
	newTheme := markdownHeadingTheme(t, "#abcdef")
	oldText, err := oldTheme.ForegroundANSI("text")
	if err != nil {
		t.Fatal(err)
	}
	newText, err := newTheme.ForegroundANSI("text")
	if err != nil {
		t.Fatal(err)
	}
	if oldText == newText {
		t.Fatalf("fixture text colors quantized to the same value %q", oldText)
	}

	for _, width := range []int{4, 80} {
		changedWidth := 12
		if width == 80 {
			changedWidth = 60
		}

		t.Run(fmt.Sprintf("text-width-%d", width), func(t *testing.T) {
			pub := NewMarkdownStream(width, false)
			priv := NewMarkdownStream(width, false)
			pub.SetTheme(oldTheme)
			priv.SetTheme(oldTheme)

			previewFeedPair(t, "markup-1", pub, priv, "Intro **bo")
			previewFeedPair(t, "markup-2", pub, priv, "ld** paragraph ")
			if tail := strings.Join(pub.DisplayTail(), "\n"); !strings.Contains(tail, oldText) {
				t.Fatalf("active paragraph did not use the initial theme color %q: %q", oldText, tail)
			}

			pub.SetWidth(changedWidth)
			priv.SetWidth(changedWidth)
			comparePreviewDisplayed(t, "after width", pub, priv)
			pub.SetTheme(newTheme)
			priv.SetTheme(newTheme)
			comparePreviewDisplayed(t, "after theme", pub, priv)
			if tail := strings.Join(pub.DisplayTail(), "\n"); !strings.Contains(tail, newText) || strings.Contains(tail, oldText) {
				t.Fatalf("active paragraph did not switch to the new theme color %q: %q", newText, tail)
			}

			previewFeedPair(t, "markup-3", pub, priv, "with *em")
			previewFeedPair(t, "markup-4", pub, priv, "phasis*.\n\n")

			unicodeText := "Unicode 界🌍 café\n\n"
			cut := strings.Index(unicodeText, "界") + 1
			previewFeedPair(t, "unicode-1", pub, priv, unicodeText[:cut])
			previewFeedPair(t, "unicode-2", pub, priv, unicodeText[cut:])

			previewFeedPair(t, "fence-1", pub, priv, "``")
			previewFeedPair(t, "fence-2", pub, priv, "`go\nfmt.Println(\"ok\")\n``")
			previewFeedPair(t, "fence-3", pub, priv, "`\n\nAfter fence.\n\n")
			previewFinishPair(t, "first message", pub, priv)

			previewFeedPair(t, "reuse-markup-1", pub, priv, "Reuse **mark")
			previewFeedPair(t, "reuse-markup-2", pub, priv, "up** 界")
			previewFeedPair(t, "reuse-fence-1", pub, priv, "\n\n```text\ncode\n")
			previewFeedPair(t, "reuse-fence-2", pub, priv, "```\n\nDone.\n\n")
			previewFinishPair(t, "reuse message", pub, priv)
		})

		t.Run(fmt.Sprintf("thinking-width-%d", width), func(t *testing.T) {
			pub := NewMarkdownStream(width, false)
			priv := NewMarkdownStream(width, false)
			for _, stream := range []*MarkdownStream{pub, priv} {
				stream.SetTheme(oldTheme)
				stream.SetStyle(thinkingStyle())
			}

			previewFeedPair(t, "reasoning-1", pub, priv, strings.Repeat("reasoning words ", 18))
			sawRedraw := previewSplitPair(t, "reasoning-1", pub, priv, 2)

			pub.SetWidth(changedWidth)
			priv.SetWidth(changedWidth)
			comparePreviewDisplayed(t, "after width", pub, priv)
			sawRedraw = previewSplitPair(t, "after width", pub, priv, 2) || sawRedraw

			pub.SetTheme(newTheme)
			priv.SetTheme(newTheme)
			comparePreviewDisplayed(t, "after theme", pub, priv)
			sawRedraw = previewSplitPair(t, "after theme", pub, priv, 2) || sawRedraw

			previewFeedPair(t, "reasoning-markup-1", pub, priv, "**bold ")
			sawRedraw = previewSplitPair(t, "reasoning-markup-1", pub, priv, 2) || sawRedraw
			previewFeedPair(t, "reasoning-markup-2", pub, priv, "words**\n\n")
			sawRedraw = previewSplitPair(t, "reasoning-markup-2", pub, priv, 2) || sawRedraw

			unicodeText := "界🌍 café\n\n"
			cut := strings.Index(unicodeText, "界") + 1
			previewFeedPair(t, "reasoning-unicode-1", pub, priv, unicodeText[:cut])
			sawRedraw = previewSplitPair(t, "reasoning-unicode-1", pub, priv, 2) || sawRedraw
			previewFeedPair(t, "reasoning-unicode-2", pub, priv, unicodeText[cut:])
			sawRedraw = previewSplitPair(t, "reasoning-unicode-2", pub, priv, 2) || sawRedraw

			previewFeedPair(t, "reasoning-fence-1", pub, priv, "``")
			sawRedraw = previewSplitPair(t, "reasoning-fence-1", pub, priv, 2) || sawRedraw
			previewFeedPair(t, "reasoning-fence-2", pub, priv, "`go\nfmt.Println(\"ok\")\n``")
			sawRedraw = previewSplitPair(t, "reasoning-fence-2", pub, priv, 2) || sawRedraw
			previewFeedPair(t, "reasoning-fence-3", pub, priv, "`\n\nAfter reasoning.\n\n")
			sawRedraw = previewSplitPair(t, "reasoning-fence-3", pub, priv, 2) || sawRedraw

			previewFinishPair(t, "reasoning message", pub, priv)
			if !sawRedraw {
				t.Fatal("reasoning SplitRows never reported a redraw")
			}
		})
	}
}
