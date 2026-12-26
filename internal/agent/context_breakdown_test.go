package agent

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/mcp"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
)

func breakdownStore(t *testing.T) *session.Store {
	t.Helper()
	store, err := session.New(session.OpenOptions{Cwd: "/tmp/ws", Persist: false})
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func breakdownAppend(t *testing.T, store *session.Store, message session.AgentMessage) string {
	t.Helper()
	id, err := store.AppendMessage(message)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func breakdownSnapshot(t *testing.T, store *session.Store) *session.ContextSnapshot {
	t.Helper()
	snapshot, err := store.ContextSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func breakdownSystem(t *testing.T, store *session.Store, sections map[string]*string, added []session.Tool, removed []session.ToolReference) {
	t.Helper()
	breakdownAppend(t, store, session.AgentMessage{Role: "system", System: &session.SystemMessage{
		Role: "system", Content: "", Sections: sections, ToolsAdded: added, ToolsRemoved: removed,
	}})
}

func breakdownUser(t *testing.T, store *session.Store, content any) string {
	t.Helper()
	return breakdownAppend(t, store, session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: content}})
}

func breakdownUsageAssistant(t *testing.T, store *session.Store, usage int, content ...session.ContentBlock) string {
	t.Helper()
	return breakdownAppend(t, store, session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
		Role: "assistant", StopReason: "toolUse", Usage: session.Usage{TotalTokens: float64(usage)}, Content: content,
	}})
}

func categorySum(b ContextBreakdownResult) int {
	total := 0
	for _, item := range b.Categories {
		total += item.Tokens
	}
	return total
}

func TestContextBreakdownKeepsSavedMCPServerUntilNextRequest(t *testing.T) {
	cwd := t.TempDir()
	store, err := session.New(session.OpenOptions{Cwd: cwd, SessionDir: t.TempDir(), Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	firstUser := breakdownUser(t, store, "Use the lookup tool.")
	const name = "mcp__doc_tools__lookup"
	catalog := mcp.Snapshot{Tools: []mcp.Tool{{Name: name, Server: "doc-tools", Schema: map[string]any{"type": "object"}}}}
	cfg := Config{Model: provider.ModelMeta{API: "openai-responses"}, Tools: catalog.Definitions()}
	if err := (&Loop{store: store}).syncConfiguration(breakdownSnapshot(t, store).Projection, cfg); err != nil {
		t.Fatal(err)
	}
	reopen := func() *session.Store {
		t.Helper()
		loaded, err := session.OpenFile(store.File(), cwd, true)
		if err != nil {
			t.Fatal(err)
		}
		return loaded
	}
	reopened := reopen()
	// A replacement catalog can publish the same sanitized tool name for a
	// different server. Until syncConfiguration runs, saved attribution wins.
	catalog.Tools[0].Server = "doc_tools"
	cfg.Tools = catalog.Definitions()
	before := breakdownSnapshot(t, reopened)
	oldCost := ContextBreakdown(before, cfg)
	if len(oldCost.Tools) != 1 || oldCost.Tools[0].MCPServer != "doc-tools" || oldCost.Tools[0].EntryID == "" {
		t.Fatalf("reopened declaration lost its original server or writer: %+v", oldCost.Tools)
	}
	if err := (&Loop{store: reopened}).syncConfiguration(before.Projection, cfg); err != nil {
		t.Fatal(err)
	}
	reopened = reopen()
	after := breakdownSnapshot(t, reopened)
	newCost := ContextBreakdown(after, cfg)
	if len(newCost.Tools) != 1 || newCost.Tools[0].MCPServer != "doc_tools" {
		t.Fatalf("the next request did not record the replacement server: %+v", newCost.Tools)
	}
	plainTool := cfg.Tools[0]
	plainTool.MCPServer = ""
	plainCost := EstimatedContext(nil, Config{Tools: []provider.ToolDef{plainTool}})
	if oldCost.ToolDefinitions != plainCost || newCost.ToolDefinitions != plainCost || oldCost.CompositionTotal != newCost.CompositionTotal {
		t.Fatalf("server name changed the estimates: tools before=%d after=%d without server=%d, composition before=%d after=%d", oldCost.ToolDefinitions, newCost.ToolDefinitions, plainCost, oldCost.CompositionTotal, newCost.CompositionTotal)
	}
	requestJSON := func(snapshot *session.ContextSnapshot) string {
		t.Helper()
		req, err := (&Loop{}).buildRequest(session.ConvertToLLM(snapshot.Projection.Flat), snapshot.Projection, cfg)
		if err != nil {
			t.Fatal(err)
		}
		payload, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		return string(payload)
	}
	if old, new := requestJSON(before), requestJSON(after); old != new {
		t.Fatalf("server-only change altered the Responses request:\nbefore: %s\nafter: %s", old, new)
	}
	if newCost.Tools[0].EntryID != oldCost.Tools[0].EntryID {
		t.Fatalf("server-only change replaced the tool declaration writer: %+v", newCost.Tools)
	}
	update := ContextHiddenEntry{EntryID: reopened.LeafID(), Reason: ContextHiddenState, Kind: "MCP attribution update"}
	if !slices.Contains(newCost.HiddenEntries, update) {
		t.Fatalf("hidden entries = %+v; want the local attribution update %+v", newCost.HiddenEntries, update)
	}
	checkpoint := session.ReplaySystem(after.Projection.Flat).Checkpoint
	checkpointID, err := reopened.AppendCompaction("Lookup summary", firstUser, 100, checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	checkpointCost := ContextBreakdown(breakdownSnapshot(t, reopen()), cfg)
	if len(checkpointCost.Tools) != 1 || checkpointCost.Tools[0].MCPServer != "doc_tools" ||
		checkpointCost.Tools[0].EntryID != checkpointID || !checkpointCost.Tools[0].Checkpoint {
		t.Fatalf("reopened checkpoint lost the server attribution: %+v", checkpointCost.Tools)
	}
}

func TestCompactionCutIgnoresMCPServerName(t *testing.T) {
	store := breakdownStore(t)
	breakdownUser(t, store, "Keep this earlier turn.")
	const name = "mcp__docs__lookup"
	params := json.RawMessage(`{"type":"object"}`)
	cfg := Config{Tools: []provider.ToolDef{{Name: name, Schema: map[string]any{"type": "object"}, MCPServer: "documentation-server"}}}
	if err := (&Loop{store: store}).syncConfiguration(breakdownSnapshot(t, store).Projection, cfg); err != nil {
		t.Fatal(err)
	}
	breakdownUser(t, store, "Next") // one token in the retained-history estimate
	proj := breakdownSnapshot(t, store).Projection
	// Retain the latest user and the model-facing declaration, plus one token
	// of the first user. Counting attribution instead would drop that turn.
	keep := (piJSONChars([]session.Tool{{Name: name, Parameters: params}})+3)/4 + 2
	prepared, err := PrepareCompaction(proj.Entries, proj, keep)
	if err != nil {
		t.Fatal(err)
	}
	if prepared.Disposition != CompactionWithinBudget {
		t.Fatalf("server name shifted the retained-history cut: %+v", prepared)
	}
}

func TestContextBreakdownMessageParts(t *testing.T) {
	text := func(s string) *session.TextContent { return &session.TextContent{Type: "text", Text: s} }
	image := &session.ImageContent{Type: "image", Data: "c3ludGhldGlj", MimeType: "image/png"}

	cases := []struct {
		name           string
		message        session.AgentMessage
		wantUserText   int
		wantText       int
		wantThinking   int
		wantArgs       int
		wantResultText int
		wantImages     int
	}{
		{
			name: "user multibyte string",
			// "héllo世界": 1+2+1+1+1+3+3 = 12 UTF-8 bytes -> 12/4 + 10 = 13.
			message:      session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: "héllo世界"}},
			wantUserText: 13,
		},
		{
			name: "user combined blocks and image",
			message: session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: []session.UserContentBlock{
				{Type: "text", Text: text("ab")}, {Type: "text", Text: text("é")},
				{Type: "image", Image: image},
			}}},
			// Combined text is 4 bytes -> 4/4 + 10 once = 11; image 6,000.
			wantUserText: 11,
			wantImages:   6000,
		},
		{
			name: "user raw fallback",
			message: session.AgentMessage{Role: "user", User: &session.UserMessage{
				Role: "user", Content: 42, Raw: json.RawMessage("123456789"),
			}},
			wantUserText: 9/4 + 10,
		},
		{
			name: "assistant blocks",
			message: session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{Role: "assistant", Content: []session.ContentBlock{
				{Type: "text", Text: text("abcd")}, // 4/4 + 5 = 6
				{Type: "text", Text: text("ééé")},  // 6/4 + 5 = 6
				{Type: "thinking", Thinking: &session.ThinkingContent{Type: "thinking", Thinking: "abcdefgh", ThinkingSignature: stringPtr("12345")}}, // 13/4 + 5 = 8
				{Type: "toolCall", Call: &session.ToolCall{ID: "c", Name: "read", Arguments: map[string]any{"a": "bc"}}},                              // len("map[a:bc]")=9 -> 9/4 + 20 = 22
			}}},
			wantText:     12,
			wantThinking: 8,
			wantArgs:     22,
		},
		{
			name: "tool result text blocks and image",
			message: session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{Role: "toolResult", Content: []session.UserContentBlock{
				{Type: "text", Text: text("abcdefgh")}, // 8/4 + 5 = 7
				{Type: "text", Text: text("abcdefg")},  // 7/4 + 5 = 6
				{Type: "image", Image: image},
			}}},
			wantResultText: 13,
			wantImages:     6000,
		},
		{
			name: "tool result image only",
			message: session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{Role: "toolResult", Content: []session.UserContentBlock{
				{Type: "image", Image: image},
			}}},
			wantImages: 6000,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parts := messagePartsFor(tc.message)
			if parts.userText != tc.wantUserText || parts.assistantText != tc.wantText ||
				parts.assistantThinking != tc.wantThinking || parts.toolArguments != tc.wantArgs ||
				parts.toolResultText != tc.wantResultText || parts.images != tc.wantImages {
				t.Fatalf("parts=%+v", parts)
			}
		})
	}

	convertedCases := []struct {
		name     string
		original session.AgentMessage
	}{
		{name: "bash execution", original: session.AgentMessage{Role: "bashExecution", BashExecution: &session.BashExecutionMessage{Role: "bashExecution", Command: "printf hi", Output: "hi"}}},
		{name: "custom", original: session.AgentMessage{Role: "custom", Custom: &session.CustomMessage{Role: "custom", CustomType: "ext", Content: "custom wrapper"}}},
		{name: "branch summary", original: session.AgentMessage{Role: "branchSummary", BranchSummary: &session.BranchSummaryMessage{Role: "branchSummary", Summary: "branch body"}}},
		{name: "compaction summary", original: session.AgentMessage{Role: "compactionSummary", CompactionSummary: &session.CompactionSummaryMessage{Role: "compactionSummary", Summary: "summary body"}}},
		{name: "custom image blocks", original: session.AgentMessage{Role: "custom", Custom: &session.CustomMessage{Role: "custom", CustomType: "ext", Content: []session.UserContentBlock{
			{Type: "text", Text: &session.TextContent{Type: "text", Text: "block text"}},
			{Type: "image", Image: image},
		}}}},
	}
	for _, tc := range convertedCases {
		t.Run(tc.name, func(t *testing.T) {
			converted := session.ConvertToLLM([]session.AgentMessage{tc.original})
			if len(converted) != 1 {
				t.Fatalf("converted count=%d", len(converted))
			}
			parts := messagePartsFor(converted[0])
			content, err := session.UserBlocks(converted[0].User.Content)
			if err != nil {
				t.Fatal(err)
			}
			textBytes, images := 0, 0
			for _, block := range content {
				if block.Text != nil {
					textBytes += len(block.Text.Text)
				}
				if block.Image != nil {
					images++
				}
			}
			if parts.userText != textBytes/4+10 || parts.images != images*6000 {
				t.Fatalf("parts=%+v textBytes=%d images=%d", parts, textBytes, images)
			}
		})
	}

	system := session.AgentMessage{Role: "system", System: &session.SystemMessage{Role: "system", Content: "system body"}}
	if parts := messagePartsFor(system); parts.system != len("system body")/4+50 {
		t.Fatalf("system parts=%+v", parts)
	}
}

func stringPtr(s string) *string { return &s }

