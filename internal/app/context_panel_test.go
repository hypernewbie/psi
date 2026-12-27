package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/terminal"
	"github.com/hypernewbie/psi/internal/testutil"
	"github.com/hypernewbie/psi/internal/tools"
)

func newContextView(breakdown agent.ContextBreakdownResult) *contextView {
	return newLocalizedContextView(breakdown, false)
}

// TestContextPanelLocal proves bare /context opens a local read-only panel and
// that closing it restores the editor without calling the provider or the
// dynamic configuration hook.
func TestContextPanelLocal(t *testing.T) {
	r := testRuntime(t)
	fake := &provider.Fake{}
	r.prov = fake
	r.authErr = nil
	var dynamicCalls atomic.Int32
	r.cfg.DynamicConfig = func() (string, []config.PromptSection, []provider.ToolDef) {
		dynamicCalls.Add(1)
		return r.cfg.System, r.cfg.Sections, r.cfg.Tools
	}
	leaf, entries := r.store.LeafID(), r.store.EntryCount()
	input, out, _, finished := startShellTestREPL(t, r)
	if _, err := input.WriteString("/context\r"); err != nil {
		t.Fatal(err)
	}
	out.waitContains(t, "Context · ")
	out.waitContains(t, "Basis: estimated (no usable provider usage)")
	out.waitContains(t, "Tool definitions")
	// Ctrl+C closes only the panel; the next command reaches the editor.
	if _, err := input.WriteString("\x03/hotkeys\r"); err != nil {
		t.Fatal(err)
	}
	out.waitContains(t, "Keys (fixed")
	if _, err := input.WriteString("/quit\r"); err != nil {
		t.Fatal(err)
	}
	if err := waitShellRepl(t, finished); err != nil {
		t.Fatal(err)
	}
	if got := fake.CallCount(); got != 0 {
		t.Fatalf("provider calls = %d, want 0", got)
	}
	if got := dynamicCalls.Load(); got != 0 {
		t.Fatalf("DynamicConfig calls = %d, want 0", got)
	}
	if r.store.LeafID() != leaf || r.store.EntryCount() != entries {
		t.Fatalf("panel changed storage: leaf %q->%q entries %d->%d", leaf, r.store.LeafID(), entries, r.store.EntryCount())
	}
}

func TestContextPanelScrollsAggregate(t *testing.T) {
	v := newContextView(contextViewFixture())
	// Four body rows put all the opening accounting rows on a page with
	// no choices. Paging must work independently of the selected category.
	const bodyRows = 4
	const budget = bodyRows + 2 // title and key hint
	view := func() string {
		t.Helper()
		rows := v.view(80, budget, true, nil)
		assertBoundedPanelRows(t, rows, 80, budget)
		return strings.Join(rows, "\n")
	}
	first := view()
	if !strings.Contains(first, "Headline 100") || !strings.Contains(first, "Composition total 100") {
		t.Fatalf("first page skipped accounting rows: %q", first)
	}
	if v.open() {
		t.Fatal("opened an off-screen choice")
	}
	v.page(1)
	if next := view(); !strings.Contains(next, "→ System prompt") || strings.Contains(next, "Headline") {
		t.Fatalf("PageDown did not advance to categories: %q", next)
	}
	for i := 0; i < len(v.current.rows)/bodyRows; i++ {
		v.page(1)
		view()
	}
	if last := view(); !strings.Contains(last, "Accounting details") {
		t.Fatalf("PageDown did not reach the end: %q", last)
	}
	v.moveSelection(1)
	if !strings.Contains(view(), "→ Accounting details") || !v.open() || !strings.Contains(view(), "Context › Accounting") || !v.back() {
		t.Fatal("visible accounting choice did not open and return")
	}
	for i := 0; i <= len(v.current.rows)/bodyRows; i++ {
		v.page(-1)
		view()
	}
	if got := view(); got != first {
		t.Fatalf("PageUp did not restore the first page:\n%s\nwant:\n%s", got, first)
	}
}

func TestContextPanelBackRestoresPagedChoiceAfterResize(t *testing.T) {
	v := newContextView(contextViewFixture())
	const budget = 6
	v.view(80, budget, true, nil)
	// Page to the last choice without using Up/Down, which already follows
	// the selected row when it moves out of the viewport.
	for range len(v.current.rows) {
		v.page(1)
		v.view(80, budget, true, nil)
	}
	// The last page has two choices. Select accounting, then page again so
	// the last visible selection is kept by paging, not selection-following.
	v.moveSelection(1)
	v.view(80, budget, true, nil)
	v.page(1)
	if rows := strings.Join(v.view(80, budget, true, nil), "\n"); !strings.Contains(rows, "→ Accounting details") || !v.open() {
		t.Fatalf("accounting choice did not open from the last page: %q", rows)
	}
	const narrow = 24
	v.view(narrow, budget, true, nil)
	if !v.back() {
		t.Fatal("back did not return to the root")
	}
	if rows := strings.Join(v.view(narrow, budget, true, nil), "\n"); !strings.Contains(rows, "→ Accounting details") || !v.open() {
		t.Fatalf("back lost the selected accounting row after resizing: %q", rows)
	}
}

func TestContextPanelOneRowBudget(t *testing.T) {
	v := newContextView(contextViewFixture())
	view := func() string {
		t.Helper()
		rows := v.view(80, 1, true, nil)
		if len(rows) != 1 {
			t.Fatalf("expected one row, got %q", rows)
		}
		return rows[0]
	}
	if row := view(); !strings.Contains(row, "Headline 100") || v.open() {
		t.Fatalf("opening row should show the headline without a choice: %q", row)
	}
	v.page(1)
	if row := view(); !strings.Contains(row, "Native auto-compaction:") || v.open() {
		t.Fatalf("paging should reveal the auto-compaction row without a choice: %q", row)
	}
	v.moveSelection(1)
	if row := view(); !strings.Contains(row, "→ System prompt") || !v.open() {
		t.Fatalf("visible category should open: %q", row)
	}
	if row := view(); !strings.Contains(row, "rules") {
		t.Fatalf("detail should show its first choice: %q", row)
	}
	if !v.back() || !strings.Contains(view(), "→ System prompt") {
		t.Fatal("back should restore the selected category")
	}
}

func TestContextPanelShowsCategoryCostInNarrowTerminal(t *testing.T) {
	view := newContextView(contextViewFixture())
	for i, rowIndex := range view.current.selectableRows {
		if view.current.rows[rowIndex].text == "Other converted entries" {
			view.current.selected = i
			break
		}
	}
	view.current.followChoice = true
	const width, budget = 28, 24
	rows := view.view(width, budget, true, nil)
	assertBoundedPanelRows(t, rows, width, budget)
	joined := strings.Join(rows, "\n")
	if !strings.Contains(joined, "→ Other converted entries") || !strings.Contains(joined, "  5 tokens · 5.0%") {
		t.Fatalf("selected category lost its token cost or share: %q", rows)
	}
}

