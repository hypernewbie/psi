//go:build localperf

package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/testutil/perfhttp"
)

const (
	perfAnthropicPrompt    = "PERF_PROMPT_ANTHROPIC_5f21"
	perfCompletionsPrompt  = "PERF_PROMPT_COMPLETIONS_6a32"
	perfResponsesPrompt    = "PERF_PROMPT_RESPONSES_7b43"
	perfGooglePrompt       = "PERF_PROMPT_GOOGLE_8c54"
	perfMistralPrompt      = "PERF_PROMPT_MISTRAL_9d65"
	perfCodexPrompt        = "PERF_PROMPT_CODEX_0e76"
	perfAnthropicAnswer    = "synthetic answer"
	perfCompletionsAnswer  = "synthetic completions answer"
	perfResponsesAnswer    = "synthetic responses answer"
	perfGoogleAnswer       = "synthetic google answer"
	perfMistralAnswer      = "synthetic mistral answer"
	perfCodexAnswer        = "synthetic codex answer"
	perfSyntheticToken     = "synthetic-access-token"
	perfSyntheticAccount   = "synthetic-account"
	perfSyntheticGoogleKey = "synthetic-google-key"
)

type perfProviderFixture struct {
	name      string
	prompt    string
	answer    string
	transport *perfhttp.Transport
	send      func(context.Context, func(Delta)) (*Response, error)
}

func perfCompletionsClient(transport *perfhttp.Transport, retries int) (*CompletionsClient, Request) {
	client := NewCompletionsClient("https://example.invalid/v1", "synthetic-completions-key", retries, 0)
	client.HTTP = &http.Client{Transport: transport}
	return client, Request{
		Model:    completionsTestModel("deepseek", "synthetic-completions-model"),
		System:   "synthetic system prompt",
		Thinking: "off",
		Messages: []Message{{Role: "user", Content: []Block{{Type: "text", Text: perfCompletionsPrompt}}}},
	}
}

