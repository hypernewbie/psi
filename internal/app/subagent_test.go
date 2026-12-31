package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/tools"
)

func subagentTestStart(baseURL, id string, deadlineMs int64) subagentStart {
	return subagentStart{
		Type:       subagentFrameStart,
		Version:    subagentProtocolVersion,
		ID:         id,
		Task:       "task marker: summarize the supplied context",
		Role:       subagentRole{Name: "researcher", Instructions: "role instructions marker"},
		Language:   config.LanguageEnglish,
		DeadlineMs: deadlineMs,
		Thinking:   "off",
		Model: subagentStartModel{
			Provider:      "local-openai",
			ID:            "qwen2.5-coder",
			API:           "openai-completions",
			BaseURL:       baseURL,
			ContextWindow: 32000,
			MaxTokens:     4096,
			Custom:        true,
		},
		Policy:  subagentPolicy{Tools: []string{}},
		Context: []subagentContextFile{{Path: "/project/AGENTS.md", Content: "context file marker", Kind: "agents"}},
	}
}

func TestParseSubagentWorkerMode(t *testing.T) {
	for _, args := range [][]string{
		{"--mode", "worker"},
		{"--mode=worker"},
		{"--mode", "worker", "--"},
		{"--mode", "worker", "--mode", "worker"},
	} {
		o, _, err := Parse(args)
		if err != nil || o.Mode != "worker" || len(o.Messages) != 0 {
			t.Fatalf("Parse(%q) = %+v, %v", args, o, err)
		}
	}
	if _, _, err := Parse([]string{"--mode", "worker", "--model", "synthetic"}); err == nil || displayCLIError("zh", err).Error() != "--mode worker 只接受 --mode，不接受 --model" {
		t.Fatalf("localized worker flag error = %v", err)
	}
	if _, _, err := Parse([]string{"--mode", "worker", "synthetic"}); err == nil || displayCLIError("zh", err).Error() != "--mode worker 不接受位置参数或非空的 -- 后续参数" {
		t.Fatalf("localized worker positional error = %v", err)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--mode", "worker", "prompt"}, "--mode worker accepts no positional arguments or nonempty -- tail"},
		{[]string{"--mode", "worker", "--", "--prompt"}, "--mode worker accepts no positional arguments or nonempty -- tail"},
		{[]string{"--mode", "worker", "--model", "synthetic"}, "--mode worker accepts only --mode, not --model"},
		{[]string{"--mode", "worker", "--no-mcp"}, "--mode worker accepts only --mode, not --no-mcp"},
		{[]string{"--mode", "worker", "--language", "zh"}, "--mode worker accepts only --mode, not --language"},
	} {
		_, _, err := Parse(tc.args)
		if err == nil || err.Error() != tc.want {
			t.Errorf("Parse(%q) = %v, want %q", tc.args, err, tc.want)
		}
	}
}

func TestSubagentWorkerRejectionIgnoresProfile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PSI_CODING_AGENT_DIR", dir)
	writeAppFile(t, filepath.Join(dir, "settings.json"), `{"language":"zh"}`)
	err := Run([]string{"-ns", "--mode=worker"}, "test")
	if err == nil || err.Error() != "--mode worker accepts only --mode, not --ns" {
		t.Fatalf("worker rejection used profile settings: %v", err)
	}
}

