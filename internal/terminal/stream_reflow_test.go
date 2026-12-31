package terminal

import (
	"slices"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/testutil"
)

func TestResizeReflowsStableAndActiveMarkdownWithoutDuplication(t *testing.T) {
	vt := testutil.NewVTModel(50, 12)
	width := 50
	c := &Console{Editor: NewEditor(), Out: vtFeed{vt}, writer: NewWriter(vtFeed{vt}), SizeFunc: func() (int, int) { return width, 12 }}
	c.SetPresentation(PresentationSnapshot{NoColor: true})
	source := "First stable paragraph.\n\nAn active paragraph with enough words to wrap after resize."
	if _, err := c.MarkdownWrite([]byte(source)); err != nil {
		t.Fatal(err)
	}
	if len(c.documentBlocks) != 1 || !c.documentBlocks[0].Streaming {
		t.Fatalf("active assistant source was not retained as a streaming block: %#v", c.documentBlocks)
	}
	if strings.Contains(c.documentBlocks[0].Text, "An active paragraph") {
		t.Fatalf("active tail was duplicated in the committed document source: %q", c.documentBlocks[0].Text)
	}

	width = 24
	c.Draw()
	visible := func() string {
		return strings.Join(append(append([]string(nil), vt.Scrollback...), strings.Split(vt.Text(), "\n")...), " ")
	}
	countActive := func() int {
		return strings.Count(strings.Join(strings.Fields(visible()), ""), "Anactiveparagraph")
	}
	if got := countActive(); got != 1 {
		t.Fatalf("resize did not show the active source exactly once: count=%d screen=%q scrollback=%q", got, vt.Text(), vt.Scrollback)
	}

	if err := c.CloseMarkdown(); err != nil {
		t.Fatal(err)
	}
	width = 80
	c.Draw()
	if got := countActive(); got != 1 {
		t.Fatalf("settled source was not reflowed exactly once: count=%d screen=%q scrollback=%q", got, vt.Text(), vt.Scrollback)
	}
}

func TestResizeInsideOpenAssistantFence(t *testing.T) {
	const height = 12
	c, vt, _ := newTestConsole(50, height)
	c.SetPresentation(PresentationSnapshot{NoColor: true})
	write := func(text string) {
		t.Helper()
		if _, err := c.MarkdownWrite([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	write("```go\nSETTLED_CODE\nPARTIAL_CODE")
	vt.Resize(32, height)
	c.SizeFunc = func() (int, int) { return 32, height }
	c.Draw()
	live := thinkingVisible(vt)
	if strings.Count(live, "```") != 1 || strings.Count(live, "SETTLED_CODE") != 1 || strings.Count(live, "PARTIAL_CODE") != 1 {
		t.Fatalf("resize finished or duplicated the open fence: %q", live)
	}
	write("\n```\n")
	if err := c.CloseMarkdown(); err != nil {
		t.Fatal(err)
	}
	c.Editor.Insert("NEXT_EDIT")
	c.Draw()
	closed := thinkingVisible(vt)
	for _, mark := range []string{"```go", "SETTLED_CODE", "PARTIAL_CODE", "NEXT_EDIT"} {
		if strings.Count(closed, mark) != 1 {
			t.Fatalf("missing or duplicate %q on settlement: %q", mark, closed)
		}
	}
	if strings.Count(closed, "```") != 2 || !strings.Contains(vt.Text(), "NEXT_EDIT") {
		t.Fatalf("missing fence close or unusable editor: %q", closed)
	}
}

func TestLivePropertyReasoning(t *testing.T) {
	for _, soft := range []bool{false, true} {
		const height = 12
		c, vt, _ := newTestConsole(80, height)
		display := DefaultDisplaySettings()
		display.SoftWrap = soft
		c.SetPresentation(PresentationSnapshot{NoColor: true, Display: display})
		write := func(text string) {
			t.Helper()
			if _, err := c.ThinkingWrite([]byte(text)); err != nil {
				t.Fatal(err)
			}
		}
		const prefix = "SETTLED_REASON\n\nACTIVE_REASON "
		const wide = "界"
		c.Editor.Insert("EDITOR_DRAFT")
		write(prefix + wide[:1])
		c.SetDeferDraw(true)
		vt.Resize(48, height)
		c.SizeFunc = func() (int, int) { return 48, height }
		c.Draw()
		checkDeferred := func() {
			t.Helper()
			got := thinkingVisible(vt)
			if strings.Count(got, "SETTLED_REASON") != 1 || strings.Contains(got, "ACTIVE_REASON") || strings.Contains(got, "EDITOR_DRAFT") {
				t.Fatalf("deferred redraw did not isolate settled history: %q", got)
			}
		}
		checkDeferred()
		write(wide[1:] + "\r")
		c.RequestFullRedraw()
		c.Draw()
		checkDeferred()
		write("\nAFTER_CRLF")
		c.SetDeferDraw(false)
		c.Draw()
		if screen := vt.Text(); !strings.Contains(screen, "ACTIVE_REASON 界") || !strings.Contains(screen, "AFTER_CRLF") || !strings.Contains(screen, "EDITOR_DRAFT") {
			t.Fatalf("resume did not restore preview and editor: %q", screen)
		}
		if err := c.CloseThinking(); err != nil {
			t.Fatal(err)
		}
		const source = prefix + wide + "\nAFTER_CRLF"
		if len(c.documentBlocks) != 1 || c.documentBlocks[0].Text != source || c.documentBlocks[0].Streaming {
			t.Fatalf("redraw lost or duplicated split UTF-8/CRLF in the ledger: %+v", c.documentBlocks)
		}
		want := renderMarkdownCoreWithStyle(source, 48, true, display, thinkingStyle())
		ref := testutil.NewVTModel(48, height)
		ref.Feed([]byte(rowsAppend(want) + "\r\n"))
		refRows := append(slices.Clone(ref.Scrollback), strings.Split(ref.Text(), "\n")...)
		actual := append(slices.Clone(vt.Scrollback), strings.Split(vt.Text(), "\n")...)
		last := slices.Index(refRows, "  AFTER_CRLF")
		if last < 0 || len(actual) <= last || !slices.Equal(actual[:last+1], refRows[:last+1]) {
			t.Fatalf("deferred reasoning differs from the reference rows: got %q, want %q", actual, refRows)
		}
		if _, err := c.ThinkingWrite([]byte("SECOND_RUN")); err != nil {
			t.Fatal(err)
		}
		if err := c.CloseThinking(); err != nil || strings.Count(thinkingVisible(vt), "SECOND_RUN") != 1 {
			t.Fatalf("second reasoning run did not settle: %v", err)
		}
	}
}
