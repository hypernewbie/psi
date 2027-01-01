//go:build unix

package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hypernewbie/psi/internal/session"
)

func TestActualCtrlPCyclesAvailableModel(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	reviewSettings(t, agentDir, "http://127.0.0.1:1")
	q := startReviewPTY(t, home, work, agentDir, "--deny-project")
	q.prompt()
	q.write("\x10")
	q.wait("Switched to")
	q.write("/session\r")
	q.wait("requested model")
	if strings.Contains(q.screen.Text(), "requested model m") {
		t.Fatalf("Ctrl+P did not change the current model: %q", q.screen.Text())
	}
	q.write("/quit\r")
	q.finish()
}

func TestActualOfflineModelPickerThinkingAndRestart(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	reviewSettings(t, agentDir, "http://127.0.0.1:1")
	// Keep the synthetic Codex client on loopback too: this test exercises the
	// picker and must not start a usage read against the real service.
	writeAppFile(t, filepath.Join(agentDir, "models.json"), `{"providers":{"anthropic":{"baseUrl":"http://127.0.0.1:1/v1","models":[{"id":"m","maxTokens":4096,"contextWindow":100000}]},"openai-codex":{"baseUrl":"http://127.0.0.1:1"}}}`)
	// The picker offers only providers with a stored login. Keep the Anthropic
	// key and add a synthetic Codex OAuth entry so the served model stays usable
	// offline while the uncredentialed providers stay hidden.
	writeAppFile(t, filepath.Join(agentDir, "auth.json"), fmt.Sprintf(`{"anthropic":{"type":"api_key","key":"synthetic-review-key"},"openai-codex":{"type":"oauth","access":"dummy-test-access","refresh":"dummy-test-refresh","accountId":"test-account","expires":%d}}`, time.Now().Add(time.Hour).UnixMilli()))
	store, err := session.New(session.OpenOptions{Cwd: work, SessionDir: filepath.Join(home, "sessions"), AgentDir: agentDir, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: "synthetic recalled prompt"}}); err != nil {
		t.Fatal(err)
	}
	prefix, err := os.ReadFile(store.File())
	if err != nil {
		t.Fatal(err)
	}
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--session", store.File())
	q.prompt()
	q.write("\x1b[Z\x1b[Z") // No reasoning support: no chat log or durable no-op.
	q.prompt()
	q.write("draft survives picker")
	q.write("\x0c")
	q.wait("Models ·")
	q.write("\x1b")
	q.wait("draft survives picker")
	q.prompt()
	if !strings.Contains(q.screen.Text(), "draft survives picker") {
		t.Fatalf("Ctrl+L/Escape lost editor draft: %q", q.screen.Text())
	}
	q.write("\x03")
	q.prompt()
	q.write("/model\r")
	q.wait("Models ·")
	q.prompt()
	if screen := q.screen.Text(); !strings.Contains(screen, "→ ✓ m [anthropic]") || strings.Count(screen, "context ") != 1 {
		t.Fatalf("actual model picker is not using compact Pi rows and selected-only detail: %q", screen)
	}
	q.write("\x1b[6~\x1b[5~") // bounded PageDown/PageUp navigation
	q.prompt()
	q.write("lunaa") // Not a substring: no fuzzy fallback or accidental selection.
	q.wait("0 matches")
	q.prompt()
	q.write("\x15gpt-5.6-luna")
	// opencode-go and OpenRouter also ship this ID, but without a credential
	// their entries must not appear.
	q.wait("1 matches")
	q.prompt()
	q.write("\r")
	q.wait("gpt-5.6-luna • thinking off")
	q.prompt()
	q.write("/thinking minimal\r")
	q.wait("gpt-5.6-luna • minimal")
	q.prompt()
	q.write("/thinking\r")
	q.wait("Thinking levels ·")
	q.prompt()
	q.write("\x1b[200~high\x1b[201~") // picker paste is a literal query, never a submission
	q.wait("2 matches")
	q.prompt()
	q.write("\r")
	q.wait("gpt-5.6-luna • high")
	q.prompt()
	q.write("/thinking minimal\r")
	q.wait("gpt-5.6-luna • minimal")
	q.prompt()
	q.write("\x1b[Z")
	q.wait("gpt-5.6-luna • low")
	q.prompt()
	if view := strings.Join(q.screen.Scrollback, "\n") + "\n" + q.screen.Text(); strings.Contains(view, "(session-local)") || strings.Contains(view, "[session] thinking:") {
		t.Fatalf("thinking/model changes appended chat logs: %q", view)
	}
	q.write("/session\r")
	q.wait("requested model gpt-5.6-luna")
	q.wait("effective effort low")
	q.prompt()
	q.write("/resume\r")
	q.wait("Sessions ·")
	q.prompt()
	if screen := q.screen.Text(); !strings.Contains(screen, "› ✓ synthetic recalled prompt") {
		t.Fatalf("actual session picker did not prioritize the prompt preview: %q", screen)
	}
	q.write("\x03") // Ctrl+C cancels the picker and restores its submitted draft.
	q.wait("/resume")
	q.prompt()
	q.write("\x03")
	q.prompt()
	q.write("/quit\r")
	q.finish()
	after, err := os.ReadFile(store.File())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(after, prefix) {
		t.Fatal("model commands changed original session prefix")
	}
	reopened, err := session.OpenFile(store.File(), work, false)
	if err != nil {
		t.Fatal(err)
	}
	proj, err := reopened.Projection()
	if err != nil {
		t.Fatal(err)
	}
	if proj.State.Provider != "openai-codex" || proj.State.ModelID != "gpt-5.6-luna" || proj.State.ThinkingLevel != "low" {
		t.Fatalf("session-local choices not durable: %+v", proj.State)
	}
	thinkingChanges := 0
	for _, entry := range reopened.Entries() {
		if entry.Kind == "thinking_level_change" {
			thinkingChanges++
		}
	}
	if thinkingChanges != 4 {
		t.Fatalf("thinking cycles added no-op records: got %d changes, want 4", thinkingChanges)
	}
	q = startReviewPTY(t, home, work, agentDir, "--deny-project", "--session", store.File())
	q.prompt()
	if view := strings.Join(q.screen.Scrollback, "\n") + "\n" + q.screen.Text(); strings.Contains(view, "[session] thinking:") || strings.Contains(view, "[session] model:") {
		t.Fatalf("restart replayed configuration records as chat logs: %q", view)
	}
	q.write("/session\r")
	q.wait("requested model gpt-5.6-luna")
	q.wait("effective effort low")
	q.prompt()
	q.write("/quit\r")
	q.finish()
}

