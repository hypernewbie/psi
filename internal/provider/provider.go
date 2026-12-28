// Package provider implements the supported provider wire protocols.
package provider

import (
	"context"
	"fmt"
	"time"

	"github.com/hypernewbie/psi/internal/modelmeta"
	"github.com/hypernewbie/psi/internal/providerregistry"
)

// Thinking levels supported in the first release.
var ValidLevels = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

// Budget maps Pi thinking levels to Anthropic budget_tokens (older models).
// Adaptive models use effort mapping; this table is the bounded, tested path.
func ThinkingBudget(level string) (int, error) {
	switch level {
	case "off":
		return 0, nil
	case "minimal":
		return 1024, nil
	case "low":
		return 2048, nil
	case "medium":
		return 4096, nil
	case "high":
		return 8192, nil
	case "xhigh":
		return 16384, nil
	case "max":
		return 32000, nil
	default:
		return 0, fmt.Errorf("unsupported thinking level %q", level)
	}
}

// Metadata for the selected model (from models.json subset).
type ModelMeta struct {
	AdaptiveThinking    bool
	MidConvoEffort      bool
	AllowEmptySignature bool
	// Custom marks a provider declared in models.json. Such a provider uses
	// the generic protocol adapters and the API it declares.
	Custom bool
	// AllowMissingAPIKey permits a request without a resolved key. Runtime
	// configuration sets it only for an eligible endpoint; it is never JSON
	// input and never bypasses an invalid credential.
	AllowMissingAPIKey bool
	Compat             modelmeta.Compat
	ID                 string
	API                string
	Provider           string
	BaseURL            string
	ContextWindow      int
	MaxTokens          int
	Reasoning          bool
	InputImage         bool
	ThinkingLevelMap   map[string]*string
}

// Request is the normalized provider request (Pi context + active tools).
type Request struct {
	Model     ModelMeta
	System    string
	Messages  []Message
	Tools     []ToolDef
	Thinking  string
	MaxTokens int
	// ServiceTier is the OpenAI processing tier to request: empty for the
	// account default, or ServiceTierFast. Only the OpenAI Responses and
	// Codex adapters send it; see SupportsServiceTier.
	ServiceTier string

	// CompactionSummary identifies a one-off summary that does not need
	// explicit Anthropic Messages cache markers.
	CompactionSummary bool

	// chatGPTSignIn is set by ResponsesClient after resolving the bearer.
	// Direct ChatGPT subscription tokens reject configuration_update items.
	chatGPTSignIn bool
}

// Message is a normalized Pi message (system/user/assistant/toolResult only;
// ConvertToLLM output).
type Message struct {
	Role                 string
	Content              []Block
	ToolCallID           string
	ToolName             string
	IsError              bool
	Provider, API, Model string // source of opaque assistant replay metadata
	ThinkingLevel        string // effective provider effort for historical replay
	StopReason           string
	Sections             []SystemSection
	ToolsAdded           []ToolDef
	ToolsRemoved         []string
}

type Block struct {
	Type          string // text|image|toolCall|thinking
	Text          string
	TextSignature string
	Namespace     string
	// Image.
	Data     string
	MimeType string
	// Tool call.
	ID        string
	Name      string
	Arguments map[string]any
	// Thinking (opaque replay).
	Thinking          string
	ThinkingSignature string
	ThoughtSignature  string
	Redacted          bool
}

// ToolDef is one declared tool.
type ToolDef struct {
	Name        string
	Description string
	Schema      map[string]any
	// MCPServer is local declaration provenance, not a provider field.
	MCPServer string `json:"-"`
}

type SystemSection struct {
	Name  string
	Value *string
}

// Response is one authoritative completed assistant message.
type Response struct {
	// AttemptDuration measures the successful send only, excluding previous
	// attempts and retry delays. It is local timing, not provider usage.
	AttemptDuration time.Duration `json:"-"`
	// Content retains original block order and opaque thinking signatures.
	Content       []Block
	Text          string
	Thinking      string
	ToolCalls     []Block
	StopReason    string
	Usage         Usage
	Model         string
	ResponseID    string
	RawStopReason string
	ThinkingLevel string
	// ServiceTier is the tier the provider reports for the completed response,
	// such as "priority", "fast", or "default". It is empty when the
	// provider reports none.
	ServiceTier string
}

