package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
)

type countedAnthropicArgument struct{ calls int }

func (arg *countedAnthropicArgument) MarshalJSON() ([]byte, error) {
	arg.calls++
	return []byte(`"stable <example>"`), nil
}

func newPreparedTestClient(t *testing.T) (*Client, *[][]byte) {
	t.Helper()
	var bodies [][]byte
	transport := tokenTransportFunc(func(r *http.Request) (*http.Response, error) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		if err := r.Body.Close(); err != nil {
			return nil, err
		}
		bodies = append(bodies, raw)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(betaTestStream)),
		}, nil
	})
	client := NewClient("https://example.invalid", "synthetic", 0, 0)
	client.HTTP = &http.Client{Transport: transport}
	return client, &bodies
}

func TestAnthropicPreparedHistorySendsSameBytesAcrossTurns(t *testing.T) {
	ctx := context.Background()
	client, bodies := newPreparedTestClient(t)
	argument := &countedAnthropicArgument{}
	user := func(text string) Message {
		return Message{Role: "user", Content: []Block{{Type: "text", Text: text}}}
	}
	assistant := func(text string) Message {
		return Message{Role: "assistant", StopReason: "stop", Content: []Block{{Type: "text", Text: text}}}
	}
	var prefix AnthropicPreparedPrefix
	req := Request{
		Model:  ModelMeta{ID: "synthetic", API: "anthropic-messages", MaxTokens: 4096, ContextWindow: 8192},
		System: "initial instructions",
		Messages: []Message{
			user("read a file"),
			{Role: "assistant", Content: []Block{{Type: "toolCall", ID: "call_1", Name: "read", Arguments: map[string]any{"path": argument}}}},
			{Role: "toolResult", ToolCallID: "call_1", Content: []Block{{Type: "text", Text: strings.Repeat("text ", 650)}}},
			assistant("finished reading"),
			user("explain it"),
		},
	}
	buildAndSend := func(req, full Request, prefix AnthropicPreparedPrefix, seal int, checkReuse bool) ([]byte, AnthropicPreparedRequest, AnthropicPreparedPrefix) {
		t.Helper()
		argument.calls = 0
		prepared, err := client.PrepareAnthropic(req, prefix, seal)
		if err != nil {
			t.Fatal(err)
		}
		before := len(*bodies)
		fresh, err := client.SendAnthropicPrepared(ctx, req, prepared.Request, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(*bodies) != before+1 {
			t.Fatal("expected one prepared POST")
		}
		actual := (*bodies)[before]
		if int64(len(actual)) != prepared.Request.size {
			t.Fatalf("prepared body length = %d, want %d", len(actual), prepared.Request.size)
		}
		if checkReuse && argument.calls != 0 {
			t.Fatalf("prepared prefix was encoded again %d times", argument.calls)
		}
		if !checkReuse && argument.calls == 0 {
			t.Fatal("initial preparation never encoded the tool argument")
		}
		before = len(*bodies)
		ordinary, err := client.Send(ctx, full, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(*bodies) != before+1 {
			t.Fatal("expected one ordinary POST")
		}
		expected := (*bodies)[before]
		if !bytes.Equal(actual, expected) {
			t.Fatalf("prepared body differs from ordinary body (%d bytes, want %d)", len(actual), len(expected))
		}
		if fresh.Text != ordinary.Text || fresh.StopReason != ordinary.StopReason {
			t.Fatal("prepared send returned a different response")
		}
		return actual, prepared.Request, prepared.Prefix
	}

	firstBytes, firstBody, prefix := buildAndSend(req, req, prefix, 4, false)
	if !bytes.Contains(firstBytes, []byte(`"text":"explain it","type":"text"`)) {
		t.Fatal("first body is missing the mutable tail")
	}
	if bytes.Contains(firstBytes, []byte(`"max_tokens":4096`)) {
		t.Fatal("fixture does not exercise the history-dependent output cap")
	}

	// First turn's user message moves into the sealed prefix after its reply.
	// The next two user messages must merge and move the history cache marker.
	next := req
	next.System = "updated instructions"
	next.Messages = []Message{req.Messages[4], assistant("explanation"), user("continue"), user("include <examples>")}
	full := next
	full.Messages = append(append([]Message(nil), req.Messages[:4]...), next.Messages...)
	_, _, prefix = buildAndSend(next, full, prefix, 2, true)

	// A retry of the first request sees its original body even after history grows.
	capturedAgain, err := io.ReadAll(&anthropicPreparedReader{body: firstBody})
	if err != nil || !bytes.Equal(capturedAgain, firstBytes) {
		t.Fatal("appending history changed an earlier request snapshot")
	}

	next.Model.ID = "another-synthetic-model"
	if _, err := client.PrepareAnthropic(next, prefix, 0); !errors.Is(err, errAnthropicPrefixChanged) {
		t.Fatalf("model switch did not invalidate prepared history: %v", err)
	}
}

func TestAnthropicPreparedHistoryDoesNotPublishRejectedTail(t *testing.T) {
	req := Request{
		Model: ModelMeta{ID: "synthetic", API: "anthropic-messages"},
		Messages: []Message{
			{Role: "assistant", Content: []Block{{Type: "text", Text: "final"}}},
			{Role: "user", Content: []Block{{Type: "image", MimeType: "image/png"}}},
		},
	}
	client := &Client{}
	var prefix AnthropicPreparedPrefix
	if _, err := client.PrepareAnthropic(req, prefix, 1); err == nil {
		t.Fatal("accepted unsupported image in tail")
	}

	// The successful request after the failure must contain the assistant only once.
	req.Messages = req.Messages[:1]
	prepared, err := client.PrepareAnthropic(req, prefix, 1)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(&anthropicPreparedReader{body: prepared.Request})
	if err != nil {
		t.Fatal(err)
	}
	if got := bytes.Count(body, []byte(`"text":"final"`)); got != 1 {
		t.Fatalf("assistant block count = %d, want 1", got)
	}
}

func preparedBodyUserHasCacheControl(t *testing.T, body map[string]any, text string) bool {
	t.Helper()
	messages, ok := body["messages"].([]any)
	if !ok {
		t.Fatalf("request messages are not an array: %T", body["messages"])
	}
	for _, rawMessage := range messages {
		message, ok := rawMessage.(map[string]any)
		if !ok || message["role"] != "user" {
			continue
		}
		content, _ := message["content"].([]any)
		for _, rawBlock := range content {
			block, ok := rawBlock.(map[string]any)
			if !ok || block["type"] != "text" || block["text"] != text {
				continue
			}
			return block["cache_control"] != nil
		}
	}
	t.Fatalf("body has no user text %q", text)
	return false
}

func TestAnthropicPreparedHistoryParityProfiles(t *testing.T) {
	ctx := context.Background()
	client, bodies := newPreparedTestClient(t)
	model := ModelMeta{
		ID: "synthetic-managed", Provider: "anthropic", API: "anthropic-messages",
		MaxTokens: 64000, ContextWindow: 20000, Reasoning: true,
		AdaptiveThinking: true, MidConvoEffort: true,
	}
	user := func(text string) Message {
		return Message{Role: "user", Content: []Block{{Type: "text", Text: text}}}
	}
	assistant := func(signature, thinking, text, effort string) Message {
		return Message{
			Role: "assistant", Provider: "anthropic", API: "anthropic-messages", Model: model.ID,
			ThinkingLevel: effort, StopReason: "stop", Content: []Block{
				{Type: "thinking", Thinking: thinking, ThinkingSignature: signature},
				{Type: "text", Text: text},
			},
		}
	}
	tools := []ToolDef{{Name: "read", Description: "read", Schema: map[string]any{"type": "object"}}}
	var prefix AnthropicPreparedPrefix
	buildAndSend := func(req, full Request, prefix AnthropicPreparedPrefix, seal int) ([]byte, AnthropicPreparedPrefix) {
		t.Helper()
		prepared, err := client.PrepareAnthropic(req, prefix, seal)
		if err != nil {
			t.Fatal(err)
		}
		before := len(*bodies)
		fresh, err := client.SendAnthropicPrepared(ctx, req, prepared.Request, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(*bodies) != before+1 {
			t.Fatal("expected one prepared POST")
		}
		actual := (*bodies)[before]
		if int64(len(actual)) != prepared.Request.size {
			t.Fatalf("prepared body length = %d, want %d", len(actual), prepared.Request.size)
		}
		before = len(*bodies)
		ordinary, err := client.Send(ctx, full, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(*bodies) != before+1 {
			t.Fatal("expected one ordinary POST")
		}
		expected := (*bodies)[before]
		if !bytes.Equal(actual, expected) {
			t.Fatalf("prepared body differs from ordinary body (%d bytes, want %d)", len(actual), len(expected))
		}
		if fresh.Text != ordinary.Text || fresh.StopReason != ordinary.StopReason {
			t.Fatal("prepared send returned a different response")
		}
		return actual, prepared.Prefix
	}

	req := Request{
		Model: model, Thinking: "high", MaxTokens: 64000, System: "managed system prompt", Tools: tools,
		Messages: []Message{
			user("managed first user"),
			assistant("synthetic-signature", "signed reasoning", "managed first answer", "high"),
			user("managed moving marker"),
		},
	}
	firstBytes, prefix := buildAndSend(req, req, prefix, 2)
	var firstBody map[string]any
	if err := json.Unmarshal(firstBytes, &firstBody); err != nil {
		t.Fatal(err)
	}
	if maxTokens, _ := firstBody["max_tokens"].(float64); maxTokens <= 0 || maxTokens >= 64000 {
		t.Fatalf("first max_tokens = %v, want context-clamped below 64000", firstBody["max_tokens"])
	}
	if !bytes.Contains(firstBytes, []byte(`"signature":"synthetic-signature"`)) || !bytes.Contains(firstBytes, []byte(`"block_binding"`)) {
		t.Fatal("first body lacks signed thinking or managed effort")
	}
	if !preparedBodyUserHasCacheControl(t, firstBody, "managed moving marker") {
		t.Fatal("first body did not place the cache marker on the moving user")
	}

	next := Request{
		Model: model, Thinking: "high", MaxTokens: 64000, System: "managed fresh system prompt", Tools: tools,
		Messages: []Message{
			req.Messages[2],
			assistant("second-signature", "second signed reasoning", "managed second answer", "medium"),
			user("managed second user include <markers>"),
		},
	}
	full := next
	full.Messages = append(append([]Message(nil), req.Messages[:2]...), next.Messages...)
	secondBytes, _ := buildAndSend(next, full, prefix, 2)
	var secondBody map[string]any
	if err := json.Unmarshal(secondBytes, &secondBody); err != nil {
		t.Fatal(err)
	}
	if maxTokens, _ := secondBody["max_tokens"].(float64); maxTokens <= 0 || maxTokens >= 64000 {
		t.Fatalf("second max_tokens = %v, want context-clamped below 64000", secondBody["max_tokens"])
	}
	if !bytes.Contains(secondBytes, []byte(`"signature":"synthetic-signature"`)) ||
		!bytes.Contains(secondBytes, []byte(`"signature":"second-signature"`)) ||
		!bytes.Contains(secondBytes, []byte(`"block_binding"`)) {
		t.Fatal("second body lacks signed thinking or managed effort")
	}
	if preparedBodyUserHasCacheControl(t, secondBody, "managed moving marker") {
		t.Fatal("second body retained the old user cache marker")
	}
	if !preparedBodyUserHasCacheControl(t, secondBody, "managed second user include <markers>") {
		t.Fatal("second body lacks the moved user cache marker")
	}
}

func TestAnthropicPreparedHistoryWarmValidationFailureKeepsPrefix(t *testing.T) {
	ctx := context.Background()
	client, bodies := newPreparedTestClient(t)
	model := ModelMeta{ID: "synthetic", API: "anthropic-messages", MaxTokens: 4096}
	user := func(text string) Message {
		return Message{Role: "user", Content: []Block{{Type: "text", Text: text}}}
	}
	assistant := func(text string) Message {
		return Message{Role: "assistant", Content: []Block{{Type: "text", Text: text}}, StopReason: "stop"}
	}
	req1 := Request{Model: model, Messages: []Message{user("warm start"), assistant("warm answer"), user("continue")}}
	prep1, err := client.PrepareAnthropic(req1, AnthropicPreparedPrefix{}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.SendAnthropicPrepared(ctx, req1, prep1.Request, nil); err != nil {
		t.Fatal(err)
	}
	if len(*bodies) != 1 {
		t.Fatalf("initial POST count = %d, want 1", len(*bodies))
	}

	invalidTail := Message{Role: "toolResult", ToolName: "read", Content: []Block{{Type: "text", Text: "invalid result"}}}
	req2 := Request{Model: model, Messages: []Message{user("continue"), assistant("second answer"), invalidTail}}
	_, warmErr := client.PrepareAnthropic(req2, prep1.Prefix, 2)
	if warmErr == nil {
		t.Fatal("warm tail with missing call ID was accepted")
	}
	ordinaryInvalid := Request{Model: model, Messages: append(append([]Message(nil), req1.Messages[:2]...), req2.Messages...)}
	_, ordinaryErr := client.Send(ctx, ordinaryInvalid, nil)
	if ordinaryErr == nil || ordinaryErr.Error() != warmErr.Error() {
		t.Fatalf("warm validation error = %v, ordinary error = %v", warmErr, ordinaryErr)
	}
	if len(*bodies) != 1 {
		t.Fatalf("validation failure sent a POST: count = %d", len(*bodies))
	}

	req3 := req2
	req3.Messages = []Message{req2.Messages[0], req2.Messages[1], user("valid follow-up")}
	prep3, err := client.PrepareAnthropic(req3, prep1.Prefix, 2)
	if err != nil {
		t.Fatalf("previous prefix unusable after validation failure: %v", err)
	}
	before := len(*bodies)
	if _, err := client.SendAnthropicPrepared(ctx, req3, prep3.Request, nil); err != nil {
		t.Fatal(err)
	}
	if len(*bodies) != before+1 {
		t.Fatal("expected one valid prepared POST")
	}
	actual := (*bodies)[before]
	ordinaryValid := Request{Model: model, Messages: append(append([]Message(nil), req1.Messages[:2]...), req3.Messages...)}
	before = len(*bodies)
	if _, err := client.Send(ctx, ordinaryValid, nil); err != nil {
		t.Fatal(err)
	}
	if len(*bodies) != before+1 {
		t.Fatal("expected one ordinary POST")
	}
	if !bytes.Equal(actual, (*bodies)[before]) {
		t.Fatal("valid follow-up differs from ordinary after a failed warm preparation")
	}
}

func TestAnthropicPreparedHistoryChunkCapResetsRetention(t *testing.T) {
	model := ModelMeta{ID: "synthetic", API: "anthropic-messages", MaxTokens: 4096}
	policy, ok := ResolveAnthropicReplayPolicy(model, "off")
	if !ok {
		t.Fatal("model did not resolve a replay policy")
	}
	chunks := make([][]byte, maxPreparedAnthropicChunks)
	for i := range chunks {
		chunks[i] = []byte("{}")
	}
	prefix := AnthropicPreparedPrefix{
		chunks: chunks, capacity: 2 * len(chunks), policy: policy,
	}
	req := Request{Model: model, Messages: []Message{
		{Role: "assistant", StopReason: "stop", Content: []Block{{Type: "text", Text: "sealed tail"}}},
		{Role: "user", Content: []Block{{Type: "text", Text: "final user"}}},
	}}
	prep, err := (&Client{}).PrepareAnthropic(req, prefix, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !prep.Bypass || prep.Prefix.RetainedChunks() != 0 || prep.Prefix.RetainedBytes() != 0 {
		t.Fatalf("chunk cap did not drop retention: bypass=%v chunks=%d bytes=%d", prep.Bypass, prep.Prefix.RetainedChunks(), prep.Prefix.RetainedBytes())
	}
	if len(prep.Request.history) != maxPreparedAnthropicChunks+1 {
		t.Fatalf("crossing send history chunks = %d, want %d", len(prep.Request.history), maxPreparedAnthropicChunks+1)
	}
	if body, err := io.ReadAll(&anthropicPreparedReader{body: prep.Request}); err != nil || int64(len(body)) != prep.Request.size {
		t.Fatalf("crossing send body length = %d, want %d, err=%v", len(body), prep.Request.size, err)
	}
	next, err := (&Client{}).PrepareAnthropic(req, prep.Prefix, 1)
	if err != nil {
		t.Fatal(err)
	}
	if next.Bypass || next.Prefix.RetainedChunks() != 1 {
		t.Fatalf("fresh retention after cap reset = bypass %v chunks %d", next.Bypass, next.Prefix.RetainedChunks())
	}
}

func TestPreparedAnthropicRetryReplaysFullBodyAndHeaders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		model := ModelMeta{ID: "synthetic", API: "anthropic-messages", MaxTokens: 4096}
		req := Request{Model: model, System: "retry system", Tools: []ToolDef{{Name: "read", Description: "read", Schema: map[string]any{"type": "object"}}},
			Messages: []Message{
				{Role: "user", Content: []Block{{Type: "text", Text: "retry history user"}}},
				{Role: "assistant", StopReason: "stop", Content: []Block{{Type: "text", Text: "retry history answer"}}},
				{Role: "user", Content: []Block{{Type: "text", Text: "retry current user"}}},
			}}
		prep, err := (&Client{}).PrepareAnthropic(req, AnthropicPreparedPrefix{}, 2)
		if err != nil {
			t.Fatal(err)
		}
		var ordinaryBody []byte
		var ordinaryHeader http.Header
		var ordinaryLength int64
		ordinaryClient := NewClient("https://example.invalid", "synthetic-retry-key", 0, 0)
		ordinaryClient.HTTP = &http.Client{Transport: tokenTransportFunc(func(r *http.Request) (*http.Response, error) {
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			if err := r.Body.Close(); err != nil {
				return nil, err
			}
			ordinaryBody = raw
			ordinaryHeader = r.Header.Clone()
			ordinaryLength = r.ContentLength
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(betaTestStream))}, nil
		})}
		if _, err := ordinaryClient.Send(context.Background(), req, nil); err != nil {
			t.Fatal(err)
		}

		client := NewClient("https://example.invalid", "synthetic-retry-key", 1, 0)
		attempts, observed := 0, 0
		var info RetryInfo
		client.SetRetryObserver(func(value RetryInfo) {
			observed++
			info = value
		})
		prefixLength := min(64, len(ordinaryBody)/2)
		if prefixLength == 0 {
			t.Fatal("ordinary body too small for a strict prefix")
		}
		var partial, attemptBody, replayedBody []byte
		var savedGetBody func() (io.ReadCloser, error)
		var attemptHeader http.Header
		var attemptLength int64
		var setupErr error
		client.HTTP = &http.Client{Transport: tokenTransportFunc(func(r *http.Request) (*http.Response, error) {
			attempts++
			if attempts == 1 {
				partial = make([]byte, prefixLength)
				if _, err := io.ReadFull(r.Body, partial); err != nil {
					setupErr = err
					return nil, err
				}
				savedGetBody = r.GetBody
				if err := r.Body.Close(); err != nil {
					setupErr = err
					return nil, err
				}
				return nil, errors.New("synthetic transport reset")
			}
			if attempts != 2 {
				return nil, errors.New("unexpected retry attempt")
			}
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				setupErr = err
				return nil, err
			}
			if err := r.Body.Close(); err != nil {
				setupErr = err
				return nil, err
			}
			attemptBody = raw
			attemptHeader = r.Header.Clone()
			attemptLength = r.ContentLength
			if savedGetBody == nil {
				setupErr = errors.New("missing GetBody from first attempt")
				return nil, setupErr
			}
			replayed, err := savedGetBody()
			if err != nil {
				setupErr = err
				return nil, err
			}
			replayedBody, err = io.ReadAll(replayed)
			if err != nil {
				setupErr = err
				return nil, err
			}
			if err := replayed.Close(); err != nil {
				setupErr = err
				return nil, err
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(betaTestStream))}, nil
		})}
		response, err := client.SendAnthropicPrepared(context.Background(), req, prep.Request, nil)
		if err != nil || response == nil || response.Text != "synthetic answer" {
			t.Fatalf("response=%+v err=%v", response, err)
		}
		if setupErr != nil {
			t.Fatal(setupErr)
		}
		if attempts != 2 || observed != 1 || info.Attempt != 1 || info.Maximum != 1 || info.Class != string(ErrTransport) {
			t.Fatalf("attempts=%d observed=%d info=%+v", attempts, observed, info)
		}
		if !bytes.Equal(partial, ordinaryBody[:prefixLength]) {
			t.Fatal("first attempt did not read a prefix of the expected body")
		}
		if !bytes.Equal(attemptBody, ordinaryBody) || !bytes.Equal(replayedBody, ordinaryBody) {
			t.Fatal("retry or GetBody did not replay the complete prepared body")
		}
		if attemptLength != ordinaryLength || !reflect.DeepEqual(attemptHeader, ordinaryHeader) {
			t.Fatalf("retry metadata differs: length %d/%d headers %v/%v", attemptLength, ordinaryLength, attemptHeader, ordinaryHeader)
		}
	})
}

