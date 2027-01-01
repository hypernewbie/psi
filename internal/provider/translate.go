package provider

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Translate outgoing context to the Anthropic Messages protocol (Step 48).
// Stops with an actionable error for unsupported content instead of dropping it.

type anthropicRequestSettings struct {
	maxTokens int
	budget    int
	effort    string
	managed   bool
}

// BuildAnthropicRequest converts normalized context. toolChoice is always auto.
func BuildAnthropicRequest(req Request) (map[string]any, error) {
	settings, err := prepareAnthropicRequest(&req, 0)
	if err != nil {
		return nil, err
	}
	messages, err := convertAnthropicHistory(req, settings.managed, 0)
	if err != nil {
		return nil, err
	}
	messages = finishAnthropicHistory(req, settings, messages)
	return anthropicRequestMap(req, settings, messages), nil
}

// resolveAnthropicModel resolves model compatibility and the thinking budget
// without inspecting messages or computing an output limit.
func resolveAnthropicModel(req *Request) (int, error) {
	if req.Model.API != "" && req.Model.API != "anthropic-messages" {
		return 0, fmt.Errorf("unsupported API %q: first release supports anthropic-messages only", req.Model.API)
	}
	if err := validateProviderAPI(req.Model, "anthropic-messages"); err != nil {
		return 0, err
	}
	if req.Model.ID == "" {
		return 0, fmt.Errorf("model is required")
	}
	model, err := resolveAdditionalAnthropicCompat(req.Model)
	if err != nil {
		return 0, err
	}
	req.Model = model
	if req.Thinking == "" {
		req.Thinking = "off"
	}
	budget, err := ThinkingBudget(req.Thinking)
	if err != nil {
		return 0, err
	}
	if req.Thinking != "off" && !req.Model.Reasoning {
		return 0, fmt.Errorf("model %q does not support thinking level %q", req.Model.ID, req.Thinking)
	}
	return budget, nil
}

// priorTokens accounts for normalized messages already prepared in an earlier request.
func prepareAnthropicRequest(req *Request, priorTokens int) (anthropicRequestSettings, error) {
	budget, err := resolveAnthropicModel(req)
	if err != nil {
		return anthropicRequestSettings{}, err
	}
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = req.Model.MaxTokens
	}
	if maxTokens <= 0 {
		maxTokens = 16384
	}
	// The endpoint refuses an output limit that leaves no room for the prompt.
	// A thinking budget has to stay below the limit, so the cap only applies
	// when the budget still fits.
	clamped := clampMaxTokensWithPrior(req.Model, *req, maxTokens, priorTokens)
	if req.Model.AdaptiveThinking || budget == 0 || clamped > budget {
		maxTokens = clamped
	}
	if budget >= maxTokens && budget > 0 && !req.Model.AdaptiveThinking {
		return anthropicRequestSettings{}, fmt.Errorf("thinking budget %d must be less than max output tokens %d", budget, maxTokens)
	}
	effort, err := anthropicEffort(req.Model, req.Thinking)
	if err != nil {
		return anthropicRequestSettings{}, err
	}
	return anthropicRequestSettings{
		maxTokens: maxTokens, budget: budget, effort: effort,
		managed: usesManagedAnthropicEffort(req.Model, effort),
	}, nil
}

func usesManagedAnthropicEffort(model ModelMeta, effort string) bool {
	return model.AdaptiveThinking && model.MidConvoEffort && effort != ""
}

