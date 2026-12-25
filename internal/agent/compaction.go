package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf16"

	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
)

// Compaction estimates, boundaries, and compatible entries (Phase 9).
// The summary itself is produced by a bounded provider call; tests inject a
// fake summarizer so the normal suite stays offline.

// Estimator reports active context size without loading abandoned branches.
type Estimator struct {
	// ContextWindow from model metadata; 0 = unknown (conservative).
	ContextWindow int
}

// Estimate returns estimated tokens for the projected context + system + tools.
// Uses a conservative byte estimate and explicit image overhead. This is an
// estimate, not provider-reported usage or an exact tokenizer.
func (e Estimator) Estimate(proj *session.Projection, systemLen, toolCount int) (tokens int, conservative bool) {
	total := systemLen/3 + len(session.ReplaySystem(proj.Flat).Content)/3 + toolCount*250
	for _, m := range session.ConvertToLLM(proj.Flat) {
		if m.Role != "system" {
			total += messageTokens(m)
		}
	}
	return total, true
}

// encodedTool matches provider.ToolDef's JSON field order (Name, Description,
// Schema) while keeping recorded parameter JSON raw.
type encodedTool struct {
	Name        string
	Description string
	Schema      json.RawMessage
}

// toolDefinitionEstimate is the shared tool-definition cost and attribution.
type toolDefinitionEstimate struct {
	tokens     int
	incomplete bool
	recorded   bool
	items      []ContextToolCost
	overhead   int
}

// messageParts is the additive split of messageTokens. Every field is UTF-8
// byte arithmetic with integer division; the fields sum to messageTokens for
// the same message. Images are separated so categories never double-count
// them, and the fixed per-message or per-block overhead stays with its owner.
type messageParts struct {
	system            int
	userText          int
	assistantText     int
	assistantThinking int
	toolArguments     int
	toolResultText    int
	images            int
}

func (p messageParts) total() int {
	return p.system + p.userText + p.assistantText + p.assistantThinking + p.toolArguments + p.toolResultText + p.images
}

// promptTokens counts the effective replay content at floor(bytes/3), or the
// current configuration's rendered baseline at ceil(bytes/3) when the
// projection carries no recorded prompt content.
func promptTokens(replayed session.EffectiveSystem, cfg Config) int {
	if replayed.Content != "" {
		return len(replayed.Content) / 3
	}
	return (len(cfg.System) + 2) / 3
}

// projectionHasRecordedTools reports whether any projected system message
// establishes the effective tool set. A compaction checkpoint or a declaration
// with sections, tool additions, or tool removals counts; legacy plain text
// alone does not.
func projectionHasRecordedTools(proj *session.Projection) bool {
	if proj == nil {
		return false
	}
	if len(proj.Entries) == len(proj.Messages) && len(proj.Entries) > 0 {
		for i, messages := range proj.Messages {
			checkpoint := proj.Entries[i] != nil && proj.Entries[i].Kind == "compaction"
			for _, message := range messages {
				if message.Role != "system" || message.System == nil {
					continue
				}
				if checkpoint || systemEstablishesRecordedTools(message.System) {
					return true
				}
			}
		}
		return false
	}
	// Flat-only projections carry no entry pairing; inspect message markers.
	for _, message := range proj.Flat {
		if message.Role == "system" && message.System != nil && systemEstablishesRecordedTools(message.System) {
			return true
		}
	}
	return false
}

func systemEstablishesRecordedTools(message *session.SystemMessage) bool {
	return message.Sections != nil || message.ToolsAdded != nil || message.ToolsRemoved != nil
}

