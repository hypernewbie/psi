package terminal

import (
	"strings"
	"testing"
)

func TestInsertBudgetRejectsWholeEdit(t *testing.T) {
	e := NewEditor()
	e.Insert(strings.Repeat("x", editorBudget-1))
	before, pos := e.Text(), e.Pos()
	if e.Insert("ab") || e.Text() != before || e.Pos() != pos {
		t.Fatal("over-budget edit partially inserted")
	}
	if !e.Insert("a") || len(e.Text()) != editorBudget {
		t.Fatal("exact-budget insert refused")
	}
}
func TestRestoreWholeMessages(t *testing.T) {
	e := NewEditor()
	// The normalized multibyte prefix, separator, and whitespace draft
	// cost six bytes together, not six runes.
	prefix := strings.Repeat("a", editorBudget-6) + "é\r\n"
	e.RestoreDraft(" ", 0)
	if got := e.RestoreWholeMessages([]string{prefix + "x", "small"}); got != 0 || e.Text() != " " || e.Pos() != 0 {
		t.Fatal("one byte over budget changed the draft or skipped the first message")
	}
	if got := e.RestoreWholeMessages([]string{prefix, "small"}); got != 1 || e.Text() != normalizeRecall(prefix)+"\n\n " {
		t.Fatal("exact-budget prefix lost normalized text or the whitespace draft")
	}
	e.RestoreDraft(e.Text(), 3)
	if got := e.RestoreWholeMessages([]string{"x"}); got != 0 || e.Pos() != 3 || len(e.Text()) != editorBudget {
		t.Fatal("full draft changed on zero fit")
	}
}

func TestTypedBudgetHasOneNoticeAndKeepsDraft(t *testing.T) {
	for _, tc := range []struct{ language, notice string }{
		{"en", "Input exceeds 256 KiB. Draft unchanged."},
		{"zh", "输入超过 256 KiB。草稿未更改。"},
	} {
		t.Run(tc.language, func(t *testing.T) {
			c, _, raw := reviewConsole()
			presentation := c.GetPresentation()
			presentation.Language = tc.language
			c.SetPresentation(presentation)
			c.Editor.Insert(strings.Repeat("x", editorBudget))
			before, pos := c.Editor.Text(), c.Editor.Pos()
			for i := 0; i < 3; i++ {
				c.Handle(Input{Key: []byte("a")}, false)
			}
			if c.Editor.Text() != before || c.Editor.Pos() != pos {
				t.Fatal("over-budget key changed draft")
			}
			if n := strings.Count(raw.String(), tc.notice); n != 1 {
				t.Fatalf("%d limit notices", n)
			}
			c.Handle(Input{Key: []byte{127}}, false)
			c.Handle(Input{Key: []byte("a")}, false)
			if len(c.Editor.Text()) != editorBudget {
				t.Fatal("editing did not recover after limit notice")
			}
		})
	}
}