func perfProviderFixtures() []perfProviderFixture {
	anthropicTransport := perfhttp.New(betaTestStream)
	anthropicClient := NewClient("https://example.invalid/anthropic", "synthetic-anthropic-key", 0, 0)
	anthropicClient.HTTP = &http.Client{Transport: anthropicTransport}
	anthropicReq := Request{
		Model:    ModelMeta{ID: "qwen3.8-flash", API: "anthropic-messages", Provider: "opencode-go", MaxTokens: 16384, Reasoning: true},
		System:   "synthetic system prompt",
		Thinking: "off",
		Messages: []Message{{Role: "user", Content: []Block{{Type: "text", Text: perfAnthropicPrompt}}}},
	}

	completionsTransport := perfhttp.New(completionsTextStream(perfCompletionsAnswer))
	completionsClient, completionsReq := perfCompletionsClient(completionsTransport, 0)

	responsesTransport := perfhttp.New(perfResponsesStream(perfResponsesAnswer))
	responsesClient := NewResponsesClient("https://example.invalid/v1", "synthetic-responses-key", 0, 0)
	responsesClient.HTTP = &http.Client{Transport: responsesTransport}
	responsesReq := Request{
		Model:    responsesTestModel("synthetic-responses"),
		System:   "synthetic system prompt",
		Thinking: "off",
		Messages: []Message{{Role: "user", Content: []Block{{Type: "text", Text: perfResponsesPrompt}}}},
	}

	googleTransport := perfhttp.New(perfGoogleStream(perfGoogleAnswer))
	googleClient := NewGoogleClient("https://example.invalid/v1beta", perfSyntheticGoogleKey, 0, 0)
	googleClient.HTTP = &http.Client{Transport: googleTransport}
	googleModel := googleTestModel("gemini-3-flash-preview", "google")
	googleModel.ThinkingLevelMap = nil
	googleModel.Reasoning = false
	googleReq := Request{
		Model:    googleModel,
		System:   "synthetic system prompt",
		Thinking: "off",
		Messages: []Message{{Role: "user", Content: []Block{{Type: "text", Text: perfGooglePrompt}}}},
	}

	mistralTransport := perfhttp.New(perfMistralStream(perfMistralAnswer))
	mistralClient := NewMistralClient("https://example.invalid", "synthetic-mistral-key", 0, 0)
	mistralClient.HTTP = &http.Client{Transport: mistralTransport}
	mistralReq := Request{
		Model:    mistralTestModel(),
		System:   "synthetic system prompt",
		Thinking: "off",
		Messages: []Message{{Role: "user", Content: []Block{{Type: "text", Text: perfMistralPrompt}}}},
	}

	// CodexNoAuth excludes the credential loading and retry wrapper in
	// CodexClient.Send: it builds the request, marshals it, and calls the
	// package-local sendCodex with synthetic token and account values.
	codexTransport := perfhttp.New(codexTextStream(perfCodexAnswer))
	codexClient := NewCodexClient("https://example.invalid/codex", "", 0, 0)
	codexClient.HTTP = &http.Client{Transport: codexTransport}
	codexReq := Request{
		Model:    testCodexModel(),
		System:   "synthetic system prompt",
		Thinking: "xhigh",
		Messages: []Message{{Role: "user", Content: []Block{{Type: "text", Text: perfCodexPrompt}}}},
	}
	codexSend := func(ctx context.Context, onDelta func(Delta)) (*Response, error) {
		body, err := BuildCodexRequest(codexReq)
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		return codexClient.sendCodex(ctx, raw, perfSyntheticToken, perfSyntheticAccount, codexReq, onDelta)
	}

	return []perfProviderFixture{
		{
			name: "Anthropic", prompt: perfAnthropicPrompt, answer: perfAnthropicAnswer, transport: anthropicTransport,
			send: func(ctx context.Context, onDelta func(Delta)) (*Response, error) {
				return anthropicClient.Send(ctx, anthropicReq, onDelta)
			},
		},
		{
			name: "OpenAICompletions", prompt: perfCompletionsPrompt, answer: perfCompletionsAnswer, transport: completionsTransport,
			send: func(ctx context.Context, onDelta func(Delta)) (*Response, error) {
				return completionsClient.Send(ctx, completionsReq, onDelta)
			},
		},
		{
			name: "OpenAIResponses", prompt: perfResponsesPrompt, answer: perfResponsesAnswer, transport: responsesTransport,
			send: func(ctx context.Context, onDelta func(Delta)) (*Response, error) {
				return responsesClient.Send(ctx, responsesReq, onDelta)
			},
		},
		{
			name: "Google", prompt: perfGooglePrompt, answer: perfGoogleAnswer, transport: googleTransport,
			send: func(ctx context.Context, onDelta func(Delta)) (*Response, error) {
				return googleClient.Send(ctx, googleReq, onDelta)
			},
		},
		{
			name: "Mistral", prompt: perfMistralPrompt, answer: perfMistralAnswer, transport: mistralTransport,
			send: func(ctx context.Context, onDelta func(Delta)) (*Response, error) {
				return mistralClient.Send(ctx, mistralReq, onDelta)
			},
		},
		{
			name: "CodexNoAuth", prompt: perfCodexPrompt, answer: perfCodexAnswer, transport: codexTransport,
			send: codexSend,
		},
	}
}

func perfResponsesStream(answer string) string {
	message := map[string]any{
		"type": "message", "id": "msg_perf", "role": "assistant", "phase": "final_answer",
		"content": []any{map[string]any{"type": "output_text", "text": answer}},
	}
	return responsesEvent("response.created", map[string]any{"response": map[string]any{"id": "resp_perf", "model": "synthetic-served"}}) +
		responsesEvent("response.output_item.added", map[string]any{"output_index": 0, "item": map[string]any{
			"type": "message", "id": "msg_perf", "role": "assistant", "phase": "final_answer",
		}}) +
		responsesEvent("response.output_text.delta", map[string]any{"output_index": 0, "delta": answer}) +
		responsesEvent("response.output_item.done", map[string]any{"output_index": 0, "item": message}) +
		responsesEvent("response.completed", map[string]any{"response": map[string]any{
			"id": "resp_perf", "model": "synthetic-served", "status": "completed", "output": []any{message},
			"usage": map[string]any{"input_tokens": 10, "output_tokens": 3, "total_tokens": 13},
		}})
}

