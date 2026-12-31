package terminal

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/charmbracelet/x/vt"
)

func TestLiveMarker(t *testing.T) {
	t.Run("styled", func(t *testing.T) {
		enableTestColor(t)
		checkLiveMarker(t)
	})
	t.Run("plain", func(t *testing.T) {
		t.Setenv("NO_COLOR", "1")
		checkLiveMarker(t)
	})
}

func checkLiveMarker(t *testing.T) {
	const width, height = 80, 24
	const marker = "LASTMARK"
	source := strings.Repeat("word ", 150) + marker
	for _, soft := range []bool{false, true} {
		for _, answer := range []bool{false, true} {
			t.Run(fmt.Sprintf("soft=%t/answer=%t", soft, answer), func(t *testing.T) {
				c, screen, _ := newTestConsole(width, height)
				got, want := vt.NewEmulator(width, height), vt.NewEmulator(width, height)
				defer got.Close()
				defer want.Close()
				var wire bytes.Buffer
				c.writer = NewWriter(io.MultiWriter(vtFeed{screen}, got, &wire))
				display := DefaultDisplaySettings()
				display.SoftWrap = soft
				c.SetPresentation(PresentationSnapshot{Display: display})
				thinking := ThinkingOutput{Console: c}
				for _, delta := range fallbackParityChunks(source, 256) {
					if _, err := thinking.Write([]byte(delta)); err != nil {
						t.Fatal(err)
					}
				}
				if !strings.Contains(screen.Text(), marker) {
					t.Fatalf("latest reasoning not visible: %q", screen.Text())
				}
				if strings.Contains(strings.Join(screen.Scrollback, "\n"), "word") {
					t.Fatal("provisional reasoning entered history")
				}
				if answer {
					if _, err := c.MarkdownWrite([]byte("final answer")); err != nil {
						t.Fatal(err)
					}
				} else if err := thinking.CloseStream(); err != nil {
					t.Fatal(err)
				}
				wantRows := renderMarkdownCoreWithStyle(source, width, false, display, thinkingStyle())
				// Promotion can settle a preview without retransmitting it. Compare
				// the styled transcript through the gap, not the final write.
				if _, err := want.WriteString(rowsAppend(wantRows) + "\r\n"); err != nil {
					t.Fatal(err)
				}
				requireLiveRows(t, got, want, want.ScrollbackLen()+want.CursorPosition().Y)
				if text := thinkingVisible(screen); strings.Count(text, marker) != 1 {
					t.Fatalf("missing or duplicated marker: %q", text)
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
