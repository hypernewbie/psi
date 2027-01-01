//go:build localperf

package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/event"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/testutil/perfhttp"
	"github.com/hypernewbie/psi/internal/tools"
)

const (
	perfSubmitPrompt     = "PERF_SUBMIT_PROMPT_1a2b: inspect the request and return one complete answer."
	perfSubmitAnswer     = "PERF_SUBMIT_ANSWER_9c4d"
	perfSubmitPartial    = "PERF_SUBMIT_PARTIAL_7f2a"
	perfSubmitEventLimit = 4096
)

// These mirror the prepared-prefix retention caps enforced by the provider.
const (
	perfPreparedRetainedByteCap  = 1 << 20
	perfPreparedRetainedChunkCap = 256
)

// perfSubmitStream follows the complete Anthropic betaTestStream wire format.
const perfSubmitStream = "event: message_start\n" +
	"data: {\"message\":{\"id\":\"synthetic-submit\",\"model\":\"claude-x\",\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n" +
	"event: content_block_start\n" +
	"data: {\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
	"event: content_block_delta\n" +
	"data: {\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"" + perfSubmitAnswer + "\"}}\n\n" +
	"event: content_block_stop\n" +
	"data: {\"index\":0}\n\n" +
	"event: message_delta\n" +
	"data: {\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}\n\n" +
	"event: message_stop\n" +
	"data: {}\n\n"

const perfSubmitPartialStream = "event: message_start\n" +
	"data: {\"message\":{\"id\":\"synthetic-submit-partial\",\"model\":\"claude-x\",\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n" +
	"event: content_block_start\n" +
	"data: {\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
	"event: content_block_delta\n" +
	"data: {\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"" + perfSubmitPartial + "\"}}\n\n"

type perfSubmitEventSink struct {
	limit         int
	streamed      []byte
	overflow      bool
	textDeltas    int
	runEnds       int
	runEndOutcome string
	runEndErr     bool
	errorEvents   int
}

func newPerfSubmitEventSink(limit int) *perfSubmitEventSink {
	return &perfSubmitEventSink{limit: limit, streamed: make([]byte, 0, limit)}
}

func (s *perfSubmitEventSink) record(ev event.Event) {
	switch ev.Type {
	case event.TextDelta:
		s.textDeltas++
		if len(s.streamed)+len(ev.Text) > s.limit {
			s.overflow = true
			return
		}
		s.streamed = append(s.streamed, ev.Text...)
	case event.RunEnd:
		s.runEnds++
		s.runEndOutcome = ev.Outcome
		s.runEndErr = ev.Err != nil
	case event.Error:
		s.errorEvents++
	}
}

func (s *perfSubmitEventSink) text() string { return string(s.streamed) }

type perfSubmitFixture struct {
	store     *session.Store
	loop      *Loop
	transport *perfhttp.Transport
	sink      *perfSubmitEventSink
	cfg       Config
}

func newPerfSubmitFixture(tb testing.TB, transport *perfhttp.Transport, turns int, autoCompact bool) (*perfSubmitFixture, error) {
	tb.Helper()
	store, _ := perfAgentBuildHistory(tb, turns)
	reg := tools.NewRegistry("/tmp/ws")
	client := provider.NewClient("https://example.invalid", "synthetic-submit-key", 0, 0)
	client.HTTP = &http.Client{Transport: transport}
	sink := newPerfSubmitEventSink(perfSubmitEventLimit)
	loop := New(store, reg, client, sink.record)
	cfg := perfAgentConfig()
	cfg.RetryAttempts = 0
	cfg.AutoCompact = autoCompact
	if turns > 0 {
		if _, err := store.Projection(); err != nil {
			return nil, err
		}
		cfg.Model.ContextWindow = 1 << 20
	}
	return &perfSubmitFixture{store: store, loop: loop, transport: transport, sink: sink, cfg: cfg}, nil
}

type perfSubmitWireBlock struct {
	Type      string                `json:"type"`
	Text      string                `json:"text"`
	ID        string                `json:"id"`
	ToolUseID string                `json:"tool_use_id"`
	Content   []perfSubmitWireBlock `json:"content"`
}

