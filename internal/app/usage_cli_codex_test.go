package app

import (
	"bytes"
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
)

const codexFullUsage = `{
 "plan_type":"plus","rate_limit":{"allowed":false,"limit_reached":false,
 "primary_window":{"used_percent":"0","limit_window_seconds":18000,"reset_after_seconds":0,"reset_at":1800000000},
 "secondary_window":{"used_percent":99.5,"limit_window_seconds":604800}},
 "credits":{"has_credits":false,"unlimited":false,"balance":0},
 "spend_control":{"reached":false,"individual_limit":{"limit":"20","used":"0","remaining":"20","used_percent":0,"remaining_percent":100,"reset_after_seconds":0,"reset_at":1800000000,"source":"private-source"}},
 "additional_rate_limits":[{"limit_name":"private-label","metered_feature":"private-feature","rate_limit":{"allowed":true,"limit_reached":false,"primary_window":{"used_percent":"25"}}}],
 "rate_limit_reached_type":{"type":"workspace_member_credits_depleted"}}`

var codexUsageCases = []struct {
	name, body, expected string
	rows                 []string
}{
	{"full", codexFullUsage, `{
 "name":"OpenAI Codex","status":"ok","plan":"plus",
 "rateLimit":{"allowed":false,"limitReached":false,"windows":[
 {"name":"primary","remainingPercent":100,"windowSeconds":18000,"resetAfterSeconds":0,"resetAt":"2027-01-15T08:00:00Z"},
 {"name":"secondary","remainingPercent":0.5,"windowSeconds":604800}]},
 "credits":{"hasCredits":false,"unlimited":false,"balance":"0.00"},
 "spendControl":{"reached":false,"individualLimit":{"limit":"20.00","used":"0.00","remaining":"20.00","usedPercent":0,"remainingPercent":100,"resetAfterSeconds":0,"resetAt":"2027-01-15T08:00:00Z"}},
 "additionalRateLimits":[{"rateLimit":{"allowed":true,"limitReached":false,"windows":[{"name":"primary","remainingPercent":75}]}}],
 "rateLimitReachedType":"workspace_member_credits_depleted"}`,
		[]string{"Plan: plus", "Rate limit: blocked", "Limit not reached", "5 hour", "100% left", "reset 2027-01-15T08:00:00Z", "Weekly", "<1% left", "Credits: none", "Spend control: not reached", "Individual limit remaining: 20.00", "Additional limit 1", "Workspace member credits depleted"}},
	{"limited credits", `{"credits":{"unlimited":false}}`, `{"name":"OpenAI Codex","status":"ok","credits":{"unlimited":false}}`, []string{"Credits unlimited: no"}},
	{"used", `{"spend_control":{"individual_limit":{"used":"1.2"}}}`, `{"name":"OpenAI Codex","status":"ok","spendControl":{"individualLimit":{"used":"1.20"}}}`, []string{"Individual limit used: 1.20"}},
	{"limit", `{"spend_control":{"individual_limit":{"limit":"0"}}}`, `{"name":"OpenAI Codex","status":"ok","spendControl":{"individualLimit":{"limit":"0.00"}}}`, []string{"Individual limit: 0.00"}},
	{"used percent", `{"spend_control":{"individual_limit":{"used_percent":0}}}`, `{"name":"OpenAI Codex","status":"ok","spendControl":{"individualLimit":{"usedPercent":0}}}`, []string{"Individual limit used: 0%"}},
	{"primary reset after zero", `{"rate_limit":{"primary_window":{"used_percent":25,"reset_after_seconds":0}}}`, `{"name":"OpenAI Codex","status":"ok","rateLimit":{"windows":[{"name":"primary","remainingPercent":75,"resetAfterSeconds":0}]}}`, []string{"Primary reset in 0 seconds", "75% left"}},
	{"equal duration labels", `{"rate_limit":{"primary_window":{"used_percent":25,"limit_window_seconds":18000},"secondary_window":{"used_percent":75,"limit_window_seconds":18000}}}`, `{"name":"OpenAI Codex","status":"ok","rateLimit":{"windows":[{"name":"primary","remainingPercent":75,"windowSeconds":18000},{"name":"secondary","remainingPercent":25,"windowSeconds":18000}]}}`, []string{"5 hour (primary)", "5 hour (secondary)"}},
	{"tiny positive usage", `{"rate_limit":{"secondary_window":{"used_percent":"0.000000000000001"}}}`, `{"name":"OpenAI Codex","status":"ok","rateLimit":{"windows":[{"name":"secondary","remainingPercent":99.99999999999999}]}}`, []string{"Secondary 99% left"}},
	{"malformed sibling", `{"rate_limit":{"allowed":false,"primary_window":{"used_percent":111},"secondary_window":{"used_percent":"20"}},"credits":{"balance":1.235}}`, `{"name":"OpenAI Codex","status":"ok","rateLimit":{"allowed":false,"windows":[{"name":"secondary","remainingPercent":80}]},"credits":{"balance":"1.24"}}`, []string{"Rate limit: blocked", "Primary  unavailable", "Secondary 80% left", "Credits: 1.24"}},
}

