package provider

import (
	"math"
	"strings"
	"testing"
)

func TestKimiUsageDetail(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       []*float64
	}{
		{"number and string ratio", `{"usages":{"limit_5h":{"used_ratio":0.93},"limit_7d":{"used_ratio":"0.07"},"limit_month_total":{"used_ratio":0.25001}}}`, []*float64{new(93.0), new(7.0), new(25.001)}},
		{"exact range before float conversion", `{"usages":{"limit_5h":{"used_ratio":0},"limit_7d":{"used_ratio":"1.00000000000000000"},"limit_month_total":{"used_ratio":1.00000000000000001}}}`, []*float64{new(0.0), new(100.0), nil}},
		// The weekly ratio (1e-324) rounds to zero before scaling, but not after.
		// The monthly ratio (1e-326) would round to zero even after scaling.
		{"interior ratios never become exhausted or unused", `{"usages":{
			"limit_5h":{"used_ratio":"0.999999999999999999"},
			"limit_7d":{"used_ratio":0.` + strings.Repeat("0", 323) + `1},
			"limit_month_total":{"used_ratio":0.` + strings.Repeat("0", 325) + `1}
		}}`, []*float64{new(math.Nextafter(100, 0)), new(1e-322), new(math.SmallestNonzeroFloat64)}},
		{"either side of one percent left", `{"usages":{
			"limit_5h":{"used_ratio":0.990000000000000001},
			"limit_7d":{"used_ratio":"0.989999999999999999"},
			"limit_month_total":{"used_ratio":0.99}
		}}`, []*float64{new(math.Nextafter(99, 100)), new(math.Nextafter(99, 0)), new(99.0)}},
		{"invalid and missing siblings", `{"usages":{"limit_5h":{"used_ratio":"5e-1"},"limit_month_total":{"used_ratio":0.5},"limit_month_code":{"used_ratio":1}}}`, []*float64{nil, nil, new(50.0)}},
		{"no valid ratios", `{"usages":{"limit_5h":{"used_ratio":-0.01},"limit_7d":{"used_ratio":null},"limit_month_total":{"used_ratio":"1/2"}}}`, nil},
		{"missing envelope", `{"limit_5h":{"used_ratio":1}}`, nil},
		{"ignored breakdown cannot supply a reading", `{"usages":{"limit_month_code":{"used_ratio":1}},"boosterWallet":{"used_ratio":1}}`, nil},
		{"duplicate key in ignored breakdown", `{"usages":{"limit_5h":{"used_ratio":1},"limit_month_code":{"used_ratio":1,"used_ratio":0}}}`, nil},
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
				if window.Kind != kinds[i] || window.Unlimited {
					t.Errorf("window %d: expected limited window of kind %v, got %+v", i, kinds[i], window)
				}
				want := tc.want[i]
				if samePercent(window.Used, want) {
					continue
				}
				if window.Used == nil || want == nil {
					t.Errorf("window %d: available = %t, want %t", i, window.Used != nil, want != nil)
				} else {
					t.Errorf("window %d: used = %g, want %g", i, *window.Used, *want)
				}
			}
		})
	}
}
