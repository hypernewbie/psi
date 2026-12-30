package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/event"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
)

func TestRPCImmediateAbortAndBusyAdmission(t *testing.T) {
	for i := 0; i < 20; i++ {
		block := newRPCBlockingProvider()
		s, _, log := newRPCTestRunner(t, block, nil)
		first := s.handle(rpcCommand{Type: "prompt", Message: "hello"})
		if first == nil || !first.Success {
			t.Fatalf("prompt: %+v", first)
		}
		second := s.handle(rpcCommand{Type: "prompt", Message: "must not start"})
		if second == nil || second.Success {
			t.Fatalf("second prompt accepted: %+v", second)
		}
		s.handle(rpcCommand{Type: "abort"})
		objs := log.waitFor(t, "immediate abort", isType("agent_settled"))
		if objs[len(objs)-1]["aborted"] != true {
			t.Fatalf("not aborted: %v", objs)
		}
		close(block.release)
	}
}

func TestRPCResumedTranscriptNotReplayed(t *testing.T) {
	fake := &provider.Fake{Responses: []*provider.Response{{Text: "new answer", StopReason: "stop"}}}
	s, store, log := newRPCTestRunner(t, fake, nil)
	_, err := store.AppendMessage(session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{Role: "assistant", Content: []session.ContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: "old answer"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	resp := s.handle(rpcCommand{Type: "prompt", Message: "new question"})
	if !resp.Success {
		t.Fatalf("prompt: %+v", resp)
	}
	objs := log.waitFor(t, "settled", isType("agent_settled"))
	for _, obj := range objs {
		raw, _ := json.Marshal(obj)
		if obj["type"] == "message_end" && strings.Contains(string(raw), "old answer") {
			t.Fatalf("replayed old message: %v", obj)
		}
	}
}

func TestRPCModelSwitchRebuildsLoop(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "test")
	s, _, _ := newRPCTestRunner(t, &provider.Fake{}, nil)
	old := s.loop
	resp := s.handle(rpcCommand{Type: "set_model", Provider: "anthropic", ModelID: "rpc-test-model-2"})
	if !resp.Success {
		t.Fatalf("switch: %+v", resp)
	}
	if s.loop == old {
		t.Fatal("model switch retained old agent loop and provider")
	}
}

func newOverflowRunner(t *testing.T) (*rpcRunner, *provider.Fake, *rpcLog) {
	t.Helper()
	fake := &provider.Fake{
		Errors:    []error{&provider.ProviderError{Kind: provider.ErrContextLimit, Status: 400, Message: "context full"}},
		Responses: []*provider.Response{nil, {Text: "summary", StopReason: "stop"}},
	}
	s, store, log := newRPCTestRunner(t, fake, nil)
	s.r.cfg.AutoCompact = true
	// The second user message crosses the retention budget, so the cut
	// preserves the read that exceeds the overflow text limit.
	for _, text := range []string{"older request", strings.Repeat("u", 12000)} {
		if _, err := store.AppendMessage(agentMessageUser(text)); err != nil {
			t.Fatal(err)
		}
	}
	seedHistoryPair(t, store, strings.Repeat("x", 9000))
	return s, fake, log
}

func TestReloadAfterOverflowCheckpoint(t *testing.T) {
	for _, mode := range []string{"prompt", "bump"} {
		t.Run(mode, func(t *testing.T) {
			s, fake, _ := newOverflowRunner(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			worker := s.r.newLoop(func(e event.Event) {
				if e.Type == event.CompactionEnd && e.Err == nil {
					cancel()
				}
			})
			var err error
			if mode == "bump" {
				err = worker.Bump(ctx, s.runConfig())
			} else {
				err = worker.Submit(ctx, "continue", s.runConfig())
			}
			if s.r.store.CompactionCount() != 1 || fake.CallCount() != 2 || !errors.Is(err, context.Canceled) {
				t.Fatalf("checkpoints=%d sends=%d err=%v", s.r.store.CompactionCount(), fake.CallCount(), err)
			}
			if reloadCanReplayCancellation(err) {
				t.Fatalf("reload would replay the interrupted turn after a saved checkpoint: %v", err)
			}
		})
	}
}

func TestRPCOverflowAbortSettlement(t *testing.T) {
	for _, tc := range []struct {
		name      string
		abortAt   event.Type
		failWrite bool
	}{
		{"cancel only", event.CompactionEnd, false},
		{"edit fails before abort", event.RunEnd, true},
		{"interruption marker fails after abort", event.CompactionEnd, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, fake, log := newOverflowRunner(t)
			store := s.r.store
			failure := errors.New("synthetic post-checkpoint write failure")
			s.loop = s.r.newLoop(func(e event.Event) {
				s.sink(e)
				if tc.failWrite && e.Type == event.CompactionEnd && e.Err == nil {
					store.FailWritesForTest(failure)
				}
				if e.Type == tc.abortAt {
					s.cancelActive()
				}
			})
			if resp := s.handle(rpcCommand{Type: "prompt", Message: "continue"}); resp == nil || !resp.Success {
				t.Fatalf("prompt: %+v", resp)
			}
			s.waitWorkers()
			if store.CompactionCount() != 1 || fake.CallCount() != 2 || errors.Is(store.WriteError(), failure) != tc.failWrite {
				t.Fatalf("checkpoints=%d sends=%d write error=%v", store.CompactionCount(), fake.CallCount(), store.WriteError())
			}
			var frames []string
			for _, obj := range log.objects(t) {
				kind, _ := obj["type"].(string)
				switch kind {
				case "compaction_end":
					if obj["reason"] != event.CompactionOverflow || obj["result"] == nil {
						t.Errorf("expected a saved overflow checkpoint: %v", obj)
					}
				case "extension_error":
					message, _ := obj["error"].(string)
					if !strings.Contains(message, failure.Error()) {
						t.Errorf("missing write error: %v", obj)
					}
				case "agent_settled":
					if obj["aborted"] != true {
						t.Errorf("expected aborted settlement: %v", obj)
					}
				default:
					continue
				}
				frames = append(frames, kind)
			}
			want := "compaction_end agent_settled"
			if tc.failWrite {
				want = "compaction_end extension_error agent_settled"
			}
			if got := strings.Join(frames, " "); got != want {
				t.Fatalf("frames = %s, want %s", got, want)
			}
		})
	}
}

func TestCheckpointEvictionRPCSettlement(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		name := "storage"
		if cancelled {
			name = "cancelled"
		}
		t.Run(name, func(t *testing.T) {
			fake := &provider.Fake{Responses: []*provider.Response{{Text: "summary", StopReason: "stop"}}}
			s, store, log := newRPCTestRunner(t, fake, nil, 2000)
			s.r.cfg.EvictToolResults = true
			seedCheckpointEviction(t, store, strings.Repeat("old tool text ", 80))
			failure := errors.New("synthetic disk failure")
			s.loop = s.r.newLoop(func(e event.Event) {
				s.sink(e)
				if e.Type != event.CompactionEnd || e.Err != nil {
					return
				}
				// The checkpoint is visible but the compact worker still owns
				// the loop until the retained edits and terminal response settle.
				if resp := s.handle(rpcCommand{Type: "prompt", Message: "too early"}); resp == nil || resp.Success {
					t.Error("prompt admitted before checkpoint edits settled")
				}
				if cancelled {
					s.cancelActive()
				} else {
					store.FailWritesForTest(failure)
				}
			})
			if resp := s.handle(rpcCommand{Type: "compact", ID: strptr("compact")}); resp != nil {
				t.Fatalf("compact admission=%+v", resp)
			}
			s.waitWorkers()
			var frames []string
			for _, o := range log.objects(t) {
				kind, _ := o["type"].(string)
				switch kind {
				case "compaction_end":
					if o["result"] == nil || o["errorMessage"] != nil {
						t.Errorf("saved checkpoint reported failure: %v", o)
					}
				case "agent_settled":
					if o["aborted"] != cancelled {
						t.Errorf("wrong settlement: %v", o)
					}
				case "response":
					if o["id"] != "compact" || o["success"] != true {
						t.Errorf("wrong compact response: %v", o)
					}
				case "extension_error":
					message, _ := o["error"].(string)
					if !strings.Contains(message, failure.Error()) {
						t.Errorf("missing storage failure: %v", o)
					}
				default:
					continue
				}
				frames = append(frames, kind)
			}
			want := "compaction_end extension_error agent_settled response"
			if cancelled {
				want = "compaction_end agent_settled response"
			}
			if strings.Join(frames, " ") != want || fake.CallCount() != 1 {
				t.Fatalf("wrong settlement or extra work: %v; sends=%d", frames, fake.CallCount())
			}
		})
	}
}

