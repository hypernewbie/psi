//go:build localperf

package app

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/event"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/tools"
)

type evictionComparisonProvider func(provider.Request) (*provider.Response, error)

func (p evictionComparisonProvider) Send(_ context.Context, req provider.Request, _ func(provider.Delta)) (*provider.Response, error) {
	return p(req)
}
func (evictionComparisonProvider) CloseIdle() {}

func TestCheckpointEvictionComparison(t *testing.T) {
	// Measure the control in the parent so a filtered subtest still has a baseline.
	offInput := measureCheckpointInput(t, false, 4, false)
	for _, keep := range []int{0, 4, 8} {
		for _, recall := range []bool{false, true} {
			t.Run(fmt.Sprintf("keep-%d/recall=%t", keep, recall), func(t *testing.T) {
				if input := measureCheckpointInput(t, true, keep, recall); input >= offInput {
					t.Fatalf("first request did not shrink: enabled=%d disabled=%d", input, offInput)
				}
			})
		}
	}
}

func measureCheckpointInput(t *testing.T, enabled bool, keep int, recall bool) int {
	source := strings.Repeat("sampled tool output with detail\n", 50) + "EXACT_RECALL"
	var store *session.Store
	var cfg agent.Config
	var cut, target string
	var summaries, sends, firstInput, cumulative int
	var recovered bool
	reference := regexp.MustCompile(`entryId="([0-9a-f]+)"`)
	answer := &provider.Response{Text: "finished", StopReason: "stop"}
	p := evictionComparisonProvider(func(req provider.Request) (*provider.Response, error) {
		if req.CompactionSummary {
			summaries++
			text := req.Messages[0].Content[0].Text
			summaryInput := agent.EstimatedContext(&session.Projection{Flat: []session.AgentMessage{agentMessageUser(text)}}, agent.Config{System: req.System})
			cumulative += summaryInput
			t.Logf("summary input estimate=%d (no normal tools)", summaryInput)
			return &provider.Response{Text: "checkpoint summary", StopReason: "stop"}, nil
		}
		sends++
		snap, err := store.ContextSnapshot()
		if err != nil {
			return nil, err
		}
		b := agent.ContextBreakdown(snap, cfg)
		cumulative += b.CompositionTotal
		t.Logf("send %d: tool-results=%d prompt=%d schemas=%d total=%d", sends, b.ToolResults,
			b.CategoryTokens(agent.ContextCategorySystemPrompt), b.ToolDefinitions, b.CompositionTotal)
		switch sends {
		case 1:
			firstInput = b.CompositionTotal
			if !recall {
				return answer, nil
			}
			for _, msg := range req.Messages {
				if msg.Role != "toolResult" || msg.ToolCallID != "old-0" || len(msg.Content) != 1 {
					continue
				}
				match := reference.FindStringSubmatch(msg.Content[0].Text)
				if len(match) == 2 && match[1] == target {
					return &provider.Response{StopReason: "toolUse", ToolCalls: []provider.Block{{Type: "toolCall", ID: "recall", Name: "read_session", Arguments: map[string]any{
						"action": "page", "entryId": match[1], "maxTokens": 1000,
					}}}}, nil
				}
			}
		case 2:
			last := req.Messages[len(req.Messages)-1]
			if last.Role == "toolResult" && last.ToolCallID == "recall" && !last.IsError && len(last.Content) == 1 {
				_, text, ok := strings.Cut(last.Content[0].Text, "\n\n")
				recovered = ok && text == source
				if recovered {
					return answer, nil
				}
			}
		}
		return nil, fmt.Errorf("unexpected request or missing exact recall on send %d", sends)
	})
	s, st, _ := newRPCTestRunner(t, p, nil, 15000)
	store = st
	settingsPath := filepath.Join(s.r.agentDir, "settings.json")
	writeAppFile(t, settingsPath, fmt.Sprintf(`{"compaction":{"evictToolResults":%t,"keepRecentToolResults":%d}}`, enabled, keep))
	loaded, err := config.LoadSettings(settingsPath, "", false)
	if err != nil {
		t.Fatal(err)
	}
	s.r.settings = loaded.Settings
	s.r.settings.DefaultTools = nil
	s.r.cfg.EvictToolResults = loaded.Settings.Compaction.EvictToolResults
	s.r.cfg.KeepRecentToolResults = loaded.Settings.Compaction.KeepRecentToolResults
	s.r.prompt = config.AssemblePrompt("/workspace", nil, nil, promptToolNames(nil, nil))
	cfg = s.runConfig()
	appendMessage := func(m session.AgentMessage) string {
		id, err := store.AppendMessage(m)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	appendMessage(agentMessageUser("older turn to summarize"))
	cut = appendMessage(agentMessageUser(strings.Repeat("x", 20000)))
	const olderResults, newestBatch = 24, 6
	for i := range olderResults {
		_, id := seedHistoryPairWithID(t, store, fmt.Sprintf("old-%d", i), source)
		if i == 0 {
			target = id
		}
	}
	var calls []session.ContentBlock
	for i := range newestBatch {
		id := fmt.Sprintf("new-%d", i)
		calls = append(calls, session.ContentBlock{Type: "toolCall", Call: &session.ToolCall{Type: "toolCall", ID: id, Name: "read", Arguments: map[string]any{"path": "synthetic.txt"}}})
	}
	appendMessage(session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
		Role: "assistant", API: "anthropic-messages", Provider: "anthropic", Model: cfg.Model.ID, StopReason: "toolUse", Content: calls,
	}})
	for _, b := range calls {
		appendMessage(session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
			Role: "toolResult", ToolCallID: b.Call.ID, ToolName: "read",
			Content: []session.UserContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: source}}},
		}})
	}
	var committed time.Time
	s.loop = s.r.newLoop(func(e event.Event) {
		if e.Type == event.CompactionEnd && e.Err == nil {
			committed = time.Now()
		}
	})
	if err := s.loop.Compact(t.Context(), cfg, ""); err != nil {
		t.Fatal(err)
	}
	if committed.IsZero() {
		t.Fatal("missing successful checkpoint event")
	}
	editCost := time.Since(committed)
	var edits int
	for _, e := range store.Entries() {
		if e.ContextEdit != nil {
			edits++
		}
		if e.Compaction != nil && e.Compaction.FirstKeptEntryID != cut {
			t.Fatal("comparison used a different cut")
		}
	}
	if err := s.loop.Submit(t.Context(), "continue", cfg); err != nil {
		t.Fatal(err)
	}
	wantSends, wantEdits := 1, 0
	if enabled {
		wantEdits = olderResults + newestBatch - max(keep, newestBatch)
	}
	if recall {
		wantSends++
	}
	if summaries != 1 || edits != wantEdits || sends != wantSends || recovered != recall {
		t.Fatalf("summaries=%d edits=%d/%d sends=%d/%d recovered=%t", summaries, edits, wantEdits, sends, wantSends, recovered)
	}
	t.Logf("enabled=%t cumulative estimate=%d extra normal sends=%d edits=%d post-checkpoint cost=%s exact recall=%t", enabled, cumulative, sends-1, edits, editCost, recovered)
	return firstInput
}

