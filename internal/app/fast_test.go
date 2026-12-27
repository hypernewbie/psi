package app

import (
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
)

// /fast keeps one session-wide setting in the live configuration: a toggle
// publishes it for the next request, a model switch keeps it, the model name
// gains " fast" only for a GPT model that takes the tier, and off clears it.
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
	onGPT := out.String()
	if !strings.Contains(onGPT, "Fast mode on: openai/gpt-6.3-astra") || r.currentServiceTier() != provider.ServiceTierFast {
		t.Fatalf("toggle on = %q, tier %q", onGPT, r.currentServiceTier())
	}
	if live := r.requestSettings(); live.ServiceTier != provider.ServiceTierFast {
		t.Fatalf("published tier = %q", live.ServiceTier)
	}
	if snapshot, _ := r.live.snapshot(); snapshot.ServiceTier != provider.ServiceTierFast {
		t.Fatalf("running loop would read tier %q", snapshot.ServiceTier)
	}
	if got := r.displayModelName(); got != "gpt-6.3-astra fast" {
		t.Fatalf("GPT model name = %q, want the fast suffix", got)
	}
	other := *r
	other.cfg = agent.Config{Model: claude}
	other.ov.Model = claude.ID
	if got := other.displayModelName(); got != "claude-sonnet-4-6" {
		t.Fatalf("non-GPT model name = %q, want no fast suffix", got)
	}
	other.cfg = agent.Config{Model: provider.ModelMeta{ID: "qwen3", Provider: "local", API: "openai-responses"}}
	other.ov.Model = "qwen3"
	if got := other.displayModelName(); got != "qwen3" {
		t.Fatalf("non-GPT Responses model name = %q, want no fast suffix", got)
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
	if status := out.String(); !strings.Contains(status, "Fast mode: on") || !strings.Contains(status, "No service tier for anthropic/claude-sonnet-4-6") {
		t.Fatalf("status on a model without a tier = %q", status)
	}
	// Replies are compact: no blank lines, no padding, and no column
	// alignment with runs of spaces, which the pane-width wrap would rag.
	for _, message := range []string{onGPT, out.String()} {
		for _, line := range strings.Split(strings.TrimSuffix(message, "\n"), "\n") {
			if line == "" || line != strings.TrimSpace(line) || strings.Contains(line, "  ") {
				t.Fatalf("reply line wastes blank space: %q", message)
			}
		}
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
