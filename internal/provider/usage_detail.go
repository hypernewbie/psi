package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// UsageWindowKind identifies one fixed account window in the usage panel.
type UsageWindowKind int

const (
	UsageWindowRolling UsageWindowKind = iota
	UsageWindowWeekly
	UsageWindowMonthly
	UsageWindowFiveHour
)

// UsageWindow is one validated account window. A nil Used value means the
// provider omitted the window or its percentage was unusable; it is never
// zero. The fixed kind selects the panel label.
type UsageWindow struct {
	Kind      UsageWindowKind
	Used      *float64
	Unlimited bool
}

type UsageDetail struct {
	Money        []UsageMoney
	FreeRequests *UsageFreeRequests
	Windows      []UsageWindow
	LimitReached bool
	LowestModel  bool
}

// Usable reports whether the reading carries any account data. It is nil-safe
// so a refused lookup cannot look like a zero reading.
func (detail *UsageDetail) Usable() bool {
	if detail == nil {
		return false
	}
	if len(detail.Money) > 0 || detail.FreeRequests != nil {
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

func usageInteger(raw json.RawMessage) (int64, bool) {
	value, err := strconv.ParseInt(string(raw), 10, 64)
	return value, err == nil
}

func fetchKeyUsageDetail(ctx context.Context, endpoint, agent, key string, notBefore time.Time, transport http.RoundTripper, parse func([]byte) *UsageDetail) QuotaUsageResult {
	if !UsageKeyHeaderSafe(key) {
		return QuotaUsageResult{Outcome: QuotaUsageNoCredential}
	}
	if time.Now().Before(notBefore) {
		return QuotaUsageResult{Outcome: QuotaUsageTemporarilyUnavailable}
	}
	headers := http.Header{"Authorization": {"Bearer " + key}, "Accept": {"application/json"}, "User-Agent": {agent}}
	return fetchQuotaWith(ctx, endpoint, headers, newUsageHTTPClient(transport), strictUsageJSON, func(body []byte) quotaSample { return quotaSample{detail: parse(body)} })
}

func parseOpenCodeGoUsageDetail(body []byte) *UsageDetail {
	envelope := usageDetailObject(body)
	defer releaseRawEntries(envelope)
	usage := usageObject(envelope["usage"])
	defer releaseRawEntries(usage)
	detail := &UsageDetail{}
	for _, window := range []struct {
		kind UsageWindowKind
		key  string
	}{
		{UsageWindowRolling, "rolling"},
		{UsageWindowWeekly, "weekly"},
		{UsageWindowMonthly, "monthly"},
	} {
		used, limit := parseOpenCodeGoWindow(usage[window.key])
		detail.Windows = append(detail.Windows, UsageWindow{Kind: window.kind, Used: used})
		detail.LimitReached = detail.LimitReached || limit
	}
	if !detail.Usable() {
		return nil
	}
	return detail
}

// parseOpenCodeGoWindow returns the validated percentage and whether this
// window reports the rate-limited state. A missing or invalid percentage
// never sets the limit note.
func parseOpenCodeGoWindow(raw json.RawMessage) (*float64, bool) {
	fields := usageObject(raw)
	defer releaseRawEntries(fields)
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
	return &value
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
