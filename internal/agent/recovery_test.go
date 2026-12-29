package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/event"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/tools"
)

// P2-090: bounded context-limit recovery — one safe compaction + retry, no repeated tools.
func TestContextLimitRecovery(t *testing.T) {
	for _, mode := range []string{"success", "repeated limit", "partial response"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			store, err := session.New(session.OpenOptions{Cwd: dir, SessionDir: dir, AgentDir: dir, Persist: false})
			if err != nil {
				t.Fatal(err)
			}
			cfg := Config{Model: provider.ModelMeta{ID: "m", ContextWindow: 100000, MaxTokens: 4096}, AutoCompact: true, KeepRecentTokens: 1, Tools: tools.Definitions([]string{"write"})}
			store.AppendMessage(userMsg("older request"))
			store.AppendMessage(toSessionAssistant(&provider.Response{Text: "older answer"}, cfg))
			requests, toolRuns := 0, 0
			var phases []event.Event
			limit := &provider.ProviderError{Kind: provider.ErrContextLimit, Status: 400, Message: "synthetic context limit"}
			fake := reviewProvider(func(_ context.Context, req provider.Request, delta func(provider.Delta)) (*provider.Response, error) {
				requests++
				switch requests {
				case 1:
					return &provider.Response{ToolCalls: []provider.Block{{Type: "toolCall", ID: "once", Name: "write", Arguments: map[string]any{"path": "once.txt", "content": "once"}}}}, nil
				case 2:
					if mode == "partial response" {
						delta(provider.Delta{Kind: provider.DeltaText, Text: "visible partial"})
					}
					return nil, limit
				case 3, 4:
					if len(req.Tools) != 0 || !strings.Contains(strings.ToLower(req.System), "summar") {
						t.Error("recovery did not request a tool-free summary")
					}
					return &provider.Response{Text: "summary part", StopReason: "stop", Usage: provider.Usage{Input: 2, Output: 1, TotalTokens: 3}}, nil
				case 5:
					if mode == "repeated limit" {
						return nil, limit
					}
					return &provider.Response{Text: "recovered", StopReason: "stop"}, nil
				default:
					t.Error("recovery retried more than once")
					return nil, limit
				}
			})
			loop := New(store, tools.NewRegistry(dir), fake, func(e event.Event) {
				if e.Type == event.ToolStart {
					toolRuns++
				}
				if e.Type == event.CompactionStart || e.Type == event.CompactionEnd {
					phases = append(phases, e)
				}
			})
			err = loop.Submit(context.Background(), "current task", cfg)
			if (err != nil) != (mode != "success") {
				t.Fatalf("outcome: %v", err)
			}
			wantRequests := 5
			if mode == "partial response" {
				wantRequests = 2
			}
			if requests != wantRequests || toolRuns != 1 {
				t.Fatalf("requests=%d tools=%d", requests, toolRuns)
			}
			compactions := 0
			for _, e := range store.Entries() {
				if e.Kind == "compaction" {
					compactions++
				}
			}
			wantCompactions := 1
			if mode == "partial response" {
				wantCompactions = 0
			}
			if compactions != wantCompactions {
				t.Fatalf("compactions=%d", compactions)
			}
			if wantCompactions == 1 {
				if len(phases) != 2 || phases[0].Type != event.CompactionStart || phases[0].State != event.CompactionOverflow || phases[1].Type != event.CompactionEnd || phases[1].State != event.CompactionOverflow {
					t.Fatalf("overflow phase sequence: %+v", phases)
				}
			} else if len(phases) != 0 {
				t.Fatalf("partial stream entered compaction: %+v", phases)
			}
		})
	}
}

