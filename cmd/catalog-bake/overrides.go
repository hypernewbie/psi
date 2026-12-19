package main

import (
	"fmt"
	"io"
	"sort"
	"strings"
)

// Reviewed limits come from the catalog review. They define psi's safe input
// context and output budget; they do not claim independent provider enforcement
// verification.
var reviewedLimitOverrides = map[string]map[string]limitOverride{
	"openai": {
		"gpt-5.4":                  {contextWindow: 922000, maxTokens: 128000},
		"gpt-5.4-pro":              {contextWindow: 922000, maxTokens: 128000},
		"gpt-5.5":                  {contextWindow: 922000, maxTokens: 128000},
		"gpt-5.5-pro":              {contextWindow: 922000, maxTokens: 128000},
		"gpt-5.6-luna":             {contextWindow: 922000, maxTokens: 128000},
		"gpt-5.6-sol":              {contextWindow: 922000, maxTokens: 128000},
		"gpt-5.6-terra":            {contextWindow: 922000, maxTokens: 128000},
		"gpt-6-astra":              {contextWindow: 922000, maxTokens: 128000},
		"gpt-6-cyber":              {contextWindow: 922000, maxTokens: 128000},
		"gpt-6-luna":               {contextWindow: 922000, maxTokens: 128000},
		"gpt-6-sol":                {contextWindow: 922000, maxTokens: 128000},
		"gpt-6.1-sol":              {contextWindow: 922000, maxTokens: 128000},
		"gpt-6.1-terra":            {contextWindow: 922000, maxTokens: 128000},
		"gpt-6.2-astra":            {contextWindow: 922000, maxTokens: 128000},
		"gpt-6.2-sol":              {contextWindow: 922000, maxTokens: 128000},
		"gpt-6.3-astra":            {contextWindow: 922000, maxTokens: 128000},
		"gpt-daybreak-blue-latest": {contextWindow: 922000, maxTokens: 128000},
	},
	"opencode-go": {
		"gpt-5.6-luna": {contextWindow: 922000, maxTokens: 128000},
		"gpt-6-luna":   {contextWindow: 922000, maxTokens: 128000},
	},
}

type limitOverride struct {
	contextWindow int
	maxTokens     int
}

// reviewedLimitRule applies one reviewed minimum to every model whose provider
// and ID prefix match, so a family-wide decision needs no per-model entry and
// reaches the rows a later refresh adds. A rule never lowers a row: a source or
// reviewed limit above the rule stays.
type reviewedLimitRule struct {
	providers     []string
	idPrefix      string
	contextWindow int
	maxTokens     int
}

// reviewedLimitRules holds the reviewed decisions that cover whole families.
// The GPT rule keeps every openai and openai-codex GPT row at a 1,000,000-token
// window. The per-model entries above still pin the output budget for the rows
// the review covered; the rule raises the window past them.
var reviewedLimitRules = []reviewedLimitRule{
	{providers: []string{"openai", "openai-codex"}, idPrefix: "gpt-", contextWindow: 1_000_000},
}

func (r reviewedLimitRule) matches(providerID, modelID string) bool {
	if !strings.HasPrefix(modelID, r.idPrefix) {
		return false
	}
	for _, provider := range r.providers {
		if provider == providerID {
			return true
		}
	}
	return false
}

// reviewedLimit reports whether a row carries a reviewed limit, from an
// explicit per-model entry or from a rule.
func reviewedLimit(providerID, modelID string) bool {
	if _, reviewed := reviewedLimitOverrides[providerID][modelID]; reviewed {
		return true
	}
	for _, rule := range reviewedLimitRules {
		if rule.matches(providerID, modelID) {
			return true
		}
	}
	return false
}

// applyReviewedLimits writes the reviewed limits onto one row. An explicit
// per-model entry replaces both limits; a rule then raises a limit only when
// the row reports less than the reviewed minimum.
func applyReviewedLimits(providerID string, model *catalogModel) {
	if override, reviewed := reviewedLimitOverrides[providerID][model.ID]; reviewed {
		model.ContextWindow = override.contextWindow
		model.MaxTokens = override.maxTokens
	}
	for _, rule := range reviewedLimitRules {
		if !rule.matches(providerID, model.ID) {
			continue
		}
		if rule.contextWindow > model.ContextWindow {
			model.ContextWindow = rule.contextWindow
		}
		if rule.maxTokens > model.MaxTokens {
			model.MaxTokens = rule.maxTokens
		}
	}
}

// applyReviewedLimitOverrides writes the reviewed limits onto every built row.
// Missing per-model targets are warnings only for complete catalog candidates;
// a rule that matches nothing is not an error, because a snapshot may carry no
// row for that family.
func applyReviewedLimitOverrides(rows map[string][]*catalogModel, requireComplete bool, warnings io.Writer) {
	var missing []string
	for providerID, providerOverrides := range reviewedLimitOverrides {
		models := rows[providerID]
		present := make(map[string]bool, len(providerOverrides))
		for _, model := range models {
			if _, reviewed := providerOverrides[model.ID]; reviewed {
				present[model.ID] = true
			}
		}
		if requireComplete {
			for modelID := range providerOverrides {
				if !present[modelID] {
					missing = append(missing, providerID+"/"+modelID)
				}
			}
		}
	}
	for providerID, models := range rows {
		for _, model := range models {
			applyReviewedLimits(providerID, model)
		}
	}
	sort.Strings(missing)
	if warnings == nil {
		return
	}
	for _, key := range missing {
		_, _ = fmt.Fprintf(warnings, "catalog-bake: warning: limit override skipped for %s: model not in candidate catalog\n", key)
	}
}