func TestContextBreakdownCompositionMatchesEstimateAndFooter(t *testing.T) {
	store := breakdownStore(t)
	rules := "abcdef"
	breakdownSystem(t, store, map[string]*string{"rules": &rules},
		[]session.Tool{{Name: "read", Description: "", Parameters: json.RawMessage(`{}`)}}, nil)
	breakdownUser(t, store, "abcd")
	snapshot := breakdownSnapshot(t, store)
	cfg := Config{
		Model:         provider.ModelMeta{ID: "m", Provider: "p", ContextWindow: 120},
		System:        "workspace instructions",
		Tools:         []provider.ToolDef{{Name: "ignored"}},
		AutoCompact:   true,
		ReserveTokens: 15,
	}
	b := ContextBreakdown(snapshot, cfg)
	if b.CategoryTokens(ContextCategorySystemPrompt) != 2 {
		t.Fatalf("system prompt=%d", b.CategoryTokens(ContextCategorySystemPrompt))
	}
	if b.ToolDefinitions != 16 || b.ToolDefinitionsBuiltIn != 16 || b.ToolDefinitionsMCP != 0 || b.ToolDefinitionOverhead != 0 {
		t.Fatalf("tool definitions=%+v", b)
	}
	if b.ToolSource != ContextToolSourceRecorded {
		t.Fatalf("tool source=%q", b.ToolSource)
	}
	if b.CategoryTokens(ContextCategoryUserMessages) != 11 {
		t.Fatalf("user messages=%d", b.CategoryTokens(ContextCategoryUserMessages))
	}
	if b.CompositionTotal != 29 || b.Headline != 29 || b.CompositionDelta != 0 {
		t.Fatalf("composition=%d headline=%d delta=%d", b.CompositionTotal, b.Headline, b.CompositionDelta)
	}
	if categorySum(b) != b.CompositionTotal {
		t.Fatalf("category sum=%d total=%d", categorySum(b), b.CompositionTotal)
	}
	if full := EstimatedContext(snapshot.Projection, cfg); full != b.CompositionTotal {
		t.Fatalf("EstimatedContext=%d composition=%d", full, b.CompositionTotal)
	}
	if footer := FooterContext(snapshot.Projection, cfg, snapshot.UsageTokens, snapshot.UsageEntryID, snapshot.HasUsage); footer != b.Headline {
		t.Fatalf("FooterContext=%d headline=%d", footer, b.Headline)
	}
	if b.HasUsage || b.UsageTokens != 0 || b.TailTokens != 0 {
		t.Fatalf("usage basis=%+v", b)
	}
	if !b.HasThreshold || b.Threshold != 105 || b.HasRoom == false || b.Room != 76 || b.ThresholdExceeded {
		t.Fatalf("threshold=%d room=%d exceeded=%v", b.Threshold, b.Room, b.ThresholdExceeded)
	}
}

func TestContextBreakdownAnchorsUsageWithRepairsAndRealResults(t *testing.T) {
	cfg := Config{Model: provider.ModelMeta{ID: "m", Provider: "p", ContextWindow: 120}, AutoCompact: true, ReserveTokens: 15}
	call := func(name string) session.ContentBlock {
		return session.ContentBlock{Type: "toolCall", Call: &session.ToolCall{Type: "toolCall", ID: "call-1", Name: name, Arguments: map[string]any{}}}
	}
	resultText := func(text string) session.AgentMessage {
		return session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
			Role: "toolResult", ToolCallID: "call-1", ToolName: "read",
			Content: []session.UserContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: text}}},
		}}
	}

	t.Run("missing, real, then failed partial response", func(t *testing.T) {
		store := breakdownStore(t)
		breakdownUser(t, store, "hi")
		anchor := breakdownUsageAssistant(t, store, 100, call("read"))
		checkAnchor := func(snapshot *session.ContextSnapshot, tail, headline int) ContextBreakdownResult {
			t.Helper()
			if !snapshot.HasUsage || snapshot.UsageTokens != 100 || snapshot.UsageEntryID != anchor {
				t.Fatalf("snapshot usage=%d/%q/%v, want 100/%q/true", snapshot.UsageTokens, snapshot.UsageEntryID, snapshot.HasUsage, anchor)
			}
			b := ContextBreakdown(snapshot, cfg)
			if !b.HasUsage || b.UsageTokens != 100 || b.AnchorEntryID != anchor || b.TailTokens != tail || b.Headline != headline {
				t.Fatalf("basis=%+v, want usage 100/%q tail %d headline %d", b, anchor, tail, headline)
			}
			footer := FooterContext(snapshot.Projection, cfg, snapshot.UsageTokens, snapshot.UsageEntryID, snapshot.HasUsage)
			if b.Headline != footer {
				t.Fatalf("headline=%d footer=%d", b.Headline, footer)
			}
			if categorySum(b) != EstimatedContext(snapshot.Projection, cfg) {
				t.Fatalf("category sum=%d estimate=%d", categorySum(b), EstimatedContext(snapshot.Projection, cfg))
			}
			return b
		}

		missing := checkAnchor(breakdownSnapshot(t, store), 9, 109)
		if missing.CategoryTokens(ContextCategoryToolResults) != 9 {
			t.Fatalf("tool results=%d", missing.CategoryTokens(ContextCategoryToolResults))
		}
		if len(missing.ToolResultGroups) != 1 {
			t.Fatalf("groups=%+v", missing.ToolResultGroups)
		}
		group := missing.ToolResultGroups[0]
		if group.Name != "read" || group.Results != 1 || group.Errors != 1 || group.Repairs != 1 || group.Tokens != 9 {
			t.Fatalf("repair group=%+v", group)
		}
		if !missing.ThresholdExceeded || missing.Threshold != 105 || missing.Room != 0 {
			t.Fatalf("compaction threshold=%d room=%d exceeded=%v", missing.Threshold, missing.Room, missing.ThresholdExceeded)
		}
		if !ShouldCompact(109, 120, 15, true) || ShouldCompact(100, 120, 15, true) || ShouldCompact(105, 120, 15, true) {
			t.Fatal("ShouldCompact boundary at 100/105/109 changed")
		}

		breakdownAppend(t, store, resultText("abcd"))
		real := checkAnchor(breakdownSnapshot(t, store), 6, 106)
		if real.CategoryTokens(ContextCategoryToolResults) != 6 {
			t.Fatalf("tool results=%d", real.CategoryTokens(ContextCategoryToolResults))
		}
		if len(real.ToolResultGroups) != 1 || real.ToolResultGroups[0].Repairs != 0 || real.ToolResultGroups[0].Errors != 0 || real.ToolResultGroups[0].Tokens != 6 {
			t.Fatalf("groups=%+v", real.ToolResultGroups)
		}

		// A connection failure can leave partial output and usage on disk, but
		// the failed assistant is neither replayed nor used as a usage anchor.
		breakdownAppend(t, store, session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
			Role: "assistant", StopReason: "error", Usage: session.Usage{TotalTokens: 200},
			Content: []session.ContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: "partial"}}},
		}})
		failed := checkAnchor(breakdownSnapshot(t, store), 6, 106)
		if failed.CategoryTokens(ContextCategoryAssistantText) != 0 {
			t.Fatalf("failed partial assistant text=%d, want 0", failed.CategoryTokens(ContextCategoryAssistantText))
		}
	})

	t.Run("reported 100 and 105 do not trigger", func(t *testing.T) {
		store := breakdownStore(t)
		breakdownUsageAssistant(t, store, 100,
			session.ContentBlock{Type: "text", Text: &session.TextContent{Type: "text", Text: "abcd"}})
		b100 := ContextBreakdown(breakdownSnapshot(t, store), cfg)
		if b100.Headline != 100 || b100.ThresholdExceeded || b100.Room != 5 {
			t.Fatalf("100 breakdown=%+v", b100)
		}
		breakdownAppend(t, store, session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
			Role: "assistant", StopReason: "stop",
			Content: []session.ContentBlock{{Type: "thinking", Thinking: &session.ThinkingContent{Type: "thinking"}}},
		}})
		b105 := ContextBreakdown(breakdownSnapshot(t, store), cfg)
		if b105.Headline != 105 || b105.ThresholdExceeded || b105.Room != 0 {
			t.Fatalf("105 breakdown=%+v", b105)
		}
	})
}

func TestContextBreakdownHeldSystemAndDroppedAssistantsAddZero(t *testing.T) {
	store := breakdownStore(t)
	preamble := "base"
	rules := "updated body"
	breakdownSystem(t, store, map[string]*string{"preamble": &preamble},
		[]session.Tool{{Name: "read", Description: "", Parameters: json.RawMessage(`{}`)}}, nil)
	breakdownUser(t, store, "start")
	breakdownAppend(t, store, session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
		Role: "assistant", StopReason: "toolUse",
		Content: []session.ContentBlock{
			{Type: "text", Text: &session.TextContent{Type: "text", Text: "working"}},
			{Type: "toolCall", Call: &session.ToolCall{Type: "toolCall", ID: "call-1", Name: "read", Arguments: map[string]any{}}},
		},
	}})
	// This system update arrives while a tool call is pending, so the request
	// transform holds it. It folds into the system prompt but adds zero to the
	// message categories.
	breakdownSystem(t, store, map[string]*string{"rules": &rules}, nil, nil)
	breakdownAppend(t, store, session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
		Role: "toolResult", ToolCallID: "call-1", ToolName: "read",
		Content: []session.UserContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: "result"}}},
	}})
	// Failed and aborted assistants are dropped by the request transform.
	breakdownAppend(t, store, session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
		Role: "assistant", StopReason: "aborted",
		Content: []session.ContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: "aborted reply"}}},
	}})
	breakdownAppend(t, store, session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
		Role: "assistant", StopReason: "error",
		Content: []session.ContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: "error reply"}}},
	}})
	breakdownUser(t, store, "next")
	snapshot := breakdownSnapshot(t, store)
	cfg := Config{Model: provider.ModelMeta{ID: "m", Provider: "p", ContextWindow: 120}}
	b := ContextBreakdown(snapshot, cfg)

	// "base\n\nupdated body" is 18 bytes -> floor(18/3) = 6.
	if got := b.CategoryTokens(ContextCategorySystemPrompt); got != 6 {
		t.Fatalf("system prompt=%d, want 6", got)
	}
	if got := b.CategoryTokens(ContextCategoryToolDefinitions); got != 16 {
		t.Fatalf("tool definitions=%d, want 16", got)
	}
	if got := b.CategoryTokens(ContextCategoryUserMessages); got != 22 {
		t.Fatalf("user messages=%d, want 22", got)
	}
	if got := b.CategoryTokens(ContextCategoryAssistantText); got != 6 {
		t.Fatalf("assistant text=%d, want 6", got)
	}
	if got := b.CategoryTokens(ContextCategoryToolArguments); got != 21 {
		t.Fatalf("tool arguments=%d, want 21", got)
	}
	if got := b.CategoryTokens(ContextCategoryToolResults); got != 6 {
		t.Fatalf("tool results=%d, want 6", got)
	}
	for _, category := range []ContextCategory{
		ContextCategoryAssistantThinking, ContextCategoryImages, ContextCategoryCompactionSummary, ContextCategoryOtherConverted,
	} {
		if got := b.CategoryTokens(category); got != 0 {
			t.Fatalf("%s=%d, want 0", category, got)
		}
	}
	if categorySum(b) != b.CompositionTotal || b.CompositionTotal != EstimatedContext(snapshot.Projection, cfg) {
		t.Fatalf("categories=%d composition=%d estimate=%d", categorySum(b), b.CompositionTotal, EstimatedContext(snapshot.Projection, cfg))
	}
}

