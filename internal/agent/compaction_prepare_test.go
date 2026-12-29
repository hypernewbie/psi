package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/hypernewbie/psi/internal/event"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/session"
	"github.com/hypernewbie/psi/internal/tools"
)

func appendAssistantText(t *testing.T, store *session.Store, text string) string {
	t.Helper()
	id, err := store.AppendMessage(session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
		Role: "assistant", Content: []session.ContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: text}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func prepareFromStore(t *testing.T, store *session.Store, keep int) CompactionPreparation {
	t.Helper()
	path, err := store.ActivePath()
	if err != nil {
		t.Fatal(err)
	}
	projection, err := store.Projection()
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := PrepareCompaction(path, projection, keep)
	if err != nil {
		t.Fatal(err)
	}
	return prepared
}

func evictionConfig() Config {
	return Config{Model: modelMeta(), KeepRecentTokens: 3500, EvictToolResults: true, SessionPagingAvailable: true,
		InternalTools: map[string]InternalToolHandler{"read_session": func(context.Context, tools.Invocation) tools.Result {
			return tools.Result{IsError: true}
		}},
	}
}

func seedEvictionHistory(t *testing.T, store *session.Store) (kept string, appendBatch func(ids ...string) []string) {
	t.Helper()
	breakdownAppend(t, store, userMsg("older question"))
	appendAssistantText(t, store, "older answer")
	kept = breakdownAppend(t, store, userMsg(strings.Repeat("t", 20000)))
	return kept, func(ids ...string) []string {
		t.Helper()
		calls := make([]provider.Block, len(ids))
		for i, id := range ids {
			calls[i] = readCall(id, "synthetic.txt")
		}
		breakdownAppend(t, store, toSessionAssistant(batchResponse(calls...), evictionConfig()))
		var targets []string
		for _, id := range ids {
			targets = append(targets, appendEvictionResult(t, store, id))
		}
		return targets
	}
}

func appendEvictionResult(t *testing.T, store *session.Store, id string) string {
	t.Helper()
	return breakdownAppend(t, store, session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
		Role: "toolResult", ToolCallID: id, ToolName: "read",
		Content: []session.UserContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: evictionFixtureText(id)}}},
	}})
}

func evictionFixtureText(id string) string {
	return id + "🐈\n" + strings.Repeat("recorded ", 45)
}

func requireCheckpointEdits(t *testing.T, store *session.Store, kept string, want ...string) {
	t.Helper()
	var cuts, edited []string
	for _, e := range mustPath(t, store) {
		if e.Compaction != nil {
			cuts = append(cuts, e.Compaction.FirstKeptEntryID)
		}
		if e.ContextEdit != nil {
			edited = append(edited, e.ContextEdit.TargetID)
		}
	}
	if !slices.Equal(cuts, []string{kept}) || !slices.Equal(edited, want) {
		t.Fatalf("cuts=%v edits=%v, want one cut at %s and edits %v", cuts, edited, kept, want)
	}
}

func TestCheckpointEvictionRetention(t *testing.T) {
	for _, tc := range []struct {
		name       string
		keep, want int
		tail       string
		setup      func(*Config)
	}{
		{"zero", 0, 3, "aborted", nil},
		{"default", 4, 3, "length", nil},
		{"missing all results", 0, 3, "toolUse", nil},
		{"duplicate result", 0, 3, "duplicate", nil},
		{"eight", 8, 1, "", nil},
		{"maximum", math.MaxInt, 0, "", nil},
		{"disabled", 0, 0, "", func(cfg *Config) { cfg.EvictToolResults = false }},
		{"unsupported host", 0, 0, "", func(cfg *Config) { cfg.SessionPagingAvailable = false }},
		{"missing handler", 0, 0, "", func(cfg *Config) { cfg.InternalTools = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, reg, fake, _, _ := testSetup(t)
			defer store.Unlock()
			kept, batch := seedEvictionHistory(t, store)
			// Keeping eight splits this older batch. Only the newest batch
			// is protected as a whole, even when the count is zero.
			ids := batch("one", "two", "three")
			ids = append(ids, batch("four", "five", "six", "seven", "eight", "nine")...)
			// Synthetic or ambiguous results must not displace the newest
			// batch with an identifiable set of stored results.
			switch tc.tail {
			case "duplicate":
				id := batch("ambiguous")[0]
				breakdownAppend(t, store, store.GetEntry(id).Message.Message)
			case "aborted", "length", "toolUse":
				interrupted := batchResponse(readCall("interrupted", "synthetic.txt"))
				interrupted.StopReason = tc.tail
				breakdownAppend(t, store, toSessionAssistant(interrupted, evictionConfig()))
				if tc.tail != "toolUse" {
					// A matching result in imported history isolates the stop
					// reason from the separate missing-result guard.
					appendEvictionResult(t, store, "interrupted")
				}
			}
			appendAssistantText(t, store, "not a tool batch")
			cfg := evictionConfig()
			cfg.KeepRecentToolResults = tc.keep
			if tc.setup != nil {
				tc.setup(&cfg)
			}
			fake.Responses = []*provider.Response{{Text: "checkpoint", StopReason: "stop"}}
			if err := New(store, reg, fake, nil).Compact(t.Context(), cfg, ""); err != nil {
				t.Fatal(err)
			}
			requireCheckpointEdits(t, store, kept, ids[:tc.want]...)
		})
	}
}

func TestCheckpointEvictionRequiresNewCheckpoint(t *testing.T) {
	store, reg, fake, _, _ := testSetup(t)
	defer store.Unlock()
	kept, batch := seedEvictionHistory(t, store)
	old := batch("old")[0]
	batch("protected")
	cfg := evictionConfig()
	fake.Responses = []*provider.Response{{Text: "checkpoint", StopReason: "stop"}, {Text: "answer", StopReason: "stop"}}
	loop := New(store, reg, fake, nil)
	if err := loop.CompactEndTurn(t.Context(), cfg, ""); err != nil {
		t.Fatal(err)
	}
	requireCheckpointEdits(t, store, kept, old)
	if fake.CallCount() != 1 {
		t.Fatal("idle checkpoint started an unrequested continuation")
	}
	var noWork *CompactionNoWorkError
	if err := loop.Compact(t.Context(), cfg, ""); !errors.As(err, &noWork) || noWork.Disposition != CompactionAlreadyDone {
		t.Fatalf("repeat compact = %v, want already compacted", err)
	}
	// The formerly protected batch is now eligible, but an ordinary send
	// must keep its full text until another checkpoint is saved.
	batch("newest")
	if err := loop.Submit(t.Context(), "continue", cfg); err != nil {
		t.Fatal(err)
	}
	requireCheckpointEdits(t, store, kept, old)
	requests := fake.Requests()
	if len(requests) != 2 || !requests[0].CompactionSummary || requests[1].CompactionSummary {
		t.Fatal("expected one summary followed by one ordinary request")
	}
	for _, m := range requests[1].Messages {
		if m.Role == "toolResult" && m.ToolCallID == "protected" && len(m.Content) == 1 && m.Content[0].Text == evictionFixtureText("protected") {
			return
		}
	}
	t.Fatal("ordinary request lost the previously protected result")
}