type perfSubmitWireMessage struct {
	Role    string                `json:"role"`
	Content []perfSubmitWireBlock `json:"content"`
}

func perfSubmitVerifyMessages(messages []perfSubmitWireMessage, turns int) error {
	if len(messages) != 4*turns+1 {
		return fmt.Errorf("submit messages = %d, want %d", len(messages), 4*turns+1)
	}
	for turn := 0; turn < turns; turn++ {
		base := 4 * turn
		checks := []struct {
			message      perfSubmitWireMessage
			role         string
			blockType    string
			prefix       string
			callID       string
			toolUseID    string
			nestedPrefix string
		}{
			{message: messages[base], role: "user", blockType: "text", prefix: perfAgentTurnPrefix(turn, "USER_REQUEST")},
			{message: messages[base+1], role: "assistant", blockType: "tool_use", callID: perfAgentCallID(turn)},
			{message: messages[base+2], role: "user", blockType: "tool_result", toolUseID: perfAgentCallID(turn), nestedPrefix: perfAgentTurnPrefix(turn, "TOOL_RESULT")},
			{message: messages[base+3], role: "assistant", blockType: "text", prefix: perfAgentTurnPrefix(turn, "FINAL_ANSWER")},
		}
		for offset, check := range checks {
			if check.message.Role != check.role {
				return fmt.Errorf("turn %d message %d role = %q, want %q", turn, offset, check.message.Role, check.role)
			}
			if len(check.message.Content) != 1 {
				return fmt.Errorf("turn %d message %d blocks = %d, want 1", turn, offset, len(check.message.Content))
			}
			block := check.message.Content[0]
			if block.Type != check.blockType {
				return fmt.Errorf("turn %d message %d block type = %q, want %q", turn, offset, block.Type, check.blockType)
			}
			if check.prefix != "" && !strings.HasPrefix(block.Text, check.prefix) {
				return fmt.Errorf("turn %d message %d text does not start with %q", turn, offset, check.prefix)
			}
			if check.callID != "" && block.ID != check.callID {
				return fmt.Errorf("turn %d message %d tool id = %q, want %q", turn, offset, block.ID, check.callID)
			}
			if check.toolUseID != "" && block.ToolUseID != check.toolUseID {
				return fmt.Errorf("turn %d message %d tool_use_id = %q, want %q", turn, offset, block.ToolUseID, check.toolUseID)
			}
			if check.nestedPrefix != "" {
				if len(block.Content) != 1 || block.Content[0].Type != "text" || !strings.HasPrefix(block.Content[0].Text, check.nestedPrefix) {
					return fmt.Errorf("turn %d message %d tool result does not start with %q", turn, offset, check.nestedPrefix)
				}
			}
		}
	}
	last := messages[len(messages)-1]
	if last.Role != "user" || len(last.Content) != 1 || last.Content[0].Type != "text" || last.Content[0].Text != perfSubmitPrompt {
		return errors.New("submit request final user text does not match the prompt")
	}
	promptCount := 0
	for _, message := range messages {
		for _, block := range message.Content {
			if block.Type == "text" {
				promptCount += strings.Count(block.Text, perfSubmitPrompt)
			}
		}
	}
	if promptCount != 1 {
		return fmt.Errorf("submit request prompt count = %d, want 1", promptCount)
	}
	return nil
}

func perfSubmitAssistantText(message *session.AssistantMessage) string {
	var text strings.Builder
	for _, block := range message.Content {
		if block.Type == "text" && block.Text != nil {
			text.WriteString(block.Text.Text)
		}
	}
	return text.String()
}

