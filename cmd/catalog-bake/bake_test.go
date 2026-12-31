package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/provider"
)

// ---- Fixtures ------------------------------------------------------------

type mdOption func(*modelsDevModel)

func intPointer(value int) *int { return &value }

func mdRow(id string, options ...mdOption) modelsDevModel {
	row := modelsDevModel{
		ID:         id,
		Type:       "chat",
		Name:       id,
		Modalities: modelsDevModalities{Input: []string{"text"}},
		Capabilities: modelsDevCapabilities{
			Tools: modelsDevToolCapability{Supported: true},
		},
		Limit: modelsDevLimits{Context: intPointer(128000), Output: intPointer(16384)},
		API:   map[string]modelsDevAPI{"chat-completions": {BaseURL: "https://example.invalid/v1"}},
	}
	for _, option := range options {
		option(&row)
	}
	return row
}

func withName(name string) mdOption {
	return func(row *modelsDevModel) { row.Name = name }
}

func withStatus(status string) mdOption {
	return func(row *modelsDevModel) { row.Status = status }
}

func withReasoning(efforts ...string) mdOption {
	return func(row *modelsDevModel) {
		row.Capabilities.Reasoning.Supported = true
		values := make([]*string, len(efforts))
		for index, effort := range efforts {
			effort := effort
			values[index] = &effort
		}
		row.Capabilities.Reasoning.Effort = values
	}
}

func withReasoningNoEffort() mdOption {
	return func(row *modelsDevModel) { row.Capabilities.Reasoning.Supported = true }
}

// withReasoningToggle marks the reasoning toggle; a positive budgetMax adds
// a budget range with that ceiling, zero leaves the budget range empty.
func withReasoningToggle(budgetMax int) mdOption {
	return func(row *modelsDevModel) {
		row.Capabilities.Reasoning.Supported = true
		enabled := true
		row.Capabilities.Reasoning.Toggle = &enabled
		row.Capabilities.Reasoning.Budget = &modelsDevBudgetRange{}
		if budgetMax > 0 {
			row.Capabilities.Reasoning.Budget.Max = intPointer(budgetMax)
		}
	}
}

// withReasoningToggleZeroCeiling marks the toggle with a budget whose stated
// max is 0. Pi treats any stated max as a range, so the model still gets a
// budget field.
func withReasoningToggleZeroCeiling() mdOption {
	return func(row *modelsDevModel) {
		row.Capabilities.Reasoning.Supported = true
		enabled := true
		row.Capabilities.Reasoning.Toggle = &enabled
		row.Capabilities.Reasoning.Budget = &modelsDevBudgetRange{Max: intPointer(0)}
	}
}

func withLimits(contextWindow, maxTokens int) mdOption {
	return func(row *modelsDevModel) {
		row.Limit = modelsDevLimits{Context: intPointer(contextWindow), Output: intPointer(maxTokens)}
	}
}

func withInputLimit(value string) mdOption {
	return func(row *modelsDevModel) { row.Limit.Input = json.RawMessage(value) }
}

func withAPIs(apis map[string]modelsDevAPI) mdOption {
	return func(row *modelsDevModel) { row.API = apis }
}

func withCost(input, output, cacheRead, cacheWrite float64) mdOption {
	return func(row *modelsDevModel) {
		row.Cost = json.RawMessage(fmt.Sprintf(`{"text":{"input":{"price":%g,"cache":{"read":%g,"write":%g}},"output":{"price":%g}}}`, input, cacheRead, cacheWrite, output))
	}
}

func catalogWith(provider string, rows ...modelsDevModel) modelsDevCatalog {
	models := make(map[string]modelsDevModel, len(rows))
	for _, row := range rows {
		models[row.ID] = row
	}
	return modelsDevCatalog{provider: modelsDevProvider{Models: models}}
}

func buildRows(t *testing.T, catalog modelsDevCatalog, defs []*providerDef) map[string][]*catalogModel {
	t.Helper()
	rows, err := buildCatalog(catalog, openRouterListing{}, defs, false, nil)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}
	return rows
}

func rowByID(rows []*catalogModel, id string) *catalogModel {
	for _, row := range rows {
		if row.ID == id {
			return row
		}
	}
	return nil
}

func orRow(id string, tools bool, options ...func(*openRouterModel)) openRouterModel {
	row := openRouterModel{ID: id, Name: id, ContextLength: 100000}
	row.TopProvider.ContextLength = 100000
	row.TopProvider.MaxCompletionTokens = 10000
	if tools {
		row.SupportedParameters = []string{"tools"}
	}
	for _, option := range options {
		option(&row)
	}
	return row
}

func withORReasoning(mandatory bool, efforts ...string) func(*openRouterModel) {
	return func(row *openRouterModel) {
		row.SupportedParameters = append(row.SupportedParameters, "reasoning")
		row.Reasoning = &openRouterReasoning{Mandatory: mandatory}
		for _, effort := range efforts {
			effort := effort
			row.Reasoning.SupportedEfforts = append(row.Reasoning.SupportedEfforts, &effort)
		}
	}
}

// ---- Provider rules ------------------------------------------------------

