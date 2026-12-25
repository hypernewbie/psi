package agent

import (
	"bytes"
	"encoding/json"
	"sort"
	"strconv"
	"strings"

	"github.com/hypernewbie/psi/internal/session"
)

// ContextCategory names one top-level composition bucket. Categories never
// overlap: the composition total is the sum of the ten categories.
type ContextCategory string

const (
	ContextCategorySystemPrompt      ContextCategory = "System prompt"
	ContextCategoryToolDefinitions   ContextCategory = "Tool definitions"
	ContextCategoryUserMessages      ContextCategory = "User messages"
	ContextCategoryAssistantText     ContextCategory = "Assistant text"
	ContextCategoryAssistantThinking ContextCategory = "Assistant thinking"
	ContextCategoryToolArguments     ContextCategory = "Tool-call arguments"
	ContextCategoryToolResults       ContextCategory = "Tool results"
	ContextCategoryImages            ContextCategory = "Images"
	ContextCategoryCompactionSummary ContextCategory = "Compaction summary"
	ContextCategoryOtherConverted    ContextCategory = "Other converted entries"
)

// ContextCategoryOrder is the stable display order for composition rows.
var ContextCategoryOrder = []ContextCategory{
	ContextCategorySystemPrompt,
	ContextCategoryToolDefinitions,
	ContextCategoryUserMessages,
	ContextCategoryAssistantText,
	ContextCategoryAssistantThinking,
	ContextCategoryToolArguments,
	ContextCategoryToolResults,
	ContextCategoryImages,
	ContextCategoryCompactionSummary,
	ContextCategoryOtherConverted,
}

// ContextCategoryCost is one composition row.
type ContextCategoryCost struct {
	Category ContextCategory
	Tokens   int
}

// ContextToolCost is one tool definition's allocated estimate. MCP tools are
// those whose name starts with mcp__; server names are never guessed. EntryID
// is the last declaration entry ID when the tool set is recorded.
type ContextToolCost struct {
	Name       string
	MCP        bool
	Tokens     int
	EntryID    string
	Checkpoint bool
}

// ContextToolResultGroup summarizes tool results by tool name. Repairs are
// synthetic error results added by the request transform.
type ContextToolResultGroup struct {
	Name    string
	MCP     bool
	Results int
	Errors  int
	Repairs int
	Tokens  int
}

// ContextToolSource labels where the effective tool definitions came from.
type ContextToolSource string

const (
	ContextToolSourceRecorded ContextToolSource = "recorded declarations"
	ContextToolSourceBaseline ContextToolSource = "current configuration baseline"
)

// ContextPromptSection is one allocated system-prompt part: the legacy base
// or a named section. Tokens are the part's share of the System prompt total.
// EntryID is the last writer's session entry ID when the projection records
// one. Fallback marks parts taken from the current configuration baseline.
type ContextPromptSection struct {
	Name       string
	Tokens     int
	Checkpoint bool
	Fallback   bool
	EntryID    string
}

// ContextHiddenReason classifies one excluded session entry. Every excluded
// entry is assigned to exactly one reason in this priority order.
type ContextHiddenReason string

const (
	ContextHiddenInactive         ContextHiddenReason = "inactive"
	ContextHiddenCompacted        ContextHiddenReason = "compacted"
	ContextHiddenOmittedByEdit    ContextHiddenReason = "omitted by edit"
	ContextHiddenExcludedShell    ContextHiddenReason = "excluded !!"
	ContextHiddenDroppedAssistant ContextHiddenReason = "dropped assistant"
	ContextHiddenState            ContextHiddenReason = "state/other"
)

// ContextHiddenReasonOrder is the stable display order for hidden reasons.
var ContextHiddenReasonOrder = []ContextHiddenReason{
	ContextHiddenInactive,
	ContextHiddenCompacted,
	ContextHiddenOmittedByEdit,
	ContextHiddenExcludedShell,
	ContextHiddenDroppedAssistant,
	ContextHiddenState,
}

// ContextHiddenEntry is one excluded entry ID and its reason. Kind is a short
// label such as "state" or "superseded declaration"; it carries no payload.
type ContextHiddenEntry struct {
	EntryID string
	Reason  ContextHiddenReason
	Kind    string
}

// ContextHiddenCounts aggregates hidden entries by reason.
type ContextHiddenCounts struct {
	Total            int
	Inactive         int
	Compacted        int
	OmittedByEdit    int
	ExcludedShell    int
	DroppedAssistant int
	StateOther       int
}

func (c *ContextHiddenCounts) add(reason ContextHiddenReason) {
	c.Total++
	switch reason {
	case ContextHiddenInactive:
		c.Inactive++
	case ContextHiddenCompacted:
		c.Compacted++
	case ContextHiddenOmittedByEdit:
		c.OmittedByEdit++
	case ContextHiddenExcludedShell:
		c.ExcludedShell++
	case ContextHiddenDroppedAssistant:
		c.DroppedAssistant++
	default:
		c.StateOther++
	}
}

