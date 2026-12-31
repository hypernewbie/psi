package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/config"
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