func TestOpenAIAndCodexRules(t *testing.T) {
	responsesAPI := map[string]modelsDevAPI{"responses": {BaseURL: "https://api.openai.com/v1"}}
	openAI := catalogWith("openai",
		mdRow("gpt-6.1-sol", withReasoning("low", "medium", "high", "xhigh", "max"),
			withLimits(1050000, 128000),
			withAPIs(map[string]modelsDevAPI{
				"responses":        {BaseURL: "https://api.openai.com/v1"},
				"chat-completions": {BaseURL: "https://api.openai.com/v1"},
			})),
		mdRow("gpt-5.6", withReasoning("low", "high"), withAPIs(responsesAPI)),
		mdRow("gpt-5.6-sol", withReasoning("low", "high"), withAPIs(responsesAPI)),
		mdRow("gpt-5-pro", withLimits(400000, 272000), withAPIs(responsesAPI)),
		mdRow("gpt-4o-audio", withAPIs(map[string]modelsDevAPI{"chat-completions": {BaseURL: "https://api.openai.com/v1"}})),
	)
	rows := buildRows(t, openAI, []*providerDef{openAIProvider()})

	direct := rowByID(rows["openai"], "gpt-6.1-sol")
	if direct == nil {
		t.Fatal("direct gpt-6.1-sol is missing")
	}
	if direct.ContextWindow != 1000000 || direct.MaxTokens != 128000 {
		t.Fatalf("direct gpt-6.1-sol limits = %d/%d, want the reviewed GPT window 1000000/128000", direct.ContextWindow, direct.MaxTokens)
	}
	if value, present := direct.ThinkingLevelMap["off"]; !present || value != nil {
		t.Fatalf("direct gpt-6.1-sol off = %v present=%v, want explicit null", value, present)
	}
	if enabled, present := compatBool(direct, "supportsExplicitPromptCacheMode"); !present || !enabled {
		t.Fatal("direct gpt-6.1-sol lacks explicit prompt-cache support")
	}
	gpt62 := catalogWith("openai", mdRow("gpt-6.2-sol", withReasoning("low", "medium", "high", "xhigh", "max"), withLimits(1050000, 128000), withAPIs(responsesAPI)))
	gpt62Rows := buildRows(t, gpt62, []*providerDef{openAIProvider()})
	direct62 := rowByID(gpt62Rows["openai"], "gpt-6.2-sol")
	if direct62 == nil || direct62.ContextWindow != 1000000 || direct62.MaxTokens != 128000 {
		t.Fatalf("direct gpt-6.2-sol = %+v", direct62)
	}
	if value, present := direct62.ThinkingLevelMap["off"]; !present || value != nil {
		t.Fatalf("direct gpt-6.2-sol off = %v present=%v, want explicit null", value, present)
	}
	for _, field := range []string{"supportsMidConvoEffort", "supportsMidConvoSystemMessages", "supportsToolSearch"} {
		if enabled, present := compatBool(direct62, field); !present || !enabled {
			t.Fatalf("direct gpt-6.2-sol lacks %s", field)
		}
	}
	if rowByID(rows["openai"], "gpt-5.6") != nil || rowByID(rows["openai"], "gpt-5.6-sol") == nil {
		t.Fatal("direct Responses must exclude gpt-5.6 but keep gpt-5.6-sol")
	}
	if rowByID(rows["openai"], "gpt-4o-audio") != nil {
		t.Fatal("Chat Completions-only model was admitted to the Responses provider")
	}
	if pro := rowByID(rows["openai"], "gpt-5-pro"); pro == nil || pro.ContextWindow != 1000000 || pro.MaxTokens != 272000 {
		t.Fatalf("direct gpt-5-pro limits = %+v, want the reviewed GPT window 1000000 over the source output cap 272000", pro)
	}
	if rowByID(rows["openai"], "gpt-5-chat-latest") == nil {
		t.Fatal("authored gpt-5-chat-latest is missing")
	}

	withPresent := catalogWith("openai", mdRow("gpt-5-chat-latest", withName("Upstream Chat"), withAPIs(map[string]modelsDevAPI{
		"responses": {BaseURL: "https://api.openai.com/v1"},
	})))
	preserved := buildRows(t, withPresent, []*providerDef{openAIProvider()})
	if got := rowByID(preserved["openai"], "gpt-5-chat-latest"); got == nil || got.Name != "Upstream Chat" {
		t.Fatalf("authored addition overwrote a present row: %+v", got)
	}

	codexRows := buildRows(t, modelsDevCatalog{}, []*providerDef{openAICodexProvider()})
	codex := rowByID(codexRows["openai-codex"], "gpt-6.1-sol")
	if codex == nil {
		t.Fatal("Codex gpt-6.1-sol is missing")
	}
	if codex.ContextWindow != 1000000 {
		t.Fatalf("Codex gpt-6.1-sol context = %d, want the reviewed GPT window 1000000", codex.ContextWindow)
	}
	if value, present := codex.ThinkingLevelMap["off"]; !present || value != nil {
		t.Fatalf("Codex gpt-6.1-sol off = %v present=%v, want explicit null", value, present)
	}
	if value := codex.ThinkingLevelMap["minimal"]; value == nil || *value != "low" {
		t.Fatalf("Codex gpt-6.1-sol minimal = %v, want low", value)
	}
	if _, exists := rowByID(codexRows["openai-codex"], "gpt-5.6-luna").ThinkingLevelMap["off"]; exists {
		t.Fatal("direct Responses off override leaked into Codex GPT-5.6")
	}
	codex62 := rowByID(codexRows["openai-codex"], "gpt-6.2-astra")
	if codex62 == nil || codex62.ContextWindow != 1000000 || codex62.MaxTokens != 128000 {
		t.Fatalf("Codex gpt-6.2-astra = %+v", codex62)
	}
	if enabled, present := compatBool(codex62, "supportsMidConvoEffort"); !present || !enabled {
		t.Fatal("Codex gpt-6.2-astra lacks mid-conversation effort support")
	}
	codexSol := rowByID(codexRows["openai-codex"], "gpt-6.2-sol")
	if codexSol == nil || codexSol.ContextWindow != 1000000 || codexSol.MaxTokens != 128000 {
		t.Fatalf("Codex gpt-6.2-sol = %+v", codexSol)
	}

	// GPT-6.3 Astra (pi 03808d77c): Codex serves it at a 272k default window;
	// both hosts reject effort none/minimal, so off stays unavailable.
	codex63 := rowByID(codexRows["openai-codex"], "gpt-6.3-astra")
	if codex63 == nil || codex63.ContextWindow != 1000000 || codex63.MaxTokens != 128000 {
		t.Fatalf("Codex gpt-6.3-astra = %+v", codex63)
	}
	if value, present := codex63.ThinkingLevelMap["off"]; !present || value != nil {
		t.Fatalf("Codex gpt-6.3-astra off = %v present=%v, want explicit null", value, present)
	}
	if value := codex63.ThinkingLevelMap["minimal"]; value == nil || *value != "low" {
		t.Fatalf("Codex gpt-6.3-astra minimal = %v, want low", value)
	}
	for _, field := range []string{"supportsMidConvoEffort", "supportsToolSearch", "supportsAdditionalTools"} {
		if enabled, present := compatBool(codex63, field); !present || !enabled {
			t.Fatalf("Codex gpt-6.3-astra lacks %s", field)
		}
	}
	direct63Rows := buildRows(t, catalogWith("openai", mdRow("gpt-6.3-astra", withReasoning("low", "medium", "high", "xhigh", "max"), withLimits(1050000, 128000), withAPIs(responsesAPI))), []*providerDef{openAIProvider()})
	direct63 := rowByID(direct63Rows["openai"], "gpt-6.3-astra")
	if direct63 == nil || direct63.ContextWindow != 1000000 || direct63.MaxTokens != 128000 {
		t.Fatalf("direct gpt-6.3-astra = %+v", direct63)
	}
	if value, present := direct63.ThinkingLevelMap["off"]; !present || value != nil {
		t.Fatalf("direct gpt-6.3-astra off = %v present=%v, want explicit null", value, present)
	}
	if enabled, _ := compatBool(direct63, "supportsMidConvoEffort"); !enabled {
		t.Fatal("direct gpt-6.3-astra lacks mid-conversation effort support")
	}
}

func TestQwenTokenPlanThinkingRules(t *testing.T) {
	rows := buildRows(t, catalogWith("alibaba-token-plan",
		mdRow("qwen3.8-max", withReasoning("low", "medium", "xhigh"), withReasoningToggle(262144)),
		mdRow("glm-5.2", withReasoning("high", "max")),
		mdRow("qwen3.7-max", withReasoningToggle(262144)),
		mdRow("kimi-k2.6", withReasoningToggle(0)),
		mdRow("qwen3.5-max", withReasoningToggleZeroCeiling()),
	), []*providerDef{qwenTokenPlanProvider()})
	qwenRows := rows["qwen-token-plan"]

	// Effort levels plus the toggle: off is supported through
	// enable_thinking, and no budget field joins reasoning_effort.
	effortToggle := rowByID(qwenRows, "qwen3.8-max")
	if effortToggle == nil {
		t.Fatal("qwen3.8-max row is missing")
	}
	if _, present := effortToggle.ThinkingLevelMap["off"]; present {
		t.Fatalf("qwen3.8-max off present (%v), want absent so off survives clamping", effortToggle.ThinkingLevelMap["off"])
	}
	if _, present := effortToggle.Compat["thinkingTokenBudgetField"]; present {
		t.Fatal("effort model must not carry thinkingTokenBudgetField")
	}
	if enabled, _ := compatBool(effortToggle, "supportsReasoningEffort"); !enabled {
		t.Fatal("effort model must keep supportsReasoningEffort")
	}

	// Effort levels without the toggle keep off unavailable.
	glm := rowByID(qwenRows, "glm-5.2")
	if value, present := glm.ThinkingLevelMap["off"]; !present || value != nil {
		t.Fatalf("glm-5.2 off = %v present=%v, want explicit null", value, present)
	}

	// Toggle-only with a stated budget range gets the budget field.
	toggleOnly := rowByID(qwenRows, "qwen3.7-max")
	if got := toggleOnly.Compat["thinkingTokenBudgetField"]; got != "thinking_budget" {
		t.Fatalf("qwen3.7-max thinkingTokenBudgetField = %v, want thinking_budget", got)
	}
	if enabled, _ := compatBool(toggleOnly, "supportsReasoningEffort"); enabled {
		t.Fatal("toggle-only model must not send reasoning_effort")
	}

	// A budget without a range stays uncapped (Kimi K2.x).
	kimi := rowByID(qwenRows, "kimi-k2.6")
	if _, present := kimi.Compat["thinkingTokenBudgetField"]; present {
		t.Fatal("range-less budget must not set thinkingTokenBudgetField")
	}

	// A stated max of 0 is still a stated range (pi checks max !== undefined).
	zeroCeiling := rowByID(qwenRows, "qwen3.5-max")
	if got := zeroCeiling.Compat["thinkingTokenBudgetField"]; got != "thinking_budget" {
		t.Fatalf("zero-ceiling budget thinkingTokenBudgetField = %v, want thinking_budget", got)
	}

	// An effort model never carries the budget field, whatever its budget.
	if _, present := glm.Compat["thinkingTokenBudgetField"]; present {
		t.Fatal("effort-only model must not carry thinkingTokenBudgetField")
	}
}

func TestGroqAndDeepSeekCompatRules(t *testing.T) {
	groqRows := buildRows(t, catalogWith("groq", mdRow("openai/gpt-oss-120b", withReasoningNoEffort())), []*providerDef{groqProvider()})
	groq := rowByID(groqRows["groq"], "openai/gpt-oss-120b")
	if groq == nil {
		t.Fatal("groq row is missing")
	} else if enabled, present := compatBool(groq, "supportsStrictMode"); !present || enabled {
		t.Fatalf("groq supportsStrictMode present=%v enabled=%v, want explicit false", present, enabled)
	}

	deepSeekRows := buildRows(t, modelsDevCatalog{}, []*providerDef{deepSeekProvider()})
	flash := rowByID(deepSeekRows["deepseek"], "deepseek-flash")
	pro := rowByID(deepSeekRows["deepseek"], "deepseek-v4-pro")
	if enabled, _ := compatBool(flash, "supportsMidConvoSystemMessages"); !enabled {
		t.Fatal("deepseek-flash must keep mid-conversation system messages in place")
	}
	if _, present := pro.Compat["supportsMidConvoSystemMessages"]; present {
		t.Fatal("deepseek-v4-pro must not claim in-place system messages")
	}
}

