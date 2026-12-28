package provider

import (
	"context"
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
		got := FetchOpenCodeGoUsage(context.Background(), "synthetic-key", time.Time{}, transport)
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
			got := FetchOpenCodeGoUsage(context.Background(), "synthetic-key", time.Time{}, transport)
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
				got := FetchOpenCodeGoUsage(context.Background(), "synthetic-key", time.Time{}, transport)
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
		got := FetchOpenCodeGoUsage(context.Background(), "synthetic-key", time.Time{}, transport)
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
		got := FetchOpenCodeGoUsage(context.Background(), "synthetic-key", time.Time{}, transport)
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
		got := FetchOpenCodeGoUsage(ctx, "synthetic-key", time.Time{}, transport)
		if calls != 0 || got.Outcome != QuotaUsageTemporarilyUnavailable || got.Detail != nil {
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
		got := FetchOpenCodeGoUsage(ctx, "synthetic-key", time.Time{}, transport)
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
		got := FetchOpenCodeGoUsage(ctx, "synthetic-key", time.Time{}, transport)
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
		got := FetchOpenCodeGoUsage(context.Background(), "synthetic-key", time.Now().Add(time.Hour), transport)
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
	go func() { result <- FetchOpenCodeGoUsage(ctx, "synthetic-key", time.Time{}, transport) }()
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

func TestOpenCodeGoUsageDetail(t *testing.T) {
	percent := func(value float64) *float64 { return &value }
	for _, tc := range []struct {
		name  string
		body  []byte
		want  []*float64
		limit bool
		nil   bool
	}{
		{
			name:  "all windows as numbers and strings",
			body:  []byte(`{"usage":{"rolling":{"percent":12.5,"status":"ok"},"weekly":{"percent":"40","status":"ok"},"monthly":{"percent":99.5,"status":"rate-limited"}}}`),
			want:  []*float64{percent(12.5), percent(40), percent(99.5)},
			limit: true,
		},
		{
			name: "valid sibling beside missing and malformed windows",
			body: []byte(`{"usage":{"rolling":{"percent":27.5},"weekly":{"percent":"bad"},"monthly":null}}`),
			want: []*float64{percent(27.5), nil, nil},
		},
		{
			name:  "unknown status does not hide a percentage",
			body:  []byte(`{"usage":{"rolling":{"percent":10,"status":"unknown"},"weekly":{"percent":20,"status":"rate-limited"},"monthly":{"percent":30}}}`),
			want:  []*float64{percent(10), percent(20), percent(30)},
			limit: true,
		},
		{
			name: "rate limited with an invalid percentage does not set the note",
			body: []byte(`{"usage":{"rolling":{"percent":"-1","status":"rate-limited"},"weekly":{"percent":20}}}`),
			want: []*float64{nil, percent(20), nil},
		},
		{
			name: "preserves unrounded percentages",
			body: []byte(`{"usage":{"rolling":{"percent":33.333},"weekly":{"percent":"100"},"monthly":{"percent":99.999}}}`),
			want: []*float64{percent(33.333), percent(100), percent(99.999)},
		},
		{
			name: "invalid spellings leave only the valid sibling",
			body: []byte(`{"usage":{"rolling":{"percent":12.5},"weekly":{"percent":"1e2"},"monthly":{"percent":-1}}}`),
			want: []*float64{percent(12.5), nil, nil},
		},
		{
			name: "whitespace in a string is rejected",
			body: []byte(`{"usage":{"rolling":{"percent":" 5"},"weekly":{"percent":"5 "},"monthly":{"percent":null}}}`),
			nil:  true,
		},
		{
			name: "no usable percentage rejects the document",
			body: []byte(`{"usage":{"rolling":{"percent":101},"weekly":{"percent":"x"},"monthly":{"percent":null}}}`),
			nil:  true,
		},
		{
			name: "null usage",
			body: []byte(`{"usage":null}`),
			nil:  true,
		},
		{
			name: "usage is not an object",
			body: []byte(`{"usage":[]}`),
			nil:  true,
		},
		{
			name: "wrong case keys",
			body: []byte(`{"usage":{"Rolling":{"percent":12.5},"weekly":{"Percent":40}}}`),
			nil:  true,
		},
		{
			name: "invalid utf8",
			body: []byte("{\"usage\":{\"rolling\":{\"percent\":\"\xff\"}}}"),
			nil:  true,
		},
		{
			name: "nested duplicate keys",
			body: []byte(`{"usage":{"rolling":{"percent":12.5,"percent":13}}}`),
			nil:  true,
		},
		{
			name: "trailing JSON",
			body: []byte(goUsageFixture + ` {}`),
			nil:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			detail := parseOpenCodeGoUsageDetail(tc.body)
			if tc.nil {
				if detail != nil {
					t.Fatalf("detail = %+v, want nil", detail)
				}
				return
			}
			if detail == nil {
				t.Fatal("no detail")
			}
			if detail.LimitReached != tc.limit {
				t.Fatalf("LimitReached=%t, want %t", detail.LimitReached, tc.limit)
			}
			if len(detail.Windows) != 3 {
				t.Fatalf("windows = %d, want 3", len(detail.Windows))
			}
			for i, window := range detail.Windows {
				if window.Kind != UsageWindowKind(i) || !samePercent(window.Used, tc.want[i]) {
					t.Fatalf("window %d = %+v, want %v", i, window, tc.want[i])
				}
			}
		})
	}
}
