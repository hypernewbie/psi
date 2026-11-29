package provider

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"time"
)

const (
	zaiUsageEndpoint        = "https://api.z.ai/api/monitor/usage/quota/limit"
	openCodeGoUsageEndpoint = "https://opencode.ai/zen/go/v1/usage"
	// Z.AI reports the five-hour plan window as a plan limit of five units
	// and the weekly window as one unit of six. Unit 3 is hours; unit 6 is
	// days of the week.
	zaiFiveHourUnit   = 3
	zaiFiveHourLength = 5
	zaiWeeklyUnit     = 6
	zaiWeeklyLength   = 1
	zaiCreditLimit    = "CREDIT_LIMIT"
	zaiTokensLimit    = "TOKENS_LIMIT"
	// The OpenCode Go usage service can reject Python's default User-Agent.
	// This is the client identity used by the reference quota monitor.
	openCodeGoUsageAgent = "opencode-copilot-chat/1.0 (+https://github.com/ltmoerdani/opencode-copilot-chat)"
)

// FetchPlanUsage borrows the active provider client's key. The HTTP header
// requires a string copy, which the Go HTTP stack may retain. No credentials
// are written or refreshed and no response details are retained.
func FetchPlanUsage(ctx context.Context, providerID, key string, notBefore time.Time) QuotaUsageResult {
	return fetchPlanUsage(ctx, providerID, key, notBefore, newQuotaHTTPClient(nil), readRejectedQuotaBody)
}

// FetchZaiUsage makes a one-shot plan lookup for the account panel. It uses
// the HTTP/1-only usage transport so a refused HTTP/2 stream cannot retry it.
func FetchZaiUsage(ctx context.Context, key string, notBefore time.Time) QuotaUsageResult {
	return fetchZaiUsage(ctx, key, notBefore, newUsageHTTPClient(nil))
}

func fetchZaiUsage(ctx context.Context, key string, notBefore time.Time, client *http.Client) QuotaUsageResult {
	return fetchPlanUsage(ctx, "zai", key, notBefore, client, skipRejectedQuotaBody)
}

func fetchPlanUsage(ctx context.Context, providerID, key string, notBefore time.Time, client *http.Client, bodyPolicy quotaBodyPolicy) QuotaUsageResult {
	endpoint, agent := "", "psi-quota"
	switch providerID {
	case "zai":
		endpoint = zaiUsageEndpoint
	case "opencode-go":
		endpoint, agent = openCodeGoUsageEndpoint, openCodeGoUsageAgent
	default:
		return QuotaUsageResult{Outcome: QuotaUsageUnsupported}
	}
	if !UsageKeyHeaderSafe(key) {
		return QuotaUsageResult{Outcome: QuotaUsageNoCredential}
	}
	started := time.Now()
	if !notBefore.IsZero() && started.Before(notBefore) {
		return QuotaUsageResult{Outcome: QuotaUsageUnsupported}
	}
	headers := http.Header{"Authorization": {"Bearer " + key}, "Accept": {"application/json"}, "User-Agent": {agent}}
	return fetchQuotaWith(ctx, endpoint, headers, client, bodyPolicy, func(body []byte) quotaSample {
		return parsePlanSample(providerID, body)
	})
}

// parsePlanUsage adapts the typed plan sample to the legacy percent triple so
// the quota owner keeps its footer rules. It reports ok only for a usable
// five-hour reading; a weekly-only reading is panel data, not a footer sample.
func parsePlanUsage(providerID string, body []byte) ([3]float64, bool) {
	sample := parsePlanSample(providerID, body)
	return sample.values, sample.ok
}

func parsePlanSample(providerID string, body []byte) quotaSample {
	switch providerID {
	case "zai":
		return parseZaiPlanWindows(body)
	case "opencode-go":
		values, ok := parseOpenCodeGoWindows(body)
		return quotaSample{values: values, ok: ok}
	}
	return quotaSample{}
}

