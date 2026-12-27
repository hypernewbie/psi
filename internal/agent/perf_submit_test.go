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

func newPerfSubmitFixture(transport *perfhttp.Transport) (*perfSubmitFixture, error) {
	store, err := session.New(session.OpenOptions{Cwd: "/tmp/ws", Persist: false})
	if err != nil {
		return nil, err
	}
	reg := tools.NewRegistry("/tmp/ws")
	client := provider.NewClient("https://example.invalid", "synthetic-submit-key", 0, 0)
	client.HTTP = &http.Client{Transport: transport}
	sink := newPerfSubmitEventSink(perfSubmitEventLimit)
	loop := New(store, reg, client, sink.record)
	cfg := perfAgentConfig()
	cfg.RetryAttempts = 0
	cfg.AutoCompact = false
	return &perfSubmitFixture{store: store, loop: loop, transport: transport, sink: sink, cfg: cfg}, nil
}

func perfSubmitContainsString(value any, want string) bool {
	switch typed := value.(type) {
	case string:
		return typed == want
	case []any:
		for _, item := range typed {
			if perfSubmitContainsString(item, want) {
				return true
			}
		}
	case map[string]any:
		for _, item := range typed {
			if perfSubmitContainsString(item, want) {
				return true
			}
		}
	}
	return false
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

func perfSubmitVerifyRun(fx *perfSubmitFixture, rawRequest []byte) error {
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
		var decoded any
		if err := json.Unmarshal(rawRequest, &decoded); err != nil {
			return fmt.Errorf("submit request is not JSON: %w", err)
		}
		if !perfSubmitContainsString(decoded, perfSubmitPrompt) {
			return errors.New("submit request does not contain the new prompt")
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
	if assistants != 1 || finals != 1 {
		return fmt.Errorf("stored answers = %d assistants %d, want one final answer", finals, assistants)
	}
	return nil
}

func perfProbeSubmit() error {
	transport := perfhttp.New(perfSubmitStream)
	fx, err := newPerfSubmitFixture(transport)
	if err != nil {
		return err
	}
	transport.StartCapture()
	submitErr := fx.loop.Submit(context.Background(), perfSubmitPrompt, fx.cfg)
	rawRequest := transport.EndCapture()
	if submitErr != nil {
		return fmt.Errorf("submit probe: %w", submitErr)
	}
	return perfSubmitVerifyRun(fx, rawRequest)
}

func TestPerfSubmitFixture(t *testing.T) {
	if err := perfProbeSubmit(); err != nil {
		t.Fatal(err)
	}
}

func TestPerfSubmitPartialReadFailure(t *testing.T) {
	transport := perfhttp.NewScripted([]string{perfSubmitPartialStream}, errors.New("synthetic read failure"))
	fx, err := newPerfSubmitFixture(transport)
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

func BenchmarkPerfSubmit(b *testing.B) {
	b.StopTimer()
	if err := perfProbeSubmit(); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	b.ReportAllocs()
	requestBytes := 0
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		transport := perfhttp.New(perfSubmitStream)
		fx, err := newPerfSubmitFixture(transport)
		if err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		submitErr := fx.loop.Submit(context.Background(), perfSubmitPrompt, fx.cfg)
		b.StopTimer()
		if submitErr != nil {
			b.Fatalf("submit: %v", submitErr)
		}
		if err := perfSubmitVerifyRun(fx, nil); err != nil {
			b.Fatalf("submit iteration %d: %v", i, err)
		}
		requestBytes += transport.BodyBytes()
	}
	b.ReportMetric(float64(requestBytes)/float64(b.N), "request-bytes/op")
}
