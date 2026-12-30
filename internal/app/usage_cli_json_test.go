package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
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
		clockCalls = 0
		err, stdout, stderr := run("zai", zaiWeeklyOnlySample(40), "")
		if err != nil || stderr != "" || clockCalls != 1 {
			t.Fatal("weekly-only lookup failed")
		}
		assertUsageProvider(t, stdout, "zai", `{"name":"Z.AI","status":"ok","windows":[{"name":"weekly","remainingPercent":60}]}`)
	})
	deepSeekSample := deepSeekBalanceSample(time.Now())
	unavailable := false
	for _, tc := range []struct {
		name       string
		balance    provider.QuotaUsageResult
		replaceKey bool
		want       string
		wantText   string
	}{
		{
			name:    "DeepSeek balances",
			balance: deepSeekSample,
			want:    `{"name":"DeepSeek","status":"ok","balances":[{"currency":"CNY","total":"0.00","granted":"0.00"},{"currency":"USD","total":"1.23","toppedUp":"1.00"}]}`,
		},
		{
			name:     "DeepSeek false and money strings",
			balance:  provider.QuotaUsageResult{Outcome: provider.QuotaUsageSupported, Status: http.StatusOK, Balance: &provider.DeepSeekBalance{Available: &unavailable, Balances: []provider.DeepSeekCurrencyBalance{{Currency: "USD", Total: "10.01", Granted: "0.00", ToppedUp: "10.01"}}}},
			want:     `{"name":"DeepSeek","status":"ok","available":false,"balances":[{"currency":"USD","total":"10.01","granted":"0.00","toppedUp":"10.01"}]}`,
			wantText: "DeepSeek\n  Account unavailable\n  Balance: USD 10.01\n    Granted: USD 0.00\n    Topped up: USD 10.01\n",
		},
		{
			name:     "unavailable without amounts",
			balance:  provider.QuotaUsageResult{Outcome: provider.QuotaUsageSupported, Status: http.StatusOK, Balance: &provider.DeepSeekBalance{Available: &unavailable}},
			want:     `{"name":"DeepSeek","status":"ok","available":false}`,
			wantText: "DeepSeek\n  Account unavailable\n",
		},
		{
			name:       "DeepSeek stored key replaced during fetch",
			balance:    deepSeekSample,
			replaceKey: true,
			want:       `{"name":"DeepSeek","status":"error","code":"no_credential"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout := runDeepSeekUsageCLIFixture(t, []string{"--provider", "DeepSeek", "--json"}, tc.balance, tc.replaceKey)
			assertUsageProvider(t, stdout, "deepseek", tc.want)
			if tc.wantText != "" {
				text := runDeepSeekUsageCLIFixture(t, []string{"--provider", "DeepSeek"}, tc.balance, false)
				if text != tc.wantText {
					t.Fatalf("text output = %q, want %q", text, tc.wantText)
				}
			}
		})
	}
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
	stdout := runDeepSeekUsageCLIFixture(t, []string{"--provider", "deepseek"}, deepSeekBalanceSample(time.Now()), false)
	const want = "DeepSeek\n  Balance: CNY 0.00\n    Granted: CNY 0.00\n  Balance: USD 1.23\n    Topped up: USD 1.00\n"
	if stdout != want {
		t.Fatalf("text output = %q, want %q", stdout, want)
	}
}

func runDeepSeekUsageCLIFixture(t *testing.T, args []string, balance provider.QuotaUsageResult, replaceKey bool) string {
	t.Helper()
	clearProviderAPIKeys(t)
	agentDir := t.TempDir()
	authPath := filepath.Join(agentDir, "auth.json")
	var wantAuth string
	writeAuth := func(key string) {
		t.Helper()
		wantAuth = `{"deepseek":{"type":"api_key","key":"` + key + `"}}`
		writeAppFile(t, authPath, wantAuth)
	}
	writeAuth(deepSeekUsageKey)
	var stdout, stderr bytes.Buffer
	calls := 0
	err := runUsageCLI(args, &stdout, &stderr, agentDir, config.LoadModels,
		func(ctx context.Context, capture usageCapture, notBefore time.Time) (provider.QuotaUsageResult, usageReason) {
			capture.checkBalance = func(_ context.Context, key string, _ time.Time) provider.QuotaUsageResult {
				calls++
				if key != deepSeekUsageKey {
					t.Fatal("balance lookup used the wrong key")
				}
				if replaceKey {
					writeAuth("synthetic-deepseek-replacement")
				}
				return balance
			}
			return lookupUsage(ctx, capture, notBefore)
		})
	if replaceKey {
		if code, ok := UsageCLIExitCode(err); !ok || code != 1 {
			t.Fatalf("exit = %v, want usage exit 1; stdout=%q stderr=%q", err, stdout.String(), stderr.String())
		}
	} else if err != nil {
		t.Fatalf("runUsageCLI error = %v; stdout=%q stderr=%q", err, stdout.String(), stderr.String())
	}
	if calls != 1 || stderr.Len() != 0 {
		t.Fatalf("calls = %d, stderr = %q", calls, stderr.String())
	}
	if got, err := os.ReadFile(authPath); err != nil || string(got) != wantAuth {
		t.Fatalf("synthetic auth fixture changed unexpectedly: %v", err)
	}
	if entries, err := os.ReadDir(agentDir); err != nil || len(entries) != 1 || entries[0].Name() != "auth.json" {
		t.Fatalf("unexpected profile artifacts: %v, err=%v", entries, err)
	}
	return stdout.String()
}
