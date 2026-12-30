package app

import (
	"strings"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/event"
	"github.com/hypernewbie/psi/internal/provider"
)

func TestREPLShowsSettledOutputRateAndClearsItOnNewSession(t *testing.T) {
	r := testRuntime(t)
	r.authErr = nil
	r.prov = &provider.Fake{Responses: []*provider.Response{{
		Text: "finished", StopReason: "stop", AttemptDuration: 2 * time.Second,
		Usage: provider.Usage{Input: 110, Output: 184, CacheRead: 90, TotalTokens: 384},
	}}}
	_, out, send, finish := startBumpREPL(t, r)
	screen := newMCPPanelScreen(out)
	send("measure\r")
	waitMCPPanelScreen(t, screen, "settled output rate after token counts", func(text string) bool {
		return !screen.model.Modes["?2026"] && semanticEditorReady(screen.model) &&
			mcpPanelTextLineHas(text, "↑110 ↓184 92 tok/s R90", "(anthropic) m")
	})
	send("/new\r")
	waitMCPPanelScreen(t, screen, "new session without previous speed", func(text string) bool {
		return !screen.model.Modes["?2026"] && semanticEditorReady(screen.model) &&
			strings.Contains(text, "New session started") && !strings.Contains(text, "tok/s")
	})
	send("/quit\r")
	finish()
}

func TestFooterRateExpiresAndRejectsLateModelOrTierUpdates(t *testing.T) {
	r := &runtime{}
	r.cfg.Model = provider.ModelMeta{ID: "gpt-6.2-sol", API: "openai-codex-responses", Provider: "openai-codex"}
	now := time.Unix(1, 0)
	sample := &event.OutputRate{Provider: "openai-codex", Model: "gpt-6.2-sol", TokensPerSecond: 86.8, LiveUntil: now.Add(3 * time.Second)}
	r.outputRate = sample
	if got := r.footerRate(now); got != "~87 tok/s" {
		t.Fatalf("live rate = %q", got)
	}
	if got := r.footerRate(sample.LiveUntil); got != "" {
		t.Fatalf("stalled stream still shows %q", got)
	}
	r.setServiceTier(provider.ServiceTierFast)
	r.outputRate = sample
	if got := r.footerRate(now); got != "" {
		t.Fatalf("Fast selection shows old rate %q", got)
	}
	r.setServiceTier("")
	r.cfg.Model.ID = "gpt-6.3-astra"
	r.outputRate = sample
	if got := r.footerRate(now); got != "" {
		t.Fatalf("new model shows old rate %q", got)
	}
}
