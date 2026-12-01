package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/providerregistry"
	"github.com/hypernewbie/psi/internal/terminal"
)

const (
	openCodeGoUsageKey = "synthetic-opencode-go-key"
	goUsageDetailBody  = `{"usage":{"rolling":{"percent":12.5,"status":"ok"},"weekly":{"percent":40,"status":"ok"},"monthly":{"percent":99.5,"status":"rate-limited"}}}`
)

func newUsageGoRuntime(t *testing.T, model string) *runtime {
	t.Helper()
	clearProviderAPIKeys(t)
	r := testRuntime(t)
	r.models = openAILoginTestModels(t)
	r.settings.MaxRetries = 0
	// The independent startup poll and the Codex seam must not touch a real
	// provider while a panel test runs.
	r.planQuotaCheck = func(context.Context, string, string, time.Time) provider.QuotaUsageResult {
		return provider.QuotaUsageResult{Outcome: provider.QuotaUsageNoCredential}
	}
	r.quotaCheck = func(context.Context, string, time.Time) provider.QuotaUsageResult {
		return provider.QuotaUsageResult{Outcome: provider.QuotaUsageNoCredential}
	}
	t.Setenv("OPENCODE_API_KEY", openCodeGoUsageKey)
	writeAppFile(t, filepath.Join(r.agentDir, "auth.json"), `{"opencode-go":{"type":"api_key","key":"`+openCodeGoUsageKey+`"}}`)
	if err := r.configure(config.StartupOverrides{Provider: "opencode-go", Model: model, Thinking: "off", ThinkingExplicit: true}); err != nil {
		t.Fatal(err)
	}
	if r.authErr != nil {
		t.Fatalf("OpenCode Go auth: %v", r.authErr)
	}
	return r
}

func goUsageFooterSample() provider.QuotaUsageResult {
	return provider.QuotaUsageResult{
		Outcome: provider.QuotaUsageSupported, Status: http.StatusOK, Sample: true,
		UsedPercent: 5, Windows: provider.QuotaWindows{Rolling: 5, Weekly: 20, Monthly: 50},
		StartedAt: time.Now(),
	}
}

func goUsageTransport(t *testing.T, calls *atomic.Int32) roundTripperFunc {
	t.Helper()
	return func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		if req.Method != http.MethodGet || req.URL.String() != "https://opencode.ai/zen/go/v1/usage" {
			t.Errorf("usage request = %s %s", req.Method, req.URL)
		}
		if req.Header.Get("Authorization") != "Bearer "+openCodeGoUsageKey {
			t.Error("usage request did not carry the installed key")
		}
		if req.Header.Get("Accept") != "application/json" {
			t.Error("usage request did not ask for JSON")
		}
		if req.Header.Get("User-Agent") != "opencode-copilot-chat/1.0 (+https://github.com/ltmoerdani/opencode-copilot-chat)" {
			t.Error("usage request did not use the fixed Go agent")
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(goUsageDetailBody)),
		}, nil
	}
}

