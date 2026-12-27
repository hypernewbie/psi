//go:build localperf

package session

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const perfCompactionSummary = "PERF_COMPACTION_SUMMARY retained last turn checkpoint"

func perfTurnPrefix(turn int, part string) string {
	return fmt.Sprintf("PERF_TURN_%03d_%s", turn, part)
}

func perfTurnCallID(turn int) string {
	return fmt.Sprintf("perf-call-%04d", turn)
}

func perfTurnUsage(turn int) float64 {
	return float64(1000 + turn)
}

func perfTurnUserMessage(turn int) AgentMessage {
	text := perfTurnPrefix(turn, "USER_REQUEST") + ": inspect the packet and preserve every retained marker. " + strings.Repeat("context ", 6)
	return AgentMessage{Role: "user", User: &UserMessage{Role: "user", Content: text, Timestamp: int64(turn*4 + 1)}}
}

func perfTurnToolCallMessage(turn int, callID string) AgentMessage {
	return AgentMessage{Role: "assistant", Assistant: &AssistantMessage{
		Role:       "assistant",
		Content:    []ContentBlock{{Type: "toolCall", Call: &ToolCall{Type: "toolCall", ID: callID, Name: "read", Arguments: map[string]any{"path": fmt.Sprintf("fixture-%03d.txt", turn)}}}},
		API:        "anthropic-messages",
		Provider:   "anthropic",
		Model:      "example-model",
		StopReason: "toolUse",
		Timestamp:  int64(turn*4 + 2),
	}}
}

func perfTurnToolResultMessage(turn int, callID string) AgentMessage {
	return AgentMessage{Role: "toolResult", ToolResult: &ToolResultMessage{
		Role:       "toolResult",
		ToolCallID: callID,
		ToolName:   "read",
		Content:    []UserContentBlock{{Type: "text", Text: &TextContent{Type: "text", Text: perfTurnPrefix(turn, "TOOL_RESULT") + ": " + strings.Repeat("tool output ", 6)}}},
		Timestamp:  int64(turn*4 + 3),
	}}
}

func perfTurnFinalAnswerMessage(turn int) AgentMessage {
	return AgentMessage{Role: "assistant", Assistant: &AssistantMessage{
		Role:       "assistant",
		Content:    []ContentBlock{{Type: "text", Text: &TextContent{Type: "text", Text: perfTurnPrefix(turn, "FINAL_ANSWER") + ": " + strings.Repeat("answer detail ", 6)}}},
		API:        "anthropic-messages",
		Provider:   "anthropic",
		Model:      "example-model",
		Usage:      Usage{TotalTokens: perfTurnUsage(turn)},
		StopReason: "stop",
		Timestamp:  int64(turn*4 + 4),
	}}
}

type perfSessionFixture struct {
	store          *Store
	leafID         string
	lastTurnUserID string
	lastTurnCallID string
	lastTurnUsage  float64
	turnCount      int
}

func perfBuildSession(tb testing.TB, turns int) perfSessionFixture {
	tb.Helper()
	store, err := New(OpenOptions{Cwd: "/tmp/ws", Persist: false})
	if err != nil {
		tb.Fatal(err)
	}
	fixture := perfSessionFixture{store: store, turnCount: turns}
	for turn := 0; turn < turns; turn++ {
		userID, err := store.AppendMessage(perfTurnUserMessage(turn))
		if err != nil {
			tb.Fatal(err)
		}
		callID := perfTurnCallID(turn)
		if _, err := store.AppendMessage(perfTurnToolCallMessage(turn, callID)); err != nil {
			tb.Fatal(err)
		}
		if _, err := store.AppendMessage(perfTurnToolResultMessage(turn, callID)); err != nil {
			tb.Fatal(err)
		}
		if _, err := store.AppendMessage(perfTurnFinalAnswerMessage(turn)); err != nil {
			tb.Fatal(err)
		}
		if turn == turns-1 {
			fixture.lastTurnUserID = userID
			fixture.lastTurnCallID = callID
			fixture.lastTurnUsage = perfTurnUsage(turn)
		}
	}
	fixture.leafID = store.LeafID()
	return fixture
}