func convertAnthropicHistory(req Request, managed bool, priorMessages int) ([]map[string]any, error) {
	var messages []map[string]any
	var errorImages []any
	for i, m := range req.Messages {
		sameModel := (m.Provider == "" || m.Provider == req.Model.ProviderID()) && (m.API == "" || m.API == "anthropic-messages") && (m.Model == "" || m.Model == req.Model.ID)
		if m.Role == "assistant" {
			content := make([]Block, 0, len(m.Content))
			for _, b := range m.Content {
				if b.Type == "thinking" && !sameModel {
					if b.Redacted || b.Thinking == "" {
						continue
					}
					b = Block{Type: "text", Text: b.Thinking}
				}
				if b.Type == "toolCall" {
					if b.ID == "" || b.Name == "" {
						return nil, fmt.Errorf("invalid Anthropic tool call")
					}
					b.ID = codexID(b.ID) // both protocols require bounded identifier characters
				}
				content = append(content, b)
			}
			m.Content = content
			if len(content) == 0 {
				continue
			}
		}
		if m.Role == "toolResult" {
			if m.ToolCallID == "" {
				return nil, fmt.Errorf("tool result is missing its call ID")
			}
			m.ToolCallID = codexID(m.ToolCallID)
		}
		if managed && m.Role == "assistant" && m.Provider == req.Model.ProviderID() && m.API == "anthropic-messages" && validAnthropicEffort(m.ThinkingLevel) {
			messages = append(messages, effortMarker(m.ThinkingLevel))
		}
		for _, b := range m.Content {
			if b.Type == "image" && !req.Model.InputImage {
				return nil, fmt.Errorf("model %q is not configured for image input", req.Model.ID)
			}
		}
		if m.Role == "toolResult" && m.IsError {
			var text []Block
			hadImage := false
			for _, b := range m.Content {
				if b.Type == "image" {
					if !hadImage {
						errorImages = append(errorImages, map[string]any{"type": "text", "text": "Image from failed tool " + m.ToolCallID + " (" + m.ToolName + ")"})
					}
					hadImage = true
					converted, err := convertMessage(Message{Role: "user", Content: []Block{b}}, false)
					if err != nil {
						return nil, err
					}
					errorImages = append(errorImages, converted["content"].([]any)...)
				} else {
					text = append(text, b)
				}
			}
			if len(text) == 0 && hadImage {
				text = append(text, Block{Type: "text", Text: "Tool returned image content with an error."})
			}
			m.Content = text
		}
		conv, err := convertMessage(m, req.Model.AllowEmptySignature)
		if err != nil {
			return nil, fmt.Errorf("message %d: %w", priorMessages+i, err)
		}
		// Anthropic tool results from one batch must share the following user
		// message. Merge consecutive user blocks, preserving their order.
		if m.Role == "assistant" {
			if content, ok := conv["content"].([]any); ok && len(content) == 0 {
				continue
			}
		}
		if len(messages) > 0 && conv["role"] == "user" && messages[len(messages)-1]["role"] == "user" {
			last := messages[len(messages)-1]
			last["content"] = append(last["content"].([]any), conv["content"].([]any)...)
		} else {
			messages = append(messages, conv)
		}
		if m.Role == "toolResult" && (i+1 == len(req.Messages) || req.Messages[i+1].Role != "toolResult") && len(errorImages) > 0 {
			last := messages[len(messages)-1]
			last["content"] = append(last["content"].([]any), errorImages...)
			errorImages = nil
		}
	}
	return messages, nil
}

func finishAnthropicHistory(req Request, settings anthropicRequestSettings, messages []map[string]any) []map[string]any {
	if !req.CompactionSummary {
		// Mark the converted history before the trailing effort message.
		markAnthropicCacheTail(messages)
	}
	if settings.managed {
		messages = append(messages, effortMarker(settings.effort))
	}
	return messages
}

