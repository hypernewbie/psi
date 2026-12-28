package app

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
)

func TestUsageConsent(t *testing.T) {
	r := newUsageZAIRuntime(t)
	t.Setenv("NO_COLOR", "1")
	t.Setenv("OPENCODE_API_KEY", openCodeGoUsageKey)
	r.models.Providers["opencode-go"] = config.ProviderMeta{BaseURL: "https://gateway.example/v1"}
	var calls atomic.Int32
	r.usageDetailTransport = goUsageTransport(t, &calls, goUsagePartialBody)
	r.usagePlanCheck = func(context.Context, string, string, time.Time) provider.QuotaUsageResult {
		return zaiPlanSample(10, 20)
	}
	_, out, input, result := startLoginTestREPLWidth(t, r, 160)
	writeUsageKeys(t, input, "/usage opencode-go\r")
	waitAppOutput(t, out, "→   Cancel")
	waitAppOutput(t, out, "Send this credential directly to OpenCode Go, not the gateway?")
	writeUsageKeys(t, input, "\r/usage\r")
	waitAppOutput(t, out, "90% left")
	waitAppOutput(t, out, "→ ✓ Z.AI")
	writeUsageKeys(t, input, "\x1b[B")
	waitAppOutput(t, out, "→   OpenCode Go")
	count := strings.Count(out.String(), usageConsentTitle)
	writeUsageKeys(t, input, "\r")
	waitAppOutputCount(t, out, usageConsentTitle, count+1)
	if calls.Load() != 0 {
		t.Fatal("opening or selecting the account sent a request")
	}
	writeUsageKeys(t, input, "\x1b[B")
	waitAppOutput(t, out, "→   Send once")
	writeUsageKeys(t, input, "\r")
	waitAppOutput(t, out, "Rolling  87% left")
	count = strings.Count(out.String(), usageConsentTitle)
	writeUsageKeys(t, input, "\r")
	waitAppOutputCount(t, out, usageConsentTitle, count+1)
	stopDetailTestREPL(t, input, result)
	if calls.Load() != 1 || strings.Contains(out.String(), "gateway.example") {
		t.Fatal("consent reused or custom endpoint exposed")
	}
}

func TestUsageConsentActiveAndClipped(t *testing.T) {
	r := newUsageZAIRuntime(t)
	r.models.Providers["zai"] = config.ProviderMeta{BaseURL: "https://gateway.example/v1"}
	if err := r.configure(r.ov); err != nil {
		t.Fatal(err)
	}
	if _, eligible := quotaIdentityFor(r); eligible {
		t.Fatal("custom endpoint enabled footer")
	}
	c, refusal := r.usageCapture("zai")
	if refusal != "" || !c.routes.custom {
		t.Fatalf("expected consent: %s", refusal)
	}
	v := usageView{confirmation: newUsageConfirmation(c, false)}
	v.view(120, 8, true, nil)
	v.confirmation.picker.Move(1)
	v.view(120, 8, true, nil)
	if !v.confirmation.approves(c) {
		t.Fatal("visible confirmation failed")
	}
	r.models.Providers["zai"] = config.ProviderMeta{BaseURL: "https://different.example/v1"}
	if err := r.configure(r.ov); err != nil {
		t.Fatal(err)
	}
	changed, refusal := r.usageCapture("zai")
	if refusal != "" || v.confirmation.approves(changed) || r.usageStillCurrent(c) {
		t.Fatal("approval survived a route change")
	}
	for _, size := range [][2]int{{20, 8}, {120, 3}} {
		v = usageView{confirmation: newUsageConfirmation(c, false)}
		v.confirmation.picker.Move(1)
		v.view(size[0], size[1], true, nil)
		v.view(120, 8, true, nil)
		if v.confirmation != nil || v.selectedAccount() != "" {
			t.Fatal("clipped warning remained actionable")
		}
	}
}

func TestUsageConsentCodex(t *testing.T) {
	r := newCodexQuotaTestRuntime(t)
	r.models.Providers["openai-codex"] = config.ProviderMeta{BaseURL: "https://gateway.example/v1"}
	if err := r.configure(r.ov); err != nil {
		t.Fatal(err)
	}
	assertUsageConsent(t, r, "https://chatgpt.com/backend-api/wham/usage", codexFullUsage)
}