func TestUsageOpenCodeGoThroughREPL(t *testing.T) {
	t.Run("active account", func(t *testing.T) {
		r := newUsageGoRuntime(t, "beam-free")
		t.Setenv("NO_COLOR", "1")
		r.planQuotaCheck = func(context.Context, string, string, time.Time) provider.QuotaUsageResult {
			return goUsageFooterSample()
		}
		var calls atomic.Int32
		r.usageDetailTransport = goUsageTransport(t, &calls)
		r.usagePlanCheck = func(context.Context, string, string, time.Time) provider.QuotaUsageResult {
			t.Error("active Go used the Z.AI plan path")
			return provider.QuotaUsageResult{}
		}
		r.usageBalanceCheck = func(context.Context, string, time.Time) provider.QuotaUsageResult {
			t.Error("active Go used the balance path")
			return provider.QuotaUsageResult{}
		}
		reports := make(chan usageReport, 2)
		r.usageObserved = func(report usageReport, presented bool) {
			if presented {
				reports <- report
			}
		}
		entriesBefore := len(r.store.Entries())
		_, out, input, result := startLoginTestREPLWidth(t, r, 160)
		waitAppOutput(t, out, "Go R95% W80% M50%")

		writeUsageKeys(t, input, "/usage opencode-go\r")
		if report := waitUsageLookup(t, reports); report.providerID != "opencode-go" || !report.usable() || report.detail == nil {
			t.Fatalf("active Go report = %+v", report)
		}
		waitAppOutput(t, out, "5 hour")
		waitAppOutput(t, out, "87% left")
		waitAppOutput(t, out, "Weekly")
		waitAppOutput(t, out, "60% left")
		waitAppOutput(t, out, "Monthly")
		waitAppOutput(t, out, "<1% left")
		waitAppOutput(t, out, "Limit reached")
		if calls.Load() != 1 {
			t.Fatalf("active Go made %d requests, want 1", calls.Load())
		}
		writeUsageKeys(t, input, "\x03")
		stopDetailTestREPL(t, input, result)
		if strings.Contains(out.String(), "Go R87%") {
			t.Fatal("detail reading replaced the footer source")
		}
		if got := len(r.store.Entries()); got != entriesBefore {
			t.Fatalf("/usage stored %d session entries", got-entriesBefore)
		}
		if r.ov.Provider != "opencode-go" || r.ov.Model != "beam-free" {
			t.Fatalf("active selection changed to %s/%s", r.ov.Provider, r.ov.Model)
		}
	})

	t.Run("inactive account", func(t *testing.T) {
		r := newUsageZAIRuntime(t)
		t.Setenv("NO_COLOR", "1")
		t.Setenv("OPENCODE_API_KEY", openCodeGoUsageKey)
		r.planQuotaCheck = func(context.Context, string, string, time.Time) provider.QuotaUsageResult {
			return zaiPlanSample(27.5, 40)
		}
		initialReply := make(chan struct{})
		r.usagePlanCheck = func(ctx context.Context, _ string, _ string, _ time.Time) provider.QuotaUsageResult {
			select {
			case <-initialReply:
				return zaiPlanSample(27.5, 40)
			case <-ctx.Done():
				return provider.QuotaUsageResult{}
			}
		}
		r.usageBalanceCheck = func(context.Context, string, time.Time) provider.QuotaUsageResult {
			t.Error("inactive Go discovery or selection sent a balance request")
			return provider.QuotaUsageResult{}
		}
		var calls atomic.Int32
		r.usageDetailTransport = goUsageTransport(t, &calls)
		reports := make(chan usageReport, 4)
		r.usageObserved = func(report usageReport, presented bool) {
			if presented && report.providerID != "" {
				reports <- report
			}
		}
		entriesBefore := len(r.store.Entries())
		_, out, input, result := startLoginTestREPLWidth(t, r, 160)
		waitAppOutput(t, out, "GLM 5h 72% Left")

		writeUsageKeys(t, input, "/usage\r")
		waitAppOutput(t, out, "→ ✓ Z.AI")
		waitAppOutput(t, out, "OpenCode Go")
		writeUsageKeys(t, input, "\x1b[B")
		waitAppOutput(t, out, "→   OpenCode Go")

		// Enter while the first lookup owns the slot is ignored. A later Up
		// frame is the barrier that proves the Enter was already processed.
		writeUsageKeys(t, input, "\r")
		zaiFrames := strings.Count(out.String(), "→ ✓ Z.AI")
		writeUsageKeys(t, input, "\x1b[A")
		waitAppOutputCount(t, out, "→ ✓ Z.AI", zaiFrames+1)
		if calls.Load() != 0 {
			t.Fatal("Enter during the initial lookup sent a Go request")
		}
		goFrames := strings.Count(out.String(), "→   OpenCode Go")
		writeUsageKeys(t, input, "\x1b[B")
		waitAppOutputCount(t, out, "→   OpenCode Go", goFrames+1)

		close(initialReply)
		if report := waitUsageLookup(t, reports); report.providerID != "zai" || !report.usable() {
			t.Fatalf("initial Z.AI report = %+v", report)
		}
		waitAppOutput(t, out, "72% left")

		writeUsageKeys(t, input, "\r")
		if report := waitUsageLookup(t, reports); report.providerID != "opencode-go" || !report.usable() || report.detail == nil {
			t.Fatalf("selected Go report = %+v", report)
		}
		waitAppOutput(t, out, "5 hour")
		waitAppOutput(t, out, "87% left")
		waitAppOutput(t, out, "Weekly")
		waitAppOutput(t, out, "60% left")
		waitAppOutput(t, out, "Monthly")
		waitAppOutput(t, out, "<1% left")
		waitAppOutput(t, out, "→ ✓ OpenCode Go")
		if calls.Load() != 1 {
			t.Fatalf("selected Go made %d requests, want 1", calls.Load())
		}
		if strings.Contains(out.String(), "Go R") {
			t.Fatal("inactive detail replaced the Z.AI footer")
		}
		writeUsageKeys(t, input, "\x03")
		stopDetailTestREPL(t, input, result)
		if got := len(r.store.Entries()); got != entriesBefore {
			t.Fatalf("/usage stored %d session entries", got-entriesBefore)
		}
		if r.ov.Provider != "zai" || r.ov.Model != "glm-5.3" {
			t.Fatalf("active selection changed to %s/%s", r.ov.Provider, r.ov.Model)
		}
	})
}

