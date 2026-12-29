package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

// detailUsageBody tracks close and fails the test when a refused response is
// read. The fetcher must reject a status or media type before reading.
type detailUsageBody struct {
	t      *testing.T
	reader io.Reader
	closed bool
}

func (body *detailUsageBody) Read(p []byte) (int, error) {
	if body.reader == nil {
		body.t.Error("read a response body that should be refused")
		return 0, io.EOF
	}
	return body.reader.Read(p)
}

func (body *detailUsageBody) Close() error {
	body.closed = true
	return nil
}

func detailUsageResponse(t *testing.T, status int, media []string, body io.Reader) *http.Response {
	header := make(http.Header)
	for _, value := range media {
		header.Add("Content-Type", value)
	}
	return &http.Response{StatusCode: status, Header: header, Body: &detailUsageBody{t: t, reader: body}}
}

func TestUsageDetailTransport(t *testing.T) {
	t.Run("exact request and success", func(t *testing.T) {
		var calls int
		var body *detailUsageBody
		transport := codexUsageTransportFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			if req.Method != http.MethodGet || req.URL.String() != openCodeGoUsageEndpoint {
				t.Fatalf("request = %s %s", req.Method, req.URL)
			}
			if req.Header.Get("Authorization") != "Bearer synthetic-key" ||
				req.Header.Get("Accept") != "application/json" ||
				req.Header.Get("User-Agent") != openCodeGoUsageAgent {
				t.Fatal("unexpected usage headers")
			}
			if _, ok := req.Context().Deadline(); !ok {
				t.Error("usage request has no deadline")
			}
			resp := detailUsageResponse(t, http.StatusOK, []string{"application/json; charset=utf-8"}, strings.NewReader(goUsageFixture))
			body = resp.Body.(*detailUsageBody)
			return resp, nil
		})
		got := fetchFixtureUsage(context.Background(), "synthetic-key", time.Time{}, transport)
		if calls != 1 || got.Outcome != QuotaUsageSupported || got.Detail == nil || !got.Detail.Usable() {
			t.Fatalf("calls=%d result=%+v", calls, got)
		}
		if got.Sample || got.Plan != nil || got.Balance != nil || got.UsedPercent != 0 {
			t.Fatalf("detail result carried a footer field: %+v", got)
		}
		if body == nil || !body.closed {
			t.Fatal("response body was not closed")
		}
	})

	for _, tc := range []struct {
		name   string
		status int
		media  []string
		header http.Header
		want   QuotaUsageOutcome
		stop   bool
	}{
		{name: "redirect not followed", status: http.StatusFound, header: http.Header{"Location": {"https://other.example"}}, want: QuotaUsageUnsupported},
		{name: "rate limited", status: http.StatusTooManyRequests, header: http.Header{"Retry-After": {"120"}}, want: QuotaUsageTemporarilyUnavailable},
		{name: "service unavailable with long retry", status: http.StatusServiceUnavailable, header: http.Header{"Retry-After": {"86401"}}, want: QuotaUsageTemporarilyUnavailable, stop: true},
		{name: "unauthorized", status: http.StatusUnauthorized, want: QuotaUsageUnsupported},
		{name: "forbidden", status: http.StatusForbidden, want: QuotaUsageUnsupported},
		{name: "missing media type", status: http.StatusOK, want: QuotaUsageUnsupported},
		{name: "repeated media type", status: http.StatusOK, media: []string{"application/json", "application/json"}, want: QuotaUsageUnsupported},
		{name: "wrong media type", status: http.StatusOK, media: []string{"text/plain"}, want: QuotaUsageUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			var body *detailUsageBody
			transport := codexUsageTransportFunc(func(*http.Request) (*http.Response, error) {
				calls++
				resp := detailUsageResponse(t, tc.status, tc.media, nil)
				for name, values := range tc.header {
					resp.Header[name] = values
				}
				body = resp.Body.(*detailUsageBody)
				return resp, nil
			})
			got := fetchFixtureUsage(context.Background(), "synthetic-key", time.Time{}, transport)
			if calls != 1 || got.Outcome != tc.want || got.Detail != nil || got.Sample || got.Plan != nil || got.Balance != nil {
				t.Fatalf("calls=%d result=%+v", calls, got)
			}
			if got.StopPolling != tc.stop {
				t.Fatalf("StopPolling=%t, want %t", got.StopPolling, tc.stop)
			}
			if tc.status == http.StatusTooManyRequests && got.RetryAt.Before(got.StartedAt.Add(2*time.Minute)) {
				t.Fatal("Retry-After moved the next request earlier")
			}
			if body == nil || !body.closed {
				t.Fatal("response body was not closed")
			}
		})
	}

	t.Run("body limit and one byte over", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			size int
			want QuotaUsageOutcome
		}{
			{name: "exact limit", size: quotaBodyLimit, want: QuotaUsageSupported},
			{name: "limit plus one", size: quotaBodyLimit + 1, want: QuotaUsageUnsupported},
		} {
			t.Run(tc.name, func(t *testing.T) {
				body := goUsageFixture + strings.Repeat(" ", tc.size-len(goUsageFixture))
				var responseBody *detailUsageBody
				transport := codexUsageTransportFunc(func(*http.Request) (*http.Response, error) {
					resp := detailUsageResponse(t, http.StatusOK, []string{"application/json"}, strings.NewReader(body))
					responseBody = resp.Body.(*detailUsageBody)
					return resp, nil
				})
				got := fetchFixtureUsage(context.Background(), "synthetic-key", time.Time{}, transport)
				if got.Outcome != tc.want || (tc.want == QuotaUsageSupported) != (got.Detail != nil) {
					t.Fatalf("size %d result=%+v", tc.size, got)
				}
				if !responseBody.closed {
					t.Fatal("response body was not closed")
				}
			})
		}
	})

	t.Run("transport error", func(t *testing.T) {
		var calls int
		transport := codexUsageTransportFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return nil, errors.New("synthetic transport failure")
		})
		got := fetchFixtureUsage(context.Background(), "synthetic-key", time.Time{}, transport)
		if calls != 1 || got.Outcome != QuotaUsageTemporarilyUnavailable || got.Detail != nil {
			t.Fatalf("calls=%d result=%+v", calls, got)
		}
	})

	t.Run("interrupted read", func(t *testing.T) {
		var body *detailUsageBody
		transport := codexUsageTransportFunc(func(*http.Request) (*http.Response, error) {
			resp := detailUsageResponse(t, http.StatusOK, []string{"application/json"},
				io.MultiReader(strings.NewReader(goUsageFixture), iotest.ErrReader(io.ErrUnexpectedEOF)))
			body = resp.Body.(*detailUsageBody)
			return resp, nil
		})
		got := fetchFixtureUsage(context.Background(), "synthetic-key", time.Time{}, transport)
		if got.Outcome != QuotaUsageTemporarilyUnavailable || got.Detail != nil || !body.closed {
			t.Fatalf("result=%+v closed=%t", got, body.closed)
		}
	})

	t.Run("cancellation before the request", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var calls int
		transport := codexUsageTransportFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return nil, errors.New("must not be called")
		})
		got := fetchFixtureUsage(ctx, "synthetic-key", time.Time{}, transport)
		if calls != 0 || got.Outcome != QuotaUsageTemporarilyUnavailable || got.Detail != nil {
			t.Fatalf("calls=%d result=%+v", calls, got)
		}
	})

	t.Run("cancel before headers", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		started := make(chan struct{})
		result := make(chan QuotaUsageResult, 1)
		calls := 0
		transport := codexUsageTransportFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				close(started)
			}
			<-req.Context().Done()
			return nil, req.Context().Err()
		})
		go func() { result <- fetchFixtureUsage(ctx, "synthetic-key", time.Time{}, transport) }()
		select {
		case <-started:
			cancel()
		case <-result:
			t.Fatal("lookup finished before entering transport")
		}
		got := <-result
		if calls != 1 || got.Outcome != QuotaUsageTemporarilyUnavailable || got.Status != 0 ||
			got.Detail != nil || got.Plan != nil || got.Balance != nil || got.Sample {
			t.Fatalf("calls=%d result=%+v", calls, got)
		}
	})

	t.Run("cancellation after headers skips the body", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		resp := detailUsageResponse(t, http.StatusOK, []string{"application/json"}, nil)
		transport := codexUsageTransportFunc(func(*http.Request) (*http.Response, error) {
			cancel()
			return resp, nil
		})
		got := fetchFixtureUsage(ctx, "synthetic-key", time.Time{}, transport)
		if got.Outcome != QuotaUsageTemporarilyUnavailable || got.Detail != nil || !resp.Body.(*detailUsageBody).closed {
			t.Fatalf("canceled response was not discarded and closed: %+v", got)
		}
	})

	t.Run("cancellation from the body read", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		transport := codexUsageTransportFunc(func(*http.Request) (*http.Response, error) {
			return detailUsageResponse(t, http.StatusOK, []string{"application/json"},
				&cancelingDetailReader{cancel: cancel, data: []byte(goUsageFixture)}), nil
		})
		got := fetchFixtureUsage(ctx, "synthetic-key", time.Time{}, transport)
		if got.Outcome != QuotaUsageTemporarilyUnavailable || got.Detail != nil {
			t.Fatalf("result=%+v", got)
		}
	})

	t.Run("not before", func(t *testing.T) {
		var calls int
		transport := codexUsageTransportFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return nil, errors.New("must not be called")
		})
		got := fetchFixtureUsage(context.Background(), "synthetic-key", time.Now().Add(time.Hour), transport)
		if calls != 0 || got.Outcome != QuotaUsageTemporarilyUnavailable || got.Detail != nil {
			t.Fatalf("calls=%d result=%+v", calls, got)
		}
	})
}