func perfSubmitVerifyRun(fx *perfSubmitFixture, rawRequest []byte, turns int) error {
	if got := fx.transport.Requests(); got != 1 {
		return fmt.Errorf("submit requests = %d, want 1", got)
	}
	if got := fx.transport.Method(); got != http.MethodPost {
		return fmt.Errorf("submit method = %q, want POST", got)
	}
	if fx.transport.BodyBytes() <= 0 {
		return errors.New("submit recorded no request bytes")
	}
	if len(rawRequest) > 0 {
		var body struct {
			Messages []perfSubmitWireMessage `json:"messages"`
		}
		if err := json.Unmarshal(rawRequest, &body); err != nil {
			return fmt.Errorf("submit request is not JSON: %w", err)
		}
		if err := perfSubmitVerifyMessages(body.Messages, turns); err != nil {
			return err
		}
	}
	if fx.sink.overflow {
		return errors.New("event sink overflowed")
	}
	if fx.sink.textDeltas == 0 {
		return errors.New("submit emitted no text deltas")
	}
	if got := fx.sink.text(); got != perfSubmitAnswer {
		return fmt.Errorf("streamed text = %q, want %q", got, perfSubmitAnswer)
	}
	if fx.sink.runEnds != 1 || fx.sink.runEndOutcome != event.OutcomeDurable || fx.sink.runEndErr || fx.sink.errorEvents != 0 {
		return fmt.Errorf("event settlement = runs %d outcome %q err %t errors %d", fx.sink.runEnds, fx.sink.runEndOutcome, fx.sink.runEndErr, fx.sink.errorEvents)
	}
	proj, err := fx.store.Projection()
	if err != nil {
		return err
	}
	users, assistants, finals := 0, 0, 0
	for _, message := range proj.Flat {
		if message.User != nil {
			if text, ok := message.User.Content.(string); ok && text == perfSubmitPrompt {
				users++
			}
		}
		if message.Assistant != nil {
			assistants++
			if message.Assistant.StopReason == "stop" && message.Assistant.ErrorMessage == nil && perfSubmitAssistantText(message.Assistant) == perfSubmitAnswer {
				finals++
			}
		}
	}
	if users != 1 {
		return fmt.Errorf("stored prompt count = %d, want 1", users)
	}
	if want := 2*turns + 1; assistants != want || finals != 1 {
		return fmt.Errorf("stored answers = %d assistants = %d, want %d assistants and one final answer", finals, assistants, want)
	}
	return nil
}

func perfProbeSubmit(tb testing.TB, turns int, autoCompact bool) error {
	tb.Helper()
	transport := perfhttp.New(perfSubmitStream)
	fx, err := newPerfSubmitFixture(tb, transport, turns, autoCompact)
	if err != nil {
		return err
	}
	transport.StartCapture()
	submitErr := fx.loop.Submit(context.Background(), perfSubmitPrompt, fx.cfg)
	rawRequest := transport.EndCapture()
	if submitErr != nil {
		return fmt.Errorf("submit probe: %w", submitErr)
	}
	if len(rawRequest) == 0 {
		return errors.New("submit probe captured no request")
	}
	return perfSubmitVerifyRun(fx, rawRequest, turns)
}

func TestPerfSubmitFixture(t *testing.T) {
	if err := perfProbeSubmit(t, 0, false); err != nil {
		t.Fatal(err)
	}
}

