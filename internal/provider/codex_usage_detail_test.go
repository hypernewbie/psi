package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestCodexUsageDetailTransport(t *testing.T) {
	credential := CodexUsageCredential{Access: "synthetic-access", AccountID: "stored-account", Expires: time.Now().Add(time.Hour)}
	const secondary = `{"rate_limit":{"secondary_window":{"used_percent":"61.5"}}}`
	for _, tc := range []struct {
		status int
		media  []string
		ok     bool
	}{{200, []string{"application/json"}, true}, {200, nil, false}, {403, nil, false}} {
		calls := 0
		var body *detailUsageBody
		transport := codexUsageTransportFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			if req.Method != "GET" || req.URL.String() != codexQuotaEndpoint || req.Header.Get("User-Agent") != codexQuotaUserAgent || req.Header.Get("Authorization") != "Bearer synthetic-access" || req.Header.Get("Chatgpt-Account-Id") != "stored-account" {
				t.Fatal("unexpected Codex request")
			}
			resp := detailUsageResponse(t, tc.status, tc.media, nil)
			body = resp.Body.(*detailUsageBody)
			if tc.ok {
				body.reader = strings.NewReader(secondary)
			}
			return resp, nil
		})
		got := FetchCodexUsageDetail(context.Background(), credential, time.Time{}, transport)
		if calls != 1 || !body.closed || got.Sample || got.Status != tc.status || got.Codex.Usable() != tc.ok {
			t.Fatalf("unexpected result for %d: %s", tc.status, got.Outcome)
		}
		if tc.ok && (len(got.Codex.RateLimit.Windows) != 1 || got.Codex.RateLimit.Windows[0] != (CodexUsageWindow{Name: "secondary", UsedPercent: 61.5})) {
			t.Fatal("lost secondary-only detail")
		}
	}
}

func TestCodexUsageDetailParsesValidatedTypedFields(t *testing.T) {
	body := []byte(`{"plan_type":"plus","rate_limit":{"allowed":false,"limit_reached":true,"primary_window":{"used_percent":0,"limit_window_seconds":18000,"reset_after_seconds":0,"reset_at":1800000000},"secondary_window":{"used_percent":99.5,"limit_window_seconds":604800,"reset_after_seconds":100,"reset_at":253402300799}},"credits":{"has_credits":false,"unlimited":false,"balance":"0"},"spend_control":{"reached":false,"individual_limit":{"limit":"20","used":"0.00","remaining":"20.00","used_percent":0,"remaining_percent":100,"reset_after_seconds":0,"reset_at":1800000000,"source":"private-source-canary"}},"additional_rate_limits":[{"limit_name":"private-label-canary","metered_feature":"private-feature-canary","rate_limit":{"allowed":true,"limit_reached":false,"primary_window":{"used_percent":25}}}],"rate_limit_reached_type":{"type":"rate_limit_reached"}}`)
	sample := parseCodexUsageDetail(body)
	detail := sample.codex
	if detail == nil || !detail.Usable() || sample.ok || sample.values[0] != 0 || detail.Plan != "plus" || !detail.PlanKnown {
		t.Fatalf("sample=%+v detail=%+v", sample, detail)
	}
	rate := detail.RateLimit
	if rate == nil || rate.Allowed == nil || *rate.Allowed || rate.LimitReached == nil || !*rate.LimitReached || len(rate.Windows) != 2 {
		t.Fatalf("rate limit=%+v", rate)
	}
	primary, secondary := rate.Windows[0], rate.Windows[1]
	if primary.Name != "primary" || primary.UsedPercent != 0 || primary.WindowSeconds == nil || *primary.WindowSeconds != 18000 || primary.ResetAfterSeconds == nil || *primary.ResetAfterSeconds != 0 || primary.ResetAt == nil || !primary.ResetAt.Equal(time.Unix(1800000000, 0).UTC()) {
		t.Fatalf("primary=%+v", primary)
	}
	if secondary.Name != "secondary" || secondary.UsedPercent != 99.5 || secondary.WindowSeconds == nil || *secondary.WindowSeconds != 604800 || secondary.ResetAfterSeconds == nil || *secondary.ResetAfterSeconds != 100 || secondary.ResetAt == nil || !secondary.ResetAt.Equal(time.Unix(codexMaxResetUnixSeconds, 0).UTC()) {
		t.Fatalf("secondary=%+v", secondary)
	}
	if detail.Credits == nil || detail.Credits.HasCredits == nil || *detail.Credits.HasCredits || detail.Credits.Unlimited == nil || *detail.Credits.Unlimited || detail.Credits.Balance == nil || *detail.Credits.Balance != "0.00" {
		t.Fatalf("credits=%+v", detail.Credits)
	}
	control := detail.SpendControl
	if control == nil || control.Reached == nil || *control.Reached || control.IndividualLimit == nil {
		t.Fatalf("spend control=%+v", control)
	}
	limit := control.IndividualLimit
	if limit.Limit == nil || *limit.Limit != "20.00" || limit.Used == nil || *limit.Used != "0.00" || limit.Remaining == nil || *limit.Remaining != "20.00" || limit.UsedPercent == nil || *limit.UsedPercent != 0 || limit.RemainingPercent == nil || *limit.RemainingPercent != 100 || limit.ResetAfterSeconds == nil || *limit.ResetAfterSeconds != 0 || limit.ResetAt == nil || !limit.ResetAt.Equal(time.Unix(1800000000, 0).UTC()) {
		t.Fatalf("individual limit=%+v", limit)
	}
	if len(detail.AdditionalRateLimits) != 1 || detail.AdditionalRateLimits[0].RateLimit == nil || !detail.AdditionalRateLimits[0].RateLimit.Usable() || detail.RateLimitReachedType != "rate_limit_reached" || !detail.RateLimitReachedKnown {
		t.Fatalf("additional/reached=%+v/%q/%t", detail.AdditionalRateLimits, detail.RateLimitReachedType, detail.RateLimitReachedKnown)
	}
	encoded, err := json.Marshal(detail)
	if err != nil || strings.Contains(string(encoded), "private-") {
		t.Fatalf("validated detail retained private metadata: %s, err=%v", encoded, err)
	}
}