func TestOverflowPrunesOnlyAfterCommittedCheckpoint(t *testing.T) {
	diskErr := errors.New("synthetic disk refusal")
	summaryErr := errors.New("synthetic summary failure")
	for _, tc := range []struct {
		mode                            string
		main, summaries, checkpoints    int
		replacements, failedAttemptOmit int
		wantErr                         error
	}{
		{"overflow", 5, 2, 1, 2, 1, nil},
		{"host stops after checkpoint", 2, 2, 1, 2, 0, nil},
		{"ordinary", 3, 1, 1, 0, 0, nil},
		{"rename fails", 2, 2, 1, 0, 0, diskErr},
		{"cancel after failed rename", 2, 2, 1, 0, 0, diskErr},
		{"first replacement fails", 2, 2, 1, 0, 0, diskErr},
		{"second replacement fails", 2, 2, 1, 1, 0, diskErr},
		{"cancel after checkpoint", 2, 2, 1, 0, 0, context.Canceled},
		{"summary fails", 2, 1, 0, 0, 0, summaryErr},
		{"checkpoint fails", 2, 2, 0, 0, 0, diskErr},
		{"transport retry", 3, 0, 0, 0, 1, nil},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			dir := t.TempDir()
			store, err := session.New(session.OpenOptions{Cwd: dir, SessionDir: dir, AgentDir: dir, Persist: true})
			if err != nil {
				t.Fatal(err)
			}
			defer store.Unlock()
			cfg := Config{Model: modelMeta(), Thinking: "off", KeepRecentTokens: 1, AutoCompact: tc.mode != "ordinary", Tools: tools.Definitions([]string{"read"})}
			cfg.Model.ContextWindow = 100000
			if tc.mode == "ordinary" {
				cfg.KeepRecentTokens = 12000
			}
			if tc.mode == "transport retry" || tc.mode == "overflow" {
				cfg.RetryAttempts = 1
			}
			if _, err := store.AppendMessage(userMsg("older request")); err != nil {
				t.Fatal(err)
			}
			if _, err := store.AppendMessage(toSessionAssistant(&provider.Response{Text: "older answer", StopReason: "stop"}, cfg)); err != nil {
				t.Fatal(err)
			}
			ids := []string{"read-a", "read-b"}
			body := make(map[string]string)
			for _, id := range ids {
				head, mid, tail := id+"-head", id+"-middle", id+"-tail"
				text := head + strings.Repeat("A", 8*1024-len(head)) + mid
				body[id] = text + strings.Repeat("Z", 16*1024-len(text)-len(tail)) + tail
				if tc.mode == "rename fails" {
					// No replacement write will detect the blocked store.
					body[id] = head
				}
				writeFileFor(t, dir, id+".txt", body[id])
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var main, summaries, completedOverflow int
			var renameID string
			var executions []string
			var recovered []provider.Message
			const steering = "use the retained results"
			queueDuringPruning := tc.mode == "overflow" || tc.mode == "host stops after checkpoint" || tc.mode == "second replacement fails"
			if tc.mode == "host stops after checkpoint" {
				cfg.StopBeforeContinue = func() bool { return completedOverflow != 0 }
			}
			shortened := func(text string) string { return text[:4096] + overflowTextGap + text[len(text)-1024:] }
			fake := reviewProvider(func(_ context.Context, req provider.Request, delta func(provider.Delta)) (*provider.Response, error) {
				if req.System == summarizationSystemPrompt {
					summaries++
					if len(req.Tools) != 0 || summaries > tc.summaries {
						return nil, fmt.Errorf("unexpected summary request %d", summaries)
					}
					if tc.mode == "summary fails" {
						return nil, summaryErr
					}
					if tc.mode == "checkpoint fails" && summaries == 2 {
						store.FailWritesForTest(diskErr)
					}
					return &provider.Response{Text: "summary part", StopReason: "stop", Usage: provider.Usage{Input: 2, Output: 1, TotalTokens: 3}}, nil
				}
				main++
				if main > tc.main {
					return nil, fmt.Errorf("unexpected provider resend %d", main)
				}
				if main == 1 {
					res := batchResponse(readCall(ids[0], ids[0]+".txt"), readCall(ids[1], ids[1]+".txt"))
					res.Usage = provider.Usage{Input: 100, Output: 25, TotalTokens: 125}
					return res, nil
				}
				var callIDs, resultIDs []string
				var toolTokens int
				for _, msg := range req.Messages {
					for _, b := range msg.Content {
						if b.Type == "toolCall" {
							callIDs = append(callIDs, b.ID)
						}
					}
					if msg.Role != "toolResult" {
						continue
					}
					id := msg.ToolCallID
					resultIDs = append(resultIDs, id)
					if msg.IsError || len(msg.Content) != 1 || msg.Content[0].Type != "text" {
						return nil, fmt.Errorf("bad tool result for %s", id)
					}
					text := msg.Content[0].Text
					want := body[id]
					if main > 2 && tc.mode == "overflow" && want != "" {
						want = shortened(want)
					}
					if text != want {
						t.Errorf("%s on request %d differs from its expected text (%d bytes, want %d)", id, main, len(text), len(want))
					}
					toolTokens += len(text)/4 + 5
				}
				if !slices.Equal(callIDs, ids) || !slices.Equal(resultIDs, ids) {
					return nil, fmt.Errorf("tool pairs changed: calls=%v results=%v", callIDs, resultIDs)
				}
				if main == 2 || tc.mode == "overflow" && main == 3 {
					snapshot, err := store.ContextSnapshot()
					if err != nil {
						return nil, err
					}
					b := ContextBreakdown(snapshot, cfg)
					wantUsage := main == 2
					if snapshot.HasUsage != wantUsage || b.HasUsage != wantUsage || (b.AnchorEntryID != "") != wantUsage || b.ToolResults != toolTokens || b.RepairCount != 0 || b.Incomplete {
						t.Errorf("request %d: inconsistent context accounting: snapshot usage=%t breakdown usage=%t tool tokens=%d want=%d", main, snapshot.HasUsage, b.HasUsage, b.ToolResults, toolTokens)
					}
				}
				if main == 2 && tc.mode != "ordinary" {
					if tc.mode == "transport retry" {
						return nil, providerErr("service unavailable")
					}
					return nil, &provider.ProviderError{Kind: provider.ErrContextLimit, Status: 400, Message: "synthetic context limit"}
				}
				if tc.mode == "overflow" {
					// Lose the stream after pruning. The transport retry must
					// reuse the shortened context without the partial answer.
					switch main {
					case 3:
						if got := strings.Count(requestText(req), steering); got != 1 {
							t.Errorf("overflow retry received %d steering messages, want one", got)
						}
						recovered = req.Messages
						delta(provider.Delta{Kind: provider.DeltaText, Text: "partial answer"})
						return nil, &provider.StreamInterrupt{Err: io.ErrUnexpectedEOF}
					case 4:
						if !reflect.DeepEqual(req.Messages, recovered) {
							t.Error("transport retry changed the recovered messages")
						}
					}
				}
				return &provider.Response{Text: "synthetic answer", StopReason: "stop"}, nil
			})
			var releases int
			cfg.CompactionProvider = func() (provider.Provider, provider.ModelMeta, func(), error) {
				return fake, cfg.Model, func() { releases++ }, nil
			}
			var loop *Loop
			loop = New(store, tools.NewRegistry(dir), fake, func(e event.Event) {
				if e.Type == event.ToolStart {
					executions = append(executions, e.ToolCallID)
				}
				if e.Type != event.CompactionEnd {
					return
				}
				// The summary provider is done, but the run still owns the loop.
				if releases != 1 || !loop.Running() {
					t.Errorf("compaction end: provider releases=%d, running=%t", releases, loop.Running())
				}
				if e.State != event.CompactionOverflow || e.Err != nil {
					return
				}
				completedOverflow++
				// Queue input before the first edit. Only a successful continuation
				// can consume it, never a host stop or a partial write.
				if queueDuringPruning {
					loop.Steer(steering)
				}
				switch tc.mode {
				case "overflow":
					// A terminal /name command can move the leaf before pruning.
					var err error
					renameID, err = store.AppendSessionInfo("renamed during recovery")
					if err != nil {
						t.Fatal(err)
					}
				case "rename fails", "cancel after failed rename":
					store.FailWritesForTest(diskErr)
					if _, err := store.AppendSessionInfo("rename refused"); !errors.Is(err, diskErr) {
						t.Fatalf("rename: %v, want %v", err, diskErr)
					}
					if tc.mode == "cancel after failed rename" {
						cancel()
					}
				case "first replacement fails":
					store.FailWritesForTest(diskErr)
				case "second replacement fails":
					store.FailWritesAfterForTest(1, diskErr)
				case "cancel after checkpoint":
					cancel()
				}
			})
			const promptStart = "current compaction task"
			err = loop.Submit(ctx, promptStart+strings.Repeat("p", 20*1024-len(promptStart)), cfg)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("submit: %v, want %v", err, tc.wantErr)
			}
			var pending []string
			if queueDuringPruning && tc.mode != "overflow" {
				pending = []string{steering}
			}
			if got := loop.PendingSteering(); !slices.Equal(got, pending) {
				t.Errorf("pending steering = %q, want %q", got, pending)
			}
			if tc.mode == "cancel after failed rename" && !errors.Is(err, context.Canceled) {
				t.Errorf("submit lost cancellation: %v", err)
			}
			if tc.mode == "ordinary" {
				prepared, err := loop.CheckCompaction(cfg)
				if err != nil || prepared.Disposition != CompactionEligible || prepared.SplitTurn {
					t.Fatalf("ordinary compaction must retain the entire turn: disposition=%s split=%t err=%v", prepared.Disposition, prepared.SplitTurn, err)
				}
				if err := loop.Compact(ctx, cfg, ""); err != nil {
					t.Fatal(err)
				}
			}
			if tc.mode == "ordinary" || tc.mode == "overflow" {
				if err := loop.Submit(ctx, "follow-up after compaction", cfg); err != nil {
					t.Fatal(err)
				}
			}
			wantCompletedOverflow := tc.checkpoints
			if tc.mode == "ordinary" {
				wantCompletedOverflow = 0
			}
			if main != tc.main || summaries != tc.summaries || completedOverflow != wantCompletedOverflow || !slices.Equal(executions, ids) {
				t.Errorf("main=%d/%d summary=%d/%d successful overflow events=%d/%d tool starts=%v", main, tc.main, summaries, tc.summaries, completedOverflow, wantCompletedOverflow, executions)
			}
			// Sample the footer before reopening or forcing a projection rebuild.
			cached, usage, anchor, hasUsage := store.CachedContextUsage()
			store.Unlock()
			reopened, err := session.OpenFile(store.File(), dir, true)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Unlock()
			proj, err := reopened.Projection()
			if err != nil {
				t.Fatal(err)
			}
			if tc.mode == "host stops after checkpoint" {
				if cached == nil && !hasUsage {
					t.Fatal("no footer estimate after the host stopped the retry")
				}
				if got, want := FooterContext(cached, cfg, usage, anchor, hasUsage), EstimatedContext(proj, cfg); got != want {
					t.Errorf("stopped footer estimate = %d, reopened context = %d", got, want)
				}
			}
			// SessionName also sees sibling branches. The rename must remain
			// on the same branch as the shortened results after reopening.
			if tc.mode == "overflow" && !slices.ContainsFunc(proj.Entries, func(e *session.Entry) bool { return e.ID() == renameID }) {
				t.Error("overflow recovery dropped the rename from the active branch")
			}
			var checkpoints, replacements, omissions int
			var checkpoint string
			for _, e := range reopened.Entries() {
				switch e.Kind {
				case "compaction":
					checkpoints++
					checkpoint = e.ID()
				case "context_edit":
					if len(e.ContextEdit.Replacement) == 0 || string(e.ContextEdit.Replacement) == "null" {
						omissions++
						continue
					}
					replacements++
					var replacement map[string]any
					if err := json.Unmarshal(e.ContextEdit.Replacement, &replacement); err != nil {
						t.Fatal(err)
					}
					if checkpoint == "" || replacement["psiOverflowCheckpoint"] != checkpoint {
						t.Errorf("replacement %s does not reference the saved overflow checkpoint", e.ID())
					}
					if proj.EditOutcome(e.ContextEdit.TargetID) != session.ContextEditReplaced {
						t.Error("reopened replacement did not apply to its retained ID")
					}
				}
			}
			if checkpoints != tc.checkpoints || replacements != tc.replacements || omissions != tc.failedAttemptOmit {
				t.Errorf("persisted checkpoints=%d/%d replacements=%d/%d omissions=%d/%d", checkpoints, tc.checkpoints, replacements, tc.replacements, omissions, tc.failedAttemptOmit)
			}
			var reopenedIDs []string
			for i, e := range proj.Entries {
				if !projectedToolResult(proj.Messages[i]) {
					continue
				}
				r := proj.Messages[i][0].ToolResult
				want := body[r.ToolCallID]
				if len(reopenedIDs) < tc.replacements && want != "" {
					want = shortened(want)
				}
				if len(r.Content) != 1 || r.Content[0].Text.Text != want || e.Message.Message.ToolResult.Content[0].Text.Text != body[r.ToolCallID] {
					t.Errorf("raw or projected text changed unexpectedly for %s", r.ToolCallID)
				}
				reopenedIDs = append(reopenedIDs, r.ToolCallID)
			}
			if !slices.Equal(reopenedIDs, ids) {
				t.Errorf("reopen lost retained tool results: %v", reopenedIDs)
			}
		})
	}
}