// estimateToolDefinitions charges ceil(JSON list bytes/3). Recorded tools
// marshal with raw parameter JSON; the cfg.Tools baseline preserves null versus
// [] for nil and empty slices. On marshal failure the tool cost is omitted and
// the estimate is marked incomplete. Only the panel needs per-tool costs and
// provenance. Schema bytes never leave the estimator.
func estimateToolDefinitions(proj *session.Projection, replayed session.EffectiveSystem, fallback []provider.ToolDef, withDetails bool) toolDefinitionEstimate {
	if projectionHasRecordedTools(proj) {
		return estimateRecordedTools(proj, replayed.Tools, withDetails)
	}
	estimate := toolDefinitionEstimate{}
	data, err := json.Marshal(fallback)
	if err != nil {
		estimate.incomplete = true
		if withDetails {
			estimate.items = namedToolCosts(fallback, nil)
		}
		return estimate
	}
	estimate.tokens = (len(data) + 2) / 3
	if !withDetails {
		return estimate
	}
	if len(fallback) == 0 {
		estimate.overhead = estimate.tokens
		return estimate
	}
	names := make([]string, len(fallback))
	itemBytes := make([]int, len(fallback))
	for i, tool := range fallback {
		encoded, err := json.Marshal(tool)
		if err != nil {
			estimate.incomplete = true
			estimate.tokens = 0
			estimate.items = namedToolCosts(fallback, nil)
			return estimate
		}
		names[i] = tool.Name
		itemBytes[i] = len(encoded)
	}
	estimate.items, estimate.overhead = allocateToolCosts(names, itemBytes, estimate.tokens, nil)
	return estimate
}

// toolWriter is the last declaration that added or removed a tool.
type toolWriter struct {
	entryID    string
	checkpoint bool
}

// recordedToolWriters keeps the last writer for each tool name, including
// removals. As in ReplaySystem, additions override removals in the same
// declaration. Costs are attributed only for tools present in the replay.
func recordedToolWriters(proj *session.Projection) map[string]toolWriter {
	writers := map[string]toolWriter{}
	for _, item := range projectedSystemOccurrences(proj) {
		s := item.message
		writer := toolWriter{entryID: item.entryID, checkpoint: item.checkpoint}
		for _, removed := range s.ToolsRemoved {
			if removed.Name != nil {
				writers[*removed.Name] = writer
			}
		}
		for _, tool := range s.ToolsAdded {
			writers[tool.Name] = writer
		}
	}
	return writers
}

func estimateRecordedTools(proj *session.Projection, tools []session.Tool, withDetails bool) toolDefinitionEstimate {
	estimate := toolDefinitionEstimate{recorded: true}
	encoded := make([]encodedTool, 0, len(tools))
	for _, tool := range tools {
		encoded = append(encoded, encodedTool{Name: tool.Name, Description: tool.Description, Schema: tool.Parameters})
	}
	data, err := json.Marshal(encoded)
	if err != nil {
		estimate.incomplete = true
	} else {
		estimate.tokens = (len(data) + 2) / 3
	}
	if !withDetails {
		return estimate
	}
	writers := recordedToolWriters(proj)
	if estimate.incomplete {
		estimate.items = make([]ContextToolCost, 0, len(tools))
		for _, tool := range tools {
			writer := writers[tool.Name]
			estimate.items = append(estimate.items, ContextToolCost{Name: tool.Name, MCP: isMCPToolName(tool.Name), EntryID: writer.entryID, Checkpoint: writer.checkpoint})
		}
		sortContextToolCosts(estimate.items)
		return estimate
	}
	if len(tools) == 0 {
		estimate.overhead = estimate.tokens
		return estimate
	}
	names := make([]string, len(tools))
	itemBytes := make([]int, len(tools))
	for i, tool := range tools {
		names[i] = tool.Name
		item, err := json.Marshal(encoded[i])
		if err != nil {
			estimate.incomplete = true
			estimate.tokens = 0
			return estimate
		}
		itemBytes[i] = len(item)
	}
	estimate.items, estimate.overhead = allocateToolCosts(names, itemBytes, estimate.tokens, writers)
	return estimate
}

func namedToolCosts(tools []provider.ToolDef, writers map[string]toolWriter) []ContextToolCost {
	items := make([]ContextToolCost, 0, len(tools))
	for _, tool := range tools {
		writer := writers[tool.Name]
		items = append(items, ContextToolCost{Name: tool.Name, MCP: isMCPToolName(tool.Name), EntryID: writer.entryID, Checkpoint: writer.checkpoint})
	}
	sortContextToolCosts(items)
	return items
}