// Count returns the hidden entry count for one reason.
func (c ContextHiddenCounts) Count(reason ContextHiddenReason) int {
	switch reason {
	case ContextHiddenInactive:
		return c.Inactive
	case ContextHiddenCompacted:
		return c.Compacted
	case ContextHiddenOmittedByEdit:
		return c.OmittedByEdit
	case ContextHiddenExcludedShell:
		return c.ExcludedShell
	case ContextHiddenDroppedAssistant:
		return c.DroppedAssistant
	default:
		return c.StateOther
	}
}

// ContextEditRecord is one projected context_edit entry. Only the latest edit
// for a target is outcome-bearing; earlier records are superseded. Ignored
// replacements never count as replacements. An unavailable target has no
// token comparison because it is outside the projection.
type ContextEditRecord struct {
	EditID            string
	TargetID          string
	TargetUnavailable bool
	Latest            bool
	Omitted           bool
	Replaced          bool
	Ignored           bool
	OriginalTokens    int
	CurrentTokens     int
}

// ContextEntryCost is one live entry's combined cost within one category.
// Repairs are synthetic and carry no entry ID. No payload text is kept.
type ContextEntryCost struct {
	EntryID    string
	Type       string
	Tool       string
	Category   ContextCategory
	Tokens     int
	Edited     bool
	Checkpoint bool
	Error      bool
	Repair     bool
	Anchor     bool
}

// ContextBreakdownResult is a read-only summary of one captured context
// snapshot. It holds numbers and labels only: no store, configuration,
// messages, schemas, or callbacks are retained.
type ContextBreakdownResult struct {
	Provider string
	Model    string
	Window   int

	// Headline matches the footer and compaction total for the same inputs.
	Headline    int
	HasUsage    bool
	UsageTokens int
	TailTokens  int
	// CompositionTotal is the estimated composition sum. It is never scaled
	// to the provider headline; CompositionDelta is the signed difference.
	CompositionTotal int
	CompositionDelta int
	Incomplete       bool

	// Native auto-compaction boundary, following ShouldCompact.
	AutoCompact       bool
	Reserve           int
	Threshold         int
	HasThreshold      bool
	ThresholdExceeded bool
	Free              int
	HasWindow         bool
	FreeExceeded      bool
	Room              int
	HasRoom           bool

	Categories     []ContextCategoryCost
	PromptSections []ContextPromptSection

	ToolSource             ContextToolSource
	ToolDefinitions        int
	ToolDefinitionsBuiltIn int
	ToolDefinitionsMCP     int
	ToolDefinitionOverhead int
	Tools                  []ContextToolCost

	ToolResults        int
	ToolResultsBuiltIn int
	ToolResultsMCP     int
	ToolResultGroups   []ContextToolResultGroup

	Entries                 []ContextEntryCost
	HiddenEntries           []ContextHiddenEntry
	HiddenCounts            ContextHiddenCounts
	Edits                   []ContextEditRecord
	EditRecords             int
	EditTargets             int
	OmittedByEdit           int
	OmittedByEditTokens     int
	ReplacedByEdit          int
	ReplacedOriginalTokens  int
	ReplacedCurrentTokens   int
	IgnoredEdits            int
	CompactionID            string
	CompactionTokensBefore  float64
	CompactionSummaryTokens int
	RepairCount             int
	AnchorEntryID           string
}

// CategoryTokens returns the token estimate for one composition category.
func (b ContextBreakdownResult) CategoryTokens(category ContextCategory) int {
	for _, item := range b.Categories {
		if item.Category == category {
			return item.Tokens
		}
	}
	return 0
}

// isMCPToolName reports whether a tool declaration or result belongs to MCP.
// Only the mcp__ prefix denotes MCP; server names are never guessed.
func isMCPToolName(name string) bool {
	return strings.HasPrefix(name, "mcp__")
}

// contextSource is one converted answer before the request transform, paired
// with its original projection entry and projected role by occurrence.
type contextSource struct {
	entryID      string
	entryKind    string
	originalRole string
	message      session.AgentMessage
}

// contextEntryType labels an entry for detail rows ("type/tool").
func contextEntryType(entryKind, originalRole string) string {
	switch entryKind {
	case "message", "":
		if originalRole == "system" {
			return "declaration"
		}
		if originalRole == "" {
			return "message"
		}
		return originalRole
	case "custom_message":
		return "custom message"
	case "branch_summary":
		return "branch summary"
	case "compaction":
		return "compaction"
	default:
		return entryKind
	}
}