func TestDeepSeekFlashFamilyThinkingLevels(t *testing.T) {
	const fastID = "deepseek-v4.1-flash-fast"
	api := map[string]modelsDevAPI{"chat-completions": {BaseURL: "https://opencode.ai/inference/go/openai/v1"}}
	rows := buildRows(t, catalogWith("opencode-go",
		mdRow(fastID, withReasoning("low", "high", "max"), withReasoningToggle(0), withAPIs(api)),
		mdRow("deepseek-v4.1-flash", withReasoning("low", "high", "max"), withAPIs(api)),
		mdRow("deepseek-v4-flash", withReasoningNoEffort(), withAPIs(api)),
		mdRow("deepseek-v4.1-flashlight", withReasoningNoEffort(), withAPIs(api)),
		mdRow("deepseek-v4-pro", withReasoning("high", "max"), withAPIs(api)),
		mdRow("deepseek-v4.2-flash", withReasoning("high"), withAPIs(api)),
	), []*providerDef{opencodeGoProvider()})

	for _, tc := range []struct {
		id   string
		want []string
	}{
		{fastID, []string{"off", "low", "high", "max"}},
		{"deepseek-v4.1-flash", []string{"low", "high", "max"}},
		{"deepseek-v4-flash", []string{"off", "low", "high", "max"}},
		{"deepseek-v4.1-flashlight", []string{"off", "high", "max"}},
		{"deepseek-v4-pro", []string{"off", "high", "max"}},
		{"deepseek-v4.2-flash", []string{"off", "high"}},
	} {
		t.Run(tc.id, func(t *testing.T) {
			row := rowByID(rows["opencode-go"], tc.id)
			if row == nil {
				t.Fatal("OpenCode Go row is missing")
			}
			model := providerMeta(row)
			if got := provider.SupportedThinking(model); !slices.Equal(got, tc.want) {
				t.Errorf("supported thinking = %v, want %v", got, tc.want)
			}
			if tc.id == fastID {
				request, err := provider.BuildRequest(provider.Request{Model: model, Thinking: "low"})
				if err != nil {
					t.Fatalf("build low-effort request: %v", err)
				}
				if got := request["reasoning_effort"]; got != "low" {
					t.Errorf("reasoning_effort = %v, want low", got)
				}
			}
		})
	}
}

func TestDeepSeekFormatUsesSourceThinkingCapabilities(t *testing.T) {
	// Use an unrecognized ID with the adapter already selected. Effort
	// metadata describes capability, not how to choose a wire format.
	def := opencodeGoProvider()
	def.compatDefaults = func(*catalogModel) map[string]any {
		return map[string]any{"thinkingFormat": "deepseek"}
	}
	api := map[string]modelsDevAPI{"chat-completions": {BaseURL: "https://opencode.ai/inference/go/openai/v1"}}
	rows := buildRows(t, catalogWith("opencode-go",
		mdRow("fixture-with-toggle", withReasoning("low", "high"), withReasoningToggle(0), withAPIs(api)),
		mdRow("fixture-without-toggle", withReasoning("low", "high"), withAPIs(api), func(row *modelsDevModel) {
			// Use source JSON to distinguish explicit false from the omitted
			// toggle in the family fixtures.
			if err := json.Unmarshal([]byte(`{"supported":true,"toggle":false,"effort":["low","high"]}`), &row.Capabilities.Reasoning); err != nil {
				t.Fatal(err)
			}
		}),
	), []*providerDef{def})

	model := providerMeta(rowByID(rows["opencode-go"], "fixture-with-toggle"))
	if got := provider.SupportedThinking(model); !slices.Equal(got, []string{"off", "low", "high"}) {
		t.Errorf("supported thinking = %v, want [off low high]", got)
	}
	for _, tc := range []struct {
		level      string
		wantType   string
		wantEffort any
	}{
		{"low", "enabled", "low"},
		{"off", "disabled", nil},
	} {
		request, err := provider.BuildRequest(provider.Request{Model: model, Thinking: tc.level})
		if err != nil {
			t.Fatalf("build %s request: %v", tc.level, err)
		}
		thinking, _ := request["thinking"].(map[string]any)
		if got := thinking["type"]; got != tc.wantType {
			t.Errorf("%s request thinking.type = %v, want %s", tc.level, got, tc.wantType)
		}
		if got := request["reasoning_effort"]; got != tc.wantEffort {
			t.Errorf("%s request reasoning_effort = %v, want %v", tc.level, got, tc.wantEffort)
		}
	}
	alwaysThinking := providerMeta(rowByID(rows["opencode-go"], "fixture-without-toggle"))
	if got := provider.SupportedThinking(alwaysThinking); !slices.Equal(got, []string{"low", "high"}) {
		t.Errorf("explicit false toggle: supported thinking = %v, want [low high]", got)
	}
}

func TestAnthropicFallbacksAndProviderAdmissions(t *testing.T) {
	anthropic := catalogWith("anthropic",
		mdRow("claude-sonnet-4-5", withStatus("deprecated"), withReasoningNoEffort(), withCost(3, 15, 0.3, 3.75)),
		mdRow("claude-opus-4-8", withReasoningNoEffort(), withCost(5, 25, 0.5, 6.25)),
		mdRow("claude-opus-5", withReasoning("low", "medium", "high"), withCost(5, 25, 0.5, 6.25)),
		mdRow("claude-fable-5-2", withName("Upstream Fable"), withReasoning("low", "medium", "high")),
	)
	rows := buildRows(t, anthropic, []*providerDef{anthropicProvider()})
	if rowByID(rows["anthropic"], "claude-sonnet-4-5") == nil {
		t.Fatal("deprecated direct Anthropic default was filtered out")
	}
	fable := rowByID(rows["anthropic"], "claude-fable-5-2")
	if fable == nil || fable.Name != "Upstream Fable" {
		t.Fatalf("authored Fable overwrote the source row: %+v", fable)
	}
	allowed, ok := fable.Compat["allowedFallbackModels"].([]fallbackModel)
	if !ok || len(allowed) != 1 || allowed[0].Model != "claude-opus-5" {
		t.Fatalf("Fable fallbacks = %+v, want only claude-opus-5", fable.Compat["allowedFallbackModels"])
	}
	if allowed[0].Cost.Input != 5 || allowed[0].Cost.Output != 25 || allowed[0].Cost.CacheRead != 0.5 || allowed[0].Cost.CacheWrite != 6.25 {
		t.Fatalf("fallback nested cost = %+v", allowed[0].Cost)
	}

	missingTarget := catalogWith("anthropic",
		mdRow("claude-fable-5-2", withReasoning("low", "high")),
		mdRow("claude-opus-4-8", withReasoningNoEffort()),
	)
	missingRows := buildRows(t, missingTarget, []*providerDef{anthropicProvider()})
	if _, present := rowByID(missingRows["anthropic"], "claude-fable-5-2").Compat["allowedFallbackModels"]; present {
		t.Fatal("fallback list was emitted without a compatible present target")
	}

	minimax := catalogWith("minimax",
		mdRow("MiniMax-M2.7", withStatus("deprecated"), withReasoningNoEffort()),
		mdRow("MiniMax-M2", withReasoningNoEffort()),
	)
	minimaxRows := buildRows(t, minimax, []*providerDef{minimaxProvider()})
	if rowByID(minimaxRows["minimax"], "MiniMax-M2.7") == nil {
		t.Fatal("deprecated MiniMax default was filtered out")
	}
	if rowByID(minimaxRows["minimax"], "MiniMax-M2") != nil {
		t.Fatal("hidden MiniMax model was admitted")
	}

	xiaomi := catalogWith("xiaomi",
		mdRow("mimo-old", withStatus("deprecated"), withReasoningNoEffort()),
		mdRow("mimo-live", withReasoningNoEffort()),
	)
	xiaomiRows := buildRows(t, xiaomi, []*providerDef{xiaomiProvider("xiaomi")})
	if rowByID(xiaomiRows["xiaomi"], "mimo-old") != nil || rowByID(xiaomiRows["xiaomi"], "mimo-live") == nil {
		t.Fatal("Xiaomi deprecated filter did not apply")
	}

	opencode := catalogWith("opencode-go",
		mdRow("old-model", withStatus("deprecated")),
		mdRow("live-model", withAPIs(map[string]modelsDevAPI{
			"messages": {BaseURL: "https://opencode.ai/inference/go/anthropic"},
		})),
	)
	opencodeRows := buildRows(t, opencode, []*providerDef{opencodeGoProvider()})
	if rowByID(opencodeRows["opencode-go"], "old-model") != nil || rowByID(opencodeRows["opencode-go"], "live-model") == nil {
		t.Fatal("OpenCode Go deprecated filter did not apply")
	}
}

