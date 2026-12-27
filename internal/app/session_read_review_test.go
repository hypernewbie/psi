package app

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/tools"
)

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

func TestSessionHistoryPromptIsPresentWithoutSelectedTools(t *testing.T) {
	names := promptToolNames(nil, nil)
	prompt := config.RenderSections(config.BuildPromptSections(t.TempDir(), nil, nil, names, "", false, nil))
	if !strings.Contains(prompt, "read_session: Read a narrow raw excerpt") || !strings.Contains(prompt, "page with entryId") {
		t.Fatalf("history tool guidance missing: %s", prompt)
	}
}