func TestSubagentStartValidation(t *testing.T) {
	valid := subagentTestStart("http://127.0.0.1:12345/v1", "worker-1", 1000)
	for _, base := range []string{"https://127.0.0.1:8443/v1", "http://[::1]:8080/v1", "http://127.0.0.1/v1%23local"} {
		candidate := valid
		candidate.Model.BaseURL = base
		if _, err := validateSubagentStart(candidate); err != nil {
			t.Errorf("loopback URL %q rejected: %v", base, err)
		}
	}
	cases := []struct {
		name   string
		mutate func(*subagentStart)
	}{
		{"version", func(s *subagentStart) { s.Version = 2 }},
		{"invalid ID", func(s *subagentStart) { s.ID = "-worker" }},
		{"empty task", func(s *subagentStart) { s.Task = " \t" }},
		{"language", func(s *subagentStart) { s.Language = "fr" }},
		{"zero deadline", func(s *subagentStart) { s.DeadlineMs = 0 }},
		{"excess deadline", func(s *subagentStart) { s.DeadlineMs = subagentMaxDeadline.Milliseconds() + 1 }},
		{"role name", func(s *subagentStart) { s.Role.Name = "bad role" }},
		{"empty role", func(s *subagentStart) { s.Role.Instructions = "" }},
		{"tool grant", func(s *subagentStart) { s.Policy.Tools = []string{"read"} }},
		{"missing tool policy", func(s *subagentStart) { s.Policy.Tools = nil }},
		{"context kind", func(s *subagentStart) { s.Context[0].Kind = "system" }},
		{"empty context path", func(s *subagentStart) { s.Context[0].Path = " " }},
		{"builtin model", func(s *subagentStart) { s.Model.Custom = false }},
		{"model API", func(s *subagentStart) { s.Model.API = "anthropic-messages" }},
		{"context window", func(s *subagentStart) { s.Model.ContextWindow = 0 }},
		{"max tokens", func(s *subagentStart) { s.Model.MaxTokens = 0 }},
		{"provider ID", func(s *subagentStart) { s.Model.Provider = "bad id" }},
		{"model ID", func(s *subagentStart) { s.Model.ID = " qwen" }},
		{"non-loopback IP", func(s *subagentStart) { s.Model.BaseURL = "http://192.0.2.1:1234/v1" }},
		{"hostname", func(s *subagentStart) { s.Model.BaseURL = "http://localhost:1234/v1" }},
		{"loopback prefix in hostname", func(s *subagentStart) { s.Model.BaseURL = "http://127.0.0.1.example.test:1234/v1" }},
		{"zero port", func(s *subagentStart) { s.Model.BaseURL = "http://127.0.0.1:0/v1" }},
		{"bad port", func(s *subagentStart) { s.Model.BaseURL = "http://127.0.0.1:99999/v1" }},
		{"userinfo", func(s *subagentStart) { s.Model.BaseURL = "http://user:pass@127.0.0.1/v1" }},
		{"query", func(s *subagentStart) { s.Model.BaseURL = "http://127.0.0.1/v1?secret=1" }},
		{"empty query", func(s *subagentStart) { s.Model.BaseURL = "http://127.0.0.1/v1?" }},
		{"fragment", func(s *subagentStart) { s.Model.BaseURL = "http://127.0.0.1/v1#fragment" }},
		{"empty fragment", func(s *subagentStart) { s.Model.BaseURL = "http://127.0.0.1/v1#" }},
		{"empty port", func(s *subagentStart) { s.Model.BaseURL = "http://127.0.0.1:/v1" }},
		{"scheme", func(s *subagentStart) { s.Model.BaseURL = "ftp://127.0.0.1/v1" }},
		{"opaque", func(s *subagentStart) { s.Model.BaseURL = "http:127.0.0.1/v1" }},
		{"thinking", func(s *subagentStart) { s.Thinking = "turbo" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			candidate := valid
			candidate.Context = append([]subagentContextFile(nil), valid.Context...)
			tc.mutate(&candidate)
			if _, err := validateSubagentStart(candidate); err == nil {
				t.Fatalf("invalid start was accepted: %+v", candidate)
			}
		})
	}
}

func TestSubagentModelMetadata(t *testing.T) {
	start := subagentTestStart("http://127.0.0.1:12345/v1", "worker-1", 1000)
	effort := "none"
	meta := start.Model.configModel()
	meta.Reasoning = true
	meta.ThinkingLevelMap = map[string]*string{"off": &effort}
	meta.Compat = config.ModelCompat{"supportsStore": json.RawMessage(`true`), "sendSessionAffinityHeaders": json.RawMessage(`false`)}
	exported, err := subagentStartModelFrom(start.Model.Provider, meta, config.ProviderMeta{})
	if err != nil {
		t.Fatal(err)
	}
	start.Model = exported
	decoded, model, err := decodeSubagentStartLine(mustEncode(t, start))
	if err != nil {
		t.Fatal(err)
	}
	request, err := provider.BuildRequest(provider.Request{Model: model, Thinking: decoded.Thinking})
	if err != nil || request["reasoning_effort"] != effort || request["store"] != false {
		t.Fatalf("worker request lost the configured effort or store option: %v", err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*subagentStartModel)
	}{
		{"unknown level", func(m *subagentStartModel) { m.ThinkingLevelMap = map[string]*string{"apiKey": &effort} }},
		{"unknown option", func(m *subagentStartModel) { m.Compat = config.ModelCompat{"headers": json.RawMessage(`{}`)} }},
		{"invalid option value", func(m *subagentStartModel) {
			m.Compat = config.ModelCompat{"maxTokensField": json.RawMessage(`"synthetic-sentinel"`)}
		}},
		{"nested option", func(m *subagentStartModel) {
			m.Compat = config.ModelCompat{"sendSessionAffinityHeaders": json.RawMessage(`{"apiKey":"synthetic"}`)}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := start
			tc.mutate(&candidate.Model)
			_, hostErr := subagentStartModelFrom(candidate.Model.Provider, candidate.Model.configModel(), config.ProviderMeta{})
			_, _, workerErr := decodeSubagentStartLine(mustEncode(t, candidate))
			if hostErr == nil || !errors.Is(workerErr, errSubagentProtocol) {
				t.Fatal("expected host rejection and worker protocol error")
			}
			if strings.Contains(hostErr.Error(), "synthetic-sentinel") || strings.Contains(workerErr.Error(), "synthetic-sentinel") {
				t.Fatal("model validation error echoed rejected option value")
			}
		})
	}
}

