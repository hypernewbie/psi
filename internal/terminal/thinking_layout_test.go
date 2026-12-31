package terminal

import (
	"bytes"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/testutil"
)

func TestLiveMarker(t *testing.T) {
	const width, height = 80, 24
	const marker = "LASTMARK"
	source := strings.Repeat("word ", 150) + marker
	for _, soft := range []bool{false, true} {
		for _, answer := range []bool{false, true} {
			t.Run(fmt.Sprintf("soft=%t/answer=%t", soft, answer), func(t *testing.T) {
				c, vt, _ := newTestConsole(width, height)
				var wire bytes.Buffer
				c.writer = NewWriter(io.MultiWriter(vtFeed{vt}, &wire))
				display := DefaultDisplaySettings()
				display.SoftWrap = soft
				c.SetPresentation(PresentationSnapshot{Display: display})
				thinking := ThinkingOutput{Console: c}
				for _, delta := range fallbackParityChunks(source, 256) {
					if _, err := thinking.Write([]byte(delta)); err != nil {
						t.Fatal(err)
					}
				}
				if !strings.Contains(vt.Text(), marker) {
					t.Fatalf("latest reasoning not visible: %q", vt.Text())
				}
				if strings.Contains(strings.Join(vt.Scrollback, "\n"), "word") {
					t.Fatal("provisional reasoning entered history")
				}
				wire.Reset()
				if answer {
					if _, err := c.MarkdownWrite([]byte("final answer")); err != nil {
						t.Fatal(err)
					}
				} else if err := thinking.CloseStream(); err != nil {
					t.Fatal(err)
				}
				wantRows := renderMarkdownCoreWithStyle(source, width, false, display, thinkingStyle())
				if !strings.Contains(wire.String(), rowsAppend(wantRows)+"\r\n") {
					t.Fatal("close did not append the full styled reference with its gap")
				}
				ref := testutil.NewVTModel(width, height)
				ref.Feed([]byte(rowsAppend(wantRows) + "\r\n"))
				want := append(slices.Clone(ref.Scrollback), strings.Split(ref.Text(), "\n")...)
				got := append(slices.Clone(vt.Scrollback), strings.Split(vt.Text(), "\n")...)
				last := slices.IndexFunc(want, func(row string) bool { return strings.Contains(row, marker) })
				if last < 0 || len(got) <= last || !slices.Equal(got[:last+1], want[:last+1]) || strings.Count(strings.Join(got, "\n"), marker) != 1 {
					t.Fatalf("reasoning differs from reference VT: got %q, want %q", got, want)
				}
				if strings.Contains(wire.String(), "\x1b[2J") || strings.Contains(wire.String(), "\x1b[3J") {
					t.Fatal("ordinary settlement cleared the viewport or history")
				}
			})
		}
	}
}

func TestThinkingClippedPreviewStaysOutOfHistory(t *testing.T) {
	for _, tc := range []struct {
		name   string
		height int
		batch  bool
		setup  func(*Console)
		after  func(*Console)
	}{
		{name: "short screen", height: 6},
		{name: "batched short screen", height: 6, batch: true},
		{name: "tiny screen", height: 2},
		{name: "status takes remaining row", height: 6, setup: func(c *Console) { c.SetThinking(true) }},
		{name: "picker owns screen", height: 12, setup: func(c *Console) {
			c.SetPickerChoiceRows([]string{"choice 1", "choice 2", "choice 3", "choice 4", "choice 5", "choice 6", "choice 7"})
		}},
		{name: "picker opens and reserves spacer", height: 8, after: func(c *Console) {
			c.SetPickerRows([]string{"choice 1"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, vt, _ := newTestConsole(40, tc.height)
			c.SetPresentation(PresentationSnapshot{NoColor: true})
			if tc.setup != nil {
				tc.setup(c)
			}
			if tc.batch {
				c.BeginFrame()
			}
			for i := 1; i <= 20; i++ {
				if _, err := c.ThinkingWrite([]byte(fmt.Sprintf("reason %02d\n", i))); err != nil {
					t.Fatal(err)
				}
			}
			if tc.batch {
				if err := c.EndFrame(); err != nil {
					t.Fatal(err)
				}
			}
			if tc.after != nil {
				tc.after(c)
				c.Draw()
			}
			if history := strings.Join(vt.Scrollback, "\n"); strings.Contains(history, "reason ") {
				t.Fatalf("clipped preview entered history: %q", history)
			}
			if err := c.CloseThinking(); err != nil {
				t.Fatal(err)
			}
			visible := thinkingVisible(vt)
			last := -1
			for i := 1; i <= 20; i++ {
				needle := fmt.Sprintf("reason %02d", i)
				next := strings.Index(visible, needle)
				if strings.Count(visible, needle) != 1 || next <= last {
					t.Fatalf("%q missing, duplicated or out of order:\n%s", needle, visible)
				}
				last = next
			}
		})
	}
}