func TestContextPanelPercentagesRoundLikeFooter(t *testing.T) {
	breakdown := contextViewFixture()
	breakdown.Headline, breakdown.Window, breakdown.Free = 49, 400, 351
	view := newContextView(breakdown)
	if label := view.headlineLabel(); !strings.Contains(label, "49 / 400 tokens (12.3%)") {
		t.Fatalf("headline = %q, want the footer's 12.3%%", label)
	}
	if share := contextCategoryShare(49, 400); share != "12.3%" {
		t.Fatalf("category share = %q, want the footer's 12.3%%", share)
	}
	if share := contextCategoryShare(0, 400); share != "0.0%" {
		t.Fatalf("zero share = %q, want 0.0%%", share)
	}
	if share := contextCategoryShare(1, 10_000); share != "<0.1%" {
		t.Fatalf("tiny share = %q, want <0.1%%", share)
	}
	if share := contextCategoryShare(0, 0); share != "" {
		t.Fatalf("undefined share = %q, want empty", share)
	}
}

func TestContextPanelShowsThresholdExceededAt80Columns(t *testing.T) {
	breakdown := contextViewFixture()
	breakdown.Headline = 947
	breakdown.Free = 53
	breakdown.Room = 0
	breakdown.ThresholdExceeded = true
	v := newContextView(breakdown)
	root := strings.Join(v.view(80, 30, true, nil), "\n")
	for _, want := range []string{"reserve 100 · threshold 900 · room 0", "threshold exceeded"} {
		if !strings.Contains(root, want) {
			t.Fatalf("root missing %q: %q", want, root)
		}
	}
}

func TestContextPanelThresholdWarningVisibleWhenNarrow(t *testing.T) {
	breakdown := contextViewFixture()
	breakdown.Headline = 947
	breakdown.Free = 53
	breakdown.Room = 0
	breakdown.ThresholdExceeded = true
	v := newContextView(breakdown)
	rows := v.view(28, 30, true, nil)
	assertBoundedPanelRows(t, rows, 28, 30)
	text := strings.Join(strings.Fields(strings.Join(rows, " ")), " ")
	if !strings.Contains(text, "Native auto-compaction threshold exceeded") {
		t.Fatalf("narrow view clipped the threshold warning: %q", rows)
	}
}

func TestContextPanelUsefulZeroTokenCategories(t *testing.T) {
	breakdown := contextViewFixture()
	breakdown.CompositionTotal = 10
	breakdown.Categories = []agent.ContextCategoryCost{
		{Category: agent.ContextCategoryToolDefinitions, Tokens: 0},
		{Category: agent.ContextCategoryToolResults, Tokens: 0},
		{Category: agent.ContextCategoryUserMessages, Tokens: 10},
	}
	breakdown.ToolSource = agent.ContextToolSourceRecorded
	breakdown.Incomplete = true
	breakdown.ToolDefinitions = 0
	breakdown.ToolDefinitionsBuiltIn = 0
	breakdown.ToolDefinitionsMCP = 0
	breakdown.ToolDefinitionOverhead = 0
	breakdown.Tools = []agent.ContextToolCost{{Name: "read", Tokens: 0}}
	breakdown.ToolResults = 0
	breakdown.ToolResultsBuiltIn = 0
	breakdown.ToolResultsMCP = 0
	breakdown.ToolResultGroups = []agent.ContextToolResultGroup{{Name: "read", Tokens: 0, Results: 1}}
	breakdown.Entries = []agent.ContextEntryCost{{
		EntryID: "image-result", Type: "toolResult", Tool: "read",
		Category: agent.ContextCategoryToolResults, Tokens: 0,
	}}
	v := newContextView(breakdown)
	root := strings.Join(v.view(80, 30, true, nil), "\n")
	fields := strings.Join(strings.Fields(root), " ")
	for _, want := range []string{
		"→ Tool definitions 0 0.0%",
		"Tool results 0 0.0%",
		"User messages 10 100.0%",
	} {
		if !strings.Contains(fields, want) {
			t.Fatalf("root missing %q: %q", want, root)
		}
	}
	if strings.Contains(root, "<0.1%") {
		t.Fatalf("zero-token records showed a tiny nonzero share: %q", root)
	}

	if !v.open() {
		t.Fatal("useful Tool definitions row did not open")
	}
	groups := v.current
	rows := strings.Join(v.view(80, 30, true, nil), "\n")
	if !strings.Contains(rows, "built-in / other  0 tokens") || !strings.Contains(rows, "MCP  0 tokens") {
		t.Fatalf("tool groups missing zero-cost totals: %q", rows)
	}
	if len(groups.selectableRows) != 1 {
		t.Fatalf("empty MCP group became selectable: rows=%+v", groups.rows)
	}
	for _, rowIndex := range groups.selectableRows {
		if groups.rows[rowIndex].text != "built-in / other  0 tokens" {
			t.Fatalf("unexpected selectable tool group: %q", groups.rows[rowIndex].text)
		}
	}
	if !v.open() {
		t.Fatal("built-in tool group did not open")
	}
	if !v.open() {
		t.Fatal("zero-cost tool did not open")
	}
	v.back()
	v.back()
	v.back()
	if !strings.Contains(v.view(80, 30, true, nil)[0], "Context") {
		t.Fatal("back did not restore the root")
	}

	v.moveSelection(1)
	if !v.open() {
		t.Fatal("useful Tool results row did not open")
	}
	groups = v.current
	rows = strings.Join(v.view(80, 30, true, nil), "\n")
	if !strings.Contains(rows, "read  0 tokens · 1 results") {
		t.Fatalf("image-only result group missing: %q", rows)
	}
	if len(groups.selectableRows) != 1 || !v.open() {
		t.Fatal("image-only result group did not open")
	}
	if !v.open() {
		t.Fatal("zero-token result entry did not open")
	}
	entryDetail := strings.Join(v.view(80, 30, true, nil), "\n")
	if !strings.Contains(entryDetail, "Entry ID: image-result") || !strings.Contains(entryDetail, "Category: Tool results · 0 tokens") {
		t.Fatalf("image-only result entry detail: %q", entryDetail)
	}
}

