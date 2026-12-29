package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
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
	t.Run("unsafe key never reaches transport", func(t *testing.T) {
		transport := codexUsageTransportFunc(func(*http.Request) (*http.Response, error) {
			t.Fatal("sent a request with an unsafe key")
			return nil, nil
		})
		for _, key := range []string{"synthetic\r\nkey", strings.Repeat("x", quotaHeaderLimit+1)} {
			got := fetchFixtureUsage(context.Background(), key, time.Time{}, transport)
			if got.Outcome != QuotaUsageNoCredential {
				t.Errorf("unsafe key outcome = %q, want no credential", got.Outcome)
			}
		}
	})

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
		{name: "request timeout", status: http.StatusRequestTimeout, want: QuotaUsageTemporarilyUnavailable},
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
			if calls != 1 || got.Status != tc.status || got.Outcome != tc.want || got.Detail != nil || got.Sample || got.Plan != nil || got.Balance != nil {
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
		resp := detailUsageResponse(t, http.StatusOK, []string{"application/json"},
			io.MultiReader(strings.NewReader(goUsageFixture), iotest.ErrReader(io.ErrUnexpectedEOF)))
		calls := 0
		transport := codexUsageTransportFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return resp, nil
		})
		got := fetchFixtureUsage(context.Background(), "synthetic-key", time.Time{}, transport)
		closed := resp.Body.(*detailUsageBody).closed
		if calls != 1 || got.Status != http.StatusOK || got.Outcome != QuotaUsageTemporarilyUnavailable || got.Detail != nil || !closed {
			t.Fatalf("calls=%d result=%+v closed=%t", calls, got, closed)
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
		// Keep the request deadline on a virtual clock so it cannot race cancellation under load.
		synctest.Test(t, func(t *testing.T) {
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
				err := req.Context().Err()
				if err != context.Canceled {
					t.Errorf("request ended with %v, want parent cancellation", err)
				}
				return nil, err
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
		resp := detailUsageResponse(t, http.StatusOK, []string{"application/json"},
			&cancelingDetailReader{cancel: cancel, data: []byte(goUsageFixture)})
		transport := codexUsageTransportFunc(func(*http.Request) (*http.Response, error) {
			return resp, nil
		})
		got := fetchFixtureUsage(ctx, "synthetic-key", time.Time{}, transport)
		if got.Outcome != QuotaUsageTemporarilyUnavailable || got.Detail != nil || !resp.Body.(*detailUsageBody).closed {
			t.Fatalf("canceled response was not discarded and closed: %+v", got)
		}
	})

	t.Run("cancellation during decoding suppresses the reading", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		resp := detailUsageResponse(t, http.StatusOK, []string{"application/json"}, strings.NewReader(`{"percent":12.5}`))
		calls := 0
		transport := codexUsageTransportFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return resp, nil
		})
		parse := func(body []byte) *UsageDetail {
			fields := usageDetailObject(body)
			defer releaseRawEntries(fields)
			used, ok := usageBoundedDecimal(fields["percent"], 100)
			if !ok || used != 12.5 {
				t.Fatal("expected a valid reading before cancellation")
			}
			cancel()
			return &UsageDetail{Windows: []UsageWindow{{Kind: UsageWindowRolling, Used: &used}}}
		}
		got := fetchKeyUsageDetail(ctx, openCodeGoUsageEndpoint, openCodeGoUsageAgent, "synthetic-key", time.Time{}, transport, parse)
		if ctx.Err() != context.Canceled || calls != 1 || !resp.Body.(*detailUsageBody).closed {
			t.Fatalf("expected cancellation during one completed GET, calls=%d", calls)
		}
		if got.Outcome != QuotaUsageTemporarilyUnavailable || got.Detail != nil || got.Sample {
			t.Fatalf("canceled decode returned %+v", got)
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
	ctx     context.Context
}

