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
)

const (
	openCodeGoUsageKey = "synthetic-opencode-go-key"
	goUsagePartialBody = `{"usage":{"rolling":{"percent":12.5},"weekly":{"percent":"bad"}}}`
	goUsageDetailBody  = `{"usage":{"rolling":{"percent":12.5,"status":"ok"},"weekly":{"percent":40,"status":"ok"},"monthly":{"percent":99.999,"status":"rate-limited"}}}`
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

func goUsageTransport(t *testing.T, calls *atomic.Int32, body string) roundTripperFunc {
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
		return usageFixtureResponse(body), nil
	}
}

func TestUsageOpenCodeGoThroughREPL(t *testing.T) {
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
		var calls atomic.Int32
		r.usageDetailTransport = goUsageTransport(t, &calls, goUsageDetailBody)
		reports := make(chan usageReport, 4)
		r.usageObserved = func(report usageReport, presented bool) {
			if presented && report.providerID != "" {
				reports <- report
			}
		}
		before := len(r.store.Entries())
		active := r.ov.Model
		_, out, input, result := startLoginTestREPLWidth(t, r, 160)
		waitAppOutput(t, out, "GLM 5h 72% Left")
		writeUsageKeys(t, input, "/usage\r")
		waitAppOutput(t, out, "→ ✓ Z.AI")
		waitAppOutput(t, out, "OpenCode Go")
		writeUsageKeys(t, input, "\x1b[B")
		waitAppOutput(t, out, "→   OpenCode Go")
		// The next highlight frame proves the busy Enter was processed.
		frames := strings.Count(out.String(), "→ ✓ Z.AI")
		writeUsageKeys(t, input, "\r\x1b[A")
		waitAppOutputCount(t, out, "→ ✓ Z.AI", frames+1)
		if calls.Load() != 0 {
			t.Fatal("busy Enter started another lookup")
		}
		frames = strings.Count(out.String(), "→   OpenCode Go")
		writeUsageKeys(t, input, "\x1b[B")
		waitAppOutputCount(t, out, "→   OpenCode Go", frames+1)
		close(initialReply)
		if report := waitUsageLookup(t, reports); report.providerID != "zai" || !report.usable() {
			t.Fatal("initial lookup failed")
		}
		waitAppOutput(t, out, "72% left")
		writeUsageKeys(t, input, "\r")
		if report := waitUsageLookup(t, reports); report.providerID != "opencode-go" || !report.usable() {
			t.Fatal("selected lookup failed")
		}
		waitAppOutput(t, out, "Rolling  87% left")
		waitAppOutput(t, out, "→ ✓ OpenCode Go")
		stopDetailTestREPL(t, input, result)
		if calls.Load() != 1 || strings.Contains(out.String(), "Go R") || len(r.store.Entries()) != before || r.ov.Provider != "zai" || r.ov.Model != active {
			t.Fatal("account selection changed the footer, session or active model, or sent the wrong request count")
		}
	})
	for _, tc := range []struct {
		name, body string
		rows       []string
	}{
		{"partial", goUsagePartialBody, []string{"Weekly   unavailable", "Monthly  unavailable"}},
		{"full", goUsageDetailBody, []string{"Weekly   60% left", "Monthly  <1% left", "Limit reached"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newUsageGoRuntime(t, "beam-contributor")
			t.Setenv("NO_COLOR", "1")
			r.planQuotaCheck = func(context.Context, string, string, time.Time) provider.QuotaUsageResult {
				return goUsageFooterSample()
			}
			var calls atomic.Int32
			r.usageDetailTransport = goUsageTransport(t, &calls, tc.body)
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
			waitAppOutput(t, out, "Rolling  87% left")
			for _, s := range tc.rows {
				waitAppOutput(t, out, s)
			}
			if calls.Load() != 1 {
				t.Fatalf("active Go made %d requests, want 1", calls.Load())
			}
			stopDetailTestREPL(t, input, result)
			if strings.Contains(out.String(), "Go R87%") {
				t.Fatal("detail reading replaced the footer source")
			}
			if got := len(r.store.Entries()); got != entriesBefore {
				t.Fatalf("/usage stored %d session entries", got-entriesBefore)
			}
			if r.ov.Provider != "opencode-go" || r.ov.Model != "beam-contributor" {
				t.Fatalf("active selection changed to %s/%s", r.ov.Provider, r.ov.Model)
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
				writeUsageKeys(t, input, strings.Repeat("\x1b[6~", len(report.panelRows())))
			}
			waitAppOutput(t, out, tc.rows[len(tc.rows)-1])
			stopDetailTestREPL(t, input, result)
			text := out.String()
			if calls.Load() != 1 || strings.Contains(text, "private-") || strings.Contains(text, "stored-account") {
				t.Fatal("unsafe Codex report or wrong request count")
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

func TestUsageDetailRouteGuard(t *testing.T) {
	t.Run("Codex", func(t *testing.T) {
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
	})
	for _, tc := range []struct{ model, api string }{
		{"beam-contributor", "openai-completions"}, {"claude-haiku-5-5", "anthropic-messages"}, {"gemini-4-argon", "google-generative-ai"}, {"gpt-5.6-luna", "openai-responses"},
	} {
		t.Run(tc.api, func(t *testing.T) {
			r := newUsageGoRuntime(t, tc.model)
			c, refusal := r.usageCapture("opencode-go")
			if refusal != "" || c.installed.api != tc.api {
				t.Fatalf("expected %s, got %s: %s", tc.api, c.installed.api, refusal)
			}
		})
	}
	const cached = "https://opencode.ai/inference/go/v1"
	for _, suffix := range []string{"", "/", "//", "?", "#", "?x=1", "#x"} {
		if usageDirectRoute("opencode-go", "openai-completions", cached+suffix) != (suffix == "" || suffix == "/") {
			t.Errorf("wrong cached route decision for %q", suffix)
		}
	}
	r := newUsageZAIRuntime(t)
	const official = "https://opencode.ai/inference/go/openai/v1"
	for _, meta := range []config.ProviderMeta{{API: "anthropic-messages", BaseURL: official}, {Headers: map[string]string{"X-Api-Key": ""}}, {Models: []config.ModelMeta{{ID: "beam-contributor", API: "openai-completions", BaseURL: official, Headers: map[string]string{"Authorization": ""}}}}, {ModelOverrides: map[string]json.RawMessage{"beam-contributor": json.RawMessage(`{"headers":{"Authorization":""}}`)}}} {
		r.models.Providers["opencode-go"] = meta
		if _, refusal := r.usageCapture("opencode-go"); !strings.Contains(refusal, string(usageReasonIneligible)) {
			t.Fatal("unsafe Go capture accepted")
		}
	}
	for _, api := range []string{"", "openai-completions"} {
		r.models.Providers["opencode-go"] = config.ProviderMeta{API: api, BaseURL: official}
		if _, refusal := r.usageCapture("opencode-go"); refusal != "" {
			t.Fatal(refusal)
		}
	}
}

func TestUsageDetailCredentialRecheck(t *testing.T) {
	for _, replace := range []bool{false, true} {
		dir := t.TempDir()
		c, ok := usageCaptureForModels(&config.ModelsFile{}, dir, "openai-codex")
		if !ok {
			t.Fatal("missing Codex capture")
		}
		writeAppFile(t, c.authPath, codexQuotaOAuthEntry("synthetic-access", time.Now().Add(time.Hour)))
		calls := 0
		c.detailTransport = roundTripperFunc(func(*http.Request) (*http.Response, error) {
			calls++
			if replace {
				writeAppFile(t, c.authPath, codexQuotaOAuthEntry("synthetic-replacement", time.Now().Add(time.Hour)))
			}
			return usageFixtureResponse(`{"rate_limit":{"secondary_window":{"used_percent":"61.5"}}}`), nil
		})
		got, reason := lookupUsage(context.Background(), c, time.Time{})
		if calls != 1 || got.Sample || got.Status != http.StatusOK || (replace && (reason != usageReasonChangedKey || got.Codex != nil)) || (!replace && (reason != "" || !got.Codex.Usable())) {
			t.Fatalf("secondary-only replacement=%t calls=%d reason=%s", replace, calls, reason)
		}
	}
	r := newUsageGoRuntime(t, "beam-contributor")
	var calls atomic.Int32
	r.usageDetailTransport = roundTripperFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		writeAppFile(t, filepath.Join(r.agentDir, "auth.json"), `{"opencode-go":{"type":"api_key","key":"rotated-opencode-go-key"}}`)
		return usageFixtureResponse(goUsagePartialBody), nil
	})
	capture, refusal := r.usageCapture("opencode-go")
	if refusal != "" {
		t.Fatal(refusal)
	}
	report := fetchUsageReport(context.Background(), capture)
	if report.usable() || report.reason != usageReasonChangedKey || report.detail != nil {
		t.Fatalf("in-flight credential replacement report = %+v", report)
	}
	if next := fetchUsageReport(context.Background(), capture); next.usable() || next.reason != usageReasonChangedKey {
		t.Fatal("stale installation accepted a replacement key")
	}
	if calls.Load() != 1 {
		t.Fatalf("credential recheck made %d requests, want 1", calls.Load())
	}
}
