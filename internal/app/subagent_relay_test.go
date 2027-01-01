package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/tools"
)

type subagentBenchmarkProvider struct{}

var subagentBenchmarkDeltas = []provider.Delta{
	{Kind: provider.DeltaThinking, Text: "Finding the call site."},
	{Kind: provider.DeltaText, Text: "Found "},
	{Kind: provider.DeltaText, Text: "the call site."},
}

var subagentBenchmarkResponse = provider.Response{
	Content: []provider.Block{
		{Type: "thinking", Thinking: "Finding the call site.", ThinkingSignature: "opaque-signature"},
		{Type: "text", Text: "Found the call site."},
		{Type: "toolCall", Name: "agent_report", ID: "report-1", Arguments: map[string]any{"text": "Found it."}},
	},
	StopReason: "toolUse",
	Usage:      provider.Usage{Input: 150, Output: 35},
}

func (subagentBenchmarkProvider) CloseIdle() {}

func (subagentBenchmarkProvider) Send(_ context.Context, _ provider.Request, delta func(provider.Delta)) (*provider.Response, error) {
	for _, d := range subagentBenchmarkDeltas {
		delta(d)
	}
	return &subagentBenchmarkResponse, nil
}

func TestSubagentRelayBackpressure(t *testing.T) {
	for _, cancelWrite := range []bool{false, true} {
		name := "ordered delivery"
		if cancelWrite {
			name = "cancel blocked write"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				link := newSubagentLink("researcher-1")
				finished := make(chan error, 1)
				go func() {
					finished <- relaySubagentInference(ctx, subagentBenchmarkProvider{}, provider.Request{}, "researcher-1", 1, func(frame subagentInferenceReply) error {
						data, err := encodeSubagentFrame(frame)
						if err != nil {
							return err
						}
						_, err = link.writeFrame(ctx, data)
						return err
					})
				}()
				first := <-link.input
				synctest.Wait()
				select {
				case <-link.input:
					t.Fatal("second write advanced before the first was acknowledged")
				case err := <-finished:
					t.Fatalf("relay settled with an unacknowledged write: %v", err)
				default:
				}
				if cancelWrite {
					cancel()
					if err := <-finished; !errors.Is(err, context.Canceled) {
						t.Fatalf("blocked relay returned %v", err)
					}
					return
				}
				for i, want := range subagentBenchmarkDeltas {
					frame := first
					if i != 0 {
						frame = <-link.input
					}
					reply, err := decodeSubagentInferenceReply(frame.data)
					close(frame.done)
					if err != nil || reply.Delta == nil || *reply.Delta != want {
						t.Errorf("delta %d changed: %v", i, err)
					}
				}
				last := <-link.input
				reply, err := decodeSubagentInferenceReply(last.data)
				close(last.done)
				if err != nil || !reflect.DeepEqual(reply.Response, &subagentBenchmarkResponse) {
					t.Errorf("completed response changed: %v", err)
				}
				if err := <-finished; err != nil {
					t.Errorf("relay failed: %v", err)
				}
			})
		})
	}
}

type subagentInterruptedProvider struct{}

func (subagentInterruptedProvider) CloseIdle() {}

func (subagentInterruptedProvider) Send(context.Context, provider.Request, func(provider.Delta)) (*provider.Response, error) {
	return nil, &provider.StreamInterrupt{Err: errors.New("synthetic private error body"), Partial: &provider.Response{
		Usage:   provider.Usage{Input: 31},
		Content: []provider.Block{{Type: "toolCall", ID: "not-a-completed-turn", Name: "agent_report"}},
	}}
}

func TestSubagentRelayPartialUsage(t *testing.T) {
	var replies []subagentInferenceReply
	err := relaySubagentInference(t.Context(), subagentInterruptedProvider{}, provider.Request{}, "researcher-1", 1, func(reply subagentInferenceReply) error {
		replies = append(replies, reply)
		encoded := mustEncode(t, reply)
		if bytes.Contains(encoded, []byte("synthetic private error body")) || bytes.Contains(encoded, []byte("not-a-completed-turn")) {
			t.Fatal("failed relay included the provider error or a partial tool result")
		}
		return nil
	})
	if err != nil || len(replies) != 1 || !replies[0].Failure || replies[0].Usage == nil || replies[0].Usage.Input != 31 || replies[0].Response != nil {
		t.Fatalf("relay did not retain exactly the known usage: %v", err)
	}
}

