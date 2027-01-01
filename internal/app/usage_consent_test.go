package app

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/providerregistry"
	"github.com/hypernewbie/psi/internal/terminal"
)

const usageGateway = "https://gateway.example/v1"

func TestUsageConsent(t *testing.T) {
	r := newUsageDeepSeekRuntime(t)
	t.Setenv("NO_COLOR", "1")
	t.Setenv("ZAI_API_KEY", zaiUsageKey)
	r.models.Providers["zai"] = config.ProviderMeta{BaseURL: usageGateway}
	r.usageBalanceCheck = func(context.Context, string, time.Time) provider.QuotaUsageResult {
		return deepSeekBalanceSample(time.Now())
	}
	var calls atomic.Int32
	r.usagePlanCheck = func(_ context.Context, id, key string, _ time.Time) provider.QuotaUsageResult {
		calls.Add(1)
		if id != "zai" || key != zaiUsageKey {
			t.Error("wrong account for manual lookup")
		}
		return zaiWeeklyOnlySample(12.5)
	}
	_, out, input, result := startLoginTestREPLWidth(t, r, 160)
	writeUsageKeys(t, input, "/usage zai\r")
	const cancelChoice = "→   Cancel"
	waitAppOutput(t, out, cancelChoice)
	waitAppOutput(t, out, "Send this credential directly to Z.AI, not the gateway?")
	writeUsageKeys(t, input, "\r/usage\r")
	waitAppOutput(t, out, "Balance: USD 1.23")
	waitAppOutput(t, out, "→ ✓ DeepSeek")
	writeUsageKeys(t, input, "\x1b[B")
	waitAppOutput(t, out, "→   Z.AI")
	count := strings.Count(out.String(), cancelChoice)
	writeUsageKeys(t, input, "\r")
	waitAppOutputCount(t, out, cancelChoice, count+1)
	writeUsageKeys(t, input, "\x1b[B")
	waitAppOutput(t, out, "→   Send once")
	if calls.Load() != 0 {
		t.Fatal("opening or selecting the account sent a request")
	}
	writeUsageKeys(t, input, "\r")
	waitAppOutput(t, out, "Weekly   87% left")
	count = strings.Count(out.String(), cancelChoice)
	writeUsageKeys(t, input, "\r")
	waitAppOutputCount(t, out, cancelChoice, count+1)
	stopDetailTestREPL(t, input, result)
	if calls.Load() != 1 || strings.Contains(out.String(), "gateway.example") || r.ov.Provider != "deepseek" {
		t.Fatal("consent reused, custom endpoint exposed or active provider changed")
	}
}

func TestUsageConsentActiveAndClipped(t *testing.T) {
	r := newUsageZAIRuntime(t)
	r.models.Providers["zai"] = config.ProviderMeta{BaseURL: usageGateway}
	if err := r.configure(r.ov); err != nil {
		t.Fatal(err)
	}
	if _, eligible := quotaIdentityFor(r); eligible {
		t.Fatal("custom endpoint enabled footer")
	}
	calls := 0
	r.usagePlanCheck = func(context.Context, string, string, time.Time) provider.QuotaUsageResult {
		calls++
		return zaiWeeklyOnlySample(12.5)
	}
	c, refusal := r.usageCapture("zai")
	if refusal != "" || !c.routes.custom || fetchUsageReport(t.Context(), c).reason != usageReasonIneligible {
		t.Fatal("expected active consent gate")
	}
	v := &usageView{confirmation: newUsageConfirmation(c, false, false)}
	r.usagePanel = v
	console := authCommandConsole(t)
	width := 120
	console.SizeFunc = func() (int, int) { return width, 24 }
	r.refreshPickerRows(console)
	console.Draw()
	if v.confirmedSend(console) {
		t.Fatal("default selection would send")
	}
	v.confirmation.picker.Move(1)
	r.refreshPickerRows(console)
	console.RequestResizeDraw()
	if v.confirmedSend(console) {
		t.Error("Enter would send before the selection was drawn")
	}
	console.Flush()
	width--
	if v.confirmedSend(console) {
		t.Error("Enter would send after a resize before notification")
	}
	r.refreshPickerRows(console)
	console.Draw()
	fresh, refusal := r.usageCapture("")
	if calls != 0 || refusal != "" || !v.confirmedSend(console) || !v.confirmation.matches(fresh) {
		t.Fatal("expected one visible approval before the first send")
	}
	fresh.consent = true
	if !fetchUsageReport(t.Context(), fresh).usable() || calls != 1 {
		t.Fatal("approved lookup did not send exactly once")
	}
	changed := fresh
	changed.providerID = "deepseek"
	if v.confirmation.matches(changed) {
		t.Fatal("approval survived an account change")
	}
	changed = fresh
	changed.keyInput.Value = "replacement"
	if v.confirmation.matches(changed) {
		t.Fatal("approval survived a configured key change")
	}
	r.models.Providers["zai"] = config.ProviderMeta{BaseURL: "https://different.example/v1"}
	if err := r.configure(r.ov); err != nil {
		t.Fatal(err)
	}
	changed, refusal = r.usageCapture("zai")
	if refusal != "" || v.confirmation.matches(changed) || r.usageStillCurrent(c) {
		t.Fatal("approval survived a route change")
	}
	// The last column is reserved to prevent wrapping. Lose just that
	// column or one required row while confirming a highlighted account.
	width = terminal.CellWidth(usageConsentWarning("zai")) + 1
	for _, size := range [][2]int{{width - 1, 5}, {width, 4}} {
		v.showAccounts([]string{"zai"})
		v.confirmation = newUsageConfirmation(c, true, false)
		v.moveAccount(1)
		v.view(width, 5, true, nil)
		if v.confirmation == nil {
			t.Fatal("canceled a fully visible confirmation")
		}
		v.view(size[0], size[1], true, nil)
		rows := v.view(width, 5, true, nil)
		if v.confirmation != nil || v.selectedAccount() != "" || !strings.Contains(strings.Join(rows, "\n"), "Usage canceled") {
			t.Fatalf("clipping to %v did not cancel the pending account choice", size)
		}
	}
}