func TestPerfSubmitPartialReadFailure(t *testing.T) {
	transport := perfhttp.NewScripted([]string{perfSubmitPartialStream}, errors.New("synthetic read failure"))
	fx, err := newPerfSubmitFixture(t, transport, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.loop.Submit(context.Background(), perfSubmitPrompt, fx.cfg); err == nil {
		t.Fatal("partial read failure was accepted")
	}
	if got := transport.Requests(); got != 1 {
		t.Fatalf("requests = %d, want 1 without retry", got)
	}
	if transport.BodyBytes() <= 0 {
		t.Fatal("failed submit recorded no request bytes")
	}
	if got := fx.sink.text(); got != perfSubmitPartial {
		t.Fatalf("streamed before failure = %q, want %q", got, perfSubmitPartial)
	}
	proj, err := fx.store.Projection()
	if err != nil {
		t.Fatal(err)
	}
	successful, failures, errorMarkers, assistants := 0, 0, 0, 0
	for _, message := range proj.Flat {
		if message.Assistant == nil {
			continue
		}
		assistants++
		if message.Assistant.StopReason == "stop" && message.Assistant.ErrorMessage == nil {
			successful++
		}
		if session.IsFailureAssistant(message) {
			failures++
		}
		if message.Assistant.ErrorMessage != nil {
			errorMarkers++
		}
		if perfSubmitAssistantText(message.Assistant) == perfSubmitAnswer {
			t.Fatal("partial read failure stored the complete final answer")
		}
	}
	if successful != 0 {
		t.Fatalf("partial read failure stored %d successful answers", successful)
	}
	if failures > 1 || errorMarkers > 1 || assistants != failures {
		t.Fatalf("stored failure markers = failures %d markers %d assistants %d, want at most one error marker", failures, errorMarkers, assistants)
	}
}

func benchmarkSubmit(b *testing.B, turns int, autoCompact bool) {
	b.Helper()
	b.StopTimer()
	if err := perfProbeSubmit(b, turns, autoCompact); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	b.ReportAllocs()
	requestBytes := 0
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		transport := perfhttp.New(perfSubmitStream)
		fx, err := newPerfSubmitFixture(b, transport, turns, autoCompact)
		if err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		submitErr := fx.loop.Submit(context.Background(), perfSubmitPrompt, fx.cfg)
		b.StopTimer()
		if submitErr != nil {
			b.Fatalf("submit: %v", submitErr)
		}
		if err := perfSubmitVerifyRun(fx, nil, turns); err != nil {
			b.Fatalf("submit iteration %d: %v", i, err)
		}
		requestBytes += transport.BodyBytes()
	}
	b.ReportMetric(float64(requestBytes)/float64(b.N), "request-bytes/op")
}

func BenchmarkPerfSubmit(b *testing.B) {
	benchmarkSubmit(b, 0, false)
}

func BenchmarkHistorySubmit(b *testing.B) {
	cases := []struct {
		name        string
		turns       int
		autoCompact bool
	}{
		{name: "4/on", turns: 4, autoCompact: true},
		{name: "128/on", turns: 128, autoCompact: true},
		{name: "128/off", turns: 128, autoCompact: false},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			benchmarkSubmit(b, tc.turns, tc.autoCompact)
		})
	}
}

const perfPreparedResetSummary = "PERF_PREPARED_RESET_SUMMARY_4d2a: retained turns continue after this checkpoint."

type perfPreparedSubmitCase struct {
	name  string
	turns int
	posts int
	reset bool
}

func perfPreparedSubmitCases() []perfPreparedSubmitCase {
	return []perfPreparedSubmitCase{
		{name: "small", turns: 4, posts: 1},
		{name: "warm", turns: 128, posts: 11},
		{name: "reset", turns: 4, posts: 1, reset: true},
	}
}

func perfPreparedPrompt(seq int) string {
	return fmt.Sprintf("PERF_PREPARED_SUBMIT_PROMPT_%03d: inspect the retained request and return the expected answer.", seq)
}

type perfPreparedSubmitFixture struct {
	store     *session.Store
	reg       *tools.Registry
	client    *provider.Client
	transport *perfhttp.Transport
	sink      *perfSubmitEventSink
	cfg       Config
	turns     int
	keepTurn  int
	submits   int
	handle    *AnthropicPreparedHandle
}

func newPerfPreparedSubmitFixture(tb testing.TB, turns int, reset, withHandle bool) (*perfPreparedSubmitFixture, error) {
	tb.Helper()
	store, _ := perfAgentBuildHistory(tb, turns)
	transport := perfhttp.New(perfSubmitStream)
	client := provider.NewClient("", "synthetic-submit-key", 0, 0)
	client.HTTP.Transport = transport
	reg := tools.NewRegistry(store.Cwd())
	sink := newPerfSubmitEventSink(perfSubmitEventLimit)
	cfg := perfAgentConfig()
	cfg.RetryAttempts = 0
	cfg.AutoCompact = false
	if turns > 0 {
		cfg.Model.ContextWindow = 1 << 20
	}
	fx := &perfPreparedSubmitFixture{
		store: store, reg: reg, client: client, transport: transport, sink: sink, cfg: cfg,
		turns: turns, keepTurn: -1,
	}
	if withHandle {
		fx.handle = NewAnthropicPreparedHandle(store)
	}
	if reset {
		if turns < 3 {
			return nil, fmt.Errorf("reset fixture needs at least three turns, got %d", turns)
		}
		fx.keepTurn = 2
	}
	return fx, nil
}

