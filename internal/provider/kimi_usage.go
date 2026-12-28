package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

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
	used := 100 * ratio
	return &used
}
