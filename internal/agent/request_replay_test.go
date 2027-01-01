package agent

import (
	"testing"

	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
)

func TestBuildRequestReplaysSystemUpdatesAfterMissingResult(t *testing.T) {
	messages := []session.AgentMessage{
		{Role: "system", System: &session.SystemMessage{Content: "initial"}},
		{Role: "assistant", Assistant: &session.AssistantMessage{
			StopReason: "toolUse",
			Content: []session.ContentBlock{{Type: "toolCall", Call: &session.ToolCall{
				ID: "missing", Name: "read",
			}}},
		}},
		{Role: "system", System: &session.SystemMessage{Content: "first update"}},
		{Role: "system", System: &session.SystemMessage{Content: "second update"}},
		{Role: "user", User: &session.UserMessage{Content: "continue"}},
	}
	cfg := Config{Model: provider.ModelMeta{API: "openai-responses"}}
	req, err := (&Loop{}).buildRequest(messages, nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if want := "initial\n\nfirst update\n\nsecond update"; req.System != want {
		t.Fatalf("system prompt = %q, want %q", req.System, want)
	}
	roles := []string{"system", "assistant", "toolResult", "system", "system", "user"}
	if len(req.Messages) != len(roles) {
		t.Fatalf("request has %d messages, want %d", len(req.Messages), len(roles))
	}
	for i, role := range roles {
		if got := req.Messages[i].Role; got != role {
			t.Fatalf("message %d role = %q, want %q", i, got, role)
		}
	}
	if repair := req.Messages[2]; repair.ToolCallID != "missing" || !repair.IsError {
		t.Fatalf("request lacks an error result for the missing call: %+v", repair)
	}
	for i, want := range []string{"first update", "second update"} {
		if blocks := req.Messages[3+i].Content; len(blocks) != 1 || blocks[0].Text != want {
			t.Fatalf("system update %d = %+v, want %q", i, blocks, want)
		}
	}
}