// allocateToolCosts assigns the marshaled JSON list bytes in name order: '['
// to the first tool, a comma to each following tool, and ']' to the last. Each
// item cost is the difference of successive ceiling-divided cumulative byte
// totals, so item costs plus the reported overhead sum to the list total.
func allocateToolCosts(names []string, itemBytes []int, totalTokens int, writers map[string]toolWriter) ([]ContextToolCost, int) {
	if len(names) == 0 {
		return nil, totalTokens
	}
	order := make([]int, len(names))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool { return names[order[i]] < names[order[j]] })
	items := make([]ContextToolCost, 0, len(order))
	cumulativeBytes := 0
	previousTokens := 0
	allocated := 0
	for position, index := range order {
		if position == 0 {
			cumulativeBytes++ // '[' belongs to the first tool
		} else {
			cumulativeBytes++ // ',' belongs to the following tool
		}
		cumulativeBytes += itemBytes[index]
		if position == len(order)-1 {
			cumulativeBytes++ // ']' belongs to the last tool
		}
		currentTokens := (cumulativeBytes + 2) / 3
		tokens := currentTokens - previousTokens
		previousTokens = currentTokens
		allocated += tokens
		writer := writers[names[index]]
		items = append(items, ContextToolCost{Name: names[index], MCP: isMCPToolName(names[index]), Tokens: tokens, EntryID: writer.entryID, Checkpoint: writer.checkpoint})
	}
	sortContextToolCosts(items)
	return items, totalTokens - allocated
}

func sortContextToolCosts(items []ContextToolCost) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].Tokens != items[j].Tokens {
			return items[i].Tokens > items[j].Tokens
		}
		return items[i].Name < items[j].Name
	})
}

// estimatedContextCore is one shared full-context measurement. Integer
// callers use total; the panel also reads the prompt and tool parts.
type estimatedContextCore struct {
	replayed     session.EffectiveSystem
	promptTokens int
	tools        toolDefinitionEstimate
	messages     int
	total        int
	incomplete   bool
}

func measureContext(proj *session.Projection, cfg Config, withToolDetails bool) estimatedContextCore {
	if proj == nil {
		proj = &session.Projection{}
	}
	replayed := session.ReplaySystem(proj.Flat)
	prompt := promptTokens(replayed, cfg)
	tools := estimateToolDefinitions(proj, replayed, cfg.Tools, withToolDetails)
	messages := transformedMessageTokens(proj.Flat)
	return estimatedContextCore{
		replayed: replayed, promptTokens: prompt, tools: tools, messages: messages,
		total: prompt + tools.tokens + messages, incomplete: tools.incomplete,
	}
}

// EstimatedContext includes the effective system, recorded or baseline tool
// definitions, and the request-transformed message estimate. It is never
// labeled as provider-reported usage.
func EstimatedContext(proj *session.Projection, cfg Config) int {
	return measureContext(proj, cfg, false).total
}

// transformedMessageTokens estimates the request-visible messages: conversion
// first, then the shared API transform once, skipping system messages.
func transformedMessageTokens(flat []session.AgentMessage) int {
	total := 0
	for _, message := range session.TransformMessagesForAPI(session.ConvertToLLM(flat)) {
		if message.Role != "system" {
			total += messageTokens(message)
		}
	}
	return total
}

func anchorIndex(proj *session.Projection, usageEntryID string) int {
	if proj == nil || usageEntryID == "" {
		return -1
	}
	for i := len(proj.Entries) - 1; i >= 0; i-- {
		if proj.Entries[i].ID() == usageEntryID {
			return i
		}
	}
	return -1
}