func TestSubagentHostStartModelFrom(t *testing.T) {
	baseMeta := config.ModelMeta{ID: "m", API: "openai-completions", BaseURL: "http://127.0.0.1:12345/v1", ContextWindow: 1000, MaxTokens: 100, Custom: true}
	baseProvider := config.ProviderMeta{API: baseMeta.API, BaseURL: baseMeta.BaseURL}
	model, err := subagentStartModelFrom("local-openai", baseMeta, baseProvider)
	if err != nil {
		t.Fatalf("valid host model rejected: %v", err)
	}
	if model.Provider != "local-openai" || model.ID != baseMeta.ID || model.API != baseMeta.API || !model.Custom || model.BaseURL != baseMeta.BaseURL {
		t.Fatalf("host model metadata = %+v", model)
	}
	cases := []struct {
		name   string
		mutate func(*config.ModelMeta, *config.ProviderMeta)
	}{
		{"model key", func(m *config.ModelMeta, _ *config.ProviderMeta) { m.APIKey = "synthetic-secret" }},
		{"model auth header", func(m *config.ModelMeta, _ *config.ProviderMeta) { m.AuthHeader = true }},
		{"model headers", func(m *config.ModelMeta, _ *config.ProviderMeta) {
			m.Headers = map[string]string{"X-Test": "synthetic"}
		}},
		{"provider key", func(_ *config.ModelMeta, p *config.ProviderMeta) { p.APIKey = "synthetic-secret" }},
		{"provider blank key", func(_ *config.ModelMeta, p *config.ProviderMeta) { p.APIKeyPresent = true }},
		{"provider auth header", func(_ *config.ModelMeta, p *config.ProviderMeta) { p.AuthHeader = true }},
		{"provider headers", func(_ *config.ModelMeta, p *config.ProviderMeta) {
			p.Headers = map[string]string{"X-Test": "synthetic"}
		}},
		{"remote", func(m *config.ModelMeta, _ *config.ProviderMeta) { m.BaseURL = "https://example.com/v1" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			meta, provider := baseMeta, baseProvider
			tc.mutate(&meta, &provider)
			if _, err := subagentStartModelFrom("local-openai", meta, provider); err == nil {
				t.Fatal("unsupported host model was accepted")
			}
		})
	}
}

func BenchmarkSubagentReadStart(b *testing.B) {
	for _, fixture := range []struct {
		name string
		size int
	}{
		{"task", 0},
		{"large context", 512 << 10},
	} {
		b.Run(fixture.name, func(b *testing.B) {
			start := subagentTestStart("http://127.0.0.1:12345/v1", "worker-1", 1000)
			start.Context[0].Content += strings.Repeat("x", fixture.size)
			frame, err := encodeSubagentFrame(start)
			if err != nil {
				b.Fatal(err)
			}
			input := bytes.NewReader(frame)
			reader := bufio.NewReaderSize(input, 64<<10)
			b.ReportAllocs()
			b.SetBytes(int64(len(frame)))
			for b.Loop() {
				input.Reset(frame)
				reader.Reset(input)
				result := readSubagentStartResult(reader)
				if result.err != nil || result.start.ID != start.ID || result.start.Context[0].Content != start.Context[0].Content {
					b.Fatal("start frame did not round trip")
				}
			}
		})
	}
}

func TestSubagentEncodeRejectsInvalidText(t *testing.T) {
	var out bytes.Buffer
	writer := subagentFrameWriter{w: &out}
	err := writer.writeJSON(subagentReportFrame{Type: subagentFrameReport, ID: "worker-1", Text: "bad\xfftext"})
	if err == nil || out.Len() != 0 {
		t.Fatalf("invalid report wrote %d bytes, error = %v", out.Len(), err)
	}
}

func BenchmarkSubagentEncodeFrame(b *testing.B) {
	start := subagentTestStart("http://127.0.0.1:12345/v1", "worker-1", 1000)
	for _, tc := range []struct {
		name  string
		frame any
	}{
		{"start", start},
		{"report", subagentReportFrame{Type: subagentFrameReport, ID: start.ID, Text: "finding"}},
		{"final", subagentFinalFrame{Type: subagentFrameFinal, ID: start.ID, Status: subagentStatusCompleted, Text: strings.Repeat("x", 512<<10)}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			want := mustEncode(b, tc.frame)
			b.SetBytes(int64(len(want)))
			for b.Loop() {
				got, err := encodeSubagentFrame(tc.frame)
				if err != nil || !bytes.Equal(got, want) {
					b.Fatal("frame encoding changed")
				}
			}
		})
	}
}

