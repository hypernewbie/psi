package app

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/hypernewbie/psi/internal/argv"
	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/i18n"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/terminal"
)

const usageCLICommand = "psi usage --provider <id> [--json] [--allow-custom-endpoint] [--help]"
const usageCLISyntax = "Usage: " + usageCLICommand

var usageCLIProviderIDs = strings.Join(usageProviders, ", ")

var usageCLIHelp = usageCLISyntax + `

Read one configured provider's usage without starting the interactive terminal.
One GET at most, with a ten-second deadline and a 64 KiB response limit.
No retries, redirects, proxy, credential refresh or session. --json writes one
report to stdout, including lookup errors. Exit: 0 report/help, 1 lookup or
output failure, 2 invalid arguments.

With a custom inference endpoint, --allow-custom-endpoint sends the credential
directly to the official provider, not the gateway, for this lookup only.

Providers: ` + usageCLIProviderIDs + "\n"

type usageCLIOptions struct {
	allowCustom bool
	providerID  string
	help        bool
	json        bool
}

type usageCLIExitError struct {
	code int
}

func (usageCLIExitError) Error() string { return "usage command reported its result" }

// UsageCLIExitCode reports an exit status already handled by the usage CLI.
func UsageCLIExitCode(err error) (int, bool) {
	cliError, ok := err.(usageCLIExitError)
	if !ok {
		return 0, false
	}
	return cliError.code, true
}

func usageCLIExit(code int) error { return usageCLIExitError{code: code} }