// anchorTailTokens estimates what the next request adds after the
// provider-reported anchor. The anchor assistant and tail are converted and
// transformed together so missing tool results for the anchor become
// synthetic error results; the anchor assistant's own cost and all system
// messages are skipped.
func anchorTailTokens(proj *session.Projection, anchor int) int {
	if proj == nil || anchor < 0 || anchor >= len(proj.Messages) {
		return 0
	}
	var combined []session.AgentMessage
	for _, messages := range proj.Messages[anchor:] {
		combined = append(combined, messages...)
	}
	anchorAssistant := anchorAssistantMessage(proj.Messages[anchor])
	total := 0
	for _, message := range session.TransformMessagesForAPI(session.ConvertToLLM(combined)) {
		if message.Role == "system" {
			continue
		}
		if anchorAssistant != nil && message.Role == "assistant" && message.Assistant == anchorAssistant {
			anchorAssistant = nil
			continue
		}
		total += messageTokens(message)
	}
	return total
}

func anchorAssistantMessage(messages []session.AgentMessage) *session.AssistantMessage {
	for _, message := range messages {
		if message.Role == "assistant" && message.Assistant != nil {
			return message.Assistant
		}
	}
	return nil
}

// ProjectedContextTokens mirrors Pi's estimateProjectedContextTokens: the newest
// provider-reported usage for the active projection plus an estimate of the
// model-visible messages after it. Store.LastContextUsage already refuses usage
// from before a later compaction or context edit, matching Pi's invalidation.
// Without usable usage it falls back to EstimatedContext. When the projection is
// present but does not contain the usage entry, the usage is stale and the
// fallback applies. A nil projection keeps the provider value alone for the
// metadata-only footer path that must not decode the session to draw.
func ProjectedContextTokens(proj *session.Projection, cfg Config, usageTokens int, usageEntryID string, hasUsage bool) int {
	if !hasUsage {
		return EstimatedContext(proj, cfg)
	}
	if proj == nil || usageEntryID == "" {
		return usageTokens
	}
	if anchor := anchorIndex(proj, usageEntryID); anchor >= 0 {
		return usageTokens + anchorTailTokens(proj, anchor)
	}
	return EstimatedContext(proj, cfg)
}

// FooterContext keeps the previous name for the terminal footer and bridge
// telemetry, which share Pi's projected accounting. It delegates to
// ProjectedContextTokens so display and compaction use one estimate.
func FooterContext(proj *session.Projection, cfg Config, usageTokens int, usageEntryID string, hasUsage bool) int {
	return ProjectedContextTokens(proj, cfg, usageTokens, usageEntryID, hasUsage)
}

func messageTokens(m session.AgentMessage) int {
	return messagePartsFor(m).total()
}

// messagePartsFor splits one message into additive token parts with UTF-8
// byte arithmetic and integer division. The parts always sum to the message's
// total estimate.
func messagePartsFor(m session.AgentMessage) messageParts {
	var parts messageParts
	switch m.Role {
	case "system":
		if m.System != nil {
			parts.system = contentLen(m.System.Content)/4 + 50
		}
	case "user":
		if m.User != nil {
			parts.userText, parts.images = userTextAndImages(m.User)
		}
	case "assistant":
		if m.Assistant != nil {
			for _, b := range m.Assistant.Content {
				switch b.Type {
				case "text":
					if b.Text != nil {
						parts.assistantText += len(b.Text.Text)/4 + 5
					}
				case "thinking":
					// Reasoning occupies replay context through its text and
					// opaque signature, so both are counted here.
					if b.Thinking != nil {
						parts.assistantThinking += (len(b.Thinking.Thinking)+lenString(b.Thinking.ThinkingSignature))/4 + 5
					}
				case "toolCall":
					if b.Call != nil {
						parts.toolArguments += len(fmt.Sprint(b.Call.Arguments))/4 + 20
					}
				}
			}
		}
	case "toolResult":
		if m.ToolResult != nil {
			for _, b := range m.ToolResult.Content {
				if b.Text != nil {
					parts.toolResultText += len(b.Text.Text)/4 + 5
				}
				if b.Image != nil {
					parts.images += 6000 // conservative image cost
				}
			}
		}
	}
	return parts
}

