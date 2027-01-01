package agent

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/tools"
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
	Schema      any    // json.RawMessage for recorded tools, map[string]any for baseline tools
	MCPServer   string `json:"-"` // provenance does not contribute to the estimate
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
				if checkpoint || message.System.HasDeclarationFields() {
					return true
				}
			}
		}
		return false
	}
	// Flat-only projections carry no entry pairing; inspect message markers.
	for _, message := range proj.Flat {
		if message.Role == "system" && message.System != nil && message.System.HasDeclarationFields() {
			return true
		}
	}
	return false
}

func estimateToolDefinitions(recorded bool, replayed session.EffectiveSystem, fallback []provider.ToolDef, writers map[string]contextOrigin, withDetails bool) toolDefinitionEstimate {
	var definitions []encodedTool
	if recorded {
		definitions = make([]encodedTool, 0, len(replayed.Tools))
		for _, tool := range replayed.Tools {
			definitions = append(definitions, encodedTool{Name: tool.Name, Description: tool.Description, Schema: tool.Parameters, MCPServer: replayed.Checkpoint.MCPToolServers[tool.Name]})
		}
	} else if fallback != nil {
		definitions = make([]encodedTool, 0, len(fallback))
		for _, tool := range fallback {
			definitions = append(definitions, encodedTool{Name: tool.Name, Description: tool.Description, Schema: tool.Schema, MCPServer: tool.MCPServer})
		}
	}

	estimate := toolDefinitionEstimate{recorded: recorded}
	listBytes := len("[]")
	if definitions == nil {
		listBytes = len("null")
	}
	var costs []toolEncodingCost
	if withDetails {
		costs = make([]toolEncodingCost, 0, len(definitions))
	}
	for i, tool := range definitions {
		var size int
		if !estimate.incomplete {
			// Marshal each tool once. Its encoded bytes, plus list delimiters,
			// give the same size as marshaling the whole compact JSON list.
			if tool.hasSchemaObject() {
				if encoded, err := json.Marshal(tool); err == nil {
					size = len(encoded)
				}
			}
			if size == 0 {
				estimate.incomplete = true
			}
			if i > 0 {
				listBytes++ // comma between items
			}
			listBytes += size
		}
		if withDetails {
			writer := writers[tool.Name]
			costs = append(costs, toolEncodingCost{
				item:  ContextToolCost{Name: tool.Name, MCP: isMCPToolName(tool.Name), MCPServer: tool.MCPServer, EntryID: writer.entryID, Checkpoint: writer.checkpoint},
				bytes: size,
			})
		}
	}
	if !estimate.incomplete {
		estimate.tokens = (listBytes + 2) / 3
	}
	if withDetails {
		estimate.items, estimate.overhead = allocateToolCosts(costs, estimate.tokens, estimate.incomplete)
	}
	return estimate
}

func (tool encodedTool) hasSchemaObject() bool {
	switch schema := tool.Schema.(type) {
	case json.RawMessage:
		// Marshal checks the syntax; the opening brace rules out absent,
		// null, and non-object values that Marshal would otherwise accept.
		trimmed := bytes.TrimSpace(schema)
		return len(trimmed) > 0 && trimmed[0] == '{'
	case map[string]any:
		return schema != nil
	default:
		return false
	}
}

type toolEncodingCost struct {
	item  ContextToolCost
	bytes int
}

// allocateToolCosts distributes JSON list bytes in name order. The first
// item owns '[', following items own their leading comma, and the last owns
// ']'. Differences of rounded cumulative costs add up to the list cost.
func allocateToolCosts(costs []toolEncodingCost, totalTokens int, incomplete bool) ([]ContextToolCost, int) {
	if len(costs) == 0 {
		return nil, totalTokens
	}
	sort.SliceStable(costs, func(i, j int) bool { return costs[i].item.Name < costs[j].item.Name })
	items := make([]ContextToolCost, 0, len(costs))
	cumulativeBytes, previousTokens := 0, 0
	for i, cost := range costs {
		if !incomplete {
			cumulativeBytes += cost.bytes + 1 // opening bracket or comma
			if i == len(costs)-1 {
				cumulativeBytes++ // closing bracket
			}
			currentTokens := (cumulativeBytes + 2) / 3
			cost.item.Tokens = currentTokens - previousTokens
			previousTokens = currentTokens
		}
		items = append(items, cost.item)
	}
	sortContextToolCosts(items)
	return items, 0
}