func TestUsageCodexThroughREPL(t *testing.T) {
	for _, expired := range []bool{false, true} {
		name := "fresh OAuth"
		if expired {
			name = "expired OAuth does not fall back or refresh"
		}
		t.Run(name, func(t *testing.T) {
			clearProviderAPIKeys(t)
			r := newCodexQuotaTestRuntime(t)
			t.Setenv("NO_COLOR", "1")
			t.Setenv("OPENAI_API_KEY", "synthetic-decoy")
			noQuota := func(context.Context, string, time.Time) provider.QuotaUsageResult {
				return provider.QuotaUsageResult{Outcome: provider.QuotaUsageNoCredential}
			}
			r.quotaCheck = noQuota
			r.planQuotaCheck = func(ctx context.Context, _, input string, before time.Time) provider.QuotaUsageResult {
				return noQuota(ctx, input, before)
			}
			path := filepath.Join(r.agentDir, "auth.json")
			expires := time.Now().Add(time.Hour)
			if expired {
				expires = time.Now().Add(-time.Hour)
			}
			before := codexQuotaOAuthEntry("synthetic-access", expires)
			writeAppFile(t, path, before)
			if err := r.configure(r.ov); err != nil || r.authErr != nil {
				t.Fatal("synthetic Codex configuration did not pass the local startup check")
			}
			var refreshes, lookups atomic.Int32
			r.prov.(*provider.CodexClient).Auth.HTTP = &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
				refreshes.Add(1)
				return nil, io.ErrUnexpectedEOF
			})}
			r.usageDetailTransport = roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				lookups.Add(1)
				if req.URL.String() != "https://chatgpt.com/backend-api/wham/usage" || req.Method != http.MethodGet ||
					req.Header.Get("Authorization") != "Bearer synthetic-access" || req.Header.Get("Chatgpt-Account-Id") != "stored-account" {
					t.Error("unexpected Codex detail request")
				}
				return usageFixtureResponse(`{"rate_limit":{"primary_window":{"limit_window_seconds":18000,"used_percent":25},"secondary_window":{"limit_window_seconds":604800,"used_percent":50}},"credits":{"balance":"1.235"}}`), nil
			})
			_, out, input, result := startLoginTestREPLWidth(t, r, 160)
			writeUsageKeys(t, input, "/usage openai-codex\r")
			wantCalls := int32(1)
			if expired {
				wantCalls = 0
				waitAppOutput(t, out, "no usable credential.")
				waitAppOutput(t, out, "Accounts: no eligible accounts")
			} else {
				for _, row := range []string{"5 hour   75% left", "Weekly   50% left", "Credits: 1.24", "→ ✓ OpenAI Codex"} {
					waitAppOutput(t, out, row)
				}
			}
			stopDetailTestREPL(t, input, result)
			if lookups.Load() != wantCalls || refreshes.Load() != 0 {
				t.Fatalf("detail requests=%d, refresh attempts=%d", lookups.Load(), refreshes.Load())
			}
			if after, err := os.ReadFile(path); err != nil || string(after) != before {
				t.Fatal("manual Codex usage changed the synthetic auth fixture")
			}
		})
	}
}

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