func parseUsageCLIArgs(args []string) (usageCLIOptions, error) {
	var options usageCLIOptions
	var providerCount int
	flags := flag.NewFlagSet("psi usage", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Func("provider", "provider ID", func(value string) error {
		providerCount++
		options.providerID = value
		return nil
	})
	flags.BoolVar(&options.allowCustom, "allow-custom-endpoint", false, "allow a direct usage request for a custom inference endpoint")
	flags.BoolVar(&options.json, "json", false, "write one JSON report")
	flags.BoolVar(&options.help, "help", false, "show usage help")
	rest, err := argv.Parse(flags, args, argv.Rules{})
	if err != nil || len(rest.Positionals) != 0 || len(rest.Tail) != 0 || providerCount > 1 {
		return usageCLIOptions{}, fmt.Errorf("invalid usage arguments")
	}
	if providerCount == 0 && options.help {
		return options, nil
	}
	options.providerID = strings.ToLower(options.providerID)
	if !usageSupported(options.providerID) {
		return usageCLIOptions{}, fmt.Errorf("invalid usage arguments")
	}
	return options, nil
}

func runUsageCLI(args []string, stdout, stderr io.Writer, agentDir string, loadModels func(string) (*config.ModelsFile, error), lookup func(context.Context, usageCapture, time.Time) (provider.QuotaUsageResult, usageReason)) error {
	return runUsageCLIWithContext(args, stdout, stderr, agentDir, loadModels, lookup, time.Now, context.Background())
}

func runUsageCLIWithContext(args []string, stdout, stderr io.Writer, agentDir string, loadModels func(string) (*config.ModelsFile, error), lookup func(context.Context, usageCapture, time.Time) (provider.QuotaUsageResult, usageReason), now func() time.Time, parent context.Context) error {
	options, err := parseUsageCLIArgs(args)
	if err != nil {
		message := "psi usage: invalid arguments; run 'psi usage --help' for help\n"
		if len(args) == 0 {
			message = usageCLISyntax + "\n"
		}
		if _, writeErr := io.WriteString(stderr, message); writeErr != nil {
			return usageCLIExit(1)
		}
		return usageCLIExit(2)
	}
	if options.help {
		if _, err := io.WriteString(stdout, usageCLIHelp); err != nil {
			return reportCLIOutputFailure(stderr)
		}
		return nil
	}
	if now == nil {
		now = time.Now
	}
	if parent == nil {
		parent = context.Background()
	}
	checkedAt := ""
	if options.json {
		checkedAt = now().UTC().Format(time.RFC3339)
	}
	if loadModels == nil {
		loadModels = config.LoadModels
	}
	if lookup == nil {
		lookup = lookupUsage
	}
	ctx, cancel := context.WithTimeout(parent, usageLookupTimeout)
	defer cancel()

	var result provider.QuotaUsageResult
	var reason usageReason
	models, loadErr := loadModels(filepath.Join(agentDir, "models.json"))
	switch {
	case ctx.Err() != nil:
		reason = usageReasonTimeout
	case loadErr != nil:
		reason = usageReasonUnreadable
	default:
		capture, eligible := usageCaptureForModels(models, agentDir, options.providerID)
		needsConsent := eligible && capture.routes.custom && !options.allowCustom
		if !eligible || needsConsent {
			reason = usageReasonIneligible
			if needsConsent && !options.json {
				message := reason + ". " + usageConsentTitle + ". " + usageReason(usageConsentWarning(options.providerID))
				return writeUsageCLITextFailure(stderr, options.providerID, message+" Use --allow-custom-endpoint to confirm.")
			}
		} else {
			capture.consent = capture.routes.custom
			capture.refresh = func(ctx context.Context) (usageCapture, usageReason) {
				if ctx.Err() != nil {
					return usageCapture{}, usageReasonTimeout
				}
				latest, err := loadModels(filepath.Join(agentDir, "models.json"))
				if ctx.Err() != nil {
					return usageCapture{}, usageReasonTimeout
				}
				if err != nil {
					return usageCapture{}, usageReasonUnreadable
				}
				refreshed, ok := usageCaptureForModels(latest, agentDir, options.providerID)
				if !ok || !capture.routes.equal(refreshed.routes) {
					return usageCapture{}, usageReasonIneligible
				}
				return refreshed, ""
			}
			result, reason = lookup(ctx, capture, time.Time{})
		}
	}
	// The panel groups HTTP 408 with transient failures. Both CLI formats
	// distinguish a request timeout from other service failures.
	if ctx.Err() != nil || result.Status == http.StatusRequestTimeout {
		reason = usageReasonTimeout
	}
	report := usageReportFromResult(options.providerID, result, reason)
	if !report.usable() && report.reason == "" {
		report.reason = usageReasonUnreadable
		reason = usageReasonUnreadable
	}
	if options.json {
		if err := writeUsageCLIJSON(stdout, usageCLIJSONReport(options.providerID, report, result, reason, checkedAt, ctx)); err != nil {
			return reportCLIOutputFailure(stderr)
		}
		if !report.usable() {
			return usageCLIExit(1)
		}
		return nil
	}
	if !report.usable() {
		return writeUsageCLITextFailure(stderr, options.providerID, report.reason)
	}
	if err := writeUsageCLIText(stdout, report); err != nil {
		return reportCLIOutputFailure(stderr)
	}
	return nil
}

func reportCLIOutputFailure(stderr io.Writer) error {
	_, _ = io.WriteString(stderr, "psi usage: output failed\n")
	return usageCLIExit(1)
}

func writeUsageCLITextFailure(stderr io.Writer, providerID string, reason usageReason) error {
	_, _ = fmt.Fprintf(stderr, "psi usage: %s: %s\n", usageProviderName(providerID), reason)
	return usageCLIExit(1)
}

func writeUsageCLIText(w io.Writer, report usageReport) error {
	if _, err := fmt.Fprintln(w, report.title()); err != nil {
		return err
	}
	// The standalone command does not load the interactive language setting.
	for _, row := range report.readingRows(false) {
		if _, err := fmt.Fprintln(w, "  "+row.text); err != nil {
			return err
		}
	}
	return nil
}

func codexUsageRows(chinese bool, detail *provider.CodexUsageDetail) []usageRow {
	var rows []usageRow
	add := func(text string) { rows = append(rows, usageRow{text: text, token: terminal.TokenText}) }
	if detail.Plan != "" {
		add(usageText(chinese, "codex.plan", detail.Plan))
	}
	rows = append(rows, codexRateRows(chinese, usageText(chinese, "codex.rate"), false, detail.RateLimit)...)
	if credits := detail.Credits; credits != nil {
		if credits.HasCredits != nil {
			if *credits.HasCredits {
				add(usageText(chinese, "codex.credits-available"))
			} else {
				add(usageText(chinese, "codex.credits-none"))
			}
		}
		if credits.Unlimited != nil {
			if *credits.Unlimited {
				add(usageText(chinese, "codex.credits-unlimited"))
			} else {
				add(usageText(chinese, "codex.credits-not-unlimited"))
			}
		}
		if credits.Balance != "" {
			add(usageText(chinese, "codex.credits-balance", credits.Balance))
		}
	}
	if control := detail.SpendControl; control != nil {
		if control.Reached != nil {
			add(usageText(chinese, "codex.spend", usageReachedLabel(chinese, *control.Reached)))
		}
		if limit := control.IndividualLimit; limit != nil {
			if limit.Limit != "" {
				add(usageText(chinese, "codex.individual", limit.Limit))
			}
			if limit.Used != "" {
				add(usageText(chinese, "codex.individual-used", limit.Used))
			}
			if limit.UsedPercent != nil {
				add(usageText(chinese, "codex.individual-used", fmt.Sprintf("%d%%", *limit.UsedPercent)))
			}
			if limit.Remaining != "" {
				add(usageText(chinese, "codex.individual-remaining", limit.Remaining))
			}
			if limit.RemainingPercent != nil {
				add(usageText(chinese, "codex.individual-remaining", fmt.Sprintf("%d%%", *limit.RemainingPercent)))
			}
			if reset := codexResetLabel(chinese, usageText(chinese, "codex.individual-label"), limit.ResetAt, limit.ResetAfterSeconds); reset != "" {
				add(reset)
			}
		}
	}
	for i, extra := range detail.AdditionalRateLimits {
		rows = append(rows, codexRateRows(chinese, usageText(chinese, "codex.additional", i+1), true, extra)...)
	}
	if detail.RateLimitReachedType != "" {
		add(codexReachedTypePhrase(chinese, detail.RateLimitReachedType))
	}
	return rows
}

func usageReachedLabel(chinese, reached bool) string {
	if reached {
		return usageText(chinese, "codex.reached")
	}
	return usageText(chinese, "codex.not-reached")
}

func codexRateRows(chinese bool, label string, showLabelWithoutState bool, rate *provider.CodexUsageRateLimit) []usageRow {
	if rate == nil {
		return nil
	}
	var rows []usageRow
	if rate.Allowed != nil {
		key := i18n.Key("codex.allowed")
		if !*rate.Allowed {
			key = "codex.blocked"
		}
		rows = append(rows, usageRow{text: usageText(chinese, key, label), token: terminal.TokenText})
	} else if showLabelWithoutState {
		rows = append(rows, usageRow{text: label, token: terminal.TokenText})
	}
	if rate.LimitReached != nil {
		rows = append(rows, usageRow{text: usageText(chinese, "codex.limit-state", usageReachedLabel(chinese, *rate.LimitReached)), token: terminal.TokenText})
	}
	for _, slot := range rate.Unavailable {
		rows = append(rows, usageWindowRow(chinese, usageText(chinese, codexUsageWindowKey(provider.CodexUsageWindow{Name: slot})), nil))
	}
	sameLabel := len(rate.Windows) == 2 && codexUsageWindowKey(rate.Windows[0]) == codexUsageWindowKey(rate.Windows[1])
	for _, window := range rate.Windows {
		name := usageText(chinese, codexUsageWindowKey(window))
		if sameLabel {
			name += " (" + window.Name + ")"
		}
		rows = append(rows, usageWindowRow(chinese, name, usageDetailDisplayUsed(&window.UsedPercent)))
		if reset := codexResetLabel(chinese, name, window.ResetAt, window.ResetAfterSeconds); reset != "" {
			rows = append(rows, usageRow{text: reset, token: terminal.TokenMuted})
		}
	}
	return rows
}

const (
	codexFiveHourWindowSeconds int64 = 5 * 60 * 60
	codexWeeklyWindowSeconds   int64 = 7 * 24 * 60 * 60
)

func codexUsageWindowKey(window provider.CodexUsageWindow) i18n.Key {
	switch {
	case window.WindowSeconds != nil && *window.WindowSeconds == codexFiveHourWindowSeconds:
		return "window.five-hour"
	case window.WindowSeconds != nil && *window.WindowSeconds == codexWeeklyWindowSeconds:
		return "window.weekly"
	case window.Name == "primary":
		return "codex.primary"
	default:
		return "codex.secondary"
	}
}

func codexResetLabel(chinese bool, label string, resetAt *time.Time, resetAfter *int64) string {
	if resetAt != nil {
		return usageText(chinese, "codex.reset-at", label, resetAt.UTC().Format(time.RFC3339))
	}
	if resetAfter != nil {
		return usageText(chinese, "codex.reset-after", label, *resetAfter)
	}
	return ""
}

func codexReachedTypePhrase(chinese bool, kind string) string {
	switch kind {
	case "rate_limit_reached":
		return usageText(chinese, "codex.reason-rate")
	case "workspace_owner_credits_depleted":
		return usageText(chinese, "codex.reason-owner-credits")
	case "workspace_member_credits_depleted":
		return usageText(chinese, "codex.reason-member-credits")
	case "workspace_owner_usage_limit_reached":
		return usageText(chinese, "codex.reason-owner-limit")
	case "workspace_member_usage_limit_reached":
		return usageText(chinese, "codex.reason-member-limit")
	default:
		return usageText(chinese, "codex.reason-unknown")
	}
}

type usageCLIJSONEnvelope struct {
	SchemaVersion int                           `json:"schemaVersion"`
	CheckedAt     string                        `json:"checkedAt"`
	Providers     map[string]usageCLIJSONResult `json:"providers"`
}

type usageCLIJSONResult struct {
	Name                 string                             `json:"name"`
	Status               string                             `json:"status"`
	Code                 string                             `json:"code,omitempty"`
	LowestModel          bool                               `json:"lowestModel,omitempty"`
	Windows              []usageCLIJSONWindow               `json:"windows,omitempty"`
	Plan                 string                             `json:"plan,omitempty"`
	RateLimit            *usageCLICodexRateLimit            `json:"rateLimit,omitempty"`
	Credits              *usageCLICodexCredits              `json:"credits,omitempty"`
	SpendControl         *usageCLICodexSpendControl         `json:"spendControl,omitempty"`
	AdditionalRateLimits []usageCLICodexAdditionalRateLimit `json:"additionalRateLimits,omitempty"`
	RateLimitReachedType string                             `json:"rateLimitReachedType,omitempty"`
	Available            *bool                              `json:"available,omitempty"`
	Balances             []usageCLIJSONBalance              `json:"balances,omitempty"`
}

type usageCLIJSONWindow struct {
	Name             string   `json:"name"`
	RemainingPercent *float64 `json:"remainingPercent,omitempty"`
	Unlimited        bool     `json:"unlimited,omitempty"`
}

type usageCLIJSONBalance struct {
	Currency string `json:"currency"`
	Total    string `json:"total"`
	Granted  string `json:"granted,omitempty"`
	ToppedUp string `json:"toppedUp,omitempty"`
}

type usageCLICodexRateLimit struct {
	Allowed      *bool                 `json:"allowed,omitempty"`
	LimitReached *bool                 `json:"limitReached,omitempty"`
	Windows      []usageCLICodexWindow `json:"windows,omitempty"`
}

type usageCLICodexWindow struct {
	Name              string  `json:"name"`
	RemainingPercent  float64 `json:"remainingPercent"`
	WindowSeconds     *int64  `json:"windowSeconds,omitempty"`
	ResetAfterSeconds *int64  `json:"resetAfterSeconds,omitempty"`
	ResetAt           string  `json:"resetAt,omitempty"`
}

type usageCLICodexCredits struct {
	HasCredits *bool  `json:"hasCredits,omitempty"`
	Unlimited  *bool  `json:"unlimited,omitempty"`
	Balance    string `json:"balance,omitempty"`
}

type usageCLICodexSpendControl struct {
	Reached         *bool                         `json:"reached,omitempty"`
	IndividualLimit *usageCLICodexIndividualLimit `json:"individualLimit,omitempty"`
}

type usageCLICodexIndividualLimit struct {
	Limit             string `json:"limit,omitempty"`
	Used              string `json:"used,omitempty"`
	Remaining         string `json:"remaining,omitempty"`
	UsedPercent       *int64 `json:"usedPercent,omitempty"`
	RemainingPercent  *int64 `json:"remainingPercent,omitempty"`
	ResetAfterSeconds *int64 `json:"resetAfterSeconds,omitempty"`
	ResetAt           string `json:"resetAt,omitempty"`
}

type usageCLICodexAdditionalRateLimit struct {
	RateLimit *usageCLICodexRateLimit `json:"rateLimit,omitempty"`
}

func usageRemainingPercent(used float64) *float64 {
	left := 100 - used
	return &left
}

func usageCLIJSONWindows(windows []provider.UsageWindow) []usageCLIJSONWindow {
	var rows []usageCLIJSONWindow
	for _, window := range windows {
		_, name := usageWindowNames(window.Kind)
		if name == "" {
			continue
		}
		if window.Unlimited {
			rows = append(rows, usageCLIJSONWindow{Name: name, Unlimited: true})
			continue
		}
		used := usageDetailDisplayUsed(window.Used)
		if used != nil {
			rows = append(rows, usageCLIJSONWindow{Name: name, RemainingPercent: usageRemainingPercent(*used)})
		}
	}
	return rows
}

func usageCLIJSONReport(providerID string, report usageReport, result provider.QuotaUsageResult, reason usageReason, checkedAt string, ctx context.Context) usageCLIJSONEnvelope {
	providerResult := usageCLIJSONResult{Name: usageProviderName(providerID), Status: "error", Code: usageCLIErrorCode(result, reason, ctx)}
	if report.usable() {
		providerResult.Status, providerResult.Code = "ok", ""
		switch providerID {
		case "zai":
			if report.plan.FiveHour != nil {
				providerResult.Windows = append(providerResult.Windows, usageCLIJSONWindow{Name: "five_hour", RemainingPercent: usageRemainingPercent(*report.plan.FiveHour)})
			}
			if report.plan.Weekly != nil {
				providerResult.Windows = append(providerResult.Windows, usageCLIJSONWindow{Name: "weekly", RemainingPercent: usageRemainingPercent(*report.plan.Weekly)})
			}
		case "deepseek":
			providerResult.Available = report.balance.Available
			for _, amount := range report.balance.Balances {
				providerResult.Balances = append(providerResult.Balances, usageCLIJSONBalance{
					Currency: amount.Currency, Total: amount.Total, Granted: amount.Granted, ToppedUp: amount.ToppedUp,
				})
			}
		case "openai-codex":
			providerResult.Plan = report.codex.Plan
			providerResult.RateLimit = usageCLIJSONCodexRateLimit(report.codex.RateLimit)
			providerResult.Credits = usageCLIJSONCodexCredits(report.codex.Credits)
			providerResult.SpendControl = usageCLIJSONCodexSpendControl(report.codex.SpendControl)
			for _, additional := range report.codex.AdditionalRateLimits {
				providerResult.AdditionalRateLimits = append(providerResult.AdditionalRateLimits, usageCLICodexAdditionalRateLimit{
					RateLimit: usageCLIJSONCodexRateLimit(additional),
				})
			}
			providerResult.RateLimitReachedType = report.codex.RateLimitReachedType
		case "minimax":
			providerResult.LowestModel = report.detail.LowestModel
			providerResult.Windows = usageCLIJSONWindows(report.detail.Windows)
		case "kimi-coding":
			providerResult.Windows = usageCLIJSONWindows(report.detail.Windows)
		}
	}
	return usageCLIJSONEnvelope{
		SchemaVersion: 1,
		CheckedAt:     checkedAt,
		Providers:     map[string]usageCLIJSONResult{providerID: providerResult},
	}
}

func usageCLIJSONCodexRateLimit(rateLimit *provider.CodexUsageRateLimit) *usageCLICodexRateLimit {
	if !rateLimit.Usable() {
		return nil
	}
	converted := &usageCLICodexRateLimit{Allowed: rateLimit.Allowed, LimitReached: rateLimit.LimitReached}
	for _, window := range rateLimit.Windows {
		used := usageDetailDisplayUsed(&window.UsedPercent)
		item := usageCLICodexWindow{
			Name: window.Name, RemainingPercent: *usageRemainingPercent(*used),
			WindowSeconds: window.WindowSeconds, ResetAfterSeconds: window.ResetAfterSeconds,
		}
		if window.ResetAt != nil {
			item.ResetAt = window.ResetAt.UTC().Format(time.RFC3339)
		}
		converted.Windows = append(converted.Windows, item)
	}
	return converted
}

func usageCLIJSONCodexCredits(credits *provider.CodexUsageCredits) *usageCLICodexCredits {
	if credits == nil {
		return nil
	}
	return &usageCLICodexCredits{HasCredits: credits.HasCredits, Unlimited: credits.Unlimited, Balance: credits.Balance}
}

func usageCLIJSONCodexSpendControl(control *provider.CodexUsageSpendControl) *usageCLICodexSpendControl {
	if control == nil {
		return nil
	}
	converted := &usageCLICodexSpendControl{Reached: control.Reached}
	if limit := control.IndividualLimit; limit != nil {
		item := &usageCLICodexIndividualLimit{
			Limit: limit.Limit, Used: limit.Used, Remaining: limit.Remaining,
			UsedPercent: limit.UsedPercent, RemainingPercent: limit.RemainingPercent,
			ResetAfterSeconds: limit.ResetAfterSeconds,
		}
		if limit.ResetAt != nil {
			item.ResetAt = limit.ResetAt.UTC().Format(time.RFC3339)
		}
		converted.IndividualLimit = item
	}
	return converted
}

func usageCLIErrorCode(result provider.QuotaUsageResult, reason usageReason, ctx context.Context) string {
	if ctx != nil && ctx.Err() != nil {
		return "timeout"
	}
	switch result.Status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return "rejected"
	case http.StatusTooManyRequests:
		return "rate_limited"
	}
	switch reason {
	case usageReasonNoCredential, usageReasonChangedKey:
		return "no_credential"
	case usageReasonIneligible:
		return "ineligible"
	case usageReasonAuthBusy:
		return "auth_busy"
	case usageReasonRejectedKey:
		return "rejected"
	case usageReasonRateLimited:
		return "rate_limited"
	case usageReasonTimeout:
		return "timeout"
	case usageReasonTransient:
		if result.Outcome == provider.QuotaUsageTemporarilyUnavailable {
			return "transient"
		}
		return "unreadable"
	case usageReasonUnreadable, usageReasonChangedConfig, usageReasonUnsupported, usageReasonInactive:
		return "unreadable"
	default:
		if result.Outcome == provider.QuotaUsageNoCredential {
			return "no_credential"
		}
		return "unreadable"
	}
}

func writeUsageCLIJSON(w io.Writer, report usageCLIJSONEnvelope) error {
	return json.NewEncoder(w).Encode(report)
}
