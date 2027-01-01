package app

import (
	"errors"
	"strings"

	"github.com/hypernewbie/psi/internal/provider"
)

func subagentStartModelFrom(model provider.ModelMeta) subagentStartModel {
	return subagentStartModel{
		Provider: model.ProviderID(), ID: model.ID, API: model.API,
		ContextWindow: model.ContextWindow, MaxTokens: model.MaxTokens,
	}
}

func (m subagentStartModel) workerModel() (provider.ModelMeta, error) {
	if !validSubagentID(m.Provider) || m.ID == "" || strings.TrimSpace(m.ID) != m.ID {
		return provider.ModelMeta{}, errors.New("invalid worker model identity")
	}
	switch m.API {
	case "anthropic-messages", "openai-completions", "google-generative-ai", "openai-responses", "openai-codex-responses", "mistral-conversations":
	default:
		return provider.ModelMeta{}, errors.New("unsupported worker model API")
	}
	if m.ContextWindow <= 0 || m.MaxTokens <= 0 {
		return provider.ModelMeta{}, errors.New("worker model context window and max tokens must be positive")
	}
	return provider.ModelMeta{
		Provider: m.Provider, ID: m.ID, API: m.API,
		ContextWindow: m.ContextWindow, MaxTokens: m.MaxTokens,
	}, nil
}
