package app

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/event"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/tools"
)

func seedCheckpointEviction(t *testing.T, store *session.Store, source string) string {
	t.Helper()
	for _, text := range []string{"prior exchange", strings.Repeat("u", 12000)} {
		if _, err := store.AppendMessage(agentMessageUser(text)); err != nil {
			t.Fatal(err)
		}
	}
	_, target := seedHistoryPairWithID(t, store, "old-call", source)
	seedHistoryPairWithID(t, store, "new-call", "newest result")
	return target
}

func cancelAtThresholdCheckpoint(t *testing.T, bump, evict bool) error {
	t.Helper()
	fake := &provider.Fake{Responses: []*provider.Response{{Text: "summary", StopReason: "stop"}}}
	s, store, _ := newRPCTestRunner(t, fake, nil, 2000)
	seedCheckpointEviction(t, store, strings.Repeat("recorded ", 200))
	s.r.cfg.EvictToolResults = evict
	s.r.cfg.AutoCompact = true
	s.r.cfg.ReserveTokens = s.r.cfg.Model.ContextWindow - 1000
	cfg := s.runConfig()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const queued = "steering queued during compaction"
	var agentLoop *agent.Loop
	agentLoop = agent.New(store, s.r.reg, fake, func(e event.Event) {
		if e.Type == event.CompactionEnd && e.State == event.CompactionThreshold && e.Err == nil {
			agentLoop.Steer(queued)
			cancel()
		}
	})
	var err error
	if bump {
		err = agentLoop.Bump(ctx, cfg)
	} else {
		err = agentLoop.Submit(ctx, "saved work", cfg)
	}
	if store.CompactionCount() != 1 || !errors.Is(err, context.Canceled) || fake.CallCount() != 1 {
		t.Errorf("want one saved checkpoint, one provider call and cancellation; checkpoints=%d calls=%d err=%v", store.CompactionCount(), fake.CallCount(), err)
	}
	if got := agentLoop.PendingSteering(); !slices.Equal(got, []string{queued}) {
		t.Errorf("pending steering = %q, want %q", got, queued)
	}
	if slices.Contains(rpcStoredUserTexts(store), queued) {
		t.Error("saved steering after cancellation")
	}
	for _, entry := range store.Entries() {
		if entry.ContextEdit != nil {
			t.Error("saved a context edit after cancellation")
			break
		}
	}
	return err
}

func TestReloadDoesNotReplayCancelledThresholdCheckpoint(t *testing.T) {
	for _, tc := range []struct {
		name        string
		bump, evict bool
	}{
		{name: "prompt eviction on", evict: true},
		{name: "bump eviction on", bump: true, evict: true},
		{name: "prompt eviction off"},
		{name: "bump eviction off", bump: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := cancelAtThresholdCheckpoint(t, tc.bump, tc.evict); reloadCanReplayCancellation(err) {
				t.Errorf("reload would replay after a saved checkpoint: %v", err)
			}
		})
	}
}

