package provider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strconv"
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
				t.Fatalf("headers = %v", req.Header)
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

func TestMiniMaxUsageDetail(t *testing.T) {
	for _, tc := range []struct {
		name, body       string
		fiveHour, weekly string
		lowest           bool
	}{
		{"percent before counts and integer fallback", `{"model_remains":[{"model_name":"general","current_interval_remaining_percent":"27.5","current_interval_total_count":10,"current_interval_usage_count":9,"current_weekly_remaining_percent":101,"current_weekly_total_count":50,"current_weekly_usage_count":20}]}`, "72.5", "60", false},
		{"unlimited belongs to one window", `{"base_resp":{"status_code":0},"model_remains":[{"model_name":"general","current_interval_status":3,"current_interval_remaining_percent":12,"current_weekly_status":"3","current_weekly_remaining_percent":20}]}`, "unlimited", "80", false},
		{"first usable general wins", `{"model_remains":[{"model_name":"other","current_interval_remaining_percent":0},{"model_name":"general","current_interval_remaining_percent":60},{"model_name":"general","current_interval_remaining_percent":40}]}`, "40", "unavailable", false},
		{"fallback chooses most used limited window and keeps first tie", `{"model_remains":[{"current_interval_status":3},{"current_interval_remaining_percent":40},{"current_weekly_remaining_percent":20},{"current_interval_remaining_percent":20}]}`, "unavailable", "80", true},
		{"small positive remaining percent and one remaining request", `{"model_remains":[{"model_name":"general","current_interval_remaining_percent":0.001,"current_weekly_total_count":9223372036854775807,"current_weekly_usage_count":1}]}`, "99.99", "99.99", false},
		{"unlimited-only fallback", `{"model_remains":[{"current_weekly_status":3}]}`, "unavailable", "unlimited", true},
		{"not in plan even when named general", `{"model_remains":[{"model_name":"general","current_interval_status":3,"current_interval_total_count":0,"current_weekly_status":3,"current_weekly_total_count":0},{"current_interval_remaining_percent":40}]}`, "60", "unavailable", true},
		{"null total is not explicit zero", `{"model_remains":[{"model_name":"general","current_interval_status":3,"current_interval_total_count":null,"current_weekly_status":3,"current_weekly_total_count":0}]}`, "unlimited", "unlimited", false},
		{"invalid counts and no usable rows", `{"model_remains":[null,{"current_interval_total_count":5e0,"current_interval_usage_count":1,"current_weekly_total_count":5,"current_weekly_usage_count":6}]}`, "", "", false},
		{"null status envelope", `{"base_resp":null,"model_remains":[{"current_interval_status":3}]}`, "", "", false},
		{"missing status code", `{"base_resp":{},"model_remains":[{"current_interval_status":3}]}`, "", "", false},
		{"string status code", `{"base_resp":{"status_code":"0"},"model_remains":[{"current_interval_status":3}]}`, "", "", false},
		{"nonzero status code", `{"base_resp":{"status_code":1},"model_remains":[{"current_interval_status":3}]}`, "", "", false},
		{"duplicate keys", `{"model_remains":[{"current_interval_status":3,"current_interval_status":3}]}`, "", "", false},
		{"trailing JSON", `{"model_remains":[{"current_interval_status":3}]} {}`, "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := parseMiniMaxUsageDetail([]byte(tc.body))
			if tc.fiveHour == "" {
				if got != nil {
					t.Fatalf("unusable body returned %+v", got)
				}
				return
			}
			if got == nil || got.LowestModel != tc.lowest || len(got.Windows) != 2 {
				t.Fatalf("detail = %+v", got)
			}
			for i, want := range []string{tc.fiveHour, tc.weekly} {
				window := got.Windows[i]
				if window.Kind != []UsageWindowKind{UsageWindowFiveHour, UsageWindowWeekly}[i] || usageTestWindow(window) != want {
					t.Fatalf("window %d = %s, want %s", i, usageTestWindow(window), want)
				}
			}
		})
	}
}