func TestCheckpointEvictionSkipsUnsafeResults(t *testing.T) {
	store, reg, fake, _, _ := testSetup(t)
	defer store.Unlock()
	_, batch := seedEvictionHistory(t, store)
	call := func(id, name string) provider.Block {
		b := readCall(id, "synthetic.txt")
		b.Name = name
		return b
	}
	text := func(s string) session.UserContentBlock {
		return session.UserContentBlock{Type: "text", Text: &session.TextContent{Type: "text", Text: s}}
	}
	result := func(id, name string, failed bool, blocks ...session.UserContentBlock) string {
		return breakdownAppend(t, store, session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
			Role: "toolResult", ToolCallID: id, ToolName: name, IsError: failed, Content: blocks,
		}})
	}
	calls := func(blocks ...provider.Block) {
		breakdownAppend(t, store, toSessionAssistant(batchResponse(blocks...), evictionConfig()))
	}
	// The reference must not copy the preview or path. Paging must preserve
	// Windows line endings and path separators even on a Unix host.
	spill := tools.ShellSpillNotice(`output folder\synthetic-spill.txt`, "en")
	preview := "preview-only\r\n" + evictionFixtureText("shell")
	// Completions can return a normal stop with completed tool calls.
	completed := batchResponse(call("shell", "bash"))
	completed.StopReason = "stop"
	breakdownAppend(t, store, toSessionAssistant(completed, evictionConfig()))
	shell := result("shell", "bash", false, text(preview), text(spill))
	calls(call("duplicate", "read"), call("duplicate", "read"))
	result("duplicate", "read", false, text(preview))
	calls(call("wrong", "read"))
	result("wrong", "bash", false, text(preview))
	calls(call("separated", "read"))
	if _, err := store.AppendCustomMessage("test", "request boundary", true, nil); err != nil {
		t.Fatal(err)
	}
	result("separated", "read", false, text(preview))
	prior := batch("prior edit")[0]
	if _, err := store.AppendContextEdit(prior, json.RawMessage(`{"content":[{"type":"text","text":`+fmt.Sprintf("%q", strings.Repeat("keep", 100))+`}]}`)); err != nil {
		t.Fatal(err)
	}
	calls(call("present", "read"), call("missing", "read"))
	result("present", "read", false, text(preview))
	calls(call("mixed", "read"), call("failed", "read"), call("history", "read_session"), call("tie", "read"), call("saves", "read"))
	result("mixed", "read", false, text(preview), session.UserContentBlock{Type: "image", Image: &session.ImageContent{Type: "image", MimeType: "image/png", Data: "eA=="}})
	result("failed", "read", true, text(preview))
	result("history", "read_session", false, text(preview))
	// With an eight-digit ID and three-digit length, the reference is
	// 115 bytes. The next byte crosses the four-byte token boundary.
	result("tie", "read", false, text(strings.Repeat("x", 115)))
	saves := result("saves", "read", false, text(strings.Repeat("x", 116)))
	// The newest batch is incomplete but has a real result. Protect it
	// without also protecting the earlier complete batches.
	calls(call("protected", "read"), call("interrupted", "read"))
	result("protected", "read", false, text(preview))
	appendAssistantText(t, store, "done")
	cfg := evictionConfig()
	cfg.KeepRecentToolResults = 0
	fake.Responses = []*provider.Response{{Text: "summary", StopReason: "stop"}}
	if err := New(store, reg, fake, nil).Compact(t.Context(), cfg, ""); err != nil {
		t.Fatal(err)
	}
	var edits []string
	var shellReference string
	for _, e := range mustPath(t, store) {
		if e.ContextEdit != nil {
			edits = append(edits, e.ContextEdit.TargetID)
			if e.ContextEdit.TargetID == shell {
				shellReference = string(e.ContextEdit.Replacement)
			}
		}
	}
	if !slices.Equal(edits, []string{prior, shell, saves}) {
		t.Fatalf("edited %v, want prior, shell and one-token saving only", edits)
	}
	page := store.PageHistory(shell, 0, 500, "en")
	_, payload, _ := strings.Cut(page.Text, "\n\n")
	if !page.OK || page.Page.Total != utf8.RuneCountInString(preview+"\n"+spill) || payload != preview+"\n"+spill {
		t.Fatal("shell preview or spill notice changed")
	}
	if strings.Contains(shellReference, "preview-only") || strings.Contains(shellReference, "synthetic-spill.txt") {
		t.Fatal("reference copied shell text or a spill path")
	}
	if !strings.Contains(shellReference, fmt.Sprintf("(%d Unicode scalars)", page.Page.Total)) {
		t.Fatal("reference length disagrees with the paged preview and spill notice")
	}
}

