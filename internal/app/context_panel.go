package app

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/i18n"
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
	chinese        bool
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
	chinese   bool
	breakdown agent.ContextBreakdownResult
	stack     []*contextScreen
	current   *contextScreen
}

func newLocalizedContextView(breakdown agent.ContextBreakdownResult, chinese bool) *contextView {
	v := &contextView{breakdown: breakdown, chinese: chinese}
	v.current = v.buildRoot()
	return v
}

func (v *contextView) screen(path ...string) *contextScreen {
	return &contextScreen{chinese: v.chinese, path: path}
}

func (v *contextView) label(value string) string {
	value = terminal.SanitizeStatusRow(value)
	if value == "" {
		return v.text("unknown")
	}
	return value
}

func (v *contextView) entryFlags(entry agent.ContextEntryCost) string {
	var flags []string
	if entry.Edited {
		flags = append(flags, v.text("flag.edited"))
	}
	if entry.Checkpoint {
		flags = append(flags, v.text("flag.checkpoint"))
	}
	if entry.Error {
		flags = append(flags, v.text("flag.error"))
	}
	if entry.Repair {
		flags = append(flags, v.text("flag.repair"))
	}
	if entry.Anchor {
		flags = append(flags, v.text("flag.anchor"))
	}
	return strings.Join(flags, v.text("flag.separator"))
}

func (v *contextView) entryTypeTool(entry agent.ContextEntryCost) string {
	if entry.Tool == "" {
		return v.label(entry.Type)
	}
	if entry.Type == "" {
		return v.label(entry.Tool)
	}
	return v.label(entry.Type + ":" + entry.Tool)
}

