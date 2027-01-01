package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/terminal"
)

const appPreparedReplyStream = "event: message_start\n" +
	"data: {\"message\":{\"id\":\"synthetic-app-prepared\",\"model\":\"m\",\"usage\":{\"input_tokens\":5,\"output_tokens\":0}}}\n\n" +
	"event: content_block_start\n" +
	"data: {\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
	"event: content_block_delta\n" +
	"data: {\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"APP_PREPARED_REPLY\"}}\n\n" +
	"event: content_block_stop\n" +
	"data: {\"index\":0}\n\n" +
	"event: message_delta\n" +
	"data: {\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n" +
	"event: message_stop\n" +
	"data: {\"type\":\"message_stop\"}\n\n"

type appPreparedCounter struct{ calls int }

func (c *appPreparedCounter) MarshalJSON() ([]byte, error) {
	c.calls++
	return []byte(`{"path":"retained.txt","counted":true}`), nil
}

func appendAppPreparedHistory(t *testing.T, store *session.Store, cfg agent.Config, marker string, counter *appPreparedCounter) {
	t.Helper()
	api := cfg.Model.API
	if api == "" {
		api = "anthropic-messages"
	}
	providerID, model := cfg.Model.ProviderID(), cfg.Model.ID
	appendMessage := func(message session.AgentMessage) {
		t.Helper()
		if _, err := store.AppendMessage(message); err != nil {
			t.Fatal(err)
		}
	}
	appendMessage(session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: marker + ": retained request.", Timestamp: 1}})
	appendMessage(session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
		Role: "assistant", API: api, Provider: providerID, Model: model,
		Content: []session.ContentBlock{{Type: "toolCall", Call: &session.ToolCall{
			Type: "toolCall", ID: "call_app_" + marker, Name: "read",
			Arguments: map[string]any{"path": marker + ".txt", "counter": counter},
		}}},
		StopReason: "toolUse", Timestamp: 2,
	}})
	appendMessage(session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
		Role: "toolResult", ToolCallID: "call_app_" + marker, ToolName: "read",
		Content:   []session.UserContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: marker + ": retained result."}}},
		Timestamp: 3,
	}})
	appendMessage(session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
		Role: "assistant", API: api, Provider: providerID, Model: model,
		Content:    []session.ContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: marker + ": retained final."}}},
		StopReason: "stop", Timestamp: 4,
	}})
	counter.calls = 0
}

func TestPreparedAnthropicRuntimeOwnership(t *testing.T) {
	r := testRuntime(t)
	t.Setenv("ANTHROPIC_API_KEY", "synthetic-app-prepared-key")
	if err := r.restore(); err != nil {
		t.Fatal(err)
	}
	client, ok := r.prov.(*provider.Client)
	if !ok || client == nil || !agent.IsNativeAnthropicRoute(r.prov, r.cfg.Model) {
		t.Fatalf("runtime client is not an eligible native Anthropic route: %T", r.prov)
	}
	var current *appPreparedCounter
	var bodies [][]byte
	var callsAtRequest []int
	transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		if err := req.Body.Close(); err != nil {
			return nil, err
		}
		bodies = append(bodies, raw)
		callsAtRequest = append(callsAtRequest, current.calls)
		if req.URL.String() != "https://api.anthropic.com/v1/messages" {
			t.Fatalf("runtime prepared request URL = %q", req.URL.String())
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(appPreparedReplyStream)),
		}, nil
	})
	client.HTTP.Transport = transport
	submit := func(loop *agent.Loop, prompt string, cfg agent.Config, counter *appPreparedCounter) (int, int) {
		t.Helper()
		before, afterAppend := len(bodies), -1
		counter.calls = 0
		current = counter
		cfg.AfterUserAppend = func(saved bool) error {
			if !saved {
				return errors.New("runtime user append was not saved")
			}
			afterAppend = counter.calls
			return nil
		}
		if err := loop.Submit(context.Background(), prompt, cfg); err != nil {
			t.Fatal(err)
		}
		if len(bodies) != before+1 || afterAppend < 0 {
			t.Fatalf("submit %q bodies=%d afterAppend=%d", prompt, len(bodies)-before, afterAppend)
		}
		return before, callsAtRequest[before] - afterAppend
	}
	oldMarker := "APP_PREPARED_OLD_STORE_MARKER"
	oldCounter := &appPreparedCounter{}
	appendAppPreparedHistory(t, r.store, r.cfg, oldMarker, oldCounter)
	oldStore := r.store
	cfg := r.cfg
	cfg.AutoCompact = false
	cfg.RetryAttempts = 0
	loopOne := r.newLoop(nil)
	if r.anthropicPrepared == nil {
		t.Fatal("native runtime newLoop did not create the session-prepared handle")
	}
	primeIndex, primeWindow := submit(loopOne, "APP_PREPARED_PRIME_PROMPT", cfg, oldCounter)
	if primeWindow <= 0 {
		t.Fatalf("runtime prime submit did not encode the retained tool argument: delta %d", primeWindow)
	}
	if !bytes.Contains(bodies[primeIndex], []byte(oldMarker)) {
		t.Fatal("runtime prime POST lacks the old store marker")
	}
	loopTwo := r.newLoop(nil)
	if loopTwo == loopOne || r.anthropicPrepared == nil {
		t.Fatal("runtime did not create a second loop over the existing session")
	}
	warmIndex, warmWindow := submit(loopTwo, "APP_PREPARED_WARM_PROMPT", cfg, oldCounter)
	if warmWindow != 0 {
		t.Fatalf("second runtime loop re-encoded the retained tool argument: delta %d", warmWindow)
	}
	if !bytes.Contains(bodies[warmIndex], []byte(oldMarker)) {
		t.Fatal("runtime warm POST lacks the old store marker")
	}
	if _, err := r.command(&terminal.Command{Name: "new"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if r.store == oldStore || r.anthropicPrepared != nil {
		t.Fatal("/new kept the old store or its prepared handle")
	}
	newClient, ok := r.prov.(*provider.Client)
	if !ok || newClient == nil || newClient == client || !agent.IsNativeAnthropicRoute(r.prov, r.cfg.Model) {
		t.Fatalf("replacement did not install a new eligible native Anthropic client: %T", r.prov)
	}
	newClient.HTTP.Transport = transport
	newMarker := "APP_PREPARED_NEW_STORE_MARKER"
	newCounter := &appPreparedCounter{}
	cfg = r.cfg
	cfg.AutoCompact = false
	cfg.RetryAttempts = 0
	appendAppPreparedHistory(t, r.store, r.cfg, newMarker, newCounter)
	loopThree := r.newLoop(nil)
	if r.anthropicPrepared == nil {
		t.Fatal("replacement session did not create its own prepared handle")
	}
	newIndex, newWindow := submit(loopThree, "APP_PREPARED_NEW_PROMPT", cfg, newCounter)
	if newWindow <= 0 {
		t.Fatalf("new store first submit did not encode its retained tool argument: delta %d", newWindow)
	}
	newBody := bodies[newIndex]
	if !bytes.Contains(newBody, []byte(newMarker)) {
		t.Fatal("new store first POST lacks its own historical marker")
	}
	if bytes.Contains(newBody, []byte(oldMarker)) {
		t.Fatal("new store first POST leaked the replaced store's historical marker")
	}
}
