package app

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/terminal"
	"github.com/hypernewbie/psi/internal/theme"
)

// contextPanelRow is one screen line before width-dependent formatting.
// Dynamic labels are sanitized when the screen is built.
type contextPanelRow struct {
	text  string
	token terminal.ThemeToken
	bold  bool
	child func() *contextScreen
}

// contextScreen keeps one navigation level with its own selection and scroll
// offset. Parents stay on the view stack so Back restores both.
type contextScreen struct {
	path           []string
	rows           []contextPanelRow
	selectableRows []int
	selected       int
	offset         int
	followChoice   bool
}

func (s *contextScreen) add(row contextPanelRow) {
	if row.child != nil {
		s.selectableRows = append(s.selectableRows, len(s.rows))
	}
	s.rows = append(s.rows, row)
}

// contextView is the REPL-owned read-only panel behind /context. It holds the
// breakdown and a navigation stack only. Child screens are built on demand
// from accounting data, never from the store or messages.
type contextView struct {
	breakdown agent.ContextBreakdownResult
	provider  string
	model     string
	window    int
	root      *contextScreen
	stack     []*contextScreen
	current   *contextScreen
	limit     int
}

func newContextView(breakdown agent.ContextBreakdownResult, cfg agent.Config) *contextView {
	v := &contextView{
		breakdown: breakdown,
		provider:  terminal.SanitizeStatusRow(cfg.Model.Provider),
		model:     terminal.SanitizeStatusRow(cfg.Model.ID),
		window:    cfg.Model.ContextWindow,
	}
	v.root = v.buildRoot()
	v.current = v.root
	return v
}

func contextLabel(value string) string {
	value = terminal.SanitizeStatusRow(value)
	if value == "" {
		return "(unknown)"
	}
	return value
}

func contextEntryFlags(entry agent.ContextEntryCost) string {
	var flags []string
	if entry.Edited {
		flags = append(flags, "edited")
	}
	if entry.Checkpoint {
		flags = append(flags, "checkpoint")
	}
	if entry.Error {
		flags = append(flags, "error")
	}
	if entry.Repair {
		flags = append(flags, "repair")
	}
	if entry.Anchor {
		flags = append(flags, "anchor")
	}
	return strings.Join(flags, ", ")
}

func contextEntryTypeTool(entry agent.ContextEntryCost) string {
	if entry.Tool == "" {
		return contextLabel(entry.Type)
	}
	if entry.Type == "" {
		return contextLabel(entry.Tool)
	}
	return contextLabel(entry.Type + ":" + entry.Tool)
}

func contextEntryRowText(entry agent.ContextEntryCost) string {
	if entry.Repair {
		text := fmt.Sprintf("repair (no entry ID)  %s  %d tokens", contextLabel(entry.Tool), entry.Tokens)
		if flags := contextEntryFlags(entry); flags != "" {
			text += " · " + flags
		}
		return text
	}
	text := fmt.Sprintf("%s  %s  %d tokens", contextLabel(entry.EntryID), contextEntryTypeTool(entry), entry.Tokens)
	if flags := contextEntryFlags(entry); flags != "" {
		text += " · " + flags
	}
	return text
}

