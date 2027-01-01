package provider

import (
	"strconv"
	"testing"
)

func TestMiniMaxUsageDetail(t *testing.T) {
	for _, tc := range []struct {
		name, body       string
		fiveHour, weekly string
		lowest           bool
	}{
		// Weekly falls back to counts. Scaling the remaining count by 100 exceeds uint64.
		{"percent before counts and integer fallback", `{"model_remains":[{
			"model_name":"general",
			"current_interval_remaining_percent":"27.5","current_interval_total_count":10,"current_interval_usage_count":9,
			"current_weekly_remaining_percent":101,"current_weekly_total_count":8000000000000000000,"current_weekly_usage_count":3000000000000000000
		}]}`, "72.5", "62.5", false},
		{"unlimited belongs to one window", `{"base_resp":{"status_code":0},"model_remains":[{"model_name":"general","current_interval_status":3,"current_interval_remaining_percent":12,"current_weekly_status":"3","current_weekly_remaining_percent":20}]}`, "unlimited", "80", false},
		{"first usable general wins", `{"model_remains":[{"model_name":"other","current_interval_remaining_percent":0},{"model_name":"general","current_interval_remaining_percent":60},{"model_name":"general","current_interval_remaining_percent":40}]}`, "40", "unavailable", false},
		{"fallback keeps both windows from the first tied model", `{"model_remains":[
			{"current_interval_remaining_percent":40},
			{"current_interval_remaining_percent":90,"current_weekly_remaining_percent":20},
			{"current_interval_remaining_percent":20}
		]}`, "10", "80", true},
		{"unused limited window outranks unlimited", `{"model_remains":[
			{"current_interval_status":3},
			{"current_weekly_total_count":9223372036854775807,"current_weekly_usage_count":9223372036854775807}
		]}`, "unavailable", "0", true},
		{"small positive remaining percent and one remaining request", `{"model_remains":[{"model_name":"general","current_interval_remaining_percent":0.001,"current_weekly_total_count":9223372036854775807,"current_weekly_usage_count":1}]}`, "99.999", "positive remainder", false},
		{"unlimited-only fallback", `{"model_remains":[{"current_weekly_status":3}]}`, "unavailable", "unlimited", true},
		{"not in plan even when named general", `{"model_remains":[{"model_name":"general","current_interval_status":3,"current_interval_total_count":0,"current_weekly_status":3,"current_weekly_total_count":0},{"current_interval_remaining_percent":40}]}`, "60", "unavailable", true},
		{"null total is not explicit zero", `{"model_remains":[{"model_name":"general","current_interval_status":3,"current_interval_total_count":null,"current_weekly_status":3,"current_weekly_total_count":0}]}`, "unlimited", "unlimited", false},
		{"invalid counts and no usable rows", `{"model_remains":[null,{"current_interval_total_count":5e0,"current_interval_usage_count":1,"current_weekly_total_count":5,"current_weekly_usage_count":6}]}`, "", "", false},
		{"null status envelope", `{"base_resp":null,"model_remains":[{"current_interval_status":3}]}`, "", "", false},
		{"missing status code", `{"base_resp":{},"model_remains":[{"current_interval_status":3}]}`, "", "", false},
		{"string status code", `{"base_resp":{"status_code":"0"},"model_remains":[{"current_interval_status":3}]}`, "", "", false},
		{"nonzero status code", `{"base_resp":{"status_code":1},"model_remains":[{"current_interval_status":3}]}`, "", "", false},
		{"duplicate keys", `{"model_remains":[{"current_interval_status":3,"current_interval_status":3}]}`, "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := parseMiniMaxUsageDetail([]byte(tc.body))
			if tc.fiveHour == "" {
				if got != nil {
					t.Fatalf("unusable body returned %+v", got)
				}
				return
			}
			if got == nil || got.LowestModel != tc.lowest || len(got.Windows) != 2 {
				t.Fatalf("detail = %+v", got)
			}
			for i, want := range []string{tc.fiveHour, tc.weekly} {
				window := got.Windows[i]
				kind := []UsageWindowKind{UsageWindowFiveHour, UsageWindowWeekly}[i]
				if value := usageTestWindow(window); window.Kind != kind || value != want {
					t.Errorf("window %d: kind %v, value %s; want kind %v, value %s", i, window.Kind, value, kind, want)
				}
			}
		})
	}
}

func TestMiniMaxUsageDetailBelowOnePercent(t *testing.T) {
	// Both windows have just under 1% left. Rounding either to 1% would
	// overstate the balance. Rounding both would select the first model.
	detail := parseMiniMaxUsageDetail([]byte(`{"model_remains":[
		{"current_interval_remaining_percent":1},
		{"current_interval_remaining_percent":0.999999999999999,
		 "current_weekly_total_count":1000000000000000000,
		 "current_weekly_usage_count":9999999999999999}
	]}`))
	if detail == nil || len(detail.Windows) != 2 || !detail.LowestModel {
		t.Fatal("missing fallback windows")
	}
	for _, window := range detail.Windows {
		if window.Used == nil || window.Unlimited {
			t.Fatalf("window %v: missing limited reading", window.Kind)
		}
		// Allow subtraction noise, but never round up to a full percent.
		if left := 100 - *window.Used; !(left < 1 && left > 1-1e-10) {
			t.Errorf("window %v: %g%% remaining, want just under 1%%", window.Kind, left)
		}
	}
}

func TestMiniMaxUsageDetailExhaustedCounts(t *testing.T) {
	// Multiplying these large totals by 100 in float64 rounds in opposite
	// directions. Neither window has a request left.
	detail := parseMiniMaxUsageDetail([]byte(`{"model_remains":[{
		"current_interval_total_count":13510798882111492,"current_interval_usage_count":0,
		"current_weekly_total_count":13510798882111502,"current_weekly_usage_count":0
	}]}`))
	if detail == nil || len(detail.Windows) != 2 {
		t.Fatal("missing exhausted windows")
	}
	for _, window := range detail.Windows {
		if window.Used == nil || window.Unlimited {
			t.Fatal("expected a limited window")
		}
		if *window.Used != 100 {
			t.Errorf("remaining = %g, want 0", 100-*window.Used)
		}
	}
}

func usageTestWindow(window UsageWindow) string {
	if window.Unlimited {
		if window.Used != nil {
			return "invalid: unlimited with a percentage"
		}
		return "unlimited"
	}
	if window.Used == nil {
		return "unavailable"
	}
	// One request left at the maximum total must not round to exhaustion.
	if left := 100 - *window.Used; left > 0 && left < 1e-10 {
		return "positive remainder"
	}
	return strconv.FormatFloat(*window.Used, 'g', -1, 64)
}
