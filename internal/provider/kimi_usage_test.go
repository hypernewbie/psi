package provider

import (
	"testing"
)

func TestKimiUsageDetail(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       []string
	}{
		{"number and string ratio", `{"usages":{"limit_5h":{"used_ratio":0.93},"limit_7d":{"used_ratio":"0.07"},"limit_month_total":{"used_ratio":0.25001}}}`, []string{"93", "7", "25.001"}},
		{"exact range before float conversion", `{"usages":{"limit_5h":{"used_ratio":0},"limit_7d":{"used_ratio":"1.00000000000000000"},"limit_month_total":{"used_ratio":1.00000000000000001}}}`, []string{"0", "100", "unavailable"}},
		{"small remaining quota is not exhaustion", `{"usages":{"limit_5h":{"used_ratio":"0.999999999999999999"},"limit_7d":{"used_ratio":1}}}`, []string{"positive remainder", "100", "unavailable"}},
		{"invalid and missing siblings", `{"usages":{"limit_5h":{"used_ratio":"5e-1"},"limit_month_total":{"used_ratio":0.5},"limit_month_code":{"used_ratio":1}}}`, []string{"unavailable", "unavailable", "50"}},
		{"missing envelope", `{"limit_5h":{"used_ratio":1}}`, nil},
		{"ignored breakdown cannot supply a reading", `{"usages":{"limit_month_code":{"used_ratio":1}},"boosterWallet":{"used_ratio":1}}`, nil},
		{"duplicate key in ignored breakdown", `{"usages":{"limit_5h":{"used_ratio":1},"limit_month_code":{"used_ratio":1,"used_ratio":0}}}`, nil},
		{"trailing JSON", `{"usages":{"limit_5h":{"used_ratio":0}}} null`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := parseKimiUsageDetail([]byte(tc.body))
			if tc.want == nil {
				if got != nil {
					t.Fatalf("unexpected detail = %+v", got)
				}
				return
			}
			kinds := []UsageWindowKind{UsageWindowFiveHour, UsageWindowWeekly, UsageWindowMonthly}
			if got == nil || len(got.Windows) != len(kinds) {
				t.Fatalf("detail = %+v", got)
			}
			for i, window := range got.Windows {
				if value := usageTestWindow(window); window.Kind != kinds[i] || value != tc.want[i] {
					t.Errorf("window %d = %s, want %s", i, value, tc.want[i])
				}
			}
		})
	}
}