func (b blockedUsageBody) Read([]byte) (int, error) {
	close(b.started)
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func TestUsageDetailTransportBlockedRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		started := make(chan struct{})
		result := make(chan QuotaUsageResult, 1)
		reader := &blockedUsageBody{started: started}
		resp := detailUsageResponse(t, http.StatusOK, []string{"application/json"}, reader)
		transport := codexUsageTransportFunc(func(req *http.Request) (*http.Response, error) {
			if reader.ctx != nil {
				t.Error("retried a canceled read")
				return nil, context.Canceled
			}
			reader.ctx = req.Context()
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
		if err := reader.ctx.Err(); err != context.Canceled {
			t.Errorf("read ended with %v, want parent cancellation", err)
		}
		if got.Outcome != QuotaUsageTemporarilyUnavailable || got.Detail != nil || !resp.Body.(*detailUsageBody).closed {
			t.Fatal("canceled read was not discarded and closed")
		}
	})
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
			// The escaped Latin small letter L makes both keys decode to "limit".
			{"escaped duplicate in ignored object", `{"usage":{"percent":12.5},"ignored":{"limit":1,"\u006cimit":2}}`, false},
			{"second value", `{"usage":{"percent":12.5}} {}`, false},
			{"not an object", `[]`, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				body := []byte(tc.body)
				envelope := usageDetailObject(body)
				if (envelope != nil) != tc.valid {
					t.Errorf("object accepted = %t, want %t", envelope != nil, tc.valid)
				}
				if envelope != nil {
					usage := usageObject(envelope["usage"])
					// Releasing the parent must not wipe the child or the borrowed body.
					releaseRawEntries(envelope)
					value, ok := usageBoundedDecimal(usage["percent"], 100)
					releaseRawEntries(usage)
					if !ok || value != 12.5 {
						t.Errorf("decoded decimal = %g/%t, want 12.5/true", value, ok)
					}
				}
				if string(body) != tc.body {
					t.Error("decoder modified the borrowed response body")
				}
			})
		}
	})

	t.Run("oversized number does not discard a valid sibling", func(t *testing.T) {
		// Valid JSON numbers can exceed float64 range. Validate each field separately.
		fields := usageDetailObject([]byte(`{"rolling":1e999,"weekly":0}`))
		defer releaseRawEntries(fields)
		if _, ok := usageBoundedDecimal(fields["rolling"], 100); ok {
			t.Error("accepted an out-of-range percentage")
		}
		if value, ok := usageBoundedDecimal(fields["weekly"], 100); !ok || value != 0 {
			t.Errorf("lost weekly zero: %g/%t", value, ok)
		}
	})

	t.Run("bounded decimal", func(t *testing.T) {
		for _, tc := range []struct {
			raw  string
			want float64
			ok   bool
		}{
			{`0`, 0, true}, {`"12.5"`, 12.5, true}, {`99`, 99, true}, {`"100.0"`, 100, true}, {`99.999`, 99.999, true},
			// These interior decimals round to the endpoints in float64.
			{"0." + strings.Repeat("0", 324) + "1", math.SmallestNonzeroFloat64, true},
			{`99.99999999999999999`, math.Nextafter(100, 0), true},
			{``, 0, false}, {`"bad"`, 0, false}, {`-0`, 0, false}, {`"+1"`, 0, false},
			{`1e1`, 0, false}, {` 1`, 0, false}, {`"1" `, 0, false}, {`"1 "`, 0, false}, {`" 1"`, 0, false}, {`100.00000000000000001`, 0, false},
		} {
			value, ok := usageBoundedDecimal(json.RawMessage(tc.raw), 100)
			if ok != tc.ok || (ok && value != tc.want) {
				t.Errorf("%q: decimal = %g/%t, want %g/%t", tc.raw, value, ok, tc.want, tc.ok)
			}
		}
	})

	t.Run("integer zero, null and overflow", func(t *testing.T) {
		if value, ok := usageInteger(json.RawMessage(`0`)); !ok || value != 0 {
			t.Fatalf("integer zero = %d/%t", value, ok)
		}
		if _, ok := usageInteger(json.RawMessage(`null`)); ok {
			t.Fatal("accepted a missing reading as integer zero")
		}
		if value, ok := usageInteger(json.RawMessage(`9223372036854775807`)); !ok || value != math.MaxInt64 {
			t.Fatalf("maximum int64 = %d/%t, want %d/true", value, ok, int64(math.MaxInt64))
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
