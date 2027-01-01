package provider

import (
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

// UsageWindow is one validated account window. Unlimited windows have no
// percentage. Otherwise nil Used means missing or unusable, not zero.
type UsageWindow struct {
	Kind      UsageWindowKind
	Used      *float64
	Unlimited bool
}

type UsageDetail struct {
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
	for _, window := range detail.Windows {
		if window.Used != nil || window.Unlimited {
			return true
		}
	}
	return false
}

// fetchKeyUsageDetail borrows key for one read. The Authorization string
// and HTTP internals may retain their own copies.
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

// usageBoundedDecimalToken accepts ASCII digits and an optional fractional
// part in [0, upper]. It returns empty text for invalid input. The interior
// flag distinguishes exact endpoints from values that round to them.
func usageBoundedDecimalToken(raw json.RawMessage, upper uint64) (token string, interior bool) {
	token = usageDecimalToken(raw)
	whole, fraction, hasFraction := strings.Cut(token, ".")
	wholeValue, err := strconv.ParseUint(whole, 10, 64)
	if err != nil || wholeValue > upper || (hasFraction && !isAllDigits(fraction)) {
		return "", false
	}
	nonzeroFraction := strings.TrimLeft(fraction, "0") != ""
	if wholeValue == upper && nonzeroFraction {
		return "", false
	}
	return token, wholeValue < upper && (wholeValue != 0 || nonzeroFraction)
}

func usageBoundedDecimal(raw json.RawMessage, upper uint64) (float64, bool) {
	token, interior := usageBoundedDecimalToken(raw, upper)
	if token == "" {
		return 0, false
	}
	value, err := strconv.ParseFloat(token, 64)
	if err != nil {
		return 0, false
	}
	if interior && value == 0 {
		value = math.SmallestNonzeroFloat64
	} else if interior && value == float64(upper) {
		value = math.Nextafter(value, 0)
	}
	return value, true
}

// usageDecimalToken borrows raw and returns number text or a decoded string
// without trimming whitespace.
// JSON string decoding and raw-to-string conversion can make transient copies.
func usageDecimalToken(raw json.RawMessage) string {
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		var text string
		if json.Unmarshal(raw, &text) != nil {
			return ""
		}
		return text
	}
	return string(raw)
}

// usageInteger borrows a field from a validated object. ParseInt needs a
// string copy and, unlike unmarshaling into an int64, rejects JSON null.
func usageInteger(raw json.RawMessage) (int64, bool) {
	value, err := strconv.ParseInt(string(raw), 10, 64)
	return value, err == nil
}

// usageDetailObject borrows body and validates the entire envelope before
// exact-key decoding. The caller releases the returned map's owned entries.
func usageDetailObject(body []byte) map[string]json.RawMessage {
	if !utf8.Valid(body) || !quotaBodyIsOneJSONValue(body) {
		return nil
	}
	return usageObject(body)
}

// usageObject borrows raw and returns an owned copy of the object or nil.
func usageObject(raw []byte) map[string]json.RawMessage {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		releaseRawEntries(fields)
		return nil
	}
	return fields
}
