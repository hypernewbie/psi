package app

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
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
		{"non-loopback IP", func(s *subagentStart) { s.Model.BaseURL = "http://192.0.2.1:1234/v1" }},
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

func mustEncode(t testing.TB, frame any) []byte {
	t.Helper()
	data, err := encodeSubagentFrame(frame)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
