package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
)

func TestCLIUsageJSONReports(t *testing.T) {
	fixedTime := time.Date(2026, 7, 8, 10, 11, 12, 0, time.FixedZone("test", -7*60*60))
	clockCalls := 0
	run := func(providerID string, result provider.QuotaUsageResult, reason usageReason) (error, string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		err := runUsageCLIWithContext([]string{"--provider", providerID, "--json"}, &stdout, &stderr, t.TempDir(),
			func(string) (*config.ModelsFile, error) { return &config.ModelsFile{}, nil },
			func(context.Context, usageCapture, time.Time) (provider.QuotaUsageResult, usageReason) {
				return result, reason
			},
			func() time.Time { clockCalls++; return fixedTime }, context.Background())
		return err, stdout.String(), stderr.String()
	}
	t.Run("Z.AI zero and fractional readings", func(t *testing.T) {
		zero, almostEmpty := 0.0, 99.25
		result := provider.QuotaUsageResult{Outcome: provider.QuotaUsageSupported, Status: http.StatusOK, Plan: &provider.PlanWindows{FiveHour: &zero, Weekly: &almostEmpty}}
		clockCalls = 0
		err, stdout, stderr := run("ZAI", result, "")
		if err != nil || stderr != "" || clockCalls != 1 {
			t.Fatalf("error=%v stderr=%q clockCalls=%d", err, stderr, clockCalls)
		}
		if !strings.Contains(stdout, `"checkedAt":"2026-07-08T17:11:12Z"`) {
			t.Fatal("incorrect UTC timestamp")
		}
		assertUsageProvider(t, stdout, "zai", `{"name":"Z.AI","status":"ok","windows":[{"name":"five_hour","remainingPercent":100},{"name":"weekly","remainingPercent":0.75}]}`)
	})
	t.Run("missing window is omitted, not encoded as zero", func(t *testing.T) {
		weekly := 40.0
		result := provider.QuotaUsageResult{Outcome: provider.QuotaUsageSupported, Status: http.StatusOK, Plan: &provider.PlanWindows{Weekly: &weekly}}
		clockCalls = 0
		err, stdout, stderr := run("zai", result, "")
		if err != nil || stderr != "" || clockCalls != 1 {
			t.Fatal("weekly-only lookup failed")
		}
		assertUsageProvider(t, stdout, "zai", `{"name":"Z.AI","status":"ok","windows":[{"name":"weekly","remainingPercent":60}]}`)
	})
	t.Run("DeepSeek false and money strings", func(t *testing.T) {
		unavailable := false
		result := provider.QuotaUsageResult{Outcome: provider.QuotaUsageSupported, Status: http.StatusOK, Balance: &provider.DeepSeekBalance{Available: &unavailable, Balances: []provider.DeepSeekCurrencyBalance{{Currency: "USD", Total: "10.01", Granted: "0.00", ToppedUp: "10.01"}}}}
		clockCalls = 0
		err, stdout, stderr := run("DeepSeek", result, "")
		if err != nil || stderr != "" || clockCalls != 1 {
			t.Fatalf("error=%v stderr=%q clockCalls=%d", err, stderr, clockCalls)
		}
		assertUsageProvider(t, stdout, "deepseek", `{"name":"DeepSeek","status":"ok","available":false,"balances":[{"currency":"USD","total":"10.01","granted":"0.00","toppedUp":"10.01"}]}`)
	})
	t.Run("unavailable without amounts", func(t *testing.T) {
		available := false
		err, stdout, stderr := run("deepseek", provider.QuotaUsageResult{Balance: &provider.DeepSeekBalance{Available: &available}}, "")
		if err != nil || stderr != "" {
			t.Fatal("unavailable reading failed")
		}
		assertUsageProvider(t, stdout, "deepseek", `{"name":"DeepSeek","status":"ok","available":false}`)
	})
	t.Run("failure is one canonical report", func(t *testing.T) {
		result := provider.QuotaUsageResult{Outcome: provider.QuotaUsageTemporarilyUnavailable, Status: http.StatusTooManyRequests}
		clockCalls = 0
		err, stdout, stderr := run("ZAI", result, usageReasonRateLimited)
		if code, ok := UsageCLIExitCode(err); !ok || code != 1 || stderr != "" || clockCalls != 1 {
			t.Fatalf("exit=%v stderr=%q", err, stderr)
		}
		assertUsageProvider(t, stdout, "zai", `{"name":"Z.AI","status":"error","code":"rate_limited"}`)
	})
}