func TestCheckpointEvictionRPCAbortPreservesWriteFailure(t *testing.T) {
	t.Run("edit fails before abort", func(t *testing.T) { testRPCCheckpointWriteFailure(t, event.RunEnd, true) })
	t.Run("interruption marker fails after abort", func(t *testing.T) { testRPCCheckpointWriteFailure(t, event.CompactionEnd, true) })
	t.Run("rename fails before abort with eviction off", func(t *testing.T) {
		testRPCCheckpointWriteFailure(t, event.CompactionEnd, false)
	})
}

func testRPCCheckpointWriteFailure(t *testing.T, abortAt event.Type, evict bool) {
	t.Helper()
	fake := &provider.Fake{Responses: []*provider.Response{{Text: "summary", StopReason: "stop"}}}
	s, store, log := newRPCTestRunner(t, fake, nil, 2000)
	s.r.cfg.AutoCompact = true
	s.r.cfg.ReserveTokens = s.r.cfg.Model.ContextWindow - 1000
	s.r.cfg.EvictToolResults = evict
	seedCheckpointEviction(t, store, strings.Repeat("recorded ", 200))
	failure := errors.New("synthetic post-checkpoint write failure")
	s.loop = s.r.newLoop(func(e event.Event) {
		s.sink(e)
		if e.Type == event.CompactionEnd && e.Err == nil {
			store.FailWritesForTest(failure)
			if !evict {
				// Without an edit to attempt, only a separate session write
				// can block the store before the abort reaches the agent.
				if _, err := store.AppendSessionInfo("renamed during compaction"); !errors.Is(err, failure) {
					t.Errorf("rename at checkpoint: %v, want %v", err, failure)
				}
			}
		}
		if e.Type == abortAt {
			s.cancelActive()
		}
	})
	if resp := s.handle(rpcCommand{Type: "prompt", Message: "continue"}); resp == nil || !resp.Success {
		t.Fatalf("prompt: %+v", resp)
	}
	s.waitWorkers()
	objects := log.objects(t)
	if store.CompactionCount() != 1 || !errors.Is(store.WriteError(), failure) || fake.CallCount() != 1 || !hasEvent(objects, "agent_settled", map[string]any{"aborted": true}) {
		t.Fatal("expected a blocked store and an aborted run after the summary")
	}
	for _, obj := range objects {
		if obj["type"] == "agent_settled" {
			break
		}
		if message, ok := obj["error"].(string); obj["type"] == "extension_error" && ok && strings.Contains(message, failure.Error()) {
			return
		}
	}
	t.Fatal("abort hid the post-checkpoint write failure before settlement")
}

func TestRPCAutomaticCompactionPublishesCompletion(t *testing.T) {
	s, _, log := newRPCTestRunner(t, &provider.Fake{}, nil)
	s.sink(event.Event{Type: event.CompactionStart, State: event.CompactionThreshold})
	if resp := s.handle(rpcCommand{Type: "compact"}); resp == nil || resp.Success {
		t.Fatalf("manual compact displaced the active automatic summary: %+v", resp)
	}
	s.sink(event.Event{Type: event.CompactionEnd, State: event.CompactionThreshold, Err: errors.New("failed")})
	if !hasEvent(log.objects(t), "compaction_end", map[string]any{"reason": "threshold", "errorMessage": "failed"}) {
		t.Fatalf("missing automatic compaction outcome: %v", log.objects(t))
	}
}

func TestRPCSummarizationRetryUsesPiEvents(t *testing.T) {
	s, _, log := newRPCTestRunner(t, &provider.Fake{}, nil)
	s.sink(event.Event{Type: event.SummarizationRetryScheduled, RetryAttempt: 1, RetryMaximum: 3, RetryDelayMs: 2000, Text: "stream was interrupted"})
	s.sink(event.Event{Type: event.SummarizationRetryAttemptStart, State: event.CompactionThreshold})
	s.sink(event.Event{Type: event.SummarizationRetryFinished})
	objs := log.objects(t)
	if !hasEvent(objs, "summarization_retry_scheduled", map[string]any{"attempt": float64(1), "maxAttempts": float64(3), "delayMs": float64(2000), "errorMessage": "stream was interrupted"}) ||
		!hasEvent(objs, "summarization_retry_attempt_start", map[string]any{"source": "compaction", "reason": "threshold"}) ||
		!hasEvent(objs, "summarization_retry_finished", nil) {
		t.Fatalf("missing Pi summarization retry events: %v", objs)
	}
	if hasEvent(objs, "auto_retry_start", nil) {
		t.Fatalf("summary retry was reported as an assistant-turn retry: %v", objs)
	}
}

func TestRPCEmptyCompactionDoesNotResetTranscript(t *testing.T) {
	s, _, log := newRPCTestRunner(t, &provider.Fake{}, nil)
	if resp := s.handle(rpcCommand{Type: "compact"}); resp != nil {
		t.Fatalf("compact admission must be asynchronous, got %+v", resp)
	}
	log.waitFor(t, "empty compact response", func(obj map[string]any) bool {
		return obj["type"] == "response" && obj["command"] == "compact"
	})
	objects := log.objects(t)
	var got map[string]any
	for _, obj := range objects {
		if obj["type"] == "response" && obj["command"] == "compact" {
			got = obj
		}
	}
	if got == nil || got["success"] != false {
		t.Fatalf("empty compaction response = %v, want failure", got)
	}
	if hasEvent(objects, "compaction_end", nil) {
		t.Fatal("unstarted compaction emitted destructive reset event")
	}
}