func TestCheckpointEvictionImportedIDs(t *testing.T) {
	store, reg, fake, _, _ := testSetup(t)
	defer store.Unlock()
	kept, batch := seedEvictionHistory(t, store)
	ids := batch("nonhex", "short", "fallback")
	batch("protected")
	store.Unlock()

	// Import the same complete batch with two foreign IDs and one valid
	// fallback ID. Rewrite both the IDs and their parent links.
	raw, err := os.ReadFile(store.File())
	if err != nil {
		t.Fatal(err)
	}
	const fallback = "0123456789abcdef0123456789abcdef"
	data := string(raw)
	for i, replacement := range []string{"not-hex!", "abcd", fallback} {
		data = strings.ReplaceAll(data, fmt.Sprintf("%q", ids[i]), fmt.Sprintf("%q", replacement))
	}
	if err := os.WriteFile(store.File(), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	imported, err := session.OpenFile(store.File(), store.Cwd(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer imported.Unlock()
	fake.Responses = []*provider.Response{{Text: "summary", StopReason: "stop"}}
	if err := New(imported, reg, fake, nil).Compact(t.Context(), evictionConfig(), ""); err != nil {
		t.Fatal(err)
	}
	requireCheckpointEdits(t, imported, kept, fallback)
}

func TestCheckpointEvictionCancellationBetweenEditsAndLaterCuts(t *testing.T) {
	store, _, _, _, _ := testSetup(t)
	defer store.Unlock()
	kept, batch := seedEvictionHistory(t, store)
	target := batch("first")[0]
	second := batch("second")[0]
	batch("third")
	appendAssistantText(t, store, "done")
	checkpoint, err := Compact(t.Context(), store, "summary", kept, 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var writeIDs []string
	err = evictRetainedToolResults(ctx, store, checkpoint, 0, func(id string, edit json.RawMessage) (string, error) {
		writeIDs = append(writeIDs, id)
		written, err := store.AppendContextEdit(id, edit)
		if err == nil {
			_, err = store.AppendThinkingLevelChange("low")
		}
		cancel()
		return written, err
	})
	if !errors.Is(err, context.Canceled) || !slices.Equal(writeIDs, []string{target}) {
		t.Fatalf("writes=%v err=%v", writeIDs, err)
	}
	next, err := store.AppendMessage(userMsg("later conversation"))
	if err != nil {
		t.Fatal(err)
	}
	for _, keep := range []string{kept, next} {
		if _, err := Compact(t.Context(), store, "later summary", keep, 100, nil); err != nil {
			t.Fatal(err)
		}
		proj, err := store.Projection()
		if err != nil {
			t.Fatal(err)
		}
		visible := false
		for i, e := range proj.Entries {
			if e.ID() == target && projectedToolResult(proj.Messages[i]) {
				visible = true
				if !strings.Contains(proj.Messages[i][0].ToolResult.Content[0].Text.Text, target) {
					t.Fatal("later cut lost the reference")
				}
			}
		}
		if visible != (keep == kept) || proj.EditOutcome(second) != session.ContextEditNone || proj.State.ThinkingLevel != "low" {
			t.Fatal("later cut changed a protected result, selection, or target visibility")
		}
		page := store.PageHistory(target, 0, 500, "en")
		_, payload, _ := strings.Cut(page.Text, "\n\n")
		if !page.OK || payload != evictionFixtureText("first") {
			t.Fatal("later cut lost original recall")
		}
	}
}

func TestPrepareCompactionReportsNoWorkOutcomes(t *testing.T) {
	store, _, _, _, _ := testSetup(t)
	if got := prepareFromStore(t, store, 20_000).Disposition; got != CompactionEmpty {
		t.Fatalf("empty disposition = %q", got)
	}
	if _, err := store.AppendMessage(userMsg("small request")); err != nil {
		t.Fatal(err)
	}
	appendAssistantText(t, store, "small answer")
	if got := prepareFromStore(t, store, 20_000).Disposition; got != CompactionWithinBudget {
		t.Fatalf("short-session disposition = %q", got)
	}
	path, err := store.ActivePath()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendCompaction("already summarized", path[0].ID(), 100, nil); err != nil {
		t.Fatal(err)
	}
	if got := prepareFromStore(t, store, 20_000).Disposition; got != CompactionAlreadyDone {
		t.Fatalf("already-compacted disposition = %q", got)
	}
}

func TestPrepareCompactionAfterOverflowEdits(t *testing.T) {
	for _, tc := range []struct {
		name, edit string
		keep       int
		want       CompactionDisposition
	}{
		// One token permits another cut unless both replacements apply.
		{"multiple valid replacements", "valid", 1, CompactionAlreadyDone},
		{"shadowed replacement", "shadowed", 1, CompactionEligible},
		{"wrong checkpoint", "wrong", 20_000, CompactionWithinBudget},
		{"missing checkpoint", "missing", 20_000, CompactionWithinBudget},
		{"omission", "omit", 20_000, CompactionWithinBudget},
		{"wrong content", "invalid", 20_000, CompactionWithinBudget},
		{"unrelated target", "unrelated", 20_000, CompactionWithinBudget},
		{"later turn", "later", 20_000, CompactionWithinBudget},
		{"mixed eviction and overflow", "mixed", 1, CompactionAlreadyDone},
		{"conflicting eviction tag", "conflict", 20_000, CompactionWithinBudget},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, pair, firstKept, targets := overflowEditFixture(t, "old first result", "old second result")
			checkpoint, err := store.AppendCompaction("synthetic checkpoint", firstKept, 100, nil)
			if err != nil {
				t.Fatal(err)
			}
			replacement := func(tag, content string) json.RawMessage {
				raw := map[string]any{"content": json.RawMessage(content)}
				if tag != "" {
					raw["psiOverflowCheckpoint"] = tag
				}
				b, err := json.Marshal(raw)
				if err != nil {
					t.Fatal(err)
				}
				return b
			}
			const short = `[{"type":"text","text":"shortened"}]`
			if _, err := store.AppendContextEdit(targets[0], replacement(checkpoint, short)); err != nil {
				t.Fatal(err)
			}
			target, raw := targets[1], replacement(checkpoint, short)
			switch tc.edit {
			case "shadowed":
				target = targets[0]
			case "mixed":
				raw = json.RawMessage(fmt.Sprintf(`{"content":%s,"psiEvictionCheckpoint":%q}`, short, checkpoint))
			case "conflict":
				raw = json.RawMessage(fmt.Sprintf(`{"content":%s,"psiOverflowCheckpoint":%q,"psiEvictionCheckpoint":"another-checkpoint"}`, short, checkpoint))
			case "wrong":
				raw = replacement("different-checkpoint", short)
			case "missing":
				raw = replacement("", short)
			case "omit":
				raw = nil
			case "invalid":
				raw = replacement(checkpoint, `42`)
			case "unrelated":
				target = pair
			}
			if _, err := store.AppendContextEdit(target, raw); err != nil {
				t.Fatal(err)
			}
			if tc.edit == "later" {
				if _, err := store.AppendMessage(userMsg("another turn")); err != nil {
					t.Fatal(err)
				}
				appendAssistantText(t, store, "another answer")
			}
			if got := prepareFromStore(t, store, tc.keep).Disposition; got != tc.want {
				t.Errorf("live disposition = %s, want %s", got, tc.want)
			}
			store.Unlock()
			reopened, err := session.OpenFile(store.File(), store.Cwd(), true)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Unlock()
			if got := prepareFromStore(t, reopened, tc.keep).Disposition; got != tc.want {
				t.Errorf("reopened disposition = %s, want %s", got, tc.want)
			}
			if tc.edit == "valid" || tc.edit == "mixed" {
				proj, err := reopened.Projection()
				if err != nil {
					t.Fatal(err)
				}
				messages, err := json.Marshal(session.ConvertToLLM(proj.Flat))
				if err != nil || strings.Contains(string(messages), "psiOverflowCheckpoint") || strings.Contains(string(messages), "psiEvictionCheckpoint") {
					t.Fatalf("tag leaked into model messages: %v", err)
				}
			}
		})
	}
}

func overflowEditFixture(t *testing.T, bodies ...string) (store *session.Store, assistant, firstKept string, targets []string) {
	t.Helper()
	store, _, _, _, _ = testSetup(t)
	t.Cleanup(store.Unlock)
	appendMessage := func(m session.AgentMessage) string {
		t.Helper()
		id, err := store.AppendMessage(m)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	appendMessage(userMsg("older request"))
	appendAssistantText(t, store, "older answer")
	firstKept = appendMessage(userMsg("current request"))
	calls := make([]provider.Block, len(bodies))
	for i := range bodies {
		calls[i] = readCall(fmt.Sprintf("fixture-%d", i), "synthetic.txt")
	}
	assistant = appendMessage(toSessionAssistant(batchResponse(calls...), Config{Model: modelMeta()}))
	for i, body := range bodies {
		targets = append(targets, appendMessage(session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
			Role: "toolResult", ToolName: "read", ToolCallID: calls[i].ID, IsError: i == 1, Timestamp: 42,
			Details: json.RawMessage(`{"synthetic":true}`),
			Content: []session.UserContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: body}}},
		}}))
	}
	return store, assistant, firstKept, targets
}

