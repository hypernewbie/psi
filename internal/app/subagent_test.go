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
	if _, err := validateSubagentStart(valid); err != nil {
		t.Fatalf("valid start rejected: %v", err)
	}
	for _, base := range []string{"https://127.0.0.1:8443/v1", "http://[::1]:8080/v1"} {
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
		{"excess deadline", func(s *subagentStart) { s.DeadlineMs = int64(subagentMaxDeadline/time.Millisecond) + 1 }},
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
		{"remote host", func(s *subagentStart) { s.Model.BaseURL = "https://example.com/v1" }},
		{"hostname", func(s *subagentStart) { s.Model.BaseURL = "http://localhost:1234/v1" }},
		{"remote port", func(s *subagentStart) { s.Model.BaseURL = "http://127.0.0.1.evil.test:1234/v1" }},
		{"zero port", func(s *subagentStart) { s.Model.BaseURL = "http://127.0.0.1:0/v1" }},
		{"bad port", func(s *subagentStart) { s.Model.BaseURL = "http://127.0.0.1:99999/v1" }},
		{"userinfo", func(s *subagentStart) { s.Model.BaseURL = "http://user:pass@127.0.0.1/v1" }},
		{"query", func(s *subagentStart) { s.Model.BaseURL = "http://127.0.0.1/v1?secret=1" }},
		{"fragment", func(s *subagentStart) { s.Model.BaseURL = "http://127.0.0.1/v1#fragment" }},
		{"scheme", func(s *subagentStart) { s.Model.BaseURL = "ftp://127.0.0.1/v1" }},
		{"opaque", func(s *subagentStart) { s.Model.BaseURL = "http:127.0.0.1/v1" }},
		{"thinking", func(s *subagentStart) { s.Thinking = "turbo" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			candidate := valid
			candidate.Model = valid.Model
			candidate.Context = append([]subagentContextFile(nil), valid.Context...)
			tc.mutate(&candidate)
			if _, err := validateSubagentStart(candidate); err == nil {
				t.Fatalf("invalid start was accepted: %+v", candidate)
			}
		})
	}
}

func TestSubagentStartRejectsUnknownSecretFields(t *testing.T) {
	start := subagentTestStart("http://127.0.0.1:12345/v1", "worker-1", 1000)
	encoded, err := json.Marshal(start)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"apiKey", "headers", "authHeader", "parentHistory"} {
		withField := map[string]json.RawMessage{}
		if err := json.Unmarshal(encoded, &withField); err != nil {
			t.Fatal(err)
		}
		withField[field] = json.RawMessage(`"secret-sentinel"`)
		payload, err := json.Marshal(withField)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := decodeSubagentStartLine(append(payload, '\n')); err == nil {
			t.Errorf("start frame accepted unknown field %q", field)
		}
	}
}

