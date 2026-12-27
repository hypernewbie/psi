package terminal

import (
	"fmt"
	"math"
	"strings"

	"github.com/hypernewbie/psi/internal/event"
	pitheme "github.com/hypernewbie/psi/internal/theme"
)

// FormatToolRowsWithDisplay renders one tool block at the current width. Web
// tools own a multi-row card; every other tool keeps the existing one-row
// layout unchanged.
func FormatToolRowsWithDisplay(summary event.ToolSummary, name, state string, width int, noColor bool, display DisplaySettings, palette ...*pitheme.Theme) []string {
	return formatToolRows(summary, name, state, width, noColor, display, "", palette...)
}

func formatToolRows(summary event.ToolSummary, name, state string, width int, noColor bool, display DisplaySettings, language string, palette ...*pitheme.Theme) []string {
	kind := summary.Kind
	if kind == "" {
		kind = name
	}
	if event.IsWebTool(kind) || event.IsWebTool(name) {
		call, result := event.WebCall{}, (*event.WebResult)(nil)
		if summary.Web != nil {
			call, result = summary.Web.Call, summary.Web.Result
		}
		// The call title needs a tool identity even when a caller supplies
		// only the kind, as a restored summary may.
		titleName := name
		if titleName == "" {
			titleName = kind
		}
		return formatWebCardRows(call, result, titleName, state, nil, width, noColor, display, language, palette...)
	}
	return []string{formatToolRow(summary, name, state, width, noColor, display, language, palette...)}
}

// FormatWebCardRows renders a live web card from structured data. The caller
// keeps the source data, so a resize reflows the card instead of a string that
// was truncated at an older width. progress is transient and never persisted.
func FormatWebCardRows(name, state string, web event.WebDisplay, progress *event.WebProgress, width int, noColor bool, display DisplaySettings, palette ...*pitheme.Theme) []string {
	return formatWebCardRows(web.Call, web.Result, name, state, progress, width, noColor, display, "", palette...)
}

// formatWebCardRows lays out Pi's call-above-result card. The card owns its
// leading spacer and one-cell box padding; the shared gutter stays outside the
// surface like the one-row tool layout. Every field is folded to a single row
// before styling, so untrusted data cannot add a row or a control sequence.
func formatWebCardRows(call event.WebCall, result *event.WebResult, name, state string, progress *event.WebProgress, width int, noColor bool, display DisplaySettings, language string, palette ...*pitheme.Theme) []string {
	display = display.normalized()
	width = max(1, width)
	gutter := TruncateToWidth(display.transcriptIndent(), max(0, width-1))
	boxWidth := width - 1 - CellWidth(gutter)
	if boxWidth < 4 {
		// No usable column remains: hide the card rather than print a broken
		// box. The settled block stays in the transcript document.
		return nil
	}
	surface := TokenToolPendingBg
	switch state {
	case "done":
		surface = TokenToolSuccessBg
	case "failed":
		surface = TokenToolErrorBg
	}
	rows := []string{""}
	// Pi reduces the box padding when the available width is tight; below a
	// few usable columns the card is hidden instead of printing a broken box.
	boxPad := " "
	if boxWidth < 10 {
		boxPad = ""
	}
	render := func(text string, token ThemeToken, bold, keepPreviewLayout bool) []string {
		text = SanitizeStatusRow(text)
		if text == "" && !keepPreviewLayout {
			return nil
		}
		var prefix []StyledSpan
		if boxPad != "" {
			prefix = []StyledSpan{{Text: boxPad, Token: token}}
		}
		wrapped := wrapMarkdownWithOptions([]StyledSpan{{Text: text, Token: token, Bold: bold}}, boxWidth, prefix, prefix, keepPreviewLayout)
		out := make([]string, 0, len(wrapped))
		for _, row := range wrapped {
			row.Surface = surface
			out = append(out, gutter+FormatStyledRow(row, width-CellWidth(gutter), noColor, palette...))
		}
		return out
	}
	add := func(text string, token ThemeToken, bold bool) {
		rows = append(rows, render(text, token, bold, false)...)
	}
	// addPreview clips lines to a UTF-16 unit budget and returns the number of
	// terminal rows the lines occupy at this width.
	addPreview := func(lines []string, budget int) int {
		before := len(rows)
		remaining := budget
		for _, line := range lines {
			if remaining <= 0 {
				break
			}
			line = utf16PrefixUnits(line, remaining)
			if line == "" {
				break
			}
			add(line, TokenToolOutput, false)
			remaining -= utf16UnitsIn(line)
		}
		return len(rows) - before
	}
	countPreview := func(lines []string, budget int) int {
		count, remaining := 0, budget
		for _, line := range lines {
			if remaining <= 0 {
				break
			}
			line = utf16PrefixUnits(line, remaining)
			if line == "" {
				break
			}
			count += len(render(line, TokenToolOutput, false, false))
			remaining -= utf16UnitsIn(line)
		}
		return count
	}

	add(webCallTitle(language, call, name), TokenToolTitle, true)
	for _, entry := range call.Entries {
		add("  "+entry, TokenToolTitle, false)
	}
	if call.Overflow > 0 {
		add(chromeText(language, "web.more-entries", call.Overflow), TokenMuted, false)
	}
	if call.Mode != "" {
		add(chromeText(language, "web.mode", call.Mode), TokenMuted, false)
	}
	if state == "running" && progress != nil {
		add(webProgressLine(language, *progress), TokenMuted, false)
	}
	switch state {
	case "failed":
		// A failed request never shows success data. The diagnostic stays a
		// fixed label; producers may extend it with safe structured facts.
		add(chromeText(language, "web.failed"), TokenError, false)
	case "cancelled", "canceled":
		add(chromeText(language, "web.cancelled"), TokenWarning, false)
	case "not started":
		add(chromeText(language, "web.not-started"), TokenWarning, false)
	case "interrupted":
		add(chromeText(language, "web.unknown-outcome"), TokenWarning, false)
	}
	if result != nil && state == "done" {
		title := webResultTitle(language, *result)
		if result.HasDuration {
			title = chromeText(language, "web.total-time", title, webDuration(result.DurationMs))
		}
		add(title, TokenToolTitle, false)
		if result.PagePreview != "" {
			budget := webCollapsedPreviewUnits
			if display.ExpandWeb {
				budget = webExpandedPreviewUnits
			}
			preview := utf16PrefixUnits(result.PagePreview, budget)
			if int64(utf16UnitsIn(preview)) < result.Chars {
				preview += "..."
			}
			// Pi's Text expands each tab to three spaces after clipping.
			for _, line := range strings.Split(strings.ReplaceAll(preview, "\t", "   "), "\n") {
				rows = append(rows, render(line, TokenToolOutput, false, true)...)
			}
		} else if display.ExpandWeb {
			addPreview(webExpandedPreview(*result), webExpandedPreviewUnits)
		} else if result.Kind == event.WebResultPage || result.Kind == event.WebResultSearch || result.Kind == "" {
			collapsedUnits := webCollapsedPreviewUnits
			if result.Kind == event.WebResultSearch {
				// Pi's search preview is shorter than the page preview.
				collapsedUnits = webSearchCollapsedPreviewUnits
			}
			addPreview(result.Preview, collapsedUnits)
			if result.Kind == event.WebResultSearch {
				// The hint counts rows the expanded view would add at the
				// current width; it is omitted when expansion adds nothing.
				full := webExpandedPreview(*result)
				total := countPreview(full, webExpandedPreviewUnits)
				shown := countPreview(result.Preview, collapsedUnits)
				if total > shown {
					add(chromeText(language, "web.more-lines", total-shown, total), TokenMuted, false)
				}
			}
		}
	}
	return rows
}

