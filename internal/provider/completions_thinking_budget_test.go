package provider

import (
	"slices"
	"testing"
)

// Pi 1685f685f: the qwen format disables thinking with enable_thinking: false,
// so an effort model whose catalog map dropped off (because models.dev lists a
// toggle but no "none") must keep off on the wire. A model without the toggle
// keeps off unavailable and still clamps to the nearest level.
func TestQwenThinkingOffFollowsTheToggle(t *testing.T) {
	toggleModel := ModelMeta{
		ID: "qwen3.8-max", API: "openai-completions", Provider: "qwen-token-plan",
		MaxTokens: 32768, Reasoning: true,
		ThinkingLevelMap: map[string]*string{
			"minimal": nil, "low": completionString("low"), "medium": completionString("medium"),
			"high": nil, "xhigh": completionString("xhigh"), "max": nil,
		},
		Compat: completionCompat(t, map[string]any{"thinkingFormat": "qwen", "supportsReasoningEffort": true}),
	}
	if !slices.Contains(SupportedThinking(toggleModel), "off") {
		t.Fatalf("toggle model does not advertise off: %v", SupportedThinking(toggleModel))
	}
	if got := ClampThinkingLevel(toggleModel, "off"); got != "off" {
		t.Fatalf("clamped off = %q, want off", got)
	}
	body, err := BuildCompletionsRequest(Request{Model: toggleModel, Thinking: "off", Messages: []Message{
		{Role: "user", Content: []Block{{Type: "text", Text: "work"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if body["enable_thinking"] != false {
		t.Fatalf("off request enable_thinking = %v, want false", body["enable_thinking"])
	}
	if _, sent := body["reasoning_effort"]; sent {
		t.Fatalf("off request sent reasoning_effort: %#v", body)
	}

	effortOnly := toggleModel
	effortOnly.ID = "glm-5.2"
	effortOnly.ThinkingLevelMap = map[string]*string{
		"off": nil, "minimal": nil, "low": nil, "medium": nil,
		"high": completionString("high"), "max": completionString("max"),
	}
	if slices.Contains(SupportedThinking(effortOnly), "off") {
		t.Fatalf("effort-only model advertises off: %v", SupportedThinking(effortOnly))
	}
	clamped, err := BuildCompletionsRequest(Request{Model: effortOnly, Thinking: "off", Messages: []Message{
		{Role: "user", Content: []Block{{Type: "text", Text: "work"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if clamped["enable_thinking"] != true {
		t.Fatalf("effort-only off request enable_thinking = %v, want true after clamping", clamped["enable_thinking"])
	}
}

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
