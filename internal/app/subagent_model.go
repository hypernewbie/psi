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
	"github.com/hypernewbie/psi/internal/providerregistry"
)

func validSubagentID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for i, c := range id {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case i > 0 && (c == '-' || c == '_' || c == '.'):
		default:
			return false
		}
	}
	return true
}

// validateSubagentModelRoute checks the effective model and its provider before
// any credential lookup. A worker may use only a keyless local Completions route.
func validateSubagentModelRoute(providerID string, m config.ModelMeta, configured config.ProviderMeta, thinking string) (provider.ModelMeta, error) {
	if !validSubagentID(providerID) {
		return provider.ModelMeta{}, errors.New("worker model provider ID is invalid")
	}
	if m.ID == "" || strings.TrimSpace(m.ID) != m.ID {
		return provider.ModelMeta{}, errors.New("worker model ID is invalid")
	}
	// Match host model selection even when the supplied metadata claims otherwise.
	_, builtin := providerregistry.Lookup(providerID)
	if builtin || !m.Custom || m.API != "openai-completions" {
		return provider.ModelMeta{}, errors.New("worker requires a custom openai-completions model")
	}
	if m.ContextWindow <= 0 || m.MaxTokens <= 0 {
		return provider.ModelMeta{}, errors.New("worker model context window and max tokens must be positive")
	}
	if err := validateSubagentLoopbackURL(m.BaseURL); err != nil {
		return provider.ModelMeta{}, err
	}
	if m.APIKey != "" || len(m.Headers) != 0 || len(configured.Headers) != 0 {
		return provider.ModelMeta{}, errors.New("worker route must not declare credentials or headers")
	}
	// The host policy checks both authHeader flags and distinguishes a blank
	// provider key from an omitted one.
	input, allowMissing := apiKeyPolicy(providerID, m, configured)
	if !allowMissing || input.Present {
		return provider.ModelMeta{}, errors.New("worker route requires a keyless provider")
	}
	if !slices.Contains(provider.ValidLevels, thinking) {
		return provider.ModelMeta{}, errors.New("worker thinking level is invalid")
	}
	for level := range m.ThinkingLevelMap {
		if !slices.Contains(provider.ValidLevels, level) {
			return provider.ModelMeta{}, errors.New("worker model has an unknown thinking level")
		}
	}
	// The Completions adapter accepts but does not inspect this unused flag.
	// Do not let arbitrary JSON pass through it as model metadata.
	const affinity = "sendSessionAffinityHeaders"
	if _, isBool, present := m.Compat.Bool(affinity); present && !isBool && !m.Compat.IsNull(affinity) {
		return provider.ModelMeta{}, errors.New("worker model session affinity flag is invalid")
	}
	model := providerModel(providerID, m)
	model.AllowMissingAPIKey = allowMissing
	level := provider.ClampThinkingLevel(model, thinking)
	if _, err := provider.BuildRequest(provider.Request{Model: model, Thinking: level}); err != nil {
		// Provider errors can quote rejected metadata.
		return provider.ModelMeta{}, errors.New("worker model request is invalid")
	}
	return model, nil
}

func validateSubagentLoopbackURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || strings.TrimSpace(raw) != raw || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("worker model requires an HTTP or HTTPS URL")
	}
	// Even an empty query or fragment absorbs the path the client appends.
	if u.User != nil || strings.ContainsAny(raw, "?#") {
		return errors.New("worker model URL must not contain credentials, a query or a fragment")
	}
	if ip := net.ParseIP(u.Hostname()); ip == nil || !ip.IsLoopback() {
		return errors.New("worker model URL requires a numeric loopback address")
	}
	if port := u.Port(); port != "" || strings.HasSuffix(u.Host, ":") {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil || number == 0 {
			return errors.New("worker model URL port is invalid")
		}
	}
	return nil
}

// Use the validated route without inheriting proxy settings, credentials or
// retries. A redirect could take the task outside the approved loopback route.
func newSubagentCompletionsClient(model provider.ModelMeta) (*provider.CompletionsClient, error) {
	if err := validateSubagentLoopbackURL(model.BaseURL); err != nil {
		return nil, err
	}
	client := provider.NewCompletionsClient(model.BaseURL, "", 0, 0)
	transport, ok := client.HTTP.Transport.(*http.Transport)
	if !ok {
		return nil, errors.New("unexpected worker HTTP transport")
	}
	// The provider constructor owns a clone of the default transport.
	transport.Proxy = nil
	client.HTTP.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return client, nil
}