func TestContextBreakdownRecordedToolsAndBaselines(t *testing.T) {
	cfgBase := Config{Model: provider.ModelMeta{ID: "m", Provider: "p", ContextWindow: 120}}
	readTool := session.Tool{Name: "read", Description: "", Parameters: json.RawMessage(`{}`)}

	t.Run("recorded definitions with MCP split", func(t *testing.T) {
		store := breakdownStore(t)
		rules := "abcdef"
		breakdownSystem(t, store, map[string]*string{"rules": &rules}, []session.Tool{
			readTool,
			{Name: "docs__search", Description: "not mcp", Parameters: json.RawMessage(`{"type":"object"}`)},
			{Name: "mcp__docs__search", Description: "mcp", Parameters: json.RawMessage(`{"type":"object"}`)},
		}, nil)
		cfg := cfgBase
		cfg.Tools = []provider.ToolDef{{Name: "ignored"}}
		b := ContextBreakdown(breakdownSnapshot(t, store), cfg)
		if b.ToolSource != ContextToolSourceRecorded || b.Incomplete {
			t.Fatalf("source=%q incomplete=%v", b.ToolSource, b.Incomplete)
		}
		if b.ToolDefinitionsBuiltIn+b.ToolDefinitionsMCP+b.ToolDefinitionOverhead != b.ToolDefinitions {
			t.Fatalf("subtotals built=%d mcp=%d overhead=%d total=%d", b.ToolDefinitionsBuiltIn, b.ToolDefinitionsMCP, b.ToolDefinitionOverhead, b.ToolDefinitions)
		}
		itemSum := 0
		for _, tool := range b.Tools {
			itemSum += tool.Tokens
			if tool.MCP != strings.HasPrefix(tool.Name, "mcp__") {
				t.Fatalf("tool %q MCP=%v", tool.Name, tool.MCP)
			}
		}
		if itemSum+b.ToolDefinitionOverhead != b.ToolDefinitions {
			t.Fatalf("item sum=%d overhead=%d total=%d", itemSum, b.ToolDefinitionOverhead, b.ToolDefinitions)
		}
		if b.ToolDefinitionsMCP == 0 || b.ToolDefinitionsBuiltIn == 0 {
			t.Fatalf("missing split built=%d mcp=%d", b.ToolDefinitionsBuiltIn, b.ToolDefinitionsMCP)
		}
		if b.ToolDefinitions != b.CategoryTokens(ContextCategoryToolDefinitions) {
			t.Fatal("tool category differs from tool total")
		}
	})

	t.Run("single recorded read schema is 46 bytes", func(t *testing.T) {
		store := breakdownStore(t)
		breakdownSystem(t, store, map[string]*string{"rules": stringPtr("abcdef")}, []session.Tool{readTool}, nil)
		b := ContextBreakdown(breakdownSnapshot(t, store), cfgBase)
		encoded, err := json.Marshal([]encodedTool{{Name: "read", Description: "", Schema: json.RawMessage(`{}`)}})
		if err != nil {
			t.Fatal(err)
		}
		if len(encoded) != 46 {
			t.Fatalf("tool JSON length=%d, want 46: %s", len(encoded), encoded)
		}
		if b.ToolDefinitions != 16 || b.Tools[0].Tokens != 16 || b.ToolDefinitionOverhead != 0 {
			t.Fatalf("tools=%d items=%+v overhead=%d", b.ToolDefinitions, b.Tools, b.ToolDefinitionOverhead)
		}
	})

	t.Run("recorded removal to empty", func(t *testing.T) {
		store := breakdownStore(t)
		rules := "abcdef"
		breakdownSystem(t, store, map[string]*string{"rules": &rules}, []session.Tool{readTool}, nil)
		name := "read"
		breakdownSystem(t, store, nil, nil, []session.ToolReference{{Name: &name}})
		b := ContextBreakdown(breakdownSnapshot(t, store), cfgBase)
		if b.ToolSource != ContextToolSourceRecorded {
			t.Fatalf("source=%q", b.ToolSource)
		}
		if b.ToolDefinitions != 1 || b.ToolDefinitionOverhead != 1 || b.ToolDefinitionsBuiltIn != 0 || b.ToolDefinitionsMCP != 0 {
			t.Fatalf("empty recorded tools=%+v", b)
		}
		if len(b.Tools) != 0 {
			t.Fatalf("tools=%+v", b.Tools)
		}
		if categorySum(b) != EstimatedContext(breakdownSnapshot(t, store).Projection, cfgBase) {
			t.Fatal("removal-to-empty category sum differs from estimate")
		}
	})

	t.Run("fresh session baseline null versus empty", func(t *testing.T) {
		store := breakdownStore(t)
		snapshot := breakdownSnapshot(t, store)
		nilCfg := cfgBase
		nilCfg.System = "abc"
		bNil := ContextBreakdown(snapshot, nilCfg)
		if bNil.ToolSource != ContextToolSourceBaseline {
			t.Fatalf("source=%q", bNil.ToolSource)
		}
		// "null" is 4 bytes -> ceil(4/3) = 2.
		if bNil.ToolDefinitions != 2 || bNil.ToolDefinitionOverhead != 2 {
			t.Fatalf("nil tools=%d overhead=%d", bNil.ToolDefinitions, bNil.ToolDefinitionOverhead)
		}
		emptyCfg := nilCfg
		emptyCfg.Tools = []provider.ToolDef{}
		bEmpty := ContextBreakdown(snapshot, emptyCfg)
		// "[]" is 2 bytes -> ceil(2/3) = 1.
		if bEmpty.ToolDefinitions != 1 || bEmpty.ToolDefinitionOverhead != 1 {
			t.Fatalf("empty tools=%d overhead=%d", bEmpty.ToolDefinitions, bEmpty.ToolDefinitionOverhead)
		}
		if bNil.CategoryTokens(ContextCategorySystemPrompt) != 1 {
			t.Fatalf("fallback prompt=%d, want ceil(3/3)=1", bNil.CategoryTokens(ContextCategorySystemPrompt))
		}
		readCfg := nilCfg
		readCfg.Tools = []provider.ToolDef{{Name: "read", Description: "", Schema: map[string]any{}}}
		bRead := ContextBreakdown(snapshot, readCfg)
		if bRead.ToolDefinitions != 16 || bRead.ToolDefinitionsBuiltIn != 16 {
			t.Fatalf("baseline read tools=%d built=%d", bRead.ToolDefinitions, bRead.ToolDefinitionsBuiltIn)
		}
	})

	t.Run("legacy plain text does not establish tools", func(t *testing.T) {
		store := breakdownStore(t)
		breakdownAppend(t, store, session.AgentMessage{Role: "system", System: &session.SystemMessage{Role: "system", Content: "legacy prompt"}})
		cfg := cfgBase
		cfg.Tools = []provider.ToolDef{{Name: "read", Description: "", Schema: map[string]any{}}}
		b := ContextBreakdown(breakdownSnapshot(t, store), cfg)
		if b.ToolSource != ContextToolSourceBaseline {
			t.Fatalf("source=%q", b.ToolSource)
		}
		if b.ToolDefinitions != 16 {
			t.Fatalf("baseline tools=%d, want 16", b.ToolDefinitions)
		}
		// "legacy prompt" is 13 bytes -> floor(13/3) = 4.
		if b.CategoryTokens(ContextCategorySystemPrompt) != 4 {
			t.Fatalf("prompt=%d, want 4", b.CategoryTokens(ContextCategorySystemPrompt))
		}
	})

	t.Run("malformed recorded schema marks incomplete", func(t *testing.T) {
		rules := "abcdef"
		system := session.AgentMessage{Role: "system", System: &session.SystemMessage{
			Role: "system", Content: "", Sections: map[string]*string{"rules": &rules},
			ToolsAdded: []session.Tool{{Name: "broken", Description: "", Parameters: json.RawMessage("{")}},
		}}
		snapshot := &session.ContextSnapshot{Projection: &session.Projection{Flat: []session.AgentMessage{system}}}
		b := ContextBreakdown(snapshot, cfgBase)
		if !b.Incomplete {
			t.Fatal("malformed schema did not mark the estimate incomplete")
		}
		if b.ToolDefinitions != 0 || b.CategoryTokens(ContextCategoryToolDefinitions) != 0 {
			t.Fatalf("tool cost not omitted: %d", b.ToolDefinitions)
		}
		if categorySum(b) != b.CompositionTotal || b.CompositionTotal != EstimatedContext(snapshot.Projection, cfgBase) {
			t.Fatalf("categories=%d composition=%d estimate=%d", categorySum(b), b.CompositionTotal, EstimatedContext(snapshot.Projection, cfgBase))
		}
		if len(b.Tools) != 1 || b.Tools[0].Name != "broken" || b.Tools[0].Tokens != 0 {
			t.Fatalf("tools=%+v", b.Tools)
		}
	})

	for _, schema := range []struct {
		name string
		raw  json.RawMessage
	}{
		{name: "missing"},
		{name: "null", raw: json.RawMessage(`null`)},
		{name: "array", raw: json.RawMessage(`[]`)},
	} {
		t.Run(schema.name+" recorded schema marks incomplete", func(t *testing.T) {
			store := breakdownStore(t)
			breakdownSystem(t, store, nil, []session.Tool{{Name: "read", Parameters: schema.raw}}, nil)
			breakdown := ContextBreakdown(breakdownSnapshot(t, store), cfgBase)
			if !breakdown.Incomplete || breakdown.ToolDefinitions != 0 {
				t.Fatalf("incomplete=%v tool tokens=%d", breakdown.Incomplete, breakdown.ToolDefinitions)
			}
		})
	}

	t.Run("missing baseline schema marks incomplete", func(t *testing.T) {
		cfg := cfgBase
		cfg.Tools = []provider.ToolDef{{Name: "read"}}
		breakdown := ContextBreakdown(nil, cfg)
		if !breakdown.Incomplete || breakdown.ToolDefinitions != 0 {
			t.Fatalf("incomplete=%v tool tokens=%d", breakdown.Incomplete, breakdown.ToolDefinitions)
		}
	})

	t.Run("malformed baseline schema marks incomplete", func(t *testing.T) {
		store := breakdownStore(t)
		cfg := cfgBase
		cfg.Tools = []provider.ToolDef{{Name: "broken", Schema: map[string]any{"bad": func() {}}}}
		snapshot := breakdownSnapshot(t, store)
		b := ContextBreakdown(snapshot, cfg)
		if !b.Incomplete || b.ToolDefinitions != 0 {
			t.Fatalf("baseline incomplete=%v tools=%d", b.Incomplete, b.ToolDefinitions)
		}
		if categorySum(b) != EstimatedContext(snapshot.Projection, cfg) {
			fatalEstimate := EstimatedContext(snapshot.Projection, cfg)
			t.Fatalf("category sum=%d estimate=%d", categorySum(b), fatalEstimate)
		}
	})
}

type countingToolSchema struct {
	marshals int
}

func (s *countingToolSchema) MarshalJSON() ([]byte, error) {
	s.marshals++
	return []byte(`{}`), nil
}

func TestEstimatedContextEncodesBaselineSchemaOnce(t *testing.T) {
	schema := &countingToolSchema{}
	cfg := Config{Tools: []provider.ToolDef{{Name: "read", Schema: map[string]any{"properties": schema}}}}
	// [{"Name":"read","Description":"","Schema":{"properties":{}}}] is 61 bytes.
	if got := EstimatedContext(&session.Projection{}, cfg); got != 21 || schema.marshals != 1 {
		t.Fatalf("estimated %d tokens with %d schema encodings, want 21 with one encoding", got, schema.marshals)
	}
}

func TestContextBreakdownEncodesBaselineSchemaOnce(t *testing.T) {
	schema := &countingToolSchema{}
	cfg := Config{Tools: []provider.ToolDef{{Name: "read", Schema: map[string]any{"properties": schema}}}}
	breakdown := ContextBreakdown(nil, cfg)
	if breakdown.ToolDefinitions != 21 || len(breakdown.Tools) != 1 || breakdown.Tools[0].Tokens != 21 || schema.marshals != 1 {
		t.Fatalf("tool cost = %d, details = %+v, encodings = %d; want 21 tokens in both views from one encoding",
			breakdown.ToolDefinitions, breakdown.Tools, schema.marshals)
	}
}