// The picker replaces the editor region, like Pi's showSelector. Navigation
// and filtering must not append another result page to native scrollback, and
// a cancelled picker must restore the submitted draft.
func TestActualPickerReplacesTheEditorWithoutFloodingScrollback(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	reviewSettings(t, agentDir, "http://127.0.0.1:1")
	store, err := session.New(session.OpenOptions{Cwd: work, SessionDir: filepath.Join(home, "sessions"), AgentDir: agentDir, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(session.AgentMessage{Role: "user", User: &session.UserMessage{Role: "user", Content: "synthetic recalled prompt"}}); err != nil {
		t.Fatal(err)
	}
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--session", store.File())
	q.prompt()
	q.write("/model\r")
	q.wait("Models ·")
	q.prompt()
	screen := q.screen.Text()
	if strings.Contains(screen, "m • off") {
		t.Fatalf("footer shows a thinking level for a model without reasoning support: %q", screen)
	}
	if !strings.Contains(screen, "(anthropic) m") {
		t.Fatalf("footer lost the selected model identity: %q", screen)
	}
	if !hasQueryRow(screen) {
		t.Fatalf("picker did not own a search query row: %q", screen)
	}
	if borders := countSolidBorderRows(screen); borders != 2 {
		t.Fatalf("picker rendered an extra editor border pair: %d border rows in %q", borders, screen)
	}
	before := countRowsContaining(q.screen.Scrollback, "→ ")
	q.write("gpt")
	q.wait("matches")
	q.prompt()
	q.write("\x1b[B") // select the next model
	q.prompt()
	q.write("\x1b[A") // return to the previous model
	q.prompt()
	if after := countRowsContaining(q.screen.Scrollback, "→ "); after > before {
		t.Fatalf("picker navigation appended result rows to the scrollback: %d -> %d", before, after)
	}
	q.write("\x03") // cancel the picker and restore its submitted draft
	q.wait("/model")
	q.prompt()
	if !strings.Contains(q.screen.Text(), "/model") {
		t.Fatalf("cancelled picker did not restore its submitted draft: %q", q.screen.Text())
	}
	q.write("\x03") // clear the restored draft
	q.prompt()
	q.write("/quit\r")
	q.finish()
}

func countSolidBorderRows(screen string) int {
	count := 0
	for _, row := range strings.Split(screen, "\n") {
		trimmed := strings.TrimSpace(row)
		if trimmed != "" && strings.Trim(trimmed, "─") == "" {
			count++
		}
	}
	return count
}

func countRowsContaining(rows []string, want string) int {
	count := 0
	for _, row := range rows {
		if strings.Contains(row, want) {
			count++
		}
	}
	return count
}

func hasQueryRow(screen string) bool {
	for _, row := range strings.Split(screen, "\n") {
		if strings.HasPrefix(row, ">") {
			return true
		}
	}
	return false
}

func TestActualShortCompactIsOfflineNoOpAndPreservesSessionBytes(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"defaultProvider":"anthropic","defaultModel":"m","compaction":{"keepRecentTokens":20000}}`)
	writeAppFile(t, filepath.Join(agentDir, "models.json"), `{"providers":{"anthropic":{"baseUrl":"http://127.0.0.1:1/v1","models":[{"id":"m","maxTokens":4096,"contextWindow":100000}]}}}`)
	store, err := session.New(session.OpenOptions{Cwd: work, SessionDir: filepath.Join(home, "sessions"), AgentDir: agentDir, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(agentMessageUser("short synthetic request")); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(store.File())
	if err != nil {
		t.Fatal(err)
	}
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools", "--session", store.File())
	q.prompt()
	q.write("/compact\r")
	q.wait("Nothing to compact yet. Recent conversation is already within")
	q.wait("budget.")
	q.prompt()
	if strings.Contains(q.raw.String(), "Compacting context") {
		t.Fatalf("short-session no-op showed a compaction indicator: %q", q.raw.String())
	}
	q.write("/quit\r")
	q.finish()
	after, err := os.ReadFile(store.File())
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("short-session no-op changed persisted session bytes")
	}
}

func TestActualAuthenticatedShortCompactMakesNoRequestAndPreservesBytes(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "unexpected summary request", http.StatusInternalServerError)
	}))
	defer server.Close()
	reviewSettings(t, agentDir, server.URL)
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"defaultProvider":"anthropic","defaultModel":"m","compaction":{"enabled":false,"keepRecentTokens":20000}}`)
	store, err := session.New(session.OpenOptions{Cwd: work, SessionDir: filepath.Join(home, "sessions"), AgentDir: agentDir, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(agentMessageUser("short authenticated request")); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(store.File())
	if err != nil {
		t.Fatal(err)
	}
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools", "--session", store.File())
	q.prompt()
	q.write("/compact\r")
	q.wait("Nothing to compact yet. Recent conversation is already within")
	q.wait("budget.")
	q.prompt()
	if strings.Contains(q.raw.String(), "Compacting context") {
		t.Fatalf("authenticated no-op showed a compaction indicator: %q", q.raw.String())
	}
	q.write("/quit\r")
	q.finish()
	after, err := os.ReadFile(store.File())
	if err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 0 || string(after) != string(before) {
		t.Fatalf("authenticated no-op had side effects: requests=%d bytes=%d -> %d", requests.Load(), len(before), len(after))
	}
}

func TestActualAlreadyCompactedCommandMakesNoRequestOrCheckpoint(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "unexpected summary request", http.StatusInternalServerError)
	}))
	defer server.Close()
	reviewSettings(t, agentDir, server.URL)
	store, err := session.New(session.OpenOptions{Cwd: work, SessionDir: filepath.Join(home, "sessions"), AgentDir: agentDir, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(agentMessageUser("already summarized request")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{Role: "assistant", Content: []session.ContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: "stored summary context"}}}}}); err != nil {
		t.Fatal(err)
	}
	path, err := store.ActivePath()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendCompaction("stored checkpoint", path[len(path)-1].ID(), 100, nil); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(store.File())
	if err != nil {
		t.Fatal(err)
	}
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools", "--session", store.File())
	q.prompt()
	q.write("/compact\r")
	q.wait("Nothing to compact yet. This session is already compacted.")
	q.prompt()
	q.write("/quit\r")
	q.finish()
	after, err := os.ReadFile(store.File())
	if err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 0 || string(after) != string(before) {
		t.Fatalf("already-compacted no-op had side effects: requests=%d bytes=%d -> %d", requests.Load(), len(before), len(after))
	}
}

