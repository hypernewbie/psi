//go:build localperf

package agent

import (
	"context"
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
