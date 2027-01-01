package app

import (
	"context"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/config"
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
		rows := usageDetailRows(false, report.detail)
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
			if rows := usageDetailRows(false, report.detail); len(rows) != 1 || rows[0].text != tc.text {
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

func TestUsageCodexChinesePanel(t *testing.T) {
	const plan = "Fixture-Plan"
	allowed := true
	fiveHours := int64(5 * 60 * 60)
	report := usageReport{providerID: "openai-codex", codex: &provider.CodexUsageDetail{
		Plan: plan,
		RateLimit: &provider.CodexUsageRateLimit{
			Allowed: &allowed,
			Windows: []provider.CodexUsageWindow{{Name: "primary", UsedPercent: 25, WindowSeconds: &fiveHours}},
		},
	}}
	rows := report.panelRows(true)
	var text strings.Builder
	for _, row := range rows {
		text.WriteString(row.text)
		text.WriteByte('\n')
	}
	for _, want := range []string{"计划：" + plan, "5 小时", "剩余 75%"} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("Chinese Codex panel missing %q: %q", want, text.String())
		}
	}
}

func TestUsageCodexThroughREPL(t *testing.T) {
	for _, tc := range codexUsageCases {
		t.Run(tc.name, func(t *testing.T) {
			clearProviderAPIKeys(t)
			r := newCodexQuotaTestRuntime(t)
			t.Setenv("NO_COLOR", "1")
			r.quotaCheck = func(context.Context, string, time.Time) provider.QuotaUsageResult {
				return provider.QuotaUsageResult{Outcome: provider.QuotaUsageNoCredential}
			}
			var calls atomic.Int32
			r.usageDetailTransport = roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				calls.Add(1)
				if req.URL.String() != "https://chatgpt.com/backend-api/wham/usage" || req.Method != "GET" || req.Header.Get("Chatgpt-Account-Id") != "stored-account" || req.Header.Get("Authorization") != "Bearer synthetic-access" {
					t.Error("wrong Codex request")
				}
				return usageFixtureResponse(tc.body), nil
			})
			reports := make(chan usageReport, 1)
			r.usageObserved = func(report usageReport, presented bool) {
				if presented {
					reports <- report
				}
			}
			_, out, input, result := startLoginTestREPLSize(t, r, 160, 60)
			writeUsageKeys(t, input, "/usage openai-codex\r")
			waitAppOutput(t, out, "→ ✓ OpenAI Codex")
			report := waitUsageLookup(t, reports)
			if !report.usable() {
				t.Fatalf("Codex panel lookup failed: %s", report.reason)
			}
			waitAppOutput(t, out, tc.rows[0])
			if tc.name == "full" {
				// One key per detail row reaches the last page even at minimum height.
				writeUsageKeys(t, input, strings.Repeat("\x1b[6~", len(report.panelRows(false))))
			}
			waitAppOutput(t, out, tc.rows[len(tc.rows)-1])
			stopDetailTestREPL(t, input, result)
			text := out.String()
			if calls.Load() != 1 || strings.Contains(text, "private-") || strings.Contains(text, "stored-account") {
				t.Fatal("unsafe Codex report or wrong request count")
			}
			if tc.name == "full" && strings.Contains(text, "reset in 0 seconds") {
				t.Fatal("absolute reset also showed a relative reset")
			}
			for _, want := range tc.rows {
				if !strings.Contains(text, want) {
					t.Errorf("missing %q", want)
				}
			}
		})
	}
	t.Run("expired OAuth", func(t *testing.T) {
		clearProviderAPIKeys(t)
		r := newCodexQuotaTestRuntime(t)
		t.Setenv("OPENAI_API_KEY", "synthetic-decoy")
		r.quotaCheck = func(context.Context, string, time.Time) provider.QuotaUsageResult {
			return provider.QuotaUsageResult{Outcome: provider.QuotaUsageNoCredential}
		}
		path := filepath.Join(r.agentDir, "auth.json")
		before := codexQuotaOAuthEntry("synthetic-access", time.Unix(1, 0))
		writeAppFile(t, path, before)
		blocked := roundTripperFunc(func(*http.Request) (*http.Response, error) {
			t.Error("expired OAuth sent a request")
			return nil, io.ErrUnexpectedEOF
		})
		r.prov.(*provider.CodexClient).Auth.HTTP = &http.Client{Transport: blocked}
		r.usageDetailTransport = blocked
		_, out, input, result := startLoginTestREPLWidth(t, r, 160)
		writeUsageKeys(t, input, "/usage\r")
		waitAppOutput(t, out, "no usable credential.")
		waitAppOutput(t, out, "Accounts: no eligible accounts")
		stopDetailTestREPL(t, input, result)
		if after, err := os.ReadFile(path); err != nil || string(after) != before {
			t.Fatal("expired OAuth entry changed")
		}
	})
}