func TestCheckpointEvictionMixedOverflow(t *testing.T) {
	store, reg, _, _, _ := testSetup(t)
	defer store.Unlock()
	kept, batch := seedEvictionHistory(t, store)
	older := batch("older")[0]
	const bigCall = "newest"
	const toolsPrompt = "overflow prompt"
	body := strings.Repeat("large file output\n", 850)
	writeFileFor(t, store.Cwd(), "large.txt", body)
	cfg := evictionConfig()
	cfg.Model.ContextWindow = 100000
	cfg.KeepRecentTokens = 6000
	cfg.AutoCompact = true
	cfg.Tools = tools.Definitions([]string{"read"})
	var summaries, sends int
	prov := reviewProvider(func(_ context.Context, req provider.Request, _ func(provider.Delta)) (*provider.Response, error) {
		if req.CompactionSummary {
			summaries++
			return &provider.Response{Text: "older summary", StopReason: "stop"}, nil
		}
		sends++
		switch sends {
		case 1:
			return batchResponse(readCall(bigCall, "large.txt")), nil
		case 2:
			return nil, &provider.ProviderError{Kind: provider.ErrContextLimit, Message: "synthetic overflow"}
		case 3:
			var olderText, newestText string
			for _, m := range req.Messages {
				if m.Role != "toolResult" || len(m.Content) != 1 || m.IsError {
					continue
				}
				switch m.ToolCallID {
				case "older":
					olderText = m.Content[0].Text
				case bigCall:
					newestText = m.Content[0].Text
				}
			}
			if !strings.Contains(olderText, older) || !strings.Contains(newestText, overflowTextGap) || len(newestText) >= len(body) {
				t.Error("overflow replay lacks the reference or shortened newest result")
			}
			return &provider.Response{Text: "done", StopReason: "stop"}, nil
		default:
			return nil, fmt.Errorf("unexpected resend %d", sends)
		}
	})
	var toolStarts []string
	var eventErr error
	loop := New(store, reg, prov, func(e event.Event) {
		if e.Type == event.ToolStart {
			toolStarts = append(toolStarts, e.ToolCallID)
		}
		if e.Type == event.CompactionEnd && e.State == event.CompactionOverflow && e.Err == nil {
			// A terminal model/thinking/name command can append at this boundary.
			_, eventErr = store.AppendSessionInfo("during checkpoint settlement")
		}
	})
	if err := loop.Submit(t.Context(), toolsPrompt, cfg); err != nil || eventErr != nil {
		t.Fatalf("overflow with interleaved state: submit=%v append=%v", err, eventErr)
	}
	if summaries != 1 || sends != 3 || !slices.Equal(toolStarts, []string{bigCall}) {
		t.Fatalf("summaries=%d sends=%d tools=%v", summaries, sends, toolStarts)
	}
	var checkpoint string
	var tags []string
	for _, e := range mustPath(t, store) {
		if e.Compaction != nil {
			checkpoint = e.ID()
			if e.Compaction.FirstKeptEntryID != kept {
				t.Fatal("overflow fixture did not retain both results")
			}
		}
		if e.ContextEdit != nil {
			for _, tag := range []string{"psiEvictionCheckpoint", "psiOverflowCheckpoint"} {
				if strings.Contains(string(e.ContextEdit.Replacement), `"`+tag+`":"`+checkpoint+`"`) {
					tags = append(tags, tag)
				}
			}
		}
	}
	if !slices.Equal(tags, []string{"psiEvictionCheckpoint", "psiOverflowCheckpoint"}) {
		t.Fatalf("wrong checkpoint edits: %v", tags)
	}
}