func TestUsageMiniMaxThroughREPL(t *testing.T) {
	assertKeyUsageREPL(t, "minimax", "MiniMax-M2.7", "anthropic-messages", "https://api.minimax.io/v1/token_plan/remains",
		`{"model_remains":[{"model_name":"general","current_interval_remaining_percent":27.5,"current_weekly_status":3}]}`,
		"5 hour   27% left", "Weekly unlimited", "→ ✓ MiniMax")
}

func TestUsageKimiThroughREPL(t *testing.T) {
	assertKeyUsageREPL(t, "kimi-coding", "kimi-for-coding", "openai-completions", "https://api.kimi.com/coding/v1/usages",
		`{"usages":{"limit_5h":{"used_ratio":0.93},"limit_7d":{"used_ratio":"0.07"},"limit_month_total":{"used_ratio":0.25}}}`,
		"5 hour   7% left", "Weekly   93% left", "Monthly  75% left", "→ ✓ Kimi For Coding")
}

func TestUsageOpenRouterThroughREPL(t *testing.T) {
	assertKeyUsageREPL(t, "openrouter", "moonshotai/kimi-k2.7-code", "openai-completions", "https://openrouter.ai/api/v1/key",
		`{"data":{"effective_budget":{"remaining_usd":"-2.015"},"limit_remaining":8.125,"usage_daily":0,"usage_weekly":"2.415","usage_monthly":5,"free_model_daily_requests":{"remaining":0,"limit":50}}}`,
		"Budget: USD -2.02", "Key limit: USD 8.13", "Spend (day): USD 0.00", "Spend (week): USD 2.42",
		"Spend (month): USD 5.00", "Free requests: 0/50 left", "→ ✓ OpenRouter")
}

func newKeyDetailRuntime(t *testing.T, id, model string) *runtime {
	t.Helper()
	clearProviderAPIKeys(t)
	t.Setenv("NO_COLOR", "1")
	r := testRuntime(t)
	r.models = openAILoginTestModels(t)
	r.planQuotaCheck = func(context.Context, string, string, time.Time) provider.QuotaUsageResult {
		return provider.QuotaUsageResult{}
	}
	r.quotaCheck = func(context.Context, string, time.Time) provider.QuotaUsageResult { return provider.QuotaUsageResult{} }
	writeAppFile(t, filepath.Join(r.agentDir, "auth.json"), `{"`+id+`":{"type":"api_key","key":"synthetic-detail-key"}}`)
	if err := r.configure(config.StartupOverrides{Provider: id, Model: model}); err != nil || r.authErr != nil {
		t.Fatalf("synthetic configuration failed: %v / %v", err, r.authErr)
	}
	return r
}

func assertKeyUsageREPL(t *testing.T, id, model, api, endpoint, body string, rows ...string) {
	t.Helper()
	r := newKeyDetailRuntime(t, id, model)
	var calls atomic.Int32
	r.usageDetailTransport = roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		if req.Method != http.MethodGet || req.URL.String() != endpoint || req.Header.Get("Authorization") != "Bearer synthetic-detail-key" {
			t.Error("unexpected detail request")
		}
		return usageFixtureResponse(body), nil
	})
	capture, refusal := r.usageCapture(id)
	if refusal != "" || capture.installed.api != api {
		t.Fatalf("installed API = %q, refusal = %q", capture.installed.api, refusal)
	}
	if _, eligible := quotaIdentityFor(r); eligible {
		t.Fatal("detail-only provider gained a footer source")
	}
	before := len(r.store.Entries())
	_, out, input, result := startLoginTestREPLWidth(t, r, 160)
	writeUsageKeys(t, input, "/usage "+id+"\r")
	for _, row := range rows {
		waitAppOutput(t, out, row)
	}
	stopDetailTestREPL(t, input, result)
	if calls.Load() != 1 || r.ov.Provider != id || r.ov.Model != model || len(r.store.Entries()) != before {
		t.Fatal("detail did not make exactly one request or changed the selection or session")
	}
}

