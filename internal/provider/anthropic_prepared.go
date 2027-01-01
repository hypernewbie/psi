package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

const (
	maxPreparedAnthropicBytes  = 1 << 20
	maxPreparedAnthropicChunks = 256
)

var errAnthropicPrefixChanged = errors.New("prepared Anthropic history needs a fresh projection")

// AnthropicReplayPolicy contains only the options that change historical wire
// messages. System content, tool declarations, and the output limit stay fresh
// envelope fields for every request.
type AnthropicReplayPolicy struct {
	provider, api, model                 string
	images, allowEmptySignature, managed bool
}

func anthropicReplayPolicyForResolved(model ModelMeta, managed bool) AnthropicReplayPolicy {
	return AnthropicReplayPolicy{
		provider: model.ProviderID(), api: model.API, model: model.ID,
		images: model.InputImage, allowEmptySignature: model.AllowEmptySignature, managed: managed,
	}
}

// ResolveAnthropicReplayPolicy derives the historical policy without encoding
// or clamping messages. False means ordinary preparation must report the
// compatibility or effort settings error at its original stage.
func ResolveAnthropicReplayPolicy(model ModelMeta, thinking string) (AnthropicReplayPolicy, bool) {
	if model.API != "" && model.API != "anthropic-messages" {
		return AnthropicReplayPolicy{}, false
	}
	if err := validateProviderAPI(model, "anthropic-messages"); err != nil {
		return AnthropicReplayPolicy{}, false
	}
	if model.ID == "" {
		return AnthropicReplayPolicy{}, false
	}
	resolved, err := resolveAdditionalAnthropicCompat(model)
	if err != nil {
		return AnthropicReplayPolicy{}, false
	}
	if thinking == "" {
		thinking = "off"
	}
	if _, err := ThinkingBudget(thinking); err != nil {
		return AnthropicReplayPolicy{}, false
	}
	if thinking != "off" && !resolved.Reasoning {
		return AnthropicReplayPolicy{}, false
	}
	effort, err := anthropicEffort(resolved, thinking)
	if err != nil {
		return AnthropicReplayPolicy{}, false
	}
	managed := resolved.AdaptiveThinking && resolved.MidConvoEffort && effort != ""
	return anthropicReplayPolicyForResolved(resolved, managed), true
}

// AnthropicPreparedPrefix is one immutable prepared history. It owns encoded
// JSON chunks and their estimates, not caller messages or credentials.
type AnthropicPreparedPrefix struct {
	chunks   [][]byte
	capacity int // retained backing capacity, including bytes lost to reslicing
	messages int // normalized provider messages consumed by the prefix
	tokens   int // per-message token estimate for the prefix
	policy   AnthropicReplayPolicy
}

// Policy returns the replay policy this prefix was encoded for.
func (p AnthropicPreparedPrefix) Policy() AnthropicReplayPolicy { return p.policy }

// RetainedBytes returns the retained encoded backing capacity.
func (p AnthropicPreparedPrefix) RetainedBytes() int { return p.capacity }

// RetainedChunks returns the number of retained prepared chunks.
func (p AnthropicPreparedPrefix) RetainedChunks() int { return len(p.chunks) }

// AnthropicPreparedRequest is an immutable prepared send snapshot. It shares
// encoded history chunks and does not retain a full request body.
type AnthropicPreparedRequest struct {
	head, tail, foot []byte
	history          [][]byte
	size             int64
}

// AnthropicPreparation is the result of preparing one request against a
// prefix. Bypass means retention exceeded its cap; the request may still send,
// but the caller must retire the prefix and stop reusing it for that generation.
type AnthropicPreparation struct {
	Request AnthropicPreparedRequest
	Prefix  AnthropicPreparedPrefix
	Bypass  bool
}