// ContextBreakdown measures one read-only snapshot against a configuration
// captured by the caller. cfg is taken by value and only read.
func ContextBreakdown(snap *session.ContextSnapshot, cfg Config) ContextBreakdownResult {
	result := ContextBreakdownResult{
		Provider: cfg.Model.Provider,
		Model:    cfg.Model.ID,
		Window:   cfg.Model.ContextWindow,
		Reserve:  max(0, cfg.ReserveTokens),
	}
	var proj *session.Projection
	if snap != nil {
		proj = snap.Projection
	}
	core := measureContext(proj, cfg, true)
	result.CompositionTotal = core.total
	result.Incomplete = core.incomplete

	headline := core.total
	anchored := false
	if snap != nil && snap.HasUsage {
		if proj == nil || snap.UsageEntryID == "" {
			headline = snap.UsageTokens
			anchored = true
		} else if anchor := anchorIndex(proj, snap.UsageEntryID); anchor >= 0 {
			headline = snap.UsageTokens + anchorTailTokens(proj, anchor)
			anchored = true
		}
	}
	result.Headline = headline
	result.HasUsage = anchored
	if anchored {
		result.UsageTokens = snap.UsageTokens
		result.TailTokens = max(0, headline-snap.UsageTokens)
	}
	result.CompositionDelta = result.CompositionTotal - result.Headline

	editRecords, editOutcomes, edits := analyzeContextEdits(proj)
	replacedTargets := map[string]bool{}
	omittedTargets := map[string]bool{}
	for target, outcome := range editOutcomes {
		switch outcome {
		case editOutcomeReplaced:
			replacedTargets[target] = true
		case editOutcomeOmitted:
			omittedTargets[target] = true
		}
	}
	anchorID := ""
	if anchored {
		anchorID = snap.UsageEntryID
		result.AnchorEntryID = anchorID
	}
	state := newCompositionState(replacedTargets, anchorID)
	categories := map[ContextCategory]int{
		ContextCategorySystemPrompt:    core.promptTokens,
		ContextCategoryToolDefinitions: core.tools.tokens,
	}
	result.ToolResultGroups = composeMessageCategories(proj, categories, state)
	result.PromptSections = measurePromptSections(proj, core.replayed, cfg)
	for _, section := range result.PromptSections {
		if section.EntryID == "" {
			continue
		}
		entryType := "declaration"
		if section.Checkpoint {
			entryType = "compaction"
		}
		state.add(section.EntryID, entryType, "", ContextCategorySystemPrompt, section.Tokens, section.Checkpoint, false)
	}
	result.Categories = make([]ContextCategoryCost, 0, len(ContextCategoryOrder))
	for _, category := range ContextCategoryOrder {
		result.Categories = append(result.Categories, ContextCategoryCost{Category: category, Tokens: categories[category]})
	}

	result.ToolSource = ContextToolSourceBaseline
	if core.tools.recorded {
		result.ToolSource = ContextToolSourceRecorded
	}
	result.ToolDefinitions = core.tools.tokens
	result.ToolDefinitionOverhead = core.tools.overhead
	result.Tools = core.tools.items
	for _, tool := range result.Tools {
		if tool.MCP {
			result.ToolDefinitionsMCP += tool.Tokens
		} else {
			result.ToolDefinitionsBuiltIn += tool.Tokens
		}
		if tool.EntryID != "" {
			entryType := "declaration"
			if tool.Checkpoint {
				entryType = "compaction"
			}
			state.add(tool.EntryID, entryType, "", ContextCategoryToolDefinitions, tool.Tokens, tool.Checkpoint, false)
		}
	}

	result.ToolResults = categories[ContextCategoryToolResults]
	for _, group := range result.ToolResultGroups {
		if group.MCP {
			result.ToolResultsMCP += group.Tokens
		} else {
			result.ToolResultsBuiltIn += group.Tokens
		}
	}
	result.RepairCount = state.repairs
	result.CompactionSummaryTokens = categories[ContextCategoryCompactionSummary]
	if proj != nil {
		for _, entry := range proj.Entries {
			if entry == nil || entry.Kind != "compaction" {
				continue
			}
			result.CompactionID = entry.ID()
			if entry.Compaction != nil {
				result.CompactionTokensBefore = entry.Compaction.TokensBefore
			}
			break
		}
	}

	result.Edits = editRecords
	result.EditRecords = len(editRecords)
	result.EditTargets = edits.targets
	result.OmittedByEdit = edits.omitted
	result.OmittedByEditTokens = edits.omittedTokens
	result.ReplacedByEdit = edits.replaced
	result.ReplacedOriginalTokens = edits.replacedOriginal
	result.ReplacedCurrentTokens = edits.replacedCurrent
	result.IgnoredEdits = edits.ignored
	effectiveWriters := effectiveDeclarationWriters(proj)
	result.HiddenEntries, result.HiddenCounts = classifyHiddenEntries(snap, proj, omittedTargets, effectiveWriters)
	result.Entries = state.sortedEntries()

	if result.Window > 0 {
		result.HasWindow = true
		result.Free = max(0, result.Window-result.Headline)
		result.FreeExceeded = result.Headline > result.Window
	}
	if cfg.AutoCompact {
		result.AutoCompact = true
		if result.Window > 0 {
			result.Threshold = result.Window - result.Reserve
			result.HasThreshold = true
			result.ThresholdExceeded = ShouldCompact(result.Headline, result.Window, cfg.ReserveTokens, true)
			result.Room = max(0, result.Threshold-result.Headline)
			result.HasRoom = true
		}
	}
	return result
}