// Decode by public key, independent of the production JSON tags.
func decodeUsageProvider(t *testing.T, text, id string) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(text))
	var doc map[string]any
	if err := decoder.Decode(&doc); err != nil || decoder.Decode(new(any)) != io.EOF {
		t.Fatal("expected one usage document")
	}
	checked, _ := doc["checkedAt"].(string)
	if _, err := time.Parse(time.RFC3339, checked); err != nil || !strings.HasSuffix(checked, "Z") || len(doc) != 3 || doc["schemaVersion"] != float64(1) {
		t.Fatal("invalid usage envelope")
	}
	providers, _ := doc["providers"].(map[string]any)
	result, _ := providers[id].(map[string]any)
	if len(providers) != 1 || result == nil {
		t.Fatalf("expected only %s", id)
	}
	return result
}

func assertUsageProvider(t *testing.T, text, id, expected string) {
	t.Helper()
	got := decodeUsageProvider(t, text, id)
	var want map[string]any
	if err := json.Unmarshal([]byte(expected), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected %s report: got %v, want %v", id, got, want)
	}
}

func TestCLIUsageJSONErrorCodes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result provider.QuotaUsageResult
		reason usageReason
		want   string
	}{
		{"401", provider.QuotaUsageResult{Status: 401}, usageReasonRejectedKey, "rejected"},
		{"403", provider.QuotaUsageResult{Status: 403}, usageReasonRejectedKey, "rejected"},
		{"408 overrides panel class", provider.QuotaUsageResult{Status: 408, Outcome: provider.QuotaUsageTemporarilyUnavailable}, usageReasonTransient, "timeout"},
		{"429", provider.QuotaUsageResult{Status: 429}, usageReasonRateLimited, "rate_limited"},
		{"503", provider.QuotaUsageResult{Status: 503, Outcome: provider.QuotaUsageTemporarilyUnavailable}, usageReasonTransient, "transient"},
		{"dial failure", provider.QuotaUsageResult{Outcome: provider.QuotaUsageTemporarilyUnavailable}, usageReasonTransient, "transient"},
		{"body read failure", provider.QuotaUsageResult{Status: 200, Outcome: provider.QuotaUsageTemporarilyUnavailable}, usageReasonTransient, "transient"},
		{"unsupported status zero is not network", provider.QuotaUsageResult{Outcome: provider.QuotaUsageUnsupported}, usageReasonTransient, "unreadable"},
		{"invalid config or payload", provider.QuotaUsageResult{Status: 200}, usageReasonUnreadable, "unreadable"},
		{"changed key", provider.QuotaUsageResult{}, usageReasonChangedKey, "no_credential"},
		{"missing key", provider.QuotaUsageResult{Outcome: provider.QuotaUsageNoCredential}, usageReasonNoCredential, "no_credential"},
		{"busy auth", provider.QuotaUsageResult{}, usageReasonAuthBusy, "auth_busy"},
		{"ineligible", provider.QuotaUsageResult{}, usageReasonIneligible, "ineligible"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := usageCLIErrorCode(tc.result, tc.reason, context.Background()); got != tc.want {
				t.Fatalf("code=%q want=%q", got, tc.want)
			}
		})
	}
}