// userTextAndImages counts UTF-8 text bytes and image blocks for one user
// message. Combined text divides by four once with the fixed +10 message
// overhead; each image is 6,000 tokens. Invalid block content keeps the old
// raw-bytes fallback.
func userTextAndImages(u *session.UserMessage) (textTokens, imageTokens int) {
	blocks, err := session.UserBlocks(u.Content)
	if err != nil {
		return len(u.Raw)/4 + 10, 0
	}
	textBytes := 0
	images := 0
	for _, b := range blocks {
		if b.Text != nil {
			textBytes += len(b.Text.Text)
		}
		if b.Image != nil {
			images++
		}
	}
	return textBytes/4 + 10, images * 6000
}

func contentLen(v any) int {
	switch c := v.(type) {
	case string:
		return len(c)
	case []any:
		n := 0
		for _, e := range c {
			n += len(fmt.Sprint(e))
		}
		return n
	}
	return len(fmt.Sprint(v))
}

func lenString(s *string) int {
	if s == nil {
		return 0
	}
	return len(*s)
}

// CompactionDisposition distinguishes legitimate no-work cases from failures.
type CompactionDisposition string

const (
	CompactionEligible     CompactionDisposition = "eligible"
	CompactionEmpty        CompactionDisposition = "empty"
	CompactionWithinBudget CompactionDisposition = "within_budget"
	CompactionAlreadyDone  CompactionDisposition = "already_compacted"
)

// CompactionPreparation is a read-only snapshot of the context to compact.
// Messages retain their entry order and are split only at Pi-safe cut points.
type CompactionPreparation struct {
	Disposition      CompactionDisposition
	FirstKeptEntryID string
	Messages         []session.AgentMessage
	TurnPrefix       []session.AgentMessage
	SplitTurn        bool
	PreviousSummary  string
	TokensBefore     int
}

// NoWork reports a legitimate manual/automatic compaction no-op.
type CompactionNoWorkError struct{ Disposition CompactionDisposition }

func (e *CompactionNoWorkError) Error() string {
	switch e.Disposition {
	case CompactionAlreadyDone:
		return "session is already compacted"
	case CompactionEmpty:
		return "nothing to compact: no conversation history"
	default:
		return "nothing to compact: recent conversation is already within the retained budget"
	}
}