func TestCheckpointEvictionReferenceTransport(t *testing.T) {
	failure := &provider.ProviderError{Kind: provider.ErrTransport, Message: "connection reset"}
	// Lose a partial answer, then lose the retry before any text arrives.
	interrupted := &provider.StreamInterrupt{Err: &provider.ProviderError{Kind: provider.ErrTransport, Message: "unexpected EOF"}}
	fake := &provider.Fake{
		Responses:  []*provider.Response{{Text: "summary", StopReason: "stop"}},
		TextDeltas: [][]string{nil, {"partial answer"}},
		Errors:     []error{nil, interrupted, failure},
	}
	s, store, _ := newRPCTestRunner(t, fake, nil, 2000)
	s.r.cfg.EvictToolResults = true
	cfg := s.runConfig()
	cfg.RetryAttempts = 1
	cfg.RetryBaseDelayMs = 0
	source := strings.Repeat("recorded data\n", 200)
	target := seedCheckpointEviction(t, store, source)
	if err := s.loop.Compact(t.Context(), cfg, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.loop.Submit(t.Context(), "send reference", cfg); !errors.Is(err, failure) {
		t.Fatalf("send=%v", err)
	}
	requests := fake.Requests()
	if len(requests) != 3 {
		t.Fatalf("got %d sends, want summary, reference and retry", len(requests))
	}
	if !reflect.DeepEqual(requests[1].Messages, requests[2].Messages) {
		t.Fatal("retry changed the projected history after a partial answer")
	}
	findRef := func(req provider.Request) string {
		for _, msg := range req.Messages {
			if msg.Role == "toolResult" && msg.ToolCallID == "old-call" && len(msg.Content) == 1 {
				return msg.Content[0].Text
			}
		}
		return ""
	}
	before := findRef(requests[1])
	if !strings.Contains(before, target) || len(before) >= len(source) {
		t.Fatal("failed send did not contain the reference")
	}
	store.Unlock()
	reopened, err := session.OpenFile(store.File(), store.Cwd(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Unlock()
	s.r.store = reopened
	resumed := &provider.Fake{Responses: []*provider.Response{{Text: "answer", StopReason: "stop"}}}
	starts := 0
	loop := agent.New(reopened, s.r.reg, resumed, func(e event.Event) {
		if e.Type == event.ToolStart {
			starts++
		}
	})
	if err := loop.Bump(t.Context(), s.runConfig()); err != nil {
		t.Fatal(err)
	}
	requests = resumed.Requests()
	if starts != 0 || len(requests) != 1 || findRef(requests[0]) != before {
		t.Fatal("resume changed reference or repeated work")
	}
	edits := 0
	for _, e := range reopened.Entries() {
		if e.ContextEdit != nil && e.ContextEdit.TargetID == target {
			edits++
		}
	}
	page := reopened.PageHistory(target, 0, 1000)
	_, payload, _ := strings.Cut(page.Text, "\n\n")
	if edits != 1 || !page.OK || payload != source {
		t.Fatalf("edits=%d, original recovered=%t", edits, page.OK && payload == source)
	}
}

func TestRPCSessionHistoryToolWorksBeforeCompaction(t *testing.T) {
	fake := &provider.Fake{Responses: []*provider.Response{
		{StopReason: "toolUse", ToolCalls: []provider.Block{{Type: "toolCall", ID: "history", Name: "read_session", Arguments: map[string]any{"action": "search", "query": "needle"}}}},
		{Text: "finished", StopReason: "stop"},
	}}
	s, store, _ := newRPCTestRunner(t, fake, nil)
	s.r.settings.DefaultTools = nil
	if _, err := store.AppendMessage(agentMessageUser("earlier needle")); err != nil {
		t.Fatal(err)
	}
	if err := s.loop.Submit(context.Background(), "find the earlier fact", s.runConfig()); err != nil {
		t.Fatal(err)
	}
	requests := fake.Requests()
	if len(requests) != 2 || len(requests[0].Tools) != 1 || requests[0].Tools[0].Name != "read_session" {
		t.Fatalf("RPC requests: %+v", requests)
	}
	found := false
	for _, message := range requests[1].Messages {
		if message.Role == "toolResult" && message.ToolCallID == "history" {
			for _, block := range message.Content {
				found = found || strings.Contains(block.Text, "earlier needle")
			}
		}
	}
	if !found {
		t.Fatal("raw history search did not reach the model")
	}
}

func TestRPCSessionHistoryPageInterrupted(t *testing.T) {
	failure := &provider.ProviderError{Kind: provider.ErrTransport, Message: "connection reset"}
	fake := &provider.Fake{Errors: []error{nil, failure}}
	s, store, _ := newRPCTestRunner(t, fake, nil)
	s.r.settings.DefaultTools = nil
	if _, err := store.AppendMessage(agentMessageUser("seed")); err != nil {
		t.Fatal(err)
	}
	_, id := seedHistoryPair(t, store, strings.Repeat("page data ", 500))
	args := map[string]any{"action": "page", "entryId": id, "offset": 7, "maxTokens": 500}
	fake.Responses = []*provider.Response{{StopReason: "toolUse", ToolCalls: []provider.Block{{Type: "toolCall", ID: "recover", Name: readSessionToolName, Arguments: args}}}}
	cfg := s.runConfig()
	cfg.RetryAttempts = 0
	if err := s.loop.Submit(t.Context(), "recover", cfg); !errors.Is(err, failure) {
		t.Fatalf("expected transport failure, got %v", err)
	}
	requests := fake.Requests()
	if len(requests) != 2 {
		t.Fatalf("got %d sends", len(requests))
	}
	messages := requests[1].Messages
	sent := messages[len(messages)-1]
	if sent.Role != "toolResult" || sent.ToolCallID != "recover" || sent.IsError || len(sent.Content) != 1 {
		t.Fatal("second send lacks the page")
	}
	reopened, err := session.OpenFile(store.File(), store.Cwd(), false)
	if err != nil {
		t.Fatal(err)
	}
	var saved *session.ToolResultMessage
	for _, entry := range reopened.Entries() {
		if entry.Message == nil {
			continue
		}
		result := entry.Message.Message.ToolResult
		if result != nil && result.ToolCallID == "recover" {
			if saved != nil {
				t.Fatal("duplicate page")
			}
			saved = result
		}
	}
	var details session.HistoryResult
	if saved == nil || saved.IsError || len(saved.Content) != 1 || saved.Content[0].Text.Text != sent.Content[0].Text || json.Unmarshal(saved.Details, &details) != nil || details.Page == nil || details.Page.Offset != 7 || details.Page.NextOffset == nil {
		t.Fatal("missing durable continuation")
	}
	count, leaf := reopened.EntryCount(), reopened.LeafID()
	replay := (&runtime{store: reopened}).readSessionHandler(t.Context(), tools.Invocation{Name: readSessionToolName, Arguments: args})
	if replay.IsError || replay.Content[0].Text != sent.Content[0].Text || !reflect.DeepEqual(replay.Details.(session.HistoryResult).Page, details.Page) || reopened.EntryCount() != count || reopened.LeafID() != leaf || len(fake.Requests()) != 2 {
		t.Fatal("replay changed page or history")
	}
}

func TestRPCSessionHistoryPageOverflow(t *testing.T) {
	// The provider rejects the first send of the page. The retry is the
	// first chance for the model to read its text and follow the cursor.
	failure := &provider.ProviderError{Kind: provider.ErrContextLimit, Status: 400, Message: "context limit"}
	fake := &provider.Fake{Errors: []error{nil, failure}}
	s, store, _ := newRPCTestRunner(t, fake, nil, 1)
	s.r.settings.DefaultTools = nil
	source := strings.Repeat("a", 9000) + "middle fact" + strings.Repeat("b", 11000)
	id, err := store.AppendMessage(agentMessageUser(source))
	if err != nil {
		t.Fatal(err)
	}
	call := provider.Block{Type: "toolCall", ID: "recover", Name: readSessionToolName, Arguments: map[string]any{"action": "page", "entryId": id}}
	fake.Responses = []*provider.Response{
		{StopReason: "toolUse", ToolCalls: []provider.Block{call}}, nil,
		{StopReason: "stop", Text: "summary"},
		{StopReason: "stop", Text: "preface"},
		{StopReason: "stop", Text: "done"},
	}
	cfg := s.runConfig()
	cfg.AutoCompact = true
	if err := s.loop.Submit(t.Context(), "recover", cfg); err != nil {
		t.Fatal(err)
	}
	if store.CompactionCount() != 1 {
		t.Fatal("missing overflow checkpoint")
	}
	requests := fake.Requests()
	if len(requests) != len(fake.Responses) {
		t.Fatalf("expected one retry after two summaries, got %d sends", len(requests))
	}
	pageText := func(req provider.Request) string {
		t.Helper()
		for _, msg := range req.Messages {
			if msg.Role == "toolResult" && msg.ToolCallID == call.ID && !msg.IsError && len(msg.Content) == 1 {
				return msg.Content[0].Text
			}
		}
		t.Fatal("provider request lacks the page")
		return ""
	}
	original := pageText(requests[1])
	if !strings.Contains(original, "middle fact") {
		t.Fatal("rejected page did not contain the fact")
	}
	var saved []string
	for _, entry := range store.Entries() {
		if entry.Message != nil && entry.Message.Message.ToolResult != nil {
			saved = append(saved, entry.Message.Message.ToolResult.Content[0].Text.Text)
		}
	}
	if len(saved) != 1 || saved[0] != original {
		t.Fatal("overflow replaced the raw page or repeated the tool")
	}
	retry := pageText(requests[len(requests)-1])
	if len(retry) >= len(original) {
		t.Fatal("retry did not shrink the page")
	}
	line, payload, ok := strings.Cut(retry, "\n\n")
	var header session.HistoryPage
	if !ok || json.Unmarshal([]byte(line), &header) != nil || header.EntryID != id || header.NextOffset == nil {
		t.Fatal("missing continuation on retry")
	}
	if payload == "" || !strings.HasPrefix(source, payload) || *header.NextOffset != len(payload) {
		t.Fatalf("retry delivered %d ASCII bytes but advertised next offset %d", len(payload), *header.NextOffset)
	}
	args := map[string]any{"action": "page", "entryId": id, "offset": *header.NextOffset, "maxTokens": 8000}
	next := s.r.readSessionHandler(t.Context(), tools.Invocation{Name: readSessionToolName, Arguments: args})
	_, rest, ok := strings.Cut(next.Content[0].Text, "\n\n")
	if next.IsError || !ok || payload+rest != source {
		t.Fatal("following the retry cursor lost or repeated source text")
	}
}

func TestSessionHistoryPromptIsPresentWithoutSelectedTools(t *testing.T) {
	names := promptToolNames(nil, nil)
	prompt := config.RenderSections(config.BuildPromptSections(t.TempDir(), nil, nil, names, "", false, nil, config.LanguageEnglish))
	if !strings.Contains(prompt, "read_session: Read a narrow raw excerpt") || !strings.Contains(prompt, "page with entryId") {
		t.Fatalf("history tool guidance missing: %s", prompt)
	}
}
