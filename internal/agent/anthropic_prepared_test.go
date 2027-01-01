package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/tools"
)

const (
	preparedSubmitAnswer = "PREPARED_SUBMIT_ANSWER_8f3a"
	preparedSeedUser     = "PREPARED_SEEDED_USER: read the retained fixture file."
	preparedSeedResult   = "PREPARED_SEEDED_RESULT: synthetic retained tool output."
	preparedSeedFinal    = "PREPARED_SEEDED_FINAL: the prior turn is complete."
	preparedFirstPrompt  = "PREPARED_SUBMIT_FIRST_USER: return the first prepared answer."
	preparedSecondPrompt = "PREPARED_SUBMIT_SECOND_USER: return the second prepared answer."
)

const preparedSubmitStream = "event: message_start\n" +
	"data: {\"message\":{\"id\":\"synthetic-prepared-submit\",\"model\":\"claude-x\",\"usage\":{\"input_tokens\":12,\"output_tokens\":0}}}\n\n" +
	"event: content_block_start\n" +
	"data: {\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
	"event: content_block_delta\n" +
	"data: {\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"" + preparedSubmitAnswer + "\"}}\n\n" +
	"event: content_block_stop\n" +
	"data: {\"index\":0}\n\n" +
	"event: message_delta\n" +
	"data: {\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"input_tokens\":12,\"output_tokens\":3}}\n\n" +
	"event: message_stop\n" +
	"data: {}\n\n"

type preparedArgumentCounter struct{ calls int }

func (c *preparedArgumentCounter) MarshalJSON() ([]byte, error) {
	c.calls++
	return []byte(`"retained <argument>"`), nil
}

type preparedRoundTripper struct {
	counter        *preparedArgumentCounter
	bodies         [][]byte
	callsAtRequest []int
	urls           []string
}

func (t *preparedRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	if err := req.Body.Close(); err != nil {
		return nil, err
	}
	t.bodies = append(t.bodies, body)
	t.callsAtRequest = append(t.callsAtRequest, t.counter.calls)
	t.urls = append(t.urls, req.URL.String())
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(preparedSubmitStream)),
	}, nil
}

type preparedSubmitFixture struct {
	store     *session.Store
	reg       *tools.Registry
	client    *provider.Client
	transport *preparedRoundTripper
	counter   *preparedArgumentCounter
	handle    *AnthropicPreparedHandle
	cfg       Config
}

func newPreparedSubmitFixture(t *testing.T, withHandle bool) *preparedSubmitFixture {
	t.Helper()
	ws, sessDir := t.TempDir(), t.TempDir()
	store, err := session.New(session.OpenOptions{Cwd: ws, SessionDir: sessDir, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	counter := &preparedArgumentCounter{}
	cfg := Config{
		Model: modelMeta(), Thinking: "off", Tools: toolDefs(),
		System: "synthetic prepared system", AutoCompact: false, RetryAttempts: 0,
	}
	seed := []session.AgentMessage{
		{Role: "user", User: &session.UserMessage{Role: "user", Content: preparedSeedUser, Timestamp: 1}},
		{Role: "assistant", Assistant: &session.AssistantMessage{
			Role: "assistant", API: cfg.Model.API, Provider: cfg.Model.ProviderID(), Model: cfg.Model.ID,
			Content: []session.ContentBlock{{Type: "toolCall", Call: &session.ToolCall{
				Type: "toolCall", ID: "call_prepared_retained", Name: "read",
				Arguments: map[string]any{"path": "retained.txt", "fixture": counter},
			}}},
			StopReason: "toolUse", Timestamp: 2,
		}},
		{Role: "toolResult", ToolResult: &session.ToolResultMessage{
			Role: "toolResult", ToolCallID: "call_prepared_retained", ToolName: "read",
			Content:   []session.UserContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: preparedSeedResult}}},
			Timestamp: 3,
		}},
		{Role: "assistant", Assistant: &session.AssistantMessage{
			Role: "assistant", API: cfg.Model.API, Provider: cfg.Model.ProviderID(), Model: cfg.Model.ID,
			Content:    []session.ContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: preparedSeedFinal}}},
			StopReason: "stop", Timestamp: 4,
		}},
	}
	for _, message := range seed {
		if _, err := store.AppendMessage(message); err != nil {
			t.Fatal(err)
		}
	}
	if counter.calls == 0 {
		t.Fatal("initial append did not marshal the retained tool argument")
	}
	counter.calls = 0
	transport := &preparedRoundTripper{counter: counter}
	client := provider.NewClient("", "synthetic-prepared-key", 0, 0)
	client.HTTP.Transport = transport
	var handle *AnthropicPreparedHandle
	if withHandle {
		handle = NewAnthropicPreparedHandle(store)
	}
	return &preparedSubmitFixture{
		store: store, reg: tools.NewRegistry(ws), client: client, transport: transport,
		counter: counter, handle: handle, cfg: cfg,
	}
}

type preparedSubmitOutcome struct {
	transport      *preparedRoundTripper
	store          *session.Store
	afterAppend    int
	hookCalled     bool
	firstSnapshot  anthropicPreparedSnapshot
	secondSnapshot anthropicPreparedSnapshot
}

func runPreparedSubmitSequence(t *testing.T, withHandle bool) preparedSubmitOutcome {
	t.Helper()
	fx := newPreparedSubmitFixture(t, withHandle)
	outcome := preparedSubmitOutcome{transport: fx.transport, store: fx.store}
	for i, prompt := range []string{preparedFirstPrompt, preparedSecondPrompt} {
		loop := New(fx.store, fx.reg, fx.client, nil)
		if fx.handle != nil {
			loop.SetAnthropicPrepared(fx.handle)
		}
		cfg := fx.cfg
		if i == 1 {
			cfg.AfterUserAppend = func(saved bool) error {
				if !saved {
					return errors.New("second user append was not saved")
				}
				outcome.hookCalled = true
				outcome.afterAppend = fx.counter.calls
				return nil
			}
		}
		if err := loop.Submit(context.Background(), prompt, cfg); err != nil {
			t.Fatalf("prepared submit %d: %v", i+1, err)
		}
		if fx.handle != nil {
			if i == 0 {
				outcome.firstSnapshot = fx.handle.snapshot()
			} else {
				outcome.secondSnapshot = fx.handle.snapshot()
			}
		}
	}
	if !outcome.hookCalled {
		t.Fatal("second submit did not call AfterUserAppend")
	}
	if len(fx.transport.bodies) != 2 {
		t.Fatalf("POST count = %d, want 2", len(fx.transport.bodies))
	}
	return outcome
}

func durablePreparedSettlement(t *testing.T, store *session.Store) []map[string]any {
	t.Helper()
	reopened, err := session.OpenFile(store.File(), store.Cwd(), false)
	if err != nil {
		t.Fatal(err)
	}
	path, err := reopened.ActivePath()
	if err != nil {
		t.Fatal(err)
	}
	ordinals := map[string]int{}
	normalized := make([]map[string]any, 0, len(path))
	users, assistants, toolResults := 0, 0, 0
	for i, entry := range path {
		ordinals[entry.ID()] = i + 1
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		var record map[string]any
		if err := json.Unmarshal(raw, &record); err != nil {
			t.Fatal(err)
		}
		if entry.Kind == "message" && entry.Message != nil {
			switch {
			case entry.Message.Message.User != nil:
				users++
			case entry.Message.Message.Assistant != nil:
				assistants++
			case entry.Message.Message.ToolResult != nil:
				toolResults++
			}
		}
		record["id"] = i + 1
		if entry.ParentID() != nil {
			parent, ok := ordinals[*entry.ParentID()]
			if !ok {
				t.Fatalf("durable entry %d has unknown parent %q", i+1, *entry.ParentID())
			}
			record["parentId"] = parent
		} else {
			record["parentId"] = nil
		}
		deleteSettlementTimestamps(record)
		normalized = append(normalized, record)
	}
	if users != 3 || assistants != 4 || toolResults != 1 {
		t.Fatalf("durable settlement roles = users %d assistants %d toolResults %d, want 3, 4, 1", users, assistants, toolResults)
	}
	return normalized
}

func deleteSettlementTimestamps(value any) {
	switch v := value.(type) {
	case map[string]any:
		delete(v, "timestamp")
		for _, child := range v {
			deleteSettlementTimestamps(child)
		}
	case []any:
		for _, child := range v {
			deleteSettlementTimestamps(child)
		}
	}
}

