package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hypernewbie/psi/internal/secretmem"
)

// UsageWindowKind identifies one fixed account window in the usage panel.
type UsageWindowKind int

const (
	UsageWindowFiveHour UsageWindowKind = iota
	UsageWindowWeekly
	UsageWindowMonthly
	UsageWindowPrimary
	UsageWindowSecondary
)

// UsageWindow is one validated account window. A nil Used value means the
// provider omitted the window or its percentage was unusable; it is never
// zero. The fixed kind selects the panel label.
type UsageWindow struct {
	Kind      UsageWindowKind
	Used      *float64
	Unlimited bool
}

// UsageMoneyKind selects a fixed label for a validated decimal amount.
type UsageMoneyKind int

const (
	UsageMoneyCredits UsageMoneyKind = iota
	UsageMoneyBudget
	UsageMoneyKeyLimit
	UsageMoneyDailySpend
	UsageMoneyWeeklySpend
	UsageMoneyMonthlySpend
)

type UsageMoney struct {
	Kind      UsageMoneyKind
	Amount    string
	Unlimited bool
}

// UsageFreeRequests holds the current daily allowance for free model requests.
type UsageFreeRequests struct {
	Remaining int64
	Limit     int64
}

// UsageDetail is one validated account reading for the interactive panel.
// LimitReached renders the fixed limit note even when every percentage is
// absent.
type UsageDetail struct {
	Windows      []UsageWindow
	Money        []UsageMoney
	FreeRequests *UsageFreeRequests
	LimitReached bool
	LowestModel  bool
}

// Usable reports whether the reading carries any account data. It is nil-safe
// so a refused lookup cannot look like a zero reading.
func (detail *UsageDetail) Usable() bool {
	if detail == nil {
		return false
	}
	if detail.LimitReached || len(detail.Money) > 0 || detail.FreeRequests != nil {
		return true
	}
	for _, window := range detail.Windows {
		if window.Used != nil || window.Unlimited {
			return true
		}
	}
	return false
}

// FetchOpenCodeGoUsage borrows key for one read. The required Authorization
// string and HTTP internals may keep their own copies. It never refreshes
// credentials and never retries.
func FetchOpenCodeGoUsage(ctx context.Context, key string, notBefore time.Time, transport http.RoundTripper) QuotaUsageResult {
	return fetchKeyUsageDetail(ctx, openCodeGoUsageEndpoint, openCodeGoUsageAgent, key, notBefore, transport, parseOpenCodeGoUsageDetail)
}

// FetchMiniMaxUsage borrows key for one read of the global M Plan. The
// Authorization string and HTTP internals may keep their own copies.
func FetchMiniMaxUsage(ctx context.Context, key string, notBefore time.Time, transport http.RoundTripper) QuotaUsageResult {
	return fetchKeyUsageDetail(ctx, "https://api.minimax.io/v1/token_plan/remains", "", key, notBefore, transport, parseMiniMaxUsageDetail)
}

func parseMiniMaxUsageDetail(body []byte) *UsageDetail {
	fields := usageDetailObject(body)
	if fields == nil {
		return nil
	}
	defer releaseRawEntries(fields)
	if raw, present := fields["base_resp"]; present {
		base := usageObject(raw)
		defer releaseRawEntries(base)
		if code, ok := usageInteger(base["status_code"]); !ok || code != 0 {
			return nil
		}
	}
	var rows []json.RawMessage
	defer func() { wipeQuotaRows(rows) }()
	if json.Unmarshal(fields["model_remains"], &rows) != nil {
		return nil
	}
	var selected *UsageDetail
	bestUsed := -1.0 // any limited window outranks an unlimited-only row
	for _, row := range rows {
		detail, general, highestUsed := miniMaxDetailRow(row)
		if !detail.Usable() {
			continue
		}
		if general {
			selected = detail
			break
		}
		if selected == nil || highestUsed > bestUsed {
			detail.LowestModel = true
			selected, bestUsed = detail, highestUsed
		}
	}
	if selected != nil {
		for i := range selected.Windows {
			if window := &selected.Windows[i]; window.Used != nil {
				window.Used = roundedUsagePercent(*window.Used)
			}
		}
	}
	return selected
}

const miniMaxUnlimited = 3 // MiniMax quota window status for unlimited use

