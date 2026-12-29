//go:build localperf

package app

import (
	"context"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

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
	// Only the target contains the missing fact. Keep all results the same size.
	prefix := strings.Repeat("sampled tool output with detail\n", 50)
	const fact = "EXACT_RECALL"
	source := prefix + fact
	other := prefix + "OTHER_RESULT"
	prompt := config.AssemblePrompt("/workspace", nil, nil, promptToolNames(nil, nil))
	const olderResults, newestBatch = 24, 6
	const totalResults = olderResults + newestBatch
	wantEdits := 0
	if enabled {
		// A count smaller than the newest batch still protects that whole batch.
		wantEdits = totalResults - max(keep, newestBatch)
	}
	var store *session.Store
	var cfg agent.Config
	type recordedResult struct{ callID, entryID, text string }
	var recorded []recordedResult
	var beforeRecall []provider.Message
	var summaries, sends, firstInput, cumulative int
	reference := regexp.MustCompile(`entryId="([0-9a-f]+)"`)
	answer := &provider.Response{Text: "finished", StopReason: "stop"}
	p := evictionComparisonProvider(func(req provider.Request) (*provider.Response, error) {
		if req.CompactionSummary {
			if len(req.Tools) != 0 || len(req.Messages) != 1 {
				return nil, fmt.Errorf("summary estimate requires one message and no tools")
			}
			summaries++
			text := rpcLastUserText(t, req)
			summaryInput := agent.EstimatedContext(&session.Projection{Flat: []session.AgentMessage{agentMessageUser(text)}}, agent.Config{System: req.System})
			cumulative += summaryInput
			t.Logf("summary input estimate=%d (no normal tools)", summaryInput)
			return &provider.Response{Text: "checkpoint summary", StopReason: "stop"}, nil
		}
		// Even the control must pay for the same prompt and paging tool.
		if req.System != prompt || len(req.Tools) != 1 || req.Tools[0].Name != readSessionToolName {
			return nil, fmt.Errorf("expected the comparison prompt and only %s", readSessionToolName)
		}
		sends++
		snap, err := store.ContextSnapshot()
		if err != nil {
			return nil, err
		}
		b := agent.ContextBreakdown(snap, cfg)
		if b.Incomplete {
			return nil, fmt.Errorf("incomplete context estimate on send %d", sends)
		}
		cumulative += b.CompositionTotal
		t.Logf("send %d: tool-results=%d prompt=%d schemas=%d total=%d", sends, b.ToolResults,
			b.CategoryTokens(agent.ContextCategorySystemPrompt), b.ToolDefinitions, b.CompositionTotal)
		if sends == 1 {
			firstInput = b.CompositionTotal
			var recallID string
			results := 0
			for _, msg := range req.Messages {
				for _, block := range msg.Content {
					if enabled && strings.Contains(block.Text, fact) {
						return nil, fmt.Errorf("first request still contains the evicted fact")
					}
				}
				if msg.Role != "toolResult" {
					continue
				}
				if results >= len(recorded) || msg.IsError || len(msg.Content) != 1 || msg.Content[0].Type != "text" {
					return nil, fmt.Errorf("invalid result for %s", msg.ToolCallID)
				}
				// Equal edit counts can hide a swap across the retention boundary.
				want := recorded[results]
				if msg.ToolCallID != want.callID {
					return nil, fmt.Errorf("got result for %s, want %s", msg.ToolCallID, want.callID)
				}
				if results < wantEdits {
					match := reference.FindStringSubmatch(msg.Content[0].Text)
					if len(match) != 2 || match[1] != want.entryID {
						return nil, fmt.Errorf("wrong or missing reference for %s", msg.ToolCallID)
					}
					if results == 0 {
						recallID = match[1]
					}
				} else if msg.Content[0].Text != want.text {
					return nil, fmt.Errorf("protected result %s changed", msg.ToolCallID)
				}
				results++
			}
			if results != totalResults {
				return nil, fmt.Errorf("got %d tool results, want %d", results, totalResults)
			}
			if !recall {
				return answer, nil
			}
			beforeRecall = req.Messages
			call := provider.Block{Type: "toolCall", ID: "recall", Name: readSessionToolName, Arguments: map[string]any{
				"action": session.HistoryActionPage, "entryId": recallID, "maxTokens": 1000,
			}}
			return &provider.Response{StopReason: "toolUse", ToolCalls: []provider.Block{call}}, nil
		}
		if !recall || sends != 2 {
			return nil, fmt.Errorf("unexpected request on send %d", sends)
		}
		// The follow-up estimate includes the same history plus the call and its result.
		if len(req.Messages) != len(beforeRecall)+2 || !reflect.DeepEqual(req.Messages[:len(beforeRecall)], beforeRecall) {
			return nil, fmt.Errorf("recall request did not preserve the edited history")
		}
		assistant := req.Messages[len(beforeRecall)]
		if assistant.Role != "assistant" || len(assistant.Content) != 1 {
			return nil, fmt.Errorf("expected one replayed recall call")
		}
		call := assistant.Content[0]
		page := session.HistoryPage{EntryID: recorded[0].entryID, Total: utf8.RuneCountInString(source)}
		if call.Type != "toolCall" || call.ID != "recall" || call.Name != readSessionToolName ||
			call.Arguments["action"] != session.HistoryActionPage || call.Arguments["entryId"] != page.EntryID {
			return nil, fmt.Errorf("wrong replayed recall call for %s", page.EntryID)
		}
		last := req.Messages[len(req.Messages)-1]
		if last.Role != "toolResult" || last.ToolCallID != call.ID || last.ToolName != call.Name || last.IsError ||
			len(last.Content) != 1 || last.Content[0].Type != "text" || last.Content[0].Text != page.Header()+source {
			return nil, fmt.Errorf("expected the exact page for %s", page.EntryID)
		}
		return answer, nil
	})
	// Keep all tool results but leave the older turn outside the cut.
	s, store, _ := newRPCTestRunner(t, p, nil, 15_000)
	s.r.settings.DefaultTools = nil
	s.r.cfg.EvictToolResults = enabled
	s.r.cfg.KeepRecentToolResults = keep
	s.r.prompt = prompt
	cfg = s.runConfig()
	appendMessage := func(m session.AgentMessage) string {
		id, err := store.AppendMessage(m)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	appendMessage(agentMessageUser("older turn to summarize"))
	cut := appendMessage(agentMessageUser(strings.Repeat("x", 20_000)))
	for i := range olderResults {
		callID := fmt.Sprintf("old-%d", i)
		text := other
		if i == 0 {
			text = source
		}
		_, entryID := seedHistoryPairWithID(t, store, callID, text)
		recorded = append(recorded, recordedResult{callID, entryID, text})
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
		entryID := appendMessage(session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
			Role: "toolResult", ToolCallID: b.Call.ID, ToolName: "read",
			Content: []session.UserContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: other}}},
		}})
		recorded = append(recorded, recordedResult{b.Call.ID, entryID, other})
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
	var cuts []string
	for _, e := range store.Entries() {
		if e.ContextEdit != nil {
			edits++
		}
		if e.Compaction != nil {
			cuts = append(cuts, e.Compaction.FirstKeptEntryID)
		}
	}
	if len(cuts) != 1 || cuts[0] != cut {
		t.Fatalf("got checkpoint cuts %v, want one cut at %s", cuts, cut)
	}
	if err := s.loop.Submit(t.Context(), "continue", cfg); err != nil {
		t.Fatal(err)
	}
	wantSends := 1
	if recall {
		wantSends++
	}
	if summaries != 1 || edits != wantEdits || sends != wantSends {
		t.Fatalf("summaries=%d edits=%d/%d sends=%d/%d", summaries, edits, wantEdits, sends, wantSends)
	}
	t.Logf("enabled=%t cumulative estimate=%d extra normal sends=%d edits=%d post-checkpoint cost=%s exact recall=%t", enabled, cumulative, sends-1, edits, editCost, sends == 2)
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