func TestOverflowPruningKeepsShellRecoveryNotice(t *testing.T) {
	const shortPath = "/synthetic/capture"
	for _, tc := range []struct {
		name, tool, path, recordedLanguage, currentLanguage string
		advertised                                          bool
		wantEdit                                            bool
	}{
		{"English notice re-opened in Chinese", tools.Bash, strings.Repeat("/component", 110) + shortPath, "en", "zh", true, false},
		{"Chinese notice re-opened in English", tools.Bash, strings.Repeat("/component", 110) + shortPath, "zh", "en", true, false},
		{"PowerShell notice crosses tail boundary", tools.PowerShell, `C:` + strings.Repeat(`\component`, 110) + `\输出\capture.txt`, "en", "en", true, false},
		{"notice fits in tail", tools.Bash, shortPath, "en", "en", true, true},
		{"Chinese notice fits in tail", tools.Bash, shortPath, "zh", "zh", true, true},
		{"metadata without notice", tools.Bash, shortPath, "en", "en", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, _, _, _, _ := testSetup(t)
			defer store.Unlock()
			firstKept, err := store.AppendMessage(userMsg("current request"))
			if err != nil {
				t.Fatal(err)
			}
			call := provider.Block{Type: "toolCall", ID: "shell-call", Name: tc.tool, Arguments: map[string]any{"command": "fixture"}}
			if _, err := store.AppendMessage(toSessionAssistant(batchResponse(call), Config{Model: modelMeta()})); err != nil {
				t.Fatal(err)
			}
			details, err := json.Marshal(map[string]string{"fullOutputPath": tc.path})
			if err != nil {
				t.Fatal(err)
			}
			notice := tools.ShellSpillNotice(tc.path, tc.recordedLanguage)
			body := strings.Repeat("x", 9000)
			if tc.advertised {
				body += notice
			}
			id, err := store.AppendMessage(session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
				Role: "toolResult", ToolCallID: call.ID, ToolName: call.Name,
				Details: details,
				Content: []session.UserContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: body}}},
			}})
			if err != nil {
				t.Fatal(err)
			}
			checkpoint, err := store.AppendCompaction("checkpoint", firstKept, 100, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := pruneOverflowToolResults(t.Context(), store, checkpoint, tc.currentLanguage); err != nil {
				t.Fatal(err)
			}
			proj, err := store.Projection()
			if err != nil {
				t.Fatal(err)
			}
			if edited := proj.EditOutcome(id) == session.ContextEditReplaced; edited != tc.wantEdit {
				t.Fatalf("edited=%t, want %t", edited, tc.wantEdit)
			}
			for _, msg := range proj.Flat {
				if msg.ToolResult == nil || msg.ToolResult.ToolCallID != call.ID {
					continue
				}
				text := msg.ToolResult.Content[0].Text.Text
				if tc.wantEdit && tc.currentLanguage == "zh" && !strings.Contains(text, "上下文超限，已省略部分工具输出") {
					t.Fatal("overflow replacement lost the Chinese gap marker")
				}
				if strings.Contains(text, notice) != tc.advertised || (!tc.wantEdit && text != body) {
					t.Fatal("pruning lost or restored a recovery notice")
				}
				return
			}
			t.Fatal("missing retained shell result")
		})
	}
}

func TestOverflowShortensFinalHistoryPage(t *testing.T) {
	store, _, _, _, _ := testSetup(t)
	payload := strings.Repeat("a界🙂", 3000)
	id := appendAssistantText(t, store, "前言"+payload)
	page := store.PageHistory(id, 2, session.MaxHistoryReadTokens, "en")
	if !page.OK || page.Page == nil || page.Page.NextOffset != nil {
		t.Fatal("expected a final page")
	}
	details, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	projected := &session.TextContent{Type: "text", Text: page.Text}
	result := &session.ToolResultMessage{
		ToolName: "read_session", Details: details,
		Content: []session.UserContentBlock{{Type: "text", Text: projected}},
	}
	short := shortenOverflowText(result, "en")
	if len(short) != 1 || short[0].Text == nil {
		t.Fatal("expected a shortened text page")
	}
	text := short[0].Text.Text
	line, prefix, ok := strings.Cut(text, "\n\n")
	var header session.HistoryPage
	if !ok || json.Unmarshal([]byte(line), &header) != nil || header.NextOffset == nil {
		t.Fatal("cut final page lacks a valid continuation")
	}
	if header.EntryID != id || header.Offset != 2 || header.Total != page.Page.Total {
		t.Fatal("overflow changed the entry or source range")
	}
	if prefix == "" || !utf8.ValidString(prefix) || !strings.HasPrefix(payload, prefix) {
		t.Fatal("overflow did not retain a contiguous Unicode prefix")
	}
	if *header.NextOffset != 2+utf8.RuneCountInString(prefix) || utf8.RuneCountInString(text) > overflowHeadRunes+overflowTailRunes {
		t.Fatal("page prefix or cursor violates the Unicode budget")
	}

	// An earlier edit can change the framing or payload without updating details.
	for _, invalid := range []string{"bad header\n\n" + payload, page.Text + "extra"} {
		projected.Text = invalid
		if shortenOverflowText(result, "en") != nil {
			t.Fatal("rewrote a page that no longer matches the saved cursor")
		}
	}
}