func TestPreparedAnthropicSubmit(t *testing.T) {
	prepared := runPreparedSubmitSequence(t, true)
	control := runPreparedSubmitSequence(t, false)
	for i := range prepared.transport.bodies {
		if !bytes.Equal(prepared.transport.bodies[i], control.transport.bodies[i]) {
			t.Fatalf("POST %d body differs: prepared %d bytes, ordinary %d bytes", i+1, len(prepared.transport.bodies[i]), len(control.transport.bodies[i]))
		}
	}
	for _, outcome := range []preparedSubmitOutcome{prepared, control} {
		for _, url := range outcome.transport.urls {
			if url != "https://api.anthropic.com/v1/messages" {
				t.Fatalf("native route URL = %q", url)
			}
		}
	}
	if prepared.firstSnapshot.generation == 0 || prepared.firstSnapshot.bypass || prepared.firstSnapshot.prefix.RetainedChunks() == 0 {
		t.Fatalf("first submit did not publish a retained prefix: %+v", prepared.firstSnapshot)
	}
	if prepared.secondSnapshot.publication <= prepared.firstSnapshot.publication ||
		prepared.secondSnapshot.prefix.RetainedChunks() <= prepared.firstSnapshot.prefix.RetainedChunks() {
		t.Fatalf("second submit did not reuse and extend the prefix: first %+v second %+v", prepared.firstSnapshot, prepared.secondSnapshot)
	}
	if got := prepared.transport.callsAtRequest[1] - prepared.afterAppend; got != 0 {
		t.Fatalf("prepared second send re-encoded the retained tool argument %d times", got)
	}
	if got := control.transport.callsAtRequest[1] - control.afterAppend; got <= 0 {
		t.Fatalf("ordinary control did not encode the retained tool argument in its second send: delta %d", got)
	}
	preparedSettlement := durablePreparedSettlement(t, prepared.store)
	controlSettlement := durablePreparedSettlement(t, control.store)
	if !reflect.DeepEqual(preparedSettlement, controlSettlement) {
		t.Fatalf("durable settlement differs:\nprepared=%v\ncontrol=%v", preparedSettlement, controlSettlement)
	}
}

const (
	preparedRemovedUser    = "PREPARED_REMOVED_USER: this turn is dropped by the checkpoint."
	preparedRemovedFinal   = "PREPARED_REMOVED_FINAL: this answer is dropped by the checkpoint."
	preparedRetainedUser   = "PREPARED_RETAINED_USER: this turn survives the checkpoint."
	preparedRetainedResult = "PREPARED_RETAINED_RESULT: retained synthetic tool result."
	preparedRetainedFinal  = "PREPARED_RETAINED_FINAL: retained turn is complete."
	preparedCheckpoint     = "PREPARED_CHECKPOINT_SUMMARY: synthetic retained-turn summary."
	preparedEditedUser     = "PREPARED_EDITED_USER: replacement historical message."
	preparedSiblingRoot    = "PREPARED_SIBLING_ROOT: common ancestor turn."
	preparedSiblingMain    = "PREPARED_SIBLING_MAIN: branch that primed the prefix."
	preparedSiblingAlt     = "PREPARED_SIBLING_ALT: same-length sibling branch."
)

type preparedHistoryFixture struct {
	store          *session.Store
	reg            *tools.Registry
	client         *provider.Client
	transport      *preparedRoundTripper
	counter        *preparedArgumentCounter
	handle         *AnthropicPreparedHandle
	cfg            Config
	retainedUserID string
}

func preparedStandardConfig() Config {
	return Config{Model: modelMeta(), Thinking: "off", Tools: toolDefs(), System: "synthetic prepared system"}
}

func preparedManagedConfig() Config {
	cfg := preparedStandardConfig()
	cfg.Model = provider.ModelMeta{
		ID: "claude-managed", API: "anthropic-messages", MaxTokens: 4096,
		ContextWindow: 100000, Reasoning: true, AdaptiveThinking: true, MidConvoEffort: true,
	}
	return cfg
}

func newPreparedHistoryFixture(t *testing.T, withHandle bool, cfg Config) *preparedHistoryFixture {
	t.Helper()
	ws, sessDir := t.TempDir(), t.TempDir()
	store, err := session.New(session.OpenOptions{Cwd: ws, SessionDir: sessDir, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	counter := &preparedArgumentCounter{}
	transport := &preparedRoundTripper{counter: counter}
	client := provider.NewClient("", "synthetic-prepared-key", 0, 0)
	client.HTTP.Transport = transport
	var handle *AnthropicPreparedHandle
	if withHandle {
		handle = NewAnthropicPreparedHandle(store)
	}
	return &preparedHistoryFixture{
		store: store, reg: tools.NewRegistry(ws), client: client, transport: transport,
		counter: counter, handle: handle, cfg: cfg,
	}
}

func (fx *preparedHistoryFixture) appendRaw(t *testing.T, message session.AgentMessage) string {
	t.Helper()
	id, err := fx.store.AppendMessage(message)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (fx *preparedHistoryFixture) assistantMetadata() (providerID, api, model string, effort *string) {
	providerID, api, model = fx.cfg.Model.ProviderID(), fx.cfg.Model.API, fx.cfg.Model.ID
	if api == "" {
		api = "anthropic-messages"
	}
	if fx.cfg.Model.AdaptiveThinking && fx.cfg.Model.MidConvoEffort {
		level := "high"
		effort = &level
	}
	return providerID, api, model, effort
}

func (fx *preparedHistoryFixture) appendUser(t *testing.T, text string) string {
	t.Helper()
	return fx.appendRaw(t, session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: text, Timestamp: 1}})
}

func (fx *preparedHistoryFixture) appendAssistant(t *testing.T, text string) string {
	t.Helper()
	providerID, api, model, effort := fx.assistantMetadata()
	return fx.appendRaw(t, session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
		Role: "assistant", API: api, Provider: providerID, Model: model, ProviderThinkingLevel: effort,
		Content:    []session.ContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: text}}},
		StopReason: "stop", Timestamp: 2,
	}})
}

func (fx *preparedHistoryFixture) appendPreparedTurn(t *testing.T, userText, callID, resultText, finalText string) string {
	t.Helper()
	userID := fx.appendUser(t, userText)
	providerID, api, model, effort := fx.assistantMetadata()
	fx.appendRaw(t, session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
		Role: "assistant", API: api, Provider: providerID, Model: model,
		Content: []session.ContentBlock{{Type: "toolCall", Call: &session.ToolCall{
			Type: "toolCall", ID: callID, Name: "read",
			Arguments: map[string]any{"path": "retained.txt", "fixture": fx.counter},
		}}},
		StopReason: "toolUse", Timestamp: 2,
	}})
	fx.appendRaw(t, session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
		Role: "toolResult", ToolCallID: callID, ToolName: "read",
		Content:   []session.UserContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: resultText}}},
		Timestamp: 3,
	}})
	fx.appendRaw(t, session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
		Role: "assistant", API: api, Provider: providerID, Model: model, ProviderThinkingLevel: effort,
		Content:    []session.ContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: finalText}}},
		StopReason: "stop", Timestamp: 4,
	}})
	return userID
}

func newPreparedResetFixture(t *testing.T, withHandle bool, cfg Config) *preparedHistoryFixture {
	t.Helper()
	fx := newPreparedHistoryFixture(t, withHandle, cfg)
	fx.appendUser(t, preparedRemovedUser)
	fx.appendAssistant(t, preparedRemovedFinal)
	fx.retainedUserID = fx.appendPreparedTurn(t, preparedRetainedUser, "call_prepared_retained", preparedRetainedResult, preparedRetainedFinal)
	fx.counter.calls = 0
	return fx
}

func (fx *preparedHistoryFixture) submit(t *testing.T, prompt string, cfg Config) (int, int) {
	t.Helper()
	beforeBodies := len(fx.transport.bodies)
	afterAppend := -1
	cfg.AfterUserAppend = func(saved bool) error {
		if !saved {
			return errors.New("prepared user append was not saved")
		}
		afterAppend = fx.counter.calls
		return nil
	}
	loop := New(fx.store, fx.reg, fx.client, nil)
	if fx.handle != nil {
		loop.SetAnthropicPrepared(fx.handle)
	}
	if err := loop.Submit(context.Background(), prompt, cfg); err != nil {
		t.Fatalf("submit %q: %v", prompt, err)
	}
	if len(fx.transport.bodies) != beforeBodies+1 {
		t.Fatalf("submit %q sent %d POSTs, want 1", prompt, len(fx.transport.bodies)-beforeBodies)
	}
	if afterAppend < 0 {
		t.Fatalf("submit %q did not call AfterUserAppend", prompt)
	}
	index := beforeBodies
	return index, fx.transport.callsAtRequest[index] - afterAppend
}

func assertPreparedPairsEqual(t *testing.T, prepared, control *preparedHistoryFixture) {
	t.Helper()
	if len(prepared.transport.bodies) != len(control.transport.bodies) {
		t.Fatalf("POST count prepared=%d control=%d", len(prepared.transport.bodies), len(control.transport.bodies))
	}
	for i := range prepared.transport.bodies {
		if !bytes.Equal(prepared.transport.bodies[i], control.transport.bodies[i]) {
			t.Fatalf("POST %d differs: prepared %d bytes, control %d bytes", i+1, len(prepared.transport.bodies[i]), len(control.transport.bodies[i]))
		}
	}
}