func TestContextPanelProvenanceLabels(t *testing.T) {
	breakdown := contextViewFixture()
	breakdown.CompositionTotal = 10
	breakdown.Categories = []agent.ContextCategoryCost{
		{Category: agent.ContextCategorySystemPrompt, Tokens: 0},
		{Category: agent.ContextCategoryToolDefinitions, Tokens: 10},
	}
	breakdown.PromptSections = []agent.ContextPromptSection{{Name: "rules", Tokens: 0}}
	breakdown.ToolSource = agent.ContextToolSourceRecorded
	breakdown.Tools = []agent.ContextToolCost{{Name: "read", Tokens: 10}}
	breakdown.ToolDefinitions = 10
	breakdown.ToolDefinitionsBuiltIn = 10
	breakdown.ToolDefinitionsMCP = 0
	v := newContextView(breakdown)
	root := strings.Join(strings.Fields(strings.Join(v.view(80, 20, true, nil), " ")), " ")
	if !strings.Contains(root, "→ System prompt 0 0.0%") || !v.open() {
		t.Fatalf("zero-token prompt is not reachable: %q", root)
	}
	section := strings.Join(v.view(80, 20, true, nil), "\n")
	if !strings.Contains(section, "rules  0 tokens") || !v.open() {
		t.Fatalf("zero-token section is not reachable: %q", section)
	}
	sectionDetail := strings.Join(v.view(80, 20, true, nil), "\n")
	if !strings.Contains(sectionDetail, "Writer entry: not recorded") {
		t.Fatalf("recorded section without pairing lacked provenance: %q", sectionDetail)
	}
	v.back()
	v.back()
	v.moveSelection(1)
	v.view(80, 20, true, nil)
	if !v.open() || !v.open() || !v.open() {
		t.Fatal("could not reach recorded tool detail")
	}
	toolDetail := strings.Join(v.view(80, 20, true, nil), "\n")
	if !strings.Contains(toolDetail, "Declaration entry: not recorded") || strings.Contains(toolDetail, "current configuration baseline") {
		t.Fatalf("recorded tool without pairing lacked provenance: %q", toolDetail)
	}

	fallback := contextViewFixture()
	fallback.Categories = []agent.ContextCategoryCost{
		{Category: agent.ContextCategorySystemPrompt, Tokens: 1},
		{Category: agent.ContextCategoryToolDefinitions, Tokens: 16},
	}
	fallback.PromptSections = []agent.ContextPromptSection{{Name: "preamble", Tokens: 1, Fallback: true}}
	fallback.ToolSource = agent.ContextToolSourceBaseline
	fallback.Tools = []agent.ContextToolCost{{Name: "read", Tokens: 16}}
	fallback.ToolDefinitions = 16
	fallback.ToolDefinitionsBuiltIn = 16
	fallback.ToolDefinitionsMCP = 0
	fb := newContextView(fallback)
	fb.view(80, 20, true, nil)
	fb.open()
	fb.open()
	fbSection := strings.Join(fb.view(80, 20, true, nil), "\n")
	if !strings.Contains(fbSection, "Source: current configuration baseline") {
		t.Fatalf("fallback section source missing: %q", fbSection)
	}
	fb.back()
	fb.back()
	fb.moveSelection(1)
	fb.view(80, 20, true, nil)
	if !fb.open() || !fb.open() || !fb.open() {
		t.Fatal("could not reach baseline tool detail")
	}
	fbTool := strings.Join(fb.view(80, 20, true, nil), "\n")
	if !strings.Contains(fbTool, "Source: current configuration baseline") {
		t.Fatalf("baseline tool source missing: %q", fbTool)
	}
}

func contextViewFixture() agent.ContextBreakdownResult {
	return agent.ContextBreakdownResult{
		Provider: "p", Model: "m", Window: 1000,
		Headline: 100, CompositionTotal: 100, HasWindow: true, Free: 900,
		AutoCompact: true, Reserve: 100, Threshold: 900, HasThreshold: true, Room: 800, HasRoom: true,
		Categories: []agent.ContextCategoryCost{
			{Category: agent.ContextCategorySystemPrompt, Tokens: 15},
			{Category: agent.ContextCategoryToolDefinitions, Tokens: 30},
			{Category: agent.ContextCategoryUserMessages, Tokens: 10},
			{Category: agent.ContextCategoryAssistantText, Tokens: 5},
			{Category: agent.ContextCategoryAssistantThinking, Tokens: 5},
			{Category: agent.ContextCategoryToolArguments, Tokens: 5},
			{Category: agent.ContextCategoryToolResults, Tokens: 20},
			{Category: agent.ContextCategoryImages, Tokens: 0},
			{Category: agent.ContextCategoryCompactionSummary, Tokens: 5},
			{Category: agent.ContextCategoryOtherConverted, Tokens: 5},
		},
		PromptSections: []agent.ContextPromptSection{
			{Name: "rules", Tokens: 10},
			{Name: "skills", Tokens: 10, Checkpoint: true},
			{Name: "preamble", Tokens: 5},
		},
		Tools: []agent.ContextToolCost{
			{Name: "read", Tokens: 10},
			{Name: "mcp__docs__search", Tokens: 12, MCP: true, MCPServer: "docs"},
			{Name: "mcp__media__lookup", Tokens: 4, MCP: true, MCPServer: "media"},
			{Name: "mcp__docs__fetch", Tokens: 3, MCP: true, MCPServer: "docs"},
			{Name: "mcp__legacy__read", Tokens: 1, MCP: true},
		},
		ToolDefinitions: 30, ToolDefinitionsBuiltIn: 10, ToolDefinitionsMCP: 20,
		ToolSource:  agent.ContextToolSourceRecorded,
		ToolResults: 20, ToolResultsBuiltIn: 12, ToolResultsMCP: 8,
		ToolResultGroups: []agent.ContextToolResultGroup{
			{Name: "read", Tokens: 12, Results: 2, Errors: 1},
			{Name: "mcp__docs__fetch", MCP: true, Tokens: 8, Results: 1},
		},
	}
}

func assertBoundedPanelRows(t *testing.T, rows []string, width, budget int) {
	t.Helper()
	if len(rows) > budget {
		t.Fatalf("rows=%d exceed budget %d: %q", len(rows), budget, rows)
	}
	for _, row := range rows {
		if strings.ContainsAny(row, "\x1b\r\n") {
			t.Fatalf("row has control characters at NO_COLOR: %q", row)
		}
		if terminal.CellWidth(row) > width {
			t.Fatalf("row width %d exceeds %d: %q", terminal.CellWidth(row), width, row)
		}
	}
}

