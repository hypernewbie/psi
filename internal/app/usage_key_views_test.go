package app

import (
	"bytes"
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
)

// Exercise a key-based detail provider through its installed adapter and both CLI formats.
func assertKeyUsageViews(t *testing.T, id, model, endpoint, body, expected string, rows ...string) {
	t.Helper()
	clearProviderAPIKeys(t)
	t.Setenv("NO_COLOR", "1")
	r := testRuntime(t)
	r.models = openAILoginTestModels(t)
	writeAppFile(t, filepath.Join(r.agentDir, "auth.json"), `{"`+id+`":{"type":"api_key","key":"synthetic-detail-key"}}`)
	if err := r.configure(config.StartupOverrides{Provider: id, Model: model}); err != nil || r.authErr != nil {
		t.Fatalf("configuration: %v, auth: %v", err, r.authErr)
	}
	if _, eligible := quotaIdentityFor(r); eligible {
		t.Fatal("manual account enabled a footer")
	}
	var calls atomic.Int32
	r.usageDetailTransport = roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		if req.Method != "GET" || req.URL.String() != endpoint || req.Header.Get("Authorization") != "Bearer synthetic-detail-key" {
			t.Error("wrong usage destination or credential")
		}
		return usageFixtureResponse(body), nil
	})
	before := len(r.store.Entries())
	_, out, input, result := startLoginTestREPLSize(t, r, 160, 48)
	writeUsageKeys(t, input, "/usage "+id+"\r")
	waitAppOutput(t, out, "→ ✓ "+usageProviderName(id))
	waitAppOutput(t, out, rows[len(rows)-1])
	stopDetailTestREPL(t, input, result)
	if calls.Load() != 1 || r.ov.Provider != id || r.ov.Model != model || len(r.store.Entries()) != before {
		t.Fatal("wrong request count or selection/session changed")
	}
	lookup := func(ctx context.Context, c usageCapture, before time.Time) (provider.QuotaUsageResult, usageReason) {
		c.detailTransport = r.usageDetailTransport
		return lookupUsage(ctx, c, before)
	}
	var text, document, diag bytes.Buffer
	if err := runUsageCLI([]string{"--provider", id}, &text, &diag, r.agentDir, nil, lookup); err != nil || calls.Load() != 2 {
		t.Fatal("text lookup failed")
	}
	if err := runUsageCLI([]string{"--json", "--provider", id}, &document, &diag, r.agentDir, nil, lookup); err != nil || calls.Load() != 3 || diag.Len() != 0 {
		t.Fatal("JSON lookup failed")
	}
	assertUsageProvider(t, document.String(), id, expected)
	for _, display := range []string{out.String(), text.String()} {
		if strings.Contains(display, "private-") {
			t.Fatal("private provider label exposed")
		}
		for _, row := range rows {
			if !strings.Contains(display, row) {
				t.Errorf("missing %q", row)
			}
		}
	}
	var client *provider.Client
	switch c := r.prov.(type) {
	case *provider.Client:
		client = c
	case *provider.CompletionsClient:
		client = c.Client
	default:
		t.Fatal("unexpected adapter")
	}
	client.Headers = map[string]string{"X-Goog-Api-Key": ""}
	if _, refusal := r.usageCapture(id); refusal == "" {
		t.Fatal("installed auth override accepted")
	}
	client.Headers = nil
	client.APIKey = "synthetic-rotated-key"
	if _, refusal := r.usageCapture(id); refusal == "" {
		t.Fatal("installed key mismatch accepted")
	}
	r.models.Providers[id] = config.ProviderMeta{BaseURL: usageGateway}
	if err := r.configure(r.ov); err != nil {
		t.Fatal(err)
	}
	assertUsageConsent(t, r, endpoint, body)

	// An inactive lookup has no installed client to detect a rotated key.
	other := newUsageZAIRuntime(t)
	writeKey := func(key string) {
		writeAppFile(t, filepath.Join(other.agentDir, "auth.json"), `{"zai":{"type":"api_key","key":"`+zaiUsageKey+`"},"`+id+`":{"type":"api_key","key":"`+key+`"}}`)
	}
	writeKey("synthetic-detail-key")
	requests := 0
	other.usageDetailTransport = roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		if req.Method != "GET" || req.URL.String() != endpoint || req.Header.Get("Authorization") != "Bearer synthetic-detail-key" {
			t.Error("wrong inactive account request")
		}
		writeKey("replacement")
		return usageFixtureResponse(body), nil
	})
	capture, refusal := other.usageCapture(id)
	if refusal != "" || requests != 0 || other.ov.Provider != "zai" {
		t.Fatal("inactive capture failed or changed the active account")
	}
	reading, reason := lookupUsage(t.Context(), capture, time.Time{})
	if requests != 1 || reason != usageReasonChangedKey || reading.Detail != nil || usageReportFromResult(id, reading, "").usable() || other.ov.Provider != "zai" {
		t.Fatal("inactive key rotation did not discard the reading")
	}
}

func assertUsageConsent(t *testing.T, r *runtime, endpoint, body string) {
	t.Helper()
	calls := 0
	r.usageDetailTransport = roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.String() != endpoint || req.Method != "GET" {
			t.Error("wrong usage destination")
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
		c.consent = allow
		report := fetchUsageReport(t.Context(), c)
		if report.usable() != allow || !allow && report.reason != usageReasonIneligible {
			t.Fatalf("allow=%v reason=%s", allow, report.reason)
		}
	}
	if calls != 1 {
		t.Fatalf("custom route sent %d requests", calls)
	}
}

func TestUsageMiniMaxThroughREPL(t *testing.T) {
	assertKeyUsageViews(t, "minimax", "MiniMax-M2.7", "https://api.minimax.io/v1/token_plan/remains",
		`{"model_remains":[{"model_name":"private-model","current_interval_remaining_percent":27.5,"current_weekly_status":3}]}`,
		`{"name":"MiniMax","status":"ok","lowestModel":true,"windows":[{"name":"five_hour","remainingPercent":27.5},{"name":"weekly","unlimited":true}]}`,
		"MiniMax (lowest model)", "5 hour   27% left", "Weekly unlimited")
}

func TestUsageKimiThroughREPL(t *testing.T) {
	assertKeyUsageViews(t, "kimi-coding", "kimi-for-coding", "https://api.kimi.com/coding/v1/usages",
		`{"usages":{"limit_5h":{"used_ratio":0.93},"limit_7d":{"used_ratio":"0.07"},"limit_month_total":{"used_ratio":0.25}}}`,
		`{"name":"Kimi For Coding","status":"ok","windows":[{"name":"five_hour","remainingPercent":7},{"name":"weekly","remainingPercent":93},{"name":"monthly","remainingPercent":75}]}`,
		"5 hour   7% left", "Weekly   93% left", "Monthly  75% left")
}