func assertBodyContains(t *testing.T, body []byte, text string) {
	t.Helper()
	if !bytes.Contains(body, []byte(text)) {
		t.Fatalf("body lacks %q", text)
	}
}

func assertBodyAbsent(t *testing.T, body []byte, text string) {
	t.Helper()
	if bytes.Contains(body, []byte(text)) {
		t.Fatalf("body unexpectedly contains %q", text)
	}
}

func TestPreparedAnthropicResets(t *testing.T) {
	t.Run("checkpoint", func(t *testing.T) {
		cfg := preparedStandardConfig()
		prepared := newPreparedResetFixture(t, true, cfg)
		control := newPreparedResetFixture(t, false, cfg)
		if _, window := prepared.submit(t, "prepared checkpoint prime", cfg); window <= 0 {
			t.Fatalf("primed cold submit did not encode the retained tool argument: delta %d", window)
		}
		if _, window := control.submit(t, "prepared checkpoint prime", cfg); window <= 0 {
			t.Fatalf("ordinary control prime did not encode the retained tool argument: delta %d", window)
		}
		primeSnapshot := prepared.handle.snapshot()
		if primeSnapshot.generation == 0 || primeSnapshot.prefix.RetainedChunks() == 0 || primeSnapshot.bypass {
			t.Fatalf("prime did not publish a reusable prefix: %+v", primeSnapshot)
		}
		for _, fx := range []*preparedHistoryFixture{prepared, control} {
			if _, err := fx.store.AppendCompactionWithUsage(preparedCheckpoint, fx.retainedUserID, 1234, nil, nil); err != nil {
				t.Fatal(err)
			}
		}
		first, firstWindow := prepared.submit(t, "prepared checkpoint follow one", cfg)
		firstSnapshot := prepared.handle.snapshot()
		if firstWindow <= 0 {
			t.Fatalf("first post-checkpoint submit did not encode the retained tool argument: delta %d", firstWindow)
		}
		if firstSnapshot.generation == primeSnapshot.generation || firstSnapshot.publication <= primeSnapshot.publication || firstSnapshot.bypass || firstSnapshot.prefix.RetainedChunks() == 0 {
			t.Fatalf("first post-checkpoint submit did not publish a new generation prefix: prime %+v first %+v", primeSnapshot, firstSnapshot)
		}
		second, secondWindow := prepared.submit(t, "prepared checkpoint follow two", cfg)
		secondSnapshot := prepared.handle.snapshot()
		if secondWindow != 0 {
			t.Fatalf("second post-checkpoint submit re-encoded the retained tool argument: delta %d", secondWindow)
		}
		if secondSnapshot.publication <= firstSnapshot.publication || secondSnapshot.prefix.RetainedChunks() <= firstSnapshot.prefix.RetainedChunks() {
			t.Fatalf("second post-checkpoint submit did not extend the prefix: first %+v second %+v", firstSnapshot, secondSnapshot)
		}
		firstControl, firstControlWindow := control.submit(t, "prepared checkpoint follow one", cfg)
		secondControl, secondControlWindow := control.submit(t, "prepared checkpoint follow two", cfg)
		if firstControlWindow <= 0 || secondControlWindow <= 0 {
			t.Fatalf("ordinary control post-checkpoint windows = %d, %d", firstControlWindow, secondControlWindow)
		}
		assertPreparedPairsEqual(t, prepared, control)
		for _, index := range []int{first, second, firstControl, secondControl} {
			body := prepared.transport.bodies[index]
			if index == firstControl || index == secondControl {
				body = control.transport.bodies[index]
			}
			assertBodyContains(t, body, preparedCheckpoint)
			assertBodyAbsent(t, body, preparedRemovedUser)
			assertBodyAbsent(t, body, preparedRemovedFinal)
		}
	})

	t.Run("context edit", func(t *testing.T) {
		cfg := preparedStandardConfig()
		prepared := newPreparedResetFixture(t, true, cfg)
		control := newPreparedResetFixture(t, false, cfg)
		prepared.submit(t, "prepared edit prime", cfg)
		control.submit(t, "prepared edit prime", cfg)
		primeSnapshot := prepared.handle.snapshot()
		edit := json.RawMessage(`{"content":"` + preparedEditedUser + `"}`)
		for _, fx := range []*preparedHistoryFixture{prepared, control} {
			if _, err := fx.store.AppendContextEdit(fx.retainedUserID, edit); err != nil {
				t.Fatal(err)
			}
		}
		first, firstWindow := prepared.submit(t, "prepared edit follow one", cfg)
		firstSnapshot := prepared.handle.snapshot()
		second, secondWindow := prepared.submit(t, "prepared edit follow two", cfg)
		secondSnapshot := prepared.handle.snapshot()
		_, controlFirstWindow := control.submit(t, "prepared edit follow one", cfg)
		_, controlSecondWindow := control.submit(t, "prepared edit follow two", cfg)
		if firstWindow <= 0 || secondWindow != 0 || controlFirstWindow <= 0 || controlSecondWindow <= 0 {
			t.Fatalf("edit windows prepared=%d,%d control=%d,%d", firstWindow, secondWindow, controlFirstWindow, controlSecondWindow)
		}
		if firstSnapshot.generation == primeSnapshot.generation || firstSnapshot.bypass || firstSnapshot.prefix.RetainedChunks() == 0 {
			t.Fatalf("edit did not publish a rebuilt generation: before %+v after %+v", primeSnapshot, firstSnapshot)
		}
		if secondSnapshot.publication <= firstSnapshot.publication {
			t.Fatalf("edit warm submit did not publish: first %+v second %+v", firstSnapshot, secondSnapshot)
		}
		assertPreparedPairsEqual(t, prepared, control)
		for _, index := range []int{first, second} {
			body := prepared.transport.bodies[index]
			assertBodyContains(t, body, preparedEditedUser)
			assertBodyAbsent(t, body, preparedRetainedUser)
		}
	})

	t.Run("changed model", func(t *testing.T) {
		cfg := preparedStandardConfig()
		prepared := newPreparedResetFixture(t, true, cfg)
		control := newPreparedResetFixture(t, false, cfg)
		prepared.submit(t, "prepared model prime", cfg)
		control.submit(t, "prepared model prime", cfg)
		primeSnapshot := prepared.handle.snapshot()
		changed := cfg
		changed.Model.ID = "claude-y"
		first, firstWindow := prepared.submit(t, "prepared model follow one", changed)
		firstSnapshot := prepared.handle.snapshot()
		second, secondWindow := prepared.submit(t, "prepared model follow two", changed)
		secondSnapshot := prepared.handle.snapshot()
		_, controlFirstWindow := control.submit(t, "prepared model follow one", changed)
		_, controlSecondWindow := control.submit(t, "prepared model follow two", changed)
		if firstWindow <= 0 || secondWindow != 0 || controlFirstWindow <= 0 || controlSecondWindow <= 0 {
			t.Fatalf("changed model windows prepared=%d,%d control=%d,%d", firstWindow, secondWindow, controlFirstWindow, controlSecondWindow)
		}
		if firstSnapshot.generation != primeSnapshot.generation || firstSnapshot.publication <= primeSnapshot.publication || firstSnapshot.bypass || firstSnapshot.prefix.RetainedChunks() == 0 {
			t.Fatalf("changed model did not rebuild policy on the same generation: prime %+v first %+v", primeSnapshot, firstSnapshot)
		}
		if secondSnapshot.publication <= firstSnapshot.publication {
			t.Fatalf("changed model warm submit did not publish: first %+v second %+v", firstSnapshot, secondSnapshot)
		}
		assertPreparedPairsEqual(t, prepared, control)
		for _, index := range []int{first, second} {
			assertBodyContains(t, prepared.transport.bodies[index], `"model":"claude-y"`)
		}
	})

	t.Run("managed effort mode", func(t *testing.T) {
		cfg := preparedManagedConfig()
		prepared := newPreparedResetFixture(t, true, cfg)
		control := newPreparedResetFixture(t, false, cfg)
		prepared.submit(t, "prepared managed prime", cfg)
		control.submit(t, "prepared managed prime", cfg)
		primeSnapshot := prepared.handle.snapshot()
		changed := cfg
		changed.Thinking = "high"
		first, firstWindow := prepared.submit(t, "prepared managed follow one", changed)
		firstSnapshot := prepared.handle.snapshot()
		second, secondWindow := prepared.submit(t, "prepared managed follow two", changed)
		secondSnapshot := prepared.handle.snapshot()
		_, controlFirstWindow := control.submit(t, "prepared managed follow one", changed)
		_, controlSecondWindow := control.submit(t, "prepared managed follow two", changed)
		if firstWindow <= 0 || secondWindow != 0 || controlFirstWindow <= 0 || controlSecondWindow <= 0 {
			t.Fatalf("managed mode windows prepared=%d,%d control=%d,%d", firstWindow, secondWindow, controlFirstWindow, controlSecondWindow)
		}
		if firstSnapshot.generation != primeSnapshot.generation || firstSnapshot.publication <= primeSnapshot.publication || firstSnapshot.bypass || firstSnapshot.prefix.RetainedChunks() == 0 {
			t.Fatalf("managed mode did not rebuild policy: prime %+v first %+v", primeSnapshot, firstSnapshot)
		}
		if secondSnapshot.publication <= firstSnapshot.publication {
			t.Fatalf("managed mode warm submit did not publish: first %+v second %+v", firstSnapshot, secondSnapshot)
		}
		assertPreparedPairsEqual(t, prepared, control)
		for _, index := range []int{first, second} {
			body := prepared.transport.bodies[index]
			assertBodyContains(t, body, `"block_binding"`)
			assertBodyContains(t, body, `"output_config":{"effort":"low"}`)
		}
	})

	t.Run("state-only append", func(t *testing.T) {
		cfg := preparedStandardConfig()
		prepared := newPreparedResetFixture(t, true, cfg)
		control := newPreparedResetFixture(t, false, cfg)
		prepared.submit(t, "prepared state prime", cfg)
		control.submit(t, "prepared state prime", cfg)
		before, err := prepared.store.Projection()
		if err != nil {
			t.Fatal(err)
		}
		beforeGen, beforeEntries, beforeFlat := before.Generation(), len(before.Entries), len(before.Flat)
		if _, err := prepared.store.AppendUsage("synthetic", "anthropic", cfg.Model.ID, session.Usage{Input: 1, Output: 1, TotalTokens: 2}, "state-only"); err != nil {
			t.Fatal(err)
		}
		after, err := prepared.store.Projection()
		if err != nil {
			t.Fatal(err)
		}
		if after.Generation() != beforeGen || len(after.Flat) != beforeFlat || len(after.Entries) != beforeEntries+1 {
			t.Fatalf("state-only append moved projection: gen %d->%d entries %d->%d flat %d->%d", beforeGen, after.Generation(), beforeEntries, len(after.Entries), beforeFlat, len(after.Flat))
		}
		_, firstWindow := prepared.submit(t, "prepared state follow one", cfg)
		firstSnapshot := prepared.handle.snapshot()
		if firstWindow != 0 {
			t.Fatalf("state-only append caused final preparation to re-encode the retained tool argument: delta %d", firstWindow)
		}
		if firstSnapshot.generation != beforeGen || firstSnapshot.flat != beforeFlat+1 || firstSnapshot.boundary != beforeFlat {
			t.Fatalf("state-only append advanced the wrong cursor: gen=%d flat=%d boundary=%d want gen=%d flat=%d boundary=%d", firstSnapshot.generation, firstSnapshot.flat, firstSnapshot.boundary, beforeGen, beforeFlat+1, beforeFlat)
		}
		_, secondWindow := prepared.submit(t, "prepared state follow two", cfg)
		_, controlFirstWindow := control.submit(t, "prepared state follow one", cfg)
		_, controlSecondWindow := control.submit(t, "prepared state follow two", cfg)
		if secondWindow != 0 || controlFirstWindow <= 0 || controlSecondWindow <= 0 {
			t.Fatalf("state follow-up windows prepared=%d,%d control=%d,%d", firstWindow, secondWindow, controlFirstWindow, controlSecondWindow)
		}
		if prepared.handle.snapshot().publication <= firstSnapshot.publication {
			t.Fatal("second state follow-up did not extend the reused prefix")
		}
		assertPreparedPairsEqual(t, prepared, control)
	})

	t.Run("state-only policy change", func(t *testing.T) {
		cfg := preparedManagedConfig()
		prepared := newPreparedResetFixture(t, true, cfg)
		control := newPreparedResetFixture(t, false, cfg)
		prepared.submit(t, "prepared thinking prime", cfg)
		control.submit(t, "prepared thinking prime", cfg)
		primeSnapshot := prepared.handle.snapshot()
		before, err := prepared.store.Projection()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := prepared.store.AppendThinkingLevelChange("high"); err != nil {
			t.Fatal(err)
		}
		after, err := prepared.store.Projection()
		if err != nil {
			t.Fatal(err)
		}
		if after.Generation() != before.Generation() || len(after.Flat) != len(before.Flat) || len(after.Entries) != len(before.Entries)+1 {
			t.Fatalf("state-only change moved projection: gen %d->%d entries %d->%d flat %d->%d", before.Generation(), after.Generation(), len(before.Entries), len(after.Entries), len(before.Flat), len(after.Flat))
		}
		changed := cfg
		changed.Thinking = "high"
		_, firstWindow := prepared.submit(t, "prepared thinking follow one", changed)
		firstSnapshot := prepared.handle.snapshot()
		_, secondWindow := prepared.submit(t, "prepared thinking follow two", changed)
		_, controlFirstWindow := control.submit(t, "prepared thinking follow one", changed)
		_, controlSecondWindow := control.submit(t, "prepared thinking follow two", changed)
		if firstWindow <= 0 || secondWindow != 0 || controlFirstWindow <= 0 || controlSecondWindow <= 0 {
			t.Fatalf("state policy windows prepared=%d,%d control=%d,%d", firstWindow, secondWindow, controlFirstWindow, controlSecondWindow)
		}
		if firstSnapshot.generation != primeSnapshot.generation || firstSnapshot.publication <= primeSnapshot.publication || firstSnapshot.bypass || firstSnapshot.prefix.RetainedChunks() == 0 {
			t.Fatalf("state policy change did not prepare cold on the same generation: prime %+v first %+v", primeSnapshot, firstSnapshot)
		}
		assertPreparedPairsEqual(t, prepared, control)
	})
}