func TestUsageCodexRouteGuard(t *testing.T) {
	r := newCodexQuotaTestRuntime(t)
	client := r.prov.(*provider.CodexClient)
	client.Headers = map[string]string{"x-goog-api-key": ""}
	if _, refusal := r.usageCapture("openai-codex"); refusal == "" {
		t.Fatal("accepted installed auth override")
	}
	client.Headers = nil
	r.models.Providers["openai-codex"] = config.ProviderMeta{BaseURL: "https://proxy.example"}
	if _, refusal := r.usageCapture("openai-codex"); refusal == "" {
		t.Fatal("accepted stale installed route")
	}
	var routes usageRoutes
	if routes.model("openai-codex", config.ProviderMeta{}, config.ModelMeta{ID: "gpt-5.6-luna", API: "openai-codex-responses", BaseURL: codexQuotaBaseURL, APIKey: "synthetic-key"}) {
		t.Fatal("accepted configured model API key")
	}
}

func TestUsageCodexCredentialRecheck(t *testing.T) {
	for _, replace := range []bool{false, true} {
		dir := t.TempDir()
		c, ok := usageCaptureForModels(&config.ModelsFile{}, dir, "openai-codex")
		if !ok {
			t.Fatal("missing Codex capture")
		}
		before := codexQuotaOAuthEntry("synthetic-access", time.Now().Add(time.Hour))
		writeAppFile(t, c.authPath, before)
		calls := 0
		c.detailTransport = roundTripperFunc(func(*http.Request) (*http.Response, error) {
			calls++
			if replace {
				// Only the selected entry changes, not the access token, account or expiry.
				writeAppFile(t, c.authPath, strings.Replace(before, "synthetic-refresh", "rotated-refresh", 1))
			}
			return usageFixtureResponse(`{"rate_limit":{"secondary_window":{"used_percent":"61.5"}}}`), nil
		})
		got, reason := lookupUsage(context.Background(), c, time.Time{})
		if calls != 1 || got.Sample || got.Status != http.StatusOK || (replace && (reason != usageReasonChangedKey || got.Codex != nil)) || (!replace && (reason != "" || !got.Codex.Usable())) {
			t.Fatalf("secondary-only replacement=%t calls=%d reason=%s", replace, calls, reason)
		}
	}
}

func TestUsageCodexCancellationDiscardsResult(t *testing.T) {
	c, ok := usageCaptureForModels(&config.ModelsFile{}, t.TempDir(), "openai-codex")
	if !ok {
		t.Fatal("missing Codex capture")
	}
	writeAppFile(t, c.authPath, codexQuotaOAuthEntry("synthetic-access", time.Now().Add(time.Hour)))
	calls := 0
	c.detailTransport = roundTripperFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return usageFixtureResponse(`{"rate_limit":{"secondary_window":{"used_percent":"61.5"}}}`), nil
	})

	// Cancellation before the lookup sends nothing.
	before, cancel := context.WithCancel(context.Background())
	cancel()
	got, reason := lookupUsage(before, c, time.Time{})
	if calls != 0 || reason != usageReasonTimeout || got.Codex != nil {
		t.Fatalf("canceled before lookup: calls=%d reason=%s", calls, reason)
	}

	// Cancellation after a usable response keeps the sent request but publishes nothing.
	after, cancel := context.WithCancel(context.Background())
	c.refresh = func(context.Context) (usageCapture, usageReason) { cancel(); return c, "" }
	got, reason = lookupUsage(after, c, time.Time{})
	if calls != 1 || reason != usageReasonTimeout || got.Codex != nil || got.Sample {
		t.Fatalf("canceled after fetch: calls=%d reason=%s sample=%t", calls, reason, got.Sample)
	}
}
