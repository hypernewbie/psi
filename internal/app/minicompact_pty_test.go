//go:build unix

package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/hypernewbie/psi/internal/session"
)

// TestActualAppMiniCompactSummarizesOnlyTheOlderHalf pins /minicompact: the
// summary request carries the oldest turns while the newest exchange stays
// verbatim, and one checkpoint is saved.
func TestActualAppMiniCompactSummarizesOnlyTheOlderHalf(t *testing.T) {
	t.Run("plain", func(t *testing.T) { testMiniCompactRetention(t, false) })
	t.Run("reload", func(t *testing.T) { testMiniCompactRetention(t, true) })
}

func testMiniCompactRetention(t *testing.T, reload bool) {
	bodies := make(chan map[string]any, 8)
	stop := make(chan struct{})
	var mu sync.Mutex
	reqCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
			return
		}
		mu.Lock()
		reqCount++
		n := reqCount
		mu.Unlock()
		select {
		case bodies <- body:
		case <-stop:
			return
		case <-req.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		switch n {
		case 1:
			fmt.Fprint(w, compactTextTurn("FRESH_REPLY"))
		case 2:
			if reload {
				compactHoldPartial(w, req, "HELD_MINI_SUMMARY", stop)
				return
			}
			fmt.Fprint(w, compactTextTurn("MINI_SUMMARY"))
		case 3:
			fmt.Fprint(w, compactTextTurn("MINI_SUMMARY"))
		default:
			fmt.Fprint(w, compactTextTurn("EXTRA"))
		}
	}))
	defer server.Close()
	defer close(stop)

	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, ".pi", "agent")
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"defaultProvider":"anthropic","defaultModel":"local-model","defaultThinkingLevel":"off","compaction":{"enabled":false,"keepRecentTokens":50}}`)
	writeAppFile(t, filepath.Join(agentDir, "models.json"), `{"providers":{"anthropic":{"models":[{"id":"local-model","api":"anthropic-messages","baseUrl":"`+server.URL+`","contextWindow":200000,"maxTokens":4096,"input":["text"]}]}}}`)
	writeAppFile(t, filepath.Join(agentDir, "auth.json"), `{"anthropic":{"type":"api_key","key":"synthetic-key"}}`)
	store, err := session.New(session.OpenOptions{Cwd: work, SessionDir: filepath.Join(home, "sessions"), AgentDir: agentDir, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	// Four old turns, ~1500 tokens each: with the halved budget the newest
	// exchange and the latest old turns stay verbatim while the oldest turns
	// are summarized.
	for i := 0; i < 4; i++ {
		marker := "old work"
		if i == 0 {
			marker = "old work OLD_MARKER"
		}
		if _, err := store.AppendMessage(agentMessageUser(marker + " " + strings.Repeat("context ", 12))); err != nil {
			t.Fatal(err)
		}
		if _, err := store.AppendMessage(session.AgentMessage{Role: "assistant", Assistant: &session.AssistantMessage{
			Role: "assistant", API: "anthropic-messages", Provider: "anthropic", Model: "local-model",
			StopReason: "stop", Content: []session.ContentBlock{{Type: "text", Text: &session.TextContent{Type: "text", Text: "old answer " + strings.Repeat("detail ", 500)}}},
		}}); err != nil {
			t.Fatal(err)
		}
	}

	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools", "--session", store.File())
	q.prompt()
	q.write("new work NEW_MARKER\r")
	compactWaitBody(t, bodies)
	q.wait("FRESH_REPLY")
	q.prompt()

	q.write("/minicompact MINI_FOCUS\r")
	summary := compactWaitBody(t, bodies)
	text := compactRequestText(t, summary)
	if reload {
		q.write("/reload\r")
		q.wait("Cancelling the run for reload.")
		if retry := compactRequestText(t, compactWaitBody(t, bodies)); retry != text {
			t.Fatal("mini retry did not retain the same summary boundary and focus")
		}
	}
	if !strings.Contains(text, "OLD_MARKER") {
		t.Fatalf("mini summary left out the oldest turn: %v", summary)
	}
	if strings.Contains(text, "NEW_MARKER") {
		t.Fatalf("mini summary swallowed the newest exchange: %v", summary)
	}
	if !strings.Contains(text, "MINI_FOCUS") {
		t.Fatalf("mini summary lacks the focus marker: %v", summary)
	}
	q.wait("Compacted from")
	q.prompt()
	q.write("/quit\r")
	q.finish()

	_, entries, _, err := session.ReadFileEntries(store.File())
	if err != nil {
		t.Fatal(err)
	}
	checkpoints := 0
	for _, entry := range entries {
		if entry.Compaction != nil {
			checkpoints++
		}
	}
	if checkpoints != 1 {
		t.Fatalf("compaction checkpoints = %d, want 1", checkpoints)
	}
	mu.Lock()
	got := reqCount
	mu.Unlock()
	want := 2
	if reload {
		want++
	}
	if got != want {
		t.Fatalf("provider requests = %d, want %d", got, want)
	}
}