type preparedTransportFunc func(*http.Request) (*http.Response, error)

func (f preparedTransportFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func preparedSSEOK() *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(preparedSubmitStream)),
	}
}

func TestPreparedAnthropicSiblingAndReopenResets(t *testing.T) {
	t.Run("same-length sibling branch", func(t *testing.T) {
		cfg := preparedStandardConfig()
		prepared := newPreparedHistoryFixture(t, true, cfg)
		control := newPreparedHistoryFixture(t, false, cfg)
		setup := func(fx *preparedHistoryFixture) string {
			fx.appendUser(t, preparedSiblingRoot)
			rootAssistantID := fx.appendAssistant(t, "PREPARED_SIBLING_ROOT_FINAL")
			fx.appendPreparedTurn(t, preparedSiblingMain, "call_prepared_sibling_main", "PREPARED_SIBLING_MAIN_RESULT", "PREPARED_SIBLING_MAIN_FINAL")
			return rootAssistantID
		}
		rootAssistantIDs := []string{setup(prepared), setup(control)}
		prepared.submit(t, "prepared sibling prime", cfg)
		control.submit(t, "prepared sibling prime", cfg)
		primeSnapshot := prepared.handle.snapshot()
		if primeSnapshot.entries == 0 || primeSnapshot.entries != primeSnapshot.flat || primeSnapshot.prefix.RetainedChunks() == 0 || primeSnapshot.bypass {
			t.Fatalf("sibling prime snapshot = %+v, want retained complete prefix", primeSnapshot)
		}
		for i, fx := range []*preparedHistoryFixture{prepared, control} {
			if err := fx.store.Branch(rootAssistantIDs[i]); err != nil {
				t.Fatal(err)
			}
			fx.appendPreparedTurn(t, preparedSiblingAlt, "call_prepared_sibling_alt", "PREPARED_SIBLING_ALT_RESULT", "PREPARED_SIBLING_ALT_FINAL")
			proj, err := fx.store.Projection()
			if err != nil {
				t.Fatal(err)
			}
			if len(proj.Entries) != 6 || len(proj.Flat) != 6 {
				t.Fatalf("sibling branch project size entries=%d flat=%d, want 6", len(proj.Entries), len(proj.Flat))
			}
			if proj.Generation() == primeSnapshot.generation {
				t.Fatalf("sibling branch did not advance generation: %d", proj.Generation())
			}
		}
		first, firstWindow := prepared.submit(t, "prepared sibling follow one", cfg)
		firstSnapshot := prepared.handle.snapshot()
		if firstSnapshot.entries != primeSnapshot.entries || firstSnapshot.flat != primeSnapshot.flat {
			t.Fatalf("sibling follow-up is not the same length as the primed prefix: prime %+v first %+v", primeSnapshot, firstSnapshot)
		}
		second, secondWindow := prepared.submit(t, "prepared sibling follow two", cfg)
		secondSnapshot := prepared.handle.snapshot()
		_, controlFirstWindow := control.submit(t, "prepared sibling follow one", cfg)
		_, controlSecondWindow := control.submit(t, "prepared sibling follow two", cfg)
		if firstWindow <= 0 || secondWindow != 0 || controlFirstWindow <= 0 || controlSecondWindow <= 0 {
			t.Fatalf("sibling windows prepared=%d,%d control=%d,%d", firstWindow, secondWindow, controlFirstWindow, controlSecondWindow)
		}
		if firstSnapshot.generation == primeSnapshot.generation || firstSnapshot.publication <= primeSnapshot.publication || firstSnapshot.bypass || firstSnapshot.prefix.RetainedChunks() == 0 {
			t.Fatalf("sibling branch reused the primed prefix: prime %+v first %+v", primeSnapshot, firstSnapshot)
		}
		if secondSnapshot.publication <= firstSnapshot.publication {
			t.Fatalf("sibling warm submit did not extend prefix: first %+v second %+v", firstSnapshot, secondSnapshot)
		}
		assertPreparedPairsEqual(t, prepared, control)
		for _, index := range []int{first, second} {
			body := prepared.transport.bodies[index]
			assertBodyContains(t, body, preparedSiblingAlt)
			assertBodyAbsent(t, body, preparedSiblingMain)
		}
	})

	t.Run("reopened store", func(t *testing.T) {
		cfg := preparedStandardConfig()
		prepared := newPreparedResetFixture(t, true, cfg)
		control := newPreparedResetFixture(t, false, cfg)
		prepared.submit(t, "prepared reopen prime", cfg)
		control.submit(t, "prepared reopen prime", cfg)
		oldHandle := prepared.handle
		oldSnap := oldHandle.snapshot()
		openPair := func(fx *preparedHistoryFixture) *preparedHistoryFixture {
			reopened, err := session.OpenFile(fx.store.File(), fx.store.Cwd(), false)
			if err != nil {
				t.Fatal(err)
			}
			opened := &preparedHistoryFixture{
				store: reopened, reg: tools.NewRegistry(reopened.Cwd()), client: fx.client,
				transport: fx.transport, counter: fx.counter, handle: fx.handle, cfg: cfg,
			}
			opened.appendPreparedTurn(t, preparedRetainedUser+" reopened", "call_reopened", preparedRetainedResult, preparedRetainedFinal)
			fx.counter.calls = 0
			return opened
		}
		preparedOpen := openPair(prepared)
		controlOpen := openPair(control)
		controlOpen.handle = nil
		preparedOpen.handle = oldHandle
		oldIndex, oldWindow := preparedOpen.submit(t, "prepared reopen old handle", cfg)
		if oldWindow <= 0 {
			t.Fatalf("old handle on a reopened store did not take the ordinary path: delta %d", oldWindow)
		}
		afterOld := oldHandle.snapshot()
		if afterOld.publication != oldSnap.publication || afterOld.generation != oldSnap.generation ||
			afterOld.entries != oldSnap.entries || afterOld.flat != oldSnap.flat ||
			afterOld.boundary != oldSnap.boundary || afterOld.bypass != oldSnap.bypass ||
			afterOld.prefix.RetainedChunks() != oldSnap.prefix.RetainedChunks() || afterOld.prefix.RetainedBytes() != oldSnap.prefix.RetainedBytes() {
			t.Fatalf("old handle changed while bound to another store: before %+v after %+v", oldSnap, afterOld)
		}
		_, controlOldWindow := controlOpen.submit(t, "prepared reopen old handle", cfg)
		if controlOldWindow <= 0 {
			t.Fatalf("reopened ordinary control old-handle step did not encode the retained tool argument: delta %d", controlOldWindow)
		}
		preparedOpen.handle = NewAnthropicPreparedHandle(preparedOpen.store)
		newIndex, newWindow := preparedOpen.submit(t, "prepared reopen new handle", cfg)
		newSnapshot := preparedOpen.handle.snapshot()
		if newWindow <= 0 {
			t.Fatalf("fresh handle on reopened store did not cold-prepare the retained tool argument: delta %d", newWindow)
		}
		if newSnapshot.generation == 0 || newSnapshot.publication == 0 || newSnapshot.bypass || newSnapshot.prefix.RetainedChunks() == 0 {
			t.Fatalf("fresh reopened handle did not publish: %+v", newSnapshot)
		}
		_, controlNewWindow := controlOpen.submit(t, "prepared reopen new handle", cfg)
		warmIndex, warmWindow := preparedOpen.submit(t, "prepared reopen warm handle", cfg)
		warmSnapshot := preparedOpen.handle.snapshot()
		_, controlWarmWindow := controlOpen.submit(t, "prepared reopen warm handle", cfg)
		if controlNewWindow <= 0 || warmWindow != 0 || controlWarmWindow <= 0 {
			t.Fatalf("reopened windows new=%d warm=%d control=%d,%d", newWindow, warmWindow, controlNewWindow, controlWarmWindow)
		}
		if warmSnapshot.publication <= newSnapshot.publication || warmSnapshot.prefix.RetainedChunks() <= newSnapshot.prefix.RetainedChunks() {
			t.Fatalf("reopened warm submit did not reuse and extend the prefix: new %+v warm %+v", newSnapshot, warmSnapshot)
		}
		assertPreparedPairsEqual(t, prepared, control)
		for _, index := range []int{oldIndex, newIndex, warmIndex} {
			body := prepared.transport.bodies[index]
			assertBodyContains(t, body, preparedRetainedUser+" reopened")
		}
	})
}

