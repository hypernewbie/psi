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
	width         int
	rows          []string
	offset, limit int
}

func newContextView(b agent.ContextBreakdownResult) *contextView {
	return &contextView{breakdown: b}
}

func (v *contextView) layoutRows(width int) []string {
	b := v.breakdown
	lines := []string{v.headlineLabel(), v.autoLabel()}
	if b.ThresholdExceeded {
		lines = append(lines, "Native auto-compaction threshold exceeded")
	}
	lines = append(lines, v.basisLabel(), fmt.Sprintf("Composition total %d (estimated) · delta %s vs headline", b.CompositionTotal, signedInt(b.CompositionDelta)))
	lines = append(lines, contextCategoryTable(b.Categories, b.CompositionTotal, width-1)...)
	toolBasis := "Tool basis: " + string(b.ToolSource)
	if b.Incomplete {
		toolBasis += " · estimate incomplete"
	}
	body := strings.Join(append(lines, toolBasis), "\n")
	return terminal.LayoutDraft([]rune(body), 0, width).Rows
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

func contextCategoryTable(categories []agent.ContextCategoryCost, total, availableCells int) []string {
	type row struct {
		label, share string
		tokens       int
	}
	var rows []row
	for _, item := range categories {
		if item.Tokens <= 0 {
			continue
		}
		share := ""
		if total > 0 {
			share = fmt.Sprintf("%.1f%%", 100*float64(item.Tokens)/float64(total))
			if share == "0.0%" {
				// Keep nonzero costs without presenting them as zero.
				share = "<0.1%"
			}
		}
		rows = append(rows, row{label: string(item.Category), tokens: item.Tokens, share: share})
	}
	if len(rows) == 0 {
		return nil
	}
	labelWidth, tokenWidth, shareWidth := len("Category"), len("Tokens"), len("Share")
	for _, row := range rows {
		labelWidth = max(labelWidth, len(row.label))
		tokenWidth = max(tokenWidth, len(strconv.Itoa(row.tokens)))
		shareWidth = max(shareWidth, len(row.share))
	}
	header := fmt.Sprintf("%-*s  %*s  %*s", labelWidth, "Category", tokenWidth, "Tokens", shareWidth, "Share")
	if terminal.CellWidth(header) > availableCells {
		// Let text wrap, not column padding. Each value carries its unit.
		var lines []string
		for _, row := range rows {
			values := fmt.Sprintf("  %d tokens", row.tokens)
			if row.share != "" {
				values += " · " + row.share
			}
			lines = append(lines, row.label, values)
		}
		return lines
	}
	lines := []string{header, strings.Repeat("─", terminal.CellWidth(header))}
	for _, row := range rows {
		lines = append(lines, fmt.Sprintf("%-*s  %*d  %*s", labelWidth, row.label, tokenWidth, row.tokens, shareWidth, row.share))
	}
	return lines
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
	if width != v.width || v.rows == nil {
		v.width = width
		v.rows = v.layoutRows(width)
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