func TestSubagentProtocolDecoding(t *testing.T) {
	start := subagentTestStart("http://127.0.0.1:12345/v1", "worker-1", 1000)
	encoded := mustEncode(t, start)
	decoded, _, err := decodeSubagentStartLine(encoded)
	if err != nil || decoded.Policy.Tools == nil || len(decoded.Policy.Tools) != 0 {
		t.Fatalf("expected a valid start with an explicit empty tool list: %v", err)
	}
	start.Policy.Tools = nil
	if _, _, err := decodeSubagentStartLine(mustEncode(t, start)); !errors.Is(err, errSubagentProtocol) {
		t.Fatal("encoding converted missing tool policy to explicit no-tools grant")
	}
	line := string(encoded)
	raw := strings.TrimSuffix(line, "\n")
	for _, tc := range []struct{ name, input string }{
		{"missing newline", raw},
		{"malformed JSON", "{\"type\":\"start\"\n"},
		{"wrong type", strings.Replace(line, `"type":"start"`, `"type":"report"`, 1)},
		{"duplicate key", strings.Replace(line, `{`, `{"type":"start",`, 1)},
		{"invalid UTF-8", strings.Replace(line, start.Task, "\xff", 1)},
		{"invalid unicode", strings.Replace(line, start.Task, `\ud800`, 1)},
		{"trailing document", raw + " {}\n"},
		{"parent history", strings.Replace(line, `{`, `{"parentHistory":[],`, 1)},
		{"model credential", strings.Replace(line, `"model":{`, `"model":{"apiKey":"synthetic",`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := decodeSubagentStartLine([]byte(tc.input)); !errors.Is(err, errSubagentProtocol) {
				t.Fatalf("corrupt start error = %v, want protocol error", err)
			}
		})
	}
}