func TestCheckpointEvictionStopsAfterCommit(t *testing.T) {
	diskErr := errors.New("synthetic write refusal")
	for _, tc := range []struct {
		name   string
		want   error
		writes int
	}{
		{"cancel", context.Canceled, 0},
		{"first write", diskErr, 0},
		{"second write", diskErr, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, reg, fake, _, _ := testSetup(t)
			defer store.Unlock()
			kept, batch := seedEvictionHistory(t, store)
			targets := batch("oldest")
			targets = append(targets, batch("second")...)
			batch("protected")
			appendAssistantText(t, store, "done")
			cfg := evictionConfig()
			cfg.KeepRecentToolResults = 0
			fake.Responses = []*provider.Response{{Text: "checkpoint", StopReason: "stop"}}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			completed := 0
			loop := New(store, reg, fake, func(e event.Event) {
				if e.Type != event.CompactionEnd || e.Err != nil {
					return
				}
				completed++
				if tc.want == context.Canceled {
					cancel()
				} else {
					store.FailWritesAfterForTest(tc.writes, diskErr)
				}
			})
			loop.Steer("queued work must remain pending")
			err := loop.CompactAndResume(ctx, cfg, "")
			if !errors.Is(err, tc.want) || !errors.Is(err, ErrCheckpointEdit) || IsSummaryFailure(err) || completed != 1 || fake.CallCount() != 1 || len(loop.PendingSteering()) != 1 {
				t.Fatalf("err=%v successful checkpoints=%d sends=%d pending=%d", err, completed, fake.CallCount(), len(loop.PendingSteering()))
			}
			store.Unlock()
			reopened, err := session.OpenFile(store.File(), store.Cwd(), false)
			if err != nil {
				t.Fatal(err)
			}
			requireCheckpointEdits(t, reopened, kept, targets[:tc.writes]...)
			page := reopened.PageHistory(targets[0], 0, 500, "en")
			_, payload, _ := strings.Cut(page.Text, "\n\n")
			if !page.OK || payload != evictionFixtureText("oldest") {
				t.Fatal("original result unavailable after reopening")
			}
		})
	}
}

