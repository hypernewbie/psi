package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/ac"
	"github.com/hypernewbie/psi/internal/event"
	"github.com/hypernewbie/psi/internal/provider"
)

func TestAdaptiveCompactionRunsBeforeNextToolTurn(t *testing.T) {
	store, _, fake, loop, _ := testSetup(t)
	if _, err := store.AppendMessage(userMsg("old request")); err != nil {
		t.Fatal(err)
	}
	appendAssistantText(t, store, strings.Repeat("older context ", 6_000))
	fake.Responses = []*provider.Response{
		{Text: "running a tool", StopReason: "toolUse", ToolCalls: []provider.Block{{Type: "toolCall", ID: "ac-tool", Name: "bash", Arguments: map[string]any{"command": "true"}}}},
		{Text: "summary of older context", StopReason: "stop"},
		{Text: "summary of the split turn", StopReason: "stop"},
		{Text: "continued after adaptive compact", StopReason: "stop"},
	}
	controller := ac.NewController()
	cfg := Config{
		Model:            provider.ModelMeta{ID: "small", API: "anthropic-messages", ContextWindow: 40_000, MaxTokens: 2_000},
		Thinking:         "off",
		Tools:            toolDefs(),
		AutoCompact:      true,
		ReserveTokens:    1_000,
		KeepRecentTokens: 10,
		ACPolicy:         controller,
	}
	if err := loop.Submit(context.Background(), "continue the task", cfg); err != nil {
		t.Fatal(err)
	}
	if fake.CallCount() != 4 {
		t.Fatalf("provider calls = %d, want tool turn, compact summaries, continuation", fake.CallCount())
	}
	state := controller.Snapshot()
	if state.CompactionCount != 1 || state.LastCompaction == nil || state.LastCompaction.Source != "automatic" {
		t.Fatalf("adaptive compaction state = %+v", state)
	}
	request := fake.Calls[3]
	if !strings.Contains(stringifyMessages(request.Messages), "summary of older context") {
		t.Fatalf("continuation request did not use compacted context: %+v", request.Messages)
	}
}

func TestCheckpointEvictionAutomaticContinuation(t *testing.T) {
	// Below the native reserve threshold, adaptive compaction runs directly
	// after the tool batch. Above it, the next turn compacts before sending.
	for _, tc := range []struct {
		reason string
		usage  int64
	}{
		{event.CompactionAdaptive, 60_000},
		{event.CompactionThreshold, 95_000},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			store, reg, fake, _, _ := testSetup(t)
			defer store.Unlock()
			kept, batch := seedEvictionHistory(t, store)
			old := batch("old")[0]
			batch("recent")
			writeFileFor(t, store.Cwd(), "current.txt", "current result")
			first := batchResponse(readCall("current", "current.txt"))
			first.Usage = provider.Usage{Input: tc.usage, TotalTokens: tc.usage}
			fake.Responses = []*provider.Response{first, {Text: "checkpoint", StopReason: "stop"}, {Text: "done", StopReason: "stop"}}
			cfg := evictionConfig()
			cfg.Tools = toolDefs()
			cfg.ACPolicy = ac.NewController()
			// Only the live snapshot enables eviction and protects the prior
			// result as well as the current tool batch.
			cfg.EvictToolResults = false
			model := cfg.Model
			model.ContextWindow = 100_000
			cfg.LiveSettings = func() LiveSettings {
				return LiveSettings{Provider: fake, Model: model, AutoCompact: true, ReserveTokens: 16_384,
					KeepRecentTokens: 3500, EvictToolResults: true, KeepRecentToolResults: 2}
			}
			var reason string
			loop := New(store, reg, fake, func(e event.Event) {
				if e.Type == event.CompactionEnd {
					reason = e.State
				}
			})
			if err := loop.Submit(t.Context(), "continue", cfg); err != nil {
				t.Fatal(err)
			}
			requireCheckpointEdits(t, store, kept, old)
			requests := fake.Requests()
			if reason != tc.reason || len(requests) != 3 || !requests[1].CompactionSummary || requests[2].CompactionSummary {
				t.Fatalf("compaction=%q sends=%d, want %s between two turns", reason, len(requests), tc.reason)
			}
			requireEvictionReference(t, requests[2], "old", old)
			before := stringifyMessages(requests[0].Messages)
			after := stringifyMessages(requests[2].Messages)
			if !strings.Contains(before, evictionFixtureText("old")) || !strings.Contains(after, evictionFixtureText("recent")) || !strings.Contains(after, "current result") {
				t.Fatal("missing original result before compaction or protected results after it")
			}
		})
	}
}

func requireEvictionReference(t *testing.T, req provider.Request, callID, entryID string) {
	t.Helper()
	for _, m := range req.Messages {
		if m.Role == "toolResult" && m.ToolCallID == callID && !m.IsError && len(m.Content) == 1 {
			text := m.Content[0].Text
			if strings.Contains(text, `entryId="`+entryID+`"`) && len(text) < len(evictionFixtureText(callID)) {
				return
			}
		}
	}
	t.Fatalf("continuation did not send the reference to %s for call %s", entryID, callID)
}

func stringifyMessages(messages []provider.Message) string {
	var out strings.Builder
	for _, message := range messages {
		for _, block := range message.Content {
			out.WriteString(block.Text)
		}
	}
	return out.String()
}