func TestCLIUsageCodexEligibilityAndNoAPIKeyFallback(t *testing.T) {
	for _, meta := range []config.ProviderMeta{{APIKey: "synthetic-key"}, {API: "custom-api"}, {BaseURL: "https://proxy.example?"}, {AuthHeader: true}, {Headers: map[string]string{"Authorization": ""}}} {
		if _, ok := usageCaptureForModels(&config.ModelsFile{Providers: map[string]config.ProviderMeta{"openai-codex": meta}}, t.TempDir(), "openai-codex"); ok {
			t.Fatal("accepted incompatible metadata")
		}
	}
	t.Setenv("OPENAI_API_KEY", "synthetic-decoy")
	var out, diag bytes.Buffer
	err := runUsageCLI([]string{"--provider", "openai-codex", "--json"}, &out, &diag, t.TempDir(), nil, nil)
	if code, _ := UsageCLIExitCode(err); code != 1 || diag.Len() != 0 {
		t.Fatal("missing OAuth did not fail")
	}
	assertUsageProvider(t, out.String(), "openai-codex", `{"name":"OpenAI Codex","status":"error","code":"no_credential"}`)
}

func TestCLIUsageCodexFullReportTextAndJSON(t *testing.T) {
	for _, tc := range codexUsageCases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeAppFile(t, filepath.Join(dir, "auth.json"), codexQuotaOAuthEntry("synthetic-access", time.Now().Add(time.Hour)))
			calls := 0
			lookup := func(ctx context.Context, c usageCapture, before time.Time) (provider.QuotaUsageResult, usageReason) {
				c.detailTransport = roundTripperFunc(func(*http.Request) (*http.Response, error) { calls++; return usageFixtureResponse(tc.body), nil })
				return lookupUsage(ctx, c, before)
			}
			for i, args := range [][]string{{"--provider=openai-codex", "--json"}, {"--provider", "openai-codex"}} {
				var out, diag bytes.Buffer
				if err := runUsageCLI(args, &out, &diag, dir, nil, lookup); err != nil || diag.Len() != 0 || calls != i+1 {
					t.Fatalf("lookup failed: %v calls=%d", err, calls)
				}
				text := out.String()
				for _, canary := range []string{"synthetic-access", "stored-account", "private-", "meteredFeature", "Limit reached"} {
					if strings.Contains(text, canary) {
						t.Fatalf("unexpected %s", canary)
					}
				}
				if tc.name == "full" && strings.Contains(text, "reset in 0 seconds") {
					t.Fatal("absolute reset also showed a relative reset")
				}
				if i == 0 {
					assertUsageProvider(t, text, "openai-codex", tc.expected)
					continue
				}
				for _, want := range append([]string{"OpenAI Codex"}, tc.rows...) {
					if !strings.Contains(text, want) {
						t.Errorf("missing %q", want)
					}
				}
			}
		})
	}
}

func TestCLIUsageCodexRechecksConfigurationBeforePublishing(t *testing.T) {
	dir := t.TempDir()
	writeAppFile(t, filepath.Join(dir, "auth.json"), codexQuotaOAuthEntry("synthetic-access", time.Now().Add(time.Hour)))
	loads := 0
	loader := func(string) (*config.ModelsFile, error) {
		loads++
		if loads == 1 {
			return &config.ModelsFile{}, nil
		}
		return &config.ModelsFile{Providers: map[string]config.ProviderMeta{"openai-codex": {BaseURL: "https://proxy.example"}}}, nil
	}
	var out, diag bytes.Buffer
	err := runUsageCLI([]string{"--provider=openai-codex", "--json"}, &out, &diag, dir, loader, func(ctx context.Context, c usageCapture, before time.Time) (provider.QuotaUsageResult, usageReason) {
		c.detailTransport = roundTripperFunc(func(*http.Request) (*http.Response, error) { return usageFixtureResponse(codexFullUsage), nil })
		return lookupUsage(ctx, c, before)
	})
	if code, _ := UsageCLIExitCode(err); code != 1 || diag.Len() != 0 || loads != 2 {
		t.Fatal("changed route not refused")
	}
	assertUsageProvider(t, out.String(), "openai-codex", `{"name":"OpenAI Codex","status":"error","code":"ineligible"}`)
}