func TestContextPanelNavigationAndResize(t *testing.T) {
	breakdown := contextViewFixture()
	v := newContextView(breakdown)
	rows := v.view(80, 18, true, nil)
	assertBoundedPanelRows(t, rows, 80, 18)
	joined := strings.Join(rows, "\n")
	if v.current.selected != 0 || !strings.Contains(joined, "→ System prompt") {
		t.Fatalf("initial selection: %q", joined)
	}

	if !v.open() {
		t.Fatal("root System prompt did not open")
	}
	sections := strings.Join(v.view(80, 18, true, nil), "\n")
	if !strings.Contains(sections, "Context › System prompt") {
		t.Fatalf("missing system prompt breadcrumb: %q", sections)
	}
	rulesAt, skillsAt, preambleAt := strings.Index(sections, "rules"), strings.Index(sections, "skills"), strings.Index(sections, "preamble")
	if rulesAt < 0 || skillsAt <= rulesAt || preambleAt <= skillsAt {
		t.Fatalf("tied sections not sorted by name then tokens: %q", sections)
	}
	if !strings.Contains(sections, "→ rules") || !strings.Contains(sections, "checkpoint") {
		t.Fatalf("section selection/provenance missing: %q", sections)
	}
	if !v.open() {
		t.Fatal("section detail did not open")
	}
	sectionDetail := strings.Join(v.view(80, 18, true, nil), "\n")
	if !strings.Contains(sectionDetail, "Context › System prompt › rules") || !strings.Contains(sectionDetail, "Tokens: 10") {
		t.Fatalf("section detail screen: %q", sectionDetail)
	}
	if v.open() {
		t.Fatal("section detail leaf open did nothing, want false")
	}
	if !v.back() || !strings.Contains(strings.Join(v.view(80, 18, true, nil), "\n"), "Context › System prompt") {
		t.Fatal("back from section detail failed")
	}
	if !v.back() {
		t.Fatal("back from sections failed")
	}
	if !strings.Contains(strings.Join(v.view(80, 18, true, nil), "\n"), "→ System prompt") {
		t.Fatal("root selection was not restored")
	}
	if v.back() {
		t.Fatal("root back must do nothing")
	}

	v.moveSelection(1)
	if !v.open() {
		t.Fatal("Tool definitions did not open")
	}
	groups := strings.Join(v.view(80, 18, true, nil), "\n")
	if !strings.Contains(groups, "Context › Tool definitions") || !strings.Contains(groups, "→ built-in / other") || !strings.Contains(groups, "MCP  20 tokens") {
		t.Fatalf("tool groups screen: %q", groups)
	}
	v.moveSelection(1)
	if !v.open() {
		t.Fatal("MCP group did not open")
	}
	servers := strings.Join(v.view(80, 18, true, nil), "\n")
	if !strings.Contains(servers, "→ Server: docs  15 tokens · tools: 2") ||
		!strings.Contains(servers, "Server: media  4 tokens · tools: 1") ||
		!strings.Contains(servers, "Server not recorded  1 tokens · tools: 1") || !v.open() {
		t.Fatalf("MCP server subtotals or selection missing: %q", servers)
	}
	tools := strings.Join(v.view(80, 18, true, nil), "\n")
	if !strings.Contains(tools, "Context › Tool definitions › MCP › Server: docs") ||
		!strings.Contains(tools, "→ mcp__docs__search  12 tokens") || !strings.Contains(tools, "mcp__docs__fetch  3 tokens") ||
		strings.Contains(tools, "mcp__media__lookup") || strings.Contains(tools, "mcp__legacy__read") {
		t.Fatalf("server tool list has incorrect attribution: %q", tools)
	}
	if !v.open() {
		t.Fatal("tool detail did not open")
	}
	toolDetail := strings.Join(v.view(80, 18, true, nil), "\n")
	if !strings.Contains(toolDetail, "Context › Tool definitions › MCP › Server: docs › mcp__docs__search") ||
		!strings.Contains(toolDetail, "Tool: mcp__docs__search") || !strings.Contains(toolDetail, "Tokens: 12") {
		t.Fatalf("tool detail screen: %q", toolDetail)
	}
	if v.open() {
		t.Fatal("tool detail leaf open did nothing, want false")
	}
	if !v.back() || !strings.Contains(strings.Join(v.view(80, 18, true, nil), "\n"), "→ mcp__docs__search") {
		t.Fatal("tool selection was not restored")
	}
	if !v.back() || !strings.Contains(strings.Join(v.view(80, 18, true, nil), "\n"), "→ Server: docs") {
		t.Fatal("server selection was not restored")
	}
	if !v.back() || !strings.Contains(strings.Join(v.view(80, 18, true, nil), "\n"), "→ MCP") {
		t.Fatal("group selection was not restored")
	}
	if !v.back() || !strings.Contains(strings.Join(v.view(80, 18, true, nil), "\n"), "→ Tool definitions") {
		t.Fatal("root selection was not restored after tools")
	}

	for i := 0; i < 5; i++ {
		v.moveSelection(1)
	}
	if !v.open() {
		t.Fatal("Tool results did not open")
	}
	results := strings.Join(v.view(80, 18, true, nil), "\n")
	if !strings.Contains(results, "Context › Tool results") ||
		!strings.Contains(results, "read  12 tokens · 2 results · 1 errors") ||
		!strings.Contains(results, "mcp__docs__fetch  8 tokens · 1 results") {
		t.Fatalf("results screen: %q", results)
	}
	if !v.back() {
		t.Fatal("back from results failed")
	}

	for _, size := range []struct{ width, budget int }{{24, 6}, {10, 4}, {80, 3}} {
		out := v.view(size.width, size.budget, true, nil)
		assertBoundedPanelRows(t, out, size.width, size.budget)
		joined := strings.Join(out, "\n")
		if !strings.Contains(joined, "→ ") {
			t.Fatalf("no selected row after resize to %dx%d: %q", size.width, size.budget, out)
		}
		if v.current.selected != 6 {
			t.Fatalf("selection changed after resize to %dx%d: %d", size.width, size.budget, v.current.selected)
		}
	}
	if got := v.view(80, 0, true, nil); got != nil {
		t.Fatalf("zero budget returned rows: %q", got)
	}
	if got := v.view(80, 1, true, nil); len(got) > 1 {
		t.Fatalf("tiny budget returned too many rows: %q", got)
	}
}

