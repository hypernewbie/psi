package provider

import (
	"context"
	"net/http"
	"time"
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
	Kind UsageWindowKind
	Used *float64
}

type UsageDetail struct {
	Windows      []UsageWindow
	LimitReached bool
}

// Usable reports whether the reading carries any account data. It is nil-safe
// so a refused lookup cannot look like a zero reading.
func (detail *UsageDetail) Usable() bool {
	if detail == nil {
		return false
	}
	for _, window := range detail.Windows {
		if window.Used != nil {
			return true
		}
	}
	return false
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