// webExpandedPreview returns the stored rows the expanded view renders.
func webExpandedPreview(result event.WebResult) []string {
	if len(result.Expanded) > 0 {
		return result.Expanded
	}
	return result.Preview
}

// webProgressLine renders Pi's ten-cell bar from completed attempts, never
// from elapsed time or byte estimates. The ratio is clamped, and a zero total
// leaves the bar empty.
func webProgressLine(language string, progress event.WebProgress) string {
	filled := 0
	if progress.Total > 0 {
		ratio := float64(progress.Completed) / float64(progress.Total)
		ratio = math.Max(0, math.Min(1, ratio))
		filled = int(math.Round(ratio * 10))
	}
	filled = max(0, min(10, filled))
	parts := []string{"[" + strings.Repeat("█", filled) + strings.Repeat("░", 10-filled) + "]"}
	phase := string(progress.Phase)
	switch progress.Phase {
	case event.WebProgressSearch:
		phase = chromeText(language, "web.progress-search")
	case event.WebProgressFetchPage:
		phase = chromeText(language, "web.progress-fetch-page")
	case event.WebProgressFetchPages:
		phase = chromeText(language, "web.progress-fetch-pages")
	case event.WebProgressFetchURLs:
		phase = chromeText(language, "web.progress-fetch-urls")
	}
	if phase != "" {
		parts = append(parts, phase)
	}
	if progress.Label != "" {
		parts = append(parts, progress.Label)
	}
	if progress.Total > 0 {
		parts = append(parts, fmt.Sprintf("%d/%d", progress.Completed, progress.Total))
	}
	return strings.Join(parts, " ")
}

// webDuration formats a measured fetch duration like Pi's compact suffix.
func webDuration(ms int64) string {
	ms = max(0, ms)
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	return fmt.Sprintf("%.1fs", float64(ms)/1000)
}

const (
	// webCollapsedPreviewUnits is Pi's collapsed page preview budget.
	webCollapsedPreviewUnits = 200
	// webSearchCollapsedPreviewUnits is Pi's shorter collapsed search budget.
	webSearchCollapsedPreviewUnits = 120
	// webExpandedPreviewUnits is the shared preview bound retained on disk.
	webExpandedPreviewUnits = event.WebMaxPreviewUnits
)

