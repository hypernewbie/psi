package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
)

func subagentTestClient(t *testing.T, baseURL string) (*provider.CompletionsClient, provider.ModelMeta) {
	t.Helper()
	models := writeOptionalKeyModels(t, t.TempDir(), baseURL, "")
	meta, err := models.SelectModel("local-openai", "qwen2.5-coder")
	if err != nil {
		t.Fatal(err)
	}
	model, err := validateSubagentModelRoute("local-openai", meta, models.Providers["local-openai"], "off")
	if err != nil {
		t.Fatal(err)
	}
	client, err := newSubagentCompletionsClient(model)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdle)
	return client, model
}

func TestSubagentKeylessCompletions(t *testing.T) {
	var gotAuth atomic.Bool
	var requests atomic.Int64
	server := newOptionalKeyServer(t, &gotAuth, &requests)
	client, model := subagentTestClient(t, server.URL+"/v1")
	// A loopback request alone cannot detect ProxyFromEnvironment: it normally
	// bypasses loopback even if a proxy is configured.
	transport, ok := client.HTTP.Transport.(*http.Transport)
	if !ok || transport == http.DefaultTransport || transport.Proxy != nil {
		t.Fatal("worker must use a private transport without a proxy")
	}
	response, err := client.Send(t.Context(), provider.Request{Model: model, Thinking: "off"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if response.Text != "keyless" || requests.Load() != 1 || gotAuth.Load() {
		t.Fatal("expected one keyless completion without an Authorization header")
	}
}

func TestSubagentNoRedirectOrRetry(t *testing.T) {
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if requests.Add(1) != 1 {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if status == http.StatusTemporaryRedirect {
					w.Header().Set("Location", "/elsewhere")
				}
				w.WriteHeader(status)
			}))
			t.Cleanup(server.Close)
			client, model := subagentTestClient(t, server.URL)
			_, err := client.Send(t.Context(), provider.Request{Model: model}, nil)
			var failure *provider.ProviderError
			if !errors.As(err, &failure) || failure.Status != status || requests.Load() != 1 {
				t.Fatalf("expected one request and status %d, got %d requests and %v", status, requests.Load(), err)
			}
		})
	}
}

func TestSubagentLoopbackURL(t *testing.T) {
	for _, raw := range []string{"http://127.0.0.1/v1%23local", "https://127.0.0.1:8443/v1", "http://[::1]:8080/v1"} {
		if err := validateSubagentLoopbackURL(raw); err != nil {
			t.Errorf("loopback URL %q rejected: %v", raw, err)
		}
	}
	for _, raw := range []string{
		"http://192.0.2.1/v1", "http://[2001:db8::1]/v1", "http://localhost/v1", "http://127.0.0.1.example.test/v1",
		"http://127.0.0.1:/v1", "http://127.0.0.1:0/v1", "http://127.0.0.1:65536/v1",
		"http://user:pass@127.0.0.1/v1", "http://127.0.0.1/v1?query", "http://127.0.0.1/v1?",
		"http://127.0.0.1/v1#fragment", "http://127.0.0.1/v1#", "http://127.0.0.1/v1 ",
		"ftp://127.0.0.1/v1", "http:127.0.0.1/v1", "http://[::1",
	} {
		if err := validateSubagentLoopbackURL(raw); err == nil {
			t.Errorf("accepted invalid worker URL %q", raw)
		}
	}
}