func (v *contextView) buildRoot() *contextScreen {
	b := v.breakdown
	root := &contextScreen{path: []string{"Context"}}
	root.add(contextPanelRow{text: v.headlineLabel(), token: terminal.TokenText})
	root.add(contextPanelRow{text: v.autoLabel(), token: terminal.TokenMuted})
	if b.ThresholdExceeded {
		root.add(contextPanelRow{text: "Native auto-compaction threshold exceeded", token: terminal.TokenWarning})
	}
	root.add(contextPanelRow{text: v.basisLabel(), token: terminal.TokenMuted})
	root.add(contextPanelRow{text: fmt.Sprintf("Composition total %d (estimated) · delta %s vs headline", b.CompositionTotal, signedInt(b.CompositionDelta)), token: terminal.TokenText, bold: true})
	for _, item := range b.Categories {
		row := contextPanelRow{text: contextCategoryRow(item.Category, item.Tokens, b.CompositionTotal), token: terminal.TokenText}
		switch item.Category {
		case agent.ContextCategorySystemPrompt:
			row.child = v.buildSectionsScreen
		case agent.ContextCategoryToolDefinitions:
			row.child = v.buildToolGroupsScreen
		case agent.ContextCategoryToolResults:
			row.child = v.buildToolResultsScreen
		default:
			row.child = func() *contextScreen { return v.buildCategoryScreen(item.Category) }
		}
		root.add(row)
		switch item.Category {
		case agent.ContextCategoryToolDefinitions:
			root.add(contextPanelRow{text: contextSubtotalRow("built-in / other", b.ToolDefinitionsBuiltIn), token: terminal.TokenMuted})
			root.add(contextPanelRow{text: contextSubtotalRow("MCP", b.ToolDefinitionsMCP), token: terminal.TokenMuted})
			if b.ToolDefinitionOverhead > 0 {
				root.add(contextPanelRow{text: contextSubtotalRow("encoding overhead", b.ToolDefinitionOverhead), token: terminal.TokenMuted})
			}
		case agent.ContextCategoryToolResults:
			root.add(contextPanelRow{text: contextSubtotalRow("built-in / other", b.ToolResultsBuiltIn), token: terminal.TokenMuted})
			root.add(contextPanelRow{text: contextSubtotalRow("MCP", b.ToolResultsMCP), token: terminal.TokenMuted})
		}
	}
	toolBasis := "Tool basis: " + string(b.ToolSource)
	if b.Incomplete {
		toolBasis += " · estimate incomplete"
	}
	root.add(contextPanelRow{text: toolBasis, token: terminal.TokenMuted})

	compaction := "Compaction: none"
	if b.CompactionID != "" {
		compaction = fmt.Sprintf("Compaction: %s before · summary %d tokens", strconv.FormatFloat(b.CompactionTokensBefore, 'f', -1, 64), b.CompactionSummaryTokens)
	}
	root.add(contextPanelRow{text: compaction, token: terminal.TokenMuted})

	edits := "Edits: none"
	if b.EditRecords > 0 {
		edits = fmt.Sprintf("Edits: %d omitted · %d replaced · %d records on %d targets",
			b.OmittedByEdit, b.ReplacedByEdit, b.EditRecords, b.EditTargets)
	}
	editRow := contextPanelRow{text: edits, token: terminal.TokenMuted}
	if b.EditRecords > 0 {
		editRow.child = v.buildEditsScreen
	}
	root.add(editRow)
	if b.EditRecords > 0 {
		sizes := fmt.Sprintf("  omitted %d tokens · replaced %d → %d tokens", b.OmittedByEditTokens, b.ReplacedOriginalTokens, b.ReplacedCurrentTokens)
		if b.IgnoredEdits > 0 {
			sizes += fmt.Sprintf(" · %d ignored", b.IgnoredEdits)
		}
		root.add(contextPanelRow{text: sizes, token: terminal.TokenMuted})
	}

	root.add(contextPanelRow{text: fmt.Sprintf("Repairs: %d synthetic results", b.RepairCount), token: terminal.TokenMuted})

	hiddenRow := contextPanelRow{text: fmt.Sprintf("Hidden / not sent  %d entries", b.HiddenCounts.Total), token: terminal.TokenText, child: v.buildHiddenScreen}
	root.add(hiddenRow)
	root.add(contextPanelRow{text: fmt.Sprintf("  inactive %d · compacted %d · omitted by edit %d",
		b.HiddenCounts.Inactive, b.HiddenCounts.Compacted, b.HiddenCounts.OmittedByEdit), token: terminal.TokenMuted})
	root.add(contextPanelRow{text: fmt.Sprintf("  excluded !! %d · dropped assistant %d · state/other %d",
		b.HiddenCounts.ExcludedShell, b.HiddenCounts.DroppedAssistant, b.HiddenCounts.StateOther), token: terminal.TokenMuted})

	root.add(contextPanelRow{text: "Accounting details", token: terminal.TokenText, child: v.buildAccountingScreen})
	return root
}