func TestKimiUsageDetail(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       []string
	}{
		{"number and string ratio", `{"usages":{"limit_5h":{"used_ratio":0.93},"limit_7d":{"used_ratio":"0.07"},"limit_month_total":{"used_ratio":0.25001}}}`, []string{"93", "7", "25"}},
		{"exact range before float conversion", `{"usages":{"limit_5h":{"used_ratio":0},"limit_7d":{"used_ratio":"1.00000000000000000"},"limit_month_total":{"used_ratio":1.00000000000000001}}}`, []string{"0", "100", "unavailable"}},
		{"small remaining quota is not exhaustion", `{"usages":{"limit_5h":{"used_ratio":"0.999999999999999999"},"limit_7d":{"used_ratio":1}}}`, []string{"99.99", "100", "unavailable"}},
		{"invalid and missing siblings", `{"usages":{"limit_5h":{"used_ratio":"5e-1"},"limit_month_total":{"used_ratio":0.5},"limit_month_code":{"used_ratio":1}}}`, []string{"unavailable", "unavailable", "50"}},
		{"missing envelope", `{"limit_5h":{"used_ratio":1}}`, nil},
		{"ignored breakdown cannot supply a reading", `{"usages":{"limit_month_code":{"used_ratio":1}},"boosterWallet":{"used_ratio":1}}`, nil},
		{"duplicate key in ignored breakdown", `{"usages":{"limit_5h":{"used_ratio":1},"limit_month_code":{"used_ratio":1,"used_ratio":0}}}`, nil},
		{"trailing JSON", `{"usages":{"limit_5h":{"used_ratio":0}}} null`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := parseKimiUsageDetail([]byte(tc.body))
			if tc.want == nil {
				if got != nil {
					t.Fatalf("unexpected detail = %+v", got)
				}
				return
			}
			kinds := []UsageWindowKind{UsageWindowFiveHour, UsageWindowWeekly, UsageWindowMonthly}
			if got == nil || len(got.Windows) != len(kinds) {
				t.Fatalf("detail = %+v", got)
			}
			for i, window := range got.Windows {
				if value := usageTestWindow(window); window.Kind != kinds[i] || value != tc.want[i] {
					t.Errorf("window %d = %s, want %s", i, value, tc.want[i])
				}
			}
		})
	}
}

func TestOpenRouterKeyUsageDetail(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       *UsageDetail
	}{
		{"full independent rows", `{"data":{"label":"ignore me","usage":55,"limit":10,"effective_budget":{"remaining_usd":"-2.015"},"limit_remaining":8.125,"usage_daily":0,"usage_weekly":"2.415","usage_monthly":5,"free_model_daily_requests":{"remaining":0,"limit":50}}}`, &UsageDetail{
			Money: []UsageMoney{
				{Kind: UsageMoneyBudget, Amount: "-2.02"}, {Kind: UsageMoneyKeyLimit, Amount: "8.13"},
				{Kind: UsageMoneyDailySpend, Amount: "0.00"}, {Kind: UsageMoneyWeeklySpend, Amount: "2.42"}, {Kind: UsageMoneyMonthlySpend, Amount: "5.00"},
			}, FreeRequests: &UsageFreeRequests{Limit: 50},
		}},
		{"null budget and invalid free counts", `{"data":{"effective_budget":null,"limit_remaining":"-0.10","free_model_daily_requests":{"remaining":1,"limit":0}}}`, &UsageDetail{Money: []UsageMoney{{Kind: UsageMoneyKeyLimit, Amount: "-0.10"}}}},
		{"malformed budget and string free count", `{"data":{"effective_budget":[],"usage_daily":"1","free_model_daily_requests":{"remaining":"2","limit":3}}}`, &UsageDetail{Money: []UsageMoney{{Kind: UsageMoneyDailySpend, Amount: "1.00"}}}},
		{"free-only", `{"data":{"free_model_daily_requests":{"remaining":5,"limit":5},"usage_monthly":"1e2"}}`, &UsageDetail{FreeRequests: &UsageFreeRequests{Remaining: 5, Limit: 5}}},
		{"counts must fit int64", `{"data":{"free_model_daily_requests":{"remaining":0,"limit":9223372036854775808}}}`, nil},
		{"remaining cannot exceed limit", `{"data":{"free_model_daily_requests":{"remaining":3,"limit":2}}}`, nil},
		{"missing data", `{"limit_remaining":3}`, nil},
		{"null data", `{"data":null}`, nil},
		{"only ignored fields", `{"data":{"usage":0,"limit":0,"label":"private","is_free_tier":true,"byok_usage":0,"rate_limit":{"requests":30},"budget":{"remaining_usd":1}}}`, nil},
		{"duplicate keys", `{"data":{"effective_budget":{"remaining_usd":2,"remaining_usd":3}}}`, nil},
		{"trailing JSON", `{"data":{"usage_daily":1}} null`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseOpenRouterKeyUsageDetail([]byte(tc.body)); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("detail = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func usageTestWindow(window UsageWindow) string {
	if window.Unlimited {
		return "unlimited"
	}
	if window.Used == nil {
		return "unavailable"
	}
	return strconv.FormatFloat(*window.Used, 'f', -1, 64)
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
			name: "rounds without hiding remaining quota",
			body: []byte(`{"usage":{"rolling":{"percent":33.333},"weekly":{"percent":"100"},"monthly":{"percent":99.999}}}`),
			want: []*float64{percent(33.33), percent(100), percent(99.99)},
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
