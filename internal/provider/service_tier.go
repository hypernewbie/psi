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

// SupportsServiceTier reports whether Fast mode applies to a model: a GPT
// model on OpenAI's Responses API or the Codex backend. OpenAI offers the
// tier on its GPT models only, so another model on those APIs, and every
// model on another API, leaves Request.ServiceTier unsent.
func SupportsServiceTier(model ModelMeta) bool {
	if model.API != "openai-responses" && model.API != "openai-codex-responses" {
		return false
	}
	return strings.HasPrefix(strings.ToLower(model.ID), "gpt-")
}

// validateServiceTier accepts an empty tier or Fast mode.
func validateServiceTier(tier string) error {
	if tier != "" && tier != ServiceTierFast {
		return fmt.Errorf("unsupported service tier %q", tier)
	}
	return nil
}

// ServiceTierDowngraded reports a confirmed fallback on direct Responses.
// Codex routes Fast requests server-side and can report "default" even when
// Fast was applied: https://github.com/openai/codex/issues/14204#issuecomment-4033184620
func ServiceTierDowngraded(req Request, reported string) bool {
	return req.Model.API == "openai-responses" && req.ServiceTier == ServiceTierFast && strings.EqualFold(reported, "default")
}