func TestUsageDetailRouteGuard(t *testing.T) {
	for _, tc := range []struct{ id, model string }{{"kimi-coding", "kimi-for-coding"}, {"openrouter", "moonshotai/kimi-k2.7-code"}} {
		t.Run(tc.id+" refuses installed auth override", func(t *testing.T) {
			r := newKeyDetailRuntime(t, tc.id, tc.model)
			r.prov.(*provider.CompletionsClient).Headers = map[string]string{"X-Goog-Api-Key": ""}
			if _, refusal := r.usageCapture(tc.id); !strings.Contains(refusal, string(usageReasonIneligible)) {
				t.Fatal("installed auth override was not refused")
			}
		})
	}
	t.Run("MiniMax requires the direct installed route and key", func(t *testing.T) {
		r := newKeyDetailRuntime(t, "minimax", "MiniMax-M2.7")
		r.usageDetailTransport = roundTripperFunc(func(*http.Request) (*http.Response, error) {
			t.Error("refused MiniMax route sent a request")
			return nil, io.ErrUnexpectedEOF
		})
		assertRefused := func() {
			t.Helper()
			if _, refusal := r.usageCapture("minimax"); !strings.Contains(refusal, string(usageReasonIneligible)) {
				t.Fatal("MiniMax override was not refused")
			}
		}
		client := r.prov.(*provider.Client)
		client.Headers = map[string]string{"x-api-key": ""}
		assertRefused()
		client.Headers = nil
		base := client.BaseURL
		client.BaseURL = "https://proxy.example"
		assertRefused()
		client.BaseURL = base
		r.models.Providers["minimax"] = config.ProviderMeta{AuthHeader: true}
		assertRefused()
		r.models.Providers["minimax"] = config.ProviderMeta{}
		capture, refusal := r.usageCapture("minimax")
		if refusal != "" {
			t.Fatal(refusal)
		}
		writeAppFile(t, filepath.Join(r.agentDir, "auth.json"), `{"minimax":{"type":"api_key","key":"synthetic-replacement"}}`)
		if report := fetchUsageReport(context.Background(), capture); report.reason != usageReasonChangedKey || report.usable() {
			t.Fatal("stale MiniMax installation did not refuse the replacement key")
		}
	})
	t.Run("Codex guards installed and catalog routes", func(t *testing.T) {
		r := newCodexQuotaTestRuntime(t)
		if _, refusal := r.usageCapture("openai-codex"); refusal != "" {
			t.Fatal(refusal)
		}
		client := r.prov.(*provider.CodexClient)
		client.Headers = map[string]string{"x-goog-api-key": ""}
		if _, refusal := r.usageCapture("openai-codex"); !strings.Contains(refusal, string(usageReasonIneligible)) {
			t.Fatal("Codex accepted an installed header absent from the catalog")
		}
		client.Headers = nil
		for _, override := range []string{`{"baseUrl":"https://proxy.example"}`, `{"headers":{"X-Api-Key":""}}`} {
			r.models.Providers["openai-codex"] = config.ProviderMeta{
				ModelOverrides: map[string]json.RawMessage{"gpt-5.6-luna": json.RawMessage(override)},
			}
			if _, refusal := r.usageCapture("openai-codex"); !strings.Contains(refusal, string(usageReasonIneligible)) {
				t.Fatal("Codex accepted a catalog override")
			}
		}
	})
	t.Run("registered Go APIs without a default API", func(t *testing.T) {
		if api := providerregistry.DefaultAPI("opencode-go"); api != "" {
			t.Fatalf("opencode-go gained default API %q", api)
		}
		for _, tc := range []struct {
			model, api, base string
		}{
			{"beam-free", "openai-completions", "https://opencode.ai/inference/go/openai/v1"},
			{"claude-haiku-5-5", "anthropic-messages", "https://opencode.ai/inference/go/anthropic"},
			{"gemini-4-argon", "google-generative-ai", "https://opencode.ai/inference/go/google/v1beta"},
			{"gpt-5.6-luna", "openai-responses", "https://opencode.ai/inference/go/openai/v1"},
		} {
			t.Run(tc.api, func(t *testing.T) {
				if !usageDirectRoute("opencode-go", tc.api, tc.base) {
					t.Fatalf("registered route %s was refused", tc.base)
				}
				r := newUsageGoRuntime(t, tc.model)
				capture, refusal := r.usageCapture("opencode-go")
				if refusal != "" || capture.providerID != "opencode-go" || capture.installed.api != tc.api {
					t.Fatalf("capture = %+v, refusal = %q", capture, refusal)
				}
			})
		}
	})

	t.Run("trusted cached path and delimiters", func(t *testing.T) {
		for _, tc := range []struct {
			api, base string
			want      bool
		}{
			{"openai-completions", "https://opencode.ai/inference/go/v1", true},
			{"anthropic-messages", "https://opencode.ai/inference/go", true},
			{"openai-completions", "https://opencode.ai/inference/go/v1/", true},
			{"openai-completions", "https://opencode.ai/inference/go/v1?", false},
			{"openai-completions", "https://opencode.ai/inference/go/v1#", false},
			{"openai-completions", "https://opencode.ai/inference/go/v1?x=1", false},
			{"openai-completions", "https://opencode.ai/inference/go/v1#x", false},
			{"openai-completions", "https://proxy.example/v1", false},
			{"mistral-conversations", "https://opencode.ai/inference/go/openai/v1", false},
		} {
			if got := usageDirectRoute("opencode-go", tc.api, tc.base); got != tc.want {
				t.Errorf("usageDirectRoute(%q, %q) = %t, want %t", tc.api, tc.base, got, tc.want)
			}
		}
	})

	t.Run("refuse unsafe catalog routes and headers", func(t *testing.T) {
		r := newUsageZAIRuntime(t)
		refused := []config.ProviderMeta{
			{BaseURL: "https://proxy.example"},
			{BaseURL: "https://opencode.ai/inference/go/openai/v1"},
			{API: "not-registered"},
			{Headers: map[string]string{"x-api-key": ""}},
			{Models: []config.ModelMeta{{
				ID: "beam-free", API: "openai-completions", BaseURL: "https://opencode.ai/inference/go/openai/v1",
				Headers: map[string]string{"Authorization": ""},
			}}},
			{ModelOverrides: map[string]json.RawMessage{
				"beam-free": json.RawMessage(`{"baseUrl":"https://proxy.example"}`),
			}},
		}
		for _, meta := range refused {
			r.models.Providers["opencode-go"] = meta
			if _, refusal := r.usageCapture("opencode-go"); !strings.Contains(refusal, string(usageReasonIneligible)) {
				t.Fatalf("capture accepted %+v: %q", meta, refusal)
			}
		}

		// A provider-level base with an explicit registered API is direct.
		r.models.Providers["opencode-go"] = config.ProviderMeta{
			API: "openai-completions", BaseURL: "https://opencode.ai/inference/go/openai/v1",
		}
		if capture, refusal := r.usageCapture("opencode-go"); refusal != "" || capture.providerID != "opencode-go" {
			t.Fatalf("direct provider base refused: %+v %q", capture, refusal)
		}
	})

	t.Run("installed key mismatch sends no request", func(t *testing.T) {
		r := newUsageGoRuntime(t, "beam-free")
		var calls atomic.Int32
		r.usageDetailTransport = roundTripperFunc(func(*http.Request) (*http.Response, error) {
			calls.Add(1)
			return nil, io.ErrUnexpectedEOF
		})
		capture, refusal := r.usageCapture("opencode-go")
		if refusal != "" {
			t.Fatal(refusal)
		}
		writeAppFile(t, filepath.Join(r.agentDir, "auth.json"), `{"opencode-go":{"type":"api_key","key":"rotated-opencode-go-key"}}`)
		if report := fetchUsageReport(context.Background(), capture); report.usable() || report.reason != usageReasonChangedKey {
			t.Fatalf("rotated key report = %+v", report)
		}
		if calls.Load() != 0 {
			t.Fatal("rotated key sent a usage request")
		}
	})
}

