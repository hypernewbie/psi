package app

import (
	"fmt"
	"io"
	"strings"

	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/terminal"
)

// The Fast mode setting lives in the live configuration under its lock: the
// bridge goroutine reads it through requestSettings while the UI goroutine
// writes it, and every publication reads the stored value back, so a model
// switch or a login that republishes the settings keeps it.
func (c *liveConfig) serviceTier() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.live.ServiceTier
}

func (c *liveConfig) setServiceTier(tier string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.live.ServiceTier = tier
}

// currentServiceTier is the session's Fast mode setting; empty when it is off.
func (r *runtime) currentServiceTier() string {
	if r.live == nil {
		return ""
	}
	return r.live.serviceTier()
}

// setServiceTier stores the setting and publishes it to a running loop.
func (r *runtime) setServiceTier(tier string) {
	if r.live == nil {
		r.live = newLiveConfig()
	}
	r.live.setServiceTier(tier)
	r.publishLive()
}

// displayModelName is the active model as the user reads it: the model ID,
// followed by " fast" while Fast mode is enabled for a model that takes the
// tier. Only GPT models on OpenAI Responses and Codex do, so the suffix never
// appears on another model, and its presence means the next request carries
// the tier.
func (r *runtime) displayModelName() string {
	if r.currentServiceTier() == "" || !provider.SupportsServiceTier(r.cfg.Model) {
		return r.ov.Model
	}
	return r.ov.Model + " fast"
}

// handleFastCommand toggles OpenAI Fast mode for the session. The setting
// outlives model switches but reaches only a model whose API takes a tier;
// publishLive hands it to a running loop at its next turn boundary.
func (r *runtime) handleFastCommand(args string, out io.Writer) {
	command := strings.ToLower(strings.TrimSpace(args))
	if command == "" {
		if r.currentServiceTier() != "" {
			command = "off"
		} else {
			command = "on"
		}
	}
	report := func(message string) { fmt.Fprintln(out, terminal.Sanitize(message)) }
	model := r.ov.Provider + "/" + r.ov.Model
	// Each reply is one short line, or short lines without column alignment:
	// the transcript wraps raw text at the pane width, so padding spaces and
	// long sentences turn into ragged rows and half-empty lines.
	switch command {
	case "on":
		r.setServiceTier(provider.ServiceTierFast)
		if provider.SupportsServiceTier(r.cfg.Model) {
			report("Fast mode on: " + model + ", about twice the token price.")
		} else {
			report("Fast mode on; it reaches GPT models only, not " + model + ".")
		}
	case "off":
		r.setServiceTier("")
		report("Fast mode off.")
	case "status", "help":
		state := "off"
		if r.currentServiceTier() != "" {
			state = "on"
		}
		applies := "No service tier for " + model + "; GPT models on OpenAI Responses and Codex take one"
		if provider.SupportsServiceTier(r.cfg.Model) {
			applies = "Applies to " + model + ", compaction summaries included"
		}
		report(strings.Join([]string{
			"Fast mode: " + state,
			applies,
			"/fast toggles it; /fast on|off sets it; /fast status shows this",
			"Under OpenAI's ramp-rate limit a Fast request may be served at the standard tier and charged that way; psi warns.",
		}, "\n"))
	default:
		report("Usage: /fast [on|off|status]")
	}
}