func TestPreparedAnthropicGuards(t *testing.T) {
	t.Run("missing result and held system update", func(t *testing.T) {
		cfg := preparedStandardConfig()
		prepared := newPreparedHistoryFixture(t, true, cfg)
		control := newPreparedHistoryFixture(t, false, cfg)
		setup := func(fx *preparedHistoryFixture) {
			fx.appendUser(t, "PREPARED_MISSING_USER: request a missing result.")
			providerID, api, model, _ := fx.assistantMetadata()
			fx.appendRaw(t, session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
				Role: "assistant", API: api, Provider: providerID, Model: model,
				Content: []session.ContentBlock{{Type: "toolCall", Call: &session.ToolCall{
					Type: "toolCall", ID: "call_missing_guard", Name: "read", Arguments: map[string]any{"path": "missing.txt"},
				}}},
				StopReason: "toolUse", Timestamp: 2,
			}})
			fx.appendRaw(t, session.AgentMessage{Role: "system", System: &session.SystemMessage{Role: "system", Content: "PREPARED_HELD_SYSTEM_UPDATE", Timestamp: 3}})
			fx.appendAssistant(t, "PREPARED_MISSING_FINAL: finish after the held system update.")
		}
		setup(prepared)
		setup(control)
		prepared.submit(t, "prepared missing follow", cfg)
		control.submit(t, "prepared missing follow", cfg)
		assertPreparedPairsEqual(t, prepared, control)
		body := prepared.transport.bodies[0]
		assertBodyContains(t, body, "No result provided")
		assertBodyContains(t, body, "PREPARED_HELD_SYSTEM_UPDATE")
		snapshot := prepared.handle.snapshot()
		if snapshot.bypass || snapshot.prefix.RetainedChunks() == 0 {
			t.Fatalf("missing-result fixture did not prepare and retain a prefix: %+v", snapshot)
		}
	})

	t.Run("image from failed tool result", func(t *testing.T) {
		cfg := preparedStandardConfig()
		cfg.Model.InputImage = true
		prepared := newPreparedResetFixture(t, true, cfg)
		control := newPreparedResetFixture(t, false, cfg)
		prepared.submit(t, "prepared image prime", cfg)
		control.submit(t, "prepared image prime", cfg)
		primeSnapshot := prepared.handle.snapshot()
		if primeSnapshot.bypass || primeSnapshot.prefix.RetainedChunks() == 0 {
			t.Fatalf("image fixture prime did not retain a prefix: %+v", primeSnapshot)
		}
		appendFailedImageBatch := func(fx *preparedHistoryFixture) {
			providerID, api, model, _ := fx.assistantMetadata()
			fx.appendRaw(t, session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
				Role: "assistant", API: api, Provider: providerID, Model: model,
				Content: []session.ContentBlock{
					{Type: "toolCall", Call: &session.ToolCall{Type: "toolCall", ID: "a", Name: "read", Arguments: map[string]any{"path": "a.txt"}}},
					{Type: "toolCall", Call: &session.ToolCall{Type: "toolCall", ID: "b", Name: "read", Arguments: map[string]any{"path": "b.txt"}}},
				},
				StopReason: "toolUse", Timestamp: 5,
			}})
			fx.appendRaw(t, session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
				Role: "toolResult", ToolCallID: "a", ToolName: "read", IsError: true,
				Content: []session.UserContentBlock{
					{Type: "text", Text: &session.TextContent{Type: "text", Text: "error"}},
					{Type: "image", Image: &session.ImageContent{Type: "image", Data: "c3ludGhldGlj", MimeType: "image/png"}},
				},
				Timestamp: 6,
			}})
			fx.appendRaw(t, session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
				Role: "toolResult", ToolCallID: "b", ToolName: "read",
				Content:   []session.UserContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: "ok"}}},
				Timestamp: 7,
			}})
		}
		appendFailedImageBatch(prepared)
		appendFailedImageBatch(control)
		imageIndex, imageWindow := prepared.submit(t, "prepared image follow", cfg)
		imageSnapshot := prepared.handle.snapshot()
		_, controlImageWindow := control.submit(t, "prepared image follow", cfg)
		if imageWindow <= 0 || controlImageWindow <= 0 {
			t.Fatalf("image windows prepared=%d control=%d, want ordinary fallback", imageWindow, controlImageWindow)
		}
		if !imageSnapshot.bypass || imageSnapshot.prefix.RetainedChunks() != 0 || imageSnapshot.prefix.RetainedBytes() != 0 || imageSnapshot.publication <= primeSnapshot.publication {
			t.Fatalf("image did not retire the prefix and bypass reuse: prime %+v image %+v", primeSnapshot, imageSnapshot)
		}
		afterIndex, afterWindow := prepared.submit(t, "prepared image after bypass", cfg)
		afterSnapshot := prepared.handle.snapshot()
		_, controlAfterWindow := control.submit(t, "prepared image after bypass", cfg)
		if afterWindow <= 0 || controlAfterWindow <= 0 {
			t.Fatalf("post-bypass windows prepared=%d control=%d, want ordinary path", afterWindow, controlAfterWindow)
		}
		if afterSnapshot.publication != imageSnapshot.publication || afterSnapshot.bypass != true || afterSnapshot.prefix.RetainedChunks() != 0 {
			t.Fatalf("post-bypass generation published cache state: image %+v after %+v", imageSnapshot, afterSnapshot)
		}
		assertPreparedPairsEqual(t, prepared, control)
		for _, index := range []int{imageIndex, afterIndex} {
			body := prepared.transport.bodies[index]
			assertBodyContains(t, body, "Image from failed tool a (read)")
			assertBodyContains(t, body, `"media_type":"image/png"`)
		}
	})

	t.Run("retained byte cap saturation", func(t *testing.T) {
		cfg := preparedStandardConfig()
		prepared := newPreparedResetFixture(t, true, cfg)
		control := newPreparedResetFixture(t, false, cfg)
		prepared.submit(t, "prepared cap prime", cfg)
		control.submit(t, "prepared cap prime", cfg)
		primeSnapshot := prepared.handle.snapshot()
		if primeSnapshot.bypass || primeSnapshot.prefix.RetainedBytes() == 0 {
			t.Fatalf("cap fixture prime did not retain encoded bytes: %+v", primeSnapshot)
		}
		huge := strings.Repeat("C", 1<<20)
		for _, fx := range []*preparedHistoryFixture{prepared, control} {
			fx.appendUser(t, huge)
			fx.appendAssistant(t, "PREPARED_HUGE_FINAL: seal the retained byte cap crossing turn.")
		}
		crossingIndex, _ := prepared.submit(t, "prepared cap crossing prompt", cfg)
		crossingSnapshot := prepared.handle.snapshot()
		_, controlCrossingWindow := control.submit(t, "prepared cap crossing prompt", cfg)
		if !crossingSnapshot.bypass || crossingSnapshot.prefix.RetainedChunks() != 0 || crossingSnapshot.prefix.RetainedBytes() != 0 || crossingSnapshot.publication <= primeSnapshot.publication {
			t.Fatalf("byte cap crossing did not drop retention: prime %+v crossing %+v", primeSnapshot, crossingSnapshot)
		}
		if controlCrossingWindow <= 0 {
			t.Fatalf("ordinary control cap crossing did not encode retained tool arguments: delta %d", controlCrossingWindow)
		}
		nextIndex, nextWindow := prepared.submit(t, "prepared cap next ordinary prompt", cfg)
		nextSnapshot := prepared.handle.snapshot()
		_, controlNextWindow := control.submit(t, "prepared cap next ordinary prompt", cfg)
		if nextWindow <= 0 || controlNextWindow <= 0 {
			t.Fatalf("post-cap windows prepared=%d control=%d, want ordinary path", nextWindow, controlNextWindow)
		}
		if nextSnapshot.publication != crossingSnapshot.publication || nextSnapshot.bypass != true || nextSnapshot.prefix.RetainedChunks() != 0 || nextSnapshot.prefix.RetainedBytes() != 0 {
			t.Fatalf("post-cap send retained or published prefix: crossing %+v next %+v", crossingSnapshot, nextSnapshot)
		}
		assertPreparedPairsEqual(t, prepared, control)
		assertBodyContains(t, prepared.transport.bodies[crossingIndex], "PREPARED_HUGE_FINAL")
		assertBodyContains(t, prepared.transport.bodies[nextIndex], "prepared cap next ordinary prompt")
	})
}

