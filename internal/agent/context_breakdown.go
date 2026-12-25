package agent

import "github.com/hypernewbie/psi/internal/session"

// ContextCategory names one non-overlapping composition bucket.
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

type ContextCategoryCost struct {
	Category ContextCategory
	Tokens   int
}

type ContextToolSource string

const (
	ContextToolSourceRecorded ContextToolSource = "recorded declarations"
	ContextToolSourceBaseline ContextToolSource = "current configuration baseline"
)

// ContextBreakdownResult keeps the headline separate from the local category estimates.
type ContextBreakdownResult struct {
	Model, Provider          string
	Headline, Window, Free   int
	HasWindow, FreeExceeded  bool
	AutoCompact              bool
	Reserve, Threshold, Room int
	HasThreshold, HasRoom    bool
	ThresholdExceeded        bool
	UsageTokens, TailTokens  int
	HasUsage                 bool
	Categories               []ContextCategoryCost
	CompositionTotal         int
	CompositionDelta         int
	ToolSource               ContextToolSource
	Incomplete               bool
}

// ContextBreakdown estimates the captured projection without consulting the
// live store or changing the provider request.
func ContextBreakdown(snap *session.ContextSnapshot, cfg Config) ContextBreakdownResult {
	result := ContextBreakdownResult{
		Model: cfg.Model.ID, Provider: cfg.Model.Provider, Window: cfg.Model.ContextWindow,
		AutoCompact: cfg.AutoCompact, Reserve: max(0, cfg.ReserveTokens),
		ToolSource: ContextToolSourceBaseline,
	}
	var proj *session.Projection
	if snap != nil {
		proj = snap.Projection
		result.TailTokens, result.HasUsage = contextUsageTail(proj, snap.UsageEntryID, snap.HasUsage)
		if result.HasUsage {
			result.UsageTokens = snap.UsageTokens
		}
	}
	var flat []session.AgentMessage
	if proj != nil {
		flat = proj.Flat
	}
	replayed := session.ReplaySystem(flat)
	recorded := projectionHasRecordedTools(proj)
	toolTokens, incomplete := estimateToolDefinitions(recorded, replayed.Tools, cfg.Tools)
	result.Incomplete = incomplete
	if recorded {
		result.ToolSource = ContextToolSourceRecorded
	}
	categories := map[ContextCategory]int{
		ContextCategorySystemPrompt:    promptTokens(replayed, cfg),
		ContextCategoryToolDefinitions: toolTokens,
	}
	composeMessageCategories(flat, categories)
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
	if result.Window > 0 {
		result.HasWindow = true
		result.FreeExceeded = result.Headline > result.Window
		result.Free = max(0, result.Window-result.Headline)
		if result.AutoCompact {
			result.Threshold = result.Window - result.Reserve
			result.HasThreshold, result.HasRoom = true, true
			result.ThresholdExceeded = ShouldCompact(result.Headline, result.Window, result.Reserve, true)
			if !result.ThresholdExceeded {
				result.Room = result.Threshold - result.Headline
			}
		}
	}
	return result
}

func composeMessageCategories(flat []session.AgentMessage, categories map[ContextCategory]int) {
	var messages []session.AgentMessage
	var roles []string
	for i := range flat {
		for _, converted := range session.ConvertToLLM(flat[i : i+1]) {
			messages = append(messages, converted)
			roles = append(roles, flat[i].Role)
		}
	}
	session.VisitMessagesForAPI(messages, func(message session.AgentMessage, source int) {
		parts := messagePartsFor(message)
		switch message.Role {
		case "user":
			category := ContextCategoryOtherConverted
			switch roles[source] {
			case "user":
				category = ContextCategoryUserMessages
			case "compactionSummary":
				category = ContextCategoryCompactionSummary
			}
			categories[category] += parts.userText
		case "assistant":
			categories[ContextCategoryAssistantText] += parts.assistantText
			categories[ContextCategoryAssistantThinking] += parts.assistantThinking
			categories[ContextCategoryToolArguments] += parts.toolArguments
		case "toolResult":
			categories[ContextCategoryToolResults] += parts.toolResultText
		}
		categories[ContextCategoryImages] += parts.images
	})
}
