package main

import "testing"

// The reviewed GPT rule raises every openai and openai-codex GPT row to a
// 1,000,000-token window, including a row a later refresh adds. Rows outside
// the rule keep the limits the source or an explicit entry gave them.
func TestReviewedLimitRuleRaisesGPTWindows(t *testing.T) {
	rows := map[string][]*catalogModel{
		"openai": {
			{ID: "gpt-4o", ContextWindow: 128000, MaxTokens: 16384},
			{ID: "gpt-5.1", ContextWindow: 400000, MaxTokens: 128000},
			{ID: "gpt-6.4-future", ContextWindow: 272000, MaxTokens: 64000},
			{ID: "chat-latest", ContextWindow: 400000, MaxTokens: 128000},
			{ID: "o3", ContextWindow: 200000, MaxTokens: 100000},
		},
		"openai-codex": {
			{ID: "gpt-5.6-luna", ContextWindow: 272000, MaxTokens: 128000},
			{ID: "gpt-6.1-sol", ContextWindow: 500000, MaxTokens: 128000},
		},
		"opencode-go": {{ID: "gpt-5.6-luna", ContextWindow: 256000, MaxTokens: 64000}},
	}
	applyReviewedLimitOverrides(rows, false, nil)

	for _, want := range []struct {
		provider, model string
		window, output  int
	}{
		{"openai", "gpt-4o", 1000000, 16384},
		{"openai", "gpt-5.1", 1000000, 128000},
		{"openai", "gpt-6.4-future", 1000000, 64000},
		{"openai", "chat-latest", 400000, 128000},
		{"openai", "o3", 200000, 100000},
		{"openai-codex", "gpt-5.6-luna", 1000000, 128000},
		{"openai-codex", "gpt-6.1-sol", 1000000, 128000},
		// opencode-go keeps its explicit reviewed entry; the rule does not
		// cover that provider.
		{"opencode-go", "gpt-5.6-luna", 922000, 128000},
	} {
		model := rowByID(rows[want.provider], want.model)
		if model == nil {
			t.Fatalf("%s/%s is missing", want.provider, want.model)
		}
		if model.ContextWindow != want.window || model.MaxTokens != want.output {
			t.Errorf("%s/%s limits = %d/%d, want %d/%d", want.provider, want.model,
				model.ContextWindow, model.MaxTokens, want.window, want.output)
		}
	}
}

// A rule is a reviewed minimum: it never lowers a row that already reports a
// larger window, such as the 1,047,576-token GPT-4.1 entry.
func TestReviewedLimitRuleNeverLowersARow(t *testing.T) {
	rows := map[string][]*catalogModel{
		"openai": {
			{ID: "gpt-4.1", ContextWindow: 1047576, MaxTokens: 32768},
			{ID: "gpt-6-astra-healthcare", ContextWindow: 1050000, MaxTokens: 128000},
		},
	}
	applyReviewedLimitOverrides(rows, false, nil)
	for _, model := range rows["openai"] {
		if model.ContextWindow < 1000000 {
			t.Errorf("openai/%s window = %d, want the source window kept", model.ID, model.ContextWindow)
		}
	}
	if rows["openai"][0].ContextWindow != 1047576 || rows["openai"][1].ContextWindow != 1050000 {
		t.Errorf("windows changed: %d, %d", rows["openai"][0].ContextWindow, rows["openai"][1].ContextWindow)
	}
}

// An explicit per-model entry still pins the output budget, and the rule
// raises the window past it.
func TestReviewedLimitRuleRaisesAboveAnExplicitEntry(t *testing.T) {
	rows := map[string][]*catalogModel{
		"openai": {{ID: "gpt-5.4", ContextWindow: 400000, MaxTokens: 64000}},
	}
	applyReviewedLimitOverrides(rows, false, nil)
	model := rows["openai"][0]
	if model.ContextWindow != 1000000 || model.MaxTokens != 128000 {
		t.Fatalf("openai/gpt-5.4 = %d/%d, want the rule window 1000000 with the reviewed output 128000",
			model.ContextWindow, model.MaxTokens)
	}
}

// reviewedLimit reports the rows the review covers, from an explicit entry or
// from a rule, so duplicate-collapse and the source-input projection treat them
// the same way.
func TestReviewedLimitReportsEntriesAndRules(t *testing.T) {
	for _, tc := range []struct {
		provider, model string
		want            bool
	}{
		{"openai", "gpt-5.4", true},
		{"openai", "gpt-5.1", true},
		{"openai", "o3", false},
		{"openai-codex", "gpt-6.1-sol", true},
		{"opencode-go", "gpt-5.6-luna", true},
		{"opencode-go", "hy4", false},
	} {
		if got := reviewedLimit(tc.provider, tc.model); got != tc.want {
			t.Errorf("reviewedLimit(%q, %q) = %t, want %t", tc.provider, tc.model, got, tc.want)
		}
	}
}