func TestContextPanelSanitizesDynamicLabels(t *testing.T) {
	breakdown := contextViewFixture()
	breakdown.PromptSections = []agent.ContextPromptSection{{Name: "sec\x1b[31mret\nline", Tokens: 10}}
	breakdown.Tools = []agent.ContextToolCost{{Name: "\x1b[2Jbad\ntool", Tokens: 10, MCP: true, MCPServer: "docs\x1b[2J\nserver"}}
	breakdown.ToolResultGroups = []agent.ContextToolResultGroup{{Name: "read\r\nnext", Tokens: 10, Results: 1}}
	v := newContextView(breakdown)

	assertBoundedPanelRows(t, v.view(80, 20, true, nil), 80, 20)
	v.open() // System prompt
	sectionRows := v.view(80, 20, true, nil)
	assertBoundedPanelRows(t, sectionRows, 80, 20)
	if !strings.Contains(strings.Join(sectionRows, "\n"), "secret line") {
		t.Fatalf("section label was not sanitized: %q", sectionRows)
	}
	v.back()
	v.moveSelection(1)
	v.open() // Tool definitions
	v.moveSelection(1)
	v.open() // MCP
	servers := v.view(80, 20, true, nil)
	assertBoundedPanelRows(t, servers, 80, 20)
	if !strings.Contains(strings.Join(servers, "\n"), "Server: docs server") || !v.open() {
		t.Fatalf("server label was not sanitized or selectable: %q", servers)
	}
	toolRows := v.view(80, 20, true, nil)
	assertBoundedPanelRows(t, toolRows, 80, 20)
	if !strings.Contains(strings.Join(toolRows, "\n"), "bad tool") {
		t.Fatalf("tool label was not sanitized: %q", toolRows)
	}
	v.back()
	v.back()
	v.back()
	for i := 0; i < 5; i++ {
		v.moveSelection(1)
	}
	v.open() // Tool results
	resultRows := v.view(80, 20, true, nil)
	assertBoundedPanelRows(t, resultRows, 80, 20)
	joined := strings.Join(resultRows, "\n")
	if !strings.Contains(joined, "read") || !strings.Contains(joined, "next") {
		t.Fatalf("result label was not sanitized: %q", resultRows)
	}
}

