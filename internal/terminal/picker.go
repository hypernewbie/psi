package terminal

import (
	"strings"

	pitheme "github.com/hypernewbie/psi/internal/theme"
)

// PickerMode selects how the picker region is composed.
type PickerMode uint8

const (
	// PickerSearch renders a search query row above the list, like Pi's
	// selector search input.
	PickerSearch PickerMode = iota
	// PickerChoice renders only the supplied rows, like Pi's startup selector.
	PickerChoice
	// PickerSecret puts a masked input after the supplied panel rows.
	PickerSecret
)

// ChoiceOption is one bounded option in an editor-tail choice picker.
type ChoiceOption struct {
	Label       string
	Description string
	Current     bool
}

// FitHint returns the first candidate that fits one physical row at the given
// width. A narrow terminal gets a shorter hint instead of a clipped word.
func FitHint(width int, candidates ...string) string {
	limit := max(1, width-1)
	for _, text := range candidates {
		if CellWidth(text) <= limit {
			return text
		}
	}
	if len(candidates) == 0 {
		return ""
	}
	return candidates[len(candidates)-1]
}

// ChoicePicker is used for startup trust and confirmation decisions. It shares
// psi's bordered editor tail and keyboard precedence without opening an overlay.
type ChoicePicker struct {
	Language         string
	Title            string
	Context          string
	Hint             string // empty uses the startup save/cancel hint
	Options          []ChoiceOption
	Selected         int
	RequireFullLabel bool // Never accept a clipped confirmation choice.
}

func (p *ChoicePicker) Move(delta int) {
	if p == nil || len(p.Options) == 0 || delta == 0 {
		return
	}
	p.Selected = min(max(p.Selected+delta, 0), len(p.Options)-1)
}

func (p *ChoicePicker) SelectedOption() (ChoiceOption, bool) {
	if p == nil || p.Selected < 0 || p.Selected >= len(p.Options) {
		return ChoiceOption{}, false
	}
	return p.Options[p.Selected], true
}

// RowsWithin renders a window of choices and reports whether the focused
// option is visible. Keep its row even when the footer hint does not fit.
func (p *ChoicePicker) RowsWithin(width, budget int, noColor bool, palette ...*pitheme.Theme) ([]string, bool) {
	option, ok := p.SelectedOption()
	// Reserve the pointer, current marker and their spaces, as in Rows.
	labelWidth := width - 1 - CellWidth("→   ")
	if !ok || budget < 2 || labelWidth <= 0 || (p.RequireFullLabel && CellWidth(SanitizeStatusRow(option.Label)) > labelWidth) {
		return []string{pickerText(p.Language, "choice.too-small")}, false
	}
	view := *p
	contextRows := 0
	if view.Context != "" {
		lines := strings.Split(view.Context, "\n")
		contextRows = min(len(lines), budget-2)
		view.Context = strings.Join(lines[:contextRows], "\n")
	}
	// Reserve one row each for the title and hint when space permits.
	count := min(len(view.Options), max(1, budget-contextRows-2))
	start := max(0, p.Selected-count+1)
	view.Options = p.Options[start : start+count]
	view.Selected -= start
	rows := view.Rows(width, noColor, palette...)
	return rows[:min(len(rows), budget)], true
}

func (p *ChoicePicker) Rows(width int, noColor bool, palette ...*pitheme.Theme) []string {
	var selectedTheme *pitheme.Theme
	if len(palette) > 0 {
		selectedTheme = palette[0]
	}
	if p == nil {
		return nil
	}
	var rows []string
	appendRow := func(spans []StyledSpan) {
		rows = append(rows, FormatStyledRow(StyledRow{Spans: spans}, width, noColor, selectedTheme))
	}
	// Pi's trust selector shows a title, the visible folder, and the options
	// with a selection pointer and a current marker.
	appendRow([]StyledSpan{{Text: p.Title, Token: TokenAccent, Bold: true}})
	if p.Context != "" {
		for _, line := range strings.Split(p.Context, "\n") {
			appendRow([]StyledSpan{{Text: line, Token: TokenMuted}})
		}
	}
	for i, option := range p.Options {
		prefix, prefixToken, labelToken := "  ", TokenMuted, TokenText
		if i == p.Selected {
			prefix, prefixToken, labelToken = "→ ", TokenAccent, TokenAccent
		}
		spans := []StyledSpan{{Text: prefix, Token: prefixToken}}
		if option.Current {
			spans = append(spans, StyledSpan{Text: "✓ ", Token: TokenSuccess})
		} else {
			spans = append(spans, StyledSpan{Text: "  ", Token: TokenMuted})
		}
		spans = append(spans, StyledSpan{Text: option.Label, Token: labelToken})
		if option.Description != "" && width >= 48 {
			spans = append(spans, StyledSpan{Text: "  " + option.Description, Token: TokenMuted})
		}
		row := StyledRow{Spans: spans}
		if i == p.Selected {
			row.Surface = TokenSelectedBg
		}
		rows = append(rows, FormatStyledRow(row, width, noColor, selectedTheme))
	}
	hint := p.Hint
	if hint == "" {
		hint = pickerText(p.Language, "choice.hint")
	}
	appendRow([]StyledSpan{{Text: FitHint(width, hint, "↑↓ · Enter · Esc", "Enter Esc"), Token: TokenMuted}})
	return rows
}

// BoundedRows keeps the selected option visible when the editor region is
// short. Title, context, and hint yield to the options in the viewport.
func (p *ChoicePicker) BoundedRows(width, budget int, noColor bool, palette *pitheme.Theme) []string {
	rows := p.Rows(width, noColor, palette)
	if len(rows) <= budget || len(rows) == 0 {
		return rows
	}
	budget = max(1, budget)
	optionCount := len(p.Options)
	if optionCount == 0 {
		return rows[:budget]
	}
	// Options sit just before the hint; unlike context, their row count is
	// independent of the title and the number of context lines.
	first := len(rows) - optionCount - 1
	if optionCount >= budget {
		start := min(max(p.Selected-budget+1, 0), optionCount-budget)
		return rows[first+start : first+start+budget]
	}
	if optionCount+1 == budget {
		return rows[first-1 : len(rows)-1]
	}
	return rows[len(rows)-budget:]
}