type blockedUsageBody struct {
	started chan struct{}
	done    <-chan struct{}
}

func (b blockedUsageBody) Read([]byte) (int, error) {
	close(b.started)
	<-b.done
	return 0, context.Canceled
}

func TestUsageDetailTransportBlockedRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{})
	result := make(chan QuotaUsageResult, 1)
	var body *detailUsageBody
	transport := codexUsageTransportFunc(func(req *http.Request) (*http.Response, error) {
		resp := detailUsageResponse(t, http.StatusOK, []string{"application/json"}, blockedUsageBody{started, req.Context().Done()})
		body = resp.Body.(*detailUsageBody)
		return resp, nil
	})
	go func() { result <- fetchFixtureUsage(ctx, "synthetic-key", time.Time{}, transport) }()
	select {
	case <-started:
		cancel()
	case <-result:
		t.Fatal("lookup finished before reading")
	}
	got := <-result
	if got.Outcome != QuotaUsageTemporarilyUnavailable || got.Detail != nil || !body.closed {
		t.Fatal("canceled read was not discarded and closed")
	}
}

type cancelingDetailReader struct {
	cancel context.CancelFunc
	data   []byte
	read   bool
}

func (reader *cancelingDetailReader) Read(p []byte) (int, error) {
	if reader.read {
		return 0, io.EOF
	}
	reader.read = true
	reader.cancel()
	return copy(p, reader.data), nil
}