func TestClaudeLatestAliasAdaptiveThinking(t *testing.T) {
	for _, id := range []string{"~anthropic/claude-latest", "~anthropic/claude-sonnet-latest"} {
		model := catalogModel{ID: id, API: "anthropic-messages"}
		applyClaudeFamilyRules(&model)
		if model.Compat["forceAdaptiveThinking"] != true {
			t.Errorf("expected adaptive thinking for %q", id)
		}
	}
}

func TestClaudeMidConversationEffortPreservesHaikuOff(t *testing.T) {
	for _, id := range []string{"claude-haiku-5-5", "claude-haiku-5.5-20261001"} {
		t.Run(id, func(t *testing.T) {
			rows := buildRows(t, catalogWith("anthropic", mdRow(id, withReasoningNoEffort())), []*providerDef{anthropicProvider()})
			row := rowByID(rows["anthropic"], id)
			if enabled, _ := compatBool(row, "supportsMidConvoEffort"); !enabled {
				t.Fatal("Haiku lost mid-conversation effort support")
			}
			if value, present := row.ThinkingLevelMap["off"]; present && value == nil {
				t.Fatal("the catalog disables Haiku's off level")
			}
		})
	}
}

func TestModelsDevCostOnlyAffectsConsumers(t *testing.T) {
	const correct = `{"text":{"input":{"price":2,"cache":{"write":{"5m":0,"1h":5}}},"output":{"price":10}}}`
	const explicit = `{"text":{"input":{"price":2,"cache":{"write":null,"explicit":{"write":2.5}}},"output":{"price":10}}}`
	const malformed = `{"text":{"input":{"price":2,"cache":{"write":{"5m":"invalid","1h":5}}},"output":{"price":10}}}`
	for _, tc := range []struct {
		name, provider, cost string
		def                  *providerDef
		wantCache, wantError bool
	}{
		{"first TTL price wins even if zero", "openai", correct, openAIProvider(), false, false},
		{"null write falls back to explicit price", "openai", explicit, openAIProvider(), true, false},
		{"invalid consumed price fails", "openai", malformed, openAIProvider(), false, true},
		{"unused cost shape is ignored", "groq", `[]`, groqProvider(), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var model modelsDevModel
			if err := json.Unmarshal([]byte(`{"id":"fixture","type":"chat","capabilities":{"tools":{"supported":true}},"api":{"responses":{}},"cost":`+tc.cost+`}`), &model); err != nil {
				t.Fatalf("decode catalog row: %v", err)
			}
			rows, err := buildCatalog(catalogWith(tc.provider, model), openRouterListing{}, []*providerDef{tc.def}, false, nil)
			if tc.wantError {
				if err == nil || !strings.Contains(err.Error(), tc.provider+"/fixture") || !strings.Contains(err.Error(), "cost") {
					t.Fatalf("invalid cost error = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			row := rowByID(rows[tc.provider], "fixture")
			if row == nil {
				t.Fatal("fixture row missing")
			}
			if got, _ := compatBool(row, "supportsExplicitPromptCacheMode"); got != tc.wantCache {
				t.Fatalf("explicit cache support = %v, want %v", got, tc.wantCache)
			}
		})
	}
}

func TestKimiCodingHighspeedPreservesExplicitStates(t *testing.T) {
	catalog := catalogWith("kimi-code-plan-global",
		mdRow("kimi-for-coding-highspeed", withReasoningNoEffort()),
	)
	rows := buildRows(t, catalog, []*providerDef{kimiCodingProvider()})
	row := rowByID(rows["kimi-coding"], "kimi-for-coding-highspeed")
	if row == nil {
		t.Fatal("highspeed row is missing")
	}
	if len(row.ThinkingLevelMap) != 1 {
		t.Fatalf("thinking map = %v, want only off", row.ThinkingLevelMap)
	}
	if value, present := row.ThinkingLevelMap["off"]; !present || value != nil {
		t.Fatal("off must be present and null")
	}
	enabled, present := compatBool(row, "supportsStrictMode")
	if !present || enabled {
		t.Fatal("supportsStrictMode must be present and false")
	}
	data, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, `"off":null`) || !strings.Contains(text, `"supportsStrictMode":false`) {
		t.Fatalf("explicit states were lost: %s", text)
	}
	if strings.Contains(text, `"low"`) {
		t.Fatalf("absent low level became explicit: %s", text)
	}
}

func TestOpenCodeGoRouting(t *testing.T) {
	catalog := catalogWith("opencode-go",
		mdRow("gpt-5.6-luna", withReasoning("low", "high"), withAPIs(map[string]modelsDevAPI{
			"chat-completions": {BaseURL: "https://opencode.ai/inference/go/openai/v1"},
			"messages":         {BaseURL: "https://opencode.ai/inference/go/anthropic"},
			"responses":        {BaseURL: "https://opencode.ai/inference/go/openai/v1"},
		})),
		mdRow("claude-sonnet-4-5", withReasoningNoEffort(), withAPIs(map[string]modelsDevAPI{
			"messages": {BaseURL: "https://opencode.ai/inference/go/anthropic/v1"},
		})),
		mdRow("qwen3.6-plus", withReasoningNoEffort(), withAPIs(map[string]modelsDevAPI{
			"messages": {BaseURL: "https://opencode.ai/inference/go/anthropic"},
		})),
	)
	rows := buildRows(t, catalog, []*providerDef{opencodeGoProvider()})

	native := rowByID(rows["opencode-go"], "gpt-5.6-luna")
	if native.API != "openai-responses" || native.BaseURL != "https://opencode.ai/inference/go/openai/v1" {
		t.Fatalf("native precedence = %s %s", native.API, native.BaseURL)
	}
	if native.ContextWindow != 922000 {
		t.Fatalf("gpt-5.6-luna context = %d, want 922000", native.ContextWindow)
	}
	if got, _ := compatString(native, "sessionAffinityFormat"); got != "openai-nosession" {
		t.Fatalf("Responses route session affinity = %q", got)
	}
	messages := rowByID(rows["opencode-go"], "claude-sonnet-4-5")
	if messages.API != "anthropic-messages" || messages.BaseURL != "https://opencode.ai/inference/go/anthropic" {
		t.Fatalf("Messages suffix normalization = %s %s", messages.API, messages.BaseURL)
	}
	if messages.ContextWindow != 200000 {
		t.Fatalf("Sonnet 4.5 context = %d, want 200000", messages.ContextWindow)
	}
	qwen := rowByID(rows["opencode-go"], "qwen3.6-plus")
	if qwen.API != "openai-completions" || qwen.BaseURL != "https://opencode.ai/inference/go/openai/v1" {
		t.Fatalf("Qwen reroute = %s %s", qwen.API, qwen.BaseURL)
	}
	if got, _ := compatString(qwen, "thinkingFormat"); got != "qwen" {
		t.Fatalf("Qwen thinking format = %q", got)
	}

	unapproved := catalogWith("opencode-go", mdRow("bad-route", withAPIs(map[string]modelsDevAPI{
		"messages": {BaseURL: "https://attacker.example/v1"},
	})))
	if _, err := buildCatalog(unapproved, openRouterListing{}, []*providerDef{opencodeGoProvider()}, false, nil); err == nil ||
		!strings.Contains(err.Error(), "outside the reviewed OpenCode allowlist") {
		t.Fatalf("unapproved endpoint error = %v", err)
	}

	legacyMessages := catalogWith("opencode-go", mdRow("qwen3.6-plus", withAPIs(map[string]modelsDevAPI{
		"messages": {BaseURL: "https://opencode.ai/inference/go/v1"},
	})))
	if _, err := buildCatalog(legacyMessages, openRouterListing{}, []*providerDef{opencodeGoProvider()}, false, nil); err == nil ||
		!strings.Contains(err.Error(), "outside the reviewed OpenCode allowlist") {
		t.Fatalf("reroute accepted a Messages path without the /anthropic suffix: %v", err)
	}

	badCompat := catalogWith("opencode-go", mdRow("kimi-k2.6", withReasoningNoEffort(), withAPIs(map[string]modelsDevAPI{
		"chat-completions": {BaseURL: "https://opencode.ai/inference/go/openai/v1"},
	})))
	if _, err := buildCatalog(badCompat, openRouterListing{}, []*providerDef{opencodeGoProvider()}, false, nil); err == nil ||
		!strings.Contains(err.Error(), "supportsLongCacheRetention") {
		t.Fatalf("unsupported adapter field error = %v", err)
	}
}

func TestOpenCodeGoKimiMidConvoCapabilities(t *testing.T) {
	const input = `{"opencode-go":{"models":{
		"original":{"id":"kimi-k3","type":"chat","capabilities":{"tools":{"supported":true},"system_updates":true},
			"api":{"chat-completions":{"base_url":"https://opencode.ai/inference/go/openai/v1","capabilities":{"tools":{"updates":["add"]}}}}},
		"fast":{"id":"kimi-k3.1-pro-fast","type":"chat","capabilities":{"tools":{"supported":true},"system_updates":false},
			"api":{"chat-completions":{"base_url":"https://opencode.ai/inference/go/openai/v1","capabilities":{"tools":{"updates":[]}}}}},
		"missing":{"id":"kimi-k3.2","type":"chat","capabilities":{"tools":{"supported":true}},
			"api":{"chat-completions":{"base_url":"https://opencode.ai/inference/go/openai/v1"}}}
	}}}`
	var catalog modelsDevCatalog
	if err := json.Unmarshal([]byte(input), &catalog); err != nil {
		t.Fatal(err)
	}
	rows := buildRows(t, catalog, []*providerDef{opencodeGoProvider()})["opencode-go"]
	for _, tc := range []struct {
		id   string
		want bool
	}{
		{"kimi-k3", true},
		{"kimi-k3.1-pro-fast", false},
		{"kimi-k3.2", true},
	} {
		row := rowByID(rows, tc.id)
		if row == nil {
			t.Fatalf("missing %s", tc.id)
		}
		for _, key := range []string{"supportsMidConvoSystemMessages", "supportsMidConvoToolAdditions"} {
			if got, present := compatBool(row, key); !present || got != tc.want {
				t.Errorf("%s %s = %t (present=%t), want %t", tc.id, key, got, present, tc.want)
			}
		}
	}
}

func TestOpenRouterSelection(t *testing.T) {
	listing := openRouterListing{Data: []openRouterModel{
		orRow("anthropic/claude-sonnet-4.5", true, withORReasoning(false, "none", "low", "high")),
		orRow("anthropic/claude-sonnet-4.5:batch", true),
		orRow("google/gemini-test", true, withORReasoning(true, "low", "high")),
		orRow("openai/gpt-4o", true),
		orRow("no-tools/model", false),
	}}
	rows, err := buildCatalog(modelsDevCatalog{}, listing, []*providerDef{openRouterProvider()}, false, nil)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}
	openRouter := rows["openrouter"]
	if len(openRouter) != 5 {
		t.Fatalf("rows = %d, want batch, google, openai, auto, fusion", len(openRouter))
	}
	if rowByID(openRouter, "anthropic/claude-sonnet-4.5") != nil {
		t.Fatal("non-batch Anthropic Messages row was not excluded")
	}
	batch := rowByID(openRouter, "anthropic/claude-sonnet-4.5:batch")
	if batch == nil || batch.API != "openai-completions" {
		t.Fatalf("batch Anthropic row = %+v", batch)
	}
	if got, _ := compatString(batch, "cacheControlFormat"); got != "anthropic" {
		t.Fatalf("batch cache control = %q", got)
	}
	mandatory := rowByID(openRouter, "google/gemini-test")
	if mandatory == nil || !mandatory.Reasoning {
		t.Fatalf("mandatory reasoning capability missing: %+v", mandatory)
	}
	if value, present := mandatory.ThinkingLevelMap["off"]; !present || value != nil {
		t.Fatal("mandatory reasoner off must be explicit null")
	}
	if rowByID(openRouter, "no-tools/model") != nil {
		t.Fatal("tool-less OpenRouter model was admitted")
	}
	if auto := rowByID(openRouter, "auto"); auto == nil || auto.ContextWindow != 2000000 {
		t.Fatalf("authored auto alias = %+v", auto)
	}
	if fusion := rowByID(openRouter, "openrouter/fusion"); fusion == nil || fusion.ContextWindow != 1000000 {
		t.Fatalf("authored fusion alias = %+v", fusion)
	}
	if _, present := mandatory.Compat["supportsDeveloperRole"]; !present {
		t.Fatal("non-OpenAI/Anthropic OpenRouter row must set supportsDeveloperRole false")
	}
	if _, present := rowByID(openRouter, "openai/gpt-4o").Compat["supportsDeveloperRole"]; present {
		t.Fatal("OpenAI OpenRouter row must keep the developer-role default")
	}
}