func TestCLIUsageJSONCanceledLookupWins(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	used := 25.0
	var stdout, stderr bytes.Buffer
	err := runUsageCLIWithContext([]string{"--provider", "zai", "--json"}, &stdout, &stderr, t.TempDir(),
		func(string) (*config.ModelsFile, error) { return &config.ModelsFile{}, nil },
		func(context.Context, usageCapture, time.Time) (provider.QuotaUsageResult, usageReason) {
			cancel()
			return provider.QuotaUsageResult{Outcome: provider.QuotaUsageSupported, Status: 429, Sample: true, Plan: &provider.PlanWindows{FiveHour: &used}}, ""
		}, time.Now, parent)
	if code, ok := UsageCLIExitCode(err); !ok || code != 1 || stderr.Len() != 0 {
		t.Fatalf("exit=%v stderr=%q", err, stderr.String())
	}
	assertUsageProvider(t, stdout.String(), "zai", `{"name":"Z.AI","status":"error","code":"timeout"}`)
}

type cliUsageFailWriter struct{ calls int }

func (w *cliUsageFailWriter) Write([]byte) (int, error) {
	w.calls++
	return 0, errors.New("private writer canary")
}

func TestCLIUsageJSONWriterAndConfigFailuresAreSanitized(t *testing.T) {
	for _, args := range [][]string{{"--invalid"}, {"--provider", "zai"}} {
		failed := &cliUsageFailWriter{}
		err := runUsageCLI(args, io.Discard, failed, t.TempDir(), func(string) (*config.ModelsFile, error) { return nil, errors.New("invalid configuration") }, nil)
		if code, ok := UsageCLIExitCode(err); !ok || code != 1 || failed.calls != 1 {
			t.Fatalf("args=%v exit=%v stderr attempts=%d", args, err, failed.calls)
		}
	}
	used := 10.0
	result := provider.QuotaUsageResult{Outcome: provider.QuotaUsageSupported, Status: 200, Plan: &provider.PlanWindows{FiveHour: &used}}
	stdout := &cliUsageFailWriter{}
	var stderr bytes.Buffer
	err := runUsageCLI([]string{"--provider", "zai", "--json"}, stdout, &stderr, t.TempDir(),
		func(string) (*config.ModelsFile, error) { return &config.ModelsFile{}, nil },
		func(context.Context, usageCapture, time.Time) (provider.QuotaUsageResult, usageReason) {
			return result, ""
		})
	if code, ok := UsageCLIExitCode(err); !ok || code != 1 || stdout.calls != 1 || stderr.String() != "psi usage: output failed\n" || strings.Contains(stderr.String(), "canary") {
		t.Fatalf("writer exit=%v calls=%d stderr=%q", err, stdout.calls, stderr.String())
	}
	var output bytes.Buffer
	stderr.Reset()
	err = runUsageCLI([]string{"--provider", "zai", "--json"}, &output, &stderr, t.TempDir(),
		func(string) (*config.ModelsFile, error) { return nil, errors.New("private path and key canary") }, nil)
	if code, ok := UsageCLIExitCode(err); !ok || code != 1 || stderr.Len() != 0 || strings.Contains(output.String(), "canary") {
		t.Fatalf("config exit=%v output=%q stderr=%q", err, output.String(), stderr.String())
	}
	assertUsageProvider(t, output.String(), "zai", `{"name":"Z.AI","status":"error","code":"unreadable"}`)
}

func TestCLIUsageDeepSeekText(t *testing.T) {
	unavailable := false
	result := provider.QuotaUsageResult{Outcome: provider.QuotaUsageSupported, Status: 200, Balance: &provider.DeepSeekBalance{Available: &unavailable, Balances: []provider.DeepSeekCurrencyBalance{{Currency: "USD", Total: "1.25"}}}}
	var stdout, stderr bytes.Buffer
	err := runUsageCLI([]string{"--provider", "deepseek"}, &stdout, &stderr, t.TempDir(),
		func(string) (*config.ModelsFile, error) { return &config.ModelsFile{}, nil },
		func(context.Context, usageCapture, time.Time) (provider.QuotaUsageResult, usageReason) {
			return result, ""
		})
	if err != nil || stderr.Len() != 0 || !strings.Contains(stdout.String(), "Account unavailable") || !strings.Contains(stdout.String(), "Balance: USD 1.25") {
		t.Fatalf("text error=%v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
	}
}