func miniMaxDetailRow(raw json.RawMessage) (*UsageDetail, bool, float64) {
	fields := usageObject(raw)
	defer releaseRawEntries(fields)
	interval := miniMaxDetailWindow(fields, "current_interval_", UsageWindowFiveHour)
	weekly := miniMaxDetailWindow(fields, "current_weekly_", UsageWindowWeekly)
	if interval.Unlimited && weekly.Unlimited {
		intervalTotal, intervalOK := usageInteger(fields["current_interval_total_count"])
		weeklyTotal, weeklyOK := usageInteger(fields["current_weekly_total_count"])
		// Two unlimited statuses with explicit zero totals mean not in plan.
		if intervalOK && weeklyOK && intervalTotal == 0 && weeklyTotal == 0 {
			return nil, false, 0
		}
	}
	var model string
	_ = json.Unmarshal(fields["model_name"], &model)
	windows := []UsageWindow{interval, weekly}
	highestUsed := -1.0
	for _, window := range windows {
		if window.Used != nil {
			highestUsed = max(highestUsed, *window.Used)
		}
	}
	return &UsageDetail{Windows: windows}, model == "general", highestUsed
}

func miniMaxDetailWindow(fields map[string]json.RawMessage, prefix string, kind UsageWindowKind) UsageWindow {
	window := UsageWindow{Kind: kind}
	if status, ok := usageInteger(fields[prefix+"status"]); ok && status == miniMaxUnlimited {
		window.Unlimited = true
	} else if remaining, ok := usageBoundedDecimal(fields[prefix+"remaining_percent"], 100); ok {
		used := usageUsedWithRemaining(100-remaining, remaining > 0)
		window.Used = &used
	} else {
		total, totalOK := usageInteger(fields[prefix+"total_count"])
		// MiniMax calls the remaining count usage_count.
		remaining, remainingOK := usageInteger(fields[prefix+"usage_count"])
		if totalOK && remainingOK && total > 0 && remaining >= 0 && remaining <= total {
			used := 100 * float64(total-remaining) / float64(total)
			used = usageUsedWithRemaining(used, remaining > 0)
			window.Used = &used
		}
	}
	return window
}

func usageInteger(raw json.RawMessage) (int64, bool) {
	value, err := strconv.ParseInt(string(raw), 10, 64)
	return value, err == nil
}

// FetchKimiUsage borrows key for one read of Kimi For Coding quota. The
// Authorization string and HTTP internals may keep their own copies.
func FetchKimiUsage(ctx context.Context, key string, notBefore time.Time, transport http.RoundTripper) QuotaUsageResult {
	return fetchKeyUsageDetail(ctx, "https://api.kimi.com/coding/v1/usages", "", key, notBefore, transport, parseKimiUsageDetail)
}

func parseKimiUsageDetail(body []byte) *UsageDetail {
	fields := usageDetailObject(body)
	if fields == nil {
		return nil
	}
	defer releaseRawEntries(fields)
	usages := usageObject(fields["usages"])
	if usages == nil {
		return nil
	}
	defer releaseRawEntries(usages)
	detail := &UsageDetail{Windows: []UsageWindow{
		{Kind: UsageWindowFiveHour, Used: kimiUsedPercent(usages["limit_5h"])},
		{Kind: UsageWindowWeekly, Used: kimiUsedPercent(usages["limit_7d"])},
		{Kind: UsageWindowMonthly, Used: kimiUsedPercent(usages["limit_month_total"])},
	}}
	if !detail.Usable() {
		return nil
	}
	return detail
}

func kimiUsedPercent(raw json.RawMessage) *float64 {
	fields := usageObject(raw)
	defer releaseRawEntries(fields)
	ratio, ok := usageBoundedDecimal(fields["used_ratio"], 1)
	if !ok {
		return nil
	}
	return roundedUsagePercent(100 * ratio)
}

// FetchOpenRouterKeyUsage borrows key for one read of its usage and limits.
// Authorization and HTTP internals may keep their own string copies.
func FetchOpenRouterKeyUsage(ctx context.Context, key string, notBefore time.Time, transport http.RoundTripper) QuotaUsageResult {
	return fetchKeyUsageDetail(ctx, "https://openrouter.ai/api/v1/key", "", key, notBefore, transport, parseOpenRouterKeyUsageDetail)
}

