package app

import (
	"io"
	"math"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/provider"
)

func stopDetailTestREPL(t *testing.T, input *os.File, result <-chan error) {
	t.Helper()
	writeUsageKeys(t, input, "\x03")
	writeUsageKeys(t, input, "/quit\r")
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("REPL did not exit")
	}
}

func usageFixtureResponse(body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestUsageDetailReporting(t *testing.T) {
	t.Run("missing first window preserves later readings in order", func(t *testing.T) {
		weekly, monthly := 99.0, 12.5
		detail := &provider.UsageDetail{
			Windows: []provider.UsageWindow{
				{Kind: provider.UsageWindowRolling},
				{Kind: provider.UsageWindowWeekly, Used: &weekly},
				{Kind: provider.UsageWindowMonthly, Used: &monthly},
			},
			LimitReached: true,
		}
		report := usageReportFromResult("opencode-go", provider.QuotaUsageResult{Detail: detail}, "")
		if !report.usable() || report.detail == nil || report.reason != "" {
			t.Fatalf("usable detail was not preserved: %+v", report)
		}
		rows := usageDetailRows(report.detail)
		want := []string{"Rolling  unavailable", "Weekly   1% left", "Monthly  87% left", "Limit reached"}
		if len(rows) != len(want) {
			t.Fatalf("rows = %+v, want %q", rows, want)
		}
		for i, text := range want {
			if rows[i].text != text {
				t.Errorf("row %d = %q, want %q", i, rows[i].text, text)
			}
		}
		windows := usageCLIJSONWindows(report.detail.Windows)
		if len(windows) != 2 || windows[0].Name != "weekly" || windows[1].Name != "monthly" {
			t.Fatalf("expected only weekly and monthly windows in order: %+v", windows)
		}
		for i, remaining := range []float64{1, 87.5} {
			if got := windows[i].RemainingPercent; got == nil || *got != remaining {
				t.Errorf("wrong or missing %s remainder, want %g", windows[i].Name, remaining)
			}
		}
	})

	for _, tc := range []struct {
		name      string
		kind      provider.UsageWindowKind
		used      float64
		text      string
		jsonName  string
		remaining float64
	}{
		{"unused", provider.UsageWindowFiveHour, 0, "5 hour   100% left", "five_hour", 100},
		{"tiny positive usage", provider.UsageWindowFiveHour, 1e-15, "5 hour   99% left", "five_hour", math.Nextafter(100, 0)},
		{"just below one used", provider.UsageWindowRolling, math.Nextafter(1, 0), "Rolling  99% left", "rolling", 99},
		{"just above one used", provider.UsageWindowRolling, math.Nextafter(1, 2), "Rolling  98% left", "rolling", math.Nextafter(99, 0)},
		{"exhausted without limit flag", provider.UsageWindowMonthly, 100, "Monthly  0% left", "monthly", 0},
		{"less than one left", provider.UsageWindowMonthly, 99.999, "Monthly  <1% left", "monthly", 0.001},
	} {
		t.Run(tc.name, func(t *testing.T) {
			used := tc.used
			detail := &provider.UsageDetail{Windows: []provider.UsageWindow{{Kind: tc.kind, Used: &used}}}
			report := usageReportFromResult("opencode-go", provider.QuotaUsageResult{Detail: detail}, "")
			if !report.usable() || report.detail == nil || report.reason != "" {
				t.Fatalf("usable detail was not preserved: %+v", report)
			}
			if rows := usageDetailRows(report.detail); len(rows) != 1 || rows[0].text != tc.text {
				t.Errorf("rows = %+v, want only %q", rows, tc.text)
			}
			windows := usageCLIJSONWindows(report.detail.Windows)
			if len(windows) != 1 || windows[0].Name != tc.jsonName || windows[0].RemainingPercent == nil {
				t.Fatalf("expected only the %s window with a percentage: %+v", tc.jsonName, windows)
			}
			if used != tc.used {
				t.Errorf("reporting changed the provider reading from %g to %g", tc.used, used)
			}
			got := *windows[0].RemainingPercent
			matches := got == tc.remaining
			// Allow subtraction noise for sub-percent remainders, never zero.
			if tc.remaining > 0 && tc.remaining < 1 {
				matches = got > 0 && math.Abs(got-tc.remaining) <= 1e-10
			}
			if !matches {
				t.Errorf("JSON remaining = %g, want %g", got, tc.remaining)
			}
		})
	}

	t.Run("credential change discards a usable detail", func(t *testing.T) {
		used := 12.5
		detail := &provider.UsageDetail{Windows: []provider.UsageWindow{{Kind: provider.UsageWindowRolling, Used: &used}}}
		report := usageReportFromResult("opencode-go", provider.QuotaUsageResult{Detail: detail}, usageReasonChangedKey)
		if report.usable() || report.detail != nil || report.reason != usageReasonChangedKey {
			t.Fatalf("credential change did not suppress the reading: %+v", report)
		}
	})

	t.Run("limit flag alone is not a reading", func(t *testing.T) {
		detail := &provider.UsageDetail{
			Windows:      []provider.UsageWindow{{Kind: provider.UsageWindowRolling}},
			LimitReached: true,
		}
		report := usageReportFromResult("opencode-go", provider.QuotaUsageResult{Detail: detail}, "")
		if report.usable() || report.detail != nil || report.reason != usageReasonUnreadable {
			t.Fatalf("accepted a detail without a usable window: %+v", report)
		}
	})

	t.Run("only Z.AI uses a footer sample as a five-hour reading", func(t *testing.T) {
		sample := provider.QuotaUsageResult{Sample: true, UsedPercent: 25}
		report := usageReportFromResult("opencode-go", sample, "")
		if report.usable() || report.reason != usageReasonUnreadable {
			t.Fatalf("footer sample became a detail: %+v", report)
		}

		report = usageReportFromResult("zai", sample, "")
		if !report.usable() {
			t.Fatal("Z.AI rejected a legacy footer sample")
		}
		var out strings.Builder
		if err := writeUsageCLIText(&out, report); err != nil {
			t.Fatal(err)
		}
		const want = "Z.AI\n  5 hour   75% left\n  Weekly   unavailable\n"
		if out.String() != want {
			t.Errorf("Z.AI text = %q, want %q", out.String(), want)
		}
	})
}