func TestUsageConsentChineseWarningAndClipping(t *testing.T) {
	v := &usageView{chinese: true, confirmation: newUsageConfirmation(usageCapture{providerID: "zai"}, false, true)}
	rows := v.view(120, 5, true, nil)
	text := strings.Join(rows, "\n")
	for _, want := range []string{"直接发送给 Z.AI，而不是网关", "仅发送一次", "取消"} {
		if !strings.Contains(text, want) {
			t.Errorf("confirmation missing %q: %q", want, text)
		}
	}
	if v.confirmation == nil || v.confirmation.picker.Selected == sendOnceChoice {
		t.Fatal("expected a visible confirmation defaulting to cancellation")
	}
	v.confirmation.picker.Move(1)
	width := terminal.CellWidth(v.confirmation.picker.Context)
	v.view(width, 5, true, nil)
	if v.confirmation != nil || !v.chinese || !strings.Contains(strings.Join(v.view(120, 5, true, nil), "\n"), "请放大终端") {
		t.Fatal("clipping must revoke pending approval and retain the panel language")
	}
}

func TestUsageConsentDoesNotEnableBalancePolling(t *testing.T) {
	r := newUsageDeepSeekRuntime(t)
	r.models.Providers["deepseek"] = config.ProviderMeta{BaseURL: usageGateway}
	if err := r.configure(r.ov); err != nil {
		t.Fatal(err)
	}
	calls := 0
	r.usageBalanceCheck = func(context.Context, string, time.Time) provider.QuotaUsageResult {
		calls++
		return deepSeekBalanceSample(time.Now())
	}
	c, refusal := r.usageCapture("")
	if refusal != "" || !c.routes.custom || fetchUsageReport(t.Context(), c).reason != usageReasonIneligible || calls != 0 {
		t.Fatal("custom balance lookup did not require consent")
	}
	c.consent = true
	if !fetchUsageReport(t.Context(), c).usable() || calls != 1 {
		t.Fatal("expected one manual balance lookup")
	}
	if _, eligible := quotaIdentityFor(r); eligible {
		t.Fatal("custom balance route enabled automatic polling")
	}
}

func TestUsageConsentCodex(t *testing.T) {
	r := newCodexQuotaTestRuntime(t)
	r.models.Providers["openai-codex"] = config.ProviderMeta{BaseURL: usageGateway}
	if err := r.configure(r.ov); err != nil {
		t.Fatal(err)
	}
	assertUsageConsent(t, r, "https://chatgpt.com/backend-api/wham/usage", codexFullUsage)
}