func TestContextBreakdownStaleUsageEditAndCompactionInvalidation(t *testing.T) {
	cfg := Config{Model: provider.ModelMeta{ID: "m", Provider: "p", ContextWindow: 120}}

	t.Run("stale anchor falls back", func(t *testing.T) {
		store := breakdownStore(t)
		breakdownUsageAssistant(t, store, 100,
			session.ContentBlock{Type: "text", Text: &session.TextContent{Type: "text", Text: "abcd"}})
		snapshot := breakdownSnapshot(t, store)
		if !snapshot.HasUsage {
			t.Fatal("fixture has no usage")
		}
		stale := *snapshot
		stale.UsageEntryID = "missing-id"
		b := ContextBreakdown(&stale, cfg)
		if b.HasUsage || b.Headline != EstimatedContext(snapshot.Projection, cfg) {
			t.Fatalf("stale breakdown=%+v", b)
		}
		if b.Headline != ProjectedContextTokens(snapshot.Projection, cfg, snapshot.UsageTokens, "missing-id", true) {
			t.Fatal("stale breakdown differs from ProjectedContextTokens fallback")
		}
	})

	t.Run("context edit invalidates usage", func(t *testing.T) {
		store := breakdownStore(t)
		assistantID := breakdownUsageAssistant(t, store, 100,
			session.ContentBlock{Type: "text", Text: &session.TextContent{Type: "text", Text: "abcd"}})
		if _, err := store.AppendContextEdit(assistantID, nil); err != nil {
			t.Fatal(err)
		}
		snapshot := breakdownSnapshot(t, store)
		if snapshot.HasUsage {
			t.Fatal("usage survived a context edit")
		}
		b := ContextBreakdown(snapshot, cfg)
		if b.HasUsage || b.Headline != EstimatedContext(snapshot.Projection, cfg) {
			t.Fatalf("edit breakdown=%+v", b)
		}
	})

	t.Run("compaction invalidates usage", func(t *testing.T) {
		store := breakdownStore(t)
		userID := breakdownUser(t, store, "hi")
		breakdownUsageAssistant(t, store, 100,
			session.ContentBlock{Type: "text", Text: &session.TextContent{Type: "text", Text: "abcd"}})
		if _, err := store.AppendCompaction("summary", userID, 100, nil); err != nil {
			t.Fatal(err)
		}
		snapshot := breakdownSnapshot(t, store)
		if snapshot.HasUsage {
			t.Fatal("usage survived a compaction")
		}
		b := ContextBreakdown(snapshot, cfg)
		if b.HasUsage || b.Headline != EstimatedContext(snapshot.Projection, cfg) {
			t.Fatalf("compaction breakdown=%+v", b)
		}
	})
}

func TestContextBreakdownDoesNotWrapReportedUsage(t *testing.T) {
	store := breakdownStore(t)
	// Use the largest float64 below the native int range limit. A normal
	// trailing message then pushes the projected estimate past that limit.
	reported := math.Nextafter(float64(uint64(math.MaxInt)+1), 0)
	anchor := breakdownUsageAssistant(t, store, int(reported))
	breakdownUser(t, store, strings.Repeat("a", 8192))
	snapshot := breakdownSnapshot(t, store)
	cfg := Config{Model: provider.ModelMeta{ContextWindow: 120}, AutoCompact: true}
	breakdown := ContextBreakdown(snapshot, cfg)
	if !breakdown.HasUsage || breakdown.AnchorEntryID != anchor || breakdown.Headline != math.MaxInt ||
		!breakdown.ThresholdExceeded || breakdown.Room != 0 || breakdown.Free != 0 {
		t.Fatalf("headline=%d anchor=%q threshold exceeded=%v room=%d free=%d",
			breakdown.Headline, breakdown.AnchorEntryID, breakdown.ThresholdExceeded, breakdown.Room, breakdown.Free)
	}
	if footer := FooterContext(snapshot.Projection, cfg, snapshot.UsageTokens, snapshot.UsageEntryID, snapshot.HasUsage); footer != breakdown.Headline {
		t.Fatalf("footer=%d, panel=%d", footer, breakdown.Headline)
	}
}

func TestContextBreakdownNativeCompactionLimits(t *testing.T) {
	store := breakdownStore(t)
	breakdownUsageAssistant(t, store, 100,
		session.ContentBlock{Type: "text", Text: &session.TextContent{Type: "text", Text: "abcd"}})
	snapshot := breakdownSnapshot(t, store)

	t.Run("unknown window omits threshold", func(t *testing.T) {
		cfg := Config{Model: provider.ModelMeta{ID: "m", Provider: "p"}, AutoCompact: true, ReserveTokens: 15}
		b := ContextBreakdown(snapshot, cfg)
		if b.HasWindow || b.HasThreshold || b.HasRoom || b.Threshold != 0 || b.Room != 0 || b.Free != 0 || b.FreeExceeded || b.ThresholdExceeded {
			t.Fatalf("unknown window=%+v", b)
		}
		if !b.AutoCompact || b.Reserve != 15 {
			t.Fatalf("auto=%v reserve=%d", b.AutoCompact, b.Reserve)
		}
	})

	t.Run("disabled auto has no threshold", func(t *testing.T) {
		cfg := Config{Model: provider.ModelMeta{ID: "m", Provider: "p", ContextWindow: 120}, AutoCompact: false, ReserveTokens: 15}
		b := ContextBreakdown(snapshot, cfg)
		if b.AutoCompact || b.HasThreshold || b.HasRoom || b.ThresholdExceeded {
			t.Fatalf("disabled auto=%+v", b)
		}
		if !b.HasWindow || b.Free != 20 || b.FreeExceeded {
			t.Fatalf("free=%d exceeded=%v", b.Free, b.FreeExceeded)
		}
	})

	t.Run("negative reserve normalizes to zero", func(t *testing.T) {
		cfg := Config{Model: provider.ModelMeta{ID: "m", Provider: "p", ContextWindow: 120}, AutoCompact: true, ReserveTokens: -20}
		b := ContextBreakdown(snapshot, cfg)
		if b.Reserve != 0 || b.Threshold != 120 || b.Room != 20 || b.ThresholdExceeded {
			t.Fatalf("negative reserve=%+v", b)
		}
	})

	t.Run("excess reserve exceeds threshold", func(t *testing.T) {
		empty := breakdownStore(t)
		cfg := Config{Model: provider.ModelMeta{ID: "m", Provider: "p", ContextWindow: 100}, AutoCompact: true, ReserveTokens: 150}
		b := ContextBreakdown(breakdownSnapshot(t, empty), cfg)
		if b.Threshold != -50 || !b.ThresholdExceeded || b.Room != 0 || !b.HasRoom {
			t.Fatalf("excess reserve=%+v", b)
		}
		if !ShouldCompact(0, 100, 150, true) {
			t.Fatal("ShouldCompact disagrees with excess reserve")
		}
	})

	t.Run("large reserve does not wrap room", func(t *testing.T) {
		cfg := Config{Model: provider.ModelMeta{ContextWindow: 50}, AutoCompact: true, ReserveTokens: math.MaxInt}
		b := ContextBreakdown(snapshot, cfg)
		if !b.HasRoom || b.Room != 0 || !b.ThresholdExceeded {
			t.Fatalf("threshold=%d room=%d exceeded=%v", b.Threshold, b.Room, b.ThresholdExceeded)
		}
	})

	t.Run("used above window clamps free", func(t *testing.T) {
		cfg := Config{Model: provider.ModelMeta{ID: "m", Provider: "p", ContextWindow: 50}, AutoCompact: true, ReserveTokens: 15}
		b := ContextBreakdown(snapshot, cfg)
		if b.Headline != 100 || b.Free != 0 || !b.FreeExceeded {
			t.Fatalf("free=%d exceeded=%v headline=%d", b.Free, b.FreeExceeded, b.Headline)
		}
		if b.Threshold != 35 || b.Room != 0 || !b.ThresholdExceeded {
			t.Fatalf("threshold=%d room=%d exceeded=%v", b.Threshold, b.Room, b.ThresholdExceeded)
		}
	})
}

func TestContextBreakdownToolAndResultSubtotals(t *testing.T) {
	store := breakdownStore(t)
	rules := "abcdef"
	breakdownSystem(t, store, map[string]*string{"rules": &rules}, []session.Tool{
		{Name: "read", Description: "", Parameters: json.RawMessage(`{}`)},
		{Name: "mcp__docs__fetch", Description: "fetch", Parameters: json.RawMessage(`{"type":"object"}`)},
		{Name: "mcp__docs__search", Description: "search", Parameters: json.RawMessage(`{"type":"object"}`)},
	}, nil)
	breakdownUser(t, store, "hi")
	breakdownAppend(t, store, session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
		Role: "toolResult", ToolCallID: "c1", ToolName: "read",
		Content: []session.UserContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: "abcdefgh"}}},
	}})
	breakdownAppend(t, store, session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
		Role: "toolResult", ToolCallID: "c2", ToolName: "mcp__docs__fetch", IsError: true,
		Content: []session.UserContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: "abcde"}}},
	}})
	breakdownAppend(t, store, session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
		Role: "toolResult", ToolCallID: "c3", ToolName: "read",
		Content: []session.UserContentBlock{{Type: "image", Image: &session.ImageContent{Type: "image", Data: "c3ludGhldGlj", MimeType: "image/png"}}},
	}})
	breakdownAppend(t, store, session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
		Role: "assistant", StopReason: "toolUse",
		Content: []session.ContentBlock{
			{Type: "toolCall", Call: &session.ToolCall{Type: "toolCall", ID: "c4", Name: "mcp__docs__search", Arguments: map[string]any{}}},
		},
	}})
	snapshot := breakdownSnapshot(t, store)
	cfg := Config{Model: provider.ModelMeta{ID: "m", Provider: "p", ContextWindow: 120}}
	b := ContextBreakdown(snapshot, cfg)

	if b.ToolResults != b.CategoryTokens(ContextCategoryToolResults) {
		t.Fatalf("tool results=%d category=%d", b.ToolResults, b.CategoryTokens(ContextCategoryToolResults))
	}
	if b.ToolResultsBuiltIn+b.ToolResultsMCP != b.ToolResults {
		t.Fatalf("result subtotals built=%d mcp=%d total=%d", b.ToolResultsBuiltIn, b.ToolResultsMCP, b.ToolResults)
	}
	// read text: 8/4 + 5 = 7; image-only result adds 6,000 to Images only.
	// mcp__docs__fetch text: 5/4 + 5 = 6; repair "No result provided": 18/4 + 5 = 9.
	if b.CategoryTokens(ContextCategoryToolResults) != 7+6+9 {
		t.Fatalf("tool results=%d, want 22", b.CategoryTokens(ContextCategoryToolResults))
	}
	if b.ToolResultsBuiltIn != 7 || b.ToolResultsMCP != 15 {
		t.Fatalf("built=%d mcp=%d", b.ToolResultsBuiltIn, b.ToolResultsMCP)
	}
	if b.CategoryTokens(ContextCategoryImages) != 6000 {
		t.Fatalf("images=%d, want 6000", b.CategoryTokens(ContextCategoryImages))
	}
	if len(b.ToolResultGroups) != 3 {
		t.Fatalf("groups=%+v", b.ToolResultGroups)
	}
	want := []ContextToolResultGroup{
		{Name: "mcp__docs__search", MCP: true, Results: 1, Errors: 1, Repairs: 1, Tokens: 9},
		{Name: "read", Results: 2, Errors: 0, Repairs: 0, Tokens: 7},
		{Name: "mcp__docs__fetch", MCP: true, Results: 1, Errors: 1, Repairs: 0, Tokens: 6},
	}
	for i, group := range want {
		if b.ToolResultGroups[i] != group {
			t.Fatalf("group %d=%+v, want %+v", i, b.ToolResultGroups[i], group)
		}
	}
	if categorySum(b) != b.CompositionTotal || b.CompositionTotal != EstimatedContext(snapshot.Projection, cfg) {
		t.Fatalf("categories=%d composition=%d estimate=%d", categorySum(b), b.CompositionTotal, EstimatedContext(snapshot.Projection, cfg))
	}
}

