package provider

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"time"
)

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
			return detail
		}
		if selected == nil || highestUsed > bestUsed {
			detail.LowestModel = true
			selected, bestUsed = detail, highestUsed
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

// usageUsedWithRemaining preserves the distinction between a tiny remainder
// and exhaustion when converting a MiniMax balance into used quota.
func usageUsedWithRemaining(used float64, hasRemaining bool) float64 {
	if !hasRemaining {
		// Scaling large counts can round an exhausted window to either side of 100.
		return 100
	}
	if used >= 100 {
		return math.Nextafter(100, 0)
	}
	return used
}
