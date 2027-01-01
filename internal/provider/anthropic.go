package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

type Client struct {
	HTTP          *http.Client
	BaseURL       string
	APIKey        string
	SessionID     string
	Headers       map[string]string
	MaxRetry      int
	IdleTimeout   time.Duration
	RetryObserver func(RetryInfo)
}

func NewClient(baseURL, apiKey string, maxRetry int, idle time.Duration) *Client {
	if baseURL == "" {
		baseURL = "https://api.anthropic.com"
	}
	baseURL = normalizeAnthropicBase(baseURL)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	transport.ResponseHeaderTimeout = 30 * time.Second
	return &Client{HTTP: &http.Client{Transport: transport}, BaseURL: baseURL, APIKey: apiKey, MaxRetry: maxRetry, IdleTimeout: idle}
}

func (c *Client) CloseIdle() { c.HTTP.CloseIdleConnections() }

func (c *Client) SetRetryObserver(observer func(RetryInfo)) { c.RetryObserver = observer }

type ErrorKind string

const (
	ErrAuth         ErrorKind = "auth"
	ErrRateLimit    ErrorKind = "rate_limit"
	ErrTransport    ErrorKind = "transport"
	ErrInvalid      ErrorKind = "invalid_request"
	ErrContextLimit ErrorKind = "context_limit"
)

type ProviderError struct {
	Kind       ErrorKind
	Status     int
	Message    string
	Reason     string // the reason the server gave, when the error body states one
	Detail     string // bounded response body used for retry classification; not displayed
	RetryAfter time.Duration
}

func (e *ProviderError) Error() string {
	if e.Status != 0 && zhipuUsageLimitPattern.MatchString(e.Message) {
		return fmt.Sprintf("%d: %s", e.Status, e.Message)
	}
	if e.Reason != "" {
		return fmt.Sprintf("%s (status %d): %s", e.Kind, e.Status, e.Reason)
	}
	return fmt.Sprintf("%s (status %d): %s", e.Kind, e.Status, e.Message)
}

func (c *Client) Send(ctx context.Context, req Request, onDelta func(Delta)) (*Response, error) {
	body, err := BuildAnthropicRequest(req)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return c.sendAnthropic(ctx, req, func() (*Response, error) {
		return c.doOnce(ctx, raw, onDelta, req)
	})
}

func (c *Client) sendAnthropic(ctx context.Context, req Request, attempt func() (*Response, error)) (*Response, error) {
	result, err := sendWithRetryObserved(ctx, c.MaxRetry, c.RetryObserver, attempt)
	if err == nil && result != nil {
		result.ThinkingLevel = ""
		if req.Model.AdaptiveThinking && req.Model.MidConvoEffort {
			result.ThinkingLevel, _ = anthropicEffort(req.Model, req.Thinking)
		}
	}
	return result, err
}

type RetryInfo struct {
	Attempt int
	Maximum int
	Delay   time.Duration
	Class   string
}

func sendWithRetry(ctx context.Context, maxRetry int, send func() (*Response, error)) (*Response, error) {
	return sendWithRetryObserved(ctx, maxRetry, nil, send)
}

