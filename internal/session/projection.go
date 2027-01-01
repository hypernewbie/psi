package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
)

const (
	CompactionPrefix = "The conversation history before this point was compacted into the following following summary:\n\n<summary>\n"
	CompactionSuffix = "\n</summary>"
	BranchPrefix     = "The following is a summary of a branch that this conversation came back from:\n\n<summary>\n"
	BranchSuffix     = "</summary>"
)

// Correct prefixes per pinned messages.ts (no duplicated word).
const (
	compactionSummaryPrefix = "The conversation history before this point was compacted into the following summary:\n\n<summary>\n"
	compactionSummarySuffix = "\n</summary>"
	branchSummaryPrefix     = "The following is a summary of a branch that this conversation came back from:\n\n<summary>\n"
	branchSummarySuffix     = "</summary>"
)

// BuildPath walks parent links from leafID (or last entry) to the root and
// returns the active path in chronological order. Sibling branches are excluded.
// Errors on duplicate IDs (caller validates), missing parents, and cycles.
func BuildPath(entries []*Entry, leafID string) ([]*Entry, error) {
	byID := make(map[string]*Entry, len(entries))
	for _, e := range entries {
		id := e.ID()
		if _, dup := byID[id]; dup {
			return nil, fmt.Errorf("duplicate entry id %q", id)
		}
		byID[id] = e
	}
	return buildPathByID(byID, entries, leafID)
}

// buildPathByID walks an already-built identity map. Store keeps byID current,
// so metadata-only paths do not rebuild a full map on every footer/activation.
func buildPathByID(byID map[string]*Entry, entries []*Entry, leafID string) ([]*Entry, error) {
	var path []*Entry
	err := walkParents(byID, entries, leafID, map[string]bool{}, func(entry *Entry) {
		path = append(path, entry)
	})
	if err != nil {
		return nil, err
	}
	slices.Reverse(path)
	return path, nil
}

// walkParents visits entries from leaf to root. A non-nil seen set records
// membership; a nil seen set only validates the chain and bounds visits by
// the unique indexed IDs. Membership alone needs no visitor. Callers must
// discard partial results when the parent chain is invalid.
func walkParents(byID map[string]*Entry, entries []*Entry, leafID string, seen map[string]bool, visit func(*Entry)) error {
	var leaf *Entry
	if leafID != "" {
		var ok bool
		leaf, ok = byID[leafID]
		if !ok {
			return fmt.Errorf("leaf id %q not found", leafID)
		}
	} else if len(entries) > 0 {
		leaf = entries[len(entries)-1]
	} else {
		return nil
	}
	cur := leaf
	visited := 0
	for cur != nil {
		id := cur.ID()
		if seen == nil {
			if visited >= len(byID) {
				return fmt.Errorf("parent cycle at entry %q", id)
			}
			visited++
		} else {
			if seen[id] {
				return fmt.Errorf("parent cycle at entry %q", id)
			}
			seen[id] = true
		}
		if visit != nil {
			visit(cur)
		}
		pid := cur.ParentID()
		if pid == nil || *pid == "" {
			break
		}
		parent, ok := byID[*pid]
		if !ok {
			return fmt.Errorf("missing parent %q for entry %q", *pid, id)
		}
		cur = parent
	}
	return nil
}

// ModelState is the restored provider/model + thinking level.
type ModelState struct {
	ThinkingLevel string
	Provider      string
	ModelID       string
	HasModel      bool
}

// RestoreModelState scans the active path for thinking-level and model changes.
// Assistant message metadata acts as model signal (latest wins), matching Pi.
func RestoreModelState(path []*Entry) ModelState {
	st := ModelState{ThinkingLevel: "off"}
	for _, e := range path {
		switch e.Kind {
		case "thinking_level_change":
			st.ThinkingLevel = e.ThinkingLevelChange.ThinkingLevel
		case "model_change":
			st.Provider = e.ModelChange.Provider
			st.ModelID = e.ModelChange.ModelID
			st.HasModel = true
		case "message":
			if e.Message.Message.Assistant != nil {
				a := e.Message.Message.Assistant
				if a.Provider != "" && a.Model != "" {
					st.Provider = a.Provider
					st.ModelID = a.Model
					st.HasModel = true
				}
			}
		}
	}
	return st
}