func perfGoogleChunk(payload any) string {
	encoded, err := json.Marshal(payload)
	if err != nil {
		panic(fmt.Sprintf("marshal synthetic Google fixture: %v", err))
	}
	return "data: " + string(encoded) + "\n\n"
}

func perfGoogleStream(answer string) string {
	return perfGoogleChunk(map[string]any{
		"responseId": "google-perf",
		"candidates": []any{map[string]any{
			"content":      map[string]any{"parts": []any{map[string]any{"text": answer}}},
			"finishReason": "STOP",
		}},
		"usageMetadata": map[string]any{
			"promptTokenCount": 10, "cachedContentTokenCount": 2,
			"candidatesTokenCount": 3, "totalTokenCount": 13,
		},
	})
}

func perfMistralStream(answer string) string {
	return "data: {\"id\":\"resp-mistral\",\"choices\":[{\"delta\":{\"content\":" + quotePerfJSON(answer) + "},\"finish_reason\":null}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":3,\"total_tokens\":13}}\n\n" +
		"data: [DONE]\n\n"
}

func quotePerfJSON(value string) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(fmt.Sprintf("marshal synthetic fixture string: %v", err))
	}
	return string(encoded)
}

func perfBodyContainsPrompt(value any, prompt string) bool {
	switch typed := value.(type) {
	case string:
		return typed == prompt
	case []any:
		for _, item := range typed {
			if perfBodyContainsPrompt(item, prompt) {
				return true
			}
		}
	case map[string]any:
		for _, item := range typed {
			if perfBodyContainsPrompt(item, prompt) {
				return true
			}
		}
	}
	return false
}

func perfProbeFixture(fx *perfProviderFixture) error {
	fx.transport.StartCapture()
	var streamed strings.Builder
	response, sendErr := fx.send(context.Background(), func(delta Delta) {
		if delta.Kind == DeltaText {
			streamed.WriteString(delta.Text)
		}
	})
	raw := fx.transport.EndCapture()
	if sendErr != nil {
		return fmt.Errorf("%s probe send: %w", fx.name, sendErr)
	}
	if response == nil || response.Text != fx.answer {
		return fmt.Errorf("%s probe final answer = %q, want %q", fx.name, responseText(response), fx.answer)
	}
	if streamed.String() != fx.answer {
		return fmt.Errorf("%s probe streamed text = %q, want %q", fx.name, streamed.String(), fx.answer)
	}
	if fx.transport.Method() != http.MethodPost {
		return fmt.Errorf("%s probe method = %q, want POST", fx.name, fx.transport.Method())
	}
	if fx.transport.Requests() != 1 {
		return fmt.Errorf("%s probe requests = %d, want 1", fx.name, fx.transport.Requests())
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return fmt.Errorf("%s probe request is not JSON: %w", fx.name, err)
	}
	if !perfBodyContainsPrompt(decoded, fx.prompt) {
		return fmt.Errorf("%s probe request does not contain its prompt", fx.name)
	}
	return nil
}

func perfProbeAndResetFixture(fx *perfProviderFixture) error {
	fx.transport.Reset()
	if err := perfProbeFixture(fx); err != nil {
		return err
	}
	fx.transport.Reset()
	return nil
}

func responseText(response *Response) string {
	if response == nil {
		return "<nil>"
	}
	return response.Text
}