func (fx *perfPreparedSubmitFixture) submit(prompt string) error {
	loop := New(fx.store, fx.reg, fx.client, fx.sink.record)
	if fx.handle != nil {
		loop.SetAnthropicPrepared(fx.handle)
	}
	if err := loop.Submit(context.Background(), prompt, fx.cfg); err != nil {
		return err
	}
	fx.submits++
	return nil
}

func (fx *perfPreparedSubmitFixture) appendResetCheckpoint() error {
	if fx.keepTurn < 0 || fx.keepTurn >= fx.turns {
		return fmt.Errorf("invalid retained turn %d for %d seeded turns", fx.keepTurn, fx.turns)
	}
	path, err := fx.store.ActivePath()
	if err != nil {
		return err
	}
	prefix := perfAgentTurnPrefix(fx.keepTurn, "USER_REQUEST")
	firstKeptID := ""
	for _, entry := range path {
		if entry.Kind != "message" || entry.Message == nil || entry.Message.Message.User == nil {
			continue
		}
		text, ok := entry.Message.Message.User.Content.(string)
		if ok && strings.HasPrefix(text, prefix) {
			firstKeptID = entry.ID()
			break
		}
	}
	if firstKeptID == "" {
		return fmt.Errorf("retained turn %d has no user entry", fx.keepTurn)
	}
	_, err = fx.store.AppendCompactionWithUsage(perfPreparedResetSummary, firstKeptID, 500, nil, nil)
	return err
}

func (fx *perfPreparedSubmitFixture) verifySettlement(tb testing.TB) error {
	tb.Helper()
	if fx.sink.overflow {
		return errors.New("prepared submit event sink overflowed")
	}
	if fx.sink.errorEvents != 0 {
		return fmt.Errorf("prepared submit emitted %d error events", fx.sink.errorEvents)
	}
	if fx.sink.runEnds != fx.submits {
		return fmt.Errorf("prepared submit run ends = %d, want %d", fx.sink.runEnds, fx.submits)
	}
	if fx.sink.runEndOutcome != event.OutcomeDurable || fx.sink.runEndErr {
		return fmt.Errorf("prepared submit settlement = outcome %q err %t", fx.sink.runEndOutcome, fx.sink.runEndErr)
	}
	if got, want := fx.sink.text(), strings.Repeat(perfSubmitAnswer, fx.submits); got != want {
		return fmt.Errorf("prepared submit streamed text = %q, want %q", got, want)
	}
	proj, err := fx.store.Projection()
	if err != nil {
		return err
	}
	promptCounts := make(map[string]int, fx.submits)
	for seq := 0; seq < fx.submits; seq++ {
		promptCounts[perfPreparedPrompt(seq)] = 0
	}
	answers := 0
	for _, message := range proj.Flat {
		if message.User != nil {
			if text, ok := message.User.Content.(string); ok {
				if _, tracked := promptCounts[text]; tracked {
					promptCounts[text]++
				}
			}
		}
		if message.Assistant != nil && message.Assistant.StopReason == "stop" && message.Assistant.ErrorMessage == nil && perfSubmitAssistantText(message.Assistant) == perfSubmitAnswer {
			answers++
		}
	}
	for seq := 0; seq < fx.submits; seq++ {
		prompt := perfPreparedPrompt(seq)
		if got := promptCounts[prompt]; got != 1 {
			return fmt.Errorf("stored prompt %d count = %d, want 1", seq, got)
		}
	}
	if answers != fx.submits {
		return fmt.Errorf("stored answer count = %d, want %d", answers, fx.submits)
	}
	return nil
}