func TestPreparedAnthropicRetryObserverCancellationStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		model := ModelMeta{ID: "synthetic", API: "anthropic-messages", MaxTokens: 4096}
		req := Request{Model: model, Messages: []Message{
			{Role: "assistant", StopReason: "stop", Content: []Block{{Type: "text", Text: "cancelled history"}}},
			{Role: "user", Content: []Block{{Type: "text", Text: "cancelled tail"}}},
		}}
		prep, err := (&Client{}).PrepareAnthropic(req, AnthropicPreparedPrefix{}, 1)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		client := NewClient("https://example.invalid", "synthetic-retry-key", 1, 0)
		attempts, observed := 0, 0
		client.SetRetryObserver(func(RetryInfo) {
			observed++
			cancel()
		})
		client.HTTP = &http.Client{Transport: tokenTransportFunc(func(r *http.Request) (*http.Response, error) {
			attempts++
			_, _ = io.Copy(io.Discard, r.Body)
			_ = r.Body.Close()
			return nil, errors.New("synthetic transport reset")
		})}
		_, err = client.SendAnthropicPrepared(ctx, req, prep.Request, nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation error = %v, want context.Canceled", err)
		}
		if attempts != 1 || observed != 1 {
			t.Fatalf("attempts=%d observed=%d, want 1 and 1", attempts, observed)
		}
	})
}