func TestPruneOverflowToolResultsUsesProjectedBlocks(t *testing.T) {
	const notice = "[Output truncated. Full output: /synthetic/spill]"
	unchanged := strings.Repeat("界", 8192)
	front, boundary := strings.Repeat("前", 4090), strings.Repeat("頭", 6)
	tail := strings.Repeat("尾", 1024-len(notice)) + notice
	store, _, firstKept, targets := overflowEditFixture(t, unchanged, "raw result", strings.Repeat("hidden", 3000))
	text := func(value string) map[string]string { return map[string]string{"type": "text", "text": value} }
	prior, err := json.Marshal(map[string]any{"content": []any{
		text(front),
		map[string]string{"type": "text", "text": boundary + strings.Repeat("a", 450), "textSignature": "stale-signature", "extra": "stale-raw"},
		map[string]string{"type": "image", "data": "c3ludGhldGlj", "mimeType": "image/png"},
		text(strings.Repeat("b", 2600)),
		map[string]string{"type": "unknown-test-block", "extra": "preserved"},
		text(strings.Repeat("c", 23) + tail),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendContextEdit(targets[1], prior); err != nil {
		t.Fatal(err)
	}
	beforeOmit := store.LeafID()
	if _, err := store.AppendContextEdit(targets[2], nil); err != nil {
		t.Fatal(err)
	}
	activeLeaf := store.LeafID()
	if err := store.Branch(beforeOmit); err != nil {
		t.Fatal(err)
	}
	sibling := appendAssistantText(t, store, "sibling answer")
	if err := store.Branch(activeLeaf); err != nil {
		t.Fatal(err)
	}
	checkpoint, err := store.AppendCompaction("synthetic checkpoint", firstKept, 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	view := func(s *session.Store) *session.Projection {
		t.Helper()
		proj, err := s.Projection()
		if err != nil {
			t.Fatal(err)
		}
		return proj
	}
	resultAt := func(proj *session.Projection, id string) *session.ToolResultMessage {
		for i, e := range proj.Entries {
			if e.ID() == id && len(proj.Messages[i]) == 1 {
				return proj.Messages[i][0].ToolResult
			}
		}
		return nil
	}
	blocksJSON := func(result *session.ToolResultMessage) string {
		t.Helper()
		if result == nil {
			t.Fatal("missing projected tool result")
		}
		b, err := json.Marshal(result.Content)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	before := view(store)
	old := blocksJSON(resultAt(before, targets[1]))
	count := len(store.Entries())
	if err := pruneOverflowToolResults(t.Context(), store, "wrong-checkpoint", "en"); err == nil || len(store.Entries()) != count {
		t.Fatal("accepted mismatched checkpoint")
	}
	if err := pruneOverflowToolResults(t.Context(), store, checkpoint, "en"); err != nil {
		t.Fatal(err)
	}
	if err := pruneOverflowToolResults(t.Context(), store, checkpoint, "zh"); err != nil || len(store.Entries()) != count+1 {
		t.Fatalf("expected exactly one edit, even on reapplication: entries added=%d, err=%v", len(store.Entries())-count, err)
	}
	check := func(s *session.Store) {
		t.Helper()
		p := view(s)
		if r := resultAt(p, targets[0]); r == nil || len(r.Content) != 1 || r.Content[0].Text.Text != unchanged || p.EditOutcome(targets[0]) != session.ContextEditNone {
			t.Fatal("8192 code points should be unchanged")
		}
		if resultAt(p, targets[2]) != nil || p.EditOutcome(targets[2]) != session.ContextEditOmitted {
			t.Fatal("omitted tool result was resurrected")
		}
		r := resultAt(p, targets[1])
		if r == nil || r.ToolCallID != "fixture-1" || r.ToolName != "read" || r.Timestamp != 42 || !r.IsError || string(r.Details) != `{"synthetic":true}` {
			t.Fatal("tool identity or metadata changed")
		}
		b := r.Content
		if len(b) != 5 {
			t.Fatalf("projected block count = %d, want 5", len(b))
		}
		if b[0].Text == nil || b[0].Text.Text != front || b[1].Text == nil || b[1].Text.Text != boundary+overflowTextGap || b[4].Text == nil || b[4].Text.Text != tail {
			t.Error("replacement did not keep the exact rune ends and one gap")
		}
		if b[1].Text != nil && b[1].Text.TextSignature != nil || strings.Contains(string(b[1].Raw), "stale-raw") {
			t.Error("edited text kept stale block metadata")
		}
		if b[2].Image == nil || b[2].Image.Data != "c3ludGhldGlj" || b[3].Type != "unknown-test-block" || !strings.Contains(string(b[3].Raw), `"preserved"`) {
			t.Error("replacement did not keep the interleaved non-text blocks in order")
		}
		if raw := s.GetEntry(targets[1]).Message.Message.ToolResult.Content[0].Text.Text; raw != "raw result" {
			t.Fatal("raw result was rewritten")
		}
		if got := prepareFromStore(t, s, 1).Disposition; got != CompactionAlreadyDone {
			t.Fatalf("overflow suffix caused another compaction: %s", got)
		}
		siblingPath, err := session.BuildPath(s.Entries(), sibling)
		if err != nil {
			t.Fatal(err)
		}
		if got := blocksJSON(resultAt(session.BuildProjection(siblingPath), targets[1])); got != old {
			t.Fatal("replacement escaped its branch")
		}
	}
	if blocksJSON(resultAt(before, targets[1])) != old {
		t.Fatal("shared projection was mutated")
	}
	check(store)
	store.Unlock()
	reopened, err := session.OpenFile(store.File(), store.Cwd(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Unlock()
	check(reopened)
}

func TestCompactNoWorkIsTypedAndHasNoSideEffects(t *testing.T) {
	store, _, fake, loop, _ := testSetup(t)
	before := len(store.Entries())
	var phases int
	loop = New(store, tools.NewRegistry(store.Cwd()), fake, func(e event.Event) {
		if e.Type == event.CompactionStart || e.Type == event.CompactionEnd {
			phases++
		}
	})
	err := loop.Compact(t.Context(), Config{Model: modelMeta(), KeepRecentTokens: 20_000}, "")
	var noWork *CompactionNoWorkError
	if !errors.As(err, &noWork) || noWork.Disposition != CompactionEmpty {
		t.Fatalf("empty compact error = %v", err)
	}
	if len(fake.Calls) != 0 || len(store.Entries()) != before || phases != 0 {
		t.Fatalf("no-work compact had effects: calls=%d entries=%d phases=%d", len(fake.Calls), len(store.Entries()), phases)
	}
}

func TestLongSingleUserSpanCompactsAtOrdinaryRetentionBudget(t *testing.T) {
	store, _, fake, loop, _ := testSetup(t)
	if _, err := store.AppendMessage(userMsg("original request")); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		appendAssistantText(t, store, strings.Repeat(string(rune('a'+i)), 80_000))
	}
	path, err := store.ActivePath()
	if err != nil {
		t.Fatal(err)
	}
	lastAssistantID := path[len(path)-1].ID()
	fake.Responses = []*provider.Response{{Text: "safe turn checkpoint", StopReason: "stop", Usage: provider.Usage{Input: 20, Output: 5, TotalTokens: 25}}}
	if err := loop.Compact(t.Context(), Config{Model: modelMeta(), KeepRecentTokens: 20_000}, ""); err != nil {
		t.Fatal(err)
	}
	if len(fake.Calls) != 1 {
		t.Fatalf("summary calls = %d, want one turn-prefix call", len(fake.Calls))
	}
	prompt := fake.Calls[0].Messages[0].Content[0].Text
	if !strings.Contains(prompt, "The messages above are earlier context from an ongoing conversation") || !strings.Contains(prompt, "original request") || !strings.Contains(prompt, strings.Repeat("a", 100)) {
		t.Fatalf("turn-prefix summary omitted request/progress: %q", prompt[:min(500, len(prompt))])
	}
	if strings.Contains(prompt, strings.Repeat("d", 100)) {
		t.Fatal("summary included the retained continuation")
	}
	compaction := store.Entries()[len(store.Entries())-1].Compaction
	if compaction == nil || compaction.FirstKeptEntryID != lastAssistantID || !strings.Contains(compaction.Summary, "safe turn checkpoint") || compaction.Usage == nil || compaction.Usage.TotalTokens != 25 {
		t.Fatalf("wrong compaction result: %+v, expected first kept %s", compaction, lastAssistantID)
	}
}

func TestSummaryTranscriptDoesNotApplyAPIReplayRepairs(t *testing.T) {
	messages := []session.AgentMessage{{Role: "assistant", Assistant: &session.AssistantMessage{
		Role: "assistant", StopReason: "aborted",
		Content: []session.ContentBlock{
			{Type: "text", Text: &session.TextContent{Type: "text", Text: "partial response"}},
			{Type: "toolCall", Call: &session.ToolCall{Type: "toolCall", ID: "orphan", Name: "read", Arguments: map[string]any{"path": "fixture.txt"}}},
		},
	}}}

	transcript := summaryTranscript(messages)
	if !strings.Contains(transcript, "partial response") || !strings.Contains(transcript, "Tool call: read") {
		t.Fatalf("summary transcript filtered the interrupted attempt: %q", transcript)
	}
	if strings.Contains(transcript, "No result provided") || strings.Contains(transcript, "[Tool result:") {
		t.Fatalf("summary transcript applied API-only orphan repair: %q", transcript)
	}
}

func TestCheckCompactionRecoversInterruptedToolCall(t *testing.T) {
	store, _, _, loop, _ := testSetup(t)
	if _, err := store.AppendMessage(userMsg("continue this work")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
		Role: "assistant", StopReason: "toolUse", Content: []session.ContentBlock{{Type: "toolCall", Call: &session.ToolCall{Type: "toolCall", ID: "orphan", Name: "bash", Arguments: map[string]any{"command": "pwd"}}}},
	}}); err != nil {
		t.Fatal(err)
	}
	prepared, err := loop.CheckCompaction(Config{Model: modelMeta(), KeepRecentTokens: 0})
	if err != nil {
		t.Fatalf("compaction should repair interrupted tool flow: %v", err)
	}
	if prepared.Disposition != CompactionEligible {
		t.Fatalf("compaction disposition = %q", prepared.Disposition)
	}
	proj, err := store.Projection()
	if err != nil {
		t.Fatal(err)
	}
	apiMessages := session.TransformMessagesForAPI(session.ConvertToLLM(proj.Flat))
	if len(session.UnresolvedToolCalls(apiMessages)) != 0 {
		t.Fatal("API replay did not repair the interrupted tool call")
	}
}

func TestLegacyBoundaryRejectsNonpositiveRetention(t *testing.T) {
	store, _, _, _, _ := testSetup(t)
	if _, err := store.AppendMessage(userMsg("request")); err != nil {
		t.Fatal(err)
	}
	path, err := store.ActivePath()
	if err != nil {
		t.Fatal(err)
	}
	for _, keepRecent := range []int{0, -1, -100} {
		if _, err := Boundary(path, keepRecent); err == nil {
			t.Errorf("Boundary(path, %d) unexpectedly succeeded", keepRecent)
		}
	}
}

func TestLegacyBoundaryKeepsToolCallWithItsResult(t *testing.T) {
	store, _, _, _, _ := testSetup(t)
	requestID, err := store.AppendMessage(userMsg("request"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.AppendMessage(session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
		Role: "assistant", Content: []session.ContentBlock{{Type: "toolCall", Call: &session.ToolCall{Type: "toolCall", ID: "call-1", Name: "read"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{
		Role: "toolResult", ToolCallID: "call-1", ToolName: "read",
	}}); err != nil {
		t.Fatal(err)
	}
	path, err := store.ActivePath()
	if err != nil {
		t.Fatal(err)
	}
	got, err := Boundary(path, 1)
	if err != nil || got != requestID {
		t.Fatalf("Boundary() = (%q, %v), want turn-start entry %q", got, err, requestID)
	}
}

func TestPrepareCompactionKeepsToolCallWithTrailingResult(t *testing.T) {
	store, _, _, _, _ := testSetup(t)
	if _, err := store.AppendMessage(userMsg("older request")); err != nil {
		t.Fatal(err)
	}
	callID, err := store.AppendMessage(session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{Role: "assistant", Content: []session.ContentBlock{{Type: "toolCall", Call: &session.ToolCall{Type: "toolCall", ID: "read-one", Name: "read", Arguments: map[string]any{"path": "large.txt"}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(session.AgentMessage{Role: "toolResult", ToolResult: &session.ToolResultMessage{Role: "toolResult", ToolCallID: "read-one", ToolName: "read", Content: []session.UserContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: strings.Repeat("result ", 2000)}}}}}); err != nil {
		t.Fatal(err)
	}
	prepared := prepareFromStore(t, store, 1)
	if prepared.Disposition != CompactionEligible || prepared.FirstKeptEntryID != callID || !prepared.SplitTurn {
		t.Fatalf("cut separated tool call/result: %+v, expected call %s", prepared, callID)
	}
	if len(prepared.TurnPrefix) != 1 || prepared.TurnPrefix[0].Role != "user" || len(prepared.Messages) != 0 {
		t.Fatalf("wrong messages around tool boundary: prefix=%+v history=%+v", prepared.TurnPrefix, prepared.Messages)
	}
}

func TestPrepareCompactionUsesProjectedReplacementContent(t *testing.T) {
	store, _, _, _, _ := testSetup(t)
	oldID, err := store.AppendMessage(userMsg("old original prompt"))
	if err != nil {
		t.Fatal(err)
	}
	appendAssistantText(t, store, "old answer")
	if _, err := store.AppendMessage(userMsg("current continuation")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendContextEdit(oldID, []byte(`{"content":"replacement prompt"}`)); err != nil {
		t.Fatal(err)
	}
	prepared := prepareFromStore(t, store, 1)
	if prepared.Disposition != CompactionEligible || prepared.SplitTurn {
		t.Fatalf("replacement compaction preparation = %+v", prepared)
	}
	transcript := summaryTranscript(session.ConvertToLLM(prepared.Messages))
	if !strings.Contains(transcript, "replacement prompt") || strings.Contains(transcript, "old original prompt") {
		t.Fatalf("summary used raw rather than projected message: %q", transcript)
	}
}

func TestPrepareCompactionAdvancesAcrossClosedOmittedAttemptSuffix(t *testing.T) {
	store, _, _, _, _ := testSetup(t)
	const tool = "mcp__docs__lookup"
	breakdownAppend(t, store, session.AgentMessage{Role: "system", System: &session.SystemMessage{
		Role: "system", Content: "", ToolsAdded: []session.Tool{{Name: tool, Parameters: json.RawMessage(`{}`)}},
	}})
	if _, err := store.AppendMessage(userMsg("visible current request")); err != nil {
		t.Fatal(err)
	}
	omittedID, err := store.AppendMessage(session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{Role: "assistant", StopReason: "aborted", Content: []session.ContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: "abandoned attempt"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendContextEdit(omittedID, []byte("null")); err != nil {
		t.Fatal(err)
	}
	// A local attribution update is not a retained conversation message.
	breakdownAppend(t, store, session.AgentMessage{Role: "system", System: &session.SystemMessage{
		Role: "system", Content: "", MCPToolServers: map[string]string{tool: "docs"},
	}})
	prepared := prepareFromStore(t, store, 1)
	if prepared.Disposition != CompactionEligible || !prepared.SplitTurn || prepared.FirstKeptEntryID != omittedID {
		t.Fatalf("omitted recovery suffix cut = %+v, expected first-kept %s", prepared, omittedID)
	}
	if len(prepared.TurnPrefix) != 1 || prepared.TurnPrefix[0].Role != "user" {
		t.Fatalf("recovery prefix lost the visible request: %+v", prepared.TurnPrefix)
	}
}

func TestThresholdNoWorkContinuesWithoutCompaction(t *testing.T) {
	store, _, fake, loop, _ := testSetup(t)
	fake.Responses = []*provider.Response{{Text: "answer", StopReason: "stop"}}
	cfg := Config{Model: provider.ModelMeta{ID: "m", API: "anthropic-messages", ContextWindow: 10_000, MaxTokens: 1000}, AutoCompact: true, ReserveTokens: 20_000, KeepRecentTokens: 20_000}
	var compactionEvents int
	loop = New(store, tools.NewRegistry(store.Cwd()), fake, func(e event.Event) {
		if e.Type == event.CompactionStart || e.Type == event.CompactionEnd {
			compactionEvents++
		}
	})
	if err := loop.Submit(t.Context(), "short new request", cfg); err != nil {
		t.Fatal(err)
	}
	if len(fake.Calls) != 1 || compactionEvents != 0 {
		t.Fatalf("threshold no-op blocked request or emitted activity: calls=%d events=%d", len(fake.Calls), compactionEvents)
	}
}

func TestOverflowNoWorkReturnsOriginalContextFailure(t *testing.T) {
	store, _, fake, loop, _ := testSetup(t)
	limit := &provider.ProviderError{Kind: provider.ErrContextLimit, Status: 400, Message: "synthetic context limit"}
	fake.Errors = []error{limit}
	cfg := Config{Model: provider.ModelMeta{ID: "m", API: "anthropic-messages", ContextWindow: 100_000, MaxTokens: 1000}, AutoCompact: true, KeepRecentTokens: 20_000}
	var compactionEvents int
	loop = New(store, tools.NewRegistry(store.Cwd()), fake, func(e event.Event) {
		if e.Type == event.CompactionStart || e.Type == event.CompactionEnd {
			compactionEvents++
		}
	})
	err := loop.Submit(t.Context(), "short new request", cfg)
	if !errors.Is(err, limit) || !strings.Contains(err.Error(), "synthetic context limit") {
		t.Fatalf("overflow no-op replaced original error: %v", err)
	}
	for _, entry := range store.Entries() {
		if entry.Kind == "compaction" {
			t.Fatal("no-op recovery appended compaction")
		}
	}
	if len(fake.Calls) != 1 || compactionEvents != 0 {
		t.Fatalf("overflow no-op retried or emitted activity: calls=%d events=%d", len(fake.Calls), compactionEvents)
	}
}

func TestSplitCompactionSummarizesHistoryAndPrefixWithCombinedUsage(t *testing.T) {
	store, _, fake, loop, _ := testSetup(t)
	if _, err := store.AppendMessage(userMsg("older task")); err != nil {
		t.Fatal(err)
	}
	appendAssistantText(t, store, "older progress")
	if _, err := store.AppendMessage(userMsg("current task")); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		appendAssistantText(t, store, strings.Repeat(string(rune('a'+i)), 80_000))
	}
	path, err := store.ActivePath()
	if err != nil {
		t.Fatal(err)
	}
	lastID := path[len(path)-1].ID()
	fake.Responses = []*provider.Response{
		{Text: "history checkpoint", StopReason: "stop", Usage: provider.Usage{Input: 20, Output: 5, TotalTokens: 25}},
		{Text: "turn checkpoint", StopReason: "stop", Usage: provider.Usage{Input: 10, Output: 3, TotalTokens: 13}},
	}
	if err := loop.Compact(t.Context(), Config{Model: modelMeta(), KeepRecentTokens: 20_000}, ""); err != nil {
		t.Fatal(err)
	}
	if len(fake.Calls) != 2 {
		t.Fatalf("summary calls=%d, want two", len(fake.Calls))
	}
	for i, call := range fake.Calls {
		if !call.CompactionSummary {
			t.Errorf("split stage %d did not identify the compaction summary", i+1)
		}
	}
	if !strings.Contains(fake.Calls[0].Messages[0].Content[0].Text, "older task") || !strings.Contains(fake.Calls[1].Messages[0].Content[0].Text, "Original Request") {
		t.Fatalf("wrong two-stage prompts: %#v", fake.Calls)
	}
	compact := store.Entries()[len(store.Entries())-1].Compaction
	if compact == nil || compact.FirstKeptEntryID != lastID || !strings.Contains(compact.Summary, "history checkpoint") || !strings.Contains(compact.Summary, "turn checkpoint") {
		t.Fatalf("split compaction lost output or continuation: %+v", compact)
	}
	if compact.Usage == nil || compact.Usage.Input != 30 || compact.Usage.Output != 8 || compact.Usage.TotalTokens != 38 {
		t.Fatalf("split summary usage was not combined: %+v", compact.Usage)
	}
}

func TestSplitCompactionCarriesPreviousSummaryIntoHistoryUpdate(t *testing.T) {
	store, _, fake, loop, _ := testSetup(t)
	if _, err := store.AppendMessage(userMsg("ancient discarded request")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(userMsg("retained boundary request")); err != nil {
		t.Fatal(err)
	}
	path, err := store.ActivePath()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendCompaction("previous checkpoint", path[len(path)-1].ID(), 100, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(userMsg("ongoing current task")); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		appendAssistantText(t, store, strings.Repeat(string(rune('a'+i)), 80_000))
	}
	fake.Responses = []*provider.Response{
		{Text: "updated history", StopReason: "stop"},
		{Text: "current-turn prefix", StopReason: "stop"},
	}
	if err := loop.Compact(t.Context(), Config{Model: modelMeta(), KeepRecentTokens: 20_000}, ""); err != nil {
		t.Fatal(err)
	}
	if len(fake.Calls) != 2 {
		t.Fatalf("summary calls=%d, want history update and turn prefix", len(fake.Calls))
	}
	prompt := fake.Calls[0].Messages[0].Content[0].Text
	if !strings.Contains(prompt, "<previous-summary>\nprevious checkpoint\n</previous-summary>") || !strings.Contains(prompt, "retained boundary request") {
		t.Fatalf("history update omitted previous summary or projected retained context: %q", prompt[:min(600, len(prompt))])
	}
	if strings.Contains(prompt, "ancient discarded request") {
		t.Fatal("summary included raw history discarded by the prior compaction")
	}
}

func TestSplitCompactionFailureDoesNotAppendCheckpoint(t *testing.T) {
	store, _, fake, loop, _ := testSetup(t)
	if _, err := store.AppendMessage(userMsg("older task")); err != nil {
		t.Fatal(err)
	}
	appendAssistantText(t, store, "older progress")
	if _, err := store.AppendMessage(userMsg("current task")); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		appendAssistantText(t, store, strings.Repeat(string(rune('a'+i)), 80_000))
	}
	before := len(store.Entries())
	fake.Responses = []*provider.Response{{Text: "history checkpoint", StopReason: "stop", Usage: provider.Usage{Input: 20, Output: 5, TotalTokens: 25}}}
	fake.Errors = []error{nil, fmt.Errorf("second summary failed")}
	err := loop.Compact(t.Context(), Config{Model: modelMeta(), KeepRecentTokens: 20_000}, "")
	if err == nil || !strings.Contains(err.Error(), "second summary failed") {
		t.Fatalf("second call failure=%v", err)
	}
	if len(fake.Calls) != 2 || len(store.Entries()) != before+1 || store.Entries()[before].Kind != "usage" || store.Entries()[before].Usage.Usage.TotalTokens != 25 {
		t.Fatalf("partial compaction usage/entries wrong: calls=%d entries=%d before=%d", len(fake.Calls), len(store.Entries()), before)
	}
	for _, entry := range store.Entries() {
		if entry.Kind == "compaction" {
			t.Fatal("failed split compaction appended a checkpoint")
		}
	}
}

func TestIncompleteSplitSummaryPersistsKnownUsageWithoutCheckpoint(t *testing.T) {
	store, _, fake, loop, _ := testSetup(t)
	if _, err := store.AppendMessage(userMsg("older task")); err != nil {
		t.Fatal(err)
	}
	appendAssistantText(t, store, "older progress")
	if _, err := store.AppendMessage(userMsg("current task")); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		appendAssistantText(t, store, strings.Repeat(string(rune('a'+i)), 80_000))
	}
	before := len(store.Entries())
	fake.Responses = []*provider.Response{
		{Text: "history checkpoint", StopReason: "stop", Usage: provider.Usage{Input: 20, Output: 5, TotalTokens: 25}},
		{Text: "partial turn checkpoint", StopReason: "length", Usage: provider.Usage{Input: 10, Output: 7, TotalTokens: 17}},
	}
	err := loop.Compact(t.Context(), Config{Model: modelMeta(), KeepRecentTokens: 20_000}, "")
	if err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("incomplete summary error=%v", err)
	}
	entries := store.Entries()
	if len(fake.Calls) != 2 || len(entries) != before+2 || entries[before].Kind != "usage" || entries[before+1].Kind != "usage" {
		t.Fatalf("known summary usage was not retained or checkpoint was written: calls=%d entries=%+v", len(fake.Calls), entries[before:])
	}
	if entries[before].Usage.Usage.TotalTokens != 17 || entries[before+1].Usage.Usage.TotalTokens != 25 {
		t.Fatalf("wrong retained usage records: %+v %+v", entries[before].Usage, entries[before+1].Usage)
	}
	for _, entry := range entries {
		if entry.Kind == "compaction" {
			t.Fatal("incomplete split compaction appended a checkpoint")
		}
	}
}

func TestPrepareCompactionSplitsLongAssistantSpanAtPiCutPoint(t *testing.T) {
	store, _, _, _, _ := testSetup(t)
	if _, err := store.AppendMessage(userMsg("original request")); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		appendAssistantText(t, store, strings.Repeat(string(rune('a'+i)), 25_000))
	}
	prepared := prepareFromStore(t, store, 12_000)
	if prepared.Disposition != CompactionEligible || !prepared.SplitTurn {
		t.Fatalf("preparation = %+v", prepared)
	}
	if prepared.FirstKeptEntryID == "" || len(prepared.TurnPrefix) != 3 || len(prepared.Messages) != 0 {
		t.Fatalf("wrong split boundary: firstKept=%q history=%d prefix=%d", prepared.FirstKeptEntryID, len(prepared.Messages), len(prepared.TurnPrefix))
	}
	if prepared.TurnPrefix[0].Role != "user" || prepared.TurnPrefix[1].Role != "assistant" || prepared.TurnPrefix[2].Role != "assistant" || !strings.Contains(prepared.TurnPrefix[1].Assistant.Content[0].Text.Text, "a") {
		t.Fatalf("prefix did not retain request and progress: %+v", prepared.TurnPrefix)
	}
	if prepared.FirstKeptEntryID == "" {
		t.Fatal("split preparation has no durable first-kept entry")
	}
}

// TestCompactSingleTurnWithLeadingSystemMessage pins the real-session shape:
// the opening system declaration (prompt sections and tool set) projects to a
// system message with no conversation text. A split-turn cut that lands inside
// the first turn must still summarize the turn prefix instead of refusing with
// "no conversation text to summarize".
func TestCompactSingleTurnWithLeadingSystemMessage(t *testing.T) {
	store, _, fake, loop, _ := testSetup(t)
	section := "base"
	if _, err := store.AppendMessage(session.AgentMessage{Role: "system", System: &session.SystemMessage{
		Role: "system", Content: "", Sections: map[string]*string{"psi": &section}, Timestamp: 1,
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(userMsg("original request")); err != nil {
		t.Fatal(err)
	}
	appendAssistantText(t, store, strings.Repeat("a", 100_000))
	fake.Responses = []*provider.Response{{Text: "turn checkpoint", StopReason: "stop", Usage: provider.Usage{Input: 20, Output: 5, TotalTokens: 25}}}
	if err := loop.Compact(t.Context(), Config{Model: modelMeta(), KeepRecentTokens: 20_000}, ""); err != nil {
		t.Fatalf("compaction failed: %v", err)
	}
	if len(fake.Calls) != 1 {
		t.Fatalf("summary calls = %d, want one turn-prefix call", len(fake.Calls))
	}
	prompt := fake.Calls[0].Messages[0].Content[0].Text
	if !strings.Contains(prompt, "The messages above are earlier context from an ongoing conversation") || !strings.Contains(prompt, "original request") {
		t.Fatalf("turn-prefix summary omitted the request: %q", prompt[:min(500, len(prompt))])
	}
	entries := store.Entries()
	compaction := entries[len(entries)-1].Compaction
	if compaction == nil || !strings.Contains(compaction.Summary, "turn checkpoint") {
		t.Fatalf("missing compaction checkpoint: %+v", compaction)
	}
}

func TestPrepareCompactionSummarizesOlderTurnsAndKeepsRecentUserBoundary(t *testing.T) {
	store, _, _, _, _ := testSetup(t)
	for i := 0; i < 4; i++ {
		if _, err := store.AppendMessage(userMsg("request" + strings.Repeat(" old", 1500))); err != nil {
			t.Fatal(err)
		}
		appendAssistantText(t, store, "answer"+strings.Repeat(" done", 1500))
	}
	prepared := prepareFromStore(t, store, 2_000)
	if prepared.Disposition != CompactionEligible || prepared.SplitTurn {
		t.Fatalf("expected a whole-turn cut: %+v", prepared)
	}
	if len(prepared.Messages) == 0 || prepared.FirstKeptEntryID == "" {
		t.Fatalf("older turns were not prepared: %+v", prepared)
	}
	path, _ := store.ActivePath()
	var kept *session.Entry
	for _, entry := range path {
		if entry.ID() == prepared.FirstKeptEntryID {
			kept = entry
			break
		}
	}
	if kept == nil || kept.Kind != "message" || kept.Message.Message.User == nil {
		t.Fatalf("cut did not begin at a user turn: %+v", kept)
	}
}