// contextSources pairs projection entries with their projected messages and
// converts each message in order. Each occurrence keeps its entry ID and
// projected role; identical payloads remain separate sources.
func contextSources(proj *session.Projection) []contextSource {
	var sources []contextSource
	add := func(entryID, entryKind, originalRole string, original session.AgentMessage) {
		for _, converted := range session.ConvertToLLM([]session.AgentMessage{original}) {
			sources = append(sources, contextSource{entryID: entryID, entryKind: entryKind, originalRole: originalRole, message: converted})
		}
	}
	if len(proj.Entries) == len(proj.Messages) && len(proj.Entries) > 0 {
		for i, entry := range proj.Entries {
			entryID, entryKind := "", ""
			if entry != nil {
				entryID, entryKind = entry.ID(), entry.Kind
			}
			for _, original := range proj.Messages[i] {
				add(entryID, entryKind, original.Role, original)
			}
		}
		return sources
	}
	for _, original := range proj.Flat {
		add("", "", original.Role, original)
	}
	return sources
}

// sourceSurvives mirrors TransformMessagesForAPI: system messages stay for
// replay but never enter the message composition, and failed or aborted
// assistants are dropped before attribution.
func sourceSurvives(message session.AgentMessage) bool {
	switch message.Role {
	case "system":
		return false
	case "assistant":
		return message.Assistant != nil && message.Assistant.StopReason != "error" && message.Assistant.StopReason != "aborted"
	default:
		return true
	}
}

func sameSourceMessage(a, b session.AgentMessage) bool {
	if a.Role != b.Role {
		return false
	}
	switch a.Role {
	case "user":
		return a.User == b.User
	case "assistant":
		return a.Assistant == b.Assistant
	case "toolResult":
		return a.ToolResult == b.ToolResult
	}
	return false
}

// compositionState accumulates live per-entry category costs and repair
// counts while composing transformed messages. It holds no message bodies.
type compositionState struct {
	entries  map[entryCostKey]*ContextEntryCost
	replaced map[string]bool
	anchorID string
	repairs  int
}

type entryCostKey struct {
	entryID  string
	category ContextCategory
	tool     string
	repair   bool
}

func newCompositionState(replaced map[string]bool, anchorID string) *compositionState {
	return &compositionState{entries: map[entryCostKey]*ContextEntryCost{}, replaced: replaced, anchorID: anchorID}
}

func (s *compositionState) add(entryID, entryType, tool string, category ContextCategory, tokens int, checkpoint, errorFlag bool) {
	if s == nil || entryID == "" {
		return
	}
	key := entryCostKey{entryID: entryID, category: category, tool: tool}
	item, ok := s.entries[key]
	if !ok {
		item = &ContextEntryCost{EntryID: entryID, Type: entryType, Tool: tool, Category: category}
		s.entries[key] = item
	}
	item.Tokens += tokens
	if checkpoint {
		item.Checkpoint = true
	}
	if errorFlag {
		item.Error = true
	}
	if s.replaced[entryID] {
		item.Edited = true
	}
	if entryID == s.anchorID {
		item.Anchor = true
	}
}

func (s *compositionState) addRepair(tool string, tokens int) {
	if s == nil {
		return
	}
	key := entryCostKey{category: ContextCategoryToolResults, tool: tool, repair: true}
	item, ok := s.entries[key]
	if !ok {
		item = &ContextEntryCost{Type: "toolResult", Tool: tool, Category: ContextCategoryToolResults, Repair: true, Error: true}
		s.entries[key] = item
	}
	item.Tokens += tokens
}

func (s *compositionState) sortedEntries() []ContextEntryCost {
	out := make([]ContextEntryCost, 0, len(s.entries))
	for _, item := range s.entries {
		if item.Tokens == 0 && !item.Repair && item.Category != ContextCategoryToolResults {
			continue
		}
		out = append(out, *item)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Tokens != out[j].Tokens {
			return out[i].Tokens > out[j].Tokens
		}
		if out[i].EntryID != out[j].EntryID {
			return out[i].EntryID < out[j].EntryID
		}
		if out[i].Category != out[j].Category {
			return out[i].Category < out[j].Category
		}
		return out[i].Tool < out[j].Tool
	})
	return out
}

// composeMessageCategories converts every source in order, transforms the
// concatenation once, and attributes each transformed message back to its
// source occurrence. A result that does not match the next surviving source's
// result pointer is a synthetic repair and never advances the source cursor.
func composeMessageCategories(proj *session.Projection, categories map[ContextCategory]int, state *compositionState) []ContextToolResultGroup {
	if proj == nil {
		return nil
	}
	sources := contextSources(proj)
	converted := make([]session.AgentMessage, 0, len(sources))
	for _, source := range sources {
		converted = append(converted, source.message)
	}
	transformed := session.TransformMessagesForAPI(converted)

	survivors := make([]contextSource, 0, len(sources))
	for _, source := range sources {
		if sourceSurvives(source.message) {
			survivors = append(survivors, source)
		}
	}

	groups := map[string]*ContextToolResultGroup{}
	cursor := 0
	for _, message := range transformed {
		if message.Role == "system" {
			continue
		}
		if message.Role == "toolResult" {
			if cursor < len(survivors) && survivors[cursor].message.Role == "toolResult" &&
				survivors[cursor].message.ToolResult == message.ToolResult {
				creditResult(message, &survivors[cursor], categories, groups, state)
				cursor++
			} else {
				creditRepair(message, categories, groups, state)
			}
			continue
		}
		matched := -1
		if cursor < len(survivors) && sameSourceMessage(survivors[cursor].message, message) {
			matched = cursor
		} else {
			for j := cursor; j < len(survivors); j++ {
				if sameSourceMessage(survivors[j].message, message) {
					matched = j
					break
				}
			}
		}
		if matched >= 0 {
			creditMessage(message, &survivors[matched], categories, state)
			cursor = matched + 1
		} else {
			creditMessage(message, &contextSource{}, categories, state)
		}
	}
	return sortedResultGroups(groups)
}