func perfCheckSend(fx *perfProviderFixture, attempt int) error {
	var streamed strings.Builder
	beforeRequests, beforeBytes := fx.transport.Requests(), fx.transport.BodyBytes()
	response, err := fx.send(context.Background(), func(delta Delta) {
		if delta.Kind == DeltaText {
			streamed.WriteString(delta.Text)
		}
	})
	if err != nil {
		return fmt.Errorf("%s send %d: %w", fx.name, attempt, err)
	}
	if response == nil || response.Text != fx.answer {
		return fmt.Errorf("%s send %d final answer = %q, want %q", fx.name, attempt, responseText(response), fx.answer)
	}
	if streamed.String() != fx.answer {
		return fmt.Errorf("%s send %d streamed text = %q, want %q", fx.name, attempt, streamed.String(), fx.answer)
	}
	if got := fx.transport.Requests() - beforeRequests; got != 1 {
		return fmt.Errorf("%s send %d requests = %d, want 1", fx.name, attempt, got)
	}
	if fx.transport.BodyBytes() <= beforeBytes {
		return fmt.Errorf("%s send %d recorded no request bytes", fx.name, attempt)
	}
	return nil
}

func TestPerfProviderFixtures(t *testing.T) {
	fixtures := perfProviderFixtures()
	if len(fixtures) != 6 {
		t.Fatalf("provider fixture count = %d, want 6", len(fixtures))
	}
	for _, fx := range fixtures {
		t.Run(fx.name, func(t *testing.T) {
			if err := perfProbeFixture(&fx); err != nil {
				t.Fatal(err)
			}
			fx.transport.Reset()
			for attempt := 1; attempt <= 2; attempt++ {
				if err := perfCheckSend(&fx, attempt); err != nil {
					t.Fatal(err)
				}
			}
			if fx.transport.Requests() != 2 {
				t.Fatalf("requests = %d, want 2", fx.transport.Requests())
			}
			if fx.transport.BodyBytes() <= 0 {
				t.Fatalf("request bytes = %d, want positive", fx.transport.BodyBytes())
			}
			for probe := 1; probe <= 2; probe++ {
				if err := perfProbeAndResetFixture(&fx); err != nil {
					t.Fatalf("repeated probe %d: %v", probe, err)
				}
				if fx.transport.Requests() != 0 || fx.transport.BodyBytes() != 0 {
					t.Fatalf("probe %d did not reset counters: requests=%d bytes=%d", probe, fx.transport.Requests(), fx.transport.BodyBytes())
				}
			}
		})
	}
}

func perfSplitSSEFragments(t *testing.T, raw, splitText string) []string {
	t.Helper()
	textAt := strings.Index(raw, splitText)
	if textAt < 0 {
		t.Fatalf("fragmented SSE source does not contain %q", splitText)
	}
	lineEnd := strings.Index(raw, "\r\n")
	if lineEnd < 0 {
		t.Fatal("fragmented SSE source has no CRLF line ending")
	}
	runeCut := textAt + 1
	if runeCut >= textAt+len(splitText) {
		t.Fatalf("fragment cut %d is not inside %q", runeCut, splitText)
	}
	crlfCut := lineEnd + 1
	if runeCut >= crlfCut || crlfCut >= len(raw) {
		t.Fatalf("invalid SSE fragment cut points rune=%d crlf=%d len=%d", runeCut, crlfCut, len(raw))
	}
	return []string{raw[:runeCut], raw[runeCut:crlfCut], raw[crlfCut:]}
}

