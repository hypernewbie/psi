package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Pi 1.10 parity pins ported from upstream commits e2e8a4fb2 (OpenCode Go
// request-size overflow), 5531da4d6 (URL-safe Google thought signatures),
// and a9ee7a358 + 7bfc17716 (completions reasoning_details signatures).

func TestOpenCodeGoBodySizeLimitIsContextOverflow(t *testing.T) {
	report := `{"error":{"message":"Upstream request failed: [invalid_request_error] decoded body exceeds 50331648 bytes"}}`
	if !isContextOverflow(http.StatusBadRequest, report) {
		t.Fatal("request size error does not enter overflow recovery")
	}
	resp := &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(report))}
	if got := classifyHTTPError(resp).Kind; got != ErrContextLimit {
		t.Fatalf("classifyHTTPError kind = %v, want context limit (not transient retry)", got)
	}
	// An unrelated 400 stays invalid; only the size-limit text is overflow.
	other := &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"bad schema"}}`))}
	if got := classifyHTTPError(other).Kind; got != ErrInvalid {
		t.Fatalf("generic bad request classified as %v, want invalid", got)
	}
}

func TestGoogleReplayKeepsURLSafeThoughtSignature(t *testing.T) {
	model := ModelMeta{Provider: "google", API: "google-generative-ai", ID: "gemini-3-flash"}
	const signature = "a-b_cA=="
	build := func(messageModel string) string {
		t.Helper()
		body, err := BuildGoogleRequest(Request{Model: model, Messages: []Message{
			{Role: "user", Content: []Block{{Type: "text", Text: "read one file"}}},
			{Role: "assistant", Provider: model.Provider, API: model.API, Model: messageModel, Content: []Block{{Type: "toolCall", ID: "call_1", Name: "read", Arguments: map[string]any{"path": "sample.txt"}, ThoughtSignature: signature}}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		wire, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return string(wire)
	}
	if !strings.Contains(build(model.ID), `"thoughtSignature":"`+signature+`"`) {
		t.Fatal("the same-model tool call lost its URL-safe signature")
	}
	if strings.Contains(build("gemini-3-pro"), "thoughtSignature") {
		t.Fatal("a foreign model's signature must not be replayed")
	}
	// Unpadded URL-safe signatures still fail the length check, as upstream.
	if googleSignatureValid("a-b_c") {
		t.Fatal("unpadded signature accepted")
	}
}

func TestCompletionsReasoningSignatureOnlyDeltaAndIndexSplit(t *testing.T) {
	model := ModelMeta{Provider: "openrouter", API: "openai-completions", ID: "synthetic", Reasoning: true}
	stream := `data: {"choices":[{"delta":{"reasoning_details":[{"type":"reasoning.text","text":"one","index":0}]}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"reasoning_details":[{"type":"reasoning.text","signature":"signature-1","index":0}]}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"reasoning_details":[{"type":"reasoning.text","text":"two","signature":"signature-2","index":1}]}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"content":"answer"},"finish_reason":"stop"}]}` + "\n\n"
	result, err := parseCompletionsSSE(strings.NewReader(stream), time.Second, context.Background(), nil, Request{Model: model})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Content) == 0 || result.Content[0].Type != "thinking" {
		t.Fatalf("reasoning content lost: %+v", result.Content)
	}
	var details []struct {
		Text, Signature string
		Index           int
	}
	if err := json.Unmarshal([]byte(result.Content[0].ThinkingSignature), &details); err != nil {
		t.Fatal(err)
	}
	if len(details) != 2 || details[0].Text != "one" || details[0].Signature != "signature-1" ||
		details[1].Index != 1 || details[1].Text != "two" || details[1].Signature != "signature-2" {
		t.Fatalf("reasoning replay details = %+v", details)
	}
	// The settled details replay verbatim on the next same-model request.
	body, err := BuildCompletionsRequest(Request{Model: model, Messages: []Message{
		{Role: "assistant", Provider: model.Provider, API: model.API, Model: model.ID, Content: result.Content},
	}})
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"signature":"signature-1"`, `"signature":"signature-2"`, `"text":"one"`, `"text":"two"`} {
		if !strings.Contains(string(wire), want) {
			t.Fatalf("outbound request missing %s: %s", want, wire)
		}
	}
}

// Pi normalizes a signature-only delta only on the wire: a standalone
// reasoning.text delta with null text still carries its signature, while the
// same shape stored in a session is not a well-formed entry and replays
// without any reasoning_details.
func TestCompletionsReasoningSignatureOnlyNormalizesWireNotStored(t *testing.T) {
	model := ModelMeta{Provider: "openrouter", API: "openai-completions", ID: "synthetic", Reasoning: true}
	stream := `data: {"choices":[{"delta":{"reasoning_details":[{"type":"reasoning.text","text":null,"signature":"sha256:standalone","format":"anthropic-claude-v1","index":0}]}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"content":"answer"},"finish_reason":"stop"}]}` + "\n\n"
	result, err := parseCompletionsSSE(strings.NewReader(stream), time.Second, context.Background(), nil, Request{Model: model})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Content) == 0 || result.Content[0].Type != "thinking" {
		t.Fatalf("signature-only delta was dropped: %+v", result.Content)
	}
	var settled []struct {
		Type, Text, Signature, Format string
		Index                         int
	}
	if err := json.Unmarshal([]byte(result.Content[0].ThinkingSignature), &settled); err != nil {
		t.Fatal(err)
	}
	if len(settled) != 1 || settled[0].Type != "reasoning.text" || settled[0].Text != "" ||
		settled[0].Signature != "sha256:standalone" || settled[0].Format != "anthropic-claude-v1" || settled[0].Index != 0 {
		t.Fatalf("settled details = %+v, want one normalized reasoning.text entry", settled)
	}

	// The wire shape is not a stored shape: Pi validates stored entries
	// strictly, so a session holding one replays without reasoning_details.
	if details := parseCompletionReasoningDetails(`[{"type":"reasoning.text","signature":"sha256:standalone","index":0}]`); details != nil {
		t.Fatalf("stored signature-only entry accepted: %+v", details)
	}
	body, err := BuildCompletionsRequest(Request{Model: model, Messages: []Message{
		{Role: "assistant", Provider: model.Provider, API: model.API, Model: model.ID, Content: []Block{
			{Type: "thinking", Thinking: "reasoned", ThinkingSignature: `[{"type":"reasoning.text","signature":"sha256:standalone","index":0}]`},
			{Type: "text", Text: "answer"},
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(wire), "reasoning_details") {
		t.Fatalf("stored signature-only entry was replayed: %s", wire)
	}
}
