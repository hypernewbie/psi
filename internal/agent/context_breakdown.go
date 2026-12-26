package agent

import (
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
// those whose name starts with mcp__. MCPServer is recorded local attribution
// or comes from the configuration baseline, never a guess from the tool name. EntryID is the
// last declaration entry ID when the tool set is recorded.
type ContextToolCost struct {
	Name       string
	MCP        bool
	MCPServer  string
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

// ContextEntryCost is one live entry's combined cost within one category.
// Repairs are synthetic and carry no entry ID. No payload text is kept.
type ContextEntryCost struct {
	EntryID    string
	Type       string
	Tool       string
	Category   ContextCategory
	Tokens     int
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

// contextSource identifies one converted message by its original occurrence.
type contextSource struct {
	entryID      string
	entryKind    string
	originalRole string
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
	var flat []session.AgentMessage
	if proj != nil {
		flat = proj.Flat
	}
	replayed, origins := session.ReplaySystemWithOrigins(flat)
	bySource := systemOrigins(proj)
	toolWriters := make(map[string]contextOrigin, len(origins.ToolWriters))
	for name, source := range origins.ToolWriters {
		toolWriters[name] = bySource[source]
	}
	tools := estimateToolDefinitions(projectionHasRecordedTools(proj), replayed, cfg.Tools, toolWriters, true)
	result.Incomplete = tools.incomplete
	if snap != nil {
		result.TailTokens, result.HasUsage = contextUsageTail(proj, snap.UsageEntryID, snap.HasUsage)
		if result.HasUsage {
			result.UsageTokens = snap.UsageTokens
			result.AnchorEntryID = snap.UsageEntryID
		}
	}

	state := newCompositionState(result.AnchorEntryID)
	categories := map[ContextCategory]int{
		ContextCategorySystemPrompt:    promptTokens(replayed, cfg),
		ContextCategoryToolDefinitions: tools.tokens,
	}
	result.ToolResultGroups = composeMessageCategories(proj, categories, state)
	result.PromptSections = measurePromptSections(replayed, origins, bySource, cfg)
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
		tokens := categories[category]
		result.Categories = append(result.Categories, ContextCategoryCost{Category: category, Tokens: tokens})
		result.CompositionTotal += tokens
	}
	result.Headline = result.CompositionTotal
	if result.HasUsage {
		result.Headline = addContextTail(result.UsageTokens, result.TailTokens)
	}
	result.CompositionDelta = result.CompositionTotal - result.Headline

	result.ToolSource = ContextToolSourceBaseline
	if tools.recorded {
		result.ToolSource = ContextToolSourceRecorded
	}
	result.ToolDefinitions = tools.tokens
	result.ToolDefinitionOverhead = tools.overhead
	result.Tools = tools.items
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
			if !result.ThresholdExceeded {
				result.Room = result.Threshold - result.Headline
			}
			result.HasRoom = true
		}
	}
	return result
}

// contextSources converts the projection while keeping a parallel source
// slice. The request transform uses these converted input indices.
func contextSources(proj *session.Projection) ([]session.AgentMessage, []contextSource) {
	var messages []session.AgentMessage
	var sources []contextSource
	add := func(entryID, entryKind string, original session.AgentMessage) {
		for _, converted := range session.ConvertToLLM([]session.AgentMessage{original}) {
			messages = append(messages, converted)
			sources = append(sources, contextSource{entryID: entryID, entryKind: entryKind, originalRole: original.Role})
		}
	}
	if len(proj.Entries) == len(proj.Messages) && len(proj.Entries) > 0 {
		for i, entry := range proj.Entries {
			entryID, entryKind := "", ""
			if entry != nil {
				entryID, entryKind = entry.ID(), entry.Kind
			}
			for _, original := range proj.Messages[i] {
				add(entryID, entryKind, original)
			}
		}
	} else {
		for _, original := range proj.Flat {
			add("", "", original)
		}
	}
	return messages, sources
}

// compositionState accumulates payload-free costs and repair counts.
type compositionState struct {
	entries  map[entryCostKey]*ContextEntryCost
	anchorID string
	repairs  int
}

type entryCostKey struct {
	entryID  string
	category ContextCategory
	tool     string
	repair   bool
}

func newCompositionState(anchorID string) *compositionState {
	return &compositionState{entries: map[entryCostKey]*ContextEntryCost{}, anchorID: anchorID}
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

// composeMessageCategories measures each request-visible message once. The
// transform supplies the source occurrence, even when payloads are identical.
func composeMessageCategories(proj *session.Projection, categories map[ContextCategory]int, state *compositionState) []ContextToolResultGroup {
	if proj == nil {
		return nil
	}
	converted, sources := contextSources(proj)
	groups := map[string]*ContextToolResultGroup{}
	session.VisitMessagesForAPI(converted, func(message session.AgentMessage, source int) {
		switch {
		case message.Role == "system":
			// System content is counted separately after replay.
		case source < 0:
			creditRepair(message, categories, groups, state)
		case message.Role == "toolResult":
			creditResult(message, &sources[source], categories, groups, state)
		default:
			creditMessage(message, &sources[source], categories, state)
		}
	})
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

type contextOrigin struct {
	entryID    string
	checkpoint bool
}

// systemOrigins translates the flat input indices used by replay into entry IDs.
func systemOrigins(proj *session.Projection) map[int]contextOrigin {
	if proj == nil || len(proj.Entries) != len(proj.Messages) {
		return nil
	}
	origins := make(map[int]contextOrigin)
	first := 0
	for i, messages := range proj.Messages {
		if entry := proj.Entries[i]; entry != nil {
			for j, message := range messages {
				if message.Role == "system" && message.System != nil {
					origins[first+j] = contextOrigin{entryID: entry.ID(), checkpoint: entry.Kind == "compaction"}
				}
			}
		}
		first += len(messages)
	}
	return origins
}

func recordedPromptParts(replayed session.EffectiveSystem, origins session.SystemReplayOrigins, bySource map[int]contextOrigin) []promptPart {
	var parts []promptPart
	for i, base := range origins.BaseParts {
		name := "base"
		if len(origins.BaseParts) > 1 {
			name += " " + strconv.Itoa(i+1)
		}
		writer := bySource[base.Source]
		parts = append(parts, promptPart{name: name, text: base.Text, checkpoint: writer.checkpoint, entryID: writer.entryID})
	}
	sections := replayed.Checkpoint.Sections
	for _, name := range session.OrderedSectionNames(sections) {
		if *sections[name] == "" {
			continue
		}
		writer := bySource[origins.SectionWriters[name]]
		parts = append(parts, promptPart{name: name, text: *sections[name], checkpoint: writer.checkpoint, entryID: writer.entryID})
	}
	return parts
}

// measurePromptSections attributes the system-prompt total to replay-order
// parts. Recorded content uses floor(bytes/3) cumulative totals; the current
// configuration fallback uses ceil(bytes/3). A fallback shows as one base
// part unless its sections reproduce cfg.System exactly.
func measurePromptSections(replayed session.EffectiveSystem, origins session.SystemReplayOrigins, bySource map[int]contextOrigin, cfg Config) []ContextPromptSection {
	if replayed.Content != "" {
		return allocatePromptParts(recordedPromptParts(replayed, origins, bySource), false)
	}
	if cfg.System == "" {
		return nil
	}
	var parts []promptPart
	for _, section := range cfg.Sections {
		body := strings.TrimSpace(section.Body)
		if body == "" {
			continue
		}
		parts = append(parts, promptPart{name: section.Name, text: body, fallback: true})
	}
	if joinPromptParts(parts) != cfg.System {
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