func TestCodexUsageDetailKeepsValidSiblingsAndDropsUnknownValues(t *testing.T) {
	body := []byte(`{"plan_type":"private-plan-canary","rate_limit":{"allowed":false,"limit_reached":"invalid","primary_window":{"used_percent":null,"Used_Percent":50,"limit_window_seconds":18000},"secondary_window":{"used_percent":55,"limit_window_seconds":0,"reset_after_seconds":-1,"reset_at":253402300800}},"credits":{"has_credits":null,"unlimited":false,"balance":"not-money","approx_local_messages":[{"private-array-canary":true}]},"spend_control":{"reached":false,"individual_limit":{"limit":"bad-money","used":"2.5","remaining":null,"used_percent":-1,"remaining_percent":0,"reset_after_seconds":0,"reset_at":0,"source":"private-source-canary"}},"additional_rate_limits":[{"limit_name":"private-label-canary","rate_limit":{"allowed":"invalid","primary_window":{"used_percent":"5e1"}}},{"rate_limit":{"allowed":false,"primary_window":{"used_percent":25}}}],"rate_limit_reached_type":{"type":"private-reason-canary"}}`)
	sample := parseCodexUsageDetail(body)
	detail := sample.codex
	if detail == nil || !detail.Usable() || detail.Plan != "unknown" || detail.PlanKnown || detail.RateLimit == nil || detail.RateLimit.Allowed == nil || *detail.RateLimit.Allowed || detail.RateLimit.LimitReached != nil || len(detail.RateLimit.Windows) != 1 {
		t.Fatalf("detail=%+v", detail)
	}
	window := detail.RateLimit.Windows[0]
	if window.Name != "secondary" || window.UsedPercent != 55 || window.WindowSeconds != nil || window.ResetAfterSeconds != nil || window.ResetAt != nil {
		t.Fatalf("malformed optional window fields survived: %+v", window)
	}
	if detail.Credits == nil || detail.Credits.Unlimited == nil || *detail.Credits.Unlimited || detail.Credits.HasCredits != nil || detail.Credits.Balance != nil {
		t.Fatalf("credits=%+v", detail.Credits)
	}
	limit := detail.SpendControl.IndividualLimit
	if detail.SpendControl.Reached == nil || *detail.SpendControl.Reached || limit == nil || limit.Limit != nil || limit.Used == nil || *limit.Used != "2.50" || limit.UsedPercent != nil || limit.RemainingPercent == nil || *limit.RemainingPercent != 0 || limit.ResetAfterSeconds == nil || *limit.ResetAfterSeconds != 0 || limit.ResetAt != nil {
		t.Fatalf("individual limit=%+v", detail.SpendControl)
	}
	if len(detail.AdditionalRateLimits) != 1 || detail.AdditionalRateLimits[0].RateLimit == nil || detail.AdditionalRateLimits[0].RateLimit.Allowed == nil || *detail.AdditionalRateLimits[0].RateLimit.Allowed || detail.RateLimitReachedType != "unknown" || detail.RateLimitReachedKnown {
		t.Fatalf("additional/reached=%+v/%q/%t", detail.AdditionalRateLimits, detail.RateLimitReachedType, detail.RateLimitReachedKnown)
	}
	encoded, err := json.Marshal(detail)
	if err != nil || strings.Contains(string(encoded), "private-") || strings.Contains(string(encoded), "approx_local_messages") {
		t.Fatalf("untrusted fields entered detail: %s, err=%v", encoded, err)
	}
}

