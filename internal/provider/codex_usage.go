package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"time"

	"github.com/hypernewbie/psi/internal/secretmem"
)

const (
	codexQuotaEndpoint   = "https://chatgpt.com/backend-api/wham/usage"
	codexQuotaUserAgent  = "psi-chatgpt-usage"
	codexQuotaAccountMax = 1024
)

// CodexUsageDetail contains validated quota fields from the manual Codex path.
type CodexUsageDetail struct {
	Plan                  string
	PlanKnown             bool
	RateLimit             *CodexUsageRateLimit
	Credits               *CodexUsageCredits
	SpendControl          *CodexUsageSpendControl
	AdditionalRateLimits  []CodexUsageAdditionalRateLimit
	RateLimitReachedType  string
	RateLimitReachedKnown bool
}

// CodexUsageRateLimit contains only validated flags and windows.
type CodexUsageRateLimit struct {
	Allowed      *bool
	LimitReached *bool
	Unavailable  []string // Supplied invalid slots for display only, never evidence of a reading.
	Windows      []CodexUsageWindow
}

// CodexUsageWindow holds one server-reported percentage and optional resets.
type CodexUsageWindow struct {
	Name              string
	UsedPercent       float64
	WindowSeconds     *int64
	ResetAfterSeconds *int64
	ResetAt           *time.Time
}

// CodexUsageCredits holds independent reported credit fields.
type CodexUsageCredits struct {
	HasCredits *bool
	Unlimited  *bool
	Balance    *string
}

// CodexUsageSpendControl holds the reached flag and optional individual limit.
type CodexUsageSpendControl struct {
	Reached         *bool
	IndividualLimit *CodexUsageIndividualLimit
}

// CodexUsageIndividualLimit holds validated money, percentages, and resets.
type CodexUsageIndividualLimit struct {
	Limit             *string
	Used              *string
	Remaining         *string
	UsedPercent       *int
	RemainingPercent  *int
	ResetAfterSeconds *int64
	ResetAt           *time.Time
}

// CodexUsageAdditionalRateLimit holds one independently validated extra limit.
type CodexUsageAdditionalRateLimit struct {
	RateLimit *CodexUsageRateLimit
}

func (detail *CodexUsageDetail) Usable() bool {
	return detail != nil && (detail.PlanKnown || detail.RateLimit != nil && detail.RateLimit.Usable() ||
		detail.Credits != nil && detail.Credits.Usable() || detail.SpendControl != nil && detail.SpendControl.Usable() ||
		len(detail.AdditionalRateLimits) > 0 || detail.RateLimitReachedKnown)
}

func (rateLimit *CodexUsageRateLimit) Usable() bool {
	return rateLimit != nil && (rateLimit.Allowed != nil || rateLimit.LimitReached != nil || len(rateLimit.Windows) > 0)
}

func (credits *CodexUsageCredits) Usable() bool {
	return credits != nil && (credits.HasCredits != nil || credits.Unlimited != nil || credits.Balance != nil)
}

func (control *CodexUsageSpendControl) Usable() bool {
	return control != nil && (control.Reached != nil || control.IndividualLimit != nil)
}

// CodexUsageCredential is one read-only snapshot of Pi's Codex OAuth entry.
// It is never refreshed or written back by the quota path.
type CodexUsageCredential struct {
	Access    string
	AccountID string
	Expires   time.Time
	EntryHash [32]byte
}

// ReadCodexUsageCredential reads the selected openai-codex OAuth entry without
// taking the shared auth lease, refreshing, or writing. A symlink to a regular
// target is followed; missing, expired, unsafe, and non-OAuth entries fail
// closed.
func ReadCodexUsageCredential(authPath string, now time.Time) (CodexUsageCredential, bool) {
	auth := &CodexAuth{Path: authPath}
	target, err := resolveAuthTarget(auth.Path)
	if err != nil {
		return CodexUsageCredential{}, false
	}
	all, entry, err := auth.loadTarget(target)
	if err != nil {
		return CodexUsageCredential{}, false
	}
	defer ReleaseAuthEntries(all)

	if entry.Access == "" || entry.Expires <= now.UnixMilli() {
		return CodexUsageCredential{}, false
	}
	account, err := codexAccount(entry)
	if err != nil || !safeQuotaHeaderValue(entry.Access, quotaBodyLimit) {
		return CodexUsageCredential{}, false
	}
	if !safeQuotaHeaderValue(account, codexQuotaAccountMax) {
		return CodexUsageCredential{}, false
	}
	return CodexUsageCredential{
		Access:    entry.Access,
		AccountID: account,
		Expires:   time.UnixMilli(entry.Expires),
		EntryHash: sha256.Sum256(all["openai-codex"]),
	}, true
}