func (fx *perfPreparedSubmitFixture) verifyPreparedBody(raw []byte, prompt string) error {
	if len(raw) == 0 {
		return errors.New("prepared submit captured no body")
	}
	var body struct {
		Messages []perfSubmitWireMessage `json:"messages"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return fmt.Errorf("prepared submit body is not JSON: %w", err)
	}
	if len(body.Messages) == 0 {
		return errors.New("prepared submit body has no messages")
	}
	last := body.Messages[len(body.Messages)-1]
	if last.Role != "user" || len(last.Content) != 1 || last.Content[0].Type != "text" || last.Content[0].Text != prompt {
		return fmt.Errorf("prepared submit final message = %+v, want prompt %q", last, prompt)
	}
	promptCount := 0
	for _, message := range body.Messages {
		for _, block := range message.Content {
			if block.Type == "text" {
				promptCount += strings.Count(block.Text, prompt)
			}
		}
	}
	if promptCount != 1 {
		return fmt.Errorf("prepared submit prompt count = %d, want 1", promptCount)
	}
	rawText := string(raw)
	if fx.keepTurn < 0 {
		if !strings.Contains(rawText, perfAgentTurnPrefix(0, "USER_REQUEST")) {
			return errors.New("prepared submit body is missing the first seeded turn")
		}
		if !strings.Contains(rawText, perfAgentTurnPrefix(fx.turns-1, "FINAL_ANSWER")) {
			return errors.New("prepared submit body is missing the last seeded turn")
		}
		return nil
	}
	if !strings.Contains(rawText, perfPreparedResetSummary) {
		return errors.New("prepared submit body is missing the compacted summary")
	}
	if !strings.Contains(rawText, perfAgentTurnPrefix(fx.keepTurn, "USER_REQUEST")) {
		return fmt.Errorf("prepared submit body is missing retained turn %d", fx.keepTurn)
	}
	for turn := 0; turn < fx.keepTurn; turn++ {
		if strings.Contains(rawText, perfAgentTurnPrefix(turn, "USER_REQUEST")) {
			return fmt.Errorf("prepared submit body retained removed turn %d", turn)
		}
	}
	return nil
}

func verifyPerfPreparedSnapshot(snapshot anthropicPreparedSnapshot) error {
	if snapshot.generation == 0 {
		return errors.New("prepared fixture has no projection generation")
	}
	if snapshot.bypass {
		return errors.New("prepared fixture bypassed reuse")
	}
	if snapshot.prefix.RetainedChunks() == 0 || snapshot.prefix.RetainedBytes() == 0 {
		return errors.New("prepared fixture retained no prefix")
	}
	if snapshot.prefix.RetainedChunks() > perfPreparedRetainedChunkCap {
		return fmt.Errorf("prepared fixture retained %d chunks, cap %d", snapshot.prefix.RetainedChunks(), perfPreparedRetainedChunkCap)
	}
	if snapshot.prefix.RetainedBytes() > perfPreparedRetainedByteCap {
		return fmt.Errorf("prepared fixture retained %d backing bytes, cap %d", snapshot.prefix.RetainedBytes(), perfPreparedRetainedByteCap)
	}
	return nil
}

func perfProbePreparedSubmit(tb testing.TB, side string, tc perfPreparedSubmitCase) error {
	tb.Helper()
	fx, err := newPerfPreparedSubmitFixture(tb, tc.turns, tc.reset, side == "prepared")
	if err != nil {
		return err
	}
	if err := fx.submit(perfPreparedPrompt(0)); err != nil {
		return fmt.Errorf("prepared submit prime: %w", err)
	}
	if err := fx.verifySettlement(tb); err != nil {
		return fmt.Errorf("prepared submit prime: %w", err)
	}
	var initialSnapshot anthropicPreparedSnapshot
	if fx.handle != nil {
		initialSnapshot = fx.handle.snapshot()
		if err := verifyPerfPreparedSnapshot(initialSnapshot); err != nil {
			return fmt.Errorf("prepared submit prime: %w", err)
		}
	}
	if tc.reset {
		if err := fx.appendResetCheckpoint(); err != nil {
			return fmt.Errorf("prepared submit reset: %w", err)
		}
	}
	fx.transport.Reset()
	digests := make([]string, 0, tc.posts)
	for post := 1; post <= tc.posts; post++ {
		prompt := perfPreparedPrompt(post)
		var beforePublication uint64
		if fx.handle != nil {
			beforePublication = fx.handle.snapshot().publication
		}
		fx.transport.StartCapture()
		if err := fx.submit(prompt); err != nil {
			return fmt.Errorf("prepared submit post %d: %w", post, err)
		}
		raw := fx.transport.EndCapture()
		if err := fx.verifyPreparedBody(raw, prompt); err != nil {
			return fmt.Errorf("prepared submit post %d: %w", post, err)
		}
		if err := fx.verifySettlement(tb); err != nil {
			return fmt.Errorf("prepared submit post %d: %w", post, err)
		}
		if fx.handle != nil {
			after := fx.handle.snapshot()
			if err := verifyPerfPreparedSnapshot(after); err != nil {
				return fmt.Errorf("prepared submit post %d: %w", post, err)
			}
			if after.publication <= beforePublication {
				return fmt.Errorf("prepared submit post %d did not reuse the retained prefix: publication %d -> %d", post, beforePublication, after.publication)
			}
		}
		digests = append(digests, fmt.Sprintf("%x", sha256.Sum256(raw)))
	}
	if got := fx.transport.Requests(); got != tc.posts {
		return fmt.Errorf("prepared submit POST count = %d, want %d", got, tc.posts)
	}
	var retainedBytes, retainedChunks int
	if fx.handle != nil {
		finalSnapshot := fx.handle.snapshot()
		if err := verifyPerfPreparedSnapshot(finalSnapshot); err != nil {
			return fmt.Errorf("prepared submit final: %w", err)
		}
		if tc.name == "warm" && (finalSnapshot.generation != initialSnapshot.generation ||
			finalSnapshot.prefix.RetainedChunks() <= initialSnapshot.prefix.RetainedChunks()) {
			return fmt.Errorf("warm probe did not reuse the primed prefix: initial %+v final %+v", initialSnapshot, finalSnapshot)
		}
		retainedBytes = finalSnapshot.prefix.RetainedBytes()
		retainedChunks = finalSnapshot.prefix.RetainedChunks()
	}
	wireBytes := fx.transport.BodyBytes()
	tb.Logf("PREPARED_SUBMIT_PROBE side=%s case=%s posts=%d wire_bytes=%d retained_bytes=%d retained_chunks=%d digests=%s", side, tc.name, tc.posts, wireBytes, retainedBytes, retainedChunks, strings.Join(digests, ","))
	return nil
}

func benchmarkPreparedSubmit(b *testing.B, tc perfPreparedSubmitCase, side string) {
	b.Helper()
	b.StopTimer()
	if err := perfProbePreparedSubmit(b, side, tc); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	var totalWireBytes int64
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		fx, err := newPerfPreparedSubmitFixture(b, tc.turns, tc.reset, side == "prepared")
		if err != nil {
			b.Fatal(err)
		}
		if err := fx.submit(perfPreparedPrompt(0)); err != nil {
			b.Fatalf("prime submit: %v", err)
		}
		if tc.reset {
			if err := fx.appendResetCheckpoint(); err != nil {
				b.Fatalf("append reset checkpoint: %v", err)
			}
		}
		fx.transport.Reset()
		b.StartTimer()
		for post := 1; post <= tc.posts; post++ {
			if err := fx.submit(perfPreparedPrompt(post)); err != nil {
				b.Fatalf("timed submit %d: %v", post, err)
			}
		}
		b.StopTimer()
		if got := fx.transport.Requests(); got != tc.posts {
			b.Fatalf("timed POST count = %d, want %d", got, tc.posts)
		}
		totalWireBytes += int64(fx.transport.BodyBytes())
		if fx.handle != nil {
			if err := verifyPerfPreparedSnapshot(fx.handle.snapshot()); err != nil {
				b.Fatal(err)
			}
		}
		if err := fx.verifySettlement(b); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(totalWireBytes)/float64(b.N), "wire-bytes/op")
	b.ReportMetric(float64(tc.posts), "posts/op")
}

func BenchmarkPreparedAnthropicSubmit(b *testing.B) {
	for _, tc := range perfPreparedSubmitCases() {
		for _, side := range []string{"ordinary", "prepared"} {
			tc := tc
			side := side
			b.Run(tc.name+"/"+side, func(b *testing.B) {
				benchmarkPreparedSubmit(b, tc, side)
			})
		}
	}
}
