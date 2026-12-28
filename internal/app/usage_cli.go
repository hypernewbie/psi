package app

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/hypernewbie/psi/internal/argv"
	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
)

const usageCLISyntax = "Usage: psi usage --provider <id> [--json] [--allow-custom-endpoint] [--help]"

var usageCLIHelp = usageCLISyntax + `

Read one configured provider's usage without starting the interactive terminal.
One GET at most, with a ten-second deadline and a 64 KiB response limit.
No retries, redirects, proxy, credential refresh or session. --json writes one
report to stdout, including lookup errors. Exit: 0 report/help, 1 failure,
2 invalid arguments.

With a custom inference endpoint, --allow-custom-endpoint sends the credential
directly to the official provider, not the gateway, for this lookup only.

Providers: ` + strings.Join(usageProviders, ", ") + "\n"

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
		if !eligible || (capture.routes.custom && !options.allowCustom) {
			reason = usageReasonIneligible
			if eligible && !options.json {
				return writeUsageCLITextFailure(stderr, options.providerID, usageReason(string(reason)+". "+usageConsentTitle+". "+usageConsentWarning(options.providerID)+" Use --allow-custom-endpoint to confirm."))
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
	if ctx.Err() != nil {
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
	for _, row := range report.readingRows() {
		if _, err := fmt.Fprintln(w, "  "+row.text); err != nil {
			return err
		}
	}
	return nil
}

type usageCLIJSONEnvelope struct {
	SchemaVersion int                           `json:"schemaVersion"`
	CheckedAt     string                        `json:"checkedAt"`
	Providers     map[string]usageCLIJSONResult `json:"providers"`
}

type usageCLIJSONResult struct {
	Name         string                `json:"name"`
	Status       string                `json:"status"`
	Code         string                `json:"code,omitempty"`
	LimitReached bool                  `json:"limitReached,omitempty"`
	Windows      []usageCLIJSONWindow  `json:"windows,omitempty"`
	Available    *bool                 `json:"available,omitempty"`
	Balances     []usageCLIJSONBalance `json:"balances,omitempty"`
}

type usageCLIJSONWindow struct {
	Name             string   `json:"name"`
	RemainingPercent *float64 `json:"remainingPercent,omitempty"`
}

type usageCLIJSONBalance struct {
	Currency string `json:"currency"`
	Total    string `json:"total"`
	Granted  string `json:"granted,omitempty"`
	ToppedUp string `json:"toppedUp,omitempty"`
}

func usageRemainingPercent(used float64) *float64 {
	left := 100 - used
	return &left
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
		case "opencode-go":
			providerResult.LimitReached = report.detail.LimitReached
			for _, window := range report.detail.Windows {
				if window.Used == nil {
					continue
				}
				var name string
				switch window.Kind {
				case provider.UsageWindowFiveHour:
					name = "five_hour"
				case provider.UsageWindowRolling:
					name = "rolling"
				case provider.UsageWindowWeekly:
					name = "weekly"
				case provider.UsageWindowMonthly:
					name = "monthly"
				}
				w := usageCLIJSONWindow{Name: name}
				if window.Used != nil {
					w.RemainingPercent = usageRemainingPercent(*window.Used)
				}
				providerResult.Windows = append(providerResult.Windows, w)
			}
		case "deepseek":
			providerResult.Available = report.balance.Available
			for _, amount := range report.balance.Balances {
				providerResult.Balances = append(providerResult.Balances, usageCLIJSONBalance{
					Currency: amount.Currency, Total: amount.Total, Granted: amount.Granted, ToppedUp: amount.ToppedUp,
				})
			}
		}
	}
	return usageCLIJSONEnvelope{
		SchemaVersion: 1,
		CheckedAt:     checkedAt,
		Providers:     map[string]usageCLIJSONResult{providerID: providerResult},
	}
}

func usageCLIErrorCode(result provider.QuotaUsageResult, reason usageReason, ctx context.Context) string {
	if ctx != nil && ctx.Err() != nil {
		return "timeout"
	}
	switch result.Status {
	case 401, 403:
		return "rejected"
	case 408:
		return "timeout"
	case 429:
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