func (v *contextView) entryRowText(entry agent.ContextEntryCost) string {
	var text string
	if entry.Repair {
		text = v.text("entry.repair-row", v.label(entry.Tool), entry.Tokens)
	} else {
		text = v.text("entry.row", v.label(entry.EntryID), v.entryTypeTool(entry), entry.Tokens)
	}
	if flags := v.entryFlags(entry); flags != "" {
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
	root := v.screen(v.text("title"))
	root.add(contextPanelRow{text: v.headlineLabel(), token: terminal.TokenText})
	root.add(contextPanelRow{text: v.autoLabel(), token: terminal.TokenMuted})
	if b.ThresholdExceeded {
		root.add(contextPanelRow{text: v.text("threshold-exceeded"), token: terminal.TokenWarning})
	}
	root.add(contextPanelRow{text: v.basisLabel(), token: terminal.TokenMuted})
	root.add(contextPanelRow{text: v.text("composition", b.CompositionTotal, signedInt(b.CompositionDelta)), token: terminal.TokenText, bold: true})
	for _, item := range b.Categories {
		if !contextCategoryHasRecords(b, item) {
			continue
		}
		category := &contextCategoryDisplay{
			label:  v.typedLabel(i18n.Key(item.Category)),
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
			root.add(contextPanelRow{text: contextSubtotalRow(v.text("tool.builtin"), b.ToolDefinitionsBuiltIn), token: terminal.TokenMuted})
			root.add(contextPanelRow{text: contextSubtotalRow("MCP", b.ToolDefinitionsMCP), token: terminal.TokenMuted})
			if b.ToolDefinitionOverhead > 0 {
				root.add(contextPanelRow{text: contextSubtotalRow(v.text("tool.overhead"), b.ToolDefinitionOverhead), token: terminal.TokenMuted})
			}
		case agent.ContextCategoryToolResults:
			root.add(contextPanelRow{text: contextSubtotalRow(v.text("tool.builtin"), b.ToolResultsBuiltIn), token: terminal.TokenMuted})
			root.add(contextPanelRow{text: contextSubtotalRow("MCP", b.ToolResultsMCP), token: terminal.TokenMuted})
		}
	}
	toolBasis := v.text("tool.basis", v.typedLabel(i18n.Key(b.ToolSource)))
	if b.Incomplete {
		toolBasis += v.text("estimate-incomplete")
	}
	root.add(contextPanelRow{text: toolBasis, token: terminal.TokenMuted})

	compaction := v.text("compaction.none")
	if b.CompactionID != "" {
		compaction = v.text("compaction.present", strconv.FormatFloat(b.CompactionTokensBefore, 'f', -1, 64), b.CompactionSummaryTokens)
	}
	root.add(contextPanelRow{text: compaction, token: terminal.TokenMuted})

	edits := v.text("edits.none")
	if b.EditRecords > 0 {
		edits = v.text("edits.counts",
			b.OmittedByEdit, b.ReplacedByEdit, b.EditRecords, b.EditTargets)
	}
	editRow := contextPanelRow{text: edits, token: terminal.TokenMuted}
	if b.EditRecords > 0 {
		editRow.child = v.buildEditsScreen
	}
	root.add(editRow)
	if b.EditRecords > 0 {
		sizes := v.text("edits.sizes", b.OmittedByEditTokens, b.ReplacedOriginalTokens, b.ReplacedCurrentTokens)
		if b.IgnoredEdits > 0 {
			sizes += v.text("edits.ignored", b.IgnoredEdits)
		}
		root.add(contextPanelRow{text: sizes, token: terminal.TokenMuted})
	}

	root.add(contextPanelRow{text: v.text("repairs", b.RepairCount), token: terminal.TokenMuted})

	hiddenRow := contextPanelRow{text: v.text("hidden.count", v.text("hidden"), b.HiddenCounts.Total), token: terminal.TokenText, child: v.buildHiddenScreen}
	root.add(hiddenRow)
	root.add(contextPanelRow{text: v.text("hidden.first-row",
		b.HiddenCounts.Inactive, b.HiddenCounts.Compacted, b.HiddenCounts.OmittedByEdit), token: terminal.TokenMuted})
	root.add(contextPanelRow{text: v.text("hidden.second-row",
		b.HiddenCounts.ExcludedShell, b.HiddenCounts.DroppedAssistant, b.HiddenCounts.StateOther), token: terminal.TokenMuted})

	root.add(contextPanelRow{text: v.text("accounting.link"), token: terminal.TokenText, child: v.buildAccountingScreen})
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
	sectionLabel := v.typedLabel(i18n.Key(agent.ContextCategorySystemPrompt))
	screen := v.screen(v.text("title"), sectionLabel)
	for _, section := range sections {
		name := v.label(section.Name)
		text := v.text("row.cost", name, section.Tokens)
		if section.Checkpoint {
			text += v.text("checkpoint.suffix")
		}
		detail := v.screen(v.text("title"), sectionLabel, name)
		switch {
		case section.EntryID != "":
			detail.add(contextPanelRow{text: v.text("writer.entry", v.label(section.EntryID)), token: terminal.TokenText})
		case section.Fallback:
			detail.add(contextPanelRow{text: v.text("writer.baseline"), token: terminal.TokenMuted})
		default:
			detail.add(contextPanelRow{text: v.text("writer.unrecorded"), token: terminal.TokenMuted})
		}
		if section.Checkpoint {
			detail.add(contextPanelRow{text: v.text("writer.checkpoint"), token: terminal.TokenMuted})
		}
		detail.add(contextPanelRow{text: v.text("tokens.label", section.Tokens), token: terminal.TokenText})
		screen.add(contextPanelRow{text: text, token: terminal.TokenText, child: detailScreen(detail)})
	}
	if len(screen.rows) == 0 {
		screen.add(contextPanelRow{text: v.text("sections.empty"), token: terminal.TokenMuted})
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
	title := v.text("title")
	definitions := v.typedLabel(i18n.Key(agent.ContextCategoryToolDefinitions))
	builtin := v.text("tool.builtin")
	screen := v.screen(title, definitions)
	var openBuiltIn, openMCP func() *contextScreen
	if len(builtIn) > 0 {
		openBuiltIn = func() *contextScreen {
			return v.buildToolsScreen([]string{title, definitions, builtin}, builtIn)
		}
	}
	if len(byServer) > 0 {
		openMCP = func() *contextScreen { return v.buildToolServersScreen(byServer) }
	}
	// Empty groups are not selectable choices; their token totals still show.
	screen.add(v.toolGroupRow(builtin, b.ToolDefinitionsBuiltIn, openBuiltIn))
	screen.add(v.toolGroupRow("MCP", b.ToolDefinitionsMCP, openMCP))
	if b.ToolDefinitionOverhead > 0 {
		screen.add(contextPanelRow{text: v.text("row.cost", v.text("tool.overhead"), b.ToolDefinitionOverhead), token: terminal.TokenMuted})
	}
	if b.Incomplete {
		screen.add(contextPanelRow{text: v.text("tool.cost-omitted"), token: terminal.TokenWarning})
	}
	return screen
}

func (v *contextView) buildToolServersScreen(byServer map[string][]agent.ContextToolCost) *contextScreen {
	title := v.text("title")
	definitions := v.typedLabel(i18n.Key(agent.ContextCategoryToolDefinitions))
	screen := v.screen(title, definitions, "MCP")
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
		label := v.mcpServerLabel(server)
		screen.add(contextPanelRow{
			text: v.text("server.counts", label, tokens, len(tools)), token: terminal.TokenText,
			child: func() *contextScreen {
				return v.buildToolsScreen([]string{title, definitions, "MCP", label}, tools)
			},
		})
	}
	return screen
}

func (v *contextView) mcpServerLabel(server string) string {
	if server == "" {
		return v.text("server.unrecorded")
	}
	return v.text("server.label", v.label(server))
}

func (v *contextView) buildToolsScreen(path []string, tools []agent.ContextToolCost) *contextScreen {
	screen := v.screen(path...)
	for _, tool := range tools {
		name := v.label(tool.Name)
		screen.add(contextPanelRow{
			text: v.text("row.cost", name, tool.Tokens), token: terminal.TokenText,
			child: func() *contextScreen {
				return v.buildToolDetailScreen(append(append([]string(nil), path...), name), tool)
			},
		})
	}
	return screen
}

func (v *contextView) buildToolDetailScreen(path []string, tool agent.ContextToolCost) *contextScreen {
	detail := v.screen(path...)
	detail.add(contextPanelRow{text: v.text("tool.label", v.label(tool.Name)), token: terminal.TokenText})
	if tool.MCP {
		detail.add(contextPanelRow{text: v.mcpServerLabel(tool.MCPServer), token: terminal.TokenMuted})
	} else {
		detail.add(contextPanelRow{text: v.text("tool.builtin-group"), token: terminal.TokenMuted})
	}
	switch {
	case tool.EntryID != "":
		detail.add(contextPanelRow{text: v.text("tool.declaration", v.label(tool.EntryID)), token: terminal.TokenText})
	case v.breakdown.ToolSource == agent.ContextToolSourceBaseline:
		detail.add(contextPanelRow{text: v.text("writer.baseline"), token: terminal.TokenMuted})
	default:
		detail.add(contextPanelRow{text: v.text("tool.declaration-unrecorded"), token: terminal.TokenMuted})
	}
	if tool.Checkpoint {
		detail.add(contextPanelRow{text: v.text("writer.checkpoint"), token: terminal.TokenMuted})
	}
	detail.add(contextPanelRow{text: v.text("tokens.label", tool.Tokens), token: terminal.TokenText})
	return detail
}

func (v *contextView) toolGroupRow(label string, tokens int, open func() *contextScreen) contextPanelRow {
	token := terminal.TokenMuted
	if open != nil {
		token = terminal.TokenText
	}
	return contextPanelRow{text: v.text("row.cost", label, tokens), token: token, child: open}
}

// detailScreen wraps a section detail built with its list.
func detailScreen(screen *contextScreen) func() *contextScreen {
	return func() *contextScreen { return screen }
}

func (v *contextView) buildToolResultsScreen() *contextScreen {
	screen := v.screen(v.text("title"), v.typedLabel(i18n.Key(agent.ContextCategoryToolResults)))
	for _, group := range v.breakdown.ToolResultGroups {
		text := v.text("results.counts", v.label(group.Name), group.Tokens, group.Results)
		if group.Errors > 0 {
			text += v.text("results.errors", group.Errors)
		}
		if group.Repairs > 0 {
			text += v.text("results.repairs", group.Repairs)
		}
		screen.add(contextPanelRow{text: text, token: terminal.TokenText,
			child: func() *contextScreen { return v.buildResultGroupScreen(group.Name) }})
	}
	if len(screen.rows) == 0 {
		screen.add(contextPanelRow{text: v.text("results.empty"), token: terminal.TokenMuted})
	}
	return screen
}

func (v *contextView) buildResultGroupScreen(toolName string) *contextScreen {
	screen := v.screen(v.text("title"), v.typedLabel(i18n.Key(agent.ContextCategoryToolResults)), v.label(toolName))
	for _, entry := range v.breakdown.Entries {
		if entry.Category == agent.ContextCategoryToolResults && entry.Tool == toolName {
			v.addEntryRow(screen, entry)
		}
	}
	if len(screen.rows) == 0 {
		screen.add(contextPanelRow{text: v.text("entries.live-empty"), token: terminal.TokenMuted})
	}
	return screen
}

func (v *contextView) buildCategoryScreen(category agent.ContextCategory) *contextScreen {
	screen := v.screen(v.text("title"), v.typedLabel(i18n.Key(category)))
	for _, entry := range v.breakdown.Entries {
		if entry.Category == category {
			v.addEntryRow(screen, entry)
		}
	}
	if len(screen.rows) == 0 {
		screen.add(contextPanelRow{text: v.text("entries.category-empty"), token: terminal.TokenMuted})
	}
	return screen
}

func (v *contextView) addEntryRow(screen *contextScreen, entry agent.ContextEntryCost) {
	screen.add(contextPanelRow{text: v.entryRowText(entry), token: terminal.TokenText,
		child: func() *contextScreen { return v.buildEntryDetailScreen(entry) }})
}

func (v *contextView) buildEntryDetailScreen(entry agent.ContextEntryCost) *contextScreen {
	last := v.label(entry.EntryID)
	if entry.Repair {
		last = v.text("flag.repair")
	}
	category := v.typedLabel(i18n.Key(entry.Category))
	screen := v.screen(v.text("title"), category, last)
	if entry.Repair {
		screen.add(contextPanelRow{text: v.text("entry.repair-detail"), token: terminal.TokenText})
		screen.add(contextPanelRow{text: v.text("tool.label", v.label(entry.Tool)), token: terminal.TokenText})
	} else {
		screen.add(contextPanelRow{text: v.text("entry.id", v.label(entry.EntryID)), token: terminal.TokenText})
		screen.add(contextPanelRow{text: v.text("entry.type", v.entryTypeTool(entry)), token: terminal.TokenText})
	}
	screen.add(contextPanelRow{text: v.text("entry.category", category, entry.Tokens), token: terminal.TokenText})
	flags := v.entryFlags(entry)
	if flags == "" {
		flags = v.text("flag.none")
	}
	screen.add(contextPanelRow{text: v.text("entry.flags", flags), token: terminal.TokenMuted})
	if entry.Anchor && entry.EntryID != "" {
		screen.add(contextPanelRow{text: v.text("entry.anchor", v.label(entry.EntryID)), token: terminal.TokenMuted})
	}
	if entry.Checkpoint && entry.EntryID != "" {
		screen.add(contextPanelRow{text: v.text("entry.checkpoint", v.label(entry.EntryID)), token: terminal.TokenMuted})
	}
	if entry.EntryID != "" {
		for _, record := range v.breakdown.Edits {
			if record.TargetID != entry.EntryID {
				continue
			}
			screen.add(contextPanelRow{text: v.text("edit.entry",
				v.label(record.EditID), v.label(record.TargetID), v.editOutcome(record), record.OriginalTokens, record.CurrentTokens), token: terminal.TokenMuted})
		}
	}
	return screen
}

func (v *contextView) buildHiddenScreen() *contextScreen {
	screen := v.screen(v.text("title"), v.text("hidden"))
	for _, reason := range agent.ContextHiddenReasonOrder {
		count := v.breakdown.HiddenCounts.Count(reason)
		screen.add(contextPanelRow{
			text: v.text("hidden.count", v.typedLabel(i18n.Key(reason)), count), token: terminal.TokenText,
			child: func() *contextScreen { return v.buildHiddenReasonScreen(reason) },
		})
	}
	return screen
}

func (v *contextView) buildHiddenReasonScreen(reason agent.ContextHiddenReason) *contextScreen {
	screen := v.screen(v.text("title"), v.text("hidden"), v.typedLabel(i18n.Key(reason)))
	var entries []agent.ContextHiddenEntry
	for _, entry := range v.breakdown.HiddenEntries {
		if entry.Reason == reason {
			entries = append(entries, entry)
		}
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].EntryID < entries[j].EntryID })
	for _, entry := range entries {
		screen.add(contextPanelRow{
			text:  fmt.Sprintf("%s  %s", v.label(entry.EntryID), v.label(entry.Kind)),
			token: terminal.TokenText,
		})
	}
	if len(entries) == 0 {
		screen.add(contextPanelRow{text: v.text("entries.empty"), token: terminal.TokenMuted})
	}
	return screen
}