func TestCodexUsageDetailPreservesIndependentFalseFlags(t *testing.T) {
	for _, tc := range []struct{ name, body, field string }{
		{"allowed", `{"rate_limit":{"allowed":false}}`, `"Allowed":false`},
		{"limit reached", `{"rate_limit":{"limit_reached":false}}`, `"LimitReached":false`},
		{"has credits", `{"credits":{"has_credits":false}}`, `"HasCredits":false`},
		{"unlimited", `{"credits":{"unlimited":false}}`, `"Unlimited":false`},
		{"spend reached", `{"spend_control":{"reached":false}}`, `"Reached":false`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			detail := parseCodexUsageDetail([]byte(tc.body)).codex
			if detail == nil || !detail.Usable() {
				t.Fatal("explicit false flag alone did not produce a usable detail")
			}
			encoded, err := json.Marshal(detail)
			if err != nil || !strings.Contains(string(encoded), tc.field) {
				t.Fatalf("explicit false flag was not preserved: %s, err=%v", encoded, err)
			}
		})
	}
}

func TestCodexUsageDetailKeepsNullIntegersAbsent(t *testing.T) {
	body := []byte(`{"rate_limit":{"primary_window":{"used_percent":25,"limit_window_seconds":null,"reset_after_seconds":null,"reset_at":null}},"spend_control":{"reached":false,"individual_limit":{"used":"2.5","used_percent":null,"remaining_percent":null,"reset_after_seconds":null,"reset_at":null}}}`)
	detail := parseCodexUsageDetail(body).codex
	if detail == nil || !detail.Usable() || len(detail.RateLimit.Windows) != 1 {
		t.Fatalf("detail=%+v", detail)
	}
	if window := detail.RateLimit.Windows[0]; window.UsedPercent != 25 || window.WindowSeconds != nil || window.ResetAfterSeconds != nil || window.ResetAt != nil {
		t.Fatalf("null window integers became values: %+v", window)
	}
	if limit := detail.SpendControl.IndividualLimit; limit == nil || limit.Used == nil || *limit.Used != "2.50" || limit.UsedPercent != nil || limit.RemainingPercent != nil || limit.ResetAfterSeconds != nil || limit.ResetAt != nil {
		t.Fatalf("null limit integers became values: %+v", limit)
	}
}

func TestCodexUsageDetailRejectsDuplicateTrailingAndEmptyUnknownPayloads(t *testing.T) {
	for _, body := range []string{
		`{"rate_limit":{"primary_window":{"used_percent":1,"used_percent":2}}}`,
		`{"rate_limit":{"secondary_window":{"used_percent":1}}} false`,
		`{"plan_type":"unknown"}`, `{"plan_type":"future-private-plan"}`,
		`{"rate_limit_reached_type":{"type":"future-private-reason"}}`, `{}`,
	} {
		if got := parseCodexUsageDetail([]byte(body)); got.codex != nil || got.ok {
			t.Errorf("parseCodexUsageDetail(%s)=%+v, want no usable report", body, got)
		}
	}
}
