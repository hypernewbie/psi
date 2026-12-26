package provider

import (
	"context"
	"strings"
	"testing"
	"time"
)

// Fast mode is one request field on the two OpenAI APIs and is absent
// otherwise. Other adapters never see it, and an unknown tier is refused
// instead of being sent under another name.
func TestFastModeServiceTierOnTheWire(t *testing.T) {
	responses := responsesTestModel("gpt-6.3-astra")
	for _, model := range []ModelMeta{responses, testCodexModel()} {
		body, err := BuildRequest(Request{Model: model, Thinking: "off", ServiceTier: ServiceTierFast})
		if err != nil {
			t.Fatalf("%s: %v", model.API, err)
		}
		if body["service_tier"] != "priority" || body["store"] != false {
			t.Fatalf("%s Fast mode request = service_tier %v, store %v; want priority with store false", model.API, body["service_tier"], body["store"])
		}
		body, err = BuildRequest(Request{Model: model, Thinking: "off"})
		if err != nil {
			t.Fatalf("%s: %v", model.API, err)
		}
		if _, present := body["service_tier"]; present {
			t.Fatalf("%s sent a service tier without Fast mode: %v", model.API, body["service_tier"])
		}
		if _, err := BuildRequest(Request{Model: model, Thinking: "off", ServiceTier: "ultrafast"}); err == nil || !strings.Contains(err.Error(), "unsupported service tier") {
			t.Fatalf("%s accepted an unknown tier: %v", model.API, err)
		}
	}
	for _, model := range []ModelMeta{
		{ID: "gpt-6.3-astra", API: "anthropic-messages"},
		{ID: "gpt-6.3-astra", API: "openai-completions"},
		{ID: "gemini-4-argon", API: "google-generative-ai"},
		{ID: "qwen3", API: "openai-responses"},
		{ID: "qwen3", API: "openai-codex-responses"},
	} {
		if SupportsServiceTier(model) {
			t.Errorf("%s on %s reported a service tier it cannot take", model.ID, model.API)
		}
	}
	for _, model := range []ModelMeta{{ID: "gpt-6.3-astra", API: "openai-responses"}, {ID: "GPT-6.3-astra", API: "openai-codex-responses"}} {
		if !SupportsServiceTier(model) {
			t.Errorf("%s on %s does not take Fast mode", model.ID, model.API)
		}
	}
}

// The completed response reports the tier that served it, so a downgrade
// from Fast mode is visible instead of silent.
func TestFastModeReadsTheServedTierFromTheTerminalEvent(t *testing.T) {
	message := map[string]any{"type": "message", "id": "msg_test", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "done"}}}
	responses := responsesTestModel("gpt-6.3-astra")
	responsesStream := responsesEvent("response.completed", map[string]any{"response": map[string]any{
		"id": "resp_test", "status": "completed", "service_tier": "default", "output": []any{message}}})
	resp, err := parseResponsesSSE(strings.NewReader(responsesStream), time.Second, context.Background(), nil, Request{Model: responses, Thinking: "off"})
	if err != nil {
		t.Fatal(err)
	}
	if !ServiceTierDowngraded(ServiceTierFast, resp.ServiceTier) {
		t.Fatalf("Responses served tier = %q, want a downgrade from Fast mode", resp.ServiceTier)
	}
	codexMessage := map[string]any{"type": "message", "id": "msg_test", "phase": "final_answer", "content": []any{map[string]any{"type": "output_text", "text": "done"}}}
	codexStream := codexEvent("response.output_item.added", map[string]any{"output_index": 0, "item": codexMessage}) +
		codexEvent("response.output_text.delta", map[string]any{"output_index": 0, "item_id": "msg_test", "delta": "done"}) +
		codexEvent("response.output_item.done", map[string]any{"output_index": 0, "item": codexMessage}) +
		codexEvent("response.done", map[string]any{"response": map[string]any{
			"id": "resp_test", "status": "completed", "service_tier": "priority", "output": []any{codexMessage}}})
	resp, err = parseCodexSSE(strings.NewReader(codexStream), 0, context.Background(), nil, Request{Model: testCodexModel()})
	if err != nil {
		t.Fatal(err)
	}
	if resp.ServiceTier != "priority" || ServiceTierDowngraded(ServiceTierFast, resp.ServiceTier) {
		t.Fatalf("Codex served tier = %q, want priority and no downgrade", resp.ServiceTier)
	}
	for _, tc := range []struct{ requested, served string }{
		{"", "default"}, {ServiceTierFast, ""}, {ServiceTierFast, "fast"}, {ServiceTierFast, "DEFAULT"},
	} {
		want := tc.requested == ServiceTierFast && strings.EqualFold(tc.served, "default")
		if got := ServiceTierDowngraded(tc.requested, tc.served); got != want {
			t.Errorf("downgraded(%q, %q) = %v, want %v", tc.requested, tc.served, got, want)
		}
	}
}