// PrepareAnthropic prepares the delta messages after the prefix boundary and
// optionally seals one more assistant-ended range into the prefix. It never
// mutates the supplied prefix snapshot.
func (c *Client) PrepareAnthropic(req Request, prefix AnthropicPreparedPrefix, sealed int) (AnthropicPreparation, error) {
	if sealed < 0 || sealed > len(req.Messages) || (sealed > 0 && !canSealAnthropicHistory(req.Messages[sealed-1])) {
		return AnthropicPreparation{}, errAnthropicPrefixChanged
	}
	stable := req.Messages[:sealed]
	req.Messages = req.Messages[sealed:]
	stableTokens := estimateRequestTokens(Request{Messages: stable})
	settings, err := prepareAnthropicRequest(&req, prefix.tokens+stableTokens)
	if err != nil {
		return AnthropicPreparation{}, err
	}
	policy := anthropicReplayPolicyForResolved(req.Model, settings.managed)
	if len(prefix.chunks) != 0 && prefix.policy != policy {
		return AnthropicPreparation{}, errAnthropicPrefixChanged
	}

	var frozen []byte
	var frozenBacking int
	if sealed > 0 {
		stableReq := req
		stableReq.Messages = stable
		messages, err := convertAnthropicHistory(stableReq, settings.managed, prefix.messages)
		if err != nil {
			return AnthropicPreparation{}, err
		}
		if len(messages) == 0 {
			return AnthropicPreparation{}, errAnthropicPrefixChanged
		}
		frozen, frozenBacking, err = marshalAnthropicItems(messages, len(prefix.chunks) != 0)
		if err != nil {
			return AnthropicPreparation{}, err
		}
	}
	messages, err := convertAnthropicHistory(req, settings.managed, prefix.messages+sealed)
	if err != nil {
		return AnthropicPreparation{}, err
	}
	messages = finishAnthropicHistory(req, settings, messages)
	tail, _, err := marshalAnthropicItems(messages, len(prefix.chunks) != 0 || sealed > 0)
	if err != nil {
		return AnthropicPreparation{}, err
	}
	hasItems := len(prefix.chunks) != 0 || sealed > 0 || len(tail) != 0
	head, foot, err := marshalAnthropicEnvelope(anthropicRequestMap(req, settings, nil), hasItems)
	if err != nil {
		return AnthropicPreparation{}, err
	}

	retain := sealed == 0 || prefix.capacity+frozenBacking <= maxPreparedAnthropicBytes && len(prefix.chunks)+1 <= maxPreparedAnthropicChunks
	history := prefix.chunks
	nextPrefix := prefix
	bypass := false
	if sealed > 0 {
		history = append(prefix.chunks[:len(prefix.chunks):len(prefix.chunks)], frozen)
		if retain {
			nextPrefix = AnthropicPreparedPrefix{
				chunks:   history,
				capacity: prefix.capacity + frozenBacking,
				messages: prefix.messages + sealed,
				tokens:   prefix.tokens + stableTokens,
				policy:   policy,
			}
		} else {
			nextPrefix = AnthropicPreparedPrefix{}
			bypass = true
		}
	}
	size := int64(len(head) + len(tail) + len(foot))
	for _, chunk := range history {
		size += int64(len(chunk))
	}
	return AnthropicPreparation{
		Request: AnthropicPreparedRequest{head: head, history: history, tail: tail, foot: foot, size: size},
		Prefix:  nextPrefix,
		Bypass:  bypass,
	}, nil
}

// AdmitAnthropic validates unchecked suffix messages against a prepared prefix
// without encoding wire chunks. Req carries only the suffix after the prefix
// boundary and a fresh envelope; settings use the prefix token sum so retained
// arguments are not re-estimated. Error message indices match ordinary
// preparation.
func (c *Client) AdmitAnthropic(req Request, prefix AnthropicPreparedPrefix) error {
	if len(prefix.chunks) == 0 {
		return errAnthropicPrefixChanged
	}
	settings, err := prepareAnthropicRequest(&req, prefix.tokens)
	if err != nil {
		return err
	}
	policy := anthropicReplayPolicyForResolved(req.Model, settings.managed)
	if prefix.policy != policy {
		return errAnthropicPrefixChanged
	}
	_, err = convertAnthropicHistory(req, settings.managed, prefix.messages)
	return err
}

