package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/event"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/tools"
)

func TestHiddenContinuationAddsModelContextWithoutVisibleTranscript(t *testing.T) {
	store, _, fake, loop, _ := testSetup(t)
	fake.Responses = []*provider.Response{{Text: "first turn", StopReason: "stop"}, {Text: "final turn", StopReason: "stop"}}
	continuations := 0
	cfg := Config{
		Model: modelMeta(),
		ContinueOnEnd: func() (string, string, bool, error) {
			continuations++
			if continuations == 1 {
				return "psi.loop.nudge", "continue the active task", true, nil
			}
			return "", "", false, nil
		},
	}
	if err := loop.Submit(context.Background(), "start", cfg); err != nil {
		t.Fatal(err)
	}
	if len(fake.Calls) != 2 {
		t.Fatalf("provider requests = %d, want continuation request", len(fake.Calls))
	}
	last := fake.Calls[1].Messages[len(fake.Calls[1].Messages)-1]
	if last.Role != "user" || !containsBlockText(last.Content, "continue the active task") {
		t.Fatalf("hidden continuation request message = %+v", last)
	}
	var timeline strings.Builder
	if _, err := store.Timeline(true, 0, func(item session.TranscriptItem) bool {
		timeline.WriteString(item.Text)
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(timeline.String(), "continue the active task") {
		t.Fatalf("hidden continuation appeared in transcript: %s", timeline.String())
	}
}

func TestDynamicToolsUpdateAfterInternalToolStateChanges(t *testing.T) {
	_, _, fake, loop, _ := testSetup(t)
	control := provider.ToolDef{Name: "loop_done", Description: "claim completion", Schema: map[string]any{"type": "object"}}
	active := true
	fake.Responses = []*provider.Response{
		{Text: "control", StopReason: "toolUse", ToolCalls: []provider.Block{{Type: "toolCall", ID: "control-1", Name: "loop_done", Arguments: map[string]any{"reason": "complete"}}}},
		{Text: "finished", StopReason: "stop"},
	}
	cfg := Config{
		Model: modelMeta(),
		DynamicConfig: func() (string, []config.PromptSection, []provider.ToolDef) {
			if active {
				return "active loop", nil, []provider.ToolDef{control}
			}
			return "normal", nil, nil
		},
		InternalTools: map[string]InternalToolHandler{
			"loop_done": func(_ context.Context, _ tools.Invocation) tools.Result {
				active = false
				return tools.Result{Content: []tools.Block{{Type: "text", Text: "loop complete"}}}
			},
		},
	}
	if err := loop.Submit(context.Background(), "start", cfg); err != nil {
		t.Fatal(err)
	}
	if len(fake.Calls) != 2 || len(fake.Calls[0].Tools) != 1 || fake.Calls[0].Tools[0].Name != "loop_done" || len(fake.Calls[1].Tools) != 0 {
		t.Fatalf("dynamic tool sets = %#v", []any{fake.Calls[0].Tools, fake.Calls[1].Tools})
	}
	if fake.Calls[1].System != "normal" {
		t.Fatalf("refreshed system prompt = %q", fake.Calls[1].System)
	}
}

func containsBlockText(blocks []provider.Block, want string) bool {
	for _, block := range blocks {
		if block.Type == "text" && strings.Contains(block.Text, want) {
			return true
		}
	}
	return false
}

func TestListLoopStopDuringLateRequestPreparation(t *testing.T) {
	_, _, fake, l, _ := testSetup(t)
	l.FollowUp("late input")
	stopped := false
	cfg := Config{
		Model:              modelMeta(),
		StopBeforeContinue: func() bool { return stopped },
		DynamicConfig: func() (string, []config.PromptSection, []provider.ToolDef) {
			// The user stops after queue admission, while tools are being selected.
			stopped = true
			return "stale task", nil, nil
		},
	}
	if err := l.ContinuePending(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	if !stopped || fake.CallCount() != 0 {
		t.Fatalf("stopped during preparation=%v requests=%d", stopped, fake.CallCount())
	}
}

func TestListLoopStopDuringEndTurnSummaryRetry(t *testing.T) {
	store, reg, fake, _, _ := testSetup(t)
	if _, err := store.AppendMessage(userMsg("older task")); err != nil {
		t.Fatal(err)
	}
	appendAssistantText(t, store, strings.Repeat("older context ", 2000))
	fake.Errors = []error{errors.New(autoRetryTransientError)}
	fake.Responses = []*provider.Response{nil, {Text: "checkpoint", StopReason: "stop"}}
	stopped := false
	l := New(store, reg, fake, func(e event.Event) {
		if e.Type == event.SummarizationRetryScheduled {
			stopped = true
		}
	})
	l.Steer("pending")
	cfg := Config{Model: modelMeta(), KeepRecentTokens: 10, RetryAttempts: 1, StopBeforeContinue: func() bool { return stopped }}
	if err := l.CompactEndTurn(t.Context(), cfg, ""); err != nil {
		t.Fatal(err)
	}
	// Stop permits the checkpoint to finish but must not start queued work.
	reqs := fake.Requests()
	if len(reqs) != 2 || !reqs[0].CompactionSummary || !reqs[1].CompactionSummary || store.CompactionCount() != 1 {
		t.Fatalf("requests=%d checkpoints=%d", len(reqs), store.CompactionCount())
	}
	if got := l.PendingSteering(); len(got) != 1 || got[0] != "pending" {
		t.Fatalf("pending steering = %q", got)
	}
}

func TestListLoopStopDuringRetryAndLateContinuation(t *testing.T) {
	calls := 0
	h := newAutoRetryHarness(t, func(context.Context, provider.Request, func(provider.Delta)) (*provider.Response, error) {
		calls++
		return nil, errors.New(autoRetryTransientError)
	}, 1)
	h.cfg.RetryBaseDelayMs = 0
	stopped := false
	h.cfg.StopBeforeContinue = func() bool { return stopped }
	h.loop.sink = func(e event.Event) {
		h.rec.record(e)
		if e.Type == event.AutoRetryStart {
			h.loop.FollowUp("retain this")
			stopped = true
		}
	}
	if err := h.loop.Submit(h.ctx, "task", h.cfg); err != nil {
		t.Fatal(err)
	}
	h.rec.wantCancelledEnd(t, 1)
	// An independent late-queue attempt must respect the same stop.
	if err := h.loop.ContinuePending(h.ctx, h.cfg); err != nil {
		t.Fatal(err)
	}
	if got := h.loop.ClearFollowUp(); calls != 1 || len(got) != 1 || got[0] != "retain this" {
		t.Fatalf("sends=%d, recovered follow-up=%q", calls, got)
	}
}

func TestListLoopResponseSettlementRequiresCompleteResponse(t *testing.T) {
	for _, tc := range []struct {
		name       string
		stopReason string
		wantError  string
		failures   int
		sends      int
		tool       bool
		cancel     bool
	}{
		{name: "transient_then_tool", failures: 1, sends: 2, stopReason: "toolUse", tool: true},
		{name: "transient_then_plain", failures: 1, sends: 2, stopReason: "stop"},
		{name: "exhaustion", failures: 3, sends: 3, wantError: autoRetryTransientError},
		{name: "nonretryable", sends: 1, wantError: "invalid request"},
		{name: "cancel_backoff", failures: 1, sends: 1, cancel: true, wantError: "context canceled"},
		{name: "aborted", stopReason: "aborted", tool: true, sends: 1, wantError: "provider stopped: aborted"},
		{name: "output_limit", stopReason: "length", tool: true, sends: 1, wantError: "output limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sends, settled, handled int
			fake := reviewProvider(func(context.Context, provider.Request, func(provider.Delta)) (*provider.Response, error) {
				sends++
				if sends > tc.sends {
					t.Error("unexpected provider call")
					return nil, errors.New("unexpected provider call")
				}
				if sends <= tc.failures {
					return nil, errors.New(autoRetryTransientError)
				}
				if tc.stopReason == "" {
					return nil, errors.New(tc.wantError)
				}
				resp := &provider.Response{StopReason: tc.stopReason}
				if tc.tool {
					resp.ToolCalls = []provider.Block{{Type: "toolCall", Name: "loop_next", ID: "next"}}
				} else {
					resp.Text = "Successful plain reply"
				}
				return resp, nil
			})
			h := newAutoRetryHarness(t, fake, 2)
			h.cfg.RetryBaseDelayMs = 0
			if tc.cancel {
				// Keep the timer out of the ready set when AutoRetryStart cancels.
				h.cfg.RetryBaseDelayMs = 60000
				h.loop.sink = func(e event.Event) {
					h.rec.record(e)
					if e.Type == event.AutoRetryStart {
						h.cancel()
					}
				}
			}
			h.cfg.Tools = []provider.ToolDef{{Name: "loop_next", Schema: map[string]any{"type": "object"}}}
			h.cfg.InternalTools = map[string]InternalToolHandler{"loop_next": func(context.Context, tools.Invocation) tools.Result {
				handled++
				return tools.Result{Content: []tools.Block{{Type: "text", Text: "received"}}}
			}}
			h.cfg.AfterResponse = func(_ context.Context, calls int) (bool, error) {
				settled++
				if calls != handled {
					t.Errorf("settlement ran before all calls: callback=%d handled=%d", calls, handled)
				}
				proj, err := h.store.Projection()
				if err != nil {
					return true, err
				}
				last := proj.Flat[len(proj.Flat)-1]
				if calls > 0 && last.Role != "toolResult" || calls == 0 && last.Role != "assistant" {
					t.Errorf("settlement preceded persistence: last role %q", last.Role)
				}
				return true, nil
			}
			err := h.loop.Submit(h.ctx, "start", h.cfg)
			if tc.wantError == "" {
				if err != nil || settled != 1 || tc.tool != (handled == 1) {
					t.Fatalf("successful settlement: err=%v callbacks=%d tool runs=%d", err, settled, handled)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantError) || settled != 0 || handled != 0 {
				t.Fatalf("failed response: err=%v callbacks=%d tool runs=%d", err, settled, handled)
			}
			if sends != tc.sends {
				t.Fatalf("sends = %d, want %d", sends, tc.sends)
			}
			if tc.cancel {
				h.rec.wantCancelledEnd(t, 1)
			}
		})
	}
}