// FetchCodexUsage performs at most one GET against the fixed ChatGPT usage
// endpoint. The caller's context is bounded here as well. It never retries,
// redirects, refreshes credentials, or consults environment/API-key fallbacks.
// A start at or before notBefore is skipped so a caller can keep starts apart.
// authPath is re-read after a usable response so a credential replacement
// during the request discards the sample.
func FetchCodexUsage(ctx context.Context, authPath string, credential CodexUsageCredential, notBefore time.Time) QuotaUsageResult {
	return fetchCodexUsage(ctx, authPath, credential, notBefore, newQuotaHTTPClient(nil))
}

// FetchCodexUsageDetail borrows the snapshot for one GET. The caller checks
// for OAuth replacement after reloading the local configuration.
func FetchCodexUsageDetail(ctx context.Context, credential CodexUsageCredential, notBefore time.Time, transport http.RoundTripper) QuotaUsageResult {
	return fetchCodexUsageWith(ctx, "", credential, notBefore, newUsageHTTPClient(transport), strictUsageJSON)
}

func fetchCodexUsage(ctx context.Context, authPath string, credential CodexUsageCredential, notBefore time.Time, client *http.Client) QuotaUsageResult {
	return fetchCodexUsageWith(ctx, authPath, credential, notBefore, client, readRejectedQuotaBody)
}

func fetchCodexUsageWith(ctx context.Context, authPath string, credential CodexUsageCredential, notBefore time.Time, client *http.Client, bodyPolicy quotaBodyPolicy) QuotaUsageResult {
	if !safeQuotaHeaderValue(credential.Access, quotaBodyLimit) || !safeQuotaHeaderValue(credential.AccountID, codexQuotaAccountMax) {
		return QuotaUsageResult{Outcome: QuotaUsageNoCredential}
	}
	now := time.Now()
	if credential.Expires.IsZero() || !now.Before(credential.Expires) {
		return QuotaUsageResult{Outcome: QuotaUsageNoCredential}
	}
	if !notBefore.IsZero() && now.Before(notBefore) {
		return QuotaUsageResult{Outcome: QuotaUsageUnsupported}
	}

	// Authorization requires a string copy. HTTP can retain header copies.
	headers := http.Header{
		"Authorization":      {"Bearer " + credential.Access},
		"Chatgpt-Account-Id": {credential.AccountID},
		"Accept":             {"application/json"},
		"User-Agent":         {codexQuotaUserAgent},
	}
	if bodyPolicy == strictUsageJSON {
		return fetchQuotaWith(ctx, codexQuotaEndpoint, headers, client, bodyPolicy, parseCodexUsageDetail)
	}
	parse := func(body []byte) quotaSample {
		used, ok := parseCodexPrimaryUsedPercent(body)
		return quotaSample{values: [3]float64{used}, ok: ok}
	}
	result := fetchQuotaWith(ctx, codexQuotaEndpoint, headers, client, bodyPolicy, parse)
	if !result.Sample {
		return result
	}

	// A replacement during the GET makes the sample unusable. This
	// read is local and does not refresh or acquire the auth lease. Transport
	// tests may omit the path; production always supplies it.
	expiresAt := credential.Expires
	if authPath != "" {
		latest, ok := ReadCodexUsageCredential(authPath, time.Now())
		if !ok || latest.EntryHash != credential.EntryHash {
			return QuotaUsageResult{Outcome: QuotaUsageNoCredential, Status: result.Status, StartedAt: result.StartedAt}
		}
		expiresAt = latest.Expires
	}
	result.ExpiresAt = expiresAt
	result.EntryHash = credential.EntryHash
	return result
}

func parseCodexUsageDetail(data []byte) quotaSample {
	envelope := usageDetailObject(data)
	defer releaseRawEntries(envelope)
	if envelope == nil {
		return quotaSample{}
	}

	detail := &CodexUsageDetail{}
	if raw, present := envelope["plan_type"]; present {
		var plan string
		if !isCodexNull(raw) && json.Unmarshal(raw, &plan) == nil {
			detail.Plan = plan
			detail.PlanKnown = isKnownCodexPlan(plan) && plan != "unknown"
			if !isKnownCodexPlan(plan) {
				detail.Plan = "unknown"
			}
		}
	}
	if raw, present := envelope["rate_limit"]; present {
		detail.RateLimit = parseCodexUsageRateLimit(raw)
	}
	if raw, present := envelope["credits"]; present {
		detail.Credits = parseCodexUsageCredits(raw)
	}
	if raw, present := envelope["spend_control"]; present {
		detail.SpendControl = parseCodexUsageSpendControl(raw)
	}
	if raw, present := envelope["additional_rate_limits"]; present {
		detail.AdditionalRateLimits = parseCodexAdditionalRateLimits(raw)
	}
	if raw, present := envelope["rate_limit_reached_type"]; present {
		detail.RateLimitReachedType, detail.RateLimitReachedKnown = parseCodexReachedType(raw)
	}
	if !detail.Usable() {
		return quotaSample{}
	}

	return quotaSample{codex: detail}
}