func canSealAnthropicHistory(message Message) bool {
	if message.Role != "assistant" || message.StopReason == "error" || message.StopReason == "aborted" {
		return false
	}
	// A text block always emits an assistant item. Thinking-only assistants
	// can disappear during compatibility filtering, so keep those in the tail.
	hasText := false
	for _, block := range message.Content {
		switch block.Type {
		case "toolCall":
			return false
		case "text":
			hasText = true
		}
	}
	return hasText
}

// marshalAnthropicItems keeps encoding/json's escaping and ordering, but
// leaves the enclosing brackets to the envelope. The returned backing capacity
// includes bytes lost when reslicing the original allocation.
func marshalAnthropicItems(messages []map[string]any, followsItems bool) (chunk []byte, backing int, err error) {
	if len(messages) == 0 {
		return nil, 0, nil
	}
	array, err := json.Marshal(messages)
	if err != nil {
		return nil, 0, err
	}
	backing = cap(array)
	if followsItems {
		array[0] = ','
		return array[:len(array)-1], backing, nil
	}
	return array[1 : len(array)-1], backing, nil
}

// Split the envelope at its messages field in encoding/json's sorted key
// order. No history bytes pass through the envelope encoder.
func marshalAnthropicEnvelope(fields map[string]any, hasItems bool) (head, foot []byte, err error) {
	if !hasItems {
		head, err = json.Marshal(fields)
		return head, nil, err
	}
	before, after := map[string]any{}, map[string]any{}
	for key, value := range fields {
		switch {
		case key < "messages":
			before[key] = value
		case key > "messages":
			after[key] = value
		}
	}
	head, err = json.Marshal(before)
	if err != nil {
		return nil, nil, err
	}
	foot, err = json.Marshal(after)
	if err != nil {
		return nil, nil, err
	}
	// The Anthropic envelope always has max_tokens before messages and
	// stream after it, so both objects contain fields.
	head = append(head[:len(head)-1], `,"messages":[`...)
	foot[0] = ','
	return head, append([]byte{']'}, foot...), nil
}

// Readers retain an immutable snapshot, including across later appends and
// retries. Creating a reader does not walk or copy the history chunks.
type anthropicPreparedReader struct {
	body         AnthropicPreparedRequest
	part, offset int
}

func (r *anthropicPreparedReader) Read(dst []byte) (int, error) {
	if len(dst) == 0 {
		return 0, nil
	}
	written := 0
	for written < len(dst) && r.part < len(r.body.history)+3 {
		var src []byte
		switch {
		case r.part == 0:
			src = r.body.head
		case r.part <= len(r.body.history):
			src = r.body.history[r.part-1]
		case r.part == len(r.body.history)+1:
			src = r.body.tail
		default:
			src = r.body.foot
		}
		n := copy(dst[written:], src[r.offset:])
		written += n
		r.offset += n
		if r.offset == len(src) {
			r.part++
			r.offset = 0
		}
	}
	if written == 0 {
		return 0, io.EOF
	}
	return written, nil
}

// SendAnthropicPrepared sends one immutable prepared snapshot through the
// existing Anthropic retry and streaming path.
func (c *Client) SendAnthropicPrepared(ctx context.Context, req Request, prepared AnthropicPreparedRequest, onDelta func(Delta)) (*Response, error) {
	return c.sendAnthropic(ctx, req, func() (*Response, error) {
		getBody := func() (io.ReadCloser, error) {
			return io.NopCloser(&anthropicPreparedReader{body: prepared}), nil
		}
		body, _ := getBody()
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/v1/messages", body)
		if err != nil {
			return nil, errors.New("invalid provider endpoint")
		}
		httpReq.ContentLength = prepared.size
		httpReq.GetBody = getBody
		return c.doAnthropicRequest(httpReq, onDelta, req)
	})
}