func TestContextPanelDetailsAndHiddenRoot(t *testing.T) {
	breakdown := contextViewFixture()
	breakdown.Headline = 100
	breakdown.HasUsage = true
	breakdown.UsageTokens = 91
	breakdown.TailTokens = 9
	breakdown.AnchorEntryID = "anchor-entry"
	breakdown.CompactionID = "compaction-entry"
	breakdown.CompactionTokensBefore = 96
	breakdown.CompactionSummaryTokens = 5
	breakdown.RepairCount = 1
	breakdown.PromptSections = []agent.ContextPromptSection{
		{Name: "rules", Tokens: 10, EntryID: "decl-entry"},
		{Name: "skills", Tokens: 10, Checkpoint: true, EntryID: "compaction-entry"},
		{Name: "preamble", Tokens: 5, EntryID: "decl-entry"},
	}
	breakdown.Tools = []agent.ContextToolCost{
		{Name: "read", Tokens: 10, EntryID: "decl-entry"},
		{Name: "mcp__docs__search", Tokens: 20, MCP: true, EntryID: "decl-entry"},
	}
	breakdown.ToolResultGroups = []agent.ContextToolResultGroup{
		{Name: "read", Tokens: 21, Results: 2, Errors: 1, Repairs: 1},
		{Name: "mcp__docs__fetch", MCP: true, Tokens: 8, Results: 1},
	}
	breakdown.Edits = []agent.ContextEditRecord{
		{EditID: "edit-replaced-1", TargetID: "user-replaced", OriginalTokens: 11, CurrentTokens: 14},
		{EditID: "edit-replaced-2", TargetID: "user-replaced", Latest: true, Replaced: true, OriginalTokens: 11, CurrentTokens: 14},
		{EditID: "edit-omitted", TargetID: "user-omitted", Latest: true, Omitted: true, OriginalTokens: 12},
		{EditID: "edit-ignored", TargetID: "user-ignored", Latest: true, Ignored: true, OriginalTokens: 11, CurrentTokens: 11},
		{EditID: "edit-compacted", TargetID: "hidden-compacted", Latest: true, TargetUnavailable: true},
	}
	breakdown.EditRecords, breakdown.EditTargets = 5, 4
	breakdown.OmittedByEdit, breakdown.OmittedByEditTokens = 1, 12
	breakdown.ReplacedByEdit, breakdown.ReplacedOriginalTokens, breakdown.ReplacedCurrentTokens = 1, 11, 14
	breakdown.IgnoredEdits = 1
	breakdown.HiddenEntries = []agent.ContextHiddenEntry{
		{EntryID: "hidden-inactive", Reason: agent.ContextHiddenInactive, Kind: "inactive branch"},
		{EntryID: "hidden-compacted", Reason: agent.ContextHiddenCompacted, Kind: "compacted context"},
		{EntryID: "hidden-old-compaction", Reason: agent.ContextHiddenCompacted, Kind: "older compaction"},
		{EntryID: "hidden-omitted", Reason: agent.ContextHiddenOmittedByEdit, Kind: "user"},
		{EntryID: "hidden-shell", Reason: agent.ContextHiddenExcludedShell, Kind: "shell command"},
		{EntryID: "hidden-dropped", Reason: agent.ContextHiddenDroppedAssistant, Kind: "assistant"},
		{EntryID: "hidden-superseded", Reason: agent.ContextHiddenState, Kind: "superseded declaration"},
		{EntryID: "hidden-state", Reason: agent.ContextHiddenState, Kind: "usage"},
		{EntryID: "hidden-edit", Reason: agent.ContextHiddenState, Kind: "edit record"},
	}
	breakdown.HiddenCounts = agent.ContextHiddenCounts{Total: 9, Inactive: 1, Compacted: 2, OmittedByEdit: 1, ExcludedShell: 1, DroppedAssistant: 1, StateOther: 3}
	breakdown.Entries = []agent.ContextEntryCost{
		{EntryID: "anchor-entry", Type: "assistant", Category: agent.ContextCategoryToolArguments, Tokens: 21, Anchor: true},
		{EntryID: "user-replaced", Type: "user", Category: agent.ContextCategoryUserMessages, Tokens: 14, Edited: true},
		{EntryID: "compaction-entry", Type: "compaction", Category: agent.ContextCategoryCompactionSummary, Tokens: 5, Checkpoint: true},
		{EntryID: "compaction-entry", Type: "compaction", Category: agent.ContextCategorySystemPrompt, Tokens: 4, Checkpoint: true},
		{EntryID: "decl-entry", Type: "declaration", Category: agent.ContextCategorySystemPrompt, Tokens: 10},
		{EntryID: "decl-entry", Type: "declaration", Category: agent.ContextCategoryToolDefinitions, Tokens: 30},
		{EntryID: "result-entry", Type: "toolResult", Tool: "read", Category: agent.ContextCategoryToolResults, Tokens: 12, Error: true},
		{EntryID: "user-ignored", Type: "user", Category: agent.ContextCategoryUserMessages, Tokens: 11},
		{EntryID: "", Type: "toolResult", Tool: "read", Category: agent.ContextCategoryToolResults, Tokens: 9, Error: true, Repair: true},
	}
	v := newContextView(breakdown)
	rootScreen := v.current

	root := strings.Join(v.view(80, 30, true, nil), "\n")
	for _, forbidden := range []string{"anchor-entry", "user-replaced", "compaction-entry", "decl-entry", "result-entry", "hidden-inactive", "hidden-state", "edit-replaced-1", "edit-omitted", "user-omitted"} {
		if strings.Contains(root, forbidden) {
			t.Fatalf("root exposed an ID %q: %q", forbidden, root)
		}
	}
	for _, want := range []string{
		"Hidden / not sent  9 entries",
		"inactive 1 · compacted 2 · omitted by edit 1",
		"excluded !! 1 · dropped assistant 1 · state/other 3",
		"Edits: 1 omitted · 1 replaced · 5 records on 4 targets",
		"omitted 12 tokens · replaced 11 → 14 tokens · 1 ignored",
		"Compaction: 96 before · summary 5 tokens",
		"Repairs: 1 synthetic results",
	} {
		if !strings.Contains(root, want) {
			t.Fatalf("root missing aggregate %q: %q", want, root)
		}
	}

	selectRow := func(screen *contextScreen, prefix string) {
		t.Helper()
		for i, rowIndex := range screen.selectableRows {
			if strings.HasPrefix(screen.rows[rowIndex].text, prefix) {
				screen.selected = i
				screen.followChoice = true
				v.view(80, 20, true, nil)
				return
			}
		}
		t.Fatalf("screen row %q not found", prefix)
	}
	selectRootRow := func(prefix string) {
		t.Helper()
		selectRow(rootScreen, prefix)
	}

	// Hidden / not sent -> reason -> IDs.
	selectRootRow("Hidden / not sent")
	if !v.open() {
		t.Fatal("hidden reasons screen did not open")
	}
	reasons := v.current
	assertBoundedPanelRows(t, v.view(80, 20, true, nil), 80, 20)
	selectRow(reasons, "inactive")
	if !v.open() {
		t.Fatal("inactive IDs screen did not open")
	}
	inactive := strings.Join(v.view(80, 20, true, nil), "\n")
	if !strings.Contains(inactive, "hidden-inactive  inactive branch") {
		t.Fatalf("inactive IDs screen: %q", inactive)
	}
	v.back()
	selectRow(reasons, "state/other")
	if !v.open() {
		t.Fatal("state/other IDs screen did not open")
	}
	state := strings.Join(v.view(80, 20, true, nil), "\n")
	for _, want := range []string{"hidden-superseded  superseded declaration", "hidden-state  usage", "hidden-edit  edit record"} {
		if !strings.Contains(state, want) {
			t.Fatalf("state IDs screen missing %q: %q", want, state)
		}
	}
	v.back()
	v.back()

	// Edit records screen shows edit and target IDs only in detail.
	selectRootRow("Edits:")
	if !v.open() {
		t.Fatal("edits screen did not open")
	}
	edits := strings.Join(v.view(80, 20, true, nil), "\n")
	if strings.Contains(edits, "0 → 0 tokens") {
		t.Fatalf("unavailable target should not show a zero-token comparison: %q", edits)
	}
	for _, want := range []string{
		"edit-replaced-1 → target user-replaced · superseded · 11 → 14 tokens",
		"edit-replaced-2 → target user-replaced · replaced · 11 → 14 tokens",
		"edit-omitted → target user-omitted · omitted · 12 → 0 tokens",
		"edit-ignored → target user-ignored · ignored · 11 → 11 tokens",
		"Target unavailable · edit-compacted → hidden-compacted · latest",
	} {
		if !strings.Contains(edits, want) {
			t.Fatalf("edits screen missing %q: %q", want, edits)
		}
	}
	v.back()

	// Category entry rows and entry detail flags/edit IDs.
	selectRootRow("User messages")
	if !v.open() {
		t.Fatal("user messages screen did not open")
	}
	userRows := v.current
	category := strings.Join(v.view(80, 20, true, nil), "\n")
	if !strings.Contains(category, "user-replaced  user  14 tokens · edited") || !strings.Contains(category, "user-ignored  user  11 tokens") {
		t.Fatalf("user category screen: %q", category)
	}
	selectRow(userRows, "user-replaced")
	if !v.open() {
		t.Fatal("entry detail did not open")
	}
	detail := strings.Join(v.view(80, 20, true, nil), "\n")
	for _, want := range []string{
		"Entry ID: user-replaced", "Type: user", "Flags: edited",
		"Edit edit-replaced-1 → target user-replaced · superseded · 11 → 14 tokens",
		"Edit edit-replaced-2 → target user-replaced · replaced · 11 → 14 tokens",
	} {
		if !strings.Contains(detail, want) {
			t.Fatalf("entry detail missing %q: %q", want, detail)
		}
	}
	v.back()
	v.back()

	// Tool results group entries include an error entry and a repair without
	// an invented ID.
	selectRootRow("Tool results")
	v.open()
	selectRow(v.current, "read")
	v.open()
	resultGroup := strings.Join(v.view(80, 20, true, nil), "\n")
	if !strings.Contains(resultGroup, "result-entry  toolResult:read  12 tokens · error") ||
		!strings.Contains(resultGroup, "repair (no entry ID)  read  9 tokens · error, repair") {
		t.Fatalf("result group entries: %q", resultGroup)
	}
	v.moveSelection(1)
	if !v.open() {
		t.Fatal("repair detail did not open")
	}
	repairDetail := strings.Join(v.view(80, 20, true, nil), "\n")
	if !strings.Contains(repairDetail, "Repair: synthetic result (no entry ID)") || !strings.Contains(repairDetail, "Flags: error, repair") {
		t.Fatalf("repair detail: %q", repairDetail)
	}
	v.back()
	v.back()
	v.back()

	// Declaration and checkpoint writer IDs appear only in detail screens.
	selectRootRow("System prompt")
	v.open()
	selectRow(v.current, "rules")
	v.open()
	sectionDetail := strings.Join(v.view(80, 20, true, nil), "\n")
	if !strings.Contains(sectionDetail, "Writer entry: decl-entry") {
		t.Fatalf("section writer detail: %q", sectionDetail)
	}
	v.back()
	selectRow(v.current, "skills")
	v.open()
	checkpointDetail := strings.Join(v.view(80, 20, true, nil), "\n")
	if !strings.Contains(checkpointDetail, "Writer entry: compaction-entry") || !strings.Contains(checkpointDetail, "Writer: compaction checkpoint") {
		t.Fatalf("checkpoint section detail: %q", checkpointDetail)
	}
	v.back()
	v.back()

	selectRootRow("Tool definitions")
	v.open()
	selectRow(v.current, "built-in / other")
	v.open()
	selectRow(v.current, "read")
	v.open()
	toolDetail := strings.Join(v.view(80, 20, true, nil), "\n")
	if !strings.Contains(toolDetail, "Declaration entry: decl-entry") {
		t.Fatalf("tool declaration detail: %q", toolDetail)
	}
	v.back()
	v.back()
	v.back()

	selectRootRow("Compaction summary")
	v.open()
	compactionDetailRow := strings.Join(v.view(80, 20, true, nil), "\n")
	if !strings.Contains(compactionDetailRow, "compaction-entry  compaction  5 tokens · checkpoint") {
		t.Fatalf("compaction category screen: %q", compactionDetailRow)
	}
	v.open()
	compactionDetail := strings.Join(v.view(80, 20, true, nil), "\n")
	if !strings.Contains(compactionDetail, "Entry ID: compaction-entry") || !strings.Contains(compactionDetail, "Checkpoint entry: compaction-entry") {
		t.Fatalf("compaction entry detail: %q", compactionDetail)
	}
	v.back()
	v.back()

	// Accounting detail is the only place the anchor ID appears.
	selectRootRow("Accounting details")
	v.open()
	accounting := strings.Join(v.view(80, 20, true, nil), "\n")
	for _, want := range []string{"Anchor entry: anchor-entry", "Reported usage: 91 tokens", "Estimated tail: 9 tokens"} {
		if !strings.Contains(accounting, want) {
			t.Fatalf("accounting detail missing %q: %q", want, accounting)
		}
	}
	v.back()
}

