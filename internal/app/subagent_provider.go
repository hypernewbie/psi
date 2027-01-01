package app

import (
	"errors"
	"net/http"
	"path/filepath"
	"slices"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
)

// subagentProfile is published by the REPL owner. The settings and context
// are immutable after publication; reload installs a new snapshot.
type subagentProfile struct {
	cwd, agentDir, language string
	settings                config.Settings
	context                 []subagentContextFile
	tools                   []string
}

type subagentSelection struct {
	subagentProfile
	live   agent.LiveSettings
	models *config.ModelsFile
}

func (r *runtime) subagentProfile() subagentProfile {
	if r.store == nil {
		return subagentProfile{}
	}
	dir, _ := filepath.Abs(r.agentDir)
	return subagentProfile{
		cwd: r.store.Cwd(), agentDir: dir, language: effectivePromptLanguage(r.options, r.settings),
		settings: r.settings, context: r.subagentContext,
		tools: slices.Clone(r.settings.DefaultTools),
	}
}

func (s subagentSelection) hasTool(name string) bool {
	return slices.Contains(s.tools, name)
}

func (c *liveConfig) subagentSelection() subagentSelection {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return subagentSelection{c.subagent, c.live, c.models}
}

func (s subagentSelection) assignmentClient() (provider.Provider, provider.Request, error) {
	if s.live.AuthErr != nil || s.live.Provider == nil {
		return nil, provider.Request{}, errors.New("researcher needs an authenticated parent model")
	}
	if s.models == nil || !filepath.IsAbs(s.agentDir) || !filepath.IsAbs(s.cwd) {
		return nil, provider.Request{}, errors.New("researcher profile is unavailable")
	}
	store, err := session.New(session.OpenOptions{Cwd: s.cwd, Persist: false})
	if err != nil {
		return nil, provider.Request{}, errors.New("cannot initialize the researcher model session")
	}
	settings := s.settings
	settings.MaxRetries = 0
	next := s.live.Overrides
	next.Thinking, next.ThinkingExplicit = s.live.Thinking, true
	candidate := &runtime{store: store, models: s.models, settings: settings, agentDir: s.agentDir}
	if err := candidate.configure(next); err != nil {
		return nil, provider.Request{}, errors.New("cannot configure the researcher model")
	}
	model, pinned := candidate.cfg.Model, s.live.Model
	if candidate.authErr != nil || model.ProviderID() != pinned.ProviderID() || model.API != pinned.API || model.ID != pinned.ID || model.BaseURL != pinned.BaseURL {
		candidate.prov.CloseIdle()
		return nil, provider.Request{}, errors.New("researcher model route or authentication changed")
	}
	if !refuseSubagentRedirects(candidate.prov) {
		candidate.prov.CloseIdle()
		return nil, provider.Request{}, errors.New("cannot enforce researcher redirect policy")
	}
	request := provider.Request{Model: model, Thinking: s.live.Thinking, MaxTokens: candidate.cfg.MaxTokens}
	if provider.SupportsServiceTier(model) {
		request.ServiceTier = s.live.ServiceTier
	}
	return candidate.prov, request, nil
}

func refuseSubagentRedirects(client provider.Provider) bool {
	var httpClient *http.Client
	switch c := client.(type) {
	case *provider.Client:
		httpClient = c.HTTP
	case *provider.CompletionsClient:
		httpClient = c.HTTP
	case *provider.GoogleClient:
		httpClient = c.HTTP
	case *provider.ResponsesClient:
		httpClient = c.HTTP
	case *provider.CodexClient:
		c.Auth.FinishStartedRefresh = true
		httpClient = c.HTTP
	case *provider.MistralClient:
		httpClient = c.HTTP
	}
	if httpClient == nil {
		return false
	}
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return true
}

func subagentRequest(base provider.Request, messages []provider.Message) (provider.Request, error) {
	for i := range messages {
		message := &messages[i]
		switch message.Role {
		case "system":
			if base.Model.API != "openai-responses" {
				return provider.Request{}, subagentProtocolError("unexpected system update")
			}
			for i := range message.ToolsAdded {
				name := message.ToolsAdded[i].Name
				index := slices.IndexFunc(base.Tools, func(tool provider.ToolDef) bool { return tool.Name == name })
				if index < 0 {
					return provider.Request{}, subagentProtocolError("system update declares an ungranted tool")
				}
				message.ToolsAdded[i] = base.Tools[index]
			}
		case "user", "assistant", "toolResult":
			if len(message.Sections)+len(message.ToolsAdded)+len(message.ToolsRemoved) != 0 {
				return provider.Request{}, subagentProtocolError("system update in a conversational message")
			}
		default:
			return provider.Request{}, subagentProtocolError("invalid inference message role")
		}
		for _, block := range message.Content {
			switch block.Type {
			case "text", "thinking", "toolCall":
			default:
				return provider.Request{}, subagentProtocolError("unsupported inference content")
			}
		}
	}
	base.Messages = messages
	return base, nil
}
