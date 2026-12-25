package agent

import (
	"math"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
)

func TestContextOverviewMatchesEstimateAndFooter(t *testing.T) {
	proj := &session.Projection{Flat: []session.AgentMessage{
		{Role: "system", System: &session.SystemMessage{Content: "abcdef", ToolsAdded: []session.Tool{{Name: "missing-schema"}}}},
		{Role: "user", User: &session.UserMessage{Content: "abcd"}},
	}}
	cfg := Config{Model: provider.ModelMeta{ContextWindow: 40}, AutoCompact: true, ReserveTokens: 10}
	snap := &session.ContextSnapshot{Projection: proj}
	got := ContextBreakdown(snap, cfg)
	if !got.Incomplete || got.CompositionTotal != 13 || got.Headline != EstimatedContext(proj, cfg) || got.Room != 17 {
		t.Fatalf("overview=%+v", got)
	}
	cfg.ReserveTokens = math.MaxInt
	got = ContextBreakdown(snap, cfg)
	if !got.ThresholdExceeded || got.Room != 0 {
		t.Fatalf("large reserve: threshold=%d room=%d", got.Threshold, got.Room)
	}
}

func TestContextOverviewSaturatesUsageAndTail(t *testing.T) {
	store, err := session.New(session.OpenOptions{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	reported := math.Nextafter(float64(uint64(math.MaxInt)+1), 0)
	if _, err := store.AppendMessage(session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
		Role: "assistant", StopReason: "toolUse", Usage: session.Usage{TotalTokens: reported},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(session.AgentMessage{Role: "user", User: &session.UserMessage{
		Role: "user", Content: strings.Repeat("a", 8192),
	}}); err != nil {
		t.Fatal(err)
	}
	snap, err := store.ContextSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	got := ContextBreakdown(snap, Config{})
	if got.TailTokens == 0 || got.Headline != math.MaxInt || got.Headline != FooterContext(snap.Projection, Config{}, snap.UsageTokens, snap.UsageEntryID, snap.HasUsage) {
		t.Fatalf("overview=%+v", got)
	}
}
