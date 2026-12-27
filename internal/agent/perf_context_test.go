//go:build localperf

package agent

import (
	"fmt"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/tools"
)

func perfAgentTurnPrefix(turn int, part string) string {
	return fmt.Sprintf("PERF_TURN_%03d_%s", turn, part)
}

func perfAgentCallID(turn int) string {
	return fmt.Sprintf("perf-call-%04d", turn)
}

func perfAgentTurnUsage(turn int) int {
	return 2000 + turn*10
}

func perfAgentUserMessage(turn int) session.AgentMessage {
	text := perfAgentTurnPrefix(turn, "USER_REQUEST") + ": inspect the packet and preserve every retained marker. " + strings.Repeat("context ", 6)
	return session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: text, Timestamp: int64(turn*4 + 1)}}
}

func perfAgentToolCallMessage(turn int, callID string) session.AgentMessage {
	return session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
		Role:       "assistant",
		Content:    []session.ContentBlock{{Type: "toolCall", Call: &session.ToolCall{Type: "toolCall", ID: callID, Name: "read", Arguments: map[string]any{"path": fmt.Sprintf("fixture-%03d.txt", turn)}}}},
		API:        "anthropic-messages",
		Provider:   "anthropic",
		Model:      "example-model",
		StopReason: "toolUse",
		Timestamp:  int64(turn*4 + 2),
	}}
}

func perfAgentToolResultMessage(turn int, callID string) session.AgentMessage {
	return session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
		Role:       "toolResult",
		ToolCallID: callID,
		ToolName:   "read",
		Content:    []session.UserContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: perfAgentTurnPrefix(turn, "TOOL_RESULT") + ": " + strings.Repeat("tool output ", 6)}}},
		Timestamp:  int64(turn*4 + 3),
	}}
}

func perfAgentFinalAnswerMessage(turn int) session.AgentMessage {
	return session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
		Role:       "assistant",
		Content:    []session.ContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: perfAgentTurnPrefix(turn, "FINAL_ANSWER") + ": " + strings.Repeat("answer detail ", 6)}}},
		API:        "anthropic-messages",
		Provider:   "anthropic",
		Model:      "example-model",
		Usage:      session.Usage{TotalTokens: float64(perfAgentTurnUsage(turn))},
		StopReason: "stop",
		Timestamp:  int64(turn*4 + 4),
	}}
}

type perfAgentFixture struct {
	store           *session.Store
	lastUsage       int
	trailingPrompt  string
	trailingEntryID string
	turns           int
}

func perfAgentConfig() Config {
	return Config{
		Model:    modelMeta(),
		Thinking: "off",
		Tools:    toolDefs(),
		System:   "perf synthetic system prompt",
	}
}

func perfAgentBuildHistory(tb testing.TB, turns int) (*session.Store, perfAgentFixture) {
	tb.Helper()
	store, err := session.New(session.OpenOptions{Cwd: "/tmp/ws", Persist: false})
	if err != nil {
		tb.Fatal(err)
	}
	fixture := perfAgentFixture{store: store, turns: turns}
	for turn := 0; turn < turns; turn++ {
		if _, err := store.AppendMessage(perfAgentUserMessage(turn)); err != nil {
			tb.Fatal(err)
		}
		callID := perfAgentCallID(turn)
		if _, err := store.AppendMessage(perfAgentToolCallMessage(turn, callID)); err != nil {
			tb.Fatal(err)
		}
		if _, err := store.AppendMessage(perfAgentToolResultMessage(turn, callID)); err != nil {
			tb.Fatal(err)
		}
		if _, err := store.AppendMessage(perfAgentFinalAnswerMessage(turn)); err != nil {
			tb.Fatal(err)
		}
		fixture.lastUsage = perfAgentTurnUsage(turn)
	}
	return store, fixture
}

func perfAgentSetup(tb testing.TB, turns int) (*Loop, *session.Projection, perfAgentFixture) {
	tb.Helper()
	store, fixture := perfAgentBuildHistory(tb, turns)
	prompt := fmt.Sprintf("PERF_TRAILING_PROMPT_%03d: answer using the retained context and keep this final prompt intact. ", turns) + strings.Repeat("trailing ", 4)
	entryID, err := store.AppendMessage(session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: prompt}})
	if err != nil {
		tb.Fatal(err)
	}
	fixture.trailingPrompt = prompt
	fixture.trailingEntryID = entryID
	if store.ProjectionIfCached() != nil {
		tb.Fatal("history exposed a cached projection before the first read")
	}
	proj, err := store.Projection()
	if err != nil {
		tb.Fatal(err)
	}
	if store.ProjectionIfCached() == nil {
		tb.Fatal("first projection did not populate the cache")
	}
	loop := New(store, tools.NewRegistry("/tmp/ws"), &provider.Fake{}, nil)
	return loop, proj, fixture
}

func perfAgentFinalPrompt(req provider.Request) string {
	if len(req.Messages) == 0 {
		return ""
	}
	last := req.Messages[len(req.Messages)-1]
	if last.Role != "user" {
		return ""
	}
	var parts []string
	for _, block := range last.Content {
		if block.Type == "text" {
			parts = append(parts, block.Text)
		}
	}
	return strings.Join(parts, "")
}