func TestContextBreakdownPromptSectionsAllocation(t *testing.T) {
	store := breakdownStore(t)
	preamble := "abcdefgh"
	samePreamble := "abcdefgh"
	docs := "docsbody"
	rules := "r1"
	skills := "skillbody"
	checkpoint := &session.SystemMessage{
		Role: "system", Content: "base",
		Sections: map[string]*string{
			"preamble": &preamble, "docs": &docs, "rules": &rules, "skills": &skills,
		},
	}
	if _, err := store.AppendCompactionWithUsage("summary", "", 100, checkpoint, nil); err != nil {
		t.Fatal(err)
	}
	rulesUpdated := "r2 body"
	loop := "loop body"
	breakdownSystem(t, store, map[string]*string{
		"preamble": &samePreamble,
		"docs":     nil, // tombstone removes the section
		"rules":    &rulesUpdated,
		"loop":     &loop,
	}, nil, nil)
	snapshot := breakdownSnapshot(t, store)
	cfg := Config{Model: provider.ModelMeta{ID: "m", Provider: "p", ContextWindow: 120}}
	b := ContextBreakdown(snapshot, cfg)

	// "base\n\nabcdefgh\n\nr2 body\n\nskillbody\n\nloop body" is 45 bytes -> 15 tokens.
	if got := len(session.ReplaySystem(snapshot.Projection.Flat).Content); got != 45 {
		t.Fatalf("effective prompt bytes=%d, want 45", got)
	}
	if got := b.CategoryTokens(ContextCategorySystemPrompt); got != 15 {
		t.Fatalf("system prompt=%d, want 15", got)
	}
	type wantSection struct {
		name       string
		tokens     int
		checkpoint bool
	}
	want := []wantSection{
		{"base", 1, true},      // 4 bytes -> 1; base writer is the checkpoint
		{"preamble", 3, false}, // 2+8 bytes: ceil(floor 14/3)=4 - 1 = 3; same-value declaration is the last writer
		{"rules", 3, false},    // 2+7 bytes: floor 23/3=7 - 4 = 3; updated by declaration
		{"skills", 4, true},    // 2+9 bytes: floor 34/3=11 - 7 = 4; untouched checkpoint section
		{"loop", 4, false},     // 2+9 bytes: floor 45/3=15 - 11 = 4; added by declaration
	}
	if len(b.PromptSections) != len(want) {
		t.Fatalf("prompt sections=%+v", b.PromptSections)
	}
	sum := 0
	for i, item := range b.PromptSections {
		sum += item.Tokens
		if item.Name != want[i].name || item.Tokens != want[i].tokens || item.Checkpoint != want[i].checkpoint || item.Fallback {
			t.Fatalf("section %d=%+v, want %+v", i, item, want[i])
		}
	}
	if sum != b.CategoryTokens(ContextCategorySystemPrompt) {
		t.Fatalf("section sum=%d prompt=%d", sum, b.CategoryTokens(ContextCategorySystemPrompt))
	}

	t.Run("fallback sections reproduce system exactly", func(t *testing.T) {
		empty := breakdownSnapshot(t, breakdownStore(t))
		cfg := Config{
			Model:  provider.ModelMeta{ID: "m", Provider: "p"},
			System: "aaa\n\nbbb",
			Sections: []config.PromptSection{
				{Name: "preamble", Body: "aaa"}, {Name: "rules", Body: " bbb "},
			},
		}
		b := ContextBreakdown(empty, cfg)
		if got := b.CategoryTokens(ContextCategorySystemPrompt); got != 3 {
			t.Fatalf("fallback prompt=%d, want ceil(8/3)=3", got)
		}
		if len(b.PromptSections) != 2 {
			t.Fatalf("fallback sections=%+v", b.PromptSections)
		}
		if b.PromptSections[0].Name != "preamble" || b.PromptSections[0].Tokens != 1 || !b.PromptSections[0].Fallback || b.PromptSections[0].Checkpoint {
			t.Fatalf("first=%+v", b.PromptSections[0])
		}
		if b.PromptSections[1].Name != "rules" || b.PromptSections[1].Tokens != 2 || !b.PromptSections[1].Fallback {
			t.Fatalf("second=%+v", b.PromptSections[1])
		}
		if b.PromptSections[0].Tokens+b.PromptSections[1].Tokens != b.CategoryTokens(ContextCategorySystemPrompt) {
			t.Fatal("fallback section sum differs from prompt total")
		}
	})

	t.Run("fallback does not reproduce as sections", func(t *testing.T) {
		empty := breakdownSnapshot(t, breakdownStore(t))
		cfg := Config{
			Model:  provider.ModelMeta{ID: "m", Provider: "p"},
			System: "custom baseline",
			Sections: []config.PromptSection{
				{Name: "preamble", Body: "different"},
			},
		}
		b := ContextBreakdown(empty, cfg)
		if len(b.PromptSections) != 1 || b.PromptSections[0].Name != "base" || b.PromptSections[0].Tokens != 5 || !b.PromptSections[0].Fallback {
			t.Fatalf("fallback=%+v, want one base of ceil(15/3)=5", b.PromptSections)
		}
		if b.PromptSections[0].Tokens != b.CategoryTokens(ContextCategorySystemPrompt) {
			t.Fatal("base token differs from prompt total")
		}
	})

	t.Run("recorded legacy base only", func(t *testing.T) {
		legacy := breakdownStore(t)
		breakdownAppend(t, legacy, session.AgentMessage{Role: "system", System: &session.SystemMessage{Role: "system", Content: "legacy prompt"}})
		b := ContextBreakdown(breakdownSnapshot(t, legacy), cfg)
		if len(b.PromptSections) != 1 || b.PromptSections[0].Name != "base" || b.PromptSections[0].Tokens != 4 || b.PromptSections[0].Fallback || b.PromptSections[0].Checkpoint {
			t.Fatalf("legacy sections=%+v", b.PromptSections)
		}
	})
}

func TestContextBreakdownTieOrdering(t *testing.T) {
	store := breakdownStore(t)
	breakdownSystem(t, store, map[string]*string{"rules": stringPtr("abcdef")}, []session.Tool{
		{Name: "gamma", Description: "test", Parameters: json.RawMessage(`{}`)},
		{Name: "alpha", Description: "test", Parameters: json.RawMessage(`{}`)},
	}, nil)
	breakdownAppend(t, store, session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
		Role: "toolResult", ToolCallID: "z1", ToolName: "zulu",
		Content: []session.UserContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: "same"}}},
	}})
	breakdownAppend(t, store, session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
		Role: "toolResult", ToolCallID: "a1", ToolName: "alpha",
		Content: []session.UserContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: "same"}}},
	}})
	cfg := Config{Model: provider.ModelMeta{ID: "m", Provider: "p", ContextWindow: 120}}
	b := ContextBreakdown(breakdownSnapshot(t, store), cfg)
	if len(b.Tools) != 2 {
		t.Fatalf("tools=%+v", b.Tools)
	}
	// alpha and gamma marshal to equal 49-byte items, which allocate 17 tokens
	// each; ties sort by name.
	if b.Tools[0].Name != "alpha" || b.Tools[0].Tokens != 17 || b.Tools[1].Name != "gamma" || b.Tools[1].Tokens != 17 {
		t.Fatalf("tied tools order=%+v", b.Tools)
	}
	if len(b.ToolResultGroups) != 2 || b.ToolResultGroups[0].Name != "alpha" || b.ToolResultGroups[0].Tokens != b.ToolResultGroups[1].Tokens || b.ToolResultGroups[1].Name != "zulu" {
		t.Fatalf("tied result groups=%+v", b.ToolResultGroups)
	}
}

func TestContextBreakdownSnapshotStableAfterAppend(t *testing.T) {
	store := breakdownStore(t)
	breakdownUser(t, store, "abcd")
	snapshot := breakdownSnapshot(t, store)
	cfg := Config{Model: provider.ModelMeta{ID: "m", Provider: "p", ContextWindow: 120}}
	before := ContextBreakdown(snapshot, cfg)
	if before.CategoryTokens(ContextCategoryUserMessages) != 11 {
		t.Fatalf("initial user tokens=%d, want 11", before.CategoryTokens(ContextCategoryUserMessages))
	}
	if _, err := store.AppendMessage(session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: "late message"}}); err != nil {
		t.Fatal(err)
	}
	if again := ContextBreakdown(snapshot, cfg); !reflect.DeepEqual(before, again) {
		t.Fatalf("captured snapshot changed after append:\nbefore=%+v\nafter=%+v", before, again)
	}
	reopened := ContextBreakdown(breakdownSnapshot(t, store), cfg)
	wantUser := 11 + len("late message")/4 + 10
	if reopened.CategoryTokens(ContextCategoryUserMessages) != wantUser {
		t.Fatalf("reopened user tokens=%d, want %d", reopened.CategoryTokens(ContextCategoryUserMessages), wantUser)
	}
}

func boolPtr(v bool) *bool { return &v }

func replacementJSON(content string) json.RawMessage {
	data, err := json.Marshal(map[string]string{"content": content})
	if err != nil {
		panic(err)
	}
	return data
}

func TestContextBreakdownEmptyDeclarationAndLocalUpdate(t *testing.T) {
	store := breakdownStore(t)
	cfg := Config{Tools: []provider.ToolDef{{Name: "read", Schema: map[string]any{}}}}
	// An explicit empty sections object selects the recorded tool set even
	// though there are no named section or tool writers to credit.
	breakdownSystem(t, store, map[string]*string{}, nil, nil)
	b := ContextBreakdown(breakdownSnapshot(t, store), cfg)
	if b.ToolSource != ContextToolSourceRecorded || len(b.Tools) != 0 || len(b.HiddenEntries) != 0 {
		t.Errorf("empty declaration: source=%s tools=%+v hidden=%+v", b.ToolSource, b.Tools, b.HiddenEntries)
	}

	// Imported attribution records can contain explicit empty lists. They
	// remain local and must not supersede the recorded declaration.
	update := breakdownAppend(t, store, session.AgentMessage{Role: "system", System: &session.SystemMessage{
		Role: "system", Content: "", ToolsAdded: []session.Tool{},
		MCPToolServers: map[string]string{"mcp__docs__lookup": ""},
	}})
	after := ContextBreakdown(breakdownSnapshot(t, store), cfg)
	want := ContextHiddenEntry{EntryID: update, Reason: ContextHiddenState, Kind: "MCP attribution update"}
	if len(after.HiddenEntries) != 1 || after.HiddenEntries[0] != want || after.CompositionTotal != b.CompositionTotal {
		t.Fatalf("local update: hidden=%+v, tokens=%d, want only %+v and %d tokens", after.HiddenEntries, after.CompositionTotal, want, b.CompositionTotal)
	}
}

func TestContextBreakdownDeclarationRemovalIsEffective(t *testing.T) {
	store := breakdownStore(t)
	rules := "abcdef"
	added := breakdownAppend(t, store, session.AgentMessage{Role: "system", System: &session.SystemMessage{
		Role: "system", Content: "", Sections: map[string]*string{"rules": &rules},
		ToolsAdded: []session.Tool{{Name: "read", Description: "", Parameters: json.RawMessage(`{}`)}},
	}})
	removedName := "read"
	removed := breakdownAppend(t, store, session.AgentMessage{Role: "system", System: &session.SystemMessage{
		Role: "system", Content: "", Sections: map[string]*string{"rules": nil},
		ToolsRemoved: []session.ToolReference{{Name: &removedName}},
	}})
	snapshot := breakdownSnapshot(t, store)
	cfg := Config{Model: provider.ModelMeta{ID: "m", Provider: "p", ContextWindow: 120}}
	b := ContextBreakdown(snapshot, cfg)
	if got := b.CategoryTokens(ContextCategorySystemPrompt); got != 0 {
		t.Fatalf("system prompt=%d, want 0 after tombstone", got)
	}
	if b.ToolSource != ContextToolSourceRecorded || b.ToolDefinitions != 1 || b.ToolDefinitionOverhead != 1 {
		t.Fatalf("recorded empty tools=%+v", b)
	}
	if len(b.PromptSections) != 0 {
		t.Fatalf("prompt sections=%+v, want none after tombstone", b.PromptSections)
	}
	if b.HiddenCounts.StateOther != 1 || len(b.HiddenEntries) != 1 {
		t.Fatalf("hidden=%+v", b.HiddenEntries)
	}
	if b.HiddenEntries[0].EntryID != added || b.HiddenEntries[0].Reason != ContextHiddenState || b.HiddenEntries[0].Kind != "superseded declaration" {
		t.Fatalf("added declaration should be superseded: %+v", b.HiddenEntries[0])
	}
	for _, entry := range b.HiddenEntries {
		if entry.EntryID == removed {
			t.Fatalf("removal declaration wrongly hidden as superseded: %+v", entry)
		}
	}
	if categorySum(b) != b.CompositionTotal || b.CompositionTotal != EstimatedContext(snapshot.Projection, cfg) {
		t.Fatalf("categories=%d composition=%d estimate=%d", categorySum(b), b.CompositionTotal, EstimatedContext(snapshot.Projection, cfg))
	}
}

