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
}
