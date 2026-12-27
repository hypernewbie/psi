package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestAnthropicCacheWire(t *testing.T) {
	type capture struct {
		raw          []byte
		err          error
		method, path string
		betaPresent  bool
	}
	var mu sync.Mutex
	var requests []capture
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		_, betaPresent := r.Header[http.CanonicalHeaderKey("anthropic-beta")]
		mu.Lock()
		requests = append(requests, capture{raw, err, r.Method, r.URL.Path, betaPresent})
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, betaTestStream)
	}))
	defer server.Close()
	client := NewClient(server.URL, "", 0, 0)
	defer client.CloseIdle()

	const system = "Synthetic instructions.\nKeep both tool results."
	resp, err := client.Send(context.Background(), Request{
		Model:    ModelMeta{ID: "synthetic-model", Provider: "anthropic", API: "anthropic-messages", MaxTokens: 4096},
		Thinking: "off", System: system,
		Tools: []ToolDef{{Name: "first"}, {Name: "second"}},
		Messages: []Message{
			{Role: "user", Content: []Block{{Type: "text", Text: "Inspect both."}}},
			{Role: "assistant", Content: []Block{
				{Type: "toolCall", ID: "call_a", Name: "first", Arguments: map[string]any{}},
				{Type: "toolCall", ID: "call_b", Name: "second", Arguments: map[string]any{}},
			}},
			{Role: "toolResult", ToolCallID: "call_a", Content: []Block{{Type: "text", Text: "first result"}}},
			{Role: "toolResult", ToolCallID: "call_b", Content: []Block{{Type: "text", Text: "second result"}}},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp == nil || resp.Text != "synthetic answer" {
		t.Fatalf("response = %+v, want synthetic answer", resp)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 1 {
		t.Fatalf("got %d requests, want 1", len(requests))
	}
	got := requests[0]
	if got.err != nil || got.method != "POST" || got.path != "/v1/messages" || got.betaPresent {
		t.Fatalf("request = %s %s, beta present = %v, body read error = %v", got.method, got.path, got.betaPresent, got.err)
	}
	var body map[string]any
	if err := json.Unmarshal(got.raw, &body); err != nil {
		t.Fatal(err)
	}
	systemBlock := cacheTestObjects(t, body, "system", 1)[0]
	if systemBlock["type"] != "text" || systemBlock["text"] != system {
		t.Fatalf("system block = %v, want unchanged system text", systemBlock)
	}
	assertShortCacheMarker(t, systemBlock)
	tools := cacheTestObjects(t, body, "tools", 2)
	if tools[0]["name"] != "first" || tools[1]["name"] != "second" {
		t.Fatalf("tools = %v, want first and second in order", tools)
	}
	assertShortCacheMarker(t, tools[1])
	message := cacheTestObjects(t, body, "messages", 3)[2]
	if message["role"] != "user" {
		t.Fatalf("final role = %v, want user", message["role"])
	}
	results := cacheTestObjects(t, message, "content", 2)
	for i, want := range []struct{ id, text string }{{"call_a", "first result"}, {"call_b", "second result"}} {
		result := results[i]
		if result["type"] != "tool_result" || result["tool_use_id"] != want.id {
			t.Fatalf("result %d = %v, want tool_result for %s", i, result, want.id)
		}
		text := cacheTestObjects(t, result, "content", 1)[0]
		if text["type"] != "text" || text["text"] != want.text {
			t.Fatalf("result %d content = %v, want %q", i, text, want.text)
		}
	}
	assertShortCacheMarker(t, results[1])
	if markers := bytes.Count(got.raw, []byte(`"cache_control"`)); markers != 3 {
		t.Fatalf("got %d cache markers, want 3", markers)
	}
}

func TestAnthropicCacheTail(t *testing.T) {
	user := func(texts ...string) Message {
		message := Message{Role: "user"}
		for _, text := range texts {
			message.Content = append(message.Content, Block{Type: "text", Text: text})
		}
		return message
	}
	for _, tt := range []struct {
		name      string
		messages  []Message
		wantTexts [][]string
		markTail  bool
	}{
		{
			name: "merged users", messages: []Message{user("first"), user(" final \n")},
			wantTexts: [][]string{{"first", " final \n"}}, markTail: true,
		},
		{
			name: "blank tail", messages: []Message{user("first", " \t\n")},
			wantTexts: [][]string{{"first", " \t\n"}},
		},
		{
			name: "assistant tail", messages: []Message{user("question"), {Role: "assistant", Content: []Block{{Type: "text", Text: "reply"}}}},
			wantTexts: [][]string{{"question"}, {"reply"}},
		},
		{name: "empty user", messages: []Message{user()}, wantTexts: [][]string{nil}},
		{name: "empty history"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body, err := BuildAnthropicRequest(Request{
				Model:    ModelMeta{ID: "synthetic-model", Provider: "anthropic", API: "anthropic-messages", MaxTokens: 4096},
				Thinking: "off", Messages: tt.messages,
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, field := range []string{"system", "tools"} {
				if _, present := body[field]; present {
					t.Fatalf("unexpected %s in request", field)
				}
			}
			messages, ok := body["messages"].([]map[string]any)
			if !ok || len(messages) != len(tt.wantTexts) {
				t.Fatalf("messages = %#v, want %d", body["messages"], len(tt.wantTexts))
			}
			for i, message := range messages {
				contents := cacheTestObjects(t, message, "content", len(tt.wantTexts[i]))
				for j, block := range contents {
					if block["type"] != "text" || block["text"] != tt.wantTexts[i][j] {
						t.Fatalf("message %d block %d = %#v, want text %q", i, j, block, tt.wantTexts[i][j])
					}
					if tt.markTail && i == len(messages)-1 && j == len(contents)-1 {
						assertShortCacheMarker(t, block)
					} else {
						assertNoCacheMarker(t, block)
					}
				}
			}
		})
	}
}

func TestAnthropicCacheMarkersAreIndependent(t *testing.T) {
	body, err := BuildAnthropicRequest(Request{
		Model:    ModelMeta{ID: "synthetic-model", Provider: "anthropic", API: "anthropic-messages", MaxTokens: 4096},
		Thinking: "off", System: "Synthetic instructions.",
		Tools:    []ToolDef{{Name: "read"}},
		Messages: []Message{{Role: "user", Content: []Block{{Type: "text", Text: "Read this."}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	system := cacheTestMaps(t, body, "system", 1)[0]
	tool := cacheTestMaps(t, body, "tools", 1)[0]
	message := cacheTestMaps(t, body, "messages", 1)[0]
	user := cacheTestObjects(t, message, "content", 1)[0]
	assertShortCacheMarker(t, tool)
	tool["cache_control"].(map[string]any)["ttl"] = "1h"
	assertShortCacheMarker(t, system)
	assertShortCacheMarker(t, user)
}

func TestAnthropicCacheCompat(t *testing.T) {
	newSchema := func() map[string]any {
		return map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}}
	}
	wantSchema := newSchema()
	for _, tt := range []struct {
		provider string
		flags    map[string]any
		markTool bool
		wantErr  bool
	}{
		{provider: "anthropic", flags: map[string]any{"supportsCacheControlOnTools": false}},
		{provider: "opencode-go", flags: map[string]any{"supportsCacheControlOnTools": false}},
		{provider: "minimax", flags: map[string]any{"supportsLongCacheRetention": true}, markTool: true},
		{provider: "minimax", flags: map[string]any{"supportsCacheControlOnTools": "false"}, wantErr: true},
	} {
		schema := newSchema()
		body, err := BuildAnthropicRequest(Request{
			Model:    ModelMeta{ID: "synthetic-model", Provider: tt.provider, API: "anthropic-messages", MaxTokens: 4096, Compat: completionCompat(t, tt.flags)},
			Thinking: "off", System: "Synthetic instructions.",
			Tools:    []ToolDef{{Name: "read", Description: "Read a file", Schema: schema}},
			Messages: []Message{{Role: "user", Content: []Block{{Type: "text", Text: "Read this."}}}},
		})
		if tt.wantErr {
			if err == nil || !strings.Contains(err.Error(), "supportsCacheControlOnTools") {
				t.Fatalf("%s invalid flag: got error %v, want error naming supportsCacheControlOnTools", tt.provider, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", tt.provider, err)
		}
		system := cacheTestMaps(t, body, "system", 1)[0]
		assertShortCacheMarker(t, system)
		message := cacheTestMaps(t, body, "messages", 1)[0]
		assertShortCacheMarker(t, cacheTestObjects(t, message, "content", 1)[0])
		tool := cacheTestMaps(t, body, "tools", 1)[0]
		if !reflect.DeepEqual(schema, wantSchema) {
			t.Fatalf("%s mutated the supplied schema: %#v", tt.provider, schema)
		}
		if tool["name"] != "read" || tool["description"] != "Read a file" || tool["eager_input_streaming"] != true || !reflect.DeepEqual(tool["input_schema"], wantSchema) {
			t.Fatalf("%s changed the tool definition: %#v", tt.provider, tool)
		}
		if tt.markTool {
			assertShortCacheMarker(t, tool)
		} else {
			assertNoCacheMarker(t, tool)
		}
	}
}

func TestAnthropicCacheRejection(t *testing.T) {
	var mu sync.Mutex
	var attempts int
	var raw []byte
	var readErr error
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		mu.Lock()
		attempts++
		raw, readErr = body, err
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"type":"invalid_request_error","message":"cache_control is not supported"}}`)
	}))
	defer server.Close()
	client := NewClient(server.URL, "", 1, 0)
	defer client.CloseIdle()
	resp, err := client.Send(context.Background(), Request{
		Model:    ModelMeta{ID: "synthetic-model", Provider: "anthropic", API: "anthropic-messages", MaxTokens: 4096},
		Thinking: "off", Tools: []ToolDef{{Name: "read"}},
		Messages: []Message{{Role: "user", Content: []Block{{Type: "text", Text: "Read this."}}}},
	}, nil)
	var providerErr *ProviderError
	if resp != nil || !errors.As(err, &providerErr) || providerErr.Status != http.StatusBadRequest || providerErr.Kind != ErrInvalid {
		t.Fatalf("response = %+v, error = %v; want nil response and invalid request error (400)", resp, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if attempts != 1 || readErr != nil {
		t.Fatalf("attempts = %d, read error = %v; want one readable request", attempts, readErr)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	assertShortCacheMarker(t, cacheTestObjects(t, body, "tools", 1)[0])
}

func cacheTestMaps(t *testing.T, parent map[string]any, field string, count int) []map[string]any {
	t.Helper()
	items, ok := parent[field].([]map[string]any)
	if !ok || len(items) != count {
		t.Fatalf("%s = %#v, want %d objects", field, parent[field], count)
	}
	return items
}

func assertNoCacheMarker(t *testing.T, block map[string]any) {
	t.Helper()
	if _, present := block["cache_control"]; present {
		t.Fatalf("unexpected cache_control in %v", block)
	}
}

func cacheTestObjects(t *testing.T, parent map[string]any, field string, count int) []map[string]any {
	t.Helper()
	items, ok := parent[field].([]any)
	if !ok || len(items) != count {
		t.Fatalf("%s = %#v, want %d objects", field, parent[field], count)
	}
	objects := make([]map[string]any, count)
	for i, item := range items {
		object, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("%s[%d] = %#v, want an object", field, i, item)
		}
		objects[i] = object
	}
	return objects
}

func assertShortCacheMarker(t *testing.T, block map[string]any) {
	t.Helper()
	if got := block["cache_control"]; !reflect.DeepEqual(got, map[string]any{"type": "ephemeral"}) {
		t.Fatalf("cache_control = %#v in %v, want exactly {type: ephemeral}", got, block)
	}
}
