package app

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/terminal"
	"github.com/hypernewbie/psi/internal/theme"
)

type contextView struct {
	breakdown     agent.ContextBreakdownResult
	body          []rune
	width         int
	rows          []string
	offset, limit int
}

func newContextView(b agent.ContextBreakdownResult) *contextView {
	v := &contextView{breakdown: b}
	lines := []string{v.headlineLabel(), v.autoLabel()}
	if b.ThresholdExceeded {
		lines = append(lines, "Native auto-compaction threshold exceeded")
	}
	lines = append(lines, v.basisLabel(), fmt.Sprintf("Composition total %d (estimated) · delta %s vs headline", b.CompositionTotal, signedInt(b.CompositionDelta)))
	for _, item := range b.Categories {
		lines = append(lines, contextCategoryRow(item.Category, item.Tokens, b.CompositionTotal))
	}
	toolBasis := "Tool basis: " + string(b.ToolSource)
	if b.Incomplete {
		toolBasis += " · estimate incomplete"
	}
	v.body = []rune(strings.Join(append(lines, toolBasis), "\n"))
	return v
}

func (v *contextView) headlineLabel() string {
	b := v.breakdown
	if !b.HasWindow {
		return fmt.Sprintf("Headline %d tokens · window unknown", b.Headline)
	}
	usedPercent := 100 * float64(b.Headline) / float64(b.Window)
	freePercent := 100 * float64(b.Free) / float64(b.Window)
	text := fmt.Sprintf("Headline %d / %d tokens (%s) · free %d (%s)", b.Headline, b.Window,
		formatFooterFixedOneDecimal(usedPercent, "%"), b.Free, formatFooterFixedOneDecimal(freePercent, "%"))
	if b.FreeExceeded {
		text += " · window exceeded"
	}
	return text
}

func (v *contextView) autoLabel() string {
	b := v.breakdown
	if !b.AutoCompact {
		return "Native auto-compaction: off"
	}
	if !b.HasThreshold {
		return fmt.Sprintf("Native auto-compaction: on · reserve %d · window unknown", b.Reserve)
	}
	return fmt.Sprintf("Native auto-compaction: on · reserve %d · threshold %d · room %d", b.Reserve, b.Threshold, b.Room)
}

func (v *contextView) basisLabel() string {
	if v.breakdown.HasUsage {
		return fmt.Sprintf("Basis: reported %d + estimated %d since", v.breakdown.UsageTokens, v.breakdown.TailTokens)
	}
	return "Basis: estimated (no usable provider usage)"
}

func contextCategoryRow(category agent.ContextCategory, tokens, total int) string {
	text := fmt.Sprintf("%s  %d", category, tokens)
	if total > 0 {
		text += fmt.Sprintf("  %.1f%%", 100*float64(tokens)/float64(total))
	}
	return text
}

func signedInt(value int) string {
	if value > 0 {
		return "+" + strconv.Itoa(value)
	}
	return strconv.Itoa(value)
}

func (v *contextView) title() string {
	title := "Context"
	if model := terminal.SanitizeStatusRow(v.breakdown.Model); model != "" {
		title += " · " + model
	}
	if provider := terminal.SanitizeStatusRow(v.breakdown.Provider); provider != "" {
		title += " · " + provider
	}
	if v.breakdown.HasWindow {
		title += " · " + strconv.Itoa(v.breakdown.Window) + " window"
	} else {
		title += " · window unknown"
	}
	return title
}

func (v *contextView) view(width, budget int, noColor bool, palette *theme.Theme) []string {
	v.limit = max(0, budget)
	if budget <= 0 {
		return nil
	}
	var out []string
	add := func(text string, token terminal.ThemeToken, bold bool) {
		out = append(out, terminal.FormatStyledRow(terminal.StyledRow{
			Spans: []terminal.StyledSpan{{Text: text, Token: token, Bold: bold}},
		}, width, noColor, palette))
	}
	if budget > 1 {
		add(terminal.FitHint(width, v.title(), "Context"), terminal.TokenAccent, true)
		v.limit--
	}
	if budget > 2 {
		v.limit--
	}
	// Scroll physical rows so narrow terminals can reach every value and warning.
	if width != v.width {
		v.width = width
		v.rows = terminal.LayoutDraft(v.body, 0, width).Rows
	}
	v.scroll(0)
	for _, row := range v.rows[v.offset:min(len(v.rows), v.offset+v.limit)] {
		add(row, terminal.TokenText, false)
	}
	if budget > 2 {
		add(terminal.FitHint(width, "↑↓ scroll · PgUp/PgDn page · Esc close", "Esc close"), terminal.TokenMuted, false)
	}
	return out
}

func (v *contextView) scroll(delta int) {
	v.offset = min(max(0, v.offset+delta), max(0, len(v.rows)-v.limit))
}

func (v *contextView) page(direction int) {
	v.scroll(direction * v.limit)
}
