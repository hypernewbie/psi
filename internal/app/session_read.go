package app

import (
	"context"
	"encoding/json"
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
				"action":       map[string]any{"type": "string", "enum": []string{"list", "search", "read", "page"}},
				"query":        map[string]any{"type": "string", "description": requestText(language, "read-session.query")},
				"startEntryId": map[string]any{"type": "string", "description": requestText(language, "read-session.start")},
				"endEntryId":   map[string]any{"type": "string", "description": requestText(language, "read-session.end")},
				"entryId":      map[string]any{"type": "string", "description": requestText(language, "read-session.entry")},
				"offset":       map[string]any{"type": "integer", "minimum": 0, "description": requestText(language, "read-session.offset")},
				"maxTokens":    map[string]any{"type": "integer", "minimum": 500, "maximum": 8000, "description": requestText(language, "read-session.limit")},
			},
			"required": []string{"action"},
		},
	}
}

func (r *runtime) readSessionHandler(_ context.Context, invocation tools.Invocation) tools.Result {
	result := r.readSession(invocation.Arguments, invocation.Language)
	return tools.Result{
		Content: []tools.Block{{Type: "text", Text: result.Text}},
		Details: result,
		IsError: !result.OK,
	}
}

func (r *runtime) readSession(args map[string]any, language string) session.HistoryResult {
	action, _ := args["action"].(string)
	if action == session.HistoryActionPage {
		id, _ := args["entryId"].(string)
		return r.store.PageHistory(id, historyPageOffset(args), historyTokenArgument(args["maxTokens"]), language)
	}

	path, err := r.store.ActivePath()
	if err != nil {
		return session.HistoryBranchUnavailable(action, language)
	}
	switch action {
	case session.HistoryActionList:
		return session.ListHistory(path, 0, language)
	case session.HistoryActionSearch:
		query, _ := args["query"].(string)
		return session.SearchHistory(path, query, 0, language)
	case session.HistoryActionRead:
		startID, _ := args["startEntryId"].(string)
		endID, _ := args["endEntryId"].(string)
		return session.ReadHistory(path, startID, endID, historyTokenArgument(args["maxTokens"]), language)
	default:
		// Do not copy arbitrary input into either the reply or persisted details.
		result := session.HistoryFailure(language, "", requestText(language, "read-session.unknown-action"))
		result.ReturnedIDs = nil
		return result
	}
}

// Only an omitted offset starts at zero. Pass invalid values as a negative
// offset so PageHistory reports the same error as for an out-of-range index.
func historyPageOffset(args map[string]any) int {
	raw, ok := args["offset"]
	if !ok {
		return 0
	}
	// Keep offsets exact in clients that use IEEE 754 doubles for JSON numbers.
	const maxSafeInteger = 1<<53 - 1
	var n int64
	switch v := raw.(type) {
	case json.Number:
		var err error
		n, err = v.Int64()
		if err != nil {
			return -1
		}
	case int:
		n = int64(v)
	case int64:
		n = v
	case float64:
		if v < 0 || v > maxSafeInteger || v != math.Trunc(v) {
			return -1
		}
		n = int64(v)
	default:
		return -1
	}
	if n < 0 || n > maxSafeInteger || n > math.MaxInt {
		return -1
	}
	return int(n)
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
