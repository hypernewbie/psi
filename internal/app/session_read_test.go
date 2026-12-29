package app

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/hypernewbie/psi/internal/agent"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/tools"
)

func seedHistoryPair(t *testing.T, store *session.Store, body string) (string, string) {
	t.Helper()
	return seedHistoryPairWithID(t, store, "original", body)
}

func seedHistoryPairWithID(t *testing.T, store *session.Store, callID, body string) (string, string) {
	t.Helper()
	call, err := store.AppendMessage(session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
		Role: "assistant", API: "anthropic-messages", Provider: "anthropic", Model: "m", StopReason: "toolUse",
		Content: []session.ContentBlock{
			{Type: "text", Text: &session.TextContent{Type: "text", Text: "visible 🐈"}},
			{Type: "toolCall", Call: &session.ToolCall{Type: "toolCall", ID: callID, Name: "read", Arguments: map[string]any{"path": "unused"}}},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	result, err := store.AppendMessage(session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
		Role: "toolResult", ToolCallID: callID, ToolName: "read", Content: []session.UserContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: body}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return call, result
}

// The tool reads the raw active branch, so a detail that a compaction summary
// replaced is still recoverable through search and read.
func TestReadSessionToolReadsRawBranchThroughCompaction(t *testing.T) {
	r := testRuntime(t)
	if _, err := r.store.AppendMessage(agentMessageUser("first detail NEEDLE-7")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.AppendMessage(agentMessageUser("answer")); err != nil {
		t.Fatal(err)
	}
	kept, err := r.store.AppendMessage(agentMessageUser("kept"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.AppendCompaction("summary", kept, 10, nil); err != nil {
		t.Fatal(err)
	}

	search := r.readSessionHandler(context.Background(), tools.Invocation{Name: readSessionToolName, Arguments: map[string]any{
		"action": "search", "query": "NEEDLE-7",
	}})
	if search.IsError || len(search.Content) != 1 {
		t.Fatalf("search result = %+v", search)
	}
	details, ok := search.Details.(session.HistoryResult)
	if !ok || len(details.ReturnedIDs) != 1 {
		t.Fatalf("search details = %#v", search.Details)
	}
	if !strings.Contains(search.Content[0].Text, "NEEDLE-7") {
		t.Fatalf("search text = %q", search.Content[0].Text)
	}

	id := details.ReturnedIDs[0]
	read := r.readSessionHandler(context.Background(), tools.Invocation{Name: readSessionToolName, Arguments: map[string]any{
		"action": "read", "startEntryId": id, "endEntryId": id, "maxTokens": float64(500),
	}})
	if read.IsError || !strings.Contains(read.Content[0].Text, "Session history excerpt") {
		t.Fatalf("read result = %+v", read)
	}

	localized := r.readSessionHandler(context.Background(), tools.Invocation{Name: readSessionToolName, Language: "zh", Arguments: map[string]any{
		"action": "read", "startEntryId": id, "endEntryId": id, "maxTokens": float64(500),
	}})
	localizedDetails, ok := localized.Details.(session.HistoryResult)
	if localized.IsError || !ok || len(localizedDetails.ReturnedIDs) != 1 || localizedDetails.ReturnedIDs[0] != id ||
		!strings.HasPrefix(localized.Content[0].Text, "会话历史摘录\n") || !strings.Contains(localized.Content[0].Text, "first detail NEEDLE-7") {
		t.Fatalf("localized read altered the entry or omitted localized prose: %+v", localized)
	}

	list := r.readSessionHandler(context.Background(), tools.Invocation{Name: readSessionToolName, Arguments: map[string]any{"action": "list"}})
	if list.IsError || !strings.Contains(list.Content[0].Text, "Session history index") {
		t.Fatalf("list result = %+v", list)
	}
}

func TestReadSessionUnknownActionIsBounded(t *testing.T) {
	r := testRuntime(t)
	invoke := func(action string) tools.Result {
		return r.readSessionHandler(t.Context(), tools.Invocation{Name: readSessionToolName, Arguments: map[string]any{"action": action}})
	}
	result := invoke("delete")
	if !result.IsError || len(result.Content) != 1 || !strings.Contains(result.Content[0].Text, "Unknown action") {
		t.Fatal("missing unknown action diagnostic")
	}
	if !reflect.DeepEqual(result, invoke(strings.Repeat("invalid\n", 4096))) {
		t.Fatal("invalid action changed the diagnostic or persisted details")
	}
}

func TestReadSessionAvailableInRPCWithoutCompactionOrSelectedTools(t *testing.T) {
	s, _, _ := newRPCTestRunner(t, &provider.Fake{}, nil)
	s.r.settings.DefaultTools = nil
	cfg := s.runConfig()
	_, _, definitions := cfg.DynamicConfig()
	if len(definitions) != 1 || definitions[0].Name != readSessionToolName {
		t.Fatalf("RPC tools = %+v", definitions)
	}
	if cfg.InternalTools[readSessionToolName] == nil {
		t.Fatal("RPC history handler missing")
	}
	schema := definitions[0].Schema
	properties, _ := schema["properties"].(map[string]any)
	action, _ := properties["action"].(map[string]any)
	enum, _ := action["enum"].([]string)
	for _, name := range []string{"list", "search", "read", "page"} {
		if !slices.Contains(enum, name) {
			t.Errorf("RPC schema omits action %q", name)
		}
	}
	entry, _ := properties["entryId"].(map[string]any)
	offset, _ := properties["offset"].(map[string]any)
	if entry["type"] != "string" || offset["type"] != "integer" || offset["minimum"] != 0 {
		t.Errorf("invalid RPC paging arguments: entryId=%v offset=%v", entry, offset)
	}
}

// Agent tool arguments arrive as json.Number (decoder.UseNumber), so the
// token bound must accept that type instead of silently falling back to the
// default.
func TestReadSessionToolBoundsWithJSONNumberTokens(t *testing.T) {
	r := testRuntime(t)
	if _, err := r.store.AppendMessage(agentMessageUser(strings.Repeat("bulk ", 8_000))); err != nil {
		t.Fatal(err)
	}
	kept, err := r.store.AppendMessage(agentMessageUser("kept"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.AppendCompaction("summary", kept, 10, nil); err != nil {
		t.Fatal(err)
	}
	path, err := r.store.ActivePath()
	if err != nil {
		t.Fatal(err)
	}
	result := r.readSessionHandler(context.Background(), tools.Invocation{Name: readSessionToolName, Arguments: map[string]any{
		"action": "read", "startEntryId": path[0].ID(), "endEntryId": path[0].ID(), "maxTokens": json.Number("500"),
	}})
	if result.IsError {
		t.Fatalf("read failed: %+v", result.Content)
	}
	details, _ := result.Details.(session.HistoryResult)
	if details.EstimatedTokens > 500 {
		t.Fatalf("estimated tokens = %d, want at most 500", details.EstimatedTokens)
	}
	if !strings.Contains(result.Content[0].Text, "bytes omitted") {
		t.Fatal("large entry was not bounded")
	}
}

func TestHistoryTokenArgumentClampsBeforeConversion(t *testing.T) {
	for _, tc := range []struct {
		value any
		want  int
	}{
		{nil, 4000},
		{json.Number("500"), 500},
		{json.Number("0"), 500},
		{json.Number("-1"), 500},
		{json.Number("1e999"), 8000},
		{json.Number("-1e999"), 500},
		{json.Number("bogus"), 4000},
	} {
		if got := historyTokenArgument(tc.value); got != tc.want {
			t.Errorf("historyTokenArgument(%v) = %d, want %d", tc.value, got, tc.want)
		}
	}
}

func TestCheckpointEvictionCloneRecall(t *testing.T) {
	r := testRuntime(t)
	root, err := r.store.AppendMessage(agentMessageUser("common ancestor"))
	if err != nil {
		t.Fatal(err)
	}
	sibling, err := r.store.AppendMessage(agentMessageUser("sibling only"))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.store.Branch(root); err != nil {
		t.Fatal(err)
	}
	const fact = "CLONE_SOURCE_FACT"
	source := strings.Repeat("data ", 100) + fact
	id := seedCheckpointEviction(t, r.store, source)
	cfg := r.cfg
	cfg.EvictToolResults, cfg.SessionPagingAvailable = true, true
	cfg.KeepRecentTokens = 2000
	cfg.InternalTools = map[string]agent.InternalToolHandler{"read_session": r.readSessionHandler}
	fake := &provider.Fake{Responses: []*provider.Response{{Text: "summary", StopReason: "stop"}}}
	if err := agent.New(r.store, r.reg, fake, nil).Compact(t.Context(), cfg, ""); err != nil {
		t.Fatal(err)
	}
	oldFile := r.store.File()
	if err := r.cloneSession(func(string) {}); err != nil {
		t.Fatal(err)
	}
	if r.store.File() == oldFile {
		t.Fatal("clone did not open a new file")
	}
	proj, err := r.store.Projection()
	if err != nil {
		t.Fatal(err)
	}
	if proj.EditOutcome(id) != session.ContextEditReplaced {
		t.Fatal("clone lost active replacement")
	}
	for _, target := range []string{id, sibling} {
		page := r.readSessionHandler(t.Context(), tools.Invocation{Arguments: map[string]any{"action": "page", "entryId": target, "maxTokens": 500}})
		_, payload, _ := strings.Cut(page.Content[0].Text, "\n\n")
		if target == id && (page.IsError || payload != source) || target == sibling && !page.IsError {
			t.Fatal("clone lost source or exposed sibling history")
		}
	}
	found := r.readSessionHandler(t.Context(), tools.Invocation{Arguments: map[string]any{"action": "search", "query": fact}})
	ids := found.Details.(session.HistoryResult).ReturnedIDs
	if found.IsError || !slices.Equal(ids, []string{id}) {
		t.Fatalf("search matched %v instead of the source", ids)
	}
}

func TestReadSessionPageIsolation(t *testing.T) {
	r := testRuntime(t)
	root, err := r.store.AppendMessage(agentMessageUser("root"))
	if err != nil {
		t.Fatal(err)
	}
	_, id := seedHistoryPair(t, r.store, "original body")
	if _, err := r.store.AppendContextEdit(id, []byte(`{"content":[{"type":"text","text":"replacement"}]}`)); err != nil {
		t.Fatal(err)
	}
	projection, err := r.store.Projection()
	if err != nil {
		t.Fatal(err)
	}
	last := projection.Flat[len(projection.Flat)-1].ToolResult
	if last == nil || len(last.Content) != 1 || last.Content[0].Text.Text != "replacement" {
		t.Fatal("fixture did not replace the projected body")
	}
	read := func(args map[string]any) session.HistoryResult {
		t.Helper()
		leaf, count := r.store.LeafID(), r.store.EntryCount()
		args["action"] = "page"
		result := r.readSessionHandler(t.Context(), tools.Invocation{Arguments: args})
		if r.store.LeafID() != leaf || r.store.EntryCount() != count {
			t.Fatal("read changed branch")
		}
		details := result.Details.(session.HistoryResult)
		if result.IsError == details.OK || len(result.Content) != 1 || result.Content[0].Text != details.Text {
			t.Fatal("inconsistent tool result")
		}
		return details
	}
	for _, v := range []any{int(1), int64(1), float64(1), json.Number("1")} {
		if got := read(map[string]any{"entryId": id, "offset": v}); !got.OK || !strings.HasSuffix(got.Text, "\n\nriginal body") {
			t.Fatalf("expected raw body at %T offset", v)
		}
	}
	localized := r.readSessionHandler(t.Context(), tools.Invocation{Language: "zh", Arguments: map[string]any{"action": "page", "entryId": id, "offset": -1}})
	if details := localized.Details.(session.HistoryResult); !localized.IsError || details.Page != nil || localized.Content[0].Text != "无法读取会话历史：页偏移量无效。" {
		t.Fatal("invalid page offset did not return a localized failure")
	}
	reject := func(args map[string]any) string {
		t.Helper()
		got := read(args)
		if got.OK || got.Page != nil || got.MoreAvailable || len(got.ReturnedIDs) != 0 || len(got.Text) > 160 || strings.Contains(got.Text, "body") || strings.Contains(got.Text, id) || strings.Contains(got.Text, "PRIVATE") {
			t.Fatalf("unsafe failure: %.160s", got.Text)
		}
		return got.Text
	}
	for _, v := range []any{nil, "1", "PRIVATE", -1, 1.5, math.Inf(1), math.NaN(), json.Number("1.00000000000000001"), json.Number("18446744073709551616"), int64(1 << 53), len("original body") + 1} {
		reject(map[string]any{"entryId": id, "offset": v})
	}
	reject(map[string]any{})
	reject(map[string]any{"entryId": " "})
	reject(map[string]any{"entryId": " " + id})
	missing := reject(map[string]any{"entryId": "PRIVATE"})
	if err := r.store.Branch(root); err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.AppendMessage(agentMessageUser("sibling")); err != nil {
		t.Fatal(err)
	}
	if reject(map[string]any{"entryId": id}) != missing {
		t.Fatal("sibling disclosed")
	}
}