func TestCLIUsageConsent(t *testing.T) {
	clearProviderAPIKeys(t)
	t.Setenv("ZAI_API_KEY", zaiUsageKey)
	const refused = `{"status":"error","name":"Z.AI","code":"ineligible"}`
	const weekly = `{"status":"ok","name":"Z.AI","windows":[{"name":"weekly","remainingPercent":87.5}]}`
	for _, tc := range []struct {
		name      string
		meta      config.ProviderMeta
		replace   bool
		wantCalls int
	}{
		{name: "one lookup only", wantCalls: 1},
		{name: "different gateway during load", replace: true, wantCalls: 1},
		{name: "authorization override", meta: config.ProviderMeta{Headers: map[string]string{"x-api-key": ""}}},
		{name: "incompatible API", meta: config.ProviderMeta{API: "anthropic-messages"}},
		{name: "unescaped space in gateway path", meta: config.ProviderMeta{BaseURL: "https://gateway.example/v1 extra"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			meta := tc.meta
			if meta.BaseURL == "" {
				meta.BaseURL = usageGateway
			}
			load := func(string) (*config.ModelsFile, error) {
				return &config.ModelsFile{Providers: map[string]config.ProviderMeta{"zai": meta}}, nil
			}
			calls := 0
			lookup := func(ctx context.Context, c usageCapture, before time.Time) (provider.QuotaUsageResult, usageReason) {
				c.checkPlan = func(_ context.Context, id, key string, _ time.Time) provider.QuotaUsageResult {
					calls++
					if id != "zai" || key != zaiUsageKey {
						t.Fatal("wrong provider or key")
					}
					if tc.replace {
						meta.BaseURL = "https://other.example/v1"
					}
					return zaiWeeklyOnlySample(12.5)
				}
				return lookupUsage(ctx, c, before)
			}
			run := func(want string, wantCalls int, flags ...string) {
				t.Helper()
				var out, diag bytes.Buffer
				args := append([]string{"--json", "--provider=zai"}, flags...)
				err := runUsageCLI(args, &out, &diag, dir, load, lookup)
				code, _ := UsageCLIExitCode(err)
				if (want == weekly && err != nil) || (want == refused && code != 1) || calls != wantCalls || diag.Len() != 0 {
					t.Fatalf("flags %v: exit %d, calls %d, stderr bytes %d", flags, code, calls, diag.Len())
				}
				assertUsageProvider(t, out.String(), "zai", want)
			}
			if tc.wantCalls == 1 && !tc.replace {
				run(refused, 0)
				run(weekly, 1, "--allow-custom-endpoint=true")
				run(refused, 1)
				run(refused, 1, "--allow-custom-endpoint=false")
			} else {
				run(refused, tc.wantCalls, "--allow-custom-endpoint")
			}
		})
	}
}

func TestUsageConsentRoutes(t *testing.T) {
	dir := t.TempDir()
	capture := func(p config.ProviderMeta) (usageCapture, bool) {
		return usageCaptureForModels(&config.ModelsFile{Providers: map[string]config.ProviderMeta{"zai": p}}, dir, "zai")
	}
	api := providerregistry.DefaultAPI("zai")
	official := providerregistry.DefaultEndpoint("zai", api)
	for _, route := range []struct {
		base   string
		custom bool
	}{
		{official, false}, {official + "/", false},
		{usageGateway, true}, {"http://localhost:8080/v1", true},
		{"https://gateway.example/v1%20extra", true},
	} {
		c, ok := capture(config.ProviderMeta{BaseURL: route.base, Headers: map[string]string{"X-Trace": "local"}})
		if !ok || c.routes.custom != route.custom {
			t.Errorf("unexpected classification for %s", route.base)
		}
	}
	for _, base := range []string{
		"https:///v1", "ftp://host", "https://user@host", "https://host:", "https://host:0",
		"https://host:65536", "https://host:1:2", "https://[host]", "https://[::1]:0",
		official + "//", usageGateway + "/./x", usageGateway + "/%2e%2e",
		usageGateway + `\x`, usageGateway + "?", usageGateway + "#",
	} {
		if _, ok := capture(config.ProviderMeta{BaseURL: base}); ok {
			t.Errorf("accepted malformed gateway %q", base)
		}
	}
	var routes usageRoutes
	if routes.model("zai", config.ProviderMeta{}, config.ModelMeta{ID: "cached", API: api, BaseURL: usageGateway}) {
		t.Error("untrusted cache entry became eligible for consent")
	}
	for _, models := range [][]config.ModelMeta{{{ID: " "}}, {{ID: "same"}, {ID: "same"}}} {
		if _, ok := capture(config.ProviderMeta{Models: models}); ok {
			t.Error("invalid model IDs accepted")
		}
	}
	direct := config.ModelMeta{ID: "direct", BaseURL: official}
	custom := config.ModelMeta{ID: "custom", BaseURL: usageGateway}
	blocked := config.ModelMeta{ID: "blocked", Headers: map[string]string{"Authorization": ""}}
	for _, pair := range [][]config.ModelMeta{{direct, custom}, {custom, direct}, {custom, blocked}, {blocked, custom}} {
		c, ok := capture(config.ProviderMeta{Models: pair})
		wantConsent := pair[0].ID != blocked.ID && pair[1].ID != blocked.ID
		if ok != wantConsent || ok && !c.routes.custom {
			t.Errorf("wrong policy for %s, %s", pair[0].ID, pair[1].ID)
		}
	}
	p := config.ProviderMeta{BaseURL: usageGateway, ModelOverrides: map[string]json.RawMessage{"glm-5.3": json.RawMessage(`{"baseUrl":"` + official + `"}`)}}
	if c, ok := capture(p); !ok || !c.routes.custom {
		t.Error("inactive account ignored provider gateway")
	}
	p.ModelOverrides["glm-5.3"] = json.RawMessage(`{"headers":{"X-Goog-API-Key":""}}`)
	if _, ok := capture(p); ok {
		t.Error("provider gateway masked an unsafe override")
	}
}