func TestPreparedAnthropicStalePreparation(t *testing.T) {
	cfg := preparedStandardConfig()
	fx := newPreparedResetFixture(t, true, cfg)
	fx.submit(t, "prepared stale prime", cfg)
	primeSnapshot := fx.handle.snapshot()
	fx.appendUser(t, "PREPARED_STALE_OLD_USER: frozen before the newer generation.")
	oldProj, err := fx.store.Projection()
	if err != nil {
		t.Fatal(err)
	}
	oldLoop := New(fx.store, fx.reg, fx.client, nil)
	oldLoop.SetAnthropicPrepared(fx.handle)
	oldPlan, err := oldLoop.buildRunRequest(oldProj, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if oldPlan.prepared == nil {
		t.Fatal("stale fixture did not capture a prepared request")
	}
	ordinaryReq, err := oldLoop.buildRequest(session.ConvertToLLM(oldProj.Flat), oldProj, cfg)
	if err != nil {
		t.Fatal(err)
	}
	var expectedOld []byte
	ordinaryClient := provider.NewClient("", "synthetic-prepared-key", 0, 0)
	ordinaryClient.HTTP.Transport = preparedTransportFunc(func(r *http.Request) (*http.Response, error) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		if err := r.Body.Close(); err != nil {
			return nil, err
		}
		expectedOld = raw
		return preparedSSEOK(), nil
	})
	if _, err := ordinaryClient.Send(context.Background(), ordinaryReq, nil); err != nil {
		t.Fatal(err)
	}
	edit := json.RawMessage(`{"content":"PREPARED_STALE_EDITED_USER: newer generation history."}`)
	if _, err := fx.store.AppendContextEdit(fx.retainedUserID, edit); err != nil {
		t.Fatal(err)
	}
	newerIndex, newerWindow := fx.submit(t, "prepared stale newer prompt", cfg)
	newerSnapshot := fx.handle.snapshot()
	if newerWindow <= 0 || newerSnapshot.generation == primeSnapshot.generation || newerSnapshot.publication <= primeSnapshot.publication || newerSnapshot.bypass || newerSnapshot.prefix.RetainedChunks() == 0 {
		t.Fatalf("newer generation did not publish a rebuilt prefix: prime %+v newer %+v window %d", primeSnapshot, newerSnapshot, newerWindow)
	}
	assertBodyContains(t, fx.transport.bodies[newerIndex], "PREPARED_STALE_EDITED_USER")
	oldIndex := len(fx.transport.bodies)
	response, err := oldPlan.send(context.Background(), oldLoop, nil)
	if err != nil || response == nil || response.Text != preparedSubmitAnswer {
		t.Fatalf("finishing stale plan: response=%+v err=%v", response, err)
	}
	if len(fx.transport.bodies) != oldIndex+1 {
		t.Fatal("finishing stale plan did not send one POST")
	}
	oldBody := fx.transport.bodies[oldIndex]
	if !bytes.Equal(oldBody, expectedOld) {
		t.Fatalf("stale prepared body differs from its own ordinary snapshot (%d bytes, want %d)", len(oldBody), len(expectedOld))
	}
	assertBodyContains(t, oldBody, "PREPARED_STALE_OLD_USER")
	assertBodyAbsent(t, oldBody, "PREPARED_STALE_EDITED_USER")
	afterOld := fx.handle.snapshot()
	if afterOld.publication != newerSnapshot.publication || afterOld.generation != newerSnapshot.generation ||
		afterOld.entries != newerSnapshot.entries || afterOld.flat != newerSnapshot.flat ||
		afterOld.boundary != newerSnapshot.boundary || afterOld.bypass != newerSnapshot.bypass ||
		afterOld.prefix.RetainedChunks() != newerSnapshot.prefix.RetainedChunks() {
		t.Fatalf("stale preparation overwrote the newer handle state: newer %+v after %+v", newerSnapshot, afterOld)
	}
	nextIndex, nextWindow := fx.submit(t, "prepared stale next warm prompt", cfg)
	nextSnapshot := fx.handle.snapshot()
	if nextWindow != 0 {
		t.Fatalf("fresh submit after stale finish re-encoded the retained tool argument: delta %d", nextWindow)
	}
	if nextSnapshot.generation != newerSnapshot.generation || nextSnapshot.publication <= newerSnapshot.publication || nextSnapshot.bypass {
		t.Fatalf("fresh submit did not reuse the newer generation prefix: newer %+v next %+v", newerSnapshot, nextSnapshot)
	}
	assertBodyContains(t, fx.transport.bodies[nextIndex], "PREPARED_STALE_EDITED_USER")
}