func TestSubagentChildFrames(t *testing.T) {
	ready := mustEncode(t, subagentReadyFrame{Type: subagentFrameReady, Version: subagentProtocolVersion})
	accepted := mustEncode(t, subagentAcceptedFrame{Type: subagentFrameAccepted, ID: "worker-1"})
	report := mustEncode(t, subagentReportFrame{Type: subagentFrameReport, ID: "worker-1", Text: "finding"})
	final := mustEncode(t, subagentFinalFrame{Type: subagentFrameFinal, ID: "worker-1", Status: subagentStatusCompleted, Text: "answer"})
	stream := newSubagentFrames("worker-1")
	if _, err := stream.Write(ready[:5]); err != nil {
		t.Fatalf("ready prefix: %v", err)
	}
	input := bytes.Join([][]byte{ready[5:], accepted, report, final}, nil)
	if _, err := stream.Write(input); err != nil {
		t.Fatal(err)
	}
	stream.finish(nil)
	var got []subagentFrame
	for frame := range stream.out {
		got = append(got, frame)
	}
	if len(got) != 4 || got[0].Type != subagentFrameReady || got[1].Type != subagentFrameAccepted || got[2].Text != "finding" || got[3].Text != "answer" {
		t.Fatalf("decoded frames = %+v", got)
	}
	if !errors.Is(stream.terminalErr(), io.EOF) {
		t.Fatalf("terminal error = %v", stream.terminalErr())
	}

	for _, tc := range []struct {
		name  string
		write [][]byte
	}{
		{"wrong ready version", [][]byte{mustEncode(t, subagentReadyFrame{Type: subagentFrameReady, Version: 2})}},
		{"ready out of order", [][]byte{accepted}},
		{"wrong accepted ID", [][]byte{ready, mustEncode(t, subagentAcceptedFrame{Type: subagentFrameAccepted, ID: "worker-2"})}},
		{"report before accepted", [][]byte{ready, report}},
		{"wrong report ID", [][]byte{ready, accepted, mustEncode(t, subagentReportFrame{Type: subagentFrameReport, ID: "worker-2", Text: "x"})}},
		{"wrong final ID", [][]byte{ready, accepted, bytes.Replace(final, []byte("worker-1"), []byte("worker-2"), 1)}},
		{"invalid report UTF-8", [][]byte{ready, accepted, bytes.Replace(report, []byte("finding"), []byte{0xff}, 1)}},
		{"empty report", [][]byte{ready, accepted, mustEncode(t, subagentReportFrame{Type: subagentFrameReport, ID: "worker-1", Text: " "})}},
		{"report after final", [][]byte{ready, accepted, final, report}},
		{"duplicate final", [][]byte{ready, accepted, final, final}},
		{"failed final with text", [][]byte{ready, accepted, mustEncode(t, subagentFinalFrame{Type: subagentFrameFinal, ID: "worker-1", Status: subagentStatusFailed, Text: "answer", Error: "failed"})}},
		{"failed final without error", [][]byte{ready, accepted, mustEncode(t, subagentFinalFrame{Type: subagentFrameFinal, ID: "worker-1", Status: subagentStatusFailed})}},
		{"completed final without text", [][]byte{ready, accepted, mustEncode(t, subagentFinalFrame{Type: subagentFrameFinal, ID: "worker-1", Status: subagentStatusCompleted})}},
		{"completed final with error", [][]byte{ready, accepted, mustEncode(t, subagentFinalFrame{Type: subagentFrameFinal, ID: "worker-1", Status: subagentStatusCompleted, Text: "ok", Error: "bad"})}},
		{"cancelled final with text", [][]byte{ready, accepted, mustEncode(t, subagentFinalFrame{Type: subagentFrameFinal, ID: "worker-1", Status: subagentStatusCancelled, Text: "bad"})}},
		{"unknown status", [][]byte{ready, accepted, mustEncode(t, subagentFinalFrame{Type: subagentFrameFinal, ID: "worker-1", Status: "weird"})}},
		{"unknown frame", [][]byte{ready, accepted, []byte("{\"type\":\"extra\"}\n")}},
		{"unknown child field", [][]byte{ready, accepted, []byte("{\"type\":\"final\",\"id\":\"worker-1\",\"status\":\"completed\",\"text\":\"ok\",\"secret\":\"x\"}\n")}},
		{"duplicate child field", [][]byte{ready, accepted, []byte("{\"type\":\"final\",\"id\":\"worker-1\",\"status\":\"completed\",\"text\":\"ok\",\"text\":\"other\"}\n")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoder := newSubagentFrames("worker-1")
			last := len(tc.write) - 1
			for _, data := range tc.write[:last] {
				if _, err := decoder.Write(data); err != nil {
					t.Fatalf("valid frame prefix rejected: %v", err)
				}
			}
			if _, err := decoder.Write(tc.write[last]); !errors.Is(err, errSubagentProtocol) {
				t.Fatalf("invalid frame returned %v, want protocol error", err)
			}
		})
	}

	t.Run("incomplete frame after final", func(t *testing.T) {
		decoder := newSubagentFrames("worker-1")
		// A missing final would itself cause a protocol error and mask a dropped tail.
		if _, err := decoder.Write(bytes.Join([][]byte{ready, accepted, final, []byte(`{`)}, nil)); err != nil {
			t.Fatal(err)
		}
		decoder.finish(io.EOF)
		if err := decoder.terminalErr(); !errors.Is(err, errSubagentProtocol) {
			t.Fatalf("incomplete trailing frame terminal error = %v", err)
		}
	})

	t.Run("stream ends before final", func(t *testing.T) {
		decoder := newSubagentFrames("worker-1")
		if _, err := decoder.Write(ready); err != nil {
			t.Fatal(err)
		}
		if _, err := decoder.Write(accepted); err != nil {
			t.Fatal(err)
		}
		decoder.finish(nil)
		if err := decoder.terminalErr(); !errors.Is(err, errSubagentProtocol) {
			t.Fatalf("clean EOF before final terminal error = %v", err)
		}
	})

	t.Run("queue overflow", func(t *testing.T) {
		decoder := newSubagentFrames("worker-1")
		var burst bytes.Buffer
		burst.Write(ready)
		burst.Write(accepted)
		// Ready and accepted occupy the first two slots. Only the last report overflows.
		for i := 0; i < cap(decoder.out)-1; i++ {
			burst.Write(report)
		}
		want := burst.Len() - len(report)
		n, err := decoder.Write(burst.Bytes())
		if n != want || !errors.Is(err, errSubagentProtocol) {
			t.Fatalf("queue overflow wrote %d bytes, %v; want %d and protocol error", n, err, want)
		}
		decoder.finish(io.ErrClosedPipe)
		if !errors.Is(decoder.terminalErr(), err) {
			t.Fatalf("transport shutdown replaced overflow: %v", decoder.terminalErr())
		}
	})

	t.Run("encoder limit", func(t *testing.T) {
		// The JSON alone fits exactly. Its newline must put the frame over the limit.
		frame := subagentReportFrame{Type: subagentFrameReport, ID: "worker-1"}
		frame.Text = strings.Repeat("a", subagentMaxFrameBytes+1-len(mustEncode(t, frame)))
		if _, err := encodeSubagentFrame(frame); !errors.Is(err, errSubagentFrameTooLarge) {
			t.Fatalf("oversize encode error = %v", err)
		}
	})
}

func TestSubagentChildFrameLimit(t *testing.T) {
	ready := mustEncode(t, subagentReadyFrame{Type: subagentFrameReady, Version: subagentProtocolVersion})
	// Padding is valid JSON whitespace; the last byte is reserved for LF.
	line := bytes.Repeat([]byte{' '}, subagentMaxFrameBytes+1)
	copy(line, ready[:len(ready)-1])
	decoder := newSubagentFrames("worker-1")
	if _, err := decoder.Write(line[:subagentMaxFrameBytes-1]); err != nil {
		t.Fatalf("valid prefix rejected: %v", err)
	}
	if _, err := decoder.Write([]byte{'\n'}); err != nil {
		t.Fatalf("exact limit rejected: %v", err)
	}
	select {
	case frame := <-decoder.out:
		if frame.Type != subagentFrameReady {
			t.Fatalf("exact-limit frame = %+v", frame)
		}
	default:
		t.Fatal("exact-limit frame not delivered")
	}
	line[subagentMaxFrameBytes] = '\n'
	decoder = newSubagentFrames("worker-1")
	if _, err := decoder.Write(line[:subagentReadChunkSize]); err != nil {
		t.Fatal(err)
	}
	if _, err := decoder.Write(line[subagentReadChunkSize:]); !errors.Is(err, errSubagentProtocol) {
		t.Fatalf("fragmented oversize frame error = %v", err)
	}
	if len(decoder.buf) >= subagentMaxFrameBytes {
		t.Fatal("buffered oversized input before rejection")
	}
}