// parseZaiPlanWindows selects each window on its own so an ambiguous or
// unusable weekly row cannot hide a valid five-hour reading, and a missing
// five-hour row cannot hide a valid weekly reading.
func parseZaiPlanWindows(body []byte) quotaSample {
	if !quotaBodyIsOneJSONValue(body) {
		return quotaSample{}
	}
	// Use exact keys: struct decoding would let a case variant of a field
	// override its canonical spelling despite the duplicate-key check.
	var envelope map[string]json.RawMessage
	defer func() { releaseRawEntries(envelope) }()
	if json.Unmarshal(body, &envelope) != nil {
		return quotaSample{}
	}
	if raw, present := envelope["success"]; present {
		var success *bool
		if json.Unmarshal(raw, &success) != nil || (success != nil && !*success) {
			return quotaSample{}
		}
	}
	var data map[string]json.RawMessage
	defer func() { releaseRawEntries(data) }()
	if json.Unmarshal(envelope["data"], &data) != nil || data == nil {
		return quotaSample{}
	}
	var limits []json.RawMessage
	defer func() { wipeQuotaRows(limits) }()
	if raw, present := data["limits"]; present && json.Unmarshal(raw, &limits) != nil {
		return quotaSample{}
	}
	plan := &PlanWindows{}
	var fiveHourMatches, weeklyMatches int
	for _, raw := range limits {
		unit, used := parseZaiPlanLimit(raw)
		switch unit {
		case zaiFiveHourUnit:
			fiveHourMatches++
			plan.FiveHour = used
		case zaiWeeklyUnit:
			weeklyMatches++
			plan.Weekly = used
		}
	}
	if fiveHourMatches != 1 {
		plan.FiveHour = nil
	}
	if weeklyMatches != 1 {
		plan.Weekly = nil
	}
	sample := quotaSample{plan: plan}
	if plan.FiveHour != nil {
		sample.values[0] = *plan.FiveHour
		sample.ok = true
	}
	return sample
}

// parseZaiPlanLimit returns zero for an unrelated or unidentifiable row.
// A recognized unit counts as a match even if its percentage is unusable.
func parseZaiPlanLimit(raw json.RawMessage) (int, *float64) {
	var row map[string]json.RawMessage
	defer func() { releaseRawEntries(row) }()
	if json.Unmarshal(raw, &row) != nil {
		return 0, nil
	}
	var unit, number int
	var limitType string
	if json.Unmarshal(row["unit"], &unit) != nil || json.Unmarshal(row["number"], &number) != nil ||
		json.Unmarshal(row["type"], &limitType) != nil {
		return 0, nil
	}
	switch unit {
	case zaiFiveHourUnit:
		if number != zaiFiveHourLength || (limitType != zaiCreditLimit && limitType != zaiTokensLimit) {
			return 0, nil
		}
	case zaiWeeklyUnit:
		if number != zaiWeeklyLength || limitType != zaiCreditLimit {
			return 0, nil
		}
	default:
		return 0, nil
	}
	var used *float64
	if json.Unmarshal(row["percentage"], &used) != nil || used == nil || !validUsagePercent(*used) {
		return unit, nil
	}
	return unit, used
}

func parseOpenCodeGoWindows(body []byte) ([3]float64, bool) {
	var values [3]float64
	if !quotaBodyIsOneJSONValue(body) {
		return values, false
	}
	type window struct {
		Percent  *float64 `json:"percent"`
		Status   string   `json:"status"`
		ResetsAt string   `json:"resetsAt"`
	}
	var payload struct {
		Usage *struct {
			Rolling *window `json:"rolling"`
			Weekly  *window `json:"weekly"`
			Monthly *window `json:"monthly"`
		} `json:"usage"`
	}
	if json.Unmarshal(body, &payload) != nil || payload.Usage == nil {
		return values, false
	}
	for i, w := range []*window{payload.Usage.Rolling, payload.Usage.Weekly, payload.Usage.Monthly} {
		if w == nil || w.Percent == nil || !validUsagePercent(*w.Percent) || (w.Status != "ok" && w.Status != "rate-limited") {
			return values, false
		}
		if _, err := time.Parse(time.RFC3339Nano, w.ResetsAt); err != nil {
			return values, false
		}
		values[i] = *w.Percent
	}
	return values, true
}

func validUsagePercent(n float64) bool {
	return !math.IsNaN(n) && !math.IsInf(n, 0) && n >= 0 && n <= 100
}