func (v *contextView) buildSectionsScreen() *contextScreen {
	sections := append([]agent.ContextPromptSection(nil), v.breakdown.PromptSections...)
	sort.SliceStable(sections, func(i, j int) bool {
		if sections[i].Tokens != sections[j].Tokens {
			return sections[i].Tokens > sections[j].Tokens
		}
		return sections[i].Name < sections[j].Name
	})
	screen := &contextScreen{path: []string{"Context", "System prompt"}}
	for _, section := range sections {
		text := fmt.Sprintf("%s  %d tokens", contextLabel(section.Name), section.Tokens)
		if section.Checkpoint {
			text += " · checkpoint"
		}
		detail := &contextScreen{path: []string{"Context", "System prompt", contextLabel(section.Name)}}
		if section.EntryID != "" {
			detail.add(contextPanelRow{text: "Writer entry: " + contextLabel(section.EntryID), token: terminal.TokenText})
		} else if section.Fallback {
			detail.add(contextPanelRow{text: "Source: current configuration baseline", token: terminal.TokenMuted})
		}
		if section.Checkpoint {
			detail.add(contextPanelRow{text: "Writer: compaction checkpoint", token: terminal.TokenMuted})
		}
		detail.add(contextPanelRow{text: fmt.Sprintf("Tokens: %d", section.Tokens), token: terminal.TokenText})
		screen.add(contextPanelRow{text: text, token: terminal.TokenText, child: detailScreen(detail)})
	}
	if len(screen.rows) == 0 {
		screen.add(contextPanelRow{text: "No system prompt sections.", token: terminal.TokenMuted})
	}
	return screen
}

func (v *contextView) buildToolGroupsScreen() *contextScreen {
	b := v.breakdown
	builtIn := &contextScreen{path: []string{"Context", "Tool definitions", "built-in / other"}}
	mcp := &contextScreen{path: []string{"Context", "Tool definitions", "MCP"}}
	for _, tool := range b.Tools {
		text := fmt.Sprintf("%s  %d tokens", contextLabel(tool.Name), tool.Tokens)
		pathGroup := "built-in / other"
		if tool.MCP {
			pathGroup = "MCP"
		}
		detail := &contextScreen{path: []string{"Context", "Tool definitions", pathGroup, contextLabel(tool.Name)}}
		detail.add(contextPanelRow{text: "Tool: " + contextLabel(tool.Name), token: terminal.TokenText})
		detail.add(contextPanelRow{text: "Group: " + pathGroup, token: terminal.TokenMuted})
		if tool.EntryID != "" {
			detail.add(contextPanelRow{text: "Declaration entry: " + contextLabel(tool.EntryID), token: terminal.TokenText})
		} else {
			detail.add(contextPanelRow{text: "Source: current configuration baseline", token: terminal.TokenMuted})
		}
		if tool.Checkpoint {
			detail.add(contextPanelRow{text: "Writer: compaction checkpoint", token: terminal.TokenMuted})
		}
		detail.add(contextPanelRow{text: fmt.Sprintf("Tokens: %d", tool.Tokens), token: terminal.TokenText})
		row := contextPanelRow{text: text, token: terminal.TokenText, child: detailScreen(detail)}
		if tool.MCP {
			mcp.add(row)
		} else {
			builtIn.add(row)
		}
	}
	if len(builtIn.rows) == 0 {
		builtIn.add(contextPanelRow{text: "No built-in or other tools.", token: terminal.TokenMuted})
	}
	if len(mcp.rows) == 0 {
		mcp.add(contextPanelRow{text: "No MCP tools.", token: terminal.TokenMuted})
	}
	screen := &contextScreen{path: []string{"Context", "Tool definitions"}}
	screen.add(contextPanelRow{text: fmt.Sprintf("built-in / other  %d tokens", b.ToolDefinitionsBuiltIn), token: terminal.TokenText, child: detailScreen(builtIn)})
	screen.add(contextPanelRow{text: fmt.Sprintf("MCP  %d tokens", b.ToolDefinitionsMCP), token: terminal.TokenText, child: detailScreen(mcp)})
	if b.ToolDefinitionOverhead > 0 {
		screen.add(contextPanelRow{text: fmt.Sprintf("encoding overhead  %d tokens", b.ToolDefinitionOverhead), token: terminal.TokenMuted})
	}
	if b.Incomplete {
		screen.add(contextPanelRow{text: "Tool cost omitted: estimate incomplete.", token: terminal.TokenWarning})
	}
	return screen
}