// ContextTokens matches Pi's calculateContextTokens: native totalTokens wins,
// otherwise sum the component counters.
func ContextTokens(u Usage) int {
	tokens := u.Input + u.Output + u.CacheRead + u.CacheWrite
	if u.TotalTokens > 0 {
		tokens = u.TotalTokens
	}
	// Out-of-range float-to-int conversions are platform dependent. Keep
	// oversized usage above the compaction threshold, not a negative count.
	if tokens >= float64(math.MaxInt) {
		return math.MaxInt
	}
	if tokens > 0 {
		return int(tokens)
	}
	return 0
}

// EntryToContextMessages projects one entry to model-visible messages.
// Returns empty for state-only entries. Mirrors sessionEntryToContextMessages.
func EntryToContextMessages(e *Entry) []AgentMessage {
	switch e.Kind {
	case "message":
		m := e.Message.Message
		if m.User != nil && len(m.User.SkillBlocks) > 0 {
			prompt := *m.User
			prompt.SkillBlocks, prompt.Raw = nil, nil
			if prompt.Content == nil {
				prompt.Content = []UserContentBlock{}
			}
			out := make([]AgentMessage, 1, 1+len(m.User.SkillBlocks))
			out[0] = AgentMessage{Role: "user", User: &prompt}
			for _, block := range m.User.SkillBlocks {
				out = append(out, AgentMessage{Role: "user", User: &UserMessage{
					Role: "user", Content: block, Timestamp: prompt.Timestamp,
				}})
			}
			return out
		}
		// Normalize legacy null content (old sessions / hand-edited files).
		switch {
		case m.System != nil && m.System.Content == nil:
			cp := *m.System
			cp.Content = ""
			return []AgentMessage{{Role: "system", System: &cp}}
		case m.User != nil && m.User.Content == nil:
			cp := *m.User
			cp.Content = []UserContentBlock{}
			// Preserve raw? content normalized; keep raw nil so marshal uses struct.
			out := cp
			out.Raw = nil
			return []AgentMessage{{Role: "user", User: &out}}
		case m.Assistant != nil && m.Assistant.Content == nil:
			cp := *m.Assistant
			cp.Content = []ContentBlock{}
			out := cp
			out.Raw = nil
			return []AgentMessage{{Role: "assistant", Assistant: &out}}
		case m.ToolResult != nil && m.ToolResult.Content == nil:
			cp := *m.ToolResult
			cp.Content = []UserContentBlock{}
			out := cp
			out.Raw = nil
			return []AgentMessage{{Role: "toolResult", ToolResult: &out}}
		}
		return []AgentMessage{m}
	case "custom_message":
		cm := e.CustomMessage
		ts := parseTimeMillis(cm.Timestamp)
		return []AgentMessage{{Role: "custom", Custom: &CustomMessage{
			Role: "custom", CustomType: cm.CustomType, Content: cm.Content,
			Display: cm.Display, Details: cm.Details, Timestamp: ts,
		}}}
	case "branch_summary":
		bs := e.BranchSummary
		ts := parseTimeMillis(bs.Timestamp)
		from := bs.FromID
		return []AgentMessage{{Role: "branchSummary", BranchSummary: &BranchSummaryMessage{
			Role: "branchSummary", Summary: bs.Summary, FromID: &from, Timestamp: ts,
		}}}
	case "compaction":
		c := e.Compaction
		ts := parseTimeMillis(c.Timestamp)
		var out []AgentMessage
		if c.SystemMessage != nil {
			out = append(out, AgentMessage{Role: "system", System: c.SystemMessage})
		}
		out = append(out, AgentMessage{Role: "compactionSummary", CompactionSummary: &CompactionSummaryMessage{
			Role: "compactionSummary", Summary: c.Summary, TokensBefore: c.TokensBefore, Timestamp: ts,
		}})
		return out
	default:
		return nil
	}
}