func TestSubagentRelayRequiresCompletionsFinishForFileChanges(t *testing.T) {
	for _, tc := range []struct {
		name, call, arguments string
		grants                []string
		finished, reject      bool
	}{
		{"interrupted edit", tools.Edit, `{"path":"note.txt","edits":[{"oldText":"alpha","newText":"beta"}]}`, []string{tools.Edit}, false, true},
		{"interrupted write", tools.Write, `{"path":"note.txt","content":"beta"}`, []string{tools.Write}, false, true},
		{"finished edit", tools.Edit, `{"path":"note.txt","edits":[{"oldText":"alpha","newText":"beta"}]}`, []string{tools.Edit}, true, false},
		{"read in file mode", tools.Read, `{"path":"note.txt"}`, []string{tools.Read, tools.Edit}, false, false},
		{"ungranted edit", tools.Edit, `{"path":"note.txt","edits":[{"oldText":"alpha","newText":"beta"}]}`, []string{tools.Read}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := subagentToolCallRawSSE(t, "call-1", tc.call, tc.arguments)
			if !tc.finished {
				stream = strings.SplitN(stream, "\n\n", 2)[0] + "\n\n"
			}
			client := provider.NewCompletionsClient("https://model.example.test/v1", "synthetic-key", 0, 0)
			defer client.CloseIdle()
			calls := 0
			client.HTTP.Transport = roundTripperFunc(func(*http.Request) (*http.Response, error) {
				calls++
				return &http.Response{
					StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}},
					Body: io.NopCloser(strings.NewReader(stream)),
				}, nil
			})
			request := provider.Request{
				Model: provider.ModelMeta{
					Provider: "synthetic", API: "openai-completions", ID: "fixture", Custom: true, MaxTokens: 256,
					Compat: map[string]json.RawMessage{"supportsFinishReason": json.RawMessage(`false`)},
				},
				Tools: tools.Definitions(tc.grants),
			}
			var replies []subagentInferenceReply
			err := relaySubagentInference(t.Context(), client, request, "researcher-1", 1, func(reply subagentInferenceReply) error {
				replies = append(replies, reply)
				return nil
			})
			if err != nil || calls != 1 || len(replies) != 1 {
				t.Fatalf("relay sent %d requests and %d frames, error: %v", calls, len(replies), err)
			}
			reply := replies[0]
			if tc.reject {
				if !reply.Failure || reply.Response != nil {
					t.Fatalf("relay forwarded an unconfirmed file change: %+v", reply)
				}
				return
			}
			if reply.Failure || reply.Response == nil || len(reply.Response.ToolCalls) != 1 || reply.Response.ToolCalls[0].Name != tc.call {
				t.Fatalf("relay did not forward the allowed response: %+v", reply)
			}
		})
	}
}

type subagentStalledBody struct {
	ctx     context.Context
	reading chan struct{}
}

func (body *subagentStalledBody) Read([]byte) (int, error) {
	close(body.reading)
	<-body.ctx.Done()
	return 0, body.ctx.Err()
}

func (*subagentStalledBody) Close() error { return nil }

func TestSubagentInferenceExpiry(t *testing.T) {
	for _, name := range []string{"stalled headers", "stalled body"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				entered := make(chan struct{})
				client := provider.NewCompletionsClient("https://model.example.test/v1", "synthetic-key", 0, 0)
				defer client.CloseIdle()
				calls := 0
				client.HTTP.Transport = roundTripperFunc(func(req *http.Request) (*http.Response, error) {
					calls++
					if name == "stalled headers" {
						close(entered)
						<-req.Context().Done()
						return nil, req.Context().Err()
					}
					return &http.Response{
						StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}},
						Body: &subagentStalledBody{ctx: req.Context(), reading: entered},
					}, nil
				})
				ctx, cancel := context.WithTimeout(t.Context(), subagentMaxDeadline)
				defer cancel()
				request := provider.Request{Model: provider.ModelMeta{
					Provider: "synthetic", API: "openai-completions", ID: "fixture", Custom: true, MaxTokens: 256,
				}}
				written := 0
				done := make(chan error, 1)
				go func() {
					done <- relaySubagentInference(ctx, client, request, "researcher-1", 1, func(subagentInferenceReply) error {
						written++
						return errors.New("expired inference must not emit a reply")
					})
				}()
				select {
				case <-entered:
				case err := <-done:
					t.Fatalf("inference did not reach the transport: %v", err)
				}
				if ctx.Err() != nil {
					t.Fatal("inference started after its deadline")
				}
				// Waiting at the barrier advances only the synthetic clock.
				if err := <-done; calls != 1 || written != 0 || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("inference expired with %d calls, %d replies and error %v", calls, written, err)
				}
			})
		})
	}
}