func parseOpenRouterKeyUsageDetail(body []byte) *UsageDetail {
	fields := usageDetailObject(body)
	if fields == nil {
		return nil
	}
	defer releaseRawEntries(fields)
	data := usageObject(fields["data"])
	if data == nil {
		return nil
	}
	defer releaseRawEntries(data)
	budget := usageObject(data["effective_budget"])
	defer releaseRawEntries(budget)
	free := usageObject(data["free_model_daily_requests"])
	defer releaseRawEntries(free)
	detail := &UsageDetail{}
	for _, row := range []struct {
		kind  UsageMoneyKind
		value json.RawMessage
	}{
		{UsageMoneyBudget, budget["remaining_usd"]},
		{UsageMoneyKeyLimit, data["limit_remaining"]},
		{UsageMoneyDailySpend, data["usage_daily"]},
		{UsageMoneyWeeklySpend, data["usage_weekly"]},
		{UsageMoneyMonthlySpend, data["usage_monthly"]},
	} {
		if amount := formatUsageMoney(usageDecimalToken(row.value)); amount != "" {
			detail.Money = append(detail.Money, UsageMoney{Kind: row.kind, Amount: amount})
		}
	}
	limit, limitOK := usageInteger(free["limit"])
	remaining, remainingOK := usageInteger(free["remaining"])
	if limitOK && remainingOK && limit > 0 && remaining >= 0 && remaining <= limit {
		detail.FreeRequests = &UsageFreeRequests{Remaining: remaining, Limit: limit}
	}
	if !detail.Usable() {
		return nil
	}
	return detail
}

func fetchKeyUsageDetail(ctx context.Context, endpoint, agent, key string, notBefore time.Time, transport http.RoundTripper, parse func([]byte) *UsageDetail) QuotaUsageResult {
	if !UsageKeyHeaderSafe(key) {
		return QuotaUsageResult{Outcome: QuotaUsageNoCredential}
	}
	return fetchUsageDetail(ctx, endpoint, agent, http.Header{"Authorization": {"Bearer " + key}}, notBefore, transport, parse)
}

// fetchUsageDetail performs one bounded GET against a fixed endpoint. The
// parser borrows the response body; owned raw-message copies are wiped by the
// parser, and the body is wiped on every return path.
func fetchUsageDetail(ctx context.Context, endpoint, agent string, headers http.Header, notBefore time.Time, transport http.RoundTripper, parse func([]byte) *UsageDetail) QuotaUsageResult {
	started := time.Now()
	if ctx.Err() != nil || started.Before(notBefore) {
		return QuotaUsageResult{Outcome: QuotaUsageTemporarilyUnavailable}
	}
	if agent == "" {
		agent = "psi-quota"
	}
	ctx, cancel := context.WithTimeout(ctx, quotaTimeout)
	defer cancel()
	client := newUsageHTTPClient(transport)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return QuotaUsageResult{Outcome: QuotaUsageUnsupported}
	}
	req.Header = headers
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", agent)
	result := QuotaUsageResult{StartedAt: started, Outcome: QuotaUsageTemporarilyUnavailable}
	resp, err := client.Do(req)
	if err != nil {
		return result
	}
	defer resp.Body.Close()
	if ctx.Err() != nil {
		return result
	}
	result.Status = resp.StatusCode
	result.RetryAt, result.StopPolling = quotaRetry(result.Status, resp.Header.Values("Retry-After"), time.Now())
	if result.Status != http.StatusOK {
		result.Outcome = quotaStatusOutcome(result.Status)
		return result
	}
	result.Outcome = QuotaUsageUnsupported
	contentTypes := resp.Header.Values("Content-Type")
	if len(contentTypes) != 1 {
		return result
	}
	mediaType, _, err := mime.ParseMediaType(contentTypes[0])
	if err != nil || mediaType != "application/json" {
		return result
	}
	body, err := readQuotaBody(resp.Body)
	defer secretmem.Wipe(body[:cap(body)])
	if err != nil || ctx.Err() != nil {
		result.Outcome = QuotaUsageTemporarilyUnavailable
		return result
	}
	if len(body) > quotaBodyLimit {
		return result
	}
	detail := parse(body)
	if ctx.Err() != nil {
		result.Outcome = QuotaUsageTemporarilyUnavailable
		return result
	}
	if detail == nil || !detail.Usable() {
		return result
	}
	result.Outcome = QuotaUsageSupported
	result.Detail = detail
	return result
}

