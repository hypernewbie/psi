package provider

import "testing"

// Pi 1685f685f: Qwen Token Plan toggle-only models cap thinking with a
// top-level thinking_budget instead of reasoning_effort.
func TestCompletionsThinkingBudgetField(t *testing.T) {
	model := ModelMeta{
		ID: "qwen3.7-max", API: "openai-completions", Provider: "qwen-token-plan",
		MaxTokens: 262144, Reasoning: true,
		Compat: completionCompat(t, map[string]any{
			"thinkingFormat": "qwen", "supportsReasoningEffort": false,
			"thinkingTokenBudgetField": "thinking_budget",
		}),
	}
	body, err := BuildCompletionsRequest(Request{Model: model, Thinking: "high", Messages: []Message{
		{Role: "user", Content: []Block{{Type: "text", Text: "work"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if body["enable_thinking"] != true || body["thinking_budget"] != 16384 {
		t.Fatalf("budget request = enable_thinking %v thinking_budget %v", body["enable_thinking"], body["thinking_budget"])
	}
	if _, sent := body["reasoning_effort"]; sent {
		t.Fatal("budget model must not also send reasoning_effort")
	}

	offBody, err := BuildCompletionsRequest(Request{Model: model, Thinking: "off", Messages: []Message{
		{Role: "user", Content: []Block{{Type: "text", Text: "work"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if offBody["enable_thinking"] != false {
		t.Fatalf("off enable_thinking = %v, want false", offBody["enable_thinking"])
	}
	if _, sent := offBody["thinking_budget"]; sent {
		t.Fatal("off must not send a thinking budget")
	}

	// The budget leaves room for the answer under a small ceiling.
	small := model
	small.MaxTokens = 4096
	smallBody, err := BuildCompletionsRequest(Request{Model: small, Thinking: "low", Messages: []Message{
		{Role: "user", Content: []Block{{Type: "text", Text: "work"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if smallBody["thinking_budget"] != 2048 {
		t.Fatalf("low budget = %v, want 2048", smallBody["thinking_budget"])
	}

	// Unknown budget fields are rejected instead of passing through.
	bad := model
	bad.Compat = completionCompat(t, map[string]any{
		"thinkingFormat": "qwen", "supportsReasoningEffort": false,
		"thinkingTokenBudgetField": "thinking_tokens",
	})
	if _, err := BuildCompletionsRequest(Request{Model: bad, Thinking: "high"}); err == nil {
		t.Fatal("unsupported thinkingTokenBudgetField accepted")
	}
}

// Pi sends the budget whenever the compat field names one and thinking is on,
// so a models.json override that pairs the field with an effort model still
// caps reasoning, and each documented field name reaches the wire verbatim.
func TestCompletionsThinkingBudgetFieldFollowsPiOnEveryHost(t *testing.T) {
	for _, field := range []string{"thinking_budget", "thinking_token_budget", "thinking_budget_tokens"} {
		model := ModelMeta{
			ID: "override", API: "openai-completions", Provider: "vllm", Custom: true,
			MaxTokens: 32768, Reasoning: true,
			ThinkingLevelMap: map[string]*string{"off": nil, "high": completionString("high")},
			Compat: completionCompat(t, map[string]any{
				"thinkingFormat": "openai", "supportsReasoningEffort": true,
				"thinkingTokenBudgetField": field,
			}),
		}
		body, err := BuildCompletionsRequest(Request{Model: model, Thinking: "high", Messages: []Message{
			{Role: "user", Content: []Block{{Type: "text", Text: "work"}}},
		}})
		if err != nil {
			t.Fatalf("%s: %v", field, err)
		}
		if body[field] != 16384 || body["reasoning_effort"] != "high" {
			t.Fatalf("%s request = %#v, want the budget beside reasoning_effort", field, body)
		}
	}
}