func TestUsageDetailCredentialRecheck(t *testing.T) {
	t.Run("OAuth entry replacement", func(t *testing.T) {
		r := newCodexQuotaTestRuntime(t)
		calls := 0
		r.usageDetailTransport = roundTripperFunc(func(*http.Request) (*http.Response, error) {
			calls++
			writeAppFile(t, filepath.Join(r.agentDir, "auth.json"), codexQuotaOAuthEntry("synthetic-replacement", time.Now().Add(time.Hour)))
			return usageFixtureResponse(`{"credits":{"balance":1}}`), nil
		})
		capture, refusal := r.usageCapture("openai-codex")
		if refusal != "" {
			t.Fatal(refusal)
		}
		got, reason := lookupUsage(context.Background(), capture, time.Time{})
		if calls != 1 || reason != usageReasonChangedKey || got.Detail != nil || got.Status != http.StatusOK {
			t.Fatalf("replacement resulted in %d requests, outcome %q, reason %q", calls, got.Outcome, reason)
		}
	})
	r := newUsageGoRuntime(t, "beam-free")
	var calls atomic.Int32
	r.usageDetailTransport = roundTripperFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		writeAppFile(t, filepath.Join(r.agentDir, "auth.json"), `{"opencode-go":{"type":"api_key","key":"rotated-opencode-go-key"}}`)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(goUsageDetailBody)),
		}, nil
	})
	capture, refusal := r.usageCapture("opencode-go")
	if refusal != "" {
		t.Fatal(refusal)
	}
	report := fetchUsageReport(context.Background(), capture)
	if report.usable() || report.reason != usageReasonChangedKey || report.detail != nil {
		t.Fatalf("in-flight credential replacement report = %+v", report)
	}
	if calls.Load() != 1 {
		t.Fatalf("credential recheck made %d requests, want 1", calls.Load())
	}
}

