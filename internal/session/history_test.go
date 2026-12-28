package session

import (
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"testing"
	"unicode/utf8"
)

func newHistoryStore(t *testing.T) *Store {
	t.Helper()
	store, err := New(OpenOptions{Cwd: t.TempDir(), AgentDir: t.TempDir(), SessionDir: t.TempDir(), Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func historyUser(text string) AgentMessage {
	return AgentMessage{Role: "user", User: &UserMessage{Role: "user", Content: text}}
}

func historyAssistantText(text string) AgentMessage {
	return AgentMessage{Role: "assistant", Assistant: &AssistantMessage{
		Role: "assistant", API: "anthropic-messages", Provider: "anthropic", Model: "m", StopReason: "stop",
		Content: []ContentBlock{{Type: "text", Text: &TextContent{Type: "text", Text: text}}},
	}}
}

func historyToolCall(id, name string, args map[string]any) AgentMessage {
	return AgentMessage{Role: "assistant", Assistant: &AssistantMessage{
		Role: "assistant", API: "anthropic-messages", Provider: "anthropic", Model: "m", StopReason: "toolUse",
		Content: []ContentBlock{{Type: "toolCall", Call: &ToolCall{Type: "toolCall", ID: id, Name: name, Arguments: args}}},
	}}
}

func historyToolResult(id, name, text string) AgentMessage {
	return AgentMessage{Role: "toolResult", ToolResult: &ToolResultMessage{
		Role: "toolResult", ToolCallID: id, ToolName: name,
		Content: []UserContentBlock{{Type: "text", Text: &TextContent{Type: "text", Text: text}}},
	}}
}

func TestActiveEntryBranchIsolation(t *testing.T) {
	store := newHistoryStore(t)
	defer store.Unlock()
	const unknown = "unknown"
	check := func(ids ...string) {
		t.Helper()
		path, err := store.ActivePath()
		if err != nil {
			t.Fatal(err)
		}
		want := make(map[string]*Entry)
		for _, entry := range path {
			want[entry.ID()] = entry
		}
		for _, id := range ids {
			got, err := store.ActiveEntry(id)
			if err != nil || got != want[id] {
				t.Fatalf("leaf %q: ActiveEntry(%q) = %p, %v; want %p", store.LeafID(), id, got, err, want[id])
			}
		}
	}
	check(unknown)
	root, err := store.AppendMessage(historyUser("root"))
	if err != nil {
		t.Fatal(err)
	}
	a, err := store.AppendMessage(historyUser("A"))
	if err != nil {
		t.Fatal(err)
	}
	check(root, a, unknown)
	if err := store.Branch(root); err != nil {
		t.Fatal(err)
	}
	b, err := store.AppendMessage(historyUser("B"))
	if err != nil {
		t.Fatal(err)
	}
	check(root, a, b, unknown)
	if err := store.Branch(unknown); err == nil {
		t.Fatal("selected an unknown branch")
	}
	if store.LeafID() != b || store.activeIDs == nil {
		t.Fatal("failed selection changed the leaf or discarded warm membership")
	}
	check(root, a, b, unknown)
	for _, leaf := range []string{a, b} {
		if err := store.Branch(leaf); err != nil {
			t.Fatal(err)
		}
		check(root, a, b, unknown)
	}
}

func TestActiveEntryLifecycle(t *testing.T) {
	store := newHistoryStore(t)
	defer store.Unlock()
	hidden, err := store.AppendMessage(historyUser("hidden"))
	if err != nil {
		t.Fatal(err)
	}
	if entry, err := store.ActiveEntry(hidden); err != nil || entry == nil {
		t.Fatalf("warm lookup: %v, %v", entry, err)
	}
	kept, err := store.AppendMessage(historyUser("kept"))
	if err != nil {
		t.Fatal(err)
	}
	summary, err := store.AppendCompaction("summary", kept, 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	edit, err := store.AppendContextEdit(kept, json.RawMessage(`{"content":"replacement"}`))
	if err != nil {
		t.Fatal(err)
	}

	// Check before another lookup can hide an unnecessary rebuild.
	path, err := store.ActivePath()
	if err != nil {
		t.Fatal(err)
	}
	want := make(map[string]bool)
	for _, entry := range path {
		want[entry.ID()] = true
	}
	if !maps.Equal(store.activeIDs, want) {
		t.Fatalf("after appends: active IDs = %v, want %v", store.activeIDs, want)
	}
	for id, text := range map[string]string{hidden: "hidden", kept: "kept", summary: "summary", edit: ""} {
		entry, err := store.ActiveEntry(id)
		if err != nil || entry == nil || entry.ID() != id {
			t.Fatalf("ActiveEntry(%q) = %v, %v", id, entry, err)
		}
		if id == edit {
			continue // Context edits are branch entries, not page sources.
		}
		page := PageHistory([]*Entry{entry}, id, 0, DefaultHistoryReadTokens)
		_, payload, ok := strings.Cut(page.Text, "\n\n")
		if !page.OK || !ok || payload != text {
			t.Fatalf("raw page for %q = %q, want payload %q", id, page.Text, text)
		}
	}

	if err := store.Branch(hidden); err != nil {
		t.Fatal(err)
	}
	if entry, err := store.ActiveEntry(kept); err != nil || entry != nil {
		t.Fatalf("descendant visible from ancestor: %v, %v", entry, err)
	}
	if !maps.Equal(store.activeIDs, map[string]bool{hidden: true}) {
		t.Fatalf("ancestor branch IDs = %v, want only %q", store.activeIDs, hidden)
	}
	before := maps.Clone(store.activeIDs)
	count := store.EntryCount()
	refused := errors.New("write refused")
	store.FailWritesForTest(refused)
	if id, err := store.AppendMessage(historyUser("not saved")); id != "" || !errors.Is(err, refused) {
		t.Fatalf("failed append = %q, %v", id, err)
	}
	if store.LeafID() != hidden || store.EntryCount() != count || !maps.Equal(store.activeIDs, before) {
		t.Fatal("failed append changed the leaf, entry count or active IDs")
	}

	// Branch selection alone is not saved. Reopen at the last durable edit.
	reopened, err := OpenFile(store.File(), store.Cwd(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Unlock()
	if entry, err := reopened.ActiveEntry(edit); err != nil || entry == nil {
		t.Fatalf("reopened edit: %v, %v", entry, err)
	}
	if reopened.LeafID() != edit || !maps.Equal(reopened.activeIDs, want) {
		t.Fatalf("reopened leaf %q, active IDs %v; want %q, %v", reopened.LeafID(), reopened.activeIDs, edit, want)
	}
}

func TestActiveEntryRejectsBrokenChain(t *testing.T) {
	leaf := &Entry{Kind: "message", Base: entryBase{Type: "message", ID: "leaf", ParentID: strPtr("missing")}}
	store := &Store{entries: []*Entry{leaf}, leafID: leaf.ID()}
	store.rebuildIndex()
	// The first failed walk must not publish the leaf as a valid ancestor.
	for attempt := range 2 {
		if entry, err := store.ActiveEntry(leaf.ID()); err == nil || entry != nil {
			t.Fatalf("lookup %d: got %v, %v; want no entry and an error", attempt+1, entry, err)
		}
	}
}

func TestHistoryListNewestFirstAndSkipsStateOnlyEntries(t *testing.T) {
	store := newHistoryStore(t)
	for _, message := range []AgentMessage{
		historyUser("first request"),
		historyAssistantText("second answer"),
		historyToolCall("call-1", "read", map[string]any{"path": "a.txt"}),
		historyToolResult("call-1", "read", "file body"),
	} {
		if _, err := store.AppendMessage(message); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.AppendCustomEntry("psi.loop.state", map[string]any{"active": true}); err != nil {
		t.Fatal(err)
	}
	path, err := store.ActivePath()
	if err != nil {
		t.Fatal(err)
	}
	result := ListHistory(path, 0)
	if !result.OK || len(result.ReturnedIDs) != 4 {
		t.Fatalf("list result = %+v", result)
	}
	if !strings.Contains(result.Text, "newest first") || !strings.Contains(result.Text, "tool result (read)") {
		t.Fatalf("list text = %q", result.Text)
	}
	// Newest first: the tool result entry leads, the first user request trails.
	if result.ReturnedIDs[0] != path[3].ID() || result.ReturnedIDs[3] != path[0].ID() {
		t.Fatalf("list order = %v", result.ReturnedIDs)
	}
	if strings.Contains(result.Text, "psi.loop.state") {
		t.Fatalf("state-only entry leaked into the index: %q", result.Text)
	}
}

// A compaction hides earlier entries from the model-facing projection, but the
// raw active branch still has them: that is exactly what this tool recovers.
func TestHistorySearchFindsEntriesHiddenByCompaction(t *testing.T) {
	store := newHistoryStore(t)
	if _, err := store.AppendMessage(historyUser("earlier detail NEEDLE-42")); err != nil {
		t.Fatal(err)
	}
	kept, err := store.AppendMessage(historyUser("kept tail"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendCompaction("summary of the earlier work", kept, 100, nil); err != nil {
		t.Fatal(err)
	}
	path, err := store.ActivePath()
	if err != nil {
		t.Fatal(err)
	}
	projection := BuildProjection(path)
	if strings.Contains(flatText(projection.Flat), "NEEDLE-42") {
		t.Fatal("projection unexpectedly kept the compacted detail")
	}

	result := SearchHistory(path, "needle-42", 0)
	if !result.OK || len(result.ReturnedIDs) != 1 {
		t.Fatalf("search result = %+v", result)
	}
	if !strings.Contains(result.Text, "NEEDLE-42") || !strings.Contains(result.Text, "matches for") {
		t.Fatalf("search text = %q", result.Text)
	}
	if result := SearchHistory(path, "  ", 0); result.OK || !strings.Contains(result.Text, "non-empty query") {
		t.Fatalf("blank search = %+v", result)
	}
	if result := SearchHistory(path, "absent-needle", 0); !result.OK || !strings.Contains(result.Text, "No raw session entries match") {
		t.Fatalf("miss search = %+v", result)
	}
}

func flatText(messages []AgentMessage) string {
	var b strings.Builder
	for _, message := range messages {
		if message.CompactionSummary != nil {
			b.WriteString(message.CompactionSummary.Summary)
		}
		if message.User != nil {
			if text, ok := message.User.Content.(string); ok {
				b.WriteString(text)
			}
		}
	}
	return b.String()
}

func TestHistoryReadExpandsToolPairsAndBoundsOutput(t *testing.T) {
	store := newHistoryStore(t)
	if _, err := store.AppendMessage(historyUser("plan")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(historyToolCall("call-1", "read", map[string]any{"path": "big.txt"})); err != nil {
		t.Fatal(err)
	}
	resultID, err := store.AppendMessage(historyToolResult("call-1", "read", strings.Repeat("payload ", 20_000)))
	if err != nil {
		t.Fatal(err)
	}
	path, err := store.ActivePath()
	if err != nil {
		t.Fatal(err)
	}
	// Asking for the call alone must return its result too, bounded.
	read := ReadHistory(path, path[1].ID(), path[1].ID(), 1_000)
	if !read.OK {
		t.Fatalf("read result = %+v", read)
	}
	if len(read.ReturnedIDs) != 2 || read.ReturnedIDs[1] != resultID {
		t.Fatalf("tool pair was split: %v", read.ReturnedIDs)
	}
	if !strings.Contains(read.Text, "bytes omitted") {
		t.Fatalf("large payload was not bounded: %d bytes", len(read.Text))
	}
	if len(read.Text) > 1_000*4 {
		t.Fatalf("read text = %d bytes, want bounded by ~4000", len(read.Text))
	}
	if read.EstimatedTokens <= 0 {
		t.Fatalf("estimated tokens = %d", read.EstimatedTokens)
	}
}

func TestHistoryPageSources(t *testing.T) {
	store := newHistoryStore(t)
	defer store.Unlock()
	want := map[string]string{}
	add := func(msg AgentMessage, text string) {
		t.Helper()
		id, err := store.AppendMessage(msg)
		if err != nil {
			t.Fatal(err)
		}
		want[id] = text
	}
	image := UserContentBlock{Type: "image", Image: &ImageContent{Type: "image", Data: "aW1hZ2U=", MimeType: "image/png"}}
	signature := "signature-only"
	text := UserContentBlock{Type: "text", Text: &TextContent{Type: "text", Text: " α ", TextSignature: &signature}}
	user := historyUser("")
	add(user, "")
	user.User = &UserMessage{Role: "user", Content: []UserContentBlock{image}}
	add(user, "")
	blocks := []UserContentBlock{text, image, text}
	user.User = &UserMessage{Role: "user", Content: blocks}
	add(user, " α \n α ")
	thinking := ContentBlock{Type: "thinking", Thinking: &ThinkingContent{Type: "thinking", Thinking: "thinking-only"}}
	hidden := historyAssistantText("")
	hidden.Assistant.Content = []ContentBlock{thinking}
	add(hidden, "")
	assistant := historyToolCall("source", "read", map[string]any{"path": "argument-only"})
	visible := ContentBlock{Type: "text", Text: text.Text}
	assistant.Assistant.Content = []ContentBlock{visible, thinking, visible, assistant.Assistant.Content[0]}
	add(assistant, " α \n α ")
	result := historyToolResult("source", "read", "")
	result.ToolResult.Content = blocks
	result.ToolResult.Details = json.RawMessage(`{"extra":"detail-only"}`)
	add(result, " α \n α ")
	unsupported, err := store.AppendCustomEntry("record", map[string]any{"body": "custom-only"})
	if err != nil {
		t.Fatal(err)
	}
	checkpoint, err := store.AppendCompaction("summary-only", "", 100, &SystemMessage{Role: "system", Content: "system-only"})
	if err != nil {
		t.Fatal(err)
	}
	want[checkpoint] = "summary-only"
	reopened, err := OpenFile(store.File(), store.Cwd(), false)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []*Store{store, reopened} {
		path, err := s.ActivePath()
		if err != nil {
			t.Fatal(err)
		}
		for id, expected := range want {
			got := PageHistory(path, id, 0, 500)
			_, payload, ok := strings.Cut(got.Text, "\n\n")
			if !got.OK || !ok || got.MoreAvailable || payload != expected || got.Page.Total != utf8.RuneCountInString(expected) {
				t.Errorf("page %s: %q, want %q", id, got.Text, expected)
			}
		}
		if got := PageHistory(path, unsupported, 0, 500); got.OK || strings.Contains(got.Text, "custom-only") {
			t.Error("exposed unsupported record")
		}
	}
}

func TestHistoryPageExactFitAtCursorBoundary(t *testing.T) {
	// The actual cursor needs one digit, not the five in the total.
	const first = "界"
	next := 1
	page := HistoryPage{Total: 10000, NextOffset: &next}
	const budget = MinHistoryReadTokens * 4
	page.EntryID = strings.Repeat("x", budget-len(page.Header())-len(first))
	entry := &Entry{Kind: "message", Base: entryBase{ID: page.EntryID}, Message: &SessionMessageEntry{
		Message: historyUser(first + strings.Repeat("a", page.Total-1)),
	}}
	got := PageHistory([]*Entry{entry}, entry.ID(), 0, MinHistoryReadTokens)
	if !got.OK || got.Text != page.Header()+first {
		t.Fatalf("exact fit: got %d bytes, error %q", len(got.Text), got.Error)
	}
	entry.Base.ID += "x"
	if got := PageHistory([]*Entry{entry}, entry.ID(), 0, MinHistoryReadTokens); got.OK || got.Page != nil {
		t.Fatal("returned a page when the first character could not fit")
	}
}

func TestHistoryPageRoundTrip(t *testing.T) {
	source := strings.Repeat(" \t中e\u0301😀\r\n{\"offset\":0}\n\n", 1800)
	runes := []rune(source)
	entry := &Entry{Kind: "message", Base: entryBase{ID: "record"}, Message: &SessionMessageEntry{Message: historyToolResult("call", "read", source)}}
	entries := []*Entry{entry}
	for _, tc := range []struct{ requested, limit int }{{1, 500}, {0, 4000}, {9000, 8000}} {
		offset := 0
		for pages := 0; ; pages++ {
			if pages > len(runes) {
				t.Fatal("unbounded pagination")
			}
			result := PageHistory(entries, entry.ID(), offset, tc.requested)
			header, payload, ok := strings.Cut(result.Text, "\n\n")
			if !result.OK || !ok || !utf8.ValidString(result.Text) || len(result.Text) > tc.limit*4 || result.EstimatedTokens != (len(result.Text)+3)/4 {
				t.Fatalf("invalid page at %d, budget %d: %s", offset, tc.limit, result.Error)
			}
			if len(result.ReturnedIDs) != 1 || result.ReturnedIDs[0] != entry.ID() || result.NextEntryID != "" {
				t.Fatal("invalid entry metadata")
			}
			encoded, err := json.Marshal(result)
			var details struct {
				Page json.RawMessage `json:"page"`
			}
			if err != nil || json.Unmarshal(encoded, &details) != nil || string(details.Page) != header {
				t.Fatal("stored and visible headers differ")
			}
			end := offset + utf8.RuneCountInString(payload)
			if end <= offset || end > len(runes) || payload != string(runes[offset:end]) {
				t.Fatalf("wrong slice at %d", offset)
			}
			var fields map[string]any
			if json.Unmarshal([]byte(header), &fields) != nil || len(fields) != 4 || fields["entryId"] != entry.ID() || fields["offset"] != float64(offset) || fields["total"] != float64(len(runes)) {
				t.Fatal("wrong page coordinates")
			}
			next, present := fields["nextOffset"]
			if !present || result.MoreAvailable != (end < len(runes)) {
				t.Fatal("missing or inconsistent continuation")
			}
			if end == len(runes) {
				if next != nil {
					t.Fatal("final cursor not null")
				}
				break
			}
			if next != float64(end) {
				t.Fatalf("cursor %v, want %d", next, end)
			}
			offset = end
		}
	}
	final := PageHistory(entries, entry.ID(), len(runes), 500)
	if !final.OK || final.MoreAvailable || !strings.HasSuffix(final.Text, "\n\n") || final.Page.NextOffset != nil {
		t.Fatal("exact end must succeed without payload")
	}
	// JSON escapes each quote as two bytes. Leave just enough space for a
	// short continuation, then exceed the budget with the escaped header.
	entry.Base.ID = strings.Repeat(`"`, 960)
	if got := PageHistory(entries, entry.ID(), 0, 500); !got.OK || !got.MoreAvailable || len(got.Text) > 2000 {
		t.Fatal("escaped ID does not fit")
	}
	entry.Base.ID = strings.Repeat(`"`, 1000)
	if got := PageHistory(entries, entry.ID(), 0, 500); got.OK || got.Page != nil || len(got.Text) > 160 {
		t.Fatal("oversized header must fail safely")
	}
	entry.Base.ID = "bad-text"
	entry.Message.Message = historyToolResult("call", "read", "bad\xff")
	if PageHistory(entries, entry.ID(), 0, 500).OK {
		t.Fatal("invalid UTF-8 accepted")
	}
}

func TestHistoryReadRejectsBadRanges(t *testing.T) {
	store := newHistoryStore(t)
	if _, err := store.AppendMessage(historyUser("one")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(historyUser("two")); err != nil {
		t.Fatal(err)
	}
	path, err := store.ActivePath()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name       string
		start, end string
		want       string
	}{
		{"missing bound", "", path[0].ID(), "requires both"},
		{"unknown id", "nope", path[0].ID(), "not on the active raw session branch"},
		{"reversed", path[1].ID(), path[0].ID(), "must come before"},
	}
	for _, tc := range cases {
		result := ReadHistory(path, tc.start, tc.end, 0)
		if result.OK || !strings.Contains(result.Text, tc.want) {
			t.Fatalf("%s read = %+v", tc.name, result)
		}
		if !strings.HasPrefix(result.Text, "Cannot read session history: ") {
			t.Fatalf("%s read text = %q", tc.name, result.Text)
		}
	}
}