func sendWithRetryObserved(ctx context.Context, maxRetry int, observer func(RetryInfo), send func() (*Response, error)) (*Response, error) {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		start := time.Now()
		resp, err := send()
		if err == nil {
			if resp != nil {
				resp.AttemptDuration = time.Since(start)
			}
			return resp, nil
		}
		// Retain the typed partial result even when cancellation caused the
		// interruption. Returning only ctx.Err would discard durable usage.
		var se *StreamInterrupt
		if errors.As(err, &se) {
			if ctx.Err() != nil {
				return se.Partial, &StreamInterrupt{Partial: se.Partial, Err: errors.Join(ctx.Err(), se.Err)}
			}
			return se.Partial, se
		}
		if ctx.Err() != nil {
			return resp, ctx.Err()
		}
		var pe *ProviderError
		if !errors.As(err, &pe) || (pe.Kind != ErrRateLimit && pe.Kind != ErrTransport) || isNonRetryableProviderLimit(pe.Message+"\n"+pe.Detail) || attempt >= maxRetry {
			return nil, err
		}
		delay := pe.RetryAfter
		if delay <= 0 {
			delay = time.Duration(1<<min(attempt, 6)) * 500 * time.Millisecond
		}
		delay = min(delay, 60*time.Second)
		if observer != nil {
			observer(RetryInfo{Attempt: attempt + 1, Maximum: maxRetry, Delay: delay, Class: string(pe.Kind)})
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func (c *Client) doOnce(ctx context.Context, raw []byte, onDelta func(Delta), req Request) (*Response, error) {
	httpReq, err := http.NewRequestWithContext(ctx, "POST", c.BaseURL+"/v1/messages", bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("invalid provider endpoint")
	}
	return c.doAnthropicRequest(httpReq, onDelta, req)
}

func (c *Client) doAnthropicRequest(httpReq *http.Request, onDelta func(Delta), req Request) (*Response, error) {
	ctx := httpReq.Context()
	httpReq.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		httpReq.Header.Set("x-api-key", c.APIKey)
	}
	httpReq.Header.Set("anthropic-version", "2023-06-01")
	if betas := anthropicBetaFeatures(req.Model, req, c.Headers); len(betas) > 0 {
		httpReq.Header.Set("anthropic-beta", strings.Join(betas, ","))
	}
	if req.Model.ProviderID() == "opencode-go" && c.SessionID != "" && !hasHeader(c.Headers, "x-opencode-session") {
		httpReq.Header.Set("x-opencode-session", c.SessionID)
	}
	for name, value := range c.Headers {
		// An empty configured value removes the header, so the endpoint does
		// not see an empty feature list.
		if strings.EqualFold(name, "anthropic-beta") && strings.TrimSpace(value) == "" {
			httpReq.Header.Del("anthropic-beta")
			continue
		}
		httpReq.Header.Set(name, value)
	}
	resp, err := c.HTTP.Do(httpReq)
	if err != nil {
		return nil, &ProviderError{Kind: ErrTransport, Message: "HTTP request failed"}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// Error bodies also need idle/cancellation handling.
		r := newStreamReader(ctx, resp.Body, c.IdleTimeout)
		defer r.close()
		resp.Body = structReadCloser{Reader: r, Closer: resp.Body}
		return nil, classifyHTTPError(resp)
	}
	result, err := parseSSE(resp.Body, c.IdleTimeout, ctx, onDelta, req)
	if err != nil {
		// Once HTTP streaming starts, never invisibly replay an incomplete turn.
		// Deliberately do not wrap a retryable ProviderError here.
		const interrupted = "provider stream interrupted: "
		detail := c.redact(err.Error())
		serr := errors.New(interrupted + detail)
		// Only the fixed incomplete-stream sentinel may cross this boundary
		// as a cause. Keep the redacted text if it changed even that detail.
		if err == ErrIncompleteAnthropicStream && detail == err.Error() {
			serr = fmt.Errorf(interrupted+"%w", err)
		}
		if result != nil {
			return result, &StreamInterrupt{Partial: result, Err: serr}
		}
		return nil, serr
	}
	return result, nil
}

type structReadCloser struct {
	io.Reader
	io.Closer
}

func (c *Client) redact(s string, extra ...string) string {
	for _, secret := range append(append([]string{c.APIKey}, headerValues(c.Headers)...), extra...) {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "[redacted]")
		}
	}
	return s
}

func hasHeader(headers map[string]string, name string) bool {
	for key := range headers {
		if strings.EqualFold(key, name) {
			return true
		}
	}
	return false
}

func headerValues(headers map[string]string) []string {
	var values []string
	for _, v := range headers {
		values = append(values, v)
	}
	return values
}

var nonOverflowPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)^(?:Throttling(?: error|Exception)|Service unavailable):`),
	regexp.MustCompile(`(?i)rate limit`),
	regexp.MustCompile(`(?i)too many requests`),
}

var overflowPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)prompt (?:is )?too long`),
	regexp.MustCompile(`(?i)prompt exceeds max length`),
	// Anthropic names the limit with an error code, so the match needs word
	// boundaries: a gateway error such as plugin_request_too_large is a
	// plugin failure, not a full context (Pi 1.6.1).
	regexp.MustCompile(`(?i)(?:^|[^a-z0-9_])request_too_large(?:[^a-z0-9_]|$)`),
	// OpenCode Go request byte-size limit, reported as HTTP 400.
	regexp.MustCompile(`(?i)decoded body exceeds \d+ bytes`),
	regexp.MustCompile(`(?i)input is too long for requested model`),
	regexp.MustCompile(`(?i)exceeds the context window`),
	regexp.MustCompile(`(?i)exceeds (?:the )?(?:model'?s )?maximum context length(?: of [\d,]+ tokens?|\s*\([\d,]+\))`),
	regexp.MustCompile(`(?i)input token count.*exceeds the maximum`),
	regexp.MustCompile(`(?i)maximum prompt length is \d+`),
	regexp.MustCompile(`(?i)reduce the length of the messages`),
	regexp.MustCompile(`(?i)maximum context length is \d+ tokens`),
	regexp.MustCompile(`(?i)exceeds (?:the )?maximum allowed input length of [\d,]+ tokens?`),
	regexp.MustCompile(`(?i)input \(\d+ tokens\) is longer than the model'?s context length \(\d+ tokens\)`),
	regexp.MustCompile(`(?i)exceeds the limit of \d+`),
	regexp.MustCompile(`(?i)exceeds the available context size`),
	regexp.MustCompile(`(?i)greater than the context length`),
	regexp.MustCompile(`(?i)context window exceeds limit`),
	regexp.MustCompile(`(?i)exceeded model token limit`),
	regexp.MustCompile(`(?i)too large for model with \d+ maximum context length`),
	regexp.MustCompile(`(?i)prompt has [\d,]+ tokens?, but the configured context size is [\d,]+ tokens?`),
	regexp.MustCompile(`(?i)model_context_window_exceeded`),
	regexp.MustCompile(`(?i)prompt too long; exceeded (?:max )?context length`),
	regexp.MustCompile(`(?i)range of input length should be`),
	regexp.MustCompile(`(?i)context[_ ]length[_ ]exceeded`),
	regexp.MustCompile(`(?i)too many tokens`),
	regexp.MustCompile(`(?i)token limit exceeded`),
}