func BenchmarkSubagentReadFrames(b *testing.B) {
	answer := strings.Repeat("x", 512<<10)
	stream := bytes.Join([][]byte{
		mustEncode(b, subagentReadyFrame{Type: subagentFrameReady, Version: subagentProtocolVersion}),
		mustEncode(b, subagentAcceptedFrame{Type: subagentFrameAccepted, ID: "worker-1"}),
		mustEncode(b, subagentFinalFrame{Type: subagentFrameFinal, ID: "worker-1", Status: subagentStatusCompleted, Text: answer}),
	}, nil)
	b.SetBytes(int64(len(stream)))
	for b.Loop() {
		decoder := newSubagentFrames("worker-1")
		for rest := stream; len(rest) > 0; {
			n := min(len(rest), subagentReadChunkSize)
			if _, err := decoder.Write(rest[:n]); err != nil {
				b.Fatal(err)
			}
			rest = rest[n:]
		}
		decoder.finish(nil)
		var final subagentFrame
		for frame := range decoder.out {
			final = frame
		}
		if decoder.terminalErr() != io.EOF || final.Text != answer {
			b.Fatal("final answer did not round trip")
		}
	}
}

func mustEncode(t testing.TB, frame any) []byte {
	t.Helper()
	data, err := encodeSubagentFrame(frame)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func subagentCompletionSSE(content string) string {
	chunk, _ := json.Marshal(map[string]any{
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": content}, "finish_reason": "stop"}},
	})
	return "data: " + string(chunk) + "\n\ndata: [DONE]\n\n"
}

func subagentFinishReasonSSE(reason string) string {
	chunk, _ := json.Marshal(map[string]any{
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": reason}},
	})
	return "data: " + string(chunk) + "\n\ndata: [DONE]\n\n"
}

func subagentToolCallSSE(t *testing.T, id, name string, args map[string]any) string {
	t.Helper()
	arguments, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return subagentToolCallRawSSE(t, id, name, string(arguments))
}

func subagentToolCallRawSSE(t *testing.T, id, name, arguments string) string {
	t.Helper()
	start, err := json.Marshal(map[string]any{
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{map[string]any{
			"index": 0, "id": id, "type": "function", "function": map[string]any{"name": name, "arguments": arguments},
		}}}, "finish_reason": nil}},
	})
	if err != nil {
		t.Fatal(err)
	}
	finish, err := json.Marshal(map[string]any{
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return "data: " + string(start) + "\n\ndata: " + string(finish) + "\n\ndata: [DONE]\n\n"
}

func decodeSubagentOutput(t *testing.T, out []byte) ([]subagentFrame, error) {
	t.Helper()
	var frames []subagentFrame
	reader := bufio.NewReader(bytes.NewReader(out))
	for {
		line, err := readSubagentLine(reader, subagentMaxFrameBytes)
		if errors.Is(err, io.EOF) {
			return frames, nil
		}
		if err != nil {
			return frames, err
		}
		frame, err := decodeSubagentChildFrame(line)
		if err != nil {
			return frames, err
		}
		frames = append(frames, frame)
	}
}

func awaitSubagentWorker(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("worker did not settle")
		return nil
	}
}

func runSubagentWorkerRawInput(t *testing.T, raw []byte) ([]subagentFrame, error) {
	t.Helper()
	var out bytes.Buffer
	workerErr := runSubagentWorker(&rpcTransport{in: bytes.NewReader(raw), out: &out})
	frames, decodeErr := decodeSubagentOutput(t, out.Bytes())
	if decodeErr != nil {
		t.Fatalf("decode worker output: %v", decodeErr)
	}
	return frames, workerErr
}