func TestGoogleAliasAndMistralEffort(t *testing.T) {
	google := catalogWith("google",
		mdRow("gemini-flash-latest", withName("Flash Latest"), withAPIs(map[string]modelsDevAPI{
			"generate-content": {BaseURL: "https://generativelanguage.googleapis.com/v1beta"},
		})),
		mdRow("gemini-3.5-flash", withReasoning("low", "medium", "high"), withLimits(500000, 65536),
			withAPIs(map[string]modelsDevAPI{"generate-content": {BaseURL: "https://generativelanguage.googleapis.com/v1beta"}})),
		mdRow("gemma-4-test", withReasoningNoEffort(),
			withAPIs(map[string]modelsDevAPI{"generate-content": {BaseURL: "https://generativelanguage.googleapis.com/v1beta"}})),
	)
	googleRows := buildRows(t, google, []*providerDef{googleProvider()})
	alias := rowByID(googleRows["google"], "gemini-flash-latest")
	if alias == nil || alias.Name != "Flash Latest" || alias.ContextWindow != 500000 || alias.MaxTokens != 65536 || !alias.Reasoning {
		t.Fatalf("alias metadata = %+v", alias)
	}
	if value := alias.ThinkingLevelMap["low"]; value == nil || *value != "low" {
		t.Fatalf("alias thinking map = %v", alias.ThinkingLevelMap)
	}
	gemma := rowByID(googleRows["google"], "gemma-4-test")
	if value := gemma.ThinkingLevelMap["minimal"]; value == nil || *value != "MINIMAL" {
		t.Fatalf("Gemma minimal = %v", gemma.ThinkingLevelMap["minimal"])
	}
	if value := gemma.ThinkingLevelMap["high"]; value == nil || *value != "HIGH" {
		t.Fatalf("Gemma high = %v", gemma.ThinkingLevelMap["high"])
	}

	mistral := catalogWith("mistral",
		mdRow("mistral-effort", withReasoning("none", "high")),
		mdRow("magistral-test", withReasoningNoEffort()),
	)
	mistralRows := buildRows(t, mistral, []*providerDef{mistralProvider()})
	effort := rowByID(mistralRows["mistral"], "mistral-effort")
	if value := effort.ThinkingLevelMap["off"]; value == nil || *value != "none" {
		t.Fatalf("Mistral off = %v", effort.ThinkingLevelMap["off"])
	}
	if value := effort.ThinkingLevelMap["high"]; value == nil || *value != "high" {
		t.Fatalf("Mistral high = %v", effort.ThinkingLevelMap["high"])
	}
	if rowByID(mistralRows["mistral"], "magistral-test").ThinkingLevelMap != nil {
		t.Fatal("Mistral reasoning model without effort got a generic map")
	}
}

// The family flags record on every Gemini row how its thinking is configured
// and whether its function calls carry IDs. A model ID without a version,
// such as gemini-helium, depends on its thinking levels.
func TestGoogleFamilyRules(t *testing.T) {
	levels := map[string]*string{"low": stringPointer("low"), "high": stringPointer("high")}
	for _, tc := range []struct {
		id       string
		levels   map[string]*string
		thinking string
		ids      bool
	}{
		{"gemini-helium", levels, "level", true},
		{"gemini-pro-latest", levels, "level", true},
		{"gemini-4-argon", nil, "level", true},
		{"vendor-gemini-4-argon", nil, "level", true},
		{"gemini-3.1-pro-preview", nil, "level", true},
		{"gemini-3-flash-preview", nil, "level", true},
		{"gemini-flash-latest", nil, "level", false},
		{"gemma-4-26b-a4b-it", levels, "level", false},
		{"gemini-2.5-flash", nil, "budget", false},
		{"deep-research-preview-04-2026", nil, "budget", false},
	} {
		model := &catalogModel{ID: tc.id, API: "google-generative-ai", ThinkingLevelMap: tc.levels}
		applyGoogleFamilyRules(model)
		if model.Compat["thinkingConfig"] != tc.thinking || model.Compat["requiresToolCallId"] != tc.ids || model.Compat["supportsStrictMode"] != tc.ids {
			t.Errorf("family flags for %s = %v, want %s/%v", tc.id, model.Compat, tc.thinking, tc.ids)
		}
	}

	// A flag the provider already set wins; the rule fills the other keys.
	preset := &catalogModel{ID: "gemini-4-argon", API: "google-generative-ai",
		Compat: map[string]any{"thinkingConfig": "budget", "requiresToolCallId": false}}
	applyGoogleFamilyRules(preset)
	if preset.Compat["thinkingConfig"] != "budget" || preset.Compat["requiresToolCallId"] != false || preset.Compat["supportsStrictMode"] != true {
		t.Fatalf("provider flags were overwritten: %v", preset.Compat)
	}

	other := &catalogModel{ID: "gemini-4-argon", API: "openai-completions"}
	applyGoogleFamilyRules(other)
	if other.Compat != nil {
		t.Fatalf("a model on another API received Gemini flags: %v", other.Compat)
	}
}

