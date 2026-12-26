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

// contextCategoryDisplay is the root row's label and preformatted values.
type contextCategoryDisplay struct {
	label  string
	tokens int
	share  string
}

// contextPanelRow is one logical screen item before width-dependent layout.
// Dynamic labels are sanitized when the screen is built.
type contextPanelRow struct {
	text     string
	token    terminal.ThemeToken
	bold     bool
	child    func() *contextScreen
	category *contextCategoryDisplay
}

// contextDisplayLine is one physical row after wrapping or category stacking.
// row identifies the logical row that owns this line, or -1 for table chrome.
type contextDisplayLine struct {
	text  string
	token terminal.ThemeToken
	bold  bool
	row   int
	first bool
}

// contextScreen keeps one navigation level with its own selection and scroll
// offset. Parents stay on the view stack so Back restores both. Offsets and
// limits count physical display lines, so narrow wrapping stays reachable.
type contextScreen struct {
	path           []string
	rows           []contextPanelRow
	selectableRows []int
	selected       int
	offset         int
	followChoice   bool
	limit          int

	displayWidth    int
	lines           []contextDisplayLine
	selectableLines []int
	rowLastLine     []int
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
	stack     []*contextScreen
	current   *contextScreen
}

func newContextView(breakdown agent.ContextBreakdownResult) *contextView {
	v := &contextView{breakdown: breakdown}
	v.current = v.buildRoot()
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

// contextCategoryShare keeps a small nonzero share visible rather than
// rounding it to 0.0%. A zero contribution is a real zero; a zero total leaves
// the share undefined.
func contextCategoryShare(tokens, total int) string {
	if total <= 0 {
		return ""
	}
	if tokens <= 0 {
		return "0.0%"
	}
	share := formatFooterFixedOneDecimal(100*float64(tokens)/float64(total), "%")
	if share == "0.0%" {
		return "<0.1%"
	}
	return share
}

// contextCategoryHasRecords keeps zero-token categories out of the root unless
// they hold inspectable records.
func contextCategoryHasRecords(b agent.ContextBreakdownResult, item agent.ContextCategoryCost) bool {
	if item.Tokens > 0 {
		return true
	}
	switch item.Category {
	case agent.ContextCategorySystemPrompt:
		return len(b.PromptSections) > 0
	case agent.ContextCategoryToolDefinitions:
		return len(b.Tools) > 0
	case agent.ContextCategoryToolResults:
		return len(b.ToolResultGroups) > 0
	default:
		return false
	}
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
		if !contextCategoryHasRecords(b, item) {
			continue
		}
		category := &contextCategoryDisplay{
			label:  string(item.Category),
			tokens: item.Tokens,
			share:  contextCategoryShare(item.Tokens, b.CompositionTotal),
		}
		row := contextPanelRow{text: category.label, token: terminal.TokenText, category: category}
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
		switch {
		case section.EntryID != "":
			detail.add(contextPanelRow{text: "Writer entry: " + contextLabel(section.EntryID), token: terminal.TokenText})
		case section.Fallback:
			detail.add(contextPanelRow{text: "Source: current configuration baseline", token: terminal.TokenMuted})
		default:
			detail.add(contextPanelRow{text: "Writer entry: not recorded", token: terminal.TokenMuted})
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
	var builtIn []agent.ContextToolCost
	byServer := make(map[string][]agent.ContextToolCost)
	for _, tool := range b.Tools {
		if tool.MCP {
			byServer[tool.MCPServer] = append(byServer[tool.MCPServer], tool)
		} else {
			builtIn = append(builtIn, tool)
		}
	}
	screen := &contextScreen{path: []string{"Context", "Tool definitions"}}
	var openBuiltIn, openMCP func() *contextScreen
	if len(builtIn) > 0 {
		openBuiltIn = func() *contextScreen {
			return v.buildToolsScreen([]string{"Context", "Tool definitions", "built-in / other"}, builtIn)
		}
	}
	if len(byServer) > 0 {
		openMCP = func() *contextScreen { return v.buildToolServersScreen(byServer) }
	}
	// Empty groups are not selectable choices; their token totals still show.
	screen.add(contextToolGroupRow("built-in / other", b.ToolDefinitionsBuiltIn, openBuiltIn))
	screen.add(contextToolGroupRow("MCP", b.ToolDefinitionsMCP, openMCP))
	if b.ToolDefinitionOverhead > 0 {
		screen.add(contextPanelRow{text: fmt.Sprintf("encoding overhead  %d tokens", b.ToolDefinitionOverhead), token: terminal.TokenMuted})
	}
	if b.Incomplete {
		screen.add(contextPanelRow{text: "Tool cost omitted: estimate incomplete.", token: terminal.TokenWarning})
	}
	return screen
}

func (v *contextView) buildToolServersScreen(byServer map[string][]agent.ContextToolCost) *contextScreen {
	screen := &contextScreen{path: []string{"Context", "Tool definitions", "MCP"}}
	servers := make([]string, 0, len(byServer))
	for server := range byServer {
		if server != "" {
			servers = append(servers, server)
		}
	}
	sort.Strings(servers)
	if len(byServer[""]) > 0 {
		servers = append(servers, "") // list older declarations after named servers
	}
	for _, server := range servers {
		tools := byServer[server]
		tokens := 0
		for _, tool := range tools {
			tokens += tool.Tokens
		}
		label := contextMCPServerLabel(server)
		screen.add(contextPanelRow{
			text: fmt.Sprintf("%s  %d tokens · tools: %d", label, tokens, len(tools)), token: terminal.TokenText,
			child: func() *contextScreen {
				return v.buildToolsScreen([]string{"Context", "Tool definitions", "MCP", label}, tools)
			},
		})
	}
	return screen
}

func contextMCPServerLabel(server string) string {
	if server == "" {
		return "Server not recorded"
	}
	return "Server: " + contextLabel(server)
}

func (v *contextView) buildToolsScreen(path []string, tools []agent.ContextToolCost) *contextScreen {
	screen := &contextScreen{path: path}
	for _, tool := range tools {
		name := contextLabel(tool.Name)
		screen.add(contextPanelRow{
			text: fmt.Sprintf("%s  %d tokens", name, tool.Tokens), token: terminal.TokenText,
			child: func() *contextScreen {
				return v.buildToolDetailScreen(append(append([]string(nil), path...), name), tool)
			},
		})
	}
	return screen
}

func (v *contextView) buildToolDetailScreen(path []string, tool agent.ContextToolCost) *contextScreen {
	detail := &contextScreen{path: path}
	detail.add(contextPanelRow{text: "Tool: " + contextLabel(tool.Name), token: terminal.TokenText})
	if tool.MCP {
		detail.add(contextPanelRow{text: contextMCPServerLabel(tool.MCPServer), token: terminal.TokenMuted})
	} else {
		detail.add(contextPanelRow{text: "Group: built-in / other", token: terminal.TokenMuted})
	}
	switch {
	case tool.EntryID != "":
		detail.add(contextPanelRow{text: "Declaration entry: " + contextLabel(tool.EntryID), token: terminal.TokenText})
	case v.breakdown.ToolSource == agent.ContextToolSourceBaseline:
		detail.add(contextPanelRow{text: "Source: current configuration baseline", token: terminal.TokenMuted})
	default:
		detail.add(contextPanelRow{text: "Declaration entry: not recorded", token: terminal.TokenMuted})
	}
	if tool.Checkpoint {
		detail.add(contextPanelRow{text: "Writer: compaction checkpoint", token: terminal.TokenMuted})
	}
	detail.add(contextPanelRow{text: fmt.Sprintf("Tokens: %d", tool.Tokens), token: terminal.TokenText})
	return detail
}

func contextToolGroupRow(label string, tokens int, open func() *contextScreen) contextPanelRow {
	token := terminal.TokenMuted
	if open != nil {
		token = terminal.TokenText
	}
	return contextPanelRow{text: fmt.Sprintf("%s  %d tokens", label, tokens), token: token, child: open}
}

// detailScreen wraps a section detail built with its list.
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
			screen.add(contextPanelRow{text: fmt.Sprintf("Edit %s → target %s · %s · %d → %d tokens",
				contextLabel(record.EditID), contextLabel(record.TargetID), contextEditOutcome(record), record.OriginalTokens, record.CurrentTokens), token: terminal.TokenMuted})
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
		outcome := contextEditOutcome(record)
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

func contextEditOutcome(record agent.ContextEditRecord) string {
	switch {
	case !record.Latest:
		return "superseded"
	case record.Omitted:
		return "omitted"
	case record.Replaced:
		return "replaced"
	case record.Ignored:
		return "ignored"
	default:
		return "latest"
	}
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

// basisLabel distinguishes provider-reported usage from the local estimate
// without presenting one as the other.
func (v *contextView) basisLabel() string {
	if v.breakdown.HasUsage {
		return fmt.Sprintf("Basis: reported %d + estimated %d since", v.breakdown.UsageTokens, v.breakdown.TailTokens)
	}
	return "Basis: estimated (no usable provider usage)"
}

func contextSubtotalRow(label string, tokens int) string {
	return fmt.Sprintf("    %s  %d", label, tokens)
}

func signedInt(value int) string {
	if value > 0 {
		return "+" + strconv.Itoa(value)
	}
	return strconv.Itoa(value)
}

type contextCategoryColumns struct {
	labelWidth int
	tokenWidth int
	shareWidth int
	header     string
	fits       bool
}

// layoutContextCategories aligns the root table when the arrow gutter and
// columns fit; narrower terminals stack each category's values below its name.
func layoutContextCategories(rows []contextPanelRow, width int) contextCategoryColumns {
	labelWidth, tokenWidth, shareWidth := len("Category"), len("Tokens"), len("Share")
	found := false
	for _, row := range rows {
		if row.category == nil {
			continue
		}
		found = true
		labelWidth = max(labelWidth, len(row.category.label))
		tokenWidth = max(tokenWidth, len(strconv.Itoa(row.category.tokens)))
		shareWidth = max(shareWidth, len(row.category.share))
	}
	if !found {
		return contextCategoryColumns{}
	}
	header := fmt.Sprintf("%-*s  %*s  %*s", labelWidth, "Category", tokenWidth, "Tokens", shareWidth, "Share")
	// Keep one cell spare against terminal autowrap and two cells for the
	// selection arrow gutter shared by table header and category rows.
	available := width - 3
	return contextCategoryColumns{
		labelWidth: labelWidth,
		tokenWidth: tokenWidth,
		shareWidth: shareWidth,
		header:     header,
		fits:       available > 0 && terminal.CellWidth(header) <= available,
	}
}

func (c contextCategoryColumns) format(category *contextCategoryDisplay) string {
	return fmt.Sprintf("%-*s  %*d  %*s", c.labelWidth, category.label, c.tokenWidth, category.tokens, c.shareWidth, category.share)
}

// wrapContextText soft-wraps one logical line to maxCells using the terminal's
// Unicode cell policy. Dynamic control characters were sanitized by callers.
func wrapContextText(text string, maxCells int) []string {
	if text == "" {
		return []string{""}
	}
	maxCells = max(1, maxCells)
	if terminal.CellWidth(text) <= maxCells {
		return []string{text}
	}
	layout := terminal.LayoutDraft([]rune(text), 0, maxCells+1)
	if len(layout.Rows) == 0 {
		return []string{""}
	}
	return layout.Rows
}

// ensureLines renders the current screen for width. Logical rows stay stable
// for selection; only physical line ownership changes with wrapping.
func (s *contextScreen) ensureLines(width int) {
	width = max(1, width)
	if s.lines != nil && s.displayWidth == width {
		return
	}
	columns := layoutContextCategories(s.rows, width)
	lines := make([]contextDisplayLine, 0, len(s.rows))
	s.selectableLines = make([]int, len(s.selectableRows))
	s.rowLastLine = make([]int, len(s.rows))
	selectableIndex := 0
	headerAdded := false
	for i := range s.rows {
		row := s.rows[i]
		if row.category != nil && columns.fits && !headerAdded {
			lines = append(lines,
				contextDisplayLine{text: "  " + columns.header, token: terminal.TokenMuted, row: -1},
				contextDisplayLine{text: "  " + strings.Repeat("─", terminal.CellWidth(columns.header)), token: terminal.TokenMuted, row: -1},
			)
			headerAdded = true
		}
		start := len(lines)
		gutter := 0
		if row.child != nil {
			gutter = 2
		}
		switch {
		case row.category != nil && columns.fits:
			lines = append(lines, contextDisplayLine{text: columns.format(row.category), token: row.token, bold: row.bold, row: i, first: true})
		case row.category != nil:
			first := true
			appendPart := func(part string) {
				for _, text := range wrapContextText(part, width-1-gutter) {
					lines = append(lines, contextDisplayLine{text: text, token: row.token, bold: row.bold, row: i, first: first})
					first = false
				}
			}
			appendPart(row.category.label)
			values := fmt.Sprintf("%d tokens", row.category.tokens)
			if row.category.share != "" {
				values += " · " + row.category.share
			}
			appendPart(values)
		default:
			for j, text := range wrapContextText(row.text, width-1-gutter) {
				lines = append(lines, contextDisplayLine{text: text, token: row.token, bold: row.bold, row: i, first: j == 0})
			}
		}
		s.rowLastLine[i] = len(lines) - 1
		if row.child != nil {
			s.selectableLines[selectableIndex] = start
			selectableIndex++
		}
	}
	s.displayWidth = width
	s.lines = lines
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
// offset are clamped to the current physical window after resize.
func (v *contextView) view(width, budget int, noColor bool, palette *theme.Theme) []string {
	if v == nil || v.current == nil {
		return nil
	}
	screen := v.current
	if budget <= 0 {
		screen.limit = 0
		return nil
	}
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
	selectedRowIndex := screen.layout(width, bodyBudget)
	if bodyBudget > 0 && len(screen.lines) > 0 {
		end := min(len(screen.lines), screen.offset+bodyBudget)
		for i := screen.offset; i < end; i++ {
			line := screen.lines[i]
			text, token, bold := line.text, line.token, line.bold
			if line.row >= 0 && screen.rows[line.row].child != nil {
				if line.row == selectedRowIndex {
					if line.first {
						text = "→ " + text
					} else {
						text = "  " + text
					}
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

// layout keeps the selected logical row's arrow line in view. When paging,
// the physical viewport takes precedence and focus is limited to choices
// whose first line is visible, if any. Each screen remembers its previous
// viewport so a resize preserves visible focus, even while a child is open.
func (s *contextScreen) layout(width, limit int) int {
	width = max(1, width)
	resized := width != s.displayWidth || limit != s.limit
	keepChoice := s.followChoice || (resized && s.selectionVisible())
	s.ensureLines(width)
	s.limit = limit
	if limit <= 0 || len(s.lines) == 0 {
		return -1
	}
	maxOffset := max(0, len(s.lines)-limit)
	if len(s.selectableLines) == 0 {
		s.offset = min(max(s.offset, 0), maxOffset)
		return -1
	}
	s.selected = min(max(s.selected, 0), len(s.selectableLines)-1)
	if keepChoice {
		start := s.selectableLines[s.selected]
		last := s.rowLastLine[s.selectableRows[s.selected]]
		if last < start {
			last = start
		}
		if last-start+1 <= limit {
			s.offset = min(max(s.offset, last-limit+1), start)
		} else {
			s.offset = min(max(s.offset, start-limit+1), start)
		}
	}
	s.offset = min(max(s.offset, 0), maxOffset)
	first := sort.SearchInts(s.selectableLines, s.offset)
	end := sort.SearchInts(s.selectableLines, s.offset+limit)
	if first == end {
		return -1
	}
	s.selected = min(max(s.selected, first), end-1)
	return s.selectableRows[s.selected]
}

func (s *contextScreen) selectionVisible() bool {
	if s.selected < 0 || s.selected >= len(s.selectableLines) {
		return false
	}
	line := s.selectableLines[s.selected]
	return line >= s.offset && line < s.offset+s.limit
}

// moveSelection moves the cursor over selectable logical rows in the current screen.
func (v *contextView) moveSelection(delta int) {
	if v == nil || v.current == nil || delta == 0 || len(v.current.selectableRows) == 0 {
		return
	}
	screen := v.current
	screen.selected = min(max(screen.selected, 0), len(screen.selectableRows)-1)
	if len(screen.selectableLines) == 0 {
		// A newly opened child screen may receive a key before its first draw.
		screen.selected = min(max(screen.selected+delta, 0), len(screen.selectableRows)-1)
		screen.followChoice = true
		return
	}
	if screen.followChoice || screen.selectionVisible() {
		screen.selected = min(max(screen.selected+delta, 0), len(screen.selectableLines)-1)
	}
	screen.followChoice = true
}

// page scrolls one physical viewport in the given direction.
func (v *contextView) page(direction int) {
	if v == nil || v.current == nil || direction == 0 {
		return
	}
	screen := v.current
	if screen.limit <= 0 || len(screen.lines) == 0 {
		return
	}
	screen.followChoice = false
	maxOff := max(0, len(screen.lines)-screen.limit)
	screen.offset = min(max(screen.offset+direction*screen.limit, 0), maxOff)
}

// open descends into the selected row's child screen. Root back and leaf open
// do nothing, and an off-screen or invisible choice cannot open.
func (v *contextView) open() bool {
	if v == nil || v.current == nil {
		return false
	}
	screen := v.current
	if len(screen.selectableRows) == 0 {
		return false
	}
	screen.selected = min(max(screen.selected, 0), len(screen.selectableRows)-1)
	if len(screen.lines) == 0 {
		// A newly opened child screen may receive a key before its first draw.
		child := screen.rows[screen.selectableRows[screen.selected]].child
		if child == nil {
			return false
		}
		v.stack = append(v.stack, screen)
		v.current = child()
		return true
	}
	if !screen.selectionVisible() {
		return false
	}
	row := screen.selectableRows[screen.selected]
	child := screen.rows[row].child
	if child == nil {
		return false
	}
	v.stack = append(v.stack, screen)
	v.current = child()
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
