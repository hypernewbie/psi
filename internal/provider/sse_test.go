package provider

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"
)

func sseStream(chunks []string) io.Reader {
	// Simulate fragmented TCP reads: join then split into tiny pieces.
	full := strings.Join(chunks, "")
	parts := []string{}
	for i := 0; i < len(full); i += 7 {
		end := i + 7
		if end > len(full) {
			end = len(full)
		}
		parts = append(parts, full[i:end])
	}
	pr, pw := io.Pipe()
	go func() {
		for _, p := range parts {
			pw.Write([]byte(p))
		}
		pw.Close()
	}()
	return pr
}

func TestParseSSEFragmented(t *testing.T) {
	chunks := []string{
		"event: message_start\ndata: {\"message\":{\"id\":\"m1\",\"model\":\"claude-x\",\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n",
		"event: content_block_start\ndata: {\"index\":0,\"content_block\":{\"type\":\"text\"}}\n\n",
		"event: content_block_delta\ndata: {\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hel\"}}\n\n",
		"event: content_block_delta\ndata: {\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"lo 🌍\"}}\n\n",
		"event: content_block_stop\ndata: {\"index\":0}\n\n",
		"event: message_delta\ndata: {\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"input_tokens\":1,\"output_tokens\":5}}\n\n",
		"event: message_stop\ndata: {}\n\n",
	}
	var deltas []string
	resp, err := parseSSE(sseStream(chunks), 5*time.Second, context.Background(), TextOnly(func(s string) { deltas = append(deltas, s) }), Request{Model: ModelMeta{ID: "claude-x"}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "hello 🌍" {
		t.Errorf("text=%q deltas=%v", resp.Text, deltas)
	}
	if resp.StopReason != "stop" || resp.Usage.Output != 5 {
		t.Errorf("resp=%+v", resp)
	}
}

func TestParseSSEReadBoundaries(t *testing.T) {
	prefix := `event: message_start
data: {"message":{"id":"fixture"}}

event: content_block_start
data: {"index":0,"content_block":{"type":"text"}}

event: content_block_delta
data: {"index":0,"delta":{"type":"text_delta","text":"hello 🌍\nline"}}

`
	prefix = strings.ReplaceAll(prefix, "\n", "\r\n")
	ending := "event: content_block_stop\r\ndata: {\"index\":0}\r\n\r\nevent: message_delta\r\ndata: {\"delta\":{\"stop_reason\":\"end_turn\"}}\r\n\r\nevent: message_stop\r\ndata: {}\r\n\r\n"
	parse := func(r io.Reader) ([]string, error) {
		var got []string
		_, err := parseSSE(r, 0, t.Context(), TextOnly(func(text string) { got = append(got, text) }), Request{})
		return got, err
	}
	full := prefix + ending
	want, err := parse(strings.NewReader(full))
	if err != nil || !slices.Equal(want, []string{"hello 🌍\nline"}) {
		t.Fatalf("whole response: got %q, err=%v", want, err)
	}
	for _, cut := range []int{strings.Index(full, "🌍") + 1, strings.Index(full, "\r\n") + 1, strings.Index(full, `\nline`) + 1} {
		got, err := parse(io.MultiReader(strings.NewReader(full[:cut]), strings.NewReader(full[cut:])))
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("cut %d: got %q, err=%v", cut, got, err)
		}
	}
	truncated := `event: content_block_delta
data: {"index":0,"delta":{"type":"text_delta","text":"UNFINISHED`
	got, err := parse(io.MultiReader(strings.NewReader(prefix), strings.NewReader(truncated)))
	if err == nil || !slices.Equal(got, want) {
		t.Fatalf("incomplete JSON delta: got %q, err=%v", got, err)
	}
	got, err = parse(iotest.ErrReader(io.ErrUnexpectedEOF))
	if !errors.Is(err, io.ErrUnexpectedEOF) || len(got) != 0 {
		t.Fatalf("read failure before first delta: got %q, err=%v", got, err)
	}
}

type stalledSSEBody struct {
	prefix          *strings.Reader
	entered, closed chan struct{}
	closeOnce       sync.Once
}

func (r *stalledSSEBody) Read(p []byte) (int, error) {
	if r.prefix.Len() != 0 {
		return r.prefix.Read(p)
	}
	close(r.entered)
	<-r.closed
	return 0, io.ErrClosedPipe
}

func (r *stalledSSEBody) Close() error {
	r.closeOnce.Do(func() { close(r.closed) })
	return nil
}

func TestParseSSECancellationClosesStalledReader(t *testing.T) {
	prefix := "event: message_start\ndata: {\"message\":{\"id\":\"fixture\"}}\n\n" +
		"event: content_block_start\ndata: {\"index\":0,\"content_block\":{\"type\":\"text\"}}\n\n" +
		"event: content_block_delta\ndata: {\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"accepted\"}}\n\n"
	body := &stalledSSEBody{prefix: strings.NewReader(prefix), entered: make(chan struct{}), closed: make(chan struct{})}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	var got []string
	go func() {
		_, err := parseSSE(body, 0, ctx, TextOnly(func(text string) { got = append(got, text) }), Request{})
		done <- err
	}()
	select {
	case <-body.entered:
	case err := <-done:
		t.Fatalf("parser returned before the stalled read: %v", err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) || !slices.Equal(got, []string{"accepted"}) {
		t.Fatalf("cancelled response got %q, err=%v", got, err)
	}
	select {
	case <-body.closed:
	default:
		t.Fatal("reader remained open after cancellation")
	}
}

func TestParseSSEToolCalls(t *testing.T) {
	chunks := []string{
		"event: message_start\ndata: {\"message\":{\"id\":\"m1\"}}\n\n",
		"event: content_block_start\ndata: {\"index\":0,\"content_block\":{\"type\":\"text\"}}\n\n",
		"event: content_block_delta\ndata: {\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"doing\"}}\n\n",
		"event: content_block_stop\ndata: {\"index\":0}\n\n",
		"event: content_block_start\ndata: {\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"c1\",\"name\":\"read\"}}\n\n",
		"event: content_block_delta\ndata: {\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"path\\\": \"}}\n\n",
		"event: content_block_delta\ndata: {\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"\\\"a\\\"}\" }}\n\n",
		"event: content_block_stop\ndata: {\"index\":1}\n\n",
		"event: message_delta\ndata: {\"delta\":{\"stop_reason\":\"tool_use\"}}\n\n",
		"event: message_stop\ndata: {}\n\n",
	}
	resp, err := parseSSE(sseStream(chunks), 5*time.Second, context.Background(), nil, Request{Model: ModelMeta{ID: "m"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Arguments["path"] != "a" {
		t.Errorf("calls=%+v", resp.ToolCalls)
	}
	if resp.StopReason != "toolUse" {
		t.Errorf("stop=%q", resp.StopReason)
	}
}

func TestParseSSEIncompleteToolRejected(t *testing.T) {
	chunks := []string{
		"event: content_block_start\ndata: {\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"c1\",\"name\":\"read\"}}\n\n",
		"event: content_block_delta\ndata: {\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"path\\\": \"}}\n\n",
		"event: message_stop\ndata: {}\n\n",
	}
	if _, err := parseSSE(sseStream(chunks), 5*time.Second, context.Background(), nil, Request{}); err == nil {
		t.Errorf("incomplete tool must be ineligible")
	}
}

func TestParseSSEUsageOnlyAndMultiline(t *testing.T) {
	// Multiline data record split across reads.
	payload := "{\"message\":{\"id\":\"m9\"}}"
	chunks := []string{"event: message_start\ndata: " + payload + "\n\n", "event: message_delta\ndata: {\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"input_tokens\":3,\"output_tokens\":4}}\n\n", "event: message_stop\ndata: {}\n\n"}
	resp, err := parseSSE(sseStream(chunks), 5*time.Second, context.Background(), nil, Request{})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Usage.TotalTokens != 7 {
		t.Errorf("usage=%+v", resp.Usage)
	}
}

func TestClassifyErrors(t *testing.T) {
	if k := (&ProviderError{Kind: ErrRateLimit}).Kind; k != ErrRateLimit {
		t.Errorf("kind")
	}
}

func TestParseSSELargeMultilineDelta(t *testing.T) {
	var payload strings.Builder
	for i := 0; i < 9000; i++ {
		payload.WriteByte(byte('a' + i%26))
	}
	text := payload.String()
	// Start a second data line before the delta object, at a JSON token boundary.
	chunks := deltaStream(1, "text", func(int) string {
		return "\ndata: " + `{"type":"text_delta","text":"` + text + `"}`
	})
	const deltaIndex = 2 // After message_start and content_block_start.
	valid := strings.Join(chunks, "")
	for _, tc := range []struct{ name, stream string }{
		{name: "usual ending", stream: valid},
		{name: "no newline after message_stop", stream: strings.TrimRight(valid, "\n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			var got string
			resp, err := parseSSE(strings.NewReader(tc.stream), 0, context.Background(), TextOnly(func(s string) {
				calls++
				got += s
			}), Request{Model: ModelMeta{ID: "claude-x"}})
			if err != nil {
				t.Fatal(err)
			}
			if resp.Text != text {
				t.Fatalf("response text = %d bytes, want %d exact bytes", len(resp.Text), len(text))
			}
			if calls != 1 || got != text {
				t.Fatalf("text callbacks = %d with %d bytes, want one exact payload", calls, len(got))
			}
			if resp.StopReason != "stop" {
				t.Fatalf("stop reason = %q, want stop", resp.StopReason)
			}
		})
	}
	t.Run("trailing JSON after delta", func(t *testing.T) {
		badChunks := append([]string(nil), chunks...)
		badChunks[deltaIndex] = strings.TrimSuffix(badChunks[deltaIndex], "\n\n") + " {}\n\n"
		bad := strings.Join(badChunks, "")
		var calls int
		_, err := parseSSE(strings.NewReader(bad), 0, context.Background(), TextOnly(func(string) { calls++ }), Request{Model: ModelMeta{ID: "claude-x"}})
		if err == nil || !strings.Contains(err.Error(), `malformed SSE data for event "content_block_delta"`) {
			t.Fatalf("error = %v, want malformed SSE data for content_block_delta", err)
		}
		if calls != 0 {
			t.Fatalf("text callbacks = %d, want 0", calls)
		}
	})
}