// detailScreen wraps the small section and tool screens built with their list.
func detailScreen(screen *contextScreen) func() *contextScreen {
	return func() *contextScreen { return screen }
}

func (v *contextView) buildToolResultsScreen() *contextScreen {
	screen := &contextScreen{path: []string{"Context", "Tool results"}}
	for _, group := range v.breakdown.ToolResultGroups {
		text := fmt.Sprintf("%s  %d tokens · %d results", contextLabel(group.Name), group.Tokens, group.Results)
		if group.Errors > 0 {
			text += fmt.Sprintf(" · %d errors", group.Errors)
		}
		if group.Repairs > 0 {
			text += fmt.Sprintf(" · %d repairs", group.Repairs)
		}
		screen.add(contextPanelRow{text: text, token: terminal.TokenText,
			child: func() *contextScreen { return v.buildResultGroupScreen(group.Name) }})
	}
	if len(screen.rows) == 0 {
		screen.add(contextPanelRow{text: "No tool results.", token: terminal.TokenMuted})
	}
	return screen
}

func (v *contextView) buildResultGroupScreen(toolName string) *contextScreen {
	screen := &contextScreen{path: []string{"Context", "Tool results", contextLabel(toolName)}}
	for _, entry := range v.breakdown.Entries {
		if entry.Category == agent.ContextCategoryToolResults && entry.Tool == toolName {
			v.addEntryRow(screen, entry)
		}
	}
	if len(screen.rows) == 0 {
		screen.add(contextPanelRow{text: "No live entries.", token: terminal.TokenMuted})
	}
	return screen
}

func (v *contextView) buildCategoryScreen(category agent.ContextCategory) *contextScreen {
	screen := &contextScreen{path: []string{"Context", string(category)}}
	for _, entry := range v.breakdown.Entries {
		if entry.Category == category {
			v.addEntryRow(screen, entry)
		}
	}
	if len(screen.rows) == 0 {
		screen.add(contextPanelRow{text: "No live entries in this category.", token: terminal.TokenMuted})
	}
	return screen
}

func (v *contextView) addEntryRow(screen *contextScreen, entry agent.ContextEntryCost) {
	screen.add(contextPanelRow{text: contextEntryRowText(entry), token: terminal.TokenText,
		child: func() *contextScreen { return v.buildEntryDetailScreen(entry) }})
}

func (v *contextView) buildEntryDetailScreen(entry agent.ContextEntryCost) *contextScreen {
	last := contextLabel(entry.EntryID)
	if entry.Repair {
		last = "repair"
	}
	screen := &contextScreen{path: []string{"Context", string(entry.Category), last}}
	if entry.Repair {
		screen.add(contextPanelRow{text: "Repair: synthetic result (no entry ID)", token: terminal.TokenText})
		screen.add(contextPanelRow{text: "Tool: " + contextLabel(entry.Tool), token: terminal.TokenText})
	} else {
		screen.add(contextPanelRow{text: "Entry ID: " + contextLabel(entry.EntryID), token: terminal.TokenText})
		screen.add(contextPanelRow{text: "Type: " + contextEntryTypeTool(entry), token: terminal.TokenText})
	}
	screen.add(contextPanelRow{text: fmt.Sprintf("Category: %s · %d tokens", entry.Category, entry.Tokens), token: terminal.TokenText})
	flags := contextEntryFlags(entry)
	if flags == "" {
		flags = "none"
	}
	screen.add(contextPanelRow{text: "Flags: " + flags, token: terminal.TokenMuted})
	if entry.Anchor && entry.EntryID != "" {
		screen.add(contextPanelRow{text: "Usage anchor entry: " + contextLabel(entry.EntryID), token: terminal.TokenMuted})
	}
	if entry.Checkpoint && entry.EntryID != "" {
		screen.add(contextPanelRow{text: "Checkpoint entry: " + contextLabel(entry.EntryID), token: terminal.TokenMuted})
	}
	if entry.EntryID != "" {
		for _, record := range v.breakdown.Edits {
			if record.TargetID != entry.EntryID {
				continue
			}
			outcome := "superseded"
			if record.Latest {
				switch {
				case record.Omitted:
					outcome = "omitted"
				case record.Replaced:
					outcome = "replaced"
				case record.Ignored:
					outcome = "ignored"
				default:
					outcome = "latest"
				}
			}
			screen.add(contextPanelRow{text: fmt.Sprintf("Edit %s → target %s · %s · %d → %d tokens",
				contextLabel(record.EditID), contextLabel(record.TargetID), outcome, record.OriginalTokens, record.CurrentTokens), token: terminal.TokenMuted})
		}
	}
	return screen
}