func sortContextToolCosts(items []ContextToolCost) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].Tokens != items[j].Tokens {
			return items[i].Tokens > items[j].Tokens
		}
		return items[i].Name < items[j].Name
	})
}

// EstimatedContext includes the effective system, recorded or baseline tool
// definitions, and the request-transformed message estimate. It is never
// labeled as provider-reported usage.
func EstimatedContext(proj *session.Projection, cfg Config) int {
	var flat []session.AgentMessage
	if proj != nil {
		flat = proj.Flat
	}
	replayed := session.ReplaySystem(flat)
	tools := estimateToolDefinitions(projectionHasRecordedTools(proj), replayed, cfg.Tools, nil, false)
	return promptTokens(replayed, cfg) + tools.tokens + transformedMessageTokens(flat)
}

// transformedMessageTokens estimates the request-visible messages: conversion
// first, then the shared API transform once, skipping system messages.
func transformedMessageTokens(flat []session.AgentMessage) int {
	total := 0
	session.VisitMessagesForAPI(session.ConvertToLLM(flat), func(message session.AgentMessage, _ int) {
		if message.Role != "system" {
			total += messageTokens(message)
		}
	})
	return total
}

func anchorIndex(proj *session.Projection, usageEntryID string) int {
	if proj == nil || usageEntryID == "" {
		return -1
	}
	for i := len(proj.Entries) - 1; i >= 0; i-- {
		if entry := proj.Entries[i]; entry != nil && entry.ID() == usageEntryID {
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
	session.VisitMessagesForAPI(session.ConvertToLLM(combined), func(message session.AgentMessage, _ int) {
		if message.Role == "system" {
			return
		}
		if anchorAssistant != nil && message.Role == "assistant" && message.Assistant == anchorAssistant {
			anchorAssistant = nil
			return
		}
		total += messageTokens(message)
	})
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
	if tail, anchored := contextUsageTail(proj, usageEntryID, hasUsage); anchored {
		return addContextTail(usageTokens, tail)
	}
	return EstimatedContext(proj, cfg)
}

// addContextTail caps the estimate so unusually large provider usage plus
// trailing messages cannot wrap to a small or negative context size.
func addContextTail(usage, tail int) int {
	if usage > math.MaxInt-tail {
		return math.MaxInt
	}
	return usage + tail
}

// contextUsageTail resolves the common accounting basis for the footer and
// context panel. A metadata-only view has an anchor but no measured tail.
func contextUsageTail(proj *session.Projection, usageEntryID string, hasUsage bool) (tail int, anchored bool) {
	if !hasUsage {
		return 0, false
	}
	if proj == nil || usageEntryID == "" {
		return 0, true
	}
	if anchor := anchorIndex(proj, usageEntryID); anchor >= 0 {
		return anchorTailTokens(proj, anchor), true
	}
	return 0, false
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
					// tools.ModelResultMaxBytes budgets one block against this estimate.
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
	if checkpointEditSuffix(path, proj) {
		prepared.Disposition = CompactionAlreadyDone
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
		if proj.Entries[previous].Kind == "compaction" || hasCompactionContext(proj.Messages[previous]) {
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

// Projection reads only content. The tags identify the saved checkpoint;
// distinguish an absent tag from an explicitly empty, conflicting ID.
type checkpointToolEdit struct {
	Content  []session.UserContentBlock `json:"content"`
	Overflow *string                    `json:"psiOverflowCheckpoint,omitempty"`
	Eviction *string                    `json:"psiEvictionCheckpoint,omitempty"`
}

func checkpointEditSuffix(path []*session.Entry, proj *session.Projection) bool {
	first := len(path)
	for first > 0 && path[first-1].Kind == "context_edit" {
		first--
	}
	if first == len(path) || first == 0 || path[first-1].Kind != "compaction" || path[first-1].ID() == "" || proj.Entries[0].ID() != path[first-1].ID() {
		return false
	}
	checkpoint := path[first-1].ID()
	retained := make(map[string]bool)
	for i, entry := range proj.Entries {
		if projectedToolResult(proj.Messages[i]) && proj.EditOutcome(entry.ID()) == session.ContextEditReplaced {
			retained[entry.ID()] = true
		}
	}
	for _, entry := range path[first:] {
		edit := entry.ContextEdit
		if edit == nil || !retained[edit.TargetID] {
			return false
		}
		// Projection applies only the last edit per target. A repeated
		// target means the suffix includes a superseded edit.
		delete(retained, edit.TargetID)
		var replacement checkpointToolEdit
		if err := json.Unmarshal(edit.Replacement, &replacement); err != nil || replacement.Content == nil {
			return false
		}
		if (replacement.Overflow == nil && replacement.Eviction == nil) ||
			(replacement.Overflow != nil && *replacement.Overflow != checkpoint) ||
			(replacement.Eviction != nil && *replacement.Eviction != checkpoint) {
			return false
		}
	}
	return true
}

func projectedToolResult(messages []session.AgentMessage) bool {
	return len(messages) == 1 && messages[0].Role == "toolResult" && messages[0].ToolResult != nil
}

// evictionCandidates returns message indexes in write order, before request
// repair can fill missing results. Count stored results even in unsafe groups.
func evictionCandidates(proj *session.Projection, messages []session.AgentMessage, sources []contextSource, keep int) []int {
	cutoff := len(messages)
	for cutoff > 0 && keep > 0 {
		cutoff--
		m := messages[cutoff]
		if m.Role == "toolResult" && m.ToolResult != nil && sources[cutoff].entryKind == "message" {
			keep--
		}
	}
	if cutoff == 0 {
		return nil
	}

	// Validate complete batches even when the cutoff falls inside one.
	var candidates, batch []int
	var newestBatchStart int
	var pending map[string]string
	var valid, matched bool
	closeBatch := func() {
		// Only a batch with a real match can displace the last one. A
		// missing result is not a match, and a duplicate invalidates the
		// whole batch, even if its first result looked valid.
		if valid && matched {
			newestBatchStart = len(candidates)
			if len(pending) == 0 {
				candidates = append(candidates, batch...)
			}
		}
		batch = batch[:0]
		pending = nil
		valid, matched = false, false
	}
	for i, message := range messages {
		switch message.Role {
		case "user":
			closeBatch()
		case "assistant":
			closeBatch()
			a := message.Assistant
			// Like VisitMessagesForAPI, close the prior batch but do not
			// start a new one for calls that failed before execution.
			if a == nil || session.IsFailureAssistant(message) {
				continue
			}
			for _, block := range a.Content {
				if block.Type != "toolCall" {
					continue
				}
				if pending == nil {
					pending = make(map[string]string)
					// Completions can finish with "stop" and still supply
					// tool calls that Loop.run executes and saves.
					completed := a.StopReason == "toolUse" || a.StopReason == "stop"
					valid = completed && sources[i].entryKind == "message" && proj.EditOutcome(sources[i].entryID) == session.ContextEditNone
				}
				call := block.Call
				if call == nil || call.ID == "" || call.Name == "" {
					valid = false
					continue
				}
				if _, duplicate := pending[call.ID]; duplicate {
					valid = false
				}
				pending[call.ID] = call.Name
			}
		case "toolResult":
			result := message.ToolResult
			if result == nil || sources[i].entryKind != "message" {
				valid = false
				continue
			}
			if name, ok := pending[result.ToolCallID]; !ok || name != result.ToolName {
				valid = false
				continue
			}
			delete(pending, result.ToolCallID)
			matched = true
			if i < cutoff {
				batch = append(batch, i)
			}
		}
	}
	closeBatch()
	return candidates[:newestBatchStart]
}

// State changes and earlier edits may have moved the leaf. Check the
// checkpoint at the head of the current projection, not the leaf ID.
func checkpointProjection(ctx context.Context, store *session.Store, checkpoint, operation string) (*session.Projection, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	proj, err := store.Projection()
	if err != nil {
		return nil, err
	}
	if checkpoint == "" || proj == nil || len(proj.Entries) == 0 || proj.Entries[0].Kind != "compaction" || proj.Entries[0].ID() != checkpoint {
		return nil, fmt.Errorf("%s checkpoint is missing from the retained context", operation)
	}
	return proj, nil
}

type appendContextEdit func(string, json.RawMessage) (string, error)

func (edit checkpointToolEdit) appendIfSmaller(ctx context.Context, appendEdit appendContextEdit, id string, original session.AgentMessage) error {
	updated := *original.ToolResult
	updated.Content, updated.Raw = edit.Content, nil
	if messageTokens(session.AgentMessage{Role: "toolResult", ToolResult: &updated}) >= messageTokens(original) {
		return nil
	}
	replacement, err := json.Marshal(edit)
	if err != nil {
		return fmt.Errorf("encode retained tool result replacement: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err = appendEdit(id, replacement)
	return err
}

func evictRetainedToolResults(ctx context.Context, store *session.Store, checkpoint string, keep int, appendEdit appendContextEdit) error {
	proj, err := checkpointProjection(ctx, store, checkpoint, "eviction")
	if err != nil {
		return err
	}
	messages, sources := contextSources(proj)
	for _, i := range evictionCandidates(proj, messages, sources, keep) {
		if err := ctx.Err(); err != nil {
			return err
		}
		id := sources[i].entryID
		original := messages[i]
		result := original.ToolResult
		if result.IsError || result.ToolName == "read_session" || !safeEvictionEntryID(id) || proj.EditOutcome(id) != session.ContextEditNone {
			continue
		}
		length, ok := recordedToolTextLength(result.Content)
		if !ok {
			continue
		}
		text := fmt.Sprintf(`Recorded tool result (%d Unicode scalars). Recover with read_session(action="page", entryId=%q, offset=0).`, length, id)
		short := []session.UserContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: text}}}
		edit := checkpointToolEdit{Content: short, Eviction: &checkpoint}
		if err := edit.appendIfSmaller(ctx, appendEdit, id, original); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func safeEvictionEntryID(id string) bool {
	// Store IDs use four random bytes, with a 16-byte fallback on collisions.
	if len(id) != 8 && len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func recordedToolTextLength(blocks []session.UserContentBlock) (int, bool) {
	if len(blocks) == 0 {
		return 0, false
	}
	// History paging joins recorded text blocks with one LF.
	length := len(blocks) - 1
	for _, block := range blocks {
		if block.Type != "text" || block.Text == nil || block.Image != nil || !utf8.ValidString(block.Text.Text) {
			return 0, false
		}
		length += utf8.RuneCountInString(block.Text.Text)
	}
	return length, true
}

// pruneOverflowToolResults shortens only retained tool results by appending
// branch-local replacements after the committed overflow checkpoint.
func pruneOverflowToolResults(ctx context.Context, store *session.Store, checkpoint, language string) error {
	proj, err := checkpointProjection(ctx, store, checkpoint, "overflow")
	if err != nil {
		return err
	}
	for i, entry := range proj.Entries {
		messages := proj.Messages[i]
		if !projectedToolResult(messages) {
			continue
		}
		original := messages[0]
		short := shortenOverflowText(original.ToolResult, language)
		if short == nil || losesShellSpillNotice(original.ToolResult, short) {
			continue
		}
		edit := checkpointToolEdit{Content: short, Overflow: &checkpoint}
		if err := edit.appendIfSmaller(ctx, store.AppendContextEdit, entry.ID(), original); err != nil {
			return err
		}
	}
	return nil
}

// A context edit can remove a notice without changing Details. Keep only
// links still present in the projected result; never restore a removed link.
func losesShellSpillNotice(result *session.ToolResultMessage, shortened []session.UserContentBlock) bool {
	if result.ToolName != tools.Bash && result.ToolName != tools.PowerShell {
		return false
	}
	var details struct {
		FullOutputPath string `json:"fullOutputPath"`
	}
	if json.Unmarshal(result.Details, &details) != nil || details.FullOutputPath == "" {
		return false
	}
	containsNotice := func(blocks []session.UserContentBlock, notice string) bool {
		for _, b := range blocks {
			if b.Text != nil && strings.Contains(b.Text.Text, notice) {
				return true
			}
		}
		return false
	}
	// Retained output may predate a change of request language.
	for _, language := range []string{config.LanguageEnglish, config.LanguageChinese} {
		notice := strings.TrimPrefix(tools.ShellSpillNotice(details.FullOutputPath, language), "\n\n")
		if containsNotice(result.Content, notice) && !containsNotice(shortened, notice) {
			return true
		}
	}
	return false
}

const (
	overflowTextLimit = 8192
	overflowHeadRunes = 4096
	overflowTailRunes = 1024
	overflowTextGap   = "\n[... tool output omitted after context overflow ...]\n"
)

// shortenOverflowText budgets the text of the whole result, not each block.
// Non-text blocks stay in order and don't count toward the text budget.
func shortenOverflowText(result *session.ToolResultMessage, language string) []session.UserContentBlock {
	content := result.Content
	total := 0
	for _, block := range content {
		if block.Text != nil {
			total += utf8.RuneCountInString(block.Text.Text)
		}
	}
	if total <= overflowTextLimit {
		return nil
	}
	// A gap would make a page's cursor skip text the model never received.
	// Use only the projected payload: prior edits can hide recorded text.
	if result.ToolName == "read_session" {
		var details session.HistoryResult
		if json.Unmarshal(result.Details, &details) != nil {
			return nil
		}
		switch details.Action {
		case session.HistoryActionPage:
			if result.IsError || !details.OK || details.Page == nil || len(content) != 1 || content[0].Text == nil {
				return nil
			}
			return shortenOverflowPage(*details.Page, content[0].Text.Text)
		case session.HistoryActionRead, session.HistoryActionList, session.HistoryActionSearch:
			if details.Page != nil {
				return nil
			}
		default:
			return nil
		}
	}
	tailStart := total - overflowTailRunes
	var short []session.UserContentBlock
	var start int
	gapAdded := false
	for _, block := range content {
		if block.Text == nil {
			short = append(short, block)
			continue
		}
		text := block.Text.Text
		end := start + utf8.RuneCountInString(text)
		if text == "" || end <= overflowHeadRunes || start >= tailStart {
			short = append(short, block)
		} else {
			head := text[:runeByteIndex(text, max(0, overflowHeadRunes-start))]
			tail := text[runeByteIndex(text, tailStart-start):]
			gap := ""
			if !gapAdded {
				gap = batchResultCatalog.Text(language == config.LanguageChinese, "overflow-gap")
				gapAdded = true
			}
			if kept := head + gap + tail; kept != "" {
				short = append(short, session.UserContentBlock{Type: "text", Text: &session.TextContent{Type: "text", Text: kept}})
			}
		}
		start = end
	}
	return short
}

func shortenOverflowPage(page session.HistoryPage, text string) []session.UserContentBlock {
	payload, ok := strings.CutPrefix(text, page.Header())
	if !ok || strings.TrimSpace(page.EntryID) == "" || page.Offset < 0 || !utf8.ValidString(payload) {
		return nil
	}
	end := page.Total
	if page.NextOffset != nil {
		end = *page.NextOffset
		if end >= page.Total {
			return nil
		}
	}
	if end <= page.Offset || end-page.Offset != utf8.RuneCountInString(payload) {
		return nil
	}

	// Even a final page needs a numeric cursor after the cut. Reserve enough
	// digits for the largest possible offset before selecting the prefix.
	page.NextOffset = &page.Total
	keep := overflowHeadRunes + overflowTailRunes - utf8.RuneCountInString(page.Header())
	if keep <= 0 || keep >= end-page.Offset {
		return nil
	}
	next := page.Offset + keep
	page.NextOffset = &next
	prefix := page.Header() + payload[:runeByteIndex(payload, keep)]
	return []session.UserContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: prefix}}}
}

// runeByteIndex returns the byte boundary after at most n Unicode code points.
func runeByteIndex(s string, n int) int {
	for i := range s {
		if n == 0 {
			return i
		}
		n--
	}
	return len(s)
}

// recoveryOmissionSuffix mirrors Pi's special cut adjustment for a closed
// context-invisible suffix of abandoned assistant attempts and their omission edits.
func recoveryOmissionSuffix(proj *session.Projection, cut, end int, exceededBudget bool) bool {
	if !exceededBudget || cut+1 >= end {
		return false
	}
	omittedIDs := map[string]bool{}
	hasOmittedAssistant := false
	for i := cut + 1; i < end; i++ {
		entry := proj.Entries[i]
		if entry.Kind == "compaction" {
			return false
		}
		if entry.Kind == "context_edit" || !hasCompactionContext(session.EntryToContextMessages(entry)) {
			continue
		}
		if hasCompactionContext(proj.Messages[i]) {
			return false
		}
		omittedIDs[entry.ID()] = true
		if entry.Kind == "message" && entry.Message != nil && entry.Message.Message.Assistant != nil {
			hasOmittedAssistant = true
		}
	}
	if !hasOmittedAssistant {
		return false
	}
	for _, entry := range proj.Entries[cut+1 : end] {
		edit := entry.ContextEdit
		if entry.Kind == "context_edit" && edit != nil && len(edit.Replacement) > 0 && string(edit.Replacement) != "null" && !omittedIDs[edit.TargetID] {
			return false
		}
	}
	return true
}

func hasCompactionContext(messages []session.AgentMessage) bool {
	for _, message := range messages {
		if !message.System.IsMCPAttributionUpdate() {
			return true
		}
	}
	return false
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

// MiniKeepBudget is the cut budget for /minicompact. It targets half the
// projected context before any tool-result edits, within the available headroom.
// Small sessions and windows with insufficient headroom fall back to
// the normal retained budget instead of compacting harder than /compact.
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