func TestContextBreakdownToolRemovalSurvivesUnrelatedDeclaration(t *testing.T) {
	store := breakdownStore(t)
	declare := func(added []session.Tool, removed ...string) string {
		t.Helper()
		msg := &session.SystemMessage{Role: "system", Content: "", ToolsAdded: added}
		for _, name := range removed {
			msg.ToolsRemoved = append(msg.ToolsRemoved, session.ToolReference{Name: &name})
		}
		return breakdownAppend(t, store, session.AgentMessage{Role: "system", System: msg})
	}
	read := session.Tool{Name: "read", Parameters: json.RawMessage(`{}`)}
	original := declare([]session.Tool{read})
	removed := declare(nil, read.Name)
	unrelated := declare([]session.Tool{{Name: "grep", Parameters: json.RawMessage(`{}`)}})
	check := func(wantHidden string) ContextBreakdownResult {
		t.Helper()
		b := ContextBreakdown(breakdownSnapshot(t, store), Config{})
		if len(b.HiddenEntries) != 1 || b.HiddenEntries[0].EntryID != wantHidden || b.HiddenEntries[0].Kind != "superseded declaration" {
			t.Fatalf("hidden = %+v, want only superseded declaration %s", b.HiddenEntries, wantHidden)
		}
		return b
	}
	b := check(original)
	if len(b.Tools) != 1 || b.Tools[0].Name != "grep" || b.Tools[0].EntryID != unrelated {
		t.Fatalf("effective tools = %+v, want grep from %s", b.Tools, unrelated)
	}

	// Reintroducing the tool supersedes the earlier removal, not the grep writer.
	declare([]session.Tool{read})
	b = ContextBreakdown(breakdownSnapshot(t, store), Config{})
	if len(b.HiddenEntries) != 2 || b.HiddenEntries[0].EntryID != original || b.HiddenEntries[1].EntryID != removed {
		t.Fatalf("hidden after re-add = %+v, want original %s and removal %s", b.HiddenEntries, original, removed)
	}
}

