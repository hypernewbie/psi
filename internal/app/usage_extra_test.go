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
	for _, tc := range []struct {
		name      string
		kind      provider.UsageWindowKind
		used      float64
		text      string
		jsonName  string
		remaining float64
	}{
		{"unused", provider.UsageWindowFiveHour, 0, "5 hour   100% left", "five_hour", 100},
		{"fractional", provider.UsageWindowRolling, 12.5, "Rolling  87% left", "rolling", 87.5},
		{"one left", provider.UsageWindowWeekly, 99, "Weekly   1% left", "weekly", 1},
		{"exhausted", provider.UsageWindowMonthly, 100, "Monthly  0% left", "monthly", 0},
		{"less than one left", provider.UsageWindowMonthly, 99.999, "Monthly  <1% left", "monthly", 0.001},
	} {
		t.Run(tc.name, func(t *testing.T) {
			missingKind, missingText := provider.UsageWindowRolling, "Rolling  unavailable"
			if tc.kind == missingKind {
				missingKind, missingText = provider.UsageWindowWeekly, "Weekly   unavailable"
			}
			detail := &provider.UsageDetail{
				Windows:      []provider.UsageWindow{{Kind: tc.kind, Used: &tc.used}, {Kind: missingKind}},
				LimitReached: tc.used == 100,
			}
			report := usageReportFromResult("opencode-go", provider.QuotaUsageResult{Detail: detail}, "")
			if !report.usable() || report.detail == nil || report.reason != "" {
				t.Fatalf("usable detail was not preserved: %+v", report)
			}
			wantRows := []string{tc.text, missingText}
			if tc.used == 100 {
				wantRows = append(wantRows, "Limit reached")
			}
			rows := usageDetailRows(report.detail)
			if len(rows) != len(wantRows) {
				t.Fatalf("rows = %+v, want %q", rows, wantRows)
			}
			for i, want := range wantRows {
				if rows[i].text != want {
					t.Errorf("row %d = %q, want %q", i, rows[i].text, want)
				}
			}
			windows := usageCLIJSONWindows(report.detail.Windows)
			if len(windows) != 1 || windows[0].Name != tc.jsonName || windows[0].RemainingPercent == nil {
				t.Fatalf("expected only the %s window with a percentage: %+v", tc.jsonName, windows)
			}
			got := *windows[0].RemainingPercent
			if tc.remaining == 0.001 {
				// Subtracting a fractional percentage can introduce rounding noise.
				if got > 0 && math.Abs(got-tc.remaining) <= 1e-10 {
					return
				}
			} else if got == tc.remaining {
				return
			}
			t.Errorf("JSON remaining = %g, want %g", got, tc.remaining)
		})
	}

	t.Run("footer sample is not a detail", func(t *testing.T) {
		report := usageReportFromResult("opencode-go", provider.QuotaUsageResult{Sample: true}, "")
		if report.usable() || report.reason != usageReasonUnreadable {
			t.Fatalf("footer sample became a detail: %+v", report)
		}
	})
}