func anthropicRequestMap(req Request, settings anthropicRequestSettings, messages []map[string]any) map[string]any {
	markCache := !req.CompactionSummary
	out := map[string]any{
		"model":      req.Model.ID,
		"max_tokens": settings.maxTokens,
		"messages":   messages,
		"stream":     true,
	}
	if req.System != "" {
		system := map[string]any{"type": "text", "text": req.System}
		if markCache {
			system["cache_control"] = newAnthropicCacheControl()
		}
		out["system"] = []map[string]any{system}
	}
	if len(req.Tools) > 0 {
		var tools []map[string]any
		eagerToolInput := boolCompat(req.Model, "supportsEagerToolInputStreaming", true)
		for _, t := range req.Tools {
			schema := t.Schema
			if schema == nil {
				schema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			tool := map[string]any{"name": t.Name, "description": t.Description, "input_schema": schema}
			if eagerToolInput {
				tool["eager_input_streaming"] = true
			}
			tools = append(tools, tool)
		}
		if markCache && boolCompat(req.Model, "supportsCacheControlOnTools", true) {
			tools[len(tools)-1]["cache_control"] = newAnthropicCacheControl()
		}
		out["tools"] = tools
	}
	if req.Model.AdaptiveThinking {
		if req.Thinking == "off" && !settings.managed {
			if mapped, exists := req.Model.ThinkingLevelMap["off"]; !exists || mapped != nil {
				out["thinking"] = map[string]any{"type": "disabled"}
			}
		} else {
			thinking := map[string]any{"type": "adaptive", "display": "summarized"}
			out["output_config"] = map[string]any{"effort": settings.effort}
			if settings.managed {
				thinking["block_binding"] = map[string]any{"prefix_mismatch_behavior": "drop_block"}
				out["output_config"] = map[string]any{"effort": "low"}
			}
			out["thinking"] = thinking
		}
	} else if req.Thinking != "off" {
		out["thinking"] = map[string]any{"type": "enabled", "budget_tokens": settings.budget, "display": "summarized"}
	}
	// The endpoint falls back to another model when the first one is
	// unavailable.
	if models := fallbackModels(req.Model); len(models) > 0 {
		fallbacks := make([]any, 0, len(models))
		for _, name := range models {
			fallbacks = append(fallbacks, map[string]any{"model": name})
		}
		out["fallbacks"] = fallbacks
	}
	return out
}

func newAnthropicCacheControl() map[string]any {
	return map[string]any{"type": "ephemeral"}
}

// markAnthropicCacheTail places a breakpoint only at the end of user history.
func markAnthropicCacheTail(messages []map[string]any) {
	if len(messages) == 0 {
		return
	}
	last := messages[len(messages)-1]
	if last["role"] != "user" {
		return
	}
	content, ok := last["content"].([]any)
	if !ok || len(content) == 0 {
		return
	}
	block, ok := content[len(content)-1].(map[string]any)
	if !ok {
		return
	}
	switch block["type"] {
	case "text":
		text, _ := block["text"].(string)
		if strings.TrimSpace(text) == "" {
			return
		}
	case "image", "tool_result":
	default:
		return
	}
	block["cache_control"] = newAnthropicCacheControl()
}

func effortMarker(effort string) map[string]any {
	return map[string]any{"role": "system", "content": []any{}, "output_config": map[string]any{"effort": effort}}
}

func validAnthropicEffort(level string) bool {
	switch level {
	case "low", "medium", "high", "xhigh", "max":
		return true
	}
	return false
}

func anthropicEffort(model ModelMeta, level string) (string, error) {
	if level == "" {
		level = "off"
	}
	if !model.AdaptiveThinking {
		return "", nil
	}
	if level == "off" {
		if mapped, exists := model.ThinkingLevelMap["off"]; exists && mapped == nil && model.MidConvoEffort {
			return "high", nil
		}
		return "", nil
	}
	if mapped, exists := model.ThinkingLevelMap[level]; exists {
		if mapped == nil {
			return "", fmt.Errorf("model %q does not support thinking level %q", model.ID, level)
		}
		switch *mapped {
		case "low", "medium", "high", "xhigh", "max":
			return *mapped, nil
		default:
			return "", fmt.Errorf("unsupported Anthropic effort mapping")
		}
	}
	switch level {
	case "minimal", "low":
		return "low", nil
	case "medium":
		return "medium", nil
	default:
		return "high", nil
	}
}

func convertMessage(m Message, allowEmptySignature bool) (map[string]any, error) {
	switch m.Role {
	case "user":
		var blocks []any
		for _, b := range m.Content {
			switch b.Type {
			case "text":
				blocks = append(blocks, map[string]any{"type": "text", "text": b.Text})
			case "image":
				mt := b.MimeType
				switch mt {
				case "image/jpeg", "image/png", "image/gif", "image/webp":
				default:
					return nil, fmt.Errorf("unsupported image mime %q for Anthropic", mt)
				}
				blocks = append(blocks, map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": mt, "data": b.Data}})
			default:
				return nil, fmt.Errorf("unsupported user block %q", b.Type)
			}
		}
		return map[string]any{"role": "user", "content": blocks}, nil
	case "assistant":
		var blocks []any
		for _, b := range m.Content {
			switch b.Type {
			case "text":
				blocks = append(blocks, map[string]any{"type": "text", "text": b.Text})
			case "thinking":
				if b.Redacted {
					if b.ThinkingSignature == "" {
						return nil, fmt.Errorf("redacted thinking is missing its opaque payload")
					}
					blocks = append(blocks, map[string]any{"type": "redacted_thinking", "data": b.ThinkingSignature})
				} else if strings.TrimSpace(b.ThinkingSignature) != "" {
					blocks = append(blocks, map[string]any{"type": "thinking", "thinking": b.Thinking, "signature": b.ThinkingSignature})
				} else if strings.TrimSpace(b.Thinking) != "" {
					if allowEmptySignature {
						blocks = append(blocks, map[string]any{"type": "thinking", "thinking": b.Thinking, "signature": ""})
					} else {
						// Unsigned historical reasoning cannot be replayed as a signed
						// Anthropic thinking block. Preserve its text instead.
						blocks = append(blocks, map[string]any{"type": "text", "text": b.Thinking})
					}
				}
			case "toolCall":
				args, err := json.Marshal(b.Arguments)
				if err != nil {
					return nil, err
				}
				_ = args
				blocks = append(blocks, map[string]any{"type": "tool_use", "id": b.ID, "name": b.Name, "input": b.Arguments})
			default:
				return nil, fmt.Errorf("unsupported assistant block %q", b.Type)
			}
		}
		return map[string]any{"role": "assistant", "content": blocks}, nil
	case "toolResult":
		// Anthropic tool_result blocks live in a user message.
		var inner []any
		for _, b := range m.Content {
			if b.Type != "text" && b.Type != "image" {
				return nil, fmt.Errorf("unsupported tool-result block %q", b.Type)
			}
			if b.Type == "text" {
				inner = append(inner, map[string]any{"type": "text", "text": b.Text})
			} else {
				converted, err := convertMessage(Message{Role: "user", Content: []Block{b}}, false)
				if err != nil {
					return nil, err
				}
				inner = append(inner, converted["content"].([]any)...)
			}
		}
		return map[string]any{"role": "user", "content": []any{map[string]any{
			"type": "tool_result", "tool_use_id": m.ToolCallID, "content": inner, "is_error": m.IsError,
		}}}, nil
	case "system":
		return nil, fmt.Errorf("system messages must be folded into the request system field, not messages[]")
	default:
		return nil, fmt.Errorf("unsupported role %q: refuse lossy continuation", m.Role)
	}
}

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }
