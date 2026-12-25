package provider

import (
	"fmt"
	"strings"
)

// ServiceTierFast is OpenAI's Fast mode, called priority processing before
// its 2026-07-30 rename. The request sends "priority", which OpenAI
// documents as equivalent to "fast" on every model that offers the tier and
// which the Codex backend accepts.
const ServiceTierFast = "fast"

// serviceTierWireValue is the service_tier psi sends for ServiceTierFast.
const serviceTierWireValue = "priority"

// SupportsServiceTier reports whether the model's API takes a service tier:
// OpenAI's Responses API and the Codex backend. The Completions adapter
// serves many OpenAI-compatible hosts, so it never sends one, and the other
// adapters ignore Request.ServiceTier.
func SupportsServiceTier(model ModelMeta) bool {
	return model.API == "openai-responses" || model.API == "openai-codex-responses"
}

// validateServiceTier accepts an empty tier or Fast mode.
func validateServiceTier(tier string) error {
	if tier != "" && tier != ServiceTierFast {
		return fmt.Errorf("unsupported service tier %q", tier)
	}
	return nil
}

// ServiceTierDowngraded reports whether a completed response was served at
// the standard tier although Fast mode was requested. Under its ramp-rate
// limit OpenAI serves a Fast request at the standard tier and charges the
// standard rate; the response then reports "default". A response without a
// tier is not read as a downgrade.
func ServiceTierDowngraded(requested, served string) bool {
	return requested == ServiceTierFast && strings.EqualFold(served, "default")
}
