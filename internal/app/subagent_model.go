package app

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
)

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
// approved by the same helper the host uses. The returned model carries the
// derived keyless permission, but no credentials or headers.
func validateSubagentModelRoute(providerID string, m config.ModelMeta, configured config.ProviderMeta, thinking string) (provider.ModelMeta, error) {
	if !validSubagentID(providerID) {
		return provider.ModelMeta{}, errors.New("model provider ID is invalid")
	}
	if m.ID == "" || strings.TrimSpace(m.ID) != m.ID {
		return provider.ModelMeta{}, errors.New("model ID is invalid")
	}
	if !m.Custom {
		return provider.ModelMeta{}, errors.New("worker model must be a custom provider model")
	}
	if m.API != "openai-completions" {
		return provider.ModelMeta{}, errors.New("worker model API must be openai-completions")
	}
	if m.ContextWindow <= 0 || m.MaxTokens <= 0 {
		return provider.ModelMeta{}, errors.New("worker model context window and max tokens must be positive")
	}
	if err := validateSubagentLoopbackURL(m.BaseURL); err != nil {
		return provider.ModelMeta{}, err
	}
	for level := range m.ThinkingLevelMap {
		if !slices.Contains(provider.ValidLevels, level) {
			return provider.ModelMeta{}, errors.New("worker model has an unknown thinking level")
		}
	}
	// BuildRequest validates the completions options except this unused flag.
	const affinity = "sendSessionAffinityHeaders"
	if _, present := m.Compat.Raw(affinity); present && !m.Compat.IsNull(affinity) {
		if _, valid, _ := m.Compat.Bool(affinity); !valid {
			return provider.ModelMeta{}, errors.New("worker model session affinity flag is invalid")
		}
	}
	if m.APIKey != "" || len(m.Headers) != 0 || len(configured.Headers) != 0 {
		return provider.ModelMeta{}, errors.New("worker route must not declare credentials or headers")
	}
	// Policy checks both authHeader flags and distinguishes an omitted provider key from a blank one.
	input, allowMissing := apiKeyPolicy(providerID, m, configured)
	if !input.Strict || !allowMissing || input.Present {
		return provider.ModelMeta{}, errors.New("worker model route requires an approved keyless policy")
	}
	model := providerModel(providerID, m)
	model.AllowMissingAPIKey = allowMissing
	level := provider.ClampThinkingLevel(model, thinking)
	if _, err := provider.BuildRequest(provider.Request{Model: model, Thinking: level}); err != nil {
		// Provider errors can quote untrusted metadata from the frame.
		return provider.ModelMeta{}, errors.New("worker model request is invalid")
	}
	return model, nil
}

// subagentStartModelFrom validates a configured host model for the temporary
// keyless loopback worker scope. The returned metadata contains no
// credentials, headers or other provider fields.
func subagentStartModelFrom(providerID string, meta config.ModelMeta, configured config.ProviderMeta) (subagentStartModel, error) {
	// Validate before export. The start frame supplies the actual thinking level.
	if _, err := validateSubagentModelRoute(providerID, meta, configured, "off"); err != nil {
		return subagentStartModel{}, err
	}
	return subagentStartModel{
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
	}, nil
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
	// An empty fragment still absorbs the request path appended by the client.
	if parsed.RawQuery != "" || parsed.ForceQuery || strings.Contains(raw, "#") {
		return errors.New("worker model base URL must not contain a query or fragment")
	}
	host := parsed.Hostname()
	if host == "" {
		return errors.New("worker model base URL requires a host")
	}
	if port := parsed.Port(); port != "" || strings.HasSuffix(parsed.Host, ":") {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil || number == 0 {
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
	transport, ok := client.HTTP.Transport.(*http.Transport)
	if !ok {
		return nil, errors.New("unexpected worker HTTP transport")
	}
	// The provider constructor already owns a clone of the default transport.
	transport.Proxy = nil
	client.HTTP.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return client, nil
}