// P2-091: long-session restart journey — turns, compact, exit, resume, continue.
func TestLongSessionRestart(t *testing.T) {
	dir := t.TempDir()
	sdir := t.TempDir()
	store, _ := session.New(session.OpenOptions{Cwd: dir, SessionDir: sdir, Persist: true})
	reg := tools.NewRegistry(dir)
	fake := &provider.Fake{
		Responses: []*provider.Response{
			{Text: "turn1", StopReason: "stop"},
			{Text: "turn2", StopReason: "stop"},
			{Text: "after-resume", StopReason: "stop"},
		},
		TextDeltas: [][]string{{"turn1"}, {"turn2"}, {"after-resume"}},
	}
	cfg := Config{Model: provider.ModelMeta{ID: "m", API: "anthropic-messages", Reasoning: true}, Thinking: "high"}
	loop := New(store, reg, fake, nil)
	if err := loop.Submit(context.Background(), "first", cfg); err != nil {
		t.Fatal(err)
	}
	// Model/thinking change.
	store.AppendModelChange("anthropic", "m2")
	store.AppendThinkingLevelChange("low")
	if err := loop.Submit(context.Background(), "second", cfg); err != nil {
		t.Fatal(err)
	}
	// Compact.
	path, _ := store.ActivePath()
	keep, err := Boundary(path, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Compact(context.Background(), store, "summary of turns", keep, 100, nil); err != nil {
		t.Fatal(err)
	}
	// Simulate exit: reopen file (persistence).
	file := store.File()
	if file == "" {
		t.Skip("in-memory, no file for restart")
	}
	reopened, err := session.OpenFile(file, dir, true)
	if err != nil {
		t.Fatal(err)
	}
	// Resume: same current-view semantics (pinned Pi).
	act1, _ := reopened.Projection()
	// Continue without repeating completed actions.
	loop2 := New(reopened, reg, fake, nil)
	if err := loop2.Submit(context.Background(), "third", cfg); err != nil {
		t.Fatal(err)
	}
	proj, _ := reopened.Projection()
	// Prefix preserved (no manual edits).
	if len(proj.Flat) < len(act1.Flat) {
		t.Fatal("restart lost context")
	}
	// Display + recall + context agree.
	timeline := session.CurrentView(mustPath(t, reopened))
	if len(timeline) == 0 {
		t.Fatal("empty timeline after restart")
	}
	recall := session.PromptRecall(mustPath(t, reopened))
	found := false
	for _, r := range recall {
		if strings.Contains(r, "first") || strings.Contains(r, "second") || strings.Contains(r, "third") {
			found = true
		}
	}
	if !found {
		t.Fatalf("recall missing turns: %v", recall)
	}
}

func mustPath(t *testing.T, s *session.Store) []*session.Entry {
	t.Helper()
	p, err := s.ActivePath()
	if err != nil {
		t.Fatal(err)
	}
	return p
}
