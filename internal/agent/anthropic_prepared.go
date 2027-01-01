package agent

import (
	"context"
	"sync"

	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/providerregistry"
	"github.com/hypernewbie/psi/internal/session"
)

// IsNativeAnthropicRoute reports whether a request uses the concrete built-in
// Anthropic transport and route that can reuse prepared history.
func IsNativeAnthropicRoute(prov provider.Provider, model provider.ModelMeta) bool {
	client, ok := prov.(*provider.Client)
	if !ok || client == nil {
		return false
	}
	if model.ProviderID() != "anthropic" || model.Custom {
		return false
	}
	if model.API != "anthropic-messages" && !(model.API == "" && model.Provider == "") {
		return false
	}
	return client.BaseURL == providerregistry.DefaultEndpoint("anthropic", "anthropic-messages")
}

// AnthropicPreparedHandle owns the prepared history committed for one session
// store. Its state is shared by loops for that store, not by other stores.
type AnthropicPreparedHandle struct {
	mu          sync.Mutex
	store       *session.Store
	publication uint64
	generation  uint64
	entries     int
	flat        int
	boundary    int
	policy      provider.AnthropicReplayPolicy
	prefix      provider.AnthropicPreparedPrefix
	bypass      bool
	// checkedGeneration and the checked positions track continuation checks
	// already admitted for one store projection generation. They are
	// independent of the publication high-water positions.
	checkedGeneration uint64
	checkedEntries    int
	checkedFlat       int
}

// NewAnthropicPreparedHandle binds a prepared-history handle to one store.
func NewAnthropicPreparedHandle(store *session.Store) *AnthropicPreparedHandle {
	return &AnthropicPreparedHandle{store: store}
}

type anthropicPreparedSnapshot struct {
	publication       uint64
	generation        uint64
	entries           int
	flat              int
	boundary          int
	policy            provider.AnthropicReplayPolicy
	prefix            provider.AnthropicPreparedPrefix
	bypass            bool
	checkedGeneration uint64
	checkedEntries    int
	checkedFlat       int
}

func (h *AnthropicPreparedHandle) boundTo(store *session.Store) bool {
	return h != nil && h.store == store
}

func (h *AnthropicPreparedHandle) snapshot() anthropicPreparedSnapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	return anthropicPreparedSnapshot{
		publication:       h.publication,
		generation:        h.generation,
		entries:           h.entries,
		flat:              h.flat,
		boundary:          h.boundary,
		policy:            h.policy,
		prefix:            h.prefix,
		bypass:            h.bypass,
		checkedGeneration: h.checkedGeneration,
		checkedEntries:    h.checkedEntries,
		checkedFlat:       h.checkedFlat,
	}
}

// recordChecked advances the admission high-water positions for one store
// projection generation. Older or shorter check results never replace newer
// positions.
func (h *AnthropicPreparedHandle) recordChecked(generation uint64, entries, flat int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if generation == 0 || h.checkedGeneration > generation {
		return
	}
	if h.checkedGeneration == generation && (entries < h.checkedEntries || flat < h.checkedFlat) {
		return
	}
	h.checkedGeneration = generation
	h.checkedEntries, h.checkedFlat = entries, flat
}

func (h *AnthropicPreparedHandle) publish(publication, generation uint64, entries, flat int, policy provider.AnthropicReplayPolicy, boundary int, prefix provider.AnthropicPreparedPrefix, bypass bool) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.publication != publication {
		return false
	}
	h.publication++
	h.generation = generation
	h.entries = entries
	h.flat = flat
	h.policy = policy
	h.bypass = bypass
	if bypass {
		h.boundary = 0
		h.prefix = provider.AnthropicPreparedPrefix{}
	} else {
		h.boundary = boundary
		h.prefix = prefix
	}
	return true
}

type preparedAnthropicPublication struct {
	handle      *AnthropicPreparedHandle
	publication uint64
	generation  uint64
	entries     int
	flat        int
	policy      provider.AnthropicReplayPolicy
}

func (p *preparedAnthropicPublication) publishBypass() {
	p.handle.publish(p.publication, p.generation, p.entries, p.flat, p.policy, 0, provider.AnthropicPreparedPrefix{}, true)
}

type preparedAnthropicSend struct {
	publication preparedAnthropicPublication
	client      *provider.Client
	prefix      provider.AnthropicPreparedPrefix
	sealed      int
	boundary    int
}

type runRequestPlan struct {
	req      provider.Request
	prepared *preparedAnthropicSend
	bypass   *preparedAnthropicPublication
}