func creditMessage(message session.AgentMessage, source *contextSource, categories map[ContextCategory]int, state *compositionState) {
	parts := messagePartsFor(message)
	entryType := contextEntryType(source.entryKind, source.originalRole)
	checkpoint := source.entryKind == "compaction"
	switch message.Role {
	case "user":
		category := ContextCategoryOtherConverted
		switch source.originalRole {
		case "compactionSummary":
			category = ContextCategoryCompactionSummary
		case "user":
			category = ContextCategoryUserMessages
		}
		categories[category] += parts.userText
		state.add(source.entryID, entryType, "", category, parts.userText, checkpoint, false)
		categories[ContextCategoryImages] += parts.images
		if parts.images > 0 {
			state.add(source.entryID, entryType, "", ContextCategoryImages, parts.images, checkpoint, false)
		}
	case "assistant":
		categories[ContextCategoryAssistantText] += parts.assistantText
		state.add(source.entryID, entryType, "", ContextCategoryAssistantText, parts.assistantText, false, false)
		categories[ContextCategoryAssistantThinking] += parts.assistantThinking
		state.add(source.entryID, entryType, "", ContextCategoryAssistantThinking, parts.assistantThinking, false, false)
		categories[ContextCategoryToolArguments] += parts.toolArguments
		state.add(source.entryID, entryType, "", ContextCategoryToolArguments, parts.toolArguments, false, false)
	}
}

func creditResult(message session.AgentMessage, source *contextSource, categories map[ContextCategory]int, groups map[string]*ContextToolResultGroup, state *compositionState) {
	parts := messagePartsFor(message)
	categories[ContextCategoryToolResults] += parts.toolResultText
	categories[ContextCategoryImages] += parts.images
	if message.ToolResult == nil {
		return
	}
	toolName := message.ToolResult.ToolName
	group := resultGroup(groups, toolName)
	group.Results++
	if message.ToolResult.IsError {
		group.Errors++
	}
	group.Tokens += parts.toolResultText
	entryType := contextEntryType(source.entryKind, source.originalRole)
	checkpoint := source.entryKind == "compaction"
	state.add(source.entryID, entryType, toolName, ContextCategoryToolResults, parts.toolResultText, checkpoint, message.ToolResult.IsError)
	if parts.images > 0 {
		state.add(source.entryID, entryType, toolName, ContextCategoryImages, parts.images, checkpoint, message.ToolResult.IsError)
	}
}

// creditRepair counts a synthetic "No result provided" result as an error
// result with no invented entry ID.
func creditRepair(message session.AgentMessage, categories map[ContextCategory]int, groups map[string]*ContextToolResultGroup, state *compositionState) {
	parts := messagePartsFor(message)
	categories[ContextCategoryToolResults] += parts.toolResultText
	categories[ContextCategoryImages] += parts.images
	if state != nil {
		state.repairs++
	}
	if message.ToolResult == nil {
		return
	}
	group := resultGroup(groups, message.ToolResult.ToolName)
	group.Results++
	group.Errors++
	group.Repairs++
	group.Tokens += parts.toolResultText
	state.addRepair(message.ToolResult.ToolName, parts.toolResultText)
}

func resultGroup(groups map[string]*ContextToolResultGroup, name string) *ContextToolResultGroup {
	group, ok := groups[name]
	if !ok {
		group = &ContextToolResultGroup{Name: name, MCP: isMCPToolName(name)}
		groups[name] = group
	}
	return group
}