func TestPerfCompletionsFragmentedStream(t *testing.T) {
	text := strings.Repeat("a", 64*1024) + "界"
	send := func(t *testing.T, transport *perfhttp.Transport, cancelOnText bool) (*Response, error) {
		t.Helper()
		client, req := perfCompletionsClient(transport, 1)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var streamed []string
		response, err := client.Send(ctx, req, func(delta Delta) {
			if delta.Kind == DeltaText {
				streamed = append(streamed, delta.Text)
				if cancelOnText {
					cancel()
				}
			}
		})
		if len(streamed) != 1 || streamed[0] != text {
			t.Fatalf("DeltaText count = %d, want one exact text", len(streamed))
		}
		if got := transport.Requests(); got != 1 {
			t.Fatalf("requests = %d, want 1", got)
		}
		if got := transport.Method(); got != http.MethodPost {
			t.Fatalf("method = %q, want POST", got)
		}
		return response, err
	}
	checkInterrupted := func(t *testing.T, response *Response, err error) {
		t.Helper()
		var interrupted *StreamInterrupt
		if !errors.As(err, &interrupted) {
			t.Fatalf("error = %T %v, want *StreamInterrupt", err, err)
		}
		for _, partial := range []*Response{response, interrupted.Partial} {
			if partial == nil || partial.Text != text || len(partial.ToolCalls) != 0 {
				t.Fatal("want exact partial text and no executable tools")
			}
			for _, block := range partial.Content {
				if block.Type == "toolCall" {
					t.Fatal("partial response exposed executable tool call")
				}
			}
		}
	}
	nonterminalTextEvent := `data: {"choices":[{"index":0,"delta":{"content":` + quotePerfJSON(text) + `},"finish_reason":null}]}` + "\r\n\r\n"

	t.Run("success", func(t *testing.T) {
		raw := strings.ReplaceAll(completionsTextStream(text), "\n", "\r\n")
		transport := perfhttp.NewScripted(perfSplitSSEFragments(t, raw, "界"), nil)
		response, err := send(t, transport, false)
		if err != nil {
			t.Fatal(err)
		}
		if response == nil || response.Text != text || response.StopReason != "stop" {
			t.Fatal("want exact text and stop reason")
		}
	})

	t.Run("read failure", func(t *testing.T) {
		const marker = "PERF_UNFINISHED_ARGUMENT_MARKER_7e2a"
		argumentJSON := `{"path":"` + marker
		toolEvent := `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call-x","function":{"name":"read","arguments":` + quotePerfJSON(argumentJSON) + `}}]},"finish_reason":null}]}` + "\r\n\r\n"
		raw := nonterminalTextEvent + toolEvent
		transport := perfhttp.NewScripted(perfSplitSSEFragments(t, raw, "界"), errors.New("synthetic read failure"))
		response, err := send(t, transport, false)
		checkInterrupted(t, response, err)
		// Malformed events and missing finish reasons also produce a
		// StreamInterrupt. Require the injected read failure, not just its
		// wrapper, and no unfinished arguments in the message.
		if err.Error() != "OpenAI Completions stream interrupted: synthetic read failure" {
			t.Fatal("expected only the stream interruption and injected read failure")
		}
	})

	t.Run("cancellation", func(t *testing.T) {
		const marker = "PERF_CANCELLED_SECOND_TEXT_91fd"
		secondEvent := `data: {"choices":[{"index":0,"delta":{"content":` + quotePerfJSON(marker) + `},"finish_reason":null}]}` + "\r\n\r\n"
		chunks := append(perfSplitSSEFragments(t, nonterminalTextEvent, "界"), secondEvent)
		transport := perfhttp.NewScripted(chunks, nil)
		response, err := send(t, transport, true)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
		checkInterrupted(t, response, err)
	})
}

const perfAnthropicPartialStream = "event: message_start\n" +
	"data: {\"message\":{\"id\":\"synthetic-partial\",\"model\":\"qwen3.8-flash\",\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n" +
	"event: content_block_start\n" +
	"data: {\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
	"event: content_block_delta\n" +
	"data: {\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"partial answer\"}}\n\n"

