package provider

import (
	"reflect"
	"testing"
)

func TestOpenRouterKeyUsageDetail(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       *UsageDetail
	}{
		{"full independent rows", `{"data":{"label":"ignore me","usage":55,"limit":10,"effective_budget":{"remaining_usd":"-2.015"},"limit_remaining":8.125,"usage_daily":0,"usage_weekly":"2.415","usage_monthly":5,"free_model_daily_requests":{"remaining":0,"limit":50}}}`, &UsageDetail{
			Money: []UsageMoney{
				{Kind: UsageMoneyBudget, Amount: "-2.02"}, {Kind: UsageMoneyKeyLimit, Amount: "8.13"},
				{Kind: UsageMoneyDailySpend, Amount: "0.00"}, {Kind: UsageMoneyWeeklySpend, Amount: "2.42"}, {Kind: UsageMoneyMonthlySpend, Amount: "5.00"},
			}, FreeRequests: &UsageFreeRequests{Limit: 50},
		}},
		{"null budget and invalid free counts", `{"data":{"effective_budget":null,"limit_remaining":"-0.10","free_model_daily_requests":{"remaining":1,"limit":0}}}`, &UsageDetail{Money: []UsageMoney{{Kind: UsageMoneyKeyLimit, Amount: "-0.10"}}}},
		{"malformed budget and string free count", `{"data":{"effective_budget":[],"usage_daily":"1","free_model_daily_requests":{"remaining":"2","limit":3}}}`, &UsageDetail{Money: []UsageMoney{{Kind: UsageMoneyDailySpend, Amount: "1.00"}}}},
		{"free-only", `{"data":{"free_model_daily_requests":{"remaining":5,"limit":5},"usage_monthly":"1e2"}}`, &UsageDetail{FreeRequests: &UsageFreeRequests{Remaining: 5, Limit: 5}}},
		{"counts must fit int64", `{"data":{"free_model_daily_requests":{"remaining":0,"limit":9223372036854775808}}}`, nil},
		{"remaining cannot exceed limit", `{"data":{"free_model_daily_requests":{"remaining":3,"limit":2}}}`, nil},
		{"missing data", `{"limit_remaining":3}`, nil},
		{"null data", `{"data":null}`, nil},
		{"only ignored fields", `{"data":{"usage":0,"limit":0,"label":"private","is_free_tier":true,"byok_usage":0,"rate_limit":{"requests":30},"budget":{"remaining_usd":1}}}`, nil},
		{"duplicate keys", `{"data":{"effective_budget":{"remaining_usd":2,"remaining_usd":3}}}`, nil},
		{"trailing JSON", `{"data":{"usage_daily":1}} null`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseOpenRouterKeyUsageDetail([]byte(tc.body)); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("detail = %+v, want %+v", got, tc.want)
			}
		})
	}
}