// parseOpenCodeGoUsageDetail reads the three Go windows in display order. A
// bad window does not hide a valid sibling, but a document with no usable
// percentage is rejected as a whole.
func parseOpenCodeGoUsageDetail(body []byte) *UsageDetail {
	if !utf8.Valid(body) || !quotaBodyIsOneJSONValue(body) {
		return nil
	}
	var envelope map[string]json.RawMessage
	defer func() { releaseRawEntries(envelope) }()
	if json.Unmarshal(body, &envelope) != nil || envelope == nil {
		return nil
	}
	var usage map[string]json.RawMessage
	defer func() { releaseRawEntries(usage) }()
	if json.Unmarshal(envelope["usage"], &usage) != nil || usage == nil {
		return nil
	}
	detail := &UsageDetail{}
	hasPercent := false
	for _, window := range []struct {
		kind UsageWindowKind
		key  string
	}{
		{UsageWindowFiveHour, "rolling"},
		{UsageWindowWeekly, "weekly"},
		{UsageWindowMonthly, "monthly"},
	} {
		used, limit := parseOpenCodeGoWindow(usage[window.key])
		detail.Windows = append(detail.Windows, UsageWindow{Kind: window.kind, Used: used})
		hasPercent = hasPercent || used != nil
		detail.LimitReached = detail.LimitReached || limit
	}
	if !hasPercent {
		return nil
	}
	return detail
}

// parseOpenCodeGoWindow returns the validated percentage and whether this
// window reports the rate-limited state. A missing or invalid percentage
// never sets the limit note.
func parseOpenCodeGoWindow(raw json.RawMessage) (*float64, bool) {
	var fields map[string]json.RawMessage
	defer func() { releaseRawEntries(fields) }()
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, false
	}
	used := parseUsagePercent(fields["percent"])
	if used == nil {
		return nil, false
	}
	var status string
	if json.Unmarshal(fields["status"], &status) == nil && status == "rate-limited" {
		return used, true
	}
	return used, false
}

// parseUsagePercent accepts a JSON number or string containing only ASCII
// digits and an optional fractional part. Signs, exponents, and whitespace
// are rejected. The value is range-checked before rounding.
func parseUsagePercent(raw json.RawMessage) *float64 {
	value, ok := usageBoundedDecimal(raw, 100)
	if !ok {
		return nil
	}
	return roundedUsagePercent(value)
}

// usageBoundedDecimal checks the exact decimal range before conversion, so
// a value just above the maximum cannot round down to an accepted float64.
// Only ASCII digits and an optional fractional part are allowed.
func usageBoundedDecimal(raw json.RawMessage, upper uint64) (float64, bool) {
	token := usageDecimalToken(raw)
	whole, fraction, hasFraction := strings.Cut(token, ".")
	wholeValue, err := strconv.ParseUint(whole, 10, 64)
	if err != nil || wholeValue > upper || (hasFraction && !isAllDigits(fraction)) {
		return 0, false
	}
	nonzeroFraction := strings.TrimLeft(fraction, "0") != ""
	if wholeValue == upper && nonzeroFraction {
		return 0, false
	}
	value, err := strconv.ParseFloat(token, 64)
	if err != nil {
		return 0, false
	}
	// A value inside the range can round onto an endpoint during conversion.
	// Keep it inside so callers can distinguish exact zero and exhaustion.
	if value == 0 && nonzeroFraction {
		value = math.SmallestNonzeroFloat64
	} else if value == float64(upper) && wholeValue < upper {
		value = math.Nextafter(value, 0)
	}
	return value, true
}

// usageUsedWithRemaining preserves the distinction between a tiny remainder
// and exhaustion when converting a MiniMax balance into used quota.
func usageUsedWithRemaining(used float64, hasRemaining bool) float64 {
	if hasRemaining && used >= 100 {
		return math.Nextafter(100, 0)
	}
	return used
}

func roundedUsagePercent(value float64) *float64 {
	rounded := math.Round(value*100) / 100
	if rounded == 100 && value < 100 {
		// The panel shows positive remainders below one percent as <1% left.
		// Rounding must not turn that reading into 0% left.
		rounded = 99.99
	}
	return &rounded
}

// usageDecimalToken returns raw number text or a decoded string for immediate
// validation. JSON and the raw-to-string conversion can make transient copies.
func usageDecimalToken(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '"' {
		var text string
		if json.Unmarshal(raw, &text) != nil {
			return ""
		}
		return text
	}
	return string(raw)
}

// usageDetailObject validates the entire envelope before exact-key decoding.
// The returned map owns its raw entries and must be released by the caller.
func usageDetailObject(body []byte) map[string]json.RawMessage {
	if !utf8.Valid(body) || !quotaBodyIsOneJSONValue(body) {
		return nil
	}
	return usageObject(body)
}

// usageObject returns an owned copy of a validated JSON object or nil.
func usageObject(raw []byte) map[string]json.RawMessage {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		releaseRawEntries(fields)
		return nil
	}
	return fields
}