// PrepareCompaction ports Pi's projected cut-point selection for psi's retained
// message roles. It does not call a provider or mutate the session.
func PrepareCompaction(path []*session.Entry, proj *session.Projection, keepRecentTokens int) (CompactionPreparation, error) {
	prepared := CompactionPreparation{Disposition: CompactionEmpty}
	if keepRecentTokens < 0 {
		return prepared, fmt.Errorf("keepRecentTokens must be non-negative")
	}
	if len(path) > 0 && path[len(path)-1].Kind == "compaction" {
		prepared.Disposition = CompactionAlreadyDone
		return prepared, nil
	}
	if proj == nil || len(proj.Entries) == 0 {
		return prepared, nil
	}
	start := 0
	for i, entry := range proj.Entries {
		if entry.Kind == "compaction" && len(proj.Messages[i]) > 0 {
			prepared.PreviousSummary = entry.Compaction.Summary
			start = i + 1
			break
		}
	}
	end := len(proj.Entries)
	cutPoints := make([]int, 0, end-start)
	for i := start; i < end; i++ {
		if proj.Entries[i].Kind != "compaction" && entryCanBeCompactionCut(proj.Messages[i]) {
			cutPoints = append(cutPoints, i)
		}
	}
	if len(cutPoints) == 0 {
		if len(proj.Flat) == 0 || len(proj.Flat) == 1 && proj.Flat[0].Role == "system" {
			return prepared, nil
		}
		prepared.Disposition = CompactionWithinBudget
		return prepared, nil
	}

	cut := cutPoints[0]
	accumulated := 0
	exceededBudget := false
	for i := end - 1; i >= start; i-- {
		tokens := 0
		for _, message := range proj.Messages[i] {
			tokens += piEstimateTokens(message)
		}
		if tokens == 0 {
			continue
		}
		accumulated += tokens
		if accumulated >= keepRecentTokens {
			exceededBudget = true
			cut = cutPoints[len(cutPoints)-1]
			for _, candidate := range cutPoints {
				if candidate >= i {
					cut = candidate
					break
				}
			}
			break
		}
	}
	if recoveryOmissionSuffix(proj, cut, end, exceededBudget) {
		cut++
	}
	for cut > start {
		previous := cut - 1
		if proj.Entries[previous].Kind == "compaction" || len(proj.Messages[previous]) > 0 {
			break
		}
		cut--
	}
	turnStart := -1
	if !entryStartsCompactionTurn(proj.Messages[cut]) {
		for i := cut; i >= start; i-- {
			if entryStartsCompactionTurn(proj.Messages[i]) {
				turnStart = i
				break
			}
		}
	}
	prepared.SplitTurn = turnStart >= 0
	if prepared.SplitTurn {
		prepared.Messages = flattenProjectionMessages(proj.Messages[start:turnStart])
		prepared.TurnPrefix = flattenProjectionMessages(proj.Messages[turnStart:cut])
	} else {
		prepared.Messages = flattenProjectionMessages(proj.Messages[start:cut])
	}
	historyText := summaryTranscript(session.ConvertToLLM(prepared.Messages))
	turnPrefixText := summaryTranscript(session.ConvertToLLM(prepared.TurnPrefix))
	// A session's opening system declaration (prompt sections and tool set)
	// and later configuration changes project to system messages, which carry
	// no conversation text. Drop transcript-empty slices so compactPrepared
	// treats a system-only history as "no prior history" instead of failing a
	// split-turn compaction whose context lives entirely in the current turn.
	if strings.TrimSpace(historyText) == "" {
		prepared.Messages = nil
	}
	if strings.TrimSpace(turnPrefixText) == "" {
		prepared.TurnPrefix = nil
	}
	if len(prepared.Messages) == 0 && len(prepared.TurnPrefix) == 0 {
		prepared.SplitTurn = false
		prepared.Disposition = CompactionWithinBudget
		return prepared, nil
	}
	prepared.FirstKeptEntryID = proj.Entries[cut].ID()
	prepared.Disposition = CompactionEligible
	return prepared, nil
}

// recoveryOmissionSuffix mirrors Pi's special cut adjustment for a closed
// context-invisible suffix of abandoned assistant attempts and their omission edits.
func recoveryOmissionSuffix(proj *session.Projection, cut, end int, exceededBudget bool) bool {
	if !exceededBudget || cut+1 >= end {
		return false
	}
	suffix := make([]int, 0, end-cut-1)
	omittedIDs := map[string]bool{}
	for i := cut + 1; i < end; i++ {
		entry := proj.Entries[i]
		intrinsicallyVisible := entry.Kind != "context_edit" && len(session.EntryToContextMessages(entry)) > 0
		omitted := intrinsicallyVisible && len(proj.Messages[i]) == 0
		if omitted {
			omittedIDs[entry.ID()] = true
		}
		suffix = append(suffix, i)
	}
	hasExternalReplacement := false
	hasOmittedAssistant := false
	for _, i := range suffix {
		entry := proj.Entries[i]
		if entry.Kind == "context_edit" && entry.ContextEdit != nil && len(entry.ContextEdit.Replacement) > 0 && string(entry.ContextEdit.Replacement) != "null" && !omittedIDs[entry.ContextEdit.TargetID] {
			hasExternalReplacement = true
		}
		if entry.Kind == "message" && entry.Message != nil && entry.Message.Message.Assistant != nil && len(proj.Messages[i]) == 0 {
			hasOmittedAssistant = true
		}
	}
	if hasExternalReplacement || !hasOmittedAssistant {
		return false
	}
	for _, i := range suffix {
		entry := proj.Entries[i]
		intrinsicallyVisible := entry.Kind != "context_edit" && len(session.EntryToContextMessages(entry)) > 0
		omitted := intrinsicallyVisible && len(proj.Messages[i]) == 0
		if entry.Kind == "compaction" || intrinsicallyVisible && !omitted {
			return false
		}
	}
	return true
}