func (p runRequestPlan) send(ctx context.Context, l *Loop, onDelta func(provider.Delta)) (*provider.Response, error) {
	if p.bypass != nil {
		p.bypass.publishBypass()
	}
	if p.prepared == nil {
		return l.prov.Send(ctx, p.req, onDelta)
	}
	send := p.prepared
	prep, err := send.client.PrepareAnthropic(p.req, send.prefix, send.sealed)
	if err != nil {
		return nil, err
	}
	pub := send.publication
	pub.handle.publish(pub.publication, pub.generation, pub.entries, pub.flat, pub.policy, send.boundary, prep.Prefix, prep.Bypass)
	return send.client.SendAnthropicPrepared(ctx, p.req, prep.Request, onDelta)
}

// nativeAnthropicPreparedRoute reports the concrete native client and replay
// policy for a loop whose handle belongs to this store and projection
// generation. Eligibility is checked at use because live settings can swap the
// provider and model.
func (l *Loop) nativeAnthropicPreparedRoute(proj *session.Projection, cfg Config) (*provider.Client, provider.AnthropicReplayPolicy, bool) {
	if !l.anthropicPrepared.boundTo(l.store) || proj.Generation() == 0 {
		return nil, provider.AnthropicReplayPolicy{}, false
	}
	client, ok := l.prov.(*provider.Client)
	if !ok || !IsNativeAnthropicRoute(l.prov, cfg.Model) {
		return nil, provider.AnthropicReplayPolicy{}, false
	}
	policy, ok := provider.ResolveAnthropicReplayPolicy(cfg.Model, cfg.Thinking)
	if !ok {
		return nil, provider.AnthropicReplayPolicy{}, false
	}
	return client, policy, true
}

// checkContinuableAdmission runs the existing continuation check over the
// unchecked entry and flat ranges when the native managed prefix is valid for
// the current projection generation. Every other route or lineage runs the
// original full check.
func (l *Loop) checkContinuableAdmission(proj *session.Projection, cfg Config) error {
	h := l.anthropicPrepared
	nativeEligible := false
	if _, policy, ok := l.nativeAnthropicPreparedRoute(proj, cfg); ok {
		nativeEligible = true
		snap := h.snapshot()
		if snap.generation == proj.Generation() && !snap.bypass && snap.prefix.RetainedChunks() > 0 &&
			snap.policy == policy && snap.checkedGeneration == proj.Generation() &&
			snap.checkedEntries >= 0 && snap.checkedEntries <= len(proj.Entries) &&
			snap.checkedFlat >= 0 && snap.checkedFlat <= len(proj.Flat) &&
			snap.boundary >= 0 && snap.checkedFlat >= snap.boundary {
			if err := session.CheckContinuable(proj.Flat[snap.checkedFlat:], proj.Entries[snap.checkedEntries:]); err != nil {
				return err
			}
			h.recordChecked(proj.Generation(), len(proj.Entries), len(proj.Flat))
			return nil
		}
	}
	if err := session.CheckContinuable(proj.Flat, proj.Entries); err != nil {
		return err
	}
	if nativeEligible {
		h.recordChecked(proj.Generation(), len(proj.Entries), len(proj.Flat))
	}
	return nil
}

// admitProviderRequest validates provider input before a durable append. The
// warm native route validates only the suffix after the sealed prefix with the
// prefix token sum; ordinary routes and invalid lineage keep the full builder
// and ValidateRequest path.
func (l *Loop) admitProviderRequest(proj *session.Projection, cfg Config) error {
	h := l.anthropicPrepared
	if client, policy, ok := l.nativeAnthropicPreparedRoute(proj, cfg); ok {
		snap := h.snapshot()
		if snap.generation == proj.Generation() && !snap.bypass && snap.prefix.RetainedChunks() > 0 &&
			snap.policy == policy && len(proj.Entries) >= snap.entries && len(proj.Flat) >= snap.flat &&
			snap.boundary >= 0 && snap.boundary <= len(proj.Flat) &&
			snap.checkedGeneration == proj.Generation() && snap.checkedEntries <= len(proj.Entries) &&
			snap.checkedFlat >= snap.boundary && snap.checkedFlat <= len(proj.Flat) {
			messages, err := buildMessagesFromRaw(proj.Flat[snap.boundary:], cfg)
			if err != nil {
				return err
			}
			request := buildRequestEnvelope(messages, proj.Flat, cfg)
			return client.AdmitAnthropic(request, snap.prefix)
		}
	}
	request, err := l.buildRequest(session.ConvertToLLM(proj.Flat), proj, cfg)
	if err != nil {
		return err
	}
	return validateProviderRequest(l.prov, request)
}