func TestActualEmptyCompactIsOfflineNoOpWithoutIndicator(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"defaultProvider":"anthropic","defaultModel":"m","compaction":{"keepRecentTokens":20000}}`)
	writeAppFile(t, filepath.Join(agentDir, "models.json"), `{"providers":{"anthropic":{"baseUrl":"http://127.0.0.1:1/v1","models":[{"id":"m","maxTokens":4096,"contextWindow":100000}]}}}`)
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools", "--no-session")
	q.prompt()
	q.write("/compact\r")
	q.wait("Nothing to compact yet. The session has no conversation history.")
	q.prompt()
	if strings.Contains(q.raw.String(), "Compacting context") {
		t.Fatalf("no-work command showed a compaction indicator: %q", q.raw.String())
	}
	q.write("/quit\r")
	q.finish()
}

// A manual compaction shows Pi's compaction indicator in the editor border and
// then settles with a committed summary. The provider request must be a real
// summary request, not a credential refresh.
func TestActualCompactionShowsPiIndicatorAndSettles(t *testing.T) {
	checkCompactionIndicatorAndSettlement(t, "en", `Compacting context.*\(escape to cancel\)`,
		`\[compaction\] Compacted from`, "context summarization assistant")
}

func TestActualChineseCompactionShowsIndicatorAndSettles(t *testing.T) {
	checkCompactionIndicatorAndSettlement(t, "zh", `正\s*在\s*压\s*缩\s*上\s*下\s*文.*Esc\s*取\s*消`,
		`\[压\s*缩\s*\]\s*已\s*压\s*缩`, "上下文摘要助手")
}

func checkCompactionIndicatorAndSettlement(t *testing.T, language, activity, settled, systemMarker string) {
	t.Helper()
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	releaseSummary := make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseSummary) })
	requests := make(chan map[string]any, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		select {
		case requests <- body:
		default:
			t.Error("unexpected extra compaction requests")
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		select {
		case <-releaseSummary:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: message_start\ndata: {\"message\":{\"id\":\"synthetic\",\"model\":\"m\",\"usage\":{\"input_tokens\":1}}}\n\nevent: content_block_start\ndata: {\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\nevent: content_block_delta\ndata: {\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"SUMMARY_COMMITTED\"}}\n\nevent: content_block_stop\ndata: {\"index\":0}\n\nevent: message_delta\ndata: {\"delta\":{\"stop_reason\":\"end_turn\"}}\n\nevent: message_stop\ndata: {}\n\n")
	}))
	defer server.Close()
	defer release()
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"defaultProvider":"anthropic","defaultModel":"m","compaction":{"enabled":false,"keepRecentTokens":20000}}`)
	writeAppFile(t, filepath.Join(agentDir, "models.json"), `{"providers":{"anthropic":{"baseUrl":"`+server.URL+`/v1","models":[{"id":"m","maxTokens":4096,"contextWindow":100000}]}}}`)
	writeAppFile(t, filepath.Join(agentDir, "auth.json"), `{"anthropic":{"type":"api_key","key":"synthetic-compaction-key"}}`)
	store, err := session.New(session.OpenOptions{Cwd: work, SessionDir: filepath.Join(home, "sessions"), AgentDir: agentDir, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(agentMessageUser("old synthetic question")); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		text := strings.Repeat(string(rune('a'+i)), 80_000)
		if _, err := store.AppendMessage(session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{Role: "assistant", API: "anthropic-messages", Provider: "anthropic", Model: "m", StopReason: "stop", Content: []session.ContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: text}}}}}); err != nil {
			t.Fatal(err)
		}
	}
	initialPath, err := store.ActivePath()
	if err != nil {
		t.Fatal(err)
	}
	lastAssistantID := initialPath[len(initialPath)-1].ID()
	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools", "--session", store.File(), "--language", language)
	q.prompt()
	q.write("/compact\r")
	waitLanguageScreenMatch(t, q, regexp.MustCompile(activity))
	select {
	case body := <-requests:
		release()
		system := anthropicSystemText(t, body)
		if !strings.Contains(system, systemMarker) {
			t.Fatal("compaction did not send the summary system instructions")
		}
		serialized, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(serialized, []byte(`"cache_control":`)) {
			t.Error("compaction summary sent explicit cache_control markers")
		}
		prompt := string(serialized)
		if !strings.Contains(prompt, strings.Repeat("a", 100)) || strings.Contains(prompt, strings.Repeat("b", 100)) {
			t.Fatalf("ordinary-budget split summary included the wrong span: request length=%d", len(prompt))
		}
	case <-time.After(8 * time.Second):
		t.Fatal("compaction did not reach the provider")
	}
	waitLanguageScreenMatch(t, q, regexp.MustCompile(settled))
	q.prompt()
	after, err := os.ReadFile(store.File())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(after, []byte("SUMMARY_COMMITTED")) {
		t.Fatalf("compaction summary was not committed: %s", after)
	}
	saved, err := session.OpenFile(store.File(), work, true)
	if err != nil {
		t.Fatal(err)
	}
	savedPath, err := saved.ActivePath()
	if err != nil {
		t.Fatal(err)
	}
	last := savedPath[len(savedPath)-1].Compaction
	if last == nil || last.FirstKeptEntryID != lastAssistantID {
		t.Fatalf("actual app chose wrong ordinary-budget continuation: %+v, want %s", last, lastAssistantID)
	}
	q.write("/quit\r")
	q.finish()

	restarted := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools", "--session", store.File())
	restarted.prompt()
	restartedOutput := restarted.raw.String()
	// The compaction marker is rendered before the long kept transcript scrolls
	// it out of the viewport. The stored summary never reaches terminal output.
	if !strings.Contains(restartedOutput, "Compacted from") || strings.Contains(restartedOutput, "SUMMARY_COMMITTED") {
		t.Fatalf("restart replay exposed the full summary or lost its compact marker")
	}
	restarted.write("/quit\r")
	restarted.finish()
}

// Ctrl+D stays with the focused picker. It must never end the session while
// a picker owns the input.
func TestActualCtrlDInPickerDoesNotExitTheSession(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	reviewSettings(t, agentDir, "http://127.0.0.1:1")
	q := startReviewPTY(t, home, work, agentDir, "--deny-project")
	q.prompt()
	q.write("/model\r")
	q.wait("Models ·")
	q.prompt()
	q.write("\x04")
	q.prompt()
	if !strings.Contains(q.screen.Text(), "Models ·") {
		t.Fatalf("Ctrl+D closed the picker instead of staying in the query: %q", q.screen.Text())
	}
	q.write("\x03")
	q.prompt()
	q.write("\x03")
	q.prompt()
	q.write("/quit\r")
	q.finish()
}