func flattenProjectionMessages(groups [][]session.AgentMessage) []session.AgentMessage {
	var out []session.AgentMessage
	for _, group := range groups {
		out = append(out, group...)
	}
	return out
}

func entryCanBeCompactionCut(messages []session.AgentMessage) bool {
	for _, m := range messages {
		switch m.Role {
		case "user", "assistant", "custom", "branchSummary", "compactionSummary", "bashExecution":
			return true
		}
	}
	return false
}

func entryStartsCompactionTurn(messages []session.AgentMessage) bool {
	for _, m := range messages {
		switch m.Role {
		case "user", "custom", "branchSummary", "compactionSummary", "bashExecution":
			return true
		}
	}
	return false
}

func piEstimateTokens(m session.AgentMessage) int {
	chars := 0
	switch m.Role {
	case "system":
		if m.System != nil {
			chars += piContentChars(m.System.Content)
			for _, section := range m.System.Sections {
				if section != nil {
					chars += piStringChars(*section)
				}
			}
			if m.System.ToolsAdded != nil {
				chars += piJSONChars(m.System.ToolsAdded)
			}
		}
	case "user":
		if m.User != nil {
			chars = piContentChars(m.User.Content)
		}
	case "assistant":
		if m.Assistant != nil {
			for _, block := range m.Assistant.Content {
				switch block.Type {
				case "text":
					if block.Text != nil {
						chars += piStringChars(block.Text.Text)
					}
				case "thinking":
					if block.Thinking != nil {
						chars += piStringChars(block.Thinking.Thinking)
					}
				case "toolCall":
					if block.Call != nil {
						chars += piStringChars(block.Call.Name) + piJSONChars(block.Call.Arguments)
					}
				}
			}
		}
	case "toolResult":
		if m.ToolResult != nil {
			chars = piContentChars(m.ToolResult.Content)
		}
	case "custom":
		if m.Custom != nil {
			chars = piContentChars(m.Custom.Content)
		}
	case "bashExecution":
		if m.BashExecution != nil {
			chars = piStringChars(m.BashExecution.Command) + piStringChars(m.BashExecution.Output)
		}
	case "branchSummary":
		if m.BranchSummary != nil {
			chars = piStringChars(m.BranchSummary.Summary)
		}
	case "compactionSummary":
		if m.CompactionSummary != nil {
			chars = piStringChars(m.CompactionSummary.Summary)
		}
	}
	return (chars + 3) / 4
}

func piContentChars(value any) int {
	switch content := value.(type) {
	case string:
		return piStringChars(content)
	case []session.UserContentBlock:
		chars := 0
		for _, block := range content {
			if block.Text != nil {
				chars += piStringChars(block.Text.Text)
			}
			if block.Image != nil {
				chars += 4800
			}
		}
		return chars
	case []any:
		chars := 0
		for _, item := range content {
			if block, ok := item.(map[string]any); ok {
				if text, ok := block["text"].(string); ok {
					chars += piStringChars(text)
				}
				if block["type"] == "image" {
					chars += 4800
				}
			}
		}
		return chars
	default:
		return 0
	}
}

func piStringChars(s string) int { return len(utf16.Encode([]rune(s))) }

func piJSONChars(value any) int {
	data, err := json.Marshal(value)
	if err != nil {
		return 0
	}
	return piStringChars(string(data))
}