func sortedResultGroups(groups map[string]*ContextToolResultGroup) []ContextToolResultGroup {
	out := make([]ContextToolResultGroup, 0, len(groups))
	for _, group := range groups {
		out = append(out, *group)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Tokens != out[j].Tokens {
			return out[i].Tokens > out[j].Tokens
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// promptPart is one rendered system-prompt part before byte allocation.
type promptPart struct {
	name       string
	text       string
	checkpoint bool
	fallback   bool
	entryID    string
}

type systemOccurrence struct {
	message    *session.SystemMessage
	checkpoint bool
	entryID    string
}

// projectedSystemOccurrences lists projected system messages in order with
// their source entry ID and checkpoint origin.
func projectedSystemOccurrences(proj *session.Projection) []systemOccurrence {
	if proj == nil {
		return nil
	}
	var occurrences []systemOccurrence
	if len(proj.Entries) == len(proj.Messages) && len(proj.Entries) > 0 {
		for i, messages := range proj.Messages {
			entryID := ""
			checkpoint := false
			if proj.Entries[i] != nil {
				entryID = proj.Entries[i].ID()
				checkpoint = proj.Entries[i].Kind == "compaction"
			}
			for _, message := range messages {
				if message.Role == "system" && message.System != nil {
					occurrences = append(occurrences, systemOccurrence{message: message.System, checkpoint: checkpoint, entryID: entryID})
				}
			}
		}
		return occurrences
	}
	for _, message := range proj.Flat {
		if message.Role == "system" && message.System != nil {
			occurrences = append(occurrences, systemOccurrence{message: message.System})
		}
	}
	return occurrences
}

// systemContentText mirrors ReplaySystem's legacy plain-text fold: text
// blocks join with a newline, and an empty result contributes no base.
func systemContentText(message *session.SystemMessage) string {
	blocks, err := session.UserBlocks(message.Content)
	if err != nil {
		return ""
	}
	var text []string
	for _, block := range blocks {
		if block.Text != nil {
			text = append(text, block.Text.Text)
		}
	}
	return strings.Join(text, "\n")
}

// recordedPromptParts replays projected system messages in order using the
// same folding rules as session.ReplaySystem, while keeping each legacy base
// contribution and each section's last writer. A compaction checkpoint writer
// is marked as such; tombstones delete the section and its writer; same-value
// replacements still move the writer to the later declaration.
func recordedPromptParts(proj *session.Projection) []promptPart {
	occurrences := projectedSystemOccurrences(proj)

	var parts []promptPart
	sections := map[string]string{}
	writers := map[string]systemOccurrence{}
	for _, item := range occurrences {
		s := item.message
		if text := systemContentText(s); text != "" {
			parts = append(parts, promptPart{name: "base", text: text, checkpoint: item.checkpoint, entryID: item.entryID})
		}
		for name, value := range s.Sections {
			if value == nil {
				delete(sections, name)
				delete(writers, name)
				continue
			}
			sections[name] = *value
			writers[name] = item
		}
	}

	if len(parts) > 1 {
		for i := range parts {
			parts[i].name = "base " + strconv.Itoa(i+1)
		}
	}
	for _, name := range session.OrderedSectionNames(sections) {
		if sections[name] == "" {
			continue
		}
		writer := writers[name]
		parts = append(parts, promptPart{name: name, text: sections[name], checkpoint: writer.checkpoint, entryID: writer.entryID})
	}
	return parts
}

// measurePromptSections attributes the system-prompt total to replay-order
// parts. Recorded content uses floor(bytes/3) cumulative totals; the current
// configuration fallback uses ceil(bytes/3). A fallback shows as one base
// part unless its sections reproduce cfg.System exactly.
func measurePromptSections(proj *session.Projection, replayed session.EffectiveSystem, cfg Config) []ContextPromptSection {
	if replayed.Content != "" {
		parts := recordedPromptParts(proj)
		if joinPromptParts(parts) != replayed.Content {
			return []ContextPromptSection{{Name: "base", Tokens: len(replayed.Content) / 3}}
		}
		return allocatePromptParts(parts, false)
	}
	if cfg.System == "" {
		return nil
	}
	var parts []promptPart
	var bodies []string
	for _, section := range cfg.Sections {
		body := strings.TrimSpace(section.Body)
		if body == "" {
			continue
		}
		parts = append(parts, promptPart{name: section.Name, text: body, fallback: true})
		bodies = append(bodies, body)
	}
	if len(parts) == 0 || strings.Join(bodies, "\n\n") != cfg.System {
		parts = []promptPart{{name: "base", text: cfg.System, fallback: true}}
	}
	return allocatePromptParts(parts, true)
}

func joinPromptParts(parts []promptPart) string {
	texts := make([]string, len(parts))
	for i, part := range parts {
		texts[i] = part.text
	}
	return strings.Join(texts, "\n\n")
}

// allocatePromptParts allocates prompt bytes in order. The "\n\n" separator
// belongs to the following part, and each part's tokens are the difference of
// successive rounded cumulative totals.
func allocatePromptParts(parts []promptPart, ceiling bool) []ContextPromptSection {
	out := make([]ContextPromptSection, 0, len(parts))
	cumulative := 0
	previous := 0
	for i, part := range parts {
		bytes := len(part.text)
		if i > 0 {
			bytes += 2 // "\n\n" separator on the following part
		}
		cumulative += bytes
		current := cumulative / 3
		if ceiling {
			current = (cumulative + 2) / 3
		}
		tokens := current - previous
		previous = current
		out = append(out, ContextPromptSection{Name: part.name, Tokens: tokens, Checkpoint: part.checkpoint, Fallback: part.fallback, EntryID: part.entryID})
	}
	return out
}

type editOutcome uint8

const (
	editOutcomeNone editOutcome = iota
	editOutcomeOmitted
	editOutcomeReplaced
	editOutcomeIgnored
)

type editTotals struct {
	targets          int
	omitted          int
	omittedTokens    int
	replaced         int
	replacedOriginal int
	replacedCurrent  int
	ignored          int
}

// standaloneTokens estimates one entry's own converted messages without the
// API transform, so synthetic repairs never enter an edit comparison.
func standaloneTokens(messages []session.AgentMessage) int {
	total := 0
	for _, message := range session.ConvertToLLM(messages) {
		if message.Role != "system" {
			total += messageTokens(message)
		}
	}
	return total
}

// messageContentJSON returns only the editable content of one message for
// comparison; message metadata and payload pointers are irrelevant.
func messageContentJSON(message session.AgentMessage) ([]byte, bool) {
	switch message.Role {
	case "user":
		if message.User == nil {
			return nil, false
		}
		data, err := json.Marshal(message.User.Content)
		return data, err == nil
	case "custom":
		if message.Custom == nil {
			return nil, false
		}
		data, err := json.Marshal(message.Custom.Content)
		return data, err == nil
	case "assistant":
		if message.Assistant == nil {
			return nil, false
		}
		data, err := json.Marshal(message.Assistant.Content)
		return data, err == nil
	case "toolResult":
		if message.ToolResult == nil {
			return nil, false
		}
		data, err := json.Marshal(message.ToolResult.Content)
		return data, err == nil
	}
	return nil, false
}

func sameContribution(a, b []session.AgentMessage) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Role != b[i].Role {
			return false
		}
		left, okLeft := messageContentJSON(a[i])
		right, okRight := messageContentJSON(b[i])
		if !okLeft || !okRight || !bytes.Equal(left, right) {
			return false
		}
	}
	return true
}

// analyzeContextEdits uses the latest projected edit per target and compares
// EntryToContextMessages against projected contributions. Ignored replacement
// payloads stay ordinary live contributions and never count as replacements.
func analyzeContextEdits(proj *session.Projection) ([]ContextEditRecord, map[string]editOutcome, editTotals) {
	records := []ContextEditRecord{}
	outcomes := map[string]editOutcome{}
	var totals editTotals
	if proj == nil {
		return records, outcomes, totals
	}
	indexes := map[string]int{}
	for i, entry := range proj.Entries {
		if entry != nil {
			indexes[entry.ID()] = i
		}
	}
	latest := map[string]*session.Entry{}
	var editEntries []*session.Entry
	for _, entry := range proj.Entries {
		if entry != nil && entry.Kind == "context_edit" && entry.ContextEdit != nil {
			editEntries = append(editEntries, entry)
			latest[entry.ContextEdit.TargetID] = entry
		}
	}
	// Count distinct targets mentioned by the surviving edit records, even
	// when compaction removed a target. Only projected targets have outcomes.
	totals.targets = len(latest)
	originalTokens := map[string]int{}
	currentTokens := map[string]int{}
	targetCost := func(target string) (int, int) {
		if original, ok := originalTokens[target]; ok {
			return original, currentTokens[target]
		}
		idx, ok := indexes[target]
		if !ok {
			originalTokens[target], currentTokens[target] = 0, 0
			return 0, 0
		}
		original := standaloneTokens(session.EntryToContextMessages(proj.Entries[idx]))
		current := 0
		if idx < len(proj.Messages) {
			current = standaloneTokens(proj.Messages[idx])
		}
		originalTokens[target], currentTokens[target] = original, current
		return original, current
	}
	for target, editEntry := range latest {
		idx, ok := indexes[target]
		if !ok {
			continue
		}
		original, current := targetCost(target)
		intrinsic := session.EntryToContextMessages(proj.Entries[idx])
		projected := []session.AgentMessage(nil)
		if idx < len(proj.Messages) {
			projected = proj.Messages[idx]
		}
		raw := editEntry.ContextEdit.Replacement
		outcome := editOutcomeReplaced
		switch {
		case len(raw) == 0 || string(raw) == "null":
			outcome = editOutcomeOmitted
		case sameContribution(intrinsic, projected):
			outcome = editOutcomeIgnored
		}
		outcomes[target] = outcome
		switch outcome {
		case editOutcomeOmitted:
			totals.omitted++
			totals.omittedTokens += original
		case editOutcomeReplaced:
			totals.replaced++
			totals.replacedOriginal += original
			totals.replacedCurrent += current
		case editOutcomeIgnored:
			totals.ignored++
		}
	}
	for _, editEntry := range editEntries {
		target := editEntry.ContextEdit.TargetID
		original, current := targetCost(target)
		_, targetProjected := indexes[target]
		record := ContextEditRecord{
			EditID: editEntry.ID(), TargetID: target, TargetUnavailable: !targetProjected,
			OriginalTokens: original, CurrentTokens: current,
		}
		if latest[target] == editEntry {
			record.Latest = true
			switch outcomes[target] {
			case editOutcomeOmitted:
				record.Omitted = true
			case editOutcomeReplaced:
				record.Replaced = true
			case editOutcomeIgnored:
				record.Ignored = true
			}
		}
		records = append(records, record)
	}
	return records, outcomes, totals
}

// effectiveDeclarationWriters returns every system-message entry ID that
// still determines the effective prompt, recorded tool set, or tool state.
// Overwritten sections and tools are superseded; a final tombstone or empty
// write remains effective because it shapes the current state.
func effectiveDeclarationWriters(proj *session.Projection) map[string]bool {
	writers := map[string]bool{}
	if proj == nil {
		return writers
	}
	occurrences := projectedSystemOccurrences(proj)
	sectionWriters := map[string]string{}
	for _, item := range occurrences {
		// Legacy plain text accumulates in the replayed base, so every
		// nonempty content writer stays live.
		if systemContentText(item.message) != "" && item.entryID != "" {
			writers[item.entryID] = true
		}
		for name := range item.message.Sections {
			sectionWriters[name] = item.entryID
		}
	}
	for _, entryID := range sectionWriters {
		if entryID != "" {
			writers[entryID] = true
		}
	}
	for _, tool := range recordedToolWriters(proj) {
		if tool.entryID != "" {
			writers[tool.entryID] = true
		}
	}
	if projectionHasRecordedTools(proj) {
		last := ""
		for _, item := range occurrences {
			if item.message.ToolsAdded != nil || item.message.ToolsRemoved != nil {
				last = item.entryID
			}
		}
		if last != "" {
			writers[last] = true
		}
	}
	return writers
}

func stateEntryKind(entry *session.Entry) string {
	if entry == nil {
		return "state"
	}
	switch entry.Kind {
	case "context_edit":
		return "edit record"
	case "message":
		if entry.Message != nil && entry.Message.Message.Role != "" {
			return entry.Message.Message.Role
		}
		return "message"
	default:
		return entry.Kind
	}
}

func excludedShell(messages []session.AgentMessage) bool {
	for _, message := range messages {
		if message.Role == "bashExecution" && message.BashExecution != nil &&
			message.BashExecution.ExcludeFromContext != nil && *message.BashExecution.ExcludeFromContext {
			return true
		}
	}
	return false
}

func droppedAssistantMessage(messages []session.AgentMessage) bool {
	for _, message := range messages {
		if message.Role == "assistant" && (message.Assistant == nil ||
			message.Assistant.StopReason == "error" || message.Assistant.StopReason == "aborted") {
			return true
		}
	}
	return false
}

// classifyHiddenEntries assigns every excluded entry exactly once in reason
// priority order: inactive, compacted, omitted by edit, excluded !!, dropped
// assistant, then state/other. Superseded declarations are state/other with a
// distinguishing kind label.
func classifyHiddenEntries(snap *session.ContextSnapshot, proj *session.Projection, omittedTargets, effectiveWriters map[string]bool) ([]ContextHiddenEntry, ContextHiddenCounts) {
	entries := []ContextHiddenEntry{}
	var counts ContextHiddenCounts
	add := func(id string, reason ContextHiddenReason, kind string) {
		entries = append(entries, ContextHiddenEntry{EntryID: id, Reason: reason, Kind: kind})
		counts.add(reason)
	}
	activeSet := map[string]bool{}
	if snap != nil {
		for _, entry := range snap.Path {
			if entry != nil {
				activeSet[entry.ID()] = true
			}
		}
		for _, id := range snap.EntryIDs {
			if !activeSet[id] {
				add(id, ContextHiddenInactive, "inactive branch")
			}
		}
	}
	if proj == nil {
		return entries, counts
	}
	projectedSet := map[string]bool{}
	for _, entry := range proj.Entries {
		if entry != nil {
			projectedSet[entry.ID()] = true
		}
	}
	if snap != nil {
		for _, entry := range snap.Path {
			if entry != nil && !projectedSet[entry.ID()] {
				add(entry.ID(), ContextHiddenCompacted, "compacted context")
			}
		}
	}
	latestCompactionID := ""
	for _, entry := range proj.Entries {
		if entry != nil && entry.Kind == "compaction" {
			latestCompactionID = entry.ID()
			break
		}
	}
	for i, entry := range proj.Entries {
		if entry == nil {
			continue
		}
		id := entry.ID()
		if entry.Kind == "context_edit" {
			add(id, ContextHiddenState, "edit record")
			continue
		}
		if entry.Kind == "compaction" {
			if id != latestCompactionID {
				add(id, ContextHiddenCompacted, "older compaction")
			}
			continue
		}
		intrinsic := session.EntryToContextMessages(entry)
		var projected []session.AgentMessage
		if i < len(proj.Messages) {
			projected = proj.Messages[i]
		}
		if entry.Kind == "message" && entry.Message != nil && entry.Message.Message.System != nil {
			if !effectiveWriters[id] {
				add(id, ContextHiddenState, "superseded declaration")
			}
			continue
		}
		if len(intrinsic) > 0 && len(projected) == 0 {
			if omittedTargets[id] {
				add(id, ContextHiddenOmittedByEdit, contextEntryType(entry.Kind, intrinsic[0].Role))
			} else {
				add(id, ContextHiddenState, contextEntryType(entry.Kind, ""))
			}
			continue
		}
		if len(projected) == 0 {
			add(id, ContextHiddenState, stateEntryKind(entry))
			continue
		}
		if excludedShell(projected) {
			add(id, ContextHiddenExcludedShell, "shell command")
			continue
		}
		if droppedAssistantMessage(projected) {
			add(id, ContextHiddenDroppedAssistant, "assistant")
			continue
		}
		if len(session.ConvertToLLM(projected)) == 0 {
			add(id, ContextHiddenState, stateEntryKind(entry))
			continue
		}
	}
	return entries, counts
}