// A bake from models.dev rows gives an ID without a version the same flags
// from its thinking levels, and the published row still builds a request.
func TestGoogleFamilyFlagsFromBake(t *testing.T) {
	google := catalogWith("google",
		mdRow("gemini-helium", withReasoning("low", "high"),
			withAPIs(map[string]modelsDevAPI{"generate-content": {BaseURL: "https://generativelanguage.googleapis.com/v1beta"}})),
		mdRow("gemini-2.5-flash", withReasoningNoEffort(),
			withAPIs(map[string]modelsDevAPI{"generate-content": {BaseURL: "https://generativelanguage.googleapis.com/v1beta"}})),
	)
	rows := buildRows(t, google, []*providerDef{googleProvider()})
	helium := rowByID(rows["google"], "gemini-helium")
	if helium.Compat["thinkingConfig"] != "level" || helium.Compat["requiresToolCallId"] != true {
		t.Fatalf("gemini-helium flags = %v", helium.Compat)
	}
	flash := rowByID(rows["google"], "gemini-2.5-flash")
	if flash.Compat["thinkingConfig"] != "budget" || flash.Compat["requiresToolCallId"] != false {
		t.Fatalf("gemini-2.5-flash flags = %v", flash.Compat)
	}
}

// ---- Failure, replay, and publishing ------------------------------------

func TestBakeRejectsIncompleteOrConflictingInputs(t *testing.T) {
	partial := modelsDevCatalog{
		"anthropic": {Models: map[string]modelsDevModel{"row": mdRow("row")}},
		"openai":    {Models: map[string]modelsDevModel{}},
	}
	if _, err := buildCatalog(partial, openRouterListing{}, providerDefinitions(), true, nil); err == nil ||
		!strings.Contains(err.Error(), `models.dev source "openai"`) {
		t.Fatalf("missing bucket error = %v", err)
	}

	// A bucket can exist but contain no eligible source rows. OpenAI's authored
	// alias must not turn that into a successful full bake.
	for _, bucket := range requiredModelsDevSources {
		partial[bucket] = catalogWith(bucket, mdRow("row"))[bucket]
	}
	listing := openRouterListing{Data: []openRouterModel{orRow("example/model", true)}}
	if _, err := buildCatalog(partial, listing, providerDefinitions(), true, nil); err == nil ||
		!strings.Contains(err.Error(), `models.dev source "openai" has no eligible models`) {
		t.Fatalf("empty eligible OpenAI source error = %v", err)
	}

	duplicates := modelsDevCatalog{"groq": {Models: map[string]modelsDevModel{
		"first":  mdRow("same-id", withName("First")),
		"second": mdRow("same-id", withName("Second")),
	}}}
	if _, err := buildCatalog(duplicates, openRouterListing{}, []*providerDef{groqProvider()}, false, nil); err == nil ||
		!strings.Contains(err.Error(), "conflicting duplicate") {
		t.Fatalf("conflicting duplicate error = %v", err)
	}

	openAIResponses := map[string]modelsDevAPI{"responses": {BaseURL: "https://api.openai.com/v1"}}
	openAIDuplicates := modelsDevCatalog{"openai": {Models: map[string]modelsDevModel{
		"first":  mdRow("gpt-6.1-sol", withName("First"), withLimits(1050000, 64000), withAPIs(openAIResponses)),
		"second": mdRow("gpt-6.1-sol", withName("Second"), withLimits(1050000, 64000), withAPIs(openAIResponses)),
	}}}
	if _, err := buildCatalog(openAIDuplicates, openRouterListing{}, []*providerDef{openAIProvider()}, false, nil); err == nil ||
		!strings.Contains(err.Error(), "conflicting duplicate") {
		t.Fatalf("reviewed OpenAI duplicate with differing names error = %v", err)
	}

	duplicates["groq"].Models["first"] = mdRow("same-id", withReasoning("low"))
	duplicates["groq"].Models["second"] = mdRow("same-id", withReasoning("high"))
	if _, err := buildCatalog(duplicates, openRouterListing{}, []*providerDef{groqProvider()}, false, nil); err == nil ||
		!strings.Contains(err.Error(), "conflicting duplicate") {
		t.Fatalf("conflicting duplicate effort error = %v", err)
	}

	identical := modelsDevCatalog{"groq": {Models: map[string]modelsDevModel{
		"first":  mdRow("same-id", withReasoning("low", "high")),
		"second": mdRow("same-id", withReasoning("high", "low")),
	}}}
	rows, err := buildCatalog(identical, openRouterListing{}, []*providerDef{groqProvider()}, false, nil)
	if err != nil {
		t.Fatalf("identical duplicates failed: %v", err)
	}
	if len(rows["groq"]) != 1 {
		t.Fatalf("identical duplicates produced %d rows", len(rows["groq"]))
	}

	negative := catalogWith("groq", func() modelsDevModel {
		row := mdRow("negative")
		row.Limit.Context = intPointer(-1)
		return row
	}())
	if _, err := buildCatalog(negative, openRouterListing{}, []*providerDef{groqProvider()}, false, nil); err == nil ||
		!strings.Contains(err.Error(), "negative context limit") {
		t.Fatalf("negative limit error = %v", err)
	}
}

func reviewedProjectionModel(t *testing.T, providerID, modelID, contextLimit, inputValue string, includeInput bool) *catalogModel {
	t.Helper()
	var limitFields []string
	if contextLimit != "" {
		limitFields = append(limitFields, `"context":`+contextLimit)
	}
	if includeInput {
		limitFields = append(limitFields, `"input":`+inputValue)
	}
	limitJSON := "{" + strings.Join(limitFields, ",") + "}"
	body := []byte(fmt.Sprintf(
		`{"%s":{"models":{"fixture":{"id":%q,"type":"chat","limit":%s,"capabilities":{"tools":{"supported":true}}}}}}`,
		providerID, modelID, limitJSON,
	))
	if err := validateModelsDevJSON(body); err != nil {
		t.Fatalf("validate source JSON: %v", err)
	}
	var catalog modelsDevCatalog
	if err := json.Unmarshal(body, &catalog); err != nil {
		t.Fatalf("decode source JSON: %v", err)
	}
	sources, err := modelsDevChatModels(catalog, providerID)
	if err != nil {
		t.Fatalf("normalize source row: %v", err)
	}
	if len(sources) != 1 {
		t.Fatalf("normalized source rows = %d, want 1", len(sources))
	}
	var definition *providerDef
	switch providerID {
	case "openai":
		definition = openAIProvider()
	case "opencode-go":
		definition = opencodeGoProvider()
	default:
		t.Fatalf("test provider %q has no projection definition", providerID)
	}
	return newCatalogModel(definition, sources[0])
}

func TestReviewedSourceInputProjection(t *testing.T) {
	for _, tc := range []struct {
		name         string
		input        string
		includeInput bool
		want         int
	}{
		{name: "valid smaller input", input: "900000", includeInput: true, want: 900000},
		{name: "absent", want: 1050000},
		{name: "null", input: "null", includeInput: true, want: 1050000},
		{name: "zero", input: "0", includeInput: true, want: 1050000},
		{name: "negative", input: "-1", includeInput: true, want: 1050000},
		{name: "wrong type", input: `"large"`, includeInput: true, want: 1050000},
		{name: "fractional", input: "900000.5", includeInput: true, want: 1050000},
		{name: "overflowing", input: "18446744073709551616", includeInput: true, want: 1050000},
		{name: "greater than context", input: "1050001", includeInput: true, want: 1050000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := reviewedProjectionModel(t, "openai", "gpt-6.1-sol", "1050000", tc.input, tc.includeInput)
			if model.ContextWindow != tc.want {
				t.Fatalf("context = %d, want %d", model.ContextWindow, tc.want)
			}
		})
	}

	withoutContext := reviewedProjectionModel(t, "openai", "gpt-6.1-sol", "", "2048", true)
	if withoutContext.ContextWindow != 4096 {
		t.Fatalf("context without a source limit = %d, want existing default 4096", withoutContext.ContextWindow)
	}

	for _, tc := range []struct {
		provider, model string
		context         string
		want            int
	}{
		{"openai", "gpt-5-pro", "400000", 400000},
		{"openai", "gpt-5.3-codex-spark", "400000", 400000},
		{"opencode-go", "hy4", "300000", 300000},
		{"opencode-go", "hy4-flash-free", "300000", 300000},
		{"opencode-go", "gpt-6.1-sol", "300000", 300000},
	} {
		t.Run(tc.provider+"/"+tc.model, func(t *testing.T) {
			model := reviewedProjectionModel(t, tc.provider, tc.model, tc.context, "100000", true)
			if model.ContextWindow != tc.want {
				t.Fatalf("context = %d, want source context %d", model.ContextWindow, tc.want)
			}
		})
	}

	wrongTypeOnExcludedRow := reviewedProjectionModel(t, "openai", "gpt-5-pro", "400000", `"large"`, true)
	if wrongTypeOnExcludedRow.ContextWindow != 400000 {
		t.Fatalf("excluded row context = %d, want source context 400000", wrongTypeOnExcludedRow.ContextWindow)
	}
}