type Usage struct {
	CacheWrite1h *int64
	Reasoning    *int64
	Input        int64
	Output       int64
	CacheRead    int64
	CacheWrite   int64
	TotalTokens  int64
}

// StreamInterrupt carries known partial response metadata when a stream
// fails after the backend supplied usage or other response fields (F12).
// It never promotes unfinished tool calls: partial Content holds only
// completed blocks, and known usage stays distinct from unknown final usage.
type StreamInterrupt struct {
	Partial *Response
	Err     error
}

func (e *StreamInterrupt) Error() string { return e.Err.Error() }
func (e *StreamInterrupt) Unwrap() error { return e.Err }

// KnownUsage reports whether the partial response carries provider-reported
// counts worth persisting exactly once. Zero usage means unknown, never free.
func (e *StreamInterrupt) KnownUsage() bool {
	if e == nil || e.Partial == nil {
		return false
	}
	u := e.Partial.Usage
	return u.Input != 0 || u.Output != 0 || u.CacheRead != 0 || u.CacheWrite != 0 || u.TotalTokens != 0
}

// ProviderID returns the session provider name, including for callers that
// predate explicit provider metadata.
func (m ModelMeta) ProviderID() string {
	if m.Provider != "" {
		return m.Provider
	}
	if m.API == "openai-codex-responses" {
		return "openai-codex"
	}
	return "anthropic"
}

func BuildRequest(req Request) (map[string]any, error) {
	if req.Model.API == "" {
		if req.Model.Provider != "" {
			return nil, fmt.Errorf("model %q must declare its provider API", req.Model.ID)
		}
		req.Model.API = "anthropic-messages" // legacy psi model metadata
	}
	if err := validateProviderAPI(req.Model, req.Model.API); err != nil {
		return nil, err
	}
	switch req.Model.API {
	case "anthropic-messages":
		return BuildAnthropicRequest(req)
	case "openai-codex-responses":
		return BuildCodexRequest(req)
	case "openai-completions":
		return BuildCompletionsRequest(req)
	case "google-generative-ai":
		return BuildGoogleRequest(req)
	case "openai-responses":
		return BuildResponsesRequest(req)
	case "mistral-conversations":
		return BuildMistralRequest(req)
	default:
		return nil, fmt.Errorf("unsupported provider API %q", req.Model.API)
	}
}

func validateProviderAPI(model ModelMeta, api string) error {
	if model.API == "" && model.Provider != "" {
		return fmt.Errorf("model %q must declare its provider API", model.ID)
	}
	if model.Custom {
		// A provider declared in models.json names the protocol it uses.
		if !providerregistry.SupportsGenericAPI(api) {
			return fmt.Errorf("provider %q does not support API %q", model.ProviderID(), api)
		}
		return nil
	}
	if !providerregistry.SupportsAPI(model.ProviderID(), api) {
		return fmt.Errorf("provider %q does not support API %q", model.ProviderID(), api)
	}
	return nil
}

// DeltaKind identifies the content of a streamed fragment.
type DeltaKind string

const (
	DeltaText     DeltaKind = "text"
	DeltaThinking DeltaKind = "thinking"
)

// Delta is one streamed fragment. Text and thinking stay separate kinds so
// the transcript can style and store them differently.
type Delta struct {
	Kind DeltaKind
	Text string
}

// TextOnly adapts a text-only callback to the delta callback.
func TextOnly(fn func(string)) func(Delta) {
	if fn == nil {
		return nil
	}
	return func(d Delta) {
		if d.Kind == DeltaText {
			fn(d.Text)
		}
	}
}

// Provider streams content deltas and returns one completed message.
type Provider interface {
	Send(ctx context.Context, req Request, onDelta func(Delta)) (*Response, error)
	CloseIdle()
}