func extractErrorMessage(body string) string {
	var env struct {
		Error   any    `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(body), &env); err == nil {
		if env.Message != "" {
			return env.Message
		}
		switch v := env.Error.(type) {
		case string:
			return v
		case map[string]any:
			if msg, ok := v["message"].(string); ok && msg != "" {
				return msg
			}
		}
	}
	return body
}

func isContextOverflow(status int, body string) bool {
	msg := extractErrorMessage(body)
	for _, p := range nonOverflowPatterns {
		if p.MatchString(body) || p.MatchString(msg) {
			return false
		}
	}
	if status == http.StatusRequestEntityTooLarge { // 413
		return true
	}
	if status != http.StatusBadRequest { // 400
		return false
	}
	for _, p := range overflowPatterns {
		if p.MatchString(body) || p.MatchString(msg) {
			return true
		}
	}
	return false
}

func classifyHTTPError(resp *http.Response) *ProviderError {
	// Do not echo response bodies: gateways can echo request headers or prompts.
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	kind := ErrInvalid
	switch {
	case resp.StatusCode == 401 || resp.StatusCode == 403:
		kind = ErrAuth
	case resp.StatusCode == 429:
		kind = ErrRateLimit
	case resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusConflict || resp.StatusCode >= 500:
		kind = ErrTransport
	case isContextOverflow(resp.StatusCode, string(b)):
		kind = ErrContextLimit
	}
	msg := http.StatusText(resp.StatusCode)
	// Pi preserves Zhipu/Z.ai's structured 1308 limit error so the user sees
	// when the provider quota resets, and its retry classifier treats the
	// account limit as non-retryable. Keep other response bodies private: some
	// gateways echo request data or credentials.
	if resp.StatusCode == http.StatusTooManyRequests && zhipuUsageLimitPattern.MatchString(string(b)) {
		msg = strings.TrimSpace(string(b))
	}
	if msg == "" {
		if resp.StatusCode == 529 {
			msg = "Overloaded"
		} else {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
	}
	return &ProviderError{Kind: kind, Status: resp.StatusCode, Message: msg, Reason: providerReason(b), Detail: string(b), RetryAfter: parseRetryAfter(resp.Header.Get("retry-after"))}
}

// providerReason reads the reason from a structured error body. A gateway can
// echo request data, so only a single-line message from a known error shape
// is used, and it is bounded.
func providerReason(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var payload struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return ""
	}
	reason := payload.Message
	if len(payload.Error) > 0 {
		var asObject struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(payload.Error, &asObject) == nil && asObject.Message != "" {
			reason = asObject.Message
		} else {
			var asString string
			if json.Unmarshal(payload.Error, &asString) == nil && asString != "" {
				reason = asString
			}
		}
	}
	reason = strings.Join(strings.Fields(reason), " ")
	if reason == "" {
		return ""
	}
	if runes := []rune(reason); len(runes) > 300 {
		return string(runes[:300]) + "..."
	}
	return reason
}

func parseRetryAfter(s string) time.Duration {
	if secs, err := strconv.ParseFloat(s, 64); err == nil && secs >= 0 && secs <= 86400 {
		return time.Duration(secs * float64(time.Second))
	}
	if date, err := http.ParseTime(s); err == nil {
		return max(time.Until(date), 0)
	}
	return 0
}

// A single synchronous reader owns the stream. Cancellation/idle timeout closes
// the body instead of leaving a blocked goroutine behind for every line read.
type streamReader struct {
	ctx     context.Context
	r       io.Reader
	closer  io.Closer
	idle    time.Duration
	stop    func() bool
	timeout atomic.Bool
}

func newStreamReader(ctx context.Context, r io.Reader, idle time.Duration) *streamReader {
	s := &streamReader{ctx: ctx, r: r, idle: idle}
	if closer, ok := r.(io.Closer); ok {
		s.closer = closer
		s.stop = context.AfterFunc(ctx, func() { closer.Close() })
	}
	return s
}

func (s *streamReader) close() {
	if s.stop != nil {
		s.stop()
	}
}

func (s *streamReader) Read(p []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	var timer *time.Timer
	if s.idle > 0 && s.closer != nil {
		timer = time.AfterFunc(s.idle, func() {
			s.timeout.Store(true)
			s.closer.Close()
		})
		defer timer.Stop()
	}
	n, err := s.r.Read(p)
	if s.ctx.Err() != nil {
		return n, s.ctx.Err()
	}
	if s.timeout.Load() {
		return n, fmt.Errorf("idle timeout reading provider stream")
	}
	return n, err
}

const maxStreamBytes = 32 * 1024 * 1024

// newSSEScanner limits input to maxStreamBytes+1. The extra byte lets callers
// observe an oversized stream and reject it after their byte checks. A nil
// initial buffer lets bufio.Scanner grow lazily for large lines.
func newSSEScanner(r io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(io.LimitReader(r, maxStreamBytes+1))
	scanner.Buffer(nil, maxStreamBytes+1)
	return scanner
}

func parseSSE(r io.Reader, idle time.Duration, ctx context.Context, onDelta func(Delta), req Request) (*Response, error) {
	sr := newStreamReader(ctx, r, idle)
	defer sr.close()
	br := bufio.NewReader(sr)
	resp := &Response{Model: req.Model.ID, ThinkingLevel: req.Thinking}
	type pendingBlock struct {
		block                     Block
		text, thinking, sig, args strings.Builder
		open                      bool
	}
	blocks := map[int]*pendingBlock{}
	toolIDs := map[string]bool{}
	var order []int
	started, stopped := false, false
	var eventName string
	var data []string
	total := 0
	emit := func() error {
		defer func() { eventName, data = "", nil }()
		if len(data) == 0 {
			return nil
		}
		var p struct {
			Type    string `json:"type"`
			Index   int    `json:"index"`
			Message struct {
				ID    string         `json:"id"`
				Model string         `json:"model"`
				Usage map[string]any `json:"usage"`
			} `json:"message"`
			ContentBlock struct {
				Type      string         `json:"type"`
				ID        string         `json:"id"`
				Name      string         `json:"name"`
				Text      string         `json:"text"`
				Thinking  string         `json:"thinking"`
				Signature string         `json:"signature"`
				Data      string         `json:"data"`
				Input     map[string]any `json:"input"`
			} `json:"content_block"`
			Delta struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				Thinking    string `json:"thinking"`
				Signature   string `json:"signature"`
				PartialJSON string `json:"partial_json"`
				StopReason  string `json:"stop_reason"`
			} `json:"delta"`
			Usage map[string]any `json:"usage"`
		}
		encoded := strings.Join(data, "\n")
		if !json.Valid([]byte(encoded)) {
			return fmt.Errorf("malformed SSE data for event %q", eventName)
		}
		dec := json.NewDecoder(strings.NewReader(encoded))
		dec.UseNumber()
		if err := dec.Decode(&p); err != nil {
			return fmt.Errorf("malformed SSE data for event %q", eventName)
		}
		if eventName == "" {
			eventName = p.Type
		}
		// A single read can buffer the rest of the response. After cancellation
		// keep reported usage, but do not dispatch more content or accept a stop.
		if err := ctx.Err(); err != nil && eventName != "message_start" && eventName != "message_delta" {
			return err
		}
		switch eventName {
		case "message_start":
			if started {
				return fmt.Errorf("duplicate message_start")
			}
			started = true
			resp.ResponseID = p.Message.ID
			if p.Message.Model != "" {
				resp.Model = p.Message.Model
			}
			mergeUsage(&resp.Usage, p.Message.Usage)
		case "content_block_start":
			if !started || blocks[p.Index] != nil {
				return fmt.Errorf("invalid content block start")
			}
			b := p.ContentBlock
			pb := &pendingBlock{open: true, block: Block{Type: b.Type, ID: b.ID, Name: b.Name, Arguments: b.Input}}
			// Seed amortized buffers with any start-event payload (F08).
			switch b.Type {
			case "text":
				pb.text.WriteString(b.Text)
				if b.Text != "" && onDelta != nil {
					onDelta(Delta{Kind: DeltaText, Text: b.Text})
				}
			case "thinking":
				pb.thinking.WriteString(b.Thinking)
				pb.sig.WriteString(b.Signature)
				if b.Thinking != "" && onDelta != nil {
					onDelta(Delta{Kind: DeltaThinking, Text: b.Thinking})
				}
			case "redacted_thinking":
				pb.block.Type, pb.block.Redacted, pb.thinking, pb.sig = "thinking", true, strings.Builder{}, strings.Builder{}
				pb.sig.WriteString(b.Data)
			case "tool_use":
				if toolIDs[b.ID] {
					return fmt.Errorf("duplicate tool call ID")
				}
				toolIDs[b.ID] = true
				if b.ID == "" || b.Name == "" {
					return fmt.Errorf("tool call missing ID or name")
				}
				pb.block.Type = "toolCall"
			default:
				return fmt.Errorf("unsupported streamed content %q", b.Type)
			}
			blocks[p.Index] = pb
			order = append(order, p.Index)
		case "content_block_delta":
			pb := blocks[p.Index]
			if pb == nil || !pb.open {
				return fmt.Errorf("delta for inactive content block")
			}
			switch p.Delta.Type {
			case "text_delta":
				if pb.block.Type != "text" {
					return fmt.Errorf("text delta in non-text block")
				}
				pb.text.WriteString(p.Delta.Text)
				if onDelta != nil {
					onDelta(Delta{Kind: DeltaText, Text: p.Delta.Text})
				}
			case "thinking_delta":
				if pb.block.Type != "thinking" {
					return fmt.Errorf("thinking delta in non-thinking block")
				}
				pb.thinking.WriteString(p.Delta.Thinking)
				if p.Delta.Thinking != "" && onDelta != nil {
					onDelta(Delta{Kind: DeltaThinking, Text: p.Delta.Thinking})
				}
			case "signature_delta":
				if pb.block.Type != "thinking" {
					return fmt.Errorf("signature delta in non-thinking block")
				}
				pb.sig.WriteString(p.Delta.Signature)
			case "input_json_delta":
				if pb.block.Type != "toolCall" {
					return fmt.Errorf("input delta in non-tool block")
				}
				pb.args.WriteString(p.Delta.PartialJSON)
			default:
				return fmt.Errorf("unsupported streamed delta %q", p.Delta.Type)
			}
		case "content_block_stop":
			pb := blocks[p.Index]
			if pb == nil || !pb.open {
				return fmt.Errorf("stop for inactive content block")
			}
			pb.open = false
			if pb.block.Type == "toolCall" {
				if pb.args.Len() > 0 {
					if !json.Valid([]byte(pb.args.String())) {
						return fmt.Errorf("invalid completed tool-call arguments")
					}
					dec := json.NewDecoder(strings.NewReader(pb.args.String()))
					dec.UseNumber()
					if err := dec.Decode(&pb.block.Arguments); err != nil || pb.block.Arguments == nil {
						return fmt.Errorf("invalid completed tool-call arguments")
					}
				}
				if pb.block.Arguments == nil {
					pb.block.Arguments = map[string]any{}
				}
			}
		case "message_delta":
			if p.Delta.StopReason != "" {
				resp.StopReason = mapStop(p.Delta.StopReason, false)
			}
			mergeUsage(&resp.Usage, p.Usage)
		case "message_stop":
			stopped = true
		case "error":
			return fmt.Errorf("provider returned an SSE error")
		case "ping":
		default:
			return fmt.Errorf("unsupported SSE event %q", eventName)
		}
		return nil
	}
	for !stopped {
		part, err := br.ReadSlice('\n')
		total += len(part)
		if total > maxStreamBytes {
			return resp, fmt.Errorf("provider stream exceeds 32 MiB")
		}
		// A complete line borrows ReadSlice storage, which is copied by the
		// string conversion below before the next read. A line that fills the
		// buffer must own its fragments before reading again.
		line := part
		if err == bufio.ErrBufferFull {
			line = bytes.Clone(part)
			for err == bufio.ErrBufferFull {
				part, err = br.ReadSlice('\n')
				total += len(part)
				if total > maxStreamBytes {
					return resp, fmt.Errorf("provider stream exceeds 32 MiB")
				}
				line = append(line, part...)
			}
		}
		// An empty read on cancellation or disconnect is not the blank
		// line that ends an event. Only clean EOF can finish a pending event.
		if err != nil && err != io.EOF {
			return resp, err
		}
		t := strings.TrimRight(string(line), "\r\n")
		switch {
		case t == "":
			if e := emit(); e != nil {
				return resp, e
			}
		case strings.HasPrefix(t, "event:"):
			eventName = strings.TrimSpace(t[6:])
		case strings.HasPrefix(t, "data:"):
			data = append(data, strings.TrimPrefix(t[5:], " "))
		}
		if err == io.EOF {
			if len(data) > 0 {
				if e := emit(); e != nil {
					return resp, e
				}
			}
			break
		}
	}
	if !started || !stopped || resp.StopReason == "" {
		return resp, ErrIncompleteAnthropicStream
	}
	var respText, respThinking strings.Builder
	for _, idx := range order {
		pb := blocks[idx]
		if pb.open {
			return resp, fmt.Errorf("incomplete content block %d", idx)
		}
		switch pb.block.Type {
		case "text":
			pb.block.Text = pb.text.String()
			respText.WriteString(pb.block.Text)
		case "thinking":
			pb.block.Thinking = pb.thinking.String()
			pb.block.ThinkingSignature = pb.sig.String()
			respThinking.WriteString(pb.block.Thinking)
		case "toolCall":
			resp.ToolCalls = append(resp.ToolCalls, pb.block)
		}
		resp.Content = append(resp.Content, pb.block)
	}
	resp.Text, resp.Thinking = respText.String(), respThinking.String()
	return resp, nil
}

func num(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case json.Number:
		f, _ := n.Float64()
		return f
	}
	return 0
}

func mergeUsage(out *Usage, u map[string]any) {
	for key, dest := range map[string]*int64{"input_tokens": &out.Input, "output_tokens": &out.Output, "cache_read_input_tokens": &out.CacheRead, "cache_creation_input_tokens": &out.CacheWrite} {
		if v, ok := u[key]; ok {
			*dest = int64(num(v))
		}
	}
	if cache, ok := u["cache_creation"].(map[string]any); ok {
		if n, ok := cache["ephemeral_1h_input_tokens"]; ok {
			count := int64(num(n))
			out.CacheWrite1h = &count
		}
	}
	out.TotalTokens = out.Input + out.Output + out.CacheRead + out.CacheWrite
}

func usageFrom(u map[string]any) Usage { var out Usage; mergeUsage(&out, u); return out }

// ErrIncompleteAnthropicStream marks an Anthropic response that ended without
// the start, stop reason, or terminal event required to accept it as complete.
var ErrIncompleteAnthropicStream = errors.New("incomplete provider response: missing message_start, stop reason, or message_stop")

func mapStop(sr string, hasTools bool) string {
	switch sr {
	case "tool_use":
		return "toolUse"
	case "max_tokens":
		return "length"
	case "end_turn", "stop_sequence":
		return "stop"
	default:
		return "error"
	}
}
