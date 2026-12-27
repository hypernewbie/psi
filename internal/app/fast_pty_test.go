//go:build unix

package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// /fast must reach the wire, not only the model name: the first request after
// the toggle carries service_tier priority, a reply the provider served at
// the standard tier draws a warning, and /fast off removes the field again.
func TestActualAppFastCommandReachesTheWire(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	var mu sync.Mutex
	var requestBodies []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
			return
		}
		mu.Lock()
		requestBodies = append(requestBodies, body)
		turn := len(requestBodies)
		mu.Unlock()
		// The first reply is downgraded to the standard tier; the second is served.
		servedTier := "default"
		if turn > 1 {
			servedTier = "priority"
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w,
			responsesPTYEvent("response.output_item.done", map[string]any{"output_index": 0, "item": map[string]any{
				"type": "message", "id": "msg_fast", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "PROVIDER_PTY_DONE"}}}})+
				responsesPTYEvent("response.completed", map[string]any{"response": map[string]any{
					"id": fmt.Sprintf("resp_fast_%d", turn), "model": "gpt-synthetic", "status": "completed", "service_tier": servedTier, "output": []any{}}}))
	}))
	defer server.Close()
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"defaultProvider":"fast-test","defaultModel":"gpt-synthetic","defaultThinkingLevel":"off","compaction":{"enabled":false}}`)
	writeAppFile(t, filepath.Join(agentDir, "models.json"), `{"providers":{"fast-test":{"api":"openai-responses","baseUrl":"`+server.URL+`/v1","models":[{"id":"gpt-synthetic","contextWindow":65536,"maxTokens":4096,"reasoning":false,"input":["text"]}]}}}`)

	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools")
	q.prompt()
	q.write("/fast\r")
	q.wait("Fast mode on:")
	// The model name in the footer carries the suffix while Fast mode is on.
	q.waitScreen("gpt-synthetic fast")
	q.prompt()
	q.write("FAST_FIRST_ASK\r")
	// The warning and the reply settle in either order, so wait for both.
	q.waitScreenMatch("fast reply and downgrade warning", func(screen string) bool {
		return strings.Contains(screen, "PROVIDER_PTY_DONE") && strings.Contains(screen, "Warning: Fast mode was not applied")
	})
	q.prompt()
	q.write("/fast off\r")
	q.wait("Fast mode off.")
	q.prompt()
	q.write("FAST_SECOND_ASK\r")
	q.wait("PROVIDER_PTY_DONE")
	if screen := q.screen.Text(); strings.Contains(screen, "gpt-synthetic fast") {
		t.Fatalf("model name kept the fast suffix after /fast off:\n%s", screen)
	}
	q.prompt()
	q.write("/quit\r")
	q.finish()

	if got := strings.Count(q.raw.String(), "Fast mode was not applied"); got != 1 {
		t.Fatalf("downgrade warnings on screen = %d, want exactly one for the two replies", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requestBodies) != 2 {
		t.Fatalf("provider requests = %d, want one per prompt", len(requestBodies))
	}
	if requestBodies[0]["service_tier"] != "priority" {
		t.Fatalf("first request after /fast carried no Fast mode tier: %v", requestBodies[0]["service_tier"])
	}
	if _, present := requestBodies[1]["service_tier"]; present {
		t.Fatalf("request after /fast off still carried a tier: %v", requestBodies[1]["service_tier"])
	}
	if first, second := requestBodies[0]["input"], requestBodies[1]["input"]; !strings.Contains(fmt.Sprint(first), "FAST_FIRST_ASK") || !strings.Contains(fmt.Sprint(second), "FAST_SECOND_ASK") {
		t.Fatalf("unexpected prompt order: %v %v", first, second)
	}
}

// /fast during a run writes its reply above the streaming answer. The answer
// must open after a blank row rather than stick to the status line, which is
// the spacing every other transcript block gets.
func TestActualAppFastDuringRunKeepsTheReplyOffTheStatusLine(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	agentDir := filepath.Join(home, "agent")
	var releaseOnce sync.Once
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		writeAnthropicTestResponse(w, "fast-busy", "FAST_BUSY_REPLY")
	}))
	defer server.Close()
	defer releaseOnce.Do(func() { close(release) })
	writeAppFile(t, filepath.Join(agentDir, "settings.json"), `{"defaultProvider":"anthropic","defaultModel":"local-model","defaultThinkingLevel":"off","compaction":{"enabled":false}}`)
	writeAppFile(t, filepath.Join(agentDir, "models.json"), `{"providers":{"anthropic":{"baseUrl":"`+server.URL+`","models":[{"id":"local-model","api":"anthropic-messages","contextWindow":65536,"maxTokens":4096,"reasoning":false,"input":["text"]}]}}}`)
	writeAppFile(t, filepath.Join(agentDir, "auth.json"), `{"anthropic":{"type":"api_key","key":"synthetic-key"}}`)

	q := startReviewPTY(t, home, work, agentDir, "--deny-project", "--no-tools")
	q.prompt()
	q.write("busy ask\r")
	q.wait("Working")
	q.write("/fast\r")
	q.wait("Fast mode on")
	releaseOnce.Do(func() { close(release) })
	q.wait("FAST_BUSY_REPLY")
	q.prompt()
	q.write("/quit\r")
	q.finish()

	rows := append(append([]string{}, q.screen.Scrollback...), strings.Split(q.screen.Text(), "\n")...)
	status := -1
	for i, row := range rows {
		if strings.Contains(row, "Fast mode on") {
			status = i
		}
	}
	if status < 0 || status+2 >= len(rows) || strings.TrimSpace(rows[status+1]) != "" || !strings.Contains(rows[status+2], "FAST_BUSY_REPLY") {
		t.Fatalf("reply sticks to the /fast status line: %q", rows)
	}
}
