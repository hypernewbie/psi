package app

import (
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/agent"
)

func TestContextOverviewTableOmitsZeroCategories(t *testing.T) {
	view := newContextView(agent.ContextBreakdownResult{
		Categories: []agent.ContextCategoryCost{
			{Category: agent.ContextCategorySystemPrompt, Tokens: 2},
			{Category: agent.ContextCategoryToolDefinitions, Tokens: 0},
			{Category: agent.ContextCategoryUserMessages, Tokens: 11},
			{Category: agent.ContextCategoryAssistantText, Tokens: 0},
		},
		CompositionTotal: 13,
		ToolSource:       agent.ContextToolSourceBaseline,
	})
	screen := strings.Join(view.view(80, 40, true, nil), "\n")
	for _, want := range []string{
		"Category       Tokens  Share",
		"────────────────────────────",
		"System prompt       2  15.4%",
		"User messages      11  84.6%",
	} {
		if !strings.Contains(screen, want) {
			t.Errorf("table is missing %q:\n%s", want, screen)
		}
	}
	for _, hidden := range []string{"Tool definitions", "Assistant text"} {
		if strings.Contains(screen, hidden) {
			t.Errorf("zero-token category %q is visible:\n%s", hidden, screen)
		}
	}

	// The 28-cell table cannot fit when the final cell is reserved against
	// terminal autowrap. Keep values together rather than wrapping padding.
	narrow := strings.Join(view.view(28, 40, true, nil), "\n")
	for _, want := range []string{"System prompt\n  2 tokens · 15.4%", "User messages\n  11 tokens · 84.6%"} {
		if !strings.Contains(narrow, want) {
			t.Errorf("narrow layout is missing %q:\n%s", want, narrow)
		}
	}
}

func TestContextOverviewShowsTinyNonzeroShare(t *testing.T) {
	view := newContextView(agent.ContextBreakdownResult{
		Categories: []agent.ContextCategoryCost{
			{Category: agent.ContextCategorySystemPrompt, Tokens: 1},
			{Category: agent.ContextCategoryUserMessages, Tokens: 9999},
		},
		CompositionTotal: 10_000,
	})
	screen := strings.Join(view.view(80, 40, true, nil), "\n")
	if !strings.Contains(strings.Join(strings.Fields(screen), " "), "System prompt 1 <0.1%") {
		t.Fatalf("one token must not be omitted or displayed as 0%%:\n%s", screen)
	}
	narrow := strings.Join(view.view(28, 40, true, nil), "\n")
	if !strings.Contains(narrow, "<0.1%") || strings.Contains(narrow, "tokens · 0.0%") {
		t.Fatalf("narrow tiny share must remain nonzero without 0.0%%:\n%s", narrow)
	}
}