const preparedTruncatedStream = "event: message_start\n" +
	"data: {\"message\":{\"id\":\"synthetic-truncated\",\"model\":\"claude-x\",\"usage\":{\"input_tokens\":777,\"output_tokens\":0}}}\n\n" +
	"event: content_block_start\n" +
	"data: {\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
	"event: content_block_delta\n" +
	"data: {\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"PREPARED_TRUNCATED_VISIBLE\"}}\n\n" +
	"event: content_block_stop\n" +
	"data: {\"index\":0}\n\n" +
	"event: content_block_start\n" +
	"data: {\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"call_truncated\",\"name\":\"write\",\"input\":{}}}\n\n" +
	"event: content_block_delta\n" +
	"data: {\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"path\\\":\\\"must-not-exist\\\",\\\"content\\\":\\\"wrong\\\"}\"}}\n\n" +
	"event: content_block_stop\n" +
	"data: {\"index\":1}\n\n" +
	"event: message_delta\n" +
	"data: {\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":9}}\n\n" +
	// The existing retry classifier retries the stream-interruption wrapper as
	// transient. A non-retryable account-limit error keeps both positive retry
	// budgets unable to send a second POST while the stream still ends at EOF
	// before message_stop with visible text, known usage, and a tool call.
	"event: quota exceeded\n" +
	"data: {\"type\":\"quota exceeded\"}\n"

type preparedUsageRecord struct {
	kind  string
	usage session.Usage
}

type preparedTruncatedRun struct {
	err            error
	bodies         [][]byte
	urls           []string
	failure        *session.AssistantMessage
	usageRecords   []preparedUsageRecord
	primeSnapshot  anthropicPreparedSnapshot
	failureEncodes int
}

func TestPreparedAnthropicTruncatedStream(t *testing.T) {
	run := func(withHandle bool) preparedTruncatedRun {
		cfg := preparedStandardConfig()
		cfg.RetryAttempts = 1
		cfg.RetryBaseDelayMs = 0
		cfg.RetryMaxAgentDelayMs = 0
		fx := newPreparedResetFixture(t, withHandle, cfg)
		fx.client.MaxRetry = 1
		calls := 0
		result := preparedTruncatedRun{}
		var bodies [][]byte
		var urls []string
		fx.client.HTTP.Transport = preparedTransportFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			if err := r.Body.Close(); err != nil {
				return nil, err
			}
			bodies = append(bodies, raw)
			urls = append(urls, r.URL.String())
			if calls == 1 {
				return preparedSSEOK(), nil
			}
			result.failureEncodes = fx.counter.calls
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(preparedTruncatedStream)),
			}, nil
		})
		loop := New(fx.store, fx.reg, fx.client, nil)
		if fx.handle != nil {
			loop.SetAnthropicPrepared(fx.handle)
		}
		if err := loop.Submit(context.Background(), "prepared truncated prime prompt", cfg); err != nil {
			t.Fatalf("prime submit: %v", err)
		}
		if fx.handle != nil {
			result.primeSnapshot = fx.handle.snapshot()
		}
		fx.counter.calls = 0
		result.err = loop.Submit(context.Background(), "prepared truncated failure prompt", cfg)
		result.bodies, result.urls = bodies, urls
		reopened, err := session.OpenFile(fx.store.File(), fx.store.Cwd(), false)
		if err != nil {
			t.Fatal(err)
		}
		path, err := reopened.ActivePath()
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range path {
			if entry.Usage != nil {
				result.usageRecords = append(result.usageRecords, preparedUsageRecord{
					kind: entry.Usage.Kind2, usage: entry.Usage.Usage,
				})
			}
			if entry.Message != nil && entry.Message.Message.Assistant != nil {
				a := entry.Message.Message.Assistant
				if a.StopReason == "error" || a.StopReason == "aborted" || a.ErrorMessage != nil {
					copy := *a
					result.failure = &copy
				}
			}
		}
		if _, err := os.Stat(filepath.Join(reopened.Cwd(), "must-not-exist")); !os.IsNotExist(err) {
			t.Fatalf("partial tool call created must-not-exist: %v", err)
		}
		return result
	}
	prepared := run(true)
	control := run(false)
	for _, result := range []preparedTruncatedRun{prepared, control} {
		var interrupted *provider.StreamInterrupt
		if !errors.As(result.err, &interrupted) {
			t.Fatalf("stream error = %T %v, want StreamInterrupt", result.err, result.err)
		}
		if len(result.bodies) != 2 {
			t.Fatalf("POST count incl. prime = %d, want 2 (one prime + one truncated)", len(result.bodies))
		}
		for _, url := range result.urls {
			if url != "https://api.anthropic.com/v1/messages" {
				t.Fatalf("truncated stream request URL = %q", url)
			}
		}
		if len(result.usageRecords) != 1 || result.usageRecords[0].usage.Input != 777 || result.usageRecords[0].usage.Output != 9 {
			t.Fatalf("durable stream usage = %+v, want one record with input 777 output 9", result.usageRecords)
		}
		if result.failure == nil {
			t.Fatal("missing durable failure assistant")
		}
		if result.failure.StopReason != "error" || result.failure.ErrorMessage == nil || len(result.failure.Content) != 1 || result.failure.Content[0].Text == nil || result.failure.Content[0].Text.Text != "PREPARED_TRUNCATED_VISIBLE" {
			t.Fatalf("failure assistant = %+v", result.failure)
		}
		for _, block := range result.failure.Content {
			if block.Call != nil {
				t.Fatal("failure assistant kept an incomplete tool call")
			}
		}
		if result.usageRecords[0].kind != "stream-interrupt" {
			t.Fatalf("usage kind = %q", result.usageRecords[0].kind)
		}
	}
	if prepared.primeSnapshot.bypass || prepared.primeSnapshot.prefix.RetainedChunks() == 0 {
		t.Fatalf("truncated fixture prime did not retain a prefix: %+v", prepared.primeSnapshot)
	}
	if prepared.failureEncodes != 0 || control.failureEncodes <= 0 {
		t.Fatalf("retained argument encodes before truncated stream: prepared %d, ordinary %d; want zero and positive", prepared.failureEncodes, control.failureEncodes)
	}
	if !bytes.Equal(prepared.bodies[0], control.bodies[0]) || !bytes.Equal(prepared.bodies[1], control.bodies[1]) {
		t.Fatal("prepared truncated stream request bodies differ from ordinary")
	}
	if *prepared.failure.ErrorMessage != *control.failure.ErrorMessage {
		t.Fatalf("durable error = %q, ordinary = %q", *prepared.failure.ErrorMessage, *control.failure.ErrorMessage)
	}
	if !reflect.DeepEqual(prepared.usageRecords[0].usage, control.usageRecords[0].usage) {
		t.Fatalf("durable usage = %+v, ordinary = %+v", prepared.usageRecords[0].usage, control.usageRecords[0].usage)
	}
}

const (
	preparedAdmissionPrimePrompt = "PREPARED_ADMISSION_PRIME: return the primed answer."
	preparedAdmissionRefuse      = "PREPARED_ADMISSION_REFUSE: this prompt must not be appended."
	preparedAdmissionValid       = "PREPARED_ADMISSION_VALID: append a warm prompt and dynamic system update."
	preparedAdmissionSystemOld   = "PREPARED_ADMISSION_SYSTEM_OLD: initial dynamic system marker."
	preparedAdmissionSystemNew   = "PREPARED_ADMISSION_SYSTEM_NEW: updated dynamic system marker."
)

func newPreparedAdmissionLoop(fx *preparedSubmitFixture) *Loop {
	loop := New(fx.store, fx.reg, fx.client, nil)
	if fx.handle != nil {
		loop.SetAnthropicPrepared(fx.handle)
	}
	return loop
}

func primePreparedAdmission(t *testing.T, fx *preparedSubmitFixture, cfg Config) {
	t.Helper()
	loop := newPreparedAdmissionLoop(fx)
	if err := loop.Submit(context.Background(), preparedAdmissionPrimePrompt, cfg); err != nil {
		t.Fatalf("prime submit: %v", err)
	}
	if len(fx.transport.bodies) != 1 {
		t.Fatalf("prime POST count = %d, want 1", len(fx.transport.bodies))
	}
	if fx.handle != nil {
		snap := fx.handle.snapshot()
		if snap.generation == 0 || snap.bypass || snap.prefix.RetainedChunks() == 0 {
			t.Fatalf("prime did not retain a warm prefix: %+v", snap)
		}
	}
}