func TestContextBreakdownAggregatedLegacyContentIsLive(t *testing.T) {
	store := breakdownStore(t)
	first := breakdownAppend(t, store, session.AgentMessage{Role: "system", System: &session.SystemMessage{Role: "system", Content: "legacy one"}})
	second := breakdownAppend(t, store, session.AgentMessage{Role: "system", System: &session.SystemMessage{Role: "system", Content: "legacy two"}})
	snapshot := breakdownSnapshot(t, store)
	cfg := Config{Model: provider.ModelMeta{ID: "m", Provider: "p", ContextWindow: 120}}
	b := ContextBreakdown(snapshot, cfg)
	if len(b.HiddenEntries) != 0 || b.HiddenCounts.Total != 0 {
		t.Fatalf("legacy content writers hidden: %+v", b.HiddenEntries)
	}
	content := "legacy one\n\nlegacy two"
	if got := b.CategoryTokens(ContextCategorySystemPrompt); got != len(content)/3 {
		t.Fatalf("prompt=%d, want %d", got, len(content)/3)
	}
	wantParts := []ContextPromptSection{
		{Name: "base 1", EntryID: first, Tokens: 3},
		{Name: "base 2", EntryID: second, Tokens: 4}, // Includes the separator between the legacy writes.
	}
	if !reflect.DeepEqual(b.PromptSections, wantParts) {
		t.Fatalf("base sections=%+v, want %+v", b.PromptSections, wantParts)
	}
	for _, part := range wantParts {
		found := false
		for _, entry := range b.Entries {
			if entry.EntryID == part.EntryID && entry.Category == ContextCategorySystemPrompt && entry.Tokens == part.Tokens {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing cost attribution for writer %s: %+v", part.EntryID, b.Entries)
		}
	}
}

func TestContextBreakdownImportedOmissions(t *testing.T) {
	// Imported sessions can target declarations and checkpoints even though
	// AppendContextEdit restricts new edits to conversational messages.
	var path []*session.Entry
	for _, raw := range []string{
		`{"type":"compaction","id":"cp","summary":"previous work"}`,
		`{"type":"message","id":"sys","message":{"role":"system","content":"instructions"}}`,
		`{"type":"context_edit","id":"e1","targetId":"cp","replacement":null}`,
		`{"type":"context_edit","id":"e2","targetId":"sys","replacement":null}`,
		// An edit record itself contributes no messages to omit.
		`{"type":"context_edit","id":"e3","targetId":"e1","replacement":null}`,
	} {
		entry, err := session.UnmarshalEntry([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		path = append(path, entry)
	}
	b := ContextBreakdown(&session.ContextSnapshot{Path: path, Projection: session.BuildProjection(path)}, Config{})
	if b.OmittedByEdit != 2 || b.HiddenCounts.OmittedByEdit != 2 || b.IgnoredEdits != 1 || b.HiddenCounts.StateOther != 3 || len(b.Entries) != 0 {
		t.Fatalf("omitted=%d hidden=%+v live=%+v", b.OmittedByEdit, b.HiddenEntries, b.Entries)
	}
}

func TestContextBreakdownCountsSameContentReplacement(t *testing.T) {
	store := breakdownStore(t)
	target := breakdownUser(t, store, "hello")
	if _, err := store.AppendContextEdit(target, json.RawMessage(`{"content":"hello"}`)); err != nil {
		t.Fatal(err)
	}
	breakdown := ContextBreakdown(breakdownSnapshot(t, store), Config{})
	if breakdown.ReplacedByEdit != 1 || breakdown.IgnoredEdits != 0 {
		t.Fatalf("edits = %+v, want a replacement, not an ignored edit", breakdown.Edits)
	}
	entry := entryCostByID(breakdown, target, ContextCategoryUserMessages)
	if entry == nil || !entry.Edited || entry.Tokens != 11 {
		t.Fatalf("entry = %+v, want edited with unchanged cost", entry)
	}
}

func TestContextBreakdownCountsEditsToCompactedTarget(t *testing.T) {
	store := breakdownStore(t)
	target := breakdownUser(t, store, "compacted text")
	kept := breakdownUser(t, store, "kept text")
	if _, err := store.AppendCompactionWithUsage("summary", kept, 123, nil, nil); err != nil {
		t.Fatal(err)
	}
	// Both edit records survive the compaction even though their target does not.
	replace, err := store.AppendContextEdit(target, json.RawMessage(`{"content":"replacement"}`))
	if err != nil {
		t.Fatal(err)
	}
	omit, err := store.AppendContextEdit(target, nil)
	if err != nil {
		t.Fatal(err)
	}
	b := ContextBreakdown(breakdownSnapshot(t, store), Config{})
	if b.EditRecords != 2 || b.EditTargets != 1 || b.OmittedByEdit != 0 || b.ReplacedByEdit != 0 || b.IgnoredEdits != 0 {
		t.Fatalf("unexpected edit aggregates: records=%d targets=%d omitted=%d replaced=%d ignored=%d",
			b.EditRecords, b.EditTargets, b.OmittedByEdit, b.ReplacedByEdit, b.IgnoredEdits)
	}
	if b.Edits[0].EditID != replace || b.Edits[0].Latest || b.Edits[1].EditID != omit || !b.Edits[1].Latest {
		t.Fatalf("unexpected edit records: %+v", b.Edits)
	}
	for _, edit := range b.Edits {
		if edit.TargetID != target || !edit.TargetUnavailable || edit.Omitted || edit.Replaced || edit.Ignored {
			t.Fatalf("edit to compacted target has an available target or effective outcome: %+v", edit)
		}
	}
	for _, entry := range b.HiddenEntries {
		if entry.EntryID == target && entry.Reason == ContextHiddenCompacted {
			return
		}
	}
	t.Fatalf("missing compacted target %q: %+v", target, b.HiddenEntries)
}

func TestContextBreakdownBranchedFixtureHiddenAndEdits(t *testing.T) {
	store := breakdownStore(t)
	readTool := session.Tool{Name: "read", Description: "", Parameters: json.RawMessage(`{}`)}
	mcpTool := session.Tool{Name: "mcp__docs__search", Description: "docs", Parameters: json.RawMessage(`{"d":"CANARY_MCP_SCHEMA"}`)}

	sysOld := breakdownAppend(t, store, session.AgentMessage{Role: "system", System: &session.SystemMessage{
		Role: "system", Content: "CANARY_OLD_BASE", Sections: map[string]*string{"old": stringPtr("CANARY_OLD_PROMPT")},
		ToolsAdded: []session.Tool{{Name: "oldtool", Description: "", Parameters: json.RawMessage(`{"x":"CANARY_OLD_SCHEMA"}`)}},
	}})
	userA := breakdownUser(t, store, "repeat CANARY_REPEAT")
	assistantA := breakdownAppend(t, store, session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
		Role: "assistant", StopReason: "stop",
		Content: []session.ContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: "CANARY_ASSISTANT_ONE"}}},
	}})

	// Sibling branch entries stay inactive and must never decode payloads.
	if err := store.Branch(userA); err != nil {
		t.Fatal(err)
	}
	sibUser := breakdownUser(t, store, "CANARY_INACTIVE_USER")
	sibAssistant := breakdownAppend(t, store, session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
		Role: "assistant", StopReason: "stop",
		Content: []session.ContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: "CANARY_INACTIVE_ASSISTANT"}}},
	}})
	if err := store.Branch(assistantA); err != nil {
		t.Fatal(err)
	}

	shellExcl := breakdownAppend(t, store, session.AgentMessage{Role: "bashExecution", BashExecution: &session.BashExecutionMessage{
		Role: "bashExecution", Command: "echo CANARY_SHELL_CMD", Output: "CANARY_SHELL_OUT", ExcludeFromContext: boolPtr(true),
	}})
	metaModel, err := store.AppendModelChange("p", "m")
	if err != nil {
		t.Fatal(err)
	}
	metaThinking, err := store.AppendThinkingLevelChange("high")
	if err != nil {
		t.Fatal(err)
	}
	metaUsage, err := store.AppendUsage("run", "p", "m", session.Usage{TotalTokens: 5}, "CANARY_NOTE")
	if err != nil {
		t.Fatal(err)
	}
	metaInfo, err := store.AppendSessionInfo("CANARY_NAME")
	if err != nil {
		t.Fatal(err)
	}
	metaCustom, err := store.AppendCustomEntry("ext", map[string]string{"k": "CANARY_CUSTOM"})
	if err != nil {
		t.Fatal(err)
	}

	oldCheckpoint := &session.SystemMessage{
		Role: "system", Content: "CANARY_OLD_BASE", Sections: map[string]*string{"old": stringPtr("CANARY_OLD_SECTION")},
		ToolsAdded: []session.Tool{{Name: "oldtool", Description: "", Parameters: json.RawMessage(`{"x":"CANARY_OLD_SCHEMA"}`)}},
	}
	compaction1, err := store.AppendCompactionWithUsage("CANARY_OLD_SUMMARY", userA, 111, oldCheckpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	newCheckpoint := &session.SystemMessage{
		Role: "system", Content: "", Sections: map[string]*string{"rules": stringPtr("CANARY_CHECKPOINT_RULES"), "skills": stringPtr("CANARY_CHECKPOINT_SKILL")},
		ToolsAdded: []session.Tool{readTool},
	}
	compaction2, err := store.AppendCompactionWithUsage("CANARY_NEW_SUMMARY", userA, 222, newCheckpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Two post-compaction declarations: decl1 is fully overwritten by decl2
	// (including same-value preamble and tool re-additions) and stays hidden
	// as a superseded declaration; decl2 is the effective writer.
	decl1 := breakdownAppend(t, store, session.AgentMessage{Role: "system", System: &session.SystemMessage{
		Role: "system", Content: "", Sections: map[string]*string{"rules": stringPtr("CANARY_DECL1_RULES"), "preamble": stringPtr("pre")},
		ToolsAdded: []session.Tool{readTool},
	}})
	decl2 := breakdownAppend(t, store, session.AgentMessage{Role: "system", System: &session.SystemMessage{
		Role: "system", Content: "", Sections: map[string]*string{"rules": stringPtr("CANARY_DECL2_RULES"), "preamble": stringPtr("pre")},
		ToolsAdded: []session.Tool{readTool, mcpTool},
	}})
	breakdownUser(t, store, "repeat CANARY_REPEAT")
	assistantRich := breakdownAppend(t, store, session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
		Role: "assistant", StopReason: "toolUse",
		Content: []session.ContentBlock{
			{Type: "text", Text: &session.TextContent{Type: "text", Text: "CANARY_TEXT"}},
			{Type: "thinking", Thinking: &session.ThinkingContent{Type: "thinking", Thinking: "CANARY_THINK", ThinkingSignature: stringPtr("CANARY_SIG")}},
			{Type: "toolCall", Call: &session.ToolCall{Type: "toolCall", ID: "call-1", Name: "read", Arguments: map[string]any{"q": "CANARY_ARG"}}},
		},
	}})
	_ = assistantRich
	result1 := breakdownAppend(t, store, session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
		Role: "toolResult", ToolCallID: "call-1", ToolName: "read", Details: json.RawMessage(`{"d":"CANARY_DETAILS"}`),
		Content: []session.UserContentBlock{
			{Type: "text", Text: &session.TextContent{Type: "text", Text: "CANARY_RESULT"}},
			{Type: "image", Image: &session.ImageContent{Type: "image", Data: "CANARY_IMAGE", MimeType: "image/png"}},
		},
	}})
	_ = result1
	resultErr := breakdownAppend(t, store, session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
		Role: "toolResult", ToolCallID: "call-err", ToolName: "bash", IsError: true,
		Content: []session.UserContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: "CANARY_ERROR_RESULT"}}},
	}})
	_ = resultErr
	for i := 0; i < 2; i++ {
		breakdownAppend(t, store, session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
			Role: "assistant", StopReason: "toolUse",
			Content: []session.ContentBlock{{Type: "toolCall", Call: &session.ToolCall{Type: "toolCall", ID: "call-same", Name: "read", Arguments: map[string]any{}}}},
		}})
		breakdownAppend(t, store, session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
			Role: "toolResult", ToolCallID: "call-same", ToolName: "read",
			Content: []session.UserContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: "same CANARY_REPEAT_RESULT"}}},
		}})
	}
	assistantError := breakdownAppend(t, store, session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
		Role: "assistant", StopReason: "aborted",
		Content: []session.ContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: "CANARY_ABORTED"}}},
	}})

	origReplaceText := "ORIGINAL_REPLACE"
	newReplaceText := "NEW_REPLACEMENT_TEXT_LONGER"
	omitText := "OMIT_ME_BODY"
	ignoredText := "IGNORED_BODY"
	userOmit := breakdownUser(t, store, omitText)
	userReplace := breakdownUser(t, store, origReplaceText)
	userIgnored := breakdownUser(t, store, ignoredText)
	userImage := breakdownUser(t, store, []session.UserContentBlock{
		{Type: "text", Text: &session.TextContent{Type: "text", Text: "CANARY_USER_IMAGE_TEXT"}},
		{Type: "image", Image: &session.ImageContent{Type: "image", Data: "CANARY_USER_IMAGE", MimeType: "image/png"}},
	})
	customMsg, err := store.AppendCustomMessage("ext", "CANARY_CUSTOM_MESSAGE", false, nil)
	if err != nil {
		t.Fatal(err)
	}

	editReplace1, err := store.AppendContextEdit(userReplace, replacementJSON("OLD_REPL"))
	if err != nil {
		t.Fatal(err)
	}
	editReplace2, err := store.AppendContextEdit(userReplace, replacementJSON(newReplaceText))
	if err != nil {
		t.Fatal(err)
	}
	editOmit1, err := store.AppendContextEdit(userOmit, replacementJSON("TEMP_REPLACED"))
	if err != nil {
		t.Fatal(err)
	}
	editOmit2, err := store.AppendContextEdit(userOmit, nil)
	if err != nil {
		t.Fatal(err)
	}
	editIgnored, err := store.AppendContextEdit(userIgnored, json.RawMessage(`{"content":123}`))
	if err != nil {
		t.Fatal(err)
	}
	const interruptedArgs = "map[m:CANARY_MISSING_ARG]"
	assistantInterrupted := breakdownAppend(t, store, session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
		Role: "assistant", StopReason: "toolUse", Usage: session.Usage{TotalTokens: 100},
		Content: []session.ContentBlock{{Type: "toolCall", Call: &session.ToolCall{
			Type: "toolCall", ID: "call-missing", Name: "read", Arguments: map[string]any{"m": "CANARY_MISSING_ARG"},
		}}},
	}})

	snapshot := breakdownSnapshot(t, store)
	if !snapshot.HasUsage || snapshot.UsageTokens != 100 || snapshot.UsageEntryID != assistantInterrupted {
		t.Fatalf("snapshot usage=%d/%q/%v", snapshot.UsageTokens, snapshot.UsageEntryID, snapshot.HasUsage)
	}
	cfg := Config{Model: provider.ModelMeta{ID: "m", Provider: "p", ContextWindow: 120}, AutoCompact: true, ReserveTokens: 15}
	b := ContextBreakdown(snapshot, cfg)

	// Headline anchors at the interrupted assistant: 100 + one 9-token repair.
	if b.Headline != 109 || !b.HasUsage || b.UsageTokens != 100 || b.TailTokens != 9 || b.AnchorEntryID != assistantInterrupted {
		t.Fatalf("headline basis=%+v", b)
	}
	if !b.ThresholdExceeded || b.Threshold != 105 {
		t.Fatalf("threshold=%d exceeded=%v", b.Threshold, b.ThresholdExceeded)
	}

	// One live summary (latest compaction only).
	compEntry := store.GetEntry(compaction2)
	summaryTokens := 0
	for _, message := range session.ConvertToLLM(session.EntryToContextMessages(compEntry)) {
		if message.Role != "system" {
			summaryTokens += messageTokens(message)
		}
	}
	if got := b.CategoryTokens(ContextCategoryCompactionSummary); got != summaryTokens {
		t.Fatalf("compaction summary=%d, want %d", got, summaryTokens)
	}
	if b.CompactionID != compaction2 || b.CompactionTokensBefore != 222 || b.CompactionSummaryTokens != summaryTokens {
		t.Fatalf("compaction aggregate id=%q before=%v summary=%d", b.CompactionID, b.CompactionTokensBefore, b.CompactionSummaryTokens)
	}
	compactionRows := 0
	for _, entry := range b.Entries {
		if entry.Category == ContextCategoryCompactionSummary {
			compactionRows++
			if entry.EntryID != compaction2 || !entry.Checkpoint || entry.Tokens != summaryTokens {
				t.Fatalf("compaction summary row=%+v", entry)
			}
		}
	}
	if compactionRows != 1 {
		t.Fatalf("compaction summary rows=%d, want 1", compactionRows)
	}

	// Exact hidden ID sets per reason.
	sets := map[ContextHiddenReason]map[string]bool{}
	for _, entry := range b.HiddenEntries {
		if sets[entry.Reason] == nil {
			sets[entry.Reason] = map[string]bool{}
		}
		if sets[entry.Reason][entry.EntryID] {
			t.Fatalf("hidden entry %s assigned twice to %s", entry.EntryID, entry.Reason)
		}
		sets[entry.Reason][entry.EntryID] = true
	}
	assertHidden := func(reason ContextHiddenReason, want ...string) {
		t.Helper()
		if len(sets[reason]) != len(want) {
			t.Fatalf("%s hidden=%v, want %v", reason, sets[reason], want)
		}
		for _, id := range want {
			if !sets[reason][id] {
				t.Fatalf("%s hidden=%v, missing %s", reason, sets[reason], id)
			}
		}
	}
	assertHidden(ContextHiddenInactive, sibUser, sibAssistant)
	assertHidden(ContextHiddenCompacted, sysOld, compaction1)
	assertHidden(ContextHiddenOmittedByEdit, userOmit)
	assertHidden(ContextHiddenExcludedShell, shellExcl)
	assertHidden(ContextHiddenDroppedAssistant, assistantError)
	assertHidden(ContextHiddenState, metaModel, metaThinking, metaUsage, metaInfo, metaCustom, decl1,
		editReplace1, editReplace2, editOmit1, editOmit2, editIgnored)
	if b.HiddenCounts.Total != 18 || b.HiddenCounts.StateOther != 11 || b.HiddenCounts.Compacted != 2 {
		t.Fatalf("hidden counts=%+v", b.HiddenCounts)
	}
	for _, entry := range b.HiddenEntries {
		if entry.EntryID == decl1 && entry.Kind != "superseded declaration" {
			t.Fatalf("superseded declaration kind=%q", entry.Kind)
		}
	}
	for _, entry := range b.HiddenEntries {
		if entry.EntryID == decl2 || entry.EntryID == compaction2 || entry.EntryID == userReplace {
			t.Fatalf("live entry %s listed hidden: %+v", entry.EntryID, entry)
		}
	}

	// Competing edits: only the latest applies; replacement cost is live and
	// ignored or omitted edits never count as replacements.
	origReplaceCost := len(origReplaceText)/4 + 10
	newReplaceCost := len(newReplaceText)/4 + 10
	if origReplaceCost == newReplaceCost {
		t.Fatal("fixture replacement costs must differ")
	}
	if b.ReplacedByEdit != 1 || b.ReplacedOriginalTokens != origReplaceCost || b.ReplacedCurrentTokens != newReplaceCost {
		t.Fatalf("replaced aggregates count=%d orig=%d current=%d", b.ReplacedByEdit, b.ReplacedOriginalTokens, b.ReplacedCurrentTokens)
	}
	if b.OmittedByEdit != 1 || b.OmittedByEditTokens != len(omitText)/4+10 {
		t.Fatalf("omitted aggregates count=%d tokens=%d", b.OmittedByEdit, b.OmittedByEditTokens)
	}
	if b.IgnoredEdits != 1 || b.EditRecords != 5 || b.EditTargets != 3 {
		t.Fatalf("edit aggregates records=%d targets=%d ignored=%d", b.EditRecords, b.EditTargets, b.IgnoredEdits)
	}
	records := map[string]ContextEditRecord{}
	for _, record := range b.Edits {
		records[record.EditID] = record
	}
	if record := records[editReplace1]; record.Latest || record.Replaced || record.Omitted || record.Ignored {
		t.Fatalf("superseded replace=%+v", record)
	}
	if record := records[editReplace2]; !record.Latest || !record.Replaced || record.Omitted || record.Ignored || record.OriginalTokens != origReplaceCost || record.CurrentTokens != newReplaceCost {
		t.Fatalf("latest replace=%+v", record)
	}
	if record := records[editOmit1]; record.Latest || record.Omitted || record.Replaced {
		t.Fatalf("superseded omit=%+v", record)
	}
	if record := records[editOmit2]; !record.Latest || !record.Omitted || record.Replaced || record.CurrentTokens != 0 || record.OriginalTokens != len(omitText)/4+10 {
		t.Fatalf("latest omit=%+v", record)
	}
	if record := records[editIgnored]; !record.Latest || !record.Ignored || record.Replaced || record.Omitted || record.OriginalTokens != len(ignoredText)/4+10 || record.CurrentTokens != record.OriginalTokens {
		t.Fatalf("ignored edit=%+v", record)
	}
	var replacedRow *ContextEntryCost
	for i := range b.Entries {
		entry := &b.Entries[i]
		if entry.EntryID == userReplace && entry.Category == ContextCategoryUserMessages {
			replacedRow = entry
		}
		if entry.EntryID == userOmit {
			t.Fatalf("omitted entry stayed live: %+v", *entry)
		}
	}
	if replacedRow == nil || replacedRow.Tokens != newReplaceCost || !replacedRow.Edited {
		t.Fatalf("replacement live row=%+v, want cost %d edited", replacedRow, newReplaceCost)
	}
	ignoredRow := entryCostByID(b, userIgnored, ContextCategoryUserMessages)
	if ignoredRow == nil || ignoredRow.Tokens != len(ignoredText)/4+10 || ignoredRow.Edited {
		t.Fatalf("ignored edit row=%+v", ignoredRow)
	}

	// Extra live entry/flag assertions.
	if row := entryCostByID(b, assistantInterrupted, ContextCategoryToolArguments); row == nil || !row.Anchor || row.Tokens != len(interruptedArgs)/4+20 {
		t.Fatalf("anchor row=%+v", row)
	}
	if row := entryCostByID(b, decl2, ContextCategoryToolDefinitions); row == nil || row.EntryID != decl2 {
		t.Fatalf("decl2 tool row=%+v", row)
	}
	if row := entryCostByID(b, compaction2, ContextCategorySystemPrompt); row == nil || !row.Checkpoint {
		t.Fatalf("checkpoint prompt row=%+v", row)
	}
	if row := entryCostByID(b, resultErr, ContextCategoryToolResults); row == nil || !row.Error || row.Tool != "bash" {
		t.Fatalf("error result row=%+v", row)
	}
	if row := entryCostByID(b, userImage, ContextCategoryImages); row == nil || row.Tokens != 6000 {
		t.Fatalf("user image row=%+v", row)
	}
	if row := entryCostByID(b, customMsg, ContextCategoryOtherConverted); row == nil {
		t.Fatalf("custom message row=%+v", row)
	}

	// Repairs count as error results and have no invented entry ID.
	if b.RepairCount != 1 {
		t.Fatalf("repair count=%d, want 1", b.RepairCount)
	}
	var repairRow *ContextEntryCost
	for i := range b.Entries {
		if b.Entries[i].Repair {
			repairRow = &b.Entries[i]
		}
	}
	if repairRow == nil || repairRow.EntryID != "" || !repairRow.Error || repairRow.Tool != "read" || repairRow.Tokens != 9 || repairRow.Category != ContextCategoryToolResults {
		t.Fatalf("repair row=%+v", repairRow)
	}
	for _, group := range b.ToolResultGroups {
		switch group.Name {
		case "read":
			wantTokens := len("CANARY_RESULT")/4 + 5 + 2*(len("same CANARY_REPEAT_RESULT")/4+5) + 9
			if group.Results != 4 || group.Errors != 1 || group.Repairs != 1 || group.Tokens != wantTokens {
				t.Fatalf("read group=%+v, want tokens %d", group, wantTokens)
			}
		case "bash":
			if group.Results != 1 || group.Errors != 1 || group.Repairs != 0 || group.Tokens != len("CANARY_ERROR_RESULT")/4+5 {
				t.Fatalf("bash group=%+v", group)
			}
		}
	}

	// Category sum equals the full estimate; hidden amounts stay outside it.
	if categorySum(b) != b.CompositionTotal || b.CompositionTotal != EstimatedContext(snapshot.Projection, cfg) {
		t.Fatalf("categories=%d composition=%d estimate=%d", categorySum(b), b.CompositionTotal, EstimatedContext(snapshot.Projection, cfg))
	}

	// No payload canary reaches the result, its JSON, or its formatted text.
	canaries := []string{
		"CANARY_OLD_BASE", "CANARY_OLD_PROMPT", "CANARY_OLD_SCHEMA", "CANARY_REPEAT", "CANARY_ASSISTANT_ONE",
		"CANARY_INACTIVE_USER", "CANARY_INACTIVE_ASSISTANT", "CANARY_SHELL_CMD", "CANARY_SHELL_OUT", "CANARY_NOTE",
		"CANARY_NAME", "CANARY_CUSTOM", "CANARY_OLD_SECTION", "CANARY_OLD_SUMMARY", "CANARY_DECL1_RULES",
		"CANARY_CHECKPOINT_RULES", "CANARY_CHECKPOINT_SKILL", "CANARY_NEW_SUMMARY", "CANARY_DECL2_RULES",
		"CANARY_MCP_SCHEMA", "CANARY_TEXT", "CANARY_THINK", "CANARY_SIG", "CANARY_ARG", "CANARY_DETAILS",
		"CANARY_RESULT", "CANARY_IMAGE", "CANARY_ERROR_RESULT", "CANARY_REPEAT_RESULT", "CANARY_ABORTED",
		"ORIGINAL_REPLACE", "NEW_REPLACEMENT_TEXT_LONGER", "OLD_REPL", "TEMP_REPLACED", "OMIT_ME_BODY",
		"IGNORED_BODY", "CANARY_USER_IMAGE_TEXT", "CANARY_USER_IMAGE", "CANARY_CUSTOM_MESSAGE",
		"CANARY_MISSING_ARG", "CANARY_DECL", "CANARY_EXCERPT",
	}
	encoded, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	text := string(encoded) + fmt.Sprintf("%+v", b)
	for _, canary := range canaries {
		if strings.Contains(text, canary) {
			t.Errorf("panel data leaked payload canary %q", canary)
		}
	}
}