// perfComparableFlat encodes planar messages with timestamps removed so cold
// and warm projections can be compared without random identifiers or times.
func perfComparableFlat(tb testing.TB, flat []AgentMessage) string {
	tb.Helper()
	data, err := json.Marshal(flat)
	if err != nil {
		tb.Fatal(err)
	}
	var generic any
	if err := json.Unmarshal(data, &generic); err != nil {
		tb.Fatal(err)
	}
	stripPerfTimestamps(generic)
	normalized, err := json.Marshal(generic)
	if err != nil {
		tb.Fatal(err)
	}
	return string(normalized)
}

func stripPerfTimestamps(value any) {
	switch typed := value.(type) {
	case map[string]any:
		delete(typed, "timestamp")
		for _, child := range typed {
			stripPerfTimestamps(child)
		}
	case []any:
		for _, child := range typed {
			stripPerfTimestamps(child)
		}
	}
}

func perfAssertToolPairs(tb testing.TB, flat []AgentMessage, turns int) {
	tb.Helper()
	calls := make(map[string]bool)
	results := make(map[string]bool)
	for _, message := range flat {
		if message.Assistant != nil {
			for _, block := range message.Assistant.Content {
				if block.Type == "toolCall" && block.Call != nil {
					if calls[block.Call.ID] {
						tb.Fatalf("duplicate tool call id %q", block.Call.ID)
					}
					calls[block.Call.ID] = true
				}
			}
		}
		if message.ToolResult != nil {
			result := message.ToolResult
			if results[result.ToolCallID] {
				tb.Fatalf("duplicate tool result id %q", result.ToolCallID)
			}
			results[result.ToolCallID] = true
		}
	}
	if len(calls) != turns || len(results) != turns {
		tb.Fatalf("tool pairs = %d calls %d results, want %d", len(calls), len(results), turns)
	}
	for turn := 0; turn < turns; turn++ {
		id := perfTurnCallID(turn)
		if !calls[id] || !results[id] {
			tb.Fatalf("tool id %q pairing = call:%t result:%t", id, calls[id], results[id])
		}
	}
}

func TestPerfSessionProjectionCacheAndEquivalence(t *testing.T) {
	for _, turns := range []int{4, 128} {
		t.Run(fmt.Sprintf("turns=%d", turns), func(t *testing.T) {
			fixture := perfBuildSession(t, turns)
			if fixture.store.ProjectionIfCached() != nil {
				t.Fatal("fresh history exposed a cached projection")
			}
			cold, err := fixture.store.Projection()
			if err != nil {
				t.Fatal(err)
			}
			if fixture.store.ProjectionIfCached() == nil {
				t.Fatal("cold projection was not cached")
			}
			if len(cold.Flat) != 4*turns {
				t.Fatalf("cold flat messages = %d, want %d", len(cold.Flat), 4*turns)
			}
			if err := fixture.store.Branch(fixture.leafID); err != nil {
				t.Fatal(err)
			}
			if fixture.store.ProjectionIfCached() != nil {
				t.Fatal("Branch did not invalidate the projection cache")
			}
			rebuilt, err := fixture.store.Projection()
			if err != nil {
				t.Fatal(err)
			}
			if fixture.store.ProjectionIfCached() == nil {
				t.Fatal("rebuilt projection was not cached")
			}
			warm, err := fixture.store.Projection()
			if err != nil {
				t.Fatal(err)
			}
			if fixture.store.ProjectionIfCached() == nil {
				t.Fatal("warm projection lost cache state")
			}
			want := perfComparableFlat(t, cold.Flat)
			if got := perfComparableFlat(t, rebuilt.Flat); got != want {
				t.Fatal("cold projection differs after Branch rebuild")
			}
			if got := perfComparableFlat(t, warm.Flat); got != want {
				t.Fatal("warm projection differs from cold projection")
			}
			perfAssertToolPairs(t, cold.Flat, turns)
		})
	}
}