func runPreparedAdmissionRefusal(t *testing.T, wantError string, appendInvalid func(*preparedSubmitFixture)) {
	t.Helper()
	prepared := newPreparedSubmitFixture(t, true)
	control := newPreparedSubmitFixture(t, false)
	primePreparedAdmission(t, prepared, prepared.cfg)
	primePreparedAdmission(t, control, control.cfg)
	appendInvalid(prepared)
	appendInvalid(control)

	preparedEntries := len(prepared.store.Entries())
	controlEntries := len(control.store.Entries())
	ctx := context.Background()
	attempts := []struct {
		name string
		call func(*Loop, Config) error
	}{
		{"SubmitContent", func(loop *Loop, cfg Config) error {
			return loop.Submit(ctx, preparedAdmissionRefuse, cfg)
		}},
		{"SubmitWithProvenance", func(loop *Loop, cfg Config) error {
			return loop.SubmitWithProvenance(ctx, preparedAdmissionRefuse, "admission-invocation", "admission-source", cfg)
		}},
		{"Bump", func(loop *Loop, cfg Config) error {
			return loop.Bump(ctx, cfg)
		}},
	}
	for _, attempt := range attempts {
		warmErr := attempt.call(newPreparedAdmissionLoop(prepared), prepared.cfg)
		ordinaryErr := attempt.call(newPreparedAdmissionLoop(control), control.cfg)
		if warmErr == nil || ordinaryErr == nil || warmErr.Error() != wantError || ordinaryErr.Error() != wantError {
			t.Fatalf("%s: warm error = %v, ordinary error = %v; both want %q", attempt.name, warmErr, ordinaryErr, wantError)
		}
		if len(prepared.store.Entries()) != preparedEntries || len(control.store.Entries()) != controlEntries {
			t.Fatalf("%s: refused admission changed entries: warm %d->%d ordinary %d->%d",
				attempt.name, preparedEntries, len(prepared.store.Entries()), controlEntries, len(control.store.Entries()))
		}
		if len(prepared.transport.bodies) != 1 || len(control.transport.bodies) != 1 {
			t.Fatalf("%s: refused admission sent a POST: warm %d ordinary %d",
				attempt.name, len(prepared.transport.bodies), len(control.transport.bodies))
		}
	}
}

func TestPreparedAnthropicAdmission(t *testing.T) {
	t.Run("deferred handle", func(t *testing.T) {
		runPreparedAdmissionRefusal(t, "session contains deferred/background runtime state: refuse continuation", func(fx *preparedSubmitFixture) {
			// A normal stop reason passes flat-message validation. Only the
			// entry check can see the deferred handle in the stored record.
			var message session.AgentMessage
			if err := json.Unmarshal([]byte(`{"role":"assistant","content":[{"type":"text","text":"partial"}],"stopReason":"stop","deferred":{"handle":"synthetic"}}`), &message); err != nil {
				t.Fatal(err)
			}
			if _, err := fx.store.AppendMessage(message); err != nil {
				t.Fatal(err)
			}
		})
	})
	t.Run("unsupported entry", func(t *testing.T) {
		runPreparedAdmissionRefusal(t, `unsupported context role "admission_unknown_role": refuse lossy continuation`, func(fx *preparedSubmitFixture) {
			_, err := fx.store.AppendMessage(session.AgentMessage{
				Role: "admission_unknown_role",
				Raw:  json.RawMessage(`{"role":"admission_unknown_role","content":"unsupported"}`),
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	})
	t.Run("empty historical call ID", func(t *testing.T) {
		runPreparedAdmissionRefusal(t, "tool result is missing its call ID", func(fx *preparedSubmitFixture) {
			_, err := fx.store.AppendMessage(session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
				Role: "toolResult", ToolName: "read",
				Content:   []session.UserContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: "PREPARED_ADMISSION_EMPTY_CALL_ID"}}},
				Timestamp: 10,
			}})
			if err != nil {
				t.Fatal(err)
			}
		})
	})
	t.Run("warm valid append dynamic system", func(t *testing.T) {
		prepared := newPreparedSubmitFixture(t, true)
		control := newPreparedSubmitFixture(t, false)
		prepared.cfg.Model.ContextWindow = 100000
		control.cfg.Model.ContextWindow = 100000

		systemBody := preparedAdmissionSystemOld
		tools := prepared.cfg.Tools
		dynamic := func() (string, []config.PromptSection, []provider.ToolDef) {
			return systemBody, nil, tools
		}
		primeCfg := prepared.cfg
		primeCfg.DynamicConfig = dynamic
		preparedPrimeCfg := primeCfg
		controlPrimeCfg := primeCfg
		primePreparedAdmission(t, prepared, preparedPrimeCfg)
		primePreparedAdmission(t, control, controlPrimeCfg)
		if prepared.handle != nil {
			// Save the primed snapshot before resetting counters below.
			if !bytes.Contains(prepared.transport.bodies[0], []byte(preparedAdmissionSystemOld)) ||
				bytes.Contains(prepared.transport.bodies[0], []byte(preparedAdmissionSystemNew)) {
				t.Fatalf("prime body did not contain the initial dynamic system marker: %s", prepared.transport.bodies[0])
			}
		}
		if !reflect.DeepEqual(prepared.transport.bodies[0], control.transport.bodies[0]) {
			t.Fatal("prime bodies differ between prepared and ordinary")
		}
		primeSnapshot := prepared.handle.snapshot()

		type secondWindow struct {
			hookCalls      int
			finalCalls     int
			atAppend       anthropicPreparedSnapshot
			after          anthropicPreparedSnapshot
			bodyIndex      int
			hookWasCalled  bool
			postBodyBefore int
		}
		runSecond := func(fx *preparedSubmitFixture, prompt string) secondWindow {
			if fx.counter == nil {
				t.Fatal("fixture missing argument counter")
			}
			systemBody = preparedAdmissionSystemOld
			cfg := primeCfg
			result := secondWindow{postBodyBefore: len(fx.transport.bodies)}
			cfg.AfterUserAppend = func(saved bool) error {
				if !saved {
					return errors.New("admission user append was not saved")
				}
				result.hookWasCalled = true
				result.hookCalls = fx.counter.calls
				if fx.handle != nil {
					result.atAppend = fx.handle.snapshot()
				}
				systemBody = preparedAdmissionSystemNew
				return nil
			}
			fx.counter.calls = 0
			loop := newPreparedAdmissionLoop(fx)
			if err := loop.Submit(context.Background(), prompt, cfg); err != nil {
				t.Fatalf("warm valid submit: %v", err)
			}
			result.bodyIndex = len(fx.transport.bodies) - 1
			result.finalCalls = fx.transport.callsAtRequest[result.bodyIndex]
			if fx.handle != nil {
				result.after = fx.handle.snapshot()
			}
			if !result.hookWasCalled {
				t.Fatal("warm valid submit did not call AfterUserAppend")
			}
			if len(fx.transport.bodies) != result.postBodyBefore+1 {
				t.Fatalf("warm valid submit POST count = %d, want %d", len(fx.transport.bodies), result.postBodyBefore+1)
			}
			return result
		}

		warm := runSecond(prepared, preparedAdmissionValid)
		ordinary := runSecond(control, preparedAdmissionValid)
		if ordinary.finalCalls <= 0 || ordinary.hookCalls <= 0 {
			t.Fatalf("ordinary valid append re-encoding window = hook %d final %d, want positive", ordinary.hookCalls, ordinary.finalCalls)
		}
		if warm.finalCalls != 0 {
			t.Fatalf("prepared warm valid append encoded the retained tool argument %d times", warm.finalCalls)
		}
		if warm.atAppend.publication != primeSnapshot.publication ||
			warm.atAppend.boundary != primeSnapshot.boundary ||
			warm.atAppend.prefix.RetainedChunks() != primeSnapshot.prefix.RetainedChunks() ||
			warm.atAppend.prefix.RetainedBytes() != primeSnapshot.prefix.RetainedBytes() {
			t.Fatalf("admission published new prefix state before send: prime %+v at append %+v", primeSnapshot, warm.atAppend)
		}
		if warm.after.publication <= primeSnapshot.publication ||
			warm.after.prefix.RetainedChunks() <= primeSnapshot.prefix.RetainedChunks() {
			t.Fatalf("valid warm append did not publish its completed prefix: prime %+v after %+v", primeSnapshot, warm.after)
		}
		for i := range prepared.transport.bodies {
			if !bytes.Equal(prepared.transport.bodies[i], control.transport.bodies[i]) {
				t.Fatalf("admission POST %d body differs: prepared %d bytes, ordinary %d bytes", i+1, len(prepared.transport.bodies[i]), len(control.transport.bodies[i]))
			}
		}
		secondBody := prepared.transport.bodies[1]
		if !bytes.Contains(secondBody, []byte(preparedAdmissionSystemNew)) {
			t.Fatalf("valid warm body lacks the updated dynamic system marker: %s", secondBody)
		}
		if bytes.Contains(secondBody, []byte(preparedAdmissionSystemOld)) {
			t.Fatalf("valid warm body retained the stale dynamic system marker: %s", secondBody)
		}
		preparedSettlement := durablePreparedSettlement(t, prepared.store)
		controlSettlement := durablePreparedSettlement(t, control.store)
		if !reflect.DeepEqual(preparedSettlement, controlSettlement) {
			t.Fatalf("admission durable settlement differs:\nprepared=%v\ncontrol=%v", preparedSettlement, controlSettlement)
		}
	})
}
