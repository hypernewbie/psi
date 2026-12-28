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
func readSessionToolDefinition() provider.ToolDef {
	return provider.ToolDef{
		Name: readSessionToolName,
		Description: "Read a small, specific raw excerpt from earlier messages on the active branch of the current session, including compacted history. " +
			"Use list or search to find IDs. Use read for a narrow range. Use page with entryId for one tool result, user message, visible assistant reply or compaction summary. " +
			"Output is bounded. Each page starts with a JSON header and a blank line. Pass nextOffset as offset until nextOffset is null.",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"action":       map[string]any{"type": "string", "enum": []string{"list", "search", "read", "page"}},
				"query":        map[string]any{"type": "string", "description": "Literal text to search for; required for search"},
				"startEntryId": map[string]any{"type": "string", "description": "First entry ID to read; required for read"},
				"endEntryId":   map[string]any{"type": "string", "description": "Last entry ID to read; required for read"},
				"entryId":      map[string]any{"type": "string", "description": "Exact entry ID for page (required)"},
				"offset":       map[string]any{"type": "integer", "minimum": 0, "description": "Zero-based Unicode scalar offset for page (default 0)"},
				"maxTokens":    map[string]any{"type": "integer", "minimum": 500, "maximum": 8000, "description": "Maximum estimated output tokens for read or page (default 4000); list and search use separate limits"},
			},
			"required": []string{"action"},
		},
	}
}

func (r *runtime) readSessionHandler(_ context.Context, invocation tools.Invocation) tools.Result {
	action, _ := invocation.Arguments["action"].(string)
	query, _ := invocation.Arguments["query"].(string)
	startID, _ := invocation.Arguments["startEntryId"].(string)
	endID, _ := invocation.Arguments["endEntryId"].(string)
	entryID, _ := invocation.Arguments["entryId"].(string)
	maxTokens := historyTokenArgument(invocation.Arguments["maxTokens"])

	var path []*session.Entry
	var err error
	if action == session.HistoryActionPage {
		var entry *session.Entry
		entry, err = r.store.ActiveEntry(entryID)
		if entry != nil {
			path = []*session.Entry{entry}
		}
	} else {
		path, err = r.store.ActivePath()
	}
	if err != nil {
		result := session.HistoryResult{
			Error: "the active session branch is unavailable",
			Text:  "Cannot read session history: the active session branch is unavailable.",
		}
		switch action {
		case session.HistoryActionList, session.HistoryActionSearch, session.HistoryActionRead, session.HistoryActionPage:
			result.Action = action
		}
		return tools.Result{Content: []tools.Block{{Type: "text", Text: result.Text}}, Details: result, IsError: true}
	}

	var result session.HistoryResult
	switch action {
	case session.HistoryActionList:
		result = session.ListHistory(path, 0)
	case session.HistoryActionSearch:
		result = session.SearchHistory(path, query, 0)
	case session.HistoryActionRead:
		result = session.ReadHistory(path, startID, endID, maxTokens)
	case session.HistoryActionPage:
		result = session.PageHistory(path, entryID, historyPageOffset(invocation.Arguments), maxTokens)
	default:
		// Do not copy arbitrary input into either the reply or persisted details.
		const message = "Unknown action. Use list, search, read, or page."
		result = session.HistoryResult{
			Error: message,
			Text:  "Cannot read session history: " + message,
		}
	}
	return tools.Result{
		Content: []tools.Block{{Type: "text", Text: result.Text}},
		Details: result,
		IsError: !result.OK,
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