func TestPerfSessionAppendAndProjection(t *testing.T) {
	for _, turns := range []int{4, 128} {
		t.Run(fmt.Sprintf("turns=%d", turns), func(t *testing.T) {
			fixture := perfBuildSession(t, turns)
			beforeEntries := len(fixture.store.Entries())
			if _, err := fixture.store.Projection(); err != nil {
				t.Fatal(err)
			}
			if fixture.store.ProjectionIfCached() == nil {
				t.Fatal("priming projection did not populate the cache")
			}
			before, err := fixture.store.Projection()
			if err != nil {
				t.Fatal(err)
			}
			prompt := fmt.Sprintf("PERF_APPEND_PROMPT_%03d: follow up on the retained turn. ", turns) + strings.Repeat("tail ", 5)
			addedID, err := fixture.store.AppendMessage(AgentMessage{Role: "user", User: &UserMessage{Role: "user", Content: prompt}})
			if err != nil {
				t.Fatal(err)
			}
			if got := len(fixture.store.Entries()); got != beforeEntries+1 {
				t.Fatalf("entries after append = %d, want exactly %d", got, beforeEntries+1)
			}
			if fixture.store.LeafID() != addedID {
				t.Fatalf("leaf = %q, want appended entry %q", fixture.store.LeafID(), addedID)
			}
			if fixture.store.ProjectionIfCached() == nil {
				t.Fatal("ordinary append did not grow the cached projection")
			}
			after, err := fixture.store.Projection()
			if err != nil {
				t.Fatal(err)
			}
			if len(after.Flat) != len(before.Flat)+1 {
				t.Fatalf("appended flat messages = %d, want %d", len(after.Flat), len(before.Flat)+1)
			}
			last := after.Flat[len(after.Flat)-1]
			if last.Role != "user" || last.User == nil || last.User.Content != prompt {
				t.Fatalf("last projected message = %+v, want appended prompt", last)
			}
			encoded := perfComparableFlat(t, after.Flat)
			if got := strings.Count(encoded, prompt); got != 1 {
				t.Fatalf("appended prompt count = %d, want 1", got)
			}
			if err := fixture.store.Branch(fixture.store.LeafID()); err != nil {
				t.Fatal(err)
			}
			rebuilt, err := fixture.store.Projection()
			if err != nil {
				t.Fatal(err)
			}
			if got := perfComparableFlat(t, rebuilt.Flat); got != encoded {
				t.Fatal("cached append projection differs from a cold rebuild")
			}
		})
	}
}

func TestPerfSessionCompactionProjection(t *testing.T) {
	for _, turns := range []int{4, 128} {
		t.Run(fmt.Sprintf("turns=%d", turns), func(t *testing.T) {
			fixture := perfBuildSession(t, turns)
			if _, err := fixture.store.Projection(); err != nil {
				t.Fatal(err)
			}
			usage, usageID, hasUsage := fixture.store.LastContextUsage()
			if !hasUsage || usage != int(fixture.lastTurnUsage) || usageID == "" {
				t.Fatalf("usage anchor before compaction = (%d, %q, %t), want (%d, nonempty, true)", usage, usageID, hasUsage, int(fixture.lastTurnUsage))
			}
			if _, err := fixture.store.AppendCompaction(perfCompactionSummary, fixture.lastTurnUserID, fixture.lastTurnUsage*2, nil); err != nil {
				t.Fatal(err)
			}
			if fixture.store.ProjectionIfCached() != nil {
				t.Fatal("compaction kept the projection cache")
			}
			if _, _, ok := fixture.store.LastContextUsage(); ok {
				t.Fatal("usage anchor remains usable after compaction")
			}
			first, err := fixture.store.Projection()
			if err != nil {
				t.Fatal(err)
			}
			if fixture.store.ProjectionIfCached() == nil {
				t.Fatal("first projection after compaction was not cached")
			}
			if len(first.Flat) != 5 {
				t.Fatalf("compacted flat messages = %d, want summary plus retained four-message turn", len(first.Flat))
			}
			var summary string
			for _, message := range first.Flat {
				if message.CompactionSummary != nil {
					summary = message.CompactionSummary.Summary
				}
			}
			if summary != perfCompactionSummary {
				t.Fatalf("compaction summary = %q, want %q", summary, perfCompactionSummary)
			}
			encoded := perfComparableFlat(t, first.Flat)
			wantRetained := []string{
				perfTurnPrefix(turns-1, "USER_REQUEST"),
				perfTurnPrefix(turns-1, "TOOL_RESULT"),
				perfTurnPrefix(turns-1, "FINAL_ANSWER"),
			}
			for _, marker := range wantRetained {
				if got := strings.Count(encoded, marker); got != 1 {
					t.Fatalf("retained marker %q count = %d, want 1", marker, got)
				}
			}
			for _, discarded := range []int{0, turns / 2} {
				if discarded == turns-1 {
					continue
				}
				marker := perfTurnPrefix(discarded, "USER_REQUEST")
				if strings.Contains(encoded, marker) {
					t.Fatalf("discarded turn marker %q survived compaction", marker)
				}
			}
			perfAssertRetainedToolPair(t, first.Flat, fixture.lastTurnCallID)
		})
	}
}