func TestSubagentModelRoute(t *testing.T) {
	base := config.ModelMeta{ID: "m", API: "openai-completions", BaseURL: "http://127.0.0.1/v1", ContextWindow: 1000, MaxTokens: 100, Custom: true}
	const sentinel = "synthetic-sentinel"
	effort := "none"
	base.Reasoning = true
	base.ThinkingLevelMap = map[string]*string{"off": &effort}
	base.Compat = config.ModelCompat{"supportsStore": json.RawMessage(`true`), "sendSessionAffinityHeaders": json.RawMessage(`false`)}
	model, err := validateSubagentModelRoute("local-openai", base, config.ProviderMeta{}, "off")
	if err != nil {
		t.Fatal(err)
	}
	request, err := provider.BuildRequest(provider.Request{Model: model, Thinking: "off"})
	if err != nil || request["reasoning_effort"] != effort || request["store"] != false {
		t.Fatalf("worker request lost the configured effort or store option: %v", err)
	}
	if _, err := validateSubagentModelRoute("deepseek", base, config.ProviderMeta{}, "off"); err == nil {
		t.Error("accepted a built-in provider marked as custom")
	}
	if _, err := validateSubagentModelRoute("bad id", base, config.ProviderMeta{}, "off"); err == nil {
		t.Error("accepted an invalid provider ID")
	}
	if _, err := validateSubagentModelRoute("local-openai", base, config.ProviderMeta{}, "turbo"); err == nil {
		t.Error("accepted an invalid thinking level")
	}
	for _, tc := range []struct {
		name   string
		mutate func(*config.ModelMeta, *config.ProviderMeta)
	}{
		{"builtin model", func(m *config.ModelMeta, _ *config.ProviderMeta) { m.Custom = false }},
		{"model API", func(m *config.ModelMeta, _ *config.ProviderMeta) { m.API = "anthropic-messages" }},
		{"model ID", func(m *config.ModelMeta, _ *config.ProviderMeta) { m.ID = " m" }},
		{"context window", func(m *config.ModelMeta, _ *config.ProviderMeta) { m.ContextWindow = 0 }},
		{"max tokens", func(m *config.ModelMeta, _ *config.ProviderMeta) { m.MaxTokens = 0 }},
		{"remote", func(m *config.ModelMeta, _ *config.ProviderMeta) { m.BaseURL = "https://example.com/v1" }},
		{"model key", func(m *config.ModelMeta, _ *config.ProviderMeta) { m.APIKey = sentinel }},
		{"model auth header", func(m *config.ModelMeta, _ *config.ProviderMeta) { m.AuthHeader = true }},
		{"model headers", func(m *config.ModelMeta, _ *config.ProviderMeta) { m.Headers = map[string]string{"X-Test": sentinel} }},
		{"provider key", func(_ *config.ModelMeta, p *config.ProviderMeta) { p.APIKey = sentinel }},
		{"provider blank key", func(_ *config.ModelMeta, p *config.ProviderMeta) { p.APIKeyPresent = true }},
		{"provider auth header", func(_ *config.ModelMeta, p *config.ProviderMeta) { p.AuthHeader = true }},
		{"provider headers", func(_ *config.ModelMeta, p *config.ProviderMeta) { p.Headers = map[string]string{"X-Test": sentinel} }},
		{"unknown level", func(m *config.ModelMeta, _ *config.ProviderMeta) {
			m.ThinkingLevelMap = map[string]*string{"apiKey": &effort}
		}},
		{"unknown option", func(m *config.ModelMeta, _ *config.ProviderMeta) {
			m.Compat = config.ModelCompat{"headers": json.RawMessage(`{}`)}
		}},
		{"invalid value", func(m *config.ModelMeta, _ *config.ProviderMeta) {
			m.Compat = config.ModelCompat{"maxTokensField": json.RawMessage(`"synthetic-sentinel"`)}
		}},
		{"nested option", func(m *config.ModelMeta, _ *config.ProviderMeta) {
			m.Compat = config.ModelCompat{"sendSessionAffinityHeaders": json.RawMessage(`{"apiKey":"synthetic-sentinel"}`)}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			meta, configured := base, config.ProviderMeta{}
			tc.mutate(&meta, &configured)
			_, err := validateSubagentModelRoute("local-openai", meta, configured, "off")
			if err == nil || strings.Contains(err.Error(), sentinel) {
				t.Fatal("expected rejection without echoing metadata")
			}
		})
	}
}
