package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

// UsageMoneyKind selects a fixed label for a validated decimal amount.
type UsageMoneyKind int

const (
	UsageMoneyBudget UsageMoneyKind = iota
	UsageMoneyKeyLimit
	UsageMoneyDailySpend
	UsageMoneyWeeklySpend
	UsageMoneyMonthlySpend
)

type UsageMoney struct {
	Kind   UsageMoneyKind
	Amount string
}

// UsageFreeRequests holds the current daily allowance for free model requests.
type UsageFreeRequests struct {
	Remaining int64
	Limit     int64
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