// BuildContextEntries returns the compaction-aware active entry list.
// The latest compaction on the path contributes its checkpoint + summary,
// followed by kept entries starting at firstKeptEntryId and entries after it.
// Older compactions inside the retained range contribute no duplicate summary.
func BuildContextEntries(path []*Entry) []*Entry {
	latest := -1
	for i, e := range path {
		if e.Kind == "compaction" {
			latest = i
		}
	}
	if latest < 0 {
		return path
	}
	comp := path[latest].Compaction
	var out []*Entry
	out = append(out, path[latest])
	found := false
	for i := 0; i < latest; i++ {
		e := path[i]
		if e.ID() == comp.FirstKeptEntryID {
			found = true
		}
		if found {
			// System declarations before the compaction boundary are superseded
			// by the compaction system checkpoint; skip them (Pi semantics).
			if e.Kind == "message" && e.Message.Message.System != nil {
				continue
			}
			out = append(out, e)
		}
	}
	out = append(out, path[latest+1:]...)
	return out
}

// Projection is the provenance-preserving model context.
type Projection struct {
	// Entries parallels BuildContextEntries output; Messages[i] is that entry's
	// contribution after context edits (empty for state-only/omitted).
	Entries  []*Entry
	Messages [][]AgentMessage
	// Flattened model-visible messages.
	Flat  []AgentMessage
	State ModelState

	generation   uint64
	editOutcomes map[string]ContextEditOutcome
}

// Generation identifies one store-built append lineage. A zero value marks a
// snapshot that did not come from a Store projection build.
func (p *Projection) Generation() uint64 {
	if p == nil {
		return 0
	}
	return p.generation
}

// ContextEditOutcome describes what the latest edit did to a projected target.
type ContextEditOutcome uint8

const (
	ContextEditNone ContextEditOutcome = iota
	ContextEditOmitted
	ContextEditReplaced
	ContextEditIgnored
)

// EditOutcome reports the outcome for a target entry, or ContextEditNone if
// there is no edit or the target is outside this projection.
func (p *Projection) EditOutcome(targetID string) ContextEditOutcome {
	if p == nil {
		return ContextEditNone
	}
	return p.editOutcomes[targetID]
}

// BuildProjection applies context edits (latest wins) over compaction-aware entries.
func BuildProjection(path []*Entry) *Projection {
	return projectEntries(BuildContextEntries(path), RestoreModelState(path))
}

func projectEntries(ctxEntries []*Entry, state ModelState) *Projection {
	edits := map[string]*ContextEditEntry{}
	for _, e := range ctxEntries {
		if e.Kind == "context_edit" {
			edits[e.ContextEdit.TargetID] = e.ContextEdit
		}
	}
	p := &Projection{State: state}
	for idx, e := range ctxEntries {
		msgs := EntryToContextMessages(e)
		// Only the newest compaction contributes checkpoint+summary.
		if e.Kind == "compaction" && idx > 0 {
			// Older retained compaction: find whether this is the latest.
			// Since ctxEntries[0] is the latest, any later compaction is older.
			msgs = nil
		}
		if edit, ok := edits[e.ID()]; ok {
			var outcome ContextEditOutcome
			msgs, outcome = applyEdit(msgs, edit)
			if p.editOutcomes == nil {
				p.editOutcomes = make(map[string]ContextEditOutcome)
			}
			p.editOutcomes[e.ID()] = outcome
		}
		p.Entries = append(p.Entries, e)
		p.Messages = append(p.Messages, msgs)
		p.Flat = append(p.Flat, msgs...)
	}
	return p
}