func TestUsageDetailDecoding(t *testing.T) {
	t.Run("strict envelope", func(t *testing.T) {
		for _, tc := range []struct {
			name, body string
			valid      bool
		}{
			{"object with trailing whitespace", "{\"usage\":{\"percent\":12.5}} \n\t", true},
			{"invalid UTF-8", "{\"ignored\":\"\xff\"}", false},
			{"duplicate in ignored object", `{"usage":{"percent":12.5},"ignored":{"limit":1,"limit":2}}`, false},
			{"second value", `{"usage":{"percent":12.5}} {}`, false},
			{"not an object", `[]`, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				body := []byte(tc.body)
				envelope := usageDetailObject(body)
				defer releaseRawEntries(envelope)
				if (envelope != nil) != tc.valid {
					t.Fatalf("object accepted = %t, want %t", envelope != nil, tc.valid)
				}
				if tc.valid {
					usage := usageObject(envelope["usage"])
					defer releaseRawEntries(usage)
					if value, ok := usageBoundedDecimal(usage["percent"], 100); !ok || value != 12.5 {
						t.Fatalf("decoded decimal = %g/%t, want 12.5/true", value, ok)
					}
				}
			})
		}
	})

	t.Run("bounded decimal", func(t *testing.T) {
		for _, tc := range []struct {
			raw  string
			want float64
			ok   bool
		}{
			{`0`, 0, true}, {`"12.5"`, 12.5, true}, {`99`, 99, true}, {`"100.0"`, 100, true}, {`99.999`, 99.999, true},
			{``, 0, false}, {`"bad"`, 0, false}, {`-0`, 0, false}, {`"+1"`, 0, false},
			{`1e1`, 0, false}, {`"1 "`, 0, false}, {`" 1"`, 0, false}, {`100.00000000000000001`, 0, false},
		} {
			value, ok := usageBoundedDecimal(json.RawMessage(tc.raw), 100)
			if ok != tc.ok || (ok && value != tc.want) {
				t.Errorf("%q: decimal = %g/%t, want %g/%t", tc.raw, value, ok, tc.want, tc.ok)
			}
		}
	})

	t.Run("integer zero and overflow", func(t *testing.T) {
		if value, ok := usageInteger(json.RawMessage(`0`)); !ok || value != 0 {
			t.Fatalf("integer zero = %d/%t", value, ok)
		}
		if _, ok := usageInteger(json.RawMessage(`9223372036854775808`)); ok {
			t.Fatal("accepted integer above int64 maximum")
		}
	})
}

func fetchFixtureUsage(ctx context.Context, key string, notBefore time.Time, transport http.RoundTripper) QuotaUsageResult {
	return fetchKeyUsageDetail(ctx, openCodeGoUsageEndpoint, openCodeGoUsageAgent, key, notBefore, transport, func([]byte) *UsageDetail {
		used := 12.5
		return &UsageDetail{Windows: []UsageWindow{{Kind: UsageWindowRolling, Used: &used}}}
	})
}