func TestPerfAnthropicFailures(t *testing.T) {
	req := Request{
		Model:    ModelMeta{ID: "qwen3.8-flash", API: "anthropic-messages", Provider: "opencode-go", MaxTokens: 16384, Reasoning: true},
		Thinking: "off",
		Messages: []Message{{Role: "user", Content: []Block{{Type: "text", Text: perfAnthropicPrompt}}}},
	}
	transportFailure := &perfhttp.Transport{Err: errors.New("synthetic transport failure")}
	malformed := perfhttp.New("event: message_start\ndata: {not-json}\n\n")
	readFailure := perfhttp.NewScripted([]string{perfAnthropicPartialStream}, errors.New("synthetic read failure"))
	for _, tc := range []struct {
		name          string
		transport     *perfhttp.Transport
		wantStreamed  string
		checkProvider bool
	}{
		{name: "transport failure", transport: transportFailure, checkProvider: true},
		{name: "malformed stream", transport: malformed},
		{name: "read failure after text delta", transport: readFailure, wantStreamed: "partial answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := NewClient("https://example.invalid/anthropic", "synthetic-anthropic-key", 0, 0)
			client.HTTP = &http.Client{Transport: tc.transport}
			var streamed strings.Builder
			response, err := client.Send(context.Background(), req, func(delta Delta) {
				if delta.Kind == DeltaText {
					streamed.WriteString(delta.Text)
				}
			})
			if err == nil {
				t.Fatal("failing send returned no error")
			}
			if got := tc.transport.Requests(); got != 1 {
				t.Fatalf("requests = %d, want 1 without retry", got)
			}
			if tc.wantStreamed != "" && streamed.String() != tc.wantStreamed {
				t.Fatalf("streamed partial text = %q, want %q", streamed.String(), tc.wantStreamed)
			}
			if response != nil && response.Text != "" {
				t.Fatalf("failing send accepted partial answer: %+v", response)
			}
			if tc.checkProvider {
				var providerErr *ProviderError
				if !errors.As(err, &providerErr) || providerErr.Kind != ErrTransport {
					t.Fatalf("transport failure error = %v", err)
				}
				if response != nil {
					t.Fatalf("transport failure returned response: %+v", response)
				}
			}
		})
	}
}

func BenchmarkPerfProvider(b *testing.B) {
	fixtures := perfProviderFixtures()
	for _, fx := range fixtures {
		b.Run(fx.name, func(b *testing.B) {
			if err := perfProbeAndResetFixture(&fx); err != nil {
				b.Fatal(err)
			}
			var streamed strings.Builder
			onDelta := func(delta Delta) {
				if delta.Kind == DeltaText {
					streamed.WriteString(delta.Text)
				}
			}
			ctx := context.Background()
			b.ReportAllocs()
			for b.Loop() {
				response, sendErr := fx.send(ctx, onDelta)
				if sendErr != nil {
					b.Fatalf("%s send: %v", fx.name, sendErr)
				}
				if response == nil || response.Text != fx.answer {
					b.Fatalf("%s final answer = %q, want %q", fx.name, responseText(response), fx.answer)
				}
				if streamed.String() != fx.answer {
					b.Fatalf("%s streamed text = %q, want %q", fx.name, streamed.String(), fx.answer)
				}
				streamed.Reset()
			}
			if got := fx.transport.Requests(); got != b.N {
				b.Fatalf("%s requests = %d, want %d", fx.name, got, b.N)
			}
			totalBytes := fx.transport.BodyBytes()
			if totalBytes <= 0 {
				b.Fatalf("%s recorded no request bytes", fx.name)
			}
			b.ReportMetric(float64(totalBytes)/float64(b.N), "request-bytes/op")
		})
	}
}

func perfDistinctASCIIText(n int) string {
	var b strings.Builder
	b.Grow(n)
	for i := 0; i < n; i++ {
		// Printable ASCII 0x20..0x7e, nonuniform across the text.
		b.WriteByte(byte(0x20 + i%95))
	}
	return b.String()
}