func (v *contextView) buildEditsScreen() *contextScreen {
	screen := v.screen(v.text("title"), v.text("edits"))
	for _, record := range v.breakdown.Edits {
		outcome := v.editOutcome(record)
		if record.TargetUnavailable {
			screen.add(contextPanelRow{
				text:  v.text("edit.no-target", v.label(record.EditID), v.label(record.TargetID), outcome),
				token: terminal.TokenMuted,
			})
			continue
		}
		screen.add(contextPanelRow{
			text: v.text("edit.row",
				v.label(record.EditID), v.label(record.TargetID), outcome, record.OriginalTokens, record.CurrentTokens),
			token: terminal.TokenText,
		})
	}
	if len(screen.rows) == 0 {
		screen.add(contextPanelRow{text: v.text("edit.empty"), token: terminal.TokenMuted})
	}
	return screen
}

func (v *contextView) editOutcome(record agent.ContextEditRecord) string {
	switch {
	case !record.Latest:
		return v.text("edit.superseded")
	case record.Omitted:
		return v.text("edit.omitted")
	case record.Replaced:
		return v.text("edit.replaced")
	case record.Ignored:
		return v.text("edit.ignored")
	default:
		return v.text("edit.latest")
	}
}

func (v *contextView) buildAccountingScreen() *contextScreen {
	b := v.breakdown
	screen := v.screen(v.text("title"), v.text("accounting"))
	if b.HasUsage {
		if b.AnchorEntryID != "" {
			screen.add(contextPanelRow{text: v.text("accounting.anchor", v.label(b.AnchorEntryID)), token: terminal.TokenText})
		} else {
			screen.add(contextPanelRow{text: v.text("accounting.anchor-unrecorded"), token: terminal.TokenMuted})
		}
		screen.add(contextPanelRow{text: v.text("accounting.reported", b.UsageTokens), token: terminal.TokenText})
		screen.add(contextPanelRow{text: v.text("accounting.tail", b.TailTokens), token: terminal.TokenText})
	} else {
		screen.add(contextPanelRow{text: v.text("accounting.no-anchor"), token: terminal.TokenMuted})
	}
	screen.add(contextPanelRow{text: v.text("accounting.summary", b.Headline, b.CompositionTotal, signedInt(b.CompositionDelta)), token: terminal.TokenText})
	return screen
}