func parseCodexUsageRateLimit(raw json.RawMessage) *CodexUsageRateLimit {
	if isCodexNull(raw) {
		return nil
	}
	fields := usageObject(raw)
	defer releaseRawEntries(fields)
	rateLimit := &CodexUsageRateLimit{
		Allowed:      parseCodexOptionalBool(fields, "allowed"),
		LimitReached: parseCodexOptionalBool(fields, "limit_reached"),
	}
	for _, name := range []string{"primary", "secondary"} {
		rawWindow, present := fields[name+"_window"]
		if !present {
			continue
		}
		if window, ok := parseCodexUsageWindow(rawWindow, name); ok {
			rateLimit.Windows = append(rateLimit.Windows, window)
		} else {
			rateLimit.Unavailable = append(rateLimit.Unavailable, name)
		}
	}
	if !rateLimit.Usable() && len(rateLimit.Unavailable) == 0 {
		return nil
	}
	return rateLimit
}

func parseCodexUsageWindow(raw json.RawMessage, name string) (CodexUsageWindow, bool) {
	fields := usageObject(raw)
	defer releaseRawEntries(fields)
	used, ok := usageBoundedDecimal(fields["used_percent"], 100)
	if !ok {
		return CodexUsageWindow{}, false
	}
	window := CodexUsageWindow{Name: name, UsedPercent: used}
	window.WindowSeconds = parseCodexInt64(fields, "limit_window_seconds", 1, math.MaxInt64)
	window.ResetAfterSeconds = parseCodexInt64(fields, "reset_after_seconds", 0, math.MaxInt64)
	if seconds := parseCodexInt64(fields, "reset_at", 1, codexMaxResetUnixSeconds); seconds != nil {
		reset := time.Unix(*seconds, 0).UTC()
		window.ResetAt = &reset
	}
	return window, true
}

func parseCodexUsageCredits(raw json.RawMessage) *CodexUsageCredits {
	if isCodexNull(raw) {
		return nil
	}
	fields := usageObject(raw)
	defer releaseRawEntries(fields)
	credits := &CodexUsageCredits{
		HasCredits: parseCodexOptionalBool(fields, "has_credits"),
		Unlimited:  parseCodexOptionalBool(fields, "unlimited"),
	}
	if balance := formatUsageMoney(usageDecimalToken(fields["balance"])); balance != "" {
		credits.Balance = &balance
	}
	if !credits.Usable() {
		return nil
	}
	return credits
}

func parseCodexUsageSpendControl(raw json.RawMessage) *CodexUsageSpendControl {
	if isCodexNull(raw) {
		return nil
	}
	fields := usageObject(raw)
	defer releaseRawEntries(fields)
	control := &CodexUsageSpendControl{Reached: parseCodexOptionalBool(fields, "reached")}
	if rawLimit, present := fields["individual_limit"]; present {
		control.IndividualLimit = parseCodexUsageIndividualLimit(rawLimit)
	}
	if !control.Usable() {
		return nil
	}
	return control
}

func parseCodexUsageIndividualLimit(raw json.RawMessage) *CodexUsageIndividualLimit {
	if isCodexNull(raw) {
		return nil
	}
	fields := usageObject(raw)
	defer releaseRawEntries(fields)
	limit := &CodexUsageIndividualLimit{}
	if value, ok := parseCodexMoney(fields, "limit"); ok {
		limit.Limit = &value
	}
	if value, ok := parseCodexMoney(fields, "used"); ok {
		limit.Used = &value
	}
	if value, ok := parseCodexMoney(fields, "remaining"); ok {
		limit.Remaining = &value
	}
	limit.UsedPercent = parseCodexIntegerPercent(fields, "used_percent")
	limit.RemainingPercent = parseCodexIntegerPercent(fields, "remaining_percent")
	limit.ResetAfterSeconds = parseCodexInt64(fields, "reset_after_seconds", 0, math.MaxInt64)
	if seconds := parseCodexInt64(fields, "reset_at", 1, codexMaxResetUnixSeconds); seconds != nil {
		reset := time.Unix(*seconds, 0).UTC()
		limit.ResetAt = &reset
	}
	if !limit.Usable() {
		return nil
	}
	return limit
}

func (limit *CodexUsageIndividualLimit) Usable() bool {
	return limit != nil && (limit.Limit != nil || limit.Used != nil || limit.Remaining != nil ||
		limit.UsedPercent != nil || limit.RemainingPercent != nil)
}

