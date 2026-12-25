package app

import (
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
)

// /fast keeps one session-wide setting in the live configuration: a toggle
// publishes it for the next request, a model switch keeps it, the footer
// marker appears only for a model that takes a tier, and off clears it.
func TestFastCommandSetsSessionTierAndPublishesIt(t *testing.T) {
	gpt := provider.ModelMeta{ID: "gpt-6.3-astra", Provider: "openai", API: "openai-responses", MaxTokens: 1000}
	claude := provider.ModelMeta{ID: "claude-sonnet-4-6", Provider: "anthropic", API: "anthropic-messages", MaxTokens: 1000}
	r := &runtime{
		live: newLiveConfig(), prov: &provider.Fake{},
		cfg: agent.Config{Model: gpt}, ov: config.StartupOverrides{Provider: gpt.Provider, Model: gpt.ID},
	}
	r.publishLive()
	var out strings.Builder

	r.handleFastCommand("", &out)
	if !strings.Contains(out.String(), "Fast mode on:") || r.currentServiceTier() != provider.ServiceTierFast {
		t.Fatalf("toggle on = %q, tier %q", out.String(), r.currentServiceTier())
	}
	if live := r.requestSettings(); live.ServiceTier != provider.ServiceTierFast {
		t.Fatalf("published tier = %q", live.ServiceTier)
	}
	if snapshot, _ := r.live.snapshot(); snapshot.ServiceTier != provider.ServiceTierFast {
		t.Fatalf("running loop would read tier %q", snapshot.ServiceTier)
	}
	if footerServiceTierLabel(gpt, r.currentServiceTier()) != "fast" || footerServiceTierLabel(claude, r.currentServiceTier()) != "" {
		t.Fatal("footer marker must follow the active model's API")
	}

	// A model switch republishes the settings and must keep the tier.
	candidate := *r
	candidate.cfg.Model, candidate.ov = claude, config.StartupOverrides{Provider: claude.Provider, Model: claude.ID}
	if err := r.commitSelection(candidate.requestSettings(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if r.currentServiceTier() != provider.ServiceTierFast {
		t.Fatal("model switch dropped Fast mode")
	}
	r.cfg.Model, r.ov = candidate.cfg.Model, candidate.ov
	out.Reset()
	r.handleFastCommand("status", &out)
	if status := out.String(); !strings.Contains(status, "Fast mode: on") || !strings.Contains(status, "does not take a service tier") {
		t.Fatalf("status on a model without a tier = %q", status)
	}

	out.Reset()
	r.handleFastCommand("off", &out)
	if !strings.Contains(out.String(), "Fast mode off.") || r.currentServiceTier() != "" || r.requestSettings().ServiceTier != "" {
		t.Fatalf("off = %q, tier %q", out.String(), r.currentServiceTier())
	}
	out.Reset()
	r.handleFastCommand("ultrafast", &out)
	if !strings.Contains(out.String(), "Usage: /fast") {
		t.Fatalf("unknown argument = %q", out.String())
	}
}