func perfAssertRetainedToolPair(tb testing.TB, flat []AgentMessage, wantCallID string) {
	tb.Helper()
	calls := 0
	results := 0
	for _, message := range flat {
		if message.Assistant != nil {
			for _, block := range message.Assistant.Content {
				if block.Type == "toolCall" && block.Call != nil {
					calls++
					if block.Call.ID != wantCallID {
						tb.Fatalf("retained tool call id = %q, want %q", block.Call.ID, wantCallID)
					}
				}
			}
		}
		if message.ToolResult != nil {
			results++
			if message.ToolResult.ToolCallID != wantCallID {
				tb.Fatalf("retained tool result id = %q, want %q", message.ToolResult.ToolCallID, wantCallID)
			}
		}
	}
	if calls != 1 || results != 1 {
		tb.Fatalf("retained tool pairs = %d calls %d results, want 1 each", calls, results)
	}
}

func BenchmarkPerfSession(b *testing.B) {
	sizes := []struct {
		name  string
		turns int
	}{
		{name: "4", turns: 4},
		{name: "128", turns: 128},
	}
	for _, size := range sizes {
		size := size
		b.Run("Cold/"+size.name, func(b *testing.B) {
			b.StopTimer()
			fixture := perfBuildSession(b, size.turns)
			b.ResetTimer()
			var proj *Projection
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				if err := fixture.store.Branch(fixture.leafID); err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
				next, projectErr := fixture.store.Projection()
				b.StopTimer()
				if projectErr != nil {
					b.Fatal(projectErr)
				}
				proj = next
			}
			if proj == nil || len(proj.Flat) != 4*size.turns {
				b.Fatal("cold projection missing expected messages")
			}
		})
		b.Run("Warm/"+size.name, func(b *testing.B) {
			fixture := perfBuildSession(b, size.turns)
			if _, err := fixture.store.Projection(); err != nil {
				b.Fatal(err)
			}
			var proj *Projection
			for b.Loop() {
				next, projectErr := fixture.store.Projection()
				if projectErr != nil {
					b.Fatal(projectErr)
				}
				proj = next
			}
			if proj == nil || len(proj.Flat) != 4*size.turns {
				b.Fatal("warm projection missing expected messages")
			}
		})
		b.Run("Append/"+size.name, func(b *testing.B) {
			b.StopTimer()
			b.ResetTimer()
			var proj *Projection
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				fixture := perfBuildSession(b, size.turns)
				if _, err := fixture.store.Projection(); err != nil {
					b.Fatal(err)
				}
				prompt := AgentMessage{Role: "user", User: &UserMessage{Role: "user", Content: fmt.Sprintf("PERF_APPEND_PROMPT %d: follow up on the retained turn", i)}}
				b.StartTimer()
				_, appendErr := fixture.store.AppendMessage(prompt)
				var next *Projection
				var projectErr error
				if appendErr == nil {
					next, projectErr = fixture.store.Projection()
				}
				b.StopTimer()
				if appendErr != nil {
					b.Fatal(appendErr)
				}
				if projectErr != nil {
					b.Fatal(projectErr)
				}
				proj = next
			}
			if proj == nil || len(proj.Flat) != 4*size.turns+1 {
				b.Fatal("append projection missing expected messages")
			}
		})
		b.Run("Compaction/"+size.name, func(b *testing.B) {
			b.StopTimer()
			b.ResetTimer()
			var proj *Projection
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				fixture := perfBuildSession(b, size.turns)
				if _, err := fixture.store.Projection(); err != nil {
					b.Fatal(err)
				}
				if _, err := fixture.store.AppendCompaction(perfCompactionSummary, fixture.lastTurnUserID, fixture.lastTurnUsage*2, nil); err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
				next, projectErr := fixture.store.Projection()
				b.StopTimer()
				if projectErr != nil {
					b.Fatal(projectErr)
				}
				proj = next
			}
			if proj == nil || len(proj.Flat) != 5 {
				b.Fatal("compaction projection missing retained summary and turn")
			}
		})
	}
}