func TestUsageDetailPanelRows(t *testing.T) {
	router := usageReport{providerID: "openrouter", detail: &provider.UsageDetail{
		Money: []provider.UsageMoney{
			{Kind: provider.UsageMoneyBudget, Amount: "-1.00"},
			{Kind: provider.UsageMoneyKeyLimit, Amount: "0.00"},
			{Kind: provider.UsageMoneyDailySpend, Amount: "0.00"},
			{Kind: provider.UsageMoneyWeeklySpend, Amount: "1.00"},
			{Kind: provider.UsageMoneyMonthlySpend, Amount: "2.00"},
		},
		FreeRequests: &provider.UsageFreeRequests{Limit: 50},
	}}
	view := &usageView{}
	view.showReport(router)
	view.showAccounts([]string{"openrouter"})
	if rows := view.view(80, 1, true, nil); len(rows) != 1 || !strings.Contains(rows[0], "→ ✓ OpenRouter") {
		t.Fatalf("short account view = %q", rows)
	}
	for _, want := range []string{"Budget: USD -1.00", "Key limit: USD 0.00", "Spend (day): USD 0.00", "Spend (week): USD 1.00", "Spend (month): USD 2.00", "Free requests: 0/50 left"} {
		view.pageDetail(1)
		if rows := view.view(80, 1, true, nil); len(rows) != 1 || !strings.Contains(rows[0], want) {
			t.Fatalf("short detail view = %q, want %q", rows, want)
		}
	}
	routerRows := router.panelRows()
	if routerRows[1].token != terminal.TokenError || routerRows[2].token != terminal.TokenError ||
		routerRows[3].token != terminal.TokenText || routerRows[6].token != terminal.TokenError {
		t.Fatalf("OpenRouter row colors = %+v", routerRows)
	}
	miniMax := usageReport{providerID: "minimax", detail: &provider.UsageDetail{
		LowestModel: true,
		Windows:     []provider.UsageWindow{{Kind: provider.UsageWindowFiveHour, Unlimited: true}, {Kind: provider.UsageWindowWeekly}},
	}}
	miniMaxRows := miniMax.panelRows()
	if len(miniMaxRows) != 3 || miniMaxRows[0].text != "Usage · MiniMax (lowest model)" ||
		miniMaxRows[1].text != "5 hour unlimited" || miniMaxRows[1].token != terminal.TokenText ||
		miniMaxRows[2].text != "Weekly   unavailable" {
		t.Fatalf("MiniMax rows = %+v", miniMaxRows)
	}
	codex := usageReport{providerID: "openai-codex", detail: &provider.UsageDetail{
		Windows: []provider.UsageWindow{{Kind: provider.UsageWindowPrimary}, {Kind: provider.UsageWindowSecondary}},
		Money:   []provider.UsageMoney{{Kind: provider.UsageMoneyCredits, Amount: "-0.01"}}, LimitReached: true,
	}}
	codexRows := codex.panelRows()
	if len(codexRows) != 5 || !strings.HasPrefix(codexRows[1].text, "Primary") || !strings.HasPrefix(codexRows[2].text, "Secondary") ||
		codexRows[3].text != "Credits: -0.01" || codexRows[3].token != terminal.TokenError || codexRows[4].text != "Limit reached" {
		t.Fatalf("Codex rows = %+v", codexRows)
	}
	if row := usageMoneyRow(provider.UsageMoney{Kind: provider.UsageMoneyCredits, Unlimited: true}); row.text != "Credits: unlimited" || row.token != terminal.TokenText {
		t.Fatalf("unlimited credits row = %+v", row)
	}
	fiveHour, weekly, monthly := 0.0, 50.0, 99.5
	report := usageReport{providerID: "opencode-go", detail: &provider.UsageDetail{
		Windows: []provider.UsageWindow{
			{Kind: provider.UsageWindowFiveHour, Used: &fiveHour},
			{Kind: provider.UsageWindowWeekly, Used: &weekly},
			{Kind: provider.UsageWindowMonthly, Used: &monthly},
		},
		LimitReached: true,
	}}
	rows := report.panelRows()
	want := []struct{ label, value string }{
		{"Usage · OpenCode Go", ""},
		{"5 hour", "100% left"},
		{"Weekly", "50% left"},
		{"Monthly", "<1% left"},
		{"Limit reached", ""},
	}
	if len(rows) != len(want) {
		t.Fatalf("rows = %d, want %d: %+v", len(rows), len(want), rows)
	}
	for i, row := range rows {
		if !strings.Contains(row.text, want[i].label) || (want[i].value != "" && !strings.Contains(row.text, want[i].value)) {
			t.Fatalf("row %d = %q, want %q %q", i, row.text, want[i].label, want[i].value)
		}
	}
	if rows[len(rows)-1].token != terminal.TokenError {
		t.Fatalf("limit note token = %v", rows[len(rows)-1].token)
	}

	unavailable := usageReport{providerID: "opencode-go", detail: &provider.UsageDetail{
		Windows: []provider.UsageWindow{
			{Kind: provider.UsageWindowFiveHour, Used: &fiveHour},
			{Kind: provider.UsageWindowWeekly},
			{Kind: provider.UsageWindowMonthly},
		},
	}}
	rows = unavailable.panelRows()
	if len(rows) != 4 || !strings.Contains(rows[2].text, "unavailable") || rows[2].token != terminal.TokenMuted ||
		!strings.Contains(rows[3].text, "unavailable") || rows[3].token != terminal.TokenMuted {
		t.Fatalf("unavailable rows = %+v", rows)
	}

	limitOnly := usageReport{providerID: "opencode-go", detail: &provider.UsageDetail{LimitReached: true}}
	if !limitOnly.usable() {
		t.Fatal("limit note alone was not usable")
	}
	if rows := limitOnly.panelRows(); len(rows) != 2 || !strings.Contains(rows[1].text, "Limit reached") {
		t.Fatalf("limit-only rows = %+v", rows)
	}
}
