package provider

import (
	"context"
	"encoding/json"
	"math"
	"math/big"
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
	// Scale before rounding so 0.07 becomes exactly 7% used, not slightly more.
	token, _ := usageBoundedDecimalToken(fields["used_ratio"], 1)
	exact, ok := new(big.Rat).SetString(token)
	if !ok {
		return nil
	}
	exact.Mul(exact, big.NewRat(100, 1))
	used, representable := exact.Float64()
	// Keep a fractional reading on its original side of a whole percent.
	// For example, rounding 99.0000000000000001 to 99 hides the <1% balance.
	if !representable && math.Trunc(used) == used {
		if exact.Cmp(big.NewRat(int64(used), 1)) > 0 {
			used = math.Nextafter(used, 100)
		} else {
			used = math.Nextafter(used, 0)
		}
	}
	return &used
}