func (v *contextView) headlineLabel() string {
	b := v.breakdown
	if !b.HasWindow {
		return v.text("headline.no-window", b.Headline)
	}
	usedPercent := 100 * float64(b.Headline) / float64(b.Window)
	freePercent := 100 * float64(b.Free) / float64(b.Window)
	text := v.text("headline.window", b.Headline, b.Window,
		formatFooterFixedOneDecimal(usedPercent, "%"), b.Free, formatFooterFixedOneDecimal(freePercent, "%"))
	if b.FreeExceeded {
		text += v.text("headline.exceeded")
	}
	return text
}

func (v *contextView) autoLabel() string {
	b := v.breakdown
	if !b.AutoCompact {
		return v.text("auto.off")
	}
	if !b.HasThreshold {
		return v.text("auto.no-window", b.Reserve)
	}
	return v.text("auto.on", b.Reserve, b.Threshold, b.Room)
}

// basisLabel distinguishes provider-reported usage from the local estimate
// without presenting one as the other.
func (v *contextView) basisLabel() string {
	if v.breakdown.HasUsage {
		return v.text("basis.reported", v.breakdown.UsageTokens, v.breakdown.TailTokens)
	}
	return v.text("basis.estimated")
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
func (s *contextScreen) categoryColumns(width int) contextCategoryColumns {
	category := contextText(s.chinese, "column.category")
	tokens := contextText(s.chinese, "column.tokens")
	share := contextText(s.chinese, "column.share")
	columns := contextCategoryColumns{
		labelWidth: terminal.CellWidth(category),
		tokenWidth: terminal.CellWidth(tokens),
		shareWidth: terminal.CellWidth(share),
	}
	found := false
	for _, row := range s.rows {
		if row.category == nil {
			continue
		}
		found = true
		columns.labelWidth = max(columns.labelWidth, terminal.CellWidth(row.category.label))
		columns.tokenWidth = max(columns.tokenWidth, len(strconv.Itoa(row.category.tokens)))
		columns.shareWidth = max(columns.shareWidth, len(row.category.share))
	}
	if !found {
		return contextCategoryColumns{}
	}
	columns.header = columns.align(category, tokens, share)
	// Keep one cell spare against terminal autowrap and two cells for the
	// selection arrow gutter shared by table header and category rows.
	columns.fits = terminal.CellWidth(columns.header) <= width-3
	return columns
}

func (c contextCategoryColumns) align(label, tokens, share string) string {
	return label + strings.Repeat(" ", c.labelWidth-terminal.CellWidth(label)) + "  " +
		strings.Repeat(" ", c.tokenWidth-terminal.CellWidth(tokens)) + tokens + "  " +
		strings.Repeat(" ", c.shareWidth-terminal.CellWidth(share)) + share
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
	columns := s.categoryColumns(width)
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
			category := row.category
			text := columns.align(category.label, strconv.Itoa(category.tokens), category.share)
			lines = append(lines, contextDisplayLine{text: text, token: row.token, bold: row.bold, row: i, first: true})
		case row.category != nil:
			first := true
			appendPart := func(part string) {
				for _, text := range wrapContextText(part, width-1-gutter) {
					lines = append(lines, contextDisplayLine{text: text, token: row.token, bold: row.bold, row: i, first: first})
					first = false
				}
			}
			appendPart(row.category.label)
			values := contextText(s.chinese, "tokens", row.category.tokens)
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
	title := v.text("title")
	if model := terminal.SanitizeStatusRow(v.breakdown.Model); model != "" {
		title += " · " + model
	}
	if provider := terminal.SanitizeStatusRow(v.breakdown.Provider); provider != "" {
		title += " · " + provider
	}
	if v.breakdown.HasWindow {
		title += v.text("title.window", v.breakdown.Window)
	} else {
		title += v.text("title.unknown-window")
	}
	return title
}

func (v *contextView) headerText(screen *contextScreen, width int) string {
	title := v.text("title")
	if len(v.stack) == 0 {
		return terminal.FitHint(width, v.title(), title)
	}
	segments := make([]string, len(screen.path))
	for i, segment := range screen.path {
		segments[i] = terminal.SanitizeStatusRow(segment)
	}
	full := strings.Join(segments, " › ")
	last := segments[len(segments)-1]
	return terminal.FitHint(width, full, title+" › "+last, last, title)
}

func (v *contextView) hintText(width int) string {
	if len(v.stack) == 0 {
		return terminal.FitHint(width, v.text("hint.root"), v.text("hint.root.short"), v.text("hint.close"))
	}
	return terminal.FitHint(width, v.text("hint.child"), v.text("hint.child.short"), v.text("hint.back-close"), v.text("hint.close"))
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