func (l *Loop) buildRunRequest(proj *session.Projection, cfg Config) (runRequestPlan, error) {
	ordinary := func() (runRequestPlan, error) {
		req, err := l.buildRequest(session.ConvertToLLM(proj.Flat), proj, cfg)
		if err != nil {
			return runRequestPlan{}, err
		}
		return runRequestPlan{req: req}, nil
	}
	client, policy, ok := l.nativeAnthropicPreparedRoute(proj, cfg)
	if !ok {
		return ordinary()
	}
	handle := l.anthropicPrepared
	snap := handle.snapshot()
	generation := proj.Generation()
	entries, flat := len(proj.Entries), len(proj.Flat)
	cold := false
	var prefix provider.AnthropicPreparedPrefix
	boundary := 0
	switch {
	case generation < snap.generation:
		return ordinary()
	case generation == snap.generation:
		if entries < snap.entries || flat < snap.flat || snap.bypass {
			return ordinary()
		}
		if snap.policy != policy {
			cold = true
		} else {
			prefix = snap.prefix
			boundary = snap.boundary
		}
	default:
		cold = true
	}
	if !cold {
		if boundary < 0 || boundary > flat {
			return ordinary()
		}
		if prefix.RetainedChunks() == 0 {
			cold = true
			boundary = 0
		}
	}
	start := 0
	if !cold {
		start = boundary
	}
	candidate := lastSealableRawAssistant(proj.Flat[start:])
	var messages []provider.Message
	sealed := 0
	nextBoundary := start
	if candidate >= 0 {
		split := start + candidate + 1
		prefixMessages, err := buildMessagesFromRaw(proj.Flat[start:split], cfg)
		if err != nil {
			return runRequestPlan{}, err
		}
		tailMessages, err := buildMessagesFromRaw(proj.Flat[split:], cfg)
		if err != nil {
			return runRequestPlan{}, err
		}
		messages = append(prefixMessages, tailMessages...)
		if confirmsBoundaryAssistant(prefixMessages) {
			sealed = len(prefixMessages)
			nextBoundary = split
		}
	} else {
		var err error
		messages, err = buildMessagesFromRaw(proj.Flat[start:], cfg)
		if err != nil {
			return runRequestPlan{}, err
		}
	}
	publication := &preparedAnthropicPublication{
		handle: handle, publication: snap.publication, generation: generation,
		entries: entries, flat: flat, policy: policy,
	}
	// Check the normalized suffix before any prepared wire encoding. A cold
	// build already holds the converted full history, so it can reuse it.
	if messagesContainImage(messages) {
		if cold {
			return runRequestPlan{req: buildRequestEnvelope(messages, proj.Flat, cfg), bypass: publication}, nil
		}
		req, err := l.buildRequest(session.ConvertToLLM(proj.Flat), proj, cfg)
		if err != nil {
			return runRequestPlan{}, err
		}
		return runRequestPlan{req: req, bypass: publication}, nil
	}
	req := buildRequestEnvelope(messages, proj.Flat, cfg)
	if sealed == 0 && cold {
		return runRequestPlan{req: req}, nil
	}
	return runRequestPlan{
		req: req,
		prepared: &preparedAnthropicSend{
			publication: *publication,
			client:      client,
			prefix:      prefix,
			sealed:      sealed,
			boundary:    nextBoundary,
		},
	}, nil
}

func buildMessagesFromRaw(raw []session.AgentMessage, cfg Config) ([]provider.Message, error) {
	return buildRequestMessages(session.ConvertToLLM(raw), cfg)
}

func lastSealableRawAssistant(messages []session.AgentMessage) int {
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if m.Role != "assistant" || m.Assistant == nil || m.Assistant.StopReason == "error" || m.Assistant.StopReason == "aborted" {
			continue
		}
		hasText := false
		hasToolCall := false
		for _, block := range m.Assistant.Content {
			if block.Type == "toolCall" {
				hasToolCall = true
				break
			}
			if block.Type == "text" {
				hasText = true
			}
		}
		if hasText && !hasToolCall {
			return i
		}
	}
	return -1
}

func confirmsBoundaryAssistant(messages []provider.Message) bool {
	if len(messages) == 0 {
		return false
	}
	m := messages[len(messages)-1]
	if m.Role != "assistant" || m.StopReason == "error" || m.StopReason == "aborted" {
		return false
	}
	hasText := false
	for _, block := range m.Content {
		if block.Type == "toolCall" {
			return false
		}
		if block.Type == "text" {
			hasText = true
		}
	}
	return hasText
}

func messagesContainImage(messages []provider.Message) bool {
	for _, message := range messages {
		for _, block := range message.Content {
			if block.Type == "image" {
				return true
			}
		}
	}
	return false
}