func applyEdit(msgs []AgentMessage, edit *ContextEditEntry) ([]AgentMessage, ContextEditOutcome) {
	// Imported edits can target state-only entries or older checkpoints.
	// Without a contribution there is nothing to replace or omit.
	if len(msgs) == 0 {
		return msgs, ContextEditIgnored
	}
	if len(edit.Replacement) == 0 || string(edit.Replacement) == "null" {
		return nil, ContextEditOmitted
	}
	var rep struct {
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(edit.Replacement, &rep); err != nil {
		return msgs, ContextEditIgnored
	}
	if first := msgs[0]; first.User != nil && len(msgs) > 1 {
		// Replacing the authored text makes its captured instructions obsolete.
		if replaced, ok := replaceContent(first, rep.Content); ok {
			return []AgentMessage{replaced}, ContextEditReplaced
		}
		return msgs, ContextEditIgnored
	}
	var asString string
	isString := json.Unmarshal(rep.Content, &asString) == nil
	out := make([]AgentMessage, 0, len(msgs))
	outcome := ContextEditIgnored
	for _, m := range msgs {
		content := rep.Content
		if isString && (m.Role == "assistant" || m.Role == "toolResult") {
			// These roles require an array of content blocks.
			content, _ = json.Marshal([]map[string]string{{"type": "text", "text": asString}})
		}
		replaced, applied := replaceContent(m, content)
		if applied {
			outcome = ContextEditReplaced
		}
		out = append(out, replaced)
	}
	return out, outcome
}

// replaceContent preserves message metadata and reports whether it accepted
// the replacement, even when the replacement has the same content.
func replaceContent(m AgentMessage, raw json.RawMessage) (AgentMessage, bool) {
	switch m.Role {
	case "user":
		if m.User == nil {
			break
		}
		cp := *m.User
		cp.Raw = nil
		var blocks []UserContentBlock
		if json.Unmarshal(raw, &blocks) == nil {
			cp.Content = blocks
			return AgentMessage{Role: "user", User: &cp}, true
		}
		var text string
		if json.Unmarshal(raw, &text) == nil {
			cp.Content = text
			return AgentMessage{Role: "user", User: &cp}, true
		}
	case "custom":
		if m.Custom == nil {
			break
		}
		cp := *m.Custom
		cp.Raw = nil
		var text string
		if json.Unmarshal(raw, &text) == nil {
			cp.Content = text
			return AgentMessage{Role: "custom", Custom: &cp}, true
		}
		var content any
		if json.Unmarshal(raw, &content) == nil {
			cp.Content = content
			return AgentMessage{Role: "custom", Custom: &cp}, true
		}
	case "assistant":
		if m.Assistant == nil {
			break
		}
		var blocks []ContentBlock
		if json.Unmarshal(raw, &blocks) == nil {
			cp := *m.Assistant
			cp.Raw, cp.Content = nil, blocks
			return AgentMessage{Role: "assistant", Assistant: &cp}, true
		}
	case "toolResult":
		if m.ToolResult == nil {
			break
		}
		var blocks []UserContentBlock
		if json.Unmarshal(raw, &blocks) == nil {
			cp := *m.ToolResult
			cp.Raw, cp.Content = nil, blocks
			return AgentMessage{Role: "toolResult", ToolResult: &cp}, true
		}
	}
	return m, false
}

// ConvertToLLM maps agent messages (including historical custom types) to
// LLM-compatible messages. Mirrors convertToLlm in messages.ts.
func ConvertToLLM(msgs []AgentMessage) []AgentMessage {
	out := make([]AgentMessage, 0, len(msgs))
	for _, m := range msgs {
		switch m.Role {
		case "bashExecution":
			b := m.BashExecution
			if b == nil {
				continue
			}
			if b.ExcludeFromContext != nil && *b.ExcludeFromContext {
				continue
			}
			out = append(out, AgentMessage{Role: "user", User: &UserMessage{
				Role: "user", Content: bashExecutionToText(b), Timestamp: b.Timestamp,
			}})
		case "custom":
			c := m.Custom
			if c == nil {
				continue
			}
			var content any
			if s, ok := c.Content.(string); ok {
				content = []UserContentBlock{{Type: "text", Text: &TextContent{Type: "text", Text: s}}}
			} else {
				content = c.Content
			}
			out = append(out, AgentMessage{Role: "user", User: &UserMessage{
				Role: "user", Content: content, Timestamp: c.Timestamp,
			}})
		case "branchSummary":
			b := m.BranchSummary
			if b == nil {
				continue
			}
			out = append(out, AgentMessage{Role: "user", User: &UserMessage{
				Role:      "user",
				Content:   branchSummaryPrefix + b.Summary + branchSummarySuffix,
				Timestamp: b.Timestamp,
			}})
		case "compactionSummary":
			c := m.CompactionSummary
			if c == nil {
				continue
			}
			out = append(out, AgentMessage{Role: "user", User: &UserMessage{
				Role:      "user",
				Content:   compactionSummaryPrefix + c.Summary + compactionSummarySuffix,
				Timestamp: c.Timestamp,
			}})
		case "system", "user", "assistant", "toolResult":
			out = append(out, m)
		default:
			// Unknown context-producing role: refuse is handled by CheckContinuable;
			// ConvertToLLM drops nothing silently for known-safe metadata, but
			// unknown roles are filtered here only after an explicit safety check.
			// Keep behavior strict: drop with no silent instruction injection.
			continue
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func bashExecutionToText(b *BashExecutionMessage) string {
	var sb strings.Builder
	sb.WriteString("Ran `" + b.Command + "`\n")
	if b.Output != "" {
		sb.WriteString("```\n" + b.Output + "\n```")
	} else {
		sb.WriteString("(no output)")
	}
	if b.Cancelled {
		sb.WriteString("\n\n(command cancelled)")
	} else if b.ExitCode != nil && *b.ExitCode != 0 {
		sb.WriteString(fmt.Sprintf("\n\nCommand exited with code %d", *b.ExitCode))
	}
	if b.Truncated {
		if b.FullOutputPath != nil {
			sb.WriteString("\n\n[Output truncated. Full output: " + *b.FullOutputPath + "]")
		} else {
			sb.WriteString("\n\n[Output truncated]")
		}
	}
	return sb.String()
}

// CheckContinuable refuses continuation when the projected context contains
// unsafe unknown roles or unresolved deferred/background state.
func CheckContinuable(flat []AgentMessage, entries []*Entry) error {
	for _, m := range flat {
		if err := checkContent(m); err != nil {
			return err
		}
		switch m.Role {
		case "system", "user", "assistant", "toolResult",
			"bashExecution", "custom", "branchSummary", "compactionSummary":
			// known
		default:
			return fmt.Errorf("unsupported context role %q: refuse lossy continuation", m.Role)
		}
	}
	// Deferred/background runtime state is preserved but refuses continuation.
	for _, e := range entries {
		if e.Kind == "message" && e.Message != nil && e.Message.Message.Assistant != nil {
			if e.deferred {
				return fmt.Errorf("session contains deferred/background runtime state: refuse continuation")
			}
			// Assistant Raw may carry deferred handles; detect via raw JSON.
			var probe struct {
				Message struct {
					Deferred *json.RawMessage `json:"deferred"`
				} `json:"message"`
			}
			if err := json.Unmarshal(e.Raw, &probe); err == nil && probe.Message.Deferred != nil {
				return fmt.Errorf("session contains deferred/background runtime state: refuse continuation")
			}
		}
	}
	return nil
}

// CheckContinuableMetadata is the activation-time continuation check over
// BuildContextEntries output (latest compaction first). It reads only indexed
// metadata: roles, content block types, assistant stop reasons, deferred
// markers, and context edits. A null edit drops the target's messages exactly
// as applyEdit does; a non-null edit repairs only editable roles.
func CheckContinuableMetadata(entries []*Entry) error {
	edits := map[string]*ContextEditEntry{}
	latestCompaction := -1
	for i, e := range entries {
		if e.ContextEdit != nil {
			edits[e.ContextEdit.TargetID] = e.ContextEdit
		}
		// BuildContextEntries places the latest checkpoint first; any later
		// compaction is an older retained entry with no model-visible messages.
		if e.Kind == "compaction" && latestCompaction < 0 {
			latestCompaction = i
		}
	}
	for i, e := range entries {
		if e.ContextEdit != nil {
			continue
		}
		// Older retained compactions contribute no messages to the projection;
		// only the latest checkpoint and summary are model-visible.
		if e.Kind == "compaction" && i != latestCompaction {
			continue
		}
		issue := e.contentIssue
		if edit, ok := edits[e.ID()]; ok {
			if replaced, replacementIssue := replacementContinuationIssue(e, edit.Replacement); replaced {
				issue = replacementIssue
			}
		}
		if issue != "" {
			return errors.New(issue)
		}
		if e.deferred {
			return errors.New("session contains deferred/background runtime state: refuse continuation")
		}
	}
	return nil
}

// replacementContinuationIssue mirrors applyEdit/replaceContent normalization.
// It reports whether the edit actually replaces the target and, if so, whether
// the replacement payload itself is unsafe. A structurally invalid replacement
// leaves the original content in place, so the caller keeps the original issue.
func replacementContinuationIssue(e *Entry, replacement json.RawMessage) (bool, string) {
	if len(replacement) == 0 || string(replacement) == "null" {
		return true, ""
	}
	role := ""
	switch e.Kind {
	case "message":
		if e.Message == nil {
			return false, ""
		}
		role = e.Message.Message.Role
	case "custom_message":
		role = "custom"
	default:
		return false, ""
	}
	switch role {
	case "user", "custom", "assistant", "toolResult":
	default:
		return false, ""
	}
	if role == "assistant" && e.Message.Message.Assistant != nil {
		switch e.Message.Message.Assistant.StopReason {
		case "deferred", "pending":
			return true, "unfinished/deferred assistant response: refuse continuation"
		}
	}
	var rep struct {
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(replacement, &rep); err != nil {
		return false, ""
	}
	var asString string
	isString := json.Unmarshal(rep.Content, &asString) == nil
	switch role {
	case "user":
		var blocks []UserContentBlock
		if json.Unmarshal(rep.Content, &blocks) == nil {
			return true, metadataContentIssue(rep.Content, "user")
		}
		if isString {
			return true, ""
		}
	case "custom":
		if isString {
			return true, ""
		}
		var value any
		if json.Unmarshal(rep.Content, &value) == nil {
			return true, metadataContentIssue(rep.Content, "custom")
		}
	case "assistant":
		if isString {
			return true, ""
		}
		var blocks []ContentBlock
		if json.Unmarshal(rep.Content, &blocks) == nil {
			return true, metadataContentIssue(rep.Content, "assistant")
		}
	case "toolResult":
		if isString {
			return true, ""
		}
		var blocks []UserContentBlock
		if json.Unmarshal(rep.Content, &blocks) == nil {
			return true, metadataContentIssue(rep.Content, "toolResult")
		}
	}
	return false, ""
}

// UnresolvedToolCalls returns assistant tool calls without matching results.
// Callers must not automatically rerun uncertain side effects.
func UnresolvedToolCalls(flat []AgentMessage) []ToolCall {
	results := map[string]bool{}
	for _, m := range flat {
		if m.Role == "toolResult" && m.ToolResult != nil {
			results[m.ToolResult.ToolCallID] = true
		}
	}
	var missing []ToolCall
	for _, m := range flat {
		if m.Role == "assistant" && m.Assistant != nil {
			for _, b := range m.Assistant.Content {
				if b.Type == "toolCall" && b.Call != nil {
					if !results[b.Call.ID] {
						missing = append(missing, *b.Call)
					}
				}
			}
		}
	}
	sort.Slice(missing, func(i, j int) bool { return missing[i].ID < missing[j].ID })
	return missing
}

// EffectiveSystem describes replayed prompt + tool state (Step 25).
type EffectiveSystem struct {
	Content    string
	Tools      []Tool
	Checkpoint *SystemMessage
}

// SystemBasePart is one legacy content contribution and its input index.
type SystemBasePart struct {
	Text   string
	Source int
}

// SystemReplayOrigins pairs the replayed parts with input indices. The writer
// maps include final removals. LastToolDeclaration tracks the latest recorded
// declaration, excluding local attribution updates, or -1 if there is none.
type SystemReplayOrigins struct {
	BaseParts           []SystemBasePart
	SectionWriters      map[string]int
	ToolWriters         map[string]int
	LastToolDeclaration int
}

// ReplaySystem folds system messages in order: content appends, sections
// replace/remove by name, toolsAdded/toolsRemoved change the tool set.
func ReplaySystem(msgs []AgentMessage) EffectiveSystem {
	return replaySystem(msgs, nil)
}

// ReplaySystemWithOrigins runs the same fold and also records who wrote each part.
func ReplaySystemWithOrigins(msgs []AgentMessage) (EffectiveSystem, SystemReplayOrigins) {
	origins := SystemReplayOrigins{
		SectionWriters:      make(map[string]int),
		ToolWriters:         make(map[string]int),
		LastToolDeclaration: -1,
	}
	replayed := replaySystem(msgs, &origins)
	return replayed, origins
}

func replaySystem(msgs []AgentMessage, origins *SystemReplayOrigins) EffectiveSystem {
	var content []string
	sections := map[string]*string{}
	tools := map[string]Tool{}
	var mcpToolServers map[string]string
	var timestamp int64
	for source, m := range msgs {
		if m.Role != "system" || m.System == nil {
			continue
		}
		s := m.System
		if timestamp == 0 {
			timestamp = s.Timestamp
		}
		if blocks, err := UserBlocks(s.Content); err == nil {
			var text []string
			for _, b := range blocks {
				if b.Text != nil {
					text = append(text, b.Text.Text)
				}
			}
			if t := strings.Join(text, "\n"); t != "" {
				content = append(content, t)
				if origins != nil {
					origins.BaseParts = append(origins.BaseParts, SystemBasePart{Text: t, Source: source})
				}
			}
		}
		for name, value := range s.Sections {
			if origins != nil {
				origins.SectionWriters[name] = source
			}
			if value == nil {
				delete(sections, name)
			} else {
				sections[name] = value
			}
		}
		if origins != nil && s.HasDeclarationFields() && !s.IsMCPAttributionUpdate() {
			origins.LastToolDeclaration = source
		}
		// Pi removes first, then adds, so a changed declaration can use both.
		for _, r := range s.ToolsRemoved {
			if r.Name != nil {
				delete(tools, *r.Name)
				delete(mcpToolServers, *r.Name)
				if origins != nil {
					origins.ToolWriters[*r.Name] = source
				}
			}
		}
		for _, t := range s.ToolsAdded {
			tools[t.Name] = t
			// A redeclaration without provenance must not inherit a server.
			delete(mcpToolServers, t.Name)
			if origins != nil {
				origins.ToolWriters[t.Name] = source
			}
		}
		for name, server := range s.MCPToolServers {
			if _, declared := tools[name]; !declared {
				continue
			}
			if server == "" {
				delete(mcpToolServers, name)
				continue
			}
			if mcpToolServers == nil {
				mcpToolServers = make(map[string]string)
			}
			mcpToolServers[name] = server
		}
	}
	base := strings.Join(content, "\n\n")
	parts := []string{}
	if base != "" {
		parts = append(parts, base)
	}
	for _, name := range OrderedSectionNames(sections) {
		if *sections[name] != "" {
			parts = append(parts, *sections[name])
		}
	}
	var names []string
	for n := range tools {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []Tool
	for _, n := range names {
		out = append(out, tools[n])
	}
	checkpoint := &SystemMessage{Role: "system", Content: base, Sections: sections, ToolsAdded: out, Timestamp: timestamp, MCPToolServers: mcpToolServers}
	return EffectiveSystem{Content: strings.Join(parts, "\n\n"), Tools: out, Checkpoint: checkpoint}
}