func parseCodexAdditionalRateLimits(raw json.RawMessage) []CodexUsageAdditionalRateLimit {
	if isCodexNull(raw) {
		return nil
	}
	var entries []json.RawMessage
	defer func() { wipeQuotaRows(entries) }()
	if json.Unmarshal(raw, &entries) != nil {
		return nil
	}
	var limits []CodexUsageAdditionalRateLimit
	for _, entry := range entries {
		var fields map[string]json.RawMessage
		if json.Unmarshal(entry, &fields) != nil || fields == nil {
			releaseRawEntries(fields)
			continue
		}
		rateLimitRaw, present := fields["rate_limit"]
		rateLimit := (*CodexUsageRateLimit)(nil)
		if present {
			rateLimit = parseCodexUsageRateLimit(rateLimitRaw)
		}
		releaseRawEntries(fields)
		if rateLimit.Usable() {
			limits = append(limits, CodexUsageAdditionalRateLimit{RateLimit: rateLimit})
		}
	}
	return limits
}

func parseCodexReachedType(raw json.RawMessage) (string, bool) {
	if isCodexNull(raw) {
		return "", false
	}
	fields := usageObject(raw)
	defer releaseRawEntries(fields)
	var value string
	rawType, present := fields["type"]
	if !present || isCodexNull(rawType) || json.Unmarshal(rawType, &value) != nil {
		return "", false
	}
	switch value {
	case "rate_limit_reached", "workspace_owner_credits_depleted", "workspace_member_credits_depleted",
		"workspace_owner_usage_limit_reached", "workspace_member_usage_limit_reached":
		return value, true
	default:
		return "unknown", false
	}
}

func parseCodexOptionalBool(fields map[string]json.RawMessage, name string) *bool {
	raw, present := fields[name]
	if !present || isCodexNull(raw) {
		return nil
	}
	var value bool
	if json.Unmarshal(raw, &value) != nil {
		return nil
	}
	return &value
}

func parseCodexMoney(fields map[string]json.RawMessage, name string) (string, bool) {
	raw, present := fields[name]
	if !present || isCodexNull(raw) {
		return "", false
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	formatted := formatUsageMoney(value)
	return formatted, formatted != ""
}

func parseCodexIntegerPercent(fields map[string]json.RawMessage, name string) *int {
	value := parseCodexInt64(fields, name, 0, 100)
	if value == nil {
		return nil
	}
	converted := int(*value)
	return &converted
}

func parseCodexInt64(fields map[string]json.RawMessage, name string, minimum, maximum int64) *int64 {
	raw, present := fields[name]
	if !present || isCodexNull(raw) {
		return nil
	}
	var value int64
	if json.Unmarshal(raw, &value) != nil || value < minimum || value > maximum {
		return nil
	}
	return &value
}

func isCodexNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func isKnownCodexPlan(plan string) bool {
	switch plan {
	case "guest", "free", "go", "plus", "pro", "prolite", "promax", "free_workspace", "team",
		"self_serve_business_prolite", "self_serve_business_usage_based", "business", "ent26",
		"enterprise_cbp_automation", "enterprise_cbp_usage_based", "education", "quorum", "k12",
		"enterprise", "edu", "edu_plus", "edu_pro", "sci", "sci_plus", "unknown":
		return true
	default:
		return false
	}
}

const codexMaxResetUnixSeconds = int64(253402300799) // Last second of UTC year 9999.

func parseCodexUsedPercent(raw json.RawMessage) (float64, bool) {
	if len(bytes.TrimSpace(raw)) == 0 || isCodexNull(raw) {
		return 0, false
	}
	var used float64
	if json.Unmarshal(raw, &used) != nil || math.IsNaN(used) || math.IsInf(used, 0) || used < 0 || used > 100 {
		return 0, false
	}
	return used, true
}

func parseCodexPrimaryUsedPercent(data []byte) (float64, bool) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	duplicate, err := duplicateJSONObjectKeys(decoder)
	if err != nil || duplicate {
		return 0, false
	}
	if _, err := decoder.Token(); err != io.EOF {
		return 0, false
	}
	var payload struct {
		RateLimit *struct {
			PrimaryWindow *struct {
				UsedPercent json.RawMessage `json:"used_percent"`
			} `json:"primary_window"`
		} `json:"rate_limit"`
	}
	defer func() {
		if payload.RateLimit != nil && payload.RateLimit.PrimaryWindow != nil {
			raw := payload.RateLimit.PrimaryWindow.UsedPercent
			secretmem.Wipe(raw[:cap(raw)])
		}
	}()
	if json.Unmarshal(data, &payload) != nil || payload.RateLimit == nil || payload.RateLimit.PrimaryWindow == nil {
		return 0, false
	}
	used, ok := parseCodexUsedPercent(payload.RateLimit.PrimaryWindow.UsedPercent)
	if !ok {
		return 0, false
	}
	return used, true
}