func TestSubagentDeadline(t *testing.T) {
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, tc := range []struct {
		name string
		now  time.Time
		ms   int64
		want time.Time
	}{
		{"remaining from receipt", started.Add(10 * time.Second), 1500, started.Add(11*time.Second + 500*time.Millisecond)},
		{"cap from startup", started.Add(4 * time.Minute), int64(5 * time.Minute / time.Millisecond), started.Add(subagentMaxDeadline)},
		{"missing deadline uses cap", started.Add(2 * time.Second), 0, started.Add(subagentMaxDeadline)},
		{"negative deadline uses cap", started.Add(2 * time.Second), -1, started.Add(subagentMaxDeadline)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := subagentDeadline(started, tc.now, tc.ms); !got.Equal(tc.want) {
				t.Fatalf("subagentDeadline = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSubagentWorkerDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in, parent := io.Pipe()
		defer parent.Close()
		var out subagentDelayedAcceptance
		start := subagentTestStart("http://127.0.0.1:1/v1", "worker-expiry", 1000)
		encoded := mustEncode(t, start)
		go func() { _, _ = parent.Write(encoded) }()
		err := runSubagentWorker(&rpcTransport{in: in, out: &out, interruptIn: func() { _ = in.Close() }})
		if err == nil || err.Error() != "worker deadline exceeded" {
			t.Fatalf("expired worker error = %v", err)
		}
		frames, err := decodeSubagentOutput(t, out.Bytes())
		if err != nil || len(frames) != 3 || frames[2].Type != subagentFrameFinal || frames[2].Status != subagentStatusFailed || frames[2].Error != "worker deadline exceeded" {
			t.Fatalf("expired worker frames = %+v, %v", frames, err)
		}
	})
}

// Delay the accepted frame using the test's fake clock. Setup time must count
// toward the deadline even if no provider request has started yet.
type subagentDelayedAcceptance struct{ bytes.Buffer }

func (w *subagentDelayedAcceptance) Write(p []byte) (int, error) {
	if bytes.HasPrefix(p, []byte(`{"type":"accepted",`)) {
		<-time.After(2 * time.Second)
	}
	return w.Buffer.Write(p)
}

func TestSubagentWorkerStartupExpiryInterruptsInput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in, parent := io.Pipe()
		defer parent.Close()
		var out bytes.Buffer
		err := runSubagentWorker(&rpcTransport{in: in, out: &out, interruptIn: func() { _ = in.Close() }})
		if err == nil || err.Error() != "worker startup deadline exceeded" {
			t.Fatalf("startup expiry error = %v", err)
		}
		if _, err := io.WriteString(parent, "late start"); !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("parent write after startup expiry = %v, want closed pipe", err)
		}
		frames, err := decodeSubagentOutput(t, out.Bytes())
		if err != nil || len(frames) != 1 || frames[0].Type != subagentFrameReady {
			t.Fatalf("startup expiry frames = %+v, %v", frames, err)
		}
	})
}

func TestSubagentWorkerRejectsUnboundedOutput(t *testing.T) {
	var out subagentUnsupportedDeadlineWriter
	err := runSubagentWorker(&rpcTransport{in: strings.NewReader(""), out: &out})
	if !errors.Is(err, os.ErrNoDeadline) || out.Len() != 0 {
		t.Fatalf("worker with unavailable deadline returned %v and wrote %d bytes", err, out.Len())
	}
}

type subagentUnsupportedDeadlineWriter struct{ bytes.Buffer }

func (*subagentUnsupportedDeadlineWriter) SetWriteDeadline(time.Time) error { return os.ErrNoDeadline }

func TestSubagentWorkerCorruptInput(t *testing.T) {
	valid := subagentTestStart("http://127.0.0.1:1/v1", "worker-corrupt", 1000)
	validLine := string(mustEncode(t, valid))
	cases := []struct {
		name, input, want string
	}{
		{"empty input", "", "worker input closed before start"},
		{"incomplete line", strings.TrimSuffix(validLine, "\n"), "input stream ended inside a frame"},
		{"oversize line", strings.Repeat("a", subagentMaxFrameBytes) + "\n", "input frame exceeds limit"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			frames, err := runSubagentWorkerRawInput(t, []byte(tc.input))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("corrupt worker input returned %v, want %q", err, tc.want)
			}
			if len(frames) != 1 || frames[0].Type != subagentFrameReady {
				t.Fatalf("corrupt input frames = %+v", frames)
			}
		})
	}
}

func TestSubagentWorkerTrailingInput(t *testing.T) {
	for _, registerFirst := range []bool{true, false} {
		name := "stop before cancellation registration"
		if registerFirst {
			name = "stop after cancellation registration"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				in, parent := io.Pipe()
				defer parent.Close()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				stop := &subagentWorkerStop{}
				if registerFirst {
					stop.setCancel(cancel)
				}
				start := subagentTestStart("http://127.0.0.1:1/v1", "worker-trailing", 1000)
				gotStart := make(chan subagentStartResult, 1)
				go readSubagentInput(in, gotStart, stop)
				if _, err := parent.Write(mustEncode(t, start)); err != nil {
					t.Fatal(err)
				}
				if result := <-gotStart; result.err != nil || result.start.ID != start.ID {
					t.Fatalf("worker rejected valid start: %v", result.err)
				}
				// Keep the pipe open and leave the second line incomplete.
				if _, err := io.WriteString(parent, "{"); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if status, reason := stop.state(); status != subagentStatusFailed || !strings.Contains(reason, "unexpected input after start") {
					t.Fatalf("trailing byte settled as %q: %q", status, reason)
				}
				if !registerFirst {
					stop.setCancel(cancel)
				}
				if !errors.Is(ctx.Err(), context.Canceled) {
					t.Fatal("trailing input did not cancel the worker context")
				}
			})
		})
	}
}

func TestSubagentStartWriteTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		link := newSubagentLink("worker-unresponsive")
		frame := []byte("start\n")
		started := time.Now()
		err := link.writeStart(t.Context(), frame)
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) != rpcFrameTimeout {
			t.Fatalf("stalled start write = %v after %v", err, time.Since(started))
		}
	})
}

func TestSubagentWorkerLaunchValidation(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	start := subagentTestStart("http://127.0.0.1:1/v1", "worker-invalid", 1000)
	for _, spec := range []subagentLaunchSpec{
		{Executable: "relative-worker", Dir: t.TempDir(), Start: start},
		{Executable: exe, Dir: "relative-work", Start: start},
		{Executable: exe, Dir: t.TempDir(), Start: subagentStart{Type: subagentFrameStart}},
	} {
		if proc, err := launchSubagentWorker(t.Context(), spec); err == nil || proc != nil {
			t.Errorf("invalid launch spec accepted: %+v", spec)
		}
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if proc, err := launchSubagentWorker(canceled, subagentLaunchSpec{Executable: exe, Dir: t.TempDir(), Start: start}); !errors.Is(err, context.Canceled) || proc != nil {
		t.Errorf("canceled launch = %v, %v", proc, err)
	}
}

func TestSubagentWorkerReportHandler(t *testing.T) {
	var out bytes.Buffer
	stop := &subagentWorkerStop{}
	worker := &subagentWorker{id: "worker-report", language: config.LanguageEnglish, writer: &subagentFrameWriter{w: &out}, stop: stop}
	result := tools.Result{}
	for _, args := range []map[string]any{
		{"text": " "},
		{"text": "finding", "extra": true},
		{"text": 42},
		{},
	} {
		result := worker.report(t.Context(), tools.Invocation{Arguments: args})
		if !result.IsError || len(result.Content) != 1 || !strings.Contains(result.Content[0].Text, "Invalid report") {
			t.Errorf("invalid report args %v = %+v", args, result)
		}
	}
	if out.Len() != 0 {
		t.Fatal("invalid arguments emitted a report")
	}
	chinese := &subagentWorker{id: "worker-report", language: config.LanguageChinese, writer: &subagentFrameWriter{w: &out}, stop: stop}
	result = chinese.report(t.Context(), tools.Invocation{Arguments: map[string]any{"text": "发现"}})
	if result.IsError || len(result.Content) != 1 || result.Content[0].Text != "报告已发送给父代理。" {
		t.Fatalf("Chinese report result = %+v", result)
	}
	if status, _ := stop.state(); status != "" {
		t.Fatalf("valid report changed stop state: %s", status)
	}
	stop = &subagentWorkerStop{}
	brokenWriter := &subagentWorker{id: "worker-report", language: config.LanguageEnglish, writer: &subagentFrameWriter{w: errWriter{}}, stop: stop}
	result = brokenWriter.report(t.Context(), tools.Invocation{Arguments: map[string]any{"text": "finding"}})
	status, reason := stop.state()
	if !result.IsError || status != subagentStatusFailed || reason != "report frame could not be sent" {
		t.Fatalf("broken report result = %+v stop=%s/%s", result, status, reason)
	}
}

type errWriter struct{}

func (errWriter) Write([]byte) (int, error) { return 0, errors.New("synthetic write failure") }

func TestSubagentClientDisablesProxy(t *testing.T) {
	client, err := newSubagentCompletionsClient("http://127.0.0.1:1/v1")
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdle()
	transport, ok := client.HTTP.Transport.(*http.Transport)
	if !ok || transport == http.DefaultTransport || transport.Proxy != nil {
		t.Fatal("worker client must have its own transport with no proxy")
	}
}

func TestSubagentWorkerSections(t *testing.T) {
	start := subagentTestStart("http://127.0.0.1:1/v1", "worker-prompt", 1000)
	start.Language = config.LanguageChinese
	sections := subagentWorkerSections("/workspace/project", start)
	var names []string
	var joined strings.Builder
	for _, section := range sections {
		names = append(names, section.Name)
		joined.WriteString(section.Body)
		joined.WriteByte('\n')
	}
	if len(names) < 4 || names[0] != "preamble" || names[len(names)-1] != "role" {
		t.Fatalf("worker sections = %v", names)
	}
	for _, marker := range []string{"隔离 Psi 进程", "不要以任何方式启动另一个 Psi 子代理", "role instructions marker", "context file marker", "/workspace/project"} {
		if !strings.Contains(joined.String(), marker) {
			t.Errorf("worker prompt missing %q: %s", marker, joined.String())
		}
	}
}