func BenchmarkAllocationSSE(b *testing.B) {
	const deltaCount = 128
	segment := strings.Repeat("0123456789abcdef", 6) + "x" // 97 ASCII bytes.
	delta := `{"type":"text_delta","text":"` + segment + `"}`
	chunks := deltaStream(deltaCount, "text", func(int) string { return delta })
	stream := strings.Join(chunks, "")
	req := Request{Model: ModelMeta{ID: "claude-x"}}
	var response *Response
	b.ReportAllocs()
	for b.Loop() {
		var err error
		response, err = parseSSE(strings.NewReader(stream), 0, context.Background(), nil, req)
		if err != nil {
			b.Fatal(err)
		}
	}
	wantText := strings.Repeat(segment, deltaCount)
	if response == nil || response.Text != wantText || response.StopReason != "stop" {
		b.Fatalf("final response = %+v, want %d bytes and stop reason", response, len(wantText))
	}
}

func BenchmarkAllocationHistory(b *testing.B) {
	const callID = "call_alloc_1"
	const pathArg = "example.txt"
	toolText := perfDistinctASCIIText(50 * 1024)
	for _, tc := range []struct {
		name string
		text string
	}{
		{name: "Short", text: "x"},
		{name: "Long", text: perfDistinctASCIIText(140 * 1024)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			req := anthropicCacheRequest()
			req.Messages = append(req.Messages,
				Message{Role: "assistant", Content: []Block{
					{Type: "text", Text: tc.text},
					{Type: "toolCall", ID: callID, Name: "read", Arguments: map[string]any{"path": pathArg}},
				}},
				Message{Role: "toolResult", ToolCallID: callID, ToolName: "read", Content: []Block{{Type: "text", Text: toolText}}},
			)
			var encoded []byte
			totalBytes := 0
			b.ReportAllocs()
			for b.Loop() {
				body, err := BuildAnthropicRequest(req)
				if err != nil {
					b.Fatal(err)
				}
				var marshalErr error
				encoded, marshalErr = json.Marshal(body)
				if marshalErr != nil {
					b.Fatal(marshalErr)
				}
				totalBytes += len(encoded)
			}
			if totalBytes <= 0 {
				b.Fatal("recorded no request bytes")
			}
			b.ReportMetric(float64(totalBytes)/float64(b.N), "request-bytes/op")

			var decoded map[string]any
			if err := json.Unmarshal(encoded, &decoded); err != nil {
				b.Fatal(err)
			}
			messages := cacheTestObjects(b, decoded, "messages", 3)
			initial := cacheTestObjects(b, messages[0], "content", 1)[0]
			if messages[0]["role"] != "user" ||
				!perfBodyContainsPrompt(initial["text"], req.Messages[0].Content[0].Text) {
				b.Fatal("initial user message missing exact prompt")
			}
			if messages[1]["role"] != "assistant" {
				b.Fatal("want an assistant message before the tool result")
			}
			assistant := cacheTestObjects(b, messages[1], "content", 2)
			text, call := assistant[0], assistant[1]
			if text["type"] != "text" || !perfBodyContainsPrompt(text["text"], tc.text) {
				b.Fatal("assistant content missing exact text")
			}
			input, _ := call["input"].(map[string]any)
			if call["type"] != "tool_use" || call["id"] != callID || call["name"] != "read" || input["path"] != pathArg {
				b.Fatalf("tool call = %#v, want tool_use %q for read with path %q", call, callID, pathArg)
			}
			if messages[2]["role"] != "user" {
				b.Fatal("want a following user message with the tool result")
			}
			result := cacheTestObjects(b, messages[2], "content", 1)[0]
			if result["type"] != "tool_result" || result["tool_use_id"] != callID {
				b.Fatalf("following message has type %v and tool_use_id %v, want tool_result %q", result["type"], result["tool_use_id"], callID)
			}
			resultText := cacheTestObjects(b, result, "content", 1)[0]
			if resultText["type"] != "text" || !perfBodyContainsPrompt(resultText["text"], toolText) {
				b.Fatal("tool result content missing exact text")
			}
		})
	}
}