func assertUsageConsent(t *testing.T, r *runtime, endpoint, body string) {
	t.Helper()
	calls := 0
	r.usageDetailTransport = roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.String() != endpoint || req.Method != "GET" {
			t.Fatal("wrong destination")
		}
		return usageFixtureResponse(body), nil
	})
	if _, ok := quotaIdentityFor(r); ok {
		t.Fatal("custom route activated footer")
	}
	for _, allow := range []bool{false, true, false} {
		c, refusal := r.usageCapture("")
		if refusal != "" || !c.routes.custom {
			t.Fatalf("expected consent, got %s", refusal)
		}
		if allow {
			p := newUsageConfirmation(c, false)
			p.picker.Move(1)
			p.rows(120, 8, true, nil)
			c.consent = p.approves(c)
		}
		report := fetchUsageReport(context.Background(), c)
		if report.usable() != allow || !allow && report.reason != usageReasonIneligible {
			t.Fatalf("allow=%v reason=%s", allow, report.reason)
		}
	}
	if calls != 1 {
		t.Fatalf("custom route sent %d requests", calls)
	}
}

func TestCLIUsageConsent(t *testing.T) {
	const gateway = "https://gateway.example/v1"
	for _, tc := range []struct {
		name           string
		allow, replace bool
		meta           config.ProviderMeta
		code           string
		requests       int
	}{
		{name: "refuse by default", code: "ineligible"},
		{name: "one direct load", allow: true, requests: 1},
		{name: "different gateway during load", allow: true, replace: true, requests: 1, code: "ineligible"},
		{name: "authorization override", allow: true, meta: config.ProviderMeta{Headers: map[string]string{"x-api-key": ""}}, code: "ineligible"},
		{name: "wrong API for official path", allow: true, meta: config.ProviderMeta{API: "anthropic-messages", BaseURL: "https://opencode.ai/inference/go/openai/v1"}, code: "ineligible"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearProviderAPIKeys(t)
			t.Setenv("OPENCODE_API_KEY", openCodeGoUsageKey)
			meta := tc.meta
			if meta.BaseURL == "" {
				meta.BaseURL = gateway
			}
			load := func(string) (*config.ModelsFile, error) {
				return &config.ModelsFile{Providers: map[string]config.ProviderMeta{"opencode-go": meta}}, nil
			}
			calls := 0
			lookup := func(ctx context.Context, c usageCapture, notBefore time.Time) (provider.QuotaUsageResult, usageReason) {
				c.detailTransport = roundTripperFunc(func(req *http.Request) (*http.Response, error) {
					calls++
					if req.Method != "GET" || req.URL.String() != "https://opencode.ai/zen/go/v1/usage" || req.Header.Get("Authorization") != "Bearer "+openCodeGoUsageKey {
						t.Fatal("wrong usage destination or credential")
					}
					if tc.replace {
						meta.BaseURL = "https://other.example/v1"
					}
					return usageFixtureResponse(goUsagePartialBody), nil
				})
				return lookupUsage(ctx, c, notBefore)
			}
			args := []string{"--json", "--provider=opencode-go"}
			if tc.allow {
				args = append(args, "--allow-custom-endpoint")
			}
			var out, diag bytes.Buffer
			err := runUsageCLI(args, &out, &diag, t.TempDir(), load, lookup)
			if calls != tc.requests || diag.Len() != 0 || strings.Contains(out.String(), ".example") {
				t.Fatalf("unexpected usage request count or output, calls=%d", calls)
			}
			if tc.code == "" {
				if err != nil {
					t.Fatal(err)
				}
				assertUsageProvider(t, out.String(), "opencode-go", `{"status":"ok","name":"OpenCode Go","windows":[{"name":"rolling","remainingPercent":87.5}]}`)
			} else {
				if code, _ := UsageCLIExitCode(err); code != 1 {
					t.Fatalf("exit %d", code)
				}
				assertUsageProvider(t, out.String(), "opencode-go", `{"status":"error","name":"OpenCode Go","code":"ineligible"}`)
			}
		})
	}
}