func perfAgentAssertRequest(tb testing.TB, req provider.Request, fixture perfAgentFixture, cfg Config) {
	tb.Helper()
	if req.System != cfg.System {
		tb.Fatalf("request system = %q, want %q", req.System, cfg.System)
	}
	if len(req.Tools) != len(toolDefs()) {
		tb.Fatalf("request tools = %d, want %d", len(req.Tools), len(toolDefs()))
	}
	if len(req.Messages) != 4*fixture.turns+1 {
		tb.Fatalf("request messages = %d, want %d", len(req.Messages), 4*fixture.turns+1)
	}
	if got := perfAgentFinalPrompt(req); got != fixture.trailingPrompt {
		tb.Fatalf("final prompt = %q, want %q", got, fixture.trailingPrompt)
	}
	promptCount := 0
	for _, message := range req.Messages {
		for _, block := range message.Content {
			if block.Type == "text" {
				promptCount += strings.Count(block.Text, fixture.trailingPrompt)
			}
		}
	}
	if promptCount != 1 {
		tb.Fatalf("final prompt count in request = %d, want 1", promptCount)
	}
	calls := make(map[string]bool)
	results := make(map[string]bool)
	for _, message := range req.Messages {
		for _, block := range message.Content {
			if block.Type == "toolCall" {
				if calls[block.ID] {
					tb.Fatalf("duplicate request tool call id %q", block.ID)
				}
				calls[block.ID] = true
			}
		}
		if message.Role == "toolResult" {
			if results[message.ToolCallID] {
				tb.Fatalf("duplicate request tool result id %q", message.ToolCallID)
			}
			results[message.ToolCallID] = true
		}
	}
	if len(calls) != fixture.turns || len(results) != fixture.turns {
		tb.Fatalf("request tool pairs = %d calls %d results, want %d", len(calls), len(results), fixture.turns)
	}
	for turn := 0; turn < fixture.turns; turn++ {
		id := perfAgentCallID(turn)
		if !calls[id] || !results[id] {
			tb.Fatalf("request tool id %q pairing = call:%t result:%t", id, calls[id], results[id])
		}
	}
}

func TestPerfAgentContextOperations(t *testing.T) {
	for _, turns := range []int{4, 128} {
		t.Run(fmt.Sprintf("turns=%d", turns), func(t *testing.T) {
			loop, proj, fixture := perfAgentSetup(t, turns)
			if len(fixture.store.Entries()) != 4*turns+1 {
				t.Fatalf("entries = %d, want %d history messages plus one trailing prompt", len(fixture.store.Entries()), 4*turns+1)
			}
			if fixture.store.LeafID() != fixture.trailingEntryID {
				t.Fatalf("leaf = %q, want trailing prompt %q", fixture.store.LeafID(), fixture.trailingEntryID)
			}
			if got := fixture.store.ProjectionIfCached(); got == nil {
				t.Fatal("projection cache missing after setup projection")
			}
			if len(proj.Flat) != 4*turns+1 {
				t.Fatalf("projection flat messages = %d, want %d", len(proj.Flat), 4*turns+1)
			}
			last := proj.Flat[len(proj.Flat)-1]
			if last.Role != "user" || last.User == nil || last.User.Content != fixture.trailingPrompt {
				t.Fatalf("last projected message = %+v, want trailing prompt", last)
			}
			encodedMessages := 0
			for _, message := range proj.Flat {
				if message.User != nil {
					if text, ok := message.User.Content.(string); ok {
						encodedMessages += strings.Count(text, fixture.trailingPrompt)
					}
				}
			}
			if encodedMessages != 1 {
				t.Fatalf("trailing prompt count in projection = %d, want 1", encodedMessages)
			}
			usage, usageID, hasUsage := fixture.store.LastContextUsage()
			if !hasUsage || usage != fixture.lastUsage || usageID == "" {
				t.Fatalf("usage anchor = (%d, %q, %t), want (%d, nonempty, true)", usage, usageID, hasUsage, fixture.lastUsage)
			}
			cfg := perfAgentConfig()
			tokens := loop.projectedContextTokens(proj, cfg)
			wantTail := len(fixture.trailingPrompt)/4 + 10
			if tokens != usage+wantTail {
				t.Fatalf("projected tokens = %d, want usage %d plus trailing contribution %d", tokens, usage, wantTail)
			}
			if tokens <= usage {
				t.Fatalf("projected tokens = %d do not exceed usage anchor %d", tokens, usage)
			}
			if direct := ProjectedContextTokens(proj, cfg, usage, usageID, hasUsage); direct != tokens {
				t.Fatalf("projectedContextTokens = %d, ProjectedContextTokens = %d", tokens, direct)
			}
			req, err := loop.buildRequest(session.ConvertToLLM(proj.Flat), proj, cfg)
			if err != nil {
				t.Fatal(err)
			}
			perfAgentAssertRequest(t, req, fixture, cfg)
		})
	}
}

func BenchmarkPerfAgentContext(b *testing.B) {
	sizes := []struct {
		name  string
		turns int
	}{
		{name: "4", turns: 4},
		{name: "128", turns: 128},
	}
	for _, size := range sizes {
		size := size
		b.Run("Tokens/"+size.name, func(b *testing.B) {
			loop, proj, fixture := perfAgentSetup(b, size.turns)
			cfg := perfAgentConfig()
			var tokens int
			for b.Loop() {
				tokens = loop.projectedContextTokens(proj, cfg)
			}
			if tokens <= fixture.lastUsage {
				b.Fatalf("projected tokens = %d, want above usage anchor %d", tokens, fixture.lastUsage)
			}
		})
		b.Run("Request/"+size.name, func(b *testing.B) {
			loop, proj, _ := perfAgentSetup(b, size.turns)
			cfg := perfAgentConfig()
			var request provider.Request
			for b.Loop() {
				next, requestErr := loop.buildRequest(session.ConvertToLLM(proj.Flat), proj, cfg)
				if requestErr != nil {
					b.Fatal(requestErr)
				}
				request = next
			}
			if len(request.Messages) == 0 {
				b.Fatal("built request has no messages")
			}
		})
	}
}