func waitShellPanelClosed(t *testing.T, out *shellWriter) {
	t.Helper()
	deadline := time.NewTimer(8 * time.Second)
	defer deadline.Stop()
	for {
		vt := testutil.NewVTModel(80, 24)
		vt.Feed([]byte(out.String()))
		screen := vt.Text()
		if !strings.Contains(screen, "Composition total") && !strings.Contains(screen, "Context ›") {
			return
		}
		select {
		case <-out.updates:
		case <-deadline.C:
			t.Fatalf("context panel did not close: %q", screen)
		}
	}
}

type contextPanelGatedProvider struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
	calls   atomic.Int32
	ctxErr  chan error
}

func (p *contextPanelGatedProvider) Send(ctx context.Context, _ provider.Request, _ func(provider.Delta)) (*provider.Response, error) {
	p.calls.Add(1)
	p.once.Do(func() { close(p.started) })
	var err error
	select {
	case <-ctx.Done():
		err = ctx.Err()
	case <-p.release:
		err = ctx.Err()
	}
	p.ctxErr <- err
	return nil, fmt.Errorf("simulated connection error: CONTEXT_BUSY_ERROR_MARKER")
}

func (p *contextPanelGatedProvider) CloseIdle() {}

type contextPanelSuspendProvider struct {
	started  chan struct{}
	canceled chan struct{}
	release  chan struct{}
	start    sync.Once
	cancel   sync.Once
}

func (p *contextPanelSuspendProvider) Send(ctx context.Context, _ provider.Request, _ func(provider.Delta)) (*provider.Response, error) {
	p.start.Do(func() { close(p.started) })
	<-ctx.Done()
	p.cancel.Do(func() { close(p.canceled) })
	// Keep suspend pending while the REPL processes more input.
	<-p.release
	return nil, ctx.Err()
}

func (p *contextPanelSuspendProvider) CloseIdle() {}

// TestContextPanelDoesNotOpenDuringPendingSuspend proves /context stays closed
// after a suspend request is pending and is still consumed as a local command.
func TestContextPanelDoesNotOpenDuringPendingSuspend(t *testing.T) {
	r := testRuntime(t)
	gated := &contextPanelSuspendProvider{
		started: make(chan struct{}), canceled: make(chan struct{}), release: make(chan struct{}),
	}
	r.prov = gated
	r.authErr = nil
	input, out, _, finished := startShellTestREPL(t, r)
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gated.release) }) }
	defer release()
	if _, err := input.WriteString("held prompt\r"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gated.started:
	case <-time.After(8 * time.Second):
		t.Fatal("provider Send did not start")
	}
	if _, err := input.WriteString("\x1a"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gated.canceled:
	case <-time.After(8 * time.Second):
		t.Fatal("provider context was not cancelled")
	}
	base := out.Len()
	if _, err := input.WriteString("/context\r/hotkeys\r"); err != nil {
		t.Fatal(err)
	}
	out.waitContainsFrom(t, "Keys (fixed", base)
	if strings.Contains(out.String(), "Composition total") {
		t.Fatal("/context opened a panel while suspend was pending")
	}
	quitOffset := out.Len()
	if _, err := input.WriteString("/quit\r"); err != nil {
		t.Fatal(err)
	}
	out.waitContainsFrom(t, quitReleaseMarker, quitOffset)
	release()
	if err := waitShellRepl(t, finished); err != nil {
		t.Fatal(err)
	}
}

// TestContextPanelBusyREPL proves /context is a read-only snapshot while a
// provider run is active: navigation and Esc leave the run uncancelled, and
// the panel adds no request or user message.
func TestContextPanelBusyREPL(t *testing.T) {
	r := testRuntime(t)
	gated := &contextPanelGatedProvider{started: make(chan struct{}), release: make(chan struct{}), ctxErr: make(chan error, 1)}
	r.prov = gated
	r.authErr = nil
	r.cfg.RetryAttempts = 0
	r.settings.MaxRetries = 0
	input, out, _, finished := startShellTestREPL(t, r)
	if _, err := input.WriteString("held prompt\r"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gated.started:
	case <-time.After(8 * time.Second):
		t.Fatal("provider Send did not start")
	}

	base := out.Len()
	if _, err := input.WriteString("/context\r"); err != nil {
		t.Fatal(err)
	}
	out.waitContainsFrom(t, "Composition total", base)
	base = out.Len()
	if _, err := input.WriteString("\x1bOB"); err != nil {
		t.Fatal(err)
	}
	out.waitContainsFrom(t, "→ Tool definitions", base)
	base = out.Len()
	if _, err := input.WriteString("\x1b[C"); err != nil {
		t.Fatal(err)
	}
	out.waitContainsFrom(t, "Context › Tool definitions", base)
	// A paste must not reach the editor or be queued while Send is blocked.
	if _, err := input.WriteString("\x1b[200~discard this paste\r\x1b[201~"); err != nil {
		t.Fatal(err)
	}
	// Esc closes only the panel; /hotkeys works while the provider is blocked.
	base = out.Len()
	if _, err := input.WriteString("\x1b"); err != nil {
		t.Fatal(err)
	}
	waitShellPanelClosed(t, out)
	if _, err := input.WriteString("/hotkeys\r"); err != nil {
		t.Fatal(err)
	}
	out.waitContainsFrom(t, "Keys (fixed", base)
	if gated.calls.Load() != 1 {
		t.Fatalf("provider sends while blocked = %d, want 1", gated.calls.Load())
	}

	// Releasing Send must observe an uncancelled context and report the
	// simulated failure; reopening uses a fresh output offset.
	close(gated.release)
	if err := <-gated.ctxErr; err != nil {
		t.Fatalf("Send context was cancelled: %v", err)
	}
	out.waitContainsFrom(t, "CONTEXT_BUSY_ERROR_MARKER", base)
	base = out.Len()
	if _, err := input.WriteString("/context\r"); err != nil {
		t.Fatal(err)
	}
	out.waitContainsFrom(t, "Composition total", base)
	base = out.Len()
	if _, err := input.WriteString("\x03"); err != nil {
		t.Fatal(err)
	}
	waitShellPanelClosed(t, out)
	if _, err := input.WriteString("/quit\r"); err != nil {
		t.Fatal(err)
	}
	if err := waitShellRepl(t, finished); err != nil {
		t.Fatal(err)
	}
	if gated.calls.Load() != 1 {
		t.Fatalf("provider sends = %d, want 1", gated.calls.Load())
	}
	if userMessages(r.store) != 1 {
		t.Fatalf("user messages = %d, want 1", userMessages(r.store))
	}
}

