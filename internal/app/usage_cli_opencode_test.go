package app

import (
	"bytes"
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
)

func TestCLIUsageOpenCodeGoEligibilityAndReport(t *testing.T) {
	t.Run("unspecified API and route are eligible", func(t *testing.T) {
		capture, ok := usageCaptureForModels(&config.ModelsFile{}, t.TempDir(), "opencode-go")
		if !ok || capture.providerID != "opencode-go" {
			t.Fatalf("capture=%+v eligible=%t", capture, ok)
		}
	})

	t.Run("registry routes accepted and lookalikes refused before lookup", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			meta config.ProviderMeta
			want bool
		}{
			{name: "registered official route", meta: config.ProviderMeta{API: "openai-completions", BaseURL: "https://opencode.ai/inference/go/openai/v1"}, want: true},
			{name: "trusted registered cache route", meta: config.ProviderMeta{API: "openai-completions", BaseURL: "https://opencode.ai/inference/go/v1"}, want: true},
			{name: "lookalike host", meta: config.ProviderMeta{API: "openai-completions", BaseURL: "https://opencode.ai.attacker.invalid/inference/go/openai/v1"}},
			{name: "unsupported API", meta: config.ProviderMeta{API: "custom-api"}},
			{name: "provider auth override", meta: config.ProviderMeta{AuthHeader: true}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				models := &config.ModelsFile{Providers: map[string]config.ProviderMeta{"opencode-go": tc.meta}}
				capture, eligible := usageCaptureForModels(models, t.TempDir(), "opencode-go")
				got := eligible && !capture.routes.custom
				if got != tc.want {
					t.Fatalf("eligible=%t want=%t", got, tc.want)
				}
			})
		}

		agentDir := t.TempDir()
		models := &config.ModelsFile{Providers: map[string]config.ProviderMeta{"opencode-go": {
			API: "openai-completions", BaseURL: "https://opencode.ai.attacker.invalid/inference/go/openai/v1",
		}}}
		var stdout, stderr bytes.Buffer
		lookups := 0
		err := runUsageCLI([]string{"--provider", "opencode-go"}, &stdout, &stderr, agentDir,
			func(string) (*config.ModelsFile, error) { return models, nil },
			func(context.Context, usageCapture, time.Time) (provider.QuotaUsageResult, usageReason) {
				lookups++
				return provider.QuotaUsageResult{}, ""
			})
		if code, ok := UsageCLIExitCode(err); !ok || code != 1 || lookups != 0 || stdout.Len() != 0 || !strings.Contains(stderr.String(), string(usageReasonIneligible)) {
			t.Fatalf("exit=%v lookups=%d stdout=%q stderr=%q", err, lookups, stdout.String(), stderr.String())
		}
		if _, err := os.Stat(filepath.Join(agentDir, "auth.json.lock")); !os.IsNotExist(err) {
			t.Fatalf("ineligible route accessed the auth lease: %v", err)
		}
	})

	for _, tc := range []struct {
		name, body string
		rows       []string
		remaining  []float64
	}{
		{"partial", goUsagePartialBody, []string{"Weekly   unavailable", "Monthly  unavailable"}, []float64{87.5}},
		{"full", goUsageDetailBody, []string{"Weekly   60% left", "Monthly  <1% left", "Limit reached"}, []float64{87.5, 60, 0.001}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearProviderAPIKeys(t)
			var calls atomic.Int32
			agentDir := t.TempDir()
			auth := `{"opencode-go":{"type":"api_key","key":"` + openCodeGoUsageKey + `"}}`
			if err := os.WriteFile(filepath.Join(agentDir, "auth.json"), []byte(auth), 0600); err != nil {
				t.Fatal(err)
			}
			models := func(string) (*config.ModelsFile, error) { return &config.ModelsFile{}, nil }
			lookup := func(ctx context.Context, capture usageCapture, notBefore time.Time) (provider.QuotaUsageResult, usageReason) {
				capture.detailTransport = goUsageTransport(t, &calls, tc.body)
				return lookupUsage(ctx, capture, notBefore)
			}
			var stdout, stderr bytes.Buffer
			if err := runUsageCLI([]string{"--provider", "opencode-go"}, &stdout, &stderr, agentDir, models, lookup); err != nil || stderr.Len() != 0 {
				t.Fatalf("text error=%v stderr=%q", err, stderr.String())
			}
			if calls.Load() != 1 {
				t.Fatalf("text GETs=%d", calls.Load())
			}
			for _, want := range append([]string{"OpenCode Go", "Rolling  87% left"}, tc.rows...) {
				if !strings.Contains(stdout.String(), want) {
					t.Fatalf("text %q missing %q", stdout.String(), want)
				}
			}

			stdout.Reset()
			if err := runUsageCLI([]string{"--provider", "opencode-go", "--json"}, &stdout, &stderr, agentDir, models, lookup); err != nil {
				t.Fatalf("JSON run: %v", err)
			}
			if calls.Load() != 2 || stderr.Len() != 0 {
				t.Fatal("expected one GET per load and no diagnostics")
			}
			got := decodeUsageProvider(t, stdout.String(), "opencode-go")
			windows, _ := got["windows"].([]any)
			limit, present := got["limitReached"]
			if got["name"] != "OpenCode Go" || got["status"] != "ok" || len(windows) != len(tc.remaining) || present != (tc.body == goUsageDetailBody) || present && limit != true {
				t.Fatal("invalid Go report")
			}
			names := []string{"rolling", "weekly", "monthly"}
			for i, raw := range windows {
				w, _ := raw.(map[string]any)
				left, _ := w["remainingPercent"].(float64)
				if len(w) != 2 || w["name"] != names[i] || left <= 0 || math.Abs(left-tc.remaining[i]) > 1e-10 {
					t.Fatalf("invalid %s reading", names[i])
				}
			}
		})
	}
}
