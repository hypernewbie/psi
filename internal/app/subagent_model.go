package app

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
)

// subagentRoute is the validated worker route. The provider model carries the
// derived keyless permission; credentials and headers never travel.
type subagentRoute struct {
	model provider.ModelMeta
}

func (m subagentStartModel) configModel() config.ModelMeta {
	return config.ModelMeta{
		Compat:           m.Compat,
		ID:               m.ID,
		API:              m.API,
		BaseURL:          m.BaseURL,
		ContextWindow:    m.ContextWindow,
		MaxTokens:        m.MaxTokens,
		Reasoning:        m.Reasoning,
		InputImage:       m.InputImage,
		ThinkingLevelMap: m.ThinkingLevelMap,
		Custom:           m.Custom,
	}
}

// validateSubagentModelRoute enforces the temporary MVP route: a custom
// openai-completions model on a numeric loopback URL whose keyless policy is
// approved by the same helper the host uses.
func validateSubagentModelRoute(m subagentStartModel) (subagentRoute, error) {
	if !validSubagentID(m.Provider) {
		return subagentRoute{}, errors.New("model provider ID is invalid")
	}
	if m.ID == "" || strings.TrimSpace(m.ID) != m.ID {
		return subagentRoute{}, errors.New("model ID is invalid")
	}
	if !m.Custom {
		return subagentRoute{}, errors.New("worker model must be a custom provider model")
	}
	if m.API != "openai-completions" {
		return subagentRoute{}, errors.New("worker model API must be openai-completions")
	}
	if m.ContextWindow <= 0 || m.MaxTokens <= 0 {
		return subagentRoute{}, errors.New("worker model context window and max tokens must be positive")
	}
	if err := validateSubagentLoopbackURL(m.BaseURL); err != nil {
		return subagentRoute{}, err
	}
	meta := m.configModel()
	input, allowMissing := apiKeyPolicy(m.Provider, meta, config.ProviderMeta{})
	if !input.Strict || !allowMissing || input.Present || input.Value != "" {
		return subagentRoute{}, errors.New("worker model route requires an approved keyless policy")
	}
	model := providerModel(m.Provider, meta)
	model.AllowMissingAPIKey = allowMissing
	return subagentRoute{model: model}, nil
}

// subagentStartModelFrom validates a configured host model for the temporary
// keyless loopback worker scope. The returned metadata contains no
// credentials, headers or other provider fields.
func subagentStartModelFrom(providerID string, meta config.ModelMeta, configured config.ProviderMeta) (subagentStartModel, error) {
	if !meta.Custom {
		return subagentStartModel{}, errors.New("worker model must come from a custom provider")
	}
	if meta.API != "openai-completions" {
		return subagentStartModel{}, errors.New("worker model API must be openai-completions")
	}
	if meta.AuthHeader || meta.APIKey != "" || len(meta.Headers) > 0 {
		return subagentStartModel{}, errors.New("worker model must not declare credentials or headers")
	}
	if configured.AuthHeader || configured.APIKey != "" || configured.APIKeyPresent || len(configured.Headers) > 0 {
		return subagentStartModel{}, errors.New("worker provider must not declare credentials or headers")
	}
	input, allowMissing := apiKeyPolicy(providerID, meta, configured)
	if !input.Strict || !allowMissing || input.Present || input.Value != "" {
		return subagentStartModel{}, errors.New("worker route keyless policy is not approved")
	}
	m := subagentStartModel{
		Provider:         providerID,
		ID:               meta.ID,
		API:              meta.API,
		BaseURL:          meta.BaseURL,
		ContextWindow:    meta.ContextWindow,
		MaxTokens:        meta.MaxTokens,
		Reasoning:        meta.Reasoning,
		InputImage:       meta.InputImage,
		ThinkingLevelMap: meta.ThinkingLevelMap,
		Compat:           meta.Compat,
		Custom:           meta.Custom,
	}
	if _, err := validateSubagentModelRoute(m); err != nil {
		return subagentStartModel{}, err
	}
	return m, nil
}

func validateSubagentLoopbackURL(raw string) error {
	if raw == "" || strings.TrimSpace(raw) != raw {
		return errors.New("worker model base URL must be a trimmed non-empty URL")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return errors.New("worker model base URL is invalid")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return errors.New("worker model base URL must use http or https")
	}
	if parsed.Opaque != "" || parsed.User != nil {
		return errors.New("worker model base URL must not contain credentials or an opaque form")
	}
	if parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return errors.New("worker model base URL must not contain a query or fragment")
	}
	host := parsed.Hostname()
	if host == "" {
		return errors.New("worker model base URL requires a host")
	}
	if port := parsed.Port(); port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number <= 0 || number > 65535 {
			return errors.New("worker model base URL port is invalid")
		}
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return errors.New("worker model base URL must use a numeric loopback address")
	}
	return nil
}

// newSubagentCompletionsClient builds a worker provider client with no key,
// headers, redirects or proxy and with both retry budgets disabled.
func newSubagentCompletionsClient(baseURL string) (*provider.CompletionsClient, error) {
	client := provider.NewCompletionsClient(baseURL, "", 0, 0)
	client.Headers = nil
	client.SessionID = ""
	transport, ok := client.HTTP.Transport.(*http.Transport)
	if !ok {
		return nil, errors.New("unexpected worker HTTP transport")
	}
	cloned := transport.Clone()
	cloned.Proxy = nil
	client.HTTP.Transport = cloned
	client.HTTP.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return client, nil
}