// utf16PrefixUnits returns the prefix that fits in max UTF-16 units without
// splitting a scalar value.
func utf16PrefixUnits(s string, max int) string {
	units := 0
	for i, r := range s {
		width := 1
		if r > 0xFFFF {
			width = 2
		}
		if units+width > max {
			return s[:i]
		}
		units += width
	}
	return s
}

func utf16UnitsIn(s string) int {
	units := 0
	for _, r := range s {
		units++
		if r > 0xFFFF {
			units++
		}
	}
	return units
}

func webCallTitle(language string, call event.WebCall, name string) string {
	identifier := event.WebTitle(name)
	title := identifier
	switch name {
	case event.ToolNameFetch:
		title = chromeText(language, "web.call-fetch")
	case event.ToolNameSearch:
		title = chromeText(language, "web.call-search")
	case event.ToolNameContent:
		title = chromeText(language, "web.call-content")
	}
	if title == "" {
		title = chromeText(language, "tool.name")
	}
	switch {
	case call.Invalid:
		return chromeText(language, "web.invalid", title)
	case call.NoURL:
		return chromeText(language, "web.no-url", title)
	case call.NoQuery:
		return chromeText(language, "web.no-query", title)
	}
	if language != "zh" {
		if call.Title != "" {
			return call.Title
		}
		return title
	}
	// The continuation entries and overflow form the producer's batch count.
	// Do not extract a number from a stored title or translate its payload.
	count := len(call.Entries) + call.Overflow
	if count > 1 {
		switch name {
		case event.ToolNameFetch:
			return chromeText(language, "web.call-batch-fetch", count)
		case event.ToolNameSearch:
			return chromeText(language, "web.call-batch-search", count)
		}
	}
	if call.Title == "" || call.Title == identifier {
		return title
	}
	if payload, ok := strings.CutPrefix(call.Title, identifier+" "); ok && identifier != "" && title != identifier {
		// Replace only the producer's alias and marked suffix. The middle
		// is bounded/redacted data, which can itself contain English.
		if call.HasFind {
			if target, ok := strings.CutSuffix(payload, " · find 1"); ok {
				return chromeText(language, "web.call-find", title+" "+target)
			}
		}
		return title + " " + payload
	}
	return call.Title
}

// webResultTitle composes the collapsed status row for each supported result
// shape. Every value is a settled producer fact; the renderer never derives
// counts or ranges from result prose.
func webResultTitle(language string, result event.WebResult) string {
	switch result.Kind {
	case event.WebResultBatch:
		if result.Stored {
			return chromeText(language, "web.batch-stored", result.OK, result.Total)
		}
		return chromeText(language, "web.batch-fetched", result.OK, result.Total)
	case event.WebResultSearch:
		var parts []string
		if result.Total > 1 {
			parts = append(parts, chromeText(language, "web.queries", result.OK, result.Total))
		}
		if result.HasSources {
			parts = append(parts, chromeText(language, "web.sources", result.Sources))
		}
		line := strings.Join(parts, ", ")
		if line == "" {
			line = chromeText(language, "web.search")
		}
		if result.Stored {
			line = chromeText(language, "web.search-ready", line)
		}
		return line
	case event.WebResultContent:
		title := strings.TrimSpace(result.Title)
		if result.SearchOverview {
			title = chromeText(language, "web.search-overview")
		} else if title == "" {
			title = chromeText(language, "web.content")
		}
		switch {
		case result.HasChars && result.HasRange:
			return chromeText(language, "web.chars-range", title, result.Chars, result.RangeStart, result.RangeEnd)
		case result.HasChars:
			return chromeText(language, "web.chars", title, result.Chars)
		case result.HasRange:
			return chromeText(language, "web.range", title, result.RangeStart, result.RangeEnd)
		default:
			return title
		}
	}
	title := strings.TrimSpace(result.Title)
	if title == "" {
		title = chromeText(language, "web.untitled")
	}
	if result.HasChars {
		title = chromeText(language, "web.chars", title, result.Chars)
	}
	if result.Truncated {
		title = chromeText(language, "web.truncated", title)
	}
	return title
}

// clipWebCardRows keeps a live card inside the fragment budget. Leading and
// trailing blank rows go first, then continuation rows from the end, so the
// call title survives while any row fits.
func clipWebCardRows(rows []string, budget int) []string {
	if budget <= 0 || len(rows) == 0 {
		return nil
	}
	for len(rows) > budget && strings.TrimSpace(rows[0]) == "" {
		rows = rows[1:]
	}
	for len(rows) > budget && strings.TrimSpace(rows[len(rows)-1]) == "" {
		rows = rows[:len(rows)-1]
	}
	if len(rows) > budget {
		rows = rows[:budget]
	}
	return rows
}
