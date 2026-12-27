package app

import (
	"context"
	"encoding/json"
	"fmt"
	"math"

	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/tools"
)

const readSessionToolName = "read_session"

// readSessionToolDefinition advertises a bounded read of the raw active-branch
// history. The compaction-aware projection hides entries that a summary
// replaced, so this tool exists to recover one specific missing fact.
func readSessionToolDefinition(language string) provider.ToolDef {
	return provider.ToolDef{
		Name:        readSessionToolName,
		Description: requestText(language, "read-session"),
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"action":       map[string]any{"type": "string", "enum": []string{"list", "search", "read"}},
				"query":        map[string]any{"type": "string", "description": requestText(language, "read-session.query")},
				"startEntryId": map[string]any{"type": "string", "description": requestText(language, "read-session.start")},
				"endEntryId":   map[string]any{"type": "string", "description": requestText(language, "read-session.end")},
				"maxTokens":    map[string]any{"type": "integer", "minimum": 500, "maximum": 8000, "description": requestText(language, "read-session.limit")},
			},
			"required": []string{"action"},
		},
	}
}

func (r *runtime) readSessionHandler(_ context.Context, invocation tools.Invocation) tools.Result {
	language := invocation.Language
	action, _ := invocation.Arguments["action"].(string)
	query, _ := invocation.Arguments["query"].(string)
	startID, _ := invocation.Arguments["startEntryId"].(string)
	endID, _ := invocation.Arguments["endEntryId"].(string)
	maxTokens := historyTokenArgument(invocation.Arguments["maxTokens"])

	path, err := r.store.ActivePath()
	if err != nil {
		result := session.HistoryResult{
			Action: action,
			Error:  requestText(language, "read-session.unavailable"),
			Text:   requestText(language, "read-session.unavailable-notice"),
		}
		return tools.Result{Content: []tools.Block{{Type: "text", Text: result.Text}}, Details: result, IsError: true}
	}

	var result session.HistoryResult
	switch action {
	case session.HistoryActionList:
		result = session.ListHistory(path, 0, language)
	case session.HistoryActionSearch:
		result = session.SearchHistory(path, query, 0, language)
	case session.HistoryActionRead:
		result = session.ReadHistory(path, startID, endID, maxTokens, language)
	default:
		message := fmt.Sprintf(requestText(language, "read-session.unknown-action"), action)
		result = session.HistoryFailure(language, action, message)
		result.ReturnedIDs = nil
	}
	return tools.Result{
		Content: []tools.Block{{Type: "text", Text: result.Text}},
		Details: result,
		IsError: !result.OK,
	}
}

// historyTokenArgument clamps before converting to int, including on 32-bit
// hosts. Tool arguments normally arrive as json.Number via UseNumber.
func historyTokenArgument(value any) int {
	var n float64
	switch v := value.(type) {
	case json.Number:
		var err error
		n, err = v.Float64()
		if err != nil && !math.IsInf(n, 0) {
			return session.DefaultHistoryReadTokens
		}
	case float64:
		n = v
	case int:
		n = float64(v)
	case int64:
		n = float64(v)
	default:
		return session.DefaultHistoryReadTokens
	}
	if math.IsNaN(n) {
		return session.DefaultHistoryReadTokens
	}
	if n < session.MinHistoryReadTokens {
		return session.MinHistoryReadTokens
	}
	if n > session.MaxHistoryReadTokens {
		return session.MaxHistoryReadTokens
	}
	return int(n)
}