func limitOverrideBakeDeps(t *testing.T) bakeDeps {
	t.Helper()
	modelsDev := make(modelsDevCatalog, len(requiredModelsDevSources))
	for _, source := range requiredModelsDevSources {
		modelsDev[source] = catalogWith(source, mdRow("row"))[source]
	}

	responsesAPI := map[string]modelsDevAPI{"responses": {BaseURL: "https://api.openai.com/v1"}}
	modelsDev["openai"] = modelsDevProvider{Models: map[string]modelsDevModel{
		"first":  mdRow("gpt-6.1-sol", withLimits(1050000, 64000), withInputLimit("900000"), withAPIs(responsesAPI)),
		"second": mdRow("gpt-6.1-sol", withLimits(1000000, 96000), withInputLimit("880000"), withAPIs(responsesAPI)),
	}}
	openCodeAPI := map[string]modelsDevAPI{"chat-completions": {BaseURL: "https://opencode.ai/inference/go/openai/v1"}}
	modelsDev["opencode-go"] = catalogWith("opencode-go",
		mdRow("gpt-5.6-luna", withLimits(256000, 64000), withAPIs(openCodeAPI)),
		mdRow("gpt-6-luna", withStatus("deprecated"), withAPIs(map[string]modelsDevAPI{
			"responses": {BaseURL: "https://opencode.ai/inference/go/openai/v1"},
		})),
	)["opencode-go"]
	openRouter := openRouterListing{Data: []openRouterModel{orRow("example/model", true)}}

	modelsDevBody, err := json.Marshal(modelsDev)
	if err != nil {
		t.Fatalf("marshal models.dev fixture: %v", err)
	}
	openRouterBody, err := json.Marshal(openRouter)
	if err != nil {
		t.Fatalf("marshal OpenRouter fixture: %v", err)
	}
	fetchedAt := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	return bakeDeps{
		fetch: func(context.Context) (fetchedInputs, error) {
			return fetchedInputs{
				modelsDevBody:       modelsDevBody,
				modelsDevFetchedAt:  fetchedAt,
				openRouterBody:      openRouterBody,
				openRouterFetchedAt: fetchedAt,
			}, nil
		},
		now: func() time.Time { return fetchedAt.Add(time.Minute) },
	}
}

func TestBakeLimitOverrides(t *testing.T) {
	var warnings bytes.Buffer
	deps := limitOverrideBakeDeps(t)
	deps.warnings = &warnings
	out := filepath.Join(t.TempDir(), "candidate")
	if err := bake(t.Context(), out, deps); err != nil {
		t.Fatalf("bake failed: %v", err)
	}

	catalogBytes, err := os.ReadFile(filepath.Join(out, "catalog.json"))
	if err != nil {
		t.Fatalf("read catalog: %v", err)
	}
	var rows map[string][]*catalogModel
	if err := json.Unmarshal(catalogBytes, &rows); err != nil {
		t.Fatalf("decode catalog: %v", err)
	}
	var openAIModel *catalogModel
	openAICount := 0
	for _, model := range rows["openai"] {
		if model.ID == "gpt-6.1-sol" {
			openAIModel = model
			openAICount++
		}
	}
	if openAICount != 1 || openAIModel == nil || openAIModel.ContextWindow != 1000000 || openAIModel.MaxTokens != 128000 {
		t.Fatalf("openai/gpt-6.1-sol rows=%d model=%+v, want one row at 1000000/128000", openAICount, openAIModel)
	}
	luna := rowByID(rows["opencode-go"], "gpt-5.6-luna")
	if luna == nil || luna.ContextWindow != 922000 || luna.MaxTokens != 128000 {
		t.Fatalf("opencode-go/gpt-5.6-luna = %+v, want reviewed override 922000/128000", luna)
	}
	if rowByID(rows["opencode-go"], "gpt-6-luna") != nil {
		t.Fatal("deprecated opencode-go/gpt-6-luna was admitted")
	}

	sourceBytes, err := os.ReadFile(filepath.Join(out, "catalog-source.json"))
	if err != nil {
		t.Fatalf("read catalog provenance: %v", err)
	}
	var provenance catalogProvenance
	if err := json.Unmarshal(sourceBytes, &provenance); err != nil {
		t.Fatalf("decode catalog provenance: %v", err)
	}
	if provenance.CatalogSHA256 != sha256Hex(catalogBytes) {
		t.Fatalf("catalog digest = %s, want %s", provenance.CatalogSHA256, sha256Hex(catalogBytes))
	}

	present := map[string]bool{"openai/gpt-6.1-sol": true, "opencode-go/gpt-5.6-luna": true}
	var expectedKeys []string
	for providerID, models := range reviewedLimitOverrides {
		for modelID := range models {
			key := providerID + "/" + modelID
			if !present[key] {
				expectedKeys = append(expectedKeys, key)
			}
		}
	}
	sort.Strings(expectedKeys)
	warningLines := strings.Split(strings.TrimSuffix(warnings.String(), "\n"), "\n")
	if len(warningLines) != len(expectedKeys) {
		t.Fatalf("warning lines=%d, expected %d missing-target warnings: %q", len(warningLines), len(expectedKeys), warnings.String())
	}
	for index, key := range expectedKeys {
		want := "catalog-bake: warning: limit override skipped for " + key + ": model not in candidate catalog"
		if warningLines[index] != want {
			t.Errorf("warning[%d] = %q, want %q", index, warningLines[index], want)
		}
	}
}

func TestBakePublishesWithClosedStderr(t *testing.T) {
	const childOutputEnv = "PSI_TEST_CATALOG_BAKE_CLOSED_STDERR_OUTPUT"
	if out := os.Getenv(childOutputEnv); out != "" {
		if err := bakeCLI(t.Context(), out, limitOverrideBakeDeps(t)); err != nil {
			t.Fatalf("offline CLI bake: %v", err)
		}
		return
	}

	// Use a fresh process so stderr is file descriptor 2 and Go's default
	// SIGPIPE handling applies. Close the read end before starting the child.
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "candidate")
	cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestBakePublishesWithClosedStderr$")
	cmd.Env = append(os.Environ(), childOutputEnv+"="+out)
	cmd.Stderr = writer
	var testOutput bytes.Buffer
	cmd.Stdout = &testOutput
	if err := cmd.Run(); err != nil {
		t.Fatalf("offline CLI bake with closed stderr: %v\n%s", err, testOutput.Bytes())
	}
	for _, name := range []string{"catalog.json", "catalog-source.json"} {
		if _, err := os.Stat(filepath.Join(out, name)); err != nil {
			t.Errorf("artifact was not published: %v", err)
		}
	}
}

func TestLimitOverrideAfterFinalizer(t *testing.T) {
	definition := openAIProvider()
	definition.finalizeAll = func(models []*catalogModel) {
		for _, model := range models {
			if model.ID == "gpt-6.1-sol" {
				model.ContextWindow = 0
				model.MaxTokens = 0
			}
		}
	}
	var warnings bytes.Buffer
	rows, err := buildCatalog(catalogWith("openai", mdRow("gpt-6.1-sol", withAPIs(map[string]modelsDevAPI{
		"responses": {BaseURL: "https://api.openai.com/v1"},
	}))), openRouterListing{}, []*providerDef{definition}, false, &warnings)
	if err != nil {
		t.Fatalf("partial build failed: %v", err)
	}
	model := rowByID(rows["openai"], "gpt-6.1-sol")
	if model == nil || model.ContextWindow != 1000000 || model.MaxTokens != 128000 {
		t.Fatalf("finalized openai/gpt-6.1-sol = %+v, want 1000000/128000", model)
	}
	if warnings.Len() != 0 {
		t.Fatalf("partial build emitted missing-target warnings: %q", warnings.String())
	}
}