// Boundary selects a safe compaction boundary: tool calls stay with results,
// prefer user-message boundaries, single long spans fail safely.
func Boundary(path []*session.Entry, keepRecent int) (firstKeptID string, err error) {
	if len(path) == 0 {
		return "", fmt.Errorf("no entries to compact")
	}
	// Walk back keepRecent user-visible messages, then extend to a safe point.
	// Safe = not between a tool call and its results.
	n := len(path)
	if keepRecent <= 0 {
		return "", fmt.Errorf("no useful compaction boundary fits")
	}
	start := n - keepRecent
	if start < 0 {
		start = 0
	}
	// Prefer a user message at start.
	for start > 0 {
		e := path[start]
		if e.Kind == "message" && e.Message.Message.User != nil {
			break
		}
		start--
		if start == 0 {
			break
		}
	}
	// Ensure we don't split tool call/result: if start lands on a toolResult
	// whose call is before start, move start back to the call.
	for start > 0 {
		e := path[start]
		if e.Kind == "message" && e.Message.Message.ToolResult != nil {
			callID := e.Message.Message.ToolResult.ToolCallID
			// Find the call.
			for i := start - 1; i >= 0; i-- {
				pe := path[i]
				if pe.Kind == "message" && pe.Message.Message.Assistant != nil {
					for _, b := range pe.Message.Message.Assistant.Content {
						if b.Type == "toolCall" && b.Call != nil && b.Call.ID == callID {
							start = i
							goto recheck
						}
					}
				}
			}
		}
		break
	recheck:
	}
	if start >= n {
		return "", fmt.Errorf("no useful compaction boundary fits")
	}
	return path[start].ID(), nil
}

// Summarizer produces a bounded summary (injected for tests; real impl uses
// a bounded provider call with cancellation that never mutates context).
type Summarizer func(ctx context.Context, older []session.AgentMessage, focus string) (summary string, usage session.Usage, err error)

// Compact appends a compatible compaction entry: summary + retained boundary +
// tokens + usage + system checkpoint. Original entries are preserved; context
// rebuilds through the same projector. One operation at a time (caller holds
// the loop lock); summary failure corrupts nothing.
func Compact(ctx context.Context, store *session.Store, summary string, firstKeptID string, tokensBefore float64, usage *session.Usage) (string, error) {
	if strings.TrimSpace(summary) == "" {
		return "", fmt.Errorf("summary must be non-empty")
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	proj, err := store.Projection()
	if err != nil {
		return "", err
	}
	sys := session.ReplaySystem(proj.Flat).Checkpoint
	id, err := store.AppendCompactionWithUsage(summary, firstKeptID, tokensBefore, sys, usage)
	if err != nil {
		return "", err
	}
	// Warm the post-compaction projection so the footer redraw immediately
	// reflects the compacted context before the next assistant response.
	_, _ = store.Projection()
	return id, nil
}

// ShouldCompact reports threshold at settled request boundaries.
// Overflow-safe (F14): it compares estimated > contextWindow - reserve
// instead of adding, matching Pi's threshold without signed wrapping.
// A reserve above the window exceeds the threshold even for empty context.
func ShouldCompact(estimated, contextWindow, reserve int, enabled bool) bool {
	if !enabled || contextWindow <= 0 {
		return false
	}
	if reserve < 0 {
		reserve = 0
	}
	return estimated > contextWindow-reserve
}

// miniCompactHeadroom is the slack a mini compaction leaves below the
// threshold so the summarized older half plus its checkpoint summary cannot
// immediately re-trigger automatic compaction.
const miniCompactHeadroom = 8192

// MiniKeepBudget is the verbatim tail budget for /minicompact: half the
// projected context, so the operation keeps the newest half verbatim and
// summarizes only the older half. Small sessions degrade to the normal
// retained budget instead of compacting harder than /compact would, and a
// degenerate window (reserve eating the window) falls back to it as well.
func MiniKeepBudget(estimated, contextWindow, reserve, keep int) int {
	if keep < 0 {
		keep = 0
	}
	if reserve < 0 {
		reserve = 0
	}
	budget := max(estimated/2, keep)
	if contextWindow <= 0 {
		return budget
	}
	cap := contextWindow - reserve - miniCompactHeadroom
	if cap < keep {
		return keep
	}
	return min(budget, cap)
}

// Recoverable limits compact-and-retry to a single attempt per run.
type Recovery struct {
	Attempts int
}

func (r *Recovery) CanRetry() bool { return r.Attempts < 1 }
func (r *Recovery) NoteAttempt()   { r.Attempts++ }