func BenchmarkReadSessionPage(b *testing.B) {
	for _, depth := range []int{16, 512} {
		for _, mode := range []string{"Cold", "Warm"} {
			b.Run(fmt.Sprintf("Depth%d/%s", depth, mode), func(b *testing.B) {
				dir := b.TempDir()
				store, err := session.New(session.OpenOptions{Cwd: dir, AgentDir: dir, SessionDir: dir, Persist: false})
				if err != nil {
					b.Fatal(err)
				}
				const payload = "short page"
				var parent, leaf string
				for range depth {
					parent = leaf
					leaf, err = store.AppendMessage(agentMessageUser(payload))
					if err != nil {
						b.Fatal(err)
					}
				}
				r := &runtime{store: store}
				invocation := tools.Invocation{Arguments: map[string]any{"action": "page", "entryId": parent, "offset": 0}}
				page := session.HistoryPage{EntryID: parent, Total: len(payload)}
				want := page.Header() + payload
				check := func(result tools.Result) {
					if result.IsError || len(result.Content) != 1 || result.Content[0].Text != want {
						b.Fatalf("unexpected page: %+v", result)
					}
				}
				if mode == "Warm" {
					check(r.readSessionHandler(b.Context(), invocation))
				}
				b.ReportAllocs()
				b.StopTimer()
				b.ResetTimer()
				for range b.N {
					if mode == "Cold" {
						if err := store.Branch(parent); err != nil {
							b.Fatal(err)
						}
						if err := store.Branch(leaf); err != nil {
							b.Fatal(err)
						}
					}
					b.StartTimer()
					result := r.readSessionHandler(b.Context(), invocation)
					b.StopTimer()
					check(result)
				}
			})
		}
	}
}