func (v *contextView) buildHiddenScreen() *contextScreen {
	screen := &contextScreen{path: []string{"Context", "Hidden / not sent"}}
	for _, reason := range agent.ContextHiddenReasonOrder {
		count := v.breakdown.HiddenCounts.Count(reason)
		screen.add(contextPanelRow{
			text: fmt.Sprintf("%s  %d entries", reason, count), token: terminal.TokenText,
			child: func() *contextScreen { return v.buildHiddenReasonScreen(reason) },
		})
	}
	return screen
}

func (v *contextView) buildHiddenReasonScreen(reason agent.ContextHiddenReason) *contextScreen {
	screen := &contextScreen{path: []string{"Context", "Hidden / not sent", string(reason)}}
	var entries []agent.ContextHiddenEntry
	for _, entry := range v.breakdown.HiddenEntries {
		if entry.Reason == reason {
			entries = append(entries, entry)
		}
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].EntryID < entries[j].EntryID })
	for _, entry := range entries {
		screen.add(contextPanelRow{
			text:  fmt.Sprintf("%s  %s", contextLabel(entry.EntryID), contextLabel(entry.Kind)),
			token: terminal.TokenText,
		})
	}
	if len(entries) == 0 {
		screen.add(contextPanelRow{text: "No entries.", token: terminal.TokenMuted})
	}
	return screen
}

func (v *contextView) buildEditsScreen() *contextScreen {
	screen := &contextScreen{path: []string{"Context", "Edits"}}
	for _, record := range v.breakdown.Edits {
		outcome := "superseded"
		if record.Latest {
			switch {
			case record.Omitted:
				outcome = "omitted"
			case record.Replaced:
				outcome = "replaced"
			case record.Ignored:
				outcome = "ignored"
			default:
				outcome = "latest"
			}
		}
		if record.TargetUnavailable {
			screen.add(contextPanelRow{
				text:  fmt.Sprintf("Target unavailable · %s → %s · %s", contextLabel(record.EditID), contextLabel(record.TargetID), outcome),
				token: terminal.TokenMuted,
			})
			continue
		}
		screen.add(contextPanelRow{
			text: fmt.Sprintf("%s → target %s · %s · %d → %d tokens",
				contextLabel(record.EditID), contextLabel(record.TargetID), outcome, record.OriginalTokens, record.CurrentTokens),
			token: terminal.TokenText,
		})
	}
	if len(screen.rows) == 0 {
		screen.add(contextPanelRow{text: "No edit records.", token: terminal.TokenMuted})
	}
	return screen
}