func TestCatalogLimitOverridesMatchBundle(t *testing.T) {
	data, err := os.ReadFile("../../internal/config/data/catalog.json")
	if err != nil {
		t.Fatalf("read bundled catalog: %v", err)
	}
	var bundle map[string][]*catalogModel
	if err := json.Unmarshal(data, &bundle); err != nil {
		t.Fatalf("decode bundled catalog: %v", err)
	}
	compared, tableSize := 0, 0
	for providerID, overrides := range reviewedLimitOverrides {
		tableSize += len(overrides)
		for modelID, want := range overrides {
			model := rowByID(bundle[providerID], modelID)
			if model == nil {
				continue
			}
			compared++
			// A rule raises the reviewed entry; it never lowers it.
			wantWindow := want.contextWindow
			for _, rule := range reviewedLimitRules {
				if rule.matches(providerID, modelID) && rule.contextWindow > wantWindow {
					wantWindow = rule.contextWindow
				}
			}
			if model.ContextWindow != wantWindow || model.MaxTokens != want.maxTokens {
				t.Errorf("bundled %s/%s limits = %d/%d, want %d/%d", providerID, modelID, model.ContextWindow, model.MaxTokens, wantWindow, want.maxTokens)
			}
		}
	}
	// A rule also covers rows no explicit entry names, so the bundled catalog
	// must satisfy it everywhere it matches.
	for providerID, models := range bundle {
		for _, model := range models {
			for _, rule := range reviewedLimitRules {
				if rule.matches(providerID, model.ID) && model.ContextWindow < rule.contextWindow {
					t.Errorf("bundled %s/%s window = %d, want at least the reviewed %d", providerID, model.ID, model.ContextWindow, rule.contextWindow)
				}
			}
		}
	}
	t.Logf("reviewed limit overrides compared: %d of %d", compared, tableSize)
}

func TestOpenRouterRejectsNegativeLimits(t *testing.T) {
	for field, corrupt := range map[string]func(*openRouterModel){
		"context_length":                     func(m *openRouterModel) { m.ContextLength = -1 },
		"top_provider.context_length":        func(m *openRouterModel) { m.TopProvider.ContextLength = -1 },
		"top_provider.max_completion_tokens": func(m *openRouterModel) { m.TopProvider.MaxCompletionTokens = -1 },
	} {
		t.Run(field, func(t *testing.T) {
			listing := openRouterListing{Data: []openRouterModel{orRow("moonshotai/kimi-k2.5", true, corrupt)}}
			_, err := buildCatalog(nil, listing, []*providerDef{openRouterProvider()}, false, nil)
			if err == nil || !strings.Contains(err.Error(), field) || !strings.Contains(err.Error(), "moonshotai/kimi-k2.5") {
				t.Fatalf("negative OpenRouter limit error = %v", err)
			}
		})
	}
}

func TestDecodeRejectsWrongShapeAndTrailingData(t *testing.T) {
	inputs := fetchedInputs{
		modelsDevBody:       []byte(`{"groq":{"models":{"m":{"id":"m","type":"chat","limit":{"context":"big"}}}}}`),
		modelsDevFetchedAt:  time.Unix(1_700_000_000, 0),
		openRouterBody:      []byte(`{"data":[]}`),
		openRouterFetchedAt: time.Unix(1_700_000_000, 0),
	}
	if _, _, err := assembleArtifacts(inputs, []*providerDef{groqProvider()}, false, func() time.Time { return time.Unix(1_700_000_100, 0) }, nil); err == nil {
		t.Fatal("wrong limit type was accepted")
	}
	inputs.modelsDevBody = []byte(`{"groq":{"models":{}}} {}`)
	if _, _, err := assembleArtifacts(inputs, []*providerDef{groqProvider()}, false, func() time.Time { return time.Unix(1_700_000_100, 0) }, nil); err == nil {
		t.Fatal("trailing JSON was accepted")
	}
}

func TestOfflineReplayIsByteIdentical(t *testing.T) {
	modelsDevBody, err := json.Marshal(catalogWith("groq",
		mdRow("openai/gpt-oss-20b", withReasoning("low", "medium", "high"), withLimits(131072, 65536)),
	))
	if err != nil {
		t.Fatal(err)
	}
	openRouterBody := []byte(`{"data":[]}`)
	fetchedAt := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	inputs := fetchedInputs{
		modelsDevBody:       modelsDevBody,
		modelsDevFetchedAt:  fetchedAt,
		openRouterBody:      openRouterBody,
		openRouterFetchedAt: fetchedAt,
	}
	generatedAt := fetchedAt.Add(time.Minute)
	fixedNow := func() time.Time { return generatedAt }
	firstCatalog, firstSource, err := assembleArtifacts(inputs, []*providerDef{groqProvider()}, false, fixedNow, nil)
	if err != nil {
		t.Fatal(err)
	}
	secondCatalog, secondSource, err := assembleArtifacts(inputs, []*providerDef{groqProvider()}, false, fixedNow, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(firstCatalog, secondCatalog) || !bytes.Equal(firstSource, secondSource) {
		t.Fatal("identical inputs and provenance produced different bytes")
	}
	var provenance catalogProvenance
	if err := json.Unmarshal(firstSource, &provenance); err != nil {
		t.Fatal(err)
	}
	if provenance.CatalogSHA256 != sha256Hex(firstCatalog) {
		t.Fatal("catalog digest does not match the catalog bytes")
	}
	if provenance.Inputs[modelsDevInputName].SHA256 != sha256Hex(modelsDevBody) {
		t.Fatal("models.dev digest does not match the input bytes")
	}
	if provenance.GeneratedAt != generatedAt.Format(time.RFC3339Nano) {
		t.Fatalf("generatedAt = %s", provenance.GeneratedAt)
	}
	backward := fetchedAt.Add(-time.Minute)
	if _, _, err := assembleArtifacts(inputs, []*providerDef{groqProvider()}, false, func() time.Time { return backward }, nil); err == nil {
		t.Fatal("generatedAt earlier than fetchedAt was accepted")
	}
}

func TestDestinationRefusalKeepsSentinel(t *testing.T) {
	parent := t.TempDir()
	out := filepath.Join(parent, "existing")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(out, "sentinel.txt")
	if err := os.WriteFile(sentinel, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	fetched := false
	err := bake(context.Background(), out, bakeDeps{
		fetch: func(context.Context) (fetchedInputs, error) {
			fetched = true
			return fetchedInputs{}, errors.New("fetch must not run")
		},
	})
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("error = %v, want existing destination refusal", err)
	}
	if fetched {
		t.Fatal("fetch ran before the destination check")
	}
	data, err := os.ReadFile(sentinel)
	if err != nil || string(data) != "keep" {
		t.Fatalf("sentinel changed: %q %v", data, err)
	}
}

func TestPublishFailureLeavesNoOutput(t *testing.T) {
	parent := t.TempDir()
	out := filepath.Join(parent, "target")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(out, "sentinel.txt")
	if err := os.WriteFile(sentinel, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := publish(context.Background(), out, map[string][]byte{
		"catalog.json":        []byte("catalog"),
		"catalog-source.json": []byte("source"),
	})
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("error = %v, want existing destination refusal", err)
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "target" {
		t.Fatalf("parent entries = %v, want only the sentinel target", entries)
	}
	if data, err := os.ReadFile(sentinel); err != nil || string(data) != "keep" {
		t.Fatalf("sentinel changed: %q %v", data, err)
	}
}

func TestBakeSecondFetchFailurePublishesNothing(t *testing.T) {
	out := filepath.Join(t.TempDir(), "not-created")
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if strings.Contains(request.URL.Path, "api.json") {
			return response(http.StatusOK, `{"anthropic":{"models":{}}}`, nil), nil
		}
		return response(http.StatusServiceUnavailable, "", nil), nil
	})}
	var waits []time.Duration
	err := bake(context.Background(), out, bakeDeps{
		fetch: func(ctx context.Context) (fetchedInputs, error) {
			results, err := fetchTargets(ctx, testFetchConfig(client, &waits), []fetchTarget{
				{name: modelsDevInputName, url: modelsDevURL, validate: validateModelsDevJSON},
				{name: openRouterInputName, url: openRouterURL, validate: validateOpenRouterBody},
			})
			if err != nil {
				return fetchedInputs{}, err
			}
			return fetchedInputs{
				modelsDevBody:       results[modelsDevInputName].body,
				modelsDevFetchedAt:  results[modelsDevInputName].fetchedAt,
				openRouterBody:      results[openRouterInputName].body,
				openRouterFetchedAt: results[openRouterInputName].fetchedAt,
			}, nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "openrouter") || !strings.Contains(err.Error(), "HTTP 503") {
		t.Fatalf("error = %v, want source-specific second fetch failure", err)
	}
	if _, statErr := os.Stat(out); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("output directory exists after failure: %v", statErr)
	}
}