func TestSubagentHostStartModelFrom(t *testing.T) {
	baseMeta := func() config.ModelMeta {
		return config.ModelMeta{ID: "m", API: "openai-completions", BaseURL: "http://127.0.0.1:12345/v1", ContextWindow: 1000, MaxTokens: 100, Custom: true}
	}
	baseProvider := func() config.ProviderMeta {
		return config.ProviderMeta{API: "openai-completions", BaseURL: "http://127.0.0.1:12345/v1"}
	}
	model, err := subagentStartModelFrom("local-openai", baseMeta(), baseProvider())
	if err != nil {
		t.Fatalf("valid host model rejected: %v", err)
	}
	if model.Provider != "local-openai" || model.ID != "m" || model.API != "openai-completions" || !model.Custom || model.BaseURL != "http://127.0.0.1:12345/v1" {
		t.Fatalf("host model metadata = %+v", model)
	}
	cases := []struct {
		name   string
		mutate func(*config.ModelMeta, *config.ProviderMeta)
	}{
		{"builtin model", func(m *config.ModelMeta, _ *config.ProviderMeta) { m.Custom = false }},
		{"model API", func(m *config.ModelMeta, _ *config.ProviderMeta) { m.API = "anthropic-messages" }},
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
		{"hostname", func(m *config.ModelMeta, _ *config.ProviderMeta) { m.BaseURL = "http://localhost:12345/v1" }},
		{"remote", func(m *config.ModelMeta, _ *config.ProviderMeta) { m.BaseURL = "https://example.com/v1" }},
		{"userinfo", func(m *config.ModelMeta, _ *config.ProviderMeta) { m.BaseURL = "http://user:pass@127.0.0.1:1/v1" }},
		{"query", func(m *config.ModelMeta, _ *config.ProviderMeta) { m.BaseURL = "http://127.0.0.1:1/v1?q=1" }},
		{"context window", func(m *config.ModelMeta, _ *config.ProviderMeta) { m.ContextWindow = 0 }},
		{"max tokens", func(m *config.ModelMeta, _ *config.ProviderMeta) { m.MaxTokens = 0 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			meta, provider := baseMeta(), baseProvider()
			tc.mutate(&meta, &provider)
			if _, err := subagentStartModelFrom("local-openai", meta, provider); err == nil {
				t.Fatal("unsupported host model was accepted")
			}
		})
	}
	if _, err := subagentStartModelFrom("bad provider", baseMeta(), baseProvider()); err == nil {
		t.Fatal("invalid provider ID was accepted")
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

func TestSubagentProtocolDecoding(t *testing.T) {
	start := subagentTestStart("http://127.0.0.1:12345/v1", "worker-1", 1000)
	encoded, err := encodeSubagentFrame(start)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := decodeSubagentStartLine(encoded); err != nil {
		t.Fatalf("valid start rejected: %v", err)
	}
	if !bytes.Contains(encoded, []byte(`"policy":{"tools":[]}`)) {
		t.Fatalf("encoded start lacks explicit empty tool policy: %s", encoded)
	}
	raw := bytes.TrimSuffix(encoded, []byte("\n"))
	if _, _, err := decodeSubagentStartLine(raw); err == nil {
		t.Fatal("missing newline was accepted")
	}
	invalidUTF8 := bytes.Replace(encoded, []byte(`"task":"`), []byte("\"task\":\"\xff"), 1)
	if _, _, err := decodeSubagentStartLine(invalidUTF8); !errors.Is(err, errSubagentProtocol) {
		t.Fatalf("invalid UTF-8 error = %v, want protocol error", err)
	}
	startText := strings.TrimSuffix(string(encoded), "\n")
	for name, line := range map[string]string{
		"malformed JSON":    "{\"type\":\"start\"\n",
		"wrong type":        strings.Replace(startText, `"type":"start"`, `"type":"report"`, 1) + "\n",
		"wrong version":     strings.Replace(startText, `"version":1`, `"version":2`, 1) + "\n",
		"duplicate key":     strings.Replace(startText, `"type":"start"`, `"type":"start","type":"start"`, 1) + "\n",
		"null tool policy":  strings.Replace(startText, `"policy":{"tools":[]}`, `"policy":{"tools":null}`, 1) + "\n",
		"invalid unicode":   strings.Replace(startText, `"task":"`, `"task":"\ud800`, 1) + "\n",
		"trailing document": startText + " {}\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := decodeSubagentStartLine([]byte(line)); err == nil {
				t.Fatal("corrupt start line was accepted")
			}
		})
	}

	ready, _ := encodeSubagentFrame(subagentReadyFrame{Type: subagentFrameReady, Version: subagentProtocolVersion})
	accepted, _ := encodeSubagentFrame(subagentAcceptedFrame{Type: subagentFrameAccepted, ID: "worker-1"})
	report, _ := encodeSubagentFrame(subagentReportFrame{Type: subagentFrameReport, ID: "worker-1", Text: "finding"})
	final, _ := encodeSubagentFrame(subagentFinalFrame{Type: subagentFrameFinal, ID: "worker-1", Status: subagentStatusCompleted, Text: "answer"})
	stream := newSubagentFrames("worker-1")
	var input bytes.Buffer
	if _, err := stream.Write(ready[:5]); err != nil {
		t.Fatalf("ready prefix: %v", err)
	}
	input.Write(ready[5:])
	input.Write(accepted)
	input.Write(report)
	input.Write(final)
	if _, err := stream.Write(input.Bytes()); err != nil {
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

	t.Run("incomplete frame", func(t *testing.T) {
		decoder := newSubagentFrames("worker-1")
		if _, err := decoder.Write([]byte(`{"type":"ready"`)); err != nil {
			t.Fatal(err)
		}
		decoder.finish(io.EOF)
		for range decoder.out {
		}
		if err := decoder.terminalErr(); err == nil || errors.Is(err, io.EOF) {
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
		for range decoder.out {
		}
		if err := decoder.terminalErr(); err == nil || errors.Is(err, io.EOF) {
			t.Fatalf("clean EOF before final terminal error = %v", err)
		}
	})

	t.Run("queue overflow", func(t *testing.T) {
		decoder := newSubagentFrames("worker-1")
		var burst bytes.Buffer
		burst.Write(ready)
		burst.Write(accepted)
		for i := 0; i < cap(decoder.out)+1; i++ {
			burst.Write(mustEncode(t, subagentReportFrame{Type: subagentFrameReport, ID: "worker-1", Text: "finding"}))
		}
		if _, err := decoder.Write(burst.Bytes()); err == nil {
			t.Fatal("bounded frame queue overflow was accepted")
		}
	})

	t.Run("encoder limit", func(t *testing.T) {
		if _, err := encodeSubagentFrame(subagentReportFrame{Type: subagentFrameReport, ID: "worker-1", Text: strings.Repeat("a", subagentMaxFrameBytes)}); !errors.Is(err, errSubagentFrameTooLarge) {
			t.Fatalf("oversize encode error = %v", err)
		}
	})
}

func mustEncode(t *testing.T, frame any) []byte {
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