func entryCostByID(b ContextBreakdownResult, entryID string, category ContextCategory) *ContextEntryCost {
	for i := range b.Entries {
		if b.Entries[i].EntryID == entryID && b.Entries[i].Category == category {
			return &b.Entries[i]
		}
	}
	return nil
}

func TestContextBreakdownRepeatedPayloadsKeepOccurrenceIdentity(t *testing.T) {
	store := breakdownStore(t)
	breakdownUser(t, store, "same")
	breakdownUser(t, store, "same")
	// Two turns reuse the same tool call ID and result text. Matching must
	// follow occurrence and pointer identity, never content or call ID.
	for i := 0; i < 2; i++ {
		breakdownAppend(t, store, session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
			Role: "assistant", StopReason: "toolUse",
			Content: []session.ContentBlock{{Type: "toolCall", Call: &session.ToolCall{
				Type: "toolCall", ID: "repeat", Name: "read", Arguments: map[string]any{},
			}}},
		}})
		breakdownAppend(t, store, session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
			Role: "toolResult", ToolCallID: "repeat", ToolName: "read",
			Content: []session.UserContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: "same"}}},
		}})
	}
	// A third call with the same ID stays unanswered and becomes one repair.
	breakdownAppend(t, store, session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
		Role: "assistant", StopReason: "toolUse",
		Content: []session.ContentBlock{{Type: "toolCall", Call: &session.ToolCall{
			Type: "toolCall", ID: "repeat", Name: "read", Arguments: map[string]any{},
		}}},
	}})
	snapshot := breakdownSnapshot(t, store)
	cfg := Config{Model: provider.ModelMeta{ID: "m", Provider: "p", ContextWindow: 120}}
	b := ContextBreakdown(snapshot, cfg)

	// Two identical user messages each cost 4/4 + 10 = 11.
	if got := b.CategoryTokens(ContextCategoryUserMessages); got != 22 {
		t.Fatalf("user messages=%d, want 22", got)
	}
	// Two real results "same" cost 4/4 + 5 = 6 each; one repair costs 9.
	if got := b.CategoryTokens(ContextCategoryToolResults); got != 21 {
		t.Fatalf("tool results=%d, want 21", got)
	}
	if len(b.ToolResultGroups) != 1 {
		t.Fatalf("groups=%+v", b.ToolResultGroups)
	}
	group := b.ToolResultGroups[0]
	if group.Results != 3 || group.Errors != 1 || group.Repairs != 1 || group.Tokens != 21 {
		t.Fatalf("repeated group=%+v", group)
	}
	if categorySum(b) != EstimatedContext(snapshot.Projection, cfg) {
		t.Fatalf("category sum=%d estimate=%d", categorySum(b), EstimatedContext(snapshot.Projection, cfg))
	}
}

func TestContextBreakdownImageOnlyResultStaysReachable(t *testing.T) {
	store := breakdownStore(t)
	resultID := breakdownAppend(t, store, session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
		Role: "toolResult", ToolCallID: "image-call", ToolName: "read",
		Content: []session.UserContentBlock{{Type: "image", Image: &session.ImageContent{Type: "image", Data: "c3ludGhldGlj", MimeType: "image/png"}}},
	}})
	cfg := Config{Model: provider.ModelMeta{ID: "m", Provider: "p", ContextWindow: 120}}
	snapshot := breakdownSnapshot(t, store)
	b := ContextBreakdown(snapshot, cfg)

	if got := b.CategoryTokens(ContextCategoryToolResults); got != 0 {
		t.Fatalf("tool results=%d, want 0", got)
	}
	if got := b.CategoryTokens(ContextCategoryImages); got != 6000 {
		t.Fatalf("images=%d, want 6000", got)
	}
	wantGroup := ContextToolResultGroup{Name: "read", Results: 1, Errors: 0, Repairs: 0, Tokens: 0}
	if len(b.ToolResultGroups) != 1 || b.ToolResultGroups[0] != wantGroup {
		t.Fatalf("groups=%+v, want [%+v]", b.ToolResultGroups, wantGroup)
	}
	entry := entryCostByID(b, resultID, ContextCategoryToolResults)
	if entry == nil || entry.Tokens != 0 || entry.Tool != "read" || entry.Repair || entry.Error {
		t.Fatalf("image-only result entry=%+v", entry)
	}
	image := entryCostByID(b, resultID, ContextCategoryImages)
	if image == nil || image.Tokens != 6000 || image.Tool != "read" {
		t.Fatalf("image entry=%+v", image)
	}
	if categorySum(b) != b.CompositionTotal || b.CompositionTotal != EstimatedContext(snapshot.Projection, cfg) {
		t.Fatalf("categories=%d composition=%d estimate=%d", categorySum(b), b.CompositionTotal, EstimatedContext(snapshot.Projection, cfg))
	}
}

func TestContextBreakdownOriginAttribution(t *testing.T) {
	store := breakdownStore(t)
	preamble := "base"
	skills := "skills body"
	cwd := "cwd body"
	read := session.Tool{Name: "read", Parameters: json.RawMessage(`{}`)}
	search := session.Tool{Name: "search", Parameters: json.RawMessage(`{}`)}
	other := session.Tool{Name: "other", Parameters: json.RawMessage(`{}`)}
	checkpointID, err := store.AppendCompactionWithUsage("summary", "", 100, &session.SystemMessage{
		Role: "system", Content: "",
		Sections:   map[string]*string{"preamble": &preamble, "skills": &skills, "cwd": &cwd},
		ToolsAdded: []session.Tool{read, search, other},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	preambleNew := "base updated"
	rules := "rules body"
	readNew := session.Tool{Name: "read", Description: "changed", Parameters: json.RawMessage(`{"type":"object"}`)}
	added := session.Tool{Name: "added", Parameters: json.RawMessage(`{}`)}
	removed := "search"
	declarationID := breakdownAppend(t, store, session.AgentMessage{Role: "system", System: &session.SystemMessage{
		Role: "system", Content: "",
		Sections:     map[string]*string{"preamble": &preambleNew, "rules": &rules, "skills": nil},
		ToolsRemoved: []session.ToolReference{{Name: &removed}},
		ToolsAdded:   []session.Tool{readNew, added},
	}})
	cfg := Config{Model: provider.ModelMeta{ID: "m", Provider: "p", ContextWindow: 400}}
	snapshot := breakdownSnapshot(t, store)
	b := ContextBreakdown(snapshot, cfg)

	if b.CompactionID != checkpointID {
		t.Fatalf("compaction ID=%q, want %q", b.CompactionID, checkpointID)
	}
	if b.ToolSource != ContextToolSourceRecorded || b.Incomplete {
		t.Fatalf("tool source=%q incomplete=%v", b.ToolSource, b.Incomplete)
	}
	sections := map[string]ContextPromptSection{}
	for _, section := range b.PromptSections {
		sections[section.Name] = section
	}
	if _, ok := sections["skills"]; ok {
		t.Fatalf("tombstoned section remains: %+v", b.PromptSections)
	}
	for name, want := range map[string]struct {
		entryID    string
		checkpoint bool
	}{
		"preamble": {declarationID, false},
		"rules":    {declarationID, false},
		"cwd":      {checkpointID, true},
	} {
		got, ok := sections[name]
		if !ok || got.EntryID != want.entryID || got.Checkpoint != want.checkpoint {
			t.Fatalf("section %s=%+v, want entry %q checkpoint %v", name, got, want.entryID, want.checkpoint)
		}
	}
	tools := map[string]ContextToolCost{}
	for _, tool := range b.Tools {
		tools[tool.Name] = tool
	}
	for name, want := range map[string]struct {
		entryID    string
		checkpoint bool
	}{
		"read":  {declarationID, false},
		"other": {checkpointID, true},
		"added": {declarationID, false},
	} {
		got, ok := tools[name]
		if !ok || got.EntryID != want.entryID || got.Checkpoint != want.checkpoint {
			t.Fatalf("tool %s=%+v, want entry %q checkpoint %v", name, got, want.entryID, want.checkpoint)
		}
	}
	if _, ok := tools["search"]; ok {
		t.Fatalf("removed tool remains: %+v", b.Tools)
	}

	sumSections := func(entryID string) int {
		total := 0
		for _, section := range b.PromptSections {
			if section.EntryID == entryID {
				total += section.Tokens
			}
		}
		return total
	}
	sumTools := func(entryID string) int {
		total := 0
		for _, tool := range b.Tools {
			if tool.EntryID == entryID {
				total += tool.Tokens
			}
		}
		return total
	}
	for _, tc := range []struct {
		entryID    string
		category   ContextCategory
		tokens     int
		checkpoint bool
	}{
		{checkpointID, ContextCategorySystemPrompt, sumSections(checkpointID), true},
		{declarationID, ContextCategorySystemPrompt, sumSections(declarationID), false},
		{checkpointID, ContextCategoryToolDefinitions, sumTools(checkpointID), true},
		{declarationID, ContextCategoryToolDefinitions, sumTools(declarationID), false},
	} {
		got := entryCostByID(b, tc.entryID, tc.category)
		if got == nil || got.Tokens != tc.tokens || got.Checkpoint != tc.checkpoint || tc.tokens == 0 {
			t.Fatalf("entry %s %s=%+v, want %d tokens checkpoint=%v", tc.entryID, tc.category, got, tc.tokens, tc.checkpoint)
		}
	}
	if categorySum(b) != b.CompositionTotal || b.CompositionTotal != EstimatedContext(snapshot.Projection, cfg) {
		t.Fatalf("categories=%d composition=%d estimate=%d", categorySum(b), b.CompositionTotal, EstimatedContext(snapshot.Projection, cfg))
	}
}