// TestContextPanelShellREPL proves the snapshot also opens during a running
// shell, leaves the shell uncancelled, and adds no message.
func TestContextPanelShellREPL(t *testing.T) {
	r := testRuntime(t)
	fake := &provider.Fake{}
	r.prov = fake
	r.authErr = nil
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce sync.Once
	var calls atomic.Int32
	ctxErrCh := make(chan error, 1)
	r.shellRunner = func(ctx context.Context, _ *tools.BashTool, _ string, _ func([]byte)) tools.BashRunResult {
		calls.Add(1)
		startOnce.Do(func() { close(started) })
		select {
		case <-ctx.Done():
			ctxErrCh <- ctx.Err()
			return tools.BashRunResult{Cancelled: true}
		case <-release:
			ctxErrCh <- ctx.Err()
		}
		return tools.BashRunResult{ExitCode: intPtr(0)}
	}
	input, out, _, finished := startShellTestREPL(t, r)
	if _, err := input.WriteString("!hold shell\r"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(8 * time.Second):
		t.Fatal("shell did not start")
	}

	base := out.Len()
	if _, err := input.WriteString("/context\r"); err != nil {
		t.Fatal(err)
	}
	out.waitContainsFrom(t, "Composition total", base)
	base = out.Len()
	if _, err := input.WriteString("\x1bOB"); err != nil {
		t.Fatal(err)
	}
	out.waitContainsFrom(t, "→ Tool definitions", base)
	base = out.Len()
	if _, err := input.WriteString("\x1b"); err != nil {
		t.Fatal(err)
	}
	waitShellPanelClosed(t, out)
	if _, err := input.WriteString("/hotkeys\r"); err != nil {
		t.Fatal(err)
	}
	out.waitContainsFrom(t, "Keys (fixed", base)

	close(release)
	if err := <-ctxErrCh; err != nil {
		t.Fatalf("shell context was cancelled: %v", err)
	}
	// Only the settled shell block shows this marker, after the store append.
	out.waitContainsFrom(t, "(no output)", base)
	if calls.Load() != 1 {
		t.Fatalf("shell calls = %d, want 1", calls.Load())
	}
	if _, err := input.WriteString("/quit\r"); err != nil {
		t.Fatal(err)
	}
	if err := waitShellRepl(t, finished); err != nil {
		t.Fatal(err)
	}
	messages := shellMessages(r.store)
	if len(messages) != 1 || messages[0].Command != "hold shell" ||
		messages[0].Cancelled || messages[0].ExitCode == nil || *messages[0].ExitCode != 0 {
		t.Fatalf("shell messages = %+v", messages)
	}
	if userMessages(r.store) != 0 {
		t.Fatalf("panel/shell added %d user messages", userMessages(r.store))
	}
	if fake.CallCount() != 0 {
		t.Fatalf("provider calls = %d, want 0", fake.CallCount())
	}
}

func TestContextPanelKeysThroughREPL(t *testing.T) {
	r := testRuntime(t)
	fake := &provider.Fake{}
	r.prov = fake
	r.authErr = nil
	rules := "abcdef"
	if _, err := r.store.AppendMessage(session.AgentMessage{Role: "system", System: &session.SystemMessage{
		Role: "system", Content: "", Sections: map[string]*string{"rules": &rules},
		ToolsAdded: []session.Tool{{Name: "read", Description: "", Parameters: json.RawMessage(`{}`)}},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.AppendMessage(session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: "abcd"}}); err != nil {
		t.Fatal(err)
	}
	leaf, entries := r.store.LeafID(), r.store.EntryCount()
	input, out, _, finished := startShellTestREPL(t, r)
	send := func(keys, want string) {
		t.Helper()
		offset := out.Len()
		if _, err := input.WriteString(keys); err != nil {
			t.Fatal(err)
		}
		out.waitContainsFrom(t, want, offset)
	}

	if _, err := input.WriteString("/context\r"); err != nil {
		t.Fatal(err)
	}
	out.waitContains(t, "Composition total 29")
	// SS3 Down selects Tool definitions; CSI Right opens it.
	send("\x1bOB", "→ Tool definitions")
	send("\x1b[C", "Context › Tool definitions")
	// Enter opens the built-in group and lists the recorded tool.
	send("\r", "Context › Tool definitions › built-in / other")
	out.waitContains(t, "read  16 tokens")
	// SS3 Left returns to the parent screen.
	send("\x1bOD", "Context › Tool definitions")
	// Backspace returns to the root screen.
	send("\x7f", "Composition total 29")
	// Ctrl+D closes only the panel.
	offset := out.Len()
	if _, err := input.WriteString("\x04"); err != nil {
		t.Fatal(err)
	}
	waitShellPanelClosed(t, out)
	if _, err := input.WriteString("/hotkeys\r"); err != nil {
		t.Fatal(err)
	}
	out.waitContainsFrom(t, "Keys (fixed", offset)
	// Esc also closes only the panel.
	offset = out.Len()
	if _, err := input.WriteString("/context\r"); err != nil {
		t.Fatal(err)
	}
	out.waitContainsFrom(t, "Composition total 29", offset)
	if _, err := input.WriteString("\x1b"); err != nil {
		t.Fatal(err)
	}
	waitShellPanelClosed(t, out)
	if _, err := input.WriteString("/quit\r"); err != nil {
		t.Fatal(err)
	}
	if err := waitShellRepl(t, finished); err != nil {
		t.Fatal(err)
	}
	if fake.CallCount() != 0 {
		t.Fatalf("provider calls=%d, want 0", fake.CallCount())
	}
	if r.store.LeafID() != leaf || r.store.EntryCount() != entries {
		t.Fatalf("panel changed storage: leaf %q->%q entries %d->%d", leaf, r.store.LeafID(), entries, r.store.EntryCount())
	}
}
