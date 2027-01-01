package provider

import (
	"context"
	"encoding/json"
	"math"
	"math/bits"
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
		detail, general := miniMaxDetailRow(row)
		if !detail.Usable() {
			continue
		}
		if general {
			return detail
		}
		detail.LowestModel = true
		// Keep the first usable fallback unless a more depleted window wins.
		if selected == nil {
			selected = detail
		}
		for _, window := range detail.Windows {
			if window.Used != nil && *window.Used > bestUsed {
				selected, bestUsed = detail, *window.Used
			}
		}
	}
	return selected
}

const miniMaxUnlimited = 3 // MiniMax quota window status for unlimited use

func miniMaxDetailRow(raw json.RawMessage) (*UsageDetail, bool) {
	fields := usageObject(raw)
	defer releaseRawEntries(fields)
	interval := miniMaxDetailWindow(fields, "current_interval_", UsageWindowFiveHour)
	weekly := miniMaxDetailWindow(fields, "current_weekly_", UsageWindowWeekly)
	if interval.Unlimited && weekly.Unlimited {
		intervalTotal, intervalOK := usageInteger(fields["current_interval_total_count"])
		weeklyTotal, weeklyOK := usageInteger(fields["current_weekly_total_count"])
		// Two unlimited statuses with explicit zero totals mean not in plan.
		if intervalOK && weeklyOK && intervalTotal == 0 && weeklyTotal == 0 {
			return nil, false
		}
	}
	var model string
	_ = json.Unmarshal(fields["model_name"], &model)
	return &UsageDetail{Windows: []UsageWindow{interval, weekly}}, model == "general"
}

func miniMaxDetailWindow(fields map[string]json.RawMessage, prefix string, kind UsageWindowKind) UsageWindow {
	if status, ok := usageInteger(fields[prefix+"status"]); ok && status == miniMaxUnlimited {
		return UsageWindow{Kind: kind, Unlimited: true}
	}
	if remaining, ok := usageBoundedDecimal(fields[prefix+"remaining_percent"], 100); ok {
		used := miniMaxUsedPercent(math.Modf(remaining))
		return UsageWindow{Kind: kind, Used: &used}
	}

	// MiniMax calls the remaining count usage_count.
	total, totalOK := usageInteger(fields[prefix+"total_count"])
	remaining, remainingOK := usageInteger(fields[prefix+"usage_count"])
	if !totalOK || !remainingOK || total <= 0 || remaining < 0 || remaining > total {
		return UsageWindow{Kind: kind}
	}
	// Split at the exact whole percent before converting to float64.
	// Scaling an int64 count by 100 can overflow a single word.
	hi, lo := bits.Mul64(uint64(remaining), 100)
	whole, remainder := bits.Div64(hi, lo, uint64(total))
	used := miniMaxUsedPercent(float64(whole), float64(remainder)/float64(total))
	return UsageWindow{Kind: kind, Used: &used}
}

// miniMaxUsedPercent converts the whole and fractional parts of a remaining
// percentage. Keep fractional readings strictly between adjacent integers so
// subtraction cannot turn <1% into 1% or make it tie with an exhausted model.
func miniMaxUsedPercent(whole, fraction float64) float64 {
	upper := 100 - whole
	used := upper - fraction
	if fraction > 0 && used == upper {
		return math.Nextafter(upper, 0)
	}
	if used == upper-1 {
		return math.Nextafter(used, upper)
	}
	return used
}