func (v *contextView) buildAccountingScreen() *contextScreen {
	b := v.breakdown
	screen := &contextScreen{path: []string{"Context", "Accounting"}}
	if b.HasUsage {
		if b.AnchorEntryID != "" {
			screen.add(contextPanelRow{text: "Anchor entry: " + contextLabel(b.AnchorEntryID), token: terminal.TokenText})
		} else {
			screen.add(contextPanelRow{text: "Anchor entry: not recorded", token: terminal.TokenMuted})
		}
		screen.add(contextPanelRow{text: fmt.Sprintf("Reported usage: %d tokens", b.UsageTokens), token: terminal.TokenText})
		screen.add(contextPanelRow{text: fmt.Sprintf("Estimated tail: %d tokens", b.TailTokens), token: terminal.TokenText})
	} else {
		screen.add(contextPanelRow{text: "Anchor entry: none (no usable provider usage)", token: terminal.TokenMuted})
	}
	screen.add(contextPanelRow{text: fmt.Sprintf("Headline: %d tokens · composition: %d tokens · delta: %s", b.Headline, b.CompositionTotal, signedInt(b.CompositionDelta)), token: terminal.TokenText})
	return screen
}

func (v *contextView) headlineLabel() string {
	b := v.breakdown
	if !b.HasWindow {
		return fmt.Sprintf("Headline %d tokens · window unknown", b.Headline)
	}
	usedPercent := 100 * float64(b.Headline) / float64(b.Window)
	freePercent := 100 * float64(b.Free) / float64(b.Window)
	text := fmt.Sprintf("Headline %d / %d tokens (%.1f%%) · free %d (%.1f%%)", b.Headline, b.Window, usedPercent, b.Free, freePercent)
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

// basisLabel distinguishes provider-reported usage from the local estimate
// without presenting one as the other.
func (v *contextView) basisLabel() string {
	if v.breakdown.HasUsage {
		return fmt.Sprintf("Basis: reported %d + estimated %d since", v.breakdown.UsageTokens, v.breakdown.TailTokens)
	}
	return "Basis: estimated (no usable provider usage)"
}

func contextCategoryRow(category agent.ContextCategory, tokens, total int) string {
	text := fmt.Sprintf("%-22s %8d", string(category), tokens)
	if total > 0 {
		text += fmt.Sprintf(" %5.1f%%", 100*float64(tokens)/float64(total))
	}
	return text
}

func contextSubtotalRow(label string, tokens int) string {
	return fmt.Sprintf("    %-20s %8d", label, tokens)
}

func signedInt(value int) string {
	if value > 0 {
		return "+" + strconv.Itoa(value)
	}
	return strconv.Itoa(value)
}

func (v *contextView) title() string {
	title := "Context"
	if v.model != "" {
		title += " · " + v.model
	}
	if v.provider != "" {
		title += " · " + v.provider
	}
	if v.window > 0 {
		title += " · " + strconv.Itoa(v.window) + " window"
	} else {
		title += " · window unknown"
	}
	return title
}

func (v *contextView) headerText(screen *contextScreen, width int) string {
	if len(v.stack) == 0 {
		return terminal.FitHint(width, v.title(), "Context", "Context")
	}
	segments := make([]string, len(screen.path))
	for i, segment := range screen.path {
		segments[i] = terminal.SanitizeStatusRow(segment)
	}
	full := strings.Join(segments, " › ")
	last := segments[len(segments)-1]
	return terminal.FitHint(width, full, "Context › "+last, last, "Context")
}

func (v *contextView) hintText(width int) string {
	if len(v.stack) == 0 {
		return terminal.FitHint(width, "↑↓ select · Enter open · PgUp/PgDn page · Esc close", "↑↓ select · Enter · Esc close", "Esc close")
	}
	return terminal.FitHint(width, "↑↓ select · Enter open · ← back · PgUp/PgDn page · Esc close", "↑↓ select · Enter · ← back · Esc close", "← back · Esc close", "Esc close")
}

// view renders at most budget rows: a breadcrumb or title header, the visible
// body window, and a key hint when the row budget permits. Selection and
// offset are clamped to the current window after resize.
func (v *contextView) view(width, budget int, noColor bool, palette *theme.Theme) []string {
	if v == nil || v.current == nil {
		return nil
	}
	if budget <= 0 {
		v.limit = 0
		return nil
	}
	screen := v.current
	out := make([]string, 0, budget)
	remaining := budget
	// The title must not displace the only row that can be paged or opened.
	if budget > 1 {
		if header := v.headerText(screen, width); header != "" {
			out = append(out, terminal.FormatStyledRow(terminal.StyledRow{
				Spans: []terminal.StyledSpan{{Text: terminal.SanitizeStatusRow(header), Token: terminal.TokenAccent, Bold: true}},
			}, width, noColor, palette))
			remaining--
		}
	}
	withHint := remaining >= 2
	bodyBudget := remaining
	if withHint {
		bodyBudget--
	}
	if bodyBudget < 0 {
		bodyBudget = 0
	}
	v.limit = bodyBudget
	if bodyBudget > 0 && len(screen.rows) > 0 {
		selectedRowIndex := screen.layout(bodyBudget)
		end := min(len(screen.rows), screen.offset+bodyBudget)
		for i := screen.offset; i < end; i++ {
			row := screen.rows[i]
			text, token, bold := row.text, row.token, row.bold
			if row.child != nil {
				if i == selectedRowIndex {
					text = "→ " + text
					token, bold = terminal.TokenAccent, true
				} else {
					text = "  " + text
				}
			}
			out = append(out, terminal.FormatStyledRow(terminal.StyledRow{
				Spans: []terminal.StyledSpan{{Text: terminal.SanitizeStatusRow(text), Token: token, Bold: bold}},
			}, width, noColor, palette))
		}
	}
	if withHint {
		out = append(out, terminal.FormatStyledRow(terminal.StyledRow{
			Spans: []terminal.StyledSpan{{Text: v.hintText(width), Token: terminal.TokenMuted}},
		}, width, noColor, palette))
	}
	return out
}

// layout keeps an arrow-selected choice in view. When paging, the viewport
// takes precedence and focus is limited to choices on that page, if any.
func (s *contextScreen) layout(limit int) int {
	if s.followChoice && len(s.selectableRows) > 0 {
		row := s.selectableRows[s.selected]
		s.offset = min(max(s.offset, row-limit+1), row)
	}
	s.offset = min(max(s.offset, 0), max(0, len(s.rows)-limit))
	first := sort.SearchInts(s.selectableRows, s.offset)
	end := sort.SearchInts(s.selectableRows, s.offset+limit)
	if first == end {
		return -1
	}
	s.selected = min(max(s.selected, first), end-1)
	return s.selectableRows[s.selected]
}

// moveSelection moves the cursor over selectable rows in the current screen.
func (v *contextView) moveSelection(delta int) {
	if v == nil || v.current == nil || delta == 0 || len(v.current.selectableRows) == 0 {
		return
	}
	screen := v.current
	row := screen.selectableRows[screen.selected]
	if screen.followChoice || (row >= screen.offset && row < screen.offset+v.limit) {
		screen.selected = min(max(screen.selected+delta, 0), len(screen.selectableRows)-1)
	}
	screen.followChoice = true
}

// page scrolls one viewport in the given direction.
func (v *contextView) page(direction int) {
	if v == nil || v.current == nil || direction == 0 || v.limit <= 0 {
		return
	}
	screen := v.current
	screen.followChoice = false
	maxOff := max(0, len(screen.rows)-v.limit)
	screen.offset = min(max(screen.offset+direction*v.limit, 0), maxOff)
}

// open descends into the selected row's child screen. Root back and leaf open
// do nothing.
func (v *contextView) open() bool {
	if v == nil || v.current == nil {
		return false
	}
	screen := v.current
	if len(screen.selectableRows) == 0 {
		return false
	}
	row := screen.selectableRows[screen.selected]
	if row < screen.offset || row >= screen.offset+v.limit {
		return false
	}
	v.stack = append(v.stack, screen)
	v.current = screen.rows[row].child()
	return true
}

// back restores the parent screen with its previous selection and offset.
func (v *contextView) back() bool {
	if v == nil || len(v.stack) == 0 {
		return false
	}
	last := len(v.stack) - 1
	v.current = v.stack[last]
	v.stack[last] = nil
	v.stack = v.stack[:last]
	return true
}
