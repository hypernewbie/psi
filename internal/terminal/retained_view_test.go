package terminal

import (
	"bytes"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/testutil"
)

func TestLivePropertyComposition(t *testing.T) {
	enableTestColor(t)
	warm, warmVT, warmWire := newTestConsole(80, 24)
	cold, coldVT, coldWire := newTestConsole(80, 24)
	warm.writer = NewWriter(io.MultiWriter(vtFeed{warmVT}, warmWire))
	cold.writer = NewWriter(io.MultiWriter(vtFeed{coldVT}, coldWire))
	oldTheme := markdownHeadingTheme(t, "#123456")
	newTheme := markdownHeadingTheme(t, "#abcdef")
	resize := func(width, height int) func(*Console, *testutil.VTModel) {
		return func(c *Console, vt *testutil.VTModel) {
			vt.Resize(width, height)
			c.SizeFunc = func() (int, int) { return width, height }
			c.Draw()
		}
	}
	for _, step := range []struct {
		name string
		run  func(*Console, *testutil.VTModel)
	}{
		{"initial", func(c *Console, _ *testutil.VTModel) {
			c.SetPresentation(PresentationSnapshot{Theme: oldTheme, Model: "first model", WorkingDirectory: "/example/project"})
			c.Draw()
		}},
		{"activity", func(c *Console, _ *testutil.VTModel) { c.Status("⠋ Working…") }},
		{"activity changes", func(c *Console, _ *testutil.VTModel) { c.Status("⠹ Working…") }},
		{"unchanged", func(c *Console, _ *testutil.VTModel) { c.Draw() }},
		{"tiny height", resize(33, 2)},
		{"restore height", resize(33, 12)},
		{"draft", func(c *Console, _ *testutil.VTModel) { c.Editor.Insert("draft 世界\nwith text"); c.Draw() }},
		{"cursor", func(c *Console, _ *testutil.VTModel) { c.Editor.MoveLeft(); c.Draw() }},
		{"completions", func(c *Console, _ *testutil.VTModel) {
			c.completionRows = []string{"one suggestion", "another suggestion"}
			c.Draw()
		}},
		{"picker", func(c *Console, _ *testutil.VTModel) { c.SetPickerRows([]string{"row 1", "row 2"}); c.Draw() }},
		{"empty editor", func(c *Console, _ *testutil.VTModel) {
			c.completionRows = nil
			c.ClearPickerRows()
			c.Editor.Clear()
			c.Draw()
		}},
		{"disable color", func(c *Console, _ *testutil.VTModel) {
			p := c.GetPresentation()
			p.NoColor = true
			c.SetPresentation(p)
			c.Draw()
		}},
		{"theme and color change", func(c *Console, _ *testutil.VTModel) {
			p := c.GetPresentation()
			p.Theme, p.NoColor = newTheme, false
			p.Display.SoftWrap = !p.Display.SoftWrap
			c.SetPresentation(p)
			c.RequestFullRedraw()
			c.Draw()
		}},
		{"expired quota", func(c *Console, _ *testutil.VTModel) {
			p := c.GetPresentation()
			p.Quota = FooterQuota{Label: "quota 20%", Deadline: time.Unix(1, 0)}
			c.SetPresentation(p)
			c.Draw()
		}},
		{"expiry stays uncached", func(c *Console, _ *testutil.VTModel) { c.Status("⠋ Waiting…") }},
		{"resize", resize(62, 19)},
		{"next edit", func(c *Console, _ *testutil.VTModel) { c.Editor.Insert("NEXT_EDIT"); c.Draw() }},
	} {
		// Each transition depends on all prior steps, even under -run.
		t.Log(step.name)
		warmWire.Reset()
		coldWire.Reset()
		// Forget only the composition cache. The cold control keeps its
		// published tail and independent writer snapshot.
		cold.viewCache = editorViewCache{}
		step.run(warm, warmVT)
		step.run(cold, coldVT)
		if warm.Err() != nil || cold.Err() != nil || !bytes.Equal(warmWire.Bytes(), coldWire.Bytes()) {
			t.Fatalf("wire differs (warm=%d bytes, cold=%d bytes)", warmWire.Len(), coldWire.Len())
		}
		if !slices.Equal(warm.visibleTail, cold.visibleTail) || !slices.Equal(warm.writer.prevTailCellWidth, cold.writer.prevTailCellWidth) ||
			warmVT.CursorRow != coldVT.CursorRow || warmVT.CursorCol != coldVT.CursorCol || warmVT.Text() != coldVT.Text() || !slices.Equal(warmVT.Scrollback, coldVT.Scrollback) {
			t.Fatal("cache changed the tail, cell widths, cursor or terminal state")
		}
		if !warm.presentation.Quota.Deadline.IsZero() && !warm.viewCache.footerKey.snapshot.Quota.Deadline.IsZero() {
			t.Fatal("a time-dependent footer entered the retained cache")
		}
	}
}
