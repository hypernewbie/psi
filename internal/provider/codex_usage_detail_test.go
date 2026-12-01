package provider

import (
	"context"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestCodexUsageDetail(t *testing.T) {
	percent := func(value float64) *float64 { return &value }
	for _, tc := range []struct {
		name string
		body string
		want *UsageDetail
	}{
		{"windows and credits", `{"rate_limit":{"primary_window":{"used_percent":"12.5","limit_window_seconds":18000},"secondary_window":{"used_percent":40,"limit_window_seconds":604800}},"credits":{"balance":"1.235"}}`, &UsageDetail{
			Windows: []UsageWindow{{Kind: UsageWindowFiveHour, Used: percent(12.5)}, {Kind: UsageWindowWeekly, Used: percent(40)}},
			Money:   []UsageMoney{{Kind: UsageMoneyCredits, Amount: "1.24"}},
		}},
		{"fallback windows and an unavailable row", `{"rate_limit":{"primary_window":{"used_percent":"bad"},"secondary_window":{"used_percent":0,"limit_window_seconds":"604800"}}}`, &UsageDetail{
			Windows: []UsageWindow{{Kind: UsageWindowPrimary}, {Kind: UsageWindowSecondary, Used: percent(0)}},
		}},
		{"duplicate durations", `{"rate_limit":{"primary_window":{"used_percent":0,"limit_window_seconds":18000},"secondary_window":{"used_percent":20,"limit_window_seconds":18000}}}`, &UsageDetail{
			Windows: []UsageWindow{{Kind: UsageWindowFiveHour, Used: percent(0)}, {Kind: UsageWindowSecondary, Used: percent(20)}},
		}},
		{"missing primary and malformed credits", `{"rate_limit":{"primary_window":null,"secondary_window":{"used_percent":10}},"credits":{"balance":1e2}}`, &UsageDetail{
			Windows: []UsageWindow{{Kind: UsageWindowSecondary, Used: percent(10)}},
		}},
		{"unlimited wins", `{"credits":{"unlimited":true,"balance":-5}}`, &UsageDetail{Money: []UsageMoney{{Kind: UsageMoneyCredits, Unlimited: true}}}},
		{"exact numeric balance", `{"credits":{"unlimited":null,"balance":9007199254740993.015}}`, &UsageDetail{Money: []UsageMoney{{Kind: UsageMoneyCredits, Amount: "9007199254740993.02"}}}},
		{"not allowed", `{"rate_limit":{"allowed":false}}`, &UsageDetail{LimitReached: true}},
		{"limit reached", `{"rate_limit":{"limit_reached":true}}`, &UsageDetail{LimitReached: true}},
		{"null flags", `{"rate_limit":{"allowed":null,"limit_reached":null}}`, nil},
		{"absent flags", `{"rate_limit":{}}`, nil},
		{"wrong-type flags", `{"rate_limit":{"allowed":"false","limit_reached":1}}`, nil},
		{"top-level flags and ignored limits", `{"allowed":false,"limit_reached":true,"additional_rate_limits":[{"allowed":false}],"spend_control":{"allowed":false}}`, nil},
		{"wrong-case fields", `{"Rate_limit":{"allowed":false},"credits":{"Balance":1}}`, nil},
		{"nested duplicate keys", `{"credits":{"balance":1},"ignored":{"name":0,"name":1}}`, nil},
		{"trailing value", `{"credits":{"balance":1}} null`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseCodexUsageDetail([]byte(tc.body)); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("detail = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestCodexUsageDetailRejectsUnsafeOrExpired(t *testing.T) {
	now := time.Now()
	valid := CodexUsageCredential{Access: "synthetic-access", AccountID: "synthetic-account", Expires: now.Add(time.Hour)}
	calls := 0
	transport := codexUsageTransportFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Method != http.MethodGet || req.URL.String() != "https://chatgpt.com/backend-api/wham/usage" ||
			req.Header.Get("Authorization") != "Bearer synthetic-access" || req.Header.Get("Chatgpt-Account-Id") != "synthetic-account" ||
			req.Header.Get("User-Agent") != codexQuotaUserAgent || req.Header.Get("Accept") != "application/json" {
			t.Error("wrong Codex usage request")
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"credits":{"balance":"1.00"}}`))}, nil
	})
	for _, credential := range []CodexUsageCredential{
		{Access: "unsafe\naccess", AccountID: valid.AccountID, Expires: valid.Expires},
		{Access: valid.Access, AccountID: "unsafe account", Expires: valid.Expires},
		{Access: valid.Access, AccountID: valid.AccountID, Expires: now.Add(-time.Hour)},
		{Access: valid.Access, AccountID: valid.AccountID},
	} {
		got := FetchCodexUsageDetail(context.Background(), credential, time.Time{}, transport)
		if got.Outcome != QuotaUsageNoCredential || got.Detail != nil || calls != 0 {
			t.Fatalf("unsafe snapshot yielded outcome %q and %d requests", got.Outcome, calls)
		}
	}
	got := FetchCodexUsageDetail(context.Background(), valid, time.Time{}, transport)
	if calls != 1 || got.Outcome != QuotaUsageSupported || !got.Detail.Usable() || got.Sample {
		t.Fatalf("valid snapshot: %d requests, outcome %q", calls, got.Outcome)
	}
}