func TestSubagentPreservesToolArgumentNumbers(t *testing.T) {
	// The provider parsers preserve numbers rather than round through float64.
	// The reply and the next request must preserve that same wire value.
	const exact = "9007199254740993" // 2^53 + 1 is not representable as float64.
	block := provider.Block{Type: "toolCall", ID: "read-1", Name: "read", Arguments: map[string]any{
		"offset": json.Number(exact), "nested": []any{map[string]any{"n": json.Number(exact)}},
	}}
	want, err := json.Marshal(block.Arguments)
	if err != nil {
		t.Fatal(err)
	}
	checkArgs := func(t *testing.T, got provider.Block) {
		t.Helper()
		args, err := json.Marshal(got.Arguments)
		if err != nil || !bytes.Equal(args, want) {
			t.Fatalf("tool argument numbers changed in transit: got %s, want %s (%v)", args, want, err)
		}
	}
	duplicateKey := func(t *testing.T, line []byte) []byte {
		t.Helper()
		duplicate := bytes.Replace(line, []byte(`"n":`+exact), []byte(`"n":1,"n":`+exact), 1)
		if bytes.Equal(duplicate, line) {
			t.Fatal("fixture did not insert a duplicate name")
		}
		return duplicate
	}
	t.Run("host to worker", func(t *testing.T) {
		line := mustEncode(t, subagentInferenceReply{
			Type: subagentFrameReply, ID: "fixture", Call: 1,
			Response: &provider.Response{Content: []provider.Block{block}, ToolCalls: []provider.Block{block}},
		})
		reply, err := decodeSubagentInferenceReply(line)
		if err != nil || reply.Response == nil || len(reply.Response.Content) != 1 || len(reply.Response.ToolCalls) != 1 {
			t.Fatalf("missing completed tool call: %v", err)
		}
		checkArgs(t, reply.Response.Content[0])
		checkArgs(t, reply.Response.ToolCalls[0])
		if _, err := decodeSubagentInferenceReply(duplicateKey(t, line)); !errors.Is(err, errSubagentProtocol) {
			t.Fatalf("duplicate tool argument name returned %v, want protocol error", err)
		}
	})
	t.Run("worker to host", func(t *testing.T) {
		line := mustEncode(t, subagentInferenceRequest{
			Type: subagentFrameInference, ID: "fixture", Call: 2,
			Messages: []provider.Message{{Role: "assistant", Content: []provider.Block{block}}},
		})
		frame, err := decodeSubagentChildFrame(line)
		if err != nil || frame.Request == nil || len(frame.Request.Messages) != 1 || len(frame.Request.Messages[0].Content) != 1 {
			t.Fatalf("missing replayed tool call: %v", err)
		}
		checkArgs(t, frame.Request.Messages[0].Content[0])
		if _, err := decodeSubagentChildFrame(duplicateKey(t, line)); !errors.Is(err, errSubagentProtocol) {
			t.Fatalf("duplicate tool argument name returned %v, want protocol error", err)
		}
	})
}

func BenchmarkSubagentRelay(b *testing.B) {
	var wire bytes.Buffer
	request := provider.Request{
		Model: provider.ModelMeta{API: "openai-completions"},
		Tools: tools.Definitions([]string{tools.Read, tools.Edit}),
	}
	for b.Loop() {
		wire.Reset()
		if err := relaySubagentInference(b.Context(), subagentBenchmarkProvider{}, request, "researcher-1", 1, func(frame subagentInferenceReply) error {
			data, err := encodeSubagentFrame(frame)
			if err != nil {
				return err
			}
			_, err = wire.Write(data)
			return err
		}); err != nil {
			b.Fatal(err)
		}
		for _, want := range subagentBenchmarkDeltas {
			line, err := wire.ReadBytes('\n')
			if err != nil {
				b.Fatal(err)
			}
			frame, err := decodeSubagentInferenceReply(line)
			if err != nil || frame.Delta == nil || *frame.Delta != want {
				b.Fatalf("relay lost or reordered a delta: %v", err)
			}
		}
		frame, err := decodeSubagentInferenceReply(wire.Bytes())
		if err != nil || !reflect.DeepEqual(frame.Response, &subagentBenchmarkResponse) {
			b.Fatalf("relay changed completed blocks or usage: %v", err)
		}
	}
}
