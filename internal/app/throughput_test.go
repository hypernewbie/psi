package app

import (
	"context"
	"strings"
	"sync"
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
	settled := &event.OutputRate{Provider: "openai-codex", Model: "gpt-6.2-sol", TokensPerSecond: 92}
	r.liveRate = sample
	if got := r.footerRate(now); got != "~87 tok/s" {
		t.Fatalf("live rate = %q", got)
	}
	if got := r.footerRate(sample.LiveUntil); got != "" {
		t.Fatalf("stalled stream still shows %q", got)
	}
	r.outputRate = settled
	r.liveRate = sample
	if got := r.footerRate(sample.LiveUntil); got != "92 tok/s" {
		t.Fatalf("stalled stream hides the last completed rate: %q", got)
	}
	r.liveRate = nil
	if got := r.footerRate(now.Add(time.Hour)); got != "92 tok/s" {
		t.Fatalf("completed rate = %q", got)
	}
	r.liveRate = sample
	r.setServiceTier(provider.ServiceTierFast)
	if got := r.footerRate(now); got != "" {
		t.Fatalf("Fast selection shows old rate %q", got)
	}
	if r.outputRate != nil || r.liveRate != nil {
		t.Fatal("Fast selection kept an old rate")
	}
	r.setServiceTier("")
	r.outputRate = settled
	r.cfg.Model.ID = "gpt-6.3-astra"
	if got := r.footerRate(now); got != "" {
		t.Fatalf("new model shows old rate %q", got)
	}
}

// rateGatedProvider settles the first request immediately and holds the second
// until the test releases it, so the footer is observable while a request waits.
type rateGatedProvider struct {
	mu        sync.Mutex
	responses []*provider.Response
	calls     int
	started   chan struct{}
	release   chan struct{}
}

func (g *rateGatedProvider) Send(ctx context.Context, _ provider.Request, _ func(provider.Delta)) (*provider.Response, error) {
	g.mu.Lock()
	index := g.calls
	response := g.responses[index]
	g.calls++
	g.mu.Unlock()
	if index > 0 {
		g.started <- struct{}{}
		select {
		case <-g.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return response, nil
}

func (g *rateGatedProvider) CloseIdle() {}

func TestREPLKeepsCompletedRateWhileNextRequestWaits(t *testing.T) {
	r := testRuntime(t)
	r.authErr = nil
	speed := &rateGatedProvider{
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
		responses: []*provider.Response{
			{Text: "first", StopReason: "stop", AttemptDuration: 2 * time.Second,
				Usage: provider.Usage{Input: 110, Output: 184, TotalTokens: 294}},
			{Text: "second", StopReason: "stop", AttemptDuration: 4 * time.Second,
				Usage: provider.Usage{Input: 120, Output: 200, TotalTokens: 320}},
		},
	}
	r.prov = speed
	_, out, send, finish := startBumpREPL(t, r)
	screen := newMCPPanelScreen(out)
	send("first\r")
	waitMCPPanelScreen(t, screen, "first settled output rate", func(text string) bool {
		return !screen.model.Modes["?2026"] && semanticEditorReady(screen.model) &&
			mcpPanelTextLineHas(text, "↑110 ↓184 92 tok/s", "(anthropic) m")
	})
	send("second\r")
	select {
	case <-speed.started:
	case <-time.After(8 * time.Second):
		t.Fatal("second request did not start")
	}
	// A draft keystroke forces a redraw while the second request is waiting.
	send("draftmarker")
	waitMCPPanelScreen(t, screen, "completed rate kept while the next request waits", func(text string) bool {
		return strings.Contains(text, "draftmarker") && mcpPanelTextLineHas(text, "↑110 ↓184 92 tok/s")
	})
	close(speed.release)
	waitMCPPanelScreen(t, screen, "second settled rate replaces the first", func(text string) bool {
		return strings.Contains(text, "50 tok/s") && !strings.Contains(text, "92 tok/s")
	})
	send("\x03") // clear the draft so /quit stays a command
	send("/quit\r")
	finish()
}
